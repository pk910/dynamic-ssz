// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package reflection

import (
	"math"
	"math/big"
	"reflect"

	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// delegatedSize validates a size reported by a type's own sizer. A negative
// size would drive the offset table below its own start, and a size past the
// SSZ size limit is one no encoding can refer to: both are refused here, where
// the reported size enters the size domain.
func delegatedSize(desc *ssztypes.TypeDescriptor, size int) (int64, error) {
	if size < 0 {
		return 0, sszutils.NewSszErrorf(sszutils.ErrSszSizeExceeded, "sizer of %v returned %d: no size it can represent", desc.Type, size)
	}
	if size > sszutils.MaxSszSize {
		return 0, sszutils.NewSszErrorf(sszutils.SizeLimitSentinel(uint64(size)), "sizer of %v returned size %d, past the SSZ size limit", desc.Type, size)
	}
	return int64(size), nil
}

// isPlainByteList reports whether desc is a list of bytes whose size is its
// length and nothing else: no pointer to follow, no view, no method of its own
// that answers for it and no place in a recursive cycle.
func isPlainByteList(desc *ssztypes.TypeDescriptor) bool {
	// A type with its own SSZ methods may be described without its element, so
	// the methods are ruled out first.
	return desc.SszCompatFlags == 0 &&
		(desc.SszType == ssztypes.SszListType || desc.SszType == ssztypes.SszProgressiveListType) &&
		desc.ElemDesc.SszType == ssztypes.SszUint8Type &&
		desc.GoTypeFlags&(ssztypes.GoTypeFlagIsPointer|ssztypes.GoTypeFlagIsView) == 0 &&
		desc.SszTypeFlags&ssztypes.SszTypeFlagRecursionMember == 0
}

// listItemSize is getSszValueSize for the items of a list of dynamic items.
// A list of plain byte lists (the transactions of a block) is sized by the
// length of each item, without the walk into it; byteItems is
// isPlainByteList(desc), asked once per list. An item past its limit takes
// the walk, which reports it.
func (ctx *ReflectionCtx) listItemSize(desc *ssztypes.TypeDescriptor, byteItems bool, item reflect.Value, depth reflectionDepth) (int64, error) {
	if byteItems {
		size := uint64(item.Len())
		if size <= sszutils.MaxSszSize && (desc.SszTypeFlags&ssztypes.SszTypeFlagHasLimit == 0 || size <= desc.Limit) {
			return int64(size), nil
		}
	}
	return ctx.getSszValueSize(desc, item, depth)
}

// getSszValueSize calculates the exact SSZ-encoded size of a value.
//
// This internal function is used by SizeSSZ to determine buffer requirements for serialization.
// It recursively traverses the value structure, calculating sizes based on SSZ encoding rules:
//   - Fixed-size types have predetermined sizes
//   - Dynamic types require 4-byte offset markers plus their content size
//   - Arrays multiply element size by length
//   - Slices account for actual length and any padding from size hints
//
// The function optimizes performance by delegating to the type's own SizeSSZ when:
//   - The type implements sszutils.FastsszSizer
//   - The type and all nested types have static sizes (no dynamic spec values)
//
// Parameters:
//   - targetType: The TypeDescriptor containing type metadata and size information
//   - targetValue: The reflect.Value containing the actual data to size
//
// Returns:
//   - int64: The exact number of bytes needed to encode this value
//   - error: An error if sizing fails (e.g., slice exceeds maximum size)
//
// Special handling:
//   - Nil pointers are sized as zero-valued instances
//   - Dynamic slices include padding for size hint compliance
//   - Struct fields are sized based on their static/dynamic nature
func (ctx *ReflectionCtx) getSszValueSize(targetType *ssztypes.TypeDescriptor, targetValue reflect.Value, depth reflectionDepth) (int64, error) { //nolint:gocyclo // SSZ size computation handles many type cases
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
			return 0, sszutils.ErrMaxDepthExceededFn(ctx.maxDepth)
		}
	}
	depth.idt++

	// Accumulated in uint64: the descriptor-build guards bound static sizes,
	// but products and sums with runtime lengths can still exceed the platform
	// integer range and must be rejected instead of wrapping.
	staticSize := uint64(0)

	if targetType.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && targetType.SszType != ssztypes.SszOptionalType && targetType.SszType != ssztypes.SszOptionalListType {
		if targetValue.IsNil() {
			targetValue = reflect.New(targetType.Type.Elem()).Elem()
		} else {
			targetValue = targetValue.Elem()
		}
	}

	// Try DynamicViewSizer first - it takes precedence over all other methods.
	// This supports fork-dependent SSZ schemas where generated code handles
	// different view types. If the method returns nil, fall through to
	// other sizing methods.
	isView := targetType.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if isView {
		// Under no-delegation the view schema is sized by reflection instead of
		// the type's own generated view method; skip the delegation but stay in
		// the isView branch so the reflection walk takes over. A custom type
		// has no structure to walk and always delegates.
		if (!ctx.noDelegation || targetType.SszType == ssztypes.SszCustomType) && targetType.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewSizer != 0 {
			if sizer, ok := getPtr(targetValue).Interface().(sszutils.DynamicViewSizer); ok {
				if sizeFn := sizer.SizeSSZDynView(*targetType.CodegenInfo); sizeFn != nil {
					return delegatedSize(targetType, sizeFn(ctx.ds))
				}
			}
		}
	} else if targetType.SszCompatFlags != 0 || targetType.SszType == ssztypes.SszCustomType {
		// Fast path: skip compat interface checks for types that don't implement any
		useFastSsz := !ctx.noFastSsz && targetType.SszCompatFlags&ssztypes.SszCompatFlagFastsszSizer != 0
		if !useFastSsz && targetType.SszType == ssztypes.SszCustomType {
			// A custom type always delegates, to a static sizer its flags
			// still carry: one that baked a value the spec resolves
			// differently is left out of them.
			useFastSsz = targetType.SszCompatFlags&ssztypes.SszCompatFlagFastsszSizer != 0
		}
		// Custom types prefer their spec-aware dynssz sizer over fastssz.
		if targetType.SszType == ssztypes.SszCustomType && targetType.SszCompatFlags&ssztypes.SszCompatFlagDynamicSizer != 0 {
			useFastSsz = false
		}

		if useFastSsz {
			if sizer, ok := getPtr(targetValue).Interface().(sszutils.FastsszSizer); ok {
				return delegatedSize(targetType, sizer.SizeSSZ())
			}
		}

		if targetType.SszCompatFlags&ssztypes.SszCompatFlagDynamicSizer != 0 &&
			(!ctx.noDelegation || targetType.SszType == ssztypes.SszCustomType) {
			if sizer, ok := getPtr(targetValue).Interface().(sszutils.DynamicSizer); ok {
				return delegatedSize(targetType, sizer.SizeSSZDyn(ctx.ds))
			}
		}
	}

	switch targetType.SszType {
	case ssztypes.SszTypeWrapperType:
		// Extract the wrapped value field from the TypeWrapper
		dataField := targetValue.Field(int(targetType.WrapperFieldIndex))

		// Calculate size for the wrapped value using its type descriptor
		size, err := ctx.getSszValueSize(targetType.ElemDesc, dataField, depth)
		if err != nil {
			return 0, err
		}
		staticSize = uint64(size)
	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		sizeFields := targetType.ContainerDesc.Fields
		for i := 0; i < len(sizeFields); i++ {
			fieldType := &sizeFields[i]
			fieldValue := targetValue.Field(int(fieldType.FieldIndex))

			if fieldType.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
				size, err := ctx.getSszValueSize(fieldType.Type, fieldValue, depth)
				if err != nil {
					return 0, sszutils.ErrorWithPath(err, fieldType.Name)
				}

				// dynamic field, add 4 bytes for offset
				staticSize += uint64(size) + 4
			} else {
				// static field
				staticSize += uint64(fieldType.Type.Size)
			}
		}
	case ssztypes.SszVectorType, ssztypes.SszBitvectorType:
		// Over-length slices cannot be serialized (arrays are truncated to the
		// declared length instead, matching marshal/HTR), so reject them like
		// marshal does rather than returning a size it will never produce.
		if targetType.Kind != reflect.Array && int64(targetValue.Len()) > targetType.Len {
			return 0, sszutils.ErrVectorLengthFn(targetValue.Len(), targetType.Len)
		}

		fieldType := targetType.ElemDesc
		switch {
		case fieldType.SszType == ssztypes.SszUint8Type:
			staticSize = uint64(targetType.Len)
		case fieldType.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0:
			// vector with dynamic size items, so we have to go through each item
			if targetType.Len > math.MaxInt {
				return 0, sszutils.ErrPlatformOverflowWidthFn("vector length", uint64(targetType.Len))
			}
			dataLen := targetValue.Len()
			if targetType.Kind == reflect.Array && int64(dataLen) > targetType.Len {
				dataLen = int(targetType.Len)
			}

			for i := 0; i < dataLen; i++ {
				size, err := ctx.getSszValueSize(fieldType, targetValue.Index(i), depth)
				if err != nil {
					return 0, sszutils.ErrorWithPathf(err, "[%d]", i)
				}
				// add 4 bytes for offset in dynamic array
				staticSize += uint64(size) + 4
			}

			if int64(dataLen) < targetType.Len {
				appendZero := targetType.Len - int64(dataLen)
				zeroVal := newZeroElem(fieldType)
				size, err := ctx.getSszValueSize(fieldType, zeroVal, depth)
				if err != nil {
					return 0, sszutils.ErrorWithPathf(err, "[+%d:%d]", dataLen, int64(dataLen)+appendZero-1)
				}

				staticSize += (uint64(size) + 4) * uint64(appendZero)
			}
		default:
			dataLen := targetValue.Len()

			if dataLen > 0 {
				size, err := ctx.getSszValueSize(fieldType, targetValue.Index(0), depth)
				if err != nil {
					return 0, sszutils.ErrorWithPathf(err, "[0:%d]", dataLen-1)
				}

				staticSize = uint64(size) * uint64(targetType.Len)
			} else {
				zeroVal := newZeroElem(fieldType)
				size, err := ctx.getSszValueSize(fieldType, zeroVal, depth)
				if err != nil {
					return 0, sszutils.ErrorWithPathf(err, "[+0:%d]", targetType.Len-1)
				}

				staticSize += uint64(size) * uint64(targetType.Len)
			}
		}
	case ssztypes.SszListType, ssztypes.SszBitlistType, ssztypes.SszProgressiveListType, ssztypes.SszProgressiveBitlistType:
		fieldType := targetType.ElemDesc
		sliceLen := targetValue.Len()

		// Every element occupies at least one byte, so a list of more than
		// MaxSszSize elements has no encoding whatever its element width. The
		// count is runtime data rather than a declaration, so it is bounded
		// here, where it enters: every size product below then stays inside
		// the unsigned range, since both terms are bounded by the limit.
		if uint64(sliceLen) > sszutils.MaxSszSize {
			return 0, sszutils.ErrListLengthFn(sliceLen, sszutils.MaxSszSize)
		}

		// Enforce ssz-max like marshalList: a list longer than its limit cannot be
		// serialized, so return the same error instead of a size for an
		// un-encodable value. Bitlists count bits, not elements, and are limited on
		// their own encode path, so they are excluded here.
		if (targetType.SszType == ssztypes.SszListType || targetType.SszType == ssztypes.SszProgressiveListType) &&
			targetType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 && uint64(sliceLen) > targetType.Limit {
			return 0, sszutils.ErrListLengthFn(sliceLen, targetType.Limit)
		}

		if sliceLen > 0 {
			switch {
			case fieldType.SszType == ssztypes.SszUint8Type:
				staticSize = uint64(sliceLen)
			case fieldType.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0:
				// slice with dynamic size items, so we have to go through each item
				byteItems := isPlainByteList(fieldType)
				for i := 0; i < sliceLen; i++ {
					size, err := ctx.listItemSize(fieldType, byteItems, targetValue.Index(i), depth)
					if err != nil {
						return 0, sszutils.ErrorWithPathf(err, "[%d]", i)
					}
					// add 4 bytes for offset in dynamic slice
					staticSize += uint64(size) + 4
				}
			default:
				staticSize = uint64(fieldType.Size) * uint64(sliceLen)
			}
		} else if targetType.SszType == ssztypes.SszBitlistType || targetType.SszType == ssztypes.SszProgressiveBitlistType {
			// empty bitlists are marshaled as a single 0x01 termination byte
			// (see marshalBitlist), so account for that extra byte here as well
			staticSize = 1
		}
	case ssztypes.SszUnionType:
		// Union: 1 byte for selector + size of the data; the None option is the
		// bare selector byte.
		variant := uint8(targetValue.Field(0).Uint())
		dataField := targetValue.Field(1)

		if variant == 0 && targetType.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
			if !dataField.IsNil() {
				return 0, sszutils.ErrUnionTypeMismatchFn()
			}
			staticSize = 1
			break
		}

		variantDesc, ok := targetType.UnionVariants[variant]
		if !ok {
			return 0, sszutils.ErrInvalidUnionVariantFn()
		}
		if dataField.IsNil() {
			return 0, sszutils.ErrUnionTypeMismatchFn()
		}
		if dataField.Elem().Type() != variantDesc.Type {
			return 0, sszutils.ErrUnionTypeMismatchFn()
		}

		dataSize, err := ctx.getSszValueSize(variantDesc, dataField.Elem(), depth)
		if err != nil {
			return 0, sszutils.ErrorWithPathf(err, "[v:%d]", variant)
		}

		staticSize = 1 + uint64(dataSize)

	case ssztypes.SszCompatibleUnionType:
		// CompatibleUnion: 1 byte for selector + size of the data
		variant := uint8(targetValue.Field(0).Uint())
		dataField := targetValue.Field(1)

		// Get the variant descriptor
		variantDesc, ok := targetType.UnionVariants[variant]
		if !ok {
			return 0, sszutils.ErrInvalidUnionVariantFn()
		}

		// A nil data interface cannot carry the selected variant's value.
		if dataField.IsNil() {
			return 0, sszutils.ErrUnionTypeMismatchFn()
		}
		if dataField.Elem().Type() != variantDesc.Type {
			return 0, sszutils.ErrUnionTypeMismatchFn()
		}

		// Calculate size of the data
		dataSize, err := ctx.getSszValueSize(variantDesc, dataField.Elem(), depth)
		if err != nil {
			return 0, sszutils.ErrorWithPathf(err, "[v:%d]", variant)
		}

		staticSize = 1 + uint64(dataSize) // 1 byte selector + data size

	// primitive types
	case ssztypes.SszBoolType:
		staticSize = 1
	case ssztypes.SszUint8Type:
		staticSize = 1
	case ssztypes.SszUint16Type:
		staticSize = 2
	case ssztypes.SszUint32Type:
		staticSize = 4
	case ssztypes.SszUint64Type:
		staticSize = 8
	case ssztypes.SszUint128Type:
		staticSize = 16
	case ssztypes.SszUint256Type:
		staticSize = 32

	// extended types
	case ssztypes.SszInt8Type:
		staticSize = 1
	case ssztypes.SszInt16Type:
		staticSize = 2
	case ssztypes.SszInt32Type:
		staticSize = 4
	case ssztypes.SszInt64Type:
		staticSize = 8
	case ssztypes.SszFloat32Type:
		staticSize = 4
	case ssztypes.SszFloat64Type:
		staticSize = 8
	case ssztypes.SszOptionalType:
		if targetValue.IsNil() {
			staticSize = 1
		} else {
			// Calculate size of the data
			dataSize, err := ctx.getSszValueSize(targetType.ElemDesc, targetValue.Elem(), depth)
			if err != nil {
				return 0, err
			}

			staticSize = uint64(dataSize) + 1 // data size + 1 byte availability
		}
	case ssztypes.SszOptionalListType:
		// canonical List[T, 1]: empty for nil, one element otherwise
		if !targetValue.IsNil() {
			dataSize, err := ctx.getSszValueSize(targetType.ElemDesc, targetValue.Elem(), depth)
			if err != nil {
				return 0, sszutils.ErrorWithPathf(err, "[0]")
			}

			staticSize = uint64(dataSize)
			if targetType.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
				staticSize += 4 // single offset header for dynamic element
			}
		}
	case ssztypes.SszBigIntType:
		bigInt, isBigInt := targetValue.Interface().(big.Int)
		if !isBigInt {
			return 0, sszutils.ErrBigIntTypeExpectedFn(targetType.Type.Name())
		}
		mag := bigInt.Bytes()
		if err := checkBigIntLimit(targetType, len(mag)); err != nil {
			return 0, err
		}
		staticSize = uint64(1 + len(mag))

	default:
		return 0, unservedTypeError(targetType, opSize)
	}

	// The accumulated size is a size like any other: a value whose encoding no
	// 32-bit offset can address is refused here, where the terms are summed,
	// and not only at each delegate that reported one.
	if staticSize > sszutils.MaxSszSize {
		return 0, sszutils.NewSszErrorf(sszutils.SizeLimitSentinel(staticSize), "SSZ size %d exceeds the SSZ size limit", staticSize)
	}

	return int64(staticSize), nil
}
