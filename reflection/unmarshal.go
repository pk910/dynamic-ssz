// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package reflection

import (
	"errors"
	"math"
	"math/big"
	"math/bits"
	"reflect"
	"strings"
	"time"
	"unsafe"

	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// staticFromStream reports whether a value that has a streaming decoder is
// read through its static method all the same. From a stream such a value is
// streamed when it is larger than the decoder's buffer, since its static
// method reads the whole value into memory: a fixed size within the default
// buffer size takes the static method, and a variable size is the length of
// the region, where that is known. From a buffer every value takes its static
// method.
func staticFromStream(targetType *ssztypes.TypeDescriptor, decoder sszutils.Decoder) bool {
	if decoder.Seekable() {
		return true
	}
	if targetType.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagSizerWidth) == 0 {
		return targetType.Size <= ssztypes.StreamBufferLimit || targetType.Size <= int64(decoder.BufferSize())
	}
	return decoder.LengthKnown() && decoder.GetLength() <= decoder.BufferSize()
}

// unmarshalType is the core recursive generic function for decoding SSZ-encoded data into Go values.
//
// This function serves as the primary dispatcher within the unmarshalling process, handling both
// primitive and composite types. It uses the TypeDescriptor's metadata to determine the most
// efficient decoding path, automatically leveraging fastssz when possible for optimal performance.
//
// The generic type parameter D allows the compiler to generate specialized code for each decoder
// implementation, eliminating interface dispatch overhead.
//
// Parameters:
//   - targetType: The TypeDescriptor containing optimized metadata about the type to decode
//   - targetValue: The reflect.Value where decoded data will be stored
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging (when enabled)
//
// Returns:
//   - error: An error if decoding fails
//
// The function handles:
//   - Automatic nil pointer initialization
//   - Delegation to a type's own UnmarshalSSZ, unless its size depends on the spec
//   - Primitive type decoding (bool, uint8, uint16, uint32, uint64)
//   - Delegation to specialized functions for composite types (structs, arrays, slices)
//   - Validation that consumed bytes match expected sizes
func (ctx *ReflectionCtx) unmarshalType(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error { //nolint:gocyclo // SSZ unmarshaling handles many type cases
	// The outermost value is never charged: a level costs only what a caller
	// descends into, which is what the generated code counts — its public entry
	// points carry depth zero and every charge is a caller advancing for a
	// child. Below the root, entering a recursive cycle's member advances the
	// count and checks it, so both engines reject the same value at the same
	// nesting depth. idt advances at every level but only feeds log
	// indentation (and marks the root by being zero on entry).
	if targetType.SszTypeFlags&ssztypes.SszTypeFlagRecursionMember != 0 && depth.idt > 0 {
		depth.loop++
		if depth.loop > ctx.maxLoop {
			return sszutils.ErrMaxDepthExceededFn(ctx.maxDepth)
		}
	}
	depth.idt++

	if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && targetType.SszType != ssztypes.SszOptionalType && targetType.SszType != ssztypes.SszOptionalListType {
		// target is a pointer type, resolve type & value to actual value type
		if targetValue.IsNil() {
			// create new instance of target type for null pointers
			newValue := reflect.New(targetType.Type.Elem())
			targetValue.Set(newValue)
		}
		targetValue = targetValue.Elem()
	}

	if ctx.verbose {
		ctx.logCb("%stype: %s\t kind: %v\n", strings.Repeat(" ", int(depth.idt)*2), targetType.Type.Name(), targetType.Kind)
	}

	// Try DynamicView methods first - they take precedence over all other methods.
	// This supports fork-dependent SSZ schemas where generated code handles
	// different view types. If the method returns nil, fall through to
	// other unmarshaling methods.
	isView := targetType.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if isView {
		// Under no-delegation the view schema is decoded by reflection instead of
		// the type's own generated view methods; skip the delegation but stay in
		// the isView branch so the reflection walk takes over. A custom type
		// has no structure to walk and always delegates.
		delegate := !ctx.noDelegation || targetType.SszType == ssztypes.SszCustomType
		useViewDecoder := delegate && targetType.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewDecoder != 0
		useViewUnmarshaler := delegate && targetType.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewUnmarshaler != 0

		// Prefer decoder for stream-based decoders, unmarshaler for buffer-based
		if useViewDecoder {
			if !decoder.Seekable() || !useViewUnmarshaler {
				if dec, ok := targetValue.Addr().Interface().(sszutils.DynamicViewDecoder); ok {
					if decodeFn := dec.UnmarshalSSZDecoderView(*targetType.CodegenInfo); decodeFn != nil {
						return decodeFn(ctx.ds, decoder)
					}
				}
			}
		}

		if useViewUnmarshaler {
			if unmarshaler, ok := targetValue.Addr().Interface().(sszutils.DynamicViewUnmarshaler); ok {
				if unmarshalFn := unmarshaler.UnmarshalSSZDynView(*targetType.CodegenInfo); unmarshalFn != nil {
					buf, err := delegationBuffer(targetType, decoder)
					if err != nil {
						return err
					}
					return unmarshalFn(ctx.ds, buf)
				}
			}
		}
	} else if targetType.SszCompatFlags != 0 || targetType.SszType == ssztypes.SszCustomType {
		// Fast path: skip compat interface checks for types that don't implement any
		hasDynamicSpec := targetType.SszTypeFlags&(ssztypes.SszTypeFlagHasDynamicSize|ssztypes.SszTypeFlagHasDynamicMax) != 0
		isFastsszUnmarshaler := targetType.SszCompatFlags&ssztypes.SszCompatFlagFastsszUnmarshaler != 0
		useDynamicUnmarshal := targetType.SszCompatFlags&ssztypes.SszCompatFlagDynamicUnmarshaler != 0
		useDynamicDecoder := targetType.SszCompatFlags&ssztypes.SszCompatFlagDynamicDecoder != 0
		useFastSsz := !ctx.noFastSsz && isFastsszUnmarshaler && !hasDynamicSpec
		if !useFastSsz && targetType.SszType == ssztypes.SszCustomType {
			// A custom type always delegates, to a static unmarshaler its
			// flags still carry: one that baked a value the spec resolves
			// differently is left out of them.
			useFastSsz = isFastsszUnmarshaler
		}
		// Custom types prefer their spec-aware dynssz methods over fastssz whenever
		// a dynssz implementation exists, since fastssz bakes in preset values.
		if targetType.SszType == ssztypes.SszCustomType && (useDynamicUnmarshal || useDynamicDecoder) {
			useFastSsz = false
		}
		if ctx.noDelegation && targetType.SszType != ssztypes.SszCustomType {
			useDynamicUnmarshal = false
			useDynamicDecoder = false
		}
		if useFastSsz && (!useDynamicDecoder || staticFromStream(targetType, decoder)) {
			if unmarshaller, ok := getPtr(targetValue).Interface().(sszutils.FastsszUnmarshaler); ok {
				sszBuf, err := delegationBuffer(targetType, decoder)
				if err != nil {
					return err
				}
				return unmarshaller.UnmarshalSSZ(sszBuf)
			}
		}

		if useDynamicDecoder {
			if !decoder.Seekable() || !useDynamicUnmarshal {
				// prefer dynamic unmarshaller for seekable decoders (buffer based)
				if sszDecoder, ok := getPtr(targetValue).Interface().(sszutils.DynamicDecoder); ok {
					return sszDecoder.UnmarshalSSZDecoder(ctx.ds, decoder)
				}
			}
		}

		if useDynamicUnmarshal {
			if unmarshaller, ok := getPtr(targetValue).Interface().(sszutils.DynamicUnmarshaler); ok {
				sszBuf, err := delegationBuffer(targetType, decoder)
				if err != nil {
					return err
				}
				return unmarshaller.UnmarshalSSZDyn(ctx.ds, sszBuf)
			}
		}
	}

	var err error
	switch targetType.SszType {
	// complex types
	case ssztypes.SszTypeWrapperType:
		err = ctx.unmarshalTypeWrapper(targetType, targetValue, decoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		err = ctx.unmarshalContainer(targetType, targetValue, decoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszVectorType, ssztypes.SszBitvectorType, ssztypes.SszUint128Type, ssztypes.SszUint256Type:
		if targetType.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			err = ctx.unmarshalDynamicVector(targetType, targetValue, decoder, depth)
		} else {
			err = ctx.unmarshalVector(targetType, targetValue, decoder, depth)
		}
		if err != nil {
			return err
		}
	case ssztypes.SszListType, ssztypes.SszProgressiveListType:
		if targetType.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			err = ctx.unmarshalDynamicList(targetType, targetValue, decoder, depth)
		} else {
			err = ctx.unmarshalList(targetType, targetValue, decoder, depth)
		}
		if err != nil {
			return err
		}
	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType:
		err = ctx.unmarshalBitlist(targetType, targetValue, decoder)
		if err != nil {
			return err
		}
	case ssztypes.SszCompatibleUnionType:
		err = ctx.unmarshalCompatibleUnion(targetType, targetValue, decoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszUnionType:
		err = ctx.unmarshalUnion(targetType, targetValue, decoder, depth)
		if err != nil {
			return err
		}

	// primitive types
	case ssztypes.SszBoolType:
		var boolVal bool
		boolVal, err = decoder.DecodeBool()
		if err != nil {
			return err
		}
		targetValue.SetBool(boolVal)
	case ssztypes.SszUint8Type:
		var u8Val uint8
		u8Val, err = decoder.DecodeUint8()
		if err != nil {
			return err
		}
		targetValue.SetUint(uint64(u8Val))
	case ssztypes.SszUint16Type:
		var u16Val uint16
		u16Val, err = decoder.DecodeUint16()
		if err != nil {
			return err
		}
		targetValue.SetUint(uint64(u16Val))
	case ssztypes.SszUint32Type:
		var u32Val uint32
		u32Val, err = decoder.DecodeUint32()
		if err != nil {
			return err
		}
		targetValue.SetUint(uint64(u32Val))
	case ssztypes.SszUint64Type:
		var u64Val uint64
		u64Val, err = decoder.DecodeUint64()
		if err != nil {
			return err
		}

		if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0 {
			// UTC keeps decoded values comparable across engines: the generated
			// decoders also normalize to UTC, and time.Time equality includes
			// the Location.
			timeVal := time.Unix(int64(u64Val), 0).UTC()
			targetValue.Set(reflect.ValueOf(timeVal))
		} else {
			targetValue.SetUint(u64Val)
		}

	// extended types
	case ssztypes.SszInt8Type:
		var i8Val uint8
		i8Val, err = decoder.DecodeUint8()
		if err != nil {
			return err
		}
		targetValue.SetInt(int64(i8Val))
	case ssztypes.SszInt16Type:
		var i16Val uint16
		i16Val, err = decoder.DecodeUint16()
		if err != nil {
			return err
		}
		targetValue.SetInt(int64(i16Val))
	case ssztypes.SszInt32Type:
		var i32Val uint32
		i32Val, err = decoder.DecodeUint32()
		if err != nil {
			return err
		}
		targetValue.SetInt(int64(i32Val))
	case ssztypes.SszInt64Type:
		var i64Val uint64
		i64Val, err = decoder.DecodeUint64()
		if err != nil {
			return err
		}
		targetValue.SetInt(int64(i64Val))
	case ssztypes.SszFloat32Type:
		var f32Val uint32
		f32Val, err = decoder.DecodeUint32()
		if err != nil {
			return err
		}
		// Set the float32 bits directly; SetFloat(float64(...)) would normalize a
		// signaling NaN's payload. Convert preserves the exact bits, matching codegen.
		targetValue.Set(reflect.ValueOf(math.Float32frombits(f32Val)).Convert(targetValue.Type()))
	case ssztypes.SszFloat64Type:
		var f64Val uint64
		f64Val, err = decoder.DecodeUint64()
		if err != nil {
			return err
		}
		targetValue.SetFloat(math.Float64frombits(f64Val))
	case ssztypes.SszOptionalListType:
		err = ctx.unmarshalOptionalList(targetType, targetValue, decoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszOptionalType:
		err = ctx.unmarshalOptional(targetType, targetValue, decoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszBigIntType:
		err = ctx.unmarshalBigInt(targetType, targetValue, decoder, depth)
		if err != nil {
			return err
		}
	default:
		return unservedTypeError(targetType, opUnmarshal)
	}

	return nil
}

// delegationBuffer materialises the region a buffer-based delegate needs.
//
// Delegates (fastssz, DynamicUnmarshaler, view unmarshalers) take a []byte, so
// unlike the streaming interfaces they cannot consume an open region
// incrementally. A fixed-size type is read at its exact size, which may be zero
// (a shell whose methods emit no bytes); a variable-size type consumes the
// region to its end, which for an open region means reading to EOF. That gives
// up streaming for this subtree only — the enclosing decode stays incremental —
// and is bounded by the decoder's maximum stream size.
func delegationBuffer(targetType *ssztypes.TypeDescriptor, decoder sszutils.Decoder) ([]byte, error) {
	if targetType.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		typeSize := targetType.Size
		if typeSize > math.MaxInt {
			return nil, sszutils.ErrPlatformOverflowWidthFn("type size", uint64(targetType.Size))
		}
		return decoder.DecodeBytesBuf(int(typeSize))
	}
	if !decoder.LengthKnown() {
		return decoder.DecodeRemaining(-1)
	}
	return decoder.DecodeBytesBuf(decoder.GetLength())
}

// unmarshalTypeWrapper unmarshals a TypeWrapper by extracting the wrapped data and unmarshaling it as the wrapped type.
//
// Parameters:
//   - targetType: The TypeDescriptor containing wrapper field metadata
//   - targetValue: The reflect.Value of the wrapper to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails or data is malformed
//
// The function validates that the Data field is present and unmarshals the wrapped value using its type descriptor.
func (ctx *ReflectionCtx) unmarshalTypeWrapper(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	if ctx.verbose {
		ctx.logCb("%sunmarshalTypeWrapper: %s\n", strings.Repeat(" ", int(depth.idt)*2), targetType.Type.Name())
	}

	// Get the wrapped value field from the TypeWrapper
	dataField := targetValue.Field(int(targetType.WrapperFieldIndex))

	// Unmarshal the wrapped value using its type descriptor
	err := ctx.unmarshalType(targetType.ElemDesc, dataField, decoder, depth)
	if err != nil {
		return err
	}

	return nil
}

// unmarshalContainer decodes SSZ-encoded container data.
//
// This function implements the SSZ specification for container decoding, which requires:
//   - Fixed-size fields appear first in the encoding
//   - Variable-size fields are referenced by 4-byte offsets in the fixed section
//   - Variable-size field data appears after all fixed fields
//
// The function uses the pre-computed TypeDescriptor to efficiently navigate the container's
// layout without repeated reflection calls.
//
// Parameters:
//   - targetType: The TypeDescriptor containing container field metadata
//   - targetValue: The reflect.Value of the container to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails or data is malformed
//
// The function validates offset integrity to ensure variable fields don't overlap
// and that all data is consumed correctly.
func (ctx *ReflectionCtx) unmarshalContainer(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	// Fast path: containers with no dynamic fields (e.g. Validator)
	if len(targetType.ContainerDesc.DynFields) == 0 {
		sszSize := int64(decoder.GetLength())
		if sszSize < targetType.Len {
			return sszutils.ErrFixedFieldsEOFFn(sszSize, targetType.Len)
		}

		fields := targetType.ContainerDesc.Fields
		for i := 0; i < len(fields); i++ {
			field := &fields[i]
			fieldSize := int(field.Type.Size)
			expectedPos := decoder.GetPosition() + fieldSize

			fieldValue := targetValue.Field(int(field.FieldIndex))
			if err := ctx.unmarshalType(field.Type, fieldValue, decoder, depth); err != nil {
				return sszutils.ErrorWithPath(err, field.Name)
			}

			if decoder.GetPosition() != expectedPos {
				return sszutils.ErrFieldNotConsumedFn(decoder.GetPosition(), expectedPos)
			}
		}
		return nil
	}

	canSeek := decoder.Seekable()

	var dynamicOffsets []uint32
	var startPos int

	if canSeek {
		startPos = decoder.GetPosition()
	} else {
		dynamicOffsets = sszutils.GetOffsetSlice(len(targetType.ContainerDesc.DynFields))
		defer sszutils.PutOffsetSlice(dynamicOffsets)
	}
	// In an open region the container's end is only discovered at EOF, so the
	// trailing dynamic field inherits the open region and the fail-fast size
	// check is skipped; a short input surfaces as ErrUnexpectedEOF when the
	// fixed section is read.
	lengthKnown := decoder.LengthKnown()
	sszSize := int64(decoder.GetLength())
	if lengthKnown && sszSize < targetType.Len {
		return sszutils.ErrFixedFieldsEOFFn(sszSize, targetType.Len)
	}

	dynIdx := 0
	fields := targetType.ContainerDesc.Fields
	for i := 0; i < len(fields); i++ {
		field := &fields[i]

		fieldSize := int(field.Type.Size)
		// Branch on the dynamic flag rather than Size > 0 so a zero-size static
		// field (e.g. an empty vector) is read inline and not mistaken for a
		// dynamic field with an offset, keeping the offset accounting aligned with
		// DynFields.
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			// static size field
			// fmt.Printf("%sfield %d:\t static [%v:%v] %v\t %v\n", strings.Repeat(" ", int(depth.idt)*2+1), i, offset, offset+fieldSize, fieldSize, field.Name)
			expectedPos := decoder.GetPosition() + fieldSize

			// Use FieldIndex to access the runtime struct's field, which may differ
			// from the schema field index when using view descriptors.
			fieldValue := targetValue.Field(int(field.FieldIndex))
			err := ctx.unmarshalType(field.Type, fieldValue, decoder, depth)
			if err != nil {
				return sszutils.ErrorWithPath(err, field.Name)
			}

			if decoder.GetPosition() != expectedPos {
				return sszutils.ErrFieldNotConsumedFn(decoder.GetPosition(), expectedPos)
			}
		} else {
			// dynamic size field
			// get the 4 byte offset where the fields ssz range starts

			// fmt.Printf("%sfield %d:\t offset [%v:%v] %v\t %v \t %v\n", strings.Repeat(" ", int(depth.idt)*2+1), i, offset, offset+fieldSize, fieldSize, field.Name, fieldOffset)

			if canSeek {
				decoder.SkipBytes(4)
			} else {
				fieldOffset, err := decoder.DecodeOffset()
				if err != nil {
					return sszutils.ErrorWithPathf(err, "%s:o", field.Name)
				}

				// store dynamic field offset for later
				dynamicOffsets[dynIdx] = fieldOffset
				dynIdx++
			}
		}
	}

	// finished parsing the static size fields, process dynamic fields
	dynamicFieldCount := len(targetType.ContainerDesc.DynFields)

	if dynamicFieldCount > 0 {
		var dynOffset uint32
		if canSeek {
			dynOffset = decoder.DecodeOffsetAt(startPos + int(targetType.ContainerDesc.DynFields[0].HeaderOffset))
		} else {
			dynOffset = dynamicOffsets[0]
		}

		if int64(dynOffset) != targetType.Len { // check first dynamic field offset
			return sszutils.ErrorWithPathf(
				sszutils.ErrFirstOffsetMismatchFn(dynOffset, targetType.Len),
				"%s:o", targetType.ContainerDesc.DynFields[0].Field.Name,
			)
		}

		for i, field := range targetType.ContainerDesc.DynFields {
			startOffset := int64(dynOffset)

			// The trailing dynamic field runs to the end of the container, so in
			// an open region it is the one field whose extent is unknown.
			isTrailing := i == dynamicFieldCount-1
			openField := isTrailing && !lengthKnown

			var endOffset int64
			if !isTrailing {
				if canSeek {
					dynOffset = decoder.DecodeOffsetAt(startPos + int(targetType.ContainerDesc.DynFields[i+1].HeaderOffset))
				} else {
					dynOffset = dynamicOffsets[i+1]
				}

				endOffset = int64(dynOffset)
			} else {
				endOffset = sszSize
			}

			// check offset integrity (not before previous field offset & not after range end)
			// In an open region sszSize is the remaining allowance, so this still
			// bounds an absurd offset, just less tightly than a known length would.
			if endOffset > sszSize || endOffset < startOffset {
				return sszutils.ErrorWithPathf(
					sszutils.ErrElementOffsetOutOfRangeFn(endOffset, startOffset, sszSize),
					"%s:o", field.Field.Name,
				)
			}

			// fmt.Printf("%sfield %d:\t dynamic [%v:%v]\t %v\n", strings.Repeat(" ", int(depth.idt)*2+1), field.Index[0], startOffset, endOffset, field.Name)

			if openField {
				decoder.PushOpenLimit()
			} else {
				decoder.PushLimit(int(endOffset - startOffset))
			}

			fieldDescriptor := field.Field
			// Use FieldIndex to access the runtime struct's field, which may differ
			// from the schema field index when using view descriptors.
			fieldValue := targetValue.Field(int(fieldDescriptor.FieldIndex))
			err := ctx.unmarshalType(fieldDescriptor.Type, fieldValue, decoder, depth)
			if err != nil {
				// Pop the limit before returning so a failed field cannot leave
				// the decoder clamped to its stale region (observable when a
				// caller reuses the decoder via UnmarshalSSZDecoder).
				decoder.PopLimit()
				return sszutils.ErrorWithPath(err, fieldDescriptor.Name)
			}
			if openField {
				// The end is only knowable by probing the reader.
				if err := decoder.FinishRegion(); err != nil {
					return sszutils.ErrorWithPath(err, fieldDescriptor.Name)
				}
			} else if consumedDiff := decoder.PopLimit(); consumedDiff != 0 {
				return sszutils.ErrTrailingDataFn(consumedDiff)
			}
		}
	}

	return nil
}

// reusePointerElem returns the pointer to decode a slice element into, keeping
// the one already in the slot so decoding fills the object the caller put there
// rather than replacing it. Only an empty slot is allocated. Pointer struct
// fields work the same way in both engines, and so does the generated code for
// elements.
func reusePointerElem(slot reflect.Value, elemType reflect.Type) reflect.Value {
	if slot.IsNil() {
		slot.Set(reflect.New(elemType))
	}

	return slot
}

// expandSliceValue prepares a slice of the decoded length, keeping what the
// target already holds wherever it fits: its backing array, and with it any
// element the caller populated. A pointer element is then decoded into rather
// than replaced, which is what the generated code does through
// sszutils.ExpandSlice, and what decoding into a value you own generally means
// in Go.
//
// Elements past the decoded length are dropped, and any slot newly exposed by
// growing within capacity is zeroed so no earlier value shows through.
func expandSliceValue(target reflect.Value, sliceType reflect.Type, size int) reflect.Value {
	if size < 0 || target.Kind() != reflect.Slice {
		return reflect.MakeSlice(sliceType, max(size, 0), max(size, 0))
	}

	if target.Len() >= size {
		out := target.Slice(0, size)
		if out.IsNil() {
			// A nil target decoding to length zero: an empty list decodes to an
			// empty slice, not to nil.
			return reflect.MakeSlice(sliceType, 0, 0)
		}

		return out
	}

	if target.Cap() >= size {
		grown := target.Slice(0, size)
		for i := target.Len(); i < size; i++ {
			grown.Index(i).SetZero()
		}

		return grown
	}

	return reflect.MakeSlice(sliceType, size, size)
}

// unmarshalVector decodes SSZ-encoded vector data.
//
// Vectors in SSZ are encoded as fixed-size sequences. Since the vector length is known
// from the type, the function can calculate each element's size by dividing the total
// SSZ data length by the vector length.
//
// Parameters:
//   - targetType: The TypeDescriptor containing vector metadata
//   - targetValue: The reflect.Value of the vector to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails
//
// Special handling:
//   - Byte arrays use unsafe.Slice for efficient bulk copying without allocation
//   - Pointer elements are automatically initialized
//   - Each element must consume exactly itemSize bytes
func (ctx *ReflectionCtx) unmarshalVector(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	vecLen := targetType.Len
	if vecLen > math.MaxInt {
		return sszutils.ErrPlatformOverflowWidthFn("vector length", uint64(targetType.Len))
	}

	fieldType := targetType.ElemDesc
	arrLen := int(vecLen)

	var newValue reflect.Value
	var byteSlice []byte
	switch targetType.Kind {
	case reflect.Slice:
		// A vector's length comes from the type, so the slice is sized before
		// any input is read: refuse one the region cannot hold instead of
		// reserving it. An open region declares no extent to compare against.
		// Arrays are allocated with the value holding them, so this is the
		// only branch that reserves anything.
		if size := targetType.Size; decoder.LengthKnown() && int64(decoder.GetLength()) < size {
			return sszutils.ErrUnexpectedEOF
		}

		// For pointer types (e.g. a *NamedSlice root), unmarshalType already
		// dereferenced targetValue, so create the underlying slice type.
		sliceT := targetType.Type
		if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			sliceT = sliceT.Elem()
		}
		// A byte slice is decoded as a plain []byte and set at the end: a
		// reflect.Value of it would put the slice header on the heap.
		if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 && targetType.ElemDesc.Type.Kind() == reflect.Uint8 {
			byteSlice = make([]byte, arrLen)
		} else {
			newValue = expandSliceValue(targetValue, sliceT, arrLen)
		}
	case reflect.Array:
		newValue = targetValue
	default:
		// For pointer types (e.g., *string), unmarshalType already dereferenced
		// targetValue, so create the underlying type instead.
		t := targetType.Type
		if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			t = t.Elem()
		}
		newValue = reflect.New(t).Elem()
	}

	if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		// shortcut for performance: use copy on []byte arrays

		if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
			buf, err := decoder.DecodeBytesBuf(arrLen)
			if err != nil {
				return err
			}
			newValue.SetString(string(buf))
		} else {
			var buf []byte
			if targetType.Kind == reflect.Array {
				// Use unsafe to avoid reflect.Value.Slice allocation
				ptr := unsafe.Pointer(newValue.UnsafeAddr())
				buf = unsafe.Slice((*byte)(ptr), arrLen)
			} else {
				buf = byteSlice
			}

			_, err := decoder.DecodeBytes(buf)
			if err != nil {
				return err
			}

			// Only bit-aligned bitvectors (BitSize not a multiple of 8) have padding
			// bits in the last byte that must be zero. Byte-aligned bitvectors have no
			// padding bits, so the check is skipped to avoid misinterpreting data bits.
			if targetType.BitSize > 0 && targetType.BitSize%8 != 0 {
				paddingMask := uint8((uint16(0xff) << (targetType.BitSize % 8)) & 0xff)
				paddingBits := buf[arrLen-1] & paddingMask
				if paddingBits != 0 {
					return sszutils.ErrBitvectorPaddingFn()
				}
			}
		}
	} else {
		if err := ctx.unmarshalFixedElements(fieldType, newValue, arrLen, decoder, depth); err != nil {
			return err
		}
		// A bit-sized bitvector stored element-wise has its padding bits in
		// the last element.
		if targetType.BitSize > 0 && targetType.BitSize%8 != 0 && arrLen > 0 && bitvectorPaddingBits(targetType, newValue, arrLen) != 0 {
			return sszutils.ErrBitvectorPaddingFn()
		}
	}

	switch {
	case byteSlice != nil:
		targetValue.SetBytes(byteSlice)
	case targetType.Kind != reflect.Array:
		targetValue.Set(newValue)
	}

	return nil
}

// unmarshalDynamicVector decodes vectors with variable-size elements from SSZ format.
//
// For vectors with variable-size elements, SSZ uses an offset-based encoding:
//   - The given number of offsets are decoded first, 4 bytes each
//   - Element data appears after all offsets, in order
//
// Parameters:
//   - targetType: The TypeDescriptor with vector metadata
//   - targetValue: The reflect.Value where the vector will be stored
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if offsets are invalid or decoding fails
//
// The function validates that:
//   - Offsets are monotonically increasing
//   - No offset points outside the data bounds
//   - Each element consumes exactly the expected bytes
func (ctx *ReflectionCtx) unmarshalDynamicVector(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	// The offset table holds four bytes per element and its size is computed
	// in int below, so the length is bounded by what that product can hold.
	dynVecLen := targetType.Len
	if dynVecLen > int64(math.MaxInt)/4 {
		return sszutils.ErrPlatformOverflowWidthFn("dynamic vector length", uint64(targetType.Len))
	}

	vectorLen := int(dynVecLen)
	requiredOffsetBytes := vectorLen * 4
	canSeek := decoder.Seekable()

	// check if there's enough data for all offsets
	lengthKnown := decoder.LengthKnown()
	sszLen := decoder.GetLength()
	if lengthKnown && sszLen < requiredOffsetBytes {
		return sszutils.ErrVectorOffsetsEOFFn(sszLen, requiredOffsetBytes)
	}

	var sliceOffsets []uint32
	var startPos int

	if canSeek {
		// skip offsets, read later
		startPos = decoder.GetPosition()
		decoder.SkipBytes(requiredOffsetBytes)
	} else {
		// The length is declared by the type, not witnessed by the input, so an
		// open region can declare far more offsets than it will deliver. Seed
		// from what has arrived and grow as the offsets are read, as the list
		// path does -- each one costs the sender four bytes.
		sliceOffsets = sszutils.GetOffsetSlice(sszutils.CredibleCount(decoder, vectorLen, 4))
		defer func() { sszutils.PutOffsetSlice(sliceOffsets) }()

		for i := 0; i < vectorLen; i++ {
			offset, err := decoder.DecodeOffset()
			if err != nil {
				return sszutils.ErrorWithPathf(err, "[%d:o]", i)
			}

			sliceOffsets = sszutils.GrowSlice(sliceOffsets, i+1, vectorLen)
			sliceOffsets[i] = offset
		}
	}

	fieldType := targetType.ElemDesc

	// fmt.Printf("new dynamic slice %v  %v\n", fieldType.Name(), sliceLen)
	fieldT := targetType.Type
	if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		fieldT = fieldT.Elem()
	}

	var offset uint32

	if canSeek {
		offset = decoder.DecodeOffsetAt(startPos)
	} else {
		offset = sliceOffsets[0]
	}

	if offset != uint32(vectorLen*4) {
		return sszutils.ErrFirstOffsetMismatchFn(offset, uint32(requiredOffsetBytes))
	}

	// A known region is backed by the caller's complete input and keeps the
	// exact-allocation path. For an open stream region the offset table proves
	// the element count but not that any element body exists, so reserve only a
	// byte-bounded prefix and grow as bodies are reached.
	var newValue reflect.Value
	switch {
	case targetType.Kind == reflect.Array:
		newValue = targetValue
	case lengthKnown:
		newValue = expandSliceValue(targetValue, fieldT, vectorLen)
	default:
		initialLen := dynamicListPreallocation(vectorLen, uint64(fieldT.Elem().Size()))
		newValue = expandSliceValue(targetValue, fieldT, initialLen)
	}

	// Pointer elements (except optionals, which decode in place) get a fresh
	// allocation per item; this is loop-invariant, so compute it once.
	allocPointerElems := fieldType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && fieldType.SszType != ssztypes.SszOptionalType

	// decode slice items
	for i := 0; i < vectorLen; i++ {
		if targetType.Kind != reflect.Array && i >= newValue.Len() {
			// Make the whole geometric chunk addressable so this branch is
			// taken only at chunk boundaries, as the list path does.
			chunkLen := min(vectorLen, max(i+1, newValue.Len()*2))
			grown := reflect.MakeSlice(fieldT, chunkLen, chunkLen)
			reflect.Copy(grown, newValue)
			newValue = grown
		}

		var itemVal reflect.Value
		if allocPointerElems {
			itemVal = reusePointerElem(newValue.Index(i), fieldType.Type.Elem())
		} else {
			// Non-pointer and optional-pointer elements decode in place via the
			// addressable slot so an absent optional can be set back to nil.
			itemVal = newValue.Index(i)
		}

		startOffset := offset

		// The trailing element runs to the end of the vector, so in an open
		// region it is the one element whose extent is unknown.
		isTrailing := i == vectorLen-1
		openElem := isTrailing && !lengthKnown

		// The trailing element ends at the region end, which can lie past the
		// 4-byte offset range when the last element is huge; its bound runs in
		// int64 so a region past 4GiB is not truncated.
		var elemEnd int64
		if !isTrailing {
			var endOffset uint32
			if canSeek {
				endOffset = decoder.DecodeOffsetAt(startPos + (i+1)*4)
			} else {
				endOffset = sliceOffsets[i+1]
			}
			offset = endOffset
			elemEnd = int64(endOffset)
		} else {
			elemEnd = int64(sszLen)
		}

		if elemEnd < int64(startOffset) || elemEnd > int64(sszLen) {
			return sszutils.ErrorWithPathf(
				sszutils.ErrElementOffsetOutOfRangeFn(elemEnd, startOffset, sszLen),
				"[%d:o]", i,
			)
		}

		if openElem {
			decoder.PushOpenLimit()
		} else {
			decoder.PushLimit(int(elemEnd - int64(startOffset)))
		}
		err := ctx.unmarshalType(fieldType, itemVal, decoder, depth)
		if err != nil {
			// Pop before returning so a failed element cannot leave the
			// decoder clamped to its stale region on reuse.
			decoder.PopLimit()
			return sszutils.ErrorWithPathf(err, "[%d]", i)
		}

		if openElem {
			if err := decoder.FinishRegion(); err != nil {
				return sszutils.ErrorWithPathf(err, "[%d]", i)
			}
		} else if consumedDiff := decoder.PopLimit(); consumedDiff != 0 {
			return sszutils.ErrorWithPathf(
				sszutils.ErrTrailingDataFn(consumedDiff),
				"[%d]", i,
			)
		}
	}

	targetValue.Set(newValue)

	return nil
}

// unmarshalFixedElements decodes a sequence of fixed-size elements into target slice/array positions.
// It handles both pointer and non-pointer element types.
func (ctx *ReflectionCtx) unmarshalFixedElements(fieldType *ssztypes.TypeDescriptor, newValue reflect.Value, count int, decoder sszutils.Decoder, depth reflectionDepth) error {
	fieldSize := fieldType.Size
	if fieldSize > math.MaxInt {
		return sszutils.ErrPlatformOverflowWidthFn("field size", uint64(fieldType.Size))
	}

	itemSize := int(fieldSize)
	if ptr := ctx.bulkElements(fieldType, newValue); ptr != nil && count > 0 {
		if fieldType.SszType == ssztypes.SszUint64Type {
			return sszutils.DecodeUint64Slice(decoder, unsafe.Slice((*uint64)(ptr), count))
		}
		_, err := decoder.DecodeBytes(unsafe.Slice((*byte)(ptr), count*itemSize))
		return err
	}

	// Optional-pointer elements decode in place via the addressable slot so an
	// absent optional can be set back to a nil pointer.
	isPointer := fieldType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && fieldType.SszType != ssztypes.SszOptionalType

	for i := 0; i < count; i++ {
		var itemVal reflect.Value
		if isPointer {
			itemVal = reusePointerElem(newValue.Index(i), fieldType.Type.Elem())
		} else {
			itemVal = newValue.Index(i)
		}

		expectedPos := decoder.GetPosition() + itemSize

		if err := ctx.unmarshalType(fieldType, itemVal, decoder, depth); err != nil {
			return sszutils.ErrorWithPathf(err, "[%d]", i)
		}

		if decoder.GetPosition() != expectedPos {
			return sszutils.ErrorWithPathf(
				sszutils.ErrStaticElementNotConsumedFn(decoder.GetPosition(), expectedPos),
				"[%d]", i,
			)
		}
	}

	return nil
}

// unmarshalList decodes SSZ-encoded list data.
//
// This function handles lists with fixed-size elements. The list length is determined by
// dividing the SSZ data length by the element size.
//
// Parameters:
//   - targetType: The TypeDescriptor containing list metadata
//   - targetValue: The reflect.Value where the list will be stored
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails or data length is invalid
//
// The function:
//   - Uses optimized copying for byte lists
//   - Validates that each element consumes exactly the expected bytes
func (ctx *ReflectionCtx) unmarshalList(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	fieldType := targetType.ElemDesc

	elemSize := fieldType.Size
	if elemSize > math.MaxInt {
		return sszutils.ErrPlatformOverflowWidthFn("field size", uint64(fieldType.Size))
	}
	itemSize := int(elemSize)

	// A list of fixed-size elements derives its length from the region length,
	// so an open region has to be consumed element by element until EOF.
	if !decoder.LengthKnown() {
		return ctx.unmarshalListUntilEOF(targetType, targetValue, decoder, itemSize, depth)
	}

	sszLen := decoder.GetLength()

	// Calculate slice length once
	sliceLen := sszLen / itemSize
	if sszLen%itemSize != 0 {
		return sszutils.ErrListNotAlignedFn(sszLen, itemSize)
	}

	if targetType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 && uint64(sliceLen) > targetType.Limit {
		return sszutils.ErrListLengthFn(sliceLen, targetType.Limit)
	}

	// slice with static size items
	// fmt.Printf("new slice %v  %v\n", fieldType.Name(), sliceLen)

	fieldT := targetType.Type
	if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		fieldT = fieldT.Elem()
	}

	// A byte slice is decoded as a plain []byte and set once: a reflect.Value
	// of it would put the slice header on the heap.
	if targetType.Kind == reflect.Slice && targetType.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 && fieldType.Type.Kind() == reflect.Uint8 {
		byteSlice := make([]byte, sliceLen)
		if sliceLen > 0 {
			if _, err := decoder.DecodeBytes(byteSlice); err != nil {
				return err
			}
		}
		targetValue.SetBytes(byteSlice)
		return nil
	}

	var newValue reflect.Value
	if targetType.Kind == reflect.Slice {
		newValue = expandSliceValue(targetValue, fieldT, sliceLen)
	} else {
		newValue = reflect.New(fieldT).Elem()
	}

	switch {
	case sliceLen == 0:
		// do nothing
	case targetType.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0:
		buf, err := decoder.DecodeBytesBuf(sliceLen)
		if err != nil {
			return err
		}
		newValue.SetString(string(buf))
	case targetType.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0:
		// shortcut for performance: use copy on []byte arrays
		_, err := decoder.DecodeBytes(newValue.Bytes())
		if err != nil {
			return err
		}
	default:
		// decode list items
		if err := ctx.unmarshalFixedElements(fieldType, newValue, sliceLen, decoder, depth); err != nil {
			return err
		}
	}

	targetValue.Set(newValue)

	return nil
}

// unmarshalListUntilEOF decodes a list of fixed-size elements whose count is not
// derivable up front because the enclosing region is open.
//
// The bounded path computes the element count as regionLength/itemSize. Here the
// region ends at EOF, so elements are consumed one at a time until the input is
// exhausted. itemSize is guaranteed positive by the caller, without which the
// loop could never make progress. The ssz-max limit is enforced per element rather than once up
// front, which also means a hostile input cannot drive an allocation larger than
// the data actually delivered. A trailing partial element surfaces as
// ErrUnexpectedEOF instead of ErrListNotAligned.
func (ctx *ReflectionCtx) unmarshalListUntilEOF(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, itemSize int, depth reflectionDepth) error {
	fieldType := targetType.ElemDesc

	maxItems := -1
	if targetType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 {
		// A limit above the platform integer range caps to MaxInt: the cap only
		// bounds reads and allocations, which cannot reach that magnitude, while
		// the limit itself keeps its full uint64 range.
		maxItems = sszutils.CapToInt(targetType.Limit)
	}

	fieldT := targetType.Type
	if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		fieldT = fieldT.Elem()
	}

	// Only an open region lacks a declared element count. A bounded region has
	// one from its length, so the alignment and ssz-max checks still apply --
	// they allocate nothing and reject a malformed declaration immediately.
	// The count still cannot be trusted as an allocation size, since a declared
	// extent is not evidence that the bytes arrived.
	declared := -1
	if !decoder.RegionOpen() {
		sszLen := decoder.GetLength()
		if sszLen%itemSize != 0 {
			return sszutils.ErrListNotAlignedFn(sszLen, itemSize)
		}
		declared = sszLen / itemSize
		if maxItems >= 0 && declared > maxItems {
			return sszutils.ErrListLengthFn(declared, targetType.Limit)
		}
	}

	// Byte lists and strings are a single bulk read to EOF, capped by ssz-max.
	isByteList := targetType.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 && fieldType.Type.Kind() == reflect.Uint8
	isString := targetType.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0
	if isByteList || isString {
		// maxItems is passed as the read cap, so an over-long payload fails
		// inside DecodeRemaining before it is allocated; no post-check needed.
		buf, err := decoder.DecodeRemaining(maxItems)
		if err != nil {
			// Only the read cap maps to an ssz-max violation. The stream
			// allowance can fire on the same call for a payload well inside the
			// list limit, and reporting that as a list-length violation names a
			// length the input never declared.
			if maxItems >= 0 && errors.Is(err, sszutils.ErrPayloadTooLarge) {
				return sszutils.ErrListLengthFn(maxItems+1, targetType.Limit)
			}
			return err
		}
		if isString {
			targetValue.SetString(string(buf))
		} else {
			targetValue.Set(reflect.ValueOf(buf).Convert(fieldT))
		}
		return nil
	}

	// The slice is kept at full length and grown geometrically, so elements
	// decode in place through newValue.Index(count). Appending a freshly
	// allocated element instead would cost an allocation per item, which for a
	// large trailing list is worse than the buffering this path exists to avoid.
	// Seed from the bytes that have arrived rather than from the declaration.
	initialLen := decoder.Available() / itemSize
	if declared >= 0 {
		initialLen = sszutils.CredibleCount(decoder, declared, itemSize)
	}
	if maxItems >= 0 && maxItems < initialLen {
		initialLen = maxItems
	}
	newValue := reflect.MakeSlice(fieldT, initialLen, initialLen)

	count := 0
	for {
		more, err := decoder.More()
		if err != nil {
			return err
		}
		if !more {
			break
		}
		if maxItems >= 0 && count >= maxItems {
			return sszutils.ErrListLengthFn(count+1, targetType.Limit)
		}

		if count == newValue.Len() {
			// max() rather than a floor: it keeps the growth strictly ahead of
			// count, so the loop always has room for the element it is about to
			// decode no matter how small the slice started.
			newLen := max(newValue.Len()*2, count+1)
			// More() may have reached EOF, which makes the region length exact.
			// Once that happens the remaining element count is known, so the
			// slice can be sized to fit rather than doubled past it.
			if decoder.LengthKnown() {
				if exact := count + decoder.GetLength()/itemSize; exact >= count+1 {
					newLen = exact
				}
			}
			if maxItems >= 0 && newLen > maxItems {
				newLen = maxItems
			}
			grown := reflect.MakeSlice(fieldT, newLen, newLen)
			reflect.Copy(grown, newValue)
			newValue = grown
		}

		// Addressable slot of the element type: unmarshalType allocates through
		// it for pointer elements and writes in place otherwise.
		itemVal := newValue.Index(count)

		expectedPos := decoder.GetPosition() + itemSize
		if err := ctx.unmarshalType(fieldType, itemVal, decoder, depth); err != nil {
			return sszutils.ErrorWithPathf(err, "[%d]", count)
		}
		if decoder.GetPosition() != expectedPos {
			return sszutils.ErrorWithPathf(
				sszutils.ErrStaticElementNotConsumedFn(decoder.GetPosition(), expectedPos),
				"[%d]", count,
			)
		}

		count++
	}

	targetValue.Set(newValue.Slice(0, count))
	return nil
}

// dynamicListPreallocation mirrors the 64 KiB policy used by
// sszutils.PreallocateDecodeSlice. It is local because reflection has only a
// runtime element size, while the generated-code helper obtains sizeof(T)
// through its generic type parameter.
func dynamicListPreallocation(count int, elemSize uint64) int {
	if count <= 0 {
		return 0
	}
	if elemSize == 0 {
		return count
	}
	maxCount := uint64(64<<10) / elemSize
	return min(count, max(1, int(maxCount)))
}

// unmarshalDynamicList decodes lists with variable-size elements from SSZ format.
//
// For lists with variable-size elements, SSZ uses an offset-based encoding:
//   - The first 4 bytes contain the offset to the first element's data
//   - The number of elements is derived by dividing this offset by 4
//   - Each subsequent 4-byte value is an offset to the next element
//   - Element data appears after all offsets, in order
//
// Parameters:
//   - targetType: The TypeDescriptor with list metadata
//   - targetValue: The reflect.Value where the list will be stored
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if offsets are invalid or decoding fails
//
// The function validates that:
//   - Offsets are monotonically increasing
//   - No offset points outside the data bounds
//   - Each element consumes exactly the expected bytes
func (ctx *ReflectionCtx) unmarshalDynamicList(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	// Emptiness is a semantic discriminator here, not just validation, so in an
	// open region it has to be answered by probing the reader rather than by
	// comparing against a region length.
	lengthKnown := decoder.LengthKnown()
	sszLen := decoder.GetLength()
	isEmpty := sszLen == 0
	if !lengthKnown {
		more, err := decoder.More()
		if err != nil {
			return err
		}
		isEmpty = !more
		// More() may have discovered EOF, which collapses the region to a known
		// length; re-read so the offset bounds below use the exact value.
		lengthKnown = decoder.LengthKnown()
		sszLen = decoder.GetLength()
	}
	if isEmpty {
		// Empty list: set a non-nil empty slice for consistency with
		// unmarshalList (static-element lists), so empty dynamic-element
		// lists round-trip as [] rather than nil.
		if targetType.Kind == reflect.Slice {
			fieldT := targetType.Type
			if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
				fieldT = fieldT.Elem()
			}
			targetValue.Set(reflect.MakeSlice(fieldT, 0, 0))
		}
		return nil
	}

	// need at least 4 bytes to read the first offset
	if lengthKnown && sszLen < 4 {
		return sszutils.ErrListOffsetsEOFFn(sszLen, 4)
	}

	// derive number of items from first item offset
	canSeek := decoder.Seekable()

	firstOffset, err := decoder.DecodeOffset()
	if err != nil {
		return err
	}
	sliceLen := int(firstOffset / 4)

	// The first offset points to the start of the first element's data, so for a
	// well-formed list it must be the size of the offset table: a non-zero
	// multiple of 4 lying within the region. (sszLen is >= 4 here, so the region
	// is always non-empty.) A zero, misaligned, or out-of-range first offset
	// leaves a gap or unconsumable trailing bytes and is malformed; reject it to
	// match the codegen path and to avoid indexing an empty offset slice in the
	// non-seekable branch below (sliceLen == 0).
	if firstOffset == 0 || firstOffset%4 != 0 || int64(firstOffset) > int64(sszLen) {
		return sszutils.ErrInvalidListStartOffsetFn(firstOffset, sszLen)
	}

	// firstOffset is a multiple of 4 within bounds, so it equals the offset table
	// size and the full table is present.
	requiredOffsetBytes := sliceLen * 4

	if targetType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 && uint64(sliceLen) > targetType.Limit {
		return sszutils.ErrListLengthFn(sliceLen, targetType.Limit)
	}

	// The offset table declares the element count, but only the region can prove
	// the bodies exist. Each body costs at least the element's fixed section, so
	// a count the remaining bytes cannot cover is malformed -- and would
	// otherwise size an allocation of count * sizeof(GoElem) that the decode of
	// element 0 then fails, turning a compact table into a large allocation. A
	// zero minimum (a list or union element, which may legitimately be empty)
	// carries no such bound; there the table's own four bytes per element is the
	// only cost, which is the SSZ-inherent one.
	if minElemSize := int(targetType.ElemDesc.MinSize); lengthKnown && minElemSize > 0 {
		if available := sszLen - int(firstOffset); sliceLen > available/minElemSize {
			return sszutils.ErrListRegionTooSmallFn(sliceLen, minElemSize, available)
		}
	}

	// read all item offsets
	var sliceOffsets []uint32
	var startPos int

	if canSeek {
		startPos = decoder.GetPosition() - 4
		decoder.SkipBytes(requiredOffsetBytes - 4)
	} else {
		// sliceLen is derived from the first offset, so it is declared by the
		// input rather than witnessed by it. Allocating the whole table up front
		// would let a peer turn a handful of bytes into an arbitrary allocation,
		// so seed from what has actually arrived and grow as the offsets are
		// read -- each one costs the peer four bytes.
		sliceOffsets = sszutils.GetOffsetSlice(sszutils.CredibleCount(decoder, sliceLen, 4))
		defer func() { sszutils.PutOffsetSlice(sliceOffsets) }()

		sliceOffsets = sszutils.GrowSlice(sliceOffsets, 1, sliceLen)
		sliceOffsets[0] = firstOffset
		for i := 1; i < sliceLen; i++ {
			offset, err := decoder.DecodeOffset()
			if err != nil {
				return sszutils.ErrorWithPathf(err, "[%d:o]", i)
			}
			sliceOffsets = sszutils.GrowSlice(sliceOffsets, i+1, sliceLen)
			sliceOffsets[i] = offset
		}
	}

	fieldType := targetType.ElemDesc

	// fmt.Printf("new dynamic slice %v  %v\n", fieldType.Name(), sliceLen)
	fieldT := targetType.Type
	if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		fieldT = fieldT.Elem()
	}

	// A known region is backed by the caller's complete input (a buffer or a
	// declared stream length) and keeps the exact-allocation path. For an open
	// stream region, the offset table proves the element count but not that
	// any element body exists, so reserve only a byte-bounded prefix and grow
	// as bodies are reached.
	initialLen := sliceLen
	if !decoder.LengthKnown() {
		initialLen = dynamicListPreallocation(sliceLen, uint64(fieldT.Elem().Size()))
	}
	newValue := reflect.MakeSlice(fieldT, initialLen, initialLen)

	if sliceLen > 0 {
		offset := firstOffset

		// Pointer elements (except optionals, which decode in place) get a fresh
		// allocation per item; this is loop-invariant, so compute it once.
		allocPointerElems := fieldType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && fieldType.SszType != ssztypes.SszOptionalType

		// decode slice items
		for i := 0; i < sliceLen; i++ {
			startOffset := offset
			var endOffset uint32

			// The trailing element runs to the end of the list, so in an open
			// region it is the one element whose extent is unknown.
			isTrailing := i == sliceLen-1
			openElem := isTrailing && !lengthKnown

			// The trailing element ends at the region end, which can lie past
			// the 4-byte offset range when the last element is huge; its bound
			// runs in int64 so a region past 4GiB is not truncated.
			var elemEnd int64
			if isTrailing {
				elemEnd = int64(sszLen)
			} else {
				if canSeek {
					endOffset = decoder.DecodeOffsetAt(startPos + (i+1)*4)
				} else {
					endOffset = sliceOffsets[i+1]
				}
				elemEnd = int64(endOffset)
			}

			if elemEnd < int64(startOffset) || elemEnd > int64(sszLen) {
				return sszutils.ErrorWithPathf(
					sszutils.ErrElementOffsetOutOfRangeFn(elemEnd, startOffset, sszLen),
					"[%d:o]", i,
				)
			}

			if i >= newValue.Len() {
				// Make the whole geometric chunk addressable so this branch is
				// taken only at chunk boundaries. Slots after i remain private
				// zero values until later loop iterations fill them; the slice is
				// not committed to targetValue until every declared item decodes.
				chunkLen := min(sliceLen, max(i+1, newValue.Len()*2))
				grown := reflect.MakeSlice(fieldT, chunkLen, chunkLen)
				reflect.Copy(grown, newValue)
				newValue = grown
			}

			var itemVal reflect.Value
			if allocPointerElems {
				itemVal = reusePointerElem(newValue.Index(i), fieldType.Type.Elem())
			} else {
				// Non-pointer and optional-pointer elements decode in place via the
				// addressable slot so an absent optional can be set back to nil.
				itemVal = newValue.Index(i)
			}

			if openElem {
				decoder.PushOpenLimit()
			} else {
				decoder.PushLimit(int(elemEnd - int64(startOffset)))
			}
			err := ctx.unmarshalType(fieldType, itemVal, decoder, depth)
			if err != nil {
				// Pop before returning so a failed element cannot leave the
				// decoder clamped to its stale region on reuse.
				decoder.PopLimit()
				return sszutils.ErrorWithPathf(err, "[%d]", i)
			}

			if openElem {
				if err := decoder.FinishRegion(); err != nil {
					return sszutils.ErrorWithPathf(err, "[%d]", i)
				}
				continue
			}

			if consumedDiff := decoder.PopLimit(); consumedDiff != 0 {
				return sszutils.ErrorWithPathf(
					sszutils.ErrTrailingDataFn(consumedDiff),
					"[%d]", i,
				)
			}

			offset = endOffset
		}
	}

	// Every index below sliceLen has decoded successfully at this point. Slice
	// explicitly to the wire-declared count so the commit invariant remains
	// obvious even if the chunking policy changes later.
	targetValue.Set(newValue.Slice(0, sliceLen))

	return nil
}

// unmarshalBitlist decodes bitlist values from SSZ-encoded data.
//
// This function handles bitlist decoding. The decoding follows SSZ specifications
// where bitlists are encoded as their bits in sequence without a length prefix, but with a termination bit.
// The termination bit is a single `1` bit appended immediately after the final data bit, then padded to a full byte.
// The position of this termination bit defines the logical length of the bitlist. Bitlists without a termination bit are not allowed.
//
// Parameters:
//   - targetType: The TypeDescriptor containing bitlist metadata
//   - targetValue: The reflect.Value of the bitlist to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//
// Returns:
//   - error: An error if decoding fails or bitlist is invalid
func (ctx *ReflectionCtx) unmarshalBitlist(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder) error {
	// A bitlist has no internal framing: its terminator sits in the last byte of
	// the region, so the payload always runs to the region end. The ssz-max
	// bound is a byte count either way — a bitlist of Limit bits encodes to at
	// most Limit/8+1 bytes including the termination bit — so it can be applied
	// as a read cap whether or not the length is known up front. Capping before
	// the read is what stops an untrusted framing length (or an unbounded
	// stream) from forcing an arbitrarily large allocation.
	maxBytes := -1
	if targetType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 {
		// A byte cap above the platform integer range caps to MaxInt: it only
		// bounds the read, which cannot reach that magnitude, while the limit
		// itself keeps its full uint64 range.
		maxBytes = sszutils.CapToInt(targetType.Limit/8 + 1)
	}

	if decoder.LengthKnown() {
		sszLen := decoder.GetLength()
		if sszLen == 0 {
			return sszutils.ErrBitlistNotTerminatedFn()
		}
		if maxBytes >= 0 && sszLen > maxBytes {
			return sszutils.ErrBitlistBytesFn(sszLen, maxBytes, targetType.Limit)
		}
	}

	// Bitlists can only be []byte (validated by typecache)
	byteSlice, err := decoder.DecodeRemaining(maxBytes)
	if err != nil {
		// Only the read cap maps to an ssz-max violation; a stream-allowance
		// overrun is a different cause and must keep its own diagnosis.
		if maxBytes >= 0 && errors.Is(err, sszutils.ErrPayloadTooLarge) {
			return sszutils.ErrBitlistBytesFn(maxBytes+1, maxBytes, targetType.Limit)
		}
		return err
	}
	sszLen := len(byteSlice)
	if sszLen == 0 {
		return sszutils.ErrBitlistNotTerminatedFn()
	}

	if byteSlice[sszLen-1] == 0x00 {
		return sszutils.ErrBitlistNotTerminatedFn()
	}

	if targetType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 {
		msb := uint8(bits.Len8(byteSlice[sszLen-1])) - 1
		bitCount := uint64(sszLen-1)*8 + uint64(msb)
		if bitCount > targetType.Limit {
			return sszutils.ErrBitlistLengthFn(bitCount, targetType.Limit)
		}
	}

	// The type cache admits a bitlist only as a slice of non-pointer uint8,
	// which is what SetBytes requires. It writes the header in place; boxing
	// the slice or taking its address heap-allocates one per bitlist.
	targetValue.SetBytes(byteSlice)

	return nil
}

// unmarshalCompatibleUnion decodes SSZ-encoded data into a CompatibleUnion.
//
// The encoding is: selector.to_bytes(1, "little") + serialize(value.data).
// Selectors are in 1..127 (EIP-8016): field order assigns them starting at 1,
// or ssz-index tags assign them explicitly.
//
// Parameters:
//   - targetType: The TypeDescriptor containing union metadata and variant descriptors
//   - targetValue: The reflect.Value of the CompatibleUnion to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails
func (ctx *ReflectionCtx) unmarshalCompatibleUnion(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	if decoder.GetLength() < 1 {
		return sszutils.ErrUnionSelectorEOFFn()
	}

	// Read the variant byte
	variant, err := decoder.DecodeUint8()
	if err != nil {
		return err
	}

	// Get the variant descriptor
	variantDesc, ok := targetType.UnionVariants[variant]
	if !ok {
		return sszutils.ErrInvalidUnionVariantFn()
	}

	// Create a new value of the variant type
	variantValue := reflect.New(variantDesc.Type).Elem()

	// Unmarshal the data
	err = ctx.unmarshalType(variantDesc, variantValue, decoder, depth)
	if err != nil {
		return sszutils.ErrorWithPathf(err, "[v:%d]", variant)
	}

	// We know CompatibleUnion has exactly 2 fields: Variant (uint8) and Data (interface{})
	// Field 0 is Variant, Field 1 is Data
	targetValue.Field(0).SetUint(uint64(variant))
	targetValue.Field(1).Set(variantValue)

	return nil
}

// unmarshalUnion decodes SSZ-encoded data into a classic spec union.
//
// The encoding is: selector.to_bytes(1, "little") + serialize(value.data).
// Selectors are the 0-based descriptor field positions. Selector 0 of a union
// declaring the None option carries no value, so its region is the bare
// selector byte (trailing bytes surface through the surrounding
// exact-consumption checks).
//
// Parameters:
//   - targetType: The TypeDescriptor containing union metadata and variant descriptors
//   - targetValue: The reflect.Value of the Union to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails
func (ctx *ReflectionCtx) unmarshalUnion(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	if decoder.GetLength() < 1 {
		return sszutils.ErrUnionSelectorEOFFn()
	}

	variant, err := decoder.DecodeUint8()
	if err != nil {
		return err
	}

	if variant == 0 && targetType.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
		targetValue.Field(0).SetUint(0)
		targetValue.Field(1).Set(reflect.Zero(targetValue.Field(1).Type()))
		return nil
	}

	variantDesc, ok := targetType.UnionVariants[variant]
	if !ok {
		return sszutils.ErrInvalidUnionVariantFn()
	}

	variantValue := reflect.New(variantDesc.Type).Elem()

	err = ctx.unmarshalType(variantDesc, variantValue, decoder, depth)
	if err != nil {
		return sszutils.ErrorWithPathf(err, "[v:%d]", variant)
	}

	targetValue.Field(0).SetUint(uint64(variant))
	targetValue.Field(1).Set(variantValue)

	return nil
}

// unmarshalOptional decodes an Optional by unmarshalling its data field.
//
// Parameters:
//   - targetType: The TypeDescriptor containing optional metadata
//   - targetValue: The reflect.Value of the optional to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails
func (ctx *ReflectionCtx) unmarshalOptional(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	if decoder.GetLength() < 1 {
		return sszutils.ErrOptionalFlagEOFFn()
	}

	// Read the availability byte; only the canonical 0x00/0x01 values are valid
	availability, err := decoder.DecodeUint8()
	if err != nil {
		return err
	}

	switch availability {
	case 0:
		targetValue.Set(reflect.Zero(targetType.Type))
		return nil
	case 1:
		// present, decoded below
	default:
		return sszutils.NewSszErrorf(sszutils.ErrInvalidValueRange, "invalid optional availability byte 0x%02x", availability)
	}

	if targetValue.IsNil() {
		// create new instance of target type for null pointers
		newValue := reflect.New(targetType.Type.Elem())
		targetValue.Set(newValue)
	}

	err = ctx.unmarshalType(targetType.ElemDesc, targetValue.Elem(), decoder, depth)
	if err != nil {
		return err
	}

	return nil
}

// unmarshalOptionalList decodes a canonical SSZ List[T, 1] into a pointer.
//
// An empty buffer decodes to a nil pointer.
// Otherwise the buffer contains a single element:
//   - Fixed-size element: just the element bytes
//   - Dynamic-size element: a 4-byte offset (=4) followed by the element bytes
//
// Parameters:
//   - targetType: The TypeDescriptor containing optional-list metadata
//   - targetValue: The reflect.Value of the pointer to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails
func (ctx *ReflectionCtx) unmarshalOptionalList(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, depth reflectionDepth) error {
	// An empty region means "absent", so emptiness is a semantic discriminator
	// and must be answered by probing the reader when the length is unknown.
	lengthKnown := decoder.LengthKnown()
	sszLen := decoder.GetLength()
	isEmpty := sszLen == 0
	if !lengthKnown {
		more, err := decoder.More()
		if err != nil {
			return err
		}
		isEmpty = !more
		lengthKnown = decoder.LengthKnown()
		sszLen = decoder.GetLength()
	}
	if isEmpty {
		targetValue.Set(reflect.Zero(targetType.Type))
		return nil
	}

	elemDesc := targetType.ElemDesc
	dynamicElem := elemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0

	if dynamicElem {
		if lengthKnown && sszLen < 4 {
			return sszutils.ErrListOffsetsEOFFn(sszLen, 4)
		}

		offset, err := decoder.DecodeOffset()
		if err != nil {
			return err
		}
		if offset != 4 {
			return sszutils.ErrFirstOffsetMismatchFn(offset, uint32(4))
		}
	}

	if targetValue.IsNil() {
		newValue := reflect.New(targetType.Type.Elem())
		targetValue.Set(newValue)
	}

	if err := ctx.unmarshalType(elemDesc, targetValue.Elem(), decoder, depth); err != nil {
		return sszutils.ErrorWithPathf(err, "[0]")
	}
	return nil
}

// unmarshalBigInt decodes a BigInt by unmarshalling its data field.
//
// Parameters:
//   - targetType: The TypeDescriptor containing big int metadata
//   - targetValue: The reflect.Value of the big int to populate
//   - decoder: The decoder instance used to read SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if decoding fails
func (ctx *ReflectionCtx) unmarshalBigInt(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, decoder sszutils.Decoder, _ reflectionDepth) error {
	bigInt := new(big.Int)

	// The magnitude has no internal framing, so the payload runs to the region
	// end. Enforce ssz-max symmetrically with the encoder — accepting an
	// over-limit payload would produce a value that can be neither re-encoded
	// nor hashed — and enforce it as a read cap so the payload is never
	// allocated, whether or not the region length is known up front.
	maxBytes := -1
	if limit, ok := bigIntLimitBytes(targetType); ok {
		maxBytes = limit
	}

	if decoder.LengthKnown() {
		dataLen := decoder.GetLength()
		// The canonical encoding is a single sign byte followed by the minimal
		// big-endian magnitude, so the payload must contain at least the sign byte.
		if dataLen == 0 {
			return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "big.Int payload must contain at least a sign byte")
		}
		if err := checkBigIntLimit(targetType, dataLen-1); err != nil {
			return err
		}
	}

	bigIntBytes, err := decoder.DecodeRemaining(maxBytes)
	if err != nil {
		// The read cap fired: report it as the ssz-max violation it is. With no
		// static limit there is nothing to report, so the decoder's own error
		// (the stream allowance) stands -- checkBigIntLimit would return nil
		// there and swallow the failure.
		if errors.Is(err, sszutils.ErrPayloadTooLarge) && maxBytes >= 0 {
			if limitErr := checkBigIntLimit(targetType, maxBytes); limitErr != nil {
				return limitErr
			}
		}
		return err
	}
	if len(bigIntBytes) == 0 {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "big.Int payload must contain at least a sign byte")
	}

	// sign byte (0 = non-negative, 1 = negative) followed by the big-endian magnitude
	if bigIntBytes[0] > 1 {
		return sszutils.NewSszErrorf(sszutils.ErrInvalidValueRange, "invalid big.Int sign byte 0x%02x", bigIntBytes[0])
	}
	magnitude := bigIntBytes[1:]
	// Reject non-canonical encodings: a leading-zero magnitude byte is not
	// minimal, and a negative sign with no magnitude is a non-canonical zero.
	if len(magnitude) > 0 && magnitude[0] == 0 {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "non-canonical big.Int magnitude with leading zero")
	}
	if bigIntBytes[0] == 1 && len(magnitude) == 0 {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "non-canonical negative zero big.Int")
	}

	bigInt.SetBytes(magnitude)
	if bigIntBytes[0] == 1 {
		bigInt.Neg(bigInt)
	}

	targetValue.Set(reflect.ValueOf(*bigInt))

	return nil
}
