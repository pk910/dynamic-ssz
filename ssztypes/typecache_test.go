// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package ssztypes

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/pk910/dynamic-ssz/sszutils"
)

type dummyDynamicSpecs struct {
	specValues map[string]uint64

	// resolveErr makes every resolution fail, standing in for an expression
	// that cannot be evaluated (division by zero, overflow).
	resolveErr error
}

func (d *dummyDynamicSpecs) ResolveSpecValue(name string) (bool, uint64, error) {
	if d.resolveErr != nil {
		return false, 0, d.resolveErr
	}

	value, ok := d.specValues[name]
	return ok, value, nil
}

// Test error cases in TypeCache.GetTypeDescriptor
func TestTypeCache_ErrorCases(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("UnsupportedTypes", func(t *testing.T) {
		unsupportedTypes := []struct {
			name     string
			typ      reflect.Type
			expected string
		}{
			{"int", reflect.TypeOf(int(0)), "signed or unsigned integers with unspecified size are not supported"},
			{"uint", reflect.TypeOf(uint(0)), "signed or unsigned integers with unspecified size are not supported"},
			{"int8", reflect.TypeOf(int8(0)), "signed integers are not supported"},
			{"int16", reflect.TypeOf(int16(0)), "signed integers are not supported"},
			{"int32", reflect.TypeOf(int32(0)), "signed integers are not supported"},
			{"int64", reflect.TypeOf(int64(0)), "signed integers are not supported"},
			{"float32", reflect.TypeOf(float32(0)), "floating-point numbers are not supported"},
			{"float64", reflect.TypeOf(float64(0)), "floating-point numbers are not supported"},
			{"complex64", reflect.TypeOf(complex64(0)), "complex numbers are not supported"},
			{"complex128", reflect.TypeOf(complex128(0)), "complex numbers are not supported"},
			{"map", reflect.TypeOf(map[string]int{}), "maps are not supported"},
			{"chan", reflect.TypeOf(make(chan int)), "channels are not supported"},
			{"func", reflect.TypeOf(func() {}), "functions are not supported"},
			{"interface", reflect.TypeOf((*interface{})(nil)).Elem(), "interfaces are not supported"},
			{"unsafe", reflect.TypeOf((*unsafe.Pointer)(nil)).Elem(), "unsafe pointers are not supported"},
			{"pointer", reflect.TypeOf((***uint64)(nil)).Elem(), "unsupported multi-level pointer"},
		}

		for _, tt := range unsupportedTypes {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, nil, nil, nil)
				if err == nil {
					t.Errorf("Expected error for type %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("InvalidSizeHints", func(t *testing.T) {
		tests := []struct {
			name      string
			typ       reflect.Type
			hints     []SszSizeHint
			typeHints []SszTypeHint
			expected  string
		}{
			{
				name:     "bool with wrong size",
				typ:      reflect.TypeOf(bool(false)),
				hints:    []SszSizeHint{{Size: 2}},
				expected: "bool ssz type must be ssz-size:1",
			},
			{
				name:     "bool with bit size",
				typ:      reflect.TypeOf(bool(false)),
				hints:    []SszSizeHint{{Bits: true}},
				expected: "bool ssz type cannot be limited by bits, use regular size tag instead",
			},
			{
				name:     "uint8 with wrong size",
				typ:      reflect.TypeOf(uint8(0)),
				hints:    []SszSizeHint{{Size: 2}},
				expected: "uint8 ssz type must be ssz-size:1",
			},
			{
				name:     "uint8 with bit size",
				typ:      reflect.TypeOf(uint8(0)),
				hints:    []SszSizeHint{{Bits: true}},
				expected: "uint8 ssz type cannot be limited by bits, use regular size tag instead",
			},
			{
				name:     "uint16 with wrong size",
				typ:      reflect.TypeOf(uint16(0)),
				hints:    []SszSizeHint{{Size: 4}},
				expected: "uint16 ssz type must be ssz-size:2",
			},
			{
				name:     "uint16 with bit size",
				typ:      reflect.TypeOf(uint16(0)),
				hints:    []SszSizeHint{{Bits: true}},
				expected: "uint16 ssz type cannot be limited by bits, use regular size tag instead",
			},
			{
				name:     "uint32 with wrong size",
				typ:      reflect.TypeOf(uint32(0)),
				hints:    []SszSizeHint{{Size: 8}},
				expected: "uint32 ssz type must be ssz-size:4",
			},
			{
				name:     "uint32 with bit size",
				typ:      reflect.TypeOf(uint32(0)),
				hints:    []SszSizeHint{{Bits: true}},
				expected: "uint32 ssz type cannot be limited by bits, use regular size tag instead",
			},
			{
				name:     "uint64 with wrong size",
				typ:      reflect.TypeOf(uint64(0)),
				hints:    []SszSizeHint{{Size: 4}},
				expected: "uint64 ssz type must be ssz-size:8",
			},
			{
				name:     "uint64 with bit size",
				typ:      reflect.TypeOf(uint64(0)),
				hints:    []SszSizeHint{{Bits: true}},
				expected: "uint64 ssz type cannot be limited by bits, use regular size tag instead",
			},
			{
				name:      "uint128 with bit size",
				typ:       reflect.TypeOf([16]uint8{}),
				hints:     []SszSizeHint{{Bits: true}},
				typeHints: []SszTypeHint{{Type: SszUint128Type}},
				expected:  "uint128 ssz type cannot be limited by bits, use regular size tag instead",
			},
			{
				name:      "uint256 with bit size",
				typ:       reflect.TypeOf([32]uint8{}),
				hints:     []SszSizeHint{{Bits: true}},
				typeHints: []SszTypeHint{{Type: SszUint256Type}},
				expected:  "uint256 ssz type cannot be limited by bits, use regular size tag instead",
			},
			{
				name:     "other non bitvector type with bit size",
				typ:      reflect.TypeOf([16]uint8{}),
				hints:    []SszSizeHint{{Bits: true}},
				expected: "bit size tag is only allowed for bitvector or bitlist types",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, tt.hints, nil, tt.typeHints)
				if err == nil {
					t.Errorf("Expected error for %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("InvalidTypeHints", func(t *testing.T) {
		tests := []struct {
			name     string
			typ      reflect.Type
			hints    []SszTypeHint
			expected string
		}{
			{
				name:     "bool with uint8 type hint",
				typ:      reflect.TypeOf(bool(false)),
				hints:    []SszTypeHint{{Type: SszUint8Type}},
				expected: "uint8 ssz type can only be represented by uint8 types",
			},
			{
				name:     "uint8 with bool type hint",
				typ:      reflect.TypeOf(uint8(0)),
				hints:    []SszTypeHint{{Type: SszBoolType}},
				expected: "bool ssz type can only be represented by bool types",
			},
			{
				name:     "uint16 with uint8 type hint",
				typ:      reflect.TypeOf(uint8(0)),
				hints:    []SszTypeHint{{Type: SszUint16Type}},
				expected: "uint16 ssz type can only be represented by uint16 types",
			},
			{
				name:     "uint32 with uint8 type hint",
				typ:      reflect.TypeOf(uint8(0)),
				hints:    []SszTypeHint{{Type: SszUint32Type}},
				expected: "uint32 ssz type can only be represented by uint32 types",
			},
			{
				name:     "string with uint64 type hint",
				typ:      reflect.TypeOf(""),
				hints:    []SszTypeHint{{Type: SszUint64Type}},
				expected: "uint64 ssz type can only be represented by uint64 or time.Time types",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, nil, nil, tt.hints)
				if err == nil {
					t.Errorf("Expected error for %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("Uint128Errors", func(t *testing.T) {
		tests := []struct {
			name     string
			typ      reflect.Type
			hints    []SszTypeHint
			expected string
		}{
			{
				name:     "uint128 with wrong base type",
				typ:      reflect.TypeOf(uint32(0)),
				hints:    []SszTypeHint{{Type: SszUint128Type}},
				expected: "uint128 ssz type can only be represented by slice or array types",
			},
			{
				name:     "uint128 with wrong element type",
				typ:      reflect.TypeOf([]uint32{}),
				hints:    []SszTypeHint{{Type: SszUint128Type}},
				expected: "uint128 ssz type can only be represented by slices or arrays of uint8 or uint64",
			},
			{
				name:     "uint128 array too small",
				typ:      reflect.TypeOf([2]uint8{}),
				hints:    []SszTypeHint{{Type: SszUint128Type}},
				expected: "uint128 ssz type does not fit in array",
			},
			{
				name:     "uint128 array too large",
				typ:      reflect.TypeOf([32]uint8{}),
				hints:    []SszTypeHint{{Type: SszUint128Type}},
				expected: "uint128 ssz type does not fill the array",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, nil, nil, tt.hints)
				if err == nil {
					t.Errorf("Expected error for %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("Uint256Errors", func(t *testing.T) {
		tests := []struct {
			name     string
			typ      reflect.Type
			hints    []SszTypeHint
			expected string
		}{
			{
				name:     "uint256 with wrong base type",
				typ:      reflect.TypeOf(uint32(0)),
				hints:    []SszTypeHint{{Type: SszUint256Type}},
				expected: "uint256 ssz type can only be represented by slice or array types",
			},
			{
				name:     "uint256 with wrong element type",
				typ:      reflect.TypeOf([]uint32{}),
				hints:    []SszTypeHint{{Type: SszUint256Type}},
				expected: "uint256 ssz type can only be represented by slices or arrays of uint8 or uint64",
			},
			{
				name:     "uint256 array too small",
				typ:      reflect.TypeOf([4]uint8{}),
				hints:    []SszTypeHint{{Type: SszUint256Type}},
				expected: "uint256 ssz type does not fit in array",
			},
			{
				name:     "uint256 byte array too large",
				typ:      reflect.TypeOf([64]uint8{}),
				hints:    []SszTypeHint{{Type: SszUint256Type}},
				expected: "uint256 ssz type does not fill the array",
			},
			{
				name:     "uint256 uint64 array too large",
				typ:      reflect.TypeOf([5]uint64{}),
				hints:    []SszTypeHint{{Type: SszUint256Type}},
				expected: "uint256 ssz type does not fill the array",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, nil, nil, tt.hints)
				if err == nil {
					t.Errorf("Expected error for %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("ContainerErrors", func(t *testing.T) {
		// Test container with wrong base type
		t.Run("wrong base type", func(t *testing.T) {
			_, err := cache.GetTypeDescriptor(reflect.TypeOf(uint32(0)), nil, nil, []SszTypeHint{{Type: SszContainerType}})
			if err == nil {
				t.Error("Expected error for container with wrong base type")
				return
			}
			if !strings.Contains(err.Error(), "container ssz type can only be represented by struct types") {
				t.Errorf("Unexpected error: %s", err.Error())
			}
		})
	})

	t.Run("VectorErrors", func(t *testing.T) {
		tests := []struct {
			name     string
			typ      reflect.Type
			sizeHint []SszSizeHint
			maxHint  []SszMaxSizeHint
			typeHint []SszTypeHint
			expected string
		}{
			{
				name:     "vector with wrong base type",
				typ:      reflect.TypeOf(uint32(0)),
				typeHint: []SszTypeHint{{Type: SszVectorType}},
				expected: "vector ssz type can only be represented by array or slice types",
			},
			{
				name:     "vector slice without size hint",
				typ:      reflect.TypeOf([]uint8{}),
				typeHint: []SszTypeHint{{Type: SszVectorType}},
				expected: "missing size hint for vector type",
			},
			{
				name:     "vector array size hint too large",
				typ:      reflect.TypeOf([2]uint8{}),
				sizeHint: []SszSizeHint{{Size: 5}},
				typeHint: []SszTypeHint{{Type: SszVectorType}},
				expected: "size hint for vector type is greater than the length of the array",
			},
			{
				name:     "bitvector with wrong element type",
				typ:      reflect.TypeOf([]uint32{}),
				typeHint: []SszTypeHint{{Type: SszBitvectorType}},
				sizeHint: []SszSizeHint{{Size: 4}},
				expected: "bitvector ssz type can only be represented by byte slices or arrays",
			},
			{
				name:     "bitvector as string",
				typ:      reflect.TypeOf(""),
				typeHint: []SszTypeHint{{Type: SszBitvectorType}},
				sizeHint: []SszSizeHint{{Size: 4, Bits: true}},
				expected: "bitvector ssz type can only be represented by byte slices or arrays, got string",
			},
			{
				name:     "bitlist as string",
				typ:      reflect.TypeOf(""),
				typeHint: []SszTypeHint{{Type: SszBitlistType}},
				maxHint:  []SszMaxSizeHint{{Size: 16}},
				expected: "bitlist ssz type can only be represented by byte slices",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, tt.sizeHint, tt.maxHint, tt.typeHint)
				if err == nil {
					t.Errorf("Expected error for %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("ListErrors", func(t *testing.T) {
		tests := []struct {
			name     string
			typ      reflect.Type
			typeHint []SszTypeHint
			expected string
		}{
			{
				name:     "list with wrong base type",
				typ:      reflect.TypeOf(uint32(0)),
				typeHint: []SszTypeHint{{Type: SszListType}},
				expected: "list ssz type can only be represented by slice types",
			},
			{
				name:     "bitlist with wrong element type",
				typ:      reflect.TypeOf([]uint32{}),
				typeHint: []SszTypeHint{{Type: SszBitlistType}},
				expected: "bitlist ssz type can only be represented by byte slices",
			},
			{
				name:     "bitlist with string type",
				typ:      reflect.TypeOf(""),
				typeHint: []SszTypeHint{{Type: SszBitlistType}},
				expected: "bitlist ssz type can only be represented by byte slices, got string",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, nil, nil, tt.typeHint)
				if err == nil {
					t.Errorf("Expected error for %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("CustomTypeErrors", func(t *testing.T) {
		// Test custom type without required interfaces
		type CustomType struct{}

		_, err := cache.GetTypeDescriptor(reflect.TypeOf(CustomType{}), nil, nil, []SszTypeHint{{Type: SszCustomType}})
		if err == nil {
			t.Error("Expected error for custom type without interfaces")
			return
		}
		if !strings.Contains(err.Error(), "has no fastssz or dynssz marshaler, unmarshaler, sizer or hasher") {
			t.Errorf("Unexpected error: %s", err.Error())
		}
	})
}

// Test progressive container error cases
func TestTypeCache_ProgressiveContainerErrors(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("MixedIndexTags", func(t *testing.T) {
		// This would need to be tested with actual struct types that have mixed ssz-index tags
		// Since we can't easily create such types at runtime, we'll test the validation logic
		// through the existing error paths in buildContainerDescriptor

		// For now, we'll create a simple test that exercises the progressive container detection
		type TestStruct struct {
			Field1 uint32
			Field2 uint32
		}

		// This should work fine (no index tags)
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
		if err != nil {
			t.Errorf("Unexpected error for normal struct: %s", err.Error())
		}
	})

	t.Run("DuplicateIndexTags", func(t *testing.T) {
		type TestStruct struct {
			Field1 uint32 `ssz-index:"0"`
			Field2 uint32 `ssz-index:"0"`
		}

		_, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
		if err == nil {
			t.Error("Expected error for duplicate ssz-index")
			return
		}
		if !strings.Contains(err.Error(), "duplicate ssz-index 0 found in field Field2") {
			t.Errorf("Unexpected error: %s", err.Error())
		}
	})

	t.Run("InvalidIndexTag", func(t *testing.T) {
		type TestStruct struct {
			Field1 uint32 `ssz-index:"invalid"`
			Field2 uint32 `ssz-index:"1"`
		}

		// This should work fine (no index tags)
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
		if err == nil {
			t.Error("Expected error for invalid ssz-index")
			return
		}
		if !strings.Contains(err.Error(), "parsing \"invalid\": invalid syntax") {
			t.Errorf("Unexpected error: %s", err.Error())
		}
	})

	t.Run("UntaggedFieldAutoIndexed", func(t *testing.T) {
		type TestStruct struct {
			Field1 uint32 `ssz-index:"0"`
			Field2 uint32 // untagged: auto-indexed to previous + 1
		}

		// An untagged field takes the previous field's index + 1.
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszType != SszProgressiveContainerType {
			t.Fatalf("expected progressive container, got %v", desc.SszType)
		}
		if got := desc.ContainerDesc.Fields[1].SszIndex; got != 1 {
			t.Errorf("Field2 auto-index = %d; want 1", got)
		}
	})

	t.Run("HintDeclaredNoTagsAutoIndexed", func(t *testing.T) {
		// A progressive container declared via the ssz-type hint with no ssz-index
		// tags must get sequential indices 0,1,2 (not all-zero, which would emit a
		// 1-bit active_fields bitvector for 3 field roots).
		type TestStruct struct {
			A uint32
			B uint32
			C uint32
		}
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil,
			[]SszTypeHint{{Type: SszProgressiveContainerType}})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for i, want := range []uint16{0, 1, 2} {
			if got := desc.ContainerDesc.Fields[i].SszIndex; got != want {
				t.Errorf("field %d auto-index = %d; want %d", i, got, want)
			}
		}
	})

	t.Run("AutoIndexPastMaximum", func(t *testing.T) {
		// getSszIndexTag caps an explicit ssz-index at 255, but the auto-increment
		// used to run past it: an untagged field after ssz-index:"255" landed on
		// 256 and built a 33-byte active-fields bitvector, above the 32-byte
		// maximum the hashers support.
		type TestStruct struct {
			Field1 uint32 `ssz-index:"255"`
			Field2 uint32 // untagged: auto-indexed to 256
		}

		_, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
		if err == nil {
			t.Fatal("expected error for auto-index above the supported maximum")
		}
		if !strings.Contains(err.Error(), "ssz-index 256 assigned to field \"Field2\" exceeds the supported maximum of 255") {
			t.Errorf("Unexpected error: %s", err.Error())
		}
	})

	t.Run("AutoIndexAtMaximum", func(t *testing.T) {
		// 255 itself is still allowed, so the bound is off-by-one safe.
		type TestStruct struct {
			Field1 uint32 `ssz-index:"254"`
			Field2 uint32 // untagged: auto-indexed to 255
		}

		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := desc.ContainerDesc.Fields[1].SszIndex; got != 255 {
			t.Errorf("Field2 auto-index = %d; want 255", got)
		}
	})

	t.Run("IndexTagWithWhitespace", func(t *testing.T) {
		// Tag values are trimmed, matching the size/max tag parsers.
		type TestStruct struct {
			Field1 uint32 `ssz-index:" 0 "`
			Field2 uint32 `ssz-index:"1"`
		}

		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := desc.ContainerDesc.Fields[0].SszIndex; got != 0 {
			t.Errorf("Field1 index = %d; want 0", got)
		}
	})

	t.Run("DecreasingIndexTag", func(t *testing.T) {
		type TestStruct struct {
			Field1 uint32 `ssz-index:"3"`
			Field2 uint32 `ssz-index:"1"`
		}

		// This should work fine (no index tags)
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
		if err == nil {
			t.Error("Expected error for decreasing ssz-index")
			return
		}
		if !strings.Contains(err.Error(), "progressive container requires increasing ssz-index values") {
			t.Errorf("Unexpected error: %s", err.Error())
		}
	})
}

// Test TypeWrapper error cases
func TestTypeCache_TypeWrapperErrors(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("TypeWrapperWithWrongBaseType", func(t *testing.T) {
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(uint32(0)), nil, nil, []SszTypeHint{{Type: SszTypeWrapperType}})
		if err == nil {
			t.Error("Expected error for TypeWrapper with wrong base type")
			return
		}
		if !strings.Contains(err.Error(), "TypeWrapper ssz type can only be represented by struct types") {
			t.Errorf("Unexpected error: %s", err.Error())
		}
	})
}

// Test cache management functions
func TestTypeCache_CacheManagement(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Add some types to cache
	testTypes := []reflect.Type{
		reflect.TypeOf(uint32(0)),
		reflect.TypeOf(bool(false)),
		reflect.TypeOf(""),
	}

	for _, typ := range testTypes {
		_, err := cache.GetTypeDescriptor(typ, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to cache type %s: %v", typ, err)
		}
	}

	t.Run("GetAllTypes", func(t *testing.T) {
		allTypes := cache.GetAllTypes()
		if len(allTypes) < len(testTypes) {
			t.Errorf("Expected at least %d types, got %d", len(testTypes), len(allTypes))
		}
	})

	t.Run("RemoveType", func(t *testing.T) {
		typeToRemove := reflect.TypeOf(uint32(0))
		cache.RemoveType(typeToRemove)

		// Verify it's removed by checking if it gets recomputed
		_, err := cache.GetTypeDescriptor(typeToRemove, nil, nil, nil)
		if err != nil {
			t.Errorf("Failed to recompute removed type: %v", err)
		}
	})

	t.Run("RemoveTypePointer", func(t *testing.T) {
		// Test removing pointer type
		ptrType := reflect.TypeOf((*uint32)(nil))
		cache.RemoveType(ptrType)

		_, err := cache.GetTypeDescriptor(ptrType, nil, nil, nil)
		if err != nil {
			t.Errorf("Failed to recompute removed pointer type: %v", err)
		}
	})

	t.Run("RemoveAllTypes", func(t *testing.T) {
		cache.RemoveAllTypes()

		allTypes := cache.GetAllTypes()
		if len(allTypes) != 0 {
			t.Errorf("Expected 0 types after RemoveAllTypes, got %d", len(allTypes))
		}
	})
}

// Hint-carrying references (a field with ssz-max, ssz-size or ssz-type) are
// cached as variants keyed by the referenced type. Cache management must see
// and clear those variants like the plain entries, or a rebuild after
// RemoveAllTypes hands out the old field descriptors.
func TestTypeCache_HintedCacheManagement(t *testing.T) {
	type hintedInner struct {
		L []uint64 `ssz-max:"8"`
	}
	type hintedOuter struct {
		F hintedInner
	}
	outerType := reflect.TypeOf(hintedOuter{})
	listType := reflect.TypeOf([]uint64(nil))
	listKey := typeKey{runtime: listType, schema: listType}

	cache := NewTypeCache(&dummyDynamicSpecs{})
	first, err := cache.GetTypeDescriptor(outerType, nil, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if cache.hintedLen(listKey) == 0 {
		t.Fatal("expected a hinted variant for []uint64 with ssz-max")
	}

	listed := false
	for _, pair := range cache.GetAllTypes() {
		if pair[0] == listType && pair[1] == listType {
			listed = true
		}
	}
	if !listed {
		t.Error("GetAllTypes omits the hinted-only []uint64 entry")
	}

	cache.RemoveType(listType)
	if cache.hintedLen(listKey) != 0 {
		t.Error("RemoveType left the hinted variants in place")
	}

	cache.RemoveType(outerType)
	cache.RemoveType(reflect.TypeOf(hintedInner{}))
	if _, err = cache.GetTypeDescriptor(outerType, nil, nil, nil); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if cache.hintedLen(listKey) == 0 {
		t.Fatal("the rebuild published no hinted variant")
	}
	cache.RemoveAllTypes()
	if len(cache.hinted) != 0 || len(cache.GetAllTypes()) != 0 {
		t.Fatalf("RemoveAllTypes left %d hinted keys and %d listed types", len(cache.hinted), len(cache.GetAllTypes()))
	}

	second, err := cache.GetTypeDescriptor(outerType, nil, nil, nil)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	firstList := first.ContainerDesc.Fields[0].Type.ContainerDesc.Fields[0].Type
	secondList := second.ContainerDesc.Fields[0].Type.ContainerDesc.Fields[0].Type
	if firstList == secondList {
		t.Error("rebuild after RemoveAllTypes reused the cached hinted list descriptor")
	}
}

// Test TypeDescriptor.GetTypeHash
// MinSize is what a decoder bounds a declared element count against, so it must
// be the true floor of the type's serialization -- never larger, or valid input
// is refused. Len means different things per type, which is what it has to
// translate.
func TestTypeDescriptor_MinSize(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	type dynElem struct {
		Tail []uint8 `ssz-max:"8"`
	}

	tests := []struct {
		name string
		typ  reflect.Type
		want int64
	}{
		// Fixed sections: 4 bytes per dynamic field, the field's own size otherwise.
		{"dynamic container", reflect.TypeFor[dynElem](), 4},
		{"static container", reflect.TypeFor[struct{ A uint64 }](), 8},
		{"static type", reflect.TypeFor[uint32](), 4},
		// A vector of dynamic elements: one offset plus each element's own floor,
		// per element. Its Len is 2 elements, not 2 bytes.
		{"vector of dynamic", reflect.TypeFor[[2]dynElem](), 2 * (4 + 4)},
		{"vector of static", reflect.TypeFor[[3]uint16](), 6},
		// No floor: an empty list, union or optional costs nothing.
		{"list", reflect.TypeFor[struct {
			L []dynElem `ssz-max:"8"`
		}](), 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desc, err := cache.GetTypeDescriptor(tt.typ, nil, nil, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if desc.MinSize != tt.want {
				t.Errorf("MinSize = %d, want %d", desc.MinSize, tt.want)
			}
		})
	}

	// The floor of a vector of dynamic elements is a product, and a product
	// that does not fit states no floor at all: a wrapped value would bound the
	// region below the truth and refuse valid input. The builder bounds a
	// vector's length long before this, so the guard is only reachable here.
	t.Run("overflowing product states no floor", func(t *testing.T) {
		desc := &TypeDescriptor{
			SszType:      SszVectorType,
			SszTypeFlags: SszTypeFlagIsDynamic,
			Len:          4,
			ElemDesc:     &TypeDescriptor{MinSize: 1 << 62},
		}
		desc.SetMinSize()
		if desc.MinSize != 0 {
			t.Errorf("MinSize = %d, want 0: 4*(4+2^62) does not fit and states no floor", desc.MinSize)
		}
	})

	t.Run("list element states no floor", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeFor[struct {
			L []dynElem `ssz-max:"8"`
		}](), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := desc.ContainerDesc.Fields[0].Type.MinSize; got != 0 {
			t.Errorf("MinSize = %d, want 0: an empty list serializes to nothing", got)
		}
	})
}

func TestTypeDescriptor_GetTypeHash(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(uint32(0)), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	hash1 := desc.GetTypeHash()
	hash2 := desc.GetTypeHash()

	if hash1 != hash2 {
		t.Error("Type hash should be consistent")
	}

	// Test with different descriptor
	desc2, err := cache.GetTypeDescriptor(reflect.TypeOf(uint64(0)), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get second type descriptor: %v", err)
	}

	hash3 := desc2.GetTypeHash()

	if hash1 == hash3 {
		t.Error("Different types should have different hashes")
	}
}

// Test getCompatFlag function
func TestTypeCache_GetCompatFlag(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test with empty compat flags
	flag := newBuilder(cache).getCompatFlag(reflect.TypeOf(uint32(0)), reflect.TypeOf(uint32(0)))
	if flag != 0 {
		t.Errorf("Expected 0 compat flag for uint32, got %d", flag)
	}

	// Test with pointer type
	ptrType := reflect.TypeOf((*uint32)(nil))
	flag = newBuilder(cache).getCompatFlag(ptrType, ptrType)
	if flag != 0 {
		t.Errorf("Expected 0 compat flag for pointer type, got %d", flag)
	}

	// Add a compat flag and test
	cache.CompatFlags["uint32"] = SszCompatFlagFastsszBufferMarshaler
	flag = newBuilder(cache).getCompatFlag(reflect.TypeOf(uint32(0)), reflect.TypeOf(uint32(0)))
	if flag != SszCompatFlagFastsszBufferMarshaler {
		t.Errorf("Expected SszCompatFlagMarshalSSZTo, got %d", flag)
	}
}

// Test concurrent access to cache
func TestTypeCache_ConcurrentAccess(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test concurrent GetTypeDescriptor calls
	done := make(chan bool, 10)

	for i := 0; i < 10; i++ {
		go func() {
			defer func() { done <- true }()

			_, err := cache.GetTypeDescriptor(reflect.TypeOf(uint32(0)), nil, nil, nil)
			if err != nil {
				t.Errorf("Concurrent GetTypeDescriptor failed: %v", err)
			}
		}()
	}

	// Wait for all goroutines to complete
	for i := 0; i < 10; i++ {
		<-done
	}
}

// Test size hint expressions using dynssz-size tag
func TestTypeCache_SizeHintExpressions(t *testing.T) {
	// Create DynSsz with spec value resolver
	ds := &dummyDynamicSpecs{
		specValues: map[string]uint64{
			"MAX_VALIDATORS_PER_COMMITTEE": 4096,
		},
	}
	cache := NewTypeCache(ds)

	// Test with size hint containing expression via dynssz-size tag
	type TestStruct struct {
		Data []byte `ssz-size:"32" dynssz-size:"MAX_VALIDATORS_PER_COMMITTEE"`
	}

	// This should use the expression (treated as dynamic size)
	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify the field has the expression stored
	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.Len != 4096 {
		t.Errorf("expected Len 4096, got %d", field.Type.Len)
	}
	// Should have dynamic size flag set
	if field.Type.SszTypeFlags&SszTypeFlagHasDynamicSize == 0 {
		t.Error("expected SszTypeFlagHasDynamicSize to be set")
	}
}

// A dynssz-size field tag resolving to a value beyond the uint32 size range
// must error rather than silently truncate during conversion.
func TestTypeCache_SizeHintExpressionExceedsSizeLimit(t *testing.T) {
	type TestStruct struct {
		Data []byte `dynssz-size:"HUGE_SIZE"`
	}

	// The limit itself is accepted; one past it is refused.
	cache := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"HUGE_SIZE": sszutils.MaxSszSize}})
	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil || desc.ContainerDesc.Fields[0].Type.Len != sszutils.MaxSszSize {
		t.Fatalf("a dynssz-size at the SSZ size limit: err = %v", err)
	}
	cache = NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"HUGE_SIZE": sszutils.MaxSszSize + 1}})
	_, err = cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for dynssz-size value exceeding the SSZ size limit")
	}
	if !errors.Is(err, sszutils.SizeLimitSentinel(sszutils.MaxSszSize+1)) {
		t.Errorf("unexpected error: %v", err)
	}
}

// annotatedOverflowSize carries a registered annotation whose dynssz-size
// expression resolves beyond the SSZ size limit, exercising the
// annotation-registry resolution path (distinct from struct field tags).
type annotatedOverflowSize []byte

var _ = sszutils.Annotate[annotatedOverflowSize](`dynssz-size:"HUGE_SIZE"`)

// A registered annotation whose dynssz-size resolves beyond the SSZ size
// limit must error during the deferred spec resolution.
func TestTypeCache_AnnotationSizeHintExceedsSizeLimit(t *testing.T) {
	ds := &dummyDynamicSpecs{
		specValues: map[string]uint64{"HUGE_SIZE": sszutils.MaxSszSize + 1},
	}
	cache := NewTypeCache(ds)

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(annotatedOverflowSize{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for annotation dynssz-size value exceeding the SSZ size limit")
	}
	if !errors.Is(err, sszutils.SizeLimitSentinel(sszutils.MaxSszSize+1)) {
		t.Errorf("unexpected error: %v", err)
	}

	// A spec value spans the full uint64 range, so it can also stand past the
	// signed size domain the hint is kept in.
	cache = NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"HUGE_SIZE": math.MaxUint64}})
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(annotatedOverflowSize{}), nil, nil, nil); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("a spec value past the signed size domain: err = %v", err)
	}
}

// A bit size at the SSZ size limit converts to its byte length in the uint64
// domain; a byte length past the limit is refused, not wrapped.
func TestTypeCache_BitsizeAtSizeLimit(t *testing.T) {
	type TestStruct struct {
		BV []byte `ssz-type:"bitvector" dynssz-bitsize:"HUGE_BITS"`
	}

	cache := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"HUGE_BITS": sszutils.MaxSszSize}})
	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	field := desc.ContainerDesc.Fields[0]
	if field.Type.BitSize != sszutils.MaxSszSize || field.Type.Len != (sszutils.MaxSszSize+7)/8 {
		t.Errorf("BitSize %d Len %d, want %d and %d", field.Type.BitSize, field.Type.Len, uint64(sszutils.MaxSszSize), uint64(sszutils.MaxSszSize+7)/8)
	}

	// An element of the limit's byte width times the vector length passes
	// the limit and is refused by the product bound.
	type Matrix struct {
		Rows [][]byte `ssz-size:"9,32" dynssz-size:"9,HUGE_BITS"`
	}
	_, err = cache.GetTypeDescriptor(reflect.TypeOf(Matrix{}), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
		t.Fatalf("err = %v, want the SSZ size limit refusal", err)
	}
}

// A bit size whose byte length passes an array's backing length is refused
// as a constraint violation.
func TestTypeCache_BitsizeExceedsBackingArray(t *testing.T) {
	ds := &dummyDynamicSpecs{
		specValues: map[string]uint64{"HUGE_BITS": 128},
	}
	cache := NewTypeCache(ds)

	type TestStruct struct {
		BV [8]byte `ssz-type:"bitvector" dynssz-bitsize:"HUGE_BITS"`
	}

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error: converted byte length exceeds the 8-byte backing array")
	}
	if !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("unexpected error: %v", err)
	}
}

// annotatedArrayDim carries an annotation whose first dimension is fixed by the
// Go type. Tags are positional, so skipping it in both families is the only way
// to reach the dimensions that do need a length and a limit.
type annotatedArrayDim [2][][]byte

var _ = sszutils.Annotate[annotatedArrayDim](`ssz-size:"?,?,4" ssz-max:"?,8"`)

// A dimension whose length comes from its Go type may be `?` in both families
// on the annotation path too.
func TestTypeCache_AnnotationPlaceholderOnFixedDimension(t *testing.T) {
	cache := NewTypeCache(nil)

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(annotatedArrayDim{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("a fixed dimension may be skipped by both tag families: %v", err)
	}
	if desc.Len != 2 {
		t.Errorf("outer length %d, want 2 from the array type", desc.Len)
	}
	if desc.ElemDesc.Limit != 8 {
		t.Errorf("inner limit %d, want 8", desc.ElemDesc.Limit)
	}
	if desc.ElemDesc.ElemDesc.Len != 4 {
		t.Errorf("innermost length %d, want 4", desc.ElemDesc.ElemDesc.Len)
	}
}

// Annotation fixtures whose dynssz expressions resolve to 0 at runtime.
type annotatedZeroSizeFallback []byte
type annotatedZeroSizeNoFallback []byte
type annotatedZeroMaxFallback []uint64
type annotatedZeroMaxNoFallback []uint64

var (
	_ = sszutils.Annotate[annotatedZeroSizeFallback](`ssz-size:"4" dynssz-size:"ZERO"`)
	_ = sszutils.Annotate[annotatedZeroSizeNoFallback](`dynssz-size:"ZERO"`)
	_ = sszutils.Annotate[annotatedZeroMaxFallback](`ssz-max:"4" dynssz-max:"ZERO"`)
	_ = sszutils.Annotate[annotatedZeroMaxNoFallback](`dynssz-max:"ZERO"`)
)

// Annotation fixtures pairing a static tag with an expression that cannot be
// evaluated at all.
type annotatedBrokenSize []byte
type annotatedBrokenMax []uint64

var (
	_ = sszutils.Annotate[annotatedBrokenSize](`ssz-size:"4" dynssz-size:"BROKEN"`)
	_ = sszutils.Annotate[annotatedBrokenMax](`ssz-max:"4" dynssz-max:"BROKEN"`)
)

// An expression that cannot be evaluated is a mistake in the annotation, not a
// value to fall back from. A static tag beside it must not bury the error --
// the same expression in a struct field tag reports it either way.
func TestTypeCache_AnnotationExpressionErrorIsNotSwallowed(t *testing.T) {
	broken := errors.New("division by zero")
	ds := &dummyDynamicSpecs{resolveErr: broken}

	for _, tt := range []struct {
		name string
		typ  reflect.Type
	}{
		{name: "size", typ: reflect.TypeOf(annotatedBrokenSize{})},
		{name: "max", typ: reflect.TypeOf(annotatedBrokenMax{})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewTypeCache(ds).GetTypeDescriptor(tt.typ, nil, nil, nil)
			if !errors.Is(err, sszutils.ErrInvalidTag) {
				t.Fatalf("err = %v, want ErrInvalidTag", err)
			}
			if !strings.Contains(err.Error(), broken.Error()) {
				t.Errorf("err = %v, want it to name the failure", err)
			}
		})
	}
}

// A dynssz-size that resolves to 0 is invalid (zero-length vector). It must fall
// back to a positive static ssz-size, or error when there is no static fallback.
func TestTypeCache_DynamicSizeResolvesToZero(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"ZERO": 0}}

	t.Run("FallbackToStatic", func(t *testing.T) {
		cache := NewTypeCache(ds)
		type T struct {
			Data []byte `ssz-size:"4" dynssz-size:"ZERO"`
		}
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(T{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("expected fallback to static size, got error: %v", err)
		}
		if got := desc.ContainerDesc.Fields[0].Type.Len; got != 4 {
			t.Errorf("expected fallback Len 4, got %d", got)
		}
	})

	t.Run("NoFallbackErrors", func(t *testing.T) {
		cache := NewTypeCache(ds)
		type T struct {
			Data []byte `dynssz-size:"ZERO"`
		}
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(T{}), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "resolved to 0 with no positive static fallback") {
			t.Fatalf("expected no-fallback error, got: %v", err)
		}
	})
}

// A dynssz-max that resolves to 0 falls back to a positive static ssz-max, or
// errors when there is no static fallback.
func TestTypeCache_DynamicMaxResolvesToZero(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"ZERO": 0}}

	t.Run("FallbackToStatic", func(t *testing.T) {
		cache := NewTypeCache(ds)
		type T struct {
			Data []uint64 `ssz-max:"4" dynssz-max:"ZERO"`
		}
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(T{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("expected fallback to static max, got error: %v", err)
		}
		if got := desc.ContainerDesc.Fields[0].Type.Limit; got != 4 {
			t.Errorf("expected fallback Limit 4, got %d", got)
		}
	})

	t.Run("NoFallbackErrors", func(t *testing.T) {
		cache := NewTypeCache(ds)
		type T struct {
			Data []uint64 `dynssz-max:"ZERO"`
		}
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(T{}), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "resolved to 0 with no positive static fallback") {
			t.Fatalf("expected no-fallback error, got: %v", err)
		}
	})
}

// The same 0-resolution fallback/error logic applies to type-level annotations.
func TestTypeCache_AnnotationResolvesToZero(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"ZERO": 0}}

	t.Run("SizeFallback", func(t *testing.T) {
		desc, err := NewTypeCache(ds).GetTypeDescriptor(reflect.TypeOf(annotatedZeroSizeFallback{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("expected size fallback, got error: %v", err)
		}
		if desc.Len != 4 {
			t.Errorf("expected fallback Len 4, got %d", desc.Len)
		}
	})

	t.Run("SizeNoFallbackErrors", func(t *testing.T) {
		_, err := NewTypeCache(ds).GetTypeDescriptor(reflect.TypeOf(annotatedZeroSizeNoFallback{}), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "resolved to 0 with no positive static fallback") {
			t.Fatalf("expected size no-fallback error, got: %v", err)
		}
	})

	t.Run("MaxFallback", func(t *testing.T) {
		desc, err := NewTypeCache(ds).GetTypeDescriptor(reflect.TypeOf(annotatedZeroMaxFallback{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("expected max fallback, got error: %v", err)
		}
		if desc.Limit != 4 {
			t.Errorf("expected fallback Limit 4, got %d", desc.Limit)
		}
	})

	t.Run("MaxNoFallbackErrors", func(t *testing.T) {
		_, err := NewTypeCache(ds).GetTypeDescriptor(reflect.TypeOf(annotatedZeroMaxNoFallback{}), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "resolved to 0 with no positive static fallback") {
			t.Fatalf("expected max no-fallback error, got: %v", err)
		}
	})
}

// Per the SSZ spec, Vector[type, 0] / Bitvector[0] are illegal.
func TestTypeCache_ZeroLengthVectorRejected(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	if _, err := cache.GetTypeDescriptor(reflect.TypeOf([0]uint64{}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "zero length") {
		t.Fatalf("expected zero-length array rejection, got: %v", err)
	}

	// A bitvector with zero bits is likewise illegal.
	type bitvec0 struct {
		Flags [1]byte `ssz-type:"bitvector" ssz-bitsize:"0"`
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(bitvec0{}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "zero length") {
		t.Fatalf("expected zero-length bitvector rejection, got: %v", err)
	}
}

// A fixed Go array whose outer dynssz-size dimension is the "?" placeholder must
// keep its intrinsic length (regression for the multi-dim empty-outer-dim bug
// where a zero-size outer hint wrongly zeroed the array length). The outer
// dimension repeats its static length in the dynamic tag: `?` would declare it
// dynamic, which contradicts the static length and is rejected.
func TestTypeCache_ArrayOuterDynSizeKeepsLength(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"MAX_ATTESTATIONS": 5}})

	type multiDim struct {
		F [2][]byte `ssz-size:"2,6" dynssz-size:"2,MAX_ATTESTATIONS"`
	}
	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(multiDim{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	f := desc.ContainerDesc.Fields[0].Type
	if f.Len != 2 {
		t.Fatalf("outer array length: expected 2, got %d", f.Len)
	}
	if f.ElemDesc == nil || f.ElemDesc.Len != 5 {
		t.Fatalf("inner vector length: expected 5, got %+v", f.ElemDesc)
	}
}

// Per the SSZ spec, containers must have at least one field.
func TestTypeCache_ZeroFieldContainerRejected(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(struct{}{}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "no SSZ fields") {
		t.Fatalf("expected empty-container rejection, got: %v", err)
	}

	// A struct with only unexported fields has no SSZ-encodable fields.
	type onlyUnexported struct {
		hidden uint64 //nolint:unused // intentionally unexported for the test
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(onlyUnexported{}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "no SSZ fields") {
		t.Fatalf("expected unexported-only container rejection, got: %v", err)
	}
}

// The shallow-build fixtures declare the full dynamic SSZ operation set on the
// type itself: a method promoted from an embedded field does not delegate.
// The bodies are inert -- only the method set matters. Each fixture carries a
// structurally-invalid innard (an empty struct field) that would be rejected
// if the typecache recursed into it.
type delegatedFixedSize struct{ Bad struct{} }

func (delegatedFixedSize) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (delegatedFixedSize) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (delegatedFixedSize) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 32 }
func (delegatedFixedSize) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type delegatedVarSize struct{ Bad struct{} }

func (delegatedVarSize) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (delegatedVarSize) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (delegatedVarSize) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 32 }
func (delegatedVarSize) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type delegatedNoAnnotation struct{ Value uint64 }

func (delegatedNoAnnotation) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (delegatedNoAnnotation) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (delegatedNoAnnotation) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 32 }
func (delegatedNoAnnotation) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// delegatedSpecStatic is a static type whose fixed size depends on a spec value,
// proving the size is taken from the sizer (resolved against the cache specs),
// not from the annotation.
type delegatedSpecStatic struct{ Bad struct{} }

func (delegatedSpecStatic) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (delegatedSpecStatic) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (delegatedSpecStatic) SizeSSZDyn(ds sszutils.DynamicSpecs) int {
	n, _ := sszutils.ResolveSpecValueWithDefault(ds, "STATIC_SIZE", 16)
	return int(n)
}
func (delegatedSpecStatic) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type partiallyDelegated struct {
	Value uint64
}

func (p *partiallyDelegated) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}

// viewDelegationMethods implements the full dynamic view SSZ operation set; the
// view sizer returns a constant so a static view's size can be read at build time.
type viewDelegationMethods struct{}

func (viewDelegationMethods) MarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	return nil
}
func (viewDelegationMethods) UnmarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) error {
	return nil
}
func (viewDelegationMethods) SizeSSZDynView(any) func(sszutils.DynamicSpecs) int {
	return func(sszutils.DynamicSpecs) int { return 32 }
}
func (viewDelegationMethods) HashTreeRootWithDynView(any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

// delegatedViewRuntime declares the view methods; delegatedViewSchema carries
// the annotation (the schema type defines the SSZ layout for a view descriptor).
type delegatedViewRuntime struct{ Bad struct{} }

func (delegatedViewRuntime) MarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	return nil
}
func (delegatedViewRuntime) UnmarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) error {
	return nil
}
func (delegatedViewRuntime) SizeSSZDynView(any) func(sszutils.DynamicSpecs) int {
	return func(sszutils.DynamicSpecs) int { return 32 }
}
func (delegatedViewRuntime) HashTreeRootWithDynView(any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type delegatedViewSchema struct {
	Bad struct{}
}

// delegatedBadStatic carries an invalid ssz-static value; delegatedNegSize's
// sizer returns an out-of-range size. Both must be rejected.
type delegatedBadStatic struct{}

func (delegatedBadStatic) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (delegatedBadStatic) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (delegatedBadStatic) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 32 }
func (delegatedBadStatic) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type delegatedNegSize struct{}

func (delegatedNegSize) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (delegatedNegSize) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (delegatedNegSize) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return -1 }
func (delegatedNegSize) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

// delegatedViewNilRuntime fully delegates the view interfaces but its view
// sizer yields no size function, so a static view descriptor cannot resolve
// its size.
type delegatedViewNilRuntime struct{ Bad struct{} }

func (delegatedViewNilRuntime) MarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	return nil
}
func (delegatedViewNilRuntime) UnmarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) error {
	return nil
}
func (delegatedViewNilRuntime) SizeSSZDynView(any) func(sszutils.DynamicSpecs) int { return nil }
func (delegatedViewNilRuntime) HashTreeRootWithDynView(any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type delegatedViewNilSchema struct {
	Bad struct{}
}

// cycleDelegatedA delegates every operation to its own methods and lies on a
// cycle with cycleDelegatedB, which has no methods. cycleDelegatedOff delegates
// the same way but lies on no cycle. cycleDelegatedOpaque lies on a cycle with
// cycleOpaqueC and holds a field that cannot be described. cycleDelegatedSelf
// lies on a cycle with itself only; cycleDelegatedPairA and cycleDelegatedPairB
// form a cycle whose members both delegate.
type cycleDelegatedA struct {
	V  uint64
	Bs []cycleDelegatedB `ssz-max:"4"`
}

func (cycleDelegatedA) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (cycleDelegatedA) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (cycleDelegatedA) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 12 }
func (cycleDelegatedA) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type cycleDelegatedB struct {
	W  uint32
	As []cycleDelegatedA `ssz-max:"4"`
}

type cycleDelegatedOff struct {
	V uint64
}

func (cycleDelegatedOff) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (cycleDelegatedOff) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (cycleDelegatedOff) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 8 }
func (cycleDelegatedOff) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type cycleDelegatedOffHolder struct {
	D cycleDelegatedOff
	N uint64
}

type cycleDelegatedOpaque struct {
	Bad struct{}
	Cs  []cycleOpaqueC `ssz-max:"4"`
}

func (cycleDelegatedOpaque) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (cycleDelegatedOpaque) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (cycleDelegatedOpaque) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 4 }
func (cycleDelegatedOpaque) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type cycleOpaqueC struct {
	W  uint32
	Os []cycleDelegatedOpaque `ssz-max:"4"`
}

// hugeDelegate delegates and reports a static size past the SSZ size limit.
type hugeDelegate struct{ V uint64 }

func (hugeDelegate) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (hugeDelegate) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (hugeDelegate) SizeSSZDyn(_ sszutils.DynamicSpecs) int {
	limit := int(sszutils.MaxSszSize)
	return limit + 1
}
func (hugeDelegate) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type cycleDelegatedSelf struct {
	V    uint64
	Next []cycleDelegatedSelf `ssz-max:"4"`
}

func (cycleDelegatedSelf) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (cycleDelegatedSelf) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (cycleDelegatedSelf) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 12 }
func (cycleDelegatedSelf) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type cycleDelegatedPairA struct {
	V  uint64
	Bs []cycleDelegatedPairB `ssz-max:"4"`
}

func (cycleDelegatedPairA) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (cycleDelegatedPairA) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (cycleDelegatedPairA) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 12 }
func (cycleDelegatedPairA) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

type cycleDelegatedPairB struct {
	W  uint32
	As []cycleDelegatedPairA `ssz-max:"4"`
}

func (cycleDelegatedPairB) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (cycleDelegatedPairB) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }
func (cycleDelegatedPairB) SizeSSZDyn(_ sszutils.DynamicSpecs) int                  { return 8 }
func (cycleDelegatedPairB) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

var (
	_ = sszutils.Annotate[cycleDelegatedA](`ssz-static:"false"`)
	_ = sszutils.Annotate[cycleDelegatedOff](`ssz-static:"true"`)
	_ = sszutils.Annotate[cycleDelegatedOpaque](`ssz-static:"false"`)
	_ = sszutils.Annotate[cycleDelegatedSelf](`ssz-static:"false"`)
	_ = sszutils.Annotate[hugeDelegate](`ssz-static:"true"`)
	_ = sszutils.Annotate[cycleDelegatedPairA](`ssz-static:"false"`)
	_ = sszutils.Annotate[cycleDelegatedPairB](`ssz-static:"false"`)
	_ = sszutils.Annotate[delegatedFixedSize](`ssz-static:"true"`)
	_ = sszutils.Annotate[delegatedVarSize](`ssz-static:"false"`)
	_ = sszutils.Annotate[delegatedSpecStatic](`ssz-static:"true"`)
	_ = sszutils.Annotate[partiallyDelegated](`ssz-static:"true"`)
	_ = sszutils.Annotate[delegatedViewSchema](`ssz-static:"true"`)
	_ = sszutils.Annotate[delegatedViewNilSchema](`ssz-static:"true"`)
	_ = sszutils.Annotate[delegatedBadStatic](`ssz-static:"maybe"`)
	_ = sszutils.Annotate[delegatedNegSize](`ssz-static:"true"`)
)

// A fully-delegated type that declares ssz-static must build a shallow descriptor:
// no subtree recursion (so a structurally-invalid innard is never reached) and
// size-ness from the annotation, with the fixed size read from the type's sizer.
// A fully-delegated type is built shallow unless its structure closes a cycle
// with a build in flight: then it is traversed, so both members carry the
// recursion flag and the walkers count the cycle's levels. An opaque partner
// on a cycle keeps the shallow descriptor.
func TestTypeCache_DelegatedCycleIsRefused(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// A delegated type on a cycle with a type described here is refused,
	// whether its structure could be traversed or not.
	for _, tc := range []struct {
		root    any
		partner string
		member  string
	}{
		{cycleDelegatedB{}, "cycleDelegatedA", "cycleDelegatedB"},
		{cycleOpaqueC{}, "cycleDelegatedOpaque", "cycleOpaqueC"},
	} {
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(tc.root), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), tc.partner) || !strings.Contains(err.Error(), tc.member) || !strings.Contains(err.Error(), "generated in one run") {
			t.Fatalf("build %T: err = %v, want the cycle between %s and %s refused", tc.root, err, tc.partner, tc.member)
		}
	}

	// A delegated type off any cycle, one whose cycle stays within itself and
	// a pair that delegate together are built shallow.
	for _, v := range []any{cycleDelegatedOffHolder{}, cycleDelegatedSelf{}, cycleDelegatedPairA{}} {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(v), nil, nil, nil)
		if err != nil {
			t.Fatalf("build %T: %v", v, err)
		}
		if _, holder := v.(cycleDelegatedOffHolder); holder {
			desc = desc.ContainerDesc.Fields[0].Type
		}
		if desc.ContainerDesc != nil || desc.SszCompatFlags&SszCompatFlagDynamicMarshaler == 0 {
			t.Fatalf("%T: traversed=%v delegated=%v, want a shallow delegated descriptor", v, desc.ContainerDesc != nil, desc.SszCompatFlags&SszCompatFlagDynamicMarshaler != 0)
		}
	}
}

// A delegated sizer's result enters the size domain and is bounded there. A
// size past the limit is stated as a number where the target's int holds one
// and wraps negative where it does not, which states no size at all; neither
// leaves the type with a fixed size.
func TestTypeCache_DelegatedSizePastLimit(t *testing.T) {
	desc, err := NewTypeCache(&dummyDynamicSpecs{}).GetTypeDescriptor(reflect.TypeOf(hugeDelegate{}), nil, nil, nil)
	if err != nil {
		return
	}
	if desc.Size != 0 || desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
		t.Fatalf("descriptor states size %d, dynamic=%v; want no fixed size", desc.Size, desc.SszTypeFlags&SszTypeFlagIsDynamic != 0)
	}
}

func TestTypeCache_DelegatedShallowBuild(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	t.Run("StaticSizeFromSizer", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(delegatedFixedSize{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("expected shallow build, got error: %v", err)
		}
		if desc.ContainerDesc != nil {
			t.Error("expected shallow descriptor (nil ContainerDesc), subtree was built")
		}
		// 32 comes from the type's SizeSSZDyn, called on a zero value.
		if desc.Size != 32 || desc.SszTypeFlags&SszTypeFlagIsDynamic != 0 {
			t.Errorf("expected fixed Size 32 from sizer, got Size=%d dynamic=%v", desc.Size, desc.SszTypeFlags&SszTypeFlagIsDynamic != 0)
		}
		if desc.SszCompatFlags&SszCompatFlagDynamicMarshaler == 0 {
			t.Error("expected delegation compat flags to be set on the shallow descriptor")
		}
	})

	t.Run("SpecDependentStaticSize", func(t *testing.T) {
		// The static size depends on a spec value resolved by the sizer.
		specCache := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"STATIC_SIZE": 40}})
		desc, err := specCache.GetTypeDescriptor(reflect.TypeOf(delegatedSpecStatic{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("expected shallow build, got error: %v", err)
		}
		if desc.ContainerDesc != nil {
			t.Error("expected shallow descriptor")
		}
		if desc.Size != 40 {
			t.Errorf("expected spec-resolved Size 40, got %d", desc.Size)
		}
	})

	t.Run("StaticSizeNilSpecsFallsBack", func(t *testing.T) {
		// With no specs the sizer must still run (non-nil fallback) and return the
		// static default rather than panicking.
		nilCache := NewTypeCache(nil)
		desc, err := nilCache.GetTypeDescriptor(reflect.TypeOf(delegatedSpecStatic{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("expected shallow build with nil specs, got error: %v", err)
		}
		if desc.Size != 16 {
			t.Errorf("expected default Size 16 with nil specs, got %d", desc.Size)
		}
	})

	t.Run("VariableSize", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(delegatedVarSize{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("expected shallow build, got error: %v", err)
		}
		if desc.ContainerDesc != nil {
			t.Error("expected shallow descriptor, subtree was built")
		}
		if desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
			t.Error(`expected IsDynamic for ssz-static:"false"`)
		}
	})

	t.Run("NoAnnotationRecurses", func(t *testing.T) {
		// Without a size annotation the gate is off: a fully-delegated type still
		// recurses (opt-in), so a valid innard yields a full descriptor.
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(delegatedNoAnnotation{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.ContainerDesc == nil {
			t.Error("expected full descriptor (recursion) when no size annotation is present")
		}
	})

	t.Run("InvalidStaticValueRejected", func(t *testing.T) {
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(delegatedBadStatic{}), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "invalid ssz-static value") {
			t.Fatalf("expected invalid ssz-static rejection, got: %v", err)
		}
	})

	// A sizer that refuses states no size rather than an invalid one, so the
	// type is described without a fixed size and the refusal is reported where
	// a size is actually asked for.
	t.Run("RefusingSizerDescribedAsDynamic", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(delegatedNegSize{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("a refusing sizer should not refuse the type: %v", err)
		}
		if desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 || desc.Size != 0 {
			t.Errorf("descriptor states size %d, dynamic=%v; want no fixed size", desc.Size, desc.SszTypeFlags&SszTypeFlagIsDynamic != 0)
		}
	})

	t.Run("PartialDelegationRecurses", func(t *testing.T) {
		// Only DynamicMarshaler is implemented, so the type is not fully delegated
		// and the gate stays off despite the annotation.
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(partiallyDelegated{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.ContainerDesc == nil {
			t.Error("expected full descriptor (recursion) for a partially-delegated type")
		}
	})

	t.Run("ViewFullyDelegated", func(t *testing.T) {
		// A view descriptor (runtime != schema) that delegates through the full
		// dynamic view interface set, with a size annotation on the schema type,
		// must also build shallow.
		desc, err := cache.GetTypeDescriptorWithSchema(
			reflect.TypeOf(delegatedViewRuntime{}),
			reflect.TypeOf(delegatedViewSchema{}),
			nil, nil, nil,
		)
		if err != nil {
			t.Fatalf("expected shallow view build, got error: %v", err)
		}
		if desc.ContainerDesc != nil {
			t.Error("expected shallow view descriptor (nil ContainerDesc)")
		}
		if desc.GoTypeFlags&GoTypeFlagIsView == 0 {
			t.Error("expected view flag to be set")
		}
		if desc.Size != 32 {
			t.Errorf("expected fixed Size 32, got %d", desc.Size)
		}
		if desc.SszCompatFlags&SszCompatFlagDynamicViewMarshaler == 0 {
			t.Error("expected view delegation compat flags to be set")
		}
	})

	t.Run("ViewSizerUnusable", func(t *testing.T) {
		// A view the runtime type's dispatcher does not serve is walked like any
		// other view, so the error is the walk's, about the empty field.
		_, err := cache.GetTypeDescriptorWithSchema(
			reflect.TypeOf(delegatedViewNilRuntime{}),
			reflect.TypeOf(delegatedViewNilSchema{}),
			nil, nil, nil,
		)
		if err == nil || !strings.Contains(err.Error(), "has no SSZ fields") {
			t.Fatalf("expected the view to be walked, got: %v", err)
		}
	})

	t.Run("ViewArrayLargerThanBacking", func(t *testing.T) {
		// A view/schema fixed-array field must not declare more elements than the
		// runtime backing array holds: there is no storage for the extra elements,
		// so it is rejected. A smaller schema stays valid (the Go array is sized for
		// the largest preset and a view may use only a prefix of it).
		type viewArrBacking struct{ H [32]byte }
		type viewArrLarger struct{ H [48]byte }
		type viewArrSmaller struct{ H [20]byte }

		_, err := cache.GetTypeDescriptorWithSchema(
			reflect.TypeOf(viewArrBacking{}),
			reflect.TypeOf(viewArrLarger{}),
			nil, nil, nil,
		)
		if err == nil || !strings.Contains(err.Error(), "exceeds the backing array length") {
			t.Fatalf("expected view schema array-length error, got: %v", err)
		}

		if _, err := cache.GetTypeDescriptorWithSchema(
			reflect.TypeOf(viewArrBacking{}),
			reflect.TypeOf(viewArrSmaller{}),
			nil, nil, nil,
		); err != nil {
			t.Fatalf("a smaller view array should be allowed, got: %v", err)
		}
	})
}

// Test max hint expressions using dynssz-max tag
func TestTypeCache_MaxHintExpressions(t *testing.T) {
	// Create DynSsz with spec value resolver
	ds := &dummyDynamicSpecs{
		specValues: map[string]uint64{
			"MAX_VALIDATORS": 65536,
		},
	}
	cache := NewTypeCache(ds)

	// Test with max hint containing expression via dynssz-max tag
	type TestStruct struct {
		Data []byte `ssz-max:"100" dynssz-max:"MAX_VALIDATORS"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify the limit was set
	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszTypeFlags&SszTypeFlagHasLimit == 0 {
		t.Error("expected SszTypeFlagHasLimit to be set")
	}
	// Should have dynamic max flag set
	if field.Type.SszTypeFlags&SszTypeFlagHasDynamicMax == 0 {
		t.Error("expected SszTypeFlagHasDynamicMax to be set")
	}
}

// Test list with string type for coverage
func TestTypeCache_ListWithString(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test list with string type
	type TestStruct struct {
		Name string `ssz-max:"100"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify string flag is set on field
	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.GoTypeFlags&GoTypeFlagIsString == 0 {
		t.Error("expected GoTypeFlagIsString to be set")
	}
}

// Test vector with string type for coverage
func TestTypeCache_VectorWithString(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test vector with string type
	type TestStruct struct {
		Name string `ssz-size:"32"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszType != SszVectorType {
		t.Errorf("expected SszVectorType, got %v", field.Type.SszType)
	}
}

// Test list with size hint
func TestTypeCache_ListWithSizeHint(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test list with size and max hints
	type TestStruct struct {
		Data []uint32 `ssz-size:"10"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	// With ssz-size hint, it becomes a vector, not a list
	if field.Type.SszType != SszVectorType {
		t.Errorf("expected SszVectorType, got %v", field.Type.SszType)
	}
}

// Test list with dynamic size hint
func TestTypeCache_ListWithDynamicSizeHint(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test list with dynamic size hint
	type TestStruct struct {
		Data []uint32 `ssz-size:"?" ssz-max:"100"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	// With dynamic size hint (?), it should be a list
	if field.Type.SszType != SszListType {
		t.Errorf("expected SszListType, got %v", field.Type.SszType)
	}
}

// Test bitvector with bit size hint
func TestTypeCache_BitvectorWithBitSize(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test bitvector with bit size hint
	type TestStruct struct {
		Flags []byte `ssz-type:"bitvector" ssz-bitsize:"32"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.BitSize != 32 {
		t.Errorf("expected BitSize 32, got %d", field.Type.BitSize)
	}
}

// annotatedBitsArray and annotatedBitsSlice carry a bit size by expression
// only, as a type-level annotation.
type annotatedBitsArray [4]byte

var _ = sszutils.Annotate[annotatedBitsArray](`ssz-type:"bitvector" dynssz-bitsize:"UNDEFINED_ANN_BITS"`)

type annotatedBitsSlice []byte

var _ = sszutils.Annotate[annotatedBitsSlice](`ssz-type:"bitvector" dynssz-bitsize:"UNDEFINED_ANN_BITS"`)

// annotatedBitsMatrix names the bit size of its inner dimension, which is an
// array; annotatedBitsScalarDim names a bit size for a dimension that is a
// scalar and has no length at all.
type annotatedBitsMatrix [2][4]byte

var _ = sszutils.Annotate[annotatedBitsMatrix](`ssz-type:"?,bitvector" dynssz-bitsize:"?,UNDEFINED_ANN_BITS"`)

type annotatedBitsScalarDim [4]byte

var _ = sszutils.Annotate[annotatedBitsScalarDim](`dynssz-bitsize:"?,UNDEFINED_ANN_BITS"`)

// annotatedBitsPtrMatrix reaches its inner array through a pointer;
// annotatedBitsDeepDim names a dimension the type does not have.
type annotatedBitsPtrMatrix [2]*[4]byte

var _ = sszutils.Annotate[annotatedBitsPtrMatrix](`ssz-type:"?,bitvector" dynssz-bitsize:"?,UNDEFINED_ANN_BITS"`)

type annotatedBitsDeepDim [4]byte

var _ = sszutils.Annotate[annotatedBitsDeepDim](`dynssz-bitsize:"?,?,UNDEFINED_ANN_BITS"`)

// The array fallback applies to an annotated top-level type as it does to a
// field tag; an annotated slice still has nothing to fall back to.
func TestTypeCache_AnnotatedBitsizeExpressionWithoutStaticFallback(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(annotatedBitsArray{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("annotated array: %v", err)
	}
	if desc.Len != 4 || desc.BitSize != 0 || desc.SizeExpression == nil || *desc.SizeExpression != "UNDEFINED_ANN_BITS" {
		t.Fatalf("annotated array: Len=%d BitSize=%d expr=%v, want 4, 0, UNDEFINED_ANN_BITS", desc.Len, desc.BitSize, desc.SizeExpression)
	}
	_, err = cache.GetTypeDescriptor(reflect.TypeOf(annotatedBitsSlice{}), nil, nil, nil)
	if !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Fatalf("annotated slice: err = %v, want ErrInvalidConstraint", err)
	}
	desc, err = cache.GetTypeDescriptor(reflect.TypeOf(annotatedBitsMatrix{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("annotated matrix: %v", err)
	}
	if desc.ElemDesc.Len != 4 || desc.ElemDesc.BitSize != 0 {
		t.Fatalf("annotated matrix inner: Len=%d BitSize=%d, want 4, 0", desc.ElemDesc.Len, desc.ElemDesc.BitSize)
	}
	_, err = cache.GetTypeDescriptor(reflect.TypeOf(annotatedBitsScalarDim{}), nil, nil, nil)
	if !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Fatalf("annotated scalar dimension: err = %v, want ErrInvalidConstraint", err)
	}
	desc, err = cache.GetTypeDescriptor(reflect.TypeOf(annotatedBitsPtrMatrix{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("annotated pointer matrix: %v", err)
	}
	if desc.ElemDesc.Len != 4 || desc.ElemDesc.BitSize != 0 {
		t.Fatalf("annotated pointer matrix inner: Len=%d BitSize=%d, want 4, 0", desc.ElemDesc.Len, desc.ElemDesc.BitSize)
	}
	_, err = cache.GetTypeDescriptor(reflect.TypeOf(annotatedBitsDeepDim{}), nil, nil, nil)
	if !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Fatalf("annotated missing dimension: err = %v, want ErrInvalidConstraint", err)
	}
}

// A bit size named by an expression with no static fallback leaves an array
// at its own length while the value is undefined, and takes the resolved
// width once it is.
func TestTypeCache_BitsizeExpressionWithoutStaticFallback(t *testing.T) {
	type TestStruct struct {
		Flags [4]byte `ssz-type:"bitvector" dynssz-bitsize:"FLAG_BITS"`
	}
	for _, tc := range []struct {
		name    string
		specs   map[string]uint64
		len     int64
		bitSize int64
	}{
		{"undefined", nil, 4, 0},
		{"12 bits", map[string]uint64{"FLAG_BITS": 12}, 2, 12},
		{"32 bits", map[string]uint64{"FLAG_BITS": 32}, 4, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := NewTypeCache(&dummyDynamicSpecs{specValues: tc.specs})
			desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			field := desc.ContainerDesc.Fields[0].Type
			if field.Len != tc.len {
				t.Errorf("Len = %d, want %d", field.Len, tc.len)
			}
			if field.BitSize != tc.bitSize {
				t.Errorf("BitSize = %d, want %d", field.BitSize, tc.bitSize)
			}
			if field.SizeExpression == nil || *field.SizeExpression != "FLAG_BITS" {
				t.Errorf("SizeExpression = %v, want FLAG_BITS", field.SizeExpression)
			}
		})
	}
}

// Test bitlist from type name detection
func TestTypeCache_BitlistFromTypeNameDetection(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test bitlist from type name detection
	type TestBitlist []uint8

	type TestStruct struct {
		Flags TestBitlist `ssz-max:"64"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszType != SszBitlistType {
		t.Errorf("expected SszBitlistType, got %v", field.Type.SszType)
	}
}

// Test container with embedded struct
func TestTypeCache_EmbeddedStruct(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	type Inner struct {
		A uint32
	}

	type Outer struct {
		B uint64
		C Inner
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(Outer{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) != 2 {
		t.Fatal("expected container with 2 fields")
	}

	// Second field should be a container
	field := desc.ContainerDesc.Fields[1]
	if field.Type.SszType != SszContainerType {
		t.Errorf("expected SszContainerType for inner struct, got %v", field.Type.SszType)
	}
}

// Test vector with nested dynamic elements
func TestTypeCache_VectorWithNestedDynamic(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Test vector with dynamic nested type
	type Inner struct {
		Data []byte `ssz-max:"100"`
	}

	type Outer struct {
		Items []Inner `ssz-size:"3"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(Outer{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	// Vector with dynamic elements should still be a vector but with IsDynamic flag
	if field.Type.SszType != SszVectorType {
		t.Errorf("expected SszVectorType, got %v", field.Type.SszType)
	}
	if field.Type.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
		t.Error("expected SszTypeFlagIsDynamic to be set for vector with dynamic elements")
	}
}

type TestTypeWithInvalidHashTreeRootWith1 struct{ Value uint64 }

func (t *TestTypeWithInvalidHashTreeRootWith1) HashTreeRootWith() error {
	return errors.New("test HashTreeRootWith error")
}

type TestTypeWithInvalidHashTreeRootWith2 struct{ Value uint64 }

func (t *TestTypeWithInvalidHashTreeRootWith2) HashTreeRootWith(in1 uint64) uint64 {
	return in1
}

// Test extended type error cases
func TestTypeCache_ExtendedTypes(t *testing.T) {
	ds := &dummyDynamicSpecs{}

	t.Run("DisabledExtendedTypes", func(t *testing.T) {
		cache := NewTypeCache(ds)
		// ExtendedTypes defaults to false

		tests := []struct {
			name     string
			typ      reflect.Type
			hints    []SszTypeHint
			expected string
		}{
			{
				name:     "int8 disabled",
				typ:      reflect.TypeOf(int8(0)),
				hints:    []SszTypeHint{{Type: SszInt8Type}},
				expected: "signed integers are not supported in SSZ",
			},
			{
				name:     "int16 disabled",
				typ:      reflect.TypeOf(int16(0)),
				hints:    []SszTypeHint{{Type: SszInt16Type}},
				expected: "signed integers are not supported in SSZ",
			},
			{
				name:     "int32 disabled",
				typ:      reflect.TypeOf(int32(0)),
				hints:    []SszTypeHint{{Type: SszInt32Type}},
				expected: "signed integers are not supported in SSZ",
			},
			{
				name:     "int64 disabled",
				typ:      reflect.TypeOf(int64(0)),
				hints:    []SszTypeHint{{Type: SszInt64Type}},
				expected: "signed integers are not supported in SSZ",
			},
			{
				name:     "float32 disabled",
				typ:      reflect.TypeOf(float32(0)),
				hints:    []SszTypeHint{{Type: SszFloat32Type}},
				expected: "floating-point numbers are not supported in SSZ",
			},
			{
				name:     "float64 disabled",
				typ:      reflect.TypeOf(float64(0)),
				hints:    []SszTypeHint{{Type: SszFloat64Type}},
				expected: "floating-point numbers are not supported in SSZ",
			},
			{
				name:     "optional disabled",
				typ:      reflect.TypeOf((*int16)(nil)),
				hints:    []SszTypeHint{{Type: SszOptionalType}},
				expected: "optional types are not supported in SSZ",
			},
			{
				name:     "bigint disabled",
				typ:      reflect.TypeOf(struct{}{}),
				hints:    []SszTypeHint{{Type: SszBigIntType}},
				expected: "big integers are not supported in SSZ",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, nil, nil, tt.hints)
				if err == nil {
					t.Errorf("Expected error for %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("EnabledExtendedTypes", func(t *testing.T) {
		cache := NewTypeCache(ds)
		cache.ExtendedTypes = true

		successTests := []struct {
			name string
			typ  reflect.Type
		}{
			{"int8", reflect.TypeOf(int8(0))},
			{"int16", reflect.TypeOf(int16(0))},
			{"int32", reflect.TypeOf(int32(0))},
			{"int64", reflect.TypeOf(int64(0))},
			{"float32", reflect.TypeOf(float32(0))},
			{"float64", reflect.TypeOf(float64(0))},
		}

		for _, tt := range successTests {
			t.Run(tt.name, func(t *testing.T) {
				desc, err := cache.GetTypeDescriptor(tt.typ, nil, nil, nil)
				if err != nil {
					t.Errorf("Unexpected error for %s: %v", tt.name, err)
					return
				}
				if desc == nil {
					t.Errorf("Expected descriptor for %s", tt.name)
				}
			})
		}
	})

	t.Run("WrongKindErrors", func(t *testing.T) {
		cache := NewTypeCache(ds)
		cache.ExtendedTypes = true

		tests := []struct {
			name     string
			typ      reflect.Type
			hints    []SszTypeHint
			expected string
		}{
			{
				name:     "int8 with wrong kind",
				typ:      reflect.TypeOf(uint8(0)),
				hints:    []SszTypeHint{{Type: SszInt8Type}},
				expected: "int8 ssz type can only be represented by int8 types",
			},
			{
				name:     "int16 with wrong kind",
				typ:      reflect.TypeOf(uint16(0)),
				hints:    []SszTypeHint{{Type: SszInt16Type}},
				expected: "int16 ssz type can only be represented by int16 types",
			},
			{
				name:     "int32 with wrong kind",
				typ:      reflect.TypeOf(uint32(0)),
				hints:    []SszTypeHint{{Type: SszInt32Type}},
				expected: "int32 ssz type can only be represented by int32 types",
			},
			{
				name:     "int64 with wrong kind",
				typ:      reflect.TypeOf(uint64(0)),
				hints:    []SszTypeHint{{Type: SszInt64Type}},
				expected: "int64 ssz type can only be represented by int64 types",
			},
			{
				name:     "float32 with wrong kind",
				typ:      reflect.TypeOf(uint32(0)),
				hints:    []SszTypeHint{{Type: SszFloat32Type}},
				expected: "float32 ssz type can only be represented by float32 types",
			},
			{
				name:     "float64 with wrong kind",
				typ:      reflect.TypeOf(uint64(0)),
				hints:    []SszTypeHint{{Type: SszFloat64Type}},
				expected: "float64 ssz type can only be represented by float64 types",
			},
			{
				name:     "optional with non-pointer",
				typ:      reflect.TypeOf(int16(0)),
				hints:    []SszTypeHint{{Type: SszOptionalType}},
				expected: "optional ssz type can only be represented by pointer types",
			},
			{
				name:     "bigint with non-struct",
				typ:      reflect.TypeOf(uint64(0)),
				hints:    []SszTypeHint{{Type: SszBigIntType}},
				expected: "bigint ssz type can only be represented by math/big.Int",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := cache.GetTypeDescriptor(tt.typ, nil, nil, tt.hints)
				if err == nil {
					t.Errorf("Expected error for %s", tt.name)
					return
				}
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
				}
			})
		}
	})

	t.Run("OptionalDescriptor", func(t *testing.T) {
		cache := NewTypeCache(ds)
		cache.ExtendedTypes = true

		// optional pointer to uint16
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf((*uint16)(nil)),
			nil, nil,
			[]SszTypeHint{{Type: SszOptionalType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszType != SszOptionalType {
			t.Errorf("expected SszOptionalType, got %v", desc.SszType)
		}
		if desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
			t.Error("expected optional to be dynamic")
		}
		if desc.ElemDesc == nil {
			t.Error("expected ElemDesc to be set")
		}
	})

	t.Run("OptionalDescriptorWithHints", func(t *testing.T) {
		cache := NewTypeCache(ds)
		cache.ExtendedTypes = true

		// optional pointer to uint16; the size hints forward through the
		// optional to the element, and no limit reaches the leaf (a leaf has
		// no capacity to bound).
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf((*uint16)(nil)),
			[]SszSizeHint{{Size: 0}, {Size: 2}},
			[]SszMaxSizeHint{{Size: 0}},
			[]SszTypeHint{{Type: SszOptionalType}, {Type: SszUint16Type}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszType != SszOptionalType {
			t.Errorf("expected SszOptionalType, got %v", desc.SszType)
		}
		if desc.ElemDesc == nil {
			t.Error("expected ElemDesc to be set")
		}
	})

	t.Run("BigIntDescriptor", func(t *testing.T) {
		cache := NewTypeCache(ds)
		cache.ExtendedTypes = true

		// A bigint is read and written through big.Int's methods, so only
		// big.Int itself carries the hint.
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf(big.Int{}),
			nil, nil,
			[]SszTypeHint{{Type: SszBigIntType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszType != SszBigIntType {
			t.Errorf("expected SszBigIntType, got %v", desc.SszType)
		}
		if desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
			t.Error("expected bigint to be dynamic")
		}
	})

	// Optional-list (canonical List[T, 1]) works without ExtendedTypes since
	// it has no custom shape.
	t.Run("OptionalListDescriptor", func(t *testing.T) {
		cache := NewTypeCache(ds)

		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf((*uint32)(nil)),
			nil, nil,
			[]SszTypeHint{{Type: SszOptionalListType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszType != SszOptionalListType {
			t.Errorf("expected SszOptionalListType, got %v", desc.SszType)
		}
		if desc.Limit != 1 {
			t.Errorf("expected Limit=1, got %d", desc.Limit)
		}
		if desc.SszTypeFlags&SszTypeFlagHasLimit == 0 {
			t.Error("expected SszTypeFlagHasLimit to be set")
		}
		if desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
			t.Error("expected optional-list to be dynamic")
		}
		if desc.ElemDesc == nil {
			t.Fatal("expected ElemDesc to be set")
		}
		if desc.ElemDesc.SszType != SszUint32Type {
			t.Errorf("expected child SszUint32Type, got %v", desc.ElemDesc.SszType)
		}
	})

	t.Run("OptionalListDescriptorWithChildHints", func(t *testing.T) {
		cache := NewTypeCache(ds)

		// Child size and max hints get forwarded to the element descriptor. The
		// optional-list framing consumes only the leading ssz-type dimension (its
		// own "optional-list" hint); the size/max hints all describe the element T
		// and are forwarded in full, so the element list's ssz-max:"32" lands on
		// the inner []byte and gives it Limit 32.
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf((*[]byte)(nil)),
			nil,
			[]SszMaxSizeHint{{Size: 32}},
			[]SszTypeHint{{Type: SszOptionalListType}, {Type: SszListType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszType != SszOptionalListType {
			t.Errorf("expected SszOptionalListType, got %v", desc.SszType)
		}
		if desc.ElemDesc == nil || desc.ElemDesc.SszType != SszListType {
			t.Fatalf("expected child SszListType, got %v", desc.ElemDesc)
		}
		if desc.ElemDesc.Limit != 32 {
			t.Errorf("expected child Limit=32, got %d", desc.ElemDesc.Limit)
		}
	})

	t.Run("OptionalListNonPointer", func(t *testing.T) {
		cache := NewTypeCache(ds)

		_, err := cache.GetTypeDescriptor(
			reflect.TypeOf(uint32(0)),
			nil, nil,
			[]SszTypeHint{{Type: SszOptionalListType}},
		)
		if err == nil {
			t.Fatal("expected error for optional-list with non-pointer type")
		}
		if !strings.Contains(err.Error(), "optional-list ssz type can only be represented by pointer") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	// Inner descriptor build error propagates from the child getTypeDescriptor call.
	t.Run("OptionalListInnerBuildError", func(t *testing.T) {
		cache := NewTypeCache(ds)

		// chan is unsupported in SSZ; building the child descriptor fails.
		_, err := cache.GetTypeDescriptor(
			reflect.TypeOf((*chan int)(nil)),
			nil, nil,
			[]SszTypeHint{{Type: SszOptionalListType}},
		)
		if err == nil {
			t.Fatal("expected error for optional-list with unsupported inner type")
		}
	})

	// Optional/optional-list must preserve the (runtime, schema) pairing for
	// the inner element when used with a view descriptor.
	t.Run("OptionalListViewPairing", func(t *testing.T) {
		type runtimeInner struct {
			A uint32
			B uint64
		}
		type schemaInner struct {
			A uint32
			B uint64
		}

		cache := NewTypeCache(ds)
		desc, err := cache.GetTypeDescriptorWithSchema(
			reflect.TypeOf((*runtimeInner)(nil)),
			reflect.TypeOf((*schemaInner)(nil)),
			nil, nil,
			[]SszTypeHint{{Type: SszOptionalListType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.ElemDesc == nil {
			t.Fatal("expected ElemDesc to be set")
		}
		if desc.ElemDesc.Type != reflect.TypeOf(runtimeInner{}) {
			t.Errorf("expected ElemDesc.Type to be runtimeInner, got %v", desc.ElemDesc.Type)
		}
		if desc.ElemDesc.SchemaType != reflect.TypeOf(schemaInner{}) {
			t.Errorf("expected ElemDesc.SchemaType to be schemaInner, got %v", desc.ElemDesc.SchemaType)
		}
	})

	t.Run("OptionalViewPairing", func(t *testing.T) {
		type runtimeInner struct {
			A uint32
		}
		type schemaInner struct {
			A uint32
		}

		cache := NewTypeCache(ds)
		cache.ExtendedTypes = true
		desc, err := cache.GetTypeDescriptorWithSchema(
			reflect.TypeOf((*runtimeInner)(nil)),
			reflect.TypeOf((*schemaInner)(nil)),
			nil, nil,
			[]SszTypeHint{{Type: SszOptionalType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.ElemDesc == nil {
			t.Fatal("expected ElemDesc to be set")
		}
		if desc.ElemDesc.Type != reflect.TypeOf(runtimeInner{}) {
			t.Errorf("expected ElemDesc.Type to be runtimeInner, got %v", desc.ElemDesc.Type)
		}
		if desc.ElemDesc.SchemaType != reflect.TypeOf(schemaInner{}) {
			t.Errorf("expected ElemDesc.SchemaType to be schemaInner, got %v", desc.ElemDesc.SchemaType)
		}
	})
}

// Test ParseSszType for all types
func TestParseSszType(t *testing.T) {
	tests := []struct {
		input    string
		expected SszType
	}{
		// auto/unspecified
		{"?", SszUnspecifiedType},
		{"auto", SszUnspecifiedType},
		{"custom", SszCustomType},
		{"wrapper", SszTypeWrapperType},
		{"type-wrapper", SszTypeWrapperType},

		// basic types
		{"bool", SszBoolType},
		{"uint8", SszUint8Type},
		{"uint16", SszUint16Type},
		{"uint32", SszUint32Type},
		{"uint64", SszUint64Type},
		{"uint128", SszUint128Type},
		{"uint256", SszUint256Type},

		// complex types
		{"container", SszContainerType},
		{"list", SszListType},
		{"vector", SszVectorType},
		{"bitlist", SszBitlistType},
		{"bitvector", SszBitvectorType},
		{"progressive-list", SszProgressiveListType},
		{"progressive-bitlist", SszProgressiveBitlistType},
		{"progressive-container", SszProgressiveContainerType},
		{"compatible-union", SszCompatibleUnionType},
		{"union", SszUnionType},

		// extended types
		{"int8", SszInt8Type},
		{"int16", SszInt16Type},
		{"int32", SszInt32Type},
		{"int64", SszInt64Type},
		{"float32", SszFloat32Type},
		{"float64", SszFloat64Type},
		{"bigint", SszBigIntType},
		{"optional", SszOptionalType},

		// canonical SSZ encodings expressed via Go conveniences
		{"optional-list", SszOptionalListType},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result, err := ParseSszType(tt.input)
			if err != nil {
				t.Errorf("unexpected error for '%s': %v", tt.input, err)
				return
			}
			if result != tt.expected {
				t.Errorf("expected %v, got %v", tt.expected, result)
			}
		})
	}

	// Test invalid type
	_, err := ParseSszType("invalidtype")
	if err == nil {
		t.Error("expected error for invalid type")
	}
}

// Test types with invalid HashTreeRootWith method
func TestTypeCache_InvalidHashTreeRootWith(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestTypeWithInvalidHashTreeRootWith1{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.HashTreeRootWithMethod != nil {
		t.Errorf("expected HashTreeRootWithMethod to be nil, got %v", desc.HashTreeRootWithMethod)
	}

	desc, err = cache.GetTypeDescriptor(reflect.TypeOf(TestTypeWithInvalidHashTreeRootWith2{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.HashTreeRootWithMethod != nil {
		t.Errorf("expected HashTreeRootWithMethod to be nil, got %v", desc.HashTreeRootWithMethod)
	}
}

// A HashTreeRootWith is flagged as laying out chunks of a fixed size when the
// walker interface it takes has no ChunkSize.
func TestTypeCache_HashTreeRootWithFixedChunks(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	for name, tc := range map[string]struct {
		typ   reflect.Type
		with  bool
		fixed bool
	}{
		"walker interface without ChunkSize": {reflect.TypeOf(testHashTreeRootWith{}), true, true},
		"library walker":                     {reflect.TypeOf(walkerOnlyInner{}), true, false},
		"no walker parameter":                {reflect.TypeOf(TestTypeWithInvalidHashTreeRootWith1{}), false, false},
	} {
		desc, err := cache.GetTypeDescriptor(tc.typ, nil, nil, nil)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", name, err)
		}
		if got := desc.SszCompatFlags&SszCompatFlagFastsszHashRootWith != 0; got != tc.with {
			t.Errorf("%s: HashTreeRootWith flag = %v, want %v", name, got, tc.with)
		}
		if got := desc.SszCompatFlags&SszCompatFlagFixedChunkHashRootWith != 0; got != tc.fixed {
			t.Errorf("%s: fixed chunks flag = %v, want %v", name, got, tc.fixed)
		}
	}
}

// legacyWalkerList is a list with a HashTreeRootWith over a walker interface
// without ChunkSize.
type legacyWalkerList []uint64

func (l *legacyWalkerList) HashTreeRootWith(hh interface{ PutUint64(i uint64) }) error {
	return nil
}

// Where the HashTreeRootWith of a type is not delegated to, the descriptor
// says nothing about the chunks that method lays out either: a field tag that
// overrides the type, and a method promoted from an embedded field.
func TestTypeCache_FixedChunksFollowHashTreeRootWith(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	const hashWith = SszCompatFlagFastsszHashRootWith | SszCompatFlagFixedChunkHashRootWith

	own, err := cache.GetTypeDescriptor(reflect.TypeOf(struct {
		L legacyWalkerList
	}{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := own.ContainerDesc.Fields[0].Type.SszCompatFlags & hashWith; got != hashWith {
		t.Errorf("untagged field: flags %b, want %b", got, hashWith)
	}

	tagged, err := cache.GetTypeDescriptor(reflect.TypeOf(struct {
		L legacyWalkerList `ssz-max:"8"`
	}{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := tagged.ContainerDesc.Fields[0].Type.SszCompatFlags; got != 0 {
		t.Errorf("tagged field: flags %b, want none", got)
	}

	promoted, err := cache.GetTypeDescriptor(reflect.TypeOf(struct {
		testHashTreeRootWith
		B uint64
	}{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := promoted.SszCompatFlags; got != 0 {
		t.Errorf("promoted method: flags %b, want none", got)
	}
}

// Test types for view descriptor tests
type runtimeContainer struct {
	FieldA uint64
	FieldB uint32
	FieldC []byte `ssz-max:"64"`
}

type schemaContainerV1 struct {
	FieldA uint64
	FieldB uint32
}

type schemaContainerV2 struct {
	FieldB uint32
	FieldA uint64
}

type schemaContainerMissingField struct {
	FieldA uint64
	FieldX uint32 // This field doesn't exist in runtimeContainer
}

// Nested view descriptor types
type runtimeInner struct {
	Value uint64
	Data  []byte `ssz-max:"64"`
}

type runtimeOuter struct {
	ID    uint32
	Inner runtimeInner
}

type schemaInnerV1 struct {
	Value uint64
}

type schemaOuterV1 struct {
	ID    uint32
	Inner schemaInnerV1
}

// Test GetTypeDescriptorWithSchema basic functionality
func TestTypeCache_GetTypeDescriptorWithSchema(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("SameRuntimeAndSchema", func(t *testing.T) {
		runtimeType := reflect.TypeOf(runtimeContainer{})
		schemaType := runtimeType

		desc, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if desc.SszType != SszContainerType {
			t.Errorf("expected SszContainerType, got %v", desc.SszType)
		}

		// When runtime == schema, FieldIndex should match field order
		for i, field := range desc.ContainerDesc.Fields {
			if int(field.FieldIndex) != i {
				t.Errorf("field %s: expected FieldIndex %d, got %d", field.Name, i, field.FieldIndex)
			}
		}
	})

	t.Run("DifferentSchemaFieldOrder", func(t *testing.T) {
		runtimeType := reflect.TypeOf(runtimeContainer{})
		schemaType := reflect.TypeOf(schemaContainerV2{})

		desc, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Schema has FieldB first, then FieldA
		// FieldB should map to runtime index 1, FieldA to runtime index 0
		if len(desc.ContainerDesc.Fields) != 2 {
			t.Fatalf("expected 2 fields, got %d", len(desc.ContainerDesc.Fields))
		}

		// First field in schema is FieldB -> runtime index 1
		if desc.ContainerDesc.Fields[0].Name != "FieldB" {
			t.Errorf("expected first field to be FieldB, got %s", desc.ContainerDesc.Fields[0].Name)
		}
		if desc.ContainerDesc.Fields[0].FieldIndex != 1 {
			t.Errorf("FieldB: expected FieldIndex 1, got %d", desc.ContainerDesc.Fields[0].FieldIndex)
		}

		// Second field in schema is FieldA -> runtime index 0
		if desc.ContainerDesc.Fields[1].Name != "FieldA" {
			t.Errorf("expected second field to be FieldA, got %s", desc.ContainerDesc.Fields[1].Name)
		}
		if desc.ContainerDesc.Fields[1].FieldIndex != 0 {
			t.Errorf("FieldA: expected FieldIndex 0, got %d", desc.ContainerDesc.Fields[1].FieldIndex)
		}
	})

	t.Run("SchemaWithFewerFields", func(t *testing.T) {
		runtimeType := reflect.TypeOf(runtimeContainer{})
		schemaType := reflect.TypeOf(schemaContainerV1{})

		desc, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Schema only has 2 fields (FieldA and FieldB)
		if len(desc.ContainerDesc.Fields) != 2 {
			t.Fatalf("expected 2 fields, got %d", len(desc.ContainerDesc.Fields))
		}

		// Verify FieldIndex mapping
		if desc.ContainerDesc.Fields[0].Name != "FieldA" || desc.ContainerDesc.Fields[0].FieldIndex != 0 {
			t.Errorf("FieldA mapping incorrect: name=%s, index=%d", desc.ContainerDesc.Fields[0].Name, desc.ContainerDesc.Fields[0].FieldIndex)
		}
		if desc.ContainerDesc.Fields[1].Name != "FieldB" || desc.ContainerDesc.Fields[1].FieldIndex != 1 {
			t.Errorf("FieldB mapping incorrect: name=%s, index=%d", desc.ContainerDesc.Fields[1].Name, desc.ContainerDesc.Fields[1].FieldIndex)
		}
	})
}

// Test view descriptor error cases
func TestTypeCache_ViewDescriptorErrors(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("SchemaFieldNotFoundInRuntime", func(t *testing.T) {
		runtimeType := reflect.TypeOf(runtimeContainer{})
		schemaType := reflect.TypeOf(schemaContainerMissingField{})

		_, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
		if err == nil {
			t.Error("expected error for schema field not found in runtime")
			return
		}
		if !strings.Contains(err.Error(), "schema field \"FieldX\" not found in runtime type") {
			t.Errorf("unexpected error: %s", err.Error())
		}
	})
}

// Test cache keying with (runtime, schema) pairs
func TestTypeCache_CacheKeyWithSchema(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	runtimeType := reflect.TypeOf(runtimeContainer{})
	schemaV1 := reflect.TypeOf(schemaContainerV1{})
	schemaV2 := reflect.TypeOf(schemaContainerV2{})

	// Get descriptor with schema V1
	descV1, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaV1, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error for V1: %v", err)
	}

	// Get descriptor with schema V2
	descV2, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaV2, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error for V2: %v", err)
	}

	// Descriptors should be different (different field order)
	if descV1 == descV2 {
		t.Error("expected different descriptors for different schemas")
	}

	// V1 has FieldA first, V2 has FieldB first
	if descV1.ContainerDesc.Fields[0].Name != "FieldA" {
		t.Errorf("V1 first field should be FieldA, got %s", descV1.ContainerDesc.Fields[0].Name)
	}
	if descV2.ContainerDesc.Fields[0].Name != "FieldB" {
		t.Errorf("V2 first field should be FieldB, got %s", descV2.ContainerDesc.Fields[0].Name)
	}

	// Getting the same (runtime, schema) pair again should return cached descriptor
	descV1Again, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaV1, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error for V1 again: %v", err)
	}
	if descV1 != descV1Again {
		t.Error("expected same descriptor for same (runtime, schema) pair")
	}
}

// Test nested view descriptors
func TestTypeCache_NestedViewDescriptors(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("NestedContainerWithViewDescriptor", func(t *testing.T) {
		runtimeType := reflect.TypeOf(runtimeOuter{})
		schemaType := reflect.TypeOf(schemaOuterV1{})

		desc, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(desc.ContainerDesc.Fields) != 2 {
			t.Fatalf("expected 2 fields, got %d", len(desc.ContainerDesc.Fields))
		}

		// Check the Inner field
		innerField := desc.ContainerDesc.Fields[1]
		if innerField.Name != "Inner" {
			t.Errorf("expected second field to be Inner, got %s", innerField.Name)
		}

		// The inner container should have been built with the nested schema
		innerDesc := innerField.Type
		if innerDesc.SszType != SszContainerType {
			t.Errorf("expected Inner to be SszContainerType, got %v", innerDesc.SszType)
		}

		// schemaInnerV1 only has Value field, not Data
		if len(innerDesc.ContainerDesc.Fields) != 1 {
			t.Errorf("expected inner container to have 1 field, got %d", len(innerDesc.ContainerDesc.Fields))
		}

		if innerDesc.ContainerDesc.Fields[0].Name != "Value" {
			t.Errorf("expected inner field to be Value, got %s", innerDesc.ContainerDesc.Fields[0].Name)
		}

		// Verify FieldIndex points to correct runtime field (Value is at index 0 in runtimeInner)
		if innerDesc.ContainerDesc.Fields[0].FieldIndex != 0 {
			t.Errorf("expected Value FieldIndex 0, got %d", innerDesc.ContainerDesc.Fields[0].FieldIndex)
		}
	})
}

// Test view descriptor with dynamic fields
func TestTypeCache_ViewDescriptorWithDynamicFields(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	type runtimeWithDynamic struct {
		StaticField  uint64
		DynamicField []byte `ssz-max:"64"`
	}

	type schemaWithDynamic struct {
		DynamicField []byte `ssz-max:"100"`
		StaticField  uint64
	}

	runtimeType := reflect.TypeOf(runtimeWithDynamic{})
	schemaType := reflect.TypeOf(schemaWithDynamic{})

	desc, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Schema has DynamicField first (index 0), StaticField second (index 1)
	// Runtime has StaticField first (index 0), DynamicField second (index 1)
	if len(desc.ContainerDesc.Fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(desc.ContainerDesc.Fields))
	}

	// First schema field is DynamicField -> runtime index 1
	if desc.ContainerDesc.Fields[0].Name != "DynamicField" {
		t.Errorf("expected first field to be DynamicField, got %s", desc.ContainerDesc.Fields[0].Name)
	}
	if desc.ContainerDesc.Fields[0].FieldIndex != 1 {
		t.Errorf("DynamicField: expected FieldIndex 1, got %d", desc.ContainerDesc.Fields[0].FieldIndex)
	}

	// Second schema field is StaticField -> runtime index 0
	if desc.ContainerDesc.Fields[1].Name != "StaticField" {
		t.Errorf("expected second field to be StaticField, got %s", desc.ContainerDesc.Fields[1].Name)
	}
	if desc.ContainerDesc.Fields[1].FieldIndex != 0 {
		t.Errorf("StaticField: expected FieldIndex 0, got %d", desc.ContainerDesc.Fields[1].FieldIndex)
	}

	// DynFields should reference correct runtime field index
	if len(desc.ContainerDesc.DynFields) != 1 {
		t.Fatalf("expected 1 dynamic field, got %d", len(desc.ContainerDesc.DynFields))
	}

	dynField := desc.ContainerDesc.DynFields[0]
	if dynField.Field.Name != "DynamicField" {
		t.Errorf("expected dynamic field to be DynamicField, got %s", dynField.Field.Name)
	}
	// DynField.Index should be runtime field index (1)
	if dynField.Index != 1 {
		t.Errorf("expected DynField.Index 1, got %d", dynField.Index)
	}
}

// Test view descriptor with vector containing nested schema
func TestTypeCache_ViewDescriptorWithVector(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	type runtimeElem struct {
		A uint64
		B uint32
	}

	type schemaElem struct {
		B uint32
		A uint64
	}

	type runtimeWithVector struct {
		Items []runtimeElem `ssz-max:"64"`
	}

	type schemaWithVector struct {
		Items []schemaElem `ssz-max:"10"`
	}

	runtimeType := reflect.TypeOf(runtimeWithVector{})
	schemaType := reflect.TypeOf(schemaWithVector{})

	desc, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(desc.ContainerDesc.Fields) != 1 {
		t.Fatalf("expected 1 field, got %d", len(desc.ContainerDesc.Fields))
	}

	itemsField := desc.ContainerDesc.Fields[0]
	if itemsField.Type.SszType != SszListType {
		t.Errorf("expected SszListType, got %v", itemsField.Type.SszType)
	}

	// Element descriptor should reflect the schema's field order
	elemDesc := itemsField.Type.ElemDesc
	if elemDesc.SszType != SszContainerType {
		t.Errorf("expected element to be SszContainerType, got %v", elemDesc.SszType)
	}

	// Schema has B first, A second
	if len(elemDesc.ContainerDesc.Fields) != 2 {
		t.Fatalf("expected 2 element fields, got %d", len(elemDesc.ContainerDesc.Fields))
	}

	if elemDesc.ContainerDesc.Fields[0].Name != "B" {
		t.Errorf("expected first element field to be B, got %s", elemDesc.ContainerDesc.Fields[0].Name)
	}
	if elemDesc.ContainerDesc.Fields[1].Name != "A" {
		t.Errorf("expected second element field to be A, got %s", elemDesc.ContainerDesc.Fields[1].Name)
	}

	// FieldIndex should map to runtime element fields
	// runtimeElem has A at 0, B at 1
	if elemDesc.ContainerDesc.Fields[0].FieldIndex != 1 { // B in schema -> index 1 in runtime
		t.Errorf("B: expected FieldIndex 1, got %d", elemDesc.ContainerDesc.Fields[0].FieldIndex)
	}
	if elemDesc.ContainerDesc.Fields[1].FieldIndex != 0 { // A in schema -> index 0 in runtime
		t.Errorf("A: expected FieldIndex 0, got %d", elemDesc.ContainerDesc.Fields[1].FieldIndex)
	}
}

// Test concurrent access with view descriptors
func TestTypeCache_ConcurrentAccessWithSchema(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	runtimeType := reflect.TypeOf(runtimeContainer{})
	schemaV1 := reflect.TypeOf(schemaContainerV1{})
	schemaV2 := reflect.TypeOf(schemaContainerV2{})

	done := make(chan bool, 20)

	// Concurrent access with different schemas
	for i := 0; i < 10; i++ {
		go func() {
			defer func() { done <- true }()
			_, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaV1, nil, nil, nil)
			if err != nil {
				t.Errorf("concurrent GetTypeDescriptorWithSchema V1 failed: %v", err)
			}
		}()
		go func() {
			defer func() { done <- true }()
			_, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaV2, nil, nil, nil)
			if err != nil {
				t.Errorf("concurrent GetTypeDescriptorWithSchema V2 failed: %v", err)
			}
		}()
	}

	// Wait for all goroutines
	for i := 0; i < 20; i++ {
		<-done
	}
}

func TestListWithFixedSizeRejected(t *testing.T) {
	// Bug fix: ssz-type:"list" combined with a fixed ssz-size is invalid.
	// Lists use ssz-max, not ssz-size. This should return an error.
	cache := NewTypeCache(nil)

	type InvalidListWithSize struct {
		Field []uint16 `ssz-type:"list" ssz-size:"4"`
	}

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(InvalidListWithSize{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for list with fixed ssz-size, got nil")
	}
	if !strings.Contains(err.Error(), "list types cannot have a fixed ssz-size") {
		t.Errorf("unexpected error message: %v", err)
	}
}

// errorDynamicSpecs returns an error from ResolveSpecValue for testing error paths.
type errorDynamicSpecs struct {
	err error
}

func (d *errorDynamicSpecs) ResolveSpecValue(name string) (bool, uint64, error) {
	return false, 0, d.err
}

func makeField(name string, typ reflect.Type, tag reflect.StructTag) *reflect.StructField {
	return &reflect.StructField{
		Name: name,
		Type: typ,
		Tag:  tag,
	}
}

func TestGetSszSizeTagBitsizeParseError(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	field := makeField("Bad", reflect.TypeOf(uint32(0)), `ssz-bitsize:"notanumber"`)

	_, err := getSszSizeTag(ds, field)
	if err == nil {
		t.Fatal("expected error for invalid ssz-bitsize")
	}
	if !strings.Contains(err.Error(), "error parsing ssz-bitsize tag") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestTagValuesTolerateWhitespace pins whitespace handling in the struct-field
// tag parsers. `ssz-size:"8, 16"` used to fail with a raw strconv error on
// " 16" while the identical string through Annotate[T] and through a dynssz-*
// expression was accepted — three parsers, three rules.
func TestTagValuesTolerateWhitespace(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"X": 100}}

	t.Run("SszSize", func(t *testing.T) {
		field := makeField("X", reflect.TypeOf([][]byte{}), `ssz-size:"8, 16"`)
		sizes, err := getSszSizeTag(ds, field)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizes) != 2 || sizes[0].Size != 8 || sizes[1].Size != 16 {
			t.Fatalf("sizes = %+v; want sizes 8 and 16", sizes)
		}
	})

	t.Run("SszBitsize", func(t *testing.T) {
		field := makeField("X", reflect.TypeOf([]byte{}), `ssz-bitsize:" 12 "`)
		sizes, err := getSszSizeTag(ds, field)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizes) != 1 || sizes[0].Size != 12 || !sizes[0].Bits {
			t.Fatalf("sizes = %+v; want a 12-bit hint", sizes)
		}
	})

	t.Run("DynSszSize", func(t *testing.T) {
		field := makeField("X", reflect.TypeOf([]byte{}), `dynssz-size:" X "`)
		sizes, err := getSszSizeTag(ds, field)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizes) != 1 || sizes[0].Size != 100 {
			t.Fatalf("sizes = %+v; want size 100", sizes)
		}
	})

	t.Run("SszMax", func(t *testing.T) {
		field := makeField("X", reflect.TypeOf([][]byte{}), `ssz-max:"8, 16"`)
		maxes, err := getSszMaxSizeTag(ds, field)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(maxes) != 2 || maxes[0].Size != 8 || maxes[1].Size != 16 {
			t.Fatalf("maxes = %+v; want maxes 8 and 16", maxes)
		}
	})

	t.Run("DynSszMax", func(t *testing.T) {
		field := makeField("X", reflect.TypeOf([]byte{}), `ssz-max:"8" dynssz-max:" X "`)
		maxes, err := getSszMaxSizeTag(ds, field)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(maxes) != 1 || maxes[0].Size != 100 {
			t.Fatalf("maxes = %+v; want max 100", maxes)
		}
	})

	t.Run("SszType", func(t *testing.T) {
		field := makeField("X", reflect.TypeOf([][]uint32{}), `ssz-type:"list, list"`)
		hints, err := getSszTypeTag(field)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(hints) != 2 || hints[0].Type != SszListType || hints[1].Type != SszListType {
			t.Fatalf("hints = %+v; want two list hints", hints)
		}
	})

	t.Run("ParseTagsAgrees", func(t *testing.T) {
		// The Annotate/codegen-side parser must reach the same hints for the
		// same string; the two rules diverging is what the fix removed.
		_, _, maxes, err := ParseTags(`ssz-max:"8" dynssz-max:" X "`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(maxes) != 1 || maxes[0].Expr != "X" {
			t.Fatalf("maxes = %+v; want the trimmed expression X", maxes)
		}
	})
}

// TestBitlistRejectsFixedBitsizeNamesTheTag checks the diagnostic for
// ssz-bitsize on a bitlist. The rejection is correct — a bitlist has no fixed
// size — but it used to name ssz-size, a tag the user never wrote.
func TestBitlistRejectsFixedBitsizeNamesTheTag(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	type BitlistWithBitsize struct {
		X []byte `ssz-type:"bitlist" ssz-bitsize:"12" ssz-max:"64"`
	}

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(BitlistWithBitsize{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for a bitlist with a fixed bit size")
	}
	if !strings.Contains(err.Error(), "list types cannot have a fixed ssz-bitsize") {
		t.Fatalf("error should name ssz-bitsize, got: %v", err)
	}

	// A byte-unit size tag still reports ssz-size.
	type ListWithSize struct {
		X []byte `ssz-type:"list" ssz-size:"12"`
	}

	_, err = cache.GetTypeDescriptor(reflect.TypeOf(ListWithSize{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for a list with a fixed size")
	}
	if !strings.Contains(err.Error(), "list types cannot have a fixed ssz-size") {
		t.Fatalf("error should name ssz-size, got: %v", err)
	}
}

// A dimension given a length by ssz-size and marked `?` by dynssz-size is
// declared two ways at once, so the pair is rejected rather than one of the two
// silently winning.
func TestGetSszSizeTagPlaceholderMismatch(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	field := makeField("Dyn", reflect.TypeOf([]byte{}), `ssz-size:"32" dynssz-size:"?"`)

	if _, err := getSszSizeTag(ds, field); err == nil || !strings.Contains(err.Error(), "conflicting size tags") {
		t.Fatalf("err = %v, want a conflicting size tags error", err)
	}

	// Matching placeholders describe one type and are accepted.
	field = makeField("Dyn", reflect.TypeOf([][]byte{}), `ssz-size:"?,32" dynssz-size:"?,32"`)
	sizes, err := getSszSizeTag(ds, field)
	if err != nil {
		t.Fatalf("matching placeholders: %v", err)
	}
	if len(sizes) != 2 || !sizes[0].Dynamic {
		t.Fatalf("expected a dynamic outer dimension, got %+v", sizes)
	}
}

func TestGetSszSizeTagDynSszResolveError(t *testing.T) {
	ds := &errorDynamicSpecs{err: fmt.Errorf("resolve failed")}
	// dynssz-size with an expression that triggers ResolveSpecValue error
	field := makeField("Expr", reflect.TypeOf([]byte{}), `ssz-size:"32" dynssz-size:"SOME_EXPR"`)

	_, err := getSszSizeTag(ds, field)
	if err == nil {
		t.Fatal("expected error for failed spec resolution")
	}
	if !strings.Contains(err.Error(), "error parsing dynssz-size tag") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGetSszSizeTagDynSszExtraDimension(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"X": 100}}
	// dynssz-size has more dimensions than ssz-size → i >= len(sszSizes)
	field := makeField("Extra", reflect.TypeOf([]byte{}), `dynssz-size:"X"`)

	sizes, err := getSszSizeTag(ds, field)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sizes) != 1 {
		t.Fatalf("expected 1 size hint, got %d", len(sizes))
	}
	if sizes[0].Size != 100 {
		t.Fatalf("expected size 100, got %d", sizes[0].Size)
	}
}

// The same rule for limits: a dimension cannot carry a limit in one tag and the
// unbounded placeholder in the other.
func TestGetSszMaxSizeTagPlaceholderMismatch(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	field := makeField("Dyn", reflect.TypeOf([]byte{}), `ssz-max:"100" dynssz-max:"?"`)

	if _, err := getSszMaxSizeTag(ds, field); err == nil || !strings.Contains(err.Error(), "conflicting max tags") {
		t.Fatalf("err = %v, want a conflicting max tags error", err)
	}

	field = makeField("Dyn", reflect.TypeOf([][]byte{}), `ssz-max:"?,100" dynssz-max:"?,100"`)
	maxSizes, err := getSszMaxSizeTag(ds, field)
	if err != nil {
		t.Fatalf("matching placeholders: %v", err)
	}
	if len(maxSizes) != 2 || !maxSizes[0].NoValue {
		t.Fatalf("expected an unbounded outer dimension, got %+v", maxSizes)
	}
}

func TestGetSszMaxSizeTagDynSszMaxNumeric(t *testing.T) {
	ds := &dummyDynamicSpecs{}

	// A literal that differs from the static limit is refused.
	field := makeField("Num", reflect.TypeOf([]byte{}), `ssz-max:"100" dynssz-max:"200"`)
	if _, err := getSszMaxSizeTag(ds, field); err == nil {
		t.Fatal("expected a differing dynssz-max literal to be refused")
	}

	// One that repeats it is the plain static limit.
	field = makeField("Num", reflect.TypeOf([]byte{}), `ssz-max:"100" dynssz-max:"100"`)
	maxSizes, err := getSszMaxSizeTag(ds, field)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(maxSizes) != 1 || maxSizes[0].Size != 100 || maxSizes[0].Custom || maxSizes[0].Expr != "" {
		t.Fatalf("expected one static hint of max 100, got %+v", maxSizes)
	}

	// The ssz-max:"0" placeholder promises a spec value, which a literal is not.
	field = makeField("Num", reflect.TypeOf([]byte{}), `ssz-max:"0" dynssz-max:"200"`)
	if _, err = getSszMaxSizeTag(ds, field); err == nil {
		t.Fatal("expected a dynssz-max literal against the placeholder to be refused")
	}

	// A literal with no static limit is the limit.
	field = makeField("Num", reflect.TypeOf([]byte{}), `dynssz-max:"200"`)
	maxSizes, err = getSszMaxSizeTag(ds, field)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(maxSizes) != 1 || maxSizes[0].Size != 200 {
		t.Fatalf("expected one hint of max 200, got %+v", maxSizes)
	}
}

func TestGetSszMaxSizeTagDynSszMaxResolveError(t *testing.T) {
	ds := &errorDynamicSpecs{err: fmt.Errorf("resolve failed")}
	// dynssz-max with expression that triggers ResolveSpecValue error
	field := makeField("Expr", reflect.TypeOf([]byte{}), `ssz-max:"100" dynssz-max:"BAD_EXPR"`)

	_, err := getSszMaxSizeTag(ds, field)
	if err == nil {
		t.Fatal("expected error for failed spec resolution")
	}
	if !strings.Contains(err.Error(), "error parsing dynssz-max tag") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGetSszMaxSizeTagDynSszMaxExtraDimension(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"Y": 500}}
	// dynssz-max has more dimensions than ssz-max → i >= len(sszMaxSizes)
	field := makeField("Extra", reflect.TypeOf([]byte{}), `dynssz-max:"Y"`)

	maxSizes, err := getSszMaxSizeTag(ds, field)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(maxSizes) != 1 {
		t.Fatalf("expected 1 max size hint, got %d", len(maxSizes))
	}
	if maxSizes[0].Size != 500 {
		t.Fatalf("expected max size 500, got %d", maxSizes[0].Size)
	}
}

// TypeWrapper descriptor tests

type testWrapperNoReturn struct{ V uint64 }

func (t *testWrapperNoReturn) GetDescriptorType() {}

type testWrapperWrongReturn struct{ V uint64 }

func (t *testWrapperWrongReturn) GetDescriptorType() string { return "not a type" }

func TestBuildTypeWrapperNoResults(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	typeHints := []SszTypeHint{{Type: SszTypeWrapperType}}

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(testWrapperNoReturn{}), nil, nil, typeHints)
	if err == nil {
		t.Fatal("expected error for GetDescriptorType with no return values")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType returned no results") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBuildTypeWrapperWrongReturnType(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	typeHints := []SszTypeHint{{Type: SszTypeWrapperType}}

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(testWrapperWrongReturn{}), nil, nil, typeHints)
	if err == nil {
		t.Fatal("expected error for GetDescriptorType with wrong return type")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType did not return a reflect.Type") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Container descriptor error tests

type containerBadSszSize struct {
	Field []byte `ssz-size:"abc"`
}

func TestBuildContainerSszSizeTagError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(containerBadSszSize{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for invalid ssz-size tag")
	}
}

type containerBadSszMax struct {
	Field []byte `ssz-max:"abc"`
}

func TestBuildContainerSszMaxTagError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(containerBadSszMax{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for invalid ssz-max tag")
	}
}

type containerBadSszType struct {
	Field uint32 `ssz-type:"invalidtype"`
}

func TestBuildContainerSszTypeTagError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(containerBadSszType{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for invalid ssz-type tag")
	}
}

func TestListWithDynamicSizeAccepted(t *testing.T) {
	// ssz-type:"list" with ssz-size:"?" (dynamic) should be accepted
	cache := NewTypeCache(nil)

	type ValidListWithDynamicSize struct {
		Field []uint16 `ssz-type:"list" ssz-size:"?" ssz-max:"10"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(ValidListWithDynamicSize{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error for valid list: %v", err)
	}
	if desc == nil {
		t.Fatal("descriptor should not be nil")
	}
}

// A numeric dynssz-size repeats the static length; one that differs is refused.
func TestTypeCache_NumericDynSszSizeOverride(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	type Differing struct {
		Data []byte `ssz-size:"32" dynssz-size:"64"`
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(Differing{}), nil, nil, nil); err == nil {
		t.Fatal("expected a differing dynssz-size literal to be refused")
	}

	type TestStruct struct {
		Data []byte `ssz-size:"64" dynssz-size:"64"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.Len != 64 {
		t.Errorf("expected Len 64 from dynssz-size override, got %d", field.Type.Len)
	}
	if field.Type.SszType != SszVectorType {
		t.Errorf("expected SszVectorType, got %v", field.Type.SszType)
	}
}

// Test annotation with expression-based dynssz-size resolved by TypeCache specs
// (covers typecache.go lines 152-156: annotation Expr resolution)
func TestTypeCache_AnnotationSizeExprResolution(t *testing.T) {
	type annotatedVec []byte
	sszutils.Annotate[annotatedVec](`ssz-size:"32" dynssz-size:"TEST_ANN_SIZE"`)

	ds := &dummyDynamicSpecs{
		specValues: map[string]uint64{
			"TEST_ANN_SIZE": 64,
		},
	}
	cache := NewTypeCache(ds)

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(annotatedVec{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.Len != 64 {
		t.Errorf("expected Len 64 from annotation expr resolution, got %d", desc.Len)
	}
	if desc.SszTypeFlags&SszTypeFlagHasDynamicSize == 0 {
		t.Error("expected SszTypeFlagHasDynamicSize to be set")
	}
	if desc.SszTypeFlags&SszTypeFlagHasSizeExpr == 0 {
		t.Error("expected SszTypeFlagHasSizeExpr to be set")
	}
}

// Test annotation with expression-based dynssz-max resolved by TypeCache specs
// (covers typecache.go lines 161-166: annotation max Expr resolution)
func TestTypeCache_AnnotationMaxExprResolution(t *testing.T) {
	type annotatedMaxList []byte
	sszutils.Annotate[annotatedMaxList](`ssz-max:"100" dynssz-max:"TEST_ANN_MAX"`)

	ds := &dummyDynamicSpecs{
		specValues: map[string]uint64{
			"TEST_ANN_MAX": 200,
		},
	}
	cache := NewTypeCache(ds)

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(annotatedMaxList{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.Limit != 200 {
		t.Errorf("expected Limit 200 from annotation max expr resolution, got %d", desc.Limit)
	}
	if desc.SszTypeFlags&SszTypeFlagHasDynamicMax == 0 {
		t.Error("expected SszTypeFlagHasDynamicMax to be set")
	}
}

// `?` marks a dimension dynamic, so a dimension cannot be `?` in one size tag
// and a length in the other -- that names a list and a vector at once, and the
// engines would encode the field differently. Both directions are rejected.
func TestParseTags_DynamicStaticSizeConflict(t *testing.T) {
	for _, tag := range []string{
		`ssz-size:"?,32" dynssz-size:"SOME_SPEC,32"`,
		`ssz-size:"32" dynssz-size:"?"`,
	} {
		if _, _, _, err := ParseTags(tag); err == nil || !strings.Contains(err.Error(), "conflicting size tags") {
			t.Fatalf("%s: expected conflicting size tags error, got %v", tag, err)
		}
	}

	if _, _, _, err := ParseTags(`ssz-size:"?,32" dynssz-size:"?,32"`); err != nil {
		t.Fatalf("matching placeholders should be allowed, got %v", err)
	}
}

func TestParseTags_DynamicStaticMaxConflict(t *testing.T) {
	for _, tag := range []string{
		`ssz-max:"5" dynssz-max:"?"`,
		`ssz-max:"?" dynssz-max:"SOME_SPEC"`,
	} {
		if _, _, _, err := ParseTags(tag); err == nil || !strings.Contains(err.Error(), "conflicting max tags") {
			t.Fatalf("%s: expected conflicting max tags error, got %v", tag, err)
		}
	}
}

// Every literal size tag is bounded to the SSZ size limit as it is parsed,
// on the annotation path and on the struct field path.
func TestParseTags_LiteralSizePastLimit(t *testing.T) {
	for _, tag := range []string{
		`ssz-size:"4294967296"`,
		// A bit count is measured by the bytes it occupies, so the limit is
		// eight times as many bits.
		`ssz-bitsize:"34359738368"`,
		`ssz-size:"1" dynssz-size:"4294967296"`,
	} {
		if _, _, _, err := ParseTags(tag); err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
			t.Fatalf("%s: err = %v, want the SSZ size limit refusal", tag, err)
		}
	}

	// 2^32 bits occupy 512 MiB, well inside the limit.
	if _, _, _, err := ParseTags(`ssz-bitsize:"4294967296"`); err != nil {
		t.Fatalf("a 512 MiB bitvector was refused: %v", err)
	}
	type literalSize struct {
		Data []byte `ssz-size:"4294967296"`
	}
	type literalBitSize struct {
		Bits []byte `ssz-type:"bitvector" ssz-bitsize:"34359738368"`
	}
	type literalDynSize struct {
		Data []byte `ssz-size:"1" dynssz-size:"4294967296"`
	}
	for _, v := range []any{literalSize{}, literalBitSize{}, literalDynSize{}} {
		_, err := NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(v), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
			t.Fatalf("field tag %T: err = %v, want the SSZ size limit refusal", v, err)
		}
	}
}

func TestParseTags_DynMaxNumericOverride(t *testing.T) {
	// A numeric dynssz-max that differs from ssz-max is refused; one that
	// repeats it is the plain static limit.
	if _, _, _, err := ParseTags(`ssz-max:"10" dynssz-max:"20"`); err == nil {
		t.Fatal("expected a differing dynssz-max literal to be refused")
	}
	if _, _, _, err := ParseTags(`ssz-max:"0" dynssz-max:"20"`); err == nil {
		t.Fatal("expected a dynssz-max literal against the placeholder to be refused")
	}
	_, _, maxHints, err := ParseTags(`ssz-max:"10" dynssz-max:"10"`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(maxHints) != 1 || maxHints[0].Size != 10 || maxHints[0].Custom || maxHints[0].Expr != "" {
		t.Fatalf("expected one static hint of max 10, got %+v", maxHints)
	}
}

// Test dynssz-max expression without corresponding ssz-max tag
// (covers the fixed continue placement in ParseTags dynssz-max)
func TestParseTags_DynMaxExprWithoutSszMax(t *testing.T) {
	_, _, maxHints, err := ParseTags(`dynssz-max:"SOME_MAX_EXPR"`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(maxHints) != 1 {
		t.Fatalf("expected 1 max hint, got %d", len(maxHints))
	}

	if maxHints[0].Expr != "SOME_MAX_EXPR" {
		t.Errorf("expected Expr 'SOME_MAX_EXPR', got %q", maxHints[0].Expr)
	}
	if maxHints[0].Custom {
		t.Error("expected Custom to stay clear: only resolution sets it")
	}
}

func TestTypeCache_AnnotationRegistryLookup(t *testing.T) {
	type annotatedSlice []uint32

	sszutils.Annotate[annotatedSlice](`ssz-max:"50"`)

	cache := NewTypeCache(nil)
	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(annotatedSlice{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.SszTypeFlags&SszTypeFlagHasLimit == 0 {
		t.Fatal("expected SszTypeFlagHasLimit to be set from annotation")
	}

	if desc.Limit != 50 {
		t.Fatalf("expected limit 50, got %d", desc.Limit)
	}
}

func TestGetWellKnownExternalType(t *testing.T) {
	tests := []struct {
		pkgPath  string
		name     string
		expected SszType
	}{
		{"time", "Time", SszUint64Type},
		{"math/big", "Int", SszBigIntType},
		{"github.com/holiman/uint256", "Int", SszUint256Type},
		{"github.com/prysmaticlabs/go-bitfield", "Bitlist", SszBitlistType},
		{"github.com/OffchainLabs/go-bitfield", "Bitlist", SszBitlistType},
		{"github.com/pk910/dynamic-ssz", "CompatibleUnion[Foo]", SszCompatibleUnionType},
		{"github.com/pk910/dynamic-ssz", "TypeWrapper[Bar]", SszTypeWrapperType},
		{"unknown/pkg", "Unknown", SszUnspecifiedType},
	}

	for _, tt := range tests {
		t.Run(tt.pkgPath+"."+tt.name, func(t *testing.T) {
			got := WellKnownExternalType(tt.pkgPath, tt.name)
			if got != tt.expected {
				t.Errorf("expected %v, got %v", tt.expected, got)
			}
		})
	}
}

// Test that buildUintDescriptor propagates element descriptor errors
// (covers the err != nil branch in getTypeDescriptor for elem type)
func TestTypeCache_UintDescriptorElemError(t *testing.T) {
	type badElemUint64 uint64
	sszutils.Annotate[badElemUint64](`ssz-size:"notanumber"`)

	cache := NewTypeCache(nil)

	_, err := cache.GetTypeDescriptor(reflect.TypeOf([2]badElemUint64{}), nil, nil, []SszTypeHint{{Type: SszUint128Type}})
	if err == nil {
		t.Fatal("expected error from bad element annotation")
	}
	if !strings.Contains(err.Error(), "notanumber") {
		t.Errorf("expected error about bad annotation, got: %s", err.Error())
	}
}

func TestTypeCache_AnnotationRegistryInvalidTag(t *testing.T) {
	type badAnnotatedSlice []uint32

	sszutils.Annotate[badAnnotatedSlice](`ssz-size:"notanumber"`)

	cache := NewTypeCache(nil)
	_, err := cache.GetTypeDescriptor(reflect.TypeOf(badAnnotatedSlice{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for invalid annotation tag")
	}
}

// --- ParseTags comprehensive tests ---

func TestParseTags_Comprehensive(t *testing.T) {
	t.Run("EmptyTag", func(t *testing.T) {
		typeHints, sizeHints, maxHints, err := ParseTags("")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if typeHints != nil || sizeHints != nil || maxHints != nil {
			t.Fatal("expected all nil for empty tag")
		}
	})

	t.Run("SszTypeContainer", func(t *testing.T) {
		typeHints, _, _, err := ParseTags(`ssz-type:"container"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(typeHints) != 1 || typeHints[0].Type != SszContainerType {
			t.Fatalf("expected SszContainerType, got %v", typeHints)
		}
	})

	t.Run("SszTypeParseError", func(t *testing.T) {
		_, _, _, err := ParseTags(`ssz-type:"invalidtype"`)
		if err == nil {
			t.Fatal("expected error for invalid ssz-type")
		}
		if !errors.Is(err, sszutils.ErrInvalidTag) || !strings.Contains(err.Error(), "invalidtype") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("SszBitsize", func(t *testing.T) {
		_, sizeHints, _, err := ParseTags(`ssz-bitsize:"32"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Fatalf("expected 1 size hint, got %d", len(sizeHints))
		}
		if !sizeHints[0].Bits {
			t.Fatal("expected Bits=true")
		}
		if sizeHints[0].Size != 32 {
			t.Fatalf("expected Size=32, got %d", sizeHints[0].Size)
		}
	})

	t.Run("SszBitsizeLarger", func(t *testing.T) {
		_, sizeHints, _, err := ParseTags(`ssz-bitsize:"128"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 || sizeHints[0].Size != 128 || !sizeHints[0].Bits {
			t.Fatalf("unexpected size hints: %+v", sizeHints)
		}
	})

	t.Run("SszBitsizeInvalid", func(t *testing.T) {
		_, _, _, err := ParseTags(`ssz-bitsize:"abc"`)
		if err == nil {
			t.Fatal("expected error for invalid ssz-bitsize")
		}
		if !strings.Contains(err.Error(), "error parsing ssz-size tag") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("NoSizeNoBitsize_Dynamic", func(t *testing.T) {
		// Both ssz-size and ssz-bitsize absent but at least one dimension requested
		// through an ssz-size:"?" tag
		_, sizeHints, _, err := ParseTags(`ssz-size:"?"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 || !sizeHints[0].Dynamic {
			t.Fatalf("expected Dynamic=true, got %+v", sizeHints)
		}
	})

	t.Run("DynSszBitsize", func(t *testing.T) {
		_, sizeHints, _, err := ParseTags(`ssz-bitsize:"64" dynssz-bitsize:"64"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Fatalf("expected 1 size hint, got %d", len(sizeHints))
		}
		// dynssz-bitsize:"64" repeats ssz-bitsize:"64"
		if sizeHints[0].Size != 64 {
			t.Fatalf("expected Size=64, got %d", sizeHints[0].Size)
		}
		if !sizeHints[0].Bits {
			t.Fatal("expected Bits=true from dynssz-bitsize")
		}
	})

	t.Run("DynSszBitsizeDiffersFromSszBitsize", func(t *testing.T) {
		if _, _, _, err := ParseTags(`ssz-bitsize:"64" dynssz-bitsize:"128"`); err == nil {
			t.Fatal("expected a differing dynssz-bitsize literal to be refused")
		}
	})

	t.Run("DynSszSizeDynamic", func(t *testing.T) {
		_, sizeHints, _, err := ParseTags(`ssz-size:"?" dynssz-size:"?"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Fatalf("expected 1 size hint, got %d", len(sizeHints))
		}
		if !sizeHints[0].Dynamic {
			t.Fatal("expected Dynamic=true for dynssz-size:\"?\"")
		}
	})

	t.Run("DynSszSizeNumericDiffers", func(t *testing.T) {
		if _, _, _, err := ParseTags(`ssz-size:"32" dynssz-size:"64"`); err == nil {
			t.Fatal("expected a differing dynssz-size literal to be refused")
		}
	})

	t.Run("DynSszSizeExprWithExistingHint", func(t *testing.T) {
		// Expression that can't be parsed as numeric, sets Expr on existing hint
		_, sizeHints, _, err := ParseTags(`ssz-size:"32" dynssz-size:"SOME_EXPR"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Fatalf("expected 1 size hint, got %d", len(sizeHints))
		}
		if sizeHints[0].Expr != "SOME_EXPR" {
			t.Fatalf("expected Expr='SOME_EXPR', got %q", sizeHints[0].Expr)
		}
	})

	t.Run("DynSszSizeExprWithoutExistingHint", func(t *testing.T) {
		// An expression names a length: the dimension is a vector, not dynamic.
		_, sizeHints, _, err := ParseTags(`dynssz-size:"SOME_EXPR"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Fatalf("expected 1 size hint, got %d", len(sizeHints))
		}
		if sizeHints[0].Dynamic {
			t.Fatal("an expression-sized dimension is a vector, so Dynamic must be false")
		}
		if sizeHints[0].Custom {
			t.Fatal("expected Custom=false: only resolution sets it")
		}
	})

	t.Run("SszMaxDynamic", func(t *testing.T) {
		_, _, maxHints, err := ParseTags(`ssz-max:"?"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(maxHints) != 1 || !maxHints[0].NoValue {
			t.Fatalf("expected NoValue=true, got %+v", maxHints)
		}
	})

	t.Run("SszMaxParseError", func(t *testing.T) {
		_, _, _, err := ParseTags(`ssz-max:"abc"`)
		if err == nil {
			t.Fatal("expected error for invalid ssz-max")
		}
		if !strings.Contains(err.Error(), "error parsing ssz-max tag") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("DynSszMaxDynamic", func(t *testing.T) {
		_, _, maxHints, err := ParseTags(`ssz-max:"?" dynssz-max:"?"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(maxHints) != 1 || !maxHints[0].NoValue {
			t.Fatalf("expected NoValue=true, got %+v", maxHints)
		}
	})

	t.Run("DynSszSizeExprSetsExprOnExistingSizeHint", func(t *testing.T) {
		// When i < len(sizeHints) and expr is not numeric, it sets Expr on existing
		// hint and continues (lines 557-560 in ssztags.go ParseTags)
		_, sizeHints, _, err := ParseTags(`ssz-size:"32" dynssz-size:"MY_EXPR"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Fatalf("expected 1 size hint, got %d", len(sizeHints))
		}
		if sizeHints[0].Expr != "MY_EXPR" {
			t.Fatalf("expected Expr='MY_EXPR', got %q", sizeHints[0].Expr)
		}
		// The size should remain from the original ssz-size since expr isn't resolved
		if sizeHints[0].Size != 32 {
			t.Fatalf("expected Size=32 (original), got %d", sizeHints[0].Size)
		}
	})

	t.Run("DynSszSizeExprNewHint", func(t *testing.T) {
		// When i >= len(sizeHints), a new hint is appended carrying the
		// expression; it names a length, so the dimension stays a vector.
		_, sizeHints, _, err := ParseTags(`dynssz-size:"MY_NEW_EXPR"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Fatalf("expected 1 size hint, got %d", len(sizeHints))
		}
		if sizeHints[0].Dynamic || sizeHints[0].Custom {
			t.Fatal("expected Dynamic=false and Custom=false for an unresolved expr hint")
		}
	})

	t.Run("DynSszMaxExprWithExistingHint", func(t *testing.T) {
		// Expression-based dynssz-max with existing ssz-max (lines 612-615)
		_, _, maxHints, err := ParseTags(`ssz-max:"100" dynssz-max:"SOME_MAX_EXPR"`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(maxHints) != 1 {
			t.Fatalf("expected 1 max hint, got %d", len(maxHints))
		}
		if maxHints[0].Expr != "SOME_MAX_EXPR" {
			t.Fatalf("expected Expr='SOME_MAX_EXPR', got %q", maxHints[0].Expr)
		}
	})

	t.Run("SszSizeParseError", func(t *testing.T) {
		_, _, _, err := ParseTags(`ssz-size:"notanumber"`)
		if err == nil {
			t.Fatal("expected error for invalid ssz-size")
		}
		if !strings.Contains(err.Error(), "error parsing ssz-size tag") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

// --- View descriptor runtime/schema type mismatch tests ---

func TestTypeCache_ViewDescriptorKindMismatch(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("RuntimeSchemaKindMismatch", func(t *testing.T) {
		// runtime is struct, schema is uint32 => kind mismatch
		runtimeType := reflect.TypeOf(struct{ A uint32 }{})
		schemaType := reflect.TypeOf(uint32(0))

		_, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
		if err == nil {
			t.Fatal("expected error for kind mismatch")
		}
		if !strings.Contains(err.Error(), "incompatible types") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("PointerKindMismatch", func(t *testing.T) {
		// Both are pointers but underlying types have different kinds
		runtimeType := reflect.TypeOf((*uint32)(nil))
		schemaType := reflect.TypeOf((*uint64)(nil))

		_, err := cache.GetTypeDescriptorWithSchema(runtimeType, schemaType, nil, nil, nil)
		if err == nil {
			t.Fatal("expected error for pointer kind mismatch")
		}
		if !strings.Contains(err.Error(), "incompatible pointer types") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

// --- FastSSZ interface compatibility tests ---

// testFastsszMarshaler implements fastssz marshaler + unmarshaler + hash root
type testFastsszMarshaler struct {
	Value uint32
}

func (t *testFastsszMarshaler) MarshalSSZTo(dst []byte) ([]byte, error) {
	return append(dst, 0, 0, 0, 0), nil
}
func (t *testFastsszMarshaler) MarshalSSZ() ([]byte, error) {
	return []byte{0, 0, 0, 0}, nil
}
func (t *testFastsszMarshaler) SizeSSZ() int { return 4 }
func (t *testFastsszMarshaler) UnmarshalSSZ(buf []byte) error {
	return nil
}
func (t *testFastsszMarshaler) HashTreeRoot() ([32]byte, error) {
	return [32]byte{}, nil
}

// testHashTreeRootWith implements HashTreeRootWith(hasher) error
type testHashTreeRootWith struct{ V uint64 }

func (t *testHashTreeRootWith) HashTreeRootWith(hh interface{}) error {
	return nil
}

func TestTypeCache_FastSSZInterfaceCompat(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("FastSSZMarshaler", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf(testFastsszMarshaler{}), nil, nil, nil,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszCompatFlags&SszCompatFlagFastsszSurface != SszCompatFlagFastsszSurface {
			t.Error("expected every fastssz-style method to be flagged")
		}
		if desc.SszCompatFlags&SszCompatFlagFastsszHashRoot == 0 {
			t.Error("expected SszCompatFlagFastSSZHasher to be set")
		}
	})

	t.Run("HashTreeRootWithMethod", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf(testHashTreeRootWith{}), nil, nil, nil,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszCompatFlags&SszCompatFlagFastsszHashRootWith == 0 {
			t.Error("expected SszCompatFlagHashTreeRootWith to be set")
		}
		if desc.HashTreeRootWithMethod == nil {
			t.Error("expected HashTreeRootWithMethod to be non-nil")
		}
	})
}

// --- Dynamic interface compatibility tests ---

// testDynamicMarshaler implements DynamicMarshaler
type testDynamicMarshaler struct{ V uint64 }

func (t *testDynamicMarshaler) MarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}

// testDynamicUnmarshaler implements DynamicUnmarshaler
type testDynamicUnmarshaler struct{ V uint64 }

func (t *testDynamicUnmarshaler) UnmarshalSSZDyn(ds sszutils.DynamicSpecs, buf []byte) error {
	return nil
}

// testDynamicEncoder implements DynamicEncoder
type testDynamicEncoder struct{ V uint64 }

func (t *testDynamicEncoder) MarshalSSZEncoder(ds sszutils.DynamicSpecs, encoder sszutils.Encoder) error {
	return nil
}

// testDynamicDecoder implements DynamicDecoder
type testDynamicDecoder struct{ V uint64 }

func (t *testDynamicDecoder) UnmarshalSSZDecoder(ds sszutils.DynamicSpecs, decoder sszutils.Decoder) error {
	return nil
}

// testDynamicSizer implements DynamicSizer
type testDynamicSizer struct{ V uint64 }

func (t *testDynamicSizer) SizeSSZDyn(ds sszutils.DynamicSpecs) int { return 0 }

// testDynamicHashRoot implements DynamicHashRoot
type testDynamicHashRoot struct{ V uint64 }

func (t *testDynamicHashRoot) HashTreeRootWithDyn(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	return nil
}

func TestTypeCache_DynamicInterfaceCompat(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("DynamicMarshaler", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(testDynamicMarshaler{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszCompatFlags&SszCompatFlagDynamicMarshaler == 0 {
			t.Error("expected SszCompatFlagDynamicMarshaler to be set")
		}
	})

	t.Run("DynamicUnmarshaler", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(testDynamicUnmarshaler{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszCompatFlags&SszCompatFlagDynamicUnmarshaler == 0 {
			t.Error("expected SszCompatFlagDynamicUnmarshaler to be set")
		}
	})

	t.Run("DynamicEncoder", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(testDynamicEncoder{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszCompatFlags&SszCompatFlagDynamicEncoder == 0 {
			t.Error("expected SszCompatFlagDynamicEncoder to be set")
		}
	})

	t.Run("DynamicDecoder", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(testDynamicDecoder{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszCompatFlags&SszCompatFlagDynamicDecoder == 0 {
			t.Error("expected SszCompatFlagDynamicDecoder to be set")
		}
	})

	t.Run("DynamicSizer", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(testDynamicSizer{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszCompatFlags&SszCompatFlagDynamicSizer == 0 {
			t.Error("expected SszCompatFlagDynamicSizer to be set")
		}
	})

	t.Run("DynamicHashRoot", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeOf(testDynamicHashRoot{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszCompatFlags&SszCompatFlagDynamicHashRoot == 0 {
			t.Error("expected SszCompatFlagDynamicHashRoot to be set")
		}
	})
}

// --- Dynamic View interface compatibility tests ---

// testDynViewMarshaler implements DynamicViewMarshaler
type testDynViewMarshaler struct{ V uint64 }

func (t *testDynViewMarshaler) MarshalSSZDynView(view any) func(ds sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return nil
}

// testDynViewUnmarshaler implements DynamicViewUnmarshaler
type testDynViewUnmarshaler struct{ V uint64 }

func (t *testDynViewUnmarshaler) UnmarshalSSZDynView(view any) func(ds sszutils.DynamicSpecs, buf []byte) error {
	return nil
}

// testDynViewEncoder implements DynamicViewEncoder
type testDynViewEncoder struct{ V uint64 }

func (t *testDynViewEncoder) MarshalSSZEncoderView(view any) func(ds sszutils.DynamicSpecs, encoder sszutils.Encoder) error {
	return nil
}

// testDynViewDecoder implements DynamicViewDecoder
type testDynViewDecoder struct{ V uint64 }

func (t *testDynViewDecoder) UnmarshalSSZDecoderView(view any) func(ds sszutils.DynamicSpecs, decoder sszutils.Decoder) error {
	return nil
}

// testDynViewSizer implements DynamicViewSizer
type testDynViewSizer struct{ V uint64 }

func (t *testDynViewSizer) SizeSSZDynView(view any) func(ds sszutils.DynamicSpecs) int {
	return nil
}

// testDynViewHashRoot implements DynamicViewHashRoot
type testDynViewHashRoot struct{ V uint64 }

func (t *testDynViewHashRoot) HashTreeRootWithDynView(view any) func(ds sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	return nil
}

func TestTypeCache_DynamicViewInterfaceCompat(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	tests := []struct {
		name     string
		typ      reflect.Type
		expected SszCompatFlag
	}{
		{"DynamicViewMarshaler", reflect.TypeOf(testDynViewMarshaler{}), SszCompatFlagDynamicViewMarshaler},
		{"DynamicViewUnmarshaler", reflect.TypeOf(testDynViewUnmarshaler{}), SszCompatFlagDynamicViewUnmarshaler},
		{"DynamicViewEncoder", reflect.TypeOf(testDynViewEncoder{}), SszCompatFlagDynamicViewEncoder},
		{"DynamicViewDecoder", reflect.TypeOf(testDynViewDecoder{}), SszCompatFlagDynamicViewDecoder},
		{"DynamicViewSizer", reflect.TypeOf(testDynViewSizer{}), SszCompatFlagDynamicViewSizer},
		{"DynamicViewHashRoot", reflect.TypeOf(testDynViewHashRoot{}), SszCompatFlagDynamicViewHashRoot},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desc, err := cache.GetTypeDescriptor(tt.typ, nil, nil, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if desc.SszCompatFlags&tt.expected == 0 {
				t.Errorf("expected compat flag %d to be set", tt.expected)
			}
		})
	}
}

// --- time.Time detection test ---

func TestTypeCache_TimeTimeDetection(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	type TestStructWithTime struct {
		Timestamp time.Time
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStructWithTime{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.GoTypeFlags&GoTypeFlagIsTime == 0 {
		t.Error("expected GoTypeFlagIsTime to be set for time.Time field")
	}
	if field.Type.SszType != SszUint64Type {
		t.Errorf("expected SszUint64Type for time.Time, got %v", field.Type.SszType)
	}
}

// --- Progressive container test ---

func TestTypeCache_ProgressiveContainerSuccess(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	type progressiveStruct struct {
		A uint32 `ssz-index:"0"`
		B uint64 `ssz-index:"1"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(progressiveStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.SszType != SszProgressiveContainerType {
		t.Errorf("expected SszProgressiveContainerType, got %v", desc.SszType)
	}
}

// --- TypeWrapper descriptor tests ---

// testWrapperDescriptor is a descriptor struct with one field for TypeWrapper
type testWrapperDescriptor struct {
	Data []byte `ssz-size:"32"`
}

// testTypeWrapper mimics dynssz.TypeWrapper[testWrapperDescriptor, []byte]
type testTypeWrapper struct {
	Data []byte `ssz-max:"64"`
}

func (w *testTypeWrapper) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testWrapperDescriptor{})
}

func TestTypeCache_TypeWrapperDescriptor(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("TypeWrapperSuccess", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf(testTypeWrapper{}),
			nil, nil,
			[]SszTypeHint{{Type: SszTypeWrapperType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszType != SszTypeWrapperType {
			t.Errorf("expected SszTypeWrapperType, got %v", desc.SszType)
		}
		if desc.ElemDesc == nil {
			t.Fatal("expected ElemDesc to be set")
		}
		if desc.ElemDesc.SszType != SszVectorType {
			t.Errorf("expected wrapped type to be SszVectorType, got %v", desc.ElemDesc.SszType)
		}
		if desc.Size != 32 {
			t.Errorf("expected Size 32, got %d", desc.Size)
		}
	})

	t.Run("TypeWrapperWithDynamicWrapped", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf(testDynTypeWrapper{}),
			nil, nil,
			[]SszTypeHint{{Type: SszTypeWrapperType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
			t.Error("expected SszTypeFlagIsDynamic for dynamic wrapped type")
		}
	})
}

type testDynWrapperDescriptor struct {
	Data []byte `ssz-max:"100"`
}

type testDynTypeWrapper struct {
	Data []byte `ssz-max:"64"`
}

func (w *testDynTypeWrapper) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testDynWrapperDescriptor{})
}

// --- TypeWrapper view descriptor tests ---

type testSchemaWrapperDescriptor struct {
	Data []byte `ssz-size:"64"`
}

type testSchemaTypeWrapper struct {
	Data []byte `ssz-max:"64"`
}

func (w *testSchemaTypeWrapper) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testSchemaWrapperDescriptor{})
}

func TestTypeCache_TypeWrapperViewDescriptor(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	runtimeType := reflect.TypeOf(testTypeWrapper{})
	schemaType := reflect.TypeOf(testSchemaTypeWrapper{})

	desc, err := cache.GetTypeDescriptorWithSchema(
		runtimeType, schemaType,
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.SszType != SszTypeWrapperType {
		t.Errorf("expected SszTypeWrapperType, got %v", desc.SszType)
	}
	// Schema has ssz-size:"64", so the wrapper should report size 64
	if desc.Size != 64 {
		t.Errorf("expected Size 64 from schema wrapper, got %d", desc.Size)
	}
}

// --- CompatibleUnion descriptor tests ---

// testUnionDescriptor is the descriptor struct for a CompatibleUnion
type testUnionDescriptor struct {
	VariantA uint32
	VariantB uint64
}

// testCompatibleUnion mimics dynssz.CompatibleUnion[testUnionDescriptor]
type testCompatibleUnion struct {
	Variant uint8
	Data    interface{}
}

func (u *testCompatibleUnion) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testUnionDescriptor{})
}

func TestTypeCache_CompatibleUnionDescriptor(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	t.Run("CompatibleUnionSuccess", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(
			reflect.TypeOf(testCompatibleUnion{}),
			nil, nil,
			[]SszTypeHint{{Type: SszCompatibleUnionType}},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.SszType != SszCompatibleUnionType {
			t.Errorf("expected SszCompatibleUnionType, got %v", desc.SszType)
		}
		if desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
			t.Error("expected SszTypeFlagIsDynamic for union type")
		}
		if desc.UnionVariants == nil {
			t.Fatal("expected UnionVariants to be set")
		}
		if len(desc.UnionVariants) != 2 {
			t.Fatalf("expected 2 union variants, got %d", len(desc.UnionVariants))
		}
		// Variant 0 should be uint32
		if desc.UnionVariants[1].SszType != SszUint32Type {
			t.Errorf("variant 1: expected SszUint32Type, got %v", desc.UnionVariants[1].SszType)
		}
		// Variant 1 should be uint64
		if desc.UnionVariants[2].SszType != SszUint64Type {
			t.Errorf("variant 2: expected SszUint64Type, got %v", desc.UnionVariants[2].SszType)
		}
	})
}

// --- CompatibleUnion view descriptor tests ---

type testSchemaUnionDescriptor struct {
	VariantB uint64
}

type testSchemaCompatibleUnion struct {
	Variant uint8
	Data    interface{}
}

func (u *testSchemaCompatibleUnion) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testSchemaUnionDescriptor{})
}

func TestTypeCache_CompatibleUnionViewDescriptor(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	runtimeType := reflect.TypeOf(testCompatibleUnion{})
	schemaType := reflect.TypeOf(testSchemaCompatibleUnion{})

	desc, err := cache.GetTypeDescriptorWithSchema(
		runtimeType, schemaType,
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.SszType != SszCompatibleUnionType {
		t.Errorf("expected SszCompatibleUnionType, got %v", desc.SszType)
	}
	// Schema only has VariantB (uint64)
	if len(desc.UnionVariants) != 1 {
		t.Fatalf("expected 1 union variant from schema, got %d", len(desc.UnionVariants))
	}
	if desc.UnionVariants[1].SszType != SszUint64Type {
		t.Errorf("variant 1: expected SszUint64Type, got %v", desc.UnionVariants[1].SszType)
	}
}

// --- CompatibleUnion missing variant in runtime ---

type testRuntimeUnionMissingVariant struct {
	Variant uint8
	Data    interface{}
}

type testRuntimeUnionMissingDescriptor struct {
	OnlyA uint32
}

func (u *testRuntimeUnionMissingVariant) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testRuntimeUnionMissingDescriptor{})
}

func TestTypeCache_CompatibleUnionMissingVariant(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Schema has VariantB but runtime only has OnlyA
	runtimeType := reflect.TypeOf(testRuntimeUnionMissingVariant{})
	schemaType := reflect.TypeOf(testCompatibleUnion{})

	_, err := cache.GetTypeDescriptorWithSchema(
		runtimeType, schemaType,
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error for missing runtime variant")
	}
	if !strings.Contains(err.Error(), "runtime union missing variant") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// --- extractGenericTypeParameter tests (tested indirectly) ---

// testNoGetDescriptorType has no GetDescriptorType method
type testNoGetDescriptorType struct{ V uint64 }

func TestTypeCache_ExtractGenericTypeParameterNoMethod(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testNoGetDescriptorType{}),
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error for missing GetDescriptorType method")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType method not found") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// --- Nested hint extraction tests ---

func TestTypeCache_VectorWithNestedSizeHints(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Vector with nested size hints: [][]byte with ssz-size:"3,32"
	type TestStruct struct {
		Field [][]byte `ssz-size:"3,32"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszType != SszVectorType {
		t.Errorf("expected SszVectorType, got %v", field.Type.SszType)
	}
	if field.Type.Len != 3 {
		t.Errorf("expected Len 3, got %d", field.Type.Len)
	}
	// Element should also be a vector with size 32
	if field.Type.ElemDesc == nil {
		t.Fatal("expected element descriptor")
	}
	if field.Type.ElemDesc.SszType != SszVectorType {
		t.Errorf("expected element SszVectorType, got %v", field.Type.ElemDesc.SszType)
	}
	if field.Type.ElemDesc.Len != 32 {
		t.Errorf("expected element Len 32, got %d", field.Type.ElemDesc.Len)
	}
}

func TestTypeCache_ListWithNestedSizeHints(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// List with nested size hints: [][]byte with ssz-max:"10" ssz-size:"?,32"
	type TestStruct struct {
		Field [][]byte `ssz-max:"10" ssz-size:"?,32"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszType != SszListType {
		t.Errorf("expected SszListType, got %v", field.Type.SszType)
	}
	// Element should be a vector with size 32
	if field.Type.ElemDesc == nil {
		t.Fatal("expected element descriptor")
	}
	if field.Type.ElemDesc.SszType != SszVectorType {
		t.Errorf("expected element SszVectorType, got %v", field.Type.ElemDesc.SszType)
	}
	if field.Type.ElemDesc.Len != 32 {
		t.Errorf("expected element Len 32, got %d", field.Type.ElemDesc.Len)
	}
}

// --- Optional descriptor elem error test ---

func TestTypeCache_OptionalElemError(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)
	cache.ExtendedTypes = true

	// Optional with bad element type hints should propagate error
	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf((*uint16)(nil)),
		[]SszSizeHint{{Size: 0}, {Size: 999}}, // child size hint 999 is wrong for uint16
		nil,
		[]SszTypeHint{{Type: SszOptionalType}},
	)
	if err == nil {
		t.Fatal("expected error for optional with invalid elem hints")
	}
}

// --- Vector elem descriptor error test ---

func TestTypeCache_VectorElemError(t *testing.T) {
	// Create a type whose elem descriptor will fail
	type badElemVec uint32
	sszutils.Annotate[badElemVec](`ssz-size:"notanumber"`)

	cache := NewTypeCache(&dummyDynamicSpecs{})

	type TestStruct struct {
		Field []badElemVec `ssz-size:"3"`
	}

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error from bad element annotation in vector")
	}
}

// --- List elem descriptor error test ---

func TestTypeCache_ListElemError(t *testing.T) {
	type badElemList uint32
	sszutils.Annotate[badElemList](`ssz-size:"notanumber"`)

	cache := NewTypeCache(&dummyDynamicSpecs{})

	type TestStruct struct {
		Field []badElemList `ssz-max:"10"`
	}

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error from bad element annotation in list")
	}
}

// --- getSszSizeTag/getSszMaxSizeTag fallback path tests ---

func TestGetSszSizeTagDynSszBitsize(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	// dynssz-bitsize:"64" as a numeric bitsize repeating the static one
	field := makeField("BitField", reflect.TypeOf([]byte{}), `ssz-bitsize:"64" dynssz-bitsize:"64"`)

	sizes, err := getSszSizeTag(ds, field)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sizes) != 1 {
		t.Fatalf("expected 1 size hint, got %d", len(sizes))
	}
	if sizes[0].Size != 64 {
		t.Fatalf("expected Size 64, got %d", sizes[0].Size)
	}
	if !sizes[0].Bits {
		t.Fatal("expected Bits=true")
	}
}

func TestGetSszSizeTagUnknownSpecValue(t *testing.T) {
	// DynamicSpecs that returns ok=false (unknown spec value) with no error
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{}} // empty - won't resolve anything

	// dynssz-size with expression that resolves ok=false => fallback to fastssz defaults
	field := makeField("UnknownSpec", reflect.TypeOf([]byte{}), `ssz-size:"32" dynssz-size:"UNKNOWN_SPEC"`)

	sizes, err := getSszSizeTag(ds, field)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sizes) != 1 {
		t.Fatalf("expected 1 size hint, got %d", len(sizes))
	}
	// Should fallback to original size and set Expr
	if sizes[0].Size != 32 {
		t.Fatalf("expected Size=32 (fallback), got %d", sizes[0].Size)
	}
	if sizes[0].Expr != "UNKNOWN_SPEC" {
		t.Fatalf("expected Expr='UNKNOWN_SPEC', got %q", sizes[0].Expr)
	}
}

func TestGetSszMaxSizeTagDynamic(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	// ssz-max:"?" should set NoValue=true
	field := makeField("DynMax", reflect.TypeOf([]byte{}), `ssz-max:"?"`)

	maxSizes, err := getSszMaxSizeTag(ds, field)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(maxSizes) != 1 {
		t.Fatalf("expected 1 max size hint, got %d", len(maxSizes))
	}
	if !maxSizes[0].NoValue {
		t.Fatal("expected NoValue=true for ssz-max:\"?\"")
	}
}

func TestGetSszMaxSizeTagUnknownSpecValue(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{}} // empty

	// dynssz-max with expression that resolves ok=false => fallback
	field := makeField("UnknownMax", reflect.TypeOf([]byte{}), `ssz-max:"100" dynssz-max:"UNKNOWN_MAX"`)

	maxSizes, err := getSszMaxSizeTag(ds, field)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(maxSizes) != 1 {
		t.Fatalf("expected 1 max size hint, got %d", len(maxSizes))
	}
	// Should fallback to original max size and set Expr
	if maxSizes[0].Size != 100 {
		t.Fatalf("expected Size=100 (fallback), got %d", maxSizes[0].Size)
	}
	if maxSizes[0].Expr != "UNKNOWN_MAX" {
		t.Fatalf("expected Expr='UNKNOWN_MAX', got %q", maxSizes[0].Expr)
	}
}

// --- List with nested max size hints ---

func TestTypeCache_ListWithNestedMaxSizeHints(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	type TestStruct struct {
		Field [][]byte `ssz-max:"10,32"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszType != SszListType {
		t.Errorf("expected SszListType, got %v", field.Type.SszType)
	}
	if field.Type.Limit != 10 {
		t.Errorf("expected Limit 10, got %d", field.Type.Limit)
	}
}

// --- BuildUintDescriptor success path ---

func TestTypeCache_BuildUintDescriptorSuccess(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// uint128 with correct array size
	desc, err := cache.GetTypeDescriptor(
		reflect.TypeOf([16]uint8{}),
		nil, nil,
		[]SszTypeHint{{Type: SszUint128Type}},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.Size != 16 {
		t.Errorf("expected Size 16, got %d", desc.Size)
	}

	// uint128 with uint64 array elements
	desc, err = cache.GetTypeDescriptor(
		reflect.TypeOf([2]uint64{}),
		nil, nil,
		[]SszTypeHint{{Type: SszUint128Type}},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.Size != 16 {
		t.Errorf("expected Size 16, got %d", desc.Size)
	}
	if desc.GoTypeFlags&GoTypeFlagIsByteArray != 0 {
		t.Error("expected GoTypeFlagIsByteArray to NOT be set for uint64 array")
	}

	// uint256 with correct array size
	desc, err = cache.GetTypeDescriptor(
		reflect.TypeOf([32]uint8{}),
		nil, nil,
		[]SszTypeHint{{Type: SszUint256Type}},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.Size != 32 {
		t.Errorf("expected Size 32, got %d", desc.Size)
	}
}

// --- CustomType with size hint ---

// testCustomWithSize implements fastssz marshaler + unmarshaler + hasher
type testCustomWithSize struct{ V uint64 }

func (t *testCustomWithSize) MarshalSSZTo(dst []byte) ([]byte, error) {
	return append(dst, make([]byte, 8)...), nil
}
func (t *testCustomWithSize) MarshalSSZ() ([]byte, error) { return make([]byte, 8), nil }
func (t *testCustomWithSize) SizeSSZ() int                { return 8 }
func (t *testCustomWithSize) UnmarshalSSZ(buf []byte) error {
	return nil
}
func (t *testCustomWithSize) HashTreeRoot() ([32]byte, error) {
	return [32]byte{}, nil
}

func TestTypeCache_CustomTypeWithSizeHint(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Custom type with size hint - covers line 512-513
	desc, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testCustomWithSize{}),
		[]SszSizeHint{{Size: 8}}, nil,
		[]SszTypeHint{{Type: SszCustomType}},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.Size != 8 {
		t.Errorf("expected Size 8, got %d", desc.Size)
	}
}

// --- TypeWrapper error paths in view descriptor mode ---

// testWrapperBadDescriptor returns a descriptor type that is not a struct
type testWrapperBadDescriptor struct {
	Data []byte `ssz-max:"64"`
}

func (w *testWrapperBadDescriptor) GetDescriptorType() reflect.Type {
	// Return a non-struct type -> extractWrapperDescriptorInfo will fail
	return reflect.TypeOf(uint32(0))
}

func TestTypeCache_TypeWrapperSchemaDescriptorError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Schema wrapper returns non-struct descriptor -> error in extractWrapperDescriptorInfo
	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testWrapperBadDescriptor{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error for bad schema descriptor type")
	}
	if !strings.Contains(err.Error(), "wrapper descriptor must be a struct") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTypeCache_TypeWrapperViewRuntimeBadDescriptor(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Runtime wrapper returns a non-struct descriptor type
	_, err := cache.GetTypeDescriptorWithSchema(
		reflect.TypeOf(testWrapperBadDescriptor{}),
		reflect.TypeOf(testTypeWrapper{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error for bad runtime descriptor type")
	}
	if !strings.Contains(err.Error(), "wrapper descriptor must be a struct") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// testWrapperBadWrappedType has a descriptor whose wrapped type will fail
type testWrapperBadWrappedDescriptor struct {
	Data []byte `ssz-size:"notanumber"`
}

type testWrapperWithBadWrapped struct {
	Data []byte `ssz-max:"64"`
}

func (w *testWrapperWithBadWrapped) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testWrapperBadWrappedDescriptor{})
}

func TestTypeCache_TypeWrapperWrappedDescBuildError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Wrapped type descriptor build will fail due to invalid ssz-size tag
	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testWrapperWithBadWrapped{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error from bad wrapped type descriptor")
	}
	if !strings.Contains(err.Error(), "(wrapper)") {
		t.Fatalf("expected error path to contain '(wrapper)', got: %v", err)
	}
}

// --- TypeWrapper view: GetDescriptorType returns no results / wrong type ---

type testWrapperNoReturnSchema struct{ V uint64 }

func (t *testWrapperNoReturnSchema) GetDescriptorType() {}

type testWrapperWrongReturnSchema struct{ V uint64 }

func (t *testWrapperWrongReturnSchema) GetDescriptorType() string { return "bad" }

func TestTypeCache_TypeWrapperSchemaNoResults(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testWrapperNoReturnSchema{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error for GetDescriptorType with no results")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType returned no results") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTypeCache_TypeWrapperSchemaWrongReturnType(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testWrapperWrongReturnSchema{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error for GetDescriptorType returning wrong type")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType did not return a reflect.Type") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// View wrapper runtime no results / wrong return type
func TestTypeCache_TypeWrapperViewRuntimeNoResults(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptorWithSchema(
		reflect.TypeOf(testWrapperNoReturnSchema{}),
		reflect.TypeOf(testTypeWrapper{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error for runtime GetDescriptorType with no results")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType returned no results for runtime") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTypeCache_TypeWrapperViewRuntimeWrongReturnType(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptorWithSchema(
		reflect.TypeOf(testWrapperWrongReturnSchema{}),
		reflect.TypeOf(testTypeWrapper{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error for runtime GetDescriptorType returning wrong type")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType did not return a reflect.Type for runtime") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Test view wrapper where the wrapped type descriptor build fails (line 737)
// Schema wrapper describes a map type (unsupported), runtime wrapper describes []byte.
type testSchemaWrapperBadWrappedDescriptor struct {
	Data map[string]int
}

type testSchemaWrapperBadWrapped struct {
	Data []byte `ssz-max:"64"`
}

func (w *testSchemaWrapperBadWrapped) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testSchemaWrapperBadWrappedDescriptor{})
}

func TestTypeCache_TypeWrapperViewWrappedBuildError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Schema wrapper wraps a map type which will fail
	_, err := cache.GetTypeDescriptorWithSchema(
		reflect.TypeOf(testTypeWrapper{}),
		reflect.TypeOf(testSchemaWrapperBadWrapped{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error from bad wrapped type in view descriptor")
	}
	if !strings.Contains(err.Error(), "(wrapper)") {
		t.Fatalf("expected error path to contain '(wrapper)', got: %v", err)
	}
}

// --- Arbitrary wrapper struct (non-TypeWrapper generic) tests ---

// testArbitraryWrapper is a plain struct with a single data field, used to
// exercise the non-generic wrapper-struct path (no GetDescriptorType method).
type testArbitraryWrapper struct {
	Payload []byte `ssz-max:"64"`
}

// testArbitraryWrapperAlt is a second arbitrary wrapper struct used to test
// the view-descriptor path where the schema and runtime types differ.
type testArbitraryWrapperAlt struct {
	Payload []byte `ssz-max:"64"`
}

func TestTypeCache_TypeWrapperArbitraryStruct(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	desc, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testArbitraryWrapper{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.SszType != SszTypeWrapperType {
		t.Errorf("expected SszTypeWrapperType, got %v", desc.SszType)
	}
	if desc.ElemDesc == nil || desc.ElemDesc.SszType != SszListType {
		t.Fatalf("expected wrapped list type, got %+v", desc.ElemDesc)
	}
}

// TestTypeCache_TypeWrapperViewArbitraryStructs covers the view-descriptor
// branch where both runtime and schema types are arbitrary wrapper structs
// (neither has a GetDescriptorType method), exercising the isTypeWrapper=false
// else branch at typecache.go:735.
func TestTypeCache_TypeWrapperViewArbitraryStructs(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	desc, err := cache.GetTypeDescriptorWithSchema(
		reflect.TypeOf(testArbitraryWrapperAlt{}),
		reflect.TypeOf(testArbitraryWrapper{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.SszType != SszTypeWrapperType {
		t.Errorf("expected SszTypeWrapperType, got %v", desc.SszType)
	}
}

// TestTypeCache_TypeWrapperViewRuntimeMissingGetDescriptorType covers the
// branch where the schema is a generic TypeWrapper (isTypeWrapper=true) but
// the runtime type is a plain struct without GetDescriptorType. Exercises
// the "GetDescriptorType method not found on runtime type" error at
// typecache.go:721.
func TestTypeCache_TypeWrapperViewRuntimeMissingGetDescriptorType(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptorWithSchema(
		reflect.TypeOf(testArbitraryWrapper{}),
		reflect.TypeOf(testTypeWrapper{}),
		nil, nil,
		[]SszTypeHint{{Type: SszTypeWrapperType}},
	)
	if err == nil {
		t.Fatal("expected error when runtime type lacks GetDescriptorType")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType method not found on runtime type") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// --- CompatibleUnion error paths ---

func TestTypeCache_CompatibleUnionSchemaExtractError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Schema union returns non-struct descriptor (will fail in extractUnionDescriptorInfo)
	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testWrapperBadDescriptor{}), // returns uint32 from GetDescriptorType
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error for bad union schema descriptor")
	}
	if !strings.Contains(err.Error(), "union descriptor must be a struct") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// testUnionBadVariantDescriptor returns a descriptor where a variant has bad annotations
// that will fail at extractUnionDescriptorInfo level
type testUnionBadVariantDescriptor struct {
	Bad []byte `ssz-size:"notanumber"`
}

type testUnionWithBadVariant struct {
	Variant uint8
	Data    interface{}
}

func (u *testUnionWithBadVariant) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testUnionBadVariantDescriptor{})
}

func TestTypeCache_CompatibleUnionVariantAnnotationError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testUnionWithBadVariant{}),
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error from bad union variant annotation")
	}
	if !strings.Contains(err.Error(), "(union)") {
		t.Fatalf("expected error path to contain '(union)', got: %v", err)
	}
}

// testUnionVariantBuildFailDescriptor has valid tags but the variant type itself
// will fail during descriptor building (maps are unsupported SSZ types)
type testUnionVariantBuildFailDescriptor struct {
	Bad map[string]int
}

type testUnionWithBuildFailVariant struct {
	Variant uint8
	Data    interface{}
}

func (u *testUnionWithBuildFailVariant) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testUnionVariantBuildFailDescriptor{})
}

func TestTypeCache_CompatibleUnionVariantBuildError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testUnionWithBuildFailVariant{}),
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error from bad union variant type")
	}
	if !strings.Contains(err.Error(), "variant") {
		t.Fatalf("expected error path to contain 'variant', got: %v", err)
	}
}

// CompatibleUnion view descriptor: runtime extractGenericTypeParameter error
func TestTypeCache_CompatibleUnionViewRuntimeExtractError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Runtime has no GetDescriptorType, schema has it
	_, err := cache.GetTypeDescriptorWithSchema(
		reflect.TypeOf(testNoGetDescriptorType{}),
		reflect.TypeOf(testCompatibleUnion{}),
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error for missing runtime GetDescriptorType")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType method not found") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// CompatibleUnion view descriptor: runtime extractUnionDescriptorInfo error
func TestTypeCache_CompatibleUnionViewRuntimeUnionInfoError(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Runtime returns non-struct from GetDescriptorType
	_, err := cache.GetTypeDescriptorWithSchema(
		reflect.TypeOf(testWrapperBadDescriptor{}), // returns uint32
		reflect.TypeOf(testCompatibleUnion{}),
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error for bad runtime union descriptor info")
	}
	if !strings.Contains(err.Error(), "union descriptor must be a struct") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// --- extractGenericTypeParameter error paths ---

func TestTypeCache_ExtractGenericTypeParameterNoResults(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Use testWrapperNoReturn (GetDescriptorType returns nothing)
	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testWrapperNoReturn{}),
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error for GetDescriptorType returning no results")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType returned no results") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTypeCache_ExtractGenericTypeParameterWrongType(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// Use testWrapperWrongReturn (GetDescriptorType returns string)
	_, err := cache.GetTypeDescriptor(
		reflect.TypeOf(testWrapperWrongReturn{}),
		nil, nil,
		[]SszTypeHint{{Type: SszCompatibleUnionType}},
	)
	if err == nil {
		t.Fatal("expected error for GetDescriptorType returning non-Type")
	}
	if !strings.Contains(err.Error(), "GetDescriptorType did not return a reflect.Type") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// --- Vector/List with multiple type/max hints (nested forwarding) ---

func TestTypeCache_VectorWithNestedMaxAndTypeHints(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// Vector of vectors: [][]uint32 with ssz-size:"3" and
	// nested maxSizeHints and typeHints forwarded to child
	type TestStruct struct {
		Field [][]uint32 `ssz-size:"3" ssz-type:"?,list" ssz-max:"?,8"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszType != SszVectorType {
		t.Errorf("expected SszVectorType, got %v", field.Type.SszType)
	}
	// Element should be a list type
	if field.Type.ElemDesc == nil {
		t.Fatal("expected element descriptor")
	}
	if field.Type.ElemDesc.SszType != SszListType {
		t.Errorf("expected element SszListType, got %v", field.Type.ElemDesc.SszType)
	}
}

func TestTypeCache_ListWithNestedTypeHints(t *testing.T) {
	ds := &dummyDynamicSpecs{}
	cache := NewTypeCache(ds)

	// List of vectors: [][]uint32 with ssz-max:"10" and nested type hints
	type TestStruct struct {
		Field [][]uint32 `ssz-max:"10" ssz-size:"?,5" ssz-type:"?,vector"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) == 0 {
		t.Fatal("expected container with fields")
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszType != SszListType {
		t.Errorf("expected SszListType, got %v", field.Type.SszType)
	}
	// Element should be a vector type with size 5
	if field.Type.ElemDesc == nil {
		t.Fatal("expected element descriptor")
	}
	if field.Type.ElemDesc.SszType != SszVectorType {
		t.Errorf("expected element SszVectorType, got %v", field.Type.ElemDesc.SszType)
	}
	if field.Type.ElemDesc.Len != 5 {
		t.Errorf("expected element Len 5, got %d", field.Type.ElemDesc.Len)
	}
}

// --- Suppress the unused import error for errors package ---
var _ = errors.New

// GetTypeDescriptor must reject nil types with a clean error instead of
// dereferencing a nil reflect.Type.
func TestGetTypeDescriptorNilType(t *testing.T) {
	tc := NewTypeCache(nil)

	if _, err := tc.GetTypeDescriptor(nil, nil, nil, nil); err == nil {
		t.Error("expected error for nil runtime type")
	}

	runtime := reflect.TypeOf(uint64(0))
	if _, err := tc.GetTypeDescriptorWithSchema(runtime, nil, nil, nil, nil); err == nil {
		t.Error("expected error for nil schema type")
	}
}

// NewTypeCache(nil) must use an empty spec provider so dynssz-* tags resolve to
// their static fallback instead of dereferencing a nil interface.
func TestNewTypeCacheNilSpecs(t *testing.T) {
	type withDynTag struct {
		V []byte `ssz-max:"32" dynssz-max:"MAX_BYTES"`
	}

	tc := NewTypeCache(nil)
	if _, err := tc.GetTypeDescriptor(reflect.TypeOf(withDynTag{}), nil, nil, nil); err != nil {
		t.Fatalf("building descriptor with nil specs failed: %v", err)
	}
}

type wrapDescBytes struct {
	Data []byte `ssz-max:"32"`
}

type testWrapperMismatch struct {
	Data string
}

func (t *testWrapperMismatch) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(wrapDescBytes{})
}

// A TypeWrapper whose value field type is incompatible with its descriptor field
// type must be rejected at build time.
func TestBuildTypeWrapperIncompatibleType(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	typeHints := []SszTypeHint{{Type: SszTypeWrapperType}}

	_, err := cache.GetTypeDescriptor(reflect.TypeOf(testWrapperMismatch{}), nil, nil, typeHints)
	if err == nil {
		t.Fatal("expected error for incompatible TypeWrapper value type")
	}
	if !strings.Contains(err.Error(), "not compatible with descriptor type") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// A multi-dimensional dynssz-size tag with an unresolvable dimension must
// still resolve the remaining dimensions independently instead of dropping
// them (the unresolved dimension keeps its static fallback).
func TestTypeCache_MultiDimPartialSpecResolution(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"SPEC_B": 16}}
	cache := NewTypeCache(ds)

	type TestStruct struct {
		M [][]byte `ssz-size:"4,8" dynssz-size:"SPEC_A,SPEC_B"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.Len != 4 {
		t.Errorf("expected outer length 4 (static fallback), got %d", field.Type.Len)
	}
	if field.Type.ElemDesc.Len != 16 {
		t.Errorf("expected inner length 16 (resolved from SPEC_B), got %d", field.Type.ElemDesc.Len)
	}
	if field.Type.Size != 64 {
		t.Errorf("expected field size 64, got %d", field.Type.Size)
	}
}

// A dynssz-bitsize expression without a dynssz-size counterpart must record
// the bitsize expression, not the "?" placeholder of the missing size part.
func TestTypeCache_BitsizeOnlyExpression(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"BIT_SPEC": 24}}
	cache := NewTypeCache(ds)

	type TestStruct struct {
		BV []byte `ssz-type:"bitvector" ssz-bitsize:"16" dynssz-bitsize:"BIT_SPEC"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SizeExpression == nil {
		t.Fatal("expected a size expression")
	}
	if *field.Type.SizeExpression != "BIT_SPEC" {
		t.Errorf("expected size expression %q, got %q", "BIT_SPEC", *field.Type.SizeExpression)
	}
}

// annotatedJoinBitlist carries both a type and a max annotation; field tags
// join with it per key rather than replacing it wholesale.
type annotatedJoinBitlist []byte

var _ = sszutils.Annotate[annotatedJoinBitlist](`ssz-type:"bitlist" ssz-max:"64"`)

// A field-level tag overrides the type annotation per key while annotation
// keys the field does not provide still apply.
func TestTypeCache_FieldTagAnnotationJoin(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	type TestStruct struct {
		B annotatedJoinBitlist `ssz-max:"16"`
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(TestStruct{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	field := desc.ContainerDesc.Fields[0]
	if field.Type.SszType != SszBitlistType {
		t.Errorf("expected bitlist type from annotation, got %v", field.Type.SszType)
	}
	if field.Type.Limit != 16 {
		t.Errorf("expected field-level limit 16 to override annotation, got %d", field.Type.Limit)
	}
}

// EIP-7495 progressive containers support at most 256 active fields; larger
// ssz-index values previously built oversized active-fields bitvectors whose
// roots differed between hash backends.
func TestTypeCache_ProgressiveIndexBound(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	type TooLarge struct {
		A uint64 `ssz-index:"0"`
		B uint64 `ssz-index:"256"`
	}
	_, err := cache.GetTypeDescriptor(reflect.TypeOf(TooLarge{}), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "exceeds the supported maximum of 255") {
		t.Errorf("expected ssz-index bound error, got: %v", err)
	}

	type MaxValid struct {
		A uint64 `ssz-index:"0"`
		B uint64 `ssz-index:"255"`
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(MaxValid{}), nil, nil, nil); err != nil {
		t.Errorf("unexpected error for ssz-index 255: %v", err)
	}
}

// An explicit ssz-size:"0" on a slice or string must be rejected instead of
// silently degrading to an unbounded list (zero-length vectors are illegal
// in SSZ).
// delegatedZeroSize is a fully delegated static type whose sizer reports 0.
type delegatedZeroSize struct{}

var _ = sszutils.Annotate[delegatedZeroSize](`ssz-static:"true"`)

func (*delegatedZeroSize) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}

func (*delegatedZeroSize) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, _ []byte) error { return nil }

func (*delegatedZeroSize) SizeSSZDyn(_ sszutils.DynamicSpecs) int { return 0 }

func (*delegatedZeroSize) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(0)
	return nil
}

// An optional-list of a zero-size element could never decode presence, so it
// is rejected like a list of it; a plain pointer to the element stays valid.
func TestTypeCache_OptionalListZeroSizeElementRejected(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	cache.ExtendedTypes = true

	type optHolder struct {
		Item *delegatedZeroSize `ssz-type:"optional-list"`
	}
	_, err := cache.GetTypeDescriptor(reflect.TypeOf(optHolder{}), nil, nil, nil)
	if !errors.Is(err, sszutils.ErrInvalidConstraint) || !strings.Contains(err.Error(), "optional-list element type") {
		t.Fatalf("optional-list of a zero-size element: err = %v, want ErrInvalidConstraint naming the element", err)
	}

	type listHolder struct {
		Items []delegatedZeroSize `ssz-max:"1"`
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(listHolder{}), nil, nil, nil); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Fatalf("list of a zero-size element: err = %v, want ErrInvalidConstraint", err)
	}

	type plainHolder struct {
		Item *delegatedZeroSize
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(plainHolder{}), nil, nil, nil); err != nil {
		t.Fatalf("plain pointer to a zero-size element: %v", err)
	}
}

func TestTypeCache_ZeroSizeSliceRejected(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	type zeroSlice struct {
		V []byte `ssz-size:"0"`
	}
	_, err := cache.GetTypeDescriptor(reflect.TypeOf(zeroSlice{}), nil, nil, nil)
	if err == nil {
		t.Error("expected error for ssz-size 0 on a slice")
	} else if !strings.Contains(err.Error(), "ssz-size 0 is not a valid vector size") {
		t.Errorf("err = %v, want it to name the zero size", err)
	}

	type zeroString struct {
		S string `ssz-size:"0"`
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(zeroString{}), nil, nil, nil); err == nil {
		t.Error("expected error for ssz-size 0 on a string")
	}

	// multi-dim: a zero inner dimension is rejected too
	type zeroInner struct {
		M [][]byte `ssz-size:"2,0"`
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(zeroInner{}), nil, nil, nil); err == nil {
		t.Error("expected error for zero inner ssz-size dimension")
	}

	// dynamic dimensions stay valid
	type dynDim struct {
		M [][]byte `ssz-size:"2,?" ssz-max:"?,16"`
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(dynDim{}), nil, nil, nil); err != nil {
		t.Errorf("unexpected error for dynamic dimension: %v", err)
	}
}

// A field tagged ssz-type:"-" is omitted from the container descriptor
// entirely, and its type need not be SSZ-compatible.
func TestTypeCache_ExcludedField(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	type withExcluded struct {
		A     uint32
		Cache chan int `ssz-type:"-"` // non-SSZ type, must be allowed
		B     uint64
	}
	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(withExcluded{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.ContainerDesc == nil || len(desc.ContainerDesc.Fields) != 2 {
		t.Fatalf("expected 2 layout fields (A, B), got %d", len(desc.ContainerDesc.Fields))
	}
	for _, f := range desc.ContainerDesc.Fields {
		if f.Name == "Cache" {
			t.Error("excluded field Cache must not appear in the container descriptor")
		}
	}
	// A is at runtime index 0, B at runtime index 2 (Cache skipped).
	if desc.ContainerDesc.Fields[1].FieldIndex != 2 {
		t.Errorf("expected field B to keep runtime index 2, got %d", desc.ContainerDesc.Fields[1].FieldIndex)
	}
}

func TestJoinFieldAnnotationTag(t *testing.T) {
	if got := JoinFieldAnnotationTag(`ssz-max:"8"`, ""); got != `ssz-max:"8"` {
		t.Errorf("empty annotation: got %q", got)
	}
	if got := JoinFieldAnnotationTag("", `ssz-type:"custom"`); got != `ssz-type:"custom"` {
		t.Errorf("empty field tag: got %q", got)
	}
	if got := JoinFieldAnnotationTag(`ssz-max:"8"`, `ssz-type:"custom"`); got != `ssz-max:"8" ssz-type:"custom"` {
		t.Errorf("both tags: got %q", got)
	}
}

// staticDynSizer sizes itself through the dynssz sizer.
type staticDynSizer struct{}

func (staticDynSizer) SizeSSZDyn(sszutils.DynamicSpecs) int { return 8 }

// staticFastSizer sizes itself through the fastssz sizer only.
type staticFastSizer struct{}

func (staticFastSizer) SizeSSZ() int                          { return 16 }
func (staticFastSizer) MarshalSSZ() ([]byte, error)           { return nil, nil }
func (staticFastSizer) MarshalSSZTo(b []byte) ([]byte, error) { return b, nil }

// staticNoSizer provides no usable sizer at all.
type staticNoSizer struct{}

func TestDelegatedStaticSize(t *testing.T) {
	tc := NewTypeCache(nil)
	// A build holds buildMu when it sizes a type; the sizer runs with it
	// released and gives it back.
	tc.buildMu.Lock()
	defer tc.buildMu.Unlock()

	sz, sized, err := newBuilder(tc).delegatedStaticSize(&TypeDescriptor{}, reflect.TypeOf(staticDynSizer{}))
	if err != nil || !sized || sz != 8 {
		t.Errorf("dynssz sizer: size=%d sized=%v err=%v; want 8", sz, sized, err)
	}

	sz, sized, err = newBuilder(tc).delegatedStaticSize(&TypeDescriptor{}, reflect.TypeOf(staticFastSizer{}))
	if err != nil || !sized || sz != 16 {
		t.Errorf("fastssz sizer: size=%d sized=%v err=%v; want 16", sz, sized, err)
	}

	if _, _, err = newBuilder(tc).delegatedStaticSize(&TypeDescriptor{}, reflect.TypeOf(staticNoSizer{})); err == nil {
		t.Error("no sizer: expected error")
	}

	// A sizer that refuses states no size, which describes the type without a
	// fixed one rather than refusing the type.
	if sz, sized, err := newBuilder(tc).delegatedStaticSize(&TypeDescriptor{}, reflect.TypeOf(delegatedNegSize{})); err != nil || sized || sz != 0 {
		t.Errorf("refusing sizer: size=%d sized=%v err=%v; want no size and no error", sz, sized, err)
	}
}

// unionIdxDesc has explicit ssz-index selectors on every variant.
type unionIdxDesc struct {
	A uint32 `ssz-index:"1"`
	B uint64 `ssz-index:"2"`
}

func TestExtractUnionDescriptorInfoSszIndex(t *testing.T) {
	info, err := extractUnionDescriptorInfo(reflect.TypeOf(unionIdxDesc{}), nil)
	if err != nil {
		t.Fatalf("extractUnionDescriptorInfo: %v", err)
	}
	if _, ok := info[1]; !ok {
		t.Errorf("expected variant selector 1 from ssz-index")
	}
	if _, ok := info[2]; !ok {
		t.Errorf("expected variant selector 2 from ssz-index")
	}
}

// customDynAll implements the full dynssz method set (a valid custom type).
type customDynAll struct{}

func (customDynAll) SizeSSZDyn(sszutils.DynamicSpecs) int                            { return 8 }
func (customDynAll) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) { return b, nil }
func (customDynAll) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error             { return nil }
func (customDynAll) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

// customStaticAll is the same but declares itself static.
type customStaticAll struct{}

func (customStaticAll) SizeSSZDyn(sszutils.DynamicSpecs) int { return 8 }
func (customStaticAll) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) {
	return b, nil
}
func (customStaticAll) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (customStaticAll) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

var _ = sszutils.Annotate[customStaticAll](`ssz-type:"custom" ssz-static:"true"`)

func TestCustomTypeDescriptorSizing(t *testing.T) {
	// Dynamic by default.
	tc := NewTypeCache(nil)
	desc, err := tc.GetTypeDescriptor(reflect.TypeOf(customDynAll{}), nil, nil, []SszTypeHint{{Type: SszCustomType}})
	if err != nil {
		t.Fatalf("dynamic custom: %v", err)
	}
	if desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
		t.Error("custom type without size/static annotation should be dynamic")
	}

	// A positive ssz-size hint fixes the size.
	tc = NewTypeCache(nil)
	desc, err = tc.GetTypeDescriptor(reflect.TypeOf(customDynAll{}), []SszSizeHint{{Size: 16}}, nil, []SszTypeHint{{Type: SszCustomType}})
	if err != nil {
		t.Fatalf("sized custom: %v", err)
	}
	if desc.Size != 16 {
		t.Errorf("sized custom Size=%d; want 16", desc.Size)
	}

	// ssz-static:"true" reads the fixed size from the delegated sizer. NoDelegation
	// forces the full-traversal switch rather than the shallow-delegation path.
	tc = NewTypeCache(nil)
	tc.NoDelegation = true
	desc, err = tc.GetTypeDescriptor(reflect.TypeOf(customStaticAll{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("static custom: %v", err)
	}
	if desc.Size != 8 {
		t.Errorf("static custom Size=%d; want 8", desc.Size)
	}
}

// staticNoSizerCustom is a static custom type with no sizer at all; sizing it
// must surface delegatedStaticSize's error.
type staticNoSizerCustom struct{}

var _ = sszutils.Annotate[staticNoSizerCustom](`ssz-type:"custom" ssz-static:"true"`)

func TestCustomStaticWithoutSizerErrors(t *testing.T) {
	tc := NewTypeCache(nil)
	if _, err := tc.GetTypeDescriptor(reflect.TypeOf(staticNoSizerCustom{}), nil, nil, nil); err == nil {
		t.Error("static custom without a usable sizer should error")
	}
}

// staticOversizedCustom is a static custom type whose sizer states a size past
// the SSZ size range; sizing it must surface delegatedStaticSize's error.
type staticOversizedCustom struct{}

func (staticOversizedCustom) SizeSSZ() int { return math.MaxInt }
func (staticOversizedCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) {
	return b, nil
}
func (staticOversizedCustom) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (staticOversizedCustom) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

var _ = sszutils.Annotate[staticOversizedCustom](`ssz-type:"custom" ssz-static:"true"`)

// hashOnlyCustom is a custom type that serves hashing only.
type hashOnlyCustom struct{ V uint64 }

func (*hashOnlyCustom) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

// A custom type is described with the operations it serves; one it has no
// method for is left out of its flags.
func TestCustomServingSomeOperations(t *testing.T) {
	type holder struct {
		C hashOnlyCustom `ssz-type:"custom"`
	}

	for _, forGeneration := range []bool{false, true} {
		tc := NewTypeCache(nil)
		if forGeneration {
			tc.DisableSpecResolution()
		}
		desc, err := tc.GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("generation %v: %v", forGeneration, err)
		}
		field := desc.ContainerDesc.Fields[0].Type
		if field.SszType != SszCustomType || field.SszCompatFlags&SszCompatFlagDelegateMethods != SszCompatFlagDynamicHashRoot {
			t.Fatalf("generation %v: field = %+v, want a custom type serving its hasher only", forGeneration, field)
		}
	}
}

// hashOnlyViewCustom serves hashing under a view; hashOnlyCustom has no view
// method at all.
type hashOnlyViewCustom struct{ V uint64 }

func (*hashOnlyViewCustom) HashTreeRootWithDynView(any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type customViewSchema struct{ V uint64 }

// A custom type described under a view is reached through its view methods
// only: it carries at least one of them, whatever it serves without a view.
func TestCustomUnderViewServingSomeOperations(t *testing.T) {
	type served struct {
		C hashOnlyViewCustom
	}
	type unserved struct {
		C hashOnlyCustom
	}
	type schema struct {
		C customViewSchema `ssz-type:"custom" ssz-size:"8"`
	}

	for _, forGeneration := range []bool{false, true} {
		tc := NewTypeCache(nil)
		if forGeneration {
			tc.DisableSpecResolution()
		}
		desc, err := tc.GetTypeDescriptorWithSchema(reflect.TypeOf(served{}), reflect.TypeOf(schema{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("generation %v: %v", forGeneration, err)
		}
		field := desc.ContainerDesc.Fields[0].Type
		if field.SszType != SszCustomType || field.SszCompatFlags&SszCompatFlagDynamicViewMethods != SszCompatFlagDynamicViewHashRoot {
			t.Fatalf("generation %v: field = %+v, want a custom type serving its view hasher only", forGeneration, field)
		}

		_, err = tc.GetTypeDescriptorWithSchema(reflect.TypeOf(unserved{}), reflect.TypeOf(schema{}), nil, nil, nil)
		if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "has no view marshaler, unmarshaler, sizer or hasher to serve view") {
			t.Errorf("generation %v: error = %v, want the missing view methods named", forGeneration, err)
		}
	}
}

// hashOnlyStaticCustom is static by annotation, declares no width and has no
// sizer to read one from.
type hashOnlyStaticCustom struct{ V uint64 }

func (*hashOnlyStaticCustom) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

var _ = sszutils.Annotate[hashOnlyStaticCustom](`ssz-type:"custom" ssz-static:"true"`)

// A static custom type without a declared width is as wide as its sizer says,
// for this process and for generated code alike, so one without a sizer is
// refused by both.
func TestCustomStaticWithoutSizerForGenerationErrors(t *testing.T) {
	for _, forGeneration := range []bool{false, true} {
		tc := NewTypeCache(nil)
		if forGeneration {
			tc.DisableSpecResolution()
		}
		_, err := tc.GetTypeDescriptor(reflect.TypeOf(hashOnlyStaticCustom{}), nil, nil, nil)
		if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "sizer") {
			t.Errorf("generation %v: error = %v, want a missing sizer error", forGeneration, err)
		}
	}
}

// viewSizedCustom has a view sizer; dynSizedCustom serves hashing under a view
// and has a spec-aware sizer, but no view sizer.
type viewSizedCustom uint64

func (*viewSizedCustom) SizeSSZDynView(any) func(sszutils.DynamicSpecs) int {
	return func(sszutils.DynamicSpecs) int { return 8 }
}

type dynSizedCustom uint64

func (*dynSizedCustom) SizeSSZDyn(sszutils.DynamicSpecs) int { return 8 }

func (*dynSizedCustom) HashTreeRootWithDynView(any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type customWidthSchema uint64

// exprWidthSchema declares its width from an expression alone.
type exprWidthSchema uint64

var _ = sszutils.Annotate[exprWidthSchema](`ssz-type:"custom" dynssz-size:"CUSTOM_WIDTH"`)

// Under a view a custom type's width that is not a literal is read from its
// view sizer: its spec-aware sizer does not stand in for one.
func TestCustomWidthUnderViewFromViewSizer(t *testing.T) {
	type served struct {
		C viewSizedCustom
	}
	type unserved struct {
		C dynSizedCustom
	}
	type taggedSchema struct {
		C customWidthSchema `ssz-type:"custom" ssz-size:"8" dynssz-size:"CUSTOM_WIDTH"`
	}
	type annotatedSchema struct {
		C exprWidthSchema
	}

	// A descriptor built for generation refuses a width the generated code
	// cannot ask the view sizer for.
	for _, schema := range []reflect.Type{reflect.TypeOf(taggedSchema{}), reflect.TypeOf(annotatedSchema{})} {
		tc := NewTypeCache(nil)
		tc.DisableSpecResolution()
		desc, err := tc.GetTypeDescriptorWithSchema(reflect.TypeOf(served{}), schema, nil, nil, nil)
		if err != nil {
			t.Fatalf("%v with a view sizer: %v", schema, err)
		}
		if field := desc.ContainerDesc.Fields[0].Type; field.SszType != SszCustomType || field.SszTypeFlags&(SszTypeFlagHasSizeExpr|SszTypeFlagIsDynamic) != SszTypeFlagHasSizeExpr {
			t.Fatalf("%v with a view sizer: field = %+v, want a static custom type with a size expression", schema, field)
		}

		_, err = tc.GetTypeDescriptorWithSchema(reflect.TypeOf(unserved{}), schema, nil, nil, nil)
		if !errors.Is(err, sszutils.ErrInvalidTag) || !strings.Contains(err.Error(), "has no view sizer") {
			t.Errorf("%v without a view sizer: error = %v, want the missing view sizer named", schema, err)
		}
	}

	// A width no spec value supplies is read from the view sizer.
	tc := NewTypeCache(nil)
	desc, err := tc.GetTypeDescriptorWithSchema(reflect.TypeOf(served{}), reflect.TypeOf(annotatedSchema{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("width from the view sizer: %v", err)
	}
	if field := desc.ContainerDesc.Fields[0].Type; field.Size != 8 || field.SszTypeFlags&SszTypeFlagSizerWidth == 0 {
		t.Fatalf("width from the view sizer: field = %+v, want 8 bytes read from the sizer", field)
	}

	_, err = tc.GetTypeDescriptorWithSchema(reflect.TypeOf(unserved{}), reflect.TypeOf(annotatedSchema{}), nil, nil, nil)
	if !errors.Is(err, sszutils.ErrInvalidConstraint) || !strings.Contains(err.Error(), "is not defined and has no positive static fallback") {
		t.Errorf("width without a view sizer: error = %v, want the undefined width refused", err)
	}
}

// staticSizedCustom is static by annotation and sized by a static sizer, and
// declares a limit a spec value may replace.
type staticSizedCustom uint64

func (*staticSizedCustom) SizeSSZ() int { return 8 }

func (*staticSizedCustom) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

var _ = sszutils.Annotate[staticSizedCustom](`ssz-type:"custom" ssz-static:"true" ssz-max:"4" dynssz-max:"CUSTOM_LIMIT"`)

// A static sizer baked its size and limit tags in: it supplies the width of a
// static custom type unless the spec resolves one of them differently.
func TestCustomStaticSizerUnderDifferingSpec(t *testing.T) {
	for _, specs := range []map[string]uint64{nil, {"CUSTOM_LIMIT": 4}} {
		tc := NewTypeCache(&dummyDynamicSpecs{specValues: specs})
		desc, err := tc.GetTypeDescriptor(reflect.TypeOf(staticSizedCustom(0)), nil, nil, nil)
		if err != nil || desc.Size != 8 || desc.SszCompatFlags&SszCompatFlagFastsszSizer == 0 {
			t.Fatalf("specs %v: desc = %+v, err = %v, want 8 bytes from the static sizer", specs, desc, err)
		}
	}

	tc := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"CUSTOM_LIMIT": 8}})
	_, err := tc.GetTypeDescriptor(reflect.TypeOf(staticSizedCustom(0)), nil, nil, nil)
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "is sized only by a static sizer") {
		t.Fatalf("differing limit: error = %v, want the static sizer refused", err)
	}
}

func TestCustomStaticOversizedSizerErrors(t *testing.T) {
	if sszutils.MaxSszSize == math.MaxInt {
		t.Skip("no int exceeds the SSZ size range on this platform")
	}
	tc := NewTypeCache(nil)
	tc.NoDelegation = true
	_, err := tc.GetTypeDescriptor(reflect.TypeOf(staticOversizedCustom{}), nil, nil, nil)
	if err == nil {
		t.Fatal("static custom with an out-of-range sizer should error")
	}
	if !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("error = %v, want a size limit error", err)
	}
}

// A cache that builds for generation and walks the type itself has no static
// width to bake for a static custom type without an ssz-size; it refuses.
func TestCustomStaticNoSizeForGenerationErrors(t *testing.T) {
	tc := NewTypeCache(nil)
	tc.DisableSpecResolution()
	tc.NoDelegation = true
	_, err := tc.GetTypeDescriptor(reflect.TypeOf(customStaticAll{}), nil, nil, nil)
	if err == nil {
		t.Fatal("static custom without ssz-size should error when built for generation without delegation")
	}
	if !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("error = %v, want an invalid constraint error", err)
	}
}

// staticRefusingCustom is a static custom type whose sizer refuses to state a
// size. A refusal carries no size, so the type is described as dynamic and the
// reason is given where a caller asks for the size.
type staticRefusingCustom struct{}

func (staticRefusingCustom) SizeSSZDyn(sszutils.DynamicSpecs) int { return -1 }
func (staticRefusingCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) {
	return b, nil
}
func (staticRefusingCustom) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (staticRefusingCustom) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

var _ = sszutils.Annotate[staticRefusingCustom](`ssz-type:"custom" ssz-static:"true"`)

func TestCustomStaticSizerRefusalIsDynamic(t *testing.T) {
	tc := NewTypeCache(nil)
	tc.NoDelegation = true

	desc, err := tc.GetTypeDescriptor(reflect.TypeOf(staticRefusingCustom{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.Size != 0 || desc.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
		t.Errorf("Size=%d dynamic=%v; want a dynamic type of no fixed size",
			desc.Size, desc.SszTypeFlags&SszTypeFlagIsDynamic != 0)
	}
}

// unionBadIdx carries a non-numeric ssz-index selector.
type unionBadIdx struct {
	A uint32 `ssz-index:"abc"`
}

func TestExtractUnionDescriptorInfoBadIndex(t *testing.T) {
	if _, err := extractUnionDescriptorInfo(reflect.TypeOf(unionBadIdx{}), nil); err == nil {
		t.Error("invalid ssz-index should error")
	}
}

// multiDimUnknown has a multi-dimensional dynssz-size referencing undefined
// specs, so each dimension records its expression and keeps its static fallback.
type multiDimUnknown struct {
	F [][]uint16 `ssz-size:"2,4" dynssz-size:"UNK_A,UNK_B"`
}

func TestMultiDimUnknownDynSize(t *testing.T) {
	tc := NewTypeCache(nil)
	if _, err := tc.GetTypeDescriptor(reflect.TypeOf(multiDimUnknown{}), nil, nil, nil); err != nil {
		t.Fatalf("multi-dim unknown dynssz-size: %v", err)
	}
}

// dynOnlyUnknown declares a length that comes from a spec value, with no static
// ssz-size to fall back to.
type dynOnlyUnknown struct {
	F []uint16 `dynssz-size:"UNK_X"`
}

// A dimension is a vector because a tag names its length, not because the specs
// in hand can put a number to it. When they cannot, the type declared a length
// nothing supplies -- an error, rather than a quietly different SSZ type that
// encodes as a list.
func TestDynOnlyUnknownDynSize(t *testing.T) {
	t.Run("Runtime", func(t *testing.T) {
		tc := NewTypeCache(nil)
		_, err := tc.GetTypeDescriptor(reflect.TypeOf(dynOnlyUnknown{}), nil, nil, nil)
		if !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Fatalf("err = %v, want ErrInvalidConstraint", err)
		}
		if !strings.Contains(err.Error(), "is not defined and has no positive static fallback") {
			t.Errorf("err = %v, want it to say the length is unavailable", err)
		}
	})

	t.Run("Resolved", func(t *testing.T) {
		tc := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"UNK_X": 4}})
		desc, err := tc.GetTypeDescriptor(reflect.TypeOf(dynOnlyUnknown{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if field := desc.ContainerDesc.Fields[0].Type; field.SszType != SszVectorType || field.Len != 4 {
			t.Errorf("ssz type %v len %d, want a vector of 4", field.SszType, field.Len)
		}
	})

	// Code generation emits the expression for the generated code to resolve,
	// so the length legitimately has no value here and the type stays a vector.
	t.Run("ForCodeGeneration", func(t *testing.T) {
		tc := NewTypeCache(nil)
		tc.DisableSpecResolution()
		desc, err := tc.GetTypeDescriptor(reflect.TypeOf(dynOnlyUnknown{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		field := desc.ContainerDesc.Fields[0].Type
		if field.SszType != SszVectorType {
			t.Errorf("ssz type %v, want a vector", field.SszType)
		}
		if field.SizeExpression == nil || *field.SizeExpression != "UNK_X" {
			t.Errorf("size expression %v, want UNK_X", field.SizeExpression)
		}
	})
}

// dynOnlyUnknownMax declares a limit that comes from a spec value, with no
// static ssz-max to fall back to.
type dynOnlyUnknownMax struct {
	F []uint16 `dynssz-max:"UNK_M"`
}

// A limit nothing supplies is the same dead end as a length nothing supplies:
// the type asked to be bounded by a value that is not there.
func TestDynOnlyUnknownDynMax(t *testing.T) {
	t.Run("Runtime", func(t *testing.T) {
		tc := NewTypeCache(nil)
		_, err := tc.GetTypeDescriptor(reflect.TypeOf(dynOnlyUnknownMax{}), nil, nil, nil)
		if !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Fatalf("err = %v, want ErrInvalidConstraint", err)
		}
		if !strings.Contains(err.Error(), "is not defined and has no positive static fallback") {
			t.Errorf("err = %v, want it to say the limit is unavailable", err)
		}
	})

	t.Run("ForCodeGeneration", func(t *testing.T) {
		tc := NewTypeCache(nil)
		tc.DisableSpecResolution()
		desc, err := tc.GetTypeDescriptor(reflect.TypeOf(dynOnlyUnknownMax{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		field := desc.ContainerDesc.Fields[0].Type
		if field.MaxExpression == nil || *field.MaxExpression != "UNK_M" {
			t.Errorf("max expression %v, want UNK_M", field.MaxExpression)
		}
	})
}

// Recursive descriptors form a cyclic graph that plain JSON marshalling cannot
// serialize; GetTypeHash must still produce distinct, stable hashes for
// distinct recursive layouts instead of hashing an empty representation.
func TestGetTypeHashRecursive(t *testing.T) {
	type hashNodeA struct {
		V        uint64
		Children []*hashNodeA `ssz-max:"4"`
	}
	type hashNodeB struct {
		W        uint32
		Children []*hashNodeB `ssz-max:"8"`
	}

	cache := NewTypeCache(&dummyDynamicSpecs{})
	descA, err := cache.GetTypeDescriptor(reflect.TypeOf(hashNodeA{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor A: %v", err)
	}
	descB, err := cache.GetTypeDescriptor(reflect.TypeOf(hashNodeB{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor B: %v", err)
	}

	emptyHash := [32]byte{
		0xe3, 0xb0, 0xc4, 0x42, 0x98, 0xfc, 0x1c, 0x14, 0x9a, 0xfb, 0xf4, 0xc8, 0x99, 0x6f, 0xb9, 0x24,
		0x27, 0xae, 0x41, 0xe4, 0x64, 0x9b, 0x93, 0x4c, 0xa4, 0x95, 0x99, 0x1b, 0x78, 0x52, 0xb8, 0x55,
	} // sha256 of empty input

	hashA := descA.GetTypeHash()
	hashB := descB.GetTypeHash()
	if hashA == emptyHash || hashB == emptyHash {
		t.Fatal("recursive descriptor hashed to the empty-input hash")
	}
	if hashA == hashB {
		t.Fatal("distinct recursive layouts must hash to distinct values")
	}
	if hashA != descA.GetTypeHash() {
		t.Fatal("recursive descriptor hash is not stable")
	}
}

// purgeFailA/purgeFailC form a legal recursive cycle with a later invalid
// sibling, so the top-level build fails after cycle members completed. The
// two differently-hinted references to the same list type are two hinted
// variants under one cache key.
type purgeFailA struct {
	F1  []purgeFailC `ssz-max:"4"`
	F2  []purgeFailC `ssz-max:"8"`
	Bad map[string]int
}

type purgeFailC struct {
	F3 *purgeFailA
}

// hasPlain reports whether a hint-free descriptor of key is published.
func (tc *TypeCache) hasPlain(key typeKey) bool {
	return tc.lookupPublished(key.runtime, key.schema) != nil
}

// hintedLen returns the number of hinted variants published for key.
func (tc *TypeCache) hintedLen(key typeKey) int {
	tc.buildMu.Lock()
	defer tc.buildMu.Unlock()

	return len(tc.hinted[key])
}

// plainCount returns the number of published hint-free descriptors, views
// included.
func (tc *TypeCache) plainCount() int {
	n := 0
	tc.published.Range(func(_, e any) bool {
		entry, ok := e.(*typeEntry)
		if !ok {
			return true
		}
		if entry.plain.Load() != nil {
			n++
		}
		entry.views.Range(func(_, _ any) bool {
			n++
			return true
		})
		return true
	})
	return n
}

type (
	keptLeaf struct{ V uint16 }
	keptFail struct {
		Leaf keptLeaf
		Kids []*keptFail `ssz-max:"4"`
		Bad  map[string]int
	}
)

// A failed recursive build publishes neither plain descriptors nor hinted
// variants that completed inside the open cycle: they reference the cycle
// head, which never completes. What completed before the cycle opened stays.
func TestFailedRecursiveBuildPublishesNoCycleMember(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(&purgeFailA{}), nil, nil, nil); err == nil {
		t.Fatal("expected error for map field")
	}
	if n := cache.plainCount(); n != 0 {
		t.Errorf("%d plain descriptors published by the failed recursive build", n)
	}
	if n := len(cache.hinted); n != 0 {
		t.Errorf("%d hinted keys published by the failed recursive build", n)
	}

	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(&keptFail{}), nil, nil, nil); err == nil {
		t.Fatal("expected error for map field")
	}
	leafType := reflect.TypeOf(keptLeaf{})
	if cache.lookupPublished(leafType, leafType) == nil {
		t.Error("the descriptor completed before the cycle opened is not published")
	}
	if n := len(cache.hinted); n != 0 || cache.hasPlain(typeKey{runtime: reflect.TypeOf(&keptFail{}), schema: reflect.TypeOf(&keptFail{})}) {
		t.Errorf("the failed cycle published its head or %d hinted keys", n)
	}
}

type (
	publishNested  struct{ V uint32 }
	publishFailing struct {
		N publishNested
		M map[string]uint32
	}
)

// A build that fails keeps the descriptors it completed and published; the
// failing type itself is not cached.
func TestFailedBuildKeepsCompletedDescriptors(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	nested, failing := reflect.TypeOf(publishNested{}), reflect.TypeOf(publishFailing{})

	if _, err := cache.GetTypeDescriptor(failing, nil, nil, nil); err == nil {
		t.Fatal("expected error for map field")
	}
	if cache.hasPlain(typeKey{runtime: failing, schema: failing}) {
		t.Error("the failing type is published")
	}
	published := cache.lookupPublished(nested, nested)
	if published == nil || published.Size != 4 {
		t.Fatalf("nested type after the failed build: %+v", published)
	}
	if desc, err := cache.GetTypeDescriptor(nested, nil, nil, nil); err != nil || desc != published {
		t.Errorf("nested type alone: %p, %v, want %p", desc, err, published)
	}
}

// stepSizedOf is a static custom type whose sizer counts its calls and runs
// stepHook, so a test can act while a build has buildMu released. T tells the
// instantiations apart.
type stepSizedOf[T any] struct{ V uint32 }

type (
	stepSized = stepSizedOf[uint8]
	stepOther = stepSizedOf[uint16]
)

var (
	_ = sszutils.Annotate[stepSized](`ssz-type:"custom" ssz-static:"true"`)
	_ = sszutils.Annotate[stepOther](`ssz-type:"custom" ssz-static:"true"`)
)

var (
	stepCalls int
	stepHook  func()
)

func (s *stepSizedOf[T]) SizeSSZDyn(sszutils.DynamicSpecs) int {
	stepCalls++
	if hook := stepHook; hook != nil {
		stepHook = nil
		hook()
	}
	return 4
}

func (s *stepSizedOf[T]) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, 0, 0, 0, 0), nil
}

func (s *stepSizedOf[T]) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }

func (s *stepSizedOf[T]) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutBytes(make([]byte, 32))
	return nil
}

type (
	stepLeaf   struct{ V uint64 }
	stepShared struct{ S stepOther }
	stepRoot   struct {
		Leaf   stepLeaf
		Parked stepSized
		Shared stepShared
	}
)

// A descriptor is published as soon as it is complete, and a build that
// released buildMu uses what was published meanwhile.
func TestBuildPublishesCompletedDescriptors(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	leafType, sharedType, rootType := reflect.TypeOf(stepLeaf{}), reflect.TypeOf(stepShared{}), reflect.TypeOf(stepRoot{})

	var leaf, shared *TypeDescriptor
	stepCalls = 0
	stepHook = func() {
		leaf = cache.lookupPublished(leafType, leafType)
		if cache.lookupPublished(rootType, rootType) != nil {
			t.Error("the root is published while it is under construction")
		}
		var err error
		if shared, err = cache.GetTypeDescriptor(sharedType, nil, nil, nil); err != nil {
			t.Error(err)
		}
	}
	root, err := cache.GetTypeDescriptor(rootType, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	if leaf == nil || root.ContainerDesc.Fields[0].Type != leaf {
		t.Error("the leaf was not published before the root completed")
	}
	if shared == nil || root.ContainerDesc.Fields[2].Type != shared {
		t.Error("the root does not reference the descriptor published while it waited")
	}
	// One call for the root's field, one inside the build the hook started:
	// the root does not build the shared type again.
	if stepCalls != 2 {
		t.Errorf("sizer ran %d times, want 2", stepCalls)
	}
}

type (
	stepNode struct {
		Before stepLeaf
		Kids   []*stepNode `ssz-max:"4"`
		Ref    stepRef
		Parked stepSized
	}
	stepRef struct {
		N []*stepNode `ssz-max:"4"`
	}
)

// Descriptors that reference a type still under construction are published
// with it, not before.
func TestBuildHoldsOpenCycle(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	leafType, refType, nodeType := reflect.TypeOf(stepLeaf{}), reflect.TypeOf(stepRef{}), reflect.TypeOf(&stepNode{})

	ran := false
	stepHook = func() {
		ran = true
		if cache.lookupPublished(leafType, leafType) == nil {
			t.Error("a descriptor completed before the cycle opened is not published")
		}
		if cache.lookupPublished(refType, refType) != nil || len(cache.hinted) != 0 {
			t.Error("a descriptor referencing the open cycle head is published")
		}
	}
	node, err := cache.GetTypeDescriptor(nodeType, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the sizer hook did not run")
	}

	ref := cache.lookupPublished(refType, refType)
	if ref == nil || node.ContainerDesc.Fields[2].Type != ref {
		t.Fatal("the cycle head does not reference the published descriptor of its member")
	}
	kids := node.ContainerDesc.Fields[1].Type
	if kids.ElemDesc != node || ref.ContainerDesc.Fields[0].Type != kids {
		t.Error("the cycle does not close on the published head")
	}
	leaf := node.ContainerDesc.Fields[0].Type
	if node.SszTypeFlags&ref.SszTypeFlags&SszTypeFlagRecursionMember == 0 || leaf.SszTypeFlags&SszTypeFlagRecursionMember != 0 {
		t.Errorf("recursion members: node %v, ref %v, leaf %v", node.SszTypeFlags, ref.SszTypeFlags, leaf.SszTypeFlags)
	}
	if node.SszTypeFlags&SszTypeFlagSizerWidth == 0 || kids.SszTypeFlags&SszTypeFlagSizerWidth == 0 {
		t.Errorf("flags of the cycle are not re-derived: node %v, kids %v", node.SszTypeFlags, kids.SszTypeFlags)
	}
}

type (
	stepMid    struct{ S stepSized }
	stepHolder struct {
		L []stepMid `ssz-max:"4"`
	}
	stepContested struct {
		LA []stepMid `ssz-max:"4"`
		LB []stepMid `ssz-max:"4"`
		A  stepMid
		B  stepMid
	}
)

// A build whose types another build publishes while it has them under
// construction ends up referencing the published descriptors only.
func TestBuildYieldsToPublishedDescriptors(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	var holder *TypeDescriptor
	stepHook = func() {
		var err error
		if holder, err = cache.GetTypeDescriptor(reflect.TypeOf(stepHolder{}), nil, nil, nil); err != nil {
			t.Error(err)
		}
	}
	root, err := cache.GetTypeDescriptor(reflect.TypeOf(stepContested{}), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if holder == nil {
		t.Fatal("the sizer hook did not run")
	}

	list := holder.ContainerDesc.Fields[0].Type
	fields := root.ContainerDesc.Fields
	if fields[0].Type != list || fields[1].Type != list {
		t.Error("the root does not reference the published list descriptor")
	}
	if fields[2].Type != list.ElemDesc || fields[3].Type != list.ElemDesc {
		t.Error("the root does not reference the published element descriptor")
	}
	if n := cache.hintedLen(typeKey{runtime: list.Type, schema: list.Type}); n != 1 {
		t.Errorf("%d list variants published, want 1", n)
	}
}

type (
	stepUnionVariants struct {
		A stepMid
		B uint64
	}
	stepUnion struct {
		Variant uint8
		Data    any
	}
	stepCycle struct {
		Kids []*stepCycle `ssz-max:"4"`
		Mids []stepMid    `ssz-max:"8"`
		Mid  stepMid
		U    stepUnion `ssz-type:"compatible-union"`
	}
)

func (u *stepUnion) GetDescriptorType() reflect.Type { return reflect.TypeOf(stepUnionVariants{}) }

// The members of a cycle are published together. Where another build
// published one of the types they reference meanwhile, every reference to the
// build's own copy is redirected: list element, container field and union
// variant.
func TestCyclePublicationRedirectsReferences(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	var mid *TypeDescriptor
	stepHook = func() {
		var err error
		if mid, err = cache.GetTypeDescriptor(reflect.TypeOf(stepMid{}), nil, nil, nil); err != nil {
			t.Error(err)
		}
	}
	root, err := cache.GetTypeDescriptor(reflect.TypeOf(&stepCycle{}), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if mid == nil {
		t.Fatal("the sizer hook did not run")
	}

	fields := root.ContainerDesc.Fields
	if fields[0].Type.ElemDesc != root {
		t.Error("the cycle does not close on the published head")
	}
	if fields[1].Type.ElemDesc != mid {
		t.Error("list element references the build's own copy")
	}
	if fields[2].Type != mid {
		t.Error("container field references the build's own copy")
	}
	if fields[3].Type.UnionVariants[1] != mid {
		t.Error("union variant references the build's own copy")
	}
	if mid.ContainerDesc.Fields[0].Type != cache.lookupPublished(reflect.TypeOf(stepSized{}), reflect.TypeOf(stepSized{})) {
		t.Error("the published type references an unpublished descriptor")
	}
}

type (
	twiceCycle struct {
		Kids []*twiceCycle `ssz-max:"3"`
		A    twiceMember
		B    twiceMember
	}
	twiceMember struct {
		Back []*twiceCycle `ssz-max:"2"`
	}
)

// A descriptor completed inside an open cycle is not published yet, so a
// second reference to its type before the head closes is served by the
// build's own record of it: the type is built once.
func TestOpenCycleReusesCompletedDescriptor(t *testing.T) {
	cache := NewTypeCache(nil)
	memberType := reflect.TypeOf(twiceMember{})

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(&twiceCycle{}), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	fields := desc.ContainerDesc.Fields
	if fields[1].Type != fields[2].Type {
		t.Error("the cycle member has two descriptors")
	}
	if fields[1].Type != cache.lookupPublished(memberType, memberType) {
		t.Error("the cycle head does not reference the published descriptor of its member")
	}
}

type (
	nestA struct {
		Bs     []*nestB `ssz-max:"4"`
		Parked stepSized
	}
	nestB struct {
		As []*nestA `ssz-max:"4"`
		Cs []*nestC `ssz-max:"4"`
	}
	nestC struct {
		Bs []*nestB `ssz-max:"4"`
	}
)

// An inner cycle that closes inside an outer one is held with it: its members
// reference the outer head, and their flags are re-derived with the head's.
func TestNestedCycleHeldUntilOuterHead(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	bType, cType := reflect.TypeOf(&nestB{}), reflect.TypeOf(&nestC{})

	ran := false
	stepHook = func() {
		ran = true
		if cache.lookupPublished(bType, bType) != nil || cache.lookupPublished(cType, cType) != nil || len(cache.hinted) != 0 {
			t.Error("a member of the outer cycle is published while its head is open")
		}
	}
	a, err := cache.GetTypeDescriptor(reflect.TypeOf(&nestA{}), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the sizer hook did not run")
	}

	b, c := cache.lookupPublished(bType, bType), cache.lookupPublished(cType, cType)
	if b == nil || c == nil {
		t.Fatal("the cycle members are not published")
	}
	listOfA := b.ContainerDesc.Fields[0].Type
	if a.ContainerDesc.Fields[0].Type.ElemDesc != b || listOfA.ElemDesc != a || c.ContainerDesc.Fields[0].Type.ElemDesc != b {
		t.Error("the cycles do not close on the published descriptors")
	}
	if listOfA.SszTypeFlags&SszTypeFlagSizerWidth == 0 || c.SszTypeFlags&SszTypeFlagSizerWidth == 0 {
		t.Errorf("flags of the inner cycle are not re-derived: []*nestA %v, nestC %v", listOfA.SszTypeFlags, c.SszTypeFlags)
	}
}

type (
	afterLeaf struct{ V uint16 }
	afterSelf struct {
		Kids []*afterSelf `ssz-max:"4"`
	}
	afterMid struct {
		Leaf   afterLeaf
		Parked stepSized
	}
	afterRoot struct {
		C   *afterSelf
		Mid afterMid
	}
)

// Once a cycle has closed, descriptors completed after it are published on
// completion again.
func TestBuildPublishesAfterCycleClosed(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	leafType, selfType := reflect.TypeOf(afterLeaf{}), reflect.TypeOf(&afterSelf{})

	ran := false
	stepHook = func() {
		ran = true
		if cache.lookupPublished(selfType, selfType) == nil {
			t.Error("the closed cycle is not published")
		}
		if cache.lookupPublished(leafType, leafType) == nil {
			t.Error("a descriptor completed after the cycle closed is not published")
		}
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(afterRoot{}), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the sizer hook did not run")
	}
}

type (
	hintWrap struct {
		L []stepMid `ssz-max:"4"`
	}
	hintCycle struct {
		Kids []*hintCycle `ssz-max:"4"`
		Wrap hintWrap
	}
)

// A hinted variant another build publishes while this one holds its own copy
// inside an open cycle is replaced in the descriptor that references it.
func TestHintedVariantYieldsInsideCycle(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	var holder *TypeDescriptor
	stepHook = func() {
		var err error
		if holder, err = cache.GetTypeDescriptor(reflect.TypeOf(stepHolder{}), nil, nil, nil); err != nil {
			t.Error(err)
		}
	}
	root, err := cache.GetTypeDescriptor(reflect.TypeOf(&hintCycle{}), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if holder == nil {
		t.Fatal("the sizer hook did not run")
	}

	list := holder.ContainerDesc.Fields[0].Type
	if root.ContainerDesc.Fields[1].Type.ContainerDesc.Fields[0].Type != list {
		t.Error("the cycle member references the build's own copy of the hinted list")
	}
	if n := cache.hintedLen(typeKey{runtime: list.Type, schema: list.Type}); n != 1 {
		t.Errorf("%d list variants published, want 1", n)
	}
}

// A lock-free reader that picks up a cycle head sees its references already
// redirected: the race detector reports a redirect made after the head is
// stored, and a reader that saw the build's own copy fails the comparison.
func TestPublishRedirectsBeforeStoring(t *testing.T) {
	headType := reflect.TypeOf(&stepCycle{})
	for range 100 {
		cache := NewTypeCache(&dummyDynamicSpecs{})
		stepHook = func() {
			if _, err := cache.GetTypeDescriptor(reflect.TypeOf(stepMid{}), nil, nil, nil); err != nil {
				t.Error(err)
			}
		}

		var seen [3]*TypeDescriptor
		var failed atomic.Bool
		done := make(chan struct{})
		go func() {
			defer close(done)
			for !failed.Load() {
				if head := cache.lookupPublished(headType, headType); head != nil {
					fields := head.ContainerDesc.Fields
					seen = [3]*TypeDescriptor{fields[1].Type.ElemDesc, fields[2].Type, fields[3].Type.UnionVariants[1]}
					return
				}
				runtime.Gosched()
			}
		}()
		root, err := cache.GetTypeDescriptor(headType, nil, nil, nil)
		if err != nil {
			failed.Store(true)
			t.Fatal(err)
		}
		<-done

		mid := root.ContainerDesc.Fields[2].Type
		if seen != [3]*TypeDescriptor{mid, mid, mid} {
			t.Fatal("a reader saw a reference to the build's own copy")
		}
	}
}

// flipSized is a static custom type whose sizer returns flipSize and runs
// stepHook.
type flipSized struct{ V uint32 }

var _ = sszutils.Annotate[flipSized](`ssz-type:"custom" ssz-static:"true"`)

var flipSize int

func (s *flipSized) SizeSSZDyn(sszutils.DynamicSpecs) int {
	size := flipSize
	if hook := stepHook; hook != nil {
		stepHook = nil
		hook()
	}
	return size
}

func (s *flipSized) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, 0, 0, 0, 0), nil
}

func (s *flipSized) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }

func (s *flipSized) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutBytes(make([]byte, 32))
	return nil
}

type (
	flipFlat struct {
		S flipSized
		T uint32
	}
	flipCycle struct {
		Kids []*flipCycle `ssz-max:"4"`
		S    flipSized
		More []uint8 `ssz-max:"8"`
	}
)

// A type whose sizer returns one size to this build and another to a build
// that publishes first cannot be laid out consistently: the build fails and
// publishes nothing that was laid out with its own size.
func TestSizerReturningDifferentSizesFailsBuild(t *testing.T) {
	sizedType := reflect.TypeOf(flipSized{})
	for _, root := range []reflect.Type{reflect.TypeOf(flipFlat{}), reflect.TypeOf(&flipCycle{})} {
		cache := NewTypeCache(&dummyDynamicSpecs{})
		flipSize = 4
		stepHook = func() {
			flipSize = 8
			if _, err := cache.GetTypeDescriptor(sizedType, nil, nil, nil); err != nil {
				t.Error(err)
			}
		}
		_, err := cache.GetTypeDescriptor(root, nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "same size on every call") {
			t.Errorf("%v: got %v, want a size mismatch error", root, err)
		}
		if cache.hasPlain(typeKey{runtime: root, schema: root}) || len(cache.hinted) != 0 {
			t.Errorf("%v: the failed build published its root or a hinted variant", root)
		}

		// With a sizer that agrees with what is published the type describes.
		desc, err := cache.GetTypeDescriptor(root, nil, nil, nil)
		if err != nil {
			t.Fatalf("%v: %v", root, err)
		}
		for _, field := range desc.ContainerDesc.Fields {
			if field.Type.Type == sizedType && field.Type.Size != 8 {
				t.Errorf("%v: field size %d, want 8", root, field.Type.Size)
			}
		}
	}
}

// lockProbe runs inside the sizers below.
var lockProbe func()

type (
	lockDynSizer  struct{}
	lockFastSizer struct{}
	lockViewSizer struct{}
)

func (lockDynSizer) SizeSSZDyn(sszutils.DynamicSpecs) int {
	lockProbe()
	return 8
}

func (lockFastSizer) SizeSSZ() int {
	lockProbe()
	return 8
}
func (lockFastSizer) MarshalSSZ() ([]byte, error)           { return nil, nil }
func (lockFastSizer) MarshalSSZTo(b []byte) ([]byte, error) { return b, nil }

func (lockViewSizer) SizeSSZDynView(any) func(sszutils.DynamicSpecs) int {
	return func(sszutils.DynamicSpecs) int {
		lockProbe()
		return 8
	}
}

// Every kind of sizer runs with buildMu released, so it may call back into
// the cache, and the build holds the lock again afterwards.
func TestSizersRunWithoutBuildLock(t *testing.T) {
	tc := NewTypeCache(nil)
	tc.buildMu.Lock()
	defer tc.buildMu.Unlock()

	released := false
	lockProbe = func() {
		if tc.buildMu.TryLock() {
			released = true
			tc.buildMu.Unlock()
		}
	}
	var view any = struct{}{}
	tests := []struct {
		name string
		desc *TypeDescriptor
		typ  reflect.Type
	}{
		{"dynssz sizer", &TypeDescriptor{}, reflect.TypeOf(lockDynSizer{})},
		{"fastssz sizer", &TypeDescriptor{}, reflect.TypeOf(lockFastSizer{})},
		{"view sizer", &TypeDescriptor{GoTypeFlags: GoTypeFlagIsView, CodegenInfo: &view}, reflect.TypeOf(lockViewSizer{})},
	}
	for _, test := range tests {
		released = false
		size, sized, err := newBuilder(tc).delegatedStaticSize(test.desc, test.typ)
		if err != nil || !sized || size != 8 {
			t.Errorf("%s: size=%d sized=%v err=%v", test.name, size, sized, err)
		}
		if !released {
			t.Errorf("%s: ran with buildMu held", test.name)
		}
		if tc.buildMu.TryLock() {
			tc.buildMu.Unlock()
			t.Fatalf("%s: buildMu is not held after the sizer returned", test.name)
		}
	}
}

type (
	listedRun struct {
		A uint64
		B uint32
	}
	listedView struct {
		A uint64
	}
)

// GetAllTypes lists a view pair, and lists a type that has both a hint-free
// descriptor and hinted variants once.
func TestGetAllTypesListsEachPairOnce(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	runType, viewType := reflect.TypeOf(listedRun{}), reflect.TypeOf(listedView{})

	if _, err := cache.GetTypeDescriptorWithSchema(runType, viewType, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.GetTypeDescriptor(runType, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.GetTypeDescriptor(runType, nil, nil, []SszTypeHint{{Type: SszContainerType}}); err != nil {
		t.Fatal(err)
	}
	if cache.hintedLen(typeKey{runtime: runType, schema: runType}) != 1 {
		t.Fatal("the hinted request published no hinted variant")
	}

	seen := make(map[[2]reflect.Type]int, 8)
	for _, pair := range cache.GetAllTypes() {
		seen[pair]++
	}
	if n := seen[[2]reflect.Type{runType, viewType}]; n != 1 {
		t.Errorf("view pair listed %d times, want 1", n)
	}
	if n := seen[[2]reflect.Type{runType, runType}]; n != 1 {
		t.Errorf("type with a hint-free descriptor and a hinted variant listed %d times, want 1", n)
	}
}

type (
	ownHead struct {
		Kids []*ownMember `ssz-max:"4"`
		D    []uint64     `ssz-max:"8" dynssz-max:"OWN_MAX"`
	}
	ownMember struct {
		T ownInside `ssz-type:"custom"`
		X uint64
	}
	ownInside struct {
		Up []*ownHead `ssz-max:"4"`
	}

	ownLoopHead struct {
		Kids []*ownLoopMember `ssz-max:"4"`
	}
	ownLoopMember struct {
		Up []*ownLoopHead `ssz-max:"4"`
		T  ownLoop        `ssz-type:"custom"`
	}
	ownLoop struct {
		Self []*ownLoop `ssz-max:"4"`
	}
	ownLoopUser struct {
		Kids []*ownLoopUser `ssz-max:"4"`
		T    *ownLoop
	}

	ownAfterHead struct {
		Cs []*ownAfterMember `ssz-max:"4"`
		D  []uint64          `ssz-max:"8" dynssz-max:"OWN_MAX"`
	}
	ownAfterMember struct {
		Up []*ownAfterHead `ssz-max:"4"`
	}
	ownAfter     struct{ C ownAfterMember }
	ownAfterRoot struct {
		H *ownAfterHead
		W ownAfter `ssz-type:"custom"`
	}
)

// A cache that builds for code generation describes a custom type generated
// in the same run by its own descriptor, which the referencing descriptor
// does not link to. That descriptor gets the flags of a recursive cycle it is
// built alongside like every linked one, so its flags do not depend on which
// type was requested first, and it is not written once it is published.
func TestSameRunCustomDescriptorFlags(t *testing.T) {
	methods := SszCompatFlagDynamicMarshaler | SszCompatFlagDynamicUnmarshaler | SszCompatFlagDynamicSizer | SszCompatFlagDynamicHashRoot
	newCache := func() *TypeCache {
		cache := NewTypeCache(nil)
		cache.DisableSpecResolution()
		for _, name := range []string{"ownInside", "ownLoop", "ownAfter"} {
			cache.CompatFlags["github.com/pk910/dynamic-ssz/ssztypes."+name] = methods
		}
		return cache
	}
	flagsOf := func(cache *TypeCache, typ reflect.Type) SszTypeFlag {
		t.Helper()
		desc, err := cache.GetTypeDescriptor(typ, nil, nil, nil)
		if err != nil {
			t.Fatalf("%v: %v", typ, err)
		}
		return desc.SszTypeFlags
	}

	tests := []struct {
		name         string
		custom, root reflect.Type
		want         SszTypeFlag
	}{
		{"built inside the open cycle", reflect.TypeOf(ownInside{}), reflect.TypeOf(&ownHead{}), SszTypeFlagHasMaxExpr},
		{"its own cycle inside the open cycle", reflect.TypeOf(&ownLoop{}), reflect.TypeOf(&ownLoopHead{}), SszTypeFlagRecursionMember},
		{"built after the cycle closed", reflect.TypeOf(ownAfter{}), reflect.TypeOf(ownAfterRoot{}), SszTypeFlagHasMaxExpr},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			alone := flagsOf(newCache(), test.custom)
			cache := newCache()
			flagsOf(cache, test.root)
			after := flagsOf(cache, test.custom)
			if alone != after || after&test.want == 0 {
				t.Errorf("flags %v when requested first, %v after %v; want equal and %v set", alone, after, test.root, test.want)
			}
		})
	}

	// A later build that links to the published descriptor inside a cycle of
	// its own leaves it as it is.
	cache := newCache()
	flagsOf(cache, reflect.TypeOf(&ownLoopHead{}))
	before := flagsOf(cache, reflect.TypeOf(&ownLoop{}))
	flagsOf(cache, reflect.TypeOf(&ownLoopUser{}))
	if after := flagsOf(cache, reflect.TypeOf(&ownLoop{})); after != before {
		t.Errorf("published descriptor changed from %v to %v", before, after)
	}
}

type (
	firstUseShared struct{ V uint32 }
	firstUseA      struct {
		X uint64
		S firstUseShared
	}
	firstUseB struct {
		S firstUseShared
		L []uint64 `ssz-max:"4"`
	}
)

// Goroutines that first use overlapping types at the same time all get the
// one published descriptor of each, and the shared nested type is published
// once and referenced by both roots.
func TestTypeCacheConcurrentFirstUse(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})
	roots := []reflect.Type{reflect.TypeOf(firstUseA{}), reflect.TypeOf(&firstUseB{}), reflect.TypeOf(firstUseShared{})}

	const workers = 24
	got := make([]*TypeDescriptor, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			desc, err := cache.GetTypeDescriptor(roots[i%len(roots)], nil, nil, nil)
			if err != nil {
				t.Errorf("%v: %v", roots[i%len(roots)], err)
			}
			got[i] = desc
		}()
	}
	close(start)
	wg.Wait()

	for i, desc := range got {
		if want, _ := cache.GetTypeDescriptor(roots[i%len(roots)], nil, nil, nil); desc != want {
			t.Errorf("worker %d got a %v descriptor other than the published one", i, roots[i%len(roots)])
		}
	}
	shared, _ := cache.GetTypeDescriptor(roots[2], nil, nil, nil)
	a, _ := cache.GetTypeDescriptor(roots[0], nil, nil, nil)
	b, _ := cache.GetTypeDescriptor(roots[1], nil, nil, nil)
	if a.ContainerDesc.Fields[1].Type != shared || b.ContainerDesc.Fields[0].Type != shared {
		t.Error("the roots do not reference the published descriptor of the shared type")
	}

	seen := make(map[[2]reflect.Type]int, 8)
	for _, pair := range cache.GetAllTypes() {
		seen[pair]++
	}
	for pair, n := range seen {
		if n != 1 {
			t.Errorf("GetAllTypes lists %v %d times", pair, n)
		}
	}
	for _, root := range roots {
		if seen[[2]reflect.Type{root, root}] != 1 {
			t.Errorf("GetAllTypes omits %v", root)
		}
	}
}

type (
	raceA struct {
		V  uint64
		Bs []*raceB `ssz-max:"4"`
	}
	raceB struct{ A *raceA }
)

// reachableFlags reads the type flags of every descriptor reachable from desc,
// the way a reader walking a published graph reads its nodes, and returns
// their union.
func reachableFlags(desc *TypeDescriptor) SszTypeFlag {
	var sum SszTypeFlag
	seen := make(map[*TypeDescriptor]bool, 8)
	var walk func(d *TypeDescriptor)
	walk = func(d *TypeDescriptor) {
		if d == nil || seen[d] {
			return
		}
		seen[d] = true
		sum |= d.SszTypeFlags
		if d.ContainerDesc != nil {
			for i := range d.ContainerDesc.Fields {
				walk(d.ContainerDesc.Fields[i].Type)
			}
		}
		walk(d.ElemDesc)
	}
	walk(desc)
	return sum
}

// A cycle member is stored before its cycle head, so once a lock-free reader
// can hold the member, publication must not write to anything the member
// reaches. The reader reads every node of the member's graph as soon as the
// member appears; the race detector reports any write publication makes to a
// node after storing the member.
func TestPublishWritesNothingReachable(t *testing.T) {
	memberType := reflect.TypeOf(&raceB{})
	for range 200 {
		cache := NewTypeCache(&dummyDynamicSpecs{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, err := cache.GetTypeDescriptor(reflect.TypeOf(&raceA{}), nil, nil, nil); err != nil {
				t.Error(err)
			}
		}()
		for finished := false; ; {
			if member := cache.lookupPublished(memberType, memberType); member != nil {
				if reachableFlags(member)&SszTypeFlagRecursionMember == 0 {
					t.Fatal("a published cycle holds no descriptor marked as a recursion member")
				}
				break
			}
			if finished {
				t.Fatal("the build finished without publishing the cycle member")
			}
			select {
			case <-done:
				finished = true
			default:
			}
		}
		<-done
	}
}

// A nil child in the descriptor graph must serialize as an explicit missing
// reference rather than panicking or aliasing index 0.
func TestMarshalCyclicDescriptorNilChild(t *testing.T) {
	desc := &TypeDescriptor{
		SszType: SszContainerType,
		ContainerDesc: &ContainerDescriptor{
			Fields: []FieldDescriptor{{Name: "X", Type: nil}},
		},
	}
	out := string(marshalCyclicDescriptor(desc))
	if !strings.Contains(out, "=-1") {
		t.Fatalf("nil child should serialize as -1 reference, got: %s", out)
	}
}

// TestRecursiveTypeAcceptance pins which self-referential shapes the type cache
// accepts, which docs/supported-types.md documents. The codegen parser has the
// equivalent guards (TestParserRejectsStaticPointerRecursion,
// TestParserAcceptsListBoundedRecursion); the engines must agree on which
// shapes exist at all.
func TestRecursiveTypeAcceptance(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	tests := []struct {
		name    string
		typ     reflect.Type
		wantErr string
	}{
		{
			// A cycle closing through a list is finite: a zero-length list
			// terminates the recursion.
			name: "cycle_through_list",
			typ:  reflect.TypeOf(recCycleThroughList{}),
		},
		{
			name: "cycle_through_pointer_list",
			typ:  reflect.TypeOf(recCycleThroughPtrList{}),
		},
		{
			// A cycle crossing only fixed-size fields has no finite encoding:
			// every level would add a constant number of bytes forever.
			name:    "cycle_through_fixed_field",
			typ:     reflect.TypeOf(recCycleThroughFixed{}),
			wantErr: "recursive type",
		},
		{
			name:    "mutual_cycle_through_fixed_fields",
			typ:     reflect.TypeOf(recMutualFixedA{}),
			wantErr: "recursive type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := cache.GetTypeDescriptor(tt.typ, nil, nil, nil)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("a list-bounded cycle is a legal SSZ shape: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected the unbounded cycle to be rejected")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

// The nesting bound counts one level per descriptor on a recursive cycle, so
// the flag that drives it must cover exactly the cycle: every structural
// member (containers and the lists/optionals that close the cycle), nothing
// outside it, and no type wrappers (they attach tags without adding a level).
// Both engines count from this flag; marking too much or too little would
// silently change which values the bound accepts.
func TestRecursionMemberMarking(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	flagged := func(desc *TypeDescriptor) bool {
		return desc.SszTypeFlags&SszTypeFlagRecursionMember != 0
	}

	t.Run("cycle_members_flagged", func(t *testing.T) {
		// The value-typed root is not on the cycle: nesting runs through the
		// list's *pointer* element descriptor, and a walk enters the root only
		// once. Flagging it would charge one level per walk, not per trip.
		desc, err := cache.GetTypeDescriptor(reflect.TypeFor[recCycleThroughPtrList](), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if flagged(desc) {
			t.Error("the value-typed root is entered once per walk, not per trip")
		}
		listDesc := desc.ContainerDesc.Fields[1].Type
		if !flagged(listDesc) {
			t.Error("the list closing the cycle must be flagged")
		}
		if !flagged(listDesc.ElemDesc) {
			t.Error("the pointer element on the cycle must be flagged")
		}
		if valueDesc := desc.ContainerDesc.Fields[0].Type; flagged(valueDesc) {
			t.Error("a leaf field off the cycle must not be flagged")
		}
	})

	t.Run("shell_outside_cycle_unflagged", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeFor[recCycleShell](), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if flagged(desc) {
			t.Error("a container that merely holds a recursive type is not on the cycle")
		}
		innerDesc := desc.ContainerDesc.Fields[0].Type
		if flagged(innerDesc) {
			t.Error("the embedded value-typed container is entered once, not per trip")
		}
		if !flagged(innerDesc.ContainerDesc.Fields[1].Type) {
			t.Error("the cycle inside the embedded type must stay flagged")
		}
	})

	t.Run("overlapping_cycles", func(t *testing.T) {
		// A is on two cycles, A-B and A-C-B, which share B. Every member of
		// both is flagged from the first build that reaches them.
		desc, err := cache.GetTypeDescriptor(reflect.TypeFor[recOverlapA](), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		descB := desc.ContainerDesc.Fields[0].Type.ElemDesc
		descC := desc.ContainerDesc.Fields[1].Type.ElemDesc
		for name, d := range map[string]*TypeDescriptor{"A": desc, "B": descB, "C": descC, "A.B": desc.ContainerDesc.Fields[0].Type, "A.C": desc.ContainerDesc.Fields[1].Type, "C.B": descC.ContainerDesc.Fields[0].Type} {
			if !flagged(d) {
				t.Errorf("%s must be flagged", name)
			}
		}

		// A later build through the shared descriptors leaves them as they are.
		before := descC.SszTypeFlags
		if _, err := cache.GetTypeDescriptor(reflect.TypeFor[recOverlapX](), nil, nil, nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if descC.SszTypeFlags != before {
			t.Errorf("building X changed the published C flags %v -> %v", before, descC.SszTypeFlags)
		}
	})

	t.Run("build_order_independent", func(t *testing.T) {
		// The flags of every shared type are the same whichever type is built
		// first.
		roots := []reflect.Type{reflect.TypeFor[recOverlapA](), reflect.TypeFor[recOverlapB](), reflect.TypeFor[recOverlapC](), reflect.TypeFor[recOverlapX]()}
		shared := roots[:3]
		var want []SszTypeFlag
		for _, root := range roots {
			fresh := NewTypeCache(&dummyDynamicSpecs{})
			if _, err := fresh.GetTypeDescriptor(root, nil, nil, nil); err != nil {
				t.Fatalf("%v: %v", root, err)
			}
			got := make([]SszTypeFlag, len(shared))
			for i, typ := range shared {
				d, err := fresh.GetTypeDescriptor(typ, nil, nil, nil)
				if err != nil {
					t.Fatalf("%v: %v", typ, err)
				}
				got[i] = d.SszTypeFlags
			}
			if want == nil {
				want = got
				continue
			}
			for i := range shared {
				if got[i] != want[i] {
					t.Errorf("root %v: %v flags %v, want %v as built from %v", root, shared[i], got[i], want[i], roots[0])
				}
			}
		}
	})

	t.Run("self_edge", func(t *testing.T) {
		// A list whose element is the list itself is a one-node cycle.
		desc, err := cache.GetTypeDescriptor(reflect.TypeFor[recSelfList](), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.ElemDesc != desc {
			t.Fatalf("the element descriptor is not the list itself")
		}
		if !flagged(desc) {
			t.Error("a descriptor with an edge to itself must be flagged")
		}
	})

	t.Run("acyclic_graph_untouched", func(t *testing.T) {
		desc, err := cache.GetTypeDescriptor(reflect.TypeFor[recAcyclicHolder](), nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var walk func(d *TypeDescriptor)
		seen := map[*TypeDescriptor]struct{}{}
		walk = func(d *TypeDescriptor) {
			if d == nil {
				return
			}
			if _, ok := seen[d]; ok {
				return
			}
			seen[d] = struct{}{}
			if flagged(d) {
				t.Errorf("descriptor %v of an acyclic type must not be flagged", d.Kind)
			}
			if d.ContainerDesc != nil {
				for i := range d.ContainerDesc.Fields {
					walk(d.ContainerDesc.Fields[i].Type)
				}
			}
			walk(d.ElemDesc)
		}
		walk(desc)
	})

	// The wrapper-on-cycle case (a TypeWrapper must not count a level) is
	// covered in the root package tests: the wrapper is classified by its
	// dynssz-package generic name, which cannot be constructed from here.
}

type recCycleShell struct {
	Inner recCycleThroughPtrList
}

type recAcyclicHolder struct {
	A recAcyclicInner
	B []recAcyclicInner `ssz-max:"4"`
}

type recAcyclicInner struct {
	V []uint64 `ssz-max:"4"`
}

type recCycleThroughList struct {
	Value uint64
	Items []recCycleThroughList `ssz-max:"4"`
}

type recCycleThroughPtrList struct {
	Value uint64
	Items []*recCycleThroughPtrList `ssz-max:"4"`
}

type recCycleThroughFixed struct {
	Value uint64
	Next  *recCycleThroughFixed
}

type recOverlapA struct {
	B []recOverlapB `ssz-max:"1"`
	C []recOverlapC `ssz-max:"1"`
}

type recOverlapB struct {
	A []recOverlapA `ssz-max:"1"`
}

type recOverlapC struct {
	B []recOverlapB `ssz-max:"1"`
}

type recOverlapX struct {
	C recOverlapC
	X []recOverlapX `ssz-max:"1"`
}

type recSelfList []recSelfList

var _ = sszutils.Annotate[recSelfList](`ssz-max:"1"`)

type recMutualFixedA struct {
	Value uint64
	B     *recMutualFixedB
}

type recMutualFixedB struct {
	Value uint64
	A     *recMutualFixedA
}

// Tag misuse the descriptor build rejects: a limit family declaring more
// dimensions than the type has, size or limit tags on a TypeWrapper field,
// and a second level of pointer indirection.
func TestTagMisuseRejections(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	// A tag may name more dimensions than the type has; the surplus is
	// dropped, as the go/types front end drops it.
	t.Run("surplus_dimensions_ignored", func(t *testing.T) {
		type inner struct{ X uint64 }
		type surplus struct {
			V []uint64 `ssz-max:"64,128"`
			G []uint64 `ssz-type:"list,uint64,uint32" ssz-max:"8"`
			F inner    `ssz-max:"10"`
			U uint64   `ssz-max:"3"`
		}
		desc, err := cache.GetTypeDescriptor(reflect.TypeFor[surplus](), nil, nil, nil)
		if err != nil {
			t.Fatalf("descriptor build failed: %v", err)
		}
		fields := desc.ContainerDesc.Fields
		if fields[0].Type.Limit != 64 || fields[0].Type.SszType != SszListType {
			t.Errorf("V: %v limit %d, want list limit 64", fields[0].Type.SszType, fields[0].Type.Limit)
		}
		if fields[1].Type.Limit != 8 || fields[1].Type.ElemDesc.SszType != SszUint64Type {
			t.Errorf("G: limit %d elem %v, want list of uint64 limit 8", fields[1].Type.Limit, fields[1].Type.ElemDesc.SszType)
		}
		if fields[2].Type.SszType != SszContainerType || fields[3].Type.SszType != SszUint64Type {
			t.Errorf("F/U: %v / %v, want container / uint64", fields[2].Type.SszType, fields[3].Type.SszType)
		}
	})

	t.Run("unsupported_kind", func(t *testing.T) {
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(uintptr(0)), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "unsupported type kind") {
			t.Fatalf("err = %v, want the unsupported-kind rejection", err)
		}
	})

	t.Run("conflicting_dynssz_max_placeholder", func(t *testing.T) {
		type conflictingMax struct {
			L []uint8 `ssz-max:"5" dynssz-max:"?"`
		}
		_, err := cache.GetTypeDescriptor(reflect.TypeFor[conflictingMax](), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "conflicting max tags") {
			t.Fatalf("err = %v, want the placeholder-mismatch rejection", err)
		}
	})

	t.Run("bitsized_dimension_grants_no_limit_equality", func(t *testing.T) {
		type bitsizedMax struct {
			B []byte `ssz-bitsize:"30" ssz-max:"30"`
		}
		_, err := cache.GetTypeDescriptor(reflect.TypeFor[bitsizedMax](), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "no capacity to bound") {
			t.Fatalf("err = %v, want the fixed-dimension limit rejection", err)
		}
	})

	t.Run("optional_child_max_hints", func(t *testing.T) {
		type optionalChildMax struct {
			P *[]uint8 `ssz-type:"optional" ssz-max:"?,16"`
		}
		extCache := NewTypeCache(&dummyDynamicSpecs{})
		extCache.ExtendedTypes = true
		desc, err := extCache.GetTypeDescriptor(reflect.TypeFor[optionalChildMax](), nil, nil, nil)
		if err != nil {
			t.Fatalf("descriptor build failed: %v", err)
		}
		optDesc := desc.ContainerDesc.Fields[0].Type
		if optDesc.ElemDesc == nil || optDesc.ElemDesc.Limit != 16 {
			t.Fatalf("optional child limit = %v, want 16", optDesc.ElemDesc)
		}
	})

	// A limit reaching a container has nothing to bound and is dropped.
	t.Run("container_root_max_hint", func(t *testing.T) {
		type plainContainer struct {
			V uint64
		}
		desc, err := cache.GetTypeDescriptor(reflect.TypeFor[plainContainer](), nil, []SszMaxSizeHint{{Size: 10}}, nil)
		if err != nil {
			t.Fatalf("descriptor build failed: %v", err)
		}
		if desc.SszType != SszContainerType {
			t.Fatalf("type = %v, want container", desc.SszType)
		}
	})

	t.Run("wrapper_field_tags", func(t *testing.T) {
		_, err := cache.GetTypeDescriptor(
			reflect.TypeFor[hintedWrapperHolder](), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "TypeWrapper") {
			t.Fatalf("err = %v, want the wrapper field-tag rejection", err)
		}
	})

	t.Run("multi_level_pointer", func(t *testing.T) {
		type doublePtr struct {
			V **uint64
		}
		_, err := cache.GetTypeDescriptor(reflect.TypeFor[doublePtr](), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "multi-level pointer") {
			t.Fatalf("err = %v, want the multi-level pointer rejection", err)
		}
	})
}

// hintedWrapperHolder tags the field holding a wrapper; the wrapper's own
// descriptor declares its constraints, so the field tag is rejected.
type hintedWrapperHolder struct {
	W testTypeWrapper `ssz-type:"wrapper" ssz-size:"4"`
}

// promotedCompatOuter satisfies the fastssz convert surface, HashTreeRoot,
// HashTreeRootWith and the encoder/decoder streams only through methods
// promoted from its embedded fields; delegating through any of them would
// drop Label.
type promotedCompatOuter struct {
	testFastsszMarshaler
	testHashTreeRootWith
	testDynamicEncoder
	testDynamicDecoder
	Label uint32
}

func TestTypeCache_PromotedCompatSuppression(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(promotedCompatOuter{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	suppressed := SszCompatFlagFastsszSurface | SszCompatFlagFastsszHashRoot |
		SszCompatFlagFastsszHashRootWith | SszCompatFlagDynamicEncoder | SszCompatFlagDynamicDecoder
	if got := desc.SszCompatFlags & suppressed; got != 0 {
		t.Errorf("promoted compat flags not suppressed: %b", got)
	}
	if desc.HashTreeRootWithMethod != nil {
		t.Error("promoted HashTreeRootWith method not discarded")
	}
}

// promotedViewCompatOuter satisfies the view delegation surface only through
// methods promoted from its embedded field; delegating through any of them
// would drop Label.
type promotedViewCompatOuter struct {
	viewDelegationMethods
	Label uint32
}

func TestTypeCache_PromotedViewCompatSuppression(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(promotedViewCompatOuter{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	suppressed := SszCompatFlagDynamicViewMarshaler | SszCompatFlagDynamicViewUnmarshaler |
		SszCompatFlagDynamicViewSizer | SszCompatFlagDynamicViewHashRoot
	if got := desc.SszCompatFlags & suppressed; got != 0 {
		t.Errorf("promoted view compat flags not suppressed: %b", got)
	}
}

// walkerOnlyInner exposes only HashTreeRootWith, a delegation surface with no
// interface of its own.
type walkerOnlyInner struct{ A uint64 }

func (v *walkerOnlyInner) HashTreeRootWith(hh sszutils.HashWalker) error {
	hh.PutUint64(v.A)
	return nil
}

type walkerOnlyOuter struct {
	walkerOnlyInner
	B uint64
}

type walkerOnlyPtrOuter struct {
	*walkerOnlyInner
	B uint64
}

// valueReceiverOuter embeds a delegating struct and declares three delegation
// methods of its own with value receivers.
type valueReceiverOuter struct {
	testFastsszMarshaler
	Label uint32
}

func (valueReceiverOuter) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}

func (valueReceiverOuter) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, _ sszutils.HashWalker) error {
	return nil
}

func (valueReceiverOuter) HashTreeRootWith(_ sszutils.HashWalker) error { return nil }

// A promoted HashTreeRootWith is detected like any other delegation method,
// through a value or a pointer embed; a method the outer type declares with a
// value receiver is its own and is never reported as promoted.
func TestPromotedDelegationWalkerMethodAndValueReceivers(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	for _, typ := range []reflect.Type{reflect.TypeOf(walkerOnlyOuter{}), reflect.TypeOf(walkerOnlyPtrOuter{})} {
		promoted := cache.PromotedDelegationMethods(typ)
		if !promoted["HashTreeRootWith"] {
			t.Errorf("%v: promoted HashTreeRootWith not detected: %v", typ, promoted)
		}
		desc, err := cache.GetTypeDescriptor(typ, nil, nil, nil)
		if err != nil {
			t.Fatalf("%v: %v", typ, err)
		}
		if desc.SszCompatFlags&SszCompatFlagFastsszHashRootWith != 0 || desc.HashTreeRootWithMethod != nil {
			t.Errorf("%v: promoted HashTreeRootWith still delegable", typ)
		}
	}

	promoted := cache.PromotedDelegationMethods(reflect.TypeOf(valueReceiverOuter{}))
	for _, own := range []string{"MarshalSSZDyn", "HashTreeRootWithDyn", "HashTreeRootWith"} {
		if promoted[own] {
			t.Errorf("declared value-receiver %s reported as promoted", own)
		}
	}
	for _, inherited := range []string{"MarshalSSZTo", "UnmarshalSSZ", "SizeSSZ", "HashTreeRoot"} {
		if !promoted[inherited] {
			t.Errorf("promoted %s not detected: %v", inherited, promoted)
		}
	}
}

// delegationMethodByName spells every delegation method name as a literal, so
// a name added to delegationMethodNames without a matching case would fall
// through to "not found" and silently stop being detected as promoted.
func TestDelegationMethodByNameCoversAllNames(t *testing.T) {
	typ := reflect.TypeOf(&valueReceiverOuter{})
	for _, name := range delegationMethodNames {
		want, wantOK := typ.MethodByName(name)
		got, gotOK := delegationMethodByName(typ, name)
		if gotOK != wantOK || got.Name != want.Name {
			t.Errorf("%s: delegationMethodByName = (%q, %v), MethodByName = (%q, %v)", name, got.Name, gotOK, want.Name, wantOK)
		}
	}
	if _, ok := delegationMethodByName(typ, "String"); ok {
		t.Error("a name outside delegationMethodNames was looked up")
	}
}

// plainIfaceEmbed carries a non-SSZ embedded interface next to a delegating
// embedded struct; the interface contributes no delegation surface and must
// not hide the promotion coming from the struct.
type plainIfaceEmbed struct {
	fmt.Stringer
	testFastsszMarshaler
	Label uint32
}

func TestPromotedDelegationEmbeddedPlainInterface(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{})

	promoted := cache.PromotedDelegationMethods(reflect.TypeOf(plainIfaceEmbed{}))
	if promoted == nil || !promoted["MarshalSSZTo"] {
		t.Fatalf("promotion from the embedded struct not detected: %v", promoted)
	}

	type onlyPlainIface struct {
		fmt.Stringer
		Label uint32
	}
	if got := cache.PromotedDelegationMethods(reflect.TypeOf(onlyPlainIface{})); got != nil {
		t.Errorf("expected no promoted methods for an embedded plain interface, got %v", got)
	}
}

// A bitlist may be backed by a slice of byte or of a named uint8 type (viewed
// as bytes, without the bulk flag); a pointer element has no byte view.
func TestBitlistElementTypes(t *testing.T) {
	type namedByte uint8
	type holder struct {
		Named   []namedByte `ssz-type:"bitlist" ssz-max:"16"`
		Pointer []*byte     `ssz-type:"bitlist" ssz-max:"16"`
		Plain   []byte      `ssz-type:"bitlist" ssz-max:"16"`
	}
	cache := NewTypeCache(&dummyDynamicSpecs{})
	holderType := reflect.TypeOf(holder{})
	hint := []SszTypeHint{{Type: SszBitlistType}}
	limit := []SszMaxSizeHint{{Size: 16}}

	f, _ := holderType.FieldByName("Pointer")
	if _, err := cache.GetTypeDescriptor(f.Type, nil, limit, hint); !errors.Is(err, sszutils.ErrTypeMismatch) {
		t.Errorf("Pointer: err = %v, want ErrTypeMismatch", err)
	}
	f, _ = holderType.FieldByName("Named")
	desc, err := cache.GetTypeDescriptor(f.Type, nil, limit, hint)
	if err != nil {
		t.Fatalf("Named: %v", err)
	}
	if desc.GoTypeFlags&GoTypeFlagIsByteArray != 0 {
		t.Error("Named: byte array flag set for a named uint8 element")
	}
	f, _ = holderType.FieldByName("Plain")
	desc, err = cache.GetTypeDescriptor(f.Type, nil, limit, hint)
	if err != nil {
		t.Fatalf("Plain: %v", err)
	}
	if desc.GoTypeFlags&GoTypeFlagIsByteArray == 0 {
		t.Error("Plain: byte array flag missing")
	}
}

// A schema handled through its methods (time.Time, big.Int) needs the same
// runtime type; every other pairing only needs matching kinds.
func TestViewOverMethodDrivenTypeNeedsSameRuntimeType(t *testing.T) {
	type opaque struct{ X uint64 }
	type when opaque
	cache := NewTypeCache(&dummyDynamicSpecs{})
	cache.ExtendedTypes = true

	timeType := reflect.TypeOf(time.Time{})
	bigIntType := reflect.TypeOf(big.Int{})
	for name, pair := range map[string][2]reflect.Type{
		"bare struct over time":     {reflect.TypeOf(opaque{}), timeType},
		"named struct over time":    {reflect.TypeOf(when{}), timeType},
		"bare struct over big.Int":  {reflect.TypeOf(opaque{}), bigIntType},
		"named struct over big.Int": {reflect.TypeOf(when{}), bigIntType},
	} {
		if _, err := cache.GetTypeDescriptorWithSchema(pair[0], pair[1], nil, nil, nil); !errors.Is(err, sszutils.ErrTypeMismatch) {
			t.Errorf("%s: err = %v, want ErrTypeMismatch", name, err)
		}
	}
	for name, typ := range map[string]reflect.Type{"time": timeType, "big.Int": bigIntType} {
		if _, err := cache.GetTypeDescriptorWithSchema(typ, typ, nil, nil, nil); err != nil {
			t.Errorf("%s over itself: %v", name, err)
		}
	}

	// The binding holds for a hinted bigint as well.
	hint := []SszTypeHint{{Type: SszBigIntType}}
	if _, err := cache.GetTypeDescriptorWithSchema(reflect.TypeOf(opaque{}), bigIntType, nil, nil, hint); !errors.Is(err, sszutils.ErrTypeMismatch) {
		t.Errorf("bare struct over hinted big.Int: err = %v, want ErrTypeMismatch", err)
	}
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(opaque{}), nil, nil, hint); !errors.Is(err, sszutils.ErrTypeMismatch) {
		t.Errorf("bare struct hinted as bigint: err = %v, want ErrTypeMismatch", err)
	}
	if _, err := cache.GetTypeDescriptor(bigIntType, nil, nil, hint); err != nil {
		t.Errorf("hinted big.Int: %v", err)
	}
}

// A fixed-width integer view pairs a runtime array or slice with a schema one:
// the element kinds must agree, an array must have the exact length on both
// sides, and the bulk flag follows the runtime element type.
func TestLargeUintViewPairs(t *testing.T) {
	type namedByte uint8
	type namedWord uint64
	cache := NewTypeCache(&dummyDynamicSpecs{})
	hint := []SszTypeHint{{Type: SszUint256Type}}

	accepted := map[string]struct {
		runtime, schema reflect.Type
		bulk            bool
	}{
		"bytes over bytes":             {reflect.TypeOf([32]byte{}), reflect.TypeOf([32]byte{}), true},
		"named bytes over bytes":       {reflect.TypeOf([32]namedByte{}), reflect.TypeOf([32]byte{}), false},
		"named byte slice over bytes":  {reflect.TypeOf([]namedByte{}), reflect.TypeOf([]byte{}), false},
		"words over words":             {reflect.TypeOf([4]uint64{}), reflect.TypeOf([4]uint64{}), false},
		"named words over words":       {reflect.TypeOf([4]namedWord{}), reflect.TypeOf([4]uint64{}), false},
		"named words over named words": {reflect.TypeOf([4]namedWord{}), reflect.TypeOf([4]namedWord{}), false},
	}
	for name, tc := range accepted {
		desc, err := cache.GetTypeDescriptorWithSchema(tc.runtime, tc.schema, nil, nil, hint)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := desc.GoTypeFlags&GoTypeFlagIsByteArray != 0; got != tc.bulk {
			t.Errorf("%s: bulk flag %v, want %v", name, got, tc.bulk)
		}
	}

	rejected := map[string][2]reflect.Type{
		"bools over words":       {reflect.TypeOf([1]bool{}), reflect.TypeOf([4]uint64{})},
		"bytes over words":       {reflect.TypeOf([32]byte{}), reflect.TypeOf([4]uint64{})},
		"short runtime array":    {reflect.TypeOf([3]uint64{}), reflect.TypeOf([4]uint64{})},
		"long runtime array":     {reflect.TypeOf([5]uint64{}), reflect.TypeOf([4]uint64{})},
		"short schema array":     {reflect.TypeOf([4]uint64{}), reflect.TypeOf([3]uint64{})},
		"uint32 elements":        {reflect.TypeOf([8]uint32{}), reflect.TypeOf([8]uint32{})},
		"named byte over uint64": {reflect.TypeOf([32]namedByte{}), reflect.TypeOf([4]uint64{})},
		"pointer byte elements":  {reflect.TypeOf([32]*byte{}), reflect.TypeOf([32]*byte{})},
		"pointer word elements":  {reflect.TypeOf([4]*uint64{}), reflect.TypeOf([4]*uint64{})},
	}
	for name, pair := range rejected {
		if _, err := cache.GetTypeDescriptorWithSchema(pair[0], pair[1], nil, nil, hint); !errors.Is(err, sszutils.ErrTypeMismatch) && !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("%s: err = %v, want a type or constraint error", name, err)
		}
	}
}

// ParseTags reads the plain fastssz `ssz` tag as ssz-type when no ssz-type is
// given, as the struct-field reader does. A tag carrying both names one type
// twice where they agree -- which is what joining a field tag with its type's
// annotation produces -- and no single type where they do not.
func TestParseTagsFastsszTag(t *testing.T) {
	typeHints, _, maxHints, err := ParseTags(`ssz:"bitlist" ssz-max:"16"`)
	if err != nil {
		t.Fatalf("ssz tag: %v", err)
	}
	if len(typeHints) != 1 || typeHints[0].Type != SszBitlistType || len(maxHints) != 1 || maxHints[0].Size != 16 {
		t.Fatalf("ssz tag: hints %+v / %+v", typeHints, maxHints)
	}

	for _, tag := range []string{
		`ssz:"bitlist" ssz-type:"bitlist"`,
		`ssz:"?,uint64" ssz-type:" ? , uint64 "`,
		`ssz:"auto" ssz-type:"?"`,
	} {
		hints, _, _, err := ParseTags(tag)
		if err != nil {
			t.Errorf("%s: %v", tag, err)
			continue
		}
		want, _, _, err := ParseTags(strings.ReplaceAll(tag, `ssz:`, `unused:`))
		if err != nil {
			t.Fatalf("%s: reference parse: %v", tag, err)
		}
		if !slices.Equal(hints, want) {
			t.Errorf("%s: hints %+v, want %+v", tag, hints, want)
		}
	}

	if _, _, _, err := ParseTags(`ssz:"bitlist" ssz-type:"bitvector"`); !errors.Is(err, sszutils.ErrInvalidTag) {
		t.Errorf("two different types: err = %v, want the tags refused", err)
	}

	// Either tag naming no type is refused for what it names, not for
	// disagreeing with the other.
	for _, tag := range []string{
		`ssz:"bitlist" ssz-type:"nonsense"`,
		`ssz:"nonsense" ssz-type:"bitlist"`,
	} {
		if _, _, _, err := ParseTags(tag); !errors.Is(err, sszutils.ErrInvalidTag) {
			t.Errorf("%s: err = %v, want the tag refused", tag, err)
		}
	}
}

// testBadCarrierUnion names a valid variant descriptor from a carrier the union
// operations cannot read: nothing holds the data beside the selector.
type testBadCarrierUnion struct {
	Variant uint8
}

func (u *testBadCarrierUnion) GetDescriptorType() reflect.Type {
	return reflect.TypeOf(testUnionDescriptor{})
}

// Both union builders read the selector and the data by field position, so both
// refuse a carrier that does not hold them, whichever tag forced the type.
func TestTypeCacheRefusesUnionCarrierOnBothBuilders(t *testing.T) {
	for _, hint := range []SszTypeHint{{Type: SszCompatibleUnionType}, {Type: SszUnionType}} {
		cache := NewTypeCache(&dummyDynamicSpecs{})
		_, err := cache.GetTypeDescriptor(reflect.TypeOf(testBadCarrierUnion{}), nil, nil, []SszTypeHint{hint})
		if !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("%v: err = %v, want the carrier refused", hint.Type, err)
		}
	}
}

// A reference that declares a different SSZ type than the annotation is an
// override, per dimension.
func TestSameSszTypes(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b []SszTypeHint
		want bool
	}{
		{"both empty", nil, nil, true},
		{"same", []SszTypeHint{{Type: SszUint64Type}}, []SszTypeHint{{Type: SszUint64Type}}, true},
		{"different length", []SszTypeHint{{Type: SszUint64Type}}, nil, false},
		{"different type", []SszTypeHint{{Type: SszUint64Type}}, []SszTypeHint{{Type: SszUint32Type}}, false},
		{"different in the second dimension",
			[]SszTypeHint{{Type: SszListType}, {Type: SszUint64Type}},
			[]SszTypeHint{{Type: SszListType}, {Type: SszUint32Type}}, false},
	} {
		if got := SameSszTypes(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: SameSszTypes = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// badAnnotatedType carries an annotation that states a valid ssz-static and an
// SSZ type the tag parser rejects.
type badAnnotatedType struct{ A uint64 }

var _ = sszutils.Annotate[badAnnotatedType](`ssz-static:"true" ssz-type:"bogus"`)

// Deciding whether a reference overrides the type's own annotation reads that
// annotation, so an unparsable one is refused there too.
func TestTypeCache_OverrideCheckRefusesBadAnnotation(t *testing.T) {
	type holder struct {
		F badAnnotatedType `ssz-type:"container"`
	}
	_, err := NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("err = %v, want the annotation refused", err)
	}
}

// flagProbe carries the fastssz method set and one size and one limit that a
// spec may resolve away from the static tags.
type flagProbe struct {
	Data  []byte   `ssz-size:"8" dynssz-size:"FLAG_SIZE"`
	Items []uint64 `ssz-max:"4" dynssz-max:"FLAG_MAX"`
}

func (*flagProbe) MarshalSSZ() ([]byte, error)           { return nil, nil }
func (*flagProbe) MarshalSSZTo(b []byte) ([]byte, error) { return b, nil }
func (*flagProbe) SizeSSZ() int                          { return 0 }
func (*flagProbe) UnmarshalSSZ([]byte) error             { return nil }
func (*flagProbe) HashTreeRoot() ([32]byte, error)       { return [32]byte{}, nil }

// flagNoFallback names its limit through the spec alone.
type flagNoFallback struct {
	Items []uint64 `dynssz-max:"FLAG_MAX"`
}

type flagAnnList []uint64

type flagAnnVec []byte

type flagAnnMaxOnly []uint64

var (
	_ = sszutils.Annotate[flagAnnList](`ssz-max:"4" dynssz-max:"FLAG_ANN_MAX"`)
	_ = sszutils.Annotate[flagAnnVec](`ssz-size:"8" dynssz-size:"FLAG_ANN_SIZE"`)
	_ = sszutils.Annotate[flagAnnMaxOnly](`dynssz-max:"FLAG_ANN_MAX"`)
)

// flagRecHead owns the spec-dependent limit of a recursive pair; flagRecTail is
// built inside the head's build and only learns the limit from the fixup pass.
type flagRecHead struct {
	Items []uint64      `ssz-max:"4" dynssz-max:"FLAG_MAX"`
	Next  []flagRecTail `ssz-max:"2"`
}

type flagRecTail struct {
	Back []flagRecHead `ssz-max:"2"`
}

func (*flagRecTail) UnmarshalSSZ([]byte) error { return nil }

const flagFastssz = SszCompatFlagFastsszSurface | SszCompatFlagFastsszHashRoot

// A resolved spec value only makes a type dynamic when it differs from the
// static tag a fastssz method baked in, and then no fastssz method may answer
// for the type on any operation.
func TestDynamicFlagsFollowResolvedValues(t *testing.T) {
	tests := []struct {
		name          string
		specs         map[string]uint64
		wantDynamic   SszTypeFlag
		wantDelegated bool
	}{
		{"equal", map[string]uint64{"FLAG_SIZE": 8, "FLAG_MAX": 4}, 0, true},
		{"size differs", map[string]uint64{"FLAG_SIZE": 16, "FLAG_MAX": 4}, SszTypeFlagHasDynamicSize, false},
		{"max below static", map[string]uint64{"FLAG_SIZE": 8, "FLAG_MAX": 2}, SszTypeFlagHasDynamicMax, false},
		{"max above static", map[string]uint64{"FLAG_SIZE": 8, "FLAG_MAX": 8}, SszTypeFlagHasDynamicMax, false},
		{"unresolved", map[string]uint64{}, 0, true},
	}

	const dynamic = SszTypeFlagHasDynamicSize | SszTypeFlagHasDynamicMax

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := NewTypeCache(&dummyDynamicSpecs{specValues: tt.specs})
			desc, err := cache.GetTypeDescriptor(reflect.TypeOf(flagProbe{}), nil, nil, nil)
			if err != nil {
				t.Fatalf("descriptor: %v", err)
			}
			if got := desc.SszTypeFlags & dynamic; got != tt.wantDynamic {
				t.Fatalf("dynamic flags = %b, want %b", got, tt.wantDynamic)
			}
			if got := desc.SszTypeFlags & (SszTypeFlagHasSizeExpr | SszTypeFlagHasMaxExpr); got != SszTypeFlagHasSizeExpr|SszTypeFlagHasMaxExpr {
				t.Fatalf("expression flags = %b, want both", got)
			}
			if delegated := desc.SszCompatFlags&flagFastssz == flagFastssz; delegated != tt.wantDelegated {
				t.Fatalf("fastssz compat flags = %b, delegated %v, want %v", desc.SszCompatFlags, delegated, tt.wantDelegated)
			}
			if !tt.wantDelegated && desc.SszCompatFlags&flagFastssz != 0 {
				t.Fatalf("fastssz compat flags = %b, want none", desc.SszCompatFlags)
			}
		})
	}
}

// A limit or size the spec supplies without a static tag has nothing to agree
// with, so it is dynamic whenever it resolves.
func TestDynamicFlagsWithoutFallback(t *testing.T) {
	cache := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"FLAG_MAX": 4, "FLAG_ANN_MAX": 4}})

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(flagNoFallback{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("field descriptor: %v", err)
	}
	if desc.SszTypeFlags&SszTypeFlagHasDynamicMax == 0 {
		t.Fatal("field: expected HasDynamicMax for a limit with no static fallback")
	}

	desc, err = cache.GetTypeDescriptor(reflect.TypeOf(flagAnnMaxOnly{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("annotation descriptor: %v", err)
	}
	if desc.SszTypeFlags&SszTypeFlagHasDynamicMax == 0 {
		t.Fatal("annotation: expected HasDynamicMax for a limit with no static fallback")
	}
}

// Annotations resolve by the same rule as field tags.
func TestDynamicFlagsFromAnnotations(t *testing.T) {
	tests := []struct {
		name  string
		typ   reflect.Type
		specs map[string]uint64
		flag  SszTypeFlag
		want  bool
	}{
		{"max equal", reflect.TypeOf(flagAnnList{}), map[string]uint64{"FLAG_ANN_MAX": 4}, SszTypeFlagHasDynamicMax, false},
		{"max differs", reflect.TypeOf(flagAnnList{}), map[string]uint64{"FLAG_ANN_MAX": 6}, SszTypeFlagHasDynamicMax, true},
		{"size equal", reflect.TypeOf(flagAnnVec{}), map[string]uint64{"FLAG_ANN_SIZE": 8}, SszTypeFlagHasDynamicSize, false},
		{"size differs", reflect.TypeOf(flagAnnVec{}), map[string]uint64{"FLAG_ANN_SIZE": 12}, SszTypeFlagHasDynamicSize, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := NewTypeCache(&dummyDynamicSpecs{specValues: tt.specs})
			desc, err := cache.GetTypeDescriptor(tt.typ, nil, nil, nil)
			if err != nil {
				t.Fatalf("descriptor: %v", err)
			}
			if got := desc.SszTypeFlags&tt.flag != 0; got != tt.want {
				t.Fatalf("flag set = %v, want %v (flags %b)", got, tt.want, desc.SszTypeFlags)
			}
		})
	}
}

// A cycle member that completes before the head learns the head's dynamic
// limit from the fixup pass, and loses its fastssz methods with it.
func TestDynamicFlagsRaisedByRecursionFixup(t *testing.T) {
	tests := []struct {
		name          string
		max           uint64
		wantDelegated bool
	}{
		{"equal", 4, true},
		{"differs", 2, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"FLAG_MAX": tt.max}})
			head, err := cache.GetTypeDescriptor(reflect.TypeOf(flagRecHead{}), nil, nil, nil)
			if err != nil {
				t.Fatalf("descriptor: %v", err)
			}
			tail := head.ContainerDesc.Fields[1].Type.ElemDesc
			if tail == nil || tail.Type != reflect.TypeOf(flagRecTail{}) {
				t.Fatalf("tail descriptor not reached: %+v", tail)
			}
			if got := tail.SszTypeFlags&SszTypeFlagHasDynamicMax != 0; got == tt.wantDelegated {
				t.Fatalf("tail HasDynamicMax = %v, want %v", got, !tt.wantDelegated)
			}
			if got := tail.SszCompatFlags&SszCompatFlagFastsszUnmarshaler != 0; got != tt.wantDelegated {
				t.Fatalf("tail fastssz unmarshaler flag = %v, want %v", got, tt.wantDelegated)
			}
		})
	}
}

type flagAnnDelegate []uint64

var _ = sszutils.Annotate[flagAnnDelegate](`ssz-max:"4"`)

func (*flagAnnDelegate) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type flagAnnTypedDelegate []uint64

var _ = sszutils.Annotate[flagAnnTypedDelegate](`ssz-type:"list" ssz-max:"4"`)

func (*flagAnnTypedDelegate) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type flagAnnContainer struct{ A uint64 }

var _ = sszutils.Annotate[flagAnnContainer](`ssz-type:"container"`)

func (*flagAnnContainer) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type flagPlainContainer struct{ A uint64 }

func (*flagPlainContainer) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

// A field that carries no tag, repeats its type's annotation, or names the
// SSZ type the type resolves to on its own keeps the type's delegation flags;
// a field that changes the declared shape drops them.
func TestFieldTagRepeatingAnnotationKeepsDelegation(t *testing.T) {
	type noTag struct {
		L flagAnnDelegate
	}
	type ctrNoTag struct {
		C flagAnnContainer
	}
	type ctrSameHint struct {
		C flagAnnContainer `ssz-type:"container"`
	}
	type ctrOtherHint struct {
		C flagAnnContainer `ssz-type:"progressive-container"`
	}
	type plainCtrOtherHint struct {
		C flagPlainContainer `ssz-type:"progressive-container"`
	}
	type sameTag struct {
		L flagAnnDelegate `ssz-max:"4"`
	}
	type otherTag struct {
		L flagAnnDelegate `ssz-max:"8"`
	}
	type typeHintOnly struct {
		L flagAnnDelegate `ssz-type:"list"`
	}
	type aliasHintOnly struct {
		L flagAnnDelegate `ssz:"list"`
	}
	type aliasOfTyped struct {
		L flagAnnTypedDelegate `ssz:"list"`
	}
	type aliasOfTypedOther struct {
		L flagAnnTypedDelegate `ssz:"list" ssz-max:"8"`
	}
	type indexOnly struct {
		X uint32          `ssz-index:"0"`
		L flagAnnDelegate `ssz-index:"1"`
	}

	tests := []struct {
		name      string
		holder    any
		field     int
		delegated bool
		limit     uint64
	}{
		{"no tag", noTag{}, 0, true, 4},
		{"same tag", sameTag{}, 0, true, 4},
		{"other tag", otherTag{}, 0, false, 8},
		{"type hint naming the type's own shape", typeHintOnly{}, 0, true, 4},
		{"ssz alias naming the type's own shape", aliasHintOnly{}, 0, true, 4},
		{"ssz alias naming the annotation's type", aliasOfTyped{}, 0, true, 4},
		{"ssz alias with another limit", aliasOfTypedOther{}, 0, false, 8},
		{"field-only ssz-index", indexOnly{}, 1, true, 4},
		{"container annotated by type only, no tag", ctrNoTag{}, 0, true, 0},
		{"container annotated by type only, same hint", ctrSameHint{}, 0, true, 0},
		{"container annotated by type only, other hint", ctrOtherHint{}, 0, false, 0},
		{"unannotated container, other hint", plainCtrOtherHint{}, 0, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desc, err := NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(tt.holder), nil, nil, nil)
			if err != nil {
				t.Fatalf("descriptor: %v", err)
			}
			field := desc.ContainerDesc.Fields[tt.field].Type
			if got := field.SszCompatFlags&SszCompatFlagDynamicHashRoot != 0; got != tt.delegated {
				t.Fatalf("delegated = %v, want %v (compat flags %b)", got, tt.delegated, field.SszCompatFlags)
			}
			if field.Limit != tt.limit {
				t.Fatalf("limit = %d, want %d", field.Limit, tt.limit)
			}
		})
	}
}

type widthCustom struct{ V uint32 }

func (*widthCustom) SizeSSZDyn(sszutils.DynamicSpecs) int                                 { return 4 }
func (*widthCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error)      { return b, nil }
func (*widthCustom) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error                  { return nil }
func (*widthCustom) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error { return nil }

type annStaticCustom struct{ V uint32 }

func (*annStaticCustom) SizeSSZDyn(sszutils.DynamicSpecs) int { return 4 }
func (*annStaticCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) {
	return b, nil
}
func (*annStaticCustom) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*annStaticCustom) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

var _ = sszutils.Annotate[annStaticCustom](`ssz-type:"custom" ssz-static:"true"`)

// A descriptor built for code generation takes a custom type's static width
// from a literal ssz-size or, for a spec-driven width, from the type's
// spec-aware sizer at run time; a width only this process could read is
// refused. The same references resolve for this process.
func TestCustomWidthForGeneration(t *testing.T) {
	type exprWidth struct {
		C widthCustom `ssz-type:"custom" ssz-size:"4" dynssz-size:"W"`
	}
	type staticOnlyExprWidth struct {
		C staticOnlyCustom `ssz-type:"custom" ssz-size:"4" dynssz-size:"W"`
	}
	type annStatic struct {
		C annStaticCustom
	}
	specs := &dummyDynamicSpecs{specValues: map[string]uint64{"W": 4}}

	forGeneration := NewTypeCache(specs)
	forGeneration.DisableSpecResolution()
	desc, err := forGeneration.GetTypeDescriptor(reflect.TypeOf(exprWidth{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("generation, width from an expression with a spec-aware sizer: %v", err)
	}
	if field := desc.ContainerDesc.Fields[0].Type; field.Size != 4 || field.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagHasSizeExpr) != SszTypeFlagHasSizeExpr {
		t.Fatalf("generation, width from an expression: field = %+v, want the literal kept as the static fallback, sized at run time", field)
	}
	if _, refused := forGeneration.GetTypeDescriptor(reflect.TypeOf(staticOnlyExprWidth{}), nil, nil, nil); refused == nil || !strings.Contains(refused.Error(), "no spec-aware sizer") {
		t.Fatalf("generation, width from an expression without a spec-aware sizer: err = %v, want the refusal", refused)
	}
	desc, err = forGeneration.GetTypeDescriptor(reflect.TypeOf(annStatic{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("generation, static by annotation without a width: %v", err)
	}
	if field := desc.ContainerDesc.Fields[0].Type; field.Size != 0 || field.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagHasSizeExpr|SszTypeFlagSizerWidth) != SszTypeFlagHasSizeExpr|SszTypeFlagSizerWidth {
		t.Fatalf("generation, static by annotation without a width: field = %+v, want a static value sized from the sizer at run time", field)
	}

	forProcess := NewTypeCache(specs)
	for _, tt := range []struct {
		typ   reflect.Type
		flags SszTypeFlag
	}{
		{reflect.TypeOf(exprWidth{}), SszTypeFlagHasSizeExpr},
		{reflect.TypeOf(annStatic{}), SszTypeFlagSizerWidth},
	} {
		desc, err := forProcess.GetTypeDescriptor(tt.typ, nil, nil, nil)
		if err != nil {
			t.Fatalf("process, %v: %v", tt.typ, err)
		}
		if field := desc.ContainerDesc.Fields[0].Type; field.Size != 4 || field.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagHasSizeExpr|SszTypeFlagSizerWidth) != tt.flags {
			t.Fatalf("process, %v: field = %+v, want a static 4-byte custom with flags %b", tt.typ, field, tt.flags)
		}
	}
}

type staticOnlyCustom struct{ Items []uint64 }

func (*staticOnlyCustom) SizeSSZ() int                          { return 0 }
func (*staticOnlyCustom) MarshalSSZTo(b []byte) ([]byte, error) { return b, nil }
func (*staticOnlyCustom) UnmarshalSSZ([]byte) error             { return nil }
func (*staticOnlyCustom) HashTreeRoot() ([32]byte, error)       { return [32]byte{}, nil }

// A custom type with static methods only is refused when a resolved spec value
// differs from what those methods baked in, and the refusal says so.
func TestStaticOnlyCustomRefusedForDifferingValue(t *testing.T) {
	type holder struct {
		C staticOnlyCustom `ssz-type:"custom" ssz-max:"4" dynssz-max:"M"`
	}

	cache := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"M": 4}})
	if _, err := cache.GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil); err != nil {
		t.Fatalf("equal limit: %v", err)
	}

	cache = NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"M": 8}})
	_, err := cache.GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "static methods") {
		t.Fatalf("differing limit: err = %v, want the static-methods refusal", err)
	}
}

type partialStaticCustom struct{ V uint32 }

func (*partialStaticCustom) SizeSSZDyn(sszutils.DynamicSpecs) int { return 4 }
func (*partialStaticCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) {
	return b, nil
}
func (*partialStaticCustom) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*partialStaticCustom) HashTreeRoot() ([32]byte, error)                     { return [32]byte{}, nil }

var _ = sszutils.Annotate[partialStaticCustom](`ssz-type:"custom" ssz-static:"true"`)

// A custom type that is static by annotation but does not delegate every
// operation through its spec-aware methods is described in full; built for
// generation its width is read from the sizer at run time, and for this
// process the sizer answers at build.
func TestPartialSurfaceCustomWidthForGeneration(t *testing.T) {
	type holder struct {
		C partialStaticCustom
	}

	forGeneration := NewTypeCache(&dummyDynamicSpecs{})
	forGeneration.DisableSpecResolution()
	desc, err := forGeneration.GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("generation: %v", err)
	}
	if field := desc.ContainerDesc.Fields[0].Type; field.Size != 0 || field.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagHasSizeExpr|SszTypeFlagSizerWidth) != SszTypeFlagHasSizeExpr|SszTypeFlagSizerWidth {
		t.Fatalf("generation: field = %+v, want a static value sized from the sizer at run time", field)
	}

	desc, err = NewTypeCache(&dummyDynamicSpecs{}).GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if field := desc.ContainerDesc.Fields[0].Type; field.Size != 4 || field.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagHasSizeExpr|SszTypeFlagSizerWidth) != SszTypeFlagSizerWidth {
		t.Fatalf("process: field = %+v, want a static 4-byte custom that never packs", field)
	}
}

// Built for generation, a type generated in the same run and referenced as
// custom is static or dynamic as its own descriptor is, and a static one is
// sized from the sizer at run time, as the go/types parser describes it.
func TestSameRunCustomForGeneration(t *testing.T) {
	type staticInner struct{ A uint64 }
	type dynamicInner struct {
		L []byte `ssz-max:"4"`
	}
	type exprInner struct {
		V []byte `ssz-size:"8" dynssz-size:"W"`
	}
	type holder struct {
		S staticInner  `ssz-type:"custom"`
		D dynamicInner `ssz-type:"custom"`
		E exprInner    `ssz-type:"custom"`
		G staticInner  `ssz-type:"custom" ssz-size:"8" dynssz-size:"W"`
	}

	cache := NewTypeCache(&dummyDynamicSpecs{})
	cache.DisableSpecResolution()
	generated := SszCompatFlagDynamicMarshaler | SszCompatFlagDynamicUnmarshaler | SszCompatFlagDynamicSizer | SszCompatFlagDynamicHashRoot
	cache.CompatFlags = map[string]SszCompatFlag{}
	for _, typ := range []reflect.Type{reflect.TypeOf(staticInner{}), reflect.TypeOf(dynamicInner{}), reflect.TypeOf(exprInner{})} {
		cache.CompatFlags[typ.PkgPath()+"."+typ.Name()] = generated
	}

	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	fields := desc.ContainerDesc.Fields
	sizerWidth := SszTypeFlagHasSizeExpr | SszTypeFlagSizerWidth
	if f := fields[0].Type; f.Size != 8 || f.SszTypeFlags&(SszTypeFlagIsDynamic|sizerWidth) != sizerWidth {
		t.Fatalf("static same-run type: %+v, want its own 8 bytes as the fallback, sized from the sizer at run time", f)
	}
	if f := fields[1].Type; f.SszTypeFlags&SszTypeFlagIsDynamic == 0 {
		t.Fatalf("dynamic same-run type: %+v, want a dynamic custom", f)
	}
	if f := fields[2].Type; f.Size != 8 || f.SszTypeFlags&(SszTypeFlagIsDynamic|sizerWidth) != sizerWidth {
		t.Fatalf("same-run type with a spec-sized field: %+v, want its own fallback, sized from the sizer at run time", f)
	}
	if f := fields[3].Type; f.Size != 8 || f.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagHasSizeExpr) != SszTypeFlagHasSizeExpr {
		t.Fatalf("same-run type with a width expression on the reference: %+v, want the literal kept with the size expression flag", f)
	}
}

// Built for a static build, a custom width named by an expression with no
// literal beside it is refused; a same-run type whose own descriptor cannot
// be built passes that refusal on.
func TestCustomWidthForStaticBuild(t *testing.T) {
	type exprOnly struct {
		C widthCustom `ssz-type:"custom" dynssz-size:"W"`
	}
	type brokenInner struct{ S int64 }
	type holder struct {
		B brokenInner `ssz-type:"custom"`
	}

	static := NewTypeCache(&dummyDynamicSpecs{})
	static.DisableSpecResolution()
	static.NoDelegation = true
	if _, err := static.GetTypeDescriptor(reflect.TypeOf(exprOnly{}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "no static width") {
		t.Fatalf("static build, width from an expression alone: err = %v, want the refusal", err)
	}

	forGeneration := NewTypeCache(&dummyDynamicSpecs{})
	forGeneration.DisableSpecResolution()
	inner := reflect.TypeOf(brokenInner{})
	forGeneration.CompatFlags = map[string]SszCompatFlag{inner.PkgPath() + "." + inner.Name(): SszCompatFlagDynamicMarshaler | SszCompatFlagDynamicUnmarshaler | SszCompatFlagDynamicSizer | SszCompatFlagDynamicHashRoot}
	if _, err := forGeneration.GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "signed integers") {
		t.Fatalf("same-run type that cannot be described: err = %v, want its own refusal", err)
	}
}

// For this process, a custom width named only by an expression takes the
// value the specs supply. A value nobody supplied leaves the type's sizer as
// the width, which is what generated code frames the value with, rather than
// offsets the sizer never writes.
func TestCustomWidthExpressionOnlyForProcess(t *testing.T) {
	type exprOnly struct {
		C widthCustom `ssz-type:"custom" dynssz-size:"W"`
	}
	type exprOnlyList struct {
		L []widthCustom `ssz-type:"?,custom" dynssz-size:"?,W" ssz-max:"4"`
	}

	defined := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"W": 4}})
	desc, err := defined.GetTypeDescriptor(reflect.TypeOf(exprOnly{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("process, width from a defined expression: %v", err)
	}
	if field := desc.ContainerDesc.Fields[0].Type; field.Size != 4 || field.SszTypeFlags&SszTypeFlagIsDynamic != 0 {
		t.Fatalf("process, width from a defined expression: field = %+v, want a static 4-byte custom", field)
	}

	undefined := NewTypeCache(&dummyDynamicSpecs{})
	desc, err = undefined.GetTypeDescriptor(reflect.TypeOf(exprOnly{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("process, width from an undefined expression: %v", err)
	}
	if field := desc.ContainerDesc.Fields[0].Type; field.Size != 4 || field.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagSizerWidth) != SszTypeFlagSizerWidth {
		t.Fatalf("process, width from an undefined expression: field = %+v, want a static custom sized from the sizer", field)
	}
	desc, err = undefined.GetTypeDescriptor(reflect.TypeOf(exprOnlyList{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("process, list element width from an undefined expression: %v", err)
	}
	if elem := desc.ContainerDesc.Fields[0].Type.ElemDesc; elem.Size != 4 || elem.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagSizerWidth) != SszTypeFlagSizerWidth {
		t.Fatalf("process, list element width from an undefined expression: elem = %+v, want a static custom sized from the sizer", elem)
	}
}

// annExprCustom names its width by an expression on its own annotation.
type annExprCustom struct{ V uint32 }

var _ = sszutils.Annotate[annExprCustom](`ssz-type:"custom" dynssz-size:"W"`)

func (*annExprCustom) SizeSSZDyn(sszutils.DynamicSpecs) int                            { return 4 }
func (*annExprCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) { return b, nil }
func (*annExprCustom) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error             { return nil }
func (*annExprCustom) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

// annExprCustomList names its elements' width the same way, one dimension in.
type annExprCustomList []annExprCustom

var _ = sszutils.Annotate[annExprCustomList](`ssz-type:"?,custom" dynssz-size:"?,W" ssz-max:"4"`)

// A custom width named only by an expression on the type's own annotation is
// sized like the same width on a field tag: by the value the specs supply,
// or by the type's sizer when nobody supplied one.
func TestCustomWidthExpressionOnlyByAnnotation(t *testing.T) {
	type holder struct {
		V annExprCustom
		L annExprCustomList
	}

	for _, tt := range []struct {
		name  string
		specs map[string]uint64
		flags SszTypeFlag
	}{
		{"defined", map[string]uint64{"W": 4}, 0},
		{"undefined", nil, SszTypeFlagSizerWidth},
	} {
		desc, err := NewTypeCache(&dummyDynamicSpecs{specValues: tt.specs}).GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if field := desc.ContainerDesc.Fields[0].Type; field.Size != 4 || field.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagSizerWidth) != tt.flags {
			t.Fatalf("%s: field = %+v, want a static 4-byte custom with flags %b", tt.name, field, tt.flags)
		}
		if elem := desc.ContainerDesc.Fields[1].Type.ElemDesc; elem.Size != 4 || elem.SszTypeFlags&(SszTypeFlagIsDynamic|SszTypeFlagSizerWidth) != tt.flags {
			t.Fatalf("%s: list element = %+v, want a static 4-byte custom with flags %b", tt.name, elem, tt.flags)
		}
	}

	// A value that resolves to zero names no width, on the annotation as on a
	// field tag.
	zero := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"W": 0}})
	if _, err := zero.GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "resolved to 0 with no positive static fallback") {
		t.Fatalf("resolved to zero: err = %v, want the refusal", err)
	}
}

// hintedWords has fastssz-style methods and no annotation; it resolves to a
// vector on its own.
type hintedWords [4]uint64

func (w *hintedWords) MarshalSSZ() ([]byte, error) {
	buf := make([]byte, 0, 32)
	for _, v := range w {
		buf = binary.LittleEndian.AppendUint64(buf, v)
	}
	return buf, nil
}

func (w *hintedWords) UnmarshalSSZ(buf []byte) error {
	if len(buf) != 32 {
		return sszutils.ErrUnexpectedEOF
	}
	for i := range w {
		w[i] = binary.LittleEndian.Uint64(buf[i*8:])
	}
	return nil
}

func (w *hintedWords) HashTreeRoot() ([32]byte, error) {
	var root [32]byte
	buf, _ := w.MarshalSSZ()
	copy(root[:], buf)
	return root, nil
}

// hintedGrid and hintedTxs carry the same methods over nested collections.
type hintedGrid [2][4]uint64

func (g *hintedGrid) MarshalSSZ() ([]byte, error)     { return nil, nil }
func (g *hintedGrid) UnmarshalSSZ([]byte) error       { return nil }
func (g *hintedGrid) HashTreeRoot() ([32]byte, error) { return [32]byte{}, nil }

type hintedTxs [][]byte

func (x *hintedTxs) MarshalSSZ() ([]byte, error)     { return nil, nil }
func (x *hintedTxs) UnmarshalSSZ([]byte) error       { return nil }
func (x *hintedTxs) HashTreeRoot() ([32]byte, error) { return [32]byte{}, nil }

// A field type hint overrides a type's own methods only when, in some
// dimension, it names an SSZ type other than the one the type or its element
// type resolves to on its own.
func TestTypeHintOverridesOnlyAnotherType(t *testing.T) {
	type holder struct {
		Plain    hintedWords
		Same     hintedWords `ssz-type:"vector"`
		Other    hintedWords `ssz-type:"uint256"`
		Open     hintedWords `ssz-type:"?"`
		GridSame hintedGrid  `ssz-type:"vector,vector"`
		GridElem hintedGrid  `ssz-type:"vector,uint256"`
		GridOpen hintedGrid  `ssz-type:"?,uint256"`
		TxsSame  hintedTxs   `ssz-type:"list" ssz-max:"4,8"`
		TxsDeep  hintedTxs   `ssz-type:"list,bitlist" ssz-max:"4,8"`
		When     time.Time   `ssz-type:"uint64"`
	}
	desc, err := NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	const surface = SszCompatFlagFastsszValueMarshaler | SszCompatFlagFastsszUnmarshaler | SszCompatFlagFastsszHashRoot
	kept := map[string]bool{"Plain": true, "Same": true, "Open": true, "GridSame": true}
	for _, field := range desc.ContainerDesc.Fields {
		if field.Name == "When" {
			if field.Type.SszType != SszUint64Type || field.Type.GoTypeFlags&GoTypeFlagIsTime == 0 {
				t.Errorf("When: SSZ type %v, time flag %v, want a uint64 time", field.Type.SszType, field.Type.GoTypeFlags&GoTypeFlagIsTime != 0)
			}
			continue
		}
		if strings.HasPrefix(field.Name, "Txs") {
			// A limit on the field drops the methods whatever the type hint says.
			if got := field.Type.SszCompatFlags & surface; got != 0 {
				t.Errorf("%s: flags %b, want the methods dropped under a limit", field.Name, got)
			}
			continue
		}
		got := field.Type.SszCompatFlags & surface
		if kept[field.Name] && got != surface {
			t.Errorf("%s: flags %b, want the methods kept", field.Name, got)
		}
		if !kept[field.Name] && got != 0 {
			t.Errorf("%s: flags %b, want the methods dropped for a different SSZ type", field.Name, got)
		}
	}
	if desc.ContainerDesc.Fields[5].Type.ElemDesc.SszType != SszUint256Type || desc.ContainerDesc.Fields[6].Type.ElemDesc.SszType != SszUint256Type {
		t.Errorf("GridElem/GridOpen elements are %v/%v, want uint256", desc.ContainerDesc.Fields[5].Type.ElemDesc.SszType, desc.ContainerDesc.Fields[6].Type.ElemDesc.SszType)
	}
}

// hintedElem and hintedBits declare their SSZ shape through annotations; the
// outer types carry the methods.
type hintedElem []uint64

var _ = sszutils.Annotate[hintedElem](`ssz-size:"4"`)

type hintedBits []byte

var _ = sszutils.Annotate[hintedBits](`ssz-type:"bitlist" ssz-max:"64"`)

type hintedOuter [2]hintedElem

func (o *hintedOuter) MarshalSSZ() ([]byte, error)     { return nil, nil }
func (o *hintedOuter) UnmarshalSSZ([]byte) error       { return nil }
func (o *hintedOuter) HashTreeRoot() ([32]byte, error) { return [32]byte{}, nil }

// hintedOuterAnn declares its element dimension as a list, which takes the
// place of hintedElem's own vector declaration below it.
type hintedOuterAnn [2]hintedElem

var _ = sszutils.Annotate[hintedOuterAnn](`ssz-type:"vector,list"`)

func (o *hintedOuterAnn) MarshalSSZ() ([]byte, error)     { return nil, nil }
func (o *hintedOuterAnn) UnmarshalSSZ([]byte) error       { return nil }
func (o *hintedOuterAnn) HashTreeRoot() ([32]byte, error) { return [32]byte{}, nil }

// hintedLimited declares its limit through its annotation; a field repeating
// its type keeps the methods, the annotation's limit joined in.
type hintedLimited []hintedWords

var _ = sszutils.Annotate[hintedLimited](`ssz-max:"4"`)

func (l *hintedLimited) MarshalSSZ() ([]byte, error)     { return nil, nil }
func (l *hintedLimited) UnmarshalSSZ([]byte) error       { return nil }
func (l *hintedLimited) HashTreeRoot() ([32]byte, error) { return [32]byte{}, nil }

// hintedMiddle limits its element dimension, which keeps hintedBits' own
// bitlist declaration from taking over below it; hintedDeep carries the
// methods.
type hintedMiddle [2]hintedBits

var _ = sszutils.Annotate[hintedMiddle](`ssz-type:"vector,?" ssz-max:"?,4"`)

type hintedDeep [2]hintedMiddle

func (d *hintedDeep) MarshalSSZ() ([]byte, error)     { return nil, nil }
func (d *hintedDeep) UnmarshalSSZ([]byte) error       { return nil }
func (d *hintedDeep) HashTreeRoot() ([32]byte, error) { return [32]byte{}, nil }

type hintedBitsOuter [2]hintedBits

func (o *hintedBitsOuter) MarshalSSZ() ([]byte, error)     { return nil, nil }
func (o *hintedBitsOuter) UnmarshalSSZ([]byte) error       { return nil }
func (o *hintedBitsOuter) HashTreeRoot() ([32]byte, error) { return [32]byte{}, nil }

// Without a limit on the field, a deeper hint alone decides: naming the
// element's own type, which its annotation declares when it has one, keeps
// the methods; naming another drops them.
func TestTypeHintDeeperDimensionOverrides(t *testing.T) {
	type holder struct {
		Same      hintedTxs       `ssz-type:"list"`
		Deep      hintedTxs       `ssz-type:"list,bitlist"`
		OuterSame hintedOuter     `ssz-type:"vector,vector"`
		OuterOpen hintedOuter     `ssz-type:"vector,?"`
		OuterList hintedOuter     `ssz-type:"vector,list"`
		BitsSame  hintedBitsOuter `ssz-type:"vector,bitlist"`
		BitsList  hintedBitsOuter `ssz-type:"vector,list"`
		AnnVector hintedOuterAnn  `ssz-type:"vector,vector"`
		AnnList   hintedOuterAnn  `ssz-type:"vector,list"`
		AnnOpen   hintedOuterAnn  `ssz-type:"vector,?"`
		LimSame   hintedLimited   `ssz-type:"list"`
		LimDeep   hintedLimited   `ssz-type:"list,vector"`
		LimOther  hintedLimited   `ssz-type:"list,uint256"`
		LimMax    hintedLimited   `ssz-type:"list" ssz-max:"8"`
		DeepList  hintedDeep      `ssz-type:"vector,vector,list"`
		DeepOpen  hintedDeep      `ssz-type:"vector,vector,?"`
		DeepBits  hintedDeep      `ssz-type:"vector,vector,bitlist"`
	}
	desc, err := NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(holder{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	const surface = SszCompatFlagFastsszValueMarshaler | SszCompatFlagFastsszUnmarshaler | SszCompatFlagFastsszHashRoot
	kept := map[string]bool{"Same": true, "OuterSame": true, "OuterOpen": true, "BitsSame": true, "AnnList": true, "AnnOpen": true, "LimSame": true, "LimDeep": true, "DeepList": true, "DeepOpen": true}
	for _, field := range desc.ContainerDesc.Fields {
		got := field.Type.SszCompatFlags & surface
		if kept[field.Name] && got != surface {
			t.Errorf("%s: flags %b, want the methods kept", field.Name, got)
		}
		if !kept[field.Name] && got != 0 {
			t.Errorf("%s: flags %b, want the methods dropped for another element type", field.Name, got)
		}
	}
	if elem := desc.ContainerDesc.Fields[1].Type.ElemDesc.SszType; elem != SszBitlistType {
		t.Errorf("Deep element is %v, want bitlist", elem)
	}
}

// legacyShape is the shape of a -legacy generation of a type with a spec
// expression: the complete dynamic surface beside the static one, whose
// methods forward to the global instance. It has no annotation, as a
// generation before v1.3.3 has none; annotatedLegacyShape carries the same
// methods with one, and annotatedPartialShape declares only part of the
// dynamic surface.
type legacyShape struct {
	Items []uint64 `ssz-max:"4" dynssz-max:"LEGACY_MAX"`
}

func (*legacyShape) MarshalSSZ() ([]byte, error)                { return nil, nil }
func (*legacyShape) MarshalSSZTo(buf []byte) ([]byte, error)    { return buf, nil }
func (*legacyShape) UnmarshalSSZ([]byte) error                  { return nil }
func (*legacyShape) SizeSSZ() int                               { return 4 }
func (*legacyShape) HashTreeRoot() ([32]byte, error)            { return [32]byte{}, nil }
func (*legacyShape) HashTreeRootWith(sszutils.HashWalker) error { return nil }
func (*legacyShape) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (*legacyShape) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*legacyShape) SizeSSZDyn(sszutils.DynamicSpecs) int                { return 4 }
func (*legacyShape) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type annotatedLegacyShape legacyShape

func (*annotatedLegacyShape) MarshalSSZ() ([]byte, error)                { return nil, nil }
func (*annotatedLegacyShape) MarshalSSZTo(buf []byte) ([]byte, error)    { return buf, nil }
func (*annotatedLegacyShape) UnmarshalSSZ([]byte) error                  { return nil }
func (*annotatedLegacyShape) SizeSSZ() int                               { return 4 }
func (*annotatedLegacyShape) HashTreeRoot() ([32]byte, error)            { return [32]byte{}, nil }
func (*annotatedLegacyShape) HashTreeRootWith(sszutils.HashWalker) error { return nil }
func (*annotatedLegacyShape) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (*annotatedLegacyShape) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*annotatedLegacyShape) SizeSSZDyn(sszutils.DynamicSpecs) int                { return 4 }
func (*annotatedLegacyShape) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

// annotatedPartialShape declares the static surface and a single dynamic
// method, as a hand-written type might.
type annotatedPartialShape legacyShape

func (*annotatedPartialShape) MarshalSSZ() ([]byte, error)                { return nil, nil }
func (*annotatedPartialShape) MarshalSSZTo(buf []byte) ([]byte, error)    { return buf, nil }
func (*annotatedPartialShape) UnmarshalSSZ([]byte) error                  { return nil }
func (*annotatedPartialShape) SizeSSZ() int                               { return 4 }
func (*annotatedPartialShape) HashTreeRoot() ([32]byte, error)            { return [32]byte{}, nil }
func (*annotatedPartialShape) HashTreeRootWith(sszutils.HashWalker) error { return nil }
func (*annotatedPartialShape) SizeSSZDyn(sszutils.DynamicSpecs) int       { return 4 }

// annotatedLegacyWrapper is a fixed-size wrapper with both surfaces.
type annotatedLegacyWrapper struct{ Data uint64 }

func (*annotatedLegacyWrapper) MarshalSSZ() ([]byte, error)                { return nil, nil }
func (*annotatedLegacyWrapper) MarshalSSZTo(buf []byte) ([]byte, error)    { return buf, nil }
func (*annotatedLegacyWrapper) UnmarshalSSZ([]byte) error                  { return nil }
func (*annotatedLegacyWrapper) SizeSSZ() int                               { return 8 }
func (*annotatedLegacyWrapper) HashTreeRoot() ([32]byte, error)            { return [32]byte{}, nil }
func (*annotatedLegacyWrapper) HashTreeRootWith(sszutils.HashWalker) error { return nil }
func (*annotatedLegacyWrapper) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (*annotatedLegacyWrapper) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*annotatedLegacyWrapper) SizeSSZDyn(sszutils.DynamicSpecs) int                { return 8 }
func (*annotatedLegacyWrapper) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

var (
	_ = sszutils.Annotate[annotatedLegacyWrapper](`ssz-type:"wrapper" ssz-static:"true"`)
	_ = sszutils.Annotate[annotatedLegacyShape](`ssz-static:"false" ssz-minsize:"4"`)
	_ = sszutils.Annotate[annotatedPartialShape](`ssz-static:"false" ssz-minsize:"4"`)
)

// Under NoDelegation a type with the complete dynamic surface is walked,
// static methods or not: a -legacy generation's static methods forward to the
// global instance's specs, and only the method set tells them from real static
// bodies, so the static surface is dropped as the shallow build drops it when
// delegating. The annotation plays no part. A type with only part of the
// dynamic surface has no such wrappers and keeps its static surface.
func TestTypeCache_NoDelegationDropsStaticSurfaceBesideDynamic(t *testing.T) {
	const static = SszCompatFlagFastsszSurface | SszCompatFlagFastsszHashRoot | SszCompatFlagFastsszHashRootWith

	for _, tc := range []struct {
		name         string
		value        any
		noDelegation bool
		keepStatic   bool
	}{
		{"annotated, complete dynamic surface, delegating", annotatedLegacyShape{}, false, false},
		{"annotated, complete dynamic surface, no delegation", annotatedLegacyShape{}, true, false},
		{"no annotation, complete dynamic surface, no delegation", legacyShape{}, true, false},
		{"annotated, partial dynamic surface, no delegation", annotatedPartialShape{}, true, true},
		{"annotated static wrapper, delegating", annotatedLegacyWrapper{}, false, false},
		{"annotated static wrapper, no delegation", annotatedLegacyWrapper{}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := NewTypeCache(&dummyDynamicSpecs{})
			cache.NoDelegation = tc.noDelegation

			desc, err := cache.GetTypeDescriptor(reflect.TypeOf(tc.value), nil, nil, nil)
			if err != nil {
				t.Fatalf("GetTypeDescriptor: %v", err)
			}
			if kept := desc.SszCompatFlags&static != 0; kept != tc.keepStatic {
				t.Fatalf("static surface kept = %v, want %v (compat flags %b)", kept, tc.keepStatic, desc.SszCompatFlags)
			}
			if hasMethod := desc.HashTreeRootWithMethod != nil; hasMethod != tc.keepStatic {
				t.Fatalf("HashTreeRootWithMethod set = %v, want %v", hasMethod, tc.keepStatic)
			}
			if desc.SszCompatFlags&SszCompatFlagDynamicSizer == 0 {
				t.Fatal("the dynamic surface must stay flagged; the walker decides on NoDelegation")
			}
			// A wrapper is described with what it wraps, delegated or not.
			if desc.SszType == SszTypeWrapperType && (desc.ElemDesc == nil || desc.ElemDesc.SszType != SszUint64Type) {
				t.Fatalf("wrapper content not described: %+v", desc.ElemDesc)
			}
		})
	}
}

// shellDynamic, shellStatic and shellCustom are zero-field structs that serve
// every operation through their own methods. shellDynamic carries no
// annotation, shellStatic declares only how it frames itself, and shellCustom
// declares itself a fixed-size custom type, as such a type is meant to.
type shellDynamic struct{}

func (*shellDynamic) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, 1), nil
}
func (*shellDynamic) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*shellDynamic) SizeSSZDyn(sszutils.DynamicSpecs) int                { return 1 }
func (*shellDynamic) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type shellStatic struct{}

func (*shellStatic) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return append(buf, 1), nil
}
func (*shellStatic) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*shellStatic) SizeSSZDyn(sszutils.DynamicSpecs) int                { return 1 }
func (*shellStatic) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type shellCustom struct{}

func (*shellCustom) MarshalSSZ() ([]byte, error)             { return []byte{1}, nil }
func (*shellCustom) MarshalSSZTo(buf []byte) ([]byte, error) { return append(buf, 1), nil }
func (*shellCustom) UnmarshalSSZ([]byte) error               { return nil }
func (*shellCustom) SizeSSZ() int                            { return 1 }
func (*shellCustom) HashTreeRoot() ([32]byte, error)         { return [32]byte{1}, nil }

var (
	_ = sszutils.Annotate[shellStatic](`ssz-static:"true"`)
	_ = sszutils.Annotate[shellCustom](`ssz-type:"custom" ssz-static:"true"`)
)

// A zero-field struct is refused however complete its method surface, whatever
// the options: the methods state no width, and the descriptor would frame the
// shell at zero bytes. Declared a custom type, it is described through its
// methods and delegated under every option, so it is accepted everywhere. An
// ssz-static annotation alone admits it only where the shallow build applies,
// since NoDelegation traverses the type and finds no field; the custom
// declaration is the one that holds everywhere.
func TestTypeCache_ZeroFieldStructNeedsCustomDeclaration(t *testing.T) {
	const static = SszCompatFlagFastsszSurface | SszCompatFlagFastsszHashRoot | SszCompatFlagFastsszHashRootWith
	options := []struct {
		name         string
		noDelegation bool
	}{{"delegating", false}, {"no delegation", true}}
	shells := []struct {
		name            string
		value           any
		acceptedWithout bool // accepted when delegating
		acceptedUnder   bool // accepted under NoDelegation
	}{
		{"complete dynamic surface, no annotation", shellDynamic{}, false, false},
		{"complete dynamic surface, ssz-static annotation", shellStatic{}, true, false},
		{"static surface, custom annotation", shellCustom{}, true, true},
	}
	for _, shell := range shells {
		for _, opt := range options {
			t.Run(shell.name+"/"+opt.name, func(t *testing.T) {
				cache := NewTypeCache(&dummyDynamicSpecs{})
				cache.NoDelegation = opt.noDelegation

				desc, err := cache.GetTypeDescriptor(reflect.TypeOf(shell.value), nil, nil, nil)
				accepted := shell.acceptedWithout
				if opt.noDelegation {
					accepted = shell.acceptedUnder
				}
				if !accepted {
					if err == nil || !strings.Contains(err.Error(), "has no SSZ fields") {
						t.Fatalf("GetTypeDescriptor = %v, want the zero-field refusal", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("GetTypeDescriptor: %v", err)
				}
				if desc.Size != 1 || desc.SszTypeFlags&SszTypeFlagIsDynamic != 0 {
					t.Fatalf("size = %d, dynamic = %v; want the sizer's width of 1, static", desc.Size, desc.SszTypeFlags&SszTypeFlagIsDynamic != 0)
				}
				if desc.SszType == SszCustomType && desc.SszCompatFlags&static == 0 {
					t.Fatal("a custom type keeps its static surface under every option")
				}
			})
		}
	}
}

// RemoveType and RemoveTypeKey evict a type whether it was cached as a value
// or as a pointer, whichever form they are given, and leave other types alone.
func TestTypeCache_RemoveTypeBothForms(t *testing.T) {
	type removeData struct {
		A uint64
		B []uint64 `ssz-max:"4"`
	}
	type removeView struct {
		A uint64
	}
	val, ptr := reflect.TypeOf(removeData{}), reflect.TypeOf(&removeData{})
	other := reflect.TypeOf(uint32(0))

	for _, requested := range []reflect.Type{val, ptr} {
		for _, removed := range []reflect.Type{val, ptr} {
			cache := NewTypeCache(&dummyDynamicSpecs{})
			first, err := cache.GetTypeDescriptor(requested, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			kept, err := cache.GetTypeDescriptor(other, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}

			cache.RemoveType(removed)
			if cache.hasPlain(typeKey{runtime: requested, schema: requested}) {
				t.Errorf("RemoveType(%v) left %v cached", removed, requested)
			}
			if again, _ := cache.GetTypeDescriptor(requested, nil, nil, nil); again == first {
				t.Errorf("RemoveType(%v): %v was not rebuilt", removed, requested)
			}
			if again, _ := cache.GetTypeDescriptor(other, nil, nil, nil); again != kept {
				t.Errorf("RemoveType(%v) evicted the unrelated %v", removed, other)
			}
		}
	}

	// A tagged pointer field is cached as a hinted variant of its pointer type.
	type removeList []uint64
	type removeHolder struct {
		P *removeList `ssz-max:"8"`
	}
	listPtrKey := typeKey{runtime: reflect.TypeOf(&removeList{}), schema: reflect.TypeOf(&removeList{})}
	for _, removed := range []reflect.Type{reflect.TypeOf(removeList{}), reflect.TypeOf(&removeList{})} {
		cache := NewTypeCache(&dummyDynamicSpecs{})
		if _, err := cache.GetTypeDescriptor(reflect.TypeOf(&removeHolder{}), nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if cache.hintedLen(listPtrKey) == 0 {
			t.Fatal("expected a hinted variant for the tagged pointer field")
		}
		cache.RemoveType(removed)
		if cache.hintedLen(listPtrKey) != 0 {
			t.Errorf("RemoveType(%v) left the hinted pointer variant", removed)
		}
	}

	// Removing a type that was never cached, or a pointer to a pointer, is a
	// no-op for the rest of the cache.
	cache := NewTypeCache(&dummyDynamicSpecs{})
	kept, err := cache.GetTypeDescriptor(ptr, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cache.RemoveType(reflect.TypeOf(removeView{}))
	cache.RemoveType(reflect.TypeOf((**removeView)(nil)))
	if again, _ := cache.GetTypeDescriptor(ptr, nil, nil, nil); again != kept {
		t.Error("removing other types evicted *removeData")
	}

	viewVal, viewPtr := reflect.TypeOf(removeView{}), reflect.TypeOf(&removeView{})
	for _, pair := range [][2]reflect.Type{{val, viewVal}, {ptr, viewPtr}} {
		cache := NewTypeCache(&dummyDynamicSpecs{})
		if _, err := cache.GetTypeDescriptorWithSchema(pair[0], pair[1], nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		cache.RemoveTypeKey(val, viewVal)
		if cache.hasPlain(typeKey{runtime: pair[0], schema: pair[1]}) {
			t.Errorf("RemoveTypeKey left the view pair %v/%v cached", pair[0], pair[1])
		}
	}
}

// benchCheckpoint is a Checkpoint-sized container: an epoch and a root.
type benchCheckpoint struct {
	Epoch uint64
	Root  [32]byte
}

// BenchmarkTypeCacheLookup measures the per-call lookup of a cached
// descriptor, the path every DynSsz entry point takes, from one goroutine and
// from many at once.
func BenchmarkTypeCacheLookup(b *testing.B) {
	cache := NewTypeCache(nil)
	typ := reflect.TypeOf(&benchCheckpoint{})
	if _, err := cache.GetTypeDescriptor(typ, nil, nil, nil); err != nil {
		b.Fatal(err)
	}

	b.Run("sequential", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := cache.GetTypeDescriptor(typ, nil, nil, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := cache.GetTypeDescriptor(typ, nil, nil, nil); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

// The store of published descriptors holds *typeEntry values only. A value of
// another type is no descriptor to a lookup and no type to a listing, and
// asking for the entry it stands in for is a broken invariant.
func TestTypeCacheForeignStoreValue(t *testing.T) {
	tc := NewTypeCache(nil)
	typ := reflect.TypeOf(uint64(0))
	tc.published.Store(TypeWord(typ), "not an entry")

	if desc := tc.lookupPublished(typ, typ); desc != nil {
		t.Errorf("lookup returned %v for a foreign store value", desc)
	}
	if types := tc.GetAllTypes(); len(types) != 0 {
		t.Errorf("listing returned %v for a foreign store value", types)
	}

	defer func() {
		if recover() == nil {
			t.Error("entryFor accepted a foreign store value")
		}
	}()
	tc.buildMu.Lock()
	defer tc.buildMu.Unlock()
	tc.entryFor(typ)
}
