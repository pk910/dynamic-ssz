// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package reflection

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"
	"time"
	"unsafe"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// buildRootFromType is the core recursive function for computing hash tree roots of Go values.
//
// This function serves as the primary dispatcher within the hashing process, handling both
// primitive and composite types. It uses the TypeDescriptor's metadata to determine the most
// efficient hashing path, automatically leveraging fastssz when possible for optimal performance.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing optimized metadata about the type to hash
//   - sourceValue: The reflect.Value holding the data to be hashed
//   - hh: The Hasher instance managing the hash computation state
//   - pack: Whether the enclosing scope packs the value with its neighbours
//   - depth: Indentation level for verbose logging (when enabled)
//
// Returns:
//   - error: An error if hashing fails
//
// The function handles:
//   - Automatic nil pointer dereferencing
//   - Delegation to a type's own HashTreeRootWith or HashTreeRoot
//   - Special handling for Bitlist types
//   - Primitive type hashing (bool, uint8, uint16, uint32, uint64)
//   - Delegation to specialized functions for composite types (structs, arrays, slices)
func (ctx *ReflectionCtx) buildRootFromType(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, pack bool, depth reflectionDepth) error { //nolint:gocyclo // SSZ hash tree root builder handles many type cases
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
		isFastsszHasher := sourceType.SszCompatFlags&(ssztypes.SszCompatFlagFastsszHashRoot|ssztypes.SszCompatFlagFastsszHashRootWith) != 0
		hasDynamicSize := sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasDynamicSize != 0
		hasDynamicMax := sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasDynamicMax != 0
		useFastSsz := !ctx.noFastSsz && isFastsszHasher && !hasDynamicSize && !hasDynamicMax
		hashIndex := hh.CurrentIndex()
		ctx.logCb("%stype: %s\t kind: %v\t fastssz: %v (compat: %v/ dynamic: %v/%v)\t index: %v\n", strings.Repeat(" ", int(depth.idt)*2), sourceType.Type.Name(), sourceType.Kind, useFastSsz, isFastsszHasher, hasDynamicSize, hasDynamicMax, hashIndex)
	}

	// Try DynamicViewHashRoot first - it takes precedence over all other methods.
	// This supports fork-dependent SSZ schemas where generated code handles
	// different view types. If the method returns nil, fall through to
	// other hashing methods.
	//
	// A composite delegate leaves one root, so nothing follows it. A
	// basic-shaped or custom delegate outside a packed scope may leave only
	// its packed bytes and is padded to a leaf afterwards; inside a packed
	// scope the walker packs its Put* calls, and it must leave exactly the
	// element's packed bytes. The shape test runs only once a delegate is
	// called: this function runs for every value walked.
	padDelegate := func() bool {
		return !pack && (packedElemSize(sourceType) > 0 || sourceType.SszType == ssztypes.SszCustomType)
	}
	isView := sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if isView {
		// Under no-delegation the view schema is hashed by reflection instead of
		// the type's own generated view method; skip the delegation but stay in
		// the isView branch so the reflection walk (not the plain compat methods)
		// takes over.
		if !ctx.noDelegation && sourceType.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewHashRoot != 0 {
			if viewHasher, ok := getPtr(sourceValue).Interface().(sszutils.DynamicViewHashRoot); ok {
				if hashFn := viewHasher.HashTreeRootWithDynView(*sourceType.CodegenInfo); hashFn != nil {
					if err := hashFn(ctx.ds, hh); err != nil {
						return err
					}
					if padDelegate() {
						hh.FillUpTo32()
					}

					if ctx.verbose {
						ctx.logCb("%shash: 0x%x\n", strings.Repeat(" ", int(depth.idt)*2), hh.Hash())
					}

					return nil
				}
			}
		}
	} else if sourceType.SszCompatFlags != 0 || sourceType.SszType == ssztypes.SszCustomType {
		// Fast path: skip compat interface checks for types that don't implement any
		isFastsszHasher := sourceType.SszCompatFlags&(ssztypes.SszCompatFlagFastsszHashRoot|ssztypes.SszCompatFlagFastsszHashRootWith) != 0
		useDynamicHashRoot := sourceType.SszCompatFlags&ssztypes.SszCompatFlagDynamicHashRoot != 0
		hasDynamicSpec := sourceType.SszTypeFlags&(ssztypes.SszTypeFlagHasDynamicSize|ssztypes.SszTypeFlagHasDynamicMax) != 0
		useFastSsz := !ctx.noFastSsz && isFastsszHasher && !hasDynamicSpec
		if !useFastSsz && sourceType.SszType == ssztypes.SszCustomType {
			useFastSsz = true
		}
		// Custom types prefer their spec-aware dynssz hasher over fastssz (and the
		// fastssz HashTreeRootWith), since fastssz bakes in preset values.
		if sourceType.SszType == ssztypes.SszCustomType && useDynamicHashRoot {
			useFastSsz = false
		}
		if ctx.noDelegation && sourceType.SszType != ssztypes.SszCustomType {
			useDynamicHashRoot = false
		}

		if useFastSsz {
			sourceValuePtr := getPtr(sourceValue)

			if sourceType.SszCompatFlags&ssztypes.SszCompatFlagFastsszHashRootWith != 0 && sourceType.HashTreeRootWithMethod != nil {
				// A method over a walker interface without ChunkSize lays out
				// chunks of sszutils.DefaultChunkSize bytes, so it has no root
				// under a walker of another chunk size.
				if sourceType.SszCompatFlags&ssztypes.SszCompatFlagFixedChunkHashRootWith != 0 && hh.ChunkSize() != sszutils.DefaultChunkSize {
					return sszutils.NewSszErrorf(sszutils.ErrChunkSizeMismatch, "%s has a HashTreeRootWith over a walker interface without ChunkSize, which lays out %d-byte chunks", sourceType.Type, sszutils.DefaultChunkSize)
				}
				results := sourceType.HashTreeRootWithMethod.Func.Call([]reflect.Value{sourceValuePtr, reflect.ValueOf(hh)})
				if len(results) > 0 && !results[0].IsNil() {
					// The compat gate only admits methods whose return type is
					// assignable to error, so the assertion always holds.
					callErr, _ := results[0].Interface().(error)
					return fmt.Errorf("failed HashTreeRootWith: %w", callErr)
				}
				if padDelegate() {
					hh.FillUpTo32()
				}

				return nil
			}

			// The argument-less HashTreeRoot computes its root on its own,
			// with SHA256. A custom type answers for its root whatever it
			// does to produce it, and a root that takes no hashing is the
			// same under every hash. Any other type is hashed under another
			// hash by its spec-aware method, which takes the walker, and has
			// no root there without one. A type with a size or limit
			// expression is not one generated code hashes by this method, so
			// it is walked there as generated code walks it.
			rootHasher, ok := sourceValuePtr.Interface().(sszutils.FastsszHashRoot)
			if ok && sourceType.SszType != ssztypes.SszCustomType && !sourceType.RootIsChunk() &&
				!hasher.AlgorithmOf(hh).Compatible(hasher.SHA256) {
				hasExpr := sourceType.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0
				if !useDynamicHashRoot && !hasExpr {
					return sszutils.NewSszErrorf(sszutils.ErrHashAlgorithmMismatch, "%s has only an argument-less HashTreeRoot(), which hashes with SHA256", sourceType.Type)
				}
				ok = false
			}
			if ok {
				hashBytes, err := rootHasher.HashTreeRoot()
				if err != nil {
					return fmt.Errorf("failed HashTreeRoot: %w", err)
				}

				if pack {
					// The root of a basic value is its packed bytes padded to
					// a chunk, so the packed bytes are its prefix; a custom
					// type of a basic size promises the same layout.
					hh.Append(hashBytes[:sourceType.Size])
					return nil
				}
				hh.PutBytes(hashBytes[:])
				return nil
			}
		}

		if useDynamicHashRoot {
			if hasher, ok := getPtr(sourceValue).Interface().(sszutils.DynamicHashRoot); ok {
				err := hasher.HashTreeRootWithDyn(ctx.ds, hh)
				if err != nil {
					return fmt.Errorf("failed HashTreeRootDyn: %w", err)
				}
				if padDelegate() {
					hh.FillUpTo32()
				}

				return nil
			}
		}
	}

	// Route to appropriate handler based on type
	switch sourceType.SszType {
	case ssztypes.SszTypeWrapperType:
		err := ctx.buildRootFromTypeWrapper(sourceType, sourceValue, hh, pack, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszContainerType:
		err := ctx.buildRootFromContainer(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszProgressiveContainerType:
		err := ctx.buildRootFromProgressiveContainer(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszVectorType, ssztypes.SszBitvectorType:
		err := ctx.buildRootFromVector(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszListType, ssztypes.SszProgressiveListType:
		err := ctx.buildRootFromList(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType:
		err := ctx.buildRootFromBitlist(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszCompatibleUnionType:
		err := ctx.buildRootFromCompatibleUnion(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszUnionType:
		err := ctx.buildRootFromUnion(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}

	case ssztypes.SszBoolType:
		if pack {
			hh.AppendBool(sourceValue.Bool())
		} else {
			hh.PutBool(sourceValue.Bool())
		}
	case ssztypes.SszUint8Type:
		if pack {
			hh.AppendUint8(uint8(sourceValue.Uint()))
		} else {
			hh.PutUint8(uint8(sourceValue.Uint()))
		}
	case ssztypes.SszUint16Type:
		if pack {
			hh.AppendUint16(uint16(sourceValue.Uint()))
		} else {
			hh.PutUint16(uint16(sourceValue.Uint()))
		}
	case ssztypes.SszUint32Type:
		if pack {
			hh.AppendUint32(uint32(sourceValue.Uint()))
		} else {
			hh.PutUint32(uint32(sourceValue.Uint()))
		}
	case ssztypes.SszUint64Type:
		var uintVal uint64
		if sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0 {
			timeVal, isTime := sourceValue.Interface().(time.Time)
			if !isTime {
				return sszutils.ErrTimeTypeExpectedFn(sourceType.Type.Name())
			}
			uintVal = uint64(timeVal.Unix())
		} else {
			uintVal = sourceValue.Uint()
		}
		if pack {
			hh.AppendUint64(uintVal)
		} else {
			hh.PutUint64(uintVal)
		}
	case ssztypes.SszUint128Type, ssztypes.SszUint256Type:
		err := ctx.buildRootFromLargeUint(sourceType, sourceValue, hh, pack, depth)
		if err != nil {
			return err
		}

	// extended types
	case ssztypes.SszInt8Type:
		if pack {
			hh.AppendUint8(uint8(sourceValue.Int()))
		} else {
			hh.PutUint8(uint8(sourceValue.Int()))
		}
	case ssztypes.SszInt16Type:
		if pack {
			hh.AppendUint16(uint16(sourceValue.Int()))
		} else {
			hh.PutUint16(uint16(sourceValue.Int()))
		}
	case ssztypes.SszInt32Type:
		if pack {
			hh.AppendUint32(uint32(sourceValue.Int()))
		} else {
			hh.PutUint32(uint32(sourceValue.Int()))
		}
	case ssztypes.SszInt64Type:
		if pack {
			hh.AppendUint64(uint64(sourceValue.Int()))
		} else {
			hh.PutUint64(uint64(sourceValue.Int()))
		}
	case ssztypes.SszFloat32Type:
		// Convert (not Float(), which widens to float64 and normalizes a signaling
		// NaN's payload) preserves the exact bits, matching the generated code.
		f32, _ := sourceValue.Convert(float32Type).Interface().(float32)
		if pack {
			hh.AppendUint32(math.Float32bits(f32))
		} else {
			hh.PutUint32(math.Float32bits(f32))
		}
	case ssztypes.SszFloat64Type:
		if pack {
			hh.AppendUint64(math.Float64bits(sourceValue.Float()))
		} else {
			hh.PutUint64(math.Float64bits(sourceValue.Float()))
		}
	case ssztypes.SszOptionalType, ssztypes.SszOptionalListType:
		err := ctx.buildRootFromOptional(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}
	case ssztypes.SszBigIntType:
		err := ctx.buildRootFromBigInt(sourceType, sourceValue, hh, depth)
		if err != nil {
			return err
		}
	default:
		return sszutils.ErrUnknownTypeFn(sourceType)
	}

	if ctx.verbose {
		ctx.logCb("%shash: 0x%x\n", strings.Repeat(" ", int(depth.idt)*2), hh.Hash())
	}

	return nil
}

// buildRootFromTypeWrapper builds hash tree root from a TypeWrapper by extracting its data field
//
// Parameters:
//   - sourceType: The TypeDescriptor containing wrapper field metadata
//   - sourceValue: The reflect.Value of the wrapper to hash
//   - hh: The Hasher instance for hash computation
//   - pack: Whether the enclosing scope packs the value with its neighbours
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if hashing fails
//
// The function extracts the Data field from the TypeWrapper and builds the hash tree root for the wrapped value using its type descriptor.
func (ctx *ReflectionCtx) buildRootFromTypeWrapper(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, pack bool, depth reflectionDepth) error {
	if ctx.verbose {
		ctx.logCb("%sbuildRootFromTypeWrapper: %s\n", strings.Repeat(" ", int(depth.idt)*2), sourceType.Type.Name())
	}

	// Extract the wrapped value field from the TypeWrapper
	dataField := sourceValue.Field(int(sourceType.WrapperFieldIndex))

	// Build hash tree root for the wrapped value using its type descriptor
	return ctx.buildRootFromType(sourceType.ElemDesc, dataField, hh, pack, depth)
}

// buildRootFromLargeUint handles hashing of large uint types.
//
// Large uint types are hashed as follows:
//   - Uint128: Hashed as a single 16-byte value
//   - Uint256: Hashed as a single 32-byte value
//
// The function uses the pre-computed TypeDescriptor to efficiently iterate through
// the array without repeated reflection calls.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing array metadata
//   - sourceValue: The reflect.Value of the array to hash
//   - hh: The Hasher instance for hash computation
//   - pack: Whether the enclosing scope packs the value with its neighbours
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if hashing fails
func (ctx *ReflectionCtx) buildRootFromLargeUint(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, pack bool, _ reflectionDepth) error {
	// Handle unaddressable arrays
	if !sourceValue.CanAddr() && sourceValue.Kind() == reflect.Array {
		// workaround for unaddressable static arrays
		sourceValPtr := reflect.New(sourceValue.Type())
		sourceValPtr.Elem().Set(sourceValue)
		sourceValue = sourceValPtr.Elem()
	}

	sourceLen := int64(sourceValue.Len())
	expectedLen := sourceType.Size / sourceType.ElemDesc.Size
	if sourceLen > expectedLen {
		return sszutils.ErrVectorLengthFn(sourceLen, expectedLen)
	}
	// A short slice is zero-padded to the full large-uint width, matching the
	// marshal paths and the generated hash tree root (which all pad rather than
	// reject). Padding to Size keeps the packed layout correct even when pack
	// is set (no trailing FillUpTo32 to absorb a short value).

	isUint64 := sourceType.ElemDesc.Kind == reflect.Uint64
	if isUint64 {
		for i := 0; i < int(sourceType.Size/8); i++ {
			if int64(i) < sourceLen {
				hh.AppendUint64(sourceValue.Index(i).Uint())
			} else {
				hh.AppendUint64(0)
			}
		}
	} else {
		b := sourceValue.Bytes()
		hh.Append(b)
		// The subtraction runs in int64 so an over-long value yields a negative
		// pad instead of wrapping (a large-uint width is only ever 16 or 32,
		// but the size is spec-derived and the compiler cannot bound it).
		if pad := sourceType.Size - int64(len(b)); pad > 0 {
			hh.Append(sszutils.ZeroBytes()[:pad])
		}
	}
	if !pack {
		hh.FillUpTo32()
	}

	return nil
}

// buildRootFromContainer computes the hash tree root for ssz containers.
//
// In SSZ, containers are hashed as follows:
//   - Each field is hashed independently to produce a 32-byte root
//   - All field roots are collected in order
//   - The collection is Merkleized to produce the container's root
//
// The function uses the pre-computed TypeDescriptor to efficiently iterate through
// fields without repeated reflection calls.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing container field metadata
//   - sourceValue: The reflect.Value of the container to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if any field hashing fails
//
// The Merkleize call at the end combines all field hashes into the final root
// using binary tree hashing with zero-padding to the next power of two.
func (ctx *ReflectionCtx) buildRootFromContainer(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, depth reflectionDepth) error {
	hashIndex := hh.StartTree(sszutils.TreeTypeNone)

	htrFields := sourceType.ContainerDesc.Fields
	for i := 0; i < len(htrFields); i++ {
		field := &htrFields[i]
		fieldType := field.Type
		// Use FieldIndex to access the runtime struct's field, which may differ
		// from the schema field index when using view descriptors.
		fieldValue := sourceValue.Field(int(field.FieldIndex))

		if ctx.verbose {
			ctx.logCb("%sfield %v\n", strings.Repeat(" ", int(depth.idt)*2), field.Name)
		}

		err := ctx.buildRootFromType(fieldType, fieldValue, hh, false, depth)
		if err != nil {
			return sszutils.ErrorWithPath(err, field.Name)
		}
	}

	hh.Merkleize(hashIndex)

	return nil
}

// buildRootFromProgressiveContainer computes the hash tree root for ssz progressive containers.
//
// In SSZ, containers are hashed as follows:
//   - Each field is hashed independently to produce a 32-byte root
//   - All field roots are collected in order
//   - The collection is Merkleized to produce the container's root
//
// The merkleization is done using the progressive algorithm with active fields mixing.
//
// The function uses the pre-computed TypeDescriptor to efficiently iterate through
// fields without repeated reflection calls.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing container field metadata
//   - sourceValue: The reflect.Value of the container to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if any field hashing fails
//
// The Merkleize call at the end combines all field hashes into the final root
// using binary tree hashing with zero-padding to the next power of two.
func (ctx *ReflectionCtx) buildRootFromProgressiveContainer(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, depth reflectionDepth) error {
	hashIndex := hh.StartTree(sszutils.TreeTypeNone)
	lastActiveField := -1

	progFields := sourceType.ContainerDesc.Fields
	for i := 0; i < len(progFields); i++ {
		field := &progFields[i]

		if int(field.SszIndex) > lastActiveField+1 {
			// fill the gap with empty fields
			for j := lastActiveField + 1; j < int(field.SszIndex); j++ {
				hh.PutUint8(0)
			}
		}

		lastActiveField = int(field.SszIndex)

		fieldType := field.Type
		// Use FieldIndex to access the runtime struct's field, which may differ
		// from the schema field index when using view descriptors.
		fieldValue := sourceValue.Field(int(field.FieldIndex))

		if ctx.verbose {
			ctx.logCb("%sfield %v\n", strings.Repeat(" ", int(depth.idt)*2), field.Name)
		}

		err := ctx.buildRootFromType(fieldType, fieldValue, hh, false, depth)
		if err != nil {
			return sszutils.ErrorWithPath(err, field.Name)
		}
	}

	// Get active fields based on the struct value
	activeFields := ctx.getActiveFields(sourceType)

	// merkleize progressively with active fields
	hh.MerkleizeProgressiveWithActiveFields(hashIndex, activeFields)

	return nil
}

// buildRootFromCompatibleUnion computes the hash tree root for CompatibleUnion values.
//
// The root is mix_in_selector(hash_tree_root(value.data), selector): the
// variant's data root merkleized with the selector value.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing union metadata and variant descriptors
//   - sourceValue: The reflect.Value of the CompatibleUnion to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if hashing fails
func (ctx *ReflectionCtx) buildRootFromCompatibleUnion(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, depth reflectionDepth) error {
	// We know CompatibleUnion has exactly 2 fields: Variant (uint8) and Data (interface{})
	// Field 0 is Variant, Field 1 is Data
	variant := uint8(sourceValue.Field(0).Uint())
	dataField := sourceValue.Field(1)

	// Get the variant descriptor
	variantDesc, ok := sourceType.UnionVariants[variant]
	if !ok {
		return sszutils.ErrInvalidUnionVariantFn()
	}

	// Hash the data root first; the selector is merkleized in below.
	if dataField.IsNil() {
		return sszutils.ErrUnionTypeMismatchFn()
	}
	if dataField.Elem().Type() != variantDesc.Type {
		return sszutils.ErrUnionTypeMismatchFn()
	}
	dataField = dataField.Elem()

	hashIndex := hh.StartTree(sszutils.TreeTypeNone)

	err := ctx.buildRootFromType(variantDesc, dataField, hh, false, depth)
	if err != nil {
		return sszutils.ErrorWithPathf(err, "[v:%d]", variant)
	}

	// mixin the selector
	hh.PutUint8(variant)

	// merkleize
	hh.Merkleize(hashIndex)

	return nil
}

// buildRootFromUnion computes the hash tree root for classic spec unions.
//
// The root is mix_in_selector(hash_tree_root(value.data), selector) with
// 0-based positional selectors; the None option contributes a zero chunk as
// its data root: mix_in_selector(Bytes32(), 0).
//
// Parameters:
//   - sourceType: The TypeDescriptor containing union metadata and variant descriptors
//   - sourceValue: The reflect.Value of the Union to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if hashing fails
func (ctx *ReflectionCtx) buildRootFromUnion(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, depth reflectionDepth) error {
	variant := uint8(sourceValue.Field(0).Uint())
	dataField := sourceValue.Field(1)

	hashIndex := hh.StartTree(sszutils.TreeTypeNone)

	if variant == 0 && sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
		if !dataField.IsNil() {
			return sszutils.ErrUnionTypeMismatchFn()
		}
		hh.PutBytes(sszutils.ZeroBytes()[:32])
		hh.PutUint8(0)
		hh.Merkleize(hashIndex)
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

	err := ctx.buildRootFromType(variantDesc, dataField.Elem(), hh, false, depth)
	if err != nil {
		return sszutils.ErrorWithPathf(err, "[v:%d]", variant)
	}

	hh.PutUint8(variant)
	hh.Merkleize(hashIndex)

	return nil
}

// buildRootFromVector computes the hash tree root for ssz vectors.
//
// Arrays in SSZ are hashed based on their element type:
//   - Byte arrays: Treated as a single value, chunked into 32-byte segments
//   - Other arrays: Each element is hashed individually, then Merkleized
//
// For arrays with max size hints, the function uses MerkleizeWithMixin to include
// the array length in the final hash computation.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing array metadata
//   - sourceValue: The reflect.Value of the array to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if element hashing fails
//
// Special handling:
//   - Byte arrays use PutBytes for efficient chunk-based hashing
//   - Arrays with max size hints include length mixing for proper limits
func (ctx *ReflectionCtx) buildRootFromVector(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, depth reflectionDepth) error {
	vecLen := sourceType.Len
	if vecLen > math.MaxInt {
		return sszutils.ErrPlatformOverflowWidthFn("vector length", uint64(sourceType.Len))
	}

	// A full byte vector is put as it is, as the generated code does: its root
	// is the same, without a scope of its own, and a value of fewer than 32
	// bytes inside a packed scope leaves its packed bytes, as a delegate must.
	// An array is never shorter than its vector, but must be addressable to be
	// read in place; a slice must hold exactly the vector.
	isArray := sourceValue.Kind() == reflect.Array
	if sourceType.GoTypeFlags&(ssztypes.GoTypeFlagIsByteArray|ssztypes.GoTypeFlagIsString) == ssztypes.GoTypeFlagIsByteArray &&
		sourceType.BitSize == 0 && vecLen > 0 &&
		(isArray && sourceValue.CanAddr() || !isArray && sourceValue.Len() == int(vecLen)) {
		hh.PutBytes(sourceValue.Bytes()[:vecLen])
		return nil
	}

	packedSize := packedElemSize(sourceType.ElemDesc)
	packed := packedSize > 0
	treeType := sszutils.TreeTypeBinary | sszutils.TreeTypeUnpacked
	if packed {
		treeType = sszutils.TreeTypeBinary | sszutils.PackedTreeType(packedSize)
	}
	hashIndex := hh.StartTree(treeType)

	sliceLen := sourceValue.Len()
	if int64(sliceLen) > sourceType.Len {
		if sourceType.Kind == reflect.Array {
			sliceLen = int(vecLen)
		} else {
			return sszutils.ErrVectorLengthFn(sliceLen, sourceType.Len)
		}
	}

	appendZero := 0
	if int64(sliceLen) < sourceType.Len {
		appendZero = int(vecLen) - sliceLen
	}

	// For byte arrays, handle as a single unit
	if sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		if !sourceValue.CanAddr() {
			// workaround for unaddressable static arrays
			sourceValPtr := reflect.New(sourceType.Type)
			sourceValPtr.Elem().Set(sourceValue)
			sourceValue = sourceValPtr.Elem()
		}

		var bytes []byte
		if sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
			bytes = []byte(sourceValue.String())[:sliceLen]
		} else {
			bytes = sourceValue.Bytes()[:sliceLen]
		}

		if appendZero > 0 {
			// Pad into a library-owned buffer: an append onto the caller's
			// slice would write the zero bytes into the caller's backing
			// array (and corrupt a sibling field aliasing the same array
			// before it is hashed).
			padded := make([]byte, sliceLen+appendZero)
			copy(padded, bytes)
			bytes = padded
		} else if sourceType.BitSize > 0 && sourceType.BitSize%8 != 0 {
			// check padding bits (only bit-aligned bitvectors have padding bits)
			paddingMask := uint8((uint16(0xff) << (sourceType.BitSize % 8)) & 0xff)
			paddingBits := bytes[len(bytes)-1] & paddingMask
			if paddingBits != 0 {
				return sszutils.ErrBitvectorPaddingFn()
			}
		}

		hh.AppendBytes32(bytes)
	} else {
		// For other types, process each element
		for i := ctx.hashBulkElements(sourceType.ElemDesc, sourceValue, sliceLen, hh); i < sliceLen; i++ {
			fieldValue := sourceValue.Index(i)

			err := ctx.buildRootFromType(sourceType.ElemDesc, fieldValue, hh, packed, depth)
			if err != nil {
				return sszutils.ErrorWithPathf(err, "[%d]", i)
			}
			if (i+1)%256 == 0 {
				hh.Collapse()
			}
		}

		// A bit-sized bitvector stored element-wise has its padding bits in
		// the last element; a shorter value is zero-padded instead.
		if appendZero == 0 && sliceLen > 0 && sourceType.BitSize > 0 && sourceType.BitSize%8 != 0 && bitvectorPaddingBits(sourceType, sourceValue, sliceLen) != 0 {
			return sszutils.ErrBitvectorPaddingFn()
		}

		if appendZero > 0 {
			zeroVal := newZeroElem(sourceType.ElemDesc)

			for i := 0; i < appendZero; i++ {
				err := ctx.buildRootFromType(sourceType.ElemDesc, zeroVal, hh, packed, depth)
				if err != nil {
					return sszutils.ErrorWithPathf(err, "[+%d]", sliceLen+i)
				}
			}
		}
	}

	hh.Merkleize(hashIndex)

	return nil
}

// buildRootFromList computes the hash tree root for ssz lists.
//
// Lists in SSZ are hashed as follows:
//   - Computing the root of the slice contents (as if it were an array)
//   - Mixing the slice length into the final hash for proper domain separation
//
// The function includes optimizations for common types:
//   - Byte slices: Direct appending with chunk padding
//   - Uint64 slices and 32-byte roots: appended as one block
//   - Nested byte arrays: Special handling for [][]byte patterns
//
// Parameters:
//   - sourceType: The TypeDescriptor containing slice metadata and limits
//   - sourceValue: The reflect.Value of the slice to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if element hashing fails
//
// For slices with max size hints, MerkleizeWithMixin ensures the length is
// properly mixed into the root, implementing the SSZ list hashing algorithm.
func (ctx *ReflectionCtx) buildRootFromList(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, depth reflectionDepth) error {
	treeType := sszutils.TreeTypeBinary
	if sourceType.SszType == ssztypes.SszProgressiveListType {
		treeType = sszutils.TreeTypeProgressive
	}
	itemSize := packedElemSize(sourceType.ElemDesc)
	if itemSize > 0 {
		treeType |= sszutils.PackedTreeType(itemSize)
	} else {
		treeType |= sszutils.TreeTypeUnpacked
	}
	hashIndex := hh.StartTree(treeType)

	sliceLen := sourceValue.Len()

	// For byte arrays, handle as a single unit
	if sourceType.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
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

		hh.AppendBytes32(bytes)
	} else {
		// For other types, process each element
		arrayLen := sourceValue.Len()
		first := ctx.hashBulkElements(sourceType.ElemDesc, sourceValue, arrayLen, hh)

		// A long list of elements that are one chunk each is offered to the
		// walker for a parallel walk: the elements are hashed in ranges, each
		// into the walker the range is called with, from the first element
		// of the slice and the descriptor of the list, whose element type is
		// that of the slice. A walk inside a recursive cycle carries its
		// depth and stays on this goroutine.
		pw, parallel := hh.(sszutils.ParallelWalker)
		if parallel && first == 0 && itemSize == 0 && arrayLen >= sszutils.ParallelWalkMin && !ctx.verbose &&
			depth.loop == 0 && sourceValue.Kind() == reflect.Slice && sourceValue.Type().Elem() == sourceType.ElemDesc.Type {
			if err := pw.WalkParallel(arrayLen, sourceValue.UnsafePointer(), sourceType, (*listRanges)(ctx)); err != nil {
				return err
			}
		} else if err := ctx.buildRootFromListRange(sourceType, sourceValue, hh, first, arrayLen, itemSize > 0, depth); err != nil {
			return err
		}
	}

	switch {
	case sourceType.SszType == ssztypes.SszProgressiveListType:
		// A progressive list is unbounded by default, but an explicit ssz-max
		// limit is still enforced here, matching marshal, unmarshal and the
		// generated code.
		if sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 && uint64(sliceLen) > sourceType.Limit {
			return sszutils.ErrListLengthFn(sliceLen, sourceType.Limit)
		}
		hh.MerkleizeProgressiveWithMixin(hashIndex, uint64(sliceLen))
	case sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0:
		// Enforce the element-count limit (matches marshal). The chunk count
		// derived from the buffer is not a valid proxy for packed primitives —
		// several items pack into one chunk, so an over-limit list would pass.
		if uint64(sliceLen) > sourceType.Limit {
			return sszutils.ErrListLengthFn(sliceLen, sourceType.Limit)
		}

		// The chunk count of a packed list is derived from the item size and
		// the chunk size of the walker, that of a composite list is the
		// element limit itself.
		var limit uint64
		if itemSize > 0 {
			limit = sszutils.PackedChunkLimit(hh.ChunkSize(), sourceType.Limit, uint64(sliceLen), uint64(itemSize))
		} else {
			limit = sourceType.Limit
		}
		hh.MerkleizeWithMixin(hashIndex, uint64(sliceLen), limit)
	default:
		// No declared limit. SSZ has no root for such a list -- List[T, N]
		// needs N to merkleize -- so this is an extension, flagged on the
		// descriptor when extended types are off.
		if sourceType.SszTypeFlags&ssztypes.SszTypeFlagNoSszRoot != 0 {
			return ssztypes.NoSszRootError(sourceType)
		}

		// Merkleizing without the mixin would treat it as a vector and lose the
		// length entirely, so values differing only in trailing zeros would
		// share a root. A limit of zero lets the hasher merkleize to the chunks
		// the value actually occupies, and mixing in the length keeps the root
		// tied to the value, matching how a progressive list (unbounded by
		// design) is hashed.
		hh.MerkleizeWithMixin(hashIndex, uint64(sliceLen), 0)
	}

	return nil
}

// listRanges is a ReflectionCtx as the sszutils.RangeHasher of a parallel
// walk: data is the first element of the list and walk its descriptor.
type listRanges ReflectionCtx

// HashRange hashes the elements [from, to) of the list into hh.
func (r *listRanges) HashRange(hh sszutils.HashWalker, data unsafe.Pointer, walk any, from, to int) error {
	ctx := (*ReflectionCtx)(r)
	listType, ok := walk.(*ssztypes.TypeDescriptor)
	if !ok {
		return sszutils.NewSszErrorf(sszutils.ErrTypeMismatch, "parallel walk with %T", walk)
	}
	elemType := listType.ElemDesc.Type
	size := elemType.Size()
	for i := from; i < to; i++ {
		elem := reflect.NewAt(elemType, unsafe.Add(data, uintptr(i)*size)).Elem()
		if err := ctx.buildRootFromType(listType.ElemDesc, elem, hh, false, reflectionDepth{idt: 1}); err != nil {
			return sszutils.ErrorWithPathf(err, "[%d]", i)
		}
		if (i+1)%256 == 0 {
			hh.Collapse()
		}
	}

	return nil
}

// buildRootFromListRange hashes the elements [from, to) of a list into hh.
func (ctx *ReflectionCtx) buildRootFromListRange(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, from, to int, pack bool, depth reflectionDepth) error {
	for i := from; i < to; i++ {
		fieldValue := sourceValue.Index(i)

		err := ctx.buildRootFromType(sourceType.ElemDesc, fieldValue, hh, pack, depth)
		if err != nil {
			return sszutils.ErrorWithPathf(err, "[%d]", i)
		}
		if (i+1)%256 == 0 {
			hh.Collapse()
		}
	}

	return nil
}

// getActiveFields returns the active fields for a progressive container.
// Per the specification: Given a value of type ProgressiveContainer(active_fields)
// return value.__class__.active_fields.
//
// The active fields are determined by the ssz-index tags in the struct definition:
// - The highest ssz-index determines the size of the bitlist
// - Each field with an ssz-index has its corresponding bit set to 1
// - All other bits are set to 0
//
// Parameters:
//   - sourceType: The TypeDescriptor containing progressive container metadata
//
// Returns:
//   - []byte: The active fields bitlist as bytes (≤256 bits, so max 32 bytes)
func (ctx *ReflectionCtx) getActiveFields(sourceType *ssztypes.TypeDescriptor) []byte {
	// Find the highest ssz-index to determine bitlist size
	maxIndex := uint16(0)
	for _, field := range sourceType.ContainerDesc.Fields {
		if field.SszIndex > maxIndex {
			maxIndex = field.SszIndex
		}
	}

	// Create bitlist with enough bytes to hold maxIndex+1 bits
	bytesNeeded := (int(maxIndex) + 8) / 8 // +7 for rounding up, +1 already included in maxIndex
	activeFields := make([]byte, bytesNeeded)

	// Set most significant bit for length bit.
	i := uint8(1 << (maxIndex % 8))
	activeFields[maxIndex/8] |= i

	// Set bit for each field that has an ssz-index
	for _, field := range sourceType.ContainerDesc.Fields {
		byteIndex := field.SszIndex / 8
		bitIndex := field.SszIndex % 8
		if int(byteIndex) < len(activeFields) {
			activeFields[byteIndex] |= (1 << bitIndex)
		}
	}

	return activeFields
}

// buildRootFromBitlist computes the hash tree root for ssz bitlists.
//
// Bitlists in SSZ are hashed as follows:
//   - The bitlist is aligned to the next 32 bytes boundary and padded with zeros
//   - The length of the bitlist is mixed into the final hash for proper domain separation
//
// Parameters:
//   - sourceType: The TypeDescriptor containing bitlist metadata and limits
//   - sourceValue: The reflect.Value of the bitlist to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if bitlist hashing fails
func (ctx *ReflectionCtx) buildRootFromBitlist(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, _ reflectionDepth) error {
	maxSize := uint64(0)
	bytes := sourceValue.Bytes()

	// reject bitlists that are missing their termination bit, consistent with
	// marshalBitlist. Empty/nil bitlists are treated as a 0-bit bitlist.
	if len(bytes) > 0 && bytes[len(bytes)-1] == 0x00 {
		return sszutils.ErrBitlistNotTerminatedFn()
	}

	if sourceType.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 {
		maxSize = sourceType.Limit
	} else {
		// Bitlist[N] needs N to merkleize, so without a limit there is no
		// spec-defined root; deriving one from the value is an extension.
		if sourceType.SszTypeFlags&ssztypes.SszTypeFlagNoSszRoot != 0 {
			return ssztypes.NoSszRootError(sourceType)
		}
		maxSize = uint64(len(bytes)) * 8
	}

	isProgressive := sourceType.SszType == ssztypes.SszProgressiveBitlistType

	// Progressive bitlists must keep all-zero top chunks (the chunk count defines
	// the progressive tree shape), so parse without trailing-zero trimming.
	var bitlist []byte
	var size uint64
	if isProgressive {
		bitlist, size = hasher.ParseProgressiveBitlistWithHasher(hh, bytes)
	} else {
		bitlist, size = hasher.ParseBitlistWithHasher(hh, bytes)
	}
	if size > maxSize {
		return sszutils.ErrBitlistLengthFn(size, maxSize)
	}

	// merkleize the content with mix in length: the bits are packed bytes
	indx := hh.StartTree(sszutils.TreeTypeNone | sszutils.PackedTreeType(1))
	hh.AppendBytes32(bitlist)
	if isProgressive {
		hh.MerkleizeProgressiveWithMixin(indx, size)
	} else {
		hh.MerkleizeWithMixin(indx, size, sszutils.BitlistChunkLimit(hh.ChunkSize(), maxSize))
	}

	return nil
}

// buildRootFromOptional computes the hash tree root for a value that may be
// absent, committing to which:
//   - Merkleize the zero or one value chunks, with a limit of 1
//   - Mix in 1 when the value is present, 0 when it is absent
//
// Both spellings of an optional use it, so they agree on the root and differ
// only on the wire: ssz-type:"optional" writes a presence flag, while
// ssz-type:"optional-list" writes the canonical List[T, 1].
//
// The mixin is what makes the root unambiguous. Without it an absent value and
// a present zero value hash alike -- the absent case contributes a zero chunk,
// and the present case contributes the value's root, which for a zero value is
// that same zero chunk -- so the root could not tell "no value" from "the zero
// value" although the two serialize differently.
//
// Parameters:
//   - sourceType: The TypeDescriptor containing the optional metadata
//   - sourceValue: The reflect.Value of the pointer to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Current nesting depth
//
// Returns:
//   - error: An error if hashing fails
func (ctx *ReflectionCtx) buildRootFromOptional(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, depth reflectionDepth) error {
	packedSize := packedElemSize(sourceType.ElemDesc)
	packed := packedSize > 0
	treeType := sszutils.TreeTypeBinary | sszutils.TreeTypeUnpacked
	if packed {
		treeType = sszutils.TreeTypeBinary | sszutils.PackedTreeType(packedSize)
	}
	hashIndex := hh.StartTree(treeType)

	var present uint64
	if !sourceValue.IsNil() {
		err := ctx.buildRootFromType(sourceType.ElemDesc, sourceValue.Elem(), hh, packed, depth)
		if err != nil {
			return err
		}
		present = 1
	}

	// One value means one chunk, so the limit is 1 like List[T, 1].
	hh.MerkleizeWithMixin(hashIndex, present, 1)

	return nil
}

// buildRootFromBigInt computes the hash tree root for ssz big ints.
//
// Big ints in SSZ are hashed as follows:
//   - The big int is hashed as the bytes of the big int
//
// Parameters:
//   - sourceType: The TypeDescriptor containing big int metadata
//   - sourceValue: The reflect.Value of the big int to hash
//   - hh: The Hasher instance for hash computation
//   - depth: Indentation level for verbose logging
//
// Returns:
//   - error: An error if hashing fails
func (ctx *ReflectionCtx) buildRootFromBigInt(sourceType *ssztypes.TypeDescriptor, sourceValue reflect.Value, hh sszutils.HashWalker, _ reflectionDepth) error {
	bigInt, isBigInt := sourceValue.Interface().(big.Int)
	if !isBigInt {
		return sszutils.ErrBigIntTypeExpectedFn(sourceType.Type.Name())
	}
	// Hash the payload byte length, then the sign byte and big-endian magnitude.
	// Prepending the length keeps it ahead of the trailing-zero chunk padding, so
	// values whose encodings differ only by trailing zeros (e.g. N and N<<8) no
	// longer collide.
	sign := byte(0)
	if bigInt.Sign() < 0 {
		sign = 1
	}
	mag := bigInt.Bytes()

	if err := checkBigIntLimit(sourceType, len(mag)); err != nil {
		return err
	}

	buf := sszutils.MarshalUint64(make([]byte, 0, 9+len(mag)), uint64(1+len(mag)))
	buf = append(buf, sign)
	buf = append(buf, mag...)
	hh.PutBytes(buf)
	return nil
}

// packedElemSize returns the packed byte size of a list, vector or optional
// element, or 0 when each element occupies a chunk of its own: basic values,
// wrappers around them and custom types of a basic size (a power of two up to
// 16 bytes, without a size expression) pack. The size is a property of the
// type, as the SSZ chunk count is.
func packedElemSize(elemDesc *ssztypes.TypeDescriptor) int64 {
	for elemDesc.SszType == ssztypes.SszTypeWrapperType && elemDesc.ElemDesc != nil {
		elemDesc = elemDesc.ElemDesc
	}
	switch {
	case elemDesc.SszType.IsBasic():
		return elemDesc.Size
	case elemDesc.SszType == ssztypes.SszCustomType && elemDesc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagSizerWidth) == 0 &&
		elemDesc.Size > 0 && elemDesc.Size <= 16 && elemDesc.Size&(elemDesc.Size-1) == 0:
		return elemDesc.Size
	default:
		return 0
	}
}

// hashBulkElements appends the first n elements of value as blocks when
// bulkElements allows it, collapsing every 256 elements as the element walk
// does, and returns how many it appended. A byte array is its own root only
// when it fills exactly one chunk of the walker.
func (ctx *ReflectionCtx) hashBulkElements(elem *ssztypes.TypeDescriptor, value reflect.Value, n int, hh sszutils.HashWalker) int {
	isUint64 := elem.SszType == ssztypes.SszUint64Type
	chunk := hh.ChunkSize()
	if n == 0 || (!isUint64 && elem.Size != int64(chunk)) {
		return 0
	}
	ptr := ctx.bulkElements(elem, value)
	if ptr == nil {
		return 0
	}
	for i := 0; i < n; i += 256 {
		end := min(i+256, n)
		if isUint64 {
			sszutils.HashUint64Slice(hh, unsafe.Slice((*uint64)(ptr), n)[i:end])
		} else {
			hh.Append(unsafe.Slice((*byte)(ptr), n*chunk)[i*chunk : end*chunk])
		}
		if end%256 == 0 {
			hh.Collapse()
		}
	}
	return n
}
