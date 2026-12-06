// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package reflection

import (
	"errors"
	"reflect"
	"testing"
	"testing/iotest"

	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// expandSliceValue guards against callers handing it a non-slice target or a
// negative length; both fall back to a fresh, never-negative allocation.
func TestExpandSliceValueDefensive(t *testing.T) {
	sliceT := reflect.TypeOf([]uint64{})

	grown := expandSliceValue(reflect.ValueOf("not a slice"), sliceT, 2)
	if grown.Kind() != reflect.Slice || grown.Len() != 2 {
		t.Fatalf("non-slice target must yield a fresh slice of the requested size, got %v len %d", grown.Kind(), grown.Len())
	}

	grown = expandSliceValue(reflect.ValueOf([]uint64{1}), sliceT, -1)
	if grown.Kind() != reflect.Slice || grown.Len() != 0 {
		t.Fatalf("negative size must yield an empty slice, got %v len %d", grown.Kind(), grown.Len())
	}
}

// A list of bytes whose Go type is an array is decoded with one copy into the
// array, and a decoder that fails while it is read is reported.
func TestUnmarshalListIntoByteArray(t *testing.T) {
	ctx := NewReflectionCtx(nil, nil, false, false, false, 0)
	arrayType := reflect.TypeOf([4]byte{})
	desc := &ssztypes.TypeDescriptor{
		Type:        arrayType,
		Kind:        reflect.Array,
		GoTypeFlags: ssztypes.GoTypeFlagIsByteArray,
		ElemDesc:    &ssztypes.TypeDescriptor{Type: reflect.TypeOf(uint8(0)), Kind: reflect.Uint8, Size: 1},
	}

	target := reflect.New(arrayType).Elem()
	if err := ctx.unmarshalList(desc, target, sszutils.NewBufferDecoder([]byte{1, 2, 3, 4}), reflectionDepth{}); err != nil {
		t.Fatalf("unmarshalList: %v", err)
	}
	if got := target.Interface(); got != any([4]byte{1, 2, 3, 4}) {
		t.Fatalf("decoded %v, want [1 2 3 4]", got)
	}

	errRead := errors.New("read failed")
	failing := sszutils.NewStreamDecoder(iotest.ErrReader(errRead), 4, 16)
	if err := ctx.unmarshalList(desc, reflect.New(arrayType).Elem(), failing, reflectionDepth{}); err == nil {
		t.Fatal("a decoder that fails while the bytes are read went unreported")
	}
}
