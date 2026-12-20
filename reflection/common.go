// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

// Package reflection provides runtime reflection-based SSZ encoding, decoding,
// and hash tree root computation.
//
// It inspects Go struct types at runtime using type descriptors from the
// ssztypes package to perform SSZ operations without requiring code generation.
// This approach supports dynamic field sizes resolved through specification
// values, making it suitable for types whose SSZ layout varies across
// configurations (e.g., Ethereum mainnet vs. minimal presets).
package reflection

import (
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"unsafe"

	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// float32Type is the plain float32 reflect.Type, used to read/write a float32
// field's raw bits without the float64 round-trip that reflect.Value.Float and
// SetFloat perform (that widening normalizes a signaling NaN's payload, diverging
// from the generated code which assigns the float32 directly).
var float32Type = reflect.TypeOf(float32(0))

// ReflectionCtx holds the configuration for reflection-based SSZ operations.
// It wraps a DynamicSpecs provider for resolving dynamic field sizes, along
// with options controlling fastssz fallback behavior and logging.
type ReflectionCtx struct {
	ds           sszutils.DynamicSpecs
	logCb        func(format string, args ...any)
	verbose      bool
	noFastSsz    bool
	noDelegation bool

	// maxDepth bounds how many recursion-cycle levels a walk may enter.
	maxDepth int

	// maxLoop is maxDepth as the walkers compare it, precomputed once.
	maxLoop uint32
}

// reflectionDepth travels down a walk by value: each callee gets its own copy,
// so unwinding out of a subtree restores the caller's counts with no cleanup,
// and a sibling subtree can never see its predecessor's levels. At two uint32s
// it costs exactly the machine word the previous plain int parameter cost.
//
// The two counters advance at the walk dispatchers and nowhere else:
//   - idt steps once per structural level, feeds log indentation, and marks
//     the walk's outermost entry by being zero.
//   - loop steps only through descriptors flagged SszTypeFlagRecursionMember —
//     the members of a recursive cycle — below the outermost value, and is
//     checked after it advances: a level costs only what a caller descends
//     into, exactly what a generated depth method receives, so both engines
//     reject the same value at the same nesting depth. Everything outside a
//     cycle bottoms out at a depth fixed by the type and is never counted or
//     checked.
type reflectionDepth struct {
	idt  uint32
	loop uint32
}

// defaultMaxNestingDepth bounds how many recursion-cycle levels a value may
// nest while being encoded, decoded or hashed.
//
// Only a recursive type can nest to a depth the input controls, and each level
// costs a handful of wire bytes, so without a bound a small payload can exhaust
// the goroutine stack. Go aborts the process on stack exhaustion and recover()
// cannot catch it, so the bound turns that abort into an ordinary error.
//
// 1024 is far deeper than any practical schema nests (Ethereum consensus types
// stay under 20) while costing well under a megabyte of stack.
const defaultMaxNestingDepth = 1024

// defaultLogCb is where verbose logging goes when a caller names no sink.
func defaultLogCb(format string, args ...any) {
	slog.Debug(fmt.Sprintf(format, args...))
}

// NewReflectionCtx creates a new ReflectionCtx with the given configuration.
//
// Parameters:
//   - ds: provides dynamic specification values for resolving field sizes
//   - logCb: callback for debug logging; nil names no sink, and the default
//     one answers for it
//   - verbose: enables verbose logging output
//   - noFastSsz: when true, disables fastssz fallback for types that implement
//     fastssz interfaces, forcing all operations through reflection
//   - noDelegation: when true, disables delegation to a type's own generated
//     Dynamic* SSZ methods, forcing the generic reflection walk. Custom types
//     (which have no reflection representation) always delegate regardless.
//   - maxDepth: bounds how many recursion-cycle levels a value may nest before
//     the walk fails with sszutils.ErrMaxDepthExceeded. A non-positive value
//     selects defaultMaxNestingDepth. Only types flagged as recursion members
//     count against it; every other type is unaffected.
func NewReflectionCtx(ds sszutils.DynamicSpecs, logCb func(format string, args ...any), verbose, noFastSsz, noDelegation bool, maxDepth int) *ReflectionCtx {
	if maxDepth <= 0 {
		maxDepth = defaultMaxNestingDepth
	}
	if logCb == nil {
		logCb = defaultLogCb
	}

	return &ReflectionCtx{
		ds:           ds,
		logCb:        logCb,
		verbose:      verbose,
		noFastSsz:    noFastSsz,
		noDelegation: noDelegation,
		maxDepth:     maxDepth,
		maxLoop:      uint32(min(uint64(maxDepth), math.MaxUint32)),
	}
}

// newZeroElem constructs the zero element used when a vector's Go value is
// shorter than its declared length. An optional or optional-list element pads
// as its zero value, the nil pointer, which every engine pass sizes, serializes
// and hashes as an absent optional. Any other pointer element gets an allocated
// zero value.
func newZeroElem(fieldType *ssztypes.TypeDescriptor) reflect.Value {
	if fieldType.SszType == ssztypes.SszOptionalType || fieldType.SszType == ssztypes.SszOptionalListType {
		return reflect.Zero(fieldType.Type)
	}

	if fieldType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		return reflect.New(fieldType.Type.Elem())
	}

	return reflect.New(fieldType.Type).Elem()
}

func getPtr(v reflect.Value) reflect.Value {
	if v.Kind() == reflect.Ptr {
		return v
	}

	if v.CanAddr() {
		return v.Addr()
	}

	ptr := reflect.New(v.Type())
	ptr.Elem().Set(v)

	return ptr
}

// SizeSSZ computes the SSZ-encoded byte size of targetValue using its type
// descriptor.
func (ctx *ReflectionCtx) SizeSSZ(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value) (int64, error) {
	if targetType == nil {
		return 0, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "target type must not be nil")
	}
	return ctx.getSszValueSize(targetType, targetValue, reflectionDepth{})
}

// MarshalSSZ encodes targetValue into SSZ format using the provided encoder
// and type descriptor.
func (ctx *ReflectionCtx) MarshalSSZ(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, encoder sszutils.Encoder) error {
	if targetType == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "target type must not be nil")
	}
	if encoder == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "encoder must not be nil")
	}
	return ctx.marshalType(targetType, targetValue, encoder, reflectionDepth{})
}

// UnmarshalSSZ decodes SSZ data from the provided decoder into targetValue
// using the type descriptor.
func (ctx *ReflectionCtx) UnmarshalSSZ(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder) error {
	if targetType == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "target type must not be nil")
	}
	if decoder == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "decoder must not be nil")
	}
	return ctx.unmarshalType(targetType, targetValue, decoder, reflectionDepth{})
}

// HashTreeRoot computes the SSZ hash tree root of targetValue using the
// provided HashWalker and type descriptor.
func (ctx *ReflectionCtx) HashTreeRoot(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, hh sszutils.HashWalker) error {
	if targetType == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "target type must not be nil")
	}
	if hh == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "hash walker must not be nil")
	}
	return ctx.buildRootFromType(targetType, targetValue, hh, false, reflectionDepth{})
}

// bitvectorPaddingBits returns the bits above the bit size in the last element
// of a bit-sized bitvector stored element-wise (a named uint8 or a pointer to a
// byte element). A nil element holds no bits.
func bitvectorPaddingBits(desc *ssztypes.TypeDescriptor, vec reflect.Value, n int) uint8 {
	last := vec.Index(n - 1)
	if last.Kind() == reflect.Pointer {
		if last.IsNil() {
			return 0
		}
		last = last.Elem()
	}
	paddingMask := uint8((uint16(0xff) << (desc.BitSize % 8)) & 0xff)
	return uint8(last.Uint()) & paddingMask
}

// bulkElements returns the backing memory of value's elements when they can be
// handled as one block: plain uint64 values or plain byte arrays, stored back
// to back. It returns nil when the elements are walked one by one.
func (ctx *ReflectionCtx) bulkElements(elem *ssztypes.TypeDescriptor, value reflect.Value) unsafe.Pointer {
	if ctx.verbose || elem.SszCompatFlags != 0 ||
		elem.GoTypeFlags&(ssztypes.GoTypeFlagIsPointer|ssztypes.GoTypeFlagIsString|ssztypes.GoTypeFlagIsTime|ssztypes.GoTypeFlagIsView) != 0 ||
		elem.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagHasBitSize|ssztypes.SszTypeFlagRecursionMember) != 0 ||
		int64(value.Type().Elem().Size()) != elem.Size {
		return nil
	}
	switch {
	case elem.SszType == ssztypes.SszUint64Type && elem.Type.Kind() == reflect.Uint64:
	case elem.SszType == ssztypes.SszVectorType && elem.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 &&
		elem.Type.Kind() == reflect.Array && elem.Type.Elem().Kind() == reflect.Uint8 &&
		int64(elem.Type.Len()) == elem.Len && elem.ElemDesc.SszCompatFlags == 0:
	default:
		return nil
	}
	switch {
	case value.Kind() == reflect.Slice:
		return value.UnsafePointer()
	case value.CanAddr():
		return unsafe.Pointer(value.UnsafeAddr())
	}
	return nil
}

// servedOp names the SSZ operation a type was reached for.
type servedOp uint8

const (
	opMarshal servedOp = iota
	opUnmarshal
	opSize
	opHashRoot
)

// servedOps names, per operation, the method that serves it and the static
// methods a type may carry for it.
var servedOps = [...]struct {
	method string
	static []string
}{
	opMarshal:   {"marshaler", []string{"MarshalSSZTo", "MarshalSSZ"}},
	opUnmarshal: {"unmarshaler", []string{"UnmarshalSSZ"}},
	opSize:      {"sizer", []string{"SizeSSZ"}},
	opHashRoot:  {"hasher", []string{"HashTreeRootWith", "HashTreeRoot"}},
}

// unservedTypeError is the error for a type that no branch of an operation
// handles: an SSZ type the engine does not know, or a custom type that no
// method serves in the operation. A custom type has no structure to walk, so
// it is reached through its own methods only: its view methods under a view,
// its static or spec-aware ones otherwise. A static method bakes its size and
// limit tags in, and is not called where the spec resolves one of them
// differently. The operations call it from their fallback branch alone, which
// keeps the reasons out of the code every value passes through.
func unservedTypeError(desc *ssztypes.TypeDescriptor, op servedOp) error {
	if desc.SszType != ssztypes.SszCustomType {
		if op == opSize {
			return sszutils.ErrUnknownTypeFn(desc.Kind)
		}
		return sszutils.ErrUnknownTypeFn(desc)
	}
	served := servedOps[op]
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0 {
		return sszutils.NewSszErrorf(sszutils.ErrMissingInterface, "custom type %v has no view %s to serve view %v", desc.Type, served.method, desc.SchemaType)
	}
	if desc.SszTypeFlags&(ssztypes.SszTypeFlagHasDynamicSize|ssztypes.SszTypeFlagHasDynamicMax) != 0 {
		ptrType := desc.Type
		if ptrType.Kind() != reflect.Pointer {
			ptrType = reflect.PointerTo(ptrType)
		}
		for _, name := range served.static {
			if _, ok := ptrType.MethodByName(name); ok {
				return sszutils.NewSszErrorf(sszutils.ErrMissingInterface, "custom type %v serves its %s only through the static %s, which bakes in a size or limit the spec resolves differently", desc.Type, served.method, name)
			}
		}
	}
	return sszutils.NewSszErrorf(sszutils.ErrMissingInterface, "custom type %v has no fastssz or dynssz %s", desc.Type, served.method)
}
