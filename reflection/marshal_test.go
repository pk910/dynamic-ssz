// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package reflection_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/big"
	"reflect"
	"strings"
	"testing"

	. "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/reflection"
	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

var marshalTestMatrix = append(commonTestMatrix, []struct {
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
}...)

func TestMarshal(t *testing.T) {
	dynssz := NewDynSsz(nil)

	for _, test := range marshalTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.MarshalSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf, test.ssz):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.ssz)
			}
		})
	}
}

func TestMarshalTo(t *testing.T) {
	dynssz := NewDynSsz(nil)

	for _, test := range marshalTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			size, err := dynssz.SizeSSZ(test.payload)
			if err != nil {
				t.Errorf("test %v error: %v", test.name, err)
			}

			buf := make([]byte, 0, size)
			buf, err = dynssz.MarshalSSZTo(test.payload, buf)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf, test.ssz):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.ssz)
			}
		})
	}
}

func TestMarshalNoFastSsz(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	for _, test := range marshalTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.MarshalSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf, test.ssz):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.ssz)
			}
		})
	}
}

func TestMarshalWriter(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	for _, test := range marshalTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			memWriter := bytes.NewBuffer(nil)

			err := dynssz.MarshalSSZWriter(test.payload, memWriter)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(memWriter.Bytes(), test.ssz):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, memWriter.Bytes(), test.ssz)
			}
		})
	}
}

func TestMarshalExtendedTypes(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes())

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.MarshalSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf, test.ssz):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.ssz)
			}
		})
	}
}

func TestStringVsByteContainerMarshalEquivalence(t *testing.T) {
	type StringContainer struct {
		Data string `ssz-max:"100"`
	}

	type ByteContainer struct {
		Data []byte `ssz-max:"100"`
	}

	testCases := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"single_char", "a"},
		{"hello", "hello"},
		{"exactly_32_bytes", "abcdefghijklmnopqrstuvwxyz123456"},
		{"over_32_bytes", "abcdefghijklmnopqrstuvwxyz1234567890"},
		{"unicode", "hello 世界"},
		{"binary", "test\x00\x01\x02\xff"},
	}

	dynssz := NewDynSsz(nil)

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			strContainer := StringContainer{Data: tc.value}
			byteContainer := ByteContainer{Data: []byte(tc.value)}

			strEncoded, err := dynssz.MarshalSSZ(strContainer)
			if err != nil {
				t.Fatalf("Failed to marshal string container: %v", err)
			}

			byteEncoded, err := dynssz.MarshalSSZ(byteContainer)
			if err != nil {
				t.Fatalf("Failed to marshal byte container: %v", err)
			}

			if !bytes.Equal(strEncoded, byteEncoded) {
				t.Errorf("Encoding mismatch:\nString: %x\nBytes:  %x", strEncoded, byteEncoded)
			}
		})
	}
}

func TestFixedSizeStringVsByteArrayMarshal(t *testing.T) {
	type WithFixedString struct {
		Data string `ssz-size:"32"`
		ID   uint32
	}

	type WithByteArray struct {
		Data [32]byte
		ID   uint32
	}

	dynssz := NewDynSsz(nil)

	testCases := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"short", "hello"},
		{"exact_32", "abcdefghijklmnopqrstuvwxyz123456"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var byteData [32]byte
			copy(byteData[:], tc.value)

			strStruct := WithFixedString{
				Data: tc.value,
				ID:   42,
			}

			byteStruct := WithByteArray{
				Data: byteData,
				ID:   42,
			}

			strData, err := dynssz.MarshalSSZ(strStruct)
			if err != nil {
				t.Fatalf("Failed to marshal string struct: %v", err)
			}

			byteStructData, err := dynssz.MarshalSSZ(byteStruct)
			if err != nil {
				t.Fatalf("Failed to marshal byte struct: %v", err)
			}

			if !bytes.Equal(strData, byteStructData) {
				t.Errorf("Marshaled data mismatch:\nString: %x\nBytes:  %x", strData, byteStructData)
			}
		})
	}
}

func TestMarshalErrors(t *testing.T) {
	dynssz := NewDynSsz(nil)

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
			name: "vector_too_big",
			input: struct {
				Data []uint8 `ssz-size:"5"`
			}{[]uint8{1, 2, 3, 4, 5, 6}},
			expectedErr: "vector length",
		},
		{
			name: "vector_too_big_nested",
			input: struct {
				Data []*slug_StaticStruct1 `ssz-size:"3"`
			}{[]*slug_StaticStruct1{nil, nil, nil, nil}},
			expectedErr: "exceeds limit",
		},
		{
			name: "type_wrapper_missing_data",
			input: struct {
				TypeWrapper struct{} `ssz-type:"wrapper"`
			}{},
			expectedErr: "wrapper descriptor must have exactly 1 SSZ field",
		},

		{
			name: "invalid_uint128_size",
			input: struct {
				Value []byte `ssz-type:"uint128" ssz-size:"15"`
			}{[]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}},
			expectedErr: "exceeds limit",
		},
		{
			name: "invalid_uint256_size",
			input: struct {
				Value []byte `ssz-type:"uint256" ssz-size:"31"`
			}{[]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33}},
			expectedErr: "exceeds limit",
		},
		{
			name: "invalid_bitvector_type",
			input: struct {
				Flags []uint16 `ssz-type:"bitvector" ssz-size:"4"`
			}{[]uint16{1, 2, 3, 4}},
			expectedErr: "bitvector ssz type can only be represented by byte slices or arrays, got uint16",
		},
		{
			name: "invalid_bitvector_padding",
			input: struct {
				Flags []byte `ssz-type:"bitvector" ssz-bitsize:"12"`
			}{[]byte{0xff, 0x1f}},
			expectedErr: "bitvector padding bits are not zero",
		},
		{
			name: "invalid_bitlist_type",
			input: struct {
				Bits []uint64 `ssz-type:"bitlist" ssz-max:"512"`
			}{[]uint64{0xff, 0xff}},
			expectedErr: "bitlist ssz type can only be represented by byte slices, got []uint64",
		},
		{
			name: "unterminated_bitlist",
			input: struct {
				Bits []byte `ssz-type:"bitlist" ssz-max:"512"`
			}{[]byte{0x00}},
			expectedErr: "bitlist missing termination bit",
		},
		{
			name: "string_too_long_fixed",
			input: struct {
				Data string `ssz-size:"5"`
			}{"hello world"},
			expectedErr: "exceeds limit",
		},
		{
			name: "nested_container_field_error",
			input: struct {
				Inner struct {
					Data []uint32 `ssz-size:"2"`
				}
				Dyn []uint8 `ssz-max:"100"`
			}{struct {
				Data []uint32 `ssz-size:"2"`
			}{[]uint32{1, 2, 3}}, nil},
			expectedErr: "exceeds limit",
		},
		{
			name: "dynamic_container_field_error",
			input: struct {
				Static  uint32
				Dynamic []struct {
					Data []uint8 `ssz-size:"3"`
				} `ssz-max:"10"`
			}{
				Static: 42,
				Dynamic: []struct {
					Data []uint8 `ssz-size:"3"`
				}{{[]uint8{1, 2, 3, 4}}},
			},
			expectedErr: "exceeds limit",
		},
		{
			name: "vector_element_marshal_error",
			input: struct {
				Data [3]struct {
					Inner complex64
				}
			}{[3]struct {
				Inner complex64
			}{{complex64(1)}, {complex64(2)}, {complex64(3)}}},
			expectedErr: "complex numbers are not supported in SSZ",
		},
		{
			name: "dynamic_vector_element_marshal_error",
			input: struct {
				Data []struct {
					Inner complex128
				} `ssz-max:"10"`
			}{[]struct {
				Inner complex128
			}{{complex128(1)}, {complex128(2)}}},
			expectedErr: "complex numbers are not supported in SSZ",
		},
		{
			name: "list_element_marshal_error",
			input: struct {
				Data []struct {
					Value func()
				} `ssz-max:"10"`
			}{[]struct {
				Value func()
			}{{nil}, {nil}}},
			expectedErr: "functions are not supported in SSZ",
		},
		{
			name: "multi_dimensional_size_mismatch",
			input: struct {
				Data [2][]*slug_StaticStruct1 `ssz-size:"2,3"`
			}{[2][]*slug_StaticStruct1{{nil, nil, nil}, {nil, nil, nil, nil}}},
			expectedErr: "exceeds limit",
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
			name: "fastssz_marshal_error",
			input: struct {
				F1 *TestContainerWithMarshalError
			}{},
			expectedErr: "test MarshalSSZTo error",
		},
		{
			name: "dynssz_marshal_error",
			input: struct {
				F1 *TestContainerWithDynamicMarshalError
			}{},
			expectedErr: "test MarshalSSZDyn error",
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
		{
			name: "invalid_union_variant_in_list",
			input: struct {
				Field0 uint16
				Field1 []CompatibleUnion[struct {
					Field1 uint32
				}] `ssz-max:"64"`
			}{
				0x1234,
				[]CompatibleUnion[struct {
					Field1 uint32
				}]{{Variant: 99, Data: uint32(42)}}, // Invalid variant
			},
			expectedErr: "invalid union variant",
		},
		{
			name: "invalid_union_variant_in_vector",
			input: struct {
				Field0 uint16
				Field1 [2]CompatibleUnion[struct {
					Field1 uint32
				}]
			}{
				0x1234,
				[2]CompatibleUnion[struct {
					Field1 uint32
				}]{{Variant: 99, Data: uint32(42)}}, // Invalid variant
			},
			expectedErr: "invalid union variant",
		},
		{
			name: "invalid_union_variant_in_type_wrapper",
			input: struct {
				Field0 uint16
				Field1 TypeWrapper[struct {
					Field1 CompatibleUnion[struct {
						Field1 uint32
					}]
				}, CompatibleUnion[struct {
					Field1 uint32
				}]]
			}{
				0x1234,
				TypeWrapper[struct {
					Field1 CompatibleUnion[struct {
						Field1 uint32
					}]
				}, CompatibleUnion[struct {
					Field1 uint32
				}]]{
					Data: CompatibleUnion[struct {
						Field1 uint32
					}]{Variant: 99, Data: uint32(42)},
				}, // Invalid variant
			},
			expectedErr: "invalid union variant",
		},
		{
			name: "invalid_union_variant_in_union",
			input: struct {
				Field0 uint16
				Field1 CompatibleUnion[struct {
					Field CompatibleUnion[struct {
						Field1 uint32
					}]
				}]
			}{
				0x1234,
				CompatibleUnion[struct {
					Field CompatibleUnion[struct {
						Field1 uint32
					}]
				}]{Variant: 1, Data: CompatibleUnion[struct {
					Field1 uint32
				}]{Variant: 99, Data: uint32(42)}}, // Invalid variant
			},
			expectedErr: "invalid union variant",
		},
		{
			name: "list_length_limit_exceeded",
			input: struct {
				Data []uint16 `ssz-max:"3"`
			}{[]uint16{1, 2, 3, 4, 5}},
			expectedErr: "exceeds maximum",
		},
		{
			name: "dynamic_list_length_limit_exceeded",
			input: struct {
				Data [][]uint8 `ssz-max:"2,8"`
			}{[][]uint8{{1}, {2}, {3}}},
			expectedErr: "exceeds maximum",
		},
		{
			name: "byte_list_length_limit_exceeded",
			input: struct {
				Data []byte `ssz-max:"3"`
			}{[]byte{1, 2, 3, 4, 5}},
			expectedErr: "exceeds maximum",
		},
		{
			name: "bitlist_length_limit_exceeded",
			input: struct {
				Data []byte `ssz-type:"bitlist" ssz-max:"4"`
			}{[]byte{0xff}}, // 7 bits > max 4
			expectedErr: "exceeds maximum",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dynssz.MarshalSSZ(tc.input)
			if err == nil {
				t.Errorf("expected error containing '%s', but got no error", tc.expectedErr)
			} else if !contains(err.Error(), tc.expectedErr) {
				t.Errorf("expected error containing '%s', but got: %v", tc.expectedErr, err)
			}

			_, err = dynssz.MarshalSSZTo(tc.input, make([]byte, 0, 100))
			if err == nil {
				t.Errorf("expected error containing '%s', but got no error", tc.expectedErr)
			} else if !contains(err.Error(), tc.expectedErr) {
				t.Errorf("expected error containing '%s', but got: %v", tc.expectedErr, err)
			}
		})
	}
}

func TestMarshalVerbose(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz(), WithVerbose(), WithLogCb(func(format string, args ...any) {}))

	// Test with various types to exercise verbose logging paths
	testCases := []struct {
		name  string
		input any
	}{
		{"simple_struct", struct {
			Field0 uint64
			Field1 uint32
		}{123, 456}},
		{"progressive_container", struct {
			Field0 uint64 `ssz-index:"0"`
			Field1 uint32 `ssz-index:"1"`
		}{123, 456}},
		{"vector", struct {
			Data [3]uint32
		}{[3]uint32{1, 2, 3}}},
		{"type_wrapper", func() any {
			type W = TypeWrapper[struct {
				Data uint32
			}, uint32]
			return W{Data: 42}
		}()},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dynssz.MarshalSSZ(tc.input)
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestMarshalEmptyBitlist(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test empty bitlist - should add termination bit automatically
	// Use MarshalSSZTo to test the actual marshalBitlist function
	input := struct {
		Bits []byte `ssz-type:"bitlist" ssz-max:"100"`
	}{[]byte{}} // Empty bitlist

	// Pre-allocate buffer with known size to avoid size calculation issues
	buf, err := dynssz.MarshalSSZTo(input, make([]byte, 0, 100))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should add termination bit 0x01 after the offset
	if len(buf) < 5 || buf[4] != 0x01 {
		t.Errorf("expected empty bitlist to have termination bit, got %x", buf)
	}
}

// TestMarshalBitvectorPaddingMatchesHashTreeRoot pins the padding-bit check to
// the SSZ bit size rather than the Go backing array. The check used to fire
// whenever BitSize was below len(backingArray)*8, so a byte-aligned bitvector
// stored in an oversized array was rejected as having non-zero padding — even
// though a bit size that is a multiple of 8 has no padding bits at all — while
// HashTreeRoot happily rooted the same value.
func TestMarshalBitvectorPaddingMatchesHashTreeRoot(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation())

	tests := []struct {
		name    string
		input   any
		wantErr string
	}{
		{
			name: "aligned_exact_array",
			input: &struct {
				V [1]byte `ssz-type:"bitvector" ssz-bitsize:"8"`
			}{V: [1]byte{0xaa}},
		},
		{
			name: "aligned_oversized_array",
			input: &struct {
				V [4]byte `ssz-type:"bitvector" ssz-bitsize:"8"`
			}{V: [4]byte{0xaa, 0, 0, 0}},
		},
		{
			// Slack beyond the encoded byte is not padding and must not be
			// inspected: only the last encoded byte carries padding bits.
			name: "aligned_oversized_array_dirty_slack",
			input: &struct {
				V [4]byte `ssz-type:"bitvector" ssz-bitsize:"8"`
			}{V: [4]byte{0xaa, 0xff, 0xff, 0xff}},
		},
		{
			name: "unaligned_clean_padding",
			input: &struct {
				V [2]byte `ssz-type:"bitvector" ssz-bitsize:"12"`
			}{V: [2]byte{0xff, 0x0f}},
		},
		{
			name: "unaligned_dirty_padding",
			input: &struct {
				V [2]byte `ssz-type:"bitvector" ssz-bitsize:"12"`
			}{V: [2]byte{0xff, 0x1f}},
			wantErr: "bitvector padding bits are not zero",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, marshalErr := ds.MarshalSSZ(tt.input)
			_, htrErr := ds.HashTreeRoot(tt.input)

			if tt.wantErr != "" {
				if marshalErr == nil || !strings.Contains(marshalErr.Error(), tt.wantErr) {
					t.Fatalf("MarshalSSZ error = %v, want %q", marshalErr, tt.wantErr)
				}
			} else if marshalErr != nil {
				t.Fatalf("MarshalSSZ: unexpected error: %v", marshalErr)
			}

			// The two paths must agree on which values are encodable; a root for
			// a value Marshal refuses to emit is internally inconsistent.
			if (marshalErr == nil) != (htrErr == nil) {
				t.Fatalf("marshal/HTR disagree: marshal err = %v, htr err = %v", marshalErr, htrErr)
			}
		})
	}
}

func TestMarshalDynamicVectorSizeError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test dynamic vector exceeding size limit
	input := struct {
		Data []struct {
			Value []uint8 `ssz-max:"10"`
		} `ssz-size:"2"`
	}{[]struct {
		Value []uint8 `ssz-max:"10"`
	}{{[]uint8{1}}, {[]uint8{2}}, {[]uint8{3}}}} // 3 elements when max is 2

	_, err := dynssz.MarshalSSZ(input)
	if err == nil {
		t.Error("expected error for dynamic vector exceeding size")
	}
}

func TestMarshalInvalidSizeError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type Uint32WithInvalidSize uint32
	uint32desc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Uint32WithInvalidSize(0)), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}
	uint32desc.Size = 8

	// Test dynamic vector exceeding size limit
	input := struct {
		Data Uint32WithInvalidSize
	}{Uint32WithInvalidSize(42)}

	_, err = dynssz.MarshalSSZ(input)
	if err == nil {
		t.Error("ssz length does not match expected length")
	}
}

func TestMarshalDynamicVectorAppendZeroPointer(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test dynamic vector with pointer elements needing zero padding
	input := struct {
		Data []*slug_DynStruct1 `ssz-size:"3"`
	}{[]*slug_DynStruct1{{true, []uint8{1}}}} // 1 element when size is 3

	buf, err := dynssz.MarshalSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(buf) == 0 {
		t.Error("buffer should not be empty")
	}
}

func TestMarshalListNilPointerElement(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test list with nil pointer element
	input := struct {
		Data []*slug_StaticStruct1 `ssz-max:"10"`
	}{[]*slug_StaticStruct1{nil, {true, []uint8{1, 2, 3}}, nil}}

	buf, err := dynssz.MarshalSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(buf) == 0 {
		t.Error("buffer should not be empty")
	}
}

func TestSizeSSZUint128(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for uint128
	input := struct {
		Value [16]byte `ssz-type:"uint128"`
	}{[16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if size != 16 {
		t.Errorf("expected size 16, got %d", size)
	}
}

func TestSizeSSZUint256(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for uint256
	input := struct {
		Value [32]byte `ssz-type:"uint256"`
	}{[32]byte{}}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if size != 32 {
		t.Errorf("expected size 32, got %d", size)
	}
}

func TestSizeSSZFastSszPath(t *testing.T) {
	dynssz := NewDynSsz(nil)
	// NoFastSsz = false to use FastSSZ path

	// Test with a type that implements FastSSZ and returns size
	input := &TestContainerWithFastSsz{
		Field0: 123,
		Field1: 456,
		Field2: true,
		Field3: 789,
	}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if size != 15 {
		t.Errorf("expected size 15, got %d", size)
	}
}

func TestSizeSSZDynamicSizerPath(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test with a type that implements DynamicSizer
	input := &TestContainerWithDynamicSsz{
		Field0: 123,
		Field1: 456,
		Field2: true,
		Field3: 789,
	}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if size != 15 {
		t.Errorf("expected size 15, got %d", size)
	}
}

func TestSizeSSZTypeWrapper(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for TypeWrapper
	type WrappedUint32List = TypeWrapper[struct {
		Data []uint32 `ssz-max:"1024"`
	}, []uint32]

	input := struct {
		Field WrappedUint32List
	}{
		WrappedUint32List{Data: []uint32{1, 2, 3, 4, 5}},
	}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 4 bytes offset + 5 * 4 bytes = 24
	if size != 24 {
		t.Errorf("expected size 24, got %d", size)
	}
}

func TestSizeSSZVectorShortLength(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for vector with elements shorter than declared size
	// This tests the appendZero path
	input := struct {
		Data []uint32 `ssz-size:"5"`
	}{[]uint32{1, 2, 3}} // Only 3 elements but declared as 5

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 5 * 4 bytes = 20
	if size != 20 {
		t.Errorf("expected size 20, got %d", size)
	}
}

func TestSizeSSZVectorStaticElements(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for vector with static elements (dataLen > 0)
	input := struct {
		Data [5]uint32
	}{[5]uint32{1, 2, 3, 4, 5}}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 5 * 4 bytes = 20
	if size != 20 {
		t.Errorf("expected size 20, got %d", size)
	}
}

func TestSizeSSZVectorEmptyStaticElements(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for empty vector with static elements (dataLen = 0)
	input := struct {
		Data []uint32 `ssz-size:"5"`
	}{[]uint32{}} // Empty slice but declared as vector of 5

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 5 * 4 bytes = 20
	if size != 20 {
		t.Errorf("expected size 20, got %d", size)
	}
}

func TestSizeSSZVectorDynamicElements(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for vector with dynamic elements
	input := struct {
		Data [][]uint32 `ssz-size:"3" ssz-max:"?,64"`
	}{[][]uint32{{1, 2}, {3, 4, 5}}} // 2 elements but declared as 3

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Container offset (4) + 3 * 4 bytes (offsets) + 2*4 bytes + 3*4 bytes + 0 bytes = 4 + 12 + 8 + 12 + 0 = 36
	if size != 36 {
		t.Errorf("expected size 36, got %d", size)
	}
}

func TestSizeSSZListDynamicElements(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for list with dynamic elements
	input := struct {
		Data [][]uint32 `ssz-max:"10,10"`
	}{[][]uint32{{1, 2}, {3, 4, 5}, {6}}}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Container offset (4) + 3 * 4 bytes (offsets) + 2*4 bytes + 3*4 bytes + 1*4 bytes = 4 + 12 + 8 + 12 + 4 = 40
	if size != 40 {
		t.Errorf("expected size 40, got %d", size)
	}
}

func TestSizeSSZListOfByteLists(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type byteLists struct {
		Data [][]byte `ssz-max:"10,4"`
	}

	input := byteLists{[][]byte{{1, 2}, {}, {3, 4, 5, 6}}}
	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Container offset (4) + 3 item offsets (12) + 2 + 0 + 4 bytes
	if size != 22 {
		t.Errorf("expected size 22, got %d", size)
	}

	// The streamed form sizes the items for its offsets and must agree with
	// the buffered form.
	bufResult, err := dynssz.MarshalSSZ(input)
	if err != nil {
		t.Fatalf("MarshalSSZ error: %v", err)
	}
	memWriter := bytes.NewBuffer(nil)
	if err := dynssz.MarshalSSZWriter(input, memWriter); err != nil {
		t.Fatalf("MarshalSSZWriter error: %v", err)
	}
	if len(bufResult) != size || !bytes.Equal(bufResult, memWriter.Bytes()) {
		t.Errorf("encoding mismatch: size %d, buffer %x, writer %x", size, bufResult, memWriter.Bytes())
	}

	// An item past its limit is refused with the item's path, as by the walk.
	tooLong := byteLists{[][]byte{{1}, {1, 2, 3, 4, 5}}}
	if _, err := dynssz.SizeSSZ(tooLong); err == nil || !strings.Contains(err.Error(), "Data[1]") {
		t.Errorf("expected a list length error at Data[1], got %v", err)
	}
	if err := dynssz.MarshalSSZWriter(tooLong, bytes.NewBuffer(nil)); err == nil {
		t.Error("expected MarshalSSZWriter to refuse an item past its limit")
	}
}

func TestSizeSSZListStaticElements(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for list with static elements
	input := struct {
		Data []uint64 `ssz-max:"10"`
	}{[]uint64{1, 2, 3}}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Container offset (4) + 3 * 8 bytes = 4 + 24 = 28
	if size != 28 {
		t.Errorf("expected size 28, got %d", size)
	}
}

func TestSizeSSZCompatibleUnion(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test size calculation for compatible union
	type TestUnion = CompatibleUnion[struct {
		Field1 uint32
		Field2 [8]uint8
	}]

	input := struct {
		Field TestUnion
	}{
		TestUnion{Variant: 1, Data: uint32(42)},
	}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 4 bytes offset + 1 byte selector + 4 bytes uint32 = 9
	if size != 9 {
		t.Errorf("expected size 9, got %d", size)
	}
}

func TestSizeSSZFastSszFallback(t *testing.T) {
	dynssz := NewDynSsz(nil)
	// Don't set NoFastSsz = true, but manually set CompatFlags to trigger fallback

	// Clear any cached types
	dynssz.GetTypeCache().RemoveAllTypes() //nolint:staticcheck // debugging aid under test

	// Set compat flag for a type that doesn't actually implement FastSSZ
	dynssz.GetTypeCache().CompatFlags["struct { Field0 uint64 }"] = ssztypes.SszCompatFlagFastsszSurface

	// Test with type that has CompatFlag but doesn't implement the interface
	input := struct {
		Field0 uint64
	}{123}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Should fallback to manual calculation: 8 bytes
	if size != 8 {
		t.Errorf("expected size 8, got %d", size)
	}
}

func TestSizeSSZDynamicSizerFallback(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Clear any cached types
	dynssz.GetTypeCache().RemoveAllTypes() //nolint:staticcheck // debugging aid under test

	// Set compat flag for DynamicSizer on a type that doesn't implement it
	dynssz.GetTypeCache().CompatFlags["struct { Field0 uint32 }"] = ssztypes.SszCompatFlagDynamicSizer

	// Test with type that has CompatFlag but doesn't implement the interface
	input := struct {
		Field0 uint32
	}{123}

	size, err := dynssz.SizeSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Should fallback to manual calculation: 4 bytes
	if size != 4 {
		t.Errorf("expected size 4, got %d", size)
	}
}

func TestMarshalEmptyDynamicList(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test empty dynamic list - buffer vs streaming should produce identical output
	// This tests the fix for the bug where non-seekable encoder incorrectly wrote
	// an offset for empty dynamic lists
	type DynamicElement struct {
		Value []uint8 `ssz-max:"10"`
	}

	input := struct {
		Static  uint32
		Dynamic []DynamicElement `ssz-max:"10"`
	}{
		Static:  42,
		Dynamic: []DynamicElement{}, // Empty dynamic list
	}

	// Marshal using buffer (seekable)
	bufResult, err := dynssz.MarshalSSZ(input)
	if err != nil {
		t.Fatalf("MarshalSSZ error: %v", err)
	}

	// Marshal using writer (non-seekable streaming)
	memWriter := bytes.NewBuffer(nil)
	err = dynssz.MarshalSSZWriter(input, memWriter)
	if err != nil {
		t.Fatalf("MarshalSSZWriter error: %v", err)
	}

	// Both methods must produce identical output
	if !bytes.Equal(bufResult, memWriter.Bytes()) {
		t.Errorf("Empty dynamic list encoding mismatch:\n  Buffer (seekable):  %x\n  Writer (streaming): %x",
			bufResult, memWriter.Bytes())
	}

	// Verify expected SSZ format: 4 bytes (Static) + 4 bytes (offset) = 8 bytes
	// The offset should point to position 8, where the empty list starts (and ends)
	expectedSSZ := []byte{
		0x2a, 0x00, 0x00, 0x00, // Static = 42
		0x08, 0x00, 0x00, 0x00, // Offset = 8 (pointing to end of fixed part)
	}
	if !bytes.Equal(bufResult, expectedSSZ) {
		t.Errorf("Expected SSZ: %x, got: %x", expectedSSZ, bufResult)
	}
}

// TestUnmarshalEmptyListIsNonNilSlice is a regression test for empty lists
// decoding to nil slices. SSZ encodes a nil slice and an empty (non-nil) slice
// identically, so unmarshal must always produce a non-nil empty slice. Lists of
// variable-size elements previously decoded to nil (unmarshalDynamicList) while
// lists of fixed-size elements decoded to an empty slice (unmarshalList), which
// is inconsistent and breaks consumers like json.Marshal (nil -> "null").
func TestUnmarshalEmptyListIsNonNilSlice(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type DynamicElement struct {
		Value []uint8 `ssz-max:"10"` // variable-size element
	}

	// Container holding fixed-element and dynamic-element lists, both as plain
	// slices and as pointers-to-slice. The pointer variants exercise the
	// GoTypeFlagIsPointer branch in unmarshalList/unmarshalDynamicList. Each is
	// populated with a non-nil empty slice before marshalling.
	type Container struct {
		Static     []uint32          `ssz-max:"10"` // fixed-size elements
		Dynamic    []DynamicElement  `ssz-max:"10"` // variable-size elements
		StaticPtr  *[]uint32         `ssz-max:"10"` // pointer to fixed-size element list
		DynamicPtr *[]DynamicElement `ssz-max:"10"` // pointer to variable-size element list
	}

	input := Container{
		Static:     []uint32{},
		Dynamic:    []DynamicElement{},
		StaticPtr:  &[]uint32{},
		DynamicPtr: &[]DynamicElement{},
	}

	buf, err := dynssz.MarshalSSZ(input)
	if err != nil {
		t.Fatalf("MarshalSSZ error: %v", err)
	}

	decoded := Container{}
	if err := dynssz.UnmarshalSSZ(&decoded, buf); err != nil {
		t.Fatalf("UnmarshalSSZ error: %v", err)
	}

	if decoded.Static == nil {
		t.Errorf("Static (fixed-size element list) decoded to nil, want non-nil empty slice")
	}
	if decoded.Dynamic == nil {
		t.Errorf("Dynamic (variable-size element list) decoded to nil, want non-nil empty slice")
	}
	if decoded.StaticPtr == nil || *decoded.StaticPtr == nil {
		t.Errorf("StaticPtr (pointer to fixed-size element list) decoded to nil, want non-nil empty slice")
	}
	if decoded.DynamicPtr == nil || *decoded.DynamicPtr == nil {
		t.Errorf("DynamicPtr (pointer to variable-size element list) decoded to nil, want non-nil empty slice")
	}
	if len(decoded.Static) != 0 || len(decoded.Dynamic) != 0 {
		t.Errorf("expected empty slices, got Static=%v Dynamic=%v", decoded.Static, decoded.Dynamic)
	}
}

func TestMarshalExtendedTypesDisabled(t *testing.T) {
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
			name:        "int16_disabled",
			input:       int16(42),
			expectedErr: "signed integers are not supported in SSZ",
		},
		{
			name:        "int32_disabled",
			input:       int32(42),
			expectedErr: "signed integers are not supported in SSZ",
		},
		{
			name:        "int64_disabled",
			input:       int64(42),
			expectedErr: "signed integers are not supported in SSZ",
		},
		{
			name:        "float32_disabled",
			input:       float32(3.14),
			expectedErr: "floating-point numbers are not supported in SSZ",
		},
		{
			name:        "float64_disabled",
			input:       float64(2.718),
			expectedErr: "floating-point numbers are not supported in SSZ",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dynssz.MarshalSSZ(tc.input)
			if err == nil {
				t.Errorf("expected error containing '%s', but got no error", tc.expectedErr)
			} else if !contains(err.Error(), tc.expectedErr) {
				t.Errorf("expected error containing '%s', but got: %v", tc.expectedErr, err)
			}
		})
	}
}

func TestMarshalExtendedTypesVerbose(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz(), WithVerbose(), WithLogCb(func(format string, args ...any) {}))

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.MarshalSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf, test.ssz):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.ssz)
			}
		})
	}
}

func TestMarshalExtendedTypesWriter(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			memWriter := bytes.NewBuffer(nil)
			err := dynssz.MarshalSSZWriter(test.payload, memWriter)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(memWriter.Bytes(), test.ssz):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, memWriter.Bytes(), test.ssz)
			}
		})
	}
}

func TestMarshalExtendedTypesNoFastSsz(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.MarshalSSZ(test.payload)

			switch {
			case test.ssz == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf, test.ssz):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.ssz)
			}
		})
	}
}

func TestDynamicEncoderError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	input := struct {
		F1 *TestContainerWithDynamicEncoderError
	}{}

	memWriter := bytes.NewBuffer(nil)
	err := dynssz.MarshalSSZWriter(input, memWriter)
	if err == nil {
		t.Error("expected error from DynamicEncoder")
	}
	if !contains(err.Error(), "test MarshalSSZEncoder error") {
		t.Errorf("expected MarshalSSZEncoder error, got: %v", err)
	}
}

func TestDynamicEncoderSeekablePrefersDynamicMarshal(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	input := struct {
		Field0 uint32
		Field1 TestContainerWithDynamicEncoderAndMarshaler
	}{42, TestContainerWithDynamicEncoderAndMarshaler{Field0: 1, Field1: 2, Field2: true, Field3: 4}}

	buf, err := dynssz.MarshalSSZ(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(buf) == 0 {
		t.Error("buffer should not be empty")
	}

	memWriter := bytes.NewBuffer(nil)
	err = dynssz.MarshalSSZWriter(input, memWriter)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(buf, memWriter.Bytes()) {
		t.Errorf("seekable and non-seekable results differ: %x vs %x", buf, memWriter.Bytes())
	}
}

func TestDynamicEncoderInterfaceFallback(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type FakeEncoder struct {
		ID uint32
	}

	type Container struct {
		Value FakeEncoder
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	fieldDesc := typeDesc.ContainerDesc.Fields[0].Type
	fieldDesc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicEncoder

	buf, err := dynssz.MarshalSSZ(Container{Value: FakeEncoder{ID: 42}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(buf) == 0 {
		t.Error("buffer should not be empty")
	}
}

func TestDynamicMarshalerInterfaceFallback(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type FakeMarshaler struct {
		ID uint32
	}

	type Container struct {
		Value FakeMarshaler
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	fieldDesc := typeDesc.ContainerDesc.Fields[0].Type
	fieldDesc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicMarshaler

	buf, err := dynssz.MarshalSSZ(Container{Value: FakeMarshaler{ID: 42}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(buf) == 0 {
		t.Error("buffer should not be empty")
	}
}

func TestMarshalTimeTypeAssertionFailure(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type FakeTime struct {
		ID uint64
	}

	type Container struct {
		Value FakeTime
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	fieldDesc := typeDesc.ContainerDesc.Fields[0].Type
	fieldDesc.SszType = ssztypes.SszUint64Type
	fieldDesc.GoTypeFlags |= ssztypes.GoTypeFlagIsTime

	_, err = dynssz.MarshalSSZTo(Container{Value: FakeTime{ID: 42}}, make([]byte, 0, 100))
	if err == nil {
		t.Error("expected error for non-time.Time type")
	}
	if !contains(err.Error(), "time.Time type expected") {
		t.Errorf("expected 'time.Time type expected' error, got: %v", err)
	}
}

func TestMarshalOptionalError(t *testing.T) {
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

	_, err = dynssz.MarshalSSZTo(Container{Opt: &Inner{Value: 42}}, make([]byte, 0, 100))
	if err == nil {
		t.Error("expected error for optional with invalid inner type")
	}
}

// TestOptionalListEquivalentToListMax verifies that the optional-list SSZ
// type produces the same encoding, size, and hash tree root as a canonical
// List[T, 1] (i.e. []T with ssz-max:"1"). It also exercises round-trip
// marshal/unmarshal for both nil and non-nil pointer states and ensures the
// type works without WithExtendedTypes().
func TestOptionalListEquivalentToListMax(t *testing.T) {
	type optStatic struct {
		Opt *uint32 `ssz-type:"optional-list"`
	}
	type listStatic struct {
		Opt []uint32 `ssz-max:"1"`
	}
	type dynInner struct {
		Data []byte `ssz-max:"32"`
	}
	type optDynamic struct {
		Opt *dynInner `ssz-type:"optional-list"`
	}
	type listDynamic struct {
		Opt []dynInner `ssz-max:"1"`
	}

	u32 := uint32(1337)
	staticVal := &optStatic{Opt: &u32}
	staticEquiv := &listStatic{Opt: []uint32{u32}}
	staticNil := &optStatic{Opt: nil}
	staticEmpty := &listStatic{Opt: nil}

	dynVal := &optDynamic{Opt: &dynInner{Data: []byte{1, 2, 3, 4, 5}}}
	dynEquiv := &listDynamic{Opt: []dynInner{{Data: []byte{1, 2, 3, 4, 5}}}}
	dynNil := &optDynamic{Opt: nil}
	dynEmpty := &listDynamic{Opt: nil}

	cases := []struct {
		name      string
		optVal    any
		listVal   any
		decodeOpt func() any
		expectNil bool
	}{
		{"static_value", staticVal, staticEquiv, func() any { return new(optStatic) }, false},
		{"static_nil", staticNil, staticEmpty, func() any { return new(optStatic) }, true},
		{"dynamic_value", dynVal, dynEquiv, func() any { return new(optDynamic) }, false},
		{"dynamic_nil", dynNil, dynEmpty, func() any { return new(optDynamic) }, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Optional-list must work without extended types — it's canonical SSZ.
			ds := NewDynSsz(nil)

			optBuf, err := ds.MarshalSSZ(tc.optVal)
			if err != nil {
				t.Fatalf("MarshalSSZ(optional-list): %v", err)
			}
			listBuf, err := ds.MarshalSSZ(tc.listVal)
			if err != nil {
				t.Fatalf("MarshalSSZ(list ssz-max:1): %v", err)
			}
			if !bytes.Equal(optBuf, listBuf) {
				t.Errorf("encoding mismatch:\n  optional-list: 0x%x\n  list[T,1]:     0x%x", optBuf, listBuf)
			}

			optSize, err := ds.SizeSSZ(tc.optVal)
			if err != nil {
				t.Fatalf("SizeSSZ(optional-list): %v", err)
			}
			if optSize != len(optBuf) {
				t.Errorf("SizeSSZ %d != marshal length %d", optSize, len(optBuf))
			}

			optRoot, err := ds.HashTreeRoot(tc.optVal)
			if err != nil {
				t.Fatalf("HashTreeRoot(optional-list): %v", err)
			}
			listRoot, err := ds.HashTreeRoot(tc.listVal)
			if err != nil {
				t.Fatalf("HashTreeRoot(list ssz-max:1): %v", err)
			}
			if optRoot != listRoot {
				t.Errorf("hash tree root mismatch:\n  optional-list: 0x%x\n  list[T,1]:     0x%x", optRoot, listRoot)
			}

			decoded := tc.decodeOpt()
			if err := ds.UnmarshalSSZ(decoded, optBuf); err != nil {
				t.Fatalf("UnmarshalSSZ: %v", err)
			}
			decodedField := reflect.ValueOf(decoded).Elem().Field(0)
			if tc.expectNil {
				if !decodedField.IsNil() {
					t.Errorf("expected nil pointer after unmarshal of empty payload, got %#v", decodedField.Interface())
				}
			} else if !reflect.DeepEqual(reflect.ValueOf(tc.optVal).Elem().Interface(), reflect.ValueOf(decoded).Elem().Interface()) {
				t.Errorf("round-trip mismatch:\n  original: %#v\n  decoded:  %#v", tc.optVal, decoded)
			}
		})
	}
}

// TestOptionalListMarshalVerbose exercises the verbose-logging branch in
// marshalOptionalList.
func TestOptionalListMarshalVerbose(t *testing.T) {
	type Inner struct {
		Data []byte `ssz-max:"32"`
	}
	type Container struct {
		Opt *Inner `ssz-type:"optional-list"`
	}

	ds := NewDynSsz(nil, WithVerbose(), WithLogCb(func(string, ...any) {}), WithNoFastSsz())
	if _, err := ds.MarshalSSZ(Container{Opt: &Inner{Data: []byte{1, 2, 3}}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := ds.MarshalSSZ(Container{Opt: nil}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestOptionalListInnerMarshalError verifies marshalOptionalList propagates
// errors from marshaling the inner element and tags them with the "[0]" path
// to match how list[T,1] reports element errors.
//
// The inner type's SizeSSZ succeeds (returning 8) so the precomputed-size
// step in MarshalSSZ doesn't trip; MarshalSSZTo then fails, exercising both
// the error-wrap inside marshalOptionalList and the dispatcher's case.
func TestOptionalListInnerMarshalError(t *testing.T) {
	type Container struct {
		Opt *TestContainerWithMarshalError `ssz-type:"optional-list"`
	}

	ds := NewDynSsz(nil)
	_, err := ds.MarshalSSZ(Container{Opt: &TestContainerWithMarshalError{Field0: 42}})
	if err == nil {
		t.Fatal("expected error from inner marshal failure")
	}
	if !contains(err.Error(), "[0]") {
		t.Errorf("expected error path to contain '[0]', got: %v", err)
	}
}

// TestOptionalListPointerRequired verifies that ssz-type:"optional-list"
// on a non-pointer field is rejected by the type cache.
func TestOptionalListPointerRequired(t *testing.T) {
	type bad struct {
		Opt uint32 `ssz-type:"optional-list"`
	}
	ds := NewDynSsz(nil)
	_, err := ds.MarshalSSZ(bad{Opt: 1})
	if err == nil {
		t.Fatal("expected error for non-pointer optional-list, got nil")
	}
	if !contains(err.Error(), "pointer types") {
		t.Errorf("expected pointer-type error, got: %v", err)
	}
}

func TestMarshalBigIntTypeAssertionFailure(t *testing.T) {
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

	_, err = dynssz.MarshalSSZTo(Container{Value: FakeBigInt{ID: 42}}, make([]byte, 0, 100))
	if err == nil {
		t.Error("expected error for non-big.Int type")
	}
	if !contains(err.Error(), "big.Int type expected") {
		t.Errorf("expected 'big.Int type expected' error, got: %v", err)
	}
}

func TestMarshalContainerNonSeekableDynamicFieldError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type DynElem struct {
		Value uint32
	}

	type Container struct {
		Static  uint32
		Dynamic []DynElem `ssz-max:"10"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	listDesc := typeDesc.ContainerDesc.Fields[1].Type
	listDesc.ElemDesc.SszType = ssztypes.SszCustomType
	listDesc.ElemDesc.SszCompatFlags = 0
	listDesc.ElemDesc.Size = 0
	listDesc.ElemDesc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic

	memWriter := bytes.NewBuffer(nil)
	err = dynssz.MarshalSSZWriter(Container{Static: 42, Dynamic: []DynElem{{Value: 1}}}, memWriter)
	if err == nil {
		t.Error("expected error for non-seekable dynamic field size error")
	}
}

func TestMarshalDynamicVectorNonSeekableSizeError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type DynElem struct {
		Value uint32
	}

	type Container struct {
		Data []DynElem `ssz-size:"2"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	vecDesc := typeDesc.ContainerDesc.Fields[0].Type
	vecDesc.ElemDesc.SszType = ssztypes.SszCustomType
	vecDesc.ElemDesc.SszCompatFlags = 0
	vecDesc.ElemDesc.Size = 0
	vecDesc.ElemDesc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic

	memWriter := bytes.NewBuffer(nil)
	err = dynssz.MarshalSSZWriter(Container{Data: []DynElem{{Value: 1}, {Value: 2}}}, memWriter)
	if err == nil {
		t.Error("expected error for non-seekable dynamic vector size error")
	}
}

func TestMarshalDynamicVectorNonSeekableZeroElementSizeError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type DynElem struct {
		Value uint32
	}

	type Container struct {
		Data []DynElem `ssz-size:"3"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	vecDesc := typeDesc.ContainerDesc.Fields[0].Type
	elemDescCopy := *vecDesc.ElemDesc
	elemDescCopy.SszType = ssztypes.SszCustomType
	elemDescCopy.SszCompatFlags = 0
	elemDescCopy.Size = 0
	elemDescCopy.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
	vecDesc.ElemDesc = &elemDescCopy

	memWriter := bytes.NewBuffer(nil)
	err = dynssz.MarshalSSZWriter(Container{Data: []DynElem{}}, memWriter)
	if err == nil {
		t.Error("expected error for non-seekable dynamic vector zero element size error")
	}
}

func TestMarshalDynamicVectorZeroElementMarshalError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type DynElem struct {
		Value uint32
	}

	type Container struct {
		Data []DynElem `ssz-size:"3"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	vecDesc := typeDesc.ContainerDesc.Fields[0].Type
	vecDesc.ElemDesc.SszType = ssztypes.SszCustomType
	vecDesc.ElemDesc.SszCompatFlags = 0
	vecDesc.ElemDesc.Size = 0
	vecDesc.ElemDesc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic

	_, err = dynssz.MarshalSSZTo(Container{Data: []DynElem{}}, make([]byte, 0, 100))
	if err == nil {
		t.Error("expected error for dynamic vector zero element marshal error")
	}
}

func TestMarshalDynamicListNonSeekableSizeError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type DynElem struct {
		Value uint32
	}

	type Container struct {
		Data []DynElem `ssz-max:"10"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	listDesc := typeDesc.ContainerDesc.Fields[0].Type
	elemDescCopy := *listDesc.ElemDesc
	elemDescCopy.SszType = ssztypes.SszCustomType
	elemDescCopy.SszCompatFlags = 0
	elemDescCopy.Size = 0
	elemDescCopy.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
	listDesc.ElemDesc = &elemDescCopy

	ctx := reflection.NewReflectionCtx(nil, nil, false, true, false, 0)
	encoder := sszutils.NewStreamEncoder(bytes.NewBuffer(nil), 0)
	data := []DynElem{{Value: 1}, {Value: 2}}
	err = ctx.MarshalSSZ(listDesc, reflect.ValueOf(data), encoder)
	if err == nil {
		t.Error("expected error for non-seekable dynamic list size error")
	}
}

func TestMarshalUnionMarshalTypeError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type UnionVariant struct {
		Field1 uint32
	}

	type TestUnion = CompatibleUnion[UnionVariant]
	type Container struct {
		Field0 uint16
		Field1 TestUnion
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	unionDesc := typeDesc.ContainerDesc.Fields[1].Type
	variantDesc := unionDesc.UnionVariants[1]
	variantDesc.SszType = ssztypes.SszCustomType
	variantDesc.SszCompatFlags = 0

	input := Container{
		Field0: 0x1234,
		Field1: TestUnion{Variant: 1, Data: UnionVariant{Field1: 42}},
	}
	_, err = dynssz.MarshalSSZTo(input, make([]byte, 0, 100))
	if err == nil {
		t.Error("expected error for union marshal type error")
	}
}

func TestCustomFallbackMarshal(t *testing.T) {
	type TestStruct struct {
		ID uint32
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
	structDesc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicUnmarshaler

	_, err = dynssz.MarshalSSZ(&TestContainer{})
	if err == nil {
		t.Fatalf("Expected error, got nil")
	}
}

func TestViewMarshaler(t *testing.T) {
	// Test DynamicViewMarshaler interface via MarshalSSZWriter (non-seekable encoder)
	// The non-seekable path calls MarshalSSZDynView
	// Expected SSZ: uint64(123) + uint32(456) = 8 + 4 = 12 bytes
	// Little endian: 0x7b00000000000000 + 0xc8010000
	expectedSSZ := fromHex("0x7b00000000000000c8010000")

	testCases := []struct {
		name        string
		view        any
		expectError string
	}{
		{
			name: "ViewMarshaler_Success",
			view: (*TestViewType1)(nil),
		},
		{
			name:        "ViewMarshaler_Error",
			view:        (*TestViewType2)(nil),
			expectError: "test view encoder error",
		},
		{
			name: "ViewMarshaler_NoCodeForView_FallbackToReflection",
			view: (*TestViewTypeUnknown)(nil),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ds := NewDynSsz(nil)
			container := TestContainerWithViewMarshaler{Field0: 123, Field1: 456}
			var buf bytes.Buffer
			err := ds.MarshalSSZWriter(&container, &buf, WithViewDescriptor(tc.view))

			if tc.expectError != "" {
				if err == nil {
					t.Errorf("expected error containing '%s', but got no error", tc.expectError)
				} else if !contains(err.Error(), tc.expectError) {
					t.Errorf("expected error containing '%s', but got: %v", tc.expectError, err)
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				} else if !bytes.Equal(buf.Bytes(), expectedSSZ) {
					t.Errorf("expected SSZ %x, got %x", expectedSSZ, buf.Bytes())
				}
			}
		})
	}
}

func TestViewEncoder(t *testing.T) {
	// Test DynamicViewEncoder interface via MarshalSSZ (seekable encoder)
	// The seekable path calls MarshalSSZEncoderView first
	// Expected SSZ: uint64(123) + uint32(456) = 8 + 4 = 12 bytes
	// Little endian: 0x7b00000000000000 + 0xc8010000
	expectedSSZ := fromHex("0x7b00000000000000c8010000")

	testCases := []struct {
		name        string
		view        any
		expectError string
	}{
		{
			name: "ViewEncoder_Success",
			view: (*TestViewType1)(nil),
		},
		{
			name:        "ViewEncoder_Error",
			view:        (*TestViewType2)(nil),
			expectError: "test view marshaler error",
		},
		{
			name: "ViewEncoder_NoCodeForView_FallbackToReflection",
			view: (*TestViewTypeUnknown)(nil),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ds := NewDynSsz(nil)
			container := TestContainerWithViewMarshaler{Field0: 123, Field1: 456}
			data, err := ds.MarshalSSZ(&container, WithViewDescriptor(tc.view))

			if tc.expectError != "" {
				if err == nil {
					t.Errorf("expected error containing '%s', but got no error", tc.expectError)
				} else if !contains(err.Error(), tc.expectError) {
					t.Errorf("expected error containing '%s', but got: %v", tc.expectError, err)
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				} else if !bytes.Equal(data, expectedSSZ) {
					t.Errorf("expected SSZ %x, got %x", expectedSSZ, data)
				}
			}
		})
	}
}

// A static ssz-max on a big.Int must be enforced at marshal time.
func TestMarshalBigIntMax(t *testing.T) {
	ds := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())
	type T struct {
		N big.Int `ssz-max:"2"`
	}

	if _, err := ds.MarshalSSZ(&T{N: *big.NewInt(0xff)}); err != nil {
		t.Fatalf("value within max should marshal: %v", err)
	}
	if _, err := ds.MarshalSSZ(&T{N: *big.NewInt(0xfffff)}); err == nil {
		t.Error("expected error for big.Int exceeding ssz-max")
	}
}

// The marshal-side validation checks must hold on their own: the public entry
// points compute the size first (which enforces the same rules), but direct
// engine calls and the non-seekable container path reach the marshalers
// without a prior size pass.
func TestMarshalDirectValidationErrors(t *testing.T) {
	ds := NewDynSsz(nil, WithNoFastSsz(), WithExtendedTypes())
	ctx := reflection.NewReflectionCtx(ds, nil, false, true, false, 0)

	fieldDesc := func(v any) *ssztypes.TypeDescriptor {
		t.Helper()
		desc, err := ds.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(v), nil, nil, nil)
		if err != nil {
			t.Fatalf("descriptor: %v", err)
		}
		return desc.ContainerDesc.Fields[0].Type
	}

	t.Run("ListOverLimit", func(t *testing.T) {
		type C struct {
			L []uint64 `ssz-max:"2"`
		}
		enc := sszutils.NewBufferEncoder(make([]byte, 0, 64))
		err := ctx.MarshalSSZ(fieldDesc(C{}), reflect.ValueOf([]uint64{1, 2, 3}), enc)
		if err == nil {
			t.Fatal("expected list length error")
		}
	})

	t.Run("DynamicListOverLimit", func(t *testing.T) {
		type E struct {
			B []byte `ssz-max:"8"`
		}
		type C struct {
			L []E `ssz-max:"2"`
		}
		enc := sszutils.NewBufferEncoder(make([]byte, 0, 64))
		err := ctx.MarshalSSZ(fieldDesc(C{}), reflect.ValueOf([]E{{}, {}, {}}), enc)
		if err == nil {
			t.Fatal("expected dynamic list length error")
		}
	})

	t.Run("StreamContainerOffsetSizeError", func(t *testing.T) {
		// Non-seekable encoders compute each dynamic field's size up front for
		// the offset; an over-limit list surfaces there.
		type C struct {
			A uint64
			L []uint64 `ssz-max:"2"`
		}
		desc, err := ds.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(C{}), nil, nil, nil)
		if err != nil {
			t.Fatalf("descriptor: %v", err)
		}
		enc := sszutils.NewStreamEncoder(bytes.NewBuffer(nil), 0)
		err = ctx.MarshalSSZ(desc, reflect.ValueOf(C{A: 1, L: []uint64{1, 2, 3}}), enc)
		if err == nil {
			t.Fatal("expected offset size error")
		}
		if !contains(err.Error(), "L:o") {
			t.Errorf("expected offset error path, got: %v", err)
		}
	})

	t.Run("UnionInvalidVariant", func(t *testing.T) {
		type U = CompatibleUnion[struct {
			V1 uint32
			V2 uint64
		}]
		type C struct {
			U U
		}
		enc := sszutils.NewBufferEncoder(make([]byte, 0, 64))
		err := ctx.MarshalSSZ(fieldDesc(C{}), reflect.ValueOf(U{Variant: 99, Data: uint32(1)}), enc)
		if err == nil {
			t.Fatal("expected invalid variant error")
		}
	})

	t.Run("UnionNilData", func(t *testing.T) {
		type U = CompatibleUnion[struct {
			V1 uint32
			V2 uint64
		}]
		type C struct {
			U U
		}
		enc := sszutils.NewBufferEncoder(make([]byte, 0, 64))
		err := ctx.MarshalSSZ(fieldDesc(C{}), reflect.ValueOf(U{Variant: 1, Data: nil}), enc)
		if err == nil {
			t.Fatal("expected nil data error")
		}
	})

	t.Run("UnionTypeMismatch", func(t *testing.T) {
		type U = CompatibleUnion[struct {
			V1 uint32
			V2 uint64
		}]
		type C struct {
			U U
		}
		enc := sszutils.NewBufferEncoder(make([]byte, 0, 64))
		err := ctx.MarshalSSZ(fieldDesc(C{}), reflect.ValueOf(U{Variant: 1, Data: "wrong"}), enc)
		if err == nil {
			t.Fatal("expected type mismatch error")
		}
	})

	t.Run("BigIntOverLimit", func(t *testing.T) {
		type C struct {
			N big.Int `ssz-max:"2"`
		}
		enc := sszutils.NewBufferEncoder(make([]byte, 0, 64))
		err := ctx.MarshalSSZ(fieldDesc(C{}), reflect.ValueOf(*big.NewInt(0xfffff)), enc)
		if err == nil {
			t.Fatal("expected big.Int limit error")
		}
	})
}

// TestOversizedArrayOfDynamicElements serializes a Go array that is longer
// than the declared vector length and holds variable-size elements. Only the
// declared length is encoded, sized and hashed, on the buffer and the stream
// path alike, and the encoding decodes back.
func TestOversizedArrayOfDynamicElements(t *testing.T) {
	type elem struct {
		L []uint64 `ssz-max:"4"`
	}
	type pointers struct {
		F [8]*elem `ssz-size:"4"`
	}
	type values struct {
		F [8]elem `ssz-size:"4"`
	}

	ds := NewDynSsz(nil)

	check := func(t *testing.T, value any, fresh any) {
		t.Helper()
		data, err := ds.MarshalSSZ(value)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		// container offset + 4 element offsets + 4 elements of (offset + uint64)
		if want := 4 + 4*4 + 4*12; len(data) != want {
			t.Fatalf("encoded %d bytes, want %d", len(data), want)
		}
		size, err := ds.SizeSSZ(value)
		if err != nil {
			t.Fatalf("size: %v", err)
		}
		if size != len(data) {
			t.Fatalf("SizeSSZ = %d, len = %d", size, len(data))
		}
		var streamed bytes.Buffer
		if err = ds.MarshalSSZWriter(value, &streamed); err != nil {
			t.Fatalf("marshal writer: %v", err)
		}
		if !bytes.Equal(streamed.Bytes(), data) {
			t.Fatalf("writer bytes differ: %x != %x", streamed.Bytes(), data)
		}
		if err = ds.UnmarshalSSZ(fresh, data); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		again, err := ds.MarshalSSZ(fresh)
		if err != nil {
			t.Fatalf("re-marshal: %v", err)
		}
		if !bytes.Equal(again, data) {
			t.Fatalf("round trip differs: %x != %x", again, data)
		}
		root, err := ds.HashTreeRoot(value)
		if err != nil {
			t.Fatalf("hash: %v", err)
		}
		tree, err := ds.GetTree(value)
		if err != nil {
			t.Fatalf("tree: %v", err)
		}
		if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, root[:]) {
			t.Fatalf("tree root %x != hash %x", treeRoot, root)
		}
	}

	t.Run("pointer elements", func(t *testing.T) {
		var v pointers
		for i := range v.F {
			v.F[i] = &elem{L: []uint64{uint64(i)}}
		}
		check(t, &v, &pointers{})
	})
	t.Run("value elements", func(t *testing.T) {
		var v values
		for i := range v.F {
			v.F[i] = elem{L: []uint64{uint64(i)}}
		}
		check(t, &v, &values{})
	})
}

// partialHashCustom is a custom type that serves hashing only.
type partialHashCustom struct{ V uint64 }

func (c *partialHashCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(c.V)
	return nil
}

type partialHashHolder struct {
	N uint64
	C partialHashCustom `ssz-type:"custom"`
}

// partialCodecCustom is a custom type that serves everything but hashing.
type partialCodecCustom struct{ V uint64 }

func (c *partialCodecCustom) SizeSSZDyn(sszutils.DynamicSpecs) int { return 8 }

func (c *partialCodecCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return binary.LittleEndian.AppendUint64(buf, c.V), nil
}

func (c *partialCodecCustom) UnmarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) error {
	if len(buf) != 8 {
		return sszutils.ErrUnexpectedEOF
	}
	c.V = binary.LittleEndian.Uint64(buf)
	return nil
}

type partialCodecHolder struct {
	N uint64
	C partialCodecCustom `ssz-type:"custom"`
}

// partialSizerCustom is a custom type that serves sizing only.
type partialSizerCustom struct{ V uint64 }

func (c *partialSizerCustom) SizeSSZDyn(sszutils.DynamicSpecs) int { return 8 }

type partialSizerHolder struct {
	N uint64
	C partialSizerCustom `ssz-type:"custom"`
}

// partialCodecSSZ is partialCodecHolder{N: 1, C: {V: 2}} serialized.
var partialCodecSSZ = fromHex("0x01000000000000000c0000000200000000000000")

// partialMarshalCustom is a variable-size custom type with a marshaler and no
// sizer, which marshaling takes as well.
type partialMarshalCustom struct{ V uint64 }

func (c *partialMarshalCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return binary.LittleEndian.AppendUint64(buf, c.V), nil
}

type partialMarshalHolder struct {
	N uint64
	C partialMarshalCustom `ssz-type:"custom"`
}

// A custom type is marshaled through its marshaler, and one without a
// marshaler fails the marshal that reaches it.
func TestPartialCustomMarshal(t *testing.T) {
	ds := NewDynSsz(nil)

	data, err := ds.MarshalSSZ(&partialCodecHolder{N: 1, C: partialCodecCustom{V: 2}})
	if err != nil || !bytes.Equal(data, partialCodecSSZ) {
		t.Fatalf("custom type with a marshaler: %x, %v", data, err)
	}
	var stream bytes.Buffer
	err = ds.MarshalSSZWriter(&partialCodecHolder{N: 1, C: partialCodecCustom{V: 2}}, &stream)
	if err != nil || !bytes.Equal(stream.Bytes(), partialCodecSSZ) {
		t.Fatalf("custom type with a marshaler, streamed: %x, %v", stream.Bytes(), err)
	}

	// Marshaling takes the sizer as well: the value is sized before it is
	// marshaled, into a buffer and to a stream.
	unsized := &partialMarshalHolder{N: 1, C: partialMarshalCustom{V: 2}}
	_, err = ds.MarshalSSZ(unsized)
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "partialMarshalCustom has no fastssz or dynssz sizer") {
		t.Errorf("custom type without a sizer: err = %v", err)
	}
	_, err = ds.MarshalSSZTo(unsized, nil)
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "partialMarshalCustom has no fastssz or dynssz sizer") {
		t.Errorf("custom type without a sizer, appended: err = %v", err)
	}
	err = ds.MarshalSSZWriter(unsized, &bytes.Buffer{})
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "partialMarshalCustom has no fastssz or dynssz sizer") {
		t.Errorf("custom type without a sizer, streamed: err = %v", err)
	}

	_, err = ds.MarshalSSZ(&partialSizerHolder{})
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "C: ") || !strings.Contains(err.Error(), "partialSizerCustom has no fastssz or dynssz marshaler") {
		t.Errorf("custom type without a marshaler: err = %v", err)
	}
	err = ds.MarshalSSZWriter(&partialSizerHolder{}, &bytes.Buffer{})
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "has no fastssz or dynssz marshaler") {
		t.Errorf("custom type without a marshaler, streamed: err = %v", err)
	}
}

// A descriptor of no known SSZ type is refused where it is marshaled.
func TestUnknownTypeMarshal(t *testing.T) {
	type TestStruct struct {
		ID uint32
	}

	type TestContainer struct {
		Data TestStruct
	}

	ds := NewDynSsz(nil)

	typeDesc, err := ds.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(TestContainer{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}
	typeDesc.ContainerDesc.Fields[0].Type.SszType = ssztypes.SszType(255)

	_, err = ds.MarshalSSZ(&TestContainer{})
	if !errors.Is(err, sszutils.ErrNotImplemented) || !strings.Contains(err.Error(), "unknown type") {
		t.Fatalf("err = %v, want the unknown type refusal", err)
	}
}

// partialViewCustom is a custom type that serves hashing only, and only under
// the view partialViewSchema.
type partialViewCustom struct{ V uint64 }

func (c *partialViewCustom) HashTreeRootWithDynView(view any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	if _, ok := view.(*partialViewSchema); !ok {
		return nil
	}
	return func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
		hh.PutUint64(c.V)
		return nil
	}
}

type partialViewSchema struct{ V uint64 }

type partialViewHolder struct {
	N uint64
	C partialViewCustom
}

type partialViewHolderSchema struct {
	N uint64
	C partialViewSchema `ssz-type:"custom" ssz-size:"8"`
}

// partialBakedCustom is a custom type with a spec-aware hasher and static
// methods for everything else.
type partialBakedCustom struct{ V uint64 }

func (c *partialBakedCustom) SizeSSZ() int { return 8 }

func (c *partialBakedCustom) MarshalSSZTo(buf []byte) ([]byte, error) {
	return binary.LittleEndian.AppendUint64(buf, c.V), nil
}

func (c *partialBakedCustom) UnmarshalSSZ(buf []byte) error {
	if len(buf) != 8 {
		return sszutils.ErrUnexpectedEOF
	}
	c.V = binary.LittleEndian.Uint64(buf)
	return nil
}

func (c *partialBakedCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(c.V)
	return nil
}

type partialBakedHolder struct {
	N uint64
	C partialBakedCustom `ssz-type:"custom" ssz-max:"4" dynssz-max:"PARTIAL_BAKED_MAX"`
}

// A custom type under a view is reached through its view methods only, and
// one without a view marshaler fails the marshal that reaches it.
func TestPartialViewCustomMarshal(t *testing.T) {
	for _, ds := range []*DynSsz{NewDynSsz(nil), NewDynSsz(nil, WithNoDelegation())} {
		_, err := ds.MarshalSSZ(&partialViewHolder{}, WithViewDescriptor((*partialViewHolderSchema)(nil)))
		if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "partialViewCustom has no view marshaler to serve view reflection_test.partialViewSchema") {
			t.Errorf("view custom type without a view marshaler: err = %v", err)
		}
	}
}

// A static method bakes its size and limit tags in, so it serves a custom
// type only where the spec resolves them as declared; where it does not, the
// operation fails.
func TestPartialCustomStaticMethodsUnderSpec(t *testing.T) {
	value := &partialBakedHolder{N: 1, C: partialBakedCustom{V: 2}}

	ds := NewDynSsz(map[string]any{"PARTIAL_BAKED_MAX": uint64(4)})
	data, err := ds.MarshalSSZ(value)
	if err != nil || !bytes.Equal(data, partialCodecSSZ) {
		t.Fatalf("spec value as declared: %x, %v", data, err)
	}

	ds = NewDynSsz(map[string]any{"PARTIAL_BAKED_MAX": uint64(8)})
	if _, err = ds.HashTreeRoot(value); err != nil {
		t.Fatalf("spec-aware hasher under a differing spec value: %v", err)
	}
	_, err = ds.SizeSSZ(value)
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "partialBakedCustom has no fastssz or dynssz sizer (a static method is left out") {
		t.Errorf("static sizer under a differing spec value: err = %v", err)
	}
	err = ds.UnmarshalSSZ(&partialBakedHolder{}, partialCodecSSZ)
	if !errors.Is(err, sszutils.ErrMissingInterface) || !strings.Contains(err.Error(), "partialBakedCustom has no fastssz or dynssz unmarshaler (a static method is left out") {
		t.Errorf("static unmarshaler under a differing spec value: err = %v", err)
	}
}

// streamPathCalls records which method served a value of the streamPath types.
var streamPathCalls []string

// streamPathSmall, streamPathLarge and streamPathList each carry a static
// buffer method and a streaming method: a fixed size within
// ssztypes.StreamBufferLimit, a fixed size above it, and a variable size that
// is within the limit or above it by value.
type streamPathSmall struct{ D [32]byte }

func (v *streamPathSmall) SizeSSZ() int { return len(v.D) }
func (v *streamPathSmall) MarshalSSZTo(buf []byte) ([]byte, error) {
	streamPathCalls = append(streamPathCalls, "small:static")
	return append(buf, v.D[:]...), nil
}
func (v *streamPathSmall) UnmarshalSSZ(buf []byte) error {
	streamPathCalls = append(streamPathCalls, "small:static")
	copy(v.D[:], buf)
	return nil
}
func (v *streamPathSmall) MarshalSSZEncoder(_ sszutils.DynamicSpecs, enc sszutils.Encoder) error {
	streamPathCalls = append(streamPathCalls, "small:stream")
	enc.EncodeBytes(v.D[:])
	return nil
}
func (v *streamPathSmall) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, dec sszutils.Decoder) error {
	streamPathCalls = append(streamPathCalls, "small:stream")
	_, err := dec.DecodeBytes(v.D[:])
	return err
}

type streamPathLarge struct {
	D [ssztypes.StreamBufferLimit + 1]byte
}

func (v *streamPathLarge) SizeSSZ() int { return len(v.D) }
func (v *streamPathLarge) MarshalSSZTo(buf []byte) ([]byte, error) {
	streamPathCalls = append(streamPathCalls, "large:static")
	return append(buf, v.D[:]...), nil
}
func (v *streamPathLarge) UnmarshalSSZ(buf []byte) error {
	streamPathCalls = append(streamPathCalls, "large:static")
	copy(v.D[:], buf)
	return nil
}
func (v *streamPathLarge) MarshalSSZEncoder(_ sszutils.DynamicSpecs, enc sszutils.Encoder) error {
	streamPathCalls = append(streamPathCalls, "large:stream")
	enc.EncodeBytes(v.D[:])
	return nil
}
func (v *streamPathLarge) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, dec sszutils.Decoder) error {
	streamPathCalls = append(streamPathCalls, "large:stream")
	_, err := dec.DecodeBytes(v.D[:])
	return err
}

type streamPathList struct {
	D []byte `ssz-max:"4096"`
}

func (v *streamPathList) SizeSSZ() int { return len(v.D) }
func (v *streamPathList) MarshalSSZTo(buf []byte) ([]byte, error) {
	streamPathCalls = append(streamPathCalls, "list:static")
	return append(buf, v.D...), nil
}
func (v *streamPathList) UnmarshalSSZ(buf []byte) error {
	streamPathCalls = append(streamPathCalls, "list:static")
	v.D = append([]byte(nil), buf...)
	return nil
}
func (v *streamPathList) MarshalSSZEncoder(_ sszutils.DynamicSpecs, enc sszutils.Encoder) error {
	streamPathCalls = append(streamPathCalls, "list:stream")
	enc.EncodeBytes(v.D)
	return nil
}
func (v *streamPathList) UnmarshalSSZDecoder(_ sszutils.DynamicSpecs, dec sszutils.Decoder) (err error) {
	streamPathCalls = append(streamPathCalls, "list:stream")
	v.D, err = dec.DecodeBytesBuf(dec.GetLength())
	return err
}

// streamPathUnsized carries a static buffer method and a streaming method like
// streamPathList, but no static sizer.
type streamPathUnsized struct {
	D []byte `ssz-max:"4096"`
}

func (v *streamPathUnsized) MarshalSSZTo(buf []byte) ([]byte, error) {
	streamPathCalls = append(streamPathCalls, "unsized:static")
	return append(binary.LittleEndian.AppendUint32(buf, 4), v.D...), nil
}
func (v *streamPathUnsized) MarshalSSZEncoder(_ sszutils.DynamicSpecs, enc sszutils.Encoder) error {
	streamPathCalls = append(streamPathCalls, "unsized:stream")
	enc.EncodeOffset(4)
	enc.EncodeBytes(v.D)
	return nil
}

type streamPathHolder struct {
	Small streamPathSmall
	Large streamPathLarge
	List  streamPathList
}

// On a stream a child with a streaming method is written through it when it
// is larger than the encoder's buffer, so it is never held in memory whole; a
// child within the buffer takes its static method. Into a buffer every child
// takes its static method.
func TestMarshalStreamsChildWithStreamingMethod(t *testing.T) {
	for _, tt := range []struct {
		name   string
		opts   []DynSszOption
		list   []byte
		stream string
	}{
		{"list within the buffer", nil, []byte{1, 2, 3}, "small:static large:stream list:static"},
		{"list above the buffer", nil, make([]byte, ssztypes.StreamBufferLimit+1), "small:static large:stream list:stream"},
		{"larger buffer", []DynSszOption{WithStreamWriterBufferSize(4 * ssztypes.StreamBufferLimit)},
			make([]byte, ssztypes.StreamBufferLimit+1), "small:static large:static list:static"},
		{"smaller buffer", []DynSszOption{WithStreamWriterBufferSize(16)}, []byte{1, 2, 3}, "small:static large:stream list:static"},
		{"list above a smaller buffer", []DynSszOption{WithStreamWriterBufferSize(16)}, make([]byte, 17), "small:static large:stream list:stream"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ds := NewDynSsz(nil, tt.opts...)
			holder := &streamPathHolder{List: streamPathList{D: tt.list}}
			holder.Small.D[0], holder.Large.D[0] = 4, 5

			streamPathCalls = nil
			want, err := ds.MarshalSSZ(holder)
			if err != nil {
				t.Fatalf("MarshalSSZ failed: %v", err)
			}
			if got := strings.Join(streamPathCalls, " "); got != "small:static large:static list:static" {
				t.Errorf("buffer calls = %q, want every static method", got)
			}

			streamPathCalls = nil
			var stream bytes.Buffer
			if err = ds.MarshalSSZWriter(holder, &stream); err != nil {
				t.Fatalf("MarshalSSZWriter failed: %v", err)
			}
			if got := strings.Join(streamPathCalls, " "); got != tt.stream {
				t.Errorf("stream calls = %q, want %q", got, tt.stream)
			}
			if !bytes.Equal(stream.Bytes(), want) {
				t.Errorf("stream bytes differ from buffer bytes:\n  stream=%x\n  buffer=%x", stream.Bytes(), want)
			}
		})
	}
}

// A child of variable size that has no static sizer cannot say whether it
// fits the encoder's buffer, so on a stream it is always written through its
// streaming method. Into a buffer it takes its static method.
func TestMarshalStreamsChildWithoutStaticSizer(t *testing.T) {
	type holder struct {
		List streamPathUnsized
	}
	ds := NewDynSsz(nil)
	value := &holder{List: streamPathUnsized{D: []byte{1, 2, 3}}}

	streamPathCalls = nil
	want, err := ds.MarshalSSZ(value)
	if err != nil {
		t.Fatalf("MarshalSSZ failed: %v", err)
	}
	if got := strings.Join(streamPathCalls, " "); got != "unsized:static" {
		t.Errorf("buffer calls = %q, want the static method", got)
	}

	streamPathCalls = nil
	var stream bytes.Buffer
	if err = ds.MarshalSSZWriter(value, &stream); err != nil {
		t.Fatalf("MarshalSSZWriter failed: %v", err)
	}
	if got := strings.Join(streamPathCalls, " "); got != "unsized:stream" {
		t.Errorf("stream calls = %q, want the streaming method", got)
	}
	if !bytes.Equal(stream.Bytes(), want) {
		t.Errorf("stream bytes differ from buffer bytes:\n  stream=%x\n  buffer=%x", stream.Bytes(), want)
	}
}
