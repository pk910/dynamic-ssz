// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package reflection

import (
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

// encodeOffsetChecked writes offset as a 4-byte SSZ offset, rejecting values
// beyond the offset range instead of truncating them.
func encodeOffsetChecked(encoder sszutils.Encoder, offset int64) error {
	if offset > math.MaxUint32 {
		return sszutils.ErrOffsetOverflowFn(offset)
	}
	encoder.EncodeOffset(uint32(offset))
	return nil
}

// encodeOffsetAtChecked patches offset into position pos as a 4-byte SSZ
// offset, rejecting values beyond the offset range instead of truncating them.
func encodeOffsetAtChecked(encoder sszutils.Encoder, pos int, offset int64) error {
	if offset > math.MaxUint32 {
		return sszutils.ErrOffsetOverflowFn(offset)
	}
	encoder.EncodeOffsetAt(pos, uint32(offset))
	return nil
}

// marshalType is the core recursive generic function for marshalling Go values into SSZ-encoded data.
//
// This function serves as the primary dispatcher within the marshalling process, handling both primitive
// and composite types. It uses the TypeDescriptor's metadata to determine the most efficient encoding
// path, automatically leveraging fastssz when possible for optimal performance.
//
// The generic type parameter E allows the compiler to generate specialized code for each encoder
// implementation, eliminating interface dispatch overhead.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing optimized metadata about the type to be encoded
//   - sourceValue: The reflect.Value holding the data to be encoded
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging (when enabled)
//
// Returns:
//   - error: An error if encoding fails
//
// The function handles:
//   - Automatic nil pointer dereferencing
//   - Delegation to a type's own MarshalSSZTo, or MarshalSSZ where that is all
//     it has, unless its size depends on the spec
//   - Primitive type encoding (bool, uint8, uint16, uint32, uint64)
//   - Delegation to specialized functions for composite types (structs, arrays, slices)
func (ctx *ReflectionCtx) marshalType(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	// The outermost value is never charged: a level costs only what a caller
	// descends into, which is what the generated code counts — its public entry
	// points carry depth zero and every charge is a caller advancing for a
	// child. Below the root, entering a recursive cycle's member advances the
	// count and checks it, so both engines reject the same value at the same
	// nesting depth. idt advances at every level but only feeds log
	// indentation (and marks the root by being zero on entry).
	if sourceType.SszTypeFlags&ssztypes.SszTypeFlagRecursionMember != 0 && depth.idt > 0 {
		depth.loop++
		if depth.loop > ctx.maxLoop {
			return sszutils.ErrMaxDepthExceededFn(ctx.maxDepth)
		}
	}
	depth.idt++

	if sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && sourceType.SszType != ssztypes.SszOptionalType && sourceType.SszType != ssztypes.SszOptionalListType {
		if sourceValue.IsNil() {
			sourceValue = reflect.New(sourceType.Type.Elem()).Elem()
		} else {
			sourceValue = sourceValue.Elem()
		}
	}

	if ctx.verbose {
		ctx.logCb("%stype: %s\t kind: %v\n", strings.Repeat(" ", int(depth.idt)*2), sourceType.Type.Name(), sourceType.Kind)
	}

	// Try DynamicView methods first - they take precedence over all other methods.
	// This supports fork-dependent SSZ schemas where generated code handles
	// different view types. If the method returns nil, fall through to
	// other marshaling methods.
	isView := sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if isView {
		if done, err := ctx.tryMarshalView(sourceType, sourceValue, encoder); err != nil || done {
			return err
		}
	} else if sourceType.SszCompatFlags != 0 || sourceType.SszType == ssztypes.SszCustomType {
		if done, err := ctx.tryMarshalCompat(sourceType, sourceValue, encoder); err != nil || done {
			return err
		}
	}

	var err error
	switch sourceType.SszType {
	// complex types
	case ssztypes.SszTypeWrapperType:
		err = ctx.marshalTypeWrapper(sourceType, sourceValue, encoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		err = ctx.marshalContainer(sourceType, sourceValue, encoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszVectorType, ssztypes.SszBitvectorType, ssztypes.SszUint128Type, ssztypes.SszUint256Type:
		if sourceType.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			err = ctx.marshalDynamicVector(sourceType, sourceValue, encoder, depth)
		} else {
			err = ctx.marshalVector(sourceType, sourceValue, encoder, depth)
		}
		if err != nil {
			return err
		}
	case ssztypes.SszListType, ssztypes.SszProgressiveListType:
		if sourceType.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			err = ctx.marshalDynamicList(sourceType, sourceValue, encoder, depth)
		} else {
			err = ctx.marshalList(sourceType, sourceValue, encoder, depth)
		}
		if err != nil {
			return err
		}
	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType:
		err = ctx.marshalBitlist(sourceType, sourceValue, encoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszCompatibleUnionType:
		err = ctx.marshalCompatibleUnion(sourceType, sourceValue, encoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszUnionType:
		err = ctx.marshalUnion(sourceType, sourceValue, encoder, depth)
		if err != nil {
			return err
		}

	// primitive types
	case ssztypes.SszBoolType:
		encoder.EncodeBool(sourceValue.Bool())
	case ssztypes.SszUint8Type:
		encoder.EncodeUint8(uint8(sourceValue.Uint()))
	case ssztypes.SszUint16Type:
		encoder.EncodeUint16(uint16(sourceValue.Uint()))
	case ssztypes.SszUint32Type:
		encoder.EncodeUint32(uint32(sourceValue.Uint()))
	case ssztypes.SszUint64Type:
		if sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0 {
			timeValue, isTime := sourceValue.Interface().(time.Time)
			if !isTime {
				return sszutils.ErrTimeTypeExpectedFn(sourceType.Type.Name())
			}
			encoder.EncodeUint64(uint64(timeValue.Unix()))
		} else {
			encoder.EncodeUint64(sourceValue.Uint())
		}

	// extended types
	case ssztypes.SszInt8Type:
		encoder.EncodeUint8(uint8(sourceValue.Int()))
	case ssztypes.SszInt16Type:
		encoder.EncodeUint16(uint16(sourceValue.Int()))
	case ssztypes.SszInt32Type:
		encoder.EncodeUint32(uint32(sourceValue.Int()))
	case ssztypes.SszInt64Type:
		encoder.EncodeUint64(uint64(sourceValue.Int()))
	case ssztypes.SszFloat32Type:
		// Read the raw float32 bits without a float64 round-trip (Float() widens
		// to float64, normalizing a signaling NaN's payload); Convert preserves
		// the bit pattern, matching the generated code.
		f32, _ := sourceValue.Convert(float32Type).Interface().(float32)
		encoder.EncodeUint32(math.Float32bits(f32))
	case ssztypes.SszFloat64Type:
		encoder.EncodeUint64(math.Float64bits(sourceValue.Float()))
	case ssztypes.SszOptionalType:
		err = ctx.marshalOptional(sourceType, sourceValue, encoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszOptionalListType:
		err = ctx.marshalOptionalList(sourceType, sourceValue, encoder, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszBigIntType:
		err = ctx.marshalBigInt(sourceType, sourceValue, encoder, depth)
		if err != nil {
			return err
		}
	default:
		return unservedTypeError(sourceType, opMarshal)
	}

	return nil
}

// tryMarshalCompat dispatches to a type's own SSZ methods (fastssz or the
// generated dynssz methods) when it implements them. It returns done=true when
// it handled the marshal (err carries the outcome), or done=false to fall
// through to the reflection walk. Custom types always delegate; other types
// delegate unless ctx.noDelegation is set.
func (ctx *ReflectionCtx) tryMarshalCompat(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder) (bool, error) {
	hasDynamicSpec := sourceType.SszTypeFlags&(ssztypes.SszTypeFlagHasDynamicSize|ssztypes.SszTypeFlagHasDynamicMax) != 0
	isFastsszMarshaler := sourceType.SszCompatFlags&(ssztypes.SszCompatFlagFastsszBufferMarshaler|ssztypes.SszCompatFlagFastsszValueMarshaler) != 0
	useDynamicMarshal := sourceType.SszCompatFlags&ssztypes.SszCompatFlagDynamicMarshaler != 0
	useDynamicEncoder := sourceType.SszCompatFlags&ssztypes.SszCompatFlagDynamicEncoder != 0
	useFastSsz := !ctx.noFastSsz && isFastsszMarshaler && !hasDynamicSpec
	if !useFastSsz && sourceType.SszType == ssztypes.SszCustomType {
		// A custom type always delegates, to a static marshaler its flags
		// still carry: one that baked a value the spec resolves differently
		// is left out of them.
		useFastSsz = isFastsszMarshaler
	}
	// Custom types prefer their spec-aware dynssz methods over fastssz whenever
	// a dynssz implementation exists, since fastssz bakes in preset values.
	if sourceType.SszType == ssztypes.SszCustomType && (useDynamicMarshal || useDynamicEncoder) {
		useFastSsz = false
	}
	if ctx.noDelegation && sourceType.SszType != ssztypes.SszCustomType {
		useDynamicMarshal = false
		useDynamicEncoder = false
	}
	if useFastSsz && (!useDynamicEncoder || staticOnStream(sourceType, sourceValue, encoder)) {
		if sourceType.SszCompatFlags&ssztypes.SszCompatFlagFastsszBufferMarshaler != 0 {
			if marshaller, ok := getPtr(sourceValue).Interface().(sszutils.FastsszBufferMarshaler); ok {
				newBuf, err := marshaller.MarshalSSZTo(encoder.GetBuffer())
				if err != nil {
					return true, err
				}
				encoder.SetBuffer(newBuf)
				return true, nil
			}
		}
		// A type that only marshals into a buffer of its own is appended to the
		// encoder's, which costs an allocation and a copy. Reached only where
		// neither MarshalSSZTo nor a spec-aware method exists.
		if sourceType.SszCompatFlags&ssztypes.SszCompatFlagFastsszValueMarshaler != 0 {
			if marshaller, ok := getPtr(sourceValue).Interface().(sszutils.FastsszValueMarshaler); ok {
				data, err := marshaller.MarshalSSZ()
				if err != nil {
					return true, err
				}
				encoder.SetBuffer(append(encoder.GetBuffer(), data...))
				return true, nil
			}
		}
	}

	if useDynamicEncoder {
		if !encoder.Seekable() || !useDynamicMarshal {
			// prefer dynamic marshaller for seekable encoders (buffer based)
			if sszEncoder, ok := getPtr(sourceValue).Interface().(sszutils.DynamicEncoder); ok {
				return true, sszEncoder.MarshalSSZEncoder(ctx.ds, encoder)
			}
		}
	}

	if useDynamicMarshal {
		if marshaller, ok := getPtr(sourceValue).Interface().(sszutils.DynamicMarshaler); ok {
			newBuf, err := marshaller.MarshalSSZDyn(ctx.ds, encoder.GetBuffer())
			if err != nil {
				return true, err
			}
			encoder.SetBuffer(newBuf)
			return true, nil
		}
	}

	return false, nil
}

// staticOnStream reports whether a value that has a streaming encoder is
// written through its static method all the same. On a stream such a value is
// streamed when it is larger than the encoder's buffer, since its static
// method holds the whole value in memory: a fixed size within the default
// buffer size takes the static method, and a variable size is asked from the
// value's static sizer. Into a buffer every value takes its static method.
func staticOnStream(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder) bool {
	if encoder.Seekable() {
		return true
	}
	if sourceType.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagSizerWidth) == 0 {
		return sourceType.Size <= ssztypes.StreamBufferLimit || sourceType.Size <= int64(encoder.BufferSize())
	}
	if sourceType.SszCompatFlags&ssztypes.SszCompatFlagFastsszSizer == 0 {
		return false
	}
	sizer, ok := getPtr(sourceValue).Interface().(sszutils.FastsszSizer)
	return ok && sizer.SizeSSZ() <= encoder.BufferSize()
}

// tryMarshalView attempts to marshal using view-specific generated methods.
// Returns (true, nil) if a view method handled it, (true, err) on error, or (false, nil) to fall through.
func (ctx *ReflectionCtx) tryMarshalView(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder) (bool, error) {
	// Under no-delegation the view schema is walked by reflection instead of the
	// type's own generated view methods, so the differential harness validates
	// generated view code against the reflection engine. A custom type has no
	// structure to walk and always delegates.
	if ctx.noDelegation && sourceType.SszType != ssztypes.SszCustomType {
		return false, nil
	}
	useViewEncoder := sourceType.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewEncoder != 0
	useViewMarshaler := sourceType.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewMarshaler != 0

	// The encoder form streams; it is preferred for a non-seekable encoder and
	// is the only form when no marshaler exists. A seekable (buffer) encoder
	// prefers the marshaler, as tryMarshalCompat does.
	if useViewEncoder && (!encoder.Seekable() || !useViewMarshaler) {
		if enc, ok := getPtr(sourceValue).Interface().(sszutils.DynamicViewEncoder); ok {
			if encodeFn := enc.MarshalSSZEncoderView(*sourceType.CodegenInfo); encodeFn != nil {
				return true, encodeFn(ctx.ds, encoder)
			}
		}
	}

	if useViewMarshaler {
		if marshaller, ok := getPtr(sourceValue).Interface().(sszutils.DynamicViewMarshaler); ok {
			if marshalFn := marshaller.MarshalSSZDynView(*sourceType.CodegenInfo); marshalFn != nil {
				newBuf, err := marshalFn(ctx.ds, encoder.GetBuffer())
				if err != nil {
					return true, err
				}
				encoder.SetBuffer(newBuf)
				return true, nil
			}
		}
	}

	return false, nil
}

// marshalTypeWrapper marshals a TypeWrapper by extracting its data field and marshaling it as the wrapped type.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing wrapper field metadata
//   - sourceValue: The reflect.Value of the wrapper to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if any field encoding fails
//
// The function validates that the Data field is present and marshals the wrapped value using its type descriptor.
func (ctx *ReflectionCtx) marshalTypeWrapper(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	if ctx.verbose {
		ctx.logCb("%smarshalTypeWrapper: %s\n", strings.Repeat(" ", int(depth.idt)*2), sourceType.Type.Name())
	}

	// Extract the wrapped value field from the TypeWrapper
	dataField := sourceValue.Field(int(sourceType.WrapperFieldIndex))

	// Marshal the wrapped value using its type descriptor
	return ctx.marshalType(sourceType.ElemDesc, dataField, encoder, depth)
}

// marshalContainer handles the encoding of container values into SSZ-encoded data.
//
// This function implements the SSZ specification for container encoding, which requires:
//   - Fixed-size fields are encoded first in field definition order
//   - Variable-size fields are encoded after all fixed fields
//   - Variable-size fields are prefixed with 4-byte offsets in the fixed section
//
// The function uses the pre-computed TypeDescriptor to efficiently navigate the container's
// layout without repeated reflection calls.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing container field metadata
//   - sourceValue: The reflect.Value of the container to encode (must be a struct)
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if any field encoding fails
func (ctx *ReflectionCtx) marshalContainer(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	fields := sourceType.ContainerDesc.Fields
	fieldCount := len(fields)

	// Fast path: containers with no dynamic fields (e.g. Validator)
	if len(sourceType.ContainerDesc.DynFields) == 0 {
		for i := 0; i < fieldCount; i++ {
			field := &fields[i]
			fieldValue := sourceValue.Field(int(field.FieldIndex))
			if err := ctx.marshalType(field.Type, fieldValue, encoder, depth); err != nil {
				return sszutils.ErrorWithPath(err, field.Name)
			}
		}
		return nil
	}

	offset := 0
	dynObjOffset := int64(0)
	canSeek := encoder.Seekable()
	startLen := encoder.GetPosition()

	for i := 0; i < fieldCount; i++ {
		field := &fields[i]
		fieldSize := field.Type.Size
		// Branch on the dynamic flag rather than Size > 0 so a zero-size static
		// field (e.g. an empty vector) is written inline instead of being mistaken
		// for a dynamic field and emitting an unbacked offset slot.
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			// fmt.Printf("%sfield %d:\t static [%v:%v] %v\t %v\n", strings.Repeat(" ", int(depth.idt)*2+1), i, offset, offset+fieldSize, fieldSize, field.Name)

			// Use FieldIndex to access the runtime struct's field, which may differ
			// from the schema field index when using view descriptors.
			fieldValue := sourceValue.Field(int(field.FieldIndex))
			err := ctx.marshalType(field.Type, fieldValue, encoder, depth)
			if err != nil {
				return sszutils.ErrorWithPath(err, field.Name)
			}
		} else {
			fieldSize = 4
			if canSeek {
				// we can seek, so we'll update the offset later
				encoder.EncodeOffset(0)
			} else {
				// we can't seek, so we need to calculate the object size now
				// Use FieldIndex to access the correct runtime field.
				size, err := ctx.getSszValueSize(field.Type, sourceValue.Field(int(field.FieldIndex)), depth)
				if err != nil {
					return sszutils.ErrorWithPathf(err, "%s:o", field.Name)
				}

				fieldOffset := sourceType.Len + dynObjOffset
				if fieldOffset > math.MaxUint32 {
					return sszutils.ErrOffsetOverflowFn(fieldOffset)
				}
				encoder.EncodeOffset(uint32(fieldOffset))
				dynObjOffset += size
			}
			// fmt.Printf("%sfield %d:\t offset [%v:%v] %v\t %v\n", strings.Repeat(" ", int(depth.idt)*2+1), i, offset, offset+fieldSize, fieldSize, field.Name)
		}
		offset += int(fieldSize)
	}

	curPos := encoder.GetPosition()
	for _, field := range sourceType.ContainerDesc.DynFields {
		// set field offset
		if canSeek {
			if int64(offset) > math.MaxUint32 {
				return sszutils.ErrOffsetOverflowFn(offset)
			}
			encoder.EncodeOffsetAt(int(field.HeaderOffset)+startLen, uint32(offset))
		}

		// fmt.Printf("%sfield %d:\t dynamic [%v:]\t %v\n", strings.Repeat(" ", int(depth.idt)*2+1), field.Index[0], offset, field.Name)

		fieldDescriptor := field.Field
		// Use FieldIndex to access the runtime struct's field, which may differ
		// from the schema field index when using view descriptors.
		fieldValue := sourceValue.Field(int(fieldDescriptor.FieldIndex))
		err := ctx.marshalType(fieldDescriptor.Type, fieldValue, encoder, depth)
		if err != nil {
			return sszutils.ErrorWithPath(err, fieldDescriptor.Name)
		}

		if canSeek {
			newPos := encoder.GetPosition()
			offset += newPos - curPos
			curPos = newPos
		}
	}

	return nil
}

// marshalVector encodes vector values into SSZ-encoded data.
//
// Vectors in SSZ are encoded as fixed-size sequences where each element is encoded
// sequentially without any length prefix (since the length is known from the type).
// For byte arrays ([N]byte) or slices ([]byte), the function uses an optimized path that directly
// appends the bytes without element-wise iteration.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing vector metadata including element type and length
//   - sourceValue: The reflect.Value of the vector to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if any element encoding fails
//
// Special handling:
//   - Byte arrays use reflect.Value.Bytes() for efficient bulk copying
//   - Non-addressable arrays are made addressable via a temporary pointer
func (ctx *ReflectionCtx) marshalVector(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	vecLen := sourceType.Len
	if vecLen > math.MaxInt {
		return sszutils.ErrPlatformOverflowWidthFn("vector length", uint64(sourceType.Len))
	}
	vecElemSize := sourceType.ElemDesc.Size
	if vecElemSize > math.MaxInt {
		return sszutils.ErrPlatformOverflowWidthFn("element size", uint64(sourceType.ElemDesc.Size))
	}

	sliceLen := sourceValue.Len()
	if int64(sliceLen) > sourceType.Len {
		if sourceType.Kind == reflect.Array {
			sliceLen = int(vecLen)
		} else {
			return sszutils.ErrVectorLengthFn(sliceLen, sourceType.Len)
		}
	}

	appendZero := 0
	dataLen := int(vecLen)
	if int64(sliceLen) < sourceType.Len {
		appendZero = int(vecLen) - sliceLen
		dataLen = sliceLen
	}

	if sourceType.GoTypeFlags&(ssztypes.GoTypeFlagIsByteArray|ssztypes.GoTypeFlagIsString) != 0 {
		// shortcut for performance: use append on []byte arrays
		if !sourceValue.CanAddr() {
			// workaround for unaddressable static arrays
			sourceValPtr := reflect.New(sourceType.Type)
			sourceValPtr.Elem().Set(sourceValue)
			sourceValue = sourceValPtr.Elem()
		}

		var bytes []byte
		if sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
			bytes = []byte(sourceValue.String())
		} else {
			bytes = sourceValue.Bytes()
		}

		encoder.EncodeBytes(bytes[:dataLen])

		if appendZero > 0 {
			encoder.EncodeZeroPadding(appendZero)
		} else if sourceType.BitSize > 0 && sourceType.BitSize%8 != 0 {
			// check padding bits (only unaligned bitvectors have padding bits, and
			// they live in the last encoded byte -- len(bytes) is the Go backing
			// array, which may be larger than the SSZ length)
			paddingMask := uint8((uint16(0xff) << (sourceType.BitSize % 8)) & 0xff)
			paddingBits := bytes[dataLen-1] & paddingMask
			if paddingBits != 0 {
				return sszutils.ErrBitvectorPaddingFn()
			}
		}
	} else {
		for i := ctx.marshalBulkElements(sourceType.ElemDesc, sourceValue, dataLen, encoder); i < dataLen; i++ {
			itemVal := sourceValue.Index(i)
			err := ctx.marshalType(sourceType.ElemDesc, itemVal, encoder, depth)
			if err != nil {
				return sszutils.ErrorWithPathf(err, "[%d]", i)
			}
		}

		if appendZero > 0 {
			totalZeroBytes := int(vecElemSize) * appendZero
			encoder.EncodeZeroPadding(totalZeroBytes)
		} else if dataLen > 0 && sourceType.BitSize > 0 && sourceType.BitSize%8 != 0 && bitvectorPaddingBits(sourceType, sourceValue, dataLen) != 0 {
			// A bit-sized bitvector stored element-wise has its padding bits
			// in the last element; a shorter value is zero-padded instead.
			return sszutils.ErrBitvectorPaddingFn()
		}
	}

	return nil
}

// marshalDynamicVector encodes vectors with variable-size elements into SSZ format.
//
// For vectors with variable-size elements, SSZ requires a special encoding:
//  1. A series of 4-byte offsets, one per element, indicating where each element's data begins
//  2. The actual encoded data for each element, in order
//
// The offsets are relative to the start of the vector encoding (not the entire message).
// This allows decoders to locate each variable-size element without parsing all preceding elements.
//
// Parameters:
//   - sourceType: The TypeDescriptor with vector metadata
//   - sourceValue: The reflect.Value of the vector to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if encoding fails or size constraints are violated
//
// The function handles size hints for padding with zero values when the list
// length is less than the expected size. Zero values are efficiently batched
// to minimize encoding overhead.
func (ctx *ReflectionCtx) marshalDynamicVector(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	dynVecLen := sourceType.Len
	if dynVecLen > math.MaxInt {
		return sszutils.ErrPlatformOverflowWidthFn("dynamic vector length", uint64(sourceType.Len))
	}

	fieldType := sourceType.ElemDesc
	sliceLen := sourceValue.Len()

	appendZero := 0
	if sourceType.Kind == reflect.Array {
		// A backing array longer than the declared length carries unused
		// trailing elements; only the declared length is serialized.
		if int64(sliceLen) > sourceType.Len {
			sliceLen = int(dynVecLen)
		}
	} else {
		if int64(sliceLen) > sourceType.Len {
			return sszutils.ErrVectorLengthFn(sliceLen, sourceType.Len)
		}
		if int64(sliceLen) < sourceType.Len {
			appendZero = int(dynVecLen) - sliceLen
		}
	}

	canSeek := encoder.Seekable()
	startOffset := encoder.GetPosition()
	totalOffsets := sliceLen + appendZero
	offset := int64(totalOffsets) * 4

	var zeroVal reflect.Value
	if appendZero > 0 {
		zeroVal = newZeroElem(fieldType)
	}

	if canSeek {
		encoder.EncodeZeroPadding(4 * totalOffsets) // Reserve space for offsets
	} else {
		// need to calculate the object sizes now
		for i := 0; i < sliceLen; i++ {
			itemVal := sourceValue.Index(i)
			size, err := ctx.getSszValueSize(fieldType, itemVal, depth)
			if err != nil {
				return sszutils.ErrorWithPathf(err, "[%d]", i)
			}

			if err := encodeOffsetChecked(encoder, offset); err != nil {
				return err
			}
			offset += size
		}
		if appendZero > 0 {
			size, err := ctx.getSszValueSize(fieldType, zeroVal, depth)
			if err != nil {
				return sszutils.ErrorWithPathf(err, "[+%d:%d]", sliceLen, sliceLen+appendZero-1)
			}

			for i := 0; i < appendZero; i++ {
				if err := encodeOffsetChecked(encoder, offset); err != nil {
					return err
				}
				offset += size
			}
		}
	}

	bufLen := encoder.GetPosition()

	for i := 0; i < sliceLen; i++ {
		itemVal := sourceValue.Index(i)

		err := ctx.marshalType(fieldType, itemVal, encoder, depth)
		if err != nil {
			return sszutils.ErrorWithPathf(err, "[%d]", i)
		}

		if canSeek {
			if err := encodeOffsetAtChecked(encoder, startOffset+(i*4), offset); err != nil {
				return err
			}

			newPos := encoder.GetPosition()
			offset += int64(newPos - bufLen)
			bufLen = newPos
		}
	}

	for i := 0; i < appendZero; i++ {
		err := ctx.marshalType(fieldType, zeroVal, encoder, depth)
		if err != nil {
			return sszutils.ErrorWithPathf(err, "[+%d]", sliceLen+i)
		}

		if canSeek {
			if err := encodeOffsetAtChecked(encoder, startOffset+((sliceLen+i)*4), offset); err != nil {
				return err
			}

			newPos := encoder.GetPosition()
			offset += int64(newPos - bufLen)
			bufLen = newPos
		}
	}

	return nil
}

// marshalList encodes list values into SSZ-encoded data.
//
// This function handles lists with fixed-size elements. The encoding follows SSZ specifications
// where lists are encoded as their elements in sequence without a length prefix.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing slice metadata and element type information
//   - sourceValue: The reflect.Value of the slice to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if encoding fails or slice exceeds size constraints
//
// Special handling:
//   - Byte slices use optimized bulk append
//   - Returns ErrListTooBig if slice exceeds maximum size from hints
func (ctx *ReflectionCtx) marshalList(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	sliceLen := sourceValue.Len()
	if sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 && uint64(sliceLen) > sourceType.Limit {
		return sszutils.ErrListLengthFn(sliceLen, sourceType.Limit)
	}

	switch {
	case sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0:
		stringBytes := []byte(sourceValue.String())
		encoder.EncodeBytes(stringBytes)
	case sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0:
		encoder.EncodeBytes(sourceValue.Bytes())
	default:
		fieldType := sourceType.ElemDesc
		isPointer := fieldType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0

		for i := ctx.marshalBulkElements(fieldType, sourceValue, sliceLen, encoder); i < sliceLen; i++ {
			itemVal := sourceValue.Index(i)
			if isPointer && itemVal.IsNil() {
				itemVal = reflect.New(fieldType.Type.Elem())
			}

			err := ctx.marshalType(fieldType, itemVal, encoder, depth)
			if err != nil {
				return sszutils.ErrorWithPathf(err, "[%d]", i)
			}
		}
	}

	return nil
}

// marshalDynamicList encodes lists with variable-size elements into SSZ format.
//
// For lists with variable-size elements, SSZ requires a special encoding:
//  1. A series of 4-byte offsets, one per element, indicating where each element's data begins
//  2. The actual encoded data for each element, in order
//
// The offsets are relative to the start of the list encoding (not the entire message).
// This allows decoders to locate each variable-size element without parsing all preceding elements.
//
// Parameters:
//   - sourceType: The TypeDescriptor with list metadata
//   - sourceValue: The reflect.Value of the list to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if encoding fails or size constraints are violated
func (ctx *ReflectionCtx) marshalDynamicList(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	fieldType := sourceType.ElemDesc
	sliceLen := sourceValue.Len()

	if sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 && uint64(sliceLen) > sourceType.Limit {
		return sszutils.ErrListLengthFn(sliceLen, sourceType.Limit)
	}

	canSeek := encoder.Seekable()
	startOffset := encoder.GetPosition()
	totalOffsets := sliceLen
	offset := int64(totalOffsets) * 4

	if canSeek {
		encoder.EncodeZeroPadding(4 * totalOffsets) // Reserve space for offsets
	} else if sliceLen > 0 {
		// need to calculate the object sizes now
		if err := encodeOffsetChecked(encoder, offset); err != nil {
			return err
		}

		byteItems := isPlainByteList(fieldType)
		for i := 0; i < sliceLen-1; i++ {
			itemVal := sourceValue.Index(i)
			size, err := ctx.listItemSize(fieldType, byteItems, itemVal, depth)
			if err != nil {
				return sszutils.ErrorWithPathf(err, "[%d]", i)
			}

			offset += size
			if err := encodeOffsetChecked(encoder, offset); err != nil {
				return err
			}
		}
	}

	bufLen := encoder.GetPosition()

	for i := 0; i < sliceLen; i++ {
		itemVal := sourceValue.Index(i)

		err := ctx.marshalType(fieldType, itemVal, encoder, depth)
		if err != nil {
			return sszutils.ErrorWithPathf(err, "[%d]", i)
		}

		if canSeek {
			if err := encodeOffsetAtChecked(encoder, startOffset+(i*4), offset); err != nil {
				return err
			}

			newPos := encoder.GetPosition()
			offset += int64(newPos - bufLen)
			bufLen = newPos
		}
	}

	return nil
}

// marshalBitlist encodes bitlist values into SSZ-encoded data.
//
// This function handles bitlist encoding. The encoding follows SSZ specifications
// where bitlists are encoded as their bits in sequence without a length prefix.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing bitlist metadata
//   - sourceValue: The reflect.Value of the bitlist to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if encoding fails or bitlist exceeds size constraints
func (ctx *ReflectionCtx) marshalBitlist(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, _ reflectionDepth) error {
	bytes := sourceValue.Bytes()

	// check if last byte contains termination bit
	if len(bytes) == 0 {
		// empty bitlist, simply append termination bit (0x01)
		// this is a fallback for uninitialized bitlists
		bytes = []byte{0x01}
	} else if bytes[len(bytes)-1] == 0x00 {
		return sszutils.ErrBitlistNotTerminatedFn()
	}

	if sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 {
		msb := uint8(bits.Len8(bytes[len(bytes)-1])) - 1
		bitCount := uint64(len(bytes)-1)*8 + uint64(msb)
		if bitCount > sourceType.Limit {
			return sszutils.ErrBitlistLengthFn(bitCount, sourceType.Limit)
		}
	}

	encoder.EncodeBytes(bytes)

	return nil
}

// marshalCompatibleUnion encodes CompatibleUnion values into SSZ-encoded data.
//
// The encoding is: selector.to_bytes(1, "little") + serialize(value.data).
// Selectors are in 1..127 (EIP-8016): field order assigns them starting at 1,
// or ssz-index tags assign them explicitly.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing union metadata and variant descriptors
//   - sourceValue: The reflect.Value of the CompatibleUnion to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if encoding fails
func (ctx *ReflectionCtx) marshalCompatibleUnion(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	// We know CompatibleUnion has exactly 2 fields: Variant (uint8) and Data (interface{})
	// Field 0 is Variant, Field 1 is Data
	variant := uint8(sourceValue.Field(0).Uint())
	dataField := sourceValue.Field(1)

	// Get the variant descriptor
	variantDesc, ok := sourceType.UnionVariants[variant]
	if !ok {
		return sszutils.ErrInvalidUnionVariantFn()
	}

	// A nil data interface cannot carry the selected variant's value.
	if dataField.IsNil() {
		return sszutils.ErrUnionTypeMismatchFn()
	}

	// Reject data whose concrete type does not match the variant, instead of
	// panicking inside the typed marshaler.
	if dataField.Elem().Type() != variantDesc.Type {
		return sszutils.ErrUnionTypeMismatchFn()
	}

	// Append variant byte
	encoder.EncodeUint8(variant)

	// Marshal the data using the variant's type descriptor
	err := ctx.marshalType(variantDesc, dataField.Elem(), encoder, depth)
	if err != nil {
		return sszutils.ErrorWithPathf(err, "[v:%d]", variant)
	}

	return nil
}

// marshalUnion encodes classic spec unions into SSZ-encoded data.
//
// The encoding is: selector.to_bytes(1, "little") + serialize(value.data).
// Selectors are the 0-based descriptor field positions; a union declaring the
// None option serializes it as the single selector byte 0.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing union metadata and variant descriptors
//   - sourceValue: The reflect.Value of the Union to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if encoding fails
func (ctx *ReflectionCtx) marshalUnion(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	variant := uint8(sourceValue.Field(0).Uint())
	dataField := sourceValue.Field(1)

	if variant == 0 && sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
		// The None option carries no value and serializes as the bare selector.
		if !dataField.IsNil() {
			return sszutils.ErrUnionTypeMismatchFn()
		}
		encoder.EncodeUint8(0)
		return nil
	}

	variantDesc, ok := sourceType.UnionVariants[variant]
	if !ok {
		return sszutils.ErrInvalidUnionVariantFn()
	}
	if dataField.IsNil() {
		return sszutils.ErrUnionTypeMismatchFn()
	}
	if dataField.Elem().Type() != variantDesc.Type {
		return sszutils.ErrUnionTypeMismatchFn()
	}

	encoder.EncodeUint8(variant)

	err := ctx.marshalType(variantDesc, dataField.Elem(), encoder, depth)
	if err != nil {
		return sszutils.ErrorWithPathf(err, "[v:%d]", variant)
	}

	return nil
}

// marshalOptional marshals an Optional by marshaling its data field as the wrapped type.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing optional field metadata
//   - sourceValue: The reflect.Value of the optional to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if any field encoding fails
//
// The function validates that the Data field is present and marshals the wrapped value using its type descriptor.
func (ctx *ReflectionCtx) marshalOptional(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	if ctx.verbose {
		ctx.logCb("%smarshalOptional: %s\n", strings.Repeat(" ", int(depth.idt)*2), sourceType.Type.Name())
	}

	if sourceValue.IsNil() {
		encoder.EncodeBool(false)
		return nil
	}

	encoder.EncodeBool(true)

	// Marshal the wrapped value using its type descriptor
	return ctx.marshalType(sourceType.ElemDesc, sourceValue.Elem(), encoder, depth)
}

// marshalOptionalList encodes a pointer as a canonical SSZ List[T, 1].
//
// Nil pointers encode as an empty list (no bytes).
// Non-nil pointers encode as a single-element list:
//   - Fixed-size element: just the element bytes
//   - Dynamic-size element: a single 4-byte offset (=4) followed by the element bytes
//
// Parameters:
//   - sourceType: The TypeDescriptor containing optional-list metadata
//   - sourceValue: The reflect.Value of the pointer to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if encoding fails
func (ctx *ReflectionCtx) marshalOptionalList(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	if ctx.verbose {
		ctx.logCb("%smarshalOptionalList: %s\n", strings.Repeat(" ", int(depth.idt)*2), sourceType.Type.Name())
	}

	if sourceValue.IsNil() {
		return nil
	}

	if sourceType.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
		// dynamic element: write a single offset pointing past the offset header
		encoder.EncodeOffset(4)
	}

	if err := ctx.marshalType(sourceType.ElemDesc, sourceValue.Elem(), encoder, depth); err != nil {
		return sszutils.ErrorWithPathf(err, "[0]")
	}
	return nil
}

// checkBigIntLimit enforces a static ssz-max on a big.Int payload (1 sign byte +
// magnitude), matching marshalBigInt. A limit stated through a dynssz-max is
// resolved when the descriptor is built, so it bounds the value exactly as a
// static one does: both are the author's declaration of what the type holds.
func checkBigIntLimit(t *ssztypes.TypeDescriptor, magLen int) error {
	if t.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 {
		if payloadLen := uint64(1 + magLen); payloadLen > t.Limit {
			return sszutils.NewSszErrorf(sszutils.ErrListTooBig, "big.Int payload length %d exceeds maximum %d", payloadLen, t.Limit)
		}
	}
	return nil
}

// bigIntLimitBytes reports the maximum encoded payload length (sign byte plus
// magnitude) enforced by checkBigIntLimit, so a decoder can apply it as a read
// cap instead of validating after the fact.
func bigIntLimitBytes(t *ssztypes.TypeDescriptor) (int, bool) {
	if t.SszTypeFlags&ssztypes.SszTypeFlagHasLimit == 0 {
		return 0, false
	}
	if t.Limit > math.MaxInt {
		return 0, false
	}
	return int(t.Limit), true
}

// marshalBigInt marshals a BigInt by marshaling its data field as the wrapped type.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing big int field metadata
//   - sourceValue: The reflect.Value of the big int to encode
//   - encoder: The encoder instance used to write SSZ-encoded data
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if any field encoding fails
//
// The function validates that the Data field is present and marshals the wrapped value using its type descriptor.
func (ctx *ReflectionCtx) marshalBigInt(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, encoder sszutils.Encoder, depth reflectionDepth) error {
	if ctx.verbose {
		ctx.logCb("%smarshalBigInt: %s\n", strings.Repeat(" ", int(depth.idt)*2), sourceType.Type.Name())
	}

	bigInt, isBigInt := sourceValue.Interface().(big.Int)
	if !isBigInt {
		return sszutils.ErrBigIntTypeExpectedFn(sourceType.Type.Name())
	}
	// sign byte (0 = non-negative, 1 = negative) followed by the big-endian magnitude
	signByte := byte(0)
	if bigInt.Sign() < 0 {
		signByte = 1
	}
	mag := bigInt.Bytes()

	if err := checkBigIntLimit(sourceType, len(mag)); err != nil {
		return err
	}

	encoder.EncodeUint8(signByte)
	encoder.EncodeBytes(mag)

	return nil
}

// marshalBulkElements encodes the first n elements of value as one block when
// bulkElements allows it, and returns how many it encoded.
func (ctx *ReflectionCtx) marshalBulkElements(elem *ssztypes.TypeDescriptor, value reflect.Value, n int, encoder sszutils.Encoder) int {
	ptr := ctx.bulkElements(elem, value)
	if ptr == nil || n == 0 {
		return 0
	}
	if elem.SszType == ssztypes.SszUint64Type {
		sszutils.EncodeUint64Slice(encoder, unsafe.Slice((*uint64)(ptr), n))
	} else {
		encoder.EncodeBytes(unsafe.Slice((*byte)(ptr), n*int(value.Type().Elem().Size())))
	}
	return n
}
