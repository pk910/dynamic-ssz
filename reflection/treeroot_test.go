// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package reflection_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"testing"

	. "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
	"github.com/pk910/dynamic-ssz/treeproof"
)

var treerootTestMatrix = append(commonTestMatrix, []struct {
	name    string
	payload any
	ssz     []byte
	htr     []byte
}{
	// additional treeroot tests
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

func TestTreeRoot(t *testing.T) {
	dynssz := NewDynSsz(nil)

	for _, test := range treerootTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.HashTreeRoot(test.payload)

			switch {
			case test.htr == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf[:], test.htr):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.htr)
			}
		})
	}
}

func TestTreeRootNoFastSsz(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	for _, test := range treerootTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.HashTreeRoot(test.payload)

			switch {
			case test.htr == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf[:], test.htr):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.htr)
			}
		})
	}
}

func TestTreeRootNoFastHash(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastHash())

	for _, test := range treerootTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.HashTreeRoot(test.payload)

			switch {
			case test.htr == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf[:], test.htr):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.htr)
			}
		})
	}
}

func TestTreeRootExtendedTypes(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes())

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.HashTreeRoot(test.payload)

			switch {
			case test.htr == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf[:], test.htr):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.htr)
			}
		})
	}
}

func TestTreeRootExtendedTypesNoFastSsz(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.HashTreeRoot(test.payload)

			switch {
			case test.htr == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf[:], test.htr):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.htr)
			}
		})
	}
}

func TestTreeRootExtendedTypesNoFastHash(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastHash())

	for _, test := range commonExtendedTypesTestMatrix {
		t.Run(test.name, func(t *testing.T) {
			buf, err := dynssz.HashTreeRoot(test.payload)

			switch {
			case test.htr == nil && err != nil:
				// expected error
			case err != nil:
				t.Errorf("test %v error: %v", test.name, err)
			case !bytes.Equal(buf[:], test.htr):
				t.Errorf("test %v failed: got 0x%x, wanted 0x%x", test.name, buf, test.htr)
			}
		})
	}
}

func TestTreeRootExtendedTypesDisabled(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz()) // no WithExtendedTypes()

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
			name:        "float32_disabled",
			input:       float32(3.14),
			expectedErr: "floating-point numbers are not supported in SSZ",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dynssz.HashTreeRoot(tc.input)
			if err == nil {
				t.Errorf("expected error containing '%s', but got no error", tc.expectedErr)
			} else if !contains(err.Error(), tc.expectedErr) {
				t.Errorf("expected error containing '%s', but got: %v", tc.expectedErr, err)
			}
		})
	}
}

func TestTreeGenExtendedTypes(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	for _, tc := range commonExtendedTypesTestMatrix {
		if tc.htr == nil {
			continue
		}

		t.Run(tc.name, func(t *testing.T) {
			tree, err := dynssz.GetTree(tc.payload)
			if err != nil {
				t.Fatalf("failed to generate tree: %v", err)
			}

			if err := verifyTreeIntegrity(tree); err != nil {
				t.Errorf("tree integrity check failed: %v", err)
			}

			if !bytes.Equal(tree.Hash(), tc.htr) {
				t.Errorf("tree root mismatch: tree=%x, expected=%x", tree.Hash(), tc.htr)
			}
		})
	}
}

func TestStringVsByteContainerTreeRootEquivalence(t *testing.T) {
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

			strHash, err := dynssz.HashTreeRoot(strContainer)
			if err != nil {
				t.Fatalf("Failed to hash string container: %v", err)
			}

			byteHash, err := dynssz.HashTreeRoot(byteContainer)
			if err != nil {
				t.Fatalf("Failed to hash byte container: %v", err)
			}

			if strHash != byteHash {
				t.Errorf("Hash mismatch:\nString: %x\nBytes:  %x", strHash, byteHash)
			}
		})
	}
}

// TestListOfContainersDeferredBatchingLength guards against a regression where
// the reflection list-length validation derived the element count from the
// hasher buffer position (CurrentIndex). With deferred cross-element batching the
// buffer holds each element's un-reduced child chunks (here 2 per element) until
// the list is finalized, so a buffer-derived count over-counts and would falsely
// trip the max-length check. Composite-list limits must be validated by element
// count, not buffer chunks.
func TestListOfContainersDeferredBatchingLength(t *testing.T) {
	// Two uint64 fields => 2 chunks => power-of-two => the element container is
	// deferred under the incremental list parent.
	type Elem struct {
		A uint64
		B uint64
	}
	type Container struct {
		Items []Elem `ssz-max:"16"`
	}

	dynssz := NewDynSsz(nil)

	// All counts up to the max must hash without error. Counts in (max/2, max]
	// (here 9..16) are the regression: 2*count chunks exceed the limit of 16.
	roots := make(map[int][32]byte)
	for n := 0; n <= 16; n++ {
		items := make([]Elem, n)
		for i := range items {
			items[i] = Elem{A: uint64(i), B: uint64(i * 7)}
		}
		root, err := dynssz.HashTreeRoot(Container{Items: items})
		if err != nil {
			t.Fatalf("n=%d: unexpected error: %v", n, err)
		}
		roots[n] = root
	}

	// Sanity: distinct lengths produce distinct roots (mix_in_length differs).
	if roots[10] == roots[11] {
		t.Errorf("roots for n=10 and n=11 should differ")
	}

	// Genuinely oversized lists must still be rejected.
	over := make([]Elem, 17)
	if _, err := dynssz.HashTreeRoot(Container{Items: over}); err == nil {
		t.Errorf("expected error for n=17 (exceeds max 16), got nil")
	}
}

func TestFixedSizeStringVsByteArrayTreeRoot(t *testing.T) {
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

			strHash, err := dynssz.HashTreeRoot(strStruct)
			if err != nil {
				t.Fatalf("Failed to hash string struct: %v", err)
			}

			byteHash, err := dynssz.HashTreeRoot(byteStruct)
			if err != nil {
				t.Fatalf("Failed to hash byte struct: %v", err)
			}

			if strHash != byteHash {
				t.Errorf("Hash mismatch:\nString: %x\nBytes:  %x", strHash, byteHash)
			}
		})
	}
}

func TestStringSliceVsByteSliceTreeRoot(t *testing.T) {
	// Bare top-level slices carry no limit, and a list without one has no SSZ
	// root, so hashing them is an extension.
	dynssz := NewDynSsz(nil, WithExtendedTypes())

	testCases := []struct {
		name    string
		strings []string
		bytes   [][]byte
	}{
		{
			"single_element",
			[]string{"hello"},
			[][]byte{[]byte("hello")},
		},
		{
			"multiple_elements",
			[]string{"one", "two", "three"},
			[][]byte{[]byte("one"), []byte("two"), []byte("three")},
		},
		{
			"with_empty",
			[]string{"", "test", ""},
			[][]byte{{}, []byte("test"), {}},
		},
		{
			"empty_slice",
			[]string{},
			[][]byte{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			strSliceHash, err := dynssz.HashTreeRoot(tc.strings)
			if err != nil {
				t.Fatalf("Failed to hash []string: %v", err)
			}

			bytesSliceHash, err := dynssz.HashTreeRoot(tc.bytes)
			if err != nil {
				t.Fatalf("Failed to hash [][]byte: %v", err)
			}

			if strSliceHash != bytesSliceHash {
				t.Errorf("[]string and [][]byte should have identical hash roots")
				t.Logf("[]string hash: %x", strSliceHash)
				t.Logf("[][]byte hash: %x", bytesSliceHash)
			}
		})
	}
}

func TestHashTreeRootErrors(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	testCases := []struct {
		name        string
		input       any
		expectedErr string
	}{
		{
			name:        "unknown_type",
			input:       complex64(1 + 2i),
			expectedErr: "complex numbers are not supported in SSZ",
		},
		{
			name: "vector_too_big",
			input: struct {
				Data []uint8 `ssz-size:"5"`
			}{[]uint8{1, 2, 3, 4, 5, 6}},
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
			name: "bitlist_too_big",
			input: struct {
				Bits []byte `ssz-type:"bitlist" ssz-max:"8"`
			}{[]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x12}},
			expectedErr: "exceeds maximum",
		},
		{
			name: "invalid_uint128_size",
			input: struct {
				Value []byte `ssz-type:"uint128" ssz-max:"64"`
			}{[]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}},
			expectedErr: "vector length 17 exceeds limit 16",
		},
		{
			name: "invalid_uint256_size",
			input: struct {
				Value []byte `ssz-type:"uint256" ssz-max:"64"`
			}{[]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33}},
			expectedErr: "vector length 33 exceeds limit 32",
		},
		{
			name: "invalid_bitvector_type",
			input: struct {
				Flags []uint16 `ssz-type:"bitvector" ssz-size:"4"`
			}{[]uint16{1, 2, 3, 4}},
			expectedErr: "bitvector ssz type can only be represented by byte slices or arrays, got uint16",
		},
		{
			name: "nested_container_field_error",
			input: struct {
				Inner struct {
					Data complex128
				}
			}{struct {
				Data complex128
			}{complex128(1 + 2i)}},
			expectedErr: "complex numbers are not supported in SSZ",
		},
		{
			name: "vector_element_hash_error",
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
			name: "invalid_bitvector_padding",
			input: struct {
				Flags []byte `ssz-type:"bitvector" ssz-bitsize:"12"`
			}{[]byte{0xff, 0x1f}},
			expectedErr: "bitvector padding bits are not zero",
		},
		{
			name: "two_chunk_vector_too_big",
			input: &struct {
				Data []byte `ssz-size:"48"`
			}{make([]byte, 49)},
			expectedErr: "vector length 49 exceeds limit 48",
		},
		{
			name: "two_chunk_bitvector_padding",
			input: struct {
				Flags []byte `ssz-type:"bitvector" ssz-bitsize:"300"`
			}{append(make([]byte, 37), 0xff)},
			expectedErr: "bitvector padding bits are not zero",
		},
		{
			name: "list_element_hash_error",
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
			name: "dynamic_list_too_big",
			input: struct {
				Data []uint32 `ssz-max:"3"`
			}{[]uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
			expectedErr: "exceeds maximum",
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
			name: "string_too_long_fixed",
			input: struct {
				Data string `ssz-size:"5"`
			}{"hello world"},
			expectedErr: "exceeds limit",
		},
		{
			name: "string_too_long_dynamic",
			input: struct {
				Data string `ssz-max:"5"`
			}{"hello world, hello world, hello world, hello world, hello world"},
			expectedErr: "exceeds maximum",
		},
		{
			name: "multi_dimensional_size_mismatch",
			input: struct {
				Data [2][]*slug_StaticStruct1 `ssz-size:"2,3"`
			}{[2][]*slug_StaticStruct1{{nil, nil, nil}, {nil, nil, nil, nil}}},
			expectedErr: "exceeds limit",
		},
		{
			name: "very_large_dynamic_list",
			input: struct {
				Data []byte `ssz-max:"100"`
			}{make([]byte, 1000)},
			expectedErr: "exceeds maximum",
		},
		{
			name: "invalid_large_uint_array_size",
			input: struct {
				Value [15]byte `ssz-type:"uint128"`
			}{[15]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}},
			expectedErr: "uint128 ssz type does not fit in array (15 < 16)",
		},
		{
			name: "invalid_large_uint_slice_size",
			input: struct {
				Value [2]uint32 `ssz-type:"uint128"`
			}{[2]uint32{1, 2}},
			expectedErr: "uint128 ssz type can only be represented by slices or arrays of uint8 or uint64, got uint32",
		},
		{
			name: "bitvector_wrong_element_type",
			input: struct {
				Flags [4]uint32 `ssz-type:"bitvector"`
			}{[4]uint32{1, 2, 3, 4}},
			expectedErr: "bitvector ssz type can only be represented by byte slices or arrays, got uint32",
		},
		{
			name: "wrapper_recursive_error",
			input: func() any {
				type BadWrapper = TypeWrapper[struct {
					Data complex64
				}, complex64]
				return BadWrapper{
					Data: complex64(1 + 2i),
				}
			}(),
			expectedErr: "complex numbers are not supported in SSZ",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dynssz.HashTreeRoot(tc.input)
			if err == nil {
				t.Errorf("expected error containing '%s', but got no error", tc.expectedErr)
			} else if !contains(err.Error(), tc.expectedErr) {
				t.Errorf("expected error containing '%s', but got: %v", tc.expectedErr, err)
			}
		})
	}
}

// verifyTreeIntegrity recursively checks that each parent node's hash equals sha256(left+right)
func verifyTreeIntegrity(node *treeproof.Node) error {
	// If this is a leaf node (no children), skip verification
	if node.IsLeaf() {
		return nil
	}

	// Verify children first
	if node.Left() != nil {
		if err := verifyTreeIntegrity(node.Left()); err != nil {
			return err
		}
	}
	if node.Right() != nil {
		if err := verifyTreeIntegrity(node.Right()); err != nil {
			return err
		}
	}

	// Verify this node's hash
	h := sha256.New()
	if node.Left() != nil {
		h.Write(node.Left().Hash())
	} else {
		h.Write(make([]byte, 32)) // zero hash for nil left child
	}
	if node.Right() != nil {
		h.Write(node.Right().Hash())
	} else {
		h.Write(make([]byte, 32)) // zero hash for nil right child
	}
	expectedHash := h.Sum(nil)

	if !bytes.Equal(node.Hash(), expectedHash) {
		return fmt.Errorf("hash mismatch at node: expected %x, got %x", expectedHash, node.Hash())
	}

	return nil
}

func TestTreeGeneration(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	for _, tc := range treerootTestMatrix {
		if tc.htr == nil {
			continue
		}

		t.Run(tc.name, func(t *testing.T) {
			// Generate tree
			tree, err := dynssz.GetTree(tc.payload)
			if err != nil {
				t.Fatalf("failed to generate tree: %v", err)
			}

			// Verify tree integrity
			err = verifyTreeIntegrity(tree)
			if err != nil {
				t.Errorf("tree integrity check failed: %v", err)
			}

			// Verify root hash matches HashTreeRoot
			expectedRoot, err := dynssz.HashTreeRoot(tc.payload)
			if err != nil {
				t.Fatalf("failed to compute hash tree root: %v", err)
			}

			if !bytes.Equal(tree.Hash(), tc.htr) {
				t.Errorf("tree root mismatch: tree=%x, expected=%x", tree.Hash(), tc.htr)
			}

			if !bytes.Equal(tree.Hash(), expectedRoot[:]) {
				t.Errorf("tree root mismatch: tree=%x, expected=%x", tree.Hash(), expectedRoot)
			}
		})
	}
}

func TestGetTreeErrors(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	testCases := []struct {
		name        string
		input       any
		expectedErr string
	}{
		{
			name:        "unknown_type",
			input:       complex64(1 + 2i),
			expectedErr: "complex numbers are not supported in SSZ",
		},
		{
			name: "vector_too_big",
			input: struct {
				Data []uint8 `ssz-size:"5"`
			}{[]uint8{1, 2, 3, 4, 5, 6}},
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
			name: "bitlist_too_big",
			input: struct {
				Bits []byte `ssz-type:"bitlist" ssz-max:"8"`
			}{[]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x12}},
			expectedErr: "exceeds maximum",
		},
		{
			name: "invalid_uint128_size",
			input: struct {
				Value []byte `ssz-type:"uint128" ssz-max:"64"`
			}{[]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}},
			expectedErr: "vector length 17 exceeds limit 16",
		},
		{
			name: "invalid_uint256_size",
			input: struct {
				Value []byte `ssz-type:"uint256" ssz-max:"64"`
			}{[]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33}},
			expectedErr: "vector length 33 exceeds limit 32",
		},
		{
			name: "invalid_bitvector_type",
			input: struct {
				Flags []uint16 `ssz-type:"bitvector" ssz-size:"4"`
			}{[]uint16{1, 2, 3, 4}},
			expectedErr: "bitvector ssz type can only be represented by byte slices or arrays, got uint16",
		},
		{
			name: "nested_container_field_error",
			input: struct {
				Inner struct {
					Data complex128
				}
			}{struct {
				Data complex128
			}{complex128(1 + 2i)}},
			expectedErr: "complex numbers are not supported in SSZ",
		},
		{
			name: "vector_element_hash_error",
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
			name: "invalid_bitvector_padding",
			input: struct {
				Flags []byte `ssz-type:"bitvector" ssz-bitsize:"12"`
			}{[]byte{0xff, 0x1f}},
			expectedErr: "bitvector padding bits are not zero",
		},
		{
			name: "list_element_hash_error",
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
			name: "string_too_long_fixed",
			input: struct {
				Data string `ssz-size:"5"`
			}{"hello world"},
			expectedErr: "exceeds limit",
		},
		{
			name: "multi_dimensional_size_mismatch",
			input: struct {
				Data [2][]*slug_StaticStruct1 `ssz-size:"2,3"`
			}{[2][]*slug_StaticStruct1{{nil, nil, nil}, {nil, nil, nil, nil}}},
			expectedErr: "exceeds limit",
		},
		{
			name: "invalid_large_uint_array_size",
			input: struct {
				Value [15]byte `ssz-type:"uint128"`
			}{[15]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}},
			expectedErr: "uint128 ssz type does not fit in array (15 < 16)",
		},
		{
			name: "invalid_large_uint_slice_size",
			input: struct {
				Value [2]uint32 `ssz-type:"uint128"`
			}{[2]uint32{1, 2}},
			expectedErr: "uint128 ssz type can only be represented by slices or arrays of uint8 or uint64, got uint32",
		},
		{
			name: "bitvector_wrong_element_type",
			input: struct {
				Flags [4]uint32 `ssz-type:"bitvector"`
			}{[4]uint32{1, 2, 3, 4}},
			expectedErr: "bitvector ssz type can only be represented by byte slices or arrays, got uint32",
		},
		{
			name: "wrapper_recursive_error",
			input: func() any {
				type BadWrapper = TypeWrapper[struct {
					Data complex64
				}, complex64]
				return BadWrapper{
					Data: complex64(1 + 2i),
				}
			}(),
			expectedErr: "complex numbers are not supported in SSZ",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dynssz.GetTree(tc.input)
			if err == nil {
				t.Errorf("expected error containing '%s', but got no error", tc.expectedErr)
			} else if !contains(err.Error(), tc.expectedErr) {
				t.Errorf("expected error containing '%s', but got: %v", tc.expectedErr, err)
			}
		})
	}
}

func TestBinaryVsProgressiveTrees(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test cases comparing binary and progressive merkleization
	testCases := []struct {
		name               string
		binaryPayload      any
		progressivePayload any
	}{
		{
			"list_comparison_8_elements",
			struct {
				F1 []uint16 `ssz-max:"128"`
			}{[]uint16{1, 2, 3, 4, 5, 6, 7, 8}},
			struct {
				F1 []uint16 `ssz-type:"progressive-list"`
			}{[]uint16{1, 2, 3, 4, 5, 6, 7, 8}},
		},
		{
			"list_comparison_16_elements",
			struct {
				F1 []uint32 `ssz-max:"200"`
			}{make([]uint32, 16)},
			struct {
				F1 []uint32 `ssz-type:"progressive-list"`
			}{make([]uint32, 16)},
		},
		{
			"large_list_comparison_64_elements",
			struct {
				F1 []uint32 `ssz-max:"200"`
			}{make([]uint32, 64)},
			struct {
				F1 []uint32 `ssz-type:"progressive-list"`
			}{make([]uint32, 64)},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Generate both trees
			binaryTree, err := dynssz.GetTree(tc.binaryPayload)
			if err != nil {
				t.Fatalf("failed to generate binary tree: %v", err)
			}

			progressiveTree, err := dynssz.GetTree(tc.progressivePayload)
			if err != nil {
				t.Fatalf("failed to generate progressive tree: %v", err)
			}

			// Verify both trees pass integrity checks
			err = verifyTreeIntegrity(binaryTree)
			if err != nil {
				t.Errorf("binary tree integrity check failed: %v", err)
			}

			err = verifyTreeIntegrity(progressiveTree)
			if err != nil {
				t.Errorf("progressive tree integrity check failed: %v", err)
			}

			// Verify root hashes match their respective HashTreeRoot results
			binaryRoot, err := dynssz.HashTreeRoot(tc.binaryPayload)
			if err != nil {
				t.Fatalf("failed to compute binary hash tree root: %v", err)
			}

			progressiveRoot, err := dynssz.HashTreeRoot(tc.progressivePayload)
			if err != nil {
				t.Fatalf("failed to compute progressive hash tree root: %v", err)
			}

			if !bytes.Equal(binaryTree.Hash(), binaryRoot[:]) {
				t.Errorf("binary tree root mismatch: tree=%x, expected=%x", binaryTree.Hash(), binaryRoot)
			}

			if !bytes.Equal(progressiveTree.Hash(), progressiveRoot[:]) {
				t.Errorf("progressive tree root mismatch: tree=%x, expected=%x", progressiveTree.Hash(), progressiveRoot)
			}

			// Trees should have different root hashes (progressive vs binary merkleization)
			if bytes.Equal(binaryTree.Hash(), progressiveTree.Hash()) {
				t.Logf("Note: Binary and progressive trees have the same root hash for %s", tc.name)
			} else {
				t.Logf("Binary and progressive trees have different root hashes (expected for different merkleization methods)")
			}
		})
	}
}

// TestProgressiveListLimitEnforcedInHashing verifies that an ssz-max on a
// progressive list is enforced while hashing, matching marshal, unmarshal and
// the generated code. Progressive lists are unbounded by default, so the limit
// only applies when set.
func TestProgressiveListLimitEnforcedInHashing(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type holder struct {
		L []uint16 `ssz-type:"progressive-list" ssz-max:"4"`
	}

	// At the limit: both hashing paths accept the value.
	within := &holder{L: []uint16{1, 2, 3, 4}}
	if _, err := dynssz.HashTreeRoot(within); err != nil {
		t.Fatalf("HashTreeRoot rejected a within-limit progressive list: %v", err)
	}
	if _, err := dynssz.GetTree(within); err != nil {
		t.Fatalf("GetTree rejected a within-limit progressive list: %v", err)
	}

	// Above the limit: both must reject it rather than silently hashing.
	over := &holder{L: []uint16{1, 2, 3, 4, 5}}
	if _, err := dynssz.HashTreeRoot(over); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Fatalf("HashTreeRoot of an over-limit progressive list = %v, want ErrListTooBig", err)
	}
	if _, err := dynssz.GetTree(over); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Fatalf("GetTree of an over-limit progressive list = %v, want ErrListTooBig", err)
	}
}

// TestGetTreeHugeSszMaxMatchesHashTreeRoot guards against GetTree panicking on a
// list whose ssz-max is the practically-unbounded 2^64-1. Each 32-byte element
// is one chunk, so the merkle limit is 2^64-1 — above the platform int range.
// GetTree must build the same root HashTreeRoot computes instead of crashing
// while narrowing the limit to int.
func TestGetTreeHugeSszMaxMatchesHashTreeRoot(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	payload := struct {
		Data [][32]byte `ssz-max:"18446744073709551615"`
	}{
		Data: [][32]byte{{1}, {2}, {3}},
	}

	root, err := dynssz.HashTreeRoot(payload)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}

	tree, err := dynssz.GetTree(payload)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}
	if !bytes.Equal(tree.Hash(), root[:]) {
		t.Fatalf("GetTree root %x != HashTreeRoot %x", tree.Hash(), root)
	}
}

func TestCompatibleUnionHashErrors(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test invalid variant
	t.Run("invalid_variant", func(t *testing.T) {
		type TestUnion = CompatibleUnion[struct {
			Field1 uint32
		}]
		input := struct {
			Field0 uint16
			Field1 TestUnion
		}{
			0x1234,
			TestUnion{Variant: 5, Data: uint32(42)}, // Variant 5 doesn't exist
		}
		_, err := dynssz.HashTreeRoot(input)
		if err == nil {
			t.Error("expected error for invalid variant")
		}
	})

	// Test nil data
	t.Run("nil_data", func(t *testing.T) {
		type TestUnion = CompatibleUnion[struct {
			Field1 uint32
		}]
		input := struct {
			Field0 uint16
			Field1 TestUnion
		}{
			0x1234,
			TestUnion{Variant: 1, Data: nil}, // Data is nil
		}
		_, err := dynssz.HashTreeRoot(input)
		if err == nil {
			t.Error("expected error for nil data in union")
		}
	})

	// Test union variant hash error
	t.Run("union_variant_hash_error", func(t *testing.T) {
		type TestUnion = CompatibleUnion[struct {
			Field1 complex64
		}]
		input := struct {
			Field0 uint16
			Field1 TestUnion
		}{
			0x1234,
			TestUnion{Variant: 1, Data: complex64(1 + 2i)},
		}
		_, err := dynssz.HashTreeRoot(input)
		if err == nil {
			t.Error("expected error for invalid union variant data type")
		}
	})
}

func TestVectorWithAppendZeroElements(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test vector with non-byte elements that requires zero padding
	t.Run("uint32_vector_append_zero", func(t *testing.T) {
		input := struct {
			Data []uint32 `ssz-size:"5"`
		}{[]uint32{1, 2, 3}} // Only 3 elements, but expects 5

		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Verify the hash is computed correctly
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	// Test vector with pointer elements that requires zero padding
	t.Run("pointer_vector_append_zero", func(t *testing.T) {
		input := struct {
			Data []*slug_StaticStruct1 `ssz-size:"4"`
		}{[]*slug_StaticStruct1{{true, []uint8{1, 2, 3}}, nil}} // Only 2 elements, but expects 4

		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})
}

func TestListElementTypesCoverage(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test bool list
	t.Run("bool_list", func(t *testing.T) {
		input := struct {
			Data []bool `ssz-max:"10"`
		}{[]bool{true, false, true, false}}

		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	// Test uint64 list
	t.Run("uint64_list", func(t *testing.T) {
		input := struct {
			Data []uint64 `ssz-max:"10"`
		}{[]uint64{100, 200, 300}}

		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	// Test uint16 list
	t.Run("uint16_list", func(t *testing.T) {
		input := struct {
			Data []uint16 `ssz-max:"10"`
		}{[]uint16{100, 200, 300, 400}}

		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	// Test uint32 list
	t.Run("uint32_list", func(t *testing.T) {
		input := struct {
			Data []uint32 `ssz-max:"10"`
		}{[]uint32{1000, 2000, 3000}}

		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})
}

func TestProgressiveContainerFieldError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test progressive container with a field that causes an error
	input := struct {
		Field0 uint64    `ssz-index:"0"`
		Field1 complex64 `ssz-index:"1"` // Invalid type
	}{12345, complex64(1 + 2i)}

	_, err := dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error for invalid field type in progressive container")
	}
	if !contains(err.Error(), "complex numbers are not supported in SSZ") {
		t.Errorf("expected error about complex numbers, got: %v", err)
	}
}

func TestCustomFallbackHashRoot(t *testing.T) {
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

	_, err = dynssz.HashTreeRoot(&TestContainer{})
	if err == nil {
		t.Fatalf("Expected error, got nil")
	}
}

func TestHashTreeRootWithMethodError(t *testing.T) {
	// Create a struct that has HashTreeRootWith returning an error
	dynssz := NewDynSsz(nil)

	input := &TestContainerWithHashError{
		Field0: 42,
	}

	_, err := dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error from HashTreeRootWith")
	}
	if !contains(err.Error(), "test HashTreeRootWith error") {
		t.Errorf("expected HashTreeRootWith error, got: %v", err)
	}
}

func TestHashTreeRootWithBasicDelegatePads(t *testing.T) {
	// The walker-hashed two-byte field leaves a partial chunk; the sibling
	// must land in the next chunk, so the root is the hash of two chunks.
	dynssz := NewDynSsz(nil)
	root, err := dynssz.HashTreeRoot(&TestWalkerU16Holder{A: 0x0201, B: 7})
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	var chunks [64]byte
	chunks[0], chunks[1], chunks[32] = 0x01, 0x02, 7
	if want := sha256.Sum256(chunks[:]); root != want {
		t.Fatalf("root %x, want %x", root, want)
	}
}

func TestVectorElementHashError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test vector element hash error - this covers line 520 in treeroot.go
	// when building zero elements for a vector causes an error
	input := struct {
		Data []struct {
			Value complex128
		} `ssz-size:"3"`
	}{[]struct {
		Value complex128
	}{{complex128(1)}}} // Only 1 element, but expects 3, zero element hashing will fail

	_, err := dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error for invalid element type in vector")
	}
}

func TestListElementHashError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test list element hash error - this covers line 595 in treeroot.go
	input := struct {
		Data []struct {
			Value chan int
		} `ssz-max:"10"`
	}{[]struct {
		Value chan int
	}{{make(chan int)}}}

	_, err := dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error for invalid element type in list")
	}
}

func TestHashTreeRootVerbose(t *testing.T) {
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
			_, err := dynssz.HashTreeRoot(tc.input)
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestFastSszHashRootPath(t *testing.T) {
	dynssz := NewDynSsz(nil)
	// Note: NoFastSsz = false (default) to use the fast SSZ path

	// Test with a type that has HashTreeRoot but not HashTreeRootWith
	input := &TestContainerWithHashTreeRootOnly{
		Field0: 42,
	}

	hash, err := dynssz.HashTreeRoot(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

func TestDynamicHashRootErrorPath(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test with a type that has DynamicHashRoot that returns an error
	input := &TestContainerWithDynamicHashError{
		Field0: 42,
	}

	_, err := dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error from DynamicHashRoot")
	}
	if !contains(err.Error(), "test DynamicHashRoot error") {
		t.Errorf("expected DynamicHashRoot error, got: %v", err)
	}
}

func TestContainerFieldError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test container with a field that causes an error during hashing
	input := struct {
		Field0 uint64
		Field1 struct {
			Inner complex64
		}
	}{123, struct{ Inner complex64 }{complex64(1 + 2i)}}

	_, err := dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error for invalid container field type")
	}
}

func TestFastSszHashRootError(t *testing.T) {
	dynssz := NewDynSsz(nil)
	// NoFastSsz = false to use fast SSZ path

	// Test with a type that has HashTreeRoot that returns an error
	input := &TestContainerWithHashRootError{
		Field0: 42,
	}

	_, err := dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error from HashTreeRoot")
	}
	if !contains(err.Error(), "test HashTreeRoot error") {
		t.Errorf("expected HashTreeRoot error, got: %v", err)
	}
}

func TestPackedUint8InVector(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test vector with uint8 elements to exercise pack=true path for SszUint8Type
	// Note: []uint8 is treated as byte array, so we use [N]uint8 inside a struct
	input := struct {
		Data [4]struct {
			Value uint8
		}
	}{[4]struct{ Value uint8 }{{1}, {2}, {3}, {4}}}

	hash, err := dynssz.HashTreeRoot(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

func TestExtendedTypesPackedInList(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	t.Run("int8_list", func(t *testing.T) {
		input := struct {
			Data []int8 `ssz-max:"10"`
		}{[]int8{1, -1, 42, -128}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	t.Run("int16_list", func(t *testing.T) {
		input := struct {
			Data []int16 `ssz-max:"10"`
		}{[]int16{100, -200, 300}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	t.Run("int32_list", func(t *testing.T) {
		input := struct {
			Data []int32 `ssz-max:"10"`
		}{[]int32{1000, -2000, 3000}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	t.Run("int64_list", func(t *testing.T) {
		input := struct {
			Data []int64 `ssz-max:"10"`
		}{[]int64{10000, -20000, 30000}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	t.Run("float32_list", func(t *testing.T) {
		input := struct {
			Data []float32 `ssz-max:"10"`
		}{[]float32{1.5, 2.5, 3.14}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	t.Run("float64_list", func(t *testing.T) {
		input := struct {
			Data []float64 `ssz-max:"10"`
		}{[]float64{1.5, 2.718, 3.14159}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})
}

func TestExtendedTypesPackedInVector(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	t.Run("int8_vector", func(t *testing.T) {
		input := struct {
			Data [4]int8
		}{[4]int8{1, -1, 42, -128}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	t.Run("float32_vector", func(t *testing.T) {
		input := struct {
			Data [3]float32
		}{[3]float32{1.5, 2.5, 3.14}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})
}

func TestUint128Uint256InList(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	t.Run("uint128_list", func(t *testing.T) {
		input := struct {
			Data [][]byte `ssz-type:"list" ssz-size:"?,16" ssz-max:"10"`
		}{[][]byte{
			{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
			{17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32},
		}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})

	t.Run("uint256_list", func(t *testing.T) {
		input := struct {
			Data [][32]byte `ssz-max:"10"`
		}{[][32]byte{
			{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16,
				17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32},
		}}
		hash, err := dynssz.HashTreeRoot(input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hash == [32]byte{} {
			t.Error("hash should not be zero")
		}
	})
}

func TestOptionalHashErrorPath(t *testing.T) {
	dynssz := NewDynSsz(nil, WithExtendedTypes(), WithNoFastSsz())

	t.Run("optional_inner_error", func(t *testing.T) {
		input := struct {
			Opt *complex64 `ssz-type:"optional"`
		}{func() *complex64 { c := complex64(1 + 2i); return &c }()}
		_, err := dynssz.HashTreeRoot(input)
		if err == nil {
			t.Error("expected error for optional with invalid inner type")
		}
	})
}

func TestBigIntTypeAssertionFailure(t *testing.T) {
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

	_, err = dynssz.HashTreeRoot(Container{Value: FakeBigInt{ID: 42}})
	if err == nil {
		t.Error("expected error for non-big.Int type")
	}
	if !contains(err.Error(), "big.Int type expected") {
		t.Errorf("expected 'big.Int type expected' error, got: %v", err)
	}
}

func TestTimeTypeAssertionFailure(t *testing.T) {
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

	_, err = dynssz.HashTreeRoot(Container{Value: FakeTime{ID: 42}})
	if err == nil {
		t.Error("expected error for non-time.Time type")
	}
	if !contains(err.Error(), "time.Time type expected") {
		t.Errorf("expected 'time.Time type expected' error, got: %v", err)
	}
}

func TestPackedBoolInVector(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// Test vector with bool elements to exercise pack=true path for SszBoolType
	input := struct {
		Data [4]struct {
			Value bool
		}
	}{[4]struct{ Value bool }{{true}, {false}, {true}, {false}}}

	hash, err := dynssz.HashTreeRoot(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

// TestViewHashRoot tests the DynamicViewHashRoot interface via HashTreeRoot.
func TestViewHashRoot(t *testing.T) {
	ds := NewDynSsz(nil)

	// Expected hash for the test container with Field0=0x0807060504030201, Field1=0x0c0b0a09
	// computed via reflection (container with two fields hashed and merkleized)
	expectedHash := fromHex("0xfceef46b8a8d2490c9ea24cc3d8b784860e4c3091cfa52955041577e50d76653")

	testCases := []struct {
		name        string
		view        any
		expectError string
	}{
		{
			name: "ViewHashRoot_Success",
			view: (*TestViewType1)(nil),
		},
		{
			name:        "ViewHashRoot_Error",
			view:        (*TestViewType2)(nil),
			expectError: "test view hash root error",
		},
		{
			name: "ViewHashRoot_NoCodeForView_FallbackToReflection",
			view: (*TestViewTypeUnknown)(nil),
		},
	}

	container := TestContainerWithViewHashRoot{Field0: 0x0807060504030201, Field1: 0x0c0b0a09}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			hash, err := ds.HashTreeRoot(&container, WithViewDescriptor(tc.view))

			if tc.expectError != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.expectError)
				}
				if !contains(err.Error(), tc.expectError) {
					t.Fatalf("expected error containing %q, got %v", tc.expectError, err)
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if !bytes.Equal(hash[:], expectedHash) {
				t.Fatalf("expected hash %x, got %x", expectedHash, hash)
			}
		})
	}
}

// TestViewHashRootFlagsDetection verifies that the type cache correctly detects view hash root flags.
func TestViewHashRootFlagsDetection(t *testing.T) {
	ds := NewDynSsz(nil)

	// Test that view hash root flags are detected on runtime type
	typeDesc, err := ds.GetTypeCache().GetTypeDescriptor(
		reflect.TypeOf(TestContainerWithViewHashRoot{}),
		nil, nil, nil,
	)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	// Check for DynamicViewHashRoot flag
	if typeDesc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewHashRoot == 0 {
		t.Error("Expected DynamicViewHashRoot flag to be set")
	}

	// Test that the flags are set based on runtime type when using view descriptor
	viewTypeDesc, err := ds.GetTypeCache().GetTypeDescriptorWithSchema(
		reflect.TypeOf(TestContainerWithViewHashRoot{}),
		reflect.TypeOf(TestViewType1{}),
		nil, nil, nil,
	)
	if err != nil {
		t.Fatalf("Failed to get type descriptor with view: %v", err)
	}

	// Verify flag is set
	if viewTypeDesc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewHashRoot == 0 {
		t.Error("Expected DynamicViewHashRoot flag to be set with view descriptor")
	}
}

func TestNestedDynamicHashRootError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	input := struct {
		Field0 uint32
		Field1 TestContainerWithDynamicHashError
	}{42, TestContainerWithDynamicHashError{Field0: 1}}

	_, err := dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error from nested DynamicHashRoot")
	}
	if !contains(err.Error(), "test DynamicHashRoot error") {
		t.Errorf("expected DynamicHashRoot error, got: %v", err)
	}
}

func TestDynamicHashRootInterfaceFallback(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type FakeHashRoot struct {
		ID uint32
	}

	type Container struct {
		Value FakeHashRoot
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	fieldDesc := typeDesc.ContainerDesc.Fields[0].Type
	fieldDesc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicHashRoot

	hash, err := dynssz.HashTreeRoot(Container{Value: FakeHashRoot{ID: 42}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

func TestProgressiveContainerFieldBuildRootError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type Inner struct {
		Value uint32
	}

	type Container struct {
		Field0 uint64 `ssz-index:"0"`
		Field1 Inner  `ssz-index:"2"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	fieldDesc := typeDesc.ContainerDesc.Fields[1].Type
	fieldDesc.SszType = ssztypes.SszCustomType
	fieldDesc.SszCompatFlags = 0

	_, err = dynssz.HashTreeRoot(Container{Field0: 12345, Field1: Inner{Value: 42}})
	if err == nil {
		t.Error("expected error for invalid field type in progressive container")
	}
}

func TestCompatibleUnionBuildRootError(t *testing.T) {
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
	_, err = dynssz.HashTreeRoot(input)
	if err == nil {
		t.Error("expected error for union variant hash error")
	}
}

func TestVectorZeroPaddingBuildRootError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type ElemType struct {
		Value uint32
	}

	type Container struct {
		Data []ElemType `ssz-size:"3"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	vecDesc := typeDesc.ContainerDesc.Fields[0].Type
	elemDescCopy := *vecDesc.ElemDesc
	elemDescCopy.SszType = ssztypes.SszCustomType
	elemDescCopy.SszCompatFlags = 0
	vecDesc.ElemDesc = &elemDescCopy

	_, err = dynssz.HashTreeRoot(Container{Data: []ElemType{}})
	if err == nil {
		t.Error("expected error for vector zero-padding build root error")
	}
}

func TestListElementBuildRootError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type ElemType struct {
		Value uint32
	}

	type Container struct {
		Data []ElemType `ssz-max:"10"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	listDesc := typeDesc.ContainerDesc.Fields[0].Type
	listDesc.ElemDesc.SszType = ssztypes.SszCustomType
	listDesc.ElemDesc.SszCompatFlags = 0

	_, err = dynssz.HashTreeRoot(Container{Data: []ElemType{{Value: 1}, {Value: 2}}})
	if err == nil {
		t.Error("expected error for list element build root error")
	}
}

func TestUint128InListBuildRoot(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type Uint128Element [16]byte

	type Container struct {
		Data []Uint128Element `ssz-max:"10"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	listDesc := typeDesc.ContainerDesc.Fields[0].Type
	listDesc.ElemDesc.SszType = ssztypes.SszUint128Type
	listDesc.ElemDesc.Size = 16

	hash, err := dynssz.HashTreeRoot(Container{
		Data: []Uint128Element{{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

func TestUint256InListBuildRoot(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type Uint256Element [32]byte

	type Container struct {
		Data []Uint256Element `ssz-max:"10"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	listDesc := typeDesc.ContainerDesc.Fields[0].Type
	listDesc.ElemDesc.SszType = ssztypes.SszUint256Type
	listDesc.ElemDesc.Size = 32

	hash, err := dynssz.HashTreeRoot(Container{
		Data: []Uint256Element{{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16,
			17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

func TestOptionalInnerBuildRootError(t *testing.T) {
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

	_, err = dynssz.HashTreeRoot(Container{Opt: &Inner{Value: 42}})
	if err == nil {
		t.Error("expected error for optional inner build root error")
	}
}

// TestOptionalListInnerBuildRootError verifies buildRootFromOptional
// propagates errors from the inner element's buildRootFromType call, carrying
// the holding field's name as the error path.
func TestOptionalListInnerBuildRootError(t *testing.T) {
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

	_, err = dynssz.HashTreeRoot(Container{Opt: &Inner{Value: 42}})
	if err == nil {
		t.Fatal("expected error for optional-list inner build root error")
	}
	if !contains(err.Error(), "Opt") {
		t.Errorf("expected error path to name the field, got: %v", err)
	}
}

func TestBuildRootFromTypeWrapperError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type InnerType struct {
		Data uint32
	}

	type WrapperType = TypeWrapper[InnerType, uint32]

	type Container struct {
		Field0 uint64
		Field1 WrapperType
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	wrapperDesc := typeDesc.ContainerDesc.Fields[1].Type
	elemDescCopy := *wrapperDesc.ElemDesc
	elemDescCopy.SszType = ssztypes.SszCustomType
	elemDescCopy.SszCompatFlags = 0
	wrapperDesc.ElemDesc = &elemDescCopy

	_, err = dynssz.HashTreeRoot(Container{Field0: 42, Field1: WrapperType{Data: 1}})
	if err == nil {
		t.Error("expected error for type wrapper build root error")
	}
}

type NonByteUint8 uint8

func TestPackedUint8InNonByteVector(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type Container struct {
		Data []NonByteUint8 `ssz-size:"5"`
	}

	input := Container{Data: []NonByteUint8{1, 2, 3}}
	hash1, err := dynssz.HashTreeRoot(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash1 == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

func TestListCollapseEvery256(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	// List with 257 non-byte elements exercises the Collapse() call
	// that fires every 256th element during list hash tree root.
	input := struct {
		Data []uint32 `ssz-max:"1000"`
	}{make([]uint32, 257)}

	for i := range input.Data {
		input.Data[i] = uint32(i)
	}

	hash, err := dynssz.HashTreeRoot(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

func TestBuildRootFromProgressiveContainerError(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type Inner struct {
		Value uint32
	}

	type Container struct {
		Field0 uint64 `ssz-index:"0"`
		Field1 Inner  `ssz-index:"1"`
	}

	typeDesc, err := dynssz.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(Container{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("Failed to get type descriptor: %v", err)
	}

	fieldDesc := typeDesc.ContainerDesc.Fields[1].Type
	fieldDesc.SszType = ssztypes.SszCustomType
	fieldDesc.SszCompatFlags = 0

	_, err = dynssz.HashTreeRoot(Container{Field0: 123, Field1: Inner{Value: 42}})
	if err == nil {
		t.Error("expected error for progressive container error")
	}
}

// TestVectorCollapseEvery256 exercises the Collapse() call that fires every
// 256th element during vector (fixed-size array) hash tree root computation.
// This covers treeroot.go buildRootFromVector's `(i+1)%256 == 0` branch.
func TestVectorCollapseEvery256(t *testing.T) {
	dynssz := NewDynSsz(nil, WithNoFastSsz())

	type LargeVector struct {
		Data [260]uint32
	}

	input := LargeVector{}
	for i := range input.Data {
		input.Data[i] = uint32(i)
	}

	hash, err := dynssz.HashTreeRoot(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hash == [32]byte{} {
		t.Error("hash should not be zero")
	}
}

// reflCustom is a custom SSZ type providing the dynssz method set; hashing it
// through a container exercises the custom-type hasher preference.
type reflCustom struct{ V uint64 }

var _ = sszutils.Annotate[reflCustom](`ssz-type:"custom"`)

func (c *reflCustom) SizeSSZDyn(sszutils.DynamicSpecs) int { return 8 }
func (c *reflCustom) MarshalSSZDyn(_ sszutils.DynamicSpecs, b []byte) ([]byte, error) {
	return append(b, make([]byte, 8)...), nil
}
func (c *reflCustom) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (c *reflCustom) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	hh.PutUint64(c.V)
	return nil
}

type reflCustomHolder struct{ C reflCustom }

type reflPtrVec struct {
	F *[]uint16 `ssz-size:"2"`
}

func TestReflectionCustomHashAndPointerVector(t *testing.T) {
	ds := NewDynSsz(nil)

	// Custom type hashed through a container prefers its dynssz hasher.
	if _, err := ds.HashTreeRoot(&reflCustomHolder{C: reflCustom{V: 5}}); err != nil {
		t.Fatalf("custom container HashTreeRoot: %v", err)
	}

	// A pointer to a fixed vector round-trips through the reflection vector path.
	v := []uint16{7, 8}
	enc, err := ds.MarshalSSZ(&reflPtrVec{F: &v})
	if err != nil {
		t.Fatalf("marshal ptrVec: %v", err)
	}
	var back reflPtrVec
	if err := ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Fatalf("unmarshal ptrVec: %v", err)
	}
	if back.F == nil || len(*back.F) != 2 || (*back.F)[0] != 7 {
		t.Fatalf("ptrVec round-trip lost data: %+v", back.F)
	}
}

// TestLimitlessListRootCommitsToLength pins that a list with no declared limit
// still mixes in its length.
//
// SSZ has no root for such a list -- List[T, N] needs N to merkleize -- and it
// used to be merkleized as a vector, with no mixin at all. That made the root
// blind to the length: values differing only by trailing zeros packed into the
// same chunks and shared a root, so the root did not identify the value.
//
// Mixing in the length restores that, matching how a progressive list (which is
// unbounded by design) is hashed. The result is still not a List root for any
// N, so it will not match another implementation -- but there was never a
// root it could match.
func TestLimitlessListRootCommitsToLength(t *testing.T) {
	type limitless struct {
		V []uint64
	}
	type zeroMax struct {
		V []uint64 `ssz-max:"0"`
	}

	// A limit-less list has no SSZ root, so hashing one is an extension.
	ds := NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation(), WithExtendedTypes())

	// Values that pack into the same chunks but differ in length.
	values := [][]uint64{{}, {1}, {1, 0}, {1, 0, 0, 0}, {1, 2}, {1, 2, 0, 0}, {0, 0, 0, 0}}

	roots := map[[32]byte][]string{}
	for _, v := range values {
		root, err := ds.HashTreeRoot(limitless{V: v})
		if err != nil {
			t.Fatalf("%v: %v", v, err)
		}
		roots[root] = append(roots[root], fmt.Sprint(v))

		// ssz-max:"0" means "no limit" and must hash identically.
		zeroRoot, err := ds.HashTreeRoot(zeroMax{V: v})
		if err != nil {
			t.Fatalf("%v with ssz-max:0: %v", v, err)
		}
		if zeroRoot != root {
			t.Fatalf("%v: ssz-max:\"0\" root %x differs from the untagged root %x", v, zeroRoot, root)
		}
	}

	for _, colliding := range roots {
		if len(colliding) > 1 {
			t.Errorf("distinct values share a root: %v", colliding)
		}
	}

	// The root is a real mix_in_length, not just some length-dependent value:
	// []uint8{1,2,3,4,5} packs into one chunk, so its root is
	// sha256(chunk || uint256(5)).
	type limitlessBytes struct {
		V []byte
	}
	root, err := ds.HashTreeRoot(limitlessBytes{V: []byte{1, 2, 3, 4, 5}})
	if err != nil {
		t.Fatalf("byte list: %v", err)
	}

	var chunk, length [32]byte
	copy(chunk[:], []byte{1, 2, 3, 4, 5})
	binary.LittleEndian.PutUint64(length[:8], 5)
	want := sha256.Sum256(append(chunk[:], length[:]...))
	if root != want {
		t.Fatalf("root = %x, want mix_in_length = %x", root, want)
	}

	// A declared limit is unaffected: its root still uses the declared capacity.
	type bounded struct {
		V []uint64 `ssz-max:"8"`
	}
	boundedRoot, err := ds.HashTreeRoot(bounded{V: []uint64{1}})
	if err != nil {
		t.Fatalf("bounded list: %v", err)
	}
	limitlessRoot, err := ds.HashTreeRoot(limitless{V: []uint64{1}})
	if err != nil {
		t.Fatalf("limitless list: %v", err)
	}
	if boundedRoot == limitlessRoot {
		t.Fatal("a declared limit must still shape the tree differently from no limit")
	}
}

// A custom type is hashed through its hasher whatever else it serves, and one
// without a hasher fails the hashing that reaches it.
func TestPartialCustomHashRoot(t *testing.T) {
	want, err := NewDynSsz(nil).HashTreeRoot(&struct{ N, V uint64 }{1, 2})
	if err != nil {
		t.Fatalf("reference root: %v", err)
	}

	for _, ds := range []*DynSsz{NewDynSsz(nil), NewDynSsz(nil, WithNoFastSsz()), NewDynSsz(nil, WithNoDelegation())} {
		root, err := ds.HashTreeRoot(&partialHashHolder{N: 1, C: partialHashCustom{V: 2}})
		if err != nil || root != want {
			t.Fatalf("custom type with a hasher: %x, %v, want %x", root, err, want)
		}
		tree, err := ds.GetTree(&partialHashHolder{N: 1, C: partialHashCustom{V: 2}})
		if err != nil || !bytes.Equal(tree.Hash(), want[:]) {
			t.Fatalf("tree of a custom type with a hasher: %v", err)
		}

		_, err = ds.HashTreeRoot(&partialCodecHolder{})
		if !errors.Is(err, sszutils.ErrMissingInterface) || !bytes.Contains([]byte(err.Error()), []byte("partialCodecCustom has no fastssz or dynssz hasher")) {
			t.Errorf("custom type without a hasher: err = %v", err)
		}
		if _, err := ds.GetTree(&partialCodecHolder{}); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("tree of a custom type without a hasher: err = %v", err)
		}
	}
}

// A custom type under a view is hashed through its view hasher, whatever the
// delegation option: it has no structure to walk.
func TestPartialViewCustomHashRoot(t *testing.T) {
	want, err := NewDynSsz(nil).HashTreeRoot(&struct{ N, V uint64 }{1, 2})
	if err != nil {
		t.Fatalf("reference root: %v", err)
	}

	for _, ds := range []*DynSsz{NewDynSsz(nil), NewDynSsz(nil, WithNoDelegation())} {
		view := WithViewDescriptor((*partialViewHolderSchema)(nil))
		root, err := ds.HashTreeRoot(&partialViewHolder{N: 1, C: partialViewCustom{V: 2}}, view)
		if err != nil || root != want {
			t.Fatalf("view custom type with a view hasher: %x, %v, want %x", root, err, want)
		}
		if size, err := ds.SizeSSZ(&partialViewHolder{}, view); err != nil || size != 16 {
			t.Fatalf("view custom type of a declared width: %d, %v", size, err)
		}
	}
}
