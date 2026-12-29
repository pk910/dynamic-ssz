// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package reflection_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	. "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

var ssizeTestMatrix = append(commonTestMatrix, []struct {
	name    string
	payload any
	ssz     []byte
	htr     []byte
}{
	// nil pointer tests
	{
		"nil_pointer_1",
		(*struct{ A uint32 })(nil),
		fromHex("0x00000000"),
		fromHex("0x0000000000000000000000000000000000000000000000000000000000000000"),
	},

	// dynamicssz value tests
	{
		"type_dynamicssz_val_1",
		TestContainerWithDynamicSsz2{1, 2, true, 4},
		fromHex("0x010000000000000002000000010400"),
		fromHex("0x4138be0e47d6daea84065f2a1e4435e16d2b269f9c2c8fcf9e6cf03de1d5026e"),
	},
	{
		"type_dynamicssz_val_2",
		TestContainerWithDynamicSsz3{1, 2, true, 4},
		fromHex("0x010000000000000002000000010400"),
		fromHex("0x4138be0e47d6daea84065f2a1e4435e16d2b269f9c2c8fcf9e6cf03de1d5026e"),
	},
	{
		"type_dynamicssz_val_3",
		struct {
			Field0 uint64
			Field1 []TestContainerWithDynamicSsz2 `ssz-max:"64"`
		}{1, []TestContainerWithDynamicSsz2{{1, 2, true, 4}, {5, 6, true, 8}}},
		fromHex("0x01000000000000000c000000010000000000000002000000010400050000000000000006000000010800"),
		fromHex("0x1fd9563ea038408831a314f6d2ac61dfa8830ab88c610f976d8047f36228d1a8"),
	},

	// fastssz value tests
	{
		"type_fastssz_val_1",
		TestContainerWithFastSsz2{1, 2, true, 4},
		fromHex("0x010000000000000002000000010400"),
		fromHex("0x4138be0e47d6daea84065f2a1e4435e16d2b269f9c2c8fcf9e6cf03de1d5026e"),
	},
	{
		"type_fastssz_val_2",
		struct {
			Field0 uint64
			Field1 []TestContainerWithFastSsz2 `ssz-max:"64"`
		}{1, []TestContainerWithFastSsz2{{1, 2, true, 4}, {5, 6, true, 8}}},
		fromHex("0x01000000000000000c000000010000000000000002000000010400050000000000000006000000010800"),
		fromHex("0x1fd9563ea038408831a314f6d2ac61dfa8830ab88c610f976d8047f36228d1a8"),
	},

	// uint128 and uint256 tests
	{
		"type_uint128_val_1",
		TypeWrapper[struct {
			Field0 [16]byte `ssz-type:"uint128"`
		}, [16]byte]{Data: [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}},
		fromHex("0x00000000000000000000000000000000"),
		fromHex("0x0000000000000000000000000000000000000000000000000000000000000000"),
	},
	{
		"type_uint256_val_1",
		TypeWrapper[struct {
			Field0 [32]byte `ssz-type:"uint256"`
		}, [32]byte]{Data: [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}},
		fromHex("0x0000000000000000000000000000000000000000000000000000000000000000"),
		fromHex("0x0000000000000000000000000000000000000000000000000000000000000000"),
	},
}...)

func TestSizeSSZ(t *testing.T) {
	dynssz := NewDynSsz(nil)

	for _, test := range ssizeTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			size, err := dynssz.SizeSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case size != len(test.ssz):
				t.Errorf("test %v failed: got %d, wanted %d", test.name, size, len(test.ssz))
			}
		})
	}
}

func TestSizeSSZNoFastSsz(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	for _, test := range marshalTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			size, err := dynssz.SizeSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case size != len(test.ssz):
				t.Errorf("test %v failed: got %d, wanted %d", test.name, size, len(test.ssz))
			}
		})
	}
}

func TestSizeSSZExtendedTypes(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes())

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			size, err := dynssz.SizeSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case size != len(test.ssz):
				t.Errorf("test %v failed: got %d, wanted %d", test.name, size, len(test.ssz))
			}
		})
	}
}

func TestSizeSSZExtendedTypesNoFastSsz(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			size, err := dynssz.SizeSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case size != len(test.ssz):
				t.Errorf("test %v failed: got %d, wanted %d", test.name, size, len(test.ssz))
			}
		})
	}
}

func TestSizeSSZExtendedTypesDisabled(t *testing.T) {
	dynssz := NewDynSsz(nil) // no WithExtendedTypes()

	testCases := []struct {
		name        string
		input       any
		expectedErr string
	}{
		{
			name:        "int8_disabled",
			input:       int8(42),
			expectedErr: "signed integers are not supported in SSZ",
		},
		{
			name:        "float64_disabled",
			input:       float64(2.718),
			expectedErr: "floating-point numbers are not supported in SSZ",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dynssz.SizeSSZ(tc.input)
			if err == nil {
				t.Errorf("expected error containing '%s', but got no error", tc.expectedErr)
			} else if !contains(err.Error(), tc.expectedErr) {
				t.Errorf("expected error containing '%s', but got: %v", tc.expectedErr, err)
			}
		})
	}
}

func TestSizeSSZErrors(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// These scaffolds only need a descriptor to mutate into an invalid custom
	// type below; they carry a field so they are valid containers at build time.
	type InvalidDynamicType struct{ X uint64 }
	invalidTypeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(InvalidDynamicType{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}
	invalidTypeDesc.SszType = ssztypes.SszCustomType
	invalidTypeDesc.Size = 0
	invalidTypeDesc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic

	type InvalidStaticType struct{ X uint64 }
	invalidTypeDesc2, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(InvalidStaticType{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}
	invalidTypeDesc2.SszType = ssztypes.SszCustomType
	invalidTypeDesc2.Size = 10

	testCases := []struct {
		name        string
		input       any
		expectedErr string
	}{
		{
			name:        "unknown_type",
			input:       complex64(1 + 2i),
			expectedErr: "not supported in SSZ",
		},
		{
			name: "type_wrapper_missing_data",
			input: struct {
				TypeWrapper struct{} `ssz-type:"wrapper"`
			}{},
			expectedErr: "wrapper descriptor must have exactly 1 SSZ field",
		},
		{
			name: "invalid_bitvector_type",
			input: struct {
				Flags []uint16 `ssz-type:"bitvector" ssz-size:"4"`
			}{[]uint16{1, 2, 3, 4}},
			expectedErr: "bitvector ssz type can only be represented by byte slices or arrays, got uint16",
		},
		{
			name: "invalid_bitlist_type",
			input: struct {
				Bits []uint64 `ssz-type:"bitlist" ssz-max:"512"`
			}{[]uint64{0xff, 0xff}},
			expectedErr: "bitlist ssz type can only be represented by byte slices, got []uint64",
		},
		{
			name: "invalid_custom_type",
			input: struct {
				Data map[string]int
			}{map[string]int{"a": 1}},
			expectedErr: "maps are not supported in SSZ",
		},
		{
			name: "invalid_interface_type",
			input: struct {
				Data interface{}
			}{42},
			expectedErr: "interfaces are not supported in SSZ",
		},
		{
			name: "channel_type",
			input: struct {
				Ch chan int
			}{make(chan int)},
			expectedErr: "channels are not supported in SSZ",
		},
		{
			name: "function_type",
			input: struct {
				Fn func() error
			}{func() error { return nil }},
			expectedErr: "functions are not supported in SSZ",
		},
		{
			name: "invalid_union_variant",
			input: struct {
				Field0 uint16
				Field1 CompatibleUnion[struct {
					Field1 uint32
				}]
			}{
				0x1234,
				CompatibleUnion[struct {
					Field1 uint32
				}]{Variant: 99, Data: uint32(42)}, // Invalid variant
			},
			expectedErr: "invalid union variant",
		},

		// invalid type tests
		{
			name: "invalid_dynamic_type_in_vector",
			input: struct {
				Data [3]InvalidDynamicType
			}{[3]InvalidDynamicType{{}, {}, {}}},
			expectedErr: "has no fastssz or dynssz sizer",
		},
		{
			name: "invalid_dynamic_type_in_empty_vector",
			input: struct {
				Data []InvalidDynamicType `ssz-size:"3"`
			}{[]InvalidDynamicType{}},
			expectedErr: "has no fastssz or dynssz sizer",
		},
		{
			name:        "invalid_static_type_in_vector",
			input:       [3]InvalidStaticType{{}, {}, {}},
			expectedErr: "has no fastssz or dynssz sizer",
		},
		{
			name: "invalid_dynamic_type_in_list",
			input: struct {
				Data []InvalidDynamicType `ssz-max:"64"`
			}{[]InvalidDynamicType{{}, {}, {}}},
			expectedErr: "has no fastssz or dynssz sizer",
		},
		{
			name: "invalid_dynamic_type_in_union",
			input: CompatibleUnion[struct {
				V1 InvalidDynamicType
			}]{Variant: 1, Data: InvalidDynamicType{}},
			expectedErr: "has no fastssz or dynssz sizer",
		},
		{
			name: "invalid_dynamic_type_in_type_wrapper",
			input: TypeWrapper[struct {
				Data []InvalidDynamicType `ssz-max:"64"`
			}, []InvalidDynamicType]{Data: []InvalidDynamicType{{}, {}, {}}},
			expectedErr: "has no fastssz or dynssz sizer",
		},
		{
			name: "invalid_static_type_in_empty_vector",
			input: TypeWrapper[struct {
				Data []InvalidStaticType `ssz-size:"3"`
			}, []InvalidStaticType]{Data: []InvalidStaticType{}},
			expectedErr: "has no fastssz or dynssz sizer",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dynssz.SizeSSZ(tc.input)
			if err == nil {
				t.Errorf("expected error containing '%s', but got no error", tc.expectedErr)
			} else if !contains(err.Error(), tc.expectedErr) {
				t.Errorf("expected error containing '%s', but got: %v", tc.expectedErr, err)
			}
		})
	}
}

func TestViewSizer(t *testing.T) {
	testCases := []struct {
		name        string
		view        any
		expectSize  int
		expectError string
	}{
		{
			name:       "ViewSizer_Success",
			view:       (*TestViewType1)(nil),
			expectSize: 12,
		},
		{
			name:       "ViewSizer_TestViewType2",
			view:       (*TestViewType2)(nil),
			expectSize: 0, // TestViewType2 returns size 0 (no error in function pointer design)
		},
		{
			name:       "ViewSizer_NoCodeForView_FallbackToReflection",
			view:       (*TestViewTypeUnknown)(nil),
			expectSize: 12, // Falls back to reflection: uint64(8) + uint32(4) = 12
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ds := NewDynSsz(nil)
			container := TestContainerWithViewSizer{Field0: 123, Field1: 456}
			size, err := ds.SizeSSZ(&container, WithViewDescriptor(tc.view))

			if tc.expectError != "" {
				if err == nil {
					t.Errorf("expected error containing '%s', but got no error", tc.expectError)
				} else if !contains(err.Error(), tc.expectError) {
					t.Errorf("expected error containing '%s', but got: %v", tc.expectError, err)
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				} else if size != tc.expectSize {
					t.Errorf("expected size %d, got %d", tc.expectSize, size)
				}
			}
		})
	}
}

func TestViewSizerFlagsDetection(t *testing.T) {
	testCases := []struct {
		name          string
		runtimeType   reflect.Type
		expectFlags   ssztypes.SszCompatFlag
		unexpectFlags ssztypes.SszCompatFlag
	}{
		{
			name:        "ViewSizer_FlagDetected",
			runtimeType: reflect.TypeOf(TestContainerWithViewSizer{}),
			expectFlags: ssztypes.SszCompatFlagDynamicViewSizer,
		},
		{
			name:          "NoViewInterfaces_NoFlagsSet",
			runtimeType:   reflect.TypeOf(struct{ Field uint64 }{}),
			unexpectFlags: ssztypes.SszCompatFlagDynamicViewSizer,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dynssz := NewDynSsz(nil)
			desc, err := dynssz.GetTypeCache().GetTypeDescriptor(tc.runtimeType, nil, nil, nil)
			if err != nil {
				t.Fatalf("failed to get type descriptor: %v", err)
			}

			if tc.expectFlags != 0 {
				if desc.SszCompatFlags&tc.expectFlags != tc.expectFlags {
					t.Errorf("expected flags %b, but got %b", tc.expectFlags, desc.SszCompatFlags)
				}
			}
			if tc.unexpectFlags != 0 {
				if desc.SszCompatFlags&tc.unexpectFlags != 0 {
					t.Errorf("did not expect flags %b, but got %b", tc.unexpectFlags, desc.SszCompatFlags)
				}
			}
		})
	}
}

func TestSizeSSZOptionalError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	type Inner struct {
		Value uint32
	}

	type Container struct {
		Opt *Inner `ssz-type:"optional"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	optDesc := typeDesc.ContainerDesc.Fields[0].Type
	optDesc.ElemDesc.SszType = ssztypes.SszCustomType
	optDesc.ElemDesc.SszCompatFlags = 0
	optDesc.ElemDesc.Size = 0
	optDesc.ElemDesc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic

	_, err = dynssz.SizeSSZ(Container{Opt: &Inner{Value: 42}})
	if err == nil {
		t.Error("expected error for optional with invalid inner type")
	}
	if !contains(err.Error(), "has no fastssz or dynssz sizer") {
		t.Errorf("expected optional size error, got: %v", err)
	}
}

// TestSizeSSZOptionalListError verifies getSszValueSize tags inner sizing
// errors with the "[0]" path for optional-list fields.
func TestSizeSSZOptionalListError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type Inner struct {
		Value uint32
	}
	type Container struct {
		Opt *Inner `ssz-type:"optional-list"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}
	optDesc := typeDesc.ContainerDesc.Fields[0].Type
	optDesc.ElemDesc.SszType = ssztypes.SszType(255)
	optDesc.ElemDesc.SszCompatFlags = 0

	_, err = dynssz.SizeSSZ(Container{Opt: &Inner{Value: 42}})
	if err == nil {
		t.Fatal("expected error for optional-list with unsupported inner type")
	}
	if !contains(err.Error(), "[0]") {
		t.Errorf("expected error path to contain '[0]', got: %v", err)
	}
}

func TestSizeSSZBigIntTypeAssertionFailure(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	type FakeBigInt struct {
		ID uint32
	}

	type Container struct {
		Value FakeBigInt
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	fieldDesc := typeDesc.ContainerDesc.Fields[0].Type
	fieldDesc.SszType = ssztypes.SszBigIntType
	fieldDesc.SszCompatFlags = 0
	fieldDesc.Size = 0
	fieldDesc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic

	_, err = dynssz.SizeSSZ(Container{Value: FakeBigInt{ID: 42}})
	if err == nil {
		t.Error("expected error for non-big.Int type")
	}
	if !contains(err.Error(), "big.Int type expected") {
		t.Errorf("expected 'big.Int type expected' error, got: %v", err)
	}
}

func TestCustomFallbackSizeSSZ(t *testing.T) {
	type TestStruct struct {
		ID []uint32 `ssz-max:"64"`
	}

	type TestContainer struct {
		Data TestStruct
	}

	dynssz := NewDynSsz(nil)

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(TestContainer{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	structDesc := typeDesc.ContainerDesc.Fields[0].Type
	if structDesc == nil {
		t.Fatalf("Expected struct descriptor, got nil")
	}

	if structDesc.SszType != ssztypes.SszContainerType {
		t.Fatalf("Expected container type, got %v", structDesc.SszType)
	}

	structDesc.SszType = ssztypes.SszCustomType
	structDesc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicSizer

	_, err = dynssz.SizeSSZ(&TestContainer{})
	if err == nil {
		t.Fatalf("Expected error, got nil")
	}
}

// A custom type is sized through its sizer, and one without a sizer fails the
// sizing that reaches it, which marshaling starts with.
func TestPartialCustomSize(t *testing.T) {
	ds := NewDynSsz(nil)

	if size, err := ds.SizeSSZ(&partialCodecHolder{}); err != nil || size != len(partialCodecSSZ) {
		t.Fatalf("custom type with a sizer: %d, %v", size, err)
	}

	_, err := ds.SizeSSZ(&partialHashHolder{})
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "C: ") || !strings.Contains(err.Error(), "partialHashCustom has no fastssz or dynssz sizer") {
		t.Errorf("custom type without a sizer: err = %v", err)
	}
	if _, err := ds.MarshalSSZ(&partialHashHolder{}); !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "has no fastssz or dynssz sizer") {
		t.Errorf("marshaling a custom type without a sizer: err = %v", err)
	}
}
