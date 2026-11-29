// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package dynssz

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/reflection"
	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
	"github.com/pk910/dynamic-ssz/treeproof"
)

// Test types for DynamicEncoder/DynamicDecoder/DynamicMarshaler/DynamicUnmarshaler paths

type testDynamicEncoder struct {
	Data  []byte `ssz-max:"64"`
	Error error
}

func (t *testDynamicEncoder) MarshalSSZEncoder(ds sszutils.DynamicSpecs, encoder sszutils.Encoder) error {
	if t.Error != nil {
		return t.Error
	}
	encoder.EncodeBytes(t.Data)
	return nil
}

type testDynamicDecoder struct {
	Size       int
	ConsumeAll bool
	Error      error
}

func (t *testDynamicDecoder) UnmarshalSSZDecoder(ds sszutils.DynamicSpecs, decoder sszutils.Decoder) error {
	if t.Error != nil {
		return t.Error
	}
	if t.ConsumeAll {
		buf := make([]byte, decoder.GetLength())
		_, _ = decoder.DecodeBytes(buf)
	}
	return nil
}

// crossFormMarshaler implements only the buffer-form dynamic interfaces (plus
// fastssz with different bytes), so the streaming entrypoints have to bridge
// to the buffer form rather than fall through to another delegate.
type crossFormMarshaler struct {
	V [4]byte
}

func (c *crossFormMarshaler) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 4 }
func (c *crossFormMarshaler) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, c.V[0]^0xff, c.V[1]^0xff, c.V[2]^0xff, c.V[3]^0xff), nil
}
func (c *crossFormMarshaler) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) error {
	if len(buf) != 4 {
		return sszutils.ErrTrailingDataFn(len(buf))
	}
	for i := range c.V {
		c.V[i] = buf[i] ^ 0xff
	}
	return nil
}
func (c *crossFormMarshaler) SizeSSZ() int { return 4 }
func (c *crossFormMarshaler) MarshalSSZ() ([]byte, error) {
	return []byte{c.V[3], c.V[2], c.V[1], c.V[0]}, nil
}
func (c *crossFormMarshaler) MarshalSSZTo(buf []byte) ([]byte, error) {
	return append(buf, c.V[3], c.V[2], c.V[1], c.V[0]), nil
}
func (c *crossFormMarshaler) UnmarshalSSZ(buf []byte) error {
	for i := range c.V {
		c.V[i] = buf[3-i]
	}
	return nil
}

// crossFormEncoder implements only the streaming-form dynamic interfaces, so
// the buffer entrypoints have to bridge to it.
type crossFormEncoder struct {
	V [4]byte
}

func (c *crossFormEncoder) MarshalSSZEncoder(_ sszutils.DynamicSpecs, enc sszutils.Encoder) error {
	enc.EncodeBytes([]byte{c.V[0] ^ 0xff, c.V[1] ^ 0xff, c.V[2] ^ 0xff, c.V[3] ^ 0xff})
	return nil
}

func (c *crossFormEncoder) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, dec sszutils.Decoder) error {
	buf := make([]byte, 4)
	if _, err := dec.DecodeBytes(buf); err != nil {
		return err
	}
	for i := range c.V {
		c.V[i] = buf[i] ^ 0xff
	}
	return nil
}

// Buffer and stream entrypoints delegate to the same method set in the same
// order: a type carrying only one dynamic form is reached through that form
// from every entrypoint, bridged where the forms differ, never through
// another delegate.
func TestEntrypointsShareDelegationOrder(t *testing.T) {
	ds := NewDynSsz(nil)
	want := []byte{0xfb, 0xfc, 0xfd, 0xfe}

	t.Run("buffer_form_from_all_entrypoints", func(t *testing.T) {
		src := &crossFormMarshaler{V: [4]byte{0x04, 0x03, 0x02, 0x01}}
		buf, err := ds.MarshalSSZ(src)
		if err != nil || !bytes.Equal(buf, want) {
			t.Fatalf("MarshalSSZ = %x (%v), want %x", buf, err, want)
		}
		var w bytes.Buffer
		if err := ds.MarshalSSZWriter(src, &w); err != nil || !bytes.Equal(w.Bytes(), want) {
			t.Fatalf("MarshalSSZWriter = %x (%v), want %x", w.Bytes(), err, want)
		}

		out := new(crossFormMarshaler)
		if err := ds.UnmarshalSSZ(out, want); err != nil || out.V != src.V {
			t.Fatalf("UnmarshalSSZ = %v (%v), want %v", out.V, err, src.V)
		}
		out = new(crossFormMarshaler)
		if err := ds.UnmarshalSSZReader(out, bytes.NewReader(want), len(want)); err != nil || out.V != src.V {
			t.Fatalf("UnmarshalSSZReader = %v (%v), want %v", out.V, err, src.V)
		}
	})

	t.Run("stream_form_from_all_entrypoints", func(t *testing.T) {
		src := &crossFormEncoder{V: [4]byte{0x04, 0x03, 0x02, 0x01}}
		buf, err := ds.MarshalSSZ(src)
		if err != nil || !bytes.Equal(buf, want) {
			t.Fatalf("MarshalSSZ = %x (%v), want %x", buf, err, want)
		}
		buf, err = ds.MarshalSSZTo(src, nil)
		if err != nil || !bytes.Equal(buf, want) {
			t.Fatalf("MarshalSSZTo = %x (%v), want %x", buf, err, want)
		}
		var w bytes.Buffer
		if err := ds.MarshalSSZWriter(src, &w); err != nil || !bytes.Equal(w.Bytes(), want) {
			t.Fatalf("MarshalSSZWriter = %x (%v), want %x", w.Bytes(), err, want)
		}

		out := new(crossFormEncoder)
		if err := ds.UnmarshalSSZ(out, want); err != nil || out.V != src.V {
			t.Fatalf("UnmarshalSSZ = %v (%v), want %v", out.V, err, src.V)
		}
		out = new(crossFormEncoder)
		if err := ds.UnmarshalSSZReader(out, bytes.NewReader(want), len(want)); err != nil || out.V != src.V {
			t.Fatalf("UnmarshalSSZReader = %v (%v), want %v", out.V, err, src.V)
		}
	})
}

// A nil typed pointer is rejected before any delegation: the delegate methods
// would dereference it. Both decode entrypoints answer with the same error the
// reflection path gives.
func TestUnmarshalNilTypedPointer(t *testing.T) {
	ds := NewDynSsz(nil)
	var p *crossFormMarshaler
	if err := ds.UnmarshalSSZ(p, []byte{1, 2, 3, 4}); err == nil || !strings.Contains(err.Error(), "must not be nil") {
		t.Fatalf("UnmarshalSSZ err = %v, want nil-pointer rejection", err)
	}
	if err := ds.UnmarshalSSZReader(p, bytes.NewReader([]byte{1, 2, 3, 4}), 4); err == nil || !strings.Contains(err.Error(), "must not be nil") {
		t.Fatalf("UnmarshalSSZReader err = %v, want nil-pointer rejection", err)
	}
}

// Every engine and operation names the failing container field the same way,
// and the public entrypoints answer with typed sentinels.
func TestErrorPathAndSentinelConsistency(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	type overMax struct {
		BadList []uint64 `ssz-max:"64"`
	}
	value := &overMax{BadList: make([]uint64, 65)}

	if _, err := ds.MarshalSSZ(value); err == nil || !strings.Contains(err.Error(), "BadList") {
		t.Errorf("marshal error must name the field: %v", err)
	}
	if _, err := ds.HashTreeRoot(value); err == nil || !strings.Contains(err.Error(), "BadList") {
		t.Errorf("hash tree root error must name the field: %v", err)
	}
	if _, err := ds.SizeSSZ(value); err == nil || !strings.Contains(err.Error(), "BadList") {
		t.Errorf("size error must name the field: %v", err)
	}

	type twoFields struct {
		A uint32
		B uint32
	}
	valid, err := ds.MarshalSSZ(&twoFields{A: 1, B: 2})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	err = ds.UnmarshalSSZ(new(twoFields), append(valid, 0xff))
	if err == nil || !errors.Is(err, sszutils.ErrOffset) {
		t.Errorf("trailing data must carry the offset sentinel: %v", err)
	}

	if err := ds.UnmarshalSSZ(twoFields{}, valid); !errors.Is(err, sszutils.ErrTypeMismatch) {
		t.Errorf("non-pointer target must carry the type-mismatch sentinel: %v", err)
	}
	var nilTarget *twoFields
	if err := ds.UnmarshalSSZ(nilTarget, valid); !errors.Is(err, sszutils.ErrInvalidValueRange) {
		t.Errorf("nil target must carry the value-range sentinel: %v", err)
	}
}

// exprZeroMax types pin the explicit unbounded spelling: ssz-max:"0" means
// what leaving the tag off means — the list encodes, refuses a standard hash
// tree root, and hashes as an unbounded list under extended types, byte- and
// root-identical to the untagged form. A dynssz-max alongside declares intent
// to bound at runtime, so a spec value that is missing or zero stays an error
// rather than silently un-bounding the list.
func TestZeroMaxMeansUnbounded(t *testing.T) {
	type tagged struct {
		V []uint64 `ssz-max:"0"`
	}
	type untagged struct {
		V []uint64
	}
	type dynFallback struct {
		V []uint64 `ssz-max:"0" dynssz-max:"ZM_LIMIT"`
	}

	plain := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())
	ext := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation(), WithExtendedTypes())
	v := []uint64{1, 2, 3, 4, 5}

	bTagged, err := plain.MarshalSSZ(&tagged{V: v})
	if err != nil {
		t.Fatalf("tagged marshal: %v", err)
	}
	bUntagged, err := plain.MarshalSSZ(&untagged{V: v})
	if err != nil || !bytes.Equal(bTagged, bUntagged) {
		t.Fatalf("untagged marshal diverges: %v", err)
	}

	if _, hashErr := plain.HashTreeRoot(&tagged{V: v}); !errors.Is(hashErr, sszutils.ErrExtendedTypeDisabled) {
		t.Fatalf("plain hash of an unbounded list must need extended types: %v", hashErr)
	}
	rTagged, err := ext.HashTreeRoot(&tagged{V: v})
	if err != nil {
		t.Fatalf("extended hash: %v", err)
	}
	rUntagged, err := ext.HashTreeRoot(&untagged{V: v})
	if err != nil || rTagged != rUntagged {
		t.Fatalf("extended roots diverge: %v", err)
	}

	if _, err := ext.MarshalSSZ(&dynFallback{V: v}); err == nil || !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Fatalf("an undefined runtime limit with a zero fallback must error: %v", err)
	}
	zeroSpec := NewDynSsz(map[string]any{"ZM_LIMIT": uint64(0)}, WithNoFastSsz(), WithNoDelegation(), WithExtendedTypes())
	if _, err := zeroSpec.MarshalSSZ(&dynFallback{V: v}); err == nil || !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Fatalf("a zero-resolved runtime limit with a zero fallback must error: %v", err)
	}
}

func TestDefaultLogUsesStructuredLogging(t *testing.T) {
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(oldLogger)

	ds := NewDynSsz(nil)
	ds.options.LogCb("test message %d", 42)

	output := buf.String()
	if !strings.Contains(output, "test message 42") {
		t.Fatalf("expected slog debug output, got: %q", output)
	}
}

// A nil log callback reads as no callback: the default sink answers it, so
// verbose logging has something to call.
func TestNilLogCallbackFallsBackToTheDefaultSink(t *testing.T) {
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(oldLogger)

	ds := NewDynSsz(nil, WithVerbose(), WithLogCb(nil))
	if ds.options.LogCb == nil {
		t.Fatal("a nil log callback was kept")
	}

	if _, err := ds.MarshalSSZ(&struct{ V uint64 }{V: 1}); err != nil {
		t.Fatalf("verbose marshal with a nil log callback: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("verbose logging reached no sink")
	}
}

func TestWithOptions(t *testing.T) {
	ds := NewDynSsz(nil,
		WithNoFastSsz(),
		WithNoFastHash(),
		WithExtendedTypes(),
		WithVerbose(),
		WithLogCb(func(format string, args ...any) {}),
		WithStreamWriterBufferSize(4096),
		WithStreamReaderBufferSize(1024),
	)
	if !ds.options.NoFastSsz {
		t.Fatal("expected NoFastSsz")
	}
	if !ds.options.NoFastHash {
		t.Fatal("expected NoFastHash")
	}
	if !ds.options.ExtendedTypes {
		t.Fatal("expected ExtendedTypes")
	}
	if !ds.options.Verbose {
		t.Fatal("expected Verbose")
	}
	if ds.options.StreamWriterBufferSize != 4096 {
		t.Fatalf("expected StreamWriterBufferSize 4096, got %d", ds.options.StreamWriterBufferSize)
	}
	if ds.options.StreamReaderBufferSize != 1024 {
		t.Fatalf("expected StreamReaderBufferSize 1024, got %d", ds.options.StreamReaderBufferSize)
	}
}

// MarshalSSZWriter tests

func TestMarshalSSZWriterDynamicEncoderSuccess(t *testing.T) {
	ds := NewDynSsz(nil)
	enc := &testDynamicEncoder{Data: []byte{1, 2, 3}}

	var buf bytes.Buffer
	err := ds.MarshalSSZWriter(enc, &buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), []byte{1, 2, 3}) {
		t.Fatalf("unexpected output: %x", buf.Bytes())
	}
}

func TestMarshalSSZWriterDynamicEncoderError(t *testing.T) {
	ds := NewDynSsz(nil)
	enc := &testDynamicEncoder{Error: errors.New("encode error")}

	var buf bytes.Buffer
	err := ds.MarshalSSZWriter(enc, &buf)
	if err == nil || err.Error() != "encode error" {
		t.Fatalf("expected encode error, got: %v", err)
	}
}

func TestMarshalSSZBufferDynamicEncoderError(t *testing.T) {
	ds := NewDynSsz(nil)
	enc := &testDynamicEncoder{Error: errors.New("encode error")}

	if _, err := ds.MarshalSSZ(enc); err == nil || err.Error() != "encode error" {
		t.Fatalf("expected encode error from MarshalSSZ, got: %v", err)
	}
	if _, err := ds.MarshalSSZTo(enc, nil); err == nil || err.Error() != "encode error" {
		t.Fatalf("expected encode error from MarshalSSZTo, got: %v", err)
	}
}

func TestMarshalSSZWriterDynamicMarshalerError(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynMarshaler{Error: errors.New("marshal error"), Size: 4}

	var buf bytes.Buffer
	if err := ds.MarshalSSZWriter(m, &buf); err == nil || err.Error() != "marshal error" {
		t.Fatalf("expected marshal error, got: %v", err)
	}
}

func TestUnmarshalSSZDynamicDecoderTrailing(t *testing.T) {
	ds := NewDynSsz(nil)
	dec := &testDynamicDecoder{ConsumeAll: false} // doesn't consume anything

	err := ds.UnmarshalSSZ(dec, []byte{1, 2, 3, 4})
	if err == nil || !errors.Is(err, sszutils.ErrOffset) || !strings.Contains(err.Error(), "trailing data") {
		t.Fatalf("expected trailing-data error, got: %v", err)
	}
}

func TestUnmarshalNilPlainPointer(t *testing.T) {
	type plainTarget struct {
		V uint64
	}
	ds := NewDynSsz(nil)
	var target *plainTarget

	if err := ds.UnmarshalSSZ(target, make([]byte, 8)); err == nil || !strings.Contains(err.Error(), "must not be nil") {
		t.Fatalf("expected nil-pointer rejection from UnmarshalSSZ, got: %v", err)
	}
	if err := ds.UnmarshalSSZReader(target, bytes.NewReader(make([]byte, 8)), 8); err == nil || !strings.Contains(err.Error(), "must not be nil") {
		t.Fatalf("expected nil-pointer rejection from UnmarshalSSZReader, got: %v", err)
	}
}

func TestUnmarshalSSZReaderDynamicUnmarshalerUnknownLength(t *testing.T) {
	ds := NewDynSsz(nil)

	ok := &testDynUnmarshaler{}
	if err := ds.UnmarshalSSZReader(ok, bytes.NewReader([]byte{1, 2, 3}), -1); err != nil {
		t.Fatalf("unknown-length bridge failed: %v", err)
	}

	// A payload larger than the read buffer is not fully delivered when the
	// bridge sizes it, so it goes through DecodeRemaining.
	large := make([]byte, 64*1024)
	if err := ds.UnmarshalSSZReader(ok, bytes.NewReader(large), -1); err != nil {
		t.Fatalf("unknown-length bridge failed for a large payload: %v", err)
	}

	failing := &testDynUnmarshaler{Error: errors.New("unmarshal error")}
	if err := ds.UnmarshalSSZReader(failing, bytes.NewReader(large), -1); err == nil || err.Error() != "unmarshal error" {
		t.Fatalf("expected unmarshal error, got: %v", err)
	}
}

// decoderOnlyChild implements only DynamicDecoder, so a nested decode through
// a non-seekable stream must delegate through the decoder interface.
type decoderOnlyChild struct {
	V uint32
}

func (c *decoderOnlyChild) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, dec sszutils.Decoder) error {
	v, err := dec.DecodeUint32()
	if err != nil {
		return err
	}
	c.V = v
	return nil
}

func TestUnmarshalSSZReaderNestedDecoderOnlyChild(t *testing.T) {
	type holder struct {
		Inner decoderOnlyChild
	}
	ds := NewDynSsz(nil)
	var target holder
	if err := ds.UnmarshalSSZReader(&target, bytes.NewReader([]byte{7, 0, 0, 0}), 4); err != nil {
		t.Fatalf("nested decoder-only child failed: %v", err)
	}
	if target.Inner.V != 7 {
		t.Fatalf("decoded V = %d, want 7", target.Inner.V)
	}
}

// selfSizedNode reports its own size, so the marshal entrypoint skips the
// size walker and the marshal walker itself enforces the nesting bound.
type selfSizedNode struct {
	Next []selfSizedNode `ssz-max:"1"`
}

func (n *selfSizedNode) SizeSSZDyn(_ sszutils.DynamicSpecs) int {
	size := 4
	for cur := n; len(cur.Next) > 0; cur = &cur.Next[0] {
		size += 4
	}
	return size
}

func TestMarshalDepthBoundInMarshalWalker(t *testing.T) {
	root := selfSizedNode{}
	cur := &root
	for i := 0; i < 8; i++ {
		cur.Next = []selfSizedNode{{}}
		cur = &cur.Next[0]
	}
	ds := NewDynSsz(nil, WithMaxNestingDepth(3))
	if _, err := ds.MarshalSSZ(&root); err == nil || !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
		t.Fatalf("expected the nesting bound from the marshal walker, got: %v", err)
	}
}

func TestMarshalDepthBound(t *testing.T) {
	type depthNode struct {
		Next []depthNode `ssz-max:"1"`
	}
	root := depthNode{}
	cur := &root
	for i := 0; i < 8; i++ {
		cur.Next = []depthNode{{}}
		cur = &cur.Next[0]
	}
	ds := NewDynSsz(nil, WithMaxNestingDepth(3))
	if _, err := ds.MarshalSSZ(&root); err == nil || !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
		t.Fatalf("expected the nesting bound at marshal, got: %v", err)
	}
}

func TestUnmarshalReusesSliceWithinCapacity(t *testing.T) {
	type sliceReuse struct {
		L []uint64 `ssz-max:"16"`
	}
	ds := NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&sliceReuse{L: []uint64{1, 2, 3, 4}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	target := sliceReuse{L: append(make([]uint64, 0, 8), 99)}
	if err := ds.UnmarshalSSZ(&target, enc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(target.L) != 4 || cap(target.L) != 8 {
		t.Fatalf("slice not grown in place: len=%d cap=%d", len(target.L), cap(target.L))
	}
	for i, want := range []uint64{1, 2, 3, 4} {
		if target.L[i] != want {
			t.Fatalf("element %d = %d, want %d", i, target.L[i], want)
		}
	}
}

func TestMarshalSSZWriterGetTypeDescriptorError(t *testing.T) {
	ds := NewDynSsz(nil)

	var buf bytes.Buffer
	err := ds.MarshalSSZWriter(make(chan int), &buf)
	if err == nil {
		t.Fatal("expected error for unsupported type")
	}
}

type testSimpleContainer struct {
	Value uint32 `ssz-size:"4"`
}

func TestMarshalSSZWriterMarshalError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := testSimpleContainer{Value: 42}

	// Populate the type cache for non-pointer type, then corrupt SszType
	td, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(container), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	origType := td.SszType
	td.SszType = 255
	defer func() { td.SszType = origType }()

	var buf bytes.Buffer
	err = ds.MarshalSSZWriter(container, &buf)
	if err == nil {
		t.Fatal("expected error for corrupted type descriptor")
	}
}

// UnmarshalSSZReader tests

func TestUnmarshalSSZReaderDynamicDecoderError(t *testing.T) {
	ds := NewDynSsz(nil)
	dec := &testDynamicDecoder{Error: errors.New("decode error")}

	data := []byte{1, 2, 3, 4}
	err := ds.UnmarshalSSZReader(dec, bytes.NewReader(data), len(data))
	if err == nil || err.Error() != "decode error" {
		t.Fatalf("expected decode error, got: %v", err)
	}
}

func TestUnmarshalSSZReaderDynamicDecoderUnconsumed(t *testing.T) {
	ds := NewDynSsz(nil)
	dec := &testDynamicDecoder{ConsumeAll: false} // doesn't consume anything

	data := []byte{1, 2, 3, 4}
	err := ds.UnmarshalSSZReader(dec, bytes.NewReader(data), len(data))
	if err == nil || !strings.Contains(err.Error(), "did not consume full ssz range") {
		t.Fatalf("expected unconsumed error, got: %v", err)
	}
}

func TestUnmarshalSSZReaderDynamicDecoderSuccess(t *testing.T) {
	ds := NewDynSsz(nil)
	dec := &testDynamicDecoder{ConsumeAll: true}

	data := []byte{1, 2, 3, 4}
	err := ds.UnmarshalSSZReader(dec, bytes.NewReader(data), len(data))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUnmarshalSSZReaderGetTypeDescriptorError(t *testing.T) {
	ds := NewDynSsz(nil)

	target := make(chan int)
	data := []byte{1, 2, 3, 4}
	err := ds.UnmarshalSSZReader(&target, bytes.NewReader(data), len(data))
	if err == nil {
		t.Fatal("expected error for unsupported type")
	}
}

func TestUnmarshalSSZReaderNotPointer(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	container := testSimpleContainer{}
	data := []byte{0x2a, 0, 0, 0}
	err := ds.UnmarshalSSZReader(container, bytes.NewReader(data), len(data))
	if err == nil || !strings.Contains(err.Error(), "target must be a pointer") {
		t.Fatalf("expected 'target must be a pointer' error, got: %v", err)
	}
}

func TestUnmarshalSSZReaderNilPointer(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	var container *testSimpleContainer
	data := []byte{0x2a, 0, 0, 0}
	err := ds.UnmarshalSSZReader(container, bytes.NewReader(data), len(data))
	if err == nil || !strings.Contains(err.Error(), "target pointer must not be nil") {
		t.Fatalf("expected nil pointer error, got: %v", err)
	}
}

func TestUnmarshalSSZReaderReflectionUnconsumed(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	container := &testSimpleContainer{}
	// Provide extra bytes beyond the struct's 4-byte size
	data := []byte{0x2a, 0, 0, 0, 0xff, 0xff}
	err := ds.UnmarshalSSZReader(container, bytes.NewReader(data), len(data))
	if err == nil || !strings.Contains(err.Error(), "did not consume full ssz range") {
		t.Fatalf("expected unconsumed error, got: %v", err)
	}
}

func TestUnmarshalSSZReaderReflectionSuccess(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	container := &testSimpleContainer{}
	data := []byte{0x2a, 0, 0, 0}
	err := ds.UnmarshalSSZReader(container, bytes.NewReader(data), len(data))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if container.Value != 42 {
		t.Fatalf("expected 42, got %d", container.Value)
	}
}

func TestUnmarshalSSZReaderUnknownSize(t *testing.T) {
	type dynContainer struct {
		Value uint32
		List  []uint16 `ssz-max:"16"`
	}

	ds := NewDynSsz(nil, WithNoFastSsz())

	// A negative size reads the stream until EOF, so both fixed and dynamic
	// types must decode without a caller-supplied length.
	container := &testSimpleContainer{}
	err := ds.UnmarshalSSZReader(container, bytes.NewReader([]byte{0x2a, 0, 0, 0}), -1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if container.Value != 42 {
		t.Fatalf("expected 42, got %d", container.Value)
	}

	src := &dynContainer{Value: 7, List: []uint16{1, 2, 3}}
	data, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	decoded := &dynContainer{}
	err = ds.UnmarshalSSZReader(decoded, bytes.NewReader(data), -1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if decoded.Value != 7 || len(decoded.List) != 3 || decoded.List[2] != 3 {
		t.Fatalf("unexpected decode result: %+v", decoded)
	}

	// Trailing garbage still has to be rejected in unknown-size mode.
	err = ds.UnmarshalSSZReader(&testSimpleContainer{}, bytes.NewReader([]byte{0x2a, 0, 0, 0, 0xff}), -1)
	if err == nil {
		t.Fatal("expected error for trailing bytes in unknown-size mode")
	}

	// A read failure while draining the stream must surface as an error.
	err = ds.UnmarshalSSZReader(&testSimpleContainer{}, errorReader{errors.New("read boom")}, -1)
	if err == nil {
		t.Fatal("expected error when the reader fails in unknown-size mode")
	}
}

// errorReader always fails, exercising the io.ReadAll error path.
type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

// ValidateType tests

func TestValidateTypeSuccess(t *testing.T) {
	ds := NewDynSsz(nil)

	err := ds.ValidateType(reflect.TypeOf(testSimpleContainer{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateTypeFailure(t *testing.T) {
	ds := NewDynSsz(nil)

	err := ds.ValidateType(reflect.TypeOf(make(chan int)))
	if err == nil {
		t.Fatal("expected error for unsupported type")
	}
	if !strings.Contains(err.Error(), "type validation failed") {
		t.Fatalf("expected 'type validation failed' prefix, got: %v", err)
	}
}

// Verify the default LogCb option is set
func TestNewDynSszDefaultLogCbIsSet(t *testing.T) {
	ds := NewDynSsz(nil)
	if ds.options.LogCb == nil {
		t.Fatal("expected default LogCb to be set")
	}
	// Call it to ensure it doesn't panic
	ds.options.LogCb("test %s %d", "hello", 123)
}

// Verify nil specs defaults to empty map
func TestNewDynSszNilSpecs(t *testing.T) {
	ds := NewDynSsz(nil)
	if ds.specValues == nil {
		t.Fatal("expected non-nil specValues")
	}
}

func TestMarshalSSZWriterWriteError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	w := &errorWriter{err: fmt.Errorf("write failed")}
	err := ds.MarshalSSZWriter(container, w)
	if err == nil {
		t.Fatal("expected write error")
	}
}

func TestMarshalSSZWriterReusesEncoder(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	expected, err := ds.MarshalSSZ(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// A failed write must not leak into the calls that reuse its encoder.
	if err := ds.MarshalSSZWriter(container, &errorWriter{err: fmt.Errorf("write failed")}); err == nil {
		t.Fatal("expected write error")
	}
	for i := 0; i < 3; i++ {
		var buf bytes.Buffer
		if err := ds.MarshalSSZWriter(container, &buf); err != nil {
			t.Fatalf("call %d: unexpected error: %v", i, err)
		}
		if !bytes.Equal(buf.Bytes(), expected) {
			t.Fatalf("call %d: unexpected output: %x", i, buf.Bytes())
		}
	}
}

func TestEntryPointsReuseEncodersAndDecoders(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	expected, err := ds.MarshalSSZ(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Every call after the first takes the encoder or decoder the previous one
	// returned, in whatever state that call left it: a failed decode must not
	// leak into the next.
	for i := 0; i < 3; i++ {
		buf, err := ds.MarshalSSZTo(container, make([]byte, 0, 8))
		if err != nil || !bytes.Equal(buf, expected) {
			t.Fatalf("call %d: MarshalSSZTo = %x, %v", i, buf, err)
		}

		var fromBuffer testSimpleContainer
		if err := ds.UnmarshalSSZ(&fromBuffer, expected[:len(expected)-1]); err == nil {
			t.Fatalf("call %d: UnmarshalSSZ accepted a truncated input", i)
		}
		if err := ds.UnmarshalSSZ(&fromBuffer, expected); err != nil || fromBuffer != *container {
			t.Fatalf("call %d: UnmarshalSSZ = %+v, %v", i, fromBuffer, err)
		}

		var fromReader testSimpleContainer
		if err := ds.UnmarshalSSZReader(&fromReader, bytes.NewReader(expected[:len(expected)-1]), len(expected)); err == nil {
			t.Fatalf("call %d: UnmarshalSSZReader accepted a truncated input", i)
		}
		if err := ds.UnmarshalSSZReader(&fromReader, bytes.NewReader(expected), len(expected)); err != nil || fromReader != *container {
			t.Fatalf("call %d: UnmarshalSSZReader = %+v, %v", i, fromReader, err)
		}

		var fromStream testSimpleContainer
		if err := ds.UnmarshalSSZReader(&fromStream, bytes.NewReader(expected), -1); err != nil || fromStream != *container {
			t.Fatalf("call %d: UnmarshalSSZReader of unknown length = %+v, %v", i, fromStream, err)
		}
	}
}

type errorWriter struct {
	err error
}

func (w *errorWriter) Write(_ []byte) (int, error) {
	return 0, w.err
}

// global.go tests

func TestGetGlobalDynSszDoubleCheck(t *testing.T) {
	// Reset global state
	globalDynSsz.Store(nil)
	defer globalDynSsz.Store(nil)

	// Hold the lock, start a goroutine that will block on it,
	// then store a value so the double-check at line 28 finds it.
	globalMu.Lock()

	ready := make(chan struct{})
	done := make(chan *DynSsz, 1)
	go func() {
		// Signal that we've started (line 20 check will see nil)
		close(ready)
		// This will block on globalMu.Lock() at line 24
		done <- GetGlobalDynSsz()
	}()

	// Wait for goroutine to start, then yield to let it reach the lock
	<-ready
	for i := 0; i < 100; i++ {
		runtime.Gosched()
	}

	// Store a value while the goroutine is blocked on the lock.
	// When it acquires the lock, the double-check at line 28 will find it.
	preSet := NewDynSsz(nil)
	globalDynSsz.Store(preSet)
	globalMu.Unlock()

	result := <-done
	if result != preSet {
		t.Fatal("expected the pre-stored instance from double-check path")
	}
}

// specvals.go tests

func TestResolveSpecValueInvalidExpression(t *testing.T) {
	ds := NewDynSsz(nil)

	_, _, err := ds.ResolveSpecValue("!!!invalid[")
	if err == nil {
		t.Fatal("expected error for invalid expression")
	}
	if !strings.Contains(err.Error(), "unsupported dynamic spec expression") {
		t.Fatalf("expected parsing error, got: %v", err)
	}
}

func TestResolveSpecValueRoundsUp(t *testing.T) {
	// Use specs where the expression evaluates to a non-integer (e.g., 7/2 = 3.5)
	// to exercise the rounding-up branch
	specs := map[string]any{
		"A": float64(7),
		"B": float64(2),
	}
	ds := NewDynSsz(specs)

	resolved, value, err := ds.ResolveSpecValue("A / B")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resolved {
		t.Fatal("expected resolved=true")
	}
	// 7/2 = 3.5, uint64(3.5) = 3, but should round up to 4
	if value != 4 {
		t.Fatalf("expected 4 (rounded up from 3.5), got %d", value)
	}
}

// SizeSSZ overflow test

type testLargeContainer struct {
	Data []byte `ssz-size:"2147483648"` // MaxInt32 + 1
}

// SizeSSZ platform behavior for >MaxInt32 sizes is covered by
// TestSizeAboveMaxInt32 (accepted on 64-bit, rejected on 32-bit).

// skipUnless64Bit skips the test on platforms where int is 32 bits wide.
func skipUnless64Bit(t *testing.T) {
	t.Helper()
	if math.MaxInt <= math.MaxInt32 {
		t.Skip("requires a 64-bit platform")
	}
}

// The 2 GiB vector of testLargeContainer is within the SSZ size limit on a
// 64-bit host and past it on a 32-bit one, where the declaration is refused as
// it is parsed.
//
// skipUnless32Bit skips the test on platforms where int is wider than 32 bits.
func skipUnless32Bit(t *testing.T) {
	t.Helper()
	if math.MaxInt > math.MaxInt32 {
		t.Skip("overflow checks are only active on 32-bit platforms")
	}
}

func TestMarshalSSZLargeObjectOverflow(t *testing.T) {
	skipUnless32Bit(t)
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testLargeContainer{}

	_, err := ds.MarshalSSZ(container)
	if err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
		t.Fatalf("expected the SSZ size limit refusal, got: %v", err)
	}
}

func TestMarshalSSZToLargeObjectOverflow(t *testing.T) {
	skipUnless32Bit(t)
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testLargeContainer{}

	_, err := ds.MarshalSSZTo(container, nil)
	if err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
		t.Fatalf("expected the SSZ size limit refusal, got: %v", err)
	}
}

func TestMarshalSSZWriterLargeObjectOverflow(t *testing.T) {
	skipUnless32Bit(t)
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testLargeContainer{}

	var buf bytes.Buffer
	err := ds.MarshalSSZWriter(container, &buf)
	if err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
		t.Fatalf("expected the SSZ size limit refusal, got: %v", err)
	}
}

func TestUnmarshalSSZLargeObjectOverflow(t *testing.T) {
	skipUnless32Bit(t)
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testLargeContainer{}

	// The container's 2GB vector field exceeds what 32-bit int can address.
	// The exact error depends on which check triggers first (size vs data length).
	err := ds.UnmarshalSSZ(container, make([]byte, 100))
	if err == nil {
		t.Fatal("expected error for large object unmarshal on 32-bit")
	}
}

func TestUnmarshalSSZReaderLargeObjectOverflow(t *testing.T) {
	skipUnless32Bit(t)
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testLargeContainer{}

	data := make([]byte, 100)
	err := ds.UnmarshalSSZReader(container, bytes.NewReader(data), len(data))
	if err == nil {
		t.Fatal("expected error for large object unmarshal on 32-bit")
	}
}

func TestHashTreeRootLargeObjectOverflow(t *testing.T) {
	skipUnless32Bit(t)
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testLargeContainer{}

	_, err := ds.HashTreeRoot(container)
	if err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
		t.Fatalf("expected the SSZ size limit refusal, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Mock types for DynamicMarshaler / DynamicSizer / DynamicUnmarshaler / DynamicHashRoot
// ---------------------------------------------------------------------------

// testDynMarshaler implements DynamicMarshaler + DynamicSizer.
type testDynMarshaler struct {
	Data  []byte `ssz-max:"64"`
	Size  int
	Error error
}

func (t *testDynMarshaler) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	if t.Error != nil {
		return nil, t.Error
	}
	return append(buf, t.Data...), nil
}

func (t *testDynMarshaler) SizeSSZDyn(_ sszutils.DynamicSpecs) int {
	return t.Size
}

// testDynMarshalerNoSizer implements only DynamicMarshaler (no DynamicSizer).
type testDynMarshalerNoSizer struct {
	Data  []byte `ssz-max:"64"`
	Error error
}

func (t *testDynMarshalerNoSizer) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	if t.Error != nil {
		return nil, t.Error
	}
	return append(buf, t.Data...), nil
}

// testDynUnmarshaler implements DynamicUnmarshaler.
type testDynUnmarshaler struct {
	Error error
}

func (t *testDynUnmarshaler) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error {
	return t.Error
}

// testDynHashRoot implements DynamicHashRoot.
type testDynHashRoot struct {
	Error error
}

func (t *testDynHashRoot) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint8(0x42)
	return t.Error
}

// ---------------------------------------------------------------------------
// Mock types for DynamicView* interfaces
// ---------------------------------------------------------------------------

// testViewType is an empty struct used as the view descriptor.
type testViewType struct{}

// testDynViewAll implements all 6 DynamicView* interfaces.
type testDynViewAll struct {
	MarshalBuf []byte `ssz-max:"64"`
	Size       int
	Error      error
}

func (t *testDynViewAll) MarshalSSZDynView(view any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
		if t.Error != nil {
			return nil, t.Error
		}
		return append(buf, t.MarshalBuf...), nil
	}
}

func (t *testDynViewAll) MarshalSSZEncoderView(view any) func(sszutils.DynamicSpecs, sszutils.Encoder) error {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, enc sszutils.Encoder) error {
		if t.Error != nil {
			return t.Error
		}
		enc.EncodeBytes(t.MarshalBuf)
		return nil
	}
}

func (t *testDynViewAll) SizeSSZDynView(view any) func(sszutils.DynamicSpecs) int {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs) int {
		return t.Size
	}
}

func (t *testDynViewAll) UnmarshalSSZDynView(view any) func(sszutils.DynamicSpecs, []byte) error {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, _ []byte) error {
		return t.Error
	}
}

func (t *testDynViewAll) UnmarshalSSZDecoderView(view any) func(sszutils.DynamicSpecs, sszutils.Decoder) error {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, dec sszutils.Decoder) error {
		if t.Error != nil {
			return t.Error
		}
		// consume all bytes
		buf := make([]byte, dec.GetLength())
		_, _ = dec.DecodeBytes(buf)
		return nil
	}
}

func (t *testDynViewAll) HashTreeRootWithDynView(view any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
		hh.PutUint8(0x42)
		return t.Error
	}
}

// testDynViewNoSizer implements DynamicViewMarshaler but NOT DynamicViewSizer.
type testDynViewNoSizer struct {
	MarshalBuf []byte `ssz-max:"64"`
	Error      error
}

func (t *testDynViewNoSizer) MarshalSSZDynView(view any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
		if t.Error != nil {
			return nil, t.Error
		}
		return append(buf, t.MarshalBuf...), nil
	}
}

// testDynViewNilSizeFn implements DynamicViewMarshaler + DynamicViewSizer,
// but SizeSSZDynView returns nil.
type testDynViewNilSizeFn struct {
	MarshalBuf []byte `ssz-max:"64"`
	Error      error
}

func (t *testDynViewNilSizeFn) MarshalSSZDynView(view any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
		if t.Error != nil {
			return nil, t.Error
		}
		return append(buf, t.MarshalBuf...), nil
	}
}

func (t *testDynViewNilSizeFn) SizeSSZDynView(_ any) func(sszutils.DynamicSpecs) int {
	return nil
}

// ---------------------------------------------------------------------------
// A. Dynamic interface fast paths (no view)
// ---------------------------------------------------------------------------

// MarshalSSZ: DynamicMarshaler with DynamicSizer (lines 216-224)
func TestMarshalSSZDynMarshalerWithSizer(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynMarshaler{Data: []byte{0xAA, 0xBB}, Size: 2}

	data, err := ds.MarshalSSZ(m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0xAA, 0xBB}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

// MarshalSSZ: DynamicMarshaler without DynamicSizer (lines 221-223)
func TestMarshalSSZDynMarshalerNoSizer(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynMarshalerNoSizer{Data: []byte{0xCC}}

	data, err := ds.MarshalSSZ(m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0xCC}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

// MarshalSSZTo: DynamicMarshaler (lines 312-314)
func TestMarshalSSZToDynMarshaler(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynMarshaler{Data: []byte{0xDD, 0xEE}, Size: 2}

	buf := []byte{0x01}
	data, err := ds.MarshalSSZTo(m, buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0x01, 0xDD, 0xEE}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

// SizeSSZ: DynamicSizer (lines 484-486)
func TestSizeSSZDynSizer(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynMarshaler{Size: 42}

	size, err := ds.SizeSSZ(m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if size != 42 {
		t.Fatalf("expected 42, got %d", size)
	}
}

// UnmarshalSSZ: DynamicUnmarshaler (lines 555-557)
func TestUnmarshalSSZDynUnmarshaler(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynUnmarshaler{}

	err := ds.UnmarshalSSZ(m, []byte{1, 2, 3})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUnmarshalSSZDynUnmarshalerError(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynUnmarshaler{Error: errors.New("unmarshal fail")}

	err := ds.UnmarshalSSZ(m, []byte{1, 2, 3})
	if err == nil || err.Error() != "unmarshal fail" {
		t.Fatalf("expected 'unmarshal fail', got: %v", err)
	}
}

// HashTreeRootWith: DynamicHashRoot success + error (lines 831-836)
func TestHashTreeRootWithDynHashRootSuccess(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynHashRoot{}

	_, err := ds.HashTreeRoot(m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestHashTreeRootWithDynHashRootError(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynHashRoot{Error: errors.New("hash fail")}

	_, err := ds.HashTreeRoot(m)
	if err == nil || err.Error() != "hash fail" {
		t.Fatalf("expected 'hash fail', got: %v", err)
	}
}

// UnmarshalSSZ: non-pointer and nil pointer checks (lines 575-581)
func TestUnmarshalSSZNotPointer(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := testSimpleContainer{}

	err := ds.UnmarshalSSZ(container, []byte{0x2a, 0, 0, 0})
	if err == nil || !strings.Contains(err.Error(), "target must be a pointer") {
		t.Fatalf("expected 'target must be a pointer', got: %v", err)
	}
}

func TestUnmarshalSSZNilPointer(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	var container *testSimpleContainer

	err := ds.UnmarshalSSZ(container, []byte{0x2a, 0, 0, 0})
	if err == nil || !strings.Contains(err.Error(), "target pointer must not be nil") {
		t.Fatalf("expected 'target pointer must not be nil', got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// B. View descriptor paths (DynamicView* interfaces)
// ---------------------------------------------------------------------------

// resolveSchemaType: pointer view + value runtime (line 162-163)
func TestResolveSchemaTypePointerViewValueRuntime(t *testing.T) {
	ds := NewDynSsz(nil)
	runtimeType := reflect.TypeOf(testSimpleContainer{})
	cfg := &callConfig{viewDescriptor: &testViewType{}}

	schemaType := ds.resolveSchemaType(runtimeType, cfg)
	// viewDescriptor is *testViewType, runtimeType is value -> strip pointer
	if schemaType.Kind() == reflect.Ptr {
		t.Fatal("expected non-pointer schema type for value runtime type")
	}
	if schemaType.Name() != "testViewType" {
		t.Fatalf("expected testViewType, got %s", schemaType.Name())
	}
}

// resolveSchemaType: value view + pointer runtime (line 164-166)
func TestResolveSchemaTypeValueViewPointerRuntime(t *testing.T) {
	ds := NewDynSsz(nil)
	runtimeType := reflect.TypeOf(&testSimpleContainer{})
	cfg := &callConfig{viewDescriptor: testViewType{}}

	schemaType := ds.resolveSchemaType(runtimeType, cfg)
	// viewDescriptor is testViewType (value), runtimeType is pointer -> wrap in pointer
	if schemaType.Kind() != reflect.Ptr {
		t.Fatal("expected pointer schema type for pointer runtime type")
	}
	if schemaType.Elem().Name() != "testViewType" {
		t.Fatalf("expected *testViewType, got %s", schemaType)
	}
}

// MarshalSSZ: DynamicViewMarshaler with DynamicViewSizer (lines 226-240)
func TestMarshalSSZViewMarshalerWithSizer(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{MarshalBuf: []byte{0x11, 0x22}, Size: 2}

	data, err := ds.MarshalSSZ(m, WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0x11, 0x22}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

// MarshalSSZ: DynamicViewMarshaler without DynamicViewSizer (lines 236-238)
func TestMarshalSSZViewMarshalerNoSizer(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewNoSizer{MarshalBuf: []byte{0x33}}

	data, err := ds.MarshalSSZ(m, WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0x33}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

// MarshalSSZ: DynamicViewMarshaler + DynamicViewSizer but sizeFn returns nil (lines 234-235)
func TestMarshalSSZViewMarshalerNilSizeFn(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewNilSizeFn{MarshalBuf: []byte{0x44}}

	data, err := ds.MarshalSSZ(m, WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0x44}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

// MarshalSSZTo: DynamicViewMarshaler (lines 316-319)
func TestMarshalSSZToViewMarshaler(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{MarshalBuf: []byte{0x55, 0x66}, Size: 2}

	buf := []byte{0x01}
	data, err := ds.MarshalSSZTo(m, buf, WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0x01, 0x55, 0x66}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

// MarshalSSZWriter: DynamicViewEncoder (flush + write error) (lines 413-421)
func TestMarshalSSZWriterViewEncoderSuccess(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{MarshalBuf: []byte{0x77, 0x88}}

	var buf bytes.Buffer
	err := ds.MarshalSSZWriter(m, &buf, WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), []byte{0x77, 0x88}) {
		t.Fatalf("unexpected output: %x", buf.Bytes())
	}
}

func TestMarshalSSZWriterViewEncoderError(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{Error: errors.New("enc view fail")}

	var buf bytes.Buffer
	err := ds.MarshalSSZWriter(m, &buf, WithViewDescriptor(&testViewType{}))
	if err == nil || err.Error() != "enc view fail" {
		t.Fatalf("expected 'enc view fail', got: %v", err)
	}
}

func TestMarshalSSZWriterViewEncoderWriteError(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{MarshalBuf: []byte{0x77, 0x88}}

	w := &errorWriter{err: fmt.Errorf("view write failed")}
	err := ds.MarshalSSZWriter(m, w, WithViewDescriptor(&testViewType{}))
	if err == nil || !strings.Contains(err.Error(), "view write failed") {
		t.Fatalf("expected 'view write failed', got: %v", err)
	}
}

// SizeSSZ: DynamicViewSizer (lines 487-491)
func TestSizeSSZViewSizer(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{Size: 99}

	size, err := ds.SizeSSZ(m, WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if size != 99 {
		t.Fatalf("expected 99, got %d", size)
	}
}

// UnmarshalSSZ: DynamicViewUnmarshaler (lines 558-561)
func TestUnmarshalSSZViewUnmarshaler(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{}

	err := ds.UnmarshalSSZ(m, []byte{1, 2}, WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUnmarshalSSZViewUnmarshalerError(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{Error: errors.New("view unmarshal fail")}

	err := ds.UnmarshalSSZ(m, []byte{1, 2}, WithViewDescriptor(&testViewType{}))
	if err == nil || err.Error() != "view unmarshal fail" {
		t.Fatalf("expected 'view unmarshal fail', got: %v", err)
	}
}

// UnmarshalSSZReader: DynamicViewDecoder (success, error, unconsumed) (lines 683-695)
func TestUnmarshalSSZReaderViewDecoderSuccess(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{}

	data := []byte{1, 2, 3, 4}
	err := ds.UnmarshalSSZReader(m, bytes.NewReader(data), len(data),
		WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUnmarshalSSZReaderViewDecoderError(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{Error: errors.New("view dec fail")}

	data := []byte{1, 2, 3, 4}
	err := ds.UnmarshalSSZReader(m, bytes.NewReader(data), len(data),
		WithViewDescriptor(&testViewType{}))
	if err == nil || err.Error() != "view dec fail" {
		t.Fatalf("expected 'view dec fail', got: %v", err)
	}
}

// testDynViewDecoderNoConsume implements only DynamicViewDecoder that doesn't consume bytes.
type testDynViewDecoderNoConsume struct{}

func (t *testDynViewDecoderNoConsume) UnmarshalSSZDecoderView(view any) func(sszutils.DynamicSpecs, sszutils.Decoder) error {
	if _, ok := view.(*testViewType); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
		return nil // doesn't consume any bytes
	}
}

func TestUnmarshalSSZReaderViewDecoderUnconsumed(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewDecoderNoConsume{}

	data := []byte{1, 2, 3, 4}
	err := ds.UnmarshalSSZReader(m, bytes.NewReader(data), len(data),
		WithViewDescriptor(&testViewType{}))
	if err == nil || !strings.Contains(err.Error(), "did not consume full ssz range") {
		t.Fatalf("expected unconsumed error, got: %v", err)
	}
}

// HashTreeRootWith: DynamicViewHashRoot (lines 838-844)
func TestHashTreeRootWithViewHashRootSuccess(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{}

	_, err := ds.HashTreeRoot(m, WithViewDescriptor(&testViewType{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestHashTreeRootWithViewHashRootError(t *testing.T) {
	ds := NewDynSsz(nil)
	m := &testDynViewAll{Error: errors.New("view hash fail")}

	_, err := ds.HashTreeRoot(m, WithViewDescriptor(&testViewType{}))
	if err == nil || err.Error() != "view hash fail" {
		t.Fatalf("expected 'view hash fail', got: %v", err)
	}
}

// HashTreeRoot: pool selection (NoFastHash true/false paths) (lines 773-787)
func TestHashTreeRootNoFastHashFalse(t *testing.T) {
	ds := NewDynSsz(nil) // NoFastHash defaults to false => FastHasherPool
	m := &testDynHashRoot{}

	_, err := ds.HashTreeRoot(m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestHashTreeRootNoFastHashTrue(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastHash()) // => DefaultHasherPool
	m := &testDynHashRoot{}

	_, err := ds.HashTreeRoot(m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// C. Other uncovered paths
// ---------------------------------------------------------------------------

// MarshalSSZ reflection path: GetTypeDescriptorWithSchema error (line 251)
func TestMarshalSSZGetTypeDescriptorError(t *testing.T) {
	ds := NewDynSsz(nil)

	_, err := ds.MarshalSSZ(make(chan int))
	if err == nil {
		t.Fatal("expected error for unsupported type")
	}
}

// MarshalSSZ reflection path: marshal error after successful SizeSSZ (line 269)
// SizeSSZ computes size from the descriptor's Len, but marshalVector rejects
// slices longer than Len.
type testOversizedVec struct {
	Data []uint32 `ssz-size:"2"`
}

func TestMarshalSSZMarshalErrorAfterSize(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testOversizedVec{Data: []uint32{1, 2, 3}} // 3 > ssz-size 2

	_, err := ds.MarshalSSZ(container)
	if err == nil {
		t.Fatal("expected error for oversized vector")
	}
}

// MarshalSSZTo reflection path (lines 322-341)
func TestMarshalSSZToReflectionSuccess(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	buf := make([]byte, 0, 64)
	data, err := ds.MarshalSSZTo(container, buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0x2a, 0, 0, 0}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

func TestMarshalSSZToGetTypeDescriptorError(t *testing.T) {
	ds := NewDynSsz(nil)

	_, err := ds.MarshalSSZTo(make(chan int), nil)
	if err == nil {
		t.Fatal("expected error for unsupported type")
	}
}

func TestMarshalSSZToReflectionMarshalError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	td, err := ds.typeCache.GetTypeDescriptor(
		reflect.TypeOf(container), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	origType := td.SszType
	td.SszType = 255
	defer func() { td.SszType = origType }()

	_, err = ds.MarshalSSZTo(container, nil)
	if err == nil {
		t.Fatal("expected error for corrupted type descriptor")
	}
}

// GetTree (lines 918-925)
func TestGetTreeSuccess(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	node, err := ds.GetTree(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if node == nil {
		t.Fatal("expected non-nil tree node")
	}
}

func TestGetTreeError(t *testing.T) {
	ds := NewDynSsz(nil)

	_, err := ds.GetTree(make(chan int))
	if err == nil {
		t.Fatal("expected error for unsupported type")
	}
}

// GetTree returns a finalized tree: the root value is already cached and
// matches HashTreeRoot.
func TestGetTreeFinalized(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	node, err := ds.GetTree(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	rootValue := node.Value()
	if rootValue == nil {
		t.Fatal("expected cached root value on tree returned by GetTree")
	}

	root, err := ds.HashTreeRoot(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(rootValue, root[:]) {
		t.Fatalf("tree root value = %x, want %x", rootValue, root)
	}
}

// global.go: first-time initialization (lines 32-35)
func TestGetGlobalDynSszFirstInit(t *testing.T) {
	// Reset global state to force the first-time init path
	globalDynSsz.Store(nil)
	defer globalDynSsz.Store(nil)

	ds := GetGlobalDynSsz()
	if ds == nil {
		t.Fatal("expected non-nil DynSsz from first init")
	}
}

// options.go: applyCallOptions with actual options (lines 97-99)
func TestApplyCallOptionsWithOptions(t *testing.T) {
	view := &testViewType{}
	cfg := applyCallOptions([]CallOption{WithViewDescriptor(view)})

	if cfg.viewDescriptor != view {
		t.Fatal("expected view descriptor to be set")
	}
}

// options.go: WithViewDescriptor (lines 135-138)
func TestWithViewDescriptor(t *testing.T) {
	view := &testViewType{}
	opt := WithViewDescriptor(view)

	cfg := &callConfig{}
	opt(cfg)

	if cfg.viewDescriptor != view {
		t.Fatal("expected view descriptor to be set")
	}
}

// specvals.go: cache hit path (lines 28-30)
func TestResolveSpecValueCacheHit(t *testing.T) {
	specs := map[string]any{
		"A": float64(10),
	}
	ds := NewDynSsz(specs)

	// First call: populates cache
	resolved1, value1, err1 := ds.ResolveSpecValue("A")
	if err1 != nil {
		t.Fatalf("unexpected error on first call: %v", err1)
	}
	if !resolved1 || value1 != 10 {
		t.Fatalf("expected (true, 10), got (%v, %d)", resolved1, value1)
	}

	// Second call: should hit cache (lines 28-30)
	resolved2, value2, err2 := ds.ResolveSpecValue("A")
	if err2 != nil {
		t.Fatalf("unexpected error on cache hit: %v", err2)
	}
	if !resolved2 || value2 != 10 {
		t.Fatalf("expected (true, 10) from cache, got (%v, %d)", resolved2, value2)
	}
}

// MarshalSSZ reflection path: successful full flow (lines 255-278)
func TestMarshalSSZReflectionSuccess(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	data, err := ds.MarshalSSZ(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, []byte{0x2a, 0, 0, 0}) {
		t.Fatalf("unexpected output: %x", data)
	}
}

// SizeSSZ view fallthrough: GetTypeDescriptorWithSchema error
// when view descriptor is set but DynamicViewSizer returns nil,
// causing fallthrough to reflection path with incompatible schema type.
func TestSizeSSZViewFallthroughDescriptorError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	// Use an incompatible view descriptor that doesn't implement
	// DynamicViewSizer, causing fallthrough to reflection with a
	// schema type that can't be resolved.
	_, err := ds.SizeSSZ(container, WithViewDescriptor(make(chan int)))
	if err == nil {
		t.Fatal("expected error for incompatible view descriptor")
	}
}

// UnmarshalSSZ view fallthrough: GetTypeDescriptorWithSchema error
func TestUnmarshalSSZViewFallthroughDescriptorError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{}

	_, err := ds.MarshalSSZ(container)
	if err != nil {
		t.Fatalf("unexpected error marshalling: %v", err)
	}

	err = ds.UnmarshalSSZ(container, []byte{0x2a, 0, 0, 0},
		WithViewDescriptor(make(chan int)))
	if err == nil {
		t.Fatal("expected error for incompatible view descriptor")
	}
}

// SizeSSZ reflection path: ctx.SizeSSZ error (line 508)
func TestSizeSSZReflectionError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{}

	td, err := ds.typeCache.GetTypeDescriptor(
		reflect.TypeOf(container), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	origType := td.SszType
	td.SszType = 255
	defer func() { td.SszType = origType }()

	_, err = ds.SizeSSZ(container)
	if err == nil {
		t.Fatal("expected error for corrupted type descriptor")
	}
}

// SizeSSZ reflection path: successful path (line 516)
func TestSizeSSZReflectionSuccess(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{Value: 42}

	size, err := ds.SizeSSZ(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if size != 4 {
		t.Fatalf("expected 4, got %d", size)
	}
}

// UnmarshalSSZ reflection path: ctx.UnmarshalSSZ error (line 589)
func TestUnmarshalSSZReflectionError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{}

	// Provide too few bytes so that the reflection unmarshal fails
	err := ds.UnmarshalSSZ(container, []byte{0x01})
	if err == nil {
		t.Fatal("expected error for short data")
	}
}

// UnmarshalSSZReader reflection path: ctx.UnmarshalSSZ error (line 721)
func TestUnmarshalSSZReaderReflectionError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{}

	// Provide too few bytes so that the reflection unmarshal fails
	data := []byte{0x01}
	err := ds.UnmarshalSSZReader(container, bytes.NewReader(data), len(data))
	if err == nil {
		t.Fatal("expected error for short data")
	}
}

// HashTreeRootWith reflection path: ctx.HashTreeRoot error (line 862)
func TestHashTreeRootWithReflectionError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	container := &testSimpleContainer{}

	td, err := ds.typeCache.GetTypeDescriptor(
		reflect.TypeOf(container), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	origType := td.SszType
	td.SszType = 255
	defer func() { td.SszType = origType }()

	_, err = ds.HashTreeRoot(container)
	if err == nil {
		t.Fatal("expected error for corrupted type descriptor")
	}
}

// foreignHasher stands in for a foreign concrete hasher (e.g. fastssz's
// *ssz.Hasher) that dynssz cannot supply to a HashTreeRootWith method.
type foreignHasher struct{}

// foreignHasherLeaf mimics standard fastssz sszgen output: it implements the type-safe
// HashTreeRoot() plus a HashTreeRootWith(hh *ConcreteForeignHasher) error whose
// parameter is a concrete foreign hasher type.
type foreignHasherLeaf struct {
	V uint64
}

func (l *foreignHasherLeaf) HashTreeRoot() ([32]byte, error) {
	var root [32]byte
	root[0] = 0xAB
	root[31] = 0xCD
	return root, nil
}

func (l *foreignHasherLeaf) HashTreeRootWith(_ *foreignHasher) error { return nil }

type foreignHasherContainer struct {
	Leaf foreignHasherLeaf
}

// HashTreeRoot must not panic for a nested type whose HashTreeRootWith takes a
// concrete foreign hasher; it falls back to the type-safe HashTreeRoot().
func TestHashTreeRootForeignHasherParamFallback(t *testing.T) {
	ds := NewDynSsz(nil)

	root, err := ds.HashTreeRoot(&foreignHasherContainer{Leaf: foreignHasherLeaf{V: 42}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The single-field container root equals the leaf's own HashTreeRoot(),
	// proving the type-safe fallback was used instead of the foreign method.
	var want [32]byte
	want[0] = 0xAB
	want[31] = 0xCD
	if root != want {
		t.Fatalf("root = %x; want %x (fastssz HashTreeRoot fallback)", root, want)
	}
}

// --- Bitlist marshal/HTR fixes (empty, nested, missing terminator) ---

func TestEmptyBitlistMarshalDoesNotPanic(t *testing.T) {
	type T struct {
		X []byte `ssz-type:"bitlist" ssz-max:"16"`
	}

	ds := NewDynSsz(nil)

	cases := map[string][]byte{
		"nil":         nil,
		"emptyNonNil": {},
	}

	want := []byte{0x04, 0x00, 0x00, 0x00, 0x01}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			enc, err := ds.MarshalSSZ(&T{X: in})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !bytes.Equal(enc, want) {
				t.Fatalf("unexpected encoding: got %x want %x", enc, want)
			}
		})
	}
}

func TestEmptyProgressiveBitlistMarshalDoesNotPanic(t *testing.T) {
	type T struct {
		X []byte `ssz-type:"progressive-bitlist" ssz-max:"16"`
	}

	ds := NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&T{X: nil})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []byte{0x04, 0x00, 0x00, 0x00, 0x01}
	if !bytes.Equal(enc, want) {
		t.Fatalf("unexpected encoding: got %x want %x", enc, want)
	}
}

func TestNilBitlistNestedInContainer(t *testing.T) {
	type T struct {
		Pre uint32
		X   []byte `ssz-type:"bitlist" ssz-max:"16"`
		Pst uint64
	}

	ds := NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&T{Pre: 1, Pst: 2})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var dst T
	if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
		t.Fatalf("roundtrip unmarshal failed: %v", err)
	}
	if dst.Pre != 1 || dst.Pst != 2 {
		t.Fatalf("roundtrip mismatch: %+v", dst)
	}
}

func TestNilBitlistInListOfStructs(t *testing.T) {
	type Inner struct {
		X []byte `ssz-type:"progressive-bitlist" ssz-max:"16"`
	}
	type Outer struct {
		Inner []*Inner `ssz-max:"4"`
	}

	ds := NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&Outer{Inner: []*Inner{{X: nil}, {X: nil}}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var dst Outer
	if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
		t.Fatalf("roundtrip unmarshal failed: %v", err)
	}
	if len(dst.Inner) != 2 {
		t.Fatalf("expected 2 inner items, got %d", len(dst.Inner))
	}
}

func TestNilBitlistStreamMatchesBuffer(t *testing.T) {
	type T struct {
		X []byte `ssz-type:"bitlist" ssz-max:"16"`
	}

	ds := NewDynSsz(nil)
	bufEnc, err := ds.MarshalSSZ(&T{X: nil})
	if err != nil {
		t.Fatalf("buffer marshal failed: %v", err)
	}

	var sb bytes.Buffer
	if err := ds.MarshalSSZWriter(&T{X: nil}, &sb); err != nil {
		t.Fatalf("stream marshal failed: %v", err)
	}

	if !bytes.Equal(bufEnc, sb.Bytes()) {
		t.Fatalf("stream/buffer mismatch: buffer=%x stream=%x", bufEnc, sb.Bytes())
	}
}

func TestNilBitlistHTRAndMarshalAgree(t *testing.T) {
	type T struct {
		X []byte `ssz-type:"bitlist" ssz-max:"16"`
	}

	ds := NewDynSsz(nil)

	if _, err := ds.MarshalSSZ(&T{X: nil}); err != nil {
		t.Fatalf("marshal of nil bitlist failed: %v", err)
	}

	r1, err := ds.HashTreeRoot(&T{X: nil})
	if err != nil {
		t.Fatalf("HTR of nil bitlist failed: %v", err)
	}
	r2, err := ds.HashTreeRoot(&T{X: []byte{0x01}})
	if err != nil {
		t.Fatalf("HTR of empty bitlist failed: %v", err)
	}
	if r1 != r2 {
		t.Fatalf("nil and empty bitlist should hash equally: %x != %x", r1, r2)
	}
}

func TestBitlistMissingTerminatorHTRRejected(t *testing.T) {
	type T struct {
		X []byte `ssz-type:"bitlist" ssz-max:"32"`
	}

	ds := NewDynSsz(nil)
	src := &T{X: []byte{0xff, 0x00}} // last byte 0x00 => no terminator

	if _, err := ds.MarshalSSZ(src); err == nil {
		t.Fatalf("marshal should reject a non-terminated bitlist")
	}

	if _, err := ds.HashTreeRoot(src); err == nil {
		t.Fatalf("HTR should reject a non-terminated bitlist")
	} else if !errors.Is(err, sszutils.ErrInvalidValueRange) {
		t.Fatalf("expected ErrInvalidValueRange, got %v", err)
	}
}

// --- Byte-aligned bitvector followed by another field must round-trip ---

func TestBitvectorByteAlignedRoundtrip(t *testing.T) {
	ds := NewDynSsz(nil)

	t.Run("bitsize8", func(t *testing.T) {
		type T struct {
			BV    []byte `ssz-type:"bitvector" ssz-bitsize:"8"`
			After uint64
		}
		src := &T{BV: []byte{0xff}, After: 1}
		enc, err := ds.MarshalSSZ(src)
		if err != nil {
			t.Fatalf("marshal failed: %v", err)
		}
		var dst T
		if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		if !bytes.Equal(dst.BV, src.BV) || dst.After != src.After {
			t.Fatalf("roundtrip mismatch: %+v", dst)
		}
	})

	t.Run("bitsize16", func(t *testing.T) {
		type T struct {
			BV    []byte `ssz-type:"bitvector" ssz-bitsize:"16"`
			After uint64
		}
		src := &T{BV: []byte{0xff, 0xff}, After: 1}
		enc, err := ds.MarshalSSZ(src)
		if err != nil {
			t.Fatalf("marshal failed: %v", err)
		}
		var dst T
		if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		if !bytes.Equal(dst.BV, src.BV) || dst.After != src.After {
			t.Fatalf("roundtrip mismatch: %+v", dst)
		}
	})

	t.Run("bitsize32", func(t *testing.T) {
		type T struct {
			BV    []byte `ssz-type:"bitvector" ssz-bitsize:"32"`
			After uint64
		}
		src := &T{BV: []byte{0xff, 0xff, 0xff, 0xff}, After: 1}
		enc, err := ds.MarshalSSZ(src)
		if err != nil {
			t.Fatalf("marshal failed: %v", err)
		}
		var dst T
		if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		if !bytes.Equal(dst.BV, src.BV) || dst.After != src.After {
			t.Fatalf("roundtrip mismatch: %+v", dst)
		}
	})

	t.Run("bitsize12_paddingStillChecked", func(t *testing.T) {
		// 12 bits => 2 bytes; the top 4 bits of the 2nd byte are padding and must be 0.
		type T struct {
			BV    []byte `ssz-type:"bitvector" ssz-bitsize:"12"`
			After uint64
		}
		good := []byte{0xff, 0x0f, 0, 0, 0, 0, 0, 0, 0, 0} // padding bits zero
		var dst T
		if err := ds.UnmarshalSSZ(&dst, good); err != nil {
			t.Fatalf("valid 12-bit bitvector should decode: %v", err)
		}
		bad := []byte{0xff, 0xff, 0, 0, 0, 0, 0, 0, 0, 0} // padding bits set
		if err := ds.UnmarshalSSZ(&T{}, bad); err == nil {
			t.Fatalf("expected padding error for non-zero padding bits")
		}
	})
}

// --- Recursion: bounded (through a list) is legal; static is rejected ---

type recursiveType struct {
	Val      uint32
	Children []*recursiveType `ssz-max:"4"`
}

// Mutually recursive types where spec-dependence (dynssz-size) lives only on one
// side. The Has* flags must still propagate correctly around the cycle so both
// types size and hash correctly.
type mutRecA struct {
	Bs []*mutRecB `ssz-max:"4"`
}

type mutRecB struct {
	Tag []byte     `ssz-size:"2" dynssz-size:"TAGLEN"`
	As  []*mutRecA `ssz-max:"4"`
}

func TestMutualListRecursionRoundTrips(t *testing.T) {
	ds := NewDynSsz(map[string]any{"TAGLEN": uint64(3)}, WithNoFastSsz())

	src := &mutRecA{
		Bs: []*mutRecB{
			{Tag: []byte{1, 2, 3}},
			{Tag: []byte{4, 5, 6}, As: []*mutRecA{{Bs: []*mutRecB{{Tag: []byte{7, 8, 9}}}}}},
		},
	}

	buf, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var dst mutRecA
	if err = ds.UnmarshalSSZ(&dst, buf); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	buf2, err := ds.MarshalSSZ(&dst)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if !bytes.Equal(buf, buf2) {
		t.Fatalf("round-trip mismatch:\n first=%x\n second=%x", buf, buf2)
	}
	if _, err := ds.HashTreeRoot(src); err != nil {
		t.Fatalf("hash tree root: %v", err)
	}
}

// A container recursive through a bounded list is a legal, finite SSZ type: the
// list is offset-encoded and terminates at runtime, so it must marshal,
// unmarshal and hash round-trip under reflection.
func TestListRecursiveTypeRoundTrips(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	src := &recursiveType{
		Val: 1,
		Children: []*recursiveType{
			{Val: 2},
			{Val: 3, Children: []*recursiveType{{Val: 4}}},
		},
	}

	buf, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var dst recursiveType
	if err = ds.UnmarshalSSZ(&dst, buf); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Byte-identical re-marshal proves the tree decoded correctly (avoids a
	// nil-vs-empty-slice DeepEqual mismatch on leaf nodes).
	buf2, err := ds.MarshalSSZ(&dst)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if !bytes.Equal(buf, buf2) {
		t.Fatalf("round-trip mismatch:\n first=%x\n second=%x", buf, buf2)
	}

	if _, err := ds.HashTreeRoot(src); err != nil {
		t.Fatalf("hash tree root: %v", err)
	}
}

// Recursion that does not cross a variable-length collection has infinite static
// size and cannot be instantiated, so it must stay rejected.
func TestStaticRecursiveTypeRejected(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	t.Run("pointer", func(t *testing.T) {
		type ptrRecursive struct {
			V    uint64
			Next *ptrRecursive
		}
		_, err := ds.MarshalSSZ(&ptrRecursive{})
		if err == nil || !errors.Is(err, sszutils.ErrUnsupportedType) {
			t.Fatalf("expected ErrUnsupportedType, got %v", err)
		}
	})

	t.Run("vector", func(t *testing.T) {
		type vecRecursive struct {
			V   uint64
			Vec [2]*vecRecursive
		}
		_, err := ds.MarshalSSZ(&vecRecursive{})
		if err == nil || !errors.Is(err, sszutils.ErrUnsupportedType) {
			t.Fatalf("expected ErrUnsupportedType, got %v", err)
		}
	})
}

// A recursive type carrying a spec-dependent field must still round-trip when
// that field is declared AFTER the recursive list — the order where the
// in-progress element descriptor is most incomplete when the list build reads
// it. Correctness holds because the container uses a 4-byte offset for the
// dynamic list (never the element's static size) and drives element encoding
// from the fully back-patched element descriptor at runtime.
func TestSpecDependentListRecursionRoundTrips(t *testing.T) {
	type node struct {
		Children []*node `ssz-max:"4"`
		Tag      []byte  `ssz-size:"2" dynssz-size:"TAGLEN"` // spec-sized vector after the list
	}
	ds := NewDynSsz(map[string]any{"TAGLEN": uint64(3)}, WithNoFastSsz())

	src := &node{
		Tag: []byte{1, 2, 3},
		Children: []*node{
			{Tag: []byte{4, 5, 6}},
			{Tag: []byte{7, 8, 9}, Children: []*node{{Tag: []byte{10, 11, 12}}}},
		},
	}

	buf, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var dst node
	if err = ds.UnmarshalSSZ(&dst, buf); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	buf2, err := ds.MarshalSSZ(&dst)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if !bytes.Equal(buf, buf2) {
		t.Fatalf("round-trip mismatch:\n first=%x\n second=%x", buf, buf2)
	}
	if _, err := ds.HashTreeRoot(src); err != nil {
		t.Fatalf("hash tree root: %v", err)
	}
}

// Cycle types where the loop closes through a container field (F3 *cycleA)
// rather than a list element. The container reading the in-progress cycle head
// must lay F3 out as a dynamic (offset) field, and the spec-dependent max on
// B.F2 must propagate to every cycle member including C, which completes its
// build before the head does.
type cycleA struct {
	F1 []cycleB `ssz-max:"4"`
}

type cycleB struct {
	F2 []cycleC `ssz-max:"4" dynssz-max:"CYCLE_MAX"`
}

type cycleC struct {
	F3 *cycleA
}

func TestContainerClosedRecursionRoundTrips(t *testing.T) {
	ds := NewDynSsz(map[string]any{"CYCLE_MAX": uint64(8)}, WithNoFastSsz())

	src := &cycleA{
		F1: []cycleB{
			{F2: []cycleC{
				{F3: nil},
				{F3: &cycleA{F1: []cycleB{{F2: []cycleC{{F3: nil}}}}}},
			}},
		},
	}

	buf, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var dst cycleA
	if err = ds.UnmarshalSSZ(&dst, buf); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	buf2, err := ds.MarshalSSZ(&dst)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if !bytes.Equal(buf, buf2) {
		t.Fatalf("round-trip mismatch:\n first=%x\n second=%x", buf, buf2)
	}
	if _, err = ds.HashTreeRoot(src); err != nil {
		t.Fatalf("hash tree root: %v", err)
	}

	// The C descriptor completed before the cycle head; its layout and flags
	// must nonetheless reflect the finished graph.
	descC, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(cycleC{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	if descC.SszTypeFlags&ssztypes.SszTypeFlagHasDynamicMax == 0 {
		t.Error("cycleC descriptor is missing the dynamic-max flag from its subtree")
	}
	if descC.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		t.Error("cycleC descriptor should be dynamic (contains a dynamic pointer field)")
	}
	if descC.ContainerDesc == nil || len(descC.ContainerDesc.DynFields) != 1 {
		t.Errorf("cycleC should have exactly 1 dynamic field, got %+v", descC.ContainerDesc)
	}
}

// The descriptor graph must come out identical no matter which type of the
// cycle is built first: entering through the value type makes the list key the
// cycle head, entering through the pointer makes the container the head.
func TestRecursionEntryOrderIndependence(t *testing.T) {
	src := &recursiveType{
		Val: 1,
		Children: []*recursiveType{
			{Val: 2},
			{Val: 3, Children: []*recursiveType{{Val: 4}}},
		},
	}

	// Pointer-entry reference bytes.
	dsPtr := NewDynSsz(nil, WithNoFastSsz())
	want, err := dsPtr.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("pointer-entry marshal: %v", err)
	}

	// Value-entry: prime the cache through the value type first.
	dsVal := NewDynSsz(nil, WithNoFastSsz())
	if _, err = dsVal.typeCache.GetTypeDescriptor(reflect.TypeOf(recursiveType{}), nil, nil, nil); err != nil {
		t.Fatalf("value-entry descriptor: %v", err)
	}
	got, err := dsVal.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("value-entry marshal: %v", err)
	}
	if !bytes.Equal(want, got) {
		t.Fatalf("entry-order dependent encoding:\n pointer=%x\n value  =%x", want, got)
	}

	var dst recursiveType
	if err = dsVal.UnmarshalSSZ(&dst, got); err != nil {
		t.Fatalf("value-entry unmarshal: %v", err)
	}
	rootPtr, err := dsPtr.HashTreeRoot(src)
	if err != nil {
		t.Fatalf("pointer-entry root: %v", err)
	}
	rootVal, err := dsVal.HashTreeRoot(src)
	if err != nil {
		t.Fatalf("value-entry root: %v", err)
	}
	if rootPtr != rootVal {
		t.Fatalf("entry-order dependent root: %x != %x", rootPtr, rootVal)
	}
}

// Cycle types where a member implements the fastssz hasher interface. Its
// subtree carries a spec-dependent max, so delegation to the (preset-baking)
// fastssz method must be suppressed once the graph is complete.
type fhCycleA struct {
	F1 []fhCycleB `ssz-max:"4"`
}

type fhCycleB struct {
	F2 []fhCycleC `ssz-max:"4" dynssz-max:"FH_MAX"`
}

type fhCycleC struct {
	F3 *fhCycleA
}

// HashTreeRoot returns a sentinel root; it must never be used for this type
// because its subtree depends on a runtime spec value.
func (c *fhCycleC) HashTreeRoot() ([32]byte, error) {
	return [32]byte{0xde, 0xad, 0xbe, 0xef}, nil
}

func TestRecursionSuppressesFastsszDelegation(t *testing.T) {
	specs := map[string]any{"FH_MAX": uint64(8)}
	src := &fhCycleA{F1: []fhCycleB{{F2: []fhCycleC{{F3: nil}}}}}

	dsDefault := NewDynSsz(specs)
	rootDefault, err := dsDefault.HashTreeRoot(src)
	if err != nil {
		t.Fatalf("default root: %v", err)
	}

	dsRefl := NewDynSsz(specs, WithNoFastSsz())
	rootRefl, err := dsRefl.HashTreeRoot(src)
	if err != nil {
		t.Fatalf("reflection root: %v", err)
	}

	if rootDefault != rootRefl {
		t.Fatalf("fastssz delegation not suppressed: default=%x reflection=%x", rootDefault, rootRefl)
	}

	descC, err := dsDefault.typeCache.GetTypeDescriptor(reflect.TypeOf(fhCycleC{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	if descC.SszCompatFlags&ssztypes.SszCompatFlagFastsszHashRoot != 0 {
		t.Error("fastssz hasher flag should be suppressed for a spec-dependent subtree")
	}
}

// A spec-dependent size (rather than max) inside the cycle must reach the
// early-completing member as well, gating the fastssz marshal path.
func TestRecursionPropagatesSpecSizeFlags(t *testing.T) {
	ds := NewDynSsz(map[string]any{"DS_TAG": uint64(3)}, WithNoFastSsz())

	src := &specSizeCycleA{
		F1: []specSizeCycleB{
			{Tag: []byte{1, 2, 3}, F2: []specSizeCycleC{{F3: nil}, {F3: &specSizeCycleA{}}}},
		},
	}
	buf, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var dst specSizeCycleA
	if err = ds.UnmarshalSSZ(&dst, buf); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	descC, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(specSizeCycleC{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	if descC.SszTypeFlags&ssztypes.SszTypeFlagHasDynamicSize == 0 {
		t.Error("cycle member is missing the dynamic-size flag from its subtree")
	}
}

type specSizeCycleA struct {
	F1 []specSizeCycleB `ssz-max:"4"`
}

type specSizeCycleB struct {
	Tag []byte           `ssz-size:"2" dynssz-size:"DS_TAG"`
	F2  []specSizeCycleC `ssz-max:"4"`
}

type specSizeCycleC struct {
	F3 *specSizeCycleA
}

// Recursion through an optional field is presence-gated and therefore legal.
func TestOptionalRecursionRoundTrips(t *testing.T) {
	type optNode struct {
		V    uint64
		Next *optNode `ssz-type:"optional"`
	}
	ds := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	src := &optNode{V: 1, Next: &optNode{V: 2, Next: &optNode{V: 3}}}
	buf, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var dst optNode
	if err = ds.UnmarshalSSZ(&dst, buf); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	buf2, err := ds.MarshalSSZ(&dst)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if !bytes.Equal(buf, buf2) {
		t.Fatalf("round-trip mismatch:\n first=%x\n second=%x", buf, buf2)
	}
}

// recUnionNode is a recursive type carrying a union member, so the recursion
// flag fixup and the cyclic type-hash serialization both traverse union
// variants.
type recUnionNode struct {
	U CompatibleUnion[struct {
		V1 uint32
		V2 uint64
	}]
	Children []*recUnionNode `ssz-max:"4"`
}

func TestRecursiveTypeWithUnion(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	src := &recUnionNode{
		U: CompatibleUnion[struct {
			V1 uint32
			V2 uint64
		}]{Variant: 2, Data: uint64(7)},
		Children: []*recUnionNode{
			{U: CompatibleUnion[struct {
				V1 uint32
				V2 uint64
			}]{Variant: 1, Data: uint32(3)}},
		},
	}

	buf, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var dst recUnionNode
	if err = ds.UnmarshalSSZ(&dst, buf); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	buf2, err := ds.MarshalSSZ(&dst)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if !bytes.Equal(buf, buf2) {
		t.Fatalf("round-trip mismatch:\n first=%x\n second=%x", buf, buf2)
	}

	// The cyclic descriptor graph containing a union must hash deterministically
	// and not collapse to the empty-input hash.
	desc, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(recUnionNode{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	hash := desc.GetTypeHash()
	if hash == ([32]byte{}) || hash != desc.GetTypeHash() {
		t.Fatal("cyclic union descriptor hash should be non-trivial and stable")
	}
	empty := sha256.Sum256(nil)
	if hash == empty {
		t.Fatal("cyclic union descriptor hashed to the empty-input hash")
	}
}

// exprSizedVec is sized by a spec expression through its annotation: `?` is
// what declares a dimension dynamic, so an expression names a length and the
// type is a vector — in every context.
type exprSizedVec []uint16

var _ = sszutils.Annotate[exprSizedVec](`dynssz-size:"EXPR_VEC_LEN"`)

type exprSizedVecHolder struct {
	V exprSizedVec
}

// An expression-sized annotated slice classifies as a vector whether it
// stands alone, sits in a struct field, or is a list element — the same
// layout in every context, matching the tag-spelled form.
func TestAnnotatedExpressionSizeIsVectorEverywhere(t *testing.T) {
	ds := NewDynSsz(map[string]any{"EXPR_VEC_LEN": uint64(4)}, WithNoFastSsz(), WithNoDelegation())
	value := exprSizedVec{1, 2, 3, 4}

	standalone, err := ds.HashTreeRoot(value)
	if err != nil {
		t.Fatalf("standalone hash: %v", err)
	}
	if buf, marshalErr := ds.MarshalSSZ(value); marshalErr != nil || len(buf) != 8 {
		t.Fatalf("standalone marshal: len=%d err=%v, want the 8-byte inline vector", len(buf), marshalErr)
	}

	asField, err := ds.HashTreeRoot(exprSizedVecHolder{V: value})
	if err != nil {
		t.Fatalf("field hash: %v", err)
	}
	fieldOnly, err := ds.HashTreeRoot(struct {
		V [4]uint16 `ssz-size:"4" dynssz-size:"EXPR_VEC_LEN"`
	}{V: [4]uint16{1, 2, 3, 4}})
	if err != nil {
		t.Fatalf("tag-spelled hash: %v", err)
	}
	if asField != fieldOnly {
		t.Fatalf("the annotated field and the tag-spelled field must hash alike")
	}
	_ = standalone

	// As a list element the vector is fixed-size, so it lays out inline:
	// one element is its 8 bytes, with no offset table.
	elems, err := ds.MarshalSSZ([]exprSizedVec{value})
	if err != nil {
		t.Fatalf("element marshal: %v", err)
	}
	if len(elems) != 8 {
		t.Fatalf("element layout: len=%d, want 8 (inline vector, no offsets)", len(elems))
	}
}

// hintedShareList carries a size annotation, so references to it resolve with
// external hints derived from the annotation.
type hintedShareList []uint16

var _ = sszutils.Annotate[hintedShareList](`ssz-max:"8"`)

type hintedShareParentA struct {
	L hintedShareList
	T []uint64 `ssz-max:"16"`
	U []uint64 `ssz-max:"32"`
}

type hintedShareParentB struct {
	L hintedShareList
	T []uint64 `ssz-max:"16"`
	U []uint64 `ssz-max:"64"`
}

// Hint-carrying references are cached per exact hint combination: the same
// (type, hints) pair resolves to one shared descriptor across all reference
// sites, while different hints keep distinct descriptors.
func TestHintedDescriptorSharing(t *testing.T) {
	ds := NewDynSsz(nil)

	da, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(hintedShareParentA{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor A: %v", err)
	}
	db, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(hintedShareParentB{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor B: %v", err)
	}

	if da.ContainerDesc.Fields[0].Type != db.ContainerDesc.Fields[0].Type {
		t.Error("annotation-derived field descriptors with identical hints should be shared")
	}
	if da.ContainerDesc.Fields[1].Type != db.ContainerDesc.Fields[1].Type {
		t.Error("field-tagged descriptors with identical hints should be shared")
	}
	if da.ContainerDesc.Fields[2].Type == db.ContainerDesc.Fields[2].Type {
		t.Error("descriptors with different hints must stay distinct")
	}
	if la, lb := da.ContainerDesc.Fields[2].Type.Limit, db.ContainerDesc.Fields[2].Type.Limit; la != 32 || lb != 64 {
		t.Errorf("distinct-hint descriptors carry wrong limits: %d/%d", la, lb)
	}
}

// Cycle types where a sibling after the recursive branch is not SSZ-encodable.
// Members that finished before the failure were built against an abandoned
// graph, so the failed build must not leave them cached.
type failCycleA struct {
	F1  []failCycleC `ssz-max:"4"`
	Bad map[string]int
}

type failCycleC struct {
	F3 *failCycleA
}

func TestFailedRecursiveBuildNotCached(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	if _, err := ds.MarshalSSZ(&failCycleA{}); err == nil {
		t.Fatal("expected error for map field")
	}

	// The member must not be served from a poisoned cache: building it fresh
	// reaches the map field again and must fail.
	if _, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(failCycleC{}), nil, nil, nil); err == nil {
		t.Fatal("expected error when building the cycle member standalone")
	}
}

// --- Stream writer with a too-small buffer must not panic ---

func TestStreamWriterBufferTooSmall(t *testing.T) {
	for _, sz := range []int{1, 3, 4, 7} {
		ds := NewDynSsz(nil, WithStreamWriterBufferSize(sz))
		var sb bytes.Buffer
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("buffer size %d caused a panic: %v", sz, r)
				}
			}()
			if err := ds.MarshalSSZWriter(&struct{ A uint64 }{A: 1}, &sb); err != nil {
				t.Fatalf("buffer size %d marshal failed: %v", sz, err)
			}
		}()

		ref, err := ds.MarshalSSZ(&struct{ A uint64 }{A: 1})
		if err != nil {
			t.Fatalf("reference marshal failed: %v", err)
		}
		if !bytes.Equal(sb.Bytes(), ref) {
			t.Fatalf("buffer size %d output mismatch: got %x want %x", sz, sb.Bytes(), ref)
		}
	}
}

// --- big.Int sign preservation (extended types) ---

func TestBigIntSignRoundtrip(t *testing.T) {
	type T struct{ N big.Int }
	ds := NewDynSsz(nil, WithExtendedTypes())

	for _, v := range []int64{-1000000, -100, -1, 0, 1, 100, 1 << 40} {
		src := &T{N: *big.NewInt(v)}
		enc, err := ds.MarshalSSZ(src)
		if err != nil {
			t.Fatalf("marshal %d: %v", v, err)
		}
		var dst T
		if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
			t.Fatalf("unmarshal %d: %v", v, err)
		}
		if dst.N.Cmp(big.NewInt(v)) != 0 {
			t.Fatalf("roundtrip %d -> %s", v, dst.N.String())
		}
	}
}

// TestBigIntSignEncodingGolden pins the sign-magnitude wire format so a change to
// both engines at once is still caught (codegen tests are only differential).
func TestBigIntSignEncodingGolden(t *testing.T) {
	type T struct{ N big.Int }
	ds := NewDynSsz(nil, WithExtendedTypes())

	cases := map[int64][]byte{
		0:    {0x04, 0, 0, 0, 0x00},       // offset, sign(+), no magnitude
		100:  {0x04, 0, 0, 0, 0x00, 0x64}, // offset, sign(+), 0x64
		-100: {0x04, 0, 0, 0, 0x01, 0x64}, // offset, sign(-), 0x64
	}
	for v, want := range cases {
		enc, err := ds.MarshalSSZ(&T{N: *big.NewInt(v)})
		if err != nil {
			t.Fatalf("marshal %d: %v", v, err)
		}
		if !bytes.Equal(enc, want) {
			t.Fatalf("marshal %d: got %x want %x", v, enc, want)
		}
	}
}

func TestBigIntSignHTRDistinct(t *testing.T) {
	type T struct{ N big.Int }
	ds := NewDynSsz(nil, WithExtendedTypes())

	rPos, err := ds.HashTreeRoot(&T{N: *big.NewInt(100)})
	if err != nil {
		t.Fatalf("htr pos: %v", err)
	}
	rNeg, err := ds.HashTreeRoot(&T{N: *big.NewInt(-100)})
	if err != nil {
		t.Fatalf("htr neg: %v", err)
	}
	if rPos == rNeg {
		t.Fatal("positive and negative big.Int must not hash equally")
	}
}

func TestBigIntInvalidSignByteRejected(t *testing.T) {
	type T struct{ N big.Int }
	ds := NewDynSsz(nil, WithExtendedTypes())

	// offset=4, sign byte 0x02 (invalid), magnitude 0x64
	bad := []byte{0x04, 0, 0, 0, 0x02, 0x64}
	var dst T
	err := ds.UnmarshalSSZ(&dst, bad)
	if err == nil {
		t.Fatal("expected error for invalid big.Int sign byte")
	}
	if !errors.Is(err, sszutils.ErrInvalidValueRange) {
		t.Fatalf("expected ErrInvalidValueRange, got %v", err)
	}
}

// --- Optional availability byte must be canonical 0x00/0x01 ---

func TestOptionalNonCanonicalAvailabilityRejected(t *testing.T) {
	type T struct {
		Pre uint32
		Opt *uint32 `ssz-type:"optional"`
	}
	ds := NewDynSsz(nil, WithExtendedTypes())

	// availability byte 0xff is non-canonical
	malformed := []byte{0, 0, 0, 0, 8, 0, 0, 0, 0xff, 0x99, 0, 0, 0}
	if err := ds.UnmarshalSSZ(&T{}, malformed); err == nil {
		t.Fatal("expected error for non-canonical availability byte")
	} else if !errors.Is(err, sszutils.ErrInvalidValueRange) {
		t.Fatalf("expected ErrInvalidValueRange, got %v", err)
	}

	// canonical present (0x01) and absent (0x00) must decode
	present := []byte{0, 0, 0, 0, 8, 0, 0, 0, 0x01, 0x99, 0, 0, 0}
	var dst T
	if err := ds.UnmarshalSSZ(&dst, present); err != nil {
		t.Fatalf("availability=1 should decode: %v", err)
	}
	if dst.Opt == nil || *dst.Opt != 0x99 {
		t.Fatalf("unexpected Opt: %v", dst.Opt)
	}
	absent := []byte{0, 0, 0, 0, 8, 0, 0, 0, 0x00}
	var dst2 T
	if err := ds.UnmarshalSSZ(&dst2, absent); err != nil {
		t.Fatalf("availability=0 should decode: %v", err)
	}
	if dst2.Opt != nil {
		t.Fatalf("expected nil Opt, got %v", *dst2.Opt)
	}
}

// --- Spec value resolution validation ---

func TestResolveSpecValueRejectsDegenerate(t *testing.T) {
	for _, v := range []any{-1.0, math.NaN(), math.Inf(1), math.Inf(-1), float64(1e30), int(-5), int64(-1)} {
		ds := NewDynSsz(map[string]any{"X": v})
		ok, _, err := ds.ResolveSpecValue("X")
		if err == nil && ok {
			t.Errorf("spec value %v should be rejected, but resolved", v)
		}
	}
}

func TestResolveSpecValueUint64Precision(t *testing.T) {
	ds := NewDynSsz(map[string]any{"X": uint64(math.MaxUint64)})
	ok, val, err := ds.ResolveSpecValue("X")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok || val != math.MaxUint64 {
		t.Fatalf("expected full-precision MaxUint64, got ok=%v val=%d", ok, val)
	}
}

// --- CalculateLimit overflow must not collide ---

func TestCalculateLimitOverflowNoCollision(t *testing.T) {
	type ListMax1 struct {
		V []uint64 `ssz-max:"1"`
	}
	type ListMaxOverflow struct {
		V []uint64 `ssz-max:"2305843009213693953"` // 2^61+1; *8 overflows uint64
	}
	ds := NewDynSsz(nil)
	a, err := ds.HashTreeRoot(&ListMax1{V: []uint64{42}})
	if err != nil {
		t.Fatalf("ListMax1: %v", err)
	}
	b, err := ds.HashTreeRoot(&ListMaxOverflow{V: []uint64{42}})
	if err != nil {
		t.Fatalf("ListMaxOverflow: %v", err)
	}
	if a == b {
		t.Fatal("distinct list capacities must not share a hash tree root")
	}
}

// --- nil argument must error, not panic ---

func TestNilArgumentRejected(t *testing.T) {
	ds := NewDynSsz(nil)
	noPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("%s panicked on nil: %v", name, r)
			}
		}()
		fn()
	}
	noPanic("MarshalSSZ", func() { _, _ = ds.MarshalSSZ(nil) })
	noPanic("MarshalSSZTo", func() { _, _ = ds.MarshalSSZTo(nil, nil) })
	noPanic("MarshalSSZWriter", func() { _ = ds.MarshalSSZWriter(nil, &bytes.Buffer{}) })
	noPanic("SizeSSZ", func() { _, _ = ds.SizeSSZ(nil) })
	noPanic("UnmarshalSSZ", func() { _ = ds.UnmarshalSSZ(nil, make([]byte, 8)) })
	noPanic("UnmarshalSSZReader", func() { _ = ds.UnmarshalSSZReader(nil, bytes.NewReader(nil), 0) })
	noPanic("HashTreeRoot", func() { _, _ = ds.HashTreeRoot(nil) })

	if _, err := ds.MarshalSSZ(nil); err == nil {
		t.Error("MarshalSSZ(nil) should return an error")
	}
	if _, err := ds.HashTreeRoot(nil); err == nil {
		t.Error("HashTreeRoot(nil) should return an error")
	}
	if err := ds.UnmarshalSSZ(nil, make([]byte, 8)); err == nil {
		t.Error("UnmarshalSSZ(nil) should return an error")
	}
}

// --- MarshalSSZTo must handle short-cap and non-empty (append) buffers ---

func TestMarshalSSZToBuffer(t *testing.T) {
	ds := NewDynSsz(nil)
	type T struct{ A uint64 }

	// capacity smaller than the output
	enc, err := ds.MarshalSSZTo(&T{A: 1}, make([]byte, 0, 4))
	if err != nil {
		t.Fatalf("short-cap buffer: %v", err)
	}
	if len(enc) != 8 {
		t.Fatalf("expected 8 bytes, got %d", len(enc))
	}

	// non-empty buffer -> append after existing content
	prefix := []byte{0xfe, 0xed}
	out, err := ds.MarshalSSZTo(&T{A: 1}, prefix)
	if err != nil {
		t.Fatalf("append buffer: %v", err)
	}
	if len(out) != 2+8 {
		t.Fatalf("expected 10 bytes, got %d", len(out))
	}
	if out[0] != 0xfe || out[1] != 0xed {
		t.Fatalf("prefix was clobbered: %x", out)
	}
}

// --- HTR must enforce the element-count limit for primitive lists ---

func TestHTRListLimitEnforced(t *testing.T) {
	ds := NewDynSsz(nil)

	t.Run("bytes", func(t *testing.T) {
		type T struct {
			X []byte `ssz-max:"4"`
		}
		if _, err := ds.HashTreeRoot(&T{X: make([]byte, 5)}); err == nil {
			t.Error("[]byte over max-4 should fail HTR")
		}
		if _, err := ds.HashTreeRoot(&T{X: make([]byte, 4)}); err != nil {
			t.Errorf("[]byte at max-4 should pass HTR: %v", err)
		}
	})
	t.Run("uint16", func(t *testing.T) {
		type T struct {
			X []uint16 `ssz-max:"4"`
		}
		if _, err := ds.HashTreeRoot(&T{X: make([]uint16, 5)}); err == nil {
			t.Error("[]uint16 over max-4 should fail HTR")
		}
	})
	t.Run("uint32", func(t *testing.T) {
		type T struct {
			X []uint32 `ssz-max:"4"`
		}
		if _, err := ds.HashTreeRoot(&T{X: make([]uint32, 5)}); err == nil {
			t.Error("[]uint32 over max-4 should fail HTR")
		}
	})
}

// --- ssz-max:"0" is a no-limit placeholder, not a zero limit ---

// ssz-max:"0" is a "no limit" placeholder rather than a limit of zero: the real
// limit is expected from a dynssz-max expression. A list that ends up with no
// limit at all has no SSZ hash tree root -- List[T, N] needs N to merkleize --
// so it is only usable with extended types.
func TestZeroMaxTreatedAsNoLimit(t *testing.T) {
	type T struct {
		X []uint64 `ssz-max:"0"`
	}
	payload := &T{X: []uint64{1, 2, 3}}

	// A limit only bounds a list, so serialization never needs one; only the
	// root does.
	plain := NewDynSsz(nil, WithNoFastSsz(), WithNoFastHash())
	if _, err := plain.MarshalSSZ(payload); err != nil {
		t.Fatalf("ssz-max:0 marshal should succeed without extended types: %v", err)
	}
	if _, err := plain.HashTreeRoot(payload); !errors.Is(err, sszutils.ErrExtendedTypeDisabled) {
		t.Fatalf("err = %v, want the limit-less list to require extended types to hash", err)
	}

	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoFastHash(), WithExtendedTypes())
	if _, err := ds.MarshalSSZ(payload); err != nil {
		t.Fatalf("ssz-max:0 marshal should succeed (no limit): %v", err)
	}
	if _, err := ds.HashTreeRoot(payload); err != nil {
		t.Fatalf("ssz-max:0 HTR should succeed (no limit): %v", err)
	}

	// A dynssz-max expression is still a limit, just not one resolvable
	// statically, so the placeholder pattern needs no extension.
	type withExpr struct {
		X []uint64 `ssz-max:"0" dynssz-max:"LIMIT"`
	}
	specs := NewDynSsz(map[string]any{"LIMIT": uint64(8)}, WithNoFastSsz(), WithNoFastHash())
	if _, err := specs.HashTreeRoot(&withExpr{X: []uint64{1, 2, 3}}); err != nil {
		t.Fatalf("a dynssz-max limit should not require extended types: %v", err)
	}
}

// --- spec values above 2^53 keep full uint64 precision ---

func TestResolveSpecValuePrecisionAbove2p53(t *testing.T) {
	v := uint64(9007199254740993) // 2^53 + 1, not representable as float64
	ds := NewDynSsz(map[string]any{"X": v})
	ok, val, err := ds.ResolveSpecValue("X")
	if err != nil || !ok {
		t.Fatalf("expected resolved, got ok=%v err=%v", ok, err)
	}
	if val != v {
		t.Fatalf("precision loss: got %d want %d", val, v)
	}
}

// --- coverage: spec value type handling (specvals.go) ---

func TestResolveSpecValueTypes(t *testing.T) {
	cases := []struct {
		name    string
		val     any
		want    uint64
		ok      bool
		wantErr bool
	}{
		{name: "uint", val: uint(7), want: 7, ok: true},
		{name: "uint32", val: uint32(8), want: 8, ok: true},
		{name: "uint16", val: uint16(9), want: 9, ok: true},
		{name: "uint8", val: uint8(10), want: 10, ok: true},
		{name: "uintptr", val: uintptr(11), want: 11, ok: true},
		{name: "int32", val: int32(12), want: 12, ok: true},
		{name: "int16", val: int16(13), want: 13, ok: true},
		{name: "int8", val: int8(14), want: 14, ok: true},
		{name: "float32", val: float32(15), want: 15, ok: true},
		{name: "numericString", val: "64", want: 64, ok: true},
		// A referenced spec key carrying a non-numeric type must error instead of
		// silently falling back to the static limit.
		{name: "badString", val: "nope", wantErr: true},
		{name: "bool", val: true, wantErr: true},
		{name: "map", val: map[string]int{"a": 1}, wantErr: true},
		{name: "slice", val: []int{1, 2, 3}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds := NewDynSsz(map[string]any{"X": tc.val})
			ok, val, err := ds.ResolveSpecValue("X")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %T value", tc.val)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ok != tc.ok {
				t.Fatalf("resolved=%v, want %v", ok, tc.ok)
			}
			if tc.ok && val != tc.want {
				t.Fatalf("value=%d, want %d", val, tc.want)
			}
		})
	}
}

func TestResolveSpecValueExpressionDegenerate(t *testing.T) {
	// An expression (not a direct lookup) that evaluates to a negative value must
	// be rejected by specFloatToUint64.
	ds := NewDynSsz(map[string]any{"A": float64(1), "B": float64(2)})
	if _, _, err := ds.ResolveSpecValue("A - B"); err == nil {
		t.Fatal("expected error for negative expression result")
	}
}

// --- coverage: nil guards for HashTreeRootWith and GetTree (dynssz.go) ---

func TestNilArgumentRejectedHashWithAndTree(t *testing.T) {
	ds := NewDynSsz(nil)
	noPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("%s panicked on nil: %v", name, r)
			}
		}()
		fn()
	}
	noPanic("HashTreeRootWith", func() { _ = ds.HashTreeRootWith(nil, nil) })
	noPanic("GetTree", func() { _, _ = ds.GetTree(nil) })

	if err := ds.HashTreeRootWith(nil, nil); err == nil {
		t.Error("HashTreeRootWith(nil) should error")
	}
	if _, err := ds.GetTree(nil); err == nil {
		t.Error("GetTree(nil) should error")
	}
}

// --- coverage: marshal/HTR error propagation paths (reflection) ---

// non-terminated bitlist: a leaf whose marshal and HTR both fail.
type covBadBitlist struct {
	X []byte `ssz-type:"bitlist" ssz-max:"16"`
}

func covBadBitlistValue() covBadBitlist { return covBadBitlist{X: []byte{0xff, 0x00}} }

func TestMarshalErrorPropagation(t *testing.T) {
	ds := NewDynSsz(nil, WithExtendedTypes())

	t.Run("typeWrapper", func(t *testing.T) {
		type desc struct {
			Data []byte `ssz-type:"bitlist" ssz-max:"16"`
		}
		w := &TypeWrapper[desc, []byte]{Data: []byte{0xff, 0x00}}
		if _, err := ds.MarshalSSZ(w); err == nil {
			t.Fatal("expected error from wrapped bitlist")
		}
	})

	t.Run("optional", func(t *testing.T) {
		type T struct {
			O *covBadBitlist `ssz-type:"optional"`
		}
		v := covBadBitlistValue()
		if _, err := ds.MarshalSSZ(&T{O: &v}); err == nil {
			t.Fatal("expected error from optional inner bitlist")
		}
	})

	t.Run("dynamicVector", func(t *testing.T) {
		type T struct {
			V [1]covBadBitlist
		}
		if _, err := ds.MarshalSSZ(&T{V: [1]covBadBitlist{covBadBitlistValue()}}); err == nil {
			t.Fatal("expected error from vector element bitlist")
		}
	})

	t.Run("dynamicList", func(t *testing.T) {
		type T struct {
			L []covBadBitlist `ssz-max:"4"`
		}
		if _, err := ds.MarshalSSZ(&T{L: []covBadBitlist{covBadBitlistValue()}}); err == nil {
			t.Fatal("expected error from list element bitlist")
		}
	})
}

// union marshal error paths require reaching marshalCompatibleUnion without a
// prior size pass, which only happens for a top-level union via MarshalSSZWriter.
func TestUnionMarshalErrorPaths(t *testing.T) {
	ds := NewDynSsz(nil)

	t.Run("invalidVariant", func(t *testing.T) {
		u := &CompatibleUnion[struct {
			V0 uint32
			V1 [16]byte
		}]{Variant: 99, Data: uint32(1)}
		var sb bytes.Buffer
		if err := ds.MarshalSSZWriter(u, &sb); err == nil {
			t.Fatal("expected error for invalid variant")
		}
	})

	t.Run("typeMismatch", func(t *testing.T) {
		u := &CompatibleUnion[struct {
			V0 uint32
			V1 [16]byte
		}]{Variant: 1, Data: "wrong type"}
		var sb bytes.Buffer
		if err := ds.MarshalSSZWriter(u, &sb); err == nil {
			t.Fatal("expected error for wrong-typed data")
		}
	})

	t.Run("variantMarshalError", func(t *testing.T) {
		u := &CompatibleUnion[struct {
			V0 []byte `ssz-type:"bitlist" ssz-max:"16"`
		}]{Variant: 1, Data: []byte{0xff, 0x00}}
		var sb bytes.Buffer
		if err := ds.MarshalSSZWriter(u, &sb); err == nil {
			t.Fatal("expected error from union variant bitlist")
		}
	})
}

func TestUnionHTRVariantError(t *testing.T) {
	ds := NewDynSsz(nil)
	u := &CompatibleUnion[struct {
		V0 []byte `ssz-type:"bitlist" ssz-max:"16"`
	}]{Variant: 1, Data: []byte{0xff, 0x00}}
	if _, err := ds.HashTreeRoot(u); err == nil {
		t.Fatal("expected HTR error from union variant bitlist")
	}
}

// MarshalSSZWriter must reject a nil writer with a clean error instead of
// panicking inside the stream encoder.
func TestMarshalSSZWriterNilWriter(t *testing.T) {
	type T struct{ A uint64 }
	ds := NewDynSsz(nil)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("MarshalSSZWriter panicked on nil writer: %v", r)
		}
	}()

	if err := ds.MarshalSSZWriter(&T{A: 1}, nil); err == nil {
		t.Fatal("expected error for nil writer, got nil")
	}
}

// UnmarshalSSZReader must reject a nil reader with a clean error.
func TestUnmarshalSSZReaderNilReader(t *testing.T) {
	type T struct{ A uint64 }
	ds := NewDynSsz(nil)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("UnmarshalSSZReader panicked on nil reader: %v", r)
		}
	}()

	if err := ds.UnmarshalSSZReader(&T{}, nil, 8); err == nil {
		t.Fatal("expected error for nil reader, got nil")
	}
}

// HashTreeRootWith must reject a nil hash walker with a clean error.
func TestHashTreeRootWithNilWalker(t *testing.T) {
	type T struct{ A uint64 }
	ds := NewDynSsz(nil)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("HashTreeRootWith panicked on nil walker: %v", r)
		}
	}()

	if err := ds.HashTreeRootWith(&T{A: 1}, nil); err == nil {
		t.Fatal("expected error for nil walker, got nil")
	}
}

// NewDynSsz must skip nil options in the variadic list instead of panicking.
func TestNewDynSszNilOption(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("NewDynSsz panicked on nil option: %v", r)
		}
	}()

	var nilOpt DynSszOption
	ds := NewDynSsz(nil, nilOpt, WithNoFastSsz())
	if ds == nil {
		t.Fatal("expected non-nil DynSsz instance")
	}
	if !ds.options.NoFastSsz {
		t.Error("non-nil option after nil option was not applied")
	}
}

// MarshalSSZ must skip nil CallOptions instead of panicking when applying them.
func TestApplyCallOptionsNilOption(t *testing.T) {
	type T struct{ A uint64 }
	ds := NewDynSsz(nil)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("MarshalSSZ panicked on nil call option: %v", r)
		}
	}()

	var nilCall CallOption
	got, err := ds.MarshalSSZ(&T{A: 1}, nilCall)
	if err != nil {
		t.Fatalf("MarshalSSZ with nil call option: %v", err)
	}

	want, err := ds.MarshalSSZ(&T{A: 1})
	if err != nil {
		t.Fatalf("MarshalSSZ reference: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("nil call option changed output: got %x want %x", got, want)
	}
}

// A bitlist whose ssz-max is near math.MaxUint64 must not collide with a small
// ssz-max bitlist, and HashTreeRoot must agree with the GetTree path.
func TestBitlistMaxSizeOverflowNoCollision(t *testing.T) {
	type Small struct {
		X []byte `ssz-type:"bitlist" ssz-max:"256"`
	}
	type Huge struct {
		X []byte `ssz-type:"bitlist" ssz-max:"18446744073709551615"`
	}

	ds := NewDynSsz(nil)
	x := []byte{0x05}

	hSmall, err := ds.HashTreeRoot(&Small{X: x})
	if err != nil {
		t.Fatalf("HashTreeRoot small: %v", err)
	}
	hHuge, err := ds.HashTreeRoot(&Huge{X: x})
	if err != nil {
		t.Fatalf("HashTreeRoot huge: %v", err)
	}
	if hSmall == hHuge {
		t.Error("different ssz-max bitlists must not produce identical roots")
	}

	// The GetTree path uses int-sized chunk limits, so this ssz-max only fits on
	// 64-bit platforms; on 32-bit it is clamped and cannot match the uint64 root.
	if ^uint(0)>>32 != 0 {
		tree, err := ds.GetTree(&Huge{X: x})
		if err != nil {
			t.Fatalf("GetTree huge: %v", err)
		}
		if !bytes.Equal(hHuge[:], tree.Hash()) {
			t.Errorf("HashTreeRoot and GetTree disagree: %x vs %x", hHuge, tree.Hash())
		}
	}
}

// HashTreeRoot must not panic when a list's ssz-max is large enough that the
// chunk limit clamps to math.MaxUint64.
func TestHashTreeRootSurvivesHugeMax(t *testing.T) {
	type T struct {
		V [][32]byte `ssz-max:"18446744073709551615"`
	}

	ds := NewDynSsz(nil)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("HashTreeRoot panicked on huge ssz-max: %v", r)
		}
	}()

	if _, err := ds.HashTreeRoot(&T{V: [][32]byte{{1}}}); err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
}

// A TypeWrapper whose value type is incompatible with its descriptor must fail
// with a clean error at build time instead of panicking in the reflect package.
func TestTypeWrapperRejectsIncompatibleType(t *testing.T) {
	type wrapBytesDesc struct {
		Data []byte `ssz-max:"32"`
	}
	type container struct {
		W TypeWrapper[wrapBytesDesc, string]
	}

	ds := NewDynSsz(nil, WithExtendedTypes())
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("MarshalSSZ panicked on mismatched TypeWrapper: %v", r)
		}
	}()

	if _, err := ds.MarshalSSZ(&container{W: TypeWrapper[wrapBytesDesc, string]{Data: "hello"}}); err == nil {
		t.Error("expected error for incompatible TypeWrapper value type")
	}
}

// Unexported struct fields must be skipped entirely (encode and decode) so the
// round-trip no longer panics and the wire layout omits them.
func TestUnexportedFieldsSkipped(t *testing.T) {
	type T struct {
		A uint64
		b uint64
		C uint64
	}
	ds := NewDynSsz(nil)
	src := &T{A: 1, b: 0xdead, C: 3}

	enc, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(enc) != 16 {
		t.Fatalf("expected 16 bytes (exported fields only), got %d", len(enc))
	}

	var dst T
	if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if dst.A != 1 || dst.C != 3 {
		t.Errorf("exported fields mismatch: %+v", dst)
	}
	if dst.b != 0 {
		t.Errorf("unexported field should not be decoded, got %d", dst.b)
	}
}

// A list of fixed zero-size elements has no decodable count and must be rejected
// at build time rather than dividing by zero on decode.
func TestListOfZeroSizeElementRejected(t *testing.T) {
	type empty struct{}
	type container struct {
		V []empty `ssz-max:"4"`
	}
	ds := NewDynSsz(nil)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked on zero-size list element: %v", r)
		}
	}()

	if _, err := ds.MarshalSSZ(&container{V: []empty{{}}}); err == nil {
		t.Error("expected marshal error for zero-size list element")
	}
	var dst container
	if err := ds.UnmarshalSSZ(&dst, []byte{4, 0, 0, 0}); err == nil {
		t.Error("expected unmarshal error for zero-size list element")
	}
}

// A zero-length array maps to Vector[T, 0], which the SSZ spec declares illegal.
// Such a type must be rejected with a clean error rather than panicking.
func TestZeroLengthArrayFieldRejected(t *testing.T) {
	type T struct {
		A uint64
		V []byte `ssz-max:"32"`
		Z [0]uint64
	}
	ds := NewDynSsz(nil)
	src := &T{A: 7, V: []byte{1, 2, 3}}

	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("buffer marshal panicked instead of erroring: %v", r)
			}
		}()
		_, err = ds.MarshalSSZ(src)
	}()
	if err == nil {
		t.Fatal("expected error for zero-length array field")
	}
	if !strings.Contains(err.Error(), "zero length") {
		t.Errorf("unexpected error: %v", err)
	}

	// The streaming encoder must reject it the same way.
	var buf bytes.Buffer
	if err := ds.MarshalSSZWriter(src, &buf); err == nil {
		t.Fatal("expected stream marshal to reject zero-length array field")
	}
}

// A list of optional pointers with nil entries must round-trip without panicking
// on decode.
func TestListOfOptionalsRoundtrip(t *testing.T) {
	type inner struct {
		A uint32
		B uint64
	}
	type container struct {
		V []*inner `ssz-type:"list,optional" ssz-max:"4"`
	}
	ds := NewDynSsz(nil, WithExtendedTypes())

	for _, v := range [][]*inner{
		{{A: 1, B: 2}, nil, {A: 3, B: 4}},
		{nil, nil, nil},
		{{A: 9, B: 9}},
	} {
		src := &container{V: v}
		enc, err := ds.MarshalSSZ(src)
		if err != nil {
			t.Fatalf("marshal %v: %v", v, err)
		}

		var dst container
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("unmarshal panicked for %v: %v", v, r)
				}
			}()
			if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
				t.Fatalf("unmarshal %v: %v", v, err)
			}
		}()

		if len(dst.V) != len(v) {
			t.Fatalf("len mismatch: got %d want %d", len(dst.V), len(v))
		}
		for i := range v {
			if (v[i] == nil) != (dst.V[i] == nil) {
				t.Fatalf("nil mismatch at %d", i)
			}
			if v[i] != nil && *dst.V[i] != *v[i] {
				t.Fatalf("value mismatch at %d: %+v != %+v", i, *dst.V[i], *v[i])
			}
		}
	}
}

// big.Int hash tree roots must not collide for values that differ only by
// trailing zeros (N vs N<<8), and the marshal round-trip must be preserved.
func TestBigIntHTRNoCollisionAndRoundtrip(t *testing.T) {
	type T struct{ N big.Int }
	ds := NewDynSsz(nil, WithExtendedTypes())

	for n := int64(1); n < 100; n++ {
		a, err := ds.HashTreeRoot(&T{N: *big.NewInt(n)})
		if err != nil {
			t.Fatalf("HTR(%d): %v", n, err)
		}
		b, err := ds.HashTreeRoot(&T{N: *new(big.Int).Lsh(big.NewInt(n), 8)})
		if err != nil {
			t.Fatalf("HTR(%d<<8): %v", n, err)
		}
		if a == b {
			t.Fatalf("HTR(%d) collides with HTR(%d<<8)", n, n)
		}
	}

	for _, v := range []int64{0, 1, 255, 256, -7, 1 << 40} {
		src := &T{N: *big.NewInt(v)}
		enc, err := ds.MarshalSSZ(src)
		if err != nil {
			t.Fatalf("marshal %d: %v", v, err)
		}
		var dst T
		if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
			t.Fatalf("unmarshal %d: %v", v, err)
		}
		if dst.N.Cmp(big.NewInt(v)) != 0 {
			t.Fatalf("roundtrip %d got %s", v, dst.N.String())
		}
	}
}

// Non-canonical big.Int encodings must be rejected on decode.
func TestBigIntCanonicalDecode(t *testing.T) {
	type T struct{ N big.Int }
	ds := NewDynSsz(nil, WithExtendedTypes())

	for _, bad := range [][]byte{
		{0x04, 0, 0, 0},          // empty payload (offset only)
		{0x04, 0, 0, 0, 0x01},    // negative zero (sign 1, no magnitude)
		{0x04, 0, 0, 0, 0, 0, 1}, // leading-zero magnitude
	} {
		var dst T
		if err := ds.UnmarshalSSZ(&dst, bad); err == nil {
			t.Errorf("expected error for non-canonical encoding %x", bad)
		}
	}
}

// A static ssz-max on a big.Int must be enforced consistently by MarshalSSZ,
// SizeSSZ and HashTreeRoot (which also drives GetTree), so none of them commits
// to a value no decoder can produce.
func TestBigIntMaxEnforced(t *testing.T) {
	type T struct {
		N big.Int `ssz-max:"2"`
	}
	ds := NewDynSsz(nil, WithExtendedTypes())

	within := &T{N: *big.NewInt(0xff)}
	if _, err := ds.MarshalSSZ(within); err != nil {
		t.Fatalf("value within max should marshal: %v", err)
	}
	if _, err := ds.SizeSSZ(within); err != nil {
		t.Errorf("value within max should size: %v", err)
	}
	if _, err := ds.HashTreeRoot(within); err != nil {
		t.Errorf("value within max should hash: %v", err)
	}

	over := &T{N: *big.NewInt(0xfffff)}
	if _, err := ds.MarshalSSZ(over); err == nil {
		t.Error("MarshalSSZ: expected error for big.Int exceeding ssz-max")
	}
	if _, err := ds.SizeSSZ(over); err == nil {
		t.Error("SizeSSZ: expected error for big.Int exceeding ssz-max, matching MarshalSSZ")
	}
	if _, err := ds.HashTreeRoot(over); err == nil {
		t.Error("HashTreeRoot: expected error for big.Int exceeding ssz-max, matching MarshalSSZ")
	}
}

// A limit no platform int can hold gives the decoder no read cap to apply, so
// it decodes without one and the value is checked afterwards as before.
func TestBigIntMaxPastThePlatformRange(t *testing.T) {
	type T struct {
		N big.Int `ssz-max:"9223372036854775808"`
	}
	ds := NewDynSsz(nil, WithExtendedTypes())

	v := &T{N: *big.NewInt(0x1122334455)}
	encoded, err := ds.MarshalSSZ(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back T
	if err := ds.UnmarshalSSZ(&back, encoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.N.Cmp(&v.N) != 0 {
		t.Fatalf("round trip = %v, want %v", back.N.String(), v.N.String())
	}
}

// The decoder enforces the same static ssz-max as the encoder; without the
// check it would accept a payload whose decoded value can be neither
// re-encoded nor hashed.
func TestBigIntMaxEnforcedOnDecode(t *testing.T) {
	type T struct {
		N big.Int `ssz-max:"5"`
	}
	ds := NewDynSsz(nil, WithExtendedTypes())

	// offset + sign byte + 8 magnitude bytes: 9-byte payload > max 5.
	over := []byte{0x04, 0, 0, 0, 0x00, 1, 2, 3, 4, 5, 6, 7, 8}
	var dst T
	if err := ds.UnmarshalSSZ(&dst, over); err == nil {
		t.Error("UnmarshalSSZ: expected error for big.Int payload exceeding ssz-max")
	}
	if err := ds.UnmarshalSSZReader(&dst, bytes.NewReader(over), len(over)); err == nil {
		t.Error("UnmarshalSSZReader: expected error for big.Int payload exceeding ssz-max")
	}

	// sign byte + 4 magnitude bytes: exactly at the limit.
	within := []byte{0x04, 0, 0, 0, 0x00, 1, 2, 3, 4}
	if err := ds.UnmarshalSSZ(&dst, within); err != nil {
		t.Errorf("payload within max should decode: %v", err)
	}
}

// SizeSSZ must enforce a list's ssz-max like MarshalSSZ, so it never reports a
// size for a value that cannot be serialized.
func TestSizeSSZEnforcesListLimit(t *testing.T) {
	type T struct {
		L []uint64 `ssz-max:"2"`
	}
	ds := NewDynSsz(nil, WithNoFastSsz())

	within := &T{L: []uint64{1, 2}}
	if _, err := ds.SizeSSZ(within); err != nil {
		t.Errorf("list within max should size: %v", err)
	}

	over := &T{L: []uint64{1, 2, 3}}
	if _, err := ds.MarshalSSZ(over); err == nil {
		t.Fatal("MarshalSSZ should reject an over-limit list")
	}
	if _, err := ds.SizeSSZ(over); err == nil {
		t.Error("SizeSSZ should reject an over-limit list, matching MarshalSSZ")
	}
}

// The reflection engine honors the plain fastssz `ssz` tag as an ssz-type when
// no ssz-type is set, so it agrees with fastssz delegation instead of silently
// diverging. `ssz:"-"` excludes the field; setting both tags is rejected.
func TestFastsszSszTagHonored(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	t.Run("BitlistTreatedAsType", func(t *testing.T) {
		type viaSsz struct {
			B []byte `ssz:"bitlist" ssz-max:"16"`
		}
		type viaSszType struct {
			B []byte `ssz-type:"bitlist" ssz-max:"16"`
		}
		bl := []byte{0x0f, 0x01} // valid bitlist with terminator bit
		r1, err := ds.HashTreeRoot(&viaSsz{B: bl})
		if err != nil {
			t.Fatalf(`ssz:"bitlist": %v`, err)
		}
		r2, err := ds.HashTreeRoot(&viaSszType{B: bl})
		if err != nil {
			t.Fatalf(`ssz-type:"bitlist": %v`, err)
		}
		if r1 != r2 {
			t.Fatalf(`ssz:"bitlist" root %x != ssz-type:"bitlist" root %x`, r1, r2)
		}
	})

	t.Run("DashExcludesField", func(t *testing.T) {
		type excl struct {
			A     uint64
			Cache uint64 `ssz:"-"`
		}
		buf, err := ds.MarshalSSZ(&excl{A: 7, Cache: 99})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if len(buf) != 8 {
			t.Fatalf("excluded field should not be encoded; got %d bytes, want 8", len(buf))
		}
	})

	// Joining a field's tag with its type's annotation can state the type
	// through either key, so both together are the type where they agree and
	// no type at all where they do not.
	t.Run("BothTagsAgreeing", func(t *testing.T) {
		type both struct {
			B []byte `ssz:"bitlist" ssz-type:"bitlist" ssz-max:"16"`
		}
		type one struct {
			B []byte `ssz-type:"bitlist" ssz-max:"16"`
		}
		agreed, err := ds.HashTreeRoot(&both{B: []byte{0x01}})
		if err != nil {
			t.Fatalf("both tags naming one type: %v", err)
		}
		single, err := ds.HashTreeRoot(&one{B: []byte{0x01}})
		if err != nil {
			t.Fatalf(`ssz-type:"bitlist": %v`, err)
		}
		if agreed != single {
			t.Fatalf("both tags root %x != single tag root %x", agreed, single)
		}
	})

	t.Run("BothTagsDisagreeing", func(t *testing.T) {
		type both struct {
			B []byte `ssz:"bitlist" ssz-type:"bitvector" ssz-max:"16"`
		}
		if _, err := ds.HashTreeRoot(&both{B: []byte{0x01}}); !errors.Is(err, sszutils.ErrInvalidTag) {
			t.Fatalf("err = %v, want the two types refused", err)
		}
	})
}

// inconsistentSizeCustom is a custom SSZ type whose reported size (8 bytes) disagrees
// with the 4 bytes it actually encodes. As a variable-size custom field its
// offset is computed from the lying size, so the marshaled length ends up
// shorter than the precomputed total.
type inconsistentSizeCustom struct{ X uint64 }

func (b *inconsistentSizeCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 8 }

func (b *inconsistentSizeCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, e sszutils.Encoder) error {
	e.EncodeUint32(uint32(b.X)) // writes only 4 bytes, contradicting SizeSSZDyn
	return nil
}

func (b *inconsistentSizeCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
	return nil
}

func (b *inconsistentSizeCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// The library reads a spec map nobody else holds: the map itself is copied,
// and so is the one accepted value that is a pointer the caller can still
// write through, so a write that lands before the library first resolves the
// name does not change what it resolves.
func TestSpecValuesAreOwned(t *testing.T) {
	type holder struct {
		L []uint64 `ssz-max:"2" dynssz-max:"LIMIT"`
	}
	v := &holder{L: []uint64{1, 2, 3}}

	limit := big.NewInt(4)
	ds := NewDynSsz(map[string]any{"LIMIT": limit})
	// The caller goes on using the value it handed over.
	limit.SetInt64(64)
	got, err := ds.HashTreeRoot(v)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	want, err := NewDynSsz(map[string]any{"LIMIT": big.NewInt(4)}).HashTreeRoot(v)
	if err != nil {
		t.Fatalf("hash with an untouched value: %v", err)
	}
	if got != want {
		t.Fatalf("root = %x, want the root of the specs handed over, %x", got, want)
	}
}

// widestCustom occupies no Go memory and declares the widest size SSZ can
// express, so a list of it can hold more elements than that size without
// costing anything to build.
type widestCustom struct{}

var _ = sszutils.Annotate[widestCustom](`ssz-type:"custom" ssz-static:"true"`)

func (w *widestCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return int(sszutils.MaxSszSize) }
func (w *widestCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, _ sszutils.Encoder) error {
	return nil
}

func (w *widestCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
	return nil
}

func (w *widestCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// A list of more elements than the SSZ size limit has no encoding whatever its
// element width, and the count is refused where it enters rather than after it
// has been multiplied by that width, where the product would wrap into a
// plausible size. Nothing is allocated for the claimed image.
func TestSizeSSZRefusesMoreElementsThanTheLimit(t *testing.T) {
	if uint64(math.MaxInt) <= sszutils.MaxSszSize {
		t.Skip("a count past the SSZ size limit is not representable on this platform")
	}
	ds := NewDynSsz(nil)
	// Formed through a variable: the sum is not a constant this file can hold
	// on a 32-bit target, where the skip above already applies.
	limit := int(sszutils.MaxSszSize)
	items := make([]widestCustom, limit+3)
	if _, err := ds.SizeSSZ(&items); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Fatalf("err = %v, want the list refused", err)
	}
}

// pastLimitCustom reports a size past the SSZ size limit without writing it.
type pastLimitCustom struct{}

func (h *pastLimitCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int {
	// One past the widest size SSZ can express. Where int is no wider than
	// that size, the step wraps negative, which is refused just the same.
	top := int(sszutils.MaxSszSize)
	return top + 1
}

func (h *pastLimitCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, _ sszutils.Encoder) error {
	return nil
}

func (h *pastLimitCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
	return nil
}

func (h *pastLimitCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// limitSizeCustom reports the widest size SSZ can express without writing it.
type limitSizeCustom struct{}

func (h *limitSizeCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return int(sszutils.MaxSszSize) }
func (h *limitSizeCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, _ sszutils.Encoder) error {
	return nil
}

func (h *limitSizeCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
	return nil
}

func (h *limitSizeCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// A size a delegate reports is refused where it enters the size domain, and
// the sum of sizes is refused where the terms are added: one delegate at the
// limit plus any other field leaves the range. Nothing is allocated for either
// figure, since the size is refused before it is used.
func TestSizeSSZRefusesDelegatedSizePastTheLimit(t *testing.T) {
	ds := NewDynSsz(nil)
	type overHolder struct {
		C pastLimitCustom `ssz-type:"custom"`
	}
	if _, err := ds.SizeSSZ(&overHolder{}); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("a delegate past the limit: err = %v, want the SSZ size limit reported", err)
	}

	type sumHolder struct {
		A uint64
		C limitSizeCustom `ssz-type:"custom" ssz-static:"true"`
	}
	wantSum := sszutils.SizeLimitSentinel(uint64(sszutils.MaxSszSize) + 8 + 4)
	if _, err := ds.SizeSSZ(&sumHolder{}); !errors.Is(err, wantSum) {
		t.Errorf("a sum past the limit: err = %v, want %v", err, wantSum)
	}
}

// zeroSizeCustom is a custom static type whose sizer reports zero bytes. As a
// list element this makes the element count underivable from the wire format,
// which the descriptor build rejects.
type zeroSizeCustom struct{}

var _ = sszutils.Annotate[zeroSizeCustom](`ssz-type:"custom" ssz-static:"true"`)

func (z *zeroSizeCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 0 }

func (z *zeroSizeCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, _ sszutils.Encoder) error {
	return nil
}

func (z *zeroSizeCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
	return nil
}

func (z *zeroSizeCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// Every marshal entry point weighs its output against SizeSSZ, so a value whose
// own methods answer for something other than the value being marshalled is
// refused rather than encoded. The streaming path pays a second walk for it:
// bytes it has written are already gone.
func TestMarshalLengthGuardCoversEveryEntryPoint(t *testing.T) {
	type outer struct {
		Inner inconsistentSizeCustom `ssz-type:"custom"`
	}
	ds := NewDynSsz(nil, WithExtendedTypes())
	v := &outer{Inner: inconsistentSizeCustom{X: 1}}

	if _, err := ds.MarshalSSZ(v); err == nil {
		t.Fatal("MarshalSSZ (buffer) should reject a size/length mismatch")
	}

	var buf bytes.Buffer
	if err := ds.MarshalSSZWriter(v, &buf); err == nil {
		t.Fatal("MarshalSSZWriter (stream) should reject a size/length mismatch")
	}

	if _, err := ds.MarshalSSZTo(v, nil); err == nil {
		t.Fatal("MarshalSSZTo (nil buffer) should reject a size/length mismatch")
	}

	// With spare capacity the encoder does not overflow, so only the length
	// guard catches the mismatch here.
	if _, err := ds.MarshalSSZTo(v, make([]byte, 0, 8192)); err == nil {
		t.Fatal("MarshalSSZTo (spare capacity) should reject a size/length mismatch")
	}
}

// MarshalSSZTo appends after any existing content, so its length guard is
// relative to the incoming buffer length.
func TestMarshalSSZToAppendsAfterPrefix(t *testing.T) {
	type simple struct {
		A uint64
		B uint32
	}
	ds := NewDynSsz(nil, WithNoFastSsz())

	prefix := []byte{0xAA, 0xBB, 0xCC}
	out, err := ds.MarshalSSZTo(&simple{A: 1, B: 2}, bytes.Clone(prefix))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(out[:3], prefix) {
		t.Errorf("prefix not preserved: %x", out[:3])
	}
	if len(out) != len(prefix)+12 {
		t.Errorf("unexpected output length %d, want %d", len(out), len(prefix)+12)
	}
}

// The reflection field-tag parser rejects a dimension that is dynamic (`?`) in
// ssz-size but fixed via dynssz-size, so it never silently turns a list into a
// vector (which diverges from the generated code).
func TestReflectionRejectsDynamicStaticSizeConflict(t *testing.T) {
	type T struct {
		M [][32]byte `ssz-size:"?,32" dynssz-size:"COMMITTEE,32" ssz-max:"64"`
	}
	ds := NewDynSsz(map[string]any{"COMMITTEE": uint64(4)}, WithNoFastSsz())

	v := &T{M: [][32]byte{{}, {}, {}, {}}}
	if _, err := ds.HashTreeRoot(v); err == nil {
		t.Fatal("expected conflicting size tags error")
	}
}

// An optional's root has to say whether the value is there. Without that, an
// absent value and a present zero value hash alike -- the two serialize
// differently, so a root that cannot tell them apart is ambiguous.
func TestHashTreeRootOptionalCommitsToPresence(t *testing.T) {
	type optContainer struct {
		Opt *uint32 `ssz-type:"optional"`
	}
	// The canonical spelling of the same thing: a pointer as List[T, 1].
	type optListContainer struct {
		Opt *uint32 `ssz-type:"optional-list"`
	}

	zero := uint32(0)
	set := uint32(7)

	for _, opts := range [][]DynSszOption{
		{WithExtendedTypes()},
		{WithExtendedTypes(), WithNoFastSsz(), WithNoFastHash()},
	} {
		ds := NewDynSsz(nil, opts...)

		absent, err := ds.HashTreeRoot(&optContainer{Opt: nil})
		if err != nil {
			t.Fatalf("absent: %v", err)
		}
		presentZero, err := ds.HashTreeRoot(&optContainer{Opt: &zero})
		if err != nil {
			t.Fatalf("present zero: %v", err)
		}
		presentSet, err := ds.HashTreeRoot(&optContainer{Opt: &set})
		if err != nil {
			t.Fatalf("present value: %v", err)
		}

		if absent == presentZero {
			t.Errorf("absent and present-zero share the root %x", absent)
		}
		if presentZero == presentSet {
			t.Errorf("distinct values share the root %x", presentZero)
		}

		// Both spellings mix in the same presence over the same value, so they
		// differ only on the wire.
		for _, tc := range []struct {
			name string
			opt  *uint32
		}{{"absent", nil}, {"present", &set}} {
			listRoot, err := ds.HashTreeRoot(&optListContainer{Opt: tc.opt})
			if err != nil {
				t.Fatalf("%s optional-list: %v", tc.name, err)
			}
			optRoot, err := ds.HashTreeRoot(&optContainer{Opt: tc.opt})
			if err != nil {
				t.Fatalf("%s optional: %v", tc.name, err)
			}
			if listRoot != optRoot {
				t.Errorf("%s: optional root %x differs from optional-list %x", tc.name, optRoot, listRoot)
			}
		}
	}
}

// A tag names one dimension per level of nesting. A type with no element is
// where they run out; a name past that point is dropped, and the type encodes
// like its plainly tagged twin.
func TestSurplusTypeDimensionIgnored(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	t.Run("past a basic element", func(t *testing.T) {
		surplus := &struct {
			F []uint64 `ssz-max:"8" ssz-type:"list,uint64,uint32"`
		}{F: []uint64{1, 2, 3}}
		plain := &struct {
			F []uint64 `ssz-max:"8"`
		}{F: []uint64{1, 2, 3}}
		surplusRoot, err := ds.HashTreeRoot(surplus)
		if err != nil {
			t.Fatalf("surplus: %v", err)
		}
		plainRoot, err := ds.HashTreeRoot(plain)
		if err != nil {
			t.Fatalf("plain: %v", err)
		}
		if surplusRoot != plainRoot {
			t.Errorf("root %x != plain root %x", surplusRoot, plainRoot)
		}
	})

	t.Run("past a container", func(t *testing.T) {
		type inner struct{ A uint64 }
		surplus := &struct {
			F []inner `ssz-max:"8" ssz-type:"list,container,uint64"`
		}{F: []inner{{A: 7}}}
		plain := &struct {
			F []inner `ssz-max:"8"`
		}{F: []inner{{A: 7}}}
		surplusRoot, err := ds.HashTreeRoot(surplus)
		if err != nil {
			t.Fatalf("surplus: %v", err)
		}
		plainRoot, err := ds.HashTreeRoot(plain)
		if err != nil {
			t.Fatalf("plain: %v", err)
		}
		if surplusRoot != plainRoot {
			t.Errorf("root %x != plain root %x", surplusRoot, plainRoot)
		}
	})

	// One dimension per level is what the type has, so these stand.
	for _, tt := range []struct {
		name  string
		value any
	}{
		{"exactly as many as the type nests", &struct {
			F [][]uint64 `ssz-max:"8,8" ssz-type:"list,list,uint64"`
		}{}},
		{"fewer than the type nests", &struct {
			F [][]uint64 `ssz-max:"8,8" ssz-type:"list"`
		}{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := ds.ValidateType(reflect.TypeOf(tt.value).Elem()); err != nil {
				t.Errorf("a tag matching the type must be accepted: %v", err)
			}
		})
	}
}

// A dimension whose length is fixed has no capacity to bound, so a limit
// declared for it describes nothing. It used to be accepted and ignored, which
// reads as a bounded list to whoever wrote the tag while the field encodes as a
// vector.
//
// The rule is per dimension: the common fastssz shape puts the limit on an
// outer list and a length on the inner element, and has to keep working.
func TestMaxOnFixedDimensionRejected(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	rejected := []struct {
		name  string
		value any
	}{
		{"ssz-size and ssz-max on one dimension", &struct {
			F []byte `ssz-size:"4" ssz-max:"8"`
		}{F: []byte{1, 2, 3, 4}}},
		{"limit on a fixed Go array", &struct {
			F [8]uint64 `ssz-max:"4"`
		}{}},
		{"limit on a sized inner dimension", &struct {
			F [][]byte `ssz-size:"?,32" ssz-max:"64,128"`
		}{}},
	}

	for _, tt := range rejected {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ds.MarshalSSZ(tt.value)
			if !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Errorf("err = %v, want ErrInvalidConstraint", err)
			}
		})
	}

	accepted := []struct {
		name  string
		value any
	}{
		{"list of fixed-size elements", &struct {
			F [][32]byte `ssz-size:"?,32" ssz-max:"64"`
		}{F: [][32]byte{{1}}}},
		{"limit equal to the fixed length", &struct {
			F [8]uint64 `ssz-max:"8"`
		}{}},
		{"limit repeated for the inner vector in both families", &struct {
			// Tags are positional, so bounding the outer list makes both
			// families name the inner dimension; repeating the vector's own
			// length there states what the type already says.
			F [][48]byte `ssz-size:"?,48" ssz-max:"64,48"`
		}{F: [][48]byte{{1}}}},
		{"equal size and max on a slice dimension", &struct {
			F []byte `ssz-size:"4" ssz-max:"4"`
		}{F: []byte{1, 2, 3, 4}}},
		{"list of sized slices", &struct {
			F [][]byte `ssz-size:"?,32" ssz-max:"64"`
		}{F: [][]byte{make([]byte, 32)}}},
		{"array of bounded lists", &struct {
			F [2][]uint16 `ssz-max:"?,64"`
		}{}},
	}

	for _, tt := range accepted {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ds.MarshalSSZ(tt.value); err != nil {
				t.Errorf("a limit on the dimension that has capacity must be accepted: %v", err)
			}
		})
	}
}

// A list of optionals interleaves deferred child subtrees (present elements)
// with raw zero chunks (nil elements) in the incremental hasher; the roots
// must match an independent manual merkleization for every ordering.
func TestHashTreeRootOptionalListOrdering(t *testing.T) {
	type optInner struct {
		A uint64
		B uint64
	}
	type optList struct {
		L []*optInner `ssz-max:"16" ssz-type:"?,optional"`
	}

	hashPair := func(a, b [32]byte) [32]byte {
		var buf [64]byte
		copy(buf[:32], a[:])
		copy(buf[32:], b[:])
		return sha256.Sum256(buf[:])
	}
	chunkU64 := func(v uint64) [32]byte {
		var c [32]byte
		binary.LittleEndian.PutUint64(c[:8], v)
		return c
	}
	manualRoot := func(elems []*optInner) [32]byte {
		leaves := make([][32]byte, 16)
		for i, e := range elems {
			// Every optional commits to its presence, so a nil element is a
			// zero chunk with 0 mixed in -- distinct from the zero leaves that
			// pad the list out to its limit.
			var valueRoot [32]byte
			present := uint64(0)
			if e != nil {
				valueRoot = hashPair(chunkU64(e.A), chunkU64(e.B))
				present = 1
			}
			leaves[i] = hashPair(valueRoot, chunkU64(present))
		}
		level := leaves
		for len(level) > 1 {
			next := make([][32]byte, len(level)/2)
			for i := range next {
				next[i] = hashPair(level[2*i], level[2*i+1])
			}
			level = next
		}
		return hashPair(level[0], chunkU64(uint64(len(elems))))
	}

	ds := NewDynSsz(nil, WithExtendedTypes())
	cases := [][]*optInner{
		{{A: 1, B: 2}, nil},
		{nil, {A: 1, B: 2}},
		{{A: 1, B: 2}, nil, {A: 3, B: 4}},
		{{A: 1, B: 2}, {A: 3, B: 4}},
		{nil, nil},
	}
	for _, c := range cases {
		got, err := ds.HashTreeRoot(&optList{L: c})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if want := manualRoot(c); got != want {
			t.Errorf("case %v: got %x want %x", c, got[:8], want[:8])
		}
	}
}

// Spec expressions restricted to the arithmetic subset evaluate with exact
// uint64 arithmetic (full precision beyond 2^53); division rounds up (ceil),
// since partial bytes/bits cannot be serialized.
func TestResolveSpecValueIntegerExpressions(t *testing.T) {
	big := uint64(1) << 53
	ds := NewDynSsz(map[string]any{
		"BIG": big,
		"A":   uint64(10),
		"B":   uint64(3),
	})

	cases := []struct {
		expr     string
		resolved bool
		value    uint64
	}{
		{"BIG + 1", true, big + 1},
		{"BIG * 2 + 1", true, big*2 + 1},
		{"(A + B) * 2", true, 26},
		{"A / B", true, 4},  // ceil division
		{"12 / B", true, 4}, // exact division stays exact
		{"A % B", true, 1},
		{"A - B", true, 7},
		{"UNDEFINED + 1", false, 0}, // unknown identifier -> static fallback
	}
	for _, tc := range cases {
		ok, val, err := ds.ResolveSpecValue(tc.expr)
		if err != nil {
			t.Errorf("%q: unexpected error: %v", tc.expr, err)
			continue
		}
		if ok != tc.resolved || (ok && val != tc.value) {
			t.Errorf("%q: got ok=%v val=%d, want ok=%v val=%d", tc.expr, ok, val, tc.resolved, tc.value)
		}
	}

	// genuine evaluation errors
	for _, expr := range []string{"A / 0", "A % 0", "B - A", "BIG * BIG * BIG"} {
		if _, _, err := ds.ResolveSpecValue(expr); err == nil {
			t.Errorf("%q: expected error", expr)
		}
	}

	// expressions beyond the integer arithmetic subset are rejected
	for _, expr := range []string{"A > B ? A : B", "A == B", "A << 2"} {
		if _, _, err := ds.ResolveSpecValue(expr); err == nil {
			t.Errorf("%q: expected unsupported-expression error", expr)
		}
	}
}

// MarshalSSZ / MarshalSSZTo must enforce the same size ceiling SizeSSZ does,
// so a tiny input with a large ssz-size cannot force a giant allocation that
// SizeSSZ would reject.
// SSZ sizes are uint32 (offsets are 4 bytes), so a size above MaxInt32 is
// valid on 64-bit and must be accepted by SizeSSZ and the encode paths; only
// 32-bit platforms (where int cannot hold it) reject it.
func TestSizeAboveMaxInt32(t *testing.T) {
	type bigVec struct {
		V []byte `ssz-size:"2147483648"` // 2^31, just over MaxInt32
	}
	ds := NewDynSsz(nil)
	v := &bigVec{V: []byte{1, 2}}

	size, err := ds.SizeSSZ(v)
	if math.MaxInt == math.MaxInt32 {
		if err == nil {
			t.Fatal("expected SizeSSZ to reject a >MaxInt32 size on a 32-bit platform")
		}
		return
	}

	// 64-bit: the size is representable and must be reported exactly. Compare
	// via int64 so the literal does not overflow int at compile time on 32-bit
	// (this branch is unreachable there).
	if err != nil {
		t.Fatalf("SizeSSZ rejected a valid >MaxInt32 size on 64-bit: %v", err)
	}
	if int64(size) != int64(2147483648) {
		t.Fatalf("expected size 2147483648, got %d", size)
	}

	// Streaming marshal must produce the full padded output without a giant
	// buffer allocation; the trailing zero-padding is discarded to io.Discard.
	if err := ds.MarshalSSZWriter(v, io.Discard); err != nil {
		t.Fatalf("MarshalSSZWriter of a >MaxInt32 vector failed: %v", err)
	}
}

// delegationProbe is an ordinary container (one uint64 field) that also
// implements the generated Dynamic* SSZ methods with a deliberately
// non-canonical encoding. This lets a test tell which engine ran: delegation
// yields the sentinel output, while the reflection walk yields the canonical
// little-endian encoding of V.
type delegationProbe struct {
	V uint64
}

// delegationSentinel is the fixed output the delegated methods produce. Its
// length differs from the 8-byte reflection encoding so both size and content
// distinguish the two paths.
var delegationSentinel = []byte{0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB}

func (p *delegationProbe) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return len(delegationSentinel) }

func (p *delegationProbe) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, delegationSentinel...), nil
}

// UnmarshalSSZDyn ignores the input and stores a marker, so a decode that ran
// through delegation is distinguishable from a reflection decode of the input.
func (p *delegationProbe) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error {
	p.V = 0xDECABE
	return nil
}

func (p *delegationProbe) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(0xDEAD)
	return nil
}

// TestNoDelegationForcesReflection verifies that WithNoDelegation bypasses a
// type's own generated Dynamic* methods and drives every operation through the
// reflection engine.
func TestNoDelegationForcesReflection(t *testing.T) {
	const v = uint64(0x0102030405060708)
	canonical := binary.LittleEndian.AppendUint64(nil, v)

	dsDelegate := NewDynSsz(nil)
	dsReflect := NewDynSsz(nil, WithNoDelegation())

	// Marshal + Size: delegation yields the sentinel, reflection the canonical
	// little-endian field encoding.
	if got, err := dsDelegate.MarshalSSZ(&delegationProbe{V: v}); err != nil || !bytes.Equal(got, delegationSentinel) {
		t.Fatalf("delegating MarshalSSZ = %x, err %v; want sentinel", got, err)
	}
	if got, err := dsReflect.MarshalSSZ(&delegationProbe{V: v}); err != nil || !bytes.Equal(got, canonical) {
		t.Fatalf("WithNoDelegation MarshalSSZ = %x, err %v; want %x (reflection)", got, err, canonical)
	}
	if got, _ := dsDelegate.SizeSSZ(&delegationProbe{V: v}); got != len(delegationSentinel) {
		t.Fatalf("delegating SizeSSZ = %d; want %d", got, len(delegationSentinel))
	}
	if got, _ := dsReflect.SizeSSZ(&delegationProbe{V: v}); got != len(canonical) {
		t.Fatalf("WithNoDelegation SizeSSZ = %d; want %d (reflection)", got, len(canonical))
	}

	// Unmarshal: delegation stores the marker, reflection decodes the input.
	var pDelegate, pReflect delegationProbe
	if err := dsDelegate.UnmarshalSSZ(&pDelegate, canonical); err != nil || pDelegate.V != 0xDECABE {
		t.Fatalf("delegating UnmarshalSSZ V = %#x, err %v; want marker", pDelegate.V, err)
	}
	if err := dsReflect.UnmarshalSSZ(&pReflect, canonical); err != nil || pReflect.V != v {
		t.Fatalf("WithNoDelegation UnmarshalSSZ V = %#x, err %v; want %#x (reflection)", pReflect.V, err, v)
	}

	// HashTreeRoot: the two paths produce different roots.
	rootDelegate, err := dsDelegate.HashTreeRoot(&delegationProbe{V: v})
	if err != nil {
		t.Fatalf("delegating HashTreeRoot: %v", err)
	}
	rootReflect, err := dsReflect.HashTreeRoot(&delegationProbe{V: v})
	if err != nil {
		t.Fatalf("WithNoDelegation HashTreeRoot: %v", err)
	}
	if rootDelegate == rootReflect {
		t.Fatalf("HashTreeRoot did not switch engines: both roots %x", rootDelegate)
	}
	if !bytes.Equal(rootReflect[:8], canonical) {
		t.Fatalf("WithNoDelegation HashTreeRoot = %x; want field %x in the first chunk", rootReflect, canonical)
	}
}

var (
	customFastMarker = []byte{0xFA, 0xFA, 0xFA, 0xFA}
	customDynMarker  = []byte{0xD9, 0xD9, 0xD9, 0xD9, 0xD9, 0xD9, 0xD9, 0xD9}
)

// customBoth is a custom SSZ type implementing both the fastssz and the dynssz
// method sets with distinct outputs, so a test can tell which one an engine
// chose.
type customBoth struct{ V uint64 }

var _ = sszutils.Annotate[customBoth](`ssz-type:"custom"`)

func (c *customBoth) MarshalSSZTo(buf []byte) ([]byte, error) {
	return append(buf, customFastMarker...), nil
}
func (c *customBoth) MarshalSSZ() ([]byte, error) {
	return append([]byte(nil), customFastMarker...), nil
}
func (c *customBoth) SizeSSZ() int                    { return len(customFastMarker) }
func (c *customBoth) UnmarshalSSZ(_ []byte) error     { c.V = 0xFA; return nil }
func (c *customBoth) HashTreeRoot() ([32]byte, error) { var r [32]byte; r[0] = 0xFA; return r, nil }

func (c *customBoth) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return len(customDynMarker) }
func (c *customBoth) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, customDynMarker...), nil
}
func (c *customBoth) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { c.V = 0xD9; return nil }
func (c *customBoth) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(0xD9)
	return nil
}

// customDynOnly is a custom SSZ type that provides only the dynssz method set —
// no fastssz methods at all — which the type cache must accept.
type customDynOnly struct{ V uint64 }

var _ = sszutils.Annotate[customDynOnly](`ssz-type:"custom"`)

func (c *customDynOnly) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return len(customDynMarker) }
func (c *customDynOnly) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, customDynMarker...), nil
}
func (c *customDynOnly) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error {
	c.V = 0xD9
	return nil
}
func (c *customDynOnly) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(0xD9)
	return nil
}

// Holders embed the custom types as a field so the operation runs through the
// reflection walk's custom-type path (a top-level custom value would instead be
// dispatched directly to its own method, bypassing both the type-cache
// validation and the fastssz/dynssz selection under test).
type (
	customBothHolder    struct{ C customBoth }
	customDynOnlyHolder struct{ C customDynOnly }
)

// TestCustomTypeFastsszOrDynssz covers the custom-type contract: a custom type
// may implement either the fastssz or the dynssz methods per operation (at least
// one each), and when both are present the spec-aware dynssz methods win.
func TestCustomTypeFastsszOrDynssz(t *testing.T) {
	ds := NewDynSsz(nil)

	// A custom type providing only dynssz methods is accepted and usable.
	dynEnc, err := ds.MarshalSSZ(&customDynOnlyHolder{})
	if err != nil {
		t.Fatalf("dynssz-only custom rejected: %v", err)
	}
	if !bytes.Contains(dynEnc, customDynMarker) {
		t.Fatalf("dynssz-only custom marshal = %x, want it to contain %x", dynEnc, customDynMarker)
	}

	// A custom type implementing both prefers its dynssz methods across marshal,
	// size and unmarshal.
	enc, err := ds.MarshalSSZ(&customBothHolder{})
	if err != nil {
		t.Fatalf("custom MarshalSSZ failed: %v", err)
	}
	if !bytes.Contains(enc, customDynMarker) || bytes.Contains(enc, customFastMarker) {
		t.Fatalf("custom marshal = %x, want dynssz output %x (not fastssz %x)", enc, customDynMarker, customFastMarker)
	}

	var back customBothHolder
	if err := ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Fatalf("custom UnmarshalSSZ failed: %v", err)
	}
	if back.C.V != 0xD9 {
		t.Fatalf("custom UnmarshalSSZ used marker %#x, want dynssz marker 0xD9", back.C.V)
	}
}

// TestFloat32SignalingNaNPreserved verifies the reflection engine preserves a
// float32's exact bit pattern across marshal/unmarshal/hash instead of
// normalizing a signaling NaN's payload through a float64 round-trip (which
// diverged from the generated code).
func TestFloat32SignalingNaNPreserved(t *testing.T) {
	ds := NewDynSsz(nil, WithExtendedTypes())

	type holder struct {
		F float32
	}
	const sigBits = uint32(0xffa045d0) // signaling NaN: exponent all-ones, quiet bit clear

	enc, err := ds.MarshalSSZ(&holder{F: math.Float32frombits(sigBits)})
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	if got := binary.LittleEndian.Uint32(enc); got != sigBits {
		t.Fatalf("marshal normalized the NaN: got %08x, want %08x", got, sigBits)
	}

	var back holder
	if err := ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Fatalf("UnmarshalSSZ: %v", err)
	}
	if got := math.Float32bits(back.F); got != sigBits {
		t.Fatalf("unmarshal normalized the NaN: got %08x, want %08x", got, sigBits)
	}
}

// TestReflectionCoverageEdges exercises the custom-type hashing preference, the
// pointer-to-fixed-vector reflection path, and the unknown-size streaming
// unmarshal entry point.
func TestReflectionCoverageEdges(t *testing.T) {
	ds := NewDynSsz(nil)

	// A custom type hashed through a container prefers its dynssz hasher.
	if _, err := ds.HashTreeRoot(&customBothHolder{}); err != nil {
		t.Fatalf("custom container HashTreeRoot: %v", err)
	}

	// A pointer to a fixed vector round-trips through the reflection vector path.
	type ptrVec struct {
		F *[]uint16 `ssz-size:"2"`
	}
	v := []uint16{7, 8}
	enc, err := ds.MarshalSSZ(&ptrVec{F: &v})
	if err != nil {
		t.Fatalf("marshal ptrVec: %v", err)
	}
	var back ptrVec
	if err := ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Fatalf("unmarshal ptrVec: %v", err)
	}
	if back.F == nil || len(*back.F) != 2 || (*back.F)[0] != 7 || (*back.F)[1] != 8 {
		t.Fatalf("ptrVec round-trip lost data: %+v", back.F)
	}

	// Unknown-size streaming unmarshal (size < 0) reads the whole stream and
	// decodes through the buffer path.
	var back2 ptrVec
	if err := ds.UnmarshalSSZReader(&back2, bytes.NewReader(enc), -1); err != nil {
		t.Fatalf("UnmarshalSSZReader(size=-1): %v", err)
	}
	if back2.F == nil || len(*back2.F) != 2 {
		t.Fatalf("unknown-size reader lost data: %+v", back2.F)
	}
}

// topViewSentinel is a valid reflection container whose top-level DynamicView*
// methods emit sentinels the reflection walk never produces, so a
// WithNoDelegation DynSsz must ignore them and encode/size/hash the fields by
// reflection instead.
type topViewSentinel struct {
	A uint32
	B uint16
}

func (v *topViewSentinel) MarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	return func(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
		return append(buf, 0xDE, 0xAD), nil
	}
}

func (v *topViewSentinel) MarshalSSZEncoderView(any) func(sszutils.DynamicSpecs, sszutils.Encoder) error {
	return func(_ sszutils.DynamicSpecs, enc sszutils.Encoder) error {
		enc.EncodeBytes([]byte{0xDE, 0xAD})
		return nil
	}
}

func (v *topViewSentinel) SizeSSZDynView(any) func(sszutils.DynamicSpecs) int {
	return func(_ sszutils.DynamicSpecs) int { return 2 }
}

func (v *topViewSentinel) UnmarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) error {
	return func(_ sszutils.DynamicSpecs, _ []byte) error {
		return errors.New("sentinel view unmarshaler")
	}
}

func (v *topViewSentinel) UnmarshalSSZDecoderView(any) func(sszutils.DynamicSpecs, sszutils.Decoder) error {
	return func(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
		return errors.New("sentinel view decoder")
	}
}

func (v *topViewSentinel) HashTreeRootWithDynView(any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
		hh.PutUint8(0xEE)
		return nil
	}
}

// WithNoDelegation must also apply to the top-level view-descriptor dispatch,
// not only to plain (non-view) delegation, so generated view code can be
// validated against the reflection engine.
func TestNoDelegationBypassesTopLevelViewMethods(t *testing.T) {
	src := &topViewSentinel{A: 0x11223344, B: 0x5566}
	view := &topViewSentinel{}
	del := NewDynSsz(nil)
	nodel := NewDynSsz(nil, WithNoDelegation())

	want := []byte{0x44, 0x33, 0x22, 0x11, 0x66, 0x55}

	// Delegating dispatch hits the sentinel view methods.
	if got, err := del.MarshalSSZ(src, WithViewDescriptor(view)); err != nil || !bytes.Equal(got, []byte{0xDE, 0xAD}) {
		t.Fatalf("delegating marshal = %x, %v; want sentinel", got, err)
	}
	if got, err := del.MarshalSSZTo(src, nil, WithViewDescriptor(view)); err != nil || !bytes.Equal(got, []byte{0xDE, 0xAD}) {
		t.Fatalf("delegating marshalTo = %x, %v; want sentinel", got, err)
	}
	if sz, err := del.SizeSSZ(src, WithViewDescriptor(view)); err != nil || sz != 2 {
		t.Fatalf("delegating size = %d, %v; want 2", sz, err)
	}

	// No delegation: reflection encodes/sizes the actual fields.
	if got, err := nodel.MarshalSSZ(src, WithViewDescriptor(view)); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("no-delegation marshal = %x, %v; want %x", got, err, want)
	}
	if got, err := nodel.MarshalSSZTo(src, nil, WithViewDescriptor(view)); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("no-delegation marshalTo = %x, %v; want %x", got, err, want)
	}
	if sz, err := nodel.SizeSSZ(src, WithViewDescriptor(view)); err != nil || sz != len(want) {
		t.Fatalf("no-delegation size = %d, %v; want %d", sz, err, len(want))
	}

	// Stream marshal (top-level DynamicViewEncoder branch).
	var delBuf, nodelBuf bytes.Buffer
	if err := del.MarshalSSZWriter(src, &delBuf, WithViewDescriptor(view)); err != nil || !bytes.Equal(delBuf.Bytes(), []byte{0xDE, 0xAD}) {
		t.Fatalf("delegating stream marshal = %x, %v; want sentinel", delBuf.Bytes(), err)
	}
	if err := nodel.MarshalSSZWriter(src, &nodelBuf, WithViewDescriptor(view)); err != nil || !bytes.Equal(nodelBuf.Bytes(), want) {
		t.Fatalf("no-delegation stream marshal = %x, %v; want %x", nodelBuf.Bytes(), err, want)
	}

	// Unmarshal, buffer and reader paths: delegation surfaces the sentinel view
	// errors; no-delegation decodes the fields by reflection.
	var d1, n1, d2, n2 topViewSentinel
	if err := del.UnmarshalSSZ(&d1, want, WithViewDescriptor(view)); err == nil {
		t.Fatal("delegating unmarshal should surface the sentinel view unmarshaler error")
	}
	if err := nodel.UnmarshalSSZ(&n1, want, WithViewDescriptor(view)); err != nil || n1.A != 0x11223344 || n1.B != 0x5566 {
		t.Fatalf("no-delegation unmarshal = %+v, %v", n1, err)
	}
	if err := del.UnmarshalSSZReader(&d2, bytes.NewReader(want), len(want), WithViewDescriptor(view)); err == nil {
		t.Fatal("delegating reader unmarshal should surface the sentinel view decoder error")
	}
	if err := nodel.UnmarshalSSZReader(&n2, bytes.NewReader(want), len(want), WithViewDescriptor(view)); err != nil || n2.A != 0x11223344 || n2.B != 0x5566 {
		t.Fatalf("no-delegation reader unmarshal = %+v, %v", n2, err)
	}

	// Hash tree root: the sentinel and reflection roots differ, and the
	// no-delegation view root matches the plain reflection root of the fields.
	delRoot, err := del.HashTreeRoot(src, WithViewDescriptor(view))
	if err != nil {
		t.Fatalf("delegating htr: %v", err)
	}
	nodelRoot, err := nodel.HashTreeRoot(src, WithViewDescriptor(view))
	if err != nil {
		t.Fatalf("no-delegation htr: %v", err)
	}
	if delRoot == nodelRoot {
		t.Fatal("no-delegation htr must differ from the sentinel view root")
	}
	plainRoot, err := nodel.HashTreeRoot(src)
	if err != nil {
		t.Fatalf("plain htr: %v", err)
	}
	if nodelRoot != plainRoot {
		t.Fatalf("no-delegation view htr %x != plain reflection htr %x", nodelRoot, plainRoot)
	}
}

// A vector whose Go slice is shorter than its declared length is zero-padded;
// the zero value of an optional or optional-list element is the nil pointer, so
// the padding is absent optionals on every pass: SizeSSZ, the buffer
// marshalers, the stream writer and the hasher agree with the value that spells
// the nil elements out.
func TestOptionalVectorPaddingSizeAgreement(t *testing.T) {
	type T struct {
		V    []*uint64 `ssz-size:"4" ssz-type:"vector,optional"`
		L    []*uint64 `ssz-size:"4" ssz-type:"vector,optional-list"`
		Tail []byte    `ssz-max:"64"`
	}
	ds := NewDynSsz(nil, WithExtendedTypes())

	val, zero := uint64(7), uint64(0)
	absent := []*uint64{nil, nil, nil, nil}
	cases := []struct {
		name    string
		v       *T
		full    *T
		present *T
	}{
		{
			"empty",
			&T{Tail: []byte{0xAA}},
			&T{V: absent, L: absent, Tail: []byte{0xAA}},
			&T{V: []*uint64{&zero, &zero, &zero, &zero}, L: []*uint64{&zero, &zero, &zero, &zero}, Tail: []byte{0xAA}},
		},
		{
			"partial",
			&T{V: []*uint64{&val}, L: []*uint64{&val}, Tail: []byte{0xAA, 0xBB}},
			&T{V: []*uint64{&val, nil, nil, nil}, L: []*uint64{&val, nil, nil, nil}, Tail: []byte{0xAA, 0xBB}},
			&T{V: []*uint64{&val, &zero, &zero, &zero}, L: []*uint64{&val, &zero, &zero, &zero}, Tail: []byte{0xAA, 0xBB}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			size, err := ds.SizeSSZ(tc.v)
			if err != nil {
				t.Fatalf("SizeSSZ: %v", err)
			}
			enc, err := ds.MarshalSSZ(tc.v)
			if err != nil {
				t.Fatalf("MarshalSSZ: %v", err)
			}
			if len(enc) != size {
				t.Errorf("MarshalSSZ produced %d bytes, SizeSSZ said %d", len(enc), size)
			}

			to, err := ds.MarshalSSZTo(tc.v, make([]byte, 0, 8192))
			if err != nil {
				t.Fatalf("MarshalSSZTo: %v", err)
			}
			if !bytes.Equal(to, enc) {
				t.Errorf("MarshalSSZTo diverges from MarshalSSZ:\n  to:  %x\n  ssz: %x", to, enc)
			}

			var w bytes.Buffer
			if err = ds.MarshalSSZWriter(tc.v, &w); err != nil {
				t.Fatalf("MarshalSSZWriter: %v", err)
			}
			if !bytes.Equal(w.Bytes(), enc) {
				t.Errorf("MarshalSSZWriter diverges from MarshalSSZ:\n  wr:  %x\n  ssz: %x", w.Bytes(), enc)
			}

			full, err := ds.MarshalSSZ(tc.full)
			if err != nil {
				t.Fatalf("MarshalSSZ of the spelled-out value: %v", err)
			}
			if !bytes.Equal(enc, full) {
				t.Errorf("short slice encoded %x, want the absent padding %x", enc, full)
			}

			root, err := ds.HashTreeRoot(tc.v)
			if err != nil {
				t.Fatalf("HashTreeRoot: %v", err)
			}
			fullRoot, err := ds.HashTreeRoot(tc.full)
			if err != nil {
				t.Fatalf("HashTreeRoot of the spelled-out value: %v", err)
			}
			if root != fullRoot {
				t.Errorf("short slice root %x, want the absent padding root %x", root, fullRoot)
			}
			presentRoot, err := ds.HashTreeRoot(tc.present)
			if err != nil {
				t.Fatalf("HashTreeRoot of present zeros: %v", err)
			}
			if root == presentRoot {
				t.Errorf("short slice root %x equals the root of present zero elements", root)
			}

			var dst T
			if err = ds.UnmarshalSSZ(&dst, enc); err != nil {
				t.Fatalf("roundtrip decode: %v", err)
			}
			dstRoot, err := ds.HashTreeRoot(&dst)
			if err != nil {
				t.Fatalf("HashTreeRoot of the decoded value: %v", err)
			}
			if dstRoot != root {
				t.Errorf("decoded value root %x, want %x", dstRoot, root)
			}
		})
	}

	// A typed nil root is the zero value: every vector element is absent.
	t.Run("nil root", func(t *testing.T) {
		enc, err := ds.MarshalSSZ((*T)(nil))
		if err != nil {
			t.Fatalf("MarshalSSZ: %v", err)
		}
		full, err := ds.MarshalSSZ(&T{V: absent, L: absent})
		if err != nil {
			t.Fatalf("MarshalSSZ of the spelled-out value: %v", err)
		}
		if !bytes.Equal(enc, full) {
			t.Errorf("nil root encoded %x, want %x", enc, full)
		}
		root, err := ds.HashTreeRoot((*T)(nil))
		if err != nil {
			t.Fatalf("HashTreeRoot: %v", err)
		}
		fullRoot, err := ds.HashTreeRoot(&T{V: absent, L: absent})
		if err != nil {
			t.Fatalf("HashTreeRoot of the spelled-out value: %v", err)
		}
		if root != fullRoot {
			t.Errorf("nil root hashed to %x, want %x", root, fullRoot)
		}
	})
}

// Descriptor byte sizes are uint32; products and sums that wrap must be
// rejected at descriptor build instead of feeding wrapped sizes into length
// checks and allocations.
func TestDescriptorSizeOverflowRejected(t *testing.T) {
	ds := NewDynSsz(nil)

	t.Run("vector product exceeds platform range", func(t *testing.T) {
		// 8 (uint64) * 2^60 == 2^63, past the platform integer range.
		type T struct {
			L [][]uint64 `ssz-max:"10" ssz-size:"?,1152921504606846976"`
		}
		var v T
		err := ds.UnmarshalSSZ(&v, []byte{4, 0, 0, 0, 0, 0, 0, 0})
		if err == nil {
			t.Fatal("expected descriptor error for overflowing vector size")
		}
	})

	t.Run("vector in container", func(t *testing.T) {
		type T struct {
			A uint64
			V []uint64 `ssz-size:"1152921504606846976"`
			B uint64
		}
		var v T
		err := ds.UnmarshalSSZ(&v, make([]byte, 16))
		if err == nil {
			t.Fatal("expected descriptor error for overflowing vector size")
		}
	})

	t.Run("container sum exceeds platform range", func(t *testing.T) {
		// Each field fits the platform range, the sum does not.
		type T struct {
			A []byte `ssz-size:"4611686018427387904"`
			B []byte `ssz-size:"4611686018427387904"`
		}
		var v T
		err := ds.UnmarshalSSZ(&v, make([]byte, 16))
		if err == nil {
			t.Fatal("expected descriptor error for overflowing container size")
		}
	})

	t.Run("multi-dim product exceeds platform range", func(t *testing.T) {
		// 8 * 2^30 * 2^30 == 2^63; each nesting level guards its own product,
		// and ValidateType shares the guarded build path.
		type T struct {
			V [][]uint64 `ssz-size:"1073741824,1073741824"`
		}
		if err := ds.ValidateType(reflect.TypeOf(T{})); err == nil {
			t.Fatal("ValidateType should reject the overflowing multi-dim size")
		}
		var v T
		if err := ds.UnmarshalSSZ(&v, make([]byte, 8)); err == nil {
			t.Fatal("expected descriptor error for overflowing multi-dim size")
		}
	})

	t.Run("three-dim product exceeds platform range", func(t *testing.T) {
		// 4 * 2^21 * 2^21 * 2^21 == 2^65 overflows at the outermost level.
		type T struct {
			V [][][]uint32 `ssz-size:"2097152,2097152,2097152"`
		}
		if err := ds.ValidateType(reflect.TypeOf(T{})); err == nil {
			t.Fatal("ValidateType should reject the overflowing three-dim size")
		}
	})

	t.Run("sizes up to the SSZ size limit are valid", func(t *testing.T) {
		// 8 * 8191 * 65536 is below 2^32: valid SSZ wherever the platform
		// integer range holds it.
		type T struct {
			V [][]uint64 `ssz-size:"65536,8191"`
		}
		err := ds.ValidateType(reflect.TypeOf(T{}))
		if uint64(8*8191*65536) <= uint64(math.MaxInt) {
			if err != nil {
				t.Fatalf("ValidateType should accept a size within the SSZ size limit: %v", err)
			}
		} else if err == nil {
			t.Fatal("ValidateType should reject a size past the platform range")
		}
	})

	t.Run("a size past the SSZ size limit is refused on every host", func(t *testing.T) {
		// 8 * 8192 * 65536 == 2^32: no 32-bit offset can address past it.
		type T struct {
			V [][]uint64 `ssz-size:"65536,8192"`
		}
		if err := ds.ValidateType(reflect.TypeOf(T{})); err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
			t.Fatalf("ValidateType err = %v, want the SSZ size limit refusal", err)
		}
	})

	t.Run("zero-size list element", func(t *testing.T) {
		// A custom static type whose sizer reports 0 bytes is the only shape
		// that can reach a static zero-size element descriptor; a list of it
		// is undecodable (element count = region / 0) and must be rejected at
		// descriptor build.
		type T struct {
			L []zeroSizeCustom `ssz-max:"4"`
		}
		var v T
		err := ds.UnmarshalSSZ(&v, []byte{4, 0, 0, 0, 1, 2})
		if err == nil {
			t.Fatal("expected error for zero-size list element instead of a divide-by-zero panic")
		}
	})
}

// A bitlist region that cannot hold a valid encoding for the declared limit is
// rejected before it is allocated; on the reader path the region length comes
// from the caller-declared size, so allocating first would let an untrusted
// framing length force an arbitrarily large allocation.
func TestBitlistRegionExceedingLimitRejected(t *testing.T) {
	type T struct {
		B []byte `ssz-type:"bitlist" ssz-max:"64"` // at most 64/8+1 = 9 wire bytes
	}
	ds := NewDynSsz(nil)

	// Buffer path: a 20-byte region can never be a valid Bitlist[64].
	buf := append([]byte{4, 0, 0, 0}, make([]byte, 20)...)
	buf[len(buf)-1] = 0x01
	var dst T
	if err := ds.UnmarshalSSZ(&dst, buf); err == nil {
		t.Error("UnmarshalSSZ: expected error for bitlist region exceeding the limit")
	}

	// Reader path: 4 real bytes with a 400 MiB declared size.
	err := ds.UnmarshalSSZReader(&dst, bytes.NewReader([]byte{4, 0, 0, 0}), 400<<20)
	if err == nil {
		t.Error("UnmarshalSSZReader: expected error for bitlist region exceeding the limit")
	}
}

// Decoded time.Time values normalize to UTC in both engines; time.Time
// equality includes the Location, so a Local-zone reflection result would
// compare unequal to the generated decoders' UTC result for the same instant.
func TestTimeDecodeLocationUTC(t *testing.T) {
	type T struct {
		T time.Time
		X uint32
	}
	ds := NewDynSsz(nil, WithNoFastSsz())

	src := &T{T: time.Unix(1234567890, 0).UTC(), X: 7}
	enc, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}

	var dst T
	if err := ds.UnmarshalSSZ(&dst, enc); err != nil {
		t.Fatalf("UnmarshalSSZ: %v", err)
	}
	if dst.T.Location() != time.UTC {
		t.Errorf("decoded location = %v, want UTC", dst.T.Location())
	}
	if dst.T != src.T {
		t.Errorf("decoded time %v != source %v", dst.T, src.T)
	}
}

// HashTreeRoot must never write into the caller's memory: zero padding for a
// short vector goes into a library-owned buffer, and the root of a value must
// not depend on whether its fields alias a shared backing array.
func TestHashTreeRootDoesNotMutateCallerMemory(t *testing.T) {
	type VecHolder struct {
		Data []byte `ssz-size:"32"`
	}
	ds := NewDynSsz(nil)

	backing := make([]byte, 64)
	for i := range backing {
		backing[i] = 0xAA
	}
	before := bytes.Clone(backing)

	if _, err := ds.HashTreeRoot(&VecHolder{Data: backing[:10:64]}); err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	if !bytes.Equal(backing, before) {
		t.Fatalf("HashTreeRoot mutated caller memory:\n before: %x\n after:  %x", before, backing)
	}

	type TwoShortVecs struct {
		V []byte `ssz-size:"8"`
		W []byte `ssz-size:"8"`
	}
	shared := make([]byte, 32)
	for i := range shared {
		shared[i] = 0xAB
	}
	aliased := &TwoShortVecs{V: shared[0:2:32], W: shared[4:12:32]}
	unaliased := &TwoShortVecs{V: []byte{0xAB, 0xAB}, W: bytes.Repeat([]byte{0xAB}, 8)}

	rootA, err := ds.HashTreeRoot(aliased)
	if err != nil {
		t.Fatalf("HashTreeRoot aliased: %v", err)
	}
	rootU, err := ds.HashTreeRoot(unaliased)
	if err != nil {
		t.Fatalf("HashTreeRoot unaliased: %v", err)
	}
	if rootA != rootU {
		t.Errorf("aliasing changed the root of logically identical values: %x != %x", rootA, rootU)
	}
}

// A size dimension has one unit: the static and dynamic size tags must both
// be spelled in bits or both in bytes, whether or not the dynamic value
// resolves. Matching units resolve to the dynamic value in that unit.
func TestSizeTagUnitMerge(t *testing.T) {
	type bitsBoth struct {
		V []byte `ssz-type:"bitvector" ssz-bitsize:"64" dynssz-bitsize:"S"`
	}
	type bytesBoth struct {
		V []byte `ssz-size:"8" dynssz-size:"S"`
	}
	for _, s := range []uint64{63, 64, 65} {
		ds := NewDynSsz(map[string]any{"S": s})
		if sz, err := ds.SizeSSZ(&bitsBoth{}); err != nil || sz != int((s+7)/8) {
			t.Errorf("bits S=%d: size %d, err %v; want %d bytes", s, sz, err, (s+7)/8)
		}
		if sz, err := ds.SizeSSZ(&bytesBoth{}); err != nil || sz != int(s) {
			t.Errorf("bytes S=%d: size %d, err %v; want %d bytes", s, sz, err, s)
		}
	}

	type bitsThenBytes struct {
		V []byte `ssz-bitsize:"64" dynssz-size:"S"`
	}
	type bytesThenBits struct {
		V []byte `ssz-size:"8" dynssz-bitsize:"S"`
	}
	type bytesThenBitsLiteral struct {
		V []byte `ssz-size:"8" dynssz-bitsize:"64"`
	}
	for name, specs := range map[string]map[string]any{
		"resolved":   {"S": uint64(64)},
		"unresolved": nil,
	} {
		ds := NewDynSsz(specs)
		for _, v := range []any{&bitsThenBytes{}, &bytesThenBits{}, &bytesThenBitsLiteral{}} {
			_, err := ds.SizeSSZ(v)
			if !errors.Is(err, sszutils.ErrInvalidTag) || !strings.Contains(err.Error(), "conflicting size units") {
				t.Errorf("%s %T: err = %v, want conflicting size units", name, v, err)
			}
		}
	}
}

// Value sizing accumulates in uint64 and rejects totals beyond the uint32 SSZ
// size range instead of wrapping; the wrap here involves a runtime slice
// length, so descriptor-build guards cannot catch it.
func TestSizeSSZValueOverflowRejected(t *testing.T) {
	type InnerHuge struct {
		Data []byte `ssz-size:"268435456"`
	}
	type OuterList struct {
		Items []InnerHuge `ssz-max:"64"`
	}
	ds := NewDynSsz(nil)

	sz, err := ds.SizeSSZ(&OuterList{Items: make([]InnerHuge, 1)})
	if err != nil || sz != 4+268435456 {
		t.Fatalf("n=1: size=%d err=%v", sz, err)
	}
	// 17 elements put the total past the SSZ size limit, which the size walk
	// refuses rather than reporting a size no encoding can refer to.
	const total = int64(4) + 17*268435456
	sz, err = ds.SizeSSZ(&OuterList{Items: make([]InnerHuge, 17)})
	if total > sszutils.MaxSszSize {
		if err == nil {
			t.Errorf("n=17: expected the size limit refusal, got size %d", sz)
		}
	} else if err != nil || int64(sz) != total {
		t.Errorf("n=17: size=%d err=%v", sz, err)
	}
}

// SizeSSZ enforces the declared vector length like MarshalSSZ and
// HashTreeRoot do (arrays truncate instead, matching the other passes).
func TestSizeSSZRejectsOverLengthVector(t *testing.T) {
	ds := NewDynSsz(nil)

	type DynElem struct {
		D []byte `ssz-max:"8"`
	}
	type OverVecDyn struct {
		V []DynElem `ssz-size:"2"`
	}
	if _, err := ds.SizeSSZ(&OverVecDyn{V: make([]DynElem, 5)}); err == nil {
		t.Error("SizeSSZ should reject an over-length dynamic-element vector")
	}

	// A fully static field is sized from the descriptor without walking the
	// value, so the over-length slice surfaces at marshal (whose output-length
	// guard also protects the buffer), not in SizeSSZ.
	type OverVecFixed struct {
		V []uint64 `ssz-size:"2"`
	}
	if _, err := ds.MarshalSSZ(&OverVecFixed{V: []uint64{1, 2, 3}}); err == nil {
		t.Error("MarshalSSZ should reject an over-length fixed-element vector")
	}

	type ArrVec struct {
		F [10]uint8 `ssz-size:"5"`
	}
	if sz, err := ds.SizeSSZ(&ArrVec{}); err != nil || sz != 5 {
		t.Errorf("array truncation changed: size=%d err=%v", sz, err)
	}
}

// PromotedInner has its own dynamic SSZ methods and encodes its Seconds field
// big-endian — a layout only its own method produces, so its bytes reveal
// whether the method was used.
type PromotedInner struct{ Seconds uint16 }

func (p *PromotedInner) SizeSSZDyn(sszutils.DynamicSpecs) int { return 2 }
func (p *PromotedInner) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return binary.BigEndian.AppendUint16(buf, p.Seconds), nil
}
func (p *PromotedInner) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) error {
	if len(b) < 2 {
		return fmt.Errorf("short PromotedInner")
	}
	p.Seconds = binary.BigEndian.Uint16(b)
	return nil
}
func (p *PromotedInner) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint16(p.Seconds)
	return nil
}

// PromotedOuter embeds PromotedInner, so Go promotes its SSZ methods. dynssz
// must NOT delegate to the promoted method (which would serialize only the
// embedded Seconds and drop Label); it must walk the struct, delegating to the
// embedded field's own method and encoding Label alongside.
type PromotedOuter struct {
	PromotedInner
	Label uint64
}

func TestEmbeddedPromotionNoFalseDelegation(t *testing.T) {
	ds := NewDynSsz(nil)
	v := &PromotedOuter{PromotedInner: PromotedInner{Seconds: 0x0102}, Label: 0x33}

	size, err := ds.SizeSSZ(v)
	if err != nil || size != 10 {
		t.Fatalf("SizeSSZ = %d, %v; want 10 (2 embedded + 8 label)", size, err)
	}

	enc, err := ds.MarshalSSZ(v)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	if len(enc) != 10 {
		t.Fatalf("encoded %d bytes (%x); want 10 — Label must not be dropped", len(enc), enc)
	}
	// Embedded field encoded via its own (big-endian) method, then Label.
	if enc[0] != 0x01 || enc[1] != 0x02 {
		t.Errorf("embedded field not encoded by its own method: %x", enc[:2])
	}
	if binary.LittleEndian.Uint64(enc[2:]) != 0x33 {
		t.Errorf("Label not encoded: %x", enc[2:])
	}

	var back PromotedOuter
	if err = ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Fatalf("UnmarshalSSZ: %v", err)
	}
	if back != *v {
		t.Errorf("round-trip mismatch: got %+v want %+v", back, *v)
	}

	// HashTreeRoot must succeed and be stable across a round-trip.
	r1, err := ds.HashTreeRoot(v)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	r2, err := ds.HashTreeRoot(&back)
	if err != nil || r1 != r2 {
		t.Errorf("HashTreeRoot unstable across round-trip: %x vs %x (%v)", r1, r2, err)
	}
}

// hugeBits is a bitlist whose limit exceeds the 32-bit int range in bits.
type hugeBits []byte

var _ = sszutils.Annotate[hugeBits](`ssz-type:"bitlist" ssz-max:"2147483648"`)

// A bitlist of exactly 2^31 bits is within its limit on every platform: the
// reflection engine writes, hashes and reads it back.
// raceDetectorEnabled reports whether this binary was built with the race
// detector. A test that walks hundreds of megabytes through a single
// goroutine costs it minutes and gives it nothing to find.
func raceDetectorEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" {
			return setting.Value == "true"
		}
	}
	return false
}

func TestReflectionBitlistBitCountBeyondInt32(t *testing.T) {
	if raceDetectorEnabled() {
		// A quarter-gigabyte bitlist through one goroutine: the race detector
		// multiplies the cost by sixty and has no concurrency to inspect. The
		// builds without it run this in full.
		t.Skip("skipped under the race detector")
	}
	data := make([]byte, (1<<28)+1)
	data[len(data)-1] = 1
	value := hugeBits(data)
	ds := NewDynSsz(nil, WithNoDelegation(), WithNoFastSsz())

	if err := ds.MarshalSSZWriter(&value, io.Discard); err != nil {
		t.Fatalf("MarshalSSZWriter: %v", err)
	}
	size, err := ds.SizeSSZ(&value)
	if err != nil || size != len(data) {
		t.Fatalf("SizeSSZ = %d, %v; want %d", size, err, len(data))
	}

	var want [32]byte
	var pair [64]byte
	for range 23 {
		copy(pair[:32], want[:])
		copy(pair[32:], want[:])
		want = sha256.Sum256(pair[:])
	}
	copy(pair[:32], want[:])
	clear(pair[32:])
	binary.LittleEndian.PutUint64(pair[32:], 1<<31)
	want = sha256.Sum256(pair[:])
	root, err := ds.HashTreeRoot(&value)
	if err != nil || root != want {
		t.Fatalf("HashTreeRoot = %x, %v; want %x", root, err, want)
	}

	var decoded hugeBits
	if err := ds.UnmarshalSSZ(&decoded, data); err != nil || len(decoded) != len(data) {
		t.Fatalf("UnmarshalSSZ = %d bytes, %v; want %d", len(decoded), err, len(data))
	}
}

// promotedViewInner serializes its own B through hand-written view methods
// for promotedViewSchema.
type promotedViewInner struct{ B uint64 }

// promotedViewSchema is the view schema both types are read against.
type promotedViewSchema struct{ B uint64 }

func (i *promotedViewInner) MarshalSSZDynView(view any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	if _, ok := view.(*promotedViewSchema); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
		return binary.LittleEndian.AppendUint64(buf, i.B), nil
	}
}

func (i *promotedViewInner) MarshalSSZEncoderView(view any) func(sszutils.DynamicSpecs, sszutils.Encoder) error {
	if _, ok := view.(*promotedViewSchema); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, enc sszutils.Encoder) error {
		enc.EncodeUint64(i.B)
		return nil
	}
}

func (i *promotedViewInner) UnmarshalSSZDynView(view any) func(sszutils.DynamicSpecs, []byte) error {
	if _, ok := view.(*promotedViewSchema); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, buf []byte) error {
		if len(buf) != 8 {
			return sszutils.ErrUnexpectedEOF
		}
		i.B = binary.LittleEndian.Uint64(buf)
		return nil
	}
}

func (i *promotedViewInner) UnmarshalSSZDecoderView(view any) func(sszutils.DynamicSpecs, sszutils.Decoder) error {
	if _, ok := view.(*promotedViewSchema); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, dec sszutils.Decoder) error {
		v, err := dec.DecodeUint64()
		i.B = v
		return err
	}
}

func (i *promotedViewInner) SizeSSZDynView(view any) func(sszutils.DynamicSpecs) int {
	if _, ok := view.(*promotedViewSchema); !ok {
		return nil
	}
	return func(sszutils.DynamicSpecs) int { return 8 }
}

func (i *promotedViewInner) HashTreeRootWithDynView(view any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	if _, ok := view.(*promotedViewSchema); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
		hh.PutUint64(i.B)
		return nil
	}
}

// promotedViewOuter embeds the inner type and shadows its field, so the view
// schema's B is the outer field while the promoted methods know only the
// inner one.
type promotedViewOuter struct {
	promotedViewInner
	B uint64
}

// A view method promoted from an embedded field is never delegated to: the
// outer struct is walked against the view schema, so its own field is what
// every path serializes, and the embedded type keeps delegating on its own.
func TestEmbeddedPromotionViewMethods(t *testing.T) {
	ds := NewDynSsz(nil)
	view := WithViewDescriptor((*promotedViewSchema)(nil))
	v := &promotedViewOuter{promotedViewInner: promotedViewInner{B: 1}, B: 2}
	want := binary.LittleEndian.AppendUint64(nil, 2)

	enc, err := ds.MarshalSSZ(v, view)
	if err != nil || !bytes.Equal(enc, want) {
		t.Fatalf("MarshalSSZ = %x, %v; want %x", enc, err, want)
	}
	size, err := ds.SizeSSZ(v, view)
	if err != nil || size != 8 {
		t.Fatalf("SizeSSZ = %d, %v; want 8", size, err)
	}
	var stream bytes.Buffer
	if err = ds.MarshalSSZWriter(v, &stream, view); err != nil || !bytes.Equal(stream.Bytes(), want) {
		t.Fatalf("MarshalSSZWriter = %x, %v; want %x", stream.Bytes(), err, want)
	}
	root, err := ds.HashTreeRoot(v, view)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	plainRoot, err := ds.HashTreeRoot(&promotedViewSchema{B: 2})
	if err != nil || root != plainRoot {
		t.Fatalf("HashTreeRoot = %x, %v; want the plain root %x", root, err, plainRoot)
	}

	var back promotedViewOuter
	if err = ds.UnmarshalSSZ(&back, want, view); err != nil {
		t.Fatalf("UnmarshalSSZ: %v", err)
	}
	if back.B != 2 || back.promotedViewInner.B != 0 {
		t.Fatalf("UnmarshalSSZ decoded %+v; want B=2 on the outer field only", back)
	}
	var streamed promotedViewOuter
	if err = ds.UnmarshalSSZReader(&streamed, bytes.NewReader(want), len(want), view); err != nil {
		t.Fatalf("UnmarshalSSZReader: %v", err)
	}
	if streamed.B != 2 || streamed.promotedViewInner.B != 0 {
		t.Fatalf("UnmarshalSSZReader decoded %+v; want B=2 on the outer field only", streamed)
	}

	inner := &promotedViewInner{B: 3}
	encInner, err := ds.MarshalSSZ(inner, view)
	if err != nil || binary.LittleEndian.Uint64(encInner) != 3 {
		t.Fatalf("inner MarshalSSZ = %x, %v; want its own B", encInner, err)
	}
}

// shadowInner is a delegating inner type.
type shadowInner struct{ S uint16 }

func (s *shadowInner) SizeSSZDyn(sszutils.DynamicSpecs) int { return 2 }
func (s *shadowInner) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) {
	return append(b, byte(s.S), byte(s.S>>8)), nil
}
func (s *shadowInner) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) error {
	if len(b) >= 2 {
		s.S = uint16(b[0]) | uint16(b[1])<<8
	}
	return nil
}
func (s *shadowInner) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint16(s.S)
	return nil
}

// shadowOuter embeds shadowInner but declares its OWN full delegation set
// (writing a 3-byte sentinel) and carries no ssz-static annotation. Because its
// methods are real declarations — not promotion wrappers — dynssz must use them
// (the promoted-wrapper detection distinguishes a shadowing declaration from an
// inherited method).
type shadowOuter struct {
	shadowInner
	Label uint64
}

func (o *shadowOuter) SizeSSZDyn(sszutils.DynamicSpecs) int { return 3 }
func (o *shadowOuter) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) {
	return append(b, 0xDE, 0xAD, 0xBE), nil
}
func (o *shadowOuter) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) error { return nil }
func (o *shadowOuter) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutBytes([]byte{0xDE, 0xAD, 0xBE})
	return nil
}

func TestEmbeddedShadowDeclarationDelegates(t *testing.T) {
	ds := NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&shadowOuter{shadowInner: shadowInner{S: 1}, Label: 2})
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	// The outer declares its own method (real source), so it is used even though
	// it also embeds a delegating type and has no ssz-static annotation.
	if len(enc) != 3 || enc[0] != 0xDE || enc[1] != 0xAD || enc[2] != 0xBE {
		t.Fatalf("shadow declaration not used: got %x, want deadbe", enc)
	}
}

// mixedPromotedOuter embeds a delegating type but declares only part of the
// delegation set itself. The declared marshaler must keep delegating while
// the promoted remainder falls back to the container walk.
type mixedPromotedOuter struct {
	PromotedInner
	Label uint64
}

func (o *mixedPromotedOuter) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	// A layout only this declaration produces: 3-byte magic, then the fields.
	buf = append(buf, 0xd1, 0xd2, 0xd3)
	buf = binary.BigEndian.AppendUint16(buf, o.Seconds)
	return binary.LittleEndian.AppendUint64(buf, o.Label), nil
}

func TestEmbeddedPromotionMixedDeclaration(t *testing.T) {
	ds := NewDynSsz(nil)
	v := &mixedPromotedOuter{PromotedInner: PromotedInner{Seconds: 0x0102}, Label: 0x33}

	// The declared marshaler is the type's own and must be used even though
	// other delegation methods are promoted from the embedded field.
	enc, err := ds.MarshalSSZ(v)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	if len(enc) != 13 || enc[0] != 0xd1 || enc[1] != 0xd2 || enc[2] != 0xd3 {
		t.Fatalf("declared marshaler not used: got %d bytes (%x)", len(enc), enc)
	}

	// The promoted methods stay suppressed: sizing and hashing walk the
	// container (2 embedded + 8 label), keeping the sibling field.
	size, err := ds.SizeSSZ(v)
	if err != nil || size != 10 {
		t.Fatalf("SizeSSZ = %d, %v; want the 10-byte container walk", size, err)
	}
	if _, err := ds.HashTreeRoot(v); err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
}

// ifaceEmbedOuter embeds a delegation interface. Its promoted method only
// serializes the embedded value and would drop Extra, so the type must not
// delegate through it; the container walk then rejects the interface field
// loudly instead of encoding a silently wrong value.
type ifaceEmbedOuter struct {
	sszutils.DynamicMarshaler
	Extra uint64
}

func TestEmbeddedInterfaceNoFalseDelegation(t *testing.T) {
	ds := NewDynSsz(nil)
	v := &ifaceEmbedOuter{DynamicMarshaler: &PromotedInner{Seconds: 1}, Extra: 2}

	if enc, err := ds.MarshalSSZ(v); err == nil {
		t.Fatalf("expected an error for the interface-typed field, got %d bytes (%x)", len(enc), enc)
	}
}

// Reader segmentation: whichever way a reader splits its bytes, and whether
// it reports EOF together with the last bytes or on its own, a truncated
// message is rejected by the stream path exactly when the buffer path
// rejects it, and a valid one is accepted everywhere.
type eofListOfLists struct {
	L [][]uint16 `ssz-max:"4,8"`
}

type eofByteLists struct {
	L [][]byte `ssz-max:"4,8"`
	T uint8
}

type eofThreeByteLists struct {
	A []byte `ssz-max:"8"`
	B []byte `ssz-max:"8"`
	C []byte `ssz-max:"8"`
}

type eofNested struct {
	X uint16
	D struct {
		A uint64
		L []uint64 `ssz-max:"4"`
		C uint32
	}
}

func eofReaders(data []byte) map[string]io.Reader {
	return map[string]io.Reader{
		"bytes":           bytes.NewReader(data),
		"data+EOF":        iotest.DataErrReader(bytes.NewReader(data)),
		"onebyte+EOF":     iotest.DataErrReader(iotest.OneByteReader(bytes.NewReader(data))),
		"halfreads+EOF":   iotest.DataErrReader(iotest.HalfReader(bytes.NewReader(data))),
		"halfreads+plain": iotest.HalfReader(bytes.NewReader(data)),
	}
}

func TestReaderSegmentationMatchesBuffer(t *testing.T) {
	values := []any{
		&eofListOfLists{L: [][]uint16{{1, 2}, {3}}},
		&eofByteLists{L: [][]byte{{1, 2}, {3}}, T: 4},
		&eofThreeByteLists{A: []byte{0xaa}, B: []byte{0xbb}, C: []byte{0xcc}},
		&eofNested{X: 7, D: struct {
			A uint64
			L []uint64 `ssz-max:"4"`
			C uint32
		}{A: 1, L: []uint64{3, 4}, C: 5}},
	}
	for _, bufSize := range []int{1, 8, 0} {
		ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation(), WithStreamReaderBufferSize(bufSize))
		for _, v := range values {
			full, err := ds.MarshalSSZ(v)
			if err != nil {
				t.Fatalf("%T: %v", v, err)
			}
			target := reflect.New(reflect.TypeOf(v).Elem()).Interface()
			for cut := 0; cut < len(full); cut++ {
				data := full[:len(full)-cut]
				bufferOK := ds.UnmarshalSSZ(target, data) == nil
				for _, size := range []int{-1, len(data), len(full)} {
					for name, r := range eofReaders(data) {
						err := ds.UnmarshalSSZReader(target, r, size)
						wantOK := bufferOK && size != len(full) || cut == 0
						if (err == nil) != wantOK {
							t.Errorf("%T buf=%d cut=%d size=%d reader=%s: err=%v, buffer accepts=%v", v, bufSize, cut, size, name, err, bufferOK)
						}
					}
				}
			}
		}
	}
}

// hugeSizer reports a size no encoding can refer to while writing eight bytes.
type hugeSizer struct{ A uint64 }

func (n *hugeSizer) SizeSSZDyn(sszutils.DynamicSpecs) int { return math.MaxInt }
func (n *hugeSizer) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, 0, 0, 0, 0, 0, 0, 0, 0), nil
}

// A sizer that reports more than any encoding can refer to is refused where
// its report enters the size domain, instead of a size the output contradicts.
func TestDelegatedSizePastLimit(t *testing.T) {
	if sszutils.MaxSszSize == math.MaxInt {
		t.Skip("the limit is the platform int here, so no reported size can pass it")
	}
	ds := NewDynSsz(nil)
	if _, err := ds.SizeSSZ(&hugeSizer{}); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("SizeSSZ err = %v, want the SSZ size limit reported", err)
	}
	if _, err := ds.MarshalSSZ(&hugeSizer{}); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("MarshalSSZ err = %v, want the SSZ size limit reported", err)
	}
	// MarshalSSZTo appends what the value's own marshaller writes and never
	// needs a size, so it does not ask for one: a reported size is bounded
	// only where a path actually uses it.
	if out, err := ds.MarshalSSZTo(&hugeSizer{}, []byte{1}); err != nil || len(out) != 9 {
		t.Fatalf("MarshalSSZTo = %d bytes, %v, want the delegate's own output", len(out), err)
	}
}

// A value whose own size is the largest one allowed still has to fit next to
// the bytes already in the caller's buffer.
func TestMarshalSSZToPrefixPlusSize(t *testing.T) {
	type wide struct {
		Data []byte `ssz-size:"1" dynssz-size:"WIDTH"`
	}
	ds := NewDynSsz(map[string]any{"WIDTH": uint64(sszutils.MaxSszSize)}, WithNoDelegation(), WithNoFastSsz())
	size, err := ds.SizeSSZ(&wide{})
	if err != nil || size != sszutils.MaxSszSize {
		t.Fatalf("size = %d, %v, want the SSZ size limit", size, err)
	}
	if math.MaxInt > sszutils.MaxSszSize {
		// Marshalling would allocate the whole declared extent here, which the
		// check under test is not about.
		return
	}
	if _, err := ds.MarshalSSZTo(&wide{}, []byte{0}); !errors.Is(err, sszutils.ErrPlatformOverflow) {
		t.Fatalf("one-byte prefix err = %v, want ErrPlatformOverflow", err)
	}
}

// The spec map a caller passes stays the caller's: the library reads its own
// copy, so a caller that keeps writing to its map cannot race the library.
func TestSpecValuesAreCopied(t *testing.T) {
	specs := map[string]any{"SIZE": uint64(4)}
	ds := NewDynSsz(specs)
	type payload struct {
		Data []byte `ssz-size:"1" dynssz-size:"SIZE"`
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2000; i++ {
			specs["SIZE"] = uint64(i%8 + 1)
		}
	}()
	for i := 0; i < 2000; i++ {
		if _, err := ds.SizeSSZ(&payload{Data: make([]byte, 4)}); err != nil {
			t.Fatalf("size: %v", err)
		}
	}
	<-done
	size, err := ds.SizeSSZ(&payload{Data: make([]byte, 4)})
	if err != nil || size != 4 {
		t.Fatalf("size = %d, %v, want the size the constructor was given", size, err)
	}
}

// negSizer reports a negative size through its own sizer.
type negSizer struct{ A uint64 }

func (n *negSizer) SizeSSZDyn(sszutils.DynamicSpecs) int { return -1 }
func (n *negSizer) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, 0, 0, 0, 0, 0, 0, 0, 0), nil
}

// A negative size from a type's own sizer is an error at the entry points,
// as it is inside the engines, instead of an allocation from it.
func TestNegativeDelegatedSizeAtEntryPoints(t *testing.T) {
	ds := NewDynSsz(nil)
	if _, err := ds.MarshalSSZ(&negSizer{}); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("MarshalSSZ err = %v, want the SSZ size limit reported", err)
	}
	if _, err := ds.SizeSSZ(&negSizer{}); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("SizeSSZ err = %v, want the SSZ size limit reported", err)
	}
	// The view paths take the size from the view sizer.
	view := &testDynViewAll{MarshalBuf: []byte{1}, Size: -1}
	if _, err := ds.MarshalSSZ(view, WithViewDescriptor(&testViewType{})); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("view MarshalSSZ err = %v, want the SSZ size limit reported", err)
	}
	if _, err := ds.SizeSSZ(view, WithViewDescriptor(&testViewType{})); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("view SizeSSZ err = %v, want the SSZ size limit reported", err)
	}
}

// resetPools empties the pools the entry points take their encoders and
// decoders from, so the next call of each allocates its own.
func (d *DynSsz) resetPools() {
	d.bufferEncoders = sync.Pool{}
	d.bufferDecoders = sync.Pool{}
	d.streamEncoders = sync.Pool{}
	d.streamDecoders = sync.Pool{}
}

// A declared size is trusted, so a known-size reader decode sizes its lists
// from the declaration like a buffer decode does: the only allocations it
// adds are the decoder and its read buffer, never a growth series. The pools
// are emptied before every call so that each one allocates its decoder:
// under the race detector a pool drops what is returned to it at random,
// and the count would vary with it. The offset slices of the reader decode
// come from a pool of their own, which varies the count by a few in the same
// way; the allowance covers that, and a growth series of either list is far
// past it.
func TestKnownSizeReaderAllocatesLikeBuffer(t *testing.T) {
	type lists struct {
		L  []uint32   `ssz-max:"1048576"`
		LL [][]uint16 `ssz-max:"16384,64"`
	}
	value := lists{L: make([]uint32, 100000), LL: make([][]uint16, 8000)}
	for i := range value.LL {
		value.LL[i] = []uint16{uint16(i)}
	}
	ds := NewDynSsz(nil, WithNoFastSsz())
	full, err := ds.MarshalSSZ(&value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	buffer := testing.AllocsPerRun(5, func() {
		ds.resetPools()
		if err := ds.UnmarshalSSZ(&lists{}, full); err != nil {
			t.Fatal(err)
		}
	})
	reader := testing.AllocsPerRun(5, func() {
		ds.resetPools()
		if err := ds.UnmarshalSSZReader(&lists{}, bytes.NewReader(full), len(full)); err != nil {
			t.Fatal(err)
		}
	})
	if reader > buffer+12 {
		t.Fatalf("known-size reader decode: %v allocs, buffer decode: %v", reader, buffer)
	}
}

// A truncated list of lists whose second element's declared start lies past
// the input is rejected with the default reader buffer as well, when the
// reader hands over the last bytes together with EOF.
func TestReaderEOFWithDataDefaultBuffer(t *testing.T) {
	first := make([]byte, 2048)
	for i := range first {
		first[i] = byte(i + 1)
	}
	type lists struct {
		L [][]byte `ssz-max:"4,4096"`
	}
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())
	full, err := ds.MarshalSSZ(&lists{L: [][]byte{first, {7}}})
	if err != nil {
		t.Fatal(err)
	}
	// Cut inside the first element: the second element's offset now lies past
	// the end of the input.
	data := full[:len(full)-3]
	if err := ds.UnmarshalSSZ(&lists{}, data); err == nil {
		t.Fatal("buffer path accepted the truncated message")
	}
	if err := ds.UnmarshalSSZReader(&lists{}, iotest.DataErrReader(bytes.NewReader(data)), -1); err == nil {
		t.Fatal("stream path accepted the truncated message")
	}
	if err := ds.UnmarshalSSZReader(&lists{}, iotest.DataErrReader(bytes.NewReader(full)), -1); err != nil {
		t.Fatalf("stream path rejected the valid message: %v", err)
	}
}

// walkerOnlyInner exposes only HashTreeRootWith; walkerOnlyOuter inherits it
// and adds a sibling the promoted method knows nothing about.
type walkerOnlyInner struct{ A uint64 }

func (v *walkerOnlyInner) HashTreeRootWith(hh sszutils.HashWalker) error {
	hh.PutUint64(v.A)
	return nil
}

type walkerOnlyOuter struct {
	walkerOnlyInner
	B uint64
}

func TestEmbeddedPromotionWalkerMethodKeepsSiblings(t *testing.T) {
	ds := NewDynSsz(nil)
	structural := NewDynSsz(nil, WithNoDelegation(), WithNoFastSsz())
	v := &walkerOnlyOuter{walkerOnlyInner: walkerOnlyInner{A: 1}, B: 2}

	root, err := ds.HashTreeRoot(v)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	want, err := structural.HashTreeRoot(v)
	if err != nil || root != want {
		t.Fatalf("root %x, %v; want the structural root %x", root, err, want)
	}
	other, err := ds.HashTreeRoot(&walkerOnlyOuter{walkerOnlyInner: walkerOnlyInner{A: 1}, B: 99})
	if err != nil || other == root {
		t.Fatalf("changing the sibling did not change the root (%x, %v)", other, err)
	}
	tree, err := ds.GetTree(v)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}
	if !bytes.Equal(tree.Hash(), root[:]) {
		t.Fatalf("tree root %x != root %x", tree.Hash(), root)
	}
	// The embedded type itself still delegates.
	inner, err := ds.HashTreeRoot(&walkerOnlyInner{A: 1})
	if err != nil || binary.LittleEndian.Uint64(inner[:8]) != 1 {
		t.Fatalf("inner root %x, %v; want its own leaf", inner, err)
	}
}

// valueReceiverOuter embeds a delegating type and declares its own delegation
// methods with value receivers; they are called and their errors reach the
// caller.
type valueReceiverOuter struct {
	PromotedInner
	B uint64
}

var errValueReceiver = errors.New("value receiver method called")

func (valueReceiverOuter) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return errValueReceiver
}

func (valueReceiverOuter) MarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) ([]byte, error) {
	return nil, errValueReceiver
}

func (valueReceiverOuter) SizeSSZDyn(sszutils.DynamicSpecs) int { return 0 }

func TestEmbeddedPromotionValueReceiverIsOwn(t *testing.T) {
	ds := NewDynSsz(nil)
	v := &valueReceiverOuter{PromotedInner: PromotedInner{Seconds: 1}, B: 2}
	if _, err := ds.HashTreeRoot(v); !errors.Is(err, errValueReceiver) {
		t.Fatalf("HashTreeRoot err = %v, want the declared method's error", err)
	}
	if _, err := ds.MarshalSSZ(v); !errors.Is(err, errValueReceiver) {
		t.Fatalf("MarshalSSZ err = %v, want the declared method's error", err)
	}
}

// A large-uint (uint128/uint256) whose Go slice is shorter than its declared
// width is zero-padded on hash tree root, matching the marshal paths and the
// generated HTR, instead of being rejected. Over-length slices are still
// rejected.
func TestLargeUintHTRPadsShort(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	t.Run("uint128 bytes", func(t *testing.T) {
		type U struct {
			V []byte `ssz-type:"uint128" ssz-size:"16"`
		}
		short, err := ds.HashTreeRoot(&U{V: []byte{1, 2, 3}})
		if err != nil {
			t.Fatalf("short uint128 should pad, got error: %v", err)
		}
		padded, err := ds.HashTreeRoot(&U{V: append([]byte{1, 2, 3}, make([]byte, 13)...)})
		if err != nil {
			t.Fatal(err)
		}
		if short != padded {
			t.Errorf("short root %x != padded root %x", short, padded)
		}
		if _, err := ds.HashTreeRoot(&U{V: make([]byte, 17)}); err == nil {
			t.Error("over-length uint128 should still be rejected")
		}
	})

	t.Run("uint256 uint64 words", func(t *testing.T) {
		type U struct {
			V []uint64 `ssz-type:"uint256" ssz-size:"4"`
		}
		short, err := ds.HashTreeRoot(&U{V: []uint64{7}})
		if err != nil {
			t.Fatalf("short uint256 should pad, got error: %v", err)
		}
		padded, err := ds.HashTreeRoot(&U{V: []uint64{7, 0, 0, 0}})
		if err != nil {
			t.Fatal(err)
		}
		if short != padded {
			t.Errorf("short root %x != padded root %x", short, padded)
		}
	})
}

// Unknown-size decoding reads a payload to EOF, so it is sensitive to two things
// the rest of the suite never varies: how the reader chops up the data, and how
// big the decoder's read buffer is relative to the payload. Every other
// UnmarshalSSZReader test uses a bytes.Reader (which hands over everything in one
// call) with the default buffer, which only ever exercises the path where the
// initial fill observes EOF and the stream collapses to a known length.

// chunkReader delivers at most n bytes per Read, without ever returning io.EOF
// alongside data.
type chunkReader struct {
	data []byte
	pos  int
	n    int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := min(min(len(p), r.n), len(r.data)-r.pos)
	copy(p, r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

// stallReader interleaves a (0, nil) no-op read before every real read. Such a
// read is legal per the io.Reader contract and must not be mistaken for EOF.
type stallReader struct {
	r       io.Reader
	pending bool
}

func (r *stallReader) Read(p []byte) (int, error) {
	if !r.pending {
		r.pending = true
		return 0, nil
	}
	r.pending = false
	return r.r.Read(p)
}

func unknownSizeReaders(data []byte) map[string]func() io.Reader {
	return map[string]func() io.Reader{
		"whole":       func() io.Reader { return bytes.NewReader(data) },
		"oneByte":     func() io.Reader { return iotest.OneByteReader(bytes.NewReader(data)) },
		"chunk3":      func() io.Reader { return &chunkReader{data: data, n: 3} },
		"chunk7":      func() io.Reader { return &chunkReader{data: data, n: 7} },
		"dataWithEOF": func() io.Reader { return iotest.DataErrReader(bytes.NewReader(data)) },
		"stalling":    func() io.Reader { return &stallReader{r: bytes.NewReader(data)} },
	}
}

// Buffer sizes straddling the payload: the small ones force genuine open
// regions, the large one lets the initial fill observe EOF.
var unknownSizeBufSizes = []int{8, 16, 61, 4096}

type usInner struct {
	A uint32
	B []byte `ssz-max:"32"`
}

type usCases struct {
	Fixed        uint64
	FixedVec     [3]uint16
	ListFixed    []uint32 `ssz-max:"16"`
	ListUint64   []uint64 `ssz-max:"16"`
	Bits         []byte   `ssz-type:"bitlist" ssz-max:"64"`
	Nested       *usInner
	ListDynamic  []*usInner `ssz-max:"8"`
	Big          big.Int    `ssz-max:"33"`
	TrailingList []byte     `ssz-max:"128"`
}

// A fixed-size root: nothing is dynamic, so the decode must still terminate
// exactly at EOF.
type usFixed struct {
	A uint64
	B [4]byte
}

// A root whose trailing region is a list of dynamic elements — the deepest
// open-region chain: root -> last element -> that element's last field.
type usDeepTail struct {
	Head uint32
	Tail []*usInner `ssz-max:"8"`
}

func usSamples(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
		"fixed": &usFixed{A: 0x0102030405060708, B: [4]byte{1, 2, 3, 4}},
		"empty-tail": &usCases{
			Fixed: 1, Bits: []byte{0x01}, Nested: &usInner{A: 1},
			Big: *big.NewInt(0),
		},
		"full": &usCases{
			Fixed:        0xdeadbeefcafe,
			FixedVec:     [3]uint16{7, 8, 9},
			ListFixed:    []uint32{1, 2, 3, 4, 5},
			ListUint64:   []uint64{11, 22, 33},
			Bits:         []byte{0xff, 0x03},
			Nested:       &usInner{A: 42, B: []byte("nested payload")},
			ListDynamic:  []*usInner{{A: 1, B: []byte("a")}, {A: 2, B: []byte("bb")}},
			Big:          *big.NewInt(-1234567890),
			TrailingList: []byte("this trailing list is comfortably longer than the small read buffers"),
		},
		"deep-tail": &usDeepTail{
			Head: 9,
			Tail: []*usInner{{A: 1, B: []byte("xx")}, {A: 2}, {A: 3, B: []byte("longer trailing element payload")}},
		},
		"deep-tail-single": &usDeepTail{Head: 1, Tail: []*usInner{{A: 5, B: []byte("only")}}},
		"deep-tail-empty":  &usDeepTail{Head: 2, Tail: []*usInner{}},
	}
}

// Decoding with size < 0 must produce exactly what the buffer path produces, for
// every reader chunking behaviour and every buffer size.
func TestUnknownSizeMatchesBufferPath(t *testing.T) {
	for name, sample := range usSamples(t) {
		t.Run(name, func(t *testing.T) {
			ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())
			want, err := ds.MarshalSSZ(sample)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			for rname, mkReader := range unknownSizeReaders(want) {
				for _, bufSize := range unknownSizeBufSizes {
					t.Run(fmt.Sprintf("%s/buf%d", rname, bufSize), func(t *testing.T) {
						dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(bufSize))

						target := reflect.New(reflect.TypeOf(sample).Elem()).Interface()
						if err := dsr.UnmarshalSSZReader(target, mkReader(), -1); err != nil {
							t.Fatalf("unknown-size decode: %v", err)
						}

						got, err := dsr.MarshalSSZ(target)
						if err != nil {
							t.Fatalf("re-marshal: %v", err)
						}
						if !bytes.Equal(want, got) {
							t.Fatalf("round-trip mismatch:\n want %x\n  got %x", want, got)
						}
					})
				}
			}
		})
	}
}

// Truncation must be rejected at every prefix, in every buffer regime. This is
// the property most at risk from a read-until-EOF decoder: a short read must not
// be mistaken for a well-formed end of input.
func TestUnknownSizeRejectsTruncation(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())
	sample := usSamples(t)["full"]
	full, err := ds.MarshalSSZ(sample)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(bufSize))
		for cut := 0; cut < len(full); cut++ {
			target := &usCases{}
			streamErr := dsr.UnmarshalSSZReader(target, bytes.NewReader(full[:cut]), -1)

			// The buffer path is the oracle: unknown-size decoding may report a
			// different error, but never a different verdict.
			bufErr := dsr.UnmarshalSSZ(&usCases{}, full[:cut])
			if (bufErr == nil) != (streamErr == nil) {
				t.Fatalf("buf=%d cut=%d: verdict differs: buffer=%v stream=%v", bufSize, cut, bufErr, streamErr)
			}
		}
	}
}

// A reader that fails mid-payload must surface that error, not a decode error
// that hides it.
func TestUnknownSizeSurfacesReadError(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())
	full, err := ds.MarshalSSZ(usSamples(t)["full"])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	boom := errors.New("read boom")
	dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(8))
	target := &usCases{}
	err = dsr.UnmarshalSSZReader(target, iotest.TimeoutReader(&chunkReader{data: full, n: 4}), -1)
	if err == nil {
		t.Fatal("expected an error from a failing reader")
	}

	err = dsr.UnmarshalSSZReader(&usCases{}, errorReader{boom}, -1)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

// The maximum stream size bounds an unknown-size decode and cannot be disabled.
func TestUnknownSizeMaxStreamSize(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())
	full, err := ds.MarshalSSZ(usSamples(t)["full"])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// A cap below the payload size must reject rather than truncate.
	dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(8), WithMaxStreamSize(len(full)-1))
	if err := dsr.UnmarshalSSZReader(&usCases{}, bytes.NewReader(full), -1); err == nil {
		t.Fatal("expected an error when the payload exceeds the maximum stream size")
	}

	// A cap at exactly the payload size still decodes.
	dsr = NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(8), WithMaxStreamSize(len(full)))
	target := &usCases{}
	if err := dsr.UnmarshalSSZReader(target, bytes.NewReader(full), -1); err != nil {
		t.Fatalf("decode at exact cap: %v", err)
	}

	// A non-positive maximum falls back to the default rather than meaning
	// "unlimited" — the bound is load-bearing and cannot be switched off.
	dsr = NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithMaxStreamSize(0))
	if err := dsr.UnmarshalSSZReader(&usCases{}, bytes.NewReader(full), -1); err != nil {
		t.Fatalf("decode with default cap: %v", err)
	}
}

// A declared size is trusted input: it is the read bound of the call and is
// not subject to WithMaxStreamSize, which bounds unknown-size decodes only.
func TestKnownSizeAboveMaxStreamSize(t *testing.T) {
	type payload struct {
		A    uint64
		Data []byte `ssz-max:"1099511627776"`
	}
	ds := NewDynSsz(nil, WithNoFastSsz(), WithMaxStreamSize(8))
	full, err := ds.MarshalSSZ(&payload{A: 1, Data: []byte{1, 2, 3}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(full) <= 8 {
		t.Fatalf("payload of %d bytes does not exceed the configured maximum", len(full))
	}

	// The declared size exceeds the maximum stream size and decodes normally.
	var back payload
	if err = ds.UnmarshalSSZReader(&back, bytes.NewReader(full), len(full)); err != nil {
		t.Fatalf("decode with a size above the maximum: %v", err)
	}
	if back.A != 1 || !bytes.Equal(back.Data, []byte{1, 2, 3}) {
		t.Fatalf("decoded %+v", back)
	}

	// A per-call limit overrides the instance value for an unknown-size decode
	// in both directions; a non-positive value keeps the instance default.
	back = payload{}
	if err = ds.UnmarshalSSZReader(&back, bytes.NewReader(full), -1, WithStreamSizeLimit(len(full))); err != nil {
		t.Fatalf("decode with a per-call limit above the instance maximum: %v", err)
	}
	if back.A != 1 || !bytes.Equal(back.Data, []byte{1, 2, 3}) {
		t.Fatalf("decoded %+v", back)
	}
	if err = ds.UnmarshalSSZReader(&payload{}, bytes.NewReader(full), -1, WithStreamSizeLimit(0)); !errors.Is(err, sszutils.ErrStreamTooLarge) {
		t.Fatalf("zero per-call limit err = %v, want ErrStreamTooLarge from the instance maximum", err)
	}
	dsl := NewDynSsz(nil, WithNoFastSsz())
	if err = dsl.UnmarshalSSZReader(&payload{}, bytes.NewReader(full), -1, WithStreamSizeLimit(8)); !errors.Is(err, sszutils.ErrStreamTooLarge) {
		t.Fatalf("per-call limit below the payload err = %v, want ErrStreamTooLarge", err)
	}
	if err = dsl.UnmarshalSSZReader(&payload{}, bytes.NewReader(full), len(full), WithStreamSizeLimit(8)); err != nil {
		t.Fatalf("declared size with a smaller per-call limit: %v", err)
	}

	// A size the input does not fill ends in ErrUnexpectedEOF: A, then the
	// offset of Data, then nothing of the 4084 declared bytes behind it.
	short := []byte{1, 0, 0, 0, 0, 0, 0, 0, 12, 0, 0, 0}
	err = NewDynSsz(nil, WithNoFastSsz()).UnmarshalSSZReader(&payload{}, bytes.NewReader(short), 4096)
	if !errors.Is(err, sszutils.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want ErrUnexpectedEOF", err)
	}
}

// ssz-max must be enforced while reading, so an over-long list is rejected
// before it is allocated rather than after.
func TestUnknownSizeEnforcesListLimit(t *testing.T) {
	type small struct {
		L []uint32 `ssz-max:"2"`
	}
	type big struct {
		L []uint32 `ssz-max:"64"`
	}

	ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())
	over, err := ds.MarshalSSZ(&big{L: []uint32{1, 2, 3, 4, 5}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(bufSize))
		err := dsr.UnmarshalSSZReader(&small{}, bytes.NewReader(over), -1)
		if !errors.Is(err, sszutils.ErrListTooBig) {
			t.Fatalf("buf=%d: err = %v, want ErrListTooBig", bufSize, err)
		}
	}
}

// A bitlist's terminator lives in the last byte of its region, so an unknown
// length must not lose it.
func TestUnknownSizeBitlistTermination(t *testing.T) {
	type bl struct {
		B []byte `ssz-type:"bitlist" ssz-max:"64"`
	}

	ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())
	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(bufSize))

		valid, err := ds.MarshalSSZ(&bl{B: []byte{0xff, 0x01}})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		target := &bl{}
		if err := dsr.UnmarshalSSZReader(target, bytes.NewReader(valid), -1); err != nil {
			t.Fatalf("buf=%d: valid bitlist: %v", bufSize, err)
		}
		if !bytes.Equal(target.B, []byte{0xff, 0x01}) {
			t.Fatalf("buf=%d: got %x", bufSize, target.B)
		}

		// A zero last byte carries no terminator and must be rejected.
		unterminated := append(append([]byte{}, valid[:4]...), 0xff, 0x00)
		if err := dsr.UnmarshalSSZReader(&bl{}, bytes.NewReader(unterminated), -1); err == nil {
			t.Fatalf("buf=%d: expected an error for an unterminated bitlist", bufSize)
		}
	}
}

// benchRecord is the fixed-size element of benchState's trailing list.
type benchRecord struct {
	Index   uint64
	Balance uint64
	Key     [48]byte
}

// benchState stands in for a large beacon-state-shaped payload: a big trailing
// list of fixed-size records preceded by some dynamic fields. The trailing list
// is what an unknown-size decode has to consume without knowing where it ends.
type benchState struct {
	Slot    uint64
	Roots   [][32]byte    `ssz-max:"8192"`
	Records []benchRecord `ssz-max:"1048576"`
}

func benchStatePayload(tb testing.TB, records int) ([]byte, *DynSsz) {
	tb.Helper()
	ds := NewDynSsz(nil, WithNoFastSsz())

	st := &benchState{Slot: 12345}
	for i := range 64 {
		var r [32]byte
		r[0] = byte(i)
		st.Roots = append(st.Roots, r)
	}
	st.Records = make([]benchRecord, records)
	for i := range st.Records {
		st.Records[i] = benchRecord{Index: uint64(i), Balance: uint64(i) * 32}
	}

	data, err := ds.MarshalSSZ(st)
	if err != nil {
		tb.Fatalf("marshal: %v", err)
	}
	return data, ds
}

// BenchmarkMarshalCheckpointParallel marshals a small cached type from many
// goroutines at once, where the type cache lookup is a large share of a call.
func BenchmarkMarshalCheckpointParallel(b *testing.B) {
	type checkpoint struct {
		Epoch uint64
		Root  [32]byte
	}
	ds := NewDynSsz(nil)
	value := &checkpoint{Epoch: 7, Root: [32]byte{1, 2, 3}}
	if _, err := ds.MarshalSSZ(value); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		buf := make([]byte, 0, 40)
		for pb.Next() {
			var err error
			if buf, err = ds.MarshalSSZTo(value, buf[:0]); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

// BenchmarkUnmarshalReader compares the three decode paths on the same payload.
// The interesting column is B/op: the buffer path and the old unknown-size
// behaviour both have to hold the whole payload, while streaming does not.
func BenchmarkUnmarshalReader(b *testing.B) {
	for _, records := range []int{1000, 20000} {
		data, ds := benchStatePayload(b, records)
		dsStream := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(4096))

		b.Run(fmt.Sprintf("records=%d/buffer", records), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var out benchState
				if err := ds.UnmarshalSSZ(&out, data); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(fmt.Sprintf("records=%d/stream-known", records), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var out benchState
				if err := dsStream.UnmarshalSSZReader(&out, bytes.NewReader(data), len(data)); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(fmt.Sprintf("records=%d/stream-unknown", records), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var out benchState
				if err := dsStream.UnmarshalSSZReader(&out, bytes.NewReader(data), -1); err != nil {
					b.Fatal(err)
				}
			}
		})

		// The behaviour unknown-size mode replaces: read it all, then decode.
		b.Run(fmt.Sprintf("records=%d/readall-then-buffer", records), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var out benchState
				buf := new(bytes.Buffer)
				if _, err := buf.ReadFrom(bytes.NewReader(data)); err != nil {
					b.Fatal(err)
				}
				if err := ds.UnmarshalSSZ(&out, buf.Bytes()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// The trailing region is the only one whose extent is unknown, so a construct
// is only decoded by the read-to-EOF path when it sits last. These types put
// each such construct in that position; the sample types above all end in a
// byte list or a dynamic list, which take other paths.

type usTailElems struct {
	Head uint32
	Tail []uint32 `ssz-max:"16"` // list of fixed non-byte elements
}

type usTailStructs struct {
	Head uint32
	Tail []usFixed `ssz-max:"8"` // list of fixed-size structs
}

type usTailPtrs struct {
	Head uint32
	Tail []*usFixed `ssz-max:"8"` // pointer elements are allocated per item
}

type usTailUnlimited struct {
	Head uint32
	Tail []uint32 `ssz-max:"64"` // limit far above what the stream carries
}

type usTailString struct {
	Head uint32
	Tail string `ssz-max:"64"`
}

type usTailBitlist struct {
	Head uint32
	Tail []byte `ssz-type:"bitlist" ssz-max:"64"`
}

type usTailBigInt struct {
	Head uint32
	Tail big.Int `ssz-max:"33"`
}

type usTailOptional struct {
	Head uint32
	Tail *usFixed `ssz-type:"optional-list"`
}

// Each trailing construct must decode identically to the buffer path, across
// buffer sizes that both force and avoid an open region.
func TestUnknownSizeTrailingConstructs(t *testing.T) {
	samples := map[string]any{
		"list-of-uint32":       &usTailElems{Head: 1, Tail: []uint32{1, 2, 3, 4, 5, 6, 7}},
		"list-of-uint32-empty": &usTailElems{Head: 2, Tail: []uint32{}},
		"list-of-structs":      &usTailStructs{Head: 3, Tail: []usFixed{{A: 1, B: [4]byte{1}}, {A: 2}}},
		"list-of-pointers":     &usTailPtrs{Head: 4, Tail: []*usFixed{{A: 9, B: [4]byte{9}}, {A: 8}}},
		"list-unlimited":       &usTailUnlimited{Head: 5, Tail: []uint32{10, 20, 30, 40, 50, 60}},
		"string":               &usTailString{Head: 6, Tail: "a trailing string longer than the small read buffers"},
		"string-empty":         &usTailString{Head: 7, Tail: ""},
		"bitlist":              &usTailBitlist{Head: 8, Tail: []byte{0xff, 0x03}},
		"bigint":               &usTailBigInt{Head: 9, Tail: *big.NewInt(-987654321)},
		"optional-present":     &usTailOptional{Head: 10, Tail: &usFixed{A: 5, B: [4]byte{5}}},
		"optional-absent":      &usTailOptional{Head: 11, Tail: nil},
	}

	for name, sample := range samples {
		t.Run(name, func(t *testing.T) {
			ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())
			want, err := ds.MarshalSSZ(sample)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			for _, bufSize := range unknownSizeBufSizes {
				dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(bufSize))
				target := reflect.New(reflect.TypeOf(sample).Elem()).Interface()
				if err := dsr.UnmarshalSSZReader(target, bytes.NewReader(want), -1); err != nil {
					t.Fatalf("buf=%d: %v", bufSize, err)
				}
				got, err := dsr.MarshalSSZ(target)
				if err != nil {
					t.Fatalf("buf=%d re-marshal: %v", bufSize, err)
				}
				if !bytes.Equal(want, got) {
					t.Fatalf("buf=%d: want %x, got %x", bufSize, want, got)
				}

				// Every truncation must reach the same verdict as the buffer path.
				for cut := 0; cut < len(want); cut++ {
					tt := reflect.New(reflect.TypeOf(sample).Elem()).Interface()
					se := dsr.UnmarshalSSZReader(tt, bytes.NewReader(want[:cut]), -1)
					be := dsr.UnmarshalSSZ(reflect.New(reflect.TypeOf(sample).Elem()).Interface(), want[:cut])
					if (se == nil) != (be == nil) {
						t.Fatalf("buf=%d cut=%d: verdict differs: stream=%v buffer=%v", bufSize, cut, se, be)
					}
				}
			}
		})
	}
}

// ssz-max on a trailing list of fixed elements is enforced per element while
// reading, so an over-long list is rejected before it is allocated.
func TestUnknownSizeTrailingListLimit(t *testing.T) {
	type wide struct {
		Head uint32
		Tail []uint32 `ssz-max:"64"`
	}
	ds := NewDynSsz(nil, WithNoFastSsz())
	over, err := ds.MarshalSSZ(&wide{Head: 1, Tail: []uint32{1, 2, 3, 4, 5}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
		if err := dsr.UnmarshalSSZReader(&usTailElems{}, bytes.NewReader(over), -1); err != nil {
			t.Fatalf("buf=%d: within limit should decode: %v", bufSize, err)
		}

		type narrow struct {
			Head uint32
			Tail []uint32 `ssz-max:"2"`
		}
		err := dsr.UnmarshalSSZReader(&narrow{}, bytes.NewReader(over), -1)
		if !errors.Is(err, sszutils.ErrListTooBig) {
			t.Fatalf("buf=%d: err = %v, want ErrListTooBig", bufSize, err)
		}
	}
}

// A trailing list whose elements do not divide the remaining bytes evenly must
// be rejected: the partial element runs into EOF.
func TestUnknownSizeTrailingListMisaligned(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	valid, err := ds.MarshalSSZ(&usTailElems{Head: 1, Tail: []uint32{1, 2}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	misaligned := append(append([]byte{}, valid...), 0xff, 0xff)

	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
		streamErr := dsr.UnmarshalSSZReader(&usTailElems{}, bytes.NewReader(misaligned), -1)
		bufErr := dsr.UnmarshalSSZ(&usTailElems{}, misaligned)
		if (streamErr == nil) != (bufErr == nil) {
			t.Fatalf("buf=%d: verdict differs: stream=%v buffer=%v", bufSize, streamErr, bufErr)
		}
		if streamErr == nil {
			t.Fatalf("buf=%d: a misaligned trailing list was accepted", bufSize)
		}
	}
}

// A trailing big.Int or bitlist over its ssz-max must be rejected while
// reading, and report the type's own limit error rather than a stream-size one.
func TestUnknownSizeTrailingPayloadLimits(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())

	t.Run("bigint", func(t *testing.T) {
		type wide struct {
			Head uint32
			Tail big.Int `ssz-max:"64"`
		}
		big64 := new(big.Int).Lsh(big.NewInt(1), 8*40)
		over, err := ds.MarshalSSZ(&wide{Head: 1, Tail: *big64})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		for _, bufSize := range unknownSizeBufSizes {
			dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(bufSize))
			err := dsr.UnmarshalSSZReader(&usTailBigInt{}, bytes.NewReader(over), -1)
			if !errors.Is(err, sszutils.ErrListTooBig) {
				t.Fatalf("buf=%d: err = %v, want ErrListTooBig", bufSize, err)
			}
		}
	})

	t.Run("bitlist", func(t *testing.T) {
		type wide struct {
			Head uint32
			Tail []byte `ssz-type:"bitlist" ssz-max:"512"`
		}
		bits := make([]byte, 40)
		bits[39] = 0x01
		over, err := ds.MarshalSSZ(&wide{Head: 1, Tail: bits})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		for _, bufSize := range unknownSizeBufSizes {
			dsr := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(), WithStreamReaderBufferSize(bufSize))
			err := dsr.UnmarshalSSZReader(&usTailBitlist{}, bytes.NewReader(over), -1)
			if err == nil {
				t.Fatalf("buf=%d: an over-limit trailing bitlist was accepted", bufSize)
			}
		}
	})
}

// A trailing list long enough to outgrow the initial allocation exercises the
// geometric growth path, including the point where EOF makes the remaining
// element count exact and the slice is sized to fit instead of doubled.
type usTailLong struct {
	Head uint32
	Tail []uint32 `ssz-max:"1024"`
}

// A pointer-to-slice trailing list, an array-backed one, and a list whose
// ssz-max is below the initial allocation.
type usTailPtrSlice struct {
	Head uint32
	Tail *[]uint32 `ssz-max:"16"`
}

type usTailTinyMax struct {
	Head uint32
	Tail []uint32 `ssz-max:"3"`
}

func TestUnknownSizeTrailingListGrowth(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	// A dense sweep: whether the slice is grown by doubling or sized exactly
	// depends on where EOF lands relative to the growth boundaries, which is a
	// function of both the element count and the read buffer size.
	growthBufSizes := []int{8, 12, 16, 24, 32, 48, 64, 96, 128}
	for n := 1; n <= 40; n++ {
		tail := make([]uint32, n)
		for i := range tail {
			tail[i] = uint32(i * 7)
		}
		want, err := ds.MarshalSSZ(&usTailLong{Head: 1, Tail: tail})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		// Both reader shapes matter here. A plain reader signals EOF only on a
		// separate zero-byte read, so the length becomes known just after the
		// last element; DataErrReader returns the final bytes together with
		// io.EOF, so the length can become known *at* a growth boundary, which
		// is what lets the slice be sized exactly instead of doubled.
		readers := map[string]func() io.Reader{
			"plain":   func() io.Reader { return bytes.NewReader(want) },
			"dataEOF": func() io.Reader { return iotest.DataErrReader(bytes.NewReader(want)) },
		}
		for rname, mkReader := range readers {
			for _, bufSize := range growthBufSizes {
				dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
				got := &usTailLong{}
				if err := dsr.UnmarshalSSZReader(got, mkReader(), -1); err != nil {
					t.Fatalf("n=%d %s buf=%d: %v", n, rname, bufSize, err)
				}
				if len(got.Tail) != n {
					t.Fatalf("n=%d %s buf=%d: decoded %d elements", n, rname, bufSize, len(got.Tail))
				}
				for i := range tail {
					if got.Tail[i] != tail[i] {
						t.Fatalf("n=%d %s buf=%d: element %d = %d, want %d", n, rname, bufSize, i, got.Tail[i], tail[i])
					}
				}
			}
		}
	}
}

func TestUnknownSizeTrailingListShapes(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	slice := []uint32{1, 2, 3, 4, 5}

	t.Run("pointer to slice", func(t *testing.T) {
		want, err := ds.MarshalSSZ(&usTailPtrSlice{Head: 1, Tail: &slice})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		for _, bufSize := range unknownSizeBufSizes {
			dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
			got := &usTailPtrSlice{}
			if err := dsr.UnmarshalSSZReader(got, bytes.NewReader(want), -1); err != nil {
				t.Fatalf("buf=%d: %v", bufSize, err)
			}
			if got.Tail == nil || len(*got.Tail) != len(slice) {
				t.Fatalf("buf=%d: got %v", bufSize, got.Tail)
			}
		}
	})

	// An ssz-max below the initial allocation must clamp it rather than
	// over-allocating and then failing.
	t.Run("ssz-max below the initial allocation", func(t *testing.T) {
		want, err := ds.MarshalSSZ(&usTailTinyMax{Head: 1, Tail: []uint32{1, 2, 3}})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		for _, bufSize := range unknownSizeBufSizes {
			dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
			got := &usTailTinyMax{}
			if err := dsr.UnmarshalSSZReader(got, bytes.NewReader(want), -1); err != nil {
				t.Fatalf("buf=%d: %v", bufSize, err)
			}
			if len(got.Tail) != 3 {
				t.Fatalf("buf=%d: got %v", bufSize, got.Tail)
			}
		}
	})

	// A trailing string over its ssz-max is rejected while reading.
	t.Run("string over ssz-max", func(t *testing.T) {
		type wide struct {
			Head uint32
			Tail string `ssz-max:"512"`
		}
		over, err := ds.MarshalSSZ(&wide{Head: 1, Tail: string(make([]byte, 200))})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		for _, bufSize := range unknownSizeBufSizes {
			dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
			err := dsr.UnmarshalSSZReader(&usTailString{}, bytes.NewReader(over), -1)
			if !errors.Is(err, sszutils.ErrListTooBig) {
				t.Fatalf("buf=%d: err = %v, want ErrListTooBig", bufSize, err)
			}
		}
	})
}

// Growth must clamp to ssz-max rather than overshooting it, and an array-backed
// trailing list (which cannot grow) falls back to materialising the region.
func TestUnknownSizeTrailingListClampAndArray(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())

	t.Run("growth clamped to ssz-max", func(t *testing.T) {
		type clamped struct {
			Head uint32
			Tail []uint32 `ssz-max:"12"`
		}
		tail := make([]uint32, 12)
		for i := range tail {
			tail[i] = uint32(i)
		}
		want, err := ds.MarshalSSZ(&clamped{Head: 1, Tail: tail})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		for _, bufSize := range []int{8, 16, 24, 32} {
			dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
			got := &clamped{}
			if err := dsr.UnmarshalSSZReader(got, bytes.NewReader(want), -1); err != nil {
				t.Fatalf("buf=%d: %v", bufSize, err)
			}
			if len(got.Tail) != 12 {
				t.Fatalf("buf=%d: decoded %d elements", bufSize, len(got.Tail))
			}
		}
	})

	// A reader that fails partway through a trailing byte list must surface the
	// read error rather than a decode error.
	t.Run("read error in a trailing byte list", func(t *testing.T) {
		want := errors.New("boom")
		payload, err := ds.MarshalSSZ(&usTailString{Head: 1, Tail: "some trailing text"})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(8))
		err = dsr.UnmarshalSSZReader(&usTailString{}, &failAfterReader{data: payload, after: 10, err: want}, -1)
		if !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})

	// The same for a trailing list of fixed elements, which reads element by
	// element rather than in bulk.
	t.Run("read error in a trailing element list", func(t *testing.T) {
		want := errors.New("boom")
		payload, err := ds.MarshalSSZ(&usTailElems{Head: 1, Tail: []uint32{1, 2, 3, 4, 5, 6}})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(8))
		err = dsr.UnmarshalSSZReader(&usTailElems{}, &failAfterReader{data: payload, after: 12, err: want}, -1)
		if !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})
}

// failAfterReader serves data up to a point, then fails.
type failAfterReader struct {
	data  []byte
	pos   int
	after int
	err   error
}

func (r *failAfterReader) Read(p []byte) (int, error) {
	if r.pos >= r.after {
		return 0, r.err
	}
	n := min(len(p), r.after-r.pos)
	n = min(n, len(r.data)-r.pos)
	copy(p, r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

// A delegate takes a []byte, so it cannot consume an open region incrementally:
// as a trailing field it forces the region to be materialised first.
type usDynDelegate struct {
	Data []byte `ssz-max:"64"`
}

func (d *usDynDelegate) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, d.Data...), nil
}

func (d *usDynDelegate) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) error {
	d.Data = append([]byte(nil), buf...)
	return nil
}

func (d *usDynDelegate) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return len(d.Data) }

type usTailDelegate struct {
	Head uint32
	Tail *usDynDelegate
}

func TestUnknownSizeTrailingDelegate(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	src := &usTailDelegate{Head: 7, Tail: &usDynDelegate{Data: []byte("a delegated trailing payload")}}
	want, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
		got := &usTailDelegate{}
		if err := dsr.UnmarshalSSZReader(got, bytes.NewReader(want), -1); err != nil {
			t.Fatalf("buf=%d: %v", bufSize, err)
		}
		if got.Tail == nil || !bytes.Equal(got.Tail.Data, src.Tail.Data) {
			t.Fatalf("buf=%d: got %q", bufSize, got.Tail)
		}
	}
}

// A fixed-length vector of dynamic elements as the trailing region: the vector
// length comes from the type, but the last element still runs to EOF.
type usTailDynVector struct {
	Head uint32
	Tail [3]*usInner
}

func TestUnknownSizeTrailingDynamicVector(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	src := &usTailDynVector{Head: 4, Tail: [3]*usInner{
		{A: 1, B: []byte("one")},
		{A: 2, B: nil},
		{A: 3, B: []byte("a longer trailing payload")},
	}}
	want, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
		got := &usTailDynVector{}
		if err := dsr.UnmarshalSSZReader(got, bytes.NewReader(want), -1); err != nil {
			t.Fatalf("buf=%d: %v", bufSize, err)
		}
		re, err := dsr.MarshalSSZ(got)
		if err != nil {
			t.Fatalf("buf=%d re-marshal: %v", bufSize, err)
		}
		if !bytes.Equal(want, re) {
			t.Fatalf("buf=%d: want %x got %x", bufSize, want, re)
		}

		// Every truncation must reach the same verdict as the buffer path.
		for cut := 0; cut < len(want); cut++ {
			se := dsr.UnmarshalSSZReader(&usTailDynVector{}, bytes.NewReader(want[:cut]), -1)
			be := dsr.UnmarshalSSZ(&usTailDynVector{}, want[:cut])
			if (se == nil) != (be == nil) {
				t.Fatalf("buf=%d cut=%d: verdict differs: stream=%v buffer=%v", bufSize, cut, se, be)
			}
		}
	}
}

// A trailing region that its type does not fully consume must be rejected. An
// optional-list with a fixed-size element reads exactly one element, so any
// bytes after it are trailing data that the end-of-input assertion has to catch.
func TestUnknownSizeTrailingUnderConsumption(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	want, err := ds.MarshalSSZ(&usTailOptional{Head: 1, Tail: &usFixed{A: 9, B: [4]byte{1, 2, 3, 4}}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	over := append(append([]byte{}, want...), 0xff)

	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
		streamErr := dsr.UnmarshalSSZReader(&usTailOptional{}, bytes.NewReader(over), -1)
		bufErr := dsr.UnmarshalSSZ(&usTailOptional{}, over)
		if (streamErr == nil) != (bufErr == nil) {
			t.Fatalf("buf=%d: verdict differs: stream=%v buffer=%v", bufSize, streamErr, bufErr)
		}
		if streamErr == nil {
			t.Fatalf("buf=%d: an under-consumed trailing region was accepted", bufSize)
		}
	}
}

// A reader that fails while the decoder is probing the trailing region must
// surface that error. The probe happens at several points: the emptiness test
// for dynamic and optional lists, and the end-of-input assertion that closes an
// open region. Sweeping the failure point covers all of them.
func TestUnknownSizeTrailingProbeReadErrors(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz())
	boom := errors.New("boom")

	samples := map[string]any{
		"dynamic-list":   &usDeepTail{Head: 1, Tail: []*usInner{{A: 1, B: []byte("xx")}, {A: 2, B: []byte("yy")}}},
		"dynamic-vector": &usTailDynVector{Head: 2, Tail: [3]*usInner{{A: 1}, {A: 2}, {A: 3, B: []byte("zz")}}},
		"optional-list":  &usTailOptional{Head: 3, Tail: &usFixed{A: 9}},
		"element-list":   &usTailElems{Head: 4, Tail: []uint32{1, 2, 3, 4}},
	}

	for name, sample := range samples {
		t.Run(name, func(t *testing.T) {
			payload, err := ds.MarshalSSZ(sample)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			for _, bufSize := range []int{8, 16} {
				for after := 1; after <= len(payload); after++ {
					dsr := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(bufSize))
					target := reflect.New(reflect.TypeOf(sample).Elem()).Interface()
					err := dsr.UnmarshalSSZReader(target, &failAfterReader{data: payload, after: after, err: boom}, -1)
					if err == nil {
						t.Fatalf("buf=%d after=%d: a truncated-by-error stream decoded cleanly", bufSize, after)
					}
					// The reader's error must not be swallowed by a decode error
					// when it happens before the payload is exhausted.
					if after < len(payload) && !errors.Is(err, boom) && !errors.Is(err, sszutils.ErrUnexpectedEOF) {
						t.Fatalf("buf=%d after=%d: unexpected err %v", bufSize, after, err)
					}
				}
			}
		})
	}
}

type terminalDataErrorReader struct {
	data []byte
	pos  int
	err  error
}

func (r *terminalDataErrorReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	if r.pos == len(r.data) {
		return n, r.err
	}
	return n, nil
}

// A reader may return data and an error together. io.EOF means those bytes are
// the clean end of input, but every other error is part of the reader's result:
// accepting the SSZ value would discard an integrity or decompression verdict.
func TestUnmarshalSSZReaderPreservesTerminalDataErrors(t *testing.T) {
	type fixed struct {
		Data [16]byte
	}

	payload := make([]byte, 16)
	for i := range payload {
		payload[i] = byte(i + 1)
	}

	for name, want := range map[string]error{
		"integrity":      errors.New("checksum failed"),
		"unexpected EOF": io.ErrUnexpectedEOF,
	} {
		t.Run(name, func(t *testing.T) {
			for _, size := range []int{len(payload), -1} {
				mode := "known"
				if size < 0 {
					mode = "unknown"
				}
				t.Run(mode, func(t *testing.T) {
					reader := &terminalDataErrorReader{data: payload, err: want}
					ds := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(8))
					var out fixed
					err := ds.UnmarshalSSZReader(&out, reader, size)
					if !errors.Is(err, want) {
						t.Fatalf("UnmarshalSSZReader error = %v, want %v", err, want)
					}
				})
			}
		})
	}
}

// A peer that declares a huge field in a tiny payload must not be able to make
// the decoder allocate from that declaration.
//
// Inside an open region an offset is validated against the allowance rather than
// against bytes that exist, and pushing a limit for a non-trailing dynamic field
// turns the open region into a bounded one. If that bounded extent were treated
// as known, the field's own decode would size an allocation from it before
// reading any payload: 12 crafted bytes pinned ~500 MB of heap while the peer
// simply kept the connection open.
func TestUnknownSizeDoesNotAllocateFromDeclaredOffsets(t *testing.T) {
	type twoDyn struct {
		A []byte `ssz-max:"1073741824"` // 1 GiB, as ExecutionPayload transactions are
		B []byte `ssz-max:"1073741824"`
	}

	// offset(A)=8, offset(B)=500 MB: A's region is declared as ~500 MB. The
	// tail pads past the initial buffer fill so the decode starts in an open
	// region rather than collapsing to a known length.
	padded := make([]byte, 12+4096)
	binary.LittleEndian.PutUint32(padded[0:4], 8)
	binary.LittleEndian.PutUint32(padded[4:8], 500_000_000)

	ds := NewDynSsz(nil, WithNoFastSsz())

	// The bad allocation is freed as soon as the decode fails, so measuring
	// afterwards sees nothing. What matters is the peak while the decode is
	// running — that is the memory an idle peer can pin by staying connected.
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	var peak uint64
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			default:
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > peak {
					peak = m.HeapAlloc
				}
			}
		}
	}()

	_ = ds.UnmarshalSSZReader(&twoDyn{}, &blockingReader{data: padded}, -1)

	close(stop)
	<-sampled

	const limit = 64 << 20 // generous: the honest cost here is kilobytes
	if peak > base.HeapAlloc+limit {
		t.Fatalf("declared offsets drove a %d byte peak heap from a %d byte payload",
			peak-base.HeapAlloc, len(padded))
	}
}

// blockingReader serves its data and then reports a read failure, standing in
// for a peer that delivers a little data and then goes quiet. It fails rather
// than blocking so the test terminates — by then any allocation driven by the
// declared offsets has already happened.
type blockingReader struct {
	data []byte
	pos  int
}

func (r *blockingReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

// A limit derived inside an open region bounds reads but is not a verified
// extent, so it must not be reported as a known length.
func TestUnknownSizeDerivedLimitIsNotKnownLength(t *testing.T) {
	dec := sszutils.NewUnknownStreamDecoder(bytes.NewReader(make([]byte, 16)), 8, 0)
	dec.PushOpenLimit()
	dec.PushLimit(500_000_000)
	if dec.LengthKnown() {
		t.Fatal("a limit derived from an unverified offset must not report a known length")
	}
	if got := dec.GetLength(); got != 500_000_000 {
		t.Fatalf("GetLength = %d, want the declared limit for offset arithmetic", got)
	}
	// Consuming it must not preallocate from the declaration, and must fail at
	// the real end of input: the region was declared bounded, so stopping short
	// of its limit is truncated input rather than a short result.
	if _, err := dec.DecodeRemaining(-1); !errors.Is(err, sszutils.ErrUnexpectedEOF) {
		t.Fatalf("DecodeRemaining = %v, want ErrUnexpectedEOF", err)
	}
}

// A dynamic list takes its element count from the first offset, so the count is
// declared by the input rather than witnessed by it. Sizing the offset table
// from that declaration let a peer turn a few delivered bytes into a large
// allocation, independently of the region-length vector above: with a realistic
// ssz-max (BeaconState.Validators is 2^40) the limit check does not constrain it.
func TestUnknownSizeDoesNotAllocateFromDeclaredElementCount(t *testing.T) {
	type inner struct {
		Data []byte `ssz-max:"1024"`
	}
	type outer struct {
		Items []*inner `ssz-max:"1099511627776"`
	}

	// offset(Items)=4, first element offset 400 MB => 100 million declared
	// elements from eight crafted bytes.
	payload := make([]byte, 8+4096)
	binary.LittleEndian.PutUint32(payload[0:4], 4)
	binary.LittleEndian.PutUint32(payload[4:8], 400_000_000)

	ds := NewDynSsz(nil, WithNoFastSsz())

	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	var peak uint64
	stop, sampled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampled)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			default:
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > peak {
					peak = m.HeapAlloc
				}
			}
		}
	}()

	_ = ds.UnmarshalSSZReader(&outer{}, &blockingReader{data: payload}, -1)

	close(stop)
	<-sampled

	const limit = 64 << 20
	if peak > base.HeapAlloc+limit {
		t.Fatalf("a declared element count drove a %d byte peak heap from a %d byte payload",
			peak-base.HeapAlloc, len(payload))
	}
}

// In an unknown-size region, a dynamic-list offset table proves the element
// count but it does not prove that even the first element body exists. The
// reflection stream decoder must reserve only a small prefix of a wide []T
// before attempting that body, rather than materialising the schema's entire
// maximum result.
func TestUnknownSizeDynamicListWideValueAllocationIsIncremental(t *testing.T) {
	type wideDynamicElement struct {
		Fixed [64 << 10]byte
		Tail  []byte `ssz-max:"1"`
	}
	type wideDynamicList struct {
		Items []wideDynamicElement `ssz-max:"512"`
	}

	const itemCount = 512
	offsetTable := make([]byte, itemCount*4)
	for pos := 0; pos < len(offsetTable); pos += 4 {
		binary.LittleEndian.PutUint32(offsetTable[pos:pos+4], uint32(len(offsetTable)))
	}
	payload := make([]byte, 4+len(offsetTable))
	binary.LittleEndian.PutUint32(payload[:4], 4)
	copy(payload[4:], offsetTable)

	ds := NewDynSsz(
		nil,
		WithNoFastSsz(),
		WithStreamReaderBufferSize(8),
		WithMaxStreamSize(128<<20),
	)
	if _, err := ds.SizeSSZ(&wideDynamicList{}); err != nil {
		t.Fatalf("warm type cache: %v", err)
	}

	valid := wideDynamicList{Items: make([]wideDynamicElement, 2)}
	valid.Items[0].Fixed[0] = 1
	valid.Items[0].Tail = []byte{2}
	valid.Items[1].Fixed[0] = 3
	validPayload, err := ds.MarshalSSZ(&valid)
	if err != nil {
		t.Fatalf("marshal valid list: %v", err)
	}
	var roundTrip wideDynamicList
	if err := ds.UnmarshalSSZReader(&roundTrip, bytes.NewReader(validPayload), -1); err != nil {
		t.Fatalf("incrementally decode valid list: %v", err)
	}
	if len(roundTrip.Items) != 2 ||
		cap(roundTrip.Items) != 2 ||
		roundTrip.Items[0].Fixed[0] != 1 ||
		!bytes.Equal(roundTrip.Items[0].Tail, []byte{2}) ||
		roundTrip.Items[1].Fixed[0] != 3 {
		t.Fatal("incrementally grown list did not round-trip")
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	var out wideDynamicList
	if err := ds.UnmarshalSSZReader(&out, bytes.NewReader(payload), -1); err == nil {
		t.Fatal("offset table without element bodies decoded successfully")
	}

	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	const allocationLimit = 4 << 20
	if allocated > allocationLimit {
		t.Fatalf(
			"%d bytes of malformed input allocated %d bytes, want at most %d",
			len(payload),
			allocated,
			allocationLimit,
		)
	}
}

// eofWithDataReader delivers its final bytes together with io.EOF, which the
// io.Reader contract permits. That makes the decoder observe EOF while data is
// still buffered, so the stream length becomes exact while a region derived
// from an earlier offset still claims far more.
type eofWithDataReader struct {
	data []byte
	pos  int
}

func (r *eofWithDataReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	if r.pos >= len(r.data) {
		return n, io.EOF
	}
	return n, nil
}

// Discovering EOF must not retroactively make a region declared by a hostile
// offset trustworthy. The list decoder sizes its slice exactly once the length
// is known, so a region still claiming 400 MB after a 264 byte stream ended
// would drive the allocation the incremental growth exists to prevent.
func TestUnknownSizeStaleRegionDoesNotSizeAllocation(t *testing.T) {
	type twoDyn struct {
		A []uint32 `ssz-max:"1099511627776"`
		B []byte   `ssz-max:"1024"`
	}

	// offset(A)=8, offset(B)=400 MB: A's region is declared as ~400 MB while
	// the payload holds 64 elements. A tiny read buffer keeps the decode in an
	// open region, and the reader hands its last bytes back with io.EOF.
	const items = 64
	payload := make([]byte, 8+items*4)
	binary.LittleEndian.PutUint32(payload[0:4], 8)
	binary.LittleEndian.PutUint32(payload[4:8], 400_000_000)

	ds := NewDynSsz(nil, WithNoFastSsz(), WithStreamReaderBufferSize(16))

	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	var peak uint64
	stop, sampled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampled)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			default:
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > peak {
					peak = m.HeapAlloc
				}
			}
		}
	}()

	err := ds.UnmarshalSSZReader(&twoDyn{}, &eofWithDataReader{data: payload}, -1)

	close(stop)
	<-sampled

	if err == nil {
		t.Fatal("a region declared past the end of the stream must not decode")
	}
	const limit = 64 << 20
	if peak > base.HeapAlloc+limit {
		t.Fatalf("a stale declared region drove a %d byte peak heap from a %d byte payload",
			peak-base.HeapAlloc, len(payload))
	}
}

// A big.Int with no static ssz-max has no read cap, so an over-long stream
// surfaces as the decoder's own limit error. It must not be mapped through the
// ssz-max check, which has nothing to report and would return nil.
func TestUnknownSizeBigIntWithoutLimitSurfacesStreamLimit(t *testing.T) {
	type T struct{ N big.Int }

	payload := make([]byte, 4+200)
	binary.LittleEndian.PutUint32(payload[0:4], 4)
	for i := 5; i < len(payload); i++ {
		payload[i] = 0x01
	}

	ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes(),
		WithStreamReaderBufferSize(16), WithMaxStreamSize(64))

	var out T
	err := ds.UnmarshalSSZReader(&out, &eofWithDataReader{data: payload}, -1)
	if !errors.Is(err, sszutils.ErrStreamTooLarge) {
		t.Fatalf("UnmarshalSSZReader = %v, want ErrStreamTooLarge", err)
	}
}

type asyncHashingElement struct {
	A uint64
	B uint64
	C [32]byte
	D [48]byte `ssz-size:"48"`
}

type asyncHashingContainer struct {
	Binary      []asyncHashingElement `ssz-max:"1099511627776"`
	Progressive []asyncHashingElement `ssz-type:"progressive-list"`
}

// TestWithAsyncHashing verifies the DynSsz-level gate: instances with the
// option produce identical roots to a plain instance — for the fast and the
// native hash backend alike — and a plain instance stays ungated while async
// hashing is enabled process-wide.
func TestWithAsyncHashing(t *testing.T) {
	defer hasher.DisableAsyncHashing()

	elements := make([]asyncHashingElement, 20000)
	for i := range elements {
		elements[i].A = uint64(i)
		binary.LittleEndian.PutUint64(elements[i].C[:8], uint64(i))
		binary.LittleEndian.PutUint64(elements[i].D[:8], uint64(i))
	}
	source := &asyncHashingContainer{Binary: elements, Progressive: elements}

	plain := NewDynSsz(nil)
	want, err := plain.HashTreeRoot(source)
	if err != nil {
		t.Fatal(err)
	}

	async := NewDynSsz(nil, WithAsyncHashing(4))
	got, err := async.HashTreeRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("async root %x != plain root %x", got, want)
	}

	// The plain instance keeps hashing synchronously while async hashing is
	// enabled process-wide.
	if got, err := plain.HashTreeRoot(source); err != nil || got != want {
		t.Errorf("ungated instance root %x (err %v) != %x", got, err, want)
	}

	// Gate-only variant: workers == 0 must not reconfigure the process-wide
	// state, only opt the instance in.
	gateOnly := NewDynSsz(nil, WithAsyncHashing(0))
	if got, err := gateOnly.HashTreeRoot(source); err != nil || got != want {
		t.Errorf("gate-only instance root %x (err %v) != %x", got, err, want)
	}

	// The native hash backend participates too: its hash function draws
	// per-call instances from a pool, making it safe for the workers.
	native := NewDynSsz(nil, WithAsyncHashing(4), WithNoFastHash())
	if got, err := native.HashTreeRoot(source); err != nil || got != want {
		t.Errorf("native-hash instance root %x (err %v) != %x", got, err, want)
	}
}

// negSizeCustom reports a negative size; the marshal and size entry points
// reject it before any allocation.
type negSizeCustom struct{}

var _ = sszutils.Annotate[negSizeCustom](`ssz-type:"custom"`)

func (n *negSizeCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return -1 }

func (n *negSizeCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, _ sszutils.Encoder) error {
	return nil
}

func (n *negSizeCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
	return nil
}

func (n *negSizeCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// hugeSizeCustom claims 2GiB-1 per value while writing a single byte, driving
// offset arithmetic past the 4-byte range without the memory cost.
type hugeSizeCustom struct{}

var _ = sszutils.Annotate[hugeSizeCustom](`ssz-type:"custom"`)

func (h *hugeSizeCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return math.MaxInt32 }

func (h *hugeSizeCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, e sszutils.Encoder) error {
	e.EncodeUint8(0)
	return nil
}

func (h *hugeSizeCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
	return nil
}

func (h *hugeSizeCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// emptyDynCustom claims zero bytes and occupies zero Go bytes, so a billion
// elements build an offset table past the offset range at no memory cost.
type emptyDynCustom struct{}

var _ = sszutils.Annotate[emptyDynCustom](`ssz-type:"custom"`)

func (h *emptyDynCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 0 }

func (h *emptyDynCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, _ sszutils.Encoder) error {
	return nil
}

func (h *emptyDynCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, _ sszutils.Decoder) error {
	return nil
}

func (h *emptyDynCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// A negative size from a delegated sizer must surface as an error from every
// size-consuming entry point rather than wrapping into an allocation.
func TestMarshalNegativeDelegatedSize(t *testing.T) {
	ds := NewDynSsz(nil, WithExtendedTypes(), WithNoDelegation(), WithNoFastSsz())
	v := &negSizeCustom{}

	if _, err := ds.MarshalSSZ(v); err == nil {
		t.Error("MarshalSSZ should reject a negative size")
	}
	if _, err := ds.MarshalSSZTo(v, nil); err == nil {
		t.Error("MarshalSSZTo should reject a negative size")
	}
	if _, err := ds.SizeSSZ(v); err == nil {
		t.Error("SizeSSZ should reject a negative size")
	}

	// A nested delegate is rejected where its size is taken, before it can
	// drive an offset below the table.
	type negHolder struct {
		A negSizeCustom
		B []byte `ssz-max:"8"`
	}
	h := &negHolder{B: []byte{1, 2}}
	if _, err := ds.MarshalSSZ(h); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("MarshalSSZ nested: err = %v, want the SSZ size limit reported", err)
	}
	var w bytes.Buffer
	if err := ds.MarshalSSZWriter(h, &w); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("MarshalSSZWriter nested: err = %v, want the SSZ size limit reported", err)
	}
	if _, err := ds.SizeSSZ(h); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("SizeSSZ nested: err = %v, want the SSZ size limit reported", err)
	}
}

// Claimed element sizes drive the offset tables the streaming marshal writes
// before the bodies; totals past the 4-byte offset range must reject instead
// of truncating. The claims come from lying sizers, so no real memory moves.
func TestMarshalWriterOffsetOverflow(t *testing.T) {
	ds := NewDynSsz(nil, WithExtendedTypes())

	expectOffsetErr := func(t *testing.T, err error) {
		t.Helper()
		// A claimed total past the SSZ size limit is refused by the size walk
		// before any offset write runs; a value the walk accepts is refused at
		// the first offset that cannot be represented. Both verdicts reject.
		if err == nil {
			t.Error("expected an error for the oversized claims")
			return
		}
		if !errors.Is(err, sszutils.ErrOffset) && !errors.Is(err, sszutils.ErrSszSizeExceeded) {
			t.Errorf("expected an offset or size error, got: %v", err)
		}
	}

	t.Run("list offset table", func(t *testing.T) {
		// The reflection context is driven on a bare list root: any wrapper
		// would size-walk the billion no-op elements before marshaling starts,
		// while the list path itself rejects at the first offset write.
		v := make([]emptyDynCustom, (1<<30)+1)
		desc, err := ds.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(v), nil, []ssztypes.SszMaxSizeHint{{Size: 2000000000}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx := reflection.NewReflectionCtx(ds, nil, false, true, false, 0)
		expectOffsetErr(t, ctx.MarshalSSZ(desc, reflect.ValueOf(v), sszutils.NewStreamEncoder(io.Discard, 0)))
	})

	// The walk that precedes a public marshal refuses a claimed total past the
	// SSZ size limit, so the offset writes below are reached by driving the
	// reflection context directly, on a value whose total is refused but whose
	// individual offsets are what the writer forms first.
	directDesc := func(t *testing.T, v any, sizeHints []ssztypes.SszSizeHint, maxHints []ssztypes.SszMaxSizeHint) *ssztypes.TypeDescriptor {
		t.Helper()
		desc, err := ds.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(v), sizeHints, maxHints, nil)
		if err != nil {
			t.Fatal(err)
		}
		return desc
	}
	marshalDirect := func(t *testing.T, v any, desc *ssztypes.TypeDescriptor) error {
		t.Helper()
		ctx := reflection.NewReflectionCtx(ds, nil, false, true, false, 0)
		return ctx.MarshalSSZ(desc, reflect.ValueOf(v), sszutils.NewStreamEncoder(io.Discard, 0))
	}

	t.Run("list element offsets accumulate", func(t *testing.T) {
		v := make([]hugeSizeCustom, 3)
		desc := directDesc(t, v, nil, []ssztypes.SszMaxSizeHint{{Size: 16}})
		expectOffsetErr(t, marshalDirect(t, v, desc))
	})

	t.Run("vector element offsets accumulate", func(t *testing.T) {
		v := make([]hugeSizeCustom, 3)
		desc := directDesc(t, v, []ssztypes.SszSizeHint{{Size: 3}}, nil)
		expectOffsetErr(t, marshalDirect(t, v, desc))
	})

	t.Run("vector zero-fill element offsets accumulate", func(t *testing.T) {
		v := make([]hugeSizeCustom, 1)
		desc := directDesc(t, v, []ssztypes.SszSizeHint{{Size: 4}}, nil)
		expectOffsetErr(t, marshalDirect(t, v, desc))
	})

	t.Run("container field offsets past the range", func(t *testing.T) {
		type C struct {
			A hugeSizeCustom `ssz-type:"custom"`
			B hugeSizeCustom `ssz-type:"custom"`
			C hugeSizeCustom `ssz-type:"custom"`
		}
		v := C{}
		expectOffsetErr(t, marshalDirect(t, v, directDesc(t, v, nil, nil)))
	})

	t.Run("list offsets accumulate", func(t *testing.T) {
		type L struct {
			Items []hugeSizeCustom `ssz-max:"16"`
		}
		v := &L{Items: make([]hugeSizeCustom, 3)}
		expectOffsetErr(t, ds.MarshalSSZWriter(v, io.Discard))
	})

	t.Run("vector offsets accumulate", func(t *testing.T) {
		type V struct {
			Items []hugeSizeCustom `ssz-size:"3"`
		}
		v := &V{Items: make([]hugeSizeCustom, 3)}
		expectOffsetErr(t, ds.MarshalSSZWriter(v, io.Discard))
	})

	t.Run("vector zero-fill offsets accumulate", func(t *testing.T) {
		type V struct {
			Items []hugeSizeCustom `ssz-size:"4"`
		}
		v := &V{Items: make([]hugeSizeCustom, 1)}
		expectOffsetErr(t, ds.MarshalSSZWriter(v, io.Discard))
	})

	t.Run("container field offsets", func(t *testing.T) {
		type C struct {
			A hugeSizeCustom `ssz-type:"custom"`
			B hugeSizeCustom `ssz-type:"custom"`
			C hugeSizeCustom `ssz-type:"custom"`
		}
		expectOffsetErr(t, ds.MarshalSSZWriter(&C{}, io.Discard))
	})
}

// inflatingEncoder is seekable and reports positions far past the bytes it
// receives, so the post-marshal offset patches see encodings past the 4-byte
// offset range without the memory cost.
type inflatingEncoder struct{ pos int }

func (e *inflatingEncoder) Seekable() bool { return true }
func (e *inflatingEncoder) GetPosition() int {
	e.pos += 1 << 30
	return e.pos
}
func (e *inflatingEncoder) GetBuffer() []byte              { return nil }
func (e *inflatingEncoder) SetBuffer(_ []byte)             {}
func (e *inflatingEncoder) EncodeBool(_ bool)              {}
func (e *inflatingEncoder) EncodeUint8(_ uint8)            {}
func (e *inflatingEncoder) EncodeUint16(_ uint16)          {}
func (e *inflatingEncoder) EncodeUint32(_ uint32)          {}
func (e *inflatingEncoder) EncodeUint64(_ uint64)          {}
func (e *inflatingEncoder) EncodeBytes(_ []byte)           {}
func (e *inflatingEncoder) EncodeOffset(_ uint32)          {}
func (e *inflatingEncoder) EncodeOffsetAt(_ int, _ uint32) {}
func (e *inflatingEncoder) EncodeZeroPadding(_ int)        {}

// The seekable marshal paths patch offsets from real encoder positions after
// each element; positions past the 4-byte offset range must reject instead of
// truncating.
func TestMarshalSeekableOffsetOverflow(t *testing.T) {
	ds := NewDynSsz(nil)

	run := func(t *testing.T, v any) {
		t.Helper()
		desc, err := ds.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(v), nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx := reflection.NewReflectionCtx(ds, nil, false, true, false, 0)
		if err := ctx.MarshalSSZ(desc, reflect.ValueOf(v), &inflatingEncoder{}); err == nil || !errors.Is(err, sszutils.ErrOffset) {
			t.Errorf("expected offset range error, got: %v", err)
		}
	}

	t.Run("vector element patches", func(t *testing.T) {
		type V struct {
			Items [][]uint8 `ssz-size:"8" ssz-max:"?,16"`
		}
		run(t, &V{Items: [][]uint8{{1}, {2}, {3}, {4}, {5}, {6}, {7}, {8}}})
	})

	t.Run("vector zero-fill patches", func(t *testing.T) {
		type V struct {
			Items [][]uint8 `ssz-size:"8" ssz-max:"?,16"`
		}
		run(t, &V{Items: [][]uint8{{1}}})
	})

	t.Run("list element patches", func(t *testing.T) {
		type L struct {
			Items [][]uint8 `ssz-max:"16,16"`
		}
		run(t, &L{Items: [][]uint8{{1}, {2}, {3}, {4}, {5}, {6}, {7}, {8}}})
	})

	t.Run("container field patches", func(t *testing.T) {
		// The container patch accumulator holds encoder positions in int;
		// positions past the 32-bit range cannot exist on a 32-bit platform.
		skipUnless64Bit(t)
		type C struct {
			A []uint8 `ssz-max:"16"`
			B []uint8 `ssz-max:"16"`
			C []uint8 `ssz-max:"16"`
			D []uint8 `ssz-max:"16"`
			E []uint8 `ssz-max:"16"`
		}
		run(t, &C{})
	})
}

// GetTree honors WithNoFastHash: finalization runs on the native sha256
// implementation and still yields a finalized tree with the correct root.
func TestGetTreeNoFastHash(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoFastHash())
	container := &testSimpleContainer{Value: 42}

	node, err := ds.GetTree(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	rootValue := node.Value()
	if rootValue == nil {
		t.Fatal("expected cached root value on tree returned by GetTree")
	}

	root, err := ds.HashTreeRoot(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(rootValue, root[:]) {
		t.Fatalf("tree root value = %x, want %x", rootValue, root)
	}
}

// GetTree on an instance with async hashing enabled still returns a
// finalized, correct tree; tree finalization itself runs sequentially.
func TestGetTreeAsyncHashing(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithAsyncHashing(4))
	defer hasher.DisableAsyncHashing()
	container := &testSimpleContainer{Value: 42}

	node, err := ds.GetTree(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if node.Value() == nil {
		t.Fatal("expected cached root value on tree returned by GetTree")
	}

	root, err := ds.HashTreeRoot(container)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(node.Value(), root[:]) {
		t.Fatalf("tree root value = %x, want %x", node.Value(), root)
	}
}

// GetTree hands back a tree that is safe for concurrent use immediately —
// no serial Hash/Prove call warms it up first. This pins the integration
// boundary superseding #221: the finalization inside GetTree is what makes
// the returned tree read-only. Needs -race to catch a lazy write sneaking
// back into the read paths.
func TestGetTreeImmediatelyConcurrent(t *testing.T) {
	type getTreeItem struct {
		A uint64
		B [32]byte
	}
	type getTreeState struct {
		Items []getTreeItem `ssz-max:"1024"`
		Flag  bool
	}
	source := &getTreeState{Flag: true}
	for i := 0; i < 300; i++ {
		item := getTreeItem{A: uint64(i)}
		binary.LittleEndian.PutUint64(item.B[:8], uint64(i*7+1))
		source.Items = append(source.Items, item)
	}

	ds := NewDynSsz(nil)
	want, err := ds.HashTreeRoot(source)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	tree, err := ds.GetTree(source)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}

	const goroutines = 16
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)
	for g := range goroutines {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()

			if got := tree.Hash(); !bytes.Equal(got, want[:]) {
				errCh <- fmt.Errorf("goroutine %d: Hash() = %x, want %x", g, got, want)
				return
			}
			if got := tree.Value(); !bytes.Equal(got, want[:]) {
				errCh <- fmt.Errorf("goroutine %d: Value() = %x, want %x", g, got, want)
				return
			}

			// gindices 2/3 are the container's fields, 4/5 the list's contents.
			gi := 2 + g%4
			proof, err := tree.Prove(gi)
			if err != nil {
				errCh <- fmt.Errorf("goroutine %d: Prove(%d): %v", g, gi, err)
				return
			}
			if ok, verifyErr := treeproof.VerifyProof(want[:], proof); verifyErr != nil || !ok {
				errCh <- fmt.Errorf("goroutine %d: VerifyProof(%d) = %v, %v", g, gi, ok, verifyErr)
				return
			}

			multiIndices := []int{2 + g%2, 4 + g%2}
			multiProof, err := tree.ProveMulti(multiIndices)
			if err != nil {
				errCh <- fmt.Errorf("goroutine %d: ProveMulti(%v): %v", g, multiIndices, err)
				return
			}
			if ok, verifyErr := treeproof.VerifyMultiproof(want[:], multiProof.Hashes, multiProof.Leaves, multiProof.Indices); verifyErr != nil || !ok {
				errCh <- fmt.Errorf("goroutine %d: VerifyMultiproof(%v) = %v, %v", g, multiIndices, ok, verifyErr)
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

// sizerOnly implements DynamicSizer but no marshaler or encoder; the sizer is
// correct and counts its calls.
type sizerOnly struct {
	A     uint64
	B     []byte `ssz-max:"8"`
	calls int
}

func (s *sizerOnly) SizeSSZDyn(_ sszutils.DynamicSpecs) int {
	s.calls++
	return 8 + 4 + len(s.B)
}

type sizerOnlyHolder struct {
	S sizerOnly
	T uint32
}

// TestSizerWithoutMarshalerIsUsed checks that a type's own sizer is consulted
// when defined, at the top level and nested, even when the bytes come from the
// reflection walk; the size agrees with the encoding on both paths.
func TestSizerWithoutMarshalerIsUsed(t *testing.T) {
	ds := NewDynSsz(nil)

	top := &sizerOnly{A: 7, B: []byte{1, 2, 3}}
	holder := &sizerOnlyHolder{S: sizerOnly{A: 7, B: []byte{1, 2, 3}}, T: 9}
	for _, v := range []any{top, holder} {
		data, err := ds.MarshalSSZ(v)
		if err != nil {
			t.Fatalf("%T marshal: %v", v, err)
		}
		size, err := ds.SizeSSZ(v)
		if err != nil {
			t.Fatalf("%T size: %v", v, err)
		}
		if size != len(data) {
			t.Fatalf("%T: SizeSSZ = %d, encoding is %d bytes", v, size, len(data))
		}
		var streamed bytes.Buffer
		if err := ds.MarshalSSZWriter(v, &streamed); err != nil {
			t.Fatalf("%T marshal writer: %v", v, err)
		}
		if !bytes.Equal(streamed.Bytes(), data) {
			t.Fatalf("%T: writer bytes differ", v)
		}
	}
	if top.calls == 0 {
		t.Error("top-level SizeSSZDyn was not consulted")
	}
	if holder.S.calls == 0 {
		t.Error("nested SizeSSZDyn was not consulted")
	}
}

// basicWithMethods is a named uint64 whose hash methods put the value.
type basicWithMethods uint64

func (b *basicWithMethods) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return binary.LittleEndian.AppendUint64(buf, uint64(*b)), nil
}

func (b *basicWithMethods) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) error {
	if len(buf) != 8 {
		return sszutils.ErrUnexpectedEOF
	}
	*b = basicWithMethods(binary.LittleEndian.Uint64(buf))
	return nil
}

func (b *basicWithMethods) SizeSSZDyn(_ sszutils.DynamicSpecs) int {
	return 8
}

func (b *basicWithMethods) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(uint64(*b))
	return nil
}

func (b *basicWithMethods) HashTreeRoot() ([32]byte, error) {
	var root [32]byte
	binary.LittleEndian.PutUint64(root[:], uint64(*b))
	return root, nil
}

type basicMethodsHolder struct {
	L []basicWithMethods `ssz-max:"8"`
	V [4]basicWithMethods
}

type basicMethodsPlain struct {
	L []uint64 `ssz-max:"8"`
	V [4]uint64
}

// A list or vector of a named basic type with its own hash methods packs its
// elements like the plain type does.
func TestPackedBasicElementsAreNotDelegated(t *testing.T) {
	holder := &basicMethodsHolder{L: []basicWithMethods{1, 2, 3}, V: [4]basicWithMethods{4, 5, 6, 7}}
	plain := &basicMethodsPlain{L: []uint64{1, 2, 3}, V: [4]uint64{4, 5, 6, 7}}

	for _, ds := range []*DynSsz{NewDynSsz(nil), NewDynSsz(nil, WithNoFastSsz()), NewDynSsz(nil, WithNoDelegation())} {
		holderBytes, err := ds.MarshalSSZ(holder)
		if err != nil {
			t.Fatalf("marshal holder: %v", err)
		}
		plainBytes, err := ds.MarshalSSZ(plain)
		if err != nil {
			t.Fatalf("marshal plain: %v", err)
		}
		if !bytes.Equal(holderBytes, plainBytes) {
			t.Fatalf("holder bytes %x != plain bytes %x", holderBytes, plainBytes)
		}

		holderRoot, err := ds.HashTreeRoot(holder)
		if err != nil {
			t.Fatalf("hash holder: %v", err)
		}
		plainRoot, err := ds.HashTreeRoot(plain)
		if err != nil {
			t.Fatalf("hash plain: %v", err)
		}
		if holderRoot != plainRoot {
			t.Fatalf("holder root %x != plain root %x", holderRoot, plainRoot)
		}

		tree, err := ds.GetTree(holder)
		if err != nil {
			t.Fatalf("tree holder: %v", err)
		}
		if !bytes.Equal(tree.Hash(), holderRoot[:]) {
			t.Fatalf("tree root %x != root %x", tree.Hash(), holderRoot)
		}

		var decoded basicMethodsHolder
		if err := ds.UnmarshalSSZ(&decoded, holderBytes); err != nil {
			t.Fatalf("unmarshal holder: %v", err)
		}
		if !reflect.DeepEqual(&decoded, holder) {
			t.Fatalf("decoded %+v != %+v", decoded, *holder)
		}
	}
}

// A fixed-width integer viewed through a byte schema while stored in a slice
// or array of a named uint8 type decodes element-wise; no path may assume the
// runtime slice is a plain []byte.
func TestLargeUintViewOverNamedBytes(t *testing.T) {
	type namedByte uint8
	type runtime struct {
		S []namedByte
		A [16]namedByte
	}
	type view struct {
		S []byte   `ssz-type:"uint256"`
		A [16]byte `ssz-type:"uint128"`
	}
	type plain struct {
		S []byte   `ssz-type:"uint256"`
		A [16]byte `ssz-type:"uint128"`
	}

	ds := NewDynSsz(nil)
	value := &runtime{S: make([]namedByte, 32)}
	twin := &plain{S: make([]byte, 32)}
	for i := range 32 {
		value.S[i] = namedByte(i + 1)
		twin.S[i] = byte(i + 1)
	}
	for i := range 16 {
		value.A[i] = namedByte(0xf0 + i)
		twin.A[i] = byte(0xf0 + i)
	}

	data, err := ds.MarshalSSZ(value, WithViewDescriptor(view{}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	twinData, err := ds.MarshalSSZ(twin)
	if err != nil {
		t.Fatalf("marshal twin: %v", err)
	}
	if !bytes.Equal(data, twinData) {
		t.Fatalf("bytes %x != twin %x", data, twinData)
	}
	root, err := ds.HashTreeRoot(value, WithViewDescriptor(view{}))
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	twinRoot, err := ds.HashTreeRoot(twin)
	if err != nil {
		t.Fatalf("hash twin: %v", err)
	}
	if root != twinRoot {
		t.Fatalf("root %x != twin %x", root, twinRoot)
	}

	var decoded runtime
	if err := ds.UnmarshalSSZ(&decoded, data, WithViewDescriptor(view{})); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(&decoded, value) {
		t.Fatalf("decoded %+v != %+v", decoded, *value)
	}
	var streamed runtime
	if err := ds.UnmarshalSSZReader(&streamed, bytes.NewReader(data), -1, WithViewDescriptor(view{})); err != nil {
		t.Fatalf("stream unmarshal: %v", err)
	}
	if !reflect.DeepEqual(&streamed, value) {
		t.Fatalf("stream decoded %+v != %+v", streamed, *value)
	}
}

// zeroSizeShell serializes to no bytes through its own buffer methods. It has
// no SSZ fields of its own, so it is only valid as a delegate and declares
// itself a fixed-size custom type; it rejects any bytes handed to it so a
// misframed region is detected.
type zeroSizeShell struct{}

var _ = sszutils.Annotate[zeroSizeShell](`ssz-type:"custom" ssz-static:"true"`)

func (z *zeroSizeShell) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}

func (z *zeroSizeShell) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) error {
	if len(buf) != 0 {
		return sszutils.ErrTrailingDataFn(len(buf))
	}
	return nil
}

func (z *zeroSizeShell) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 0 }

func (z *zeroSizeShell) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(0)
	return nil
}

type zeroShellHolder struct {
	Head zeroSizeShell
	X    uint64
	Mid  zeroSizeShell
	Tail []byte `ssz-max:"8"`
}

// A fixed-size delegate of size zero is framed at zero bytes on every decode
// path; it must not be handed the rest of the enclosing region.
func TestZeroSizeStaticDelegateFraming(t *testing.T) {
	ds := NewDynSsz(nil)
	src := &zeroShellHolder{X: 7, Tail: []byte{1, 2, 3}}
	want, err := ds.MarshalSSZ(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(want) != 8+4+3 {
		t.Fatalf("unexpected encoding %x", want)
	}
	wantRoot, err := ds.HashTreeRoot(src)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	check := func(name string, got *zeroShellHolder, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.X != src.X || !bytes.Equal(got.Tail, src.Tail) {
			t.Fatalf("%s: decoded %+v, want %+v", name, got, src)
		}
		gotRoot, err := ds.HashTreeRoot(got)
		if err != nil {
			t.Fatalf("%s hash: %v", name, err)
		}
		if gotRoot != wantRoot {
			t.Fatalf("%s: root %x, want %x", name, gotRoot, wantRoot)
		}
	}

	got := &zeroShellHolder{}
	check("buffer", got, ds.UnmarshalSSZ(got, want))
	got = &zeroShellHolder{}
	check("reader(exact)", got, ds.UnmarshalSSZReader(got, bytes.NewReader(want), len(want)))
	for _, bufSize := range unknownSizeBufSizes {
		dsr := NewDynSsz(nil, WithStreamReaderBufferSize(bufSize))
		got = &zeroShellHolder{}
		check(fmt.Sprintf("reader(-1,buf=%d)", bufSize), got, dsr.UnmarshalSSZReader(got, bytes.NewReader(want), -1))
	}
}

// wrappedWithMethods is a type wrapper around a uint64 whose hash methods put
// the wrapped value.
type wrappedWithMethods struct {
	Data uint64
}

func (w *wrappedWithMethods) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(w.Data)
	return nil
}

func (w *wrappedWithMethods) HashTreeRoot() ([32]byte, error) {
	var root [32]byte
	binary.LittleEndian.PutUint64(root[:], w.Data)
	return root, nil
}

// leafCustom is a custom type of a basic size (8 bytes) whose walker method
// merkleizes a leaf of its own.
type leafCustom struct{ V uint64 }

func (c *leafCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return binary.LittleEndian.AppendUint64(buf, c.V), nil
}

func (c *leafCustom) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) error {
	if len(buf) != 8 {
		return sszutils.ErrUnexpectedEOF
	}
	c.V = binary.LittleEndian.Uint64(buf)
	return nil
}

func (c *leafCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 8 }

func (c *leafCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	idx := hh.StartTree(sszutils.TreeTypeNone)
	hh.PutUint64(c.V)
	hh.Merkleize(idx)
	return nil
}

type leafCustomHolder struct {
	L []leafCustom `ssz-type:"?,custom" ssz-size:"?,8" ssz-max:"4"`
}

// rootOnlyCustom is a custom type of a basic size (2 bytes) whose only hash
// method returns its root, the padded value.
type rootOnlyCustom struct{ V uint16 }

func (c *rootOnlyCustom) MarshalSSZ() ([]byte, error) { return c.MarshalSSZTo(nil) }

func (c *rootOnlyCustom) MarshalSSZTo(buf []byte) ([]byte, error) {
	return binary.LittleEndian.AppendUint16(buf, c.V), nil
}

func (c *rootOnlyCustom) SizeSSZ() int { return 2 }

func (c *rootOnlyCustom) UnmarshalSSZ(buf []byte) error {
	if len(buf) != 2 {
		return sszutils.ErrUnexpectedEOF
	}
	c.V = binary.LittleEndian.Uint16(buf)
	return nil
}

func (c *rootOnlyCustom) HashTreeRoot() ([32]byte, error) {
	var root [32]byte
	binary.LittleEndian.PutUint16(root[:], c.V)
	return root, nil
}

type rootOnlyCustomHolder struct {
	R  []rootOnlyCustom  `ssz-type:"?,custom" ssz-size:"?,2" ssz-max:"8"`
	RV [4]rootOnlyCustom `ssz-type:"?,custom" ssz-size:"4,2"`
}

type rootOnlyCustomPlain struct {
	R  []uint16 `ssz-max:"8"`
	RV [4]uint16
}

type wrappedMethodsHolder struct {
	L []wrappedWithMethods  `ssz-max:"8" ssz-type:"?,wrapper"`
	V [4]wrappedWithMethods `ssz-type:"?,wrapper"`
}

type wrappedFieldHolder struct {
	F wrappedWithMethods `ssz-type:"wrapper"`
}

// A list or vector of wrappers around a basic value packs the wrapped values
// like the plain type does; a wrapper field is one leaf.
func TestPackedWrappedElementsAreNotDelegated(t *testing.T) {
	holder := &wrappedMethodsHolder{L: []wrappedWithMethods{{1}, {2}, {3}, {4}, {5}}, V: [4]wrappedWithMethods{{6}, {7}, {8}, {9}}}
	plain := &basicMethodsPlain{L: []uint64{1, 2, 3, 4, 5}, V: [4]uint64{6, 7, 8, 9}}

	for _, ds := range []*DynSsz{NewDynSsz(nil), NewDynSsz(nil, WithNoFastSsz()), NewDynSsz(nil, WithNoDelegation())} {
		holderBytes, err := ds.MarshalSSZ(holder)
		if err != nil {
			t.Fatalf("marshal holder: %v", err)
		}
		plainBytes, err := ds.MarshalSSZ(plain)
		if err != nil {
			t.Fatalf("marshal plain: %v", err)
		}
		if !bytes.Equal(holderBytes, plainBytes) {
			t.Fatalf("holder bytes %x != plain bytes %x", holderBytes, plainBytes)
		}

		holderRoot, err := ds.HashTreeRoot(holder)
		if err != nil {
			t.Fatalf("hash holder: %v", err)
		}
		plainRoot, err := ds.HashTreeRoot(plain)
		if err != nil {
			t.Fatalf("hash plain: %v", err)
		}
		if holderRoot != plainRoot {
			t.Fatalf("holder root %x != plain root %x", holderRoot, plainRoot)
		}

		tree, err := ds.GetTree(holder)
		if err != nil {
			t.Fatalf("tree holder: %v", err)
		}
		if !bytes.Equal(tree.Hash(), holderRoot[:]) {
			t.Fatalf("tree root %x != root %x", tree.Hash(), holderRoot)
		}

		// Every element has to reach the root.
		for i := range len(holder.L) + len(holder.V) {
			mutated := &wrappedMethodsHolder{L: append([]wrappedWithMethods(nil), holder.L...), V: holder.V}
			if i < len(holder.L) {
				mutated.L[i].Data = 0xff
			} else {
				mutated.V[i-len(holder.L)].Data = 0xff
			}
			mutatedRoot, mutateErr := ds.HashTreeRoot(mutated)
			if mutateErr != nil {
				t.Fatalf("hash mutated element %d: %v", i, mutateErr)
			}
			if mutatedRoot == holderRoot {
				t.Errorf("element %d does not reach the root", i)
			}
		}

		// A wrapper field is one leaf.
		fieldRoot, err := ds.HashTreeRoot(&wrappedFieldHolder{F: wrappedWithMethods{1}})
		if err != nil {
			t.Fatalf("hash wrapper field: %v", err)
		}
		plainFieldRoot, err := ds.HashTreeRoot(&struct{ F uint64 }{F: 1})
		if err != nil {
			t.Fatalf("hash plain field: %v", err)
		}
		if fieldRoot != plainFieldRoot {
			t.Fatalf("wrapper field root %x != plain field root %x", fieldRoot, plainFieldRoot)
		}
	}
}

// A custom element of a basic size whose walker method merkleizes a leaf of
// its own breaks the packed contract: the scope holds packed bytes and the
// leaf is a whole chunk, so the reduction is handed more chunks than the
// limit holds. Both walkers report it. One with only a root method hashes
// like the basic type it stands in for.
func TestPackedCustomDelegates(t *testing.T) {
	ds := NewDynSsz(nil)
	leaf := &leafCustomHolder{L: []leafCustom{{1}, {2}, {3}}}
	if _, err := ds.HashTreeRoot(leaf); !errors.Is(err, sszutils.ErrChunkLimitExceeded) {
		t.Errorf("leaf delegate: err = %v, want the chunk limit reported", err)
	}
	if _, err := ds.GetTree(leaf); !errors.Is(err, sszutils.ErrChunkLimitExceeded) {
		t.Errorf("leaf delegate tree: err = %v, want the chunk limit reported", err)
	}

	holder := &rootOnlyCustomHolder{R: []rootOnlyCustom{{1}, {2}, {3}}, RV: [4]rootOnlyCustom{{4}, {5}, {6}, {7}}}
	plain := &rootOnlyCustomPlain{R: []uint16{1, 2, 3}, RV: [4]uint16{4, 5, 6, 7}}
	holderRoot, err := ds.HashTreeRoot(holder)
	if err != nil {
		t.Fatalf("hash holder: %v", err)
	}
	plainRoot, err := ds.HashTreeRoot(plain)
	if err != nil {
		t.Fatalf("hash plain: %v", err)
	}
	if holderRoot != plainRoot {
		t.Fatalf("holder root %x != plain root %x", holderRoot, plainRoot)
	}
	tree, err := ds.GetTree(holder)
	if err != nil {
		t.Fatalf("tree holder: %v", err)
	}
	if !bytes.Equal(tree.Hash(), holderRoot[:]) {
		t.Fatalf("tree root %x != root %x", tree.Hash(), holderRoot)
	}
	for i := range 7 {
		mutated := &rootOnlyCustomHolder{R: append([]rootOnlyCustom(nil), holder.R...), RV: holder.RV}
		if i < 3 {
			mutated.R[i].V = 0xff
		} else {
			mutated.RV[i-3].V = 0xff
		}
		mutatedRoot, mutateErr := ds.HashTreeRoot(mutated)
		if mutateErr != nil {
			t.Fatalf("hash mutated element %d: %v", i, mutateErr)
		}
		if mutatedRoot == holderRoot {
			t.Errorf("element %d does not reach the root", i)
		}
	}
}

// viewNum is a basic type with a hand-written view hash method that puts the
// value as a basic type does; leafViewNum's view method merkleizes a leaf.
type viewNum uint16

func (v *viewNum) HashTreeRootWithDynView(view any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	if _, ok := view.(*uint16); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
		hh.PutUint16(uint16(*v))
		return nil
	}
}

type leafViewNum uint16

func (v *leafViewNum) HashTreeRootWithDynView(view any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	if _, ok := view.(*uint16); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
		idx := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutUint16(uint16(*v))
		hh.Merkleize(idx)
		return nil
	}
}

type viewNumHolder struct {
	V []viewNum
	F viewNum
}

type viewNumSchema struct {
	V []uint16 `ssz-max:"4"`
	F uint16
}

type leafViewHolder struct {
	L []leafViewNum
}

type leafViewSchema struct {
	L []uint16 `ssz-max:"4"`
}

// A basic-typed view element hashes through its view method like the plain
// schema; a view method that merkleizes a leaf of its own is rejected.
func TestPackedBasicViewElements(t *testing.T) {
	holder := &viewNumHolder{V: []viewNum{1, 2, 3}, F: 4}
	plain := &viewNumSchema{V: []uint16{1, 2, 3}, F: 4}
	view := WithViewDescriptor((*viewNumSchema)(nil))

	for _, ds := range []*DynSsz{NewDynSsz(nil), NewDynSsz(nil, WithNoDelegation())} {
		holderRoot, err := ds.HashTreeRoot(holder, view)
		if err != nil {
			t.Fatalf("hash holder: %v", err)
		}
		plainRoot, err := ds.HashTreeRoot(plain)
		if err != nil {
			t.Fatalf("hash plain: %v", err)
		}
		if holderRoot != plainRoot {
			t.Fatalf("holder root %x != plain root %x", holderRoot, plainRoot)
		}
		tree, err := ds.GetTree(holder, view)
		if err != nil {
			t.Fatalf("tree holder: %v", err)
		}
		if !bytes.Equal(tree.Hash(), holderRoot[:]) {
			t.Fatalf("tree root %x != root %x", tree.Hash(), holderRoot)
		}
		for i := range 4 {
			mutated := &viewNumHolder{V: append([]viewNum(nil), holder.V...), F: holder.F}
			if i < 3 {
				mutated.V[i] = 0xff
			} else {
				mutated.F = 0xff
			}
			mutatedRoot, mutateErr := ds.HashTreeRoot(mutated, view)
			if mutateErr != nil {
				t.Fatalf("hash mutated element %d: %v", i, mutateErr)
			}
			if mutatedRoot == holderRoot {
				t.Errorf("element %d does not reach the root", i)
			}
		}
	}

	// A view method that merkleizes a leaf of its own inside a packed scope
	// breaks the contract: it contributes a whole chunk where the scope holds
	// packed bytes, so the reduction is handed more chunks than the limit
	// holds. Both walkers report it.
	ds := NewDynSsz(nil)
	leafView := WithViewDescriptor((*leafViewSchema)(nil))
	if _, err := ds.HashTreeRoot(&leafViewHolder{L: []leafViewNum{1, 2, 3}}, leafView); !errors.Is(err, sszutils.ErrChunkLimitExceeded) {
		t.Errorf("leaf view: err = %v, want the chunk limit reported", err)
	}
	if _, err := ds.GetTree(&leafViewHolder{L: []leafViewNum{1, 2, 3}}, leafView); !errors.Is(err, sszutils.ErrChunkLimitExceeded) {
		t.Errorf("leaf view tree: err = %v, want the chunk limit reported", err)
	}
}

// unionSpecVariants has a variant whose width comes from a spec value.
type unionSpecVariants struct {
	Bytes [8]byte `ssz-size:"4" dynssz-size:"WIDTH"`
}

type unionSpecChild struct {
	Choice Union[unionSpecVariants]
}

type compatUnionSpecChild struct {
	Choice CompatibleUnion[unionSpecVariants]
}

// unionSpecLegacyChild carries fastssz methods baked at the default width of 4.
type unionSpecLegacyChild struct {
	Choice Union[unionSpecVariants]
}

func (c *unionSpecLegacyChild) SizeSSZ() int { return 4 + 1 + 4 }

func (c *unionSpecLegacyChild) MarshalSSZ() ([]byte, error) { return c.MarshalSSZTo(nil) }

func (c *unionSpecLegacyChild) MarshalSSZTo(buf []byte) ([]byte, error) {
	buf = binary.LittleEndian.AppendUint32(buf, 4)
	buf = append(buf, c.Choice.Variant)
	data, _ := c.Choice.Data.([8]byte)
	return append(buf, data[:4]...), nil
}

func (c *unionSpecLegacyChild) UnmarshalSSZ(buf []byte) error {
	if len(buf) != 9 {
		return sszutils.ErrUnexpectedEOF
	}
	var data [8]byte
	copy(data[:4], buf[5:9])
	c.Choice = Union[unionSpecVariants]{Variant: buf[4], Data: data}
	return nil
}

type unionSpecParent struct {
	Child unionSpecLegacyChild
}

// A union carries the spec-dependence flags of its variants, so a container
// holding one is spec-dependent and never delegated to methods that bake the
// default width.
func TestUnionVariantsPropagateSpecFlags(t *testing.T) {
	ds := NewDynSsz(map[string]any{"WIDTH": uint64(8)})
	for _, typ := range []reflect.Type{reflect.TypeOf(unionSpecChild{}), reflect.TypeOf(compatUnionSpecChild{})} {
		desc, err := ds.typeCache.GetTypeDescriptor(typ, nil, nil, nil)
		if err != nil {
			t.Fatalf("%v: %v", typ, err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr == 0 || desc.SszTypeFlags&ssztypes.SszTypeFlagHasDynamicSize == 0 {
			t.Errorf("%v: flags %v lack the size expression flags of the variant", typ, desc.SszTypeFlags)
		}
	}

	parent := &unionSpecParent{Child: unionSpecLegacyChild{Choice: Union[unionSpecVariants]{Variant: 0, Data: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}}}}
	structural, err := NewDynSsz(map[string]any{"WIDTH": uint64(8)}, WithNoDelegation(), WithNoFastSsz()).MarshalSSZ(parent)
	if err != nil {
		t.Fatalf("structural marshal: %v", err)
	}
	if len(structural) != 4+4+1+8 {
		t.Fatalf("structural encoding is %d bytes, want 17", len(structural))
	}
	got, err := ds.MarshalSSZ(parent)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Equal(got, structural) {
		t.Fatalf("delegating marshal %x != structural %x", got, structural)
	}
	var decoded unionSpecParent
	if err := ds.UnmarshalSSZ(&decoded, got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(&decoded, parent) {
		t.Fatalf("decoded %+v != %+v", decoded, *parent)
	}
	if size, err := ds.SizeSSZ(parent); err != nil || size != len(structural) {
		t.Fatalf("size %d err %v, want %d", size, err, len(structural))
	}
}

type unionCycleA struct {
	U Union[unionCycleAV]
}

type unionCycleAV struct {
	B []*unionCycleB `ssz-max:"1"`
}

type unionCycleB struct {
	A    *unionCycleA
	Leaf [8]byte `ssz-size:"4" dynssz-size:"WIDTH"`
}

// A cycle closed through a union variant gets the spec-dependence flags of
// the member built last, on every descriptor of the cycle.
func TestUnionCycleFlagsFixup(t *testing.T) {
	ds := NewDynSsz(map[string]any{"WIDTH": uint64(8)})
	descB, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(unionCycleB{}), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	descA := descB.ContainerDesc.Fields[0].Type
	descU := descA.ContainerDesc.Fields[0].Type
	if descU.SszType != ssztypes.SszUnionType || len(descU.UnionVariants) != 1 {
		t.Fatalf("union descriptor: type %v, %d variants", descU.SszType, len(descU.UnionVariants))
	}
	descAV := descU.UnionVariants[0]
	for name, desc := range map[string]*ssztypes.TypeDescriptor{"B": descB, "A": descA, "union": descU, "variant": descAV} {
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr == 0 {
			t.Errorf("%s: flags %v lack the size expression flag", name, desc.SszTypeFlags)
		}
	}
}

type recRaceA struct {
	B []recRaceB `ssz-max:"1"`
	C []recRaceC `ssz-max:"1"`
}

type recRaceB struct {
	A []recRaceA `ssz-max:"1"`
}

type recRaceC struct {
	B []recRaceB `ssz-max:"1"`
}

type recRaceX struct {
	C recRaceC
	X []recRaceX `ssz-max:"1"`
}

// A published descriptor is never written by a later build: a walker may read
// it lock-free while another type that reaches it is built.
func TestPublishedDescriptorUnchangedByLaterBuild(t *testing.T) {
	ds := NewDynSsz(nil)
	if _, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(recRaceA{}), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	descC, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(recRaceC{}), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := reflection.NewReflectionCtx(ds, nil, false, true, true, 1024)
	done := make(chan struct{})
	go func() {
		defer close(done)
		value := reflect.ValueOf(recRaceC{})
		for range 20000 {
			if _, err := ctx.SizeSSZ(descC, value); err != nil {
				return
			}
		}
	}()
	if _, err := ds.typeCache.GetTypeDescriptor(reflect.TypeOf(recRaceX{}), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	<-done
}

// wideByteCustom is a custom type stored in a uint8 whose SSZ width is four
// bytes.
type wideByteCustom uint8

func (c *wideByteCustom) SizeSSZ() int { return 4 }

func (c *wideByteCustom) MarshalSSZ() ([]byte, error) { return c.MarshalSSZTo(nil) }

func (c *wideByteCustom) MarshalSSZTo(buf []byte) ([]byte, error) {
	return binary.LittleEndian.AppendUint32(buf, uint32(*c)), nil
}

func (c *wideByteCustom) UnmarshalSSZ(buf []byte) error {
	if len(buf) != 4 {
		return sszutils.ErrUnexpectedEOF
	}
	*c = wideByteCustom(binary.LittleEndian.Uint32(buf))
	return nil
}

func (c *wideByteCustom) HashTreeRoot() ([32]byte, error) {
	var root [32]byte
	binary.LittleEndian.PutUint32(root[:], uint32(*c))
	return root, nil
}

type wideByteCustomHolder struct {
	L []wideByteCustom  `ssz-type:"?,custom" ssz-size:"?,4" ssz-max:"8"`
	V [3]wideByteCustom `ssz-type:"?,custom" ssz-size:"3,4"`
}

// A custom element stored in a uint8 is sized at its declared width, so the
// size agrees with the encoding and the value marshals on every path.
func TestSizeWideByteCustomElements(t *testing.T) {
	ds := NewDynSsz(nil)
	holder := &wideByteCustomHolder{L: []wideByteCustom{1, 2}, V: [3]wideByteCustom{3, 4, 5}}
	encoded, err := ds.MarshalSSZ(holder)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if want := 4 + 3*4 + 2*4; len(encoded) != want {
		t.Fatalf("encoding is %d bytes, want %d", len(encoded), want)
	}
	size, err := ds.SizeSSZ(holder)
	if err != nil || size != len(encoded) {
		t.Fatalf("size %d err %v, want %d", size, err, len(encoded))
	}
	var stream bytes.Buffer
	if err := ds.MarshalSSZWriter(holder, &stream); err != nil || !bytes.Equal(stream.Bytes(), encoded) {
		t.Fatalf("writer: err %v, %x != %x", err, stream.Bytes(), encoded)
	}
	var decoded wideByteCustomHolder
	if err := ds.UnmarshalSSZ(&decoded, encoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(&decoded, holder) {
		t.Fatalf("decoded %+v != %+v", decoded, *holder)
	}
}

// twoLeafDelegate breaks the one-leaf contract at the top level.
type twoLeafDelegate struct{ A, B uint64 }

func (t *twoLeafDelegate) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(t.A)
	hh.PutUint64(t.B)
	return nil
}

// A delegate that leaves the walker with several nodes is an error from every
// entry point; the tree builder must not panic where the hasher errors.
func TestGetTreeIncompleteMerkleization(t *testing.T) {
	ds := NewDynSsz(nil)
	v := &twoLeafDelegate{A: 1, B: 2}
	if _, err := ds.HashTreeRoot(v); err == nil {
		t.Fatal("HashTreeRoot accepted a two-leaf delegate")
	}
	node, err := ds.GetTree(v)
	if err == nil || !strings.Contains(err.Error(), "incomplete merkleization") {
		t.Fatalf("GetTree err = %v, want incomplete merkleization", err)
	}
	if node != nil {
		t.Fatal("GetTree returned a tree alongside the error")
	}
}

// wrappedEOFReader reports the end of its data as an error wrapping io.EOF,
// as decompressing and authenticating readers do.
type wrappedEOFReader struct{ data []byte }

func (r *wrappedEOFReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, fmt.Errorf("stream closed: %w", io.EOF)
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// An unknown-size decode ends cleanly on a wrapped io.EOF, not only on the
// bare sentinel.
func TestUnknownSizeWrappedEOF(t *testing.T) {
	type payload struct {
		A uint64
		L []uint32 `ssz-max:"8"`
	}
	ds := NewDynSsz(nil, WithNoFastSsz())
	full, err := ds.MarshalSSZ(&payload{A: 7, L: []uint32{1, 2, 3}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back payload
	if err := ds.UnmarshalSSZReader(&back, &wrappedEOFReader{data: full}, -1); err != nil {
		t.Fatalf("wrapped EOF was not treated as end of stream: %v", err)
	}
	if back.A != 7 || len(back.L) != 3 {
		t.Fatalf("decoded %+v", back)
	}
}

// hugeVec declares a vector far larger than any input under test; nothing may
// be reserved for it before the bytes that would fill it have arrived.
type hugeVec []uint64

var _ = sszutils.Annotate[hugeVec](`ssz-size:"125000000"`)

// hugeDynVecElem is the variable-size element of hugeDynVec.
type hugeDynVecElem struct {
	Data []byte `ssz-max:"32"`
}

// hugeDynVec declares as many variable-size elements; its offset table alone
// would be 40 MB.
type hugeDynVec []hugeDynVecElem

var _ = sszutils.Annotate[hugeDynVec](`ssz-size:"10000000"`)

// reservedBytes reports what the heap grew by while fn ran. fn runs once
// before the measured run: a collection drops the bookkeeping of the pools the
// entry points take their encoders and decoders from, and the first call after
// it allocates that again.
func reservedBytes(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	fn()
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)

	return after.TotalAlloc - before.TotalAlloc
}

// A vector states its length in the schema, not in the input, so an input that
// cannot hold it is refused before the length is reserved.
func TestUnmarshalVectorReservesNothingForAnInputThatCannotHoldIt(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	var value hugeVec
	var err error
	reserved := reservedBytes(func() {
		err = ds.UnmarshalSSZ(&value, []byte{1, 2, 3})
	})

	if err == nil {
		t.Fatal("three bytes decoded as a 125 million element vector")
	}
	if reserved > 8<<20 {
		t.Errorf("reserved %d bytes for a three-byte input", reserved)
	}
}

// The same holds for variable-size elements read from a stream of unknown
// extent: the offset table and the elements are declared, not delivered.
func TestUnmarshalDynamicVectorReservesWhatArrives(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	// Large enough that the region is still open when the offset table is
	// sized: a payload the reader exhausts immediately collapses the region to
	// a known length, and the length check refuses it before anything is
	// reserved.
	payload := make([]byte, 1<<20)
	var value hugeDynVec
	var err error
	reserved := reservedBytes(func() {
		err = ds.UnmarshalSSZReader(&value, bytes.NewReader(payload), -1)
	})

	if err == nil {
		t.Fatal("a megabyte decoded as a ten million element vector")
	}
	// The declared table alone is 40 MB; what arrived bounds it instead.
	if reserved > 8<<20 {
		t.Errorf("reserved %d bytes for a one megabyte payload", reserved)
	}
}

// bigIntSpecMax states its limit through the spec; the static value is the
// fallback the generator bakes when it has no spec to resolve.
type bigIntSpecMax struct {
	B *big.Int `ssz-type:"bigint" ssz-max:"5" dynssz-max:"BIGINT_MAX"`
}

// A limit a big.Int states through the spec bounds it as a static one does: it
// is the author's declaration either way, and the resolved value is the one
// that counts.
func TestBigIntLimitFromSpecIsEnforced(t *testing.T) {
	// A 21-byte magnitude, so the payload is 22 bytes with its sign byte.
	huge := new(big.Int).Lsh(big.NewInt(1), 160)

	for _, tc := range []struct {
		name     string
		limit    uint64
		accepted bool
	}{
		{"below the payload", 5, false},
		{"above the payload", 64, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := NewDynSsz(map[string]any{"BIGINT_MAX": tc.limit}, WithNoFastSsz(), WithExtendedTypes())

			_, err := ds.MarshalSSZ(&bigIntSpecMax{B: huge})
			if accepted := err == nil; accepted != tc.accepted {
				t.Errorf("marshal err = %v, accepted = %v, want accepted = %v", err, accepted, tc.accepted)
			}
			if _, err := ds.HashTreeRoot(&bigIntSpecMax{B: huge}); (err == nil) != tc.accepted {
				t.Errorf("hash tree root err = %v, want accepted = %v", err, tc.accepted)
			}
		})
	}
}

// subKiloVec is small enough that a size threshold would wave it through, and
// large enough that a reservation would be measurable.
type subKiloVec []uint64

var _ = sszutils.Annotate[subKiloVec](`ssz-size:"256"`)

// The refusal does not depend on how large the reservation would be: the check
// sits in the branch that reserves, so every slice-kind vector the input cannot
// hold is refused before its slice is made.
func TestUnmarshalVectorIsRefusedBeforeReservingAtAnySize(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	// Also caches the type descriptor, so the measurement below sees only the
	// decode.
	full := make([]byte, 256*8)
	for i := range full {
		full[i] = byte(i)
	}
	var ok subKiloVec
	if err := ds.UnmarshalSSZ(&ok, full); err != nil {
		t.Fatalf("a vector its input holds must decode: %v", err)
	}
	if len(ok) != 256 {
		t.Fatalf("decoded %d elements, want 256", len(ok))
	}

	// 2 KiB, well under any threshold worth drawing; three bytes cannot hold it.
	var value subKiloVec
	var err error
	reserved := reservedBytes(func() {
		err = ds.UnmarshalSSZ(&value, []byte{1, 2, 3})
	})
	if err == nil {
		t.Fatal("three bytes decoded as a 2 KiB vector")
	}
	if reserved >= 2048 {
		t.Errorf("reserved %d bytes for a three-byte input; the 2 KiB slice was made before the input was consulted", reserved)
	}
}

// growVecElem is dynamic, so a vector of it is decoded through the offset table,
// and its Go size of one slice header keeps the byte-bounded preallocation well
// under the element count.
type growVecElem struct {
	Data []byte `ssz-max:"8"`
}

type growVecHolder struct {
	Items []growVecElem `ssz-size:"2800"`
}

// A vector whose region is open states its element count in the offset table but
// proves no element body, so the slice is reserved from the bytes that may
// arrive rather than from the count, and grown as bodies are reached. A reader
// of unknown length is the only way to open the region: with a known length the
// count is backed by input and the exact allocation is made up front.
func TestUnmarshalDynamicVectorGrowsOverAnOpenRegion(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	value := &growVecHolder{Items: make([]growVecElem, 2800)}
	for i := range value.Items {
		value.Items[i].Data = []byte{byte(i), byte(i >> 8)}
	}
	data, err := ds.MarshalSSZ(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// 2800 elements is past 64 KiB / sizeof([]byte), so the reservation cannot
	// cover the vector and the decode has to grow into it.
	var got growVecHolder
	if err := ds.UnmarshalSSZReader(&got, bytes.NewReader(data), -1); err != nil {
		t.Fatalf("unmarshal over an open region: %v", err)
	}
	if len(got.Items) != 2800 {
		t.Fatalf("decoded %d elements, want 2800", len(got.Items))
	}
	for i := range got.Items {
		want := []byte{byte(i), byte(i >> 8)}
		if !bytes.Equal(got.Items[i].Data, want) {
			t.Fatalf("element %d decoded %x, want %x", i, got.Items[i].Data, want)
		}
	}

	// The same input with its length known takes the exact-allocation path and
	// must decode identically.
	var known growVecHolder
	if err := ds.UnmarshalSSZReader(&known, bytes.NewReader(data), len(data)); err != nil {
		t.Fatalf("unmarshal with a known length: %v", err)
	}
	if !reflect.DeepEqual(got, known) {
		t.Fatal("open and known regions decoded the same input differently")
	}
}

// promoInner carries the generated-style fastssz surface. Embedding it promotes
// every one of those methods to the outer type.
type promoInner struct {
	A uint64
}

func (p *promoInner) SizeSSZ() int { return 8 }
func (p *promoInner) MarshalSSZTo(buf []byte) ([]byte, error) {
	return append(buf, sszutils.MarshalUint64(nil, p.A)...), nil
}
func (p *promoInner) MarshalSSZ() ([]byte, error) { return p.MarshalSSZTo(nil) }

// promoOuter embeds promoInner, so MarshalSSZTo is promoted and answers only for
// the embedded value, and declares its own MarshalSSZ covering both fields.
type promoOuter struct {
	promoInner
	B uint64
}

func (p *promoOuter) MarshalSSZ() ([]byte, error) {
	buf := sszutils.MarshalUint64(nil, p.A)
	return sszutils.MarshalUint64(buf, p.B), nil
}

// Declared beside it, so the size the type reports covers both fields as its own
// marshal method does. Only MarshalSSZTo is left promoted.
func (p *promoOuter) SizeSSZ() int { return 16 }

// A method promoted from an embedded field answers for that field, not for the
// type that promotes it, so the descriptor admits each fastssz method by its own
// flag. An interface assertion cannot tell a promoted method from a declared
// one: asserting without consulting the flag reaches the promoted MarshalSSZTo
// and encodes only the embedded value, dropping every field declared beside it.
func TestMarshalPrefersADeclaredMethodOverAPromotedOne(t *testing.T) {
	ds := NewDynSsz(nil)
	value := &promoOuter{promoInner: promoInner{A: 0x1122334455667788}, B: 0x99aabbccddeeff00}

	want, err := value.MarshalSSZ()
	if err != nil {
		t.Fatalf("the type's own method: %v", err)
	}
	if len(want) != 16 {
		t.Fatalf("fixture encodes %d bytes, want 16", len(want))
	}

	got, err := ds.MarshalSSZ(value)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("MarshalSSZ produced %x, want %x", got, want)
	}

	var buf bytes.Buffer
	if err := ds.MarshalSSZWriter(value, &buf); err != nil {
		t.Fatalf("MarshalSSZWriter: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("MarshalSSZWriter produced %x, want %x", buf.Bytes(), want)
	}
	if !bytes.Equal(buf.Bytes(), got) {
		t.Errorf("the buffer and streaming entry points disagree: %x vs %x", got, buf.Bytes())
	}
}

// A hash function that fails leaves the bytes it would have written untouched.
// The walk itself still completes, so a caller that reads the walker afterwards
// -- the documented caching pattern captures a scope root this way -- would take
// a value that was never produced and cache it. HashTreeRootWith reports what
// the walker recorded, so the failure is seen where the caller already looks.
func TestHashTreeRootWithReportsAFailedHashFunction(t *testing.T) {
	failing := errors.New("hash backend unavailable")

	ds := NewDynSsz(nil)
	h := hasher.NewHasherWithHashFn(func(dst []byte, input []byte) error { //nolint:staticcheck // a counting function must not be probed
		return failing
	})
	defer h.Reset()

	value := &struct {
		A uint64
		B uint64
	}{A: 1, B: 2}

	err := ds.HashTreeRootWith(value, h)
	if err == nil {
		t.Fatal("a failed hash function was reported as success")
	}
	if !errors.Is(err, failing) {
		t.Errorf("err = %v, want the hash function's own error", err)
	}

	// And the bytes it never wrote must not pass as a root: a caller caching
	// them would hand back zeros on a later healthy call.
	var root [32]byte
	copy(root[:], h.Hash())
	if root != ([32]byte{}) {
		t.Logf("walker left %x", root)
	}
}

// A hash backend installed on the pool decides what every root is built from,
// so the two entry points must reach the same one. The tree walker hashes
// outside a pooled hasher, and the pool hands its hashers a function that was
// chosen when they were made, so either could quietly keep the built-in: then
// one value has two roots and neither call reports anything.
func TestInstalledHashBackendReachesRootAndTree(t *testing.T) {
	// A backend that is recognisably not sha256: every pair compresses to the
	// first chunk, so any root built with it differs from the built-in's.
	installed := func(dst []byte, input []byte) error {
		for i := 0; i+64 <= len(input); i += 64 {
			copy(dst[i/2:i/2+32], input[i:i+32])
		}
		return nil
	}

	original := hasher.FastHasherPool.HashFn
	defer func() { hasher.FastHasherPool.HashFn = original }()

	value := &struct {
		A uint64
		B uint64
		C uint64
		D uint64
	}{A: 1, B: 2, C: 3, D: 4}

	ds := NewDynSsz(nil)

	// Warm the pool so a pooled hasher predates the backend, which is what
	// makes the effect depend on occupancy rather than on the installation.
	if _, err := ds.HashTreeRoot(value); err != nil {
		t.Fatalf("warming the pool: %v", err)
	}

	hasher.FastHasherPool.HashFn = installed

	root, err := ds.HashTreeRoot(value)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	tree, err := ds.GetTree(value)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}
	if got := tree.Hash(); !bytes.Equal(got, root[:]) {
		t.Errorf("GetTree root %x disagrees with HashTreeRoot %x: the two reached different backends", got, root)
	}
}

// cachedWrapperValue is the caching delegate examples/htr-caching documents.
type cachedWrapperValue struct {
	Data cachedWrapperInner
	Root *[32]byte `ssz-type:"-"`
}

type cachedWrapperInner struct {
	A uint64
	B uint64
}

var _ = sszutils.Annotate[cachedWrapperValue](`ssz-type:"wrapper"`)
var _ sszutils.DynamicHashRoot = (*cachedWrapperValue)(nil)

func (v *cachedWrapperValue) HashTreeRootWithDyn(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	if v.Root != nil {
		hh.PutBytes(v.Root[:])
		return nil
	}

	d, ok := ds.(*DynSsz)
	if !ok {
		return fmt.Errorf("expected *DynSsz, got %T", ds)
	}
	if err := d.HashTreeRootWith(v.Data, hh); err != nil {
		return err
	}

	var root [32]byte
	copy(root[:], hh.Hash())
	if err := hh.HashErr(); err != nil {
		return err
	}
	v.Root = &root

	return nil
}

type cachedWrapperList struct {
	Vals []*cachedWrapperValue `ssz-max:"1024"`
}

// A delegate that reads HashErr after capturing a scope's root keeps nothing a
// refusing backend did not produce, on either walker.
func TestCachingDelegateKeepsNoRootARefusingBackendDidNotProduce(t *testing.T) {
	refused := errors.New("backend refused")
	var refuse bool
	installed := func(dst, input []byte) error {
		if refuse {
			return refused
		}
		for i := 0; i+64 <= len(input); i += 64 {
			sum := sha256.Sum256(input[i : i+64])
			sum[0] ^= 0xff
			copy(dst[i/2:i/2+32], sum[:])
		}
		return nil
	}

	original := hasher.FastHasherPool.HashFn
	defer func() { hasher.FastHasherPool.HashFn = original }()
	hasher.FastHasherPool.HashFn = installed

	ds := NewDynSsz(nil)
	build := func() *cachedWrapperList {
		return &cachedWrapperList{Vals: []*cachedWrapperValue{
			{Data: cachedWrapperInner{A: 1, B: 2}},
			{Data: cachedWrapperInner{A: 3, B: 4}},
		}}
	}

	want, err := ds.HashTreeRoot(build())
	if err != nil {
		t.Fatalf("reference HashTreeRoot: %v", err)
	}

	for _, tc := range []struct {
		name string
		hash func(*cachedWrapperList) error
	}{
		{"HashTreeRoot", func(v *cachedWrapperList) error { _, err := ds.HashTreeRoot(v); return err }},
		{"GetTree", func(v *cachedWrapperList) error { _, err := ds.GetTree(v); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := build()

			refuse = true
			if err := tc.hash(v); !errors.Is(err, refused) {
				t.Fatalf("err = %v, want the refusal", err)
			}
			for i, elem := range v.Vals {
				if elem.Root != nil {
					t.Errorf("element %d kept %x from the refused walk", i, *elem.Root)
				}
			}

			refuse = false
			got, err := ds.HashTreeRoot(v)
			if err != nil {
				t.Fatalf("HashTreeRoot after the backend recovered: %v", err)
			}
			if got != want {
				t.Errorf("root %x after the backend recovered, want %x", got, want)
			}
		})
	}
}

// b03Value is hashed through both entry points with a backend installed on the
// pool WithNoFastHash selects.
type b03Value struct {
	A uint64
	B []byte `ssz-max:"32"`
}

// A backend a caller installs reaches every entry point, or none: one value
// gives one root whether it is asked for as a root or as a tree. The pool is
// process-wide, so this test does not run in parallel with others that hash.
func TestInstalledBackendReachesEveryEntryPoint(t *testing.T) {
	marked := func(dst, input []byte) error {
		for i := 0; i+64 <= len(input); i += 64 {
			sum := sha256.Sum256(input[i : i+64])
			sum[0] ^= 0xff // distinguishable from the built-in compression
			copy(dst[i/2:], sum[:])
		}

		return nil
	}

	restore := hasher.DefaultHasherPool.HashFn
	hasher.DefaultHasherPool.HashFn = marked
	defer func() { hasher.DefaultHasherPool.HashFn = restore }()

	ds := NewDynSsz(nil, WithNoFastHash())
	value := &b03Value{A: 7, B: []byte{1, 2, 3}}

	root, err := ds.HashTreeRoot(value)
	if err != nil {
		t.Fatalf("hash tree root: %v", err)
	}
	tree, err := ds.GetTree(value)
	if err != nil {
		t.Fatalf("get tree: %v", err)
	}
	if !bytes.Equal(tree.Hash(), root[:]) {
		t.Errorf("the tree answers %x where the root is %x", tree.Hash()[:8], root[:8])
	}
}

// emptyPartialDelegate serves one operation and is walked for the rest, so it
// uses the container layout -- and a container with no fields is illegal.
type emptyPartialDelegate struct{}

func (emptyPartialDelegate) MarshalSSZTo(buf []byte) ([]byte, error) { return append(buf, 1), nil }

type emptyPartialHolder struct {
	A emptyPartialDelegate
}

// emptyFullDelegate serves every operation through its own methods and so
// never uses the container layout. A shell with no fields stands for it only
// where a reference or an annotation declares it custom: the methods alone say
// nothing about its width, and an instance whose options leave them uncalled
// would walk the empty shell.
type emptyFullDelegate struct{}

func (emptyFullDelegate) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, 1), nil
}
func (emptyFullDelegate) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (emptyFullDelegate) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 1 }
func (emptyFullDelegate) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint8(1)

	return nil
}

type emptyFullHolder struct {
	A emptyFullDelegate `ssz-type:"custom"`
}

type emptyUndeclaredHolder struct {
	A emptyFullDelegate
}

// A container with no fields is illegal, and a struct's methods do not make
// it legal: a value serialized by its own methods is a custom type and must be
// declared one, which gives it a width and keeps it delegated under every
// option. Which methods an instance is allowed to call must not decide whether
// the schema is legal, so every option set answers alike.
func TestEmptyContainerNeedsACompleteDelegateSurface(t *testing.T) {
	for _, tc := range []struct {
		name string
		ds   *DynSsz
	}{
		{"delegating", NewDynSsz(nil)},
		{"no fastssz", NewDynSsz(nil, WithNoFastSsz())},
		{"no delegation", NewDynSsz(nil, WithNoDelegation())},
		{"no delegation, no fastssz", NewDynSsz(nil, WithNoDelegation(), WithNoFastSsz())},
	} {
		if _, err := tc.ds.MarshalSSZ(&emptyPartialHolder{}); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("%s: a one-method shell was accepted: err = %v", tc.name, err)
		}
		if _, err := tc.ds.MarshalSSZ(&emptyUndeclaredHolder{}); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("%s: an undeclared complete delegate was accepted: err = %v", tc.name, err)
		}
		// A custom type without a declared size is variable-size, so the
		// holder frames the delegate's one byte behind an offset.
		got, err := tc.ds.MarshalSSZ(&emptyFullHolder{})
		if err != nil {
			t.Errorf("%s: a declared custom delegate was refused: %v", tc.name, err)
		} else if !bytes.Equal(got, []byte{4, 0, 0, 0, 1}) {
			t.Errorf("%s: a declared custom delegate encoded %x, want an offset and its own byte", tc.name, got)
		}
	}
}

// A fixed outer dimension with an inner dimension sized by a resolved spec
// expression must serialize as Vector[Vector[byte, N], ArrayLen] -- the outer
// length is kept and the inner one comes from the spec.
//
// The outer dimension repeats its static length in the dynamic tag rather than
// marking it "?". The placeholder means "this dimension is dynamic", so pairing
// it with a static length declares the dimension two ways at once and is
// rejected; TestDimensionPlaceholderMustMatch covers that.
//
// Regression for a reflection bug where an outer dynamic hint of zero zeroed
// the array length, making SizeSSZ/MarshalSSZ fail with "vector type
// [2][]uint8 has zero length" while the codegen path (and the SSZ spec) treated
// it as a valid 10-byte vector-of-vectors.
func TestMultiDimArrayOuterDynSize(t *testing.T) {
	specs := map[string]any{"MAX_ATTESTATIONS": uint64(5)}
	ds := NewDynSsz(specs, WithNoFastSsz(), WithNoDelegation())

	type multiDim struct {
		F [2][]byte `ssz-size:"2,6" dynssz-size:"2,MAX_ATTESTATIONS"`
	}
	v := &multiDim{F: [2][]byte{{1, 2, 3, 4, 5}, {6, 7, 8, 9, 10}}}

	size, err := ds.SizeSSZ(v)
	if err != nil {
		t.Fatalf("SizeSSZ: %v", err)
	}
	if size != 10 {
		t.Fatalf("size: expected 10, got %d", size)
	}

	got, err := ds.MarshalSSZ(v)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	want := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if !bytes.Equal(got, want) {
		t.Fatalf("marshal: expected %x, got %x", want, got)
	}

	// Round-trip.
	var out multiDim
	if uerr := ds.UnmarshalSSZ(&out, got); uerr != nil {
		t.Fatalf("UnmarshalSSZ: %v", uerr)
	}
	re, err := ds.MarshalSSZ(&out)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if !bytes.Equal(re, want) {
		t.Fatalf("round-trip: expected %x, got %x", want, re)
	}
}

// `?` declares a dimension dynamic in a size tag and unbounded in a max tag, so
// it has to mean the same thing in the static tag and its dynamic counterpart.
// Declaring a length in one and a placeholder in the other describes two
// different types, and silently picking either one produced a field that no
// longer matched its own tags.
func TestDimensionPlaceholderMustMatch(t *testing.T) {
	specs := map[string]any{"SPEC": uint64(4)}
	ds := NewDynSsz(specs, WithNoFastSsz(), WithNoDelegation())

	tests := []struct {
		name  string
		value any
		want  string
	}{
		{
			name: "size static value, dynamic placeholder",
			value: &struct {
				F [2][]byte `ssz-size:"2,6" dynssz-size:"?,SPEC"`
			}{},
			want: "conflicting size tags",
		},
		{
			name: "size static placeholder, dynamic value",
			value: &struct {
				F [][]byte `ssz-size:"?,6" dynssz-size:"SPEC,6"`
			}{},
			want: "conflicting size tags",
		},
		{
			name: "max static value, dynamic placeholder",
			value: &struct {
				F []uint64 `ssz-max:"16" dynssz-max:"?"`
			}{},
			want: "conflicting max tags",
		},
		{
			name: "max static placeholder, dynamic value",
			value: &struct {
				F [][]uint64 `ssz-max:"?,8" dynssz-max:"SPEC,8"`
			}{},
			want: "conflicting max tags",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ds.SizeSSZ(tt.value)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one mentioning %q", err, tt.want)
			}
			if !errors.Is(err, sszutils.ErrInvalidTag) {
				t.Errorf("err = %v, want ErrInvalidTag", err)
			}
		})
	}

	// The placeholders line up here, so the pair is accepted.
	ok := &struct {
		F [][]uint64 `ssz-max:"?,8" dynssz-max:"?,SPEC"`
	}{F: [][]uint64{{1}}}
	if _, err := ds.SizeSSZ(ok); err != nil {
		t.Fatalf("matching placeholders should be accepted: %v", err)
	}
}

// Tags are positional, so a dimension whose length comes from its Go type has
// to be skipped in both families whenever an inner dimension needs a length and
// another needs a limit. The array below can only be written with `?` in both,
// and it describes exactly the same SSZ type as the spelling that needs no
// placeholder at all -- so the two must agree byte for byte.
func TestDimensionPlaceholderOnFixedDimension(t *testing.T) {
	ds := NewDynSsz(nil)

	placeholders := &struct {
		F [2][][]byte `ssz-size:"?,?,4" ssz-max:"?,8"`
	}{F: [2][][]byte{{{1, 2, 3, 4}}, {{5, 6, 7, 8}}}}
	spelledOut := &struct {
		F [2][][4]byte `ssz-max:"?,8"`
	}{F: [2][][4]byte{{{1, 2, 3, 4}}, {{5, 6, 7, 8}}}}

	withPlaceholders, err := ds.MarshalSSZ(placeholders)
	if err != nil {
		t.Fatalf("a fixed dimension may be skipped by both tag families: %v", err)
	}
	want, err := ds.MarshalSSZ(spelledOut)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	if !bytes.Equal(withPlaceholders, want) {
		t.Errorf("encoded %x, want %x", withPlaceholders, want)
	}

	gotRoot, err := ds.HashTreeRoot(placeholders)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	wantRoot, err := ds.HashTreeRoot(spelledOut)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	if gotRoot != wantRoot {
		t.Errorf("root %x, want %x", gotRoot, wantRoot)
	}
}

// `?` in both families on a slice dimension says "dynamic, no limit", which is
// what leaving the tags off says. Both spellings therefore describe the same
// unbounded list: they encode, and they have a hash tree root only once
// extended types allow one.
func TestDimensionPlaceholderOnUnboundedList(t *testing.T) {
	tagged := &struct {
		F []byte `ssz-size:"?" ssz-max:"?"`
	}{F: []byte{1, 2, 3}}
	untagged := &struct {
		F []byte
	}{F: []byte{1, 2, 3}}

	for _, tc := range []struct {
		name     string
		ds       *DynSsz
		hashable bool
	}{
		{name: "plain", ds: NewDynSsz(nil)},
		{name: "extended", ds: NewDynSsz(nil, WithExtendedTypes()), hashable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.ds.MarshalSSZ(tagged)
			if err != nil {
				t.Fatalf("an unbounded list spelled with placeholders must encode: %v", err)
			}
			want, err := tc.ds.MarshalSSZ(untagged)
			if err != nil {
				t.Fatalf("MarshalSSZ: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("encoded %x, want %x", got, want)
			}

			_, taggedErr := tc.ds.HashTreeRoot(tagged)
			_, untaggedErr := tc.ds.HashTreeRoot(untagged)
			if tc.hashable {
				if taggedErr != nil {
					t.Errorf("HashTreeRoot: %v", taggedErr)
				}
			} else if !errors.Is(taggedErr, sszutils.ErrExtendedTypeDisabled) {
				t.Errorf("HashTreeRoot err = %v, want ErrExtendedTypeDisabled", taggedErr)
			}
			if (taggedErr == nil) != (untaggedErr == nil) {
				t.Errorf("tagged err = %v, untagged err = %v; the two spellings must agree", taggedErr, untaggedErr)
			}
		})
	}
}

// specSizedVector takes its length from a spec value, with nothing static to
// fall back to.
type specSizedVector struct {
	V []uint16 `dynssz-size:"SPEC_LEN"`
}

// Whether a slice is a vector or a list follows from its tags, not from the
// specs a process happens to have loaded. With the value absent this type used
// to encode as a variable list -- 4 bytes of offset plus contents, a layout no
// other implementation produces for it -- and only failed later, when hashed.
func TestSpecSizedVectorNeedsItsSpecValue(t *testing.T) {
	value := &specSizedVector{V: []uint16{1, 2, 3, 4}}

	resolved := NewDynSsz(map[string]any{"SPEC_LEN": uint64(4)}, WithNoFastSsz(), WithNoDelegation())
	encoded, err := resolved.MarshalSSZ(value)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	if len(encoded) != 8 {
		t.Errorf("encoded %d bytes, want the 8 bytes of a vector: %x", len(encoded), encoded)
	}

	absent := NewDynSsz(map[string]any{}, WithNoFastSsz(), WithNoDelegation())
	if _, err := absent.MarshalSSZ(value); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("err = %v, want ErrInvalidConstraint rather than a second encoding", err)
	}
	if _, err := absent.HashTreeRoot(value); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("err = %v, want ErrInvalidConstraint", err)
	}
}

// limitProbeCalls counts how often the probes' own fastssz methods ran.
var limitProbeCalls int

// limitProbe carries the full fastssz surface with the static limit 4 baked
// into every method, as a fastssz-generated type would.
type limitProbe struct {
	A     uint64
	Items []uint64 `ssz-max:"4" dynssz-max:"PROBE_MAX"`
}

func (p *limitProbe) SizeSSZ() int {
	limitProbeCalls++
	return 12 + 8*len(p.Items)
}

func (p *limitProbe) MarshalSSZ() ([]byte, error) { return p.MarshalSSZTo(nil) }

func (p *limitProbe) MarshalSSZTo(b []byte) ([]byte, error) {
	limitProbeCalls++
	if len(p.Items) > 4 {
		return nil, errors.New("static limit 4")
	}
	b = binary.LittleEndian.AppendUint64(b, p.A)
	b = binary.LittleEndian.AppendUint32(b, 12)
	for _, x := range p.Items {
		b = binary.LittleEndian.AppendUint64(b, x)
	}
	return b, nil
}

func (p *limitProbe) UnmarshalSSZ(buf []byte) error {
	limitProbeCalls++
	return unmarshalLimitProbe(buf, &p.A, &p.Items)
}

func (p *limitProbe) HashTreeRoot() ([32]byte, error) {
	limitProbeCalls++
	if len(p.Items) > 4 {
		return [32]byte{}, errors.New("static limit 4")
	}
	return [32]byte{0xee}, nil
}

// limitProbeUnmarshalOnly carries the static UnmarshalSSZ alone.
type limitProbeUnmarshalOnly struct {
	A     uint64
	Items []uint64 `ssz-max:"4" dynssz-max:"PROBE_MAX"`
}

func (p *limitProbeUnmarshalOnly) UnmarshalSSZ(buf []byte) error {
	limitProbeCalls++
	return unmarshalLimitProbe(buf, &p.A, &p.Items)
}

func unmarshalLimitProbe(buf []byte, a *uint64, items *[]uint64) error {
	if len(buf) < 12 || binary.LittleEndian.Uint32(buf[8:]) != 12 {
		return errors.New("bad header")
	}
	tail := buf[12:]
	if len(tail)%8 != 0 || len(tail)/8 > 4 {
		return errors.New("static limit 4")
	}
	*a = binary.LittleEndian.Uint64(buf)
	*items = make([]uint64, len(tail)/8)
	for i := range *items {
		(*items)[i] = binary.LittleEndian.Uint64(tail[i*8:])
	}
	return nil
}

type limitHolder struct {
	X uint32
	P *limitProbe
}

type limitHolderUnmarshalOnly struct {
	X uint32
	P *limitProbeUnmarshalOnly
}

// limitPlain is limitProbe's shape without any methods of its own.
type limitPlain struct {
	A     uint64
	Items []uint64 `ssz-max:"4" dynssz-max:"PROBE_MAX"`
}

type limitPlainHolder struct {
	X uint32
	P *limitPlain
}

func encodeLimitHolder(items []uint64) []byte {
	b := binary.LittleEndian.AppendUint32(nil, 1)
	b = binary.LittleEndian.AppendUint32(b, 8)
	b = binary.LittleEndian.AppendUint64(b, 7)
	b = binary.LittleEndian.AppendUint32(b, 12)
	for _, v := range items {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	return b
}

// A spec that resolves a limit away from the static tag takes the type off
// every fastssz method, so the resolved limit is enforced on every path. A
// spec that resolves to the static value leaves the delegation in place.
func TestDelegatedLimitFollowsSpecs(t *testing.T) {
	three := []uint64{1, 2, 3}
	five := []uint64{1, 2, 3, 4, 5}

	refuse := func(t *testing.T, ds *DynSsz, value any, fresh func() any, raw []byte) {
		t.Helper()
		if _, err := ds.MarshalSSZ(value); err == nil {
			t.Error("MarshalSSZ accepted a value over the resolved limit")
		}
		if err := ds.MarshalSSZWriter(value, &bytes.Buffer{}); err == nil {
			t.Error("MarshalSSZWriter accepted a value over the resolved limit")
		}
		if _, err := ds.HashTreeRoot(value); err == nil {
			t.Error("HashTreeRoot accepted a value over the resolved limit")
		}
		if _, err := ds.GetTree(value); err == nil {
			t.Error("GetTree accepted a value over the resolved limit")
		}
		if err := ds.UnmarshalSSZ(fresh(), raw); err == nil {
			t.Error("UnmarshalSSZ accepted input over the resolved limit")
		}
		if err := ds.UnmarshalSSZReader(fresh(), bytes.NewReader(raw), len(raw)); err == nil {
			t.Error("UnmarshalSSZReader accepted input over the resolved limit")
		}
	}

	accept := func(t *testing.T, ds *DynSsz, value any, fresh func() any, raw []byte) {
		t.Helper()
		if size, err := ds.SizeSSZ(value); err != nil || size != len(raw) {
			t.Errorf("SizeSSZ = %d (%v), want %d", size, err, len(raw))
		}
		if out, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(out, raw) {
			t.Errorf("MarshalSSZ = %x (%v), want %x", out, err, raw)
		}
		var w bytes.Buffer
		if err := ds.MarshalSSZWriter(value, &w); err != nil || !bytes.Equal(w.Bytes(), raw) {
			t.Errorf("MarshalSSZWriter = %x (%v), want %x", w.Bytes(), err, raw)
		}
		root, err := ds.HashTreeRoot(value)
		if err != nil {
			t.Errorf("HashTreeRoot: %v", err)
		}
		if tree, err := ds.GetTree(value); err != nil || !bytes.Equal(tree.Hash(), root[:]) {
			t.Errorf("GetTree root = %x (%v), want %x", tree.Hash(), err, root)
		}
		if err := ds.UnmarshalSSZ(fresh(), raw); err != nil {
			t.Errorf("UnmarshalSSZ: %v", err)
		}
		if err := ds.UnmarshalSSZReader(fresh(), bytes.NewReader(raw), len(raw)); err != nil {
			t.Errorf("UnmarshalSSZReader: %v", err)
		}
	}

	t.Run("full surface", func(t *testing.T) {
		fresh := func() any { return &limitHolder{} }
		narrow := NewDynSsz(map[string]any{"PROBE_MAX": uint64(2)})
		refuse(t, narrow, &limitHolder{X: 1, P: &limitProbe{A: 7, Items: three}}, fresh, encodeLimitHolder(three))

		wide := NewDynSsz(map[string]any{"PROBE_MAX": uint64(8)})
		limitProbeCalls = 0
		accept(t, wide, &limitHolder{X: 1, P: &limitProbe{A: 7, Items: five}}, fresh, encodeLimitHolder(five))
		if limitProbeCalls != 0 {
			t.Errorf("fastssz methods ran %d times under a differing limit", limitProbeCalls)
		}

		equal := NewDynSsz(map[string]any{"PROBE_MAX": uint64(4)})
		limitProbeCalls = 0
		accept(t, equal, &limitHolder{X: 1, P: &limitProbe{A: 7, Items: three}}, fresh, encodeLimitHolder(three))
		if limitProbeCalls == 0 {
			t.Error("fastssz methods did not run under a limit equal to the static tag")
		}
	})

	t.Run("unmarshal only", func(t *testing.T) {
		fresh := func() any { return &limitHolderUnmarshalOnly{} }
		narrow := NewDynSsz(map[string]any{"PROBE_MAX": uint64(2)})
		refuse(t, narrow, &limitHolderUnmarshalOnly{X: 1, P: &limitProbeUnmarshalOnly{A: 7, Items: three}}, fresh, encodeLimitHolder(three))

		wide := NewDynSsz(map[string]any{"PROBE_MAX": uint64(8)})
		limitProbeCalls = 0
		accept(t, wide, &limitHolderUnmarshalOnly{X: 1, P: &limitProbeUnmarshalOnly{A: 7, Items: five}}, fresh, encodeLimitHolder(five))
		if limitProbeCalls != 0 {
			t.Errorf("UnmarshalSSZ ran %d times under a differing limit", limitProbeCalls)
		}

		equal := NewDynSsz(map[string]any{"PROBE_MAX": uint64(4)})
		limitProbeCalls = 0
		accept(t, equal, &limitHolderUnmarshalOnly{X: 1, P: &limitProbeUnmarshalOnly{A: 7, Items: three}}, fresh, encodeLimitHolder(three))
		if limitProbeCalls == 0 {
			t.Error("UnmarshalSSZ did not run under a limit equal to the static tag")
		}
	})

	// The resolved limit sets the list's chunk capacity, so a value inside both
	// limits still hashes differently under each. A delegated type's root must
	// follow the resolved limit exactly as the same shape without methods does.
	t.Run("root follows the resolved limit", func(t *testing.T) {
		equal := NewDynSsz(map[string]any{"PROBE_MAX": uint64(4)})
		wide := NewDynSsz(map[string]any{"PROBE_MAX": uint64(8)})
		plainEqual, err := equal.HashTreeRoot(&limitPlainHolder{X: 1, P: &limitPlain{A: 7, Items: three}})
		if err != nil {
			t.Fatalf("plain under the static limit: %v", err)
		}
		plainWide, err := wide.HashTreeRoot(&limitPlainHolder{X: 1, P: &limitPlain{A: 7, Items: three}})
		if err != nil {
			t.Fatalf("plain under the wider limit: %v", err)
		}
		if plainEqual == plainWide {
			t.Fatal("the two limits must give the list different chunk capacities")
		}
		probeWide, err := wide.HashTreeRoot(&limitHolder{X: 1, P: &limitProbe{A: 7, Items: three}})
		if err != nil {
			t.Fatalf("probe under the wider limit: %v", err)
		}
		if probeWide != plainWide {
			t.Fatalf("delegated root %x under the wider limit, want %x", probeWide, plainWide)
		}
	})
}

// annotatedDelegateCalls counts how often annotatedDelegate's own hash method ran.
var annotatedDelegateCalls int

// annotatedDelegate carries its limit as an annotation and hashes through its
// own method, which leaves a recognisable leaf.
type annotatedDelegate []uint64

var _ = sszutils.Annotate[annotatedDelegate](`ssz-max:"4"`)

func (l *annotatedDelegate) HashTreeRootWithDyn(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	annotatedDelegateCalls++
	var leaf [32]byte
	leaf[0] = 0xaa
	hh.PutBytes(leaf[:])
	return nil
}

// A field that carries no tag, or repeats its type's annotation, leaves the
// type's own methods in charge. Only a field that changes the declared shape
// is walked inline.
func TestAnnotatedFieldKeepsDelegation(t *testing.T) {
	type noTag struct {
		X uint32
		L annotatedDelegate
	}
	type sameTag struct {
		X uint32
		L annotatedDelegate `ssz-max:"4"`
	}
	type otherTag struct {
		X uint32
		L annotatedDelegate `ssz-max:"8"`
	}

	ds := NewDynSsz(nil)
	root := func(v any) [32]byte {
		t.Helper()
		r, err := ds.HashTreeRoot(v)
		if err != nil {
			t.Fatalf("HashTreeRoot(%T): %v", v, err)
		}
		return r
	}

	annotatedDelegateCalls = 0
	noTagRoot := root(&noTag{X: 1, L: annotatedDelegate{1}})
	if annotatedDelegateCalls != 1 {
		t.Fatalf("field without a tag: own method ran %d times, want 1", annotatedDelegateCalls)
	}

	sameTagRoot := root(&sameTag{X: 1, L: annotatedDelegate{1}})
	if annotatedDelegateCalls != 2 {
		t.Fatalf("field repeating the annotation: own method ran %d times in total, want 2", annotatedDelegateCalls)
	}
	if sameTagRoot != noTagRoot {
		t.Fatalf("field repeating the annotation hashed to %x, want %x", sameTagRoot, noTagRoot)
	}

	otherTagRoot := root(&otherTag{X: 1, L: annotatedDelegate{1}})
	if annotatedDelegateCalls != 2 {
		t.Fatalf("field changing the limit: own method ran, total %d", annotatedDelegateCalls)
	}
	if otherTagRoot == noTagRoot {
		t.Fatal("field changing the limit must be walked inline and hash differently")
	}
}

type joinAnnRoots [][]byte

var _ = sszutils.Annotate[joinAnnRoots](`ssz-size:"?,32" ssz-max:"8"`)

// Each struct is used as a plain container and as the descriptor of a
// TypeWrapper, a Union and a CompatibleUnion, so all four read the same tag.
type (
	joinAnnPartial struct {
		Data joinAnnRoots `ssz-max:"4"`
	}
	joinAnnUntagged struct{ Data joinAnnRoots }
	joinAnnOverride struct {
		Data joinAnnRoots `ssz-size:"?,64" ssz-max:"4"`
	}
	joinAnnDuplicate struct {
		Data joinAnnRoots `ssz-size:"?,32" ssz-max:"8"`
	}
)

// TestAnnotationJoinInWrappersAndUnions checks that a TypeWrapper descriptor
// field and union variants merge their tag with the type's annotation per key,
// like a container field does.
func TestAnnotationJoinInWrappersAndUnions(t *testing.T) {
	roots := func(size int) joinAnnRoots {
		return joinAnnRoots{bytes.Repeat([]byte{1}, size), bytes.Repeat([]byte{2}, size)}
	}

	// List[Vector[byte,32],4] of two roots, built by hand: no inner offsets.
	partialList := append(bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)...)
	var zero [32]byte
	partialRoot := sha256.Sum256(append(bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)...))
	partialRoot = sha256.Sum256(append(partialRoot[:], sha256Pair(zero, zero)...))
	var length [32]byte
	length[0] = 2
	partialRoot = sha256.Sum256(append(partialRoot[:], length[:]...))

	t.Run("partial", func(t *testing.T) {
		checkAnnotationJoin[joinAnnPartial](t, roots(32), partialList, partialRoot)
	})
	t.Run("untagged", func(t *testing.T) {
		checkAnnotationJoin[joinAnnUntagged](t, roots(32), nil, [32]byte{})
	})
	t.Run("override", func(t *testing.T) {
		checkAnnotationJoin[joinAnnOverride](t, roots(64), nil, [32]byte{})
	})
	t.Run("duplicate", func(t *testing.T) {
		checkAnnotationJoin[joinAnnDuplicate](t, roots(32), nil, [32]byte{})
	})
}

func sha256Pair(a, b [32]byte) []byte {
	sum := sha256.Sum256(append(a[:], b[:]...))
	return sum[:]
}

// checkAnnotationJoin encodes value as the Data field of D, then through
// TypeWrapper[D], Union[D] and CompatibleUnion[D], and expects the same list
// bytes and root everywhere. wantList and wantRoot pin the list when set.
func checkAnnotationJoin[D any](t *testing.T, value joinAnnRoots, wantList []byte, wantRoot [32]byte) {
	t.Helper()
	ds := NewDynSsz(nil)

	container := new(D)
	reflect.ValueOf(container).Elem().Field(0).Set(reflect.ValueOf(value))
	containerBytes, err := ds.MarshalSSZ(container)
	if err != nil {
		t.Fatalf("container marshal: %v", err)
	}
	list := containerBytes[4:]
	root, err := ds.HashTreeRoot(container)
	if err != nil {
		t.Fatalf("container root: %v", err)
	}
	if wantList != nil && (!bytes.Equal(list, wantList) || root != wantRoot) {
		t.Fatalf("container = %x / %x, want %x / %x", list, root, wantList, wantRoot)
	}

	mixSelector := func(selector byte) [32]byte {
		var sel [32]byte
		sel[0] = selector
		return sha256.Sum256(append(root[:], sel[:]...))
	}
	cases := []struct {
		name      string
		value     any
		wantBytes []byte
		wantRoot  [32]byte
	}{
		{"TypeWrapper", &TypeWrapper[D, joinAnnRoots]{Data: value}, list, root},
		{"Union", &Union[D]{Variant: 0, Data: value}, append([]byte{0}, list...), mixSelector(0)},
		{"CompatibleUnion", &CompatibleUnion[D]{Variant: 1, Data: value}, append([]byte{1}, list...), mixSelector(1)},
	}
	for _, c := range cases {
		got, err := ds.MarshalSSZ(c.value)
		if err != nil || !bytes.Equal(got, c.wantBytes) {
			t.Errorf("%s: MarshalSSZ = %x, %v; want %x", c.name, got, err, c.wantBytes)
		}
		if size, err := ds.SizeSSZ(c.value); err != nil || size != len(c.wantBytes) {
			t.Errorf("%s: SizeSSZ = %d, %v; want %d", c.name, size, err, len(c.wantBytes))
		}
		if got, err := ds.HashTreeRoot(c.value); err != nil || got != c.wantRoot {
			t.Errorf("%s: HashTreeRoot = %x, %v; want %x", c.name, got, err, c.wantRoot)
		}
		decoded := reflect.New(reflect.TypeOf(c.value).Elem()).Interface()
		if err := ds.UnmarshalSSZ(decoded, c.wantBytes); err != nil || !reflect.DeepEqual(decoded, c.value) {
			t.Errorf("%s: UnmarshalSSZ = %+v, %v; want %+v", c.name, decoded, err, c.value)
		}
	}
}

// oldGenProgressiveElem is eight chunks wide, so a run of 4096 elements fills
// one background reduction job.
type oldGenProgressiveElem struct {
	A, B, C, D, E, F, G, H uint64
}

type oldGenProgressiveHolder struct {
	Items []oldGenProgressiveElem `ssz-type:"progressive-list"`
}

// oldGenProgressiveDelegate hashes the same schema the way code generated by
// dynssz-gen v1.1.1 through v1.2.2 does: every scope opens with Index, the
// progressive list closes with MerkleizeProgressiveWithMixin, and no Collapse
// hint is ever sent.
type oldGenProgressiveDelegate struct {
	Items []oldGenProgressiveElem `ssz-type:"progressive-list"`
}

func (t *oldGenProgressiveDelegate) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	idx := hh.Index()
	vlen := uint64(len(t.Items))
	listIdx := hh.Index()
	for i := range t.Items {
		e := &t.Items[i]
		elemIdx := hh.Index()
		hh.PutUint64(e.A)
		hh.PutUint64(e.B)
		hh.PutUint64(e.C)
		hh.PutUint64(e.D)
		hh.PutUint64(e.E)
		hh.PutUint64(e.F)
		hh.PutUint64(e.G)
		hh.PutUint64(e.H)
		hh.Merkleize(elemIdx)
	}
	hh.MerkleizeProgressiveWithMixin(listIdx, vlen)
	hh.Merkleize(idx)
	return nil
}

// A scope opened with Index declares no shape, so a deferred run below it may
// be closed as a progressive list. With async hashing the run must then be
// reduced to element roots, never to a binary subtree node the progressive
// close would take for a leaf.
func TestAsyncHashingOldGeneratedProgressiveList(t *testing.T) {
	defer hasher.DisableAsyncHashing()

	for _, n := range []int{4095, 4096, 5000, 20000} {
		items := make([]oldGenProgressiveElem, n)
		for i := range items {
			items[i] = oldGenProgressiveElem{A: uint64(i), B: uint64(i) * 3, H: 7}
		}

		want, err := NewDynSsz(nil, WithNoDelegation(), WithNoFastSsz()).HashTreeRoot(&oldGenProgressiveHolder{Items: items})
		if err != nil {
			t.Fatalf("n=%d reflection: %v", n, err)
		}
		sync, err := NewDynSsz(nil).HashTreeRoot(&oldGenProgressiveDelegate{Items: items})
		if err != nil || sync != want {
			t.Fatalf("n=%d old generated code, sync: root %x (%v), want %x", n, sync, err, want)
		}
		async, err := NewDynSsz(nil, WithAsyncHashing(4)).HashTreeRoot(&oldGenProgressiveDelegate{Items: items})
		if err != nil || async != want {
			t.Fatalf("n=%d old generated code, async: root %x (%v), want %x", n, async, err, want)
		}
	}
}

// RemoveType on the instance's cache rebuilds the descriptor a call through a
// pointer cached, and removals (RemoveType and RemoveAllTypes) racing with
// encode, decode and hash calls leave every result correct.
func TestRemoveTypeThroughDynSsz(t *testing.T) {
	type removeItem struct {
		A uint64
		L []uint64 `ssz-max:"16"`
	}
	ds := NewDynSsz(nil)
	value := &removeItem{A: 7, L: []uint64{1, 2, 3}}
	want, err := ds.MarshalSSZ(value)
	if err != nil {
		t.Fatal(err)
	}
	wantRoot, err := ds.HashTreeRoot(value)
	if err != nil {
		t.Fatal(err)
	}

	ptr := reflect.TypeOf(value)
	tc := ds.GetTypeCache()
	first, err := tc.GetTypeDescriptor(ptr, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tc.RemoveType(reflect.TypeOf(removeItem{})) //nolint:staticcheck // debugging aid under test
	if again, _ := tc.GetTypeDescriptor(ptr, nil, nil, nil); again == first {
		t.Fatal("RemoveType did not evict the descriptor cached for the pointer")
	}
	if got, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("marshal after RemoveType = %x, %v; want %x", got, err, want)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				tc.RemoveType(ptr)                          //nolint:staticcheck // debugging aid under test
				tc.RemoveType(reflect.TypeOf(removeItem{})) //nolint:staticcheck // debugging aid under test
				tc.RemoveAllTypes()                         //nolint:staticcheck // debugging aid under test
			}
		}
	}()
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for range 300 {
				got, err := ds.MarshalSSZ(value)
				if err != nil || !bytes.Equal(got, want) {
					t.Errorf("marshal = %x, %v; want %x", got, err, want)
					return
				}
				root, err := ds.HashTreeRoot(value)
				if err != nil || root != wantRoot {
					t.Errorf("root = %x, %v; want %x", root, err, wantRoot)
					return
				}
				decoded := &removeItem{}
				if err := ds.UnmarshalSSZ(decoded, want); err != nil || !reflect.DeepEqual(decoded, value) {
					t.Errorf("unmarshal = %+v, %v; want %+v", decoded, err, value)
					return
				}
			}
		}()
	}
	workers.Wait()
	close(stop)
	wg.Wait()
}

// reentryPayload is the plain container the re-entrant types below wrap.
type reentryPayload struct{ A, B uint32 }

// reentryInstance returns the instance a re-entrant type was handed.
func reentryInstance(ds sszutils.DynamicSpecs) *DynSsz {
	d, _ := ds.(*DynSsz)
	return d
}

// reentryCalls counts how often reentryWrap's sizer runs.
var reentryCalls atomic.Int32

// reentryWrap is a custom static type that sizes, encodes and hashes its
// payload through the instance it is given, the natural way to write a
// wrapper around an SSZ value.
type reentryWrap struct{ Inner reentryPayload }

var _ = sszutils.Annotate[reentryWrap](`ssz-type:"custom" ssz-static:"true"`)

func (c *reentryWrap) SizeSSZDyn(ds sszutils.DynamicSpecs) int {
	reentryCalls.Add(1)
	n, err := reentryInstance(ds).SizeSSZ(&c.Inner)
	if err != nil {
		return -1
	}
	return n
}

func (c *reentryWrap) MarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return reentryInstance(ds).MarshalSSZTo(&c.Inner, buf)
}

func (c *reentryWrap) UnmarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) error {
	return reentryInstance(ds).UnmarshalSSZ(&c.Inner, buf)
}

func (c *reentryWrap) HashTreeRootWithDyn(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	root, err := reentryInstance(ds).HashTreeRoot(&c.Inner)
	if err != nil {
		return err
	}
	hh.PutBytes(root[:])
	return nil
}

// reentryExprWrap takes its width from a spec expression nobody defines, so
// the width is read from its sizer.
type reentryExprWrap struct{ reentryWrap }

var _ = sszutils.Annotate[reentryExprWrap](`ssz-type:"custom"`)

// reentryFull is a non-custom type with the complete dynamic surface that
// declares itself static, so it is described from its sizer without a walk.
type reentryFull struct{ Inner reentryPayload }

var _ = sszutils.Annotate[reentryFull](`ssz-static:"true"`)

func (c *reentryFull) wrap() *reentryWrap { return (*reentryWrap)(c) }

func (c *reentryFull) SizeSSZDyn(ds sszutils.DynamicSpecs) int { return c.wrap().SizeSSZDyn(ds) }

func (c *reentryFull) MarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return c.wrap().MarshalSSZDyn(ds, buf)
}

func (c *reentryFull) UnmarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) error {
	return c.wrap().UnmarshalSSZDyn(ds, buf)
}

func (c *reentryFull) HashTreeRootWithDyn(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	return c.wrap().HashTreeRootWithDyn(ds, hh)
}

// reentryNested is sized through a holder whose field needs a re-entrant
// sizer itself.
type reentryNested struct{ Inner reentryHolder }

var _ = sszutils.Annotate[reentryNested](`ssz-type:"custom" ssz-static:"true"`)

func (c *reentryNested) SizeSSZDyn(ds sszutils.DynamicSpecs) int {
	n, err := reentryInstance(ds).SizeSSZ(&c.Inner)
	if err != nil {
		return -1
	}
	return n
}

func (c *reentryNested) MarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return reentryInstance(ds).MarshalSSZTo(&c.Inner, buf)
}

func (c *reentryNested) UnmarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) error {
	return reentryInstance(ds).UnmarshalSSZ(&c.Inner, buf)
}

func (c *reentryNested) HashTreeRootWithDyn(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	root, err := reentryInstance(ds).HashTreeRoot(&c.Inner)
	if err != nil {
		return err
	}
	hh.PutBytes(root[:])
	return nil
}

// reentryPanicky is a custom static type whose sizer panics.
type reentryPanicky struct{ reentryWrap }

var _ = sszutils.Annotate[reentryPanicky](`ssz-type:"custom" ssz-static:"true"`)

func (c *reentryPanicky) SizeSSZDyn(sszutils.DynamicSpecs) int { panic("sizer failure") }

type (
	reentryHolder struct {
		W reentryWrap
		Y uint8
	}
	reentryHolder2 struct {
		X uint16
		W reentryWrap
	}
	reentryExprHolder struct {
		W reentryExprWrap `dynssz-size:"REENTRY_UNDEFINED"`
		Y uint8
	}
	reentryFullHolder struct {
		W reentryFull
		Y uint8
	}
	reentryNestedHolder struct {
		N reentryNested
		Z uint8
	}
	reentryPanicHolder struct {
		W reentryPanicky
		Y uint8
	}
)

// withTimeout fails the test instead of hanging when fn never returns.
func withTimeout(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: deadlock, the call never returned", what)
	}
}

// A static type's sizer runs while the type is described, and may call back
// into the instance it is given: that used to wait on the cache lock its own
// build was holding.
func TestStaticSizerCallsBackIntoInstance(t *testing.T) {
	payload := reentryPayload{A: 0x01020304, B: 0x05060708}
	chunk := func(v uint32) []byte {
		c := make([]byte, 32)
		binary.LittleEndian.PutUint32(c, v)
		return c
	}
	payloadRoot := sha256.Sum256(append(chunk(payload.A), chunk(payload.B)...))
	wantRoot := sha256.Sum256(append(payloadRoot[:], chunk(9)...))
	wantBytes := []byte{4, 3, 2, 1, 8, 7, 6, 5, 9}

	for _, tc := range []struct {
		name  string
		value any
	}{
		{"static custom", &reentryHolder{W: reentryWrap{payload}, Y: 9}},
		{"custom sized from an undefined expression", &reentryExprHolder{W: reentryExprWrap{reentryWrap{payload}}, Y: 9}},
		{"fully delegated static", &reentryFullHolder{W: reentryFull{payload}, Y: 9}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := NewDynSsz(nil)
			withTimeout(t, tc.name, func() {
				got, err := ds.MarshalSSZ(tc.value)
				if err != nil || !bytes.Equal(got, wantBytes) {
					t.Errorf("MarshalSSZ = %x, %v; want %x", got, err, wantBytes)
				}
				if size, err := ds.SizeSSZ(tc.value); err != nil || size != len(wantBytes) {
					t.Errorf("SizeSSZ = %d, %v; want %d", size, err, len(wantBytes))
				}
				if root, err := ds.HashTreeRoot(tc.value); err != nil || root != wantRoot {
					t.Errorf("HashTreeRoot = %x, %v; want %x", root, err, wantRoot)
				}
				decoded := reflect.New(reflect.TypeOf(tc.value).Elem()).Interface()
				if err := ds.UnmarshalSSZ(decoded, wantBytes); err != nil || !reflect.DeepEqual(decoded, tc.value) {
					t.Errorf("UnmarshalSSZ = %+v, %v; want %+v", decoded, err, tc.value)
				}
			})
		})
	}

	t.Run("nested re-entry", func(t *testing.T) {
		ds := NewDynSsz(nil)
		value := &reentryNestedHolder{N: reentryNested{reentryHolder{W: reentryWrap{payload}, Y: 9}}, Z: 7}
		withTimeout(t, "nested", func() {
			got, err := ds.MarshalSSZ(value)
			if want := append(append([]byte{}, wantBytes...), 7); err != nil || !bytes.Equal(got, want) {
				t.Errorf("MarshalSSZ = %x, %v; want %x", got, err, want)
			}
		})
	})

	t.Run("sizer runs once per instance", func(t *testing.T) {
		ds := NewDynSsz(nil)
		reentryCalls.Store(0)
		withTimeout(t, "memo", func() {
			for _, v := range []any{&reentryHolder{}, &reentryHolder2{}, &reentryHolder{}} {
				if _, err := ds.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(v), nil, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
		})
		if n := reentryCalls.Load(); n != 1 {
			t.Errorf("sizer ran %d times while describing two holders, want 1", n)
		}
	})

	t.Run("panicking sizer leaves the instance usable", func(t *testing.T) {
		ds := NewDynSsz(nil)
		withTimeout(t, "panic", func() {
			func() {
				defer func() {
					if recover() == nil {
						t.Error("the sizer's panic did not reach the caller")
					}
				}()
				_, _ = ds.MarshalSSZ(&reentryPanicHolder{})
			}()
			if got, err := ds.MarshalSSZ(&reentryHolder{W: reentryWrap{payload}, Y: 9}); err != nil || !bytes.Equal(got, wantBytes) {
				t.Errorf("MarshalSSZ after a panic = %x, %v", got, err)
			}
		})
	})

	t.Run("concurrent first use", func(t *testing.T) {
		ds := NewDynSsz(nil)
		withTimeout(t, "concurrent", func() {
			var wg sync.WaitGroup
			for i := range 16 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					values := []any{
						&reentryHolder{W: reentryWrap{payload}, Y: 9},
						&reentryFullHolder{W: reentryFull{payload}, Y: 9},
						&reentryExprHolder{W: reentryExprWrap{reentryWrap{payload}}, Y: 9},
					}
					v := values[i%len(values)]
					if got, err := ds.MarshalSSZ(v); err != nil || !bytes.Equal(got, wantBytes) {
						t.Errorf("%T: MarshalSSZ = %x, %v", v, got, err)
					}
					if root, err := ds.HashTreeRoot(v); err != nil || root != wantRoot {
						t.Errorf("%T: HashTreeRoot = %x, %v", v, root, err)
					}
				}()
			}
			wg.Wait()
		})
	})
}

// windowSized is a static custom type whose sizer parks on its first call, so
// a test can publish other types while a build waits on it.
type windowSized struct{ V uint32 }

var _ = sszutils.Annotate[windowSized](`ssz-type:"custom" ssz-static:"true"`)

var (
	windowFirst   atomic.Bool
	windowEntered chan struct{}
	windowRelease chan struct{}
)

func (w *windowSized) SizeSSZDyn(sszutils.DynamicSpecs) int {
	if windowFirst.CompareAndSwap(false, true) {
		close(windowEntered)
		<-windowRelease
	}
	return 4
}

func (w *windowSized) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, 0, 0, 0, 0), nil
}

func (w *windowSized) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }

func (w *windowSized) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutBytes(make([]byte, 32))
	return nil
}

type (
	windowNode struct {
		S        windowSized
		Children []*windowNode `ssz-max:"4"`
	}
	windowHolder struct{ N *windowNode }
)

// A build that waits on a sizer while another build publishes the same
// recursive type ends up referencing the published cycle.
func TestRecursiveBuildAcrossSizerWindow(t *testing.T) {
	windowEntered = make(chan struct{})
	windowRelease = make(chan struct{})

	windowFirst.Store(true) // the clean build never parks
	clean, err := NewDynSsz(nil).GetTypeCache().GetTypeDescriptor(reflect.TypeOf(&windowHolder{}), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	windowFirst.Store(false)
	cache := NewDynSsz(nil).GetTypeCache()
	done := make(chan *ssztypes.TypeDescriptor, 1)
	go func() {
		d, err := cache.GetTypeDescriptor(reflect.TypeOf(&windowHolder{}), nil, nil, nil)
		if err != nil {
			t.Error(err)
		}
		done <- d
	}()
	withTimeout(t, "enter sizer", func() { <-windowEntered })
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(&windowNode{}), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	close(windowRelease)
	var holder *ssztypes.TypeDescriptor
	withTimeout(t, "parked build", func() { holder = <-done })
	if holder == nil {
		t.Fatal("the parked build failed")
	}

	node := holder.ContainerDesc.Fields[0].Type
	children := node.ContainerDesc.Fields[1].Type
	if children.ElemDesc != node {
		t.Error("the parked build's node lost its back-edge")
	}
	if node.SszTypeFlags&ssztypes.SszTypeFlagRecursionMember == 0 {
		t.Error("the parked build's node is not marked as a recursion member")
	}
	if holder.GetTypeHash() != clean.GetTypeHash() {
		t.Error("type hash differs from a clean build")
	}
	if published, _ := cache.GetTypeDescriptor(reflect.TypeOf(&windowNode{}), nil, nil, nil); published != node {
		t.Error("the parked build's holder does not reference the published node")
	}
	if again, _ := cache.GetTypeDescriptor(reflect.TypeOf(&windowHolder{}), nil, nil, nil); again != holder {
		t.Error("later callers do not get the parked build's holder")
	}
}

// dispatchInstance is the instance dispatchData's view dispatcher calls back
// into; the test sets it.
var dispatchInstance atomic.Pointer[DynSsz]

// dispatchInner is sized by dispatchData's dispatcher and used nowhere else,
// so a fresh instance has to describe it.
type dispatchInner struct{ A, B uint32 }

// dispatchData has a hand-written view surface whose dispatcher calls back
// into the instance before it answers. Its view schema declares itself
// static, so the view is described from the dispatcher without a walk.
type dispatchData struct{ V uint32 }

var _ = sszutils.Annotate[dispatchDataView](`ssz-static:"true"`)

type (
	dispatchDataView struct{ V uint32 }
	dispatchHolder   struct {
		D dispatchData
		Y uint8
	}
	dispatchHolderView struct {
		D dispatchDataView
		Y uint8
	}
)

// serves is the dispatcher's check: it sizes dispatchInner through the
// instance, then recognizes only dispatchDataView.
func (d *dispatchData) serves(view any) bool {
	if n, err := dispatchInstance.Load().SizeSSZ(&dispatchInner{}); err != nil || n != 8 {
		return false
	}
	_, ok := view.(*dispatchDataView)
	return ok
}

func (d *dispatchData) SizeSSZDynView(view any) func(sszutils.DynamicSpecs) int {
	if !d.serves(view) {
		return nil
	}
	return func(sszutils.DynamicSpecs) int { return 4 }
}

func (d *dispatchData) MarshalSSZDynView(view any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	if !d.serves(view) {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
		return binary.LittleEndian.AppendUint32(buf, d.V), nil
	}
}

func (d *dispatchData) UnmarshalSSZDynView(view any) func(sszutils.DynamicSpecs, []byte) error {
	if !d.serves(view) {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, buf []byte) error {
		d.V = binary.LittleEndian.Uint32(buf)
		return nil
	}
}

func (d *dispatchData) HashTreeRootWithDynView(view any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	if !d.serves(view) {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
		hh.PutUint32(d.V)
		return nil
	}
}

// A view type's dispatcher runs while the type is described, and may call
// back into the instance: that used to wait on the build lock its own build
// was holding.
func TestViewDispatcherCallsBackIntoInstance(t *testing.T) {
	ds := NewDynSsz(nil)
	dispatchInstance.Store(ds)
	value := &dispatchHolder{D: dispatchData{V: 0x01020304}, Y: 9}
	view := WithViewDescriptor(&dispatchHolderView{})
	withTimeout(t, "view dispatcher", func() {
		if size, err := ds.SizeSSZ(value, view); err != nil || size != 5 {
			t.Errorf("SizeSSZ = %d, %v; want 5", size, err)
		}
		if got, err := ds.MarshalSSZ(value, view); err != nil || !bytes.Equal(got, []byte{4, 3, 2, 1, 9}) {
			t.Errorf("MarshalSSZ = %x, %v", got, err)
		}
	})
}

// overReportReader serves r but claims one byte more than the buffer it was
// given.
type overReportReader struct{ r io.Reader }

func (o overReportReader) Read(p []byte) (int, error) {
	_, err := o.r.Read(p)
	return len(p) + 1, err
}

// A reader claiming more bytes than it was given makes UnmarshalSSZReader fail
// with ErrNegativeRead instead of panicking, and leaves the instance usable.
func TestUnmarshalSSZReaderOverReportedRead(t *testing.T) {
	type payload struct {
		A uint64
		L []uint64 `ssz-max:"64"`
		B [40]byte
	}
	value := &payload{A: 7, L: []uint64{1, 2, 3, 4, 5}, B: [40]byte{9}}

	for _, bufSize := range []int{8, 64, 4096} {
		ds := NewDynSsz(nil, WithStreamReaderBufferSize(bufSize))
		raw, err := ds.MarshalSSZ(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, size := range []int{len(raw), -1} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("buffer=%d size=%d: panic: %v", bufSize, size, r)
					}
				}()
				err := ds.UnmarshalSSZReader(&payload{}, overReportReader{bytes.NewReader(raw)}, size)
				if !errors.Is(err, sszutils.ErrNegativeRead) {
					t.Errorf("buffer=%d size=%d: err = %v, want ErrNegativeRead", bufSize, size, err)
				}
			}()
			decoded := &payload{}
			if err := ds.UnmarshalSSZReader(decoded, bytes.NewReader(raw), size); err != nil || !reflect.DeepEqual(decoded, value) {
				t.Errorf("buffer=%d size=%d: decode after the error = %+v, %v", bufSize, size, decoded, err)
			}
		}
	}
}

// packedBytesCustom is a custom element of a basic size, so a list of it packs;
// its hash method hands its bytes to the reflection engine as a byte vector.
type packedBytesCustom struct{ B [16]byte }

var _ = sszutils.Annotate[packedBytesCustom](`ssz-type:"custom" ssz-static:"true" ssz-size:"16"`)

func (c *packedBytesCustom) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 16 }
func (c *packedBytesCustom) MarshalSSZEncoder(_ sszutils.DynamicSpecs, e sszutils.Encoder) error {
	e.EncodeBytes(c.B[:])
	return nil
}

func (c *packedBytesCustom) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, d sszutils.Decoder) error {
	_, err := d.DecodeBytes(c.B[:])
	return err
}

func (c *packedBytesCustom) HashTreeRootWithDyn(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	d, ok := ds.(*DynSsz)
	if !ok {
		return errors.New("specs are not a *DynSsz")
	}
	return d.HashTreeRootWith(&c.B, hh)
}

// A byte vector shorter than a chunk, hashed by reflection inside a packed
// scope, leaves its packed bytes: the list root is that of its packed values.
func TestHashTreeRootShortByteVectorInPackedScope(t *testing.T) {
	v := struct {
		L []packedBytesCustom `ssz-max:"8"`
	}{L: make([]packedBytesCustom, 3)}
	packed := make([]byte, 64)
	for i := range v.L {
		for j := range v.L[i].B {
			v.L[i].B[j] = byte(i*16 + j + 1)
		}
		copy(packed[i*16:], v.L[i].B[:])
	}

	// Four chunks hold the limit of eight 16-byte values; the last two are zero.
	var zero, num [32]byte
	binary.LittleEndian.PutUint64(num[:], 3)
	left := sha256.Sum256(packed)
	right := sha256.Sum256(append(zero[:], zero[:]...))
	body := sha256.Sum256(append(left[:], right[:]...))
	want := sha256.Sum256(append(body[:], num[:]...))

	got, err := NewDynSsz(nil).HashTreeRoot(&v)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if got != want {
		t.Fatalf("root = %x, want %x", got, want)
	}
}

type hashAlgElem struct {
	X uint64
	Y [32]byte
	Z uint16
}

type hashAlgContainer struct {
	A uint64
	B [48]byte
	C []uint64      `ssz-max:"1024"`
	D []hashAlgElem `ssz-max:"16"`
}

func newHashAlgContainer() *hashAlgContainer {
	v := &hashAlgContainer{A: 7, C: []uint64{1, 2, 3, 4, 5}}
	for i := range v.B {
		v.B[i] = byte(i)
	}
	for i := uint64(0); i < 3; i++ {
		v.D = append(v.D, hashAlgElem{X: i, Y: [32]byte{byte(i + 1)}, Z: uint16(i)})
	}
	return v
}

// secondHash is a hash algorithm of its own for the tests, SHA-512/256,
// registered under a name so that a type can declare it with ssz-hash.
var secondHash = func() *hasher.Algorithm {
	alg, err := hasher.AlgorithmFor(func(dst, input []byte) error {
		for i := 0; i+64 <= len(input); i += 64 {
			sum := sha512.Sum512_256(input[i : i+64])
			copy(dst[i/2:], sum[:])
		}
		return nil
	})
	if err == nil {
		err = hasher.RegisterAlgorithm("sha512-256", alg)
	}
	if err != nil {
		panic(err)
	}
	return alg
}()

// secondHashPair compresses two chunks with the second hash.
func secondHashPair(a, b [32]byte) [32]byte {
	return sha512.Sum512_256(append(a[:], b[:]...))
}

func TestHashAlgorithmOptions(t *testing.T) {
	value := newHashAlgContainer()
	second := WithHashAlgorithm(secondHash)

	root := func(ds *DynSsz, opts ...CallOption) [32]byte {
		t.Helper()
		r, err := ds.HashTreeRoot(value, opts...)
		if err != nil {
			t.Fatalf("HashTreeRoot: %v", err)
		}
		return r
	}

	shaRoot := root(NewDynSsz(nil))
	secondRoot := root(NewDynSsz(nil), second)
	if shaRoot == secondRoot {
		t.Fatal("both algorithms give the same root")
	}

	for name, got := range map[string][32]byte{
		"explicit sha256":            root(NewDynSsz(nil), WithHashAlgorithm(hasher.SHA256)),
		"sha256 instance default":    root(NewDynSsz(nil, WithDefaultHashAlgorithm(hasher.SHA256))),
		"call overrides instance":    root(NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash)), WithHashAlgorithm(hasher.SHA256)),
		"nil algorithm keeps sha256": root(NewDynSsz(nil), WithHashAlgorithm(nil)),
	} {
		if got != shaRoot {
			t.Errorf("%s: root %x, want the sha256 root %x", name, got, shaRoot)
		}
	}
	for name, got := range map[string][32]byte{
		"instance default": root(NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash))),
		"no fast hash":     root(NewDynSsz(nil, WithNoFastHash()), second),
		"native":           root(NewDynSsz(nil), WithHashAlgorithm(secondHash)),
		"reflection":       root(NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation()), second),
		"async":            root(NewDynSsz(nil, WithAsyncHashing(0)), second),
	} {
		if got != secondRoot {
			t.Errorf("%s: root %x, want the the second hash root %x", name, got, secondRoot)
		}
	}

	// A hash of the caller's own is used like a built-in one.
	custom, err := hasher.AlgorithmFor(func(dst, input []byte) error {
		for i := 0; i+64 <= len(input); i += 64 {
			sum := sha256.Sum256(input[i : i+64])
			sum[0] ^= 0x40
			copy(dst[i/2:], sum[:])
		}
		return nil
	})
	if err != nil {
		t.Fatalf("AlgorithmFor: %v", err)
	}
	customRoot := root(NewDynSsz(nil), WithHashAlgorithm(custom))
	if customRoot == shaRoot || customRoot == secondRoot {
		t.Error("a custom hash gives the root of a built-in one")
	}
	if got := root(NewDynSsz(nil, WithDefaultHashAlgorithm(custom), WithNoFastHash())); got != customRoot {
		t.Errorf("custom instance default: root %x, want %x", got, customRoot)
	}
	customTree, err := NewDynSsz(nil).GetTree(value, WithHashAlgorithm(custom))
	if err != nil || !bytes.Equal(customTree.Hash(), customRoot[:]) {
		t.Errorf("custom tree root %x, %v; want %x", customTree.Hash(), err, customRoot)
	}

	// A container of two basic fields is the hash of its two chunks.
	pair := struct{ A, B uint64 }{A: 1, B: 2}
	got, err := NewDynSsz(nil).HashTreeRoot(&pair, second)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	if want := secondHashPair([32]byte{1}, [32]byte{2}); got != want {
		t.Errorf("two field container: root %x, want %x", got, want)
	}
}

func TestHashTreeRootWithChecksWalkerAlgorithm(t *testing.T) {
	ds := NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash))
	value := newHashAlgContainer()
	want, err := ds.HashTreeRoot(value)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}

	// A walker of the native counterpart computes the same hash.
	hh := hasher.NewHasherWithAlgorithm(secondHash)
	if err = ds.HashTreeRootWith(value, hh, WithHashAlgorithm(secondHash)); err != nil {
		t.Fatalf("HashTreeRootWith a compatible walker: %v", err)
	}
	if got, rootErr := hh.HashRoot(); rootErr != nil || got != want {
		t.Errorf("walker root %x, %v; want %x", got, rootErr, want)
	}

	// The walker decides: the instance default does not apply to it.
	sha := hasher.NewHasher()
	if err = ds.HashTreeRootWith(value, sha); err != nil {
		t.Fatalf("HashTreeRootWith a sha256 walker: %v", err)
	}
	if got, rootErr := sha.HashRoot(); rootErr != nil || got == want {
		t.Errorf("sha256 walker root %x, %v; want a root other than the the second hash one", got, rootErr)
	}

	for name, walker := range map[string]sszutils.HashWalker{
		"hasher":  hasher.NewHasher(),
		"wrapper": treeproof.NewWrapper(),
	} {
		err = ds.HashTreeRootWith(value, walker, WithHashAlgorithm(secondHash))
		if !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
			t.Errorf("%s: err = %v, want ErrHashAlgorithmMismatch", name, err)
		}
	}
}

func TestGetTreeHashAlgorithm(t *testing.T) {
	value := newHashAlgContainer()
	second := WithHashAlgorithm(secondHash)
	want, err := NewDynSsz(nil).HashTreeRoot(value, second)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}

	for name, tc := range map[string]struct {
		ds   *DynSsz
		opts []CallOption
	}{
		"call option":      {NewDynSsz(nil), []CallOption{second}},
		"instance default": {NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash)), nil},
		"no fast hash":     {NewDynSsz(nil, WithNoFastHash()), []CallOption{second}},
		"native":           {NewDynSsz(nil), []CallOption{WithHashAlgorithm(secondHash)}},
	} {
		tree, treeErr := tc.ds.GetTree(value, tc.opts...)
		if treeErr != nil {
			t.Fatalf("%s: GetTree: %v", name, treeErr)
		}
		if !bytes.Equal(tree.Hash(), want[:]) {
			t.Errorf("%s: tree root %x, want %x", name, tree.Hash(), want)
		}

		// Field C is the third of four fields: gindex 6. Its data tree is 12
		// and holds 256 chunks, so its first chunk is 12*256.
		proof, proofErr := tree.Prove(12 * 256)
		if proofErr != nil {
			t.Fatalf("%s: Prove: %v", name, proofErr)
		}
		ok, verifyErr := treeproof.VerifyProof(want[:], proof, treeproof.WithAlgorithm(secondHash))
		if verifyErr != nil || !ok {
			t.Errorf("%s: VerifyProof = %v, %v", name, ok, verifyErr)
		}
		if ok, verifyErr = treeproof.VerifyProof(want[:], proof); verifyErr != nil || ok {
			t.Errorf("%s: VerifyProof as sha256 = %v, %v", name, ok, verifyErr)
		}
	}
}

// legacyRootStruct has a structure and hashes itself through the
// argument-less method only, which returns a root no walk of it gives.
type legacyRootStruct struct {
	A uint64
	B uint64
}

var legacyRootMarker = [32]byte{0xaa, 0xbb, 0xcc}

func (l *legacyRootStruct) HashTreeRoot() ([32]byte, error) {
	return legacyRootMarker, nil
}

// legacyRootCustom is a custom type that hashes itself through the
// argument-less method only.
type legacyRootCustom struct{ V [64]byte }

func (c *legacyRootCustom) SizeSSZ() int                          { return 64 }
func (c *legacyRootCustom) MarshalSSZ() ([]byte, error)           { return c.MarshalSSZTo(nil) }
func (c *legacyRootCustom) MarshalSSZTo(b []byte) ([]byte, error) { return append(b, c.V[:]...), nil }
func (c *legacyRootCustom) UnmarshalSSZ(b []byte) error {
	copy(c.V[:], b)
	return nil
}

func (c *legacyRootCustom) HashTreeRoot() ([32]byte, error) {
	return legacyRootMarker, nil
}

// legacyRootSmallCustom is a custom type of 20 bytes that hashes itself
// through the argument-less method only.
type legacyRootSmallCustom struct{ V [20]byte }

func (c *legacyRootSmallCustom) SizeSSZ() int                { return 20 }
func (c *legacyRootSmallCustom) MarshalSSZ() ([]byte, error) { return c.MarshalSSZTo(nil) }
func (c *legacyRootSmallCustom) MarshalSSZTo(b []byte) ([]byte, error) {
	return append(b, c.V[:]...), nil
}

func (c *legacyRootSmallCustom) UnmarshalSSZ(b []byte) error {
	copy(c.V[:], b)
	return nil
}

func (c *legacyRootSmallCustom) HashTreeRoot() ([32]byte, error) {
	return legacyRootMarker, nil
}

// legacyRootWord is a basic value that hashes itself through the
// argument-less method only.
type legacyRootWord uint64

func (w *legacyRootWord) HashTreeRoot() ([32]byte, error) {
	return legacyRootMarker, nil
}

// walkerRootCustom is a custom type that hashes itself into the walker it is
// given.
type walkerRootCustom struct{ legacyRootCustom }

func (c *walkerRootCustom) HashTreeRootWith(hh sszutils.HashWalker) error {
	idx := hh.StartTree(sszutils.TreeTypeNone)
	hh.Append(c.V[:])
	hh.Merkleize(idx)
	return nil
}

// legacyRootSpecList is legacyRootStruct over a list whose limit is a spec
// expression.
type legacyRootSpecList struct {
	L []uint64 `ssz-max:"8" dynssz-max:"MAX_ITEMS"`
}

func (l *legacyRootSpecList) HashTreeRoot() ([32]byte, error) {
	return legacyRootMarker, nil
}

// A type with only an argument-less HashTreeRoot() and a limit expression is
// walked under another hash whatever the expression resolves to: generated
// code never hashes such a type by its method.
func TestLegacyHashRootWithExpressionUnderAnotherHash(t *testing.T) {
	second := WithHashAlgorithm(secondHash)
	type plain struct {
		L []uint64 `ssz-max:"8" dynssz-max:"MAX_ITEMS"`
	}
	type holder struct {
		N uint64
		L legacyRootSpecList
	}
	type plainHolder struct {
		N uint64
		L plain
	}

	// The limit equals the static one, and differs from it.
	for _, limit := range []uint64{8, 9} {
		ds := NewDynSsz(map[string]any{"MAX_ITEMS": limit})
		want, err := ds.HashTreeRoot(&plainHolder{N: 1, L: plain{L: []uint64{2, 3}}}, second)
		if err != nil {
			t.Fatalf("limit %d: root of the plain structure: %v", limit, err)
		}
		got, err := ds.HashTreeRoot(&holder{N: 1, L: legacyRootSpecList{L: []uint64{2, 3}}}, second)
		if err != nil || got != want {
			t.Errorf("limit %d: root %x, %v; want %x", limit, got, err, want)
		}
	}
}

func TestLegacyHashRootUnderAnotherHash(t *testing.T) {
	second := WithHashAlgorithm(secondHash)
	ds := NewDynSsz(nil)

	type structHolder struct {
		N uint64
		L legacyRootStruct
	}
	holder := &structHolder{N: 1, L: legacyRootStruct{A: 2, B: 3}}

	// Under sha256 the method's root is the field's chunk.
	got, err := ds.HashTreeRoot(holder)
	if err != nil {
		t.Fatalf("sha256 HashTreeRoot: %v", err)
	}
	if want := sha256Pair([32]byte{1}, legacyRootMarker); !bytes.Equal(got[:], want) {
		t.Errorf("sha256 root %x, want %x", got, want)
	}

	// Under the second hash the method has no root to give, for a field and
	// for the value itself. Without the fastssz methods the struct is walked.
	if _, err = ds.HashTreeRoot(holder, second); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
		t.Errorf("the second hash root: err = %v, want ErrHashAlgorithmMismatch", err)
	}
	if _, err = ds.HashTreeRoot(&holder.L, second); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
		t.Errorf("the second hash root of the struct itself: err = %v, want ErrHashAlgorithmMismatch", err)
	}
	if _, err = ds.GetTree(holder, second); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
		t.Errorf("the second hash tree: err = %v, want ErrHashAlgorithmMismatch", err)
	}
	inner := secondHashPair([32]byte{2}, [32]byte{3})
	got, err = NewDynSsz(nil, WithNoFastSsz()).HashTreeRoot(holder, second)
	if want := secondHashPair([32]byte{1}, inner); err != nil || got != want {
		t.Errorf("the second hash root without fastssz methods %x, %v; want %x", got, err, want)
	}

	// A custom type answers for its root whatever it does to produce it: its
	// method is called under every algorithm.
	type customHolder struct {
		N uint64
		C legacyRootCustom `ssz-type:"custom" ssz-size:"64"`
	}
	custom := &customHolder{N: 1}
	if got, err = ds.HashTreeRoot(custom); err != nil || !bytes.Equal(got[:], sha256Pair([32]byte{1}, legacyRootMarker)) {
		t.Errorf("sha256 root of a custom type %x, %v", got, err)
	}
	wantCustom := secondHashPair([32]byte{1}, legacyRootMarker)
	if got, err = ds.HashTreeRoot(custom, second); err != nil || got != wantCustom {
		t.Errorf("the second hash root of a custom type %x, %v; want %x", got, err, wantCustom)
	}
	tree, err := ds.GetTree(custom, second)
	if err != nil || !bytes.Equal(tree.Hash(), wantCustom[:]) {
		t.Errorf("the second hash tree of a custom type: %v", err)
	}

	// A root that takes no hashing is the same under every algorithm, so
	// the method of a basic value is called as well.
	type chunkHolder struct {
		N uint64
		C legacyRootSmallCustom `ssz-type:"custom" ssz-size:"20"`
		W legacyRootWord
	}
	chunks := &chunkHolder{N: 1}
	wantChunks := secondHashPair(secondHashPair([32]byte{1}, legacyRootMarker), secondHashPair(legacyRootMarker, [32]byte{}))
	if got, err = ds.HashTreeRoot(chunks, second); err != nil || got != wantChunks {
		t.Errorf("the second hash root of single-chunk children %x, %v; want %x", got, err, wantChunks)
	}

	// One that hashes into the walker follows the walker's algorithm.
	type walkerHolder struct {
		N uint64
		C walkerRootCustom `ssz-type:"custom" ssz-size:"64"`
	}
	got, err = ds.HashTreeRoot(&walkerHolder{N: 1}, second)
	if err != nil {
		t.Fatalf("the second hash HashTreeRoot of a walker custom type: %v", err)
	}
	if want := secondHashPair([32]byte{1}, secondHashPair([32]byte{}, [32]byte{})); got != want {
		t.Errorf("walker custom type root %x, want %x", got, want)
	}
}

type hashDeclSecond struct {
	A uint64
	B []uint16 `ssz-max:"40"`
}

type hashDeclSHA struct {
	A uint64
	B []uint16 `ssz-max:"40"`
}

type hashDeclNone struct {
	A uint64
	B []uint16 `ssz-max:"40"`
}

type hashDeclSecondView struct {
	A uint64
	B []uint16 `ssz-max:"40"`
}

type hashDeclNoneView struct {
	A uint64
	B []uint16 `ssz-max:"40"`
}

type hashDeclInvalid struct {
	A uint64
}

// hashDeclHolder declares no hash and nests a type that declares one.
type hashDeclHolder struct {
	Inner hashDeclSecond
	C     uint64
}

var (
	_ = sszutils.Annotate[hashDeclSecond](`ssz-hash:"sha512-256"`)
	_ = sszutils.Annotate[hashDeclSHA](`ssz-hash:"sha256"`)
	_ = sszutils.Annotate[hashDeclSecondView](`ssz-hash:"sha512-256"`)
	_ = sszutils.Annotate[hashDeclInvalid](`ssz-hash:"unregistered"`)
)

// A type declares the hash of its own tree with ssz-hash. A call that names
// an algorithm overrides the declaration, and the declaration overrides the
// default of the instance; a nested type's declaration does not apply.
func TestHashAnnotation(t *testing.T) {
	secondValue := &hashDeclSecond{A: 5, B: []uint16{1, 2, 3}}
	shaValue := &hashDeclSHA{A: 5, B: []uint16{1, 2, 3}}
	plainValue := &hashDeclNone{A: 5, B: []uint16{1, 2, 3}}

	plain := NewDynSsz(nil)
	secondDefault := NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash))
	root := func(ds *DynSsz, value any, opts ...CallOption) [32]byte {
		t.Helper()
		r, err := ds.HashTreeRoot(value, opts...)
		if err != nil {
			t.Fatalf("HashTreeRoot: %v", err)
		}
		return r
	}
	shaRoot := root(plain, plainValue, WithHashAlgorithm(hasher.SHA256))
	secondRoot := root(plain, plainValue, WithHashAlgorithm(secondHash))

	for name, tc := range map[string]struct {
		got, want [32]byte
	}{
		"declared the second hash":                      {root(plain, secondValue), secondRoot},
		"declared sha256":                               {root(plain, shaValue), shaRoot},
		"no declaration":                                {root(plain, plainValue), shaRoot},
		"declared sha256, the second hash instance":     {root(secondDefault, shaValue), shaRoot},
		"no declaration, the second hash instance":      {root(secondDefault, plainValue), secondRoot},
		"declared the second hash, call names sha256":   {root(plain, secondValue, WithHashAlgorithm(hasher.SHA256)), shaRoot},
		"declared sha256, call names the second hash":   {root(plain, shaValue, WithHashAlgorithm(secondHash)), secondRoot},
		"declared the second hash, no fast hash":        {root(NewDynSsz(nil, WithNoFastHash()), secondValue), secondRoot},
		"declared the second hash, reflection":          {root(NewDynSsz(nil, WithNoDelegation(), WithNoFastSsz()), secondValue), secondRoot},
		"view declares the second hash":                 {root(plain, plainValue, WithViewDescriptor((*hashDeclSecondView)(nil))), secondRoot},
		"view declares none, data type sha256":          {root(secondDefault, shaValue, WithViewDescriptor((*hashDeclNoneView)(nil))), shaRoot},
		"view declares the second hash over sha256":     {root(plain, shaValue, WithViewDescriptor((*hashDeclSecondView)(nil))), secondRoot},
		"value form of a declared the second hash type": {root(plain, *secondValue), secondRoot},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: root %x, want %x", name, tc.got, tc.want)
		}
	}

	// The declaration of a nested type does not apply.
	holder := &hashDeclHolder{Inner: *secondValue, C: 1}
	var pair [64]byte
	copy(pair[:32], shaRoot[:])
	pair[32] = 1
	if want := sha256.Sum256(pair[:]); root(plain, holder) != want {
		t.Errorf("a nested declaration changed the root: %x, want %x", root(plain, holder), want)
	}

	// The tree of a type is built with the hash it declares.
	tree, err := plain.GetTree(secondValue)
	if err != nil || [32]byte(tree.Hash()) != secondRoot || !tree.Algorithm().Compatible(secondHash) {
		t.Errorf("GetTree of a declared the second hash type: root %x, %v", tree.Hash(), err)
	}

	// A walker the caller supplies carries its own algorithm.
	hh := hasher.SHA256.Pool().Get()
	defer hasher.SHA256.Pool().Put(hh)
	if err = plain.HashTreeRootWith(secondValue, hh); err != nil {
		t.Fatalf("HashTreeRootWith: %v", err)
	}
	if got, rootErr := hh.HashRoot(); rootErr != nil || got != shaRoot {
		t.Errorf("a SHA256 walker over a declared the second hash type: root %x, %v; want %x", got, rootErr, shaRoot)
	}

	// A hash no Algorithm is registered for is refused.
	invalid := &hashDeclInvalid{A: 1}
	if _, err = plain.HashTreeRoot(invalid); !errors.Is(err, sszutils.ErrInvalidTag) {
		t.Errorf("HashTreeRoot of a type with an unknown hash: err = %v, want ErrInvalidTag", err)
	}
	if _, err = plain.GetTree(invalid); !errors.Is(err, sszutils.ErrInvalidTag) {
		t.Errorf("GetTree of a type with an unknown hash: err = %v, want ErrInvalidTag", err)
	}
	if _, err = plain.HashTreeRoot(plainValue, WithViewDescriptor((*hashDeclInvalid)(nil))); !errors.Is(err, sszutils.ErrInvalidTag) {
		t.Errorf("a view type with an unknown hash: err = %v, want ErrInvalidTag", err)
	}
	// A call that names its algorithm does not ask the type.
	if _, err = plain.HashTreeRoot(invalid, WithHashAlgorithm(hasher.SHA256)); err != nil {
		t.Errorf("an unknown hash under a call that names its algorithm: %v", err)
	}
}

type proofsEntryInner struct {
	A uint64
	B [32]byte `ssz-size:"32"`
}

type proofsEntryContainer struct {
	Items []*proofsEntryInner `ssz-max:"8"`
	Count uint64
}

// GetProofs must return verifiable proofs matching the tree-based path; the
// reflection engine itself is tested in the reflection package.
func TestGetProofs(t *testing.T) {
	ds := NewDynSsz(nil)
	source := &proofsEntryContainer{
		Items: []*proofsEntryInner{{A: 1, B: [32]byte{1}}, {A: 2, B: [32]byte{2}}},
		Count: 2,
	}

	tree, err := ds.GetTree(source)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}
	root := tree.Hash()

	// Items element 0: field 0 of 2 slots -> chunks side -> slot 0 of 8.
	gindices := []int{1, 2*2*8 + 0, 3}
	proofs, err := ds.GetProofs(source, gindices)
	if err != nil {
		t.Fatalf("GetProofs: %v", err)
	}
	if len(proofs) != len(gindices) {
		t.Fatalf("got %d proofs, want %d", len(proofs), len(gindices))
	}
	for i, gindex := range gindices {
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
		}
		if proofs[i].Index != gindex || !bytes.Equal(proofs[i].Leaf, want.Leaf) {
			t.Fatalf("gindex %d: proof mismatch", gindex)
		}
		if ok, verifyErr := treeproof.VerifyProof(root, proofs[i]); verifyErr != nil || !ok {
			t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
		}
	}
}

func TestGetProofsInvalidInput(t *testing.T) {
	ds := NewDynSsz(nil)

	if _, err := ds.GetProofs(nil, []int{1}); err == nil {
		t.Fatal("GetProofs(nil) unexpectedly succeeded")
	}
	if _, err := ds.GetProofs(&proofsEntryContainer{}, []int{0}); err == nil {
		t.Fatal("GetProofs with gindex 0 unexpectedly succeeded")
	}
	if _, err := ds.GetProofs(make(chan int), []int{1}); err == nil {
		t.Fatal("GetProofs with unsupported type unexpectedly succeeded")
	}
}

// assertProofsMatchTree proves every generalized index of the tree GetTree
// builds for the value, one by one, so that everything beside a path is
// reduced off the tree, and all of them in one call. Each proof has to be the
// one the tree gives; the proofs of the single calls are returned.
func assertProofsMatchTree(t *testing.T, ds *DynSsz, value any, opts ...CallOption) []*treeproof.Proof {
	t.Helper()

	tree, err := ds.GetTree(value, opts...)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}
	var gindices []int
	var collect func(node *treeproof.Node, gindex int)
	collect = func(node *treeproof.Node, gindex int) {
		if node == nil {
			return
		}
		gindices = append(gindices, gindex)
		// Deeper nodes have no generalized index an int holds.
		if gindex <= math.MaxInt/2 {
			collect(node.Left(), gindex*2)
			collect(node.Right(), gindex*2+1)
		}
	}
	collect(tree, 1)

	batch, err := ds.GetProofs(value, gindices, opts...)
	if err != nil {
		t.Fatalf("GetProofs: %v", err)
	}
	proofs := make([]*treeproof.Proof, 0, len(gindices))
	for i, gindex := range gindices {
		single, proofErr := ds.GetProofs(value, []int{gindex}, opts...)
		if proofErr != nil {
			t.Fatalf("GetProofs(%d): %v", gindex, proofErr)
		}
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
		}
		for _, got := range []*treeproof.Proof{single[0], batch[i]} {
			if got.Index != gindex || !bytes.Equal(got.Leaf, want.Leaf) || len(got.Hashes) != len(want.Hashes) {
				t.Fatalf("gindex %d: proof mismatch", gindex)
			}
			for j := range got.Hashes {
				if !bytes.Equal(got.Hashes[j], want.Hashes[j]) {
					t.Fatalf("gindex %d: hash %d = %x, want %x", gindex, j, got.Hashes[j], want.Hashes[j])
				}
			}
		}
		proofs = append(proofs, single[0])
	}

	return proofs
}

// GetProofs hashes with the algorithm HashTreeRoot picks for the same call:
// the proofs are those of the tree GetTree builds for it, and verify under
// that algorithm only.
func TestGetProofsHashAlgorithm(t *testing.T) {
	value := newHashAlgContainer()
	declared := &hashDeclSecond{A: 5, B: []uint16{1, 2, 3}}
	second := WithHashAlgorithm(secondHash)

	tests := []struct {
		name  string
		ds    *DynSsz
		value any
		opts  []CallOption
		alg   *hasher.Algorithm
	}{
		{"call option", NewDynSsz(nil), value, []CallOption{second}, secondHash},
		{"instance default", NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash)), value, nil, secondHash},
		{"call overrides instance", NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash)), value, []CallOption{WithHashAlgorithm(hasher.SHA256)}, hasher.SHA256},
		{"no fast hash", NewDynSsz(nil, WithNoFastHash()), value, []CallOption{second}, secondHash},
		{"sha256 without fast hash", NewDynSsz(nil, WithNoFastHash()), value, nil, hasher.SHA256Native},
		{"reflection", NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation()), value, []CallOption{second}, secondHash},
		{"async", NewDynSsz(nil, WithAsyncHashing(0)), value, []CallOption{second}, secondHash},
		{"declared by the type", NewDynSsz(nil), declared, nil, secondHash},
		{"declared, call names sha256", NewDynSsz(nil), declared, []CallOption{WithHashAlgorithm(hasher.SHA256)}, hasher.SHA256},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree, err := tt.ds.GetTree(tt.value, tt.opts...)
			if err != nil {
				t.Fatalf("GetTree: %v", err)
			}
			if !tree.Algorithm().Compatible(tt.alg) {
				t.Fatal("the tree is of another hash than the call names")
			}
			root, err := tt.ds.HashTreeRoot(tt.value, tt.opts...)
			if err != nil || !bytes.Equal(tree.Hash(), root[:]) {
				t.Fatalf("HashTreeRoot = %x, %v; want the tree root %x", root, err, tree.Hash())
			}

			proofs := assertProofsMatchTree(t, tt.ds, tt.value, tt.opts...)
			other := hasher.SHA256
			if tt.alg.Compatible(other) {
				other = secondHash
			}
			for _, got := range proofs {
				if ok, verifyErr := treeproof.VerifyProof(root[:], got, treeproof.WithAlgorithm(tt.alg)); verifyErr != nil || !ok {
					t.Fatalf("VerifyProof(%d) = %v, %v", got.Index, ok, verifyErr)
				}
				if got.Index > 1 {
					if ok, _ := treeproof.VerifyProof(root[:], got, treeproof.WithAlgorithm(other)); ok {
						t.Fatalf("proof %d verifies under another hash", got.Index)
					}
				}
			}
		})
	}

	// A declaration naming no registered algorithm fails the call.
	if _, err := NewDynSsz(nil).GetProofs(&hashDeclInvalid{A: 1}, []int{1}); !errors.Is(err, sszutils.ErrInvalidTag) {
		t.Fatalf("GetProofs of an unregistered declaration: %v, want ErrInvalidTag", err)
	}

	// A field with only an argument-less HashTreeRoot() is proven under
	// SHA256 and refused under another hash, as HashTreeRoot refuses it.
	type rootOnlyHolder struct {
		N uint64
		L legacyRootStruct
	}
	holder := &rootOnlyHolder{N: 1, L: legacyRootStruct{A: 2, B: 3}}
	if _, err := NewDynSsz(nil).GetProofs(holder, []int{2, 3}); err != nil {
		t.Fatalf("GetProofs under SHA256: %v", err)
	}
	if _, err := NewDynSsz(nil).GetProofs(holder, []int{2, 3}, second); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
		t.Fatalf("GetProofs under the second hash: %v, want ErrHashAlgorithmMismatch", err)
	}
}

// proofsDelegated carries the complete dynamic method set and declares
// whether it is static, as generated code does, so its descriptor holds no
// fields. Its methods work on a plain twin of the same structure.
type proofsDelegated struct {
	A uint64
	L []uint64 `ssz-max:"8"`
	B [48]byte
	E []proofsEntryInner `ssz-max:"4"`
}

type proofsDelegatedPlain struct {
	A uint64
	L []uint64 `ssz-max:"8"`
	B [48]byte
	E []proofsEntryInner `ssz-max:"4"`
}

var _ = sszutils.Annotate[proofsDelegated](`ssz-static:"false"`)

func (c *proofsDelegated) plain() *proofsDelegatedPlain { return (*proofsDelegatedPlain)(c) }

func (c *proofsDelegated) SizeSSZDyn(ds sszutils.DynamicSpecs) int {
	n, err := reentryInstance(ds).SizeSSZ(c.plain())
	if err != nil {
		return -1
	}
	return n
}

func (c *proofsDelegated) MarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return reentryInstance(ds).MarshalSSZTo(c.plain(), buf)
}

func (c *proofsDelegated) UnmarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) error {
	return reentryInstance(ds).UnmarshalSSZ(c.plain(), buf)
}

func (c *proofsDelegated) HashTreeRootWithDyn(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	return reentryInstance(ds).HashTreeRootWith(c.plain(), hh)
}

// proofsOpaque hashes itself by its own methods and has a field no type
// cache can describe.
type proofsOpaque struct {
	A, B uint64
	C    chan int
}

var _ = sszutils.Annotate[proofsOpaque](`ssz-static:"true"`)

func (c *proofsOpaque) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 16 }

func (c *proofsOpaque) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(buf, c.A), c.B), nil
}

func (c *proofsOpaque) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) error {
	if len(buf) != 16 {
		return sszutils.ErrUnexpectedEOF
	}
	c.A, c.B = binary.LittleEndian.Uint64(buf), binary.LittleEndian.Uint64(buf[8:])
	return nil
}

func (c *proofsOpaque) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	idx := hh.StartTree(sszutils.TreeTypeNone)
	hh.PutUint64(c.A)
	hh.PutUint64(c.B)
	hh.Merkleize(idx)
	return nil
}

// A type that hashes itself by its own methods is described without its
// fields. Its proofs follow the structure of the type all the same, at the
// top of the value and below a described container; a type whose structure
// cannot be described is kept whole.
func TestGetProofsDelegatedTypes(t *testing.T) {
	ds := NewDynSsz(nil)
	second := WithHashAlgorithm(secondHash)

	value := &proofsDelegated{A: 7, L: []uint64{1, 2, 3}, E: []proofsEntryInner{{A: 1, B: [32]byte{1}}, {A: 2}}}
	value.B[40] = 9
	desc, err := ds.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(value), nil, nil, nil)
	if err != nil || desc.ContainerDesc != nil {
		t.Fatalf("the delegated type is described with its fields (%v): the test proves nothing", err)
	}
	assertProofsMatchTree(t, ds, value)
	assertProofsMatchTree(t, ds, value, second)

	type holder struct {
		N uint64
		D proofsDelegated
		P *proofsDelegated
	}
	assertProofsMatchTree(t, ds, &holder{N: 1, D: *value, P: value})
	assertProofsMatchTree(t, NewDynSsz(nil, WithNoDelegation()), value)

	opaque := &proofsOpaque{A: 3, B: 4}
	if _, err = NewDynSsz(nil, WithNoDelegation()).GetTree(opaque); err == nil {
		t.Fatal("the opaque type is described by its structure: the test proves nothing")
	}
	assertProofsMatchTree(t, ds, opaque)
	assertProofsMatchTree(t, ds, opaque, second)

	type opaqueHolder struct {
		N uint64
		O proofsOpaque
	}
	assertProofsMatchTree(t, ds, &opaqueHolder{N: 1, O: *opaque})

	// A type nothing describes fails as it does everywhere.
	if _, err = ds.GetProofs(&struct{ C chan int }{}, []int{1}); err == nil {
		t.Fatal("GetProofs of an unsupported type succeeded")
	}
}

// Custom elements of a basic size pack into chunks, and the proofs follow
// the chunks.
func TestGetProofsPackedCustomElements(t *testing.T) {
	type customElements struct {
		N uint64
		L []packedBytesCustom `ssz-max:"8"`
		V [4]packedBytesCustom
		M uint64
	}
	value := &customElements{N: 1, M: 9, L: make([]packedBytesCustom, 5)}
	for i := range value.L {
		value.L[i].B[0] = byte(i + 1)
	}
	for i := range value.V {
		value.V[i].B[3] = byte(i + 7)
	}
	assertProofsMatchTree(t, NewDynSsz(nil), value)
	assertProofsMatchTree(t, NewDynSsz(nil), value, WithHashAlgorithm(secondHash))
}

// A list whose limit asks for a chunk tree of 63 and of 64 levels is proven
// like any other.
func TestGetProofsDeepLimits(t *testing.T) {
	ds := NewDynSsz(nil)
	items := []proofsEntryInner{{A: 1, B: [32]byte{1}}, {A: 2}, {A: 3}}

	assertProofsMatchTree(t, ds, &struct {
		A uint64
		L []proofsEntryInner `ssz-max:"9223372036854775808"`
	}{A: 1, L: items})
	assertProofsMatchTree(t, ds, &struct {
		A uint64
		L []proofsEntryInner `ssz-max:"9223372036854775809"`
	}{A: 1, L: items})
	assertProofsMatchTree(t, ds, &struct {
		A uint64
		L []proofsEntryInner `ssz-max:"18446744073709551615"`
	}{A: 1, L: items}, WithHashAlgorithm(secondHash))
}

type proofTestInner struct {
	A uint64
	B [32]byte `ssz-size:"32"`
}

type proofTestContainer struct {
	F0  uint64
	F1  [48]byte          `ssz-size:"48"`
	F2  []*proofTestInner `ssz-max:"10"`
	F3  []uint64          `ssz-max:"100"`
	F4  []byte            `ssz-max:"70"`
	F5  [][32]byte        `ssz-size:"4,32"`
	F6  []uint64          `ssz-size:"6"`
	F7  [5]byte           `ssz-size:"5"`
	F8  bool
	F9  []proofTestInner  `ssz-max:"3"`
	F10 []uint16          `ssz-max:"20"`
	F11 []uint32          `ssz-max:"20"`
	F12 []bool            `ssz-max:"20"`
	F13 string            `ssz-max:"64"`
	F14 [2]proofTestInner `ssz-size:"2"`
	F15 *proofTestInner
	F16 [][]byte `ssz-type:"?,uint128" ssz-size:"?,16" ssz-max:"4"`
	F17 [][]byte `ssz-type:"?,uint256" ssz-size:"?,32" ssz-max:"4"`
}

func proofTestValue() *proofTestContainer {
	v := &proofTestContainer{
		F0:  0x1122334455667788,
		F3:  []uint64{9, 8, 7, 6, 5, 4, 3, 2, 1},
		F4:  bytes.Repeat([]byte{0xaa, 0xbb}, 33),
		F6:  []uint64{60, 61, 62, 63, 64, 65},
		F7:  [5]byte{1, 2, 3, 4, 5},
		F8:  true,
		F10: []uint16{10, 11, 12},
		F11: []uint32{20, 21},
		F12: []bool{true, false, true},
		F13: "a string that spans multiple chunks of merkleized data",
	}
	for i := range v.F1 {
		v.F1[i] = byte(i + 1)
	}
	for i := range 3 {
		inner := &proofTestInner{A: uint64(i + 100)}
		for j := range inner.B {
			inner.B[j] = byte(i*32 + j)
		}
		v.F2 = append(v.F2, inner)
	}
	v.F5 = make([][32]byte, 4)
	for i := range v.F5 {
		for j := range v.F5[i] {
			v.F5[i][j] = byte(i + j)
		}
	}
	v.F14[0] = proofTestInner{A: 200}
	v.F14[1] = proofTestInner{A: 201}
	v.F16 = [][]byte{bytes.Repeat([]byte{1}, 16), bytes.Repeat([]byte{2}, 16), bytes.Repeat([]byte{3}, 16)}
	v.F17 = [][]byte{bytes.Repeat([]byte{4}, 32)}
	return v
}

// assertSecondHashProofs proves the value under a second hash as well: a
// sample of its generalized indices one by one, where everything beside the
// path is reduced off the tree, and in one batch, against the tree GetTree
// builds under that hash.
func assertSecondHashProofs(t *testing.T, ds *DynSsz, source any) {
	t.Helper()

	second := WithHashAlgorithm(secondHash)
	tree, err := ds.GetTree(source, second)
	if err != nil {
		t.Fatalf("GetTree under the second hash: %v", err)
	}
	root := tree.Hash()

	var all []int
	collectGindices(tree, 1, &all)
	sample := func(limit int) []int {
		step := len(all)/limit + 1
		gindices := make([]int, 0, limit)
		for i := 0; i < len(all); i += step {
			gindices = append(gindices, all[i])
		}
		return gindices
	}
	check := func(gindex int, got *treeproof.Proof) {
		t.Helper()
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("second hash: tree.Prove(%d): %v", gindex, proveErr)
		}
		assertProofEqual(t, gindex, want, got)
		if ok, verifyErr := treeproof.VerifyProof(root, got, treeproof.WithAlgorithm(secondHash)); verifyErr != nil || !ok {
			t.Fatalf("second hash: VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
		}
	}

	for _, gindex := range sample(48) {
		got, proofErr := ds.GetProofs(source, []int{gindex}, second)
		if proofErr != nil {
			t.Fatalf("second hash: GetProofs(%d): %v", gindex, proofErr)
		}
		check(gindex, got[0])
	}
	batch := sample(2000)
	proofs, err := ds.GetProofs(source, batch, second)
	if err != nil {
		t.Fatalf("second hash: batched GetProofs: %v", err)
	}
	for i, gindex := range batch {
		check(gindex, proofs[i])
	}
}

// proofTestSetup builds the reference full proof tree and a proof generator
// for a source value. The value is proven under a second hash on the way.
func proofTestSetup(t *testing.T, ds *DynSsz, source any) (*treeproof.Node, []byte, func(gindices []int) ([]*treeproof.Proof, error)) {
	t.Helper()

	assertSecondHashProofs(t, ds, source)

	tree, err := ds.GetTree(source)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}
	root := tree.Hash()

	getProofs := func(gindices []int) ([]*treeproof.Proof, error) {
		return ds.GetProofs(source, gindices)
	}

	return tree, root, getProofs
}

// collectGindices walks the proof tree and returns every reachable
// generalized index, including zero-padding nodes.
func collectGindices(node *treeproof.Node, gindex int, gindices *[]int) {
	if node == nil {
		return
	}
	*gindices = append(*gindices, gindex)
	collectGindices(node.Left(), gindex*2, gindices)
	collectGindices(node.Right(), gindex*2+1, gindices)
}

func assertProofEqual(t *testing.T, gindex int, want, got *treeproof.Proof) {
	t.Helper()
	if got.Index != gindex {
		t.Fatalf("gindex %d: result gindex = %d", gindex, got.Index)
	}
	if !bytes.Equal(got.Leaf, want.Leaf) {
		t.Fatalf("gindex %d: leaf = %x, want %x", gindex, got.Leaf, want.Leaf)
	}
	if len(got.Hashes) != len(want.Hashes) {
		t.Fatalf("gindex %d: %d hashes, want %d", gindex, len(got.Hashes), len(want.Hashes))
	}
	for i := range got.Hashes {
		if !bytes.Equal(got.Hashes[i], want.Hashes[i]) {
			t.Fatalf("gindex %d: hash %d = %x, want %x", gindex, i, got.Hashes[i], want.Hashes[i])
		}
	}
}

// GetProofs must produce byte-identical proofs to the tree-based Prove for
// every generalized index of the tree, both individually and in one shared
// batch.
func TestGetProofsMatchesTree(t *testing.T) {
	tests := []struct {
		name   string
		source *proofTestContainer
	}{
		{"filled", proofTestValue()},
		{"zero value", &proofTestContainer{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := NewDynSsz(nil)
			tree, root, getProofs := proofTestSetup(t, ds, tt.source)

			var gindices []int
			collectGindices(tree, 1, &gindices)
			if len(gindices) < 50 {
				t.Fatalf("expected a richer tree, got %d nodes", len(gindices))
			}

			for _, gindex := range gindices {
				want, proveErr := tree.Prove(gindex)
				if proveErr != nil {
					t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
				}
				got, proofErr := getProofs([]int{gindex})
				if proofErr != nil {
					t.Fatalf("GetProofs(%d): %v", gindex, proofErr)
				}
				assertProofEqual(t, gindex, want, got[0])

				if ok, verifyErr := treeproof.VerifyProof(root, got[0]); verifyErr != nil || !ok {
					t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
				}
			}

			// The whole set in one batch shares paths but must match too.
			batch, err := getProofs(gindices)
			if err != nil {
				t.Fatalf("batched GetProofs: %v", err)
			}
			for i, gindex := range gindices {
				want, proveErr := tree.Prove(gindex)
				if proveErr != nil {
					t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
				}
				assertProofEqual(t, gindex, want, batch[i])
			}
		})
	}
}

// Paths with no nodes must be rejected: below zero-padding chunks, below
// data chunks, below a list length chunk, and invalid indices.
func TestGetProofsInvalidPaths(t *testing.T) {
	ds := NewDynSsz(nil)
	source := proofTestValue()
	tree, _, getProofs := proofTestSetup(t, ds, source)

	var gindices []int
	collectGindices(tree, 1, &gindices)
	maxGindex := 0
	for _, gindex := range gindices {
		if gindex > maxGindex {
			maxGindex = gindex
		}
	}

	// Deep below any existing node; below F4's first data chunk (field 4 of
	// 32 slots, chunks side, first chunk); below F2's length chunk.
	f4Chunk := (32+4)*2*4 + 0
	f2Length := (32+2)*2 + 1
	for _, gindex := range []int{maxGindex * 1024, f4Chunk * 2, f2Length * 2} {
		if _, err := tree.Prove(gindex); err == nil {
			t.Fatalf("tree.Prove(%d) unexpectedly succeeded", gindex)
		}
		if _, err := getProofs([]int{gindex}); err == nil {
			t.Fatalf("GetProofs(%d) unexpectedly succeeded", gindex)
		}
	}

	if _, err := getProofs([]int{0}); err == nil {
		t.Fatal("GetProofs(0) unexpectedly succeeded")
	}
}

type proofTestBitlist struct {
	Bits []byte `ssz-type:"bitlist" ssz-max:"50"`
}

type proofTestProgressive struct {
	Slot   uint64   `ssz-index:"0"`
	Root   [32]byte `ssz-index:"1" ssz-size:"32"`
	Values []uint64 `ssz-index:"3" ssz-max:"64"`
}

type proofTestProgList struct {
	L []uint64 `ssz-type:"progressive-list" ssz-max:"4096"`
	B []byte   `ssz-type:"progressive-bitlist" ssz-max:"4096"`
}

type proofTestUnionDesc struct {
	VarA proofTestInner
	VarB proofTestBadList
}

type proofTestUnionHolder struct {
	U CompatibleUnion[proofTestUnionDesc]
}

type proofTestOptional struct {
	Opt  *uint32           `ssz-type:"optional"`
	Node *proofTestInner   `ssz-type:"optional"`
	L    []*proofTestInner `ssz-max:"4"`
}

// Shapes without a native descent (bitlists, progressive containers and
// lists, unions, optionals) prove through subtree materialization; every
// generalized index must still match the tree-based Prove path.
func TestGetProofsExoticShapes(t *testing.T) {
	union, err := NewCompatibleUnion[proofTestUnionDesc](1, proofTestInner{A: 9, B: [32]byte{1, 2}})
	if err != nil {
		t.Fatalf("NewCompatibleUnion: %v", err)
	}
	optVal := uint32(42)

	tests := []struct {
		name     string
		source   any
		extended bool
	}{
		{"bitlist", &proofTestBitlist{Bits: []byte{0xff, 0x35, 0x01}}, false},
		{"progressive container", &proofTestProgressive{Slot: 3, Root: [32]byte{9}, Values: []uint64{1, 2, 3, 4, 5}}, false},
		{"progressive list and bitlist", &proofTestProgList{L: []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9}, B: []byte{0xaa, 0x55, 0x01}}, false},
		{"union", &proofTestUnionHolder{U: *union}, false},
		{"optional", &proofTestOptional{Opt: &optVal, Node: &proofTestInner{A: 5}, L: []*proofTestInner{{A: 6}}}, true},
		{"optional empty", &proofTestOptional{}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var opts []DynSszOption
			if tt.extended {
				opts = append(opts, WithExtendedTypes())
			}
			ds := NewDynSsz(nil, opts...)
			tree, root, getProofs := proofTestSetup(t, ds, tt.source)

			var gindices []int
			collectGindices(tree, 1, &gindices)

			batch, err := getProofs(gindices)
			if err != nil {
				t.Fatalf("batched GetProofs: %v", err)
			}
			for i, gindex := range gindices {
				want, proveErr := tree.Prove(gindex)
				if proveErr != nil {
					t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
				}
				assertProofEqual(t, gindex, want, batch[i])

				if ok, verifyErr := treeproof.VerifyProof(root, batch[i]); verifyErr != nil || !ok {
					t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
				}
			}
		})
	}
}

type proofTestBadList struct {
	Good uint64
	Bad  []uint64 `ssz-max:"2"`
}

// An over-limit list fails both when descended into and when its root is
// needed as an off-path sibling.
func TestGetProofsOverLimitList(t *testing.T) {
	ds := NewDynSsz(nil)
	source := &proofTestBadList{Good: 1, Bad: []uint64{1, 2, 3}}

	// The walk hashes the whole value, so the over-limit list fails the
	// proof generation regardless of which path is requested.
	if _, err := ds.GetProofs(source, []int{3 * 2}); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Fatalf("expected ErrListTooBig for list descent, got %v", err)
	}
	if _, err := ds.GetProofs(source, []int{2}); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Fatalf("expected ErrListTooBig for sibling path, got %v", err)
	}
}

type proofTestBadElem struct {
	Inner []*proofTestBadList `ssz-max:"4"`
	Vec   [2]proofTestBadList `ssz-size:"2"`
}

// A failing element root surfaces both from off-path range gathering and
// from on-path descents in lists and vectors.
func TestGetProofsBadElementRoots(t *testing.T) {
	ds := NewDynSsz(nil)
	source := &proofTestBadElem{
		Inner: []*proofTestBadList{
			{Good: 1},
			{Good: 2, Bad: []uint64{1, 2, 3}},
		},
	}
	vecSource := &proofTestBadElem{Inner: []*proofTestBadList{{Good: 1}}}
	vecSource.Vec[1].Bad = []uint64{1, 2, 3}

	// Inner is field 0 of a 2-slot container; element 1's over-limit inner
	// list fails the walk for any requested path.
	elem0 := (2+0)*2*4 + 0
	if _, err := ds.GetProofs(source, []int{elem0 * 2}); err == nil {
		t.Fatal("expected error from off-path element root")
	}
	elem1Bad := ((2+0)*2*4 + 1) * 2 * 2
	if _, err := ds.GetProofs(source, []int{elem1Bad}); err == nil {
		t.Fatal("expected error from on-path element descent")
	}
	// Same through the vector: element 1 of the 2-slot vector at field 1.
	vecElem1Bad := ((2+1)*2 + 1) * 2 * 2
	if _, err := ds.GetProofs(vecSource, []int{vecElem1Bad}); err == nil {
		t.Fatal("expected error from vector element descent")
	}
}

type proofTestNoLimit struct {
	L []uint64
}

// A list without a declared limit has no SSZ root to descend into.
func TestGetProofsNoLimitList(t *testing.T) {
	ds := NewDynSsz(nil)
	source := &proofTestNoLimit{L: []uint64{1, 2, 3}}

	if _, err := ds.GetProofs(source, []int{2}); err == nil {
		t.Fatal("expected error for descent into a list without ssz root")
	}
}

type proofTestExtInner struct {
	V uint64
}

type proofTestExtList struct {
	L []proofTestExtInner
}

// With extended types, a composite list without a limit merkleizes to its
// occupied chunks; descents must match the tree.
func TestGetProofsExtendedNoLimitList(t *testing.T) {
	ds := NewDynSsz(nil, WithExtendedTypes())
	source := &proofTestExtList{L: []proofTestExtInner{{V: 1}, {V: 2}, {V: 3}}}
	tree, _, getProofs := proofTestSetup(t, ds, source)

	var gindices []int
	collectGindices(tree, 1, &gindices)
	for _, gindex := range gindices {
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
		}
		got, proofErr := getProofs([]int{gindex})
		if proofErr != nil {
			t.Fatalf("GetProofs(%d): %v", gindex, proofErr)
		}
		assertProofEqual(t, gindex, want, got[0])
	}
}

type proofTestWrapperDesc struct {
	Data []uint64 `ssz-max:"16"`
}

// A type wrapper is transparent to proof paths: descents pass through to the
// wrapped value.
func TestGetProofsTypeWrapper(t *testing.T) {
	ds := NewDynSsz(nil)
	source, err := NewTypeWrapper[proofTestWrapperDesc]([]uint64{1, 2, 3, 4, 5})
	if err != nil {
		t.Fatalf("NewTypeWrapper: %v", err)
	}
	tree, _, getProofs := proofTestSetup(t, ds, source)

	var gindices []int
	collectGindices(tree, 1, &gindices)
	for _, gindex := range gindices {
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
		}
		got, proofErr := getProofs([]int{gindex})
		if proofErr != nil {
			t.Fatalf("GetProofs(%d): %v", gindex, proofErr)
		}
		assertProofEqual(t, gindex, want, got[0])
	}
}

type proofTestBadBitvector struct {
	BV []byte `ssz-type:"bitvector" ssz-bitsize:"4"`
}

// A value that fails validation during the walk (stray bitvector padding
// bits) surfaces the error from proof generation.
func TestGetProofsPackedMarshalError(t *testing.T) {
	ds := NewDynSsz(nil)
	source := &proofTestBadBitvector{BV: []byte{0xff}}

	if _, err := ds.GetProofs(source, []int{2}); err == nil {
		t.Fatal("expected error from bitvector with stray padding bits")
	}
}

type proofWrapU64Desc struct {
	V uint64
}

type proofTestWrapElemList struct {
	L []*TypeWrapper[proofWrapU64Desc, uint64] `ssz-max:"8"`
}

// Wrapped basic elements pack like their inner type; descents must match the
// tree.
func TestGetProofsWrappedElements(t *testing.T) {
	ds := NewDynSsz(nil)
	source := &proofTestWrapElemList{}
	for i := range 5 {
		w, err := NewTypeWrapper[proofWrapU64Desc](uint64(i + 1))
		if err != nil {
			t.Fatalf("NewTypeWrapper: %v", err)
		}
		source.L = append(source.L, w)
	}
	tree, _, getProofs := proofTestSetup(t, ds, source)

	var gindices []int
	collectGindices(tree, 1, &gindices)
	for _, gindex := range gindices {
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
		}
		got, proofErr := getProofs([]int{gindex})
		if proofErr != nil {
			t.Fatalf("GetProofs(%d): %v", gindex, proofErr)
		}
		assertProofEqual(t, gindex, want, got[0])
	}
}

type proofTestAsyncElem struct {
	V uint64
	W uint64
}

type proofTestAsyncContainer struct {
	Count uint64
	Items []proofTestAsyncElem `ssz-max:"65536"`
	Tail  [32]byte             `ssz-size:"32"`
}

// With async hashing enabled, proofs must stay byte-identical to the tree
// path: a muted large list reduces through background jobs while a
// scheduled one runs non-incrementally, and both agree with GetTree+Prove.
func TestGetProofsAsyncHashing(t *testing.T) {
	ds := NewDynSsz(nil, WithAsyncHashing(4))
	source := &proofTestAsyncContainer{Count: 7}
	source.Items = make([]proofTestAsyncElem, 40000)
	for i := range source.Items {
		source.Items[i].V = uint64(i)
		source.Items[i].W = uint64(i * 2)
	}
	tree, root, getProofs := proofTestSetup(t, ds, source)

	// Count and Tail leave the big list muted; the element target schedules
	// the list scope itself.
	countG := 4 + 0
	tailG := 4 + 2
	elemG := (4+1)*2*65536 + 31337
	lengthG := (4+1)*2 + 1

	proofs, err := getProofs([]int{countG, tailG, elemG, elemG * 2, lengthG, 1})
	if err != nil {
		t.Fatalf("GetProofs: %v", err)
	}
	for i, gindex := range []int{countG, tailG, elemG, elemG * 2, lengthG, 1} {
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
		}
		assertProofEqual(t, gindex, want, proofs[i])
		if ok, verifyErr := treeproof.VerifyProof(root, proofs[i]); verifyErr != nil || !ok {
			t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
		}
	}
}

// WithNoFastHash covers proof generation too: sibling-range reduction runs
// on the native Go sha256 implementation and stays byte-identical to the
// tree path.
func TestGetProofsNoFastHash(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastHash())
	source := &proofTestAsyncContainer{Count: 3}
	source.Items = make([]proofTestAsyncElem, 500)
	for i := range source.Items {
		source.Items[i].V = uint64(i)
		source.Items[i].W = uint64(i * 3)
	}
	tree, root, getProofs := proofTestSetup(t, ds, source)

	elemG := (4+1)*2*65536 + 123
	for _, gindex := range []int{4, elemG, elemG * 2} {
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
		}
		got, err := getProofs([]int{gindex})
		if err != nil {
			t.Fatalf("GetProofs(%d): %v", gindex, err)
		}
		assertProofEqual(t, gindex, want, got[0])
		if ok, verifyErr := treeproof.VerifyProof(root, got[0]); verifyErr != nil || !ok {
			t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
		}
	}
}
