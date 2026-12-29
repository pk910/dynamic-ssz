// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package hasher

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"

	hashtree "github.com/pk910/hashtree-bindings"

	"github.com/pk910/dynamic-ssz/internal/dummyhash"
	"github.com/pk910/dynamic-ssz/sszutils"
)

func TestZeroBytes(t *testing.T) {
	if !bytes.Equal(zeroBytes, sszutils.ZeroBytes()) {
		t.Error("zeroBytes should match sszutils.ZeroBytes()")
	}

	if level, ok := GetZeroHashLevelBytes(zeroBytes[:32]); !ok || level != 0 {
		t.Error("the zero chunk should be the level 0 zero hash")
	}
}

func TestGetZeroHash(t *testing.T) {
	// GetZeroHash initializes the hasher state on demand.
	hash0 := GetZeroHash(0)

	// Test that level 0 is zero bytes
	if !bytes.Equal(hash0, make([]byte, 32)) {
		t.Error("GetZeroHash(0) should return zero bytes")
	}

	// The caller owns the returned slice; the shared table stays intact.
	hash0[0] = 1
	if !bytes.Equal(GetZeroHash(0), make([]byte, 32)) {
		t.Error("editing a returned zero hash changed the shared table")
	}

	// Test that each level is hash of previous level
	for i := 1; i < 5; i++ {
		prevHash := GetZeroHash(i - 1)
		currentHash := GetZeroHash(i)

		// Calculate expected hash: sha256(prevHash + prevHash)
		tmp := make([]byte, 0, 64)
		tmp = append(tmp, prevHash...)
		tmp = append(tmp, prevHash...)
		expected := sha256.Sum256(tmp)

		if !bytes.Equal(currentHash, expected[:]) {
			t.Errorf("GetZeroHash(%d) should be hash of two GetZeroHash(%d)", i, i-1)
		}
	}
}

func TestGetZeroHashLevel(t *testing.T) {
	// Ensure hasher is initialized
	GetZeroHash(0)

	tests := []struct {
		hash       []byte
		expected   int
		shouldFind bool
	}{
		{
			hash:       zeroBytes[:32],
			expected:   0,
			shouldFind: true,
		},
		{
			hash:       GetZeroHash(1),
			expected:   1,
			shouldFind: true,
		},
		{
			hash:       GetZeroHash(5),
			expected:   5,
			shouldFind: true,
		},
		{
			hash:       []byte("not a zero hash"),
			expected:   0,
			shouldFind: false,
		},
	}

	for _, tt := range tests {
		level, found := GetZeroHashLevel(string(tt.hash))
		if found != tt.shouldFind {
			t.Errorf("GetZeroHashLevel found=%v, want %v", found, tt.shouldFind)
		}
		if found && level != tt.expected {
			t.Errorf("GetZeroHashLevel level=%d, want %d", level, tt.expected)
		}
	}
}

func TestGetZeroHashes(t *testing.T) {
	hashes := GetZeroHashes()

	// Test that we get all 65 hashes
	if len(hashes) != 65 {
		t.Errorf("GetZeroHashes should return 65 hashes, got %d", len(hashes))
	}

	// Test that the hashes match GetZeroHash results
	for i := 0; i < 10; i++ {
		if !bytes.Equal(hashes[i][:], GetZeroHash(i)) {
			t.Errorf("GetZeroHashes()[%d] doesn't match GetZeroHash(%d)", i, i)
		}
	}
}

func TestNativeHashWrapper(t *testing.T) {
	// Test that NativeHashWrapper creates a function
	hashFn := NativeHashWrapper(sha256.New())
	if hashFn == nil {
		t.Fatal("NativeHashWrapper should return a function")
	}

	// The NativeHashWrapper function is designed to be used within the hasher context
	// and requires specific input/output patterns. Testing it in isolation is complex,
	// so we just verify that the wrapper is created successfully.
	// The actual functionality is tested through the Hasher methods that use it.
}

func TestWithDefaultHasher(t *testing.T) {
	called := false
	err := WithDefaultHasher(func(hh sszutils.HashWalker) error {
		called = true
		if hh == nil {
			t.Error("hasher should not be nil")
		}
		return nil
	})

	if err != nil {
		t.Errorf("WithDefaultHasher returned error: %v", err)
	}

	if !called {
		t.Error("function should have been called")
	}

	// Test error propagation
	testErr := fmt.Errorf("test error")
	err = WithDefaultHasher(func(hh sszutils.HashWalker) error {
		return testErr
	})

	if err != testErr {
		t.Errorf("WithDefaultHasher should propagate errors")
	}
}

func TestHasherPoolConcurrency(t *testing.T) {
	pool := &HasherPool{}

	var wg sync.WaitGroup
	hashers := make([]*Hasher, 100)

	// Get hashers concurrently
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			hashers[idx] = pool.Get()
		}(i)
	}
	wg.Wait()

	// Put them back concurrently
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			pool.Put(hashers[idx])
		}(i)
	}
	wg.Wait()

	// All should be non-nil
	for i, h := range hashers {
		if h == nil {
			t.Errorf("hasher[%d] should not be nil", i)
		}
	}
}

func TestNewHasher(t *testing.T) {
	h := NewHasher()

	if h == nil {
		t.Fatal("NewHasher should not return nil")
	}

	if h.hash == nil {
		t.Error("hasher should have hash function")
	}

	if len(h.tmp) != 64 {
		t.Errorf("tmp buffer should be 64 bytes, got %d", len(h.tmp))
	}

	if len(h.buf) != 0 {
		t.Errorf("buf should be empty initially, got %d bytes", len(h.buf))
	}
}

func TestNewHasherWithHash(t *testing.T) {
	hashFunc := sha256.New()
	h := NewHasherWithHash(hashFunc)

	if h == nil {
		t.Fatal("NewHasherWithHash should not return nil")
	}

	if h.hash == nil {
		t.Error("hasher should have hash function")
	}
}

func TestNewHasherWithHashFn(t *testing.T) {
	customHashFn := func(dst []byte, input []byte) error {
		// Simple identity function for testing
		copy(dst, input[:min(len(dst), len(input))])
		return nil
	}

	h := NewHasherWithHashFn(customHashFn)

	if h == nil {
		t.Fatal("NewHasherWithHashFn should not return nil")
	}

	if h.hash == nil {
		t.Error("hasher should have hash function")
	}

	h2 := NewHasherWithHashFn(customHashFn)
	if h2 == nil {
		t.Fatal("NewHasherWithHashFn should not return nil")
	}
}

func TestHasherWithTemp(t *testing.T) {
	h := NewHasher()

	originalTmp := h.tmp
	newTmp := make([]byte, 128)

	h.WithTemp(func(tmp []byte) []byte {
		if !bytes.Equal(tmp, originalTmp) {
			t.Error("WithTemp should pass current tmp buffer")
		}
		return newTmp
	})

	if !bytes.Equal(h.tmp, newTmp) {
		t.Error("WithTemp should update tmp buffer")
	}
}

func TestHasherReset(t *testing.T) {
	h := NewHasher()

	// Add some data
	h.buf = append(h.buf, []byte{1, 2, 3, 4}...)

	if len(h.buf) == 0 {
		t.Error("buffer should have data before reset")
	}

	h.Reset()

	if len(h.buf) != 0 {
		t.Error("buffer should be empty after reset")
	}
}

func TestHasherAppendBytes32(t *testing.T) {
	h := NewHasher()

	// Test exact 32 bytes
	data32 := make([]byte, 32)
	for i := range data32 {
		data32[i] = byte(i)
	}

	h.AppendBytes32(data32)
	if len(h.buf) != 32 {
		t.Errorf("buffer should be 32 bytes, got %d", len(h.buf))
	}
	if !bytes.Equal(h.buf, data32) {
		t.Error("buffer should contain the 32-byte data")
	}

	// Test less than 32 bytes (should be padded)
	h.Reset()
	shortData := []byte{1, 2, 3}
	h.AppendBytes32(shortData)

	if len(h.buf) != 32 {
		t.Errorf("buffer should be padded to 32 bytes, got %d", len(h.buf))
	}

	// Check data is at the beginning
	if !bytes.Equal(h.buf[:3], shortData) {
		t.Error("data should be at the beginning of buffer")
	}

	// Check padding is zeros
	padding := h.buf[3:]
	expectedPadding := make([]byte, 29)
	if !bytes.Equal(padding, expectedPadding) {
		t.Error("padding should be zeros")
	}

	// The value is padded to a whole number of chunks counted from where it
	// begins, so a buffer that was not chunk-aligned before the call stays
	// that way and the value still occupies one chunk of its own.
	h.Reset()
	h.Append([]byte{1, 2, 3})
	h.AppendBytes32([]byte{4, 5})
	if len(h.buf) != 35 {
		t.Errorf("buffer length = %d, want the three pending bytes plus one chunk", len(h.buf))
	}
	if !bytes.Equal(h.buf[:5], []byte{1, 2, 3, 4, 5}) {
		t.Error("data should be at the beginning of buffer")
	}
	if !bytes.Equal(h.buf[5:], make([]byte, 30)) {
		t.Error("padding should be zeros")
	}
}

func TestHasherPutUint64(t *testing.T) {
	h := NewHasher()

	val := uint64(0x123456789ABCDEF0)
	h.PutUint64(val)

	if len(h.buf) != 32 {
		t.Errorf("buffer should be 32 bytes, got %d", len(h.buf))
	}

	// Check that the value is correctly encoded in little endian
	decoded := binary.LittleEndian.Uint64(h.buf[:8])
	if decoded != val {
		t.Errorf("decoded value %x doesn't match original %x", decoded, val)
	}

	// Check padding
	padding := h.buf[8:]
	expectedPadding := make([]byte, 24)
	if !bytes.Equal(padding, expectedPadding) {
		t.Error("padding should be zeros")
	}
}

func TestHasherPutUint32(t *testing.T) {
	h := NewHasher()

	val := uint32(0x12345678)
	h.PutUint32(val)

	if len(h.buf) != 32 {
		t.Errorf("buffer should be 32 bytes, got %d", len(h.buf))
	}

	decoded := binary.LittleEndian.Uint32(h.buf[:4])
	if decoded != val {
		t.Errorf("decoded value %x doesn't match original %x", decoded, val)
	}
}

func TestHasherPutUint16(t *testing.T) {
	h := NewHasher()

	val := uint16(0x1234)
	h.PutUint16(val)

	if len(h.buf) != 32 {
		t.Errorf("buffer should be 32 bytes, got %d", len(h.buf))
	}

	decoded := binary.LittleEndian.Uint16(h.buf[:2])
	if decoded != val {
		t.Errorf("decoded value %x doesn't match original %x", decoded, val)
	}
}

func TestHasherPutUint8(t *testing.T) {
	h := NewHasher()

	val := uint8(0xAB)
	h.PutUint8(val)

	if len(h.buf) != 32 {
		t.Errorf("buffer should be 32 bytes, got %d", len(h.buf))
	}

	if h.buf[0] != val {
		t.Errorf("first byte should be %x, got %x", val, h.buf[0])
	}
}

func TestHasherFillUpTo32(t *testing.T) {
	h := NewHasher()

	// Test with data that needs padding
	h.buf = []byte{1, 2, 3, 4, 5}
	h.FillUpTo32()

	if len(h.buf) != 32 {
		t.Errorf("buffer should be 32 bytes, got %d", len(h.buf))
	}

	// Test with data already aligned to 32
	h.Reset()
	h.buf = make([]byte, 32)
	h.FillUpTo32()

	if len(h.buf) != 32 {
		t.Errorf("buffer should remain 32 bytes, got %d", len(h.buf))
	}

	// Test with data larger than 32 but not aligned
	h.Reset()
	h.buf = make([]byte, 50)
	h.FillUpTo32()

	if len(h.buf) != 64 {
		t.Errorf("buffer should be padded to 64 bytes, got %d", len(h.buf))
	}
}

func TestHasherAppendBool(t *testing.T) {
	h := NewHasher()

	h.AppendBool(true)
	if len(h.buf) != 1 || h.buf[0] != 1 {
		t.Error("AppendBool(true) should append 1")
	}

	h.AppendBool(false)
	if len(h.buf) != 2 || h.buf[1] != 0 {
		t.Error("AppendBool(false) should append 0")
	}
}

func TestHasherAppendUint(t *testing.T) {
	h := NewHasher()

	// Test AppendUint8
	h.AppendUint8(0xAB)
	if len(h.buf) != 1 || h.buf[0] != 0xAB {
		t.Error("AppendUint8 failed")
	}

	// Test AppendUint16
	h.Reset()
	h.AppendUint16(0x1234)
	if len(h.buf) != 2 {
		t.Error("AppendUint16 should append 2 bytes")
	}
	decoded := binary.LittleEndian.Uint16(h.buf)
	if decoded != 0x1234 {
		t.Error("AppendUint16 encoding incorrect")
	}

	// Test AppendUint32
	h.Reset()
	h.AppendUint32(0x12345678)
	if len(h.buf) != 4 {
		t.Error("AppendUint32 should append 4 bytes")
	}
	decoded32 := binary.LittleEndian.Uint32(h.buf)
	if decoded32 != 0x12345678 {
		t.Error("AppendUint32 encoding incorrect")
	}

	// Test AppendUint64
	h.Reset()
	h.AppendUint64(0x123456789ABCDEF0)
	if len(h.buf) != 8 {
		t.Error("AppendUint64 should append 8 bytes")
	}
	decoded64 := binary.LittleEndian.Uint64(h.buf)
	if decoded64 != 0x123456789ABCDEF0 {
		t.Error("AppendUint64 encoding incorrect")
	}
}

func TestHasherAppend(t *testing.T) {
	h := NewHasher()

	data := []byte{1, 2, 3, 4, 5}
	h.Append(data)

	if len(h.buf) != 5 {
		t.Errorf("buffer should be 5 bytes, got %d", len(h.buf))
	}

	if !bytes.Equal(h.buf, data) {
		t.Error("buffer should contain appended data")
	}
}

func TestHasherPutRootVector(t *testing.T) {
	h := NewHasher()

	// Test with valid 32-byte roots
	roots := [][]byte{
		make([]byte, 32),
		make([]byte, 32),
	}

	// Fill with test data
	for i := range roots[0] {
		roots[0][i] = byte(i)
		roots[1][i] = byte(i + 32)
	}

	err := h.PutRootVector(roots)
	if err != nil {
		t.Errorf("PutRootVector returned error: %v", err)
	}

	// Test with invalid root size
	h.Reset()
	invalidRoots := [][]byte{
		make([]byte, 31), // Wrong size
	}

	err = h.PutRootVector(invalidRoots)
	if err == nil {
		t.Error("PutRootVector should return error for invalid root size")
	}

	// Test with maxCapacity
	h.Reset()
	err = h.PutRootVector(roots, 4)
	if err != nil {
		t.Errorf("PutRootVector with maxCapacity returned error: %v", err)
	}
}

func TestHasherPutUint64Array(t *testing.T) {
	h := NewHasher()

	values := []uint64{1, 2, 3, 4, 5}

	// Test fixed size array
	h.PutUint64Array(values)

	// Buffer should contain the values plus padding plus merkleization
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes after merkleization, got %d", len(h.buf))
	}

	// Test with maxCapacity (dynamic array)
	h.Reset()
	h.PutUint64Array(values, 10)

	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes after merkleization with mixin, got %d", len(h.buf))
	}
}

func TestParseBitlist(t *testing.T) {
	// Test valid bitlist
	bitlist := []byte{0b11010101, 0b00000001} // Last bit is sentinel

	dst := make([]byte, 0, 10)
	result, size := ParseBitlist(dst, bitlist)

	if size != 8 {
		t.Errorf("expected size 8, got %d", size)
	}

	if len(result) != 1 {
		t.Errorf("expected 1 byte result, got %d", len(result))
	}

	if result[0] != 0b11010101 {
		t.Errorf("expected 0b11010101, got 0b%08b", result[0])
	}

	// Test bitlist with trailing zeros
	bitlist2 := []byte{0b11010101, 0b00000000, 0b00000001}
	result2, size2 := ParseBitlist(dst[:0], bitlist2)

	if size2 != 16 {
		t.Errorf("expected size 16, got %d", size2)
	}

	if len(result2) != 1 {
		t.Errorf("expected trailing zeros removed, got %d bytes", len(result2))
	}
}

func TestHasherPutBitlist(t *testing.T) {
	h := NewHasher()

	bitlist := []byte{0b11010101, 0b00000001}
	maxSize := uint64(16)

	h.PutBitlist(bitlist, maxSize)

	// Should result in 32 bytes after merkleization with mixin
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes, got %d", len(h.buf))
	}
}

func TestHasherPutProgressiveBitlist(t *testing.T) {
	h := NewHasher()

	bitlist := []byte{0b11010101, 0b00000001}

	h.PutProgressiveBitlist(bitlist)

	// Should result in 32 bytes after progressive merkleization with mixin
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes, got %d", len(h.buf))
	}
}

func TestHasherPutBool(t *testing.T) {
	h := NewHasher()

	h.PutBool(true)
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes, got %d", len(h.buf))
	}

	// Check that it uses trueBytes
	expectedTrue := make([]byte, 32)
	expectedTrue[0] = 1
	if !bytes.Equal(h.buf, expectedTrue) {
		t.Error("PutBool(true) should use trueBytes")
	}

	h.Reset()
	h.PutBool(false)
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes, got %d", len(h.buf))
	}

	// Check that it uses falseBytes (all zeros)
	expectedFalse := make([]byte, 32)
	if !bytes.Equal(h.buf, expectedFalse) {
		t.Error("PutBool(false) should use falseBytes")
	}
}

func TestHasherPutBytes(t *testing.T) {
	h := NewHasher()

	// Test short bytes (≤32)
	shortData := []byte{1, 2, 3, 4, 5}
	h.PutBytes(shortData)

	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes for short data, got %d", len(h.buf))
	}

	// Test long bytes (>32) - should merkleize
	h.Reset()
	longData := make([]byte, 100)
	for i := range longData {
		longData[i] = byte(i)
	}

	h.PutBytes(longData)

	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes after merkleization, got %d", len(h.buf))
	}
}

// A scope opens on a chunk boundary: pending bytes are padded first, so the
// checkpoint separates them from the scope, as treeproof.Wrapper does.
func TestHasherIndex(t *testing.T) {
	h := NewHasher()

	if h.Index() != 0 {
		t.Error("Index should be 0 for empty hasher")
	}

	h.buf = append(h.buf, []byte{1, 2, 3}...)

	// A scope opens where the buffer stands; its own chunks are counted from
	// there, so nothing is padded here.
	if idx := h.Index(); idx != 3 {
		t.Errorf("Index = %d after three pending bytes, want the current position", idx)
	}
}

func TestHasherMerkleize(t *testing.T) {
	h := NewHasher()

	// Add some data
	h.buf = append(h.buf, make([]byte, 64)...) // Two 32-byte chunks
	for i := range h.buf {
		h.buf[i] = byte(i)
	}

	indx := 0
	h.Merkleize(indx)

	// Should result in 32 bytes (merkle root)
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes after merkleization, got %d", len(h.buf))
	}
}

func TestHasherMerkleizeWithMixin(t *testing.T) {
	h := NewHasher()

	// Add some data
	h.buf = append(h.buf, make([]byte, 50)...) // Will be padded

	indx := 0
	num := uint64(5)
	limit := uint64(2)

	h.MerkleizeWithMixin(indx, num, limit)

	// Should result in 32 bytes (merkle root with mixin)
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes after merkleization with mixin, got %d", len(h.buf))
	}
}

func TestHasherHash(t *testing.T) {
	h := NewHasher()

	// Test with exactly 32 bytes
	data := make([]byte, 32)
	h.buf = append(h.buf, data...)

	hash := h.Hash()
	if len(hash) != 32 {
		t.Errorf("expected 32 bytes hash, got %d", len(hash))
	}

	// Test with more than 32 bytes (should return last 32)
	h.buf = append(h.buf, make([]byte, 32)...)
	hash = h.Hash()
	if len(hash) != 32 {
		t.Errorf("expected 32 bytes hash, got %d", len(hash))
	}

	// Test with less than 32 bytes
	h.Reset()
	h.buf = append(h.buf, []byte{1, 2, 3}...)
	hash = h.Hash()
	if len(hash) != 3 {
		t.Errorf("expected 3 bytes hash, got %d", len(hash))
	}
}

func TestHasherHashRoot(t *testing.T) {
	h := NewHasher()

	// Test with exactly 32 bytes
	data := make([]byte, 32)
	for i := range data {
		data[i] = byte(i)
	}
	h.buf = append(h.buf, data...)

	root, err := h.HashRoot()
	if err != nil {
		t.Errorf("HashRoot returned error: %v", err)
	}

	if !bytes.Equal(root[:], data) {
		t.Error("HashRoot should return the 32-byte buffer")
	}

	// Test with wrong size
	h.Reset()
	h.buf = append(h.buf, []byte{1, 2, 3}...)

	_, err = h.HashRoot()
	if err == nil {
		t.Error("HashRoot should return error for non-32-byte buffer")
	}
}

func TestHasherGetDepth(t *testing.T) {
	h := NewHasher()

	tests := []struct {
		input    uint64
		expected uint8
	}{
		{0, 0},
		{1, 0},
		{2, 1},
		{3, 2},
		{4, 2},
		{5, 3},
		{8, 3},
		{16, 4},
		{32, 5},
	}

	for _, tt := range tests {
		result := h.getDepth(tt.input)
		if result != tt.expected {
			t.Errorf("getDepth(%d) = %d, want %d", tt.input, result, tt.expected)
		}
	}
}

func TestHasherMerkleizeImpl(t *testing.T) {
	h := NewHasher()

	// Test with empty input
	dst := make([]byte, 0, 32)
	result := h.merkleizeImpl(dst, []byte{}, 0)

	if len(result) != 32 {
		t.Errorf("expected 32 bytes for empty input, got %d", len(result))
	}

	// Test with single chunk
	input := make([]byte, 32)
	for i := range input {
		input[i] = byte(i)
	}

	result = h.merkleizeImpl(dst[:0], input, 1)
	if len(result) != 32 {
		t.Errorf("expected 32 bytes for single chunk, got %d", len(result))
	}

	if !bytes.Equal(result, input) {
		t.Error("single chunk should return input unchanged")
	}

	// Test with limit=1 but count=0 (should return zero bytes)
	result = h.merkleizeImpl(dst[:0], []byte{}, 1)
	expectedZero := make([]byte, 32)
	if !bytes.Equal(result, expectedZero) {
		t.Error("limit=1 with count=0 should return zero bytes")
	}

	// Test with multiple chunks to cover all merkleization paths
	input64 := make([]byte, 64) // Two chunks
	for i := range input64 {
		input64[i] = byte(i)
	}
	result = h.merkleizeImpl(dst[:0], input64, 2)
	if len(result) != 32 {
		t.Errorf("expected 32 bytes for two chunks, got %d", len(result))
	}

	// Test with larger input to cover deeper merkleization
	input128 := make([]byte, 128) // Four chunks
	for i := range input128 {
		input128[i] = byte(i)
	}
	result = h.merkleizeImpl(dst[:0], input128, 4)
	if len(result) != 32 {
		t.Errorf("expected 32 bytes for four chunks, got %d", len(result))
	}

	// A limit below the actual chunk count overflows the type it declares. The
	// tree keeps the depth the limit asks for, so the surplus chunks fall
	// outside it and the root is the one the chunks that fit produce -- what
	// fastssz returns for the same call, rather than a panic or a deeper tree.
	twoChunks := make([]byte, 64)
	twoChunks[0], twoChunks[32] = 1, 2
	over := h.merkleizeImpl(dst[:0], twoChunks, 1) // 2 chunks, limit 1
	if len(over) != 32 {
		t.Errorf("expected 32 bytes when limit is below count, got %d", len(over))
	}
	fits := h.merkleizeImpl(make([]byte, 0, 32), twoChunks[:32], 1)
	if !bytes.Equal(over, fits) {
		t.Error("an over-capacity list should hash as the chunks that fit")
	}
	deeper := h.merkleizeImpl(make([]byte, 0, 32), twoChunks, 2)
	if bytes.Equal(over, deeper) {
		t.Error("an over-capacity list must not grow the tree to fit")
	}
}

func TestHasherMerkleizeProgressive(t *testing.T) {
	h := NewHasher()

	// Add some data
	h.buf = append(h.buf, make([]byte, 96)...) // Three 32-byte chunks

	indx := 0
	h.MerkleizeProgressive(indx)

	// Should result in 32 bytes (progressive merkle root)
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes after progressive merkleization, got %d", len(h.buf))
	}
}

func TestHasherMerkleizeProgressiveWithMixin(t *testing.T) {
	h := NewHasher()

	// Add some data
	h.buf = append(h.buf, make([]byte, 50)...) // Will be padded

	indx := 0
	num := uint64(5)

	h.MerkleizeProgressiveWithMixin(indx, num)

	// Should result in 32 bytes (progressive merkle root with mixin)
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes after progressive merkleization with mixin, got %d", len(h.buf))
	}
}

func TestHasherMerkleizeProgressiveWithActiveFields(t *testing.T) {
	h := NewHasher()

	// Add some data
	h.buf = append(h.buf, make([]byte, 50)...) // Will be padded

	indx := 0
	activeFields := []byte{0xFF, 0x00, 0xAA}

	h.MerkleizeProgressiveWithActiveFields(indx, activeFields)

	// Should result in 32 bytes (progressive merkle root with active fields)
	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes after progressive merkleization with active fields, got %d", len(h.buf))
	}
}

func TestHasherMerkleizeProgressiveImpl(t *testing.T) {
	h := NewHasher()

	// Empty input yields zero_node(0): exactly one 32-byte zero chunk, so a
	// parent scope sees a single root chunk instead of 32 bogus zero chunks.
	dst := make([]byte, 0)
	result := h.merkleizeProgressiveImpl(dst, []byte{}, 0)

	if len(result) != 32 {
		t.Errorf("expected a single 32-byte zero chunk for empty input, got %d bytes", len(result))
	}

	// Verify it's all zeros
	for i, b := range result {
		if b != 0 {
			t.Errorf("expected all zeros, got non-zero byte %d at position %d", b, i)
		}
	}

	// Test with single chunk
	input := make([]byte, 32)
	for i := range input {
		input[i] = byte(i)
	}

	result = h.merkleizeProgressiveImpl(make([]byte, 0), input, 0)
	if len(result) != 32 {
		t.Errorf("expected 32 bytes for single chunk, got %d", len(result))
	}

	// Test with multiple chunks
	input = make([]byte, 96) // Three chunks
	result = h.merkleizeProgressiveImpl(make([]byte, 0), input, 0)
	if len(result) != 32 {
		t.Errorf("expected 32 bytes for multiple chunks, got %d", len(result))
	}
}

func TestDebugLogging(t *testing.T) {
	// Test logfn function
	logfn("test %s %d", "hello", 42)
	// This test just ensures the function doesn't panic
}

func TestDebugModeOperations(t *testing.T) {
	// Save original debug state
	originalDebug := debug
	defer func() {
		debug = originalDebug
	}()

	// Enable debug mode to test debug logging branches
	debug = true

	h := NewHasher()

	// Test Merkleize with debug logging
	h.buf = append(h.buf, make([]byte, 64)...)
	for i := range h.buf {
		h.buf[i] = byte(i)
	}
	h.Merkleize(0)

	// Test MerkleizeWithMixin with debug logging
	h.Reset()
	h.buf = append(h.buf, make([]byte, 50)...)
	h.MerkleizeWithMixin(0, 5, 2)

	// Test MerkleizeProgressive with debug logging
	h.Reset()
	h.buf = append(h.buf, make([]byte, 96)...)
	h.MerkleizeProgressive(0)

	// Test MerkleizeProgressiveWithMixin with debug logging
	h.Reset()
	h.buf = append(h.buf, make([]byte, 50)...)
	h.MerkleizeProgressiveWithMixin(0, 5)

	// Test MerkleizeProgressiveWithActiveFields with debug logging
	h.Reset()
	h.buf = append(h.buf, make([]byte, 50)...)
	activeFields := []byte{0xFF, 0x00, 0xAA}
	h.MerkleizeProgressiveWithActiveFields(0, activeFields)
}

func TestGlobalVariables(t *testing.T) {
	// Test that global pools exist by using them directly

	// Test that we can get hashers from pools
	h1 := DefaultHasherPool.Get()
	if h1 == nil {
		t.Error("DefaultHasherPool.Get() should not return nil")
	}
	DefaultHasherPool.Put(h1)

	h2 := FastHasherPool.Get()
	if h2 == nil {
		t.Error("FastHasherPool.Get() should not return nil")
	}
	FastHasherPool.Put(h2)
}

func TestHasherInterfaceCompliance(t *testing.T) {
	// Test that Hasher implements sszutils.HashWalker
	var _ sszutils.HashWalker = (*Hasher)(nil)

	h := NewHasher()

	// Test basic HashWalker methods
	h.AppendBytes32(make([]byte, 32))
	h.PutUint64(42)
	h.PutUint32(42)
	h.PutUint16(42)
	h.PutUint8(42)
	h.FillUpTo32()
	h.AppendBool(true)
	h.AppendUint64(42)
	h.AppendUint32(42)
	h.AppendUint16(42)
	h.AppendUint8(42)
	h.Append([]byte{1, 2, 3})

	// Test simpler operations that don't cause panics
	h.PutUint64Array([]uint64{1, 2, 3})
	_ = h.PutRootVector([][]byte{make([]byte, 32)})
	h.PutBool(true)
	h.PutBytes([]byte{1, 2, 3})

	// Test indexing and merkleization
	idx := h.Index()
	if idx == 0 {
		t.Error("Index should not be 0 after adding data")
	}

	h.Merkleize(idx)
	h.Merkleize(0)
	h.Hash()

	_, err := h.HashRoot()
	if err != nil {
		t.Errorf("HashRoot failed: %v", err)
	}
}

func TestParseBitlistEmptyInput(t *testing.T) {
	// Bug fix: ParseBitlist panicked on empty input (index out of range [-1])
	dst := make([]byte, 0, 10)
	result, size := ParseBitlist(dst, []byte{})

	if size != 0 {
		t.Errorf("expected size 0 for empty input, got %d", size)
	}
	if len(result) != 0 {
		t.Errorf("expected empty result for empty input, got %d bytes", len(result))
	}
}

func TestParseBitlistNoSentinel(t *testing.T) {
	// Bug fix: ParseBitlist panicked when last byte was 0x00 (no sentinel bit)
	// bits.Len8(0x00) returns 0, causing uint8(0) - 1 = 255 underflow
	dst := make([]byte, 0, 10)
	result, size := ParseBitlist(dst, []byte{0x00})

	if size != 0 {
		t.Errorf("expected size 0 for no sentinel, got %d", size)
	}
	if len(result) != 0 {
		t.Errorf("expected empty result for no sentinel, got %d bytes", len(result))
	}

	// Multiple zero bytes
	_, size = ParseBitlist(dst[:0], []byte{0xFF, 0x00})
	if size != 0 {
		t.Errorf("expected size 0 for trailing zero sentinel, got %d", size)
	}
}

func TestPutBitlistPreservesTmp(t *testing.T) {
	// Bug fix: PutBitlist/PutProgressiveBitlist corrupted h.tmp by setting it
	// to a zero-length slice via ParseBitlist, causing subsequent PutUint8 etc.
	// to panic with "index out of range [0] with length 0"
	h := NewHasher()

	// Call PutBitlist with empty bitlist
	h.PutBitlist([]byte{}, 16)

	// h.tmp should still be usable (length >= 1)
	if len(h.tmp) < 1 {
		t.Fatalf("h.tmp should have length >= 1 after PutBitlist, got %d", len(h.tmp))
	}

	// PutUint8 should not panic
	h.Reset()
	h.PutUint8(42)
	if len(h.buf) != 32 {
		t.Errorf("PutUint8 after PutBitlist should work, got %d bytes", len(h.buf))
	}
}

func TestPutProgressiveBitlistPreservesTmp(t *testing.T) {
	// Same bug as PutBitlist - PutProgressiveBitlist also corrupted h.tmp
	h := NewHasher()

	h.PutProgressiveBitlist([]byte{})

	if len(h.tmp) < 1 {
		t.Fatalf("h.tmp should have length >= 1 after PutProgressiveBitlist, got %d", len(h.tmp))
	}

	// PutUint8 should not panic
	h.Reset()
	h.PutUint8(42)
	if len(h.buf) != 32 {
		t.Errorf("PutUint8 after PutProgressiveBitlist should work, got %d bytes", len(h.buf))
	}
}

func TestParseBitlistWithHasherPreservesTmp(t *testing.T) {
	// ParseBitlistWithHasher also corrupted h.tmp via the same pattern
	h := NewHasher()

	_, size := ParseBitlistWithHasher(h, []byte{})
	if size != 0 {
		t.Errorf("expected size 0, got %d", size)
	}

	if len(h.tmp) < 1 {
		t.Fatalf("h.tmp should have length >= 1 after ParseBitlistWithHasher, got %d", len(h.tmp))
	}

	// PutUint8 should not panic
	h.PutUint8(42)
}

func TestBitlistThenHashTreeRoot(t *testing.T) {
	// Integration test: a container with a bitlist field followed by other fields
	// should not panic during HashTreeRoot when the bitlist is empty
	h := NewHasher()
	idx := h.Index()

	// Simulate a container with: bitlist field, then uint8 field
	// Field 0: empty bitlist
	h.PutBitlist([]byte{}, 64)

	// Field 1: uint8 - this used to panic because PutBitlist corrupted h.tmp
	h.PutUint8(42)

	h.Merkleize(idx)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

func TestGetZeroHashLevelBytesWrongLength(t *testing.T) {
	// Non-32-byte input exercises the early return guard.
	level, ok := GetZeroHashLevelBytes([]byte{1, 2, 3})
	if ok || level != 0 {
		t.Errorf("expected (0, false), got (%d, %v)", level, ok)
	}
}

func TestGetZeroHashLevelBytesValid(t *testing.T) {
	hash := GetZeroHash(3)
	level, ok := GetZeroHashLevelBytes(hash)
	if !ok || level != 3 {
		t.Errorf("expected (3, true), got (%d, %v)", level, ok)
	}
}

func TestCollapseWithoutLayer(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Collapse with no active layer should return immediately.
	h.Collapse()
}

func TestInternalMerkleizeAtCapacity(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Fill buffer so that PutUint64Array brings it to exact capacity,
	// exercising the capacity-growth guard in internalMerkleize.
	h.buf = make([]byte, 96, 128)
	for i := range h.buf {
		h.buf[i] = 0
	}

	h.PutUint64Array([]uint64{1, 2, 3, 4})

	if len(h.buf) != 96+32 {
		t.Errorf("expected 128 bytes, got %d", len(h.buf))
	}
}

func TestCollapseAllDepthsCapacityExpansion(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Shrink buffer capacity before Merkleize so collapseAllDepths
	// triggers its capacity expansion guard.
	indx := h.StartTree(sszutils.TreeTypeBinary)
	h.PutUint64(1)
	h.PutUint64(2)

	data := make([]byte, len(h.buf), len(h.buf)+32)
	copy(data, h.buf)
	h.buf = data

	h.Merkleize(indx)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

func TestProgressiveLayerZeroRoots(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Empty progressive layer exercises the nRoots==0 path.
	indx := h.StartTree(sszutils.TreeTypeProgressive)
	h.MerkleizeProgressive(indx)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

func TestProgressiveLayerZeroRootsWithMixin(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	indx := h.StartTree(sszutils.TreeTypeProgressive)
	h.MerkleizeProgressiveWithMixin(indx, 0)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

func TestMerkleizeProgressiveImplSmallTmp(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Shrink tmp below 64 bytes to exercise the tmp expansion guard.
	h.tmp = h.tmp[:10]

	indx := h.Index()
	h.PutUint64(1)
	h.PutUint64(2)
	h.PutUint64(3)
	h.FillUpTo32()
	h.MerkleizeProgressive(indx)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

func TestPutBytesExact32(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Exactly 32 bytes exercises the fast copy path (no padding).
	data := make([]byte, 32)
	for i := range data {
		data[i] = byte(i + 1)
	}
	h.PutBytes(data)

	if len(h.buf) != 32 {
		t.Errorf("expected 32 bytes, got %d", len(h.buf))
	}
	if !bytes.Equal(h.buf, data) {
		t.Error("PutBytes(32 bytes) should copy data directly")
	}
}

func TestCurrentIndex(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	if h.CurrentIndex() != 0 {
		t.Errorf("expected 0, got %d", h.CurrentIndex())
	}

	h.PutUint64(42)
	if h.CurrentIndex() != 32 {
		t.Errorf("expected 32, got %d", h.CurrentIndex())
	}
}

func TestMerkleizeImplEmptyWithLimit(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Empty input with limit > 1 exercises the zero-hash-at-depth path.
	indx := h.Index()
	h.MerkleizeWithMixin(indx, 0, 4)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

func TestCollapseAllDepthsTightCapacity(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Build a collapsed layer, then shrink buffer capacity before Merkleize
	// to exercise the capacity expansion guard in collapseAllDepths.
	indx := h.StartTree(sszutils.TreeTypeBinary)
	for i := range 300 {
		var chunk [32]byte
		binary.LittleEndian.PutUint64(chunk[:], uint64(i))
		h.buf = append(h.buf, chunk[:]...)
		if (i+1)%256 == 0 {
			h.Collapse()
		}
	}

	tightBuf := make([]byte, len(h.buf))
	copy(tightBuf, h.buf)
	h.buf = tightBuf

	h.Merkleize(indx)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

func TestCollapseAllDepthsRootMove(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Collapsed binary layer with limit exercises collapseAllDepths
	// depth expansion where the final root may need to be moved.
	indx := h.StartTree(sszutils.TreeTypeBinary)
	for i := range 512 {
		var chunk [32]byte
		binary.LittleEndian.PutUint64(chunk[:], uint64(i))
		h.buf = append(h.buf, chunk[:]...)
		if (i+1)%256 == 0 {
			h.Collapse()
		}
	}

	h.FillUpTo32()
	h.MerkleizeWithMixin(indx, 512, 1024)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

func TestCollapseAllDepthsEmptyCounts(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Call collapseAllDepths with an empty region (bufIdx == bufEnd)
	// so syncCollapseStateWithEnd finds zero chunks, exercising the
	// lowestDepth < 0 safety break. bufEnd must be >= 32 so the
	// post-loop root-move check doesn't underflow.
	h.buf = make([]byte, 64, 128)
	layer := &treeLayer{
		bufIdx:   32,
		maxDepth: 0,
		counts:   [maxTreeDepth]uint32{},
	}
	h.collapseAllDepths(layer, 32, 32, 0)
}

func TestCollapseAllDepthsRootNotAtIndx(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Mixed-depth data where the root ends up at a position different from indx.
	// With indx offset and limit-based expansion, the final root position
	// after collapse and depth expansion differs from indx.
	indx := 32
	h.buf = make([]byte, 32+3*32, 32+6*32)
	for i := range h.buf {
		h.buf[i] = byte(i)
	}

	layer := &treeLayer{
		bufIdx:    indx,
		collapsed: true,
		maxDepth:  1,
		counts:    [maxTreeDepth]uint32{1, 1},
	}
	h.collapseAllDepths(layer, indx, indx+3*32, 16)
}

func TestMaybeCollapseProgressiveConsumedZero(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Craft a state where leafCount >= baseSize but consuming any single
	// chunk would exceed baseSize, so consumed stays 0 (safety break).
	// counts[20] = 1 represents 2^20 leaves. baseSize at level 0 = 1.
	// A d20 chunk has 2^20 > 1 leaves, so it can't be consumed.
	// Use collapsed=true so syncCollapseState preserves our crafted counts
	// (the else branch would reinitialize from the buffer).
	h.buf = make([]byte, 32, 128)

	layer := h.pushLayer()
	layer.bufIdx = 0
	layer.incremental = true
	layer.progressive = true
	layer.collapsed = true
	layer.counts = [maxTreeDepth]uint32{}
	layer.counts[20] = 1
	layer.maxDepth = 20
	layer.progressiveCount = 0
	layer.progressiveLevel = 0

	h.maybeCollapseProgressive(layer)
}

func TestProgressiveRemainderOddHighDepth(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Exercise the `d > newMaxDepth` branch in the progressive remainder
	// compaction. We need a remainder where the ONLY data is a single chunk
	// at depth > 0 (so pairs=0, odd=1, and d > newMaxDepth which starts at 0).
	//
	// Set up: progressive layer at level 1 (baseSize=4), with collapsed=true
	// and counts = [0, 1, 1]. leafCount = 2+4 = 6 >= 4.
	// Finalization consumes 1 d2 chunk (4 leaves), leaving [0, 1].
	// Remainder compaction: d=1, n=1, pairs=0, odd=1. d(1) > newMaxDepth(0) = true.
	h.buf = make([]byte, 3*32, 256)
	for i := range h.buf {
		h.buf[i] = byte(i)
	}

	layer := h.pushLayer()
	layer.bufIdx = 0
	layer.incremental = true
	layer.progressive = true
	layer.collapsed = true
	layer.counts = [maxTreeDepth]uint32{0, 1, 1}
	layer.maxDepth = 2
	layer.progressiveCount = 0
	layer.progressiveLevel = 1

	h.maybeCollapseProgressive(layer)
}

func TestMerkleizeProgressiveImplNonAlignedLeft(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Input shorter than 32 bytes: left chunks get the full input
	// which is not 32-byte-aligned, exercising the left padding guard.
	input := make([]byte, 20)
	for i := range input {
		input[i] = byte(i + 1)
	}

	result := h.merkleizeProgressiveImpl(input[:0], input, 0)
	if len(result) != 32 {
		t.Errorf("expected 32-byte root, got %d", len(result))
	}
}

func TestMerkleizeProgressiveImplNonAlignedRight(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Input > 32 bytes where the right portion is not 32-byte-aligned,
	// exercising the right chunk padding guard.
	input := make([]byte, 50)
	for i := range input {
		input[i] = byte(i + 1)
	}

	result := h.merkleizeProgressiveImpl(input[:0], input, 0)
	if len(result) != 32 {
		t.Errorf("expected 32-byte root, got %d", len(result))
	}
}

func TestMerkleizeProgressiveImplTmpBelow32(t *testing.T) {
	h := FastHasherPool.Get()
	defer FastHasherPool.Put(h)

	// Shrink tmp below 32 bytes to exercise the inner tmp expansion guard.
	h.tmp = h.tmp[:5]

	indx := h.Index()
	h.PutUint64(1)
	h.PutUint64(2)
	h.FillUpTo32()
	h.MerkleizeProgressive(indx)

	_, err := h.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot failed: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Deferred cross-element batching correctness
// ---------------------------------------------------------------------------

// These tests validate the deferred cross-element batching in Merkleize against
// an independent reference that pre-reduces each element to its root (so the
// element merkleization never defers) and then merkleizes the roots. Both binary
// and progressive list shapes are covered, since deferral applies under either
// incremental parent.

func newH() *Hasher { return NewHasherWithHashFn(FastHasherPool.HashFn) }

// elemRoot computes the root of a fields-chunk container in isolation (top-level
// scope → no incremental parent → no deferral).
func elemRoot(fields, seed int) [32]byte {
	h := newH()
	idx := h.StartTree(sszutils.TreeTypeNone)
	for f := 0; f < fields; f++ {
		h.PutUint64(uint64(seed*1_000_003 + f))
	}
	h.Merkleize(idx)
	r, err := h.HashRoot()
	if err != nil {
		panic(err)
	}
	return r
}

func putElem(h *Hasher, fields, seed int) {
	idx := h.StartTree(sszutils.TreeTypeNone)
	for f := 0; f < fields; f++ {
		h.PutUint64(uint64(seed*1_000_003 + f))
	}
	h.Merkleize(idx) // defers when the parent scope is incremental
}

func TestDeferMatchesReference_Binary(t *testing.T) {
	const limit = 1 << 40
	for _, fields := range []int{2, 4, 8} { // power-of-two ⇒ deferred
		for _, n := range []int{0, 1, 2, 3, 255, 256, 257, 600} {
			// deferred path
			h := newH()
			idx := h.StartTree(sszutils.TreeTypeBinary)
			for i := 0; i < n; i++ {
				putElem(h, fields, i)
				if (i+1)%256 == 0 {
					h.Collapse()
				}
			}
			h.MerkleizeWithMixin(idx, uint64(n), sszutils.CalculateLimit(limit, uint64(n), 32))
			got, _ := h.HashRoot()

			// reference: pre-reduced roots, no deferral
			rh := newH()
			ridx := rh.StartTree(sszutils.TreeTypeBinary)
			for i := 0; i < n; i++ {
				r := elemRoot(fields, i)
				rh.AppendBytes32(r[:])
			}
			rh.MerkleizeWithMixin(ridx, uint64(n), sszutils.CalculateLimit(limit, uint64(n), 32))
			want, _ := rh.HashRoot()

			if got != want {
				t.Errorf("binary fields=%d n=%d: got %x want %x", fields, n, got, want)
			}
		}
	}
}

func TestDeferMatchesReference_Progressive(t *testing.T) {
	for _, fields := range []int{2, 4, 8} {
		for _, n := range []int{0, 1, 2, 3, 255, 256, 257, 600} {
			// deferred path
			h := newH()
			idx := h.StartTree(sszutils.TreeTypeProgressive)
			for i := 0; i < n; i++ {
				putElem(h, fields, i)
				if (i+1)%256 == 0 {
					h.Collapse()
				}
			}
			h.MerkleizeProgressiveWithMixin(idx, uint64(n))
			got, _ := h.HashRoot()

			// reference: pre-reduced roots, no deferral
			rh := newH()
			ridx := rh.StartTree(sszutils.TreeTypeProgressive)
			for i := 0; i < n; i++ {
				r := elemRoot(fields, i)
				rh.AppendBytes32(r[:])
			}
			rh.MerkleizeProgressiveWithMixin(ridx, uint64(n))
			want, _ := rh.HashRoot()

			if got != want {
				t.Errorf("progressive fields=%d n=%d: got %x want %x", fields, n, got, want)
			}
		}
	}
}

// TestDeferWideFieldElement covers an element whose first field is a
// >32-byte value (exercises the PutBytes two-chunk fast path inside a deferred
// element), validated against pre-reduced roots.
func TestDeferWideFieldElement(t *testing.T) {
	const limit = 1 << 40
	const n = 300

	mkRoot := func(seed int) [32]byte {
		h := newH()
		idx := h.StartTree(sszutils.TreeTypeNone)
		pub := make([]byte, 48)
		for j := range pub {
			pub[j] = byte(seed + j)
		}
		h.PutBytes(pub)                                 // field 0: 48-byte (2-chunk) field
		h.PutUint64(uint64(seed))                       // field 1
		h.PutUint64(uint64(seed * 7))                   // field 2
		h.PutBytes([]byte{byte(seed), byte(seed >> 8)}) // field 3 (<=32)
		h.Merkleize(idx)
		r, _ := h.HashRoot()
		return r
	}

	h := newH()
	idx := h.StartTree(sszutils.TreeTypeBinary)
	for i := 0; i < n; i++ {
		eidx := h.StartTree(sszutils.TreeTypeNone)
		pub := make([]byte, 48)
		for j := range pub {
			pub[j] = byte(i + j)
		}
		h.PutBytes(pub)
		h.PutUint64(uint64(i))
		h.PutUint64(uint64(i * 7))
		h.PutBytes([]byte{byte(i), byte(i >> 8)})
		h.Merkleize(eidx)
		if (i+1)%256 == 0 {
			h.Collapse()
		}
	}
	h.MerkleizeWithMixin(idx, uint64(n), sszutils.CalculateLimit(limit, uint64(n), 32))
	got, _ := h.HashRoot()

	rh := newH()
	ridx := rh.StartTree(sszutils.TreeTypeBinary)
	for i := 0; i < n; i++ {
		r := mkRoot(i)
		rh.AppendBytes32(r[:])
	}
	rh.MerkleizeWithMixin(ridx, uint64(n), sszutils.CalculateLimit(limit, uint64(n), 32))
	want, _ := rh.HashRoot()

	if got != want {
		t.Errorf("wide-field: got %x want %x", got, want)
	}
}

// TestFlushPendingNoPending covers the defensive no-op path of flushPending: when
// a layer has no deferred subtrees it must leave the buffer untouched. Callers
// normally guard this with `pendCount > 0`, so this exercises it directly.
func TestFlushPendingNoPending(t *testing.T) {
	h := newH()
	h.PutUint64(7)
	h.PutUint64(8)
	before := h.CurrentIndex()

	var layer treeLayer // pendCount == 0
	h.flushPending(&layer, false)

	if h.CurrentIndex() != before {
		t.Fatalf("flushPending with no pending changed the buffer: %d != %d", h.CurrentIndex(), before)
	}
}

// TestDeferProgressiveNoMixin checks that deferred composite elements under a
// progressive scope finalized via MerkleizeProgressive (no length mixin) reduce
// to the same root as pre-reduced element roots — exercising the flushPending
// path inside MerkleizeProgressive.
func TestDeferProgressiveNoMixin(t *testing.T) {
	for _, fields := range []int{2, 4} {
		for _, n := range []int{1, 2, 3, 16} {
			h := newH()
			idx := h.StartTree(sszutils.TreeTypeProgressive)
			for i := 0; i < n; i++ {
				putElem(h, fields, i) // defers into the progressive parent
			}
			h.MerkleizeProgressive(idx)
			got, _ := h.HashRoot()

			rh := newH()
			ridx := rh.StartTree(sszutils.TreeTypeProgressive)
			for i := 0; i < n; i++ {
				r := elemRoot(fields, i)
				rh.AppendBytes32(r[:])
			}
			rh.MerkleizeProgressive(ridx)
			want, _ := rh.HashRoot()

			if got != want {
				t.Errorf("progressive-no-mixin fields=%d n=%d: got %x want %x", fields, n, got, want)
			}
		}
	}
}

// TestDeferProgressiveActiveFields is the analogue for
// MerkleizeProgressiveWithActiveFields, exercising its flushPending path.
func TestDeferProgressiveActiveFields(t *testing.T) {
	activeFields := []byte{0x0f}
	for _, fields := range []int{2, 4} {
		for _, n := range []int{1, 2, 4} {
			h := newH()
			idx := h.StartTree(sszutils.TreeTypeProgressive)
			for i := 0; i < n; i++ {
				putElem(h, fields, i)
			}
			h.MerkleizeProgressiveWithActiveFields(idx, activeFields)
			got, _ := h.HashRoot()

			rh := newH()
			ridx := rh.StartTree(sszutils.TreeTypeProgressive)
			for i := 0; i < n; i++ {
				r := elemRoot(fields, i)
				rh.AppendBytes32(r[:])
			}
			rh.MerkleizeProgressiveWithActiveFields(ridx, activeFields)
			want, _ := rh.HashRoot()

			if got != want {
				t.Errorf("progressive-active-fields fields=%d n=%d: got %x want %x", fields, n, got, want)
			}
		}
	}
}

// GetZeroHash must clamp out-of-range depths to the nearest valid level instead
// of panicking on an out-of-bounds array access.
func TestGetZeroHashClampsOutOfRange(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("GetZeroHash panicked on out-of-range depth: %v", r)
		}
	}()

	if got := GetZeroHash(0); len(got) != 32 {
		t.Fatalf("GetZeroHash(0) length = %d, want 32", len(got))
	}

	zero := GetZeroHash(0)
	if !bytes.Equal(GetZeroHash(-1), zero) {
		t.Error("negative depth must clamp to level 0")
	}
	if !bytes.Equal(GetZeroHash(-1000), zero) {
		t.Error("large negative depth must clamp to level 0")
	}

	maxLevel := GetZeroHash(64)
	if !bytes.Equal(GetZeroHash(65), maxLevel) {
		t.Error("depth above range must clamp to the deepest level")
	}
	if !bytes.Equal(GetZeroHash(1<<20), maxLevel) {
		t.Error("very large depth must clamp to the deepest level")
	}
}

// getDepth must not underflow for chunk limits beyond 2^63, where NextPowerOfTwo
// wraps to zero. The deepest representable tree is 64.
func TestGetDepthOverflow(t *testing.T) {
	h := NewHasher()
	maxU := ^uint64(0)

	if got := h.getDepth(1 << 63); got != 63 {
		t.Errorf("getDepth(2^63) = %d, want 63", got)
	}

	for _, d := range []uint64{(1 << 63) + 1, (1 << 63) + (1 << 62), maxU - 100, maxU} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("getDepth(%d) panicked: %v", d, r)
				}
			}()
			if got := h.getDepth(d); got != 64 {
				t.Errorf("getDepth(%d) = %d, want 64", d, got)
			}
		}()
	}

	// A MaxUint64 limit must not index past the zeroHashes array.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("merkleizeImpl panicked on MaxUint64 limit: %v", r)
		}
	}()
	if res := h.merkleizeImpl(make([]byte, 0, 32), make([]byte, 32), maxU); len(res) != 32 {
		t.Errorf("merkleizeImpl returned %d bytes, want 32", len(res))
	}
}

// Void merkleization entry points have no error channel, so a too-small limit
// must clamp instead of panicking with an internal assertion.
// A limit below the chunk count is out of contract, and the reduction answers
// with the tree the chunks need rather than failing.
func TestMerkleizeWithMixinLimitBelowChunkCount(t *testing.T) {
	checks := []struct {
		name string
		fn   func(h *Hasher)
	}{
		{"MerkleizeWithMixin", func(h *Hasher) {
			indx := h.Index()
			for i := 0; i < 100; i++ {
				h.PutUint8(uint8(i))
			}
			h.MerkleizeWithMixin(indx, 100, 1)
		}},
		{"PutUint64Array", func(h *Hasher) {
			h.PutUint64Array([]uint64{1, 2, 3, 4, 5}, 2)
		}},
	}

	for _, c := range checks {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s panicked on a limit below the chunk count: %v", c.name, r)
				}
			}()
			h := DefaultHasherPool.Get()
			defer DefaultHasherPool.Put(h)
			c.fn(h)
		}()
	}
}

// PutRootVector has an error channel, so an over-capacity vector must be
// rejected with a list-length error rather than clamped.
func TestPutRootVectorRejectsOverCapacity(t *testing.T) {
	h := DefaultHasherPool.Get()
	defer DefaultHasherPool.Put(h)

	err := h.PutRootVector([][]byte{make([]byte, 32), make([]byte, 32)}, 1)
	if err == nil {
		t.Fatal("expected error when vector exceeds max capacity")
	}
	if !errors.Is(err, sszutils.ErrListTooBig) {
		t.Errorf("expected ErrListTooBig, got %v", err)
	}
}

// Every Merkleize variant must clamp out-of-range scope indices instead of
// panicking on a slice-bounds access.
func TestMerkleizeClampsOutOfRangeIndex(t *testing.T) {
	variants := []struct {
		name string
		call func(h *Hasher, idx int)
	}{
		{"Merkleize", func(h *Hasher, idx int) { h.Merkleize(idx) }},
		{"MerkleizeWithMixin", func(h *Hasher, idx int) { h.MerkleizeWithMixin(idx, 1, 1) }},
		{"MerkleizeProgressive", func(h *Hasher, idx int) { h.MerkleizeProgressive(idx) }},
		{"MerkleizeProgressiveWithMixin", func(h *Hasher, idx int) { h.MerkleizeProgressiveWithMixin(idx, 1) }},
		{"MerkleizeProgressiveWithActiveFields", func(h *Hasher, idx int) {
			h.MerkleizeProgressiveWithActiveFields(idx, []byte{0x01})
		}},
	}

	for _, v := range variants {
		for _, idx := range []int{-1, -100, 1000, 1 << 30} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("%s(%d) panicked: %v", v.name, idx, r)
					}
				}()
				h := DefaultHasherPool.Get()
				defer DefaultHasherPool.Put(h)
				h.PutUint64(42)
				v.call(h, idx)
			}()
		}
	}
}

// Concurrent hasher use must not race on lazy initialization. Run with -race.
func TestHasherInitConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h := DefaultHasherPool.Get()
			defer DefaultHasherPool.Put(h)
			h.PutUint64(1)
			_ = GetZeroHash(3)
		}()
	}
	wg.Wait()
}

// MerkleizeProgressive on an empty scope must produce a single 32-byte zero
// chunk, not the whole shared zero-byte scratch buffer.
func TestHasherMerkleizeProgressiveEmptyScope(t *testing.T) {
	h := NewHasher()
	idx := h.Index()
	h.MerkleizeProgressive(idx)
	root, err := h.HashRoot()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if root != [32]byte{} {
		t.Errorf("expected zero root for empty progressive scope, got %x", root)
	}
}

// Multi-chunk active-fields bitvectors must produce identical roots on every
// hash backend: hashing one oversized block in a single call is
// backend-dependent, so the bitvector has to be merkleized first.
func TestHasherProgressiveActiveFieldsBackendParity(t *testing.T) {
	for _, afLen := range []int{33, 64, 96} {
		af := make([]byte, afLen)
		af[0] = 0xff
		af[afLen-1] = 0x01

		run := func(h *Hasher) [32]byte {
			t.Helper()
			idx := h.Index()
			h.AppendUint64(1)
			h.FillUpTo32()
			h.MerkleizeProgressiveWithActiveFields(idx, af)
			root, err := h.HashRoot()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			return root
		}

		native := run(NewHasher())
		fast := run(FastHasherPool.Get())
		if native != fast {
			t.Errorf("active fields len %d: backend divergence native=%x fast=%x", afLen, native[:8], fast[:8])
		}
	}
}

// Deferred child subtrees must reduce the correct buffer window even when the
// pending run is no longer the buffer tail: raw chunks appended after (or
// between) deferred scopes and differently-sized siblings previously made
// flushPending hash the wrong bytes.
func TestHasherDeferredPendingNotTail(t *testing.T) {
	child := func(h *Hasher, vals ...uint64) {
		idx := h.Index()
		for _, v := range vals {
			h.AppendUint64(v)
			h.FillUpTo32()
		}
		h.Merkleize(idx)
	}

	scenarios := []struct {
		name  string
		build func(h *Hasher, idx int)
	}{
		{"raw chunk after deferred scope", func(h *Hasher, idx int) {
			child(h, 1, 2)
			h.AppendBytes32(make([]byte, 32))
			h.MerkleizeWithMixin(idx, 2, 16)
		}},
		{"raw chunk between deferred scopes", func(h *Hasher, idx int) {
			child(h, 1, 2)
			h.AppendBytes32(make([]byte, 32))
			child(h, 3, 4)
			h.MerkleizeWithMixin(idx, 3, 16)
		}},
		{"differently sized deferred siblings", func(h *Hasher, idx int) {
			child(h, 1, 2)
			child(h, 3, 4, 5, 6)
			h.MerkleizeWithMixin(idx, 2, 16)
		}},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			// incremental parent: deferral active
			h := NewHasher()
			idx := h.StartTree(sszutils.TreeTypeBinary)
			sc.build(h, idx)
			got, err := h.HashRoot()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			// non-incremental reference: children merkleize immediately
			h2 := NewHasher()
			idx2 := h2.Index()
			sc.build(h2, idx2)
			want, err := h2.HashRoot()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got != want {
				t.Errorf("incremental root %x != reference root %x", got[:8], want[:8])
			}
		})
	}
}

// Merkleize of a single sub-32-byte chunk (e.g. a packed vector of two
// uint64s) must zero-pad the region cleanly instead of reading stale bytes
// from the buffer's spare capacity, which on a pooled/reused hasher would
// otherwise yield a wrong, nondeterministic root.
func TestHasherMerkleizeSubChunkCleanPadding(t *testing.T) {
	small := func(h *Hasher) [32]byte {
		t.Helper()
		idx := h.StartTree(sszutils.TreeTypeBinary)
		h.AppendUint64(3)
		h.AppendUint64(3)
		h.Merkleize(idx)
		root, err := h.HashRoot()
		if err != nil {
			t.Fatal(err)
		}
		return root
	}

	fresh := small(NewHasher())

	// Dirty the backing array's spare capacity with non-zero bytes, then Reset
	// (which keeps the capacity) and hash the same small scope.
	dirty := NewHasher()
	dirty.Append(bytes.Repeat([]byte{0xff}, 256))
	dirty.Reset()
	got := small(dirty)

	if got != fresh {
		t.Errorf("sub-chunk merkleize read stale buffer: fresh=%x dirty=%x", fresh, got)
	}
}

// MerkleizeProgressiveWithActiveFields with an empty activeFields bitvector
// must produce a deterministic root, not one that depends on stale bytes left
// in a pooled hasher's buffer.
func TestHasherEmptyActiveFieldsDeterministic(t *testing.T) {
	run := func(h *Hasher) [32]byte {
		t.Helper()
		idx := h.StartTree(sszutils.TreeTypeNone)
		h.AppendUint64(1)
		h.FillUpTo32()
		h.MerkleizeProgressiveWithActiveFields(idx, []byte{})
		root, err := h.HashRoot()
		if err != nil {
			t.Fatal(err)
		}
		return root
	}

	fresh := run(NewHasher())

	// Dirty the buffer's spare capacity, then reuse the hasher.
	dirty := NewHasher()
	dirty.Append(bytes.Repeat([]byte{0xff}, 256))
	dirty.Reset()
	if got := run(dirty); got != fresh {
		t.Errorf("empty active fields root not deterministic: fresh=%x dirty=%x", fresh[:8], got[:8])
	}
}

// TestNativeHashWrapperOddLayer calls the native hash function directly with an
// odd chunk count (extra capacity avoids reading past the final padded pair),
// exercising the layerLen%2 rounding that the pre-padding hasher never reaches.
func TestNativeHashWrapperOddLayer(t *testing.T) {
	fn := NativeHashWrapper(sha256.New())
	input := make([]byte, 96, 128) // 3 chunks (odd)
	dst := make([]byte, 64)
	if err := fn(dst, input); err != nil {
		t.Fatalf("NativeHashWrapper odd layer: %v", err)
	}
}

// The zero-hash accessors answer from the built table whichever of them is
// the first hasher API touched.
func TestZeroHashAccessors(t *testing.T) {
	hashes := GetZeroHashes()
	if hashes[1] == ([32]byte{}) {
		t.Fatal("GetZeroHashes returned an all-zero table")
	}
	if lvl, ok := GetZeroHashLevelBytes(hashes[1][:]); !ok || lvl != 1 {
		t.Fatalf("GetZeroHashLevelBytes = (%d, %v); want (1, true)", lvl, ok)
	}
	if lvl, ok := GetZeroHashLevel(string(hashes[2][:])); !ok || lvl != 2 {
		t.Fatalf("GetZeroHashLevel = (%d, %v); want (2, true)", lvl, ok)
	}
}

// A packed run whose length is not a multiple of a chunk is padded before the
// collapsed scope is reduced: collapsing during the appends must not change
// the root of a vector of packed values.
func TestMerkleizeCollapsedPadsPartialChunk(t *testing.T) {
	cases := []struct {
		name  string
		count int
		width int
	}{
		{"uint64 x1025", 1025, 8},
		{"uint32 x2049", 2049, 4},
		{"uint16 x4097", 4097, 2},
		{"uint8 x8193", 8193, 1},
		{"uint64 x1027", 1027, 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := func(collapse bool) [32]byte {
				h := NewHasher()
				indx := h.StartTree(sszutils.TreeTypeBinary)
				for i := range tc.count {
					switch tc.width {
					case 8:
						h.AppendUint64(uint64(i + 1))
					case 4:
						h.AppendUint32(uint32(i + 1))
					case 2:
						h.AppendUint16(uint16(i + 1))
					default:
						h.AppendUint8(uint8(i + 1))
					}
					if collapse && (i+1)%256 == 0 {
						h.Collapse()
					}
				}
				h.Merkleize(indx)
				res, err := h.HashRoot()
				if err != nil {
					t.Fatalf("HashRoot: %v", err)
				}
				return res
			}
			if got, want := root(true), root(false); got != want {
				t.Fatalf("collapsed root %x != plain root %x", got, want)
			}
		})
	}
}

// Inside a packed scope the Put* forms append the packed bytes of their value;
// outside one they stay whole chunks, and a scope opened inside a packed one
// is a normal scope again.
func TestPackedScopePut(t *testing.T) {
	packed := NewHasher()
	defer packed.Reset()
	idx := packed.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
	packed.PutUint64(1)
	packed.PutUint32(2)
	packed.PutUint16(3)
	packed.PutUint8(4)
	packed.PutBool(true)
	packed.PutBytes([]byte{5, 6})
	if got := packed.CurrentIndex() - idx; got != 8+4+2+1+1+2 {
		t.Fatalf("packed scope holds %d bytes, want 18", got)
	}
	packed.FillUpTo32()
	packed.Merkleize(idx)
	packedRoot := packed.Hash()

	appended := NewHasher()
	defer appended.Reset()
	idx = appended.StartTree(sszutils.TreeTypeBinary)
	appended.AppendUint64(1)
	appended.AppendUint32(2)
	appended.AppendUint16(3)
	appended.AppendUint8(4)
	appended.AppendBool(true)
	appended.Append([]byte{5, 6})
	appended.FillUpTo32()
	appended.Merkleize(idx)
	if !bytes.Equal(packedRoot, appended.Hash()) {
		t.Fatalf("packed puts %x != appends %x", packedRoot, appended.Hash())
	}

	chunks := NewHasher()
	defer chunks.Reset()
	idx = chunks.StartTree(sszutils.TreeTypeBinary)
	chunks.PutUint64(1)
	chunks.PutUint64(2)
	if got := chunks.CurrentIndex() - idx; got != 64 {
		t.Fatalf("plain scope holds %d bytes, want 64", got)
	}

	nested := NewHasher()
	defer nested.Reset()
	outer := nested.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
	inner := nested.StartTree(sszutils.TreeTypeNone)
	nested.PutUint64(1)
	if got := nested.CurrentIndex() - inner; got != 32 {
		t.Fatalf("scope inside a packed scope holds %d bytes, want 32", got)
	}
	nested.Merkleize(inner)
	nested.PutUint64(2)
	if got := nested.CurrentIndex() - outer; got != 40 {
		t.Fatalf("packed scope after a nested scope holds %d bytes, want 40", got)
	}
}

// A collapse hint asks for part of a scope to be reduced early. It is a hint:
// for a value that fits its type's capacity the root is the same with and
// without it, across the batch threshold that makes the hint fire.
func TestHasherCollapseDoesNotMoveRoot(t *testing.T) {
	root := func(collapse bool, chunks int, limit uint64) [32]byte {
		t.Helper()
		h := NewHasher()
		idx := h.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < chunks; i++ {
			h.PutUint64(uint64(i + 1))
			if collapse {
				h.Collapse()
			}
		}
		h.MerkleizeWithMixin(idx, uint64(chunks), limit)
		res, err := h.HashRoot()
		if err != nil {
			t.Fatalf("chunks=%d collapse=%v: %v", chunks, collapse, err)
		}
		return res
	}
	for _, chunks := range []int{1, 255, 256, 257, 600, 1025} {
		limit := uint64(2048)
		if plain, collapsed := root(false, chunks, limit), root(true, chunks, limit); plain != collapsed {
			t.Errorf("chunks=%d: plain %x, collapsed %x", chunks, plain, collapsed)
		}
	}
}

// A hash function that fails leaves the buffer holding bytes it never
// produced, so HashRoot reports the failure instead of a root built from
// them. The first failure is the one reported.
func TestHashRootReportsHashFnError(t *testing.T) {
	first := errors.New("hash backend unavailable")
	later := errors.New("hash backend still unavailable")

	var calls int
	failing := false
	good := NativeHashWrapperFactory(sha256.New)
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		if !failing {
			return good(dst, src)
		}
		calls++
		if calls == 1 {
			return first
		}
		return later
	})
	// The function answers while the hasher is made, which identifies its
	// hash, and fails from here on.
	failing = true

	idx := hh.Index()
	for i := 0; i < 32; i++ {
		hh.PutUint64(uint64(i))
	}
	hh.Merkleize(idx)

	root, err := hh.HashRoot()
	if !errors.Is(err, first) {
		t.Fatalf("HashRoot err = %v, want %v", err, first)
	}
	if root != ([32]byte{}) {
		t.Errorf("HashRoot returned %x alongside the error", root)
	}
	if calls < 2 {
		t.Fatalf("hash function called %d times; the test needs a failure after the first", calls)
	}
}

// Hash performs the pending reduction, so HashErr is nil before it and reports
// a refusal after, and the bytes it returned are then not the root.
func TestHashReportsARefusalNoEarlierCallCould(t *testing.T) {
	refused := errors.New("hash backend unavailable")
	good := NativeHashWrapperFactory(sha256.New)
	var refuse bool
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		if refuse {
			return refused
		}
		return good(dst, src)
	})

	// A scope nested in an open incremental one leaves its reduction pending
	// for Hash.
	fill := func() {
		outer := hh.StartTree(sszutils.TreeTypeBinary)
		inner := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutUint64(1)
		hh.FillUpTo32()
		hh.PutUint64(2)
		hh.FillUpTo32()
		hh.Merkleize(inner)
		_ = outer
	}

	fill()
	want := bytes.Clone(hh.Hash())

	hh.Reset()
	refuse = true
	fill()
	if err := hh.HashErr(); err != nil {
		t.Fatalf("HashErr before Hash = %v, want nil", err)
	}
	got := bytes.Clone(hh.Hash())
	if err := hh.HashErr(); !errors.Is(err, refused) {
		t.Errorf("HashErr after Hash = %v, want the refusal", err)
	}
	if bytes.Equal(got, want) {
		t.Errorf("Hash returned the root %x under a refusing backend", got)
	}
}

// Reset clears the hash error, so a pooled hasher never reports the failure
// its predecessor hit.
func TestResetClearsHashFnError(t *testing.T) {
	good := NativeHashWrapperFactory(sha256.New)
	failing := true
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		if failing {
			return errors.New("hash backend unavailable")
		}
		return good(dst, src)
	})

	idx := hh.Index()
	for i := 0; i < 32; i++ {
		hh.PutUint64(uint64(i))
	}
	hh.Merkleize(idx)
	if _, err := hh.HashRoot(); err == nil {
		t.Fatal("HashRoot returned no error while the hash function was failing")
	}

	failing = false
	hh.Reset()

	idx = hh.Index()
	for i := 0; i < 32; i++ {
		hh.PutUint64(uint64(i))
	}
	hh.Merkleize(idx)
	got, err := hh.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot after Reset: %v", err)
	}

	want := NewHasher()
	idx = want.Index()
	for i := 0; i < 32; i++ {
		want.PutUint64(uint64(i))
	}
	want.Merkleize(idx)
	wantRoot, err := want.HashRoot()
	if err != nil {
		t.Fatalf("reference HashRoot: %v", err)
	}
	if got != wantRoot {
		t.Errorf("root after Reset %x, want %x", got, wantRoot)
	}
}

// A deferred run holds uniform, contiguous subtrees: a child of another
// chunk count, or one that follows raw chunks appended after the run, flushes
// the run first and still lands at the position its parent expects, so the
// root equals that of the same scopes reduced in place.
func TestDeferredRunFlushedOnShapeChange(t *testing.T) {
	child := func(hh *Hasher, open func() int, chunks int, seed uint64) {
		idx := open()
		for c := 0; c < chunks; c++ {
			hh.PutUint64(seed + uint64(c))
		}
		hh.Merkleize(idx)
	}
	for _, tc := range []struct {
		name string
		walk func(hh *Hasher, open func() int)
	}{
		{"child of another chunk count", func(hh *Hasher, open func() int) {
			child(hh, open, 2, 1)
			child(hh, open, 2, 3)
			child(hh, open, 4, 5)
			child(hh, open, 4, 9)
		}},
		{"raw chunk after the run", func(hh *Hasher, open func() int) {
			child(hh, open, 2, 1)
			child(hh, open, 2, 3)
			hh.PutUint64(7)
			child(hh, open, 2, 8)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deferred := NewHasher()
			outer := deferred.StartTree(sszutils.TreeTypeBinary)
			tc.walk(deferred, func() int { return deferred.StartTree(sszutils.TreeTypeNone) })
			deferred.MerkleizeWithMixin(outer, 4, 16)
			got, err := deferred.HashRoot()
			if err != nil {
				t.Fatalf("deferred HashRoot: %v", err)
			}

			inPlace := NewHasher()
			outer = inPlace.StartTree(sszutils.TreeTypeBinary)
			tc.walk(inPlace, inPlace.Index)
			inPlace.MerkleizeWithMixin(outer, 4, 16)
			want, err := inPlace.HashRoot()
			if err != nil {
				t.Fatalf("in-place HashRoot: %v", err)
			}
			if got != want {
				t.Fatalf("deferred root %x != in-place root %x", got[:8], want[:8])
			}
		})
	}
}

// A hasher made for a function that fails its first call, and answers from
// the second on, pads with the zero subtree roots of the hash that function
// computes.
func TestHasherOfAFunctionThatFailedAtFirst(t *testing.T) {
	sha := NativeHashWrapperFactory(sha256.New)
	var calls atomic.Int32
	hh := NewHasherWithHashFn(func(dst, input []byte) error {
		if calls.Add(1) == 1 {
			return errors.New("refused")
		}
		return sha(dst, input)
	})

	root := func(hh *Hasher) [32]byte {
		idx := hh.Index()
		hh.PutUint64(1)
		hh.MerkleizeWithMixin(idx, 1, 8)
		hashed, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}

		return hashed
	}
	if got, want := root(hh), root(NewHasher()); got != want {
		t.Errorf("root %x, want %x", got, want)
	}
	if !hh.Algorithm().Compatible(SHA256) {
		t.Error("the hasher is not one of a SHA256 function")
	}
}

// smallValueRoot is the root of a byte value of two to four chunks, computed
// with one SHA256 call per node.
func smallValueRoot(b []byte) []byte {
	if len(b) <= 64 {
		var in [64]byte
		copy(in[:], b)
		root := sha256.Sum256(in[:])
		return root[:]
	}
	var in [128]byte
	copy(in[:], b)
	left, right := sha256.Sum256(in[:64]), sha256.Sum256(in[64:])
	root := sha256.Sum256(append(left[:], right[:]...))
	return root[:]
}

// smallValue returns a value of size bytes that differs per element and field.
func smallValue(elem, field, size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(elem*31 + field*7 + i)
	}
	return b
}

// Values of two to four chunks are reduced through the queue of small
// reductions. A walk that puts them has the root of the same walk putting
// their roots as plain chunks, whatever closes the scope they sit in and
// however many are queued when it does.
func TestHasherSmallReductions(t *testing.T) {
	sizes := []int{48, 96, 33, 64, 65, 128}

	// walk drives one sequence; put appends a small value either as its
	// bytes or as its root.
	type walk func(hh *Hasher, n int, put func(hh *Hasher, b []byte))
	walks := map[string]walk{
		"list of containers": func(hh *Hasher, n int, put func(*Hasher, []byte)) {
			idx := hh.StartTree(sszutils.TreeTypeBinary)
			for i := 0; i < n; i++ {
				ci := hh.StartTree(sszutils.TreeTypeNone)
				put(hh, smallValue(i, 0, 48))
				put(hh, smallValue(i, 1, 96))
				hh.PutUint64(uint64(i))
				put(hh, smallValue(i, 2, sizes[i%len(sizes)]))
				hh.Merkleize(ci)
				if (i+1)%256 == 0 {
					hh.Collapse()
				}
			}
			hh.MerkleizeWithMixin(idx, uint64(n), 1<<20)
		},
		"list of values": func(hh *Hasher, n int, put func(*Hasher, []byte)) {
			idx := hh.StartTree(sszutils.TreeTypeBinary)
			for i := 0; i < n; i++ {
				put(hh, smallValue(i, 0, sizes[i%len(sizes)]))
				if (i+1)%256 == 0 {
					hh.Collapse()
				}
			}
			hh.MerkleizeWithMixin(idx, uint64(n), 1<<20)
		},
		"progressive list of values": func(hh *Hasher, n int, put func(*Hasher, []byte)) {
			idx := hh.StartTree(sszutils.TreeTypeProgressive)
			for i := 0; i < n; i++ {
				put(hh, smallValue(i, 0, sizes[i%len(sizes)]))
				if (i+1)%256 == 0 {
					hh.Collapse()
				}
			}
			hh.MerkleizeProgressiveWithMixin(idx, uint64(n))
		},
		"legacy scopes": func(hh *Hasher, n int, put func(*Hasher, []byte)) {
			idx := hh.Index()
			for i := 0; i < n; i++ {
				ci := hh.Index()
				put(hh, smallValue(i, 0, 48))
				hh.PutUint64(uint64(i))
				put(hh, smallValue(i, 1, 96))
				hh.Merkleize(ci)
			}
			hh.Merkleize(idx)
		},
		"container": func(hh *Hasher, n int, put func(*Hasher, []byte)) {
			idx := hh.StartTree(sszutils.TreeTypeNone)
			for i := 0; i < n; i++ {
				put(hh, smallValue(i, 0, sizes[i%len(sizes)]))
				hh.PutUint64(uint64(i))
			}
			hh.Merkleize(idx)
		},
	}

	for name, drive := range walks {
		for _, n := range []int{1, 3, 255, 256, 257, 1000} {
			t.Run(fmt.Sprintf("%s/%d", name, n), func(t *testing.T) {
				want := NewHasher()
				drive(want, n, func(hh *Hasher, b []byte) { hh.PutBytes(smallValueRoot(b)) })
				wantRoot, err := want.HashRoot()
				if err != nil {
					t.Fatalf("roots as chunks: %v", err)
				}

				got := NewHasher()
				drive(got, n, func(hh *Hasher, b []byte) { hh.PutBytes(b) })
				gotRoot, err := got.HashRoot()
				if err != nil {
					t.Fatalf("values: %v", err)
				}
				if gotRoot != wantRoot {
					t.Fatalf("root %x != root of the reduced values %x", gotRoot, wantRoot)
				}
				if got.queuedEnd != 0 || len(got.queued.small[0].off)+len(got.queued.small[1].off) != 0 {
					t.Fatalf("small reductions left queued after HashRoot")
				}
			})
		}
	}
}

// Hash hands out the root of a small value put last: its hole is filled
// before the tail of the buffer is read.
func TestHasherSmallReductionReadByHash(t *testing.T) {
	for _, size := range []int{48, 96} {
		hh := NewHasher()
		hh.PutUint64(7)
		value := smallValue(1, 0, size)
		hh.PutBytes(value)
		if got, want := hh.Hash(), smallValueRoot(value); !bytes.Equal(got, want) {
			t.Errorf("%d bytes: Hash %x, want %x", size, got, want)
		}
	}
}

// A hash function that fails while the queued small values are reduced is
// reported by HashRoot, and Reset drops what was queued.
func TestHasherSmallReductionHashError(t *testing.T) {
	errBackend := errors.New("hash backend unavailable")
	fail := true
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		if fail {
			return errBackend
		}
		return defaultHash(dst, src)
	})

	idx := hh.StartTree(sszutils.TreeTypeNone)
	hh.PutBytes(smallValue(0, 0, 48))
	hh.PutBytes(smallValue(0, 1, 96))
	hh.Merkleize(idx)
	if _, err := hh.HashRoot(); !errors.Is(err, errBackend) {
		t.Fatalf("HashRoot err = %v, want %v", err, errBackend)
	}

	hh.Reset()
	hh.PutBytes(smallValue(0, 0, 48))
	fail = false
	hh.Reset()
	if hh.queuedEnd != 0 || len(hh.queued.small[0].off) != 0 {
		t.Fatalf("Reset left a small reduction queued")
	}

	value := smallValue(2, 0, 48)
	hh.PutBytes(value)
	root, err := hh.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot after Reset: %v", err)
	}
	if !bytes.Equal(root[:], smallValueRoot(value)) {
		t.Fatalf("root after Reset %x, want %x", root, smallValueRoot(value))
	}
}

// A hasher that has walked a value once walks it again without allocating:
// the queues of small reductions keep their memory across Reset.
func TestHasherSmallReductionsAllocFree(t *testing.T) {
	var pubkey [48]byte
	var signature [96]byte
	drive := func(hh *Hasher) {
		idx := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < 2000; i++ {
			pubkey[0], signature[0] = byte(i), byte(i>>8)
			ci := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutBytes(pubkey[:])
			hh.PutBytes(signature[:])
			hh.PutUint64(uint64(i))
			hh.PutUint64(uint64(i))
			hh.Merkleize(ci)
			if (i+1)%256 == 0 {
				hh.Collapse()
			}
		}
		hh.MerkleizeWithMixin(idx, 2000, 1<<20)
		if _, err := hh.HashRoot(); err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		hh.Reset()
	}

	// The hash function is one that keeps no pool of its own, so every
	// allocation counted is the hasher's.
	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	drive(hh)
	if allocs := testing.AllocsPerRun(10, func() { drive(hh) }); allocs != 0 {
		t.Errorf("a warm hasher allocated %v times per walk, want 0", allocs)
	}
}

// A failure of a queued small value is the first of the walk when a later
// reduction fails too, and HashErr reports it although nothing has read the
// value's root yet.
func TestHasherSmallReductionErrorOrder(t *testing.T) {
	errSmall, errLater := errors.New("small value failed"), errors.New("later reduction failed")
	value := smallValue(0, 0, 48)
	newHasher := func() *Hasher {
		ready := false
		hh := NewHasherWithHashFn(func(dst, src []byte) error {
			switch {
			case !ready:
				return defaultHash(dst, src)
			case len(src) == 64 && bytes.Equal(src[:48], value):
				return errSmall
			default:
				return errLater
			}
		})
		ready = true
		return hh
	}

	hh := newHasher()
	hh.PutBytes(value)
	if err := hh.HashErr(); !errors.Is(err, errSmall) {
		t.Fatalf("HashErr = %v, want %v", err, errSmall)
	}

	hh = newHasher()
	idx := hh.StartTree(sszutils.TreeTypeNone)
	hh.PutBytes(value)
	hh.PutBytes(make([]byte, 200))
	hh.Merkleize(idx)
	if _, err := hh.HashRoot(); !errors.Is(err, errSmall) {
		t.Fatalf("HashRoot err = %v, want %v", err, errSmall)
	}
}

// A uint64 list of more than a megabyte, appended whole where its packed scope
// opens, is taken a megabyte at a time with the scope collapsed behind each
// piece. It has the root of the list appended in small pieces without any
// hint, with and without async hashing, on both sides of a megabyte. The
// hasher's array stays the size of a job buffer.
func TestHasherUint64SlicePieces(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	const step = 1 << 17
	for _, n := range []int{0, 1, 1000, step - 1, step, step + 1, 3*step + 12345} {
		values := make([]uint64, n)
		for i := range values {
			values[i] = uint64(i)*0x9e3779b97f4a7c15 + 1
		}
		root := func(hh *Hasher, pieces bool) [32]byte {
			outer := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(7)
			idx := hh.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
			if pieces {
				sszutils.HashUint64Slice(hh, values)
			} else {
				for enc := sszutils.MarshalUint64Slice(nil, values); len(enc) > 0; {
					piece := min(len(enc), 4096)
					hh.Append(enc[:piece])
					enc = enc[piece:]
				}
			}
			hh.MerkleizeWithMixin(idx, uint64(n), sszutils.CalculateLimit(1<<30, uint64(n), 8))
			hh.Merkleize(outer)
			got, err := hh.HashRoot()
			if err != nil {
				t.Fatalf("%d values: HashRoot: %v", n, err)
			}
			return got
		}

		want := root(NewHasher(), false)
		if got := root(NewHasher(), true); got != want {
			t.Errorf("%d values: root in pieces %x, want %x", n, got, want)
		}
		async := NewHasherWithHashFn(hashtree.HashByteSlice)
		async.SetAsyncHashing(true)
		if got := root(async, true); got != want {
			t.Errorf("%d values: async root in pieces %x, want %x", n, got, want)
		}
		if n > step && cap(async.buf) > 2*asyncSpareSize {
			t.Errorf("%d values: the hasher's array grew to %d bytes", n, cap(async.buf))
		}

		// PutUint64Array reduces the values where they are appended, inside
		// whatever scope is open: no hint reaches that scope.
		list := NewHasher()
		outer := list.StartTree(sszutils.TreeTypeBinary)
		list.PutUint64(7)
		list.PutUint64Array(values, 1<<30)
		list.Merkleize(outer)
		got, err := list.HashRoot()
		if err != nil {
			t.Fatalf("%d values: PutUint64Array: %v", n, err)
		}
		ref := NewHasher()
		outer = ref.StartTree(sszutils.TreeTypeBinary)
		ref.PutUint64(7)
		idx := ref.Index()
		ref.Append(sszutils.MarshalUint64Slice(nil, values))
		ref.MerkleizeWithMixin(idx, uint64(n), sszutils.CalculateLimit(1<<30, uint64(n), 8))
		ref.Merkleize(outer)
		if wantArr, _ := ref.HashRoot(); got != wantArr {
			t.Errorf("%d values: PutUint64Array root %x, want %x", n, got, wantArr)
		}
	}
}

// Hash returns the last 32 bytes appended, also behind content of more than a
// megabyte that the hasher took in pieces, with and without async hashing.
func TestHasherLargeAppendKeepsTail(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	for _, size := range []int{asyncBufSize + 8, asyncBufSize + 31, asyncBufSize + 32, 2*asyncBufSize + 8, 3 * asyncBufSize, 3*asyncBufSize + 40} {
		content := make([]byte, size)
		for i := range content {
			content[i] = byte(i*13 + i>>9 + 1)
		}
		for _, async := range []bool{false, true} {
			hh := NewHasherWithHashFn(hashtree.HashByteSlice)
			hh.SetAsyncHashing(async)
			hh.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
			hh.Append(content)
			if got := hh.Hash(); !bytes.Equal(got, content[size-32:]) {
				t.Errorf("%d bytes, async %v: tail %x, want the last appended bytes %x", size, async, got, content[size-32:])
			}
			hh.Reset()
		}
	}
}

// Content of more than a megabyte appended outside of every scope stays in the
// buffer as it is: there is no scope to collapse behind its pieces.
func TestHasherLargeAppendOutsideScope(t *testing.T) {
	content := make([]byte, asyncBufSize+32)
	for i := range content {
		content[i] = byte(i*13 + i>>9 + 1)
	}
	hh := NewHasher()
	hh.Append(content)
	if !bytes.Equal(hh.buf, content) {
		t.Errorf("the buffer holds %d bytes, want the %d appended bytes unchanged", len(hh.buf), len(content))
	}
}

// Content of more than a megabyte appended behind a region that was opened
// with Index and already reduced leaves that region alone: the caller can mix
// the content into it and reduce it again, in any enclosing scope, and gets
// what appending the content value by value gives.
func TestHasherLargeAppendBehindReducedRegion(t *testing.T) {
	values := make([]uint64, 200000)
	for i := range values {
		values[i] = uint64(i)*3 + 1
	}
	for _, shape := range []sszutils.TreeType{
		sszutils.TreeTypeNone, sszutils.TreeTypeBinary, sszutils.TreeTypeProgressive,
		sszutils.TreeTypeBinary | sszutils.TreeTypePacked,
	} {
		for _, lead := range []int{0, 3, 300} {
			walk := func(whole bool) (root [32]byte, err error) {
				hh := NewHasher()
				outer := hh.StartTree(shape)
				for i := 0; i < lead; i++ {
					hh.AppendBytes32(smallValue(i, 0, 32))
				}
				indx := hh.Index()
				hh.AppendBytes32(smallValue(7, 1, 32))
				hh.Merkleize(indx)
				if whole {
					sszutils.HashUint64Slice(hh, values)
				} else {
					for _, v := range values {
						hh.AppendUint64(v)
					}
				}
				hh.Merkleize(indx)
				hh.AppendBytes32(smallValue(9, 2, 32))
				hh.Merkleize(outer)
				return hh.HashRoot()
			}
			want, wantErr := walk(false)
			got, err := walk(true)
			if got != want || !errors.Is(err, wantErr) {
				t.Errorf("shape %d behind %d chunks: root %x (%v), want %x (%v)", shape, lead, got, err, want, wantErr)
			}
		}
	}
}

// refListRoot is the root of a list of chunks under a limit of limit chunks
// with num mixed in, computed with one SHA256 call per node.
func refListRoot(chunks [][32]byte, limit, num uint64) [32]byte {
	depth := 0
	for uint64(1)<<depth < limit {
		depth++
	}
	zero := [32]byte{}
	layer := chunks
	for level := 0; level < depth; level++ {
		if len(layer) == 0 {
			layer = [][32]byte{zero}
		}
		if len(layer)%2 == 1 {
			layer = append(layer[:len(layer):len(layer)], zero)
		}
		next := make([][32]byte, len(layer)/2)
		for i := range next {
			next[i] = sha256.Sum256(append(layer[2*i][:], layer[2*i+1][:]...))
		}
		layer = next
		zero = sha256.Sum256(append(zero[:], zero[:]...))
	}
	root := zero
	if len(layer) > 0 {
		root = layer[0]
	}
	var length [32]byte
	binary.LittleEndian.PutUint64(length[:], num)
	return sha256.Sum256(append(root[:], length[:]...))
}

// The climb of a closed list to the depth of its limit and its length mixin
// are queued, and sibling lists make them together. Whatever the lists of a
// run look like -- empty, one chunk, many, at one limit or at several -- and
// whatever closes the scope around them, each has the root a list hashed on
// its own has, and the walk makes no hash call of a single pair for them.
func TestHasherListClimbs(t *testing.T) {
	limits := []uint64{1 << 20, 1 << 5, 1 << 20, 4, 1 << 20, 1 << 36}
	listOf := func(i int, mixed bool) (chunks [][32]byte, limit uint64) {
		limit = 1 << 20
		n := i % 2 // empty lists and lists of one chunk: nothing to reduce but the climb
		if mixed {
			limit = limits[i%len(limits)]
			n = []int{0, 1, 2, 3, 5, 8, 13, 1, 1, 4}[i%10]
		}
		n = min(n, int(limit))
		chunks = make([][32]byte, n)
		for c := range chunks {
			binary.LittleEndian.PutUint64(chunks[c][:], uint64(i*1000+c+1))
		}
		return chunks, limit
	}

	for _, mixed := range []bool{false, true} {
		for _, count := range []int{1, 2, 7, 255, 256, 257, 700} {
			t.Run(fmt.Sprintf("mixed=%v/lists=%d", mixed, count), func(t *testing.T) {
				// The same walk, with every inner list put either as a scope
				// of its own or as the root computed for it alone.
				walk := func(hh *Hasher, lists bool) [32]byte {
					outer := hh.StartTree(sszutils.TreeTypeNone)
					hh.PutUint64(uint64(count))
					idx := hh.StartTree(sszutils.TreeTypeBinary)
					for i := 0; i < count; i++ {
						chunks, limit := listOf(i, mixed)
						if lists {
							li := hh.StartTree(sszutils.TreeTypeBinary)
							for c := range chunks {
								hh.PutBytes(chunks[c][:])
							}
							hh.MerkleizeWithMixin(li, uint64(len(chunks)), limit)
						} else {
							root := refListRoot(chunks, limit, uint64(len(chunks)))
							hh.PutBytes(root[:])
						}
						if (i+1)%256 == 0 {
							hh.Collapse()
						}
					}
					hh.MerkleizeWithMixin(idx, uint64(count), 1<<20)
					hh.PutUint64(1)
					hh.Merkleize(outer)
					root, err := hh.HashRoot()
					if err != nil {
						t.Fatalf("HashRoot: %v", err)
					}
					return root
				}

				want := walk(NewHasher(), false)

				var lone, calls int
				counting := NewHasherWithHashFn(func(dst, src []byte) error {
					calls++
					if len(src) == 64 {
						lone++
					}
					return hashtree.HashByteSlice(dst, src)
				})
				if got := walk(counting, true); got != want {
					t.Fatalf("root %x, want %x", got, want)
				}
				if counting.queuedEnd != 0 || len(counting.queued.climbs.off) != 0 {
					t.Fatalf("climbs left queued after HashRoot")
				}
				// With lists that have no chunks of their own to reduce, what
				// is left of single pairs is the top of each batch's tree and
				// the outer scopes, not a climb per list.
				if !mixed && count >= 255 && lone > 64 {
					t.Errorf("%d of %d hash calls took a single pair", lone, calls)
				}
			})
		}
	}
}

// Bitlists, uint64 arrays with a capacity and progressive lists queue their
// climb or their length the same way, and legacy scopes read a list's root
// back right after it closes.
func TestHasherListClimbsOtherForms(t *testing.T) {
	bits := []byte{0xff, 0x0f, 0x01}
	values := []uint64{1, 2, 3, 4, 5}
	one := func(put func(hh *Hasher)) [32]byte {
		hh := NewHasher()
		put(hh)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		return root
	}
	forms := []func(hh *Hasher){
		func(hh *Hasher) { hh.PutBitlist(bits, 2048) },
		func(hh *Hasher) { hh.PutUint64Array(values, 1<<16) },
		func(hh *Hasher) {
			idx := hh.StartTree(sszutils.TreeTypeProgressive)
			for i := 0; i < 9; i++ {
				hh.PutUint64(uint64(i))
			}
			hh.MerkleizeProgressiveWithMixin(idx, 9)
		},
		func(hh *Hasher) {
			idx := hh.Index()
			hh.PutUint64(11)
			hh.PutUint64(12)
			hh.MerkleizeWithMixin(idx, 2, 1<<10)
		},
	}

	// Each form alone, read back through Hash right away.
	roots := make([][32]byte, len(forms))
	for i, put := range forms {
		roots[i] = one(put)
		hh := NewHasher()
		put(hh)
		if got := hh.Hash(); !bytes.Equal(got, roots[i][:]) {
			t.Errorf("form %d: Hash %x right after the list, want %x", i, got, roots[i])
		}
	}

	// All of them as fields of one container, several times over.
	want := one(func(hh *Hasher) {
		idx := hh.StartTree(sszutils.TreeTypeNone)
		for r := 0; r < 40; r++ {
			for i := range forms {
				hh.PutBytes(roots[i][:])
			}
		}
		hh.Merkleize(idx)
	})
	got := one(func(hh *Hasher) {
		idx := hh.StartTree(sszutils.TreeTypeNone)
		for r := 0; r < 40; r++ {
			for _, put := range forms {
				put(hh)
			}
		}
		hh.Merkleize(idx)
	})
	if got != want {
		t.Fatalf("container of lists: root %x, want %x", got, want)
	}
}

// A hash function that fails while queued lists climb is reported by
// HashRoot, and a walk of lists allocates nothing once the hasher is warm.
func TestHasherListClimbsErrorAndAllocs(t *testing.T) {
	errBackend := errors.New("hash backend unavailable")
	fail := false
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		if fail && len(src) > 64 {
			return errBackend
		}
		return hashtree.HashByteSlice(dst, src)
	})
	var chunk [32]byte
	drive := func() error {
		idx := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < 600; i++ {
			li := hh.StartTree(sszutils.TreeTypeBinary)
			chunk[0] = byte(i)
			hh.PutBytes(chunk[:])
			hh.MerkleizeWithMixin(li, 1, 1<<20)
			if (i+1)%256 == 0 {
				hh.Collapse()
			}
		}
		hh.MerkleizeWithMixin(idx, 600, 1<<20)
		_, err := hh.HashRoot()
		hh.Reset()
		return err
	}

	if err := drive(); err != nil {
		t.Fatalf("HashRoot: %v", err)
	}
	if allocs := testing.AllocsPerRun(10, func() { _ = drive() }); allocs != 0 {
		t.Errorf("a warm hasher allocated %v times per walk, want 0", allocs)
	}
	fail = true
	if err := drive(); !errors.Is(err, errBackend) {
		t.Fatalf("HashRoot err = %v, want %v", err, errBackend)
	}
}

// The queues of a deferred answer for their holes on their own: whether one
// reaches across the end of a region, which entries a region takes, and where
// the holes behind a shrunk run end up.
func TestDeferredHoles(t *testing.T) {
	node := func(v byte) []byte { return bytes.Repeat([]byte{v}, 32) }

	var small deferred
	small.small[0].in = make([]byte, 64)
	small.small[0].off = []int{16} // a hole at 16..48, as a value in a packed scope leaves
	if !small.across(0, 32, 32) {
		t.Error("a small value's hole across the end of a region went unnoticed")
	}
	if small.across(64, 128, 32) {
		t.Error("a hole in front of a region counted as reaching across it")
	}

	var climbs deferred
	climbs.climbs.node = node(1)
	climbs.climbs.off = []int{16}
	climbs.climbs.meta = []climbMeta{{num: 1}}
	if !climbs.across(32, 64, 32) {
		t.Error("a list root's hole across the start of a region went unnoticed")
	}

	// Three list roots, of which a region takes the middle one.
	var d, job deferred
	for i, off := range []int{0, 64, 128} {
		d.climbs.node = append(d.climbs.node, node(byte(i+1))...)
		d.climbs.off = append(d.climbs.off, off)
		d.climbs.meta = append(d.climbs.meta, climbMeta{num: uint64(i + 1), level: uint8(i), depth: 9})
	}
	if left := d.carry(&job, 64, 96, 32); left != 160 {
		t.Errorf("highest hole left ends at %d, want 160", left)
	}
	if len(job.climbs.off) != 1 || job.climbs.off[0] != 64 || job.climbs.meta[0].num != 2 || !bytes.Equal(job.climbs.node, node(2)) {
		t.Errorf("the region took %v %v %x, want the entry at 64", job.climbs.off, job.climbs.meta, job.climbs.node)
	}
	if len(d.climbs.off) != 2 || d.climbs.off[0] != 0 || d.climbs.off[1] != 128 ||
		d.climbs.meta[1].num != 3 || !bytes.Equal(d.climbs.node, append(node(1), node(3)...)) {
		t.Errorf("left behind %v %v %x, want the entries at 0 and 128", d.climbs.off, d.climbs.meta, d.climbs.node)
	}

	d.shift(100, 32)
	if d.climbs.off[0] != 0 || d.climbs.off[1] != 96 {
		t.Errorf("holes after a shift at %v, want 0 and 96", d.climbs.off)
	}

	// A region that holds every list root takes the queue as it is.
	var whole deferred
	if left := d.carry(&whole, 0, 128, 32); left != 0 {
		t.Errorf("highest hole left ends at %d, want none", left)
	}
	if len(whole.climbs.off) != 2 || len(d.climbs.off) != 0 {
		t.Errorf("the region took %v and left %v, want both entries taken", whole.climbs.off, d.climbs.off)
	}
}

// A hash function that fails while lists climb is reported by the climb at
// every step it can fail in: the length of a list on its own, a level of
// lists that end at different depths, and the lengths of a run, of lists that
// climbed as of lists that had nothing to climb.
func TestClimbQueueHashError(t *testing.T) {
	errBackend := errors.New("hash backend unavailable")
	fail := func(dst, src []byte) error { return errBackend }
	zero := NewHasher().zero

	queue := func(metas ...climbMeta) *climbQueue {
		q := &climbQueue{}
		for i, m := range metas {
			q.node = append(q.node, bytes.Repeat([]byte{byte(i + 1)}, 32)...)
			q.off = append(q.off, i*32)
			q.meta = append(q.meta, m)
		}
		return q
	}
	for name, q := range map[string]*climbQueue{
		"length of a list alone":     queue(climbMeta{num: 1, level: 3, depth: 3}),
		"level of mixed depths":      queue(climbMeta{num: 1, level: 0, depth: 2}, climbMeta{num: 2, level: 0, depth: 5}),
		"lengths of a run of lists":  queue(climbMeta{num: 1, level: 4, depth: 4}, climbMeta{num: 2, level: 4, depth: 4}),
		"level of lists of one type": queue(climbMeta{num: 1, level: 0, depth: 4}, climbMeta{num: 2, level: 1, depth: 4}),
	} {
		if err := q.reduce(fail, zero); !errors.Is(err, errBackend) {
			t.Errorf("%s: err = %v, want %v", name, err, errBackend)
		}
	}

	// The lengths of lists that climbed are hashed behind their levels, so a
	// function that fails from its second call on fails there.
	calls := 0
	late := func(dst, src []byte) error {
		calls++
		if calls > 1 {
			return errBackend
		}
		return hashtree.HashByteSlice(dst, src)
	}
	climbed := queue(climbMeta{num: 1, level: 0, depth: 1}, climbMeta{num: 2, level: 0, depth: 1})
	if err := climbed.reduce(late, zero); !errors.Is(err, errBackend) || calls != 2 {
		t.Errorf("lengths of lists that climbed: err = %v after %d calls, want %v at the second", err, calls, errBackend)
	}

	// Lists queued together have the roots they have alone, whether they end
	// at different depths or have nothing to climb at all.
	for name, metas := range map[string][]climbMeta{
		"mixed depths": {
			{num: 7, level: 0, depth: 2}, {num: 9, level: 1, depth: 5}, {num: 4, level: 3, depth: 3},
		},
		"nothing to climb": {
			{num: 7, level: 0, depth: 0}, {num: 9, level: 0, depth: 0}, {num: 4, level: 3, depth: 3},
		},
	} {
		run := queue(metas...)
		want := make([][]byte, len(metas))
		for i, m := range metas {
			alone := queue(m)
			copy(alone.node, run.node[i*32:i*32+32])
			if err := alone.reduce(hashtree.HashByteSlice, zero); err != nil {
				t.Fatalf("%s: list %d alone: %v", name, i, err)
			}
			want[i] = alone.node
		}
		if err := run.reduce(hashtree.HashByteSlice, zero); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for i := range want {
			if !bytes.Equal(run.node[i*32:i*32+32], want[i]) {
				t.Errorf("%s: list %d: root %x, want %x", name, i, run.node[i*32:i*32+32], want[i])
			}
		}
	}
}

// A collapsed scope whose chunks were reduced behind its back counts more
// nodes than it holds, and its reduction reads below its own start. A hole
// there is filled first: the walk has the root of the same walk with the
// value put as its root.
func TestHasherMisorderedCollapseFillsHoles(t *testing.T) {
	value := smallValue(3, 0, 48)
	walk := func(put []byte) ([32]byte, error) {
		hh := NewHasher()
		outer := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutBytes(put) // sits right in front of the list
		idx := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < 300; i++ {
			hh.PutUint64(uint64(i + 1))
		}
		hh.Collapse()
		// Two chunks of the list reduced outside any scope of their own.
		hh.Merkleize(hh.CurrentIndex() - 64)
		hh.MerkleizeWithMixin(idx, 299, 1<<20)
		hh.Merkleize(outer)
		return hh.HashRoot()
	}

	want, wantErr := walk(smallValueRoot(value))
	got, gotErr := walk(value)
	if (gotErr == nil) != (wantErr == nil) {
		t.Fatalf("err = %v, want %v", gotErr, wantErr)
	}
	if got != want {
		t.Fatalf("root %x, want %x", got, want)
	}
}

// chunkAlgorithms holds the Algorithm of the dummy hash per chunk size.
var chunkAlgorithms sync.Map

// chunkAlgorithm returns the Algorithm of the dummy hash of the given chunk
// size.
func chunkAlgorithm(t *testing.T, chunk int) *Algorithm {
	t.Helper()
	if known, ok := chunkAlgorithms.Load(chunk); ok {
		if alg, isAlg := known.(*Algorithm); isAlg {
			return alg
		}
	}
	alg, err := AlgorithmFor(dummyhash.Pairs(chunk), chunk)
	if err != nil {
		t.Fatalf("AlgorithmFor: %v", err)
	}
	chunkAlgorithms.Store(chunk, alg)
	return alg
}

// The functions below are the merkleization of the specification over chunks
// of any size, written chunk by chunk with the dummy hash.

// refChunks cuts data into chunks of the given size, the last one zero padded.
func refChunks(data []byte, chunk int) [][]byte {
	chunks := make([][]byte, 0, (len(data)+chunk-1)/chunk)
	for off := 0; off < len(data); off += chunk {
		c := make([]byte, chunk)
		copy(c, data[off:min(off+chunk, len(data))])
		chunks = append(chunks, c)
	}
	return chunks
}

// refPack packs values of size bytes each into chunks: a chunk holds as many
// whole values as fit it and is zero up to its end.
func refPack(values []byte, size, chunk int) [][]byte {
	held := chunk / size * size
	chunks := make([][]byte, 0, (len(values)+held-1)/held)
	for off := 0; off < len(values); off += held {
		c := make([]byte, chunk)
		copy(c, values[off:min(off+held, len(values))])
		chunks = append(chunks, c)
	}
	return chunks
}

// refChunkPair hashes two chunks into one.
func refChunkPair(left, right []byte) []byte {
	return dummyhash.Sum(append(append([]byte(nil), left...), right...))
}

// refChunkTree is the binary merkleization of chunks, padded with zero subtrees up
// to limit leaves, and to the chunks there are without a limit.
func refChunkTree(chunks [][]byte, chunk int, limit uint64) []byte {
	layer := append([][]byte(nil), chunks...)
	limit = max(limit, uint64(len(layer)))
	zero := make([]byte, chunk)
	for width := uint64(1); width < limit; width <<= 1 {
		if len(layer)%2 == 1 {
			layer = append(layer, zero)
		}
		next := make([][]byte, len(layer)/2)
		for i := range next {
			next[i] = refChunkPair(layer[2*i], layer[2*i+1])
		}
		layer = next
		zero = refChunkPair(zero, zero)
	}
	if len(layer) == 0 {
		return zero
	}
	return layer[0]
}

// refChunkProgressive is the progressive merkleization of chunks: subtrees of 1,
// 4, 16, ... leaves, each the left child of the node that holds the rest.
func refChunkProgressive(chunks [][]byte, chunk int, depth uint) []byte {
	if len(chunks) == 0 {
		return make([]byte, chunk)
	}
	base := min(1<<depth, len(chunks))
	return refChunkPair(refChunkTree(chunks[:base], chunk, 1<<depth), refChunkProgressive(chunks[base:], chunk, depth+2))
}

// refChunkMixIn mixes a length into a root.
func refChunkMixIn(root []byte, num uint64) []byte {
	length := make([]byte, len(root))
	binary.LittleEndian.PutUint64(length, num)
	return refChunkPair(root, length)
}

// refValues returns count values of size bytes each, none of them zero.
func refValues(count, size int) []byte {
	values := make([]byte, count*size)
	for i := range values {
		values[i] = byte(i%251 + 1)
	}
	return values
}

// refBitlist returns the SSZ encoding of a bitlist of n bits and the bytes
// its bits take without the sentinel.
func refBitlist(n int) (encoded, bits []byte) {
	encoded = make([]byte, n/8+1)
	for i := 0; i < n; i++ {
		if i%3 != 0 {
			encoded[i/8] |= 1 << (i % 8)
		}
	}
	bits = bytes.Clone(encoded[:(n+7)/8])
	encoded[n/8] |= 1 << (n % 8)
	return encoded, bits
}

// rootOf returns the root a walk leaves on a hasher of the given Algorithm.
func rootOf(t *testing.T, alg *Algorithm, walk func(h *Hasher)) []byte {
	t.Helper()
	h := NewHasherWithAlgorithm(alg)
	walk(h)
	root, err := h.HashRootTo(nil)
	if err != nil {
		t.Fatalf("HashRootTo: %v", err)
	}
	if len(root) != alg.ChunkSize() {
		t.Fatalf("root of %d bytes, want %d", len(root), alg.ChunkSize())
	}
	return root
}

// A hasher merkleizes chunks of the size of its Algorithm: every node, leaf
// and root is one chunk, a chunk holds as many whole packed values as fit it,
// and the limits follow from that. The chunk sizes cover the 32 bytes every
// value size divides, sizes that some value sizes do not divide (36, 40, 48,
// 100), and one that is a power of two again (64).
func TestHasherChunkSizes(t *testing.T) {
	for _, chunk := range []int{32, 36, 40, 48, 64, 100} {
		alg := chunkAlgorithm(t, chunk)
		check := func(t *testing.T, name string, want []byte, walk func(h *Hasher)) {
			t.Helper()
			if got := rootOf(t, alg, walk); !bytes.Equal(got, want) {
				t.Errorf("chunk %d, %s: root %x, want %x", chunk, name, got, want)
			}
		}

		t.Run(fmt.Sprintf("chunk%d/container", chunk), func(t *testing.T) {
			full := refValues(1, chunk)
			var fields [][]byte
			for _, field := range [][]byte{
				binary.LittleEndian.AppendUint64(nil, 0x0102030405060708), {1}, {0xfe},
				binary.LittleEndian.AppendUint16(nil, 0xbeef), binary.LittleEndian.AppendUint32(nil, 0xdeadbeef),
				refValues(1, 20), full,
			} {
				fields = append(fields, refChunks(field, chunk)...)
			}
			check(t, "basic fields", refChunkTree(fields, chunk, 0), func(h *Hasher) {
				idx := h.StartTree(sszutils.TreeTypeNone)
				h.PutUint64(0x0102030405060708)
				h.PutBool(true)
				h.PutUint8(0xfe)
				h.PutUint16(0xbeef)
				h.PutUint32(0xdeadbeef)
				h.PutBytes(refValues(1, 20))
				h.PutBytes(full)
				h.Merkleize(idx)
			})
		})

		t.Run(fmt.Sprintf("chunk%d/bytes", chunk), func(t *testing.T) {
			// A value of more than one chunk is merkleized to its root: up to
			// four chunks through the queue of small values, longer in place.
			for _, length := range []int{chunk + 1, 2 * chunk, 2*chunk + 1, 4 * chunk, 4*chunk + 1, 11*chunk + 3} {
				value := refValues(length, 1)
				check(t, fmt.Sprintf("%d bytes", length), refChunkTree(refChunks(value, chunk), chunk, 0), func(h *Hasher) {
					h.PutBytes(value)
				})
			}
			// Many of them in one container are reduced together.
			var fields [][]byte
			for i := 0; i < 600; i++ {
				fields = append(fields, refChunkTree(refChunks(refValues(chunk+1+i%(3*chunk), 1), chunk), chunk, 0))
			}
			check(t, "queued values", refChunkTree(fields, chunk, 0), func(h *Hasher) {
				idx := h.StartTree(sszutils.TreeTypeNone)
				for i := 0; i < 600; i++ {
					h.PutBytes(refValues(chunk+1+i%(3*chunk), 1))
				}
				h.Merkleize(idx)
			})
		})

		t.Run(fmt.Sprintf("chunk%d/packed", chunk), func(t *testing.T) {
			for _, size := range []int{1, 2, 4, 8, 16, 32} {
				for _, count := range []int{0, 1, 5, 7, 33, 700} {
					values := refValues(count, size)
					packed := refPack(values, size, chunk)
					name := fmt.Sprintf("%d values of %d bytes", count, size)
					appendValues := func(h *Hasher) {
						for i := 0; i < count; i++ {
							h.Append(values[i*size : (i+1)*size])
							if (i+1)%256 == 0 {
								h.Collapse()
							}
						}
					}

					check(t, name+" as vector", refChunkTree(packed, chunk, 0), func(h *Hasher) {
						idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(int64(size)))
						appendValues(h)
						h.Merkleize(idx)
					})

					limit := sszutils.PackedChunkLimit(chunk, 1000, uint64(count), uint64(size))
					check(t, name+" as list", refChunkMixIn(refChunkTree(packed, chunk, limit), uint64(count)), func(h *Hasher) {
						idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(int64(size)))
						appendValues(h)
						h.MerkleizeWithMixin(idx, uint64(count), limit)
					})

					check(t, name+" as progressive list", refChunkMixIn(refChunkProgressive(packed, chunk, 0), uint64(count)), func(h *Hasher) {
						idx := h.StartTree(sszutils.TreeTypeProgressive | sszutils.PackedTreeType(int64(size)))
						appendValues(h)
						h.MerkleizeProgressiveWithMixin(idx, uint64(count))
					})

					check(t, name+" as progressive vector", refChunkProgressive(packed, chunk, 0), func(h *Hasher) {
						idx := h.StartTree(sszutils.TreeTypeProgressive | sszutils.PackedTreeType(int64(size)))
						appendValues(h)
						h.MerkleizeProgressive(idx)
					})
				}
			}

			// The values of a packed scope are put as well as appended.
			values := binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, 7), 9)
			check(t, "put values", refChunkTree(refPack(values, 8, chunk), chunk, 0), func(h *Hasher) {
				idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(8))
				h.PutUint64(7)
				h.PutUint64(9)
				h.Merkleize(idx)
			})
		})

		t.Run(fmt.Sprintf("chunk%d/composite", chunk), func(t *testing.T) {
			for _, count := range []int{0, 1, 3, 300, 1100} {
				roots := make([][]byte, count)
				for i := range roots {
					var fields [][]byte
					for f := 0; f < 3; f++ {
						fields = append(fields, refChunks(binary.LittleEndian.AppendUint64(nil, uint64(i*3+f)), chunk)...)
					}
					roots[i] = refChunkTree(fields, chunk, 0)
				}
				walkElements := func(h *Hasher) {
					for i := 0; i < count; i++ {
						elem := h.StartTree(sszutils.TreeTypeNone)
						for f := 0; f < 3; f++ {
							h.PutUint64(uint64(i*3 + f))
						}
						h.Merkleize(elem)
						if (i+1)%256 == 0 {
							h.Collapse()
						}
					}
				}
				check(t, fmt.Sprintf("list of %d containers", count), refChunkMixIn(refChunkTree(roots, chunk, 2048), uint64(count)), func(h *Hasher) {
					idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypeUnpacked)
					walkElements(h)
					h.MerkleizeWithMixin(idx, uint64(count), 2048)
				})
				check(t, fmt.Sprintf("progressive list of %d containers", count), refChunkMixIn(refChunkProgressive(roots, chunk, 0), uint64(count)), func(h *Hasher) {
					idx := h.StartTree(sszutils.TreeTypeProgressive | sszutils.TreeTypeUnpacked)
					walkElements(h)
					h.MerkleizeProgressiveWithMixin(idx, uint64(count))
				})
			}
		})

		t.Run(fmt.Sprintf("chunk%d/bitlist", chunk), func(t *testing.T) {
			for _, n := range []int{0, 1, 7, 8, 8*chunk - 1, 8 * chunk, 8*chunk + 1, 40 * chunk} {
				encoded, bits := refBitlist(n)
				limit := sszutils.BitlistChunkLimit(chunk, 64*uint64(chunk))
				want := refChunkMixIn(refChunkTree(refChunks(bits, chunk), chunk, limit), uint64(n))
				check(t, fmt.Sprintf("bitlist of %d bits", n), want, func(h *Hasher) {
					h.PutBitlist(encoded, 64*uint64(chunk))
				})
				check(t, fmt.Sprintf("bitlist of %d bits in a scope", n), want, func(h *Hasher) {
					content, size := ParseBitlistWithHasher(h, encoded)
					idx := h.StartTree(sszutils.TreeTypeNone | sszutils.PackedTreeType(1))
					h.AppendBytes32(content)
					h.MerkleizeWithMixin(idx, size, limit)
				})

				// The progressive tree counts every chunk the bits take.
				padded := refChunks(bits, chunk)
				for len(padded) < (n+8*chunk-1)/(8*chunk) {
					padded = append(padded, make([]byte, chunk))
				}
				progressive := refChunkMixIn(refChunkProgressive(padded, chunk, 0), uint64(n))
				check(t, fmt.Sprintf("progressive bitlist of %d bits", n), progressive, func(h *Hasher) {
					h.PutProgressiveBitlist(encoded)
				})
				check(t, fmt.Sprintf("progressive bitlist of %d bits in a scope", n), progressive, func(h *Hasher) {
					content, size := ParseProgressiveBitlistWithHasher(h, encoded)
					idx := h.StartTree(sszutils.TreeTypeNone | sszutils.PackedTreeType(1))
					h.AppendBytes32(content)
					h.MerkleizeProgressiveWithMixin(idx, size)
				})
			}
		})

		t.Run(fmt.Sprintf("chunk%d/active fields", chunk), func(t *testing.T) {
			var fields [][]byte
			for f := 0; f < 5; f++ {
				fields = append(fields, refChunks(binary.LittleEndian.AppendUint64(nil, uint64(f+1)), chunk)...)
			}
			for _, length := range []int{0, 1, chunk, chunk + 1, 3 * chunk} {
				active := refValues(length, 1)
				mixin := make([]byte, chunk)
				copy(mixin, active)
				if length > chunk {
					mixin = refChunkTree(refChunks(active, chunk), chunk, 0)
				}
				want := refChunkPair(refChunkProgressive(fields, chunk, 0), mixin)
				check(t, fmt.Sprintf("%d bytes of active fields", length), want, func(h *Hasher) {
					idx := h.StartTree(sszutils.TreeTypeProgressive | sszutils.TreeTypeUnpacked)
					for f := 0; f < 5; f++ {
						h.PutUint64(uint64(f + 1))
					}
					h.MerkleizeProgressiveWithActiveFields(idx, active)
				})
			}
		})

		t.Run(fmt.Sprintf("chunk%d/arrays", chunk), func(t *testing.T) {
			numbers := make([]uint64, 23)
			var encoded []byte
			for i := range numbers {
				numbers[i] = uint64(i)*0x0101010101010101 + 1
				encoded = binary.LittleEndian.AppendUint64(encoded, numbers[i])
			}
			packed := refPack(encoded, 8, chunk)
			check(t, "uint64 array", refChunkTree(packed, chunk, 0), func(h *Hasher) {
				h.PutUint64Array(numbers)
			})
			limit := sszutils.PackedChunkLimit(chunk, 100, 23, 8)
			check(t, "uint64 array with a limit", refChunkMixIn(refChunkTree(packed, chunk, limit), 23), func(h *Hasher) {
				h.PutUint64Array(numbers, 100)
			})

			roots := make([][]byte, 5)
			for i := range roots {
				roots[i] = bytes.Repeat([]byte{byte(i + 1)}, chunk)
			}
			check(t, "root vector", refChunkTree(roots, chunk, 0), func(h *Hasher) {
				if err := h.PutRootVector(roots); err != nil {
					t.Fatalf("PutRootVector: %v", err)
				}
			})
			check(t, "root vector with a limit", refChunkMixIn(refChunkTree(roots, chunk, 16), 5), func(h *Hasher) {
				if err := h.PutRootVector(roots, 16); err != nil {
					t.Fatalf("PutRootVector: %v", err)
				}
			})
			h := NewHasherWithAlgorithm(alg)
			if err := h.PutRootVector([][]byte{make([]byte, chunk-1)}); err == nil {
				t.Errorf("chunk %d: PutRootVector took a root of %d bytes", chunk, chunk-1)
			}
		})
	}
}

// The root of a hasher is one chunk: HashRootTo appends it whatever its size,
// and HashRoot hands out the 32 bytes of a hasher of 32-byte chunks and
// refuses any other.
func TestHasherRootSizes(t *testing.T) {
	for _, chunk := range []int{32, 40, 64} {
		alg := chunkAlgorithm(t, chunk)
		h := NewHasherWithAlgorithm(alg)
		if h.ChunkSize() != chunk || alg.ChunkSize() != chunk {
			t.Errorf("chunk %d: hasher reports %d, algorithm %d", chunk, h.ChunkSize(), alg.ChunkSize())
		}
		h.PutUint64(5)
		want := make([]byte, chunk)
		want[0] = 5
		if tail := h.Hash(); !bytes.Equal(tail, want) {
			t.Errorf("chunk %d: Hash = %x, want %x", chunk, tail, want)
		}
		if root, err := h.HashRootTo([]byte{0xaa}); err != nil || !bytes.Equal(root, append([]byte{0xaa}, want...)) {
			t.Errorf("chunk %d: HashRootTo = %x, %v", chunk, root, err)
		}

		root, err := h.HashRoot()
		switch {
		case chunk == 32 && (err != nil || !bytes.Equal(root[:], want)):
			t.Errorf("chunk 32: HashRoot = %x, %v", root, err)
		case chunk != 32 && (!errors.Is(err, sszutils.ErrChunkSizeMismatch) || root != [32]byte{}):
			t.Errorf("chunk %d: HashRoot = %x, %v; want ErrChunkSizeMismatch", chunk, root, err)
		}

		// A walk that is not finished has no root of any size, and a failure
		// of the walk is what both report.
		h.Reset()
		h.PutUint64(1)
		h.PutUint64(2)
		if rootBytes, rootErr := h.HashRootTo([]byte{1}); rootErr == nil || !bytes.Equal(rootBytes, []byte{1}) {
			t.Errorf("chunk %d: HashRootTo of two chunks = %x, %v", chunk, rootBytes, rootErr)
		}
		h.Reset()
		h.StartTree(sszutils.TreeTypeNone)
		if _, rootErr := h.HashRootTo(nil); rootErr == nil {
			t.Errorf("chunk %d: HashRootTo with an open scope succeeded", chunk)
		}
		refusal := errors.New("refused")
		h.Reset()
		h.setHashErr(refusal)
		if _, rootErr := h.HashRootTo(nil); !errors.Is(rootErr, refusal) {
			t.Errorf("chunk %d: HashRootTo after a failure: %v", chunk, rootErr)
		}
		if _, rootErr := h.HashRoot(); !errors.Is(rootErr, refusal) {
			t.Errorf("chunk %d: HashRoot after a failure: %v", chunk, rootErr)
		}
	}
}

// A packed scope whose values do not fit in a chunk cannot be laid out in
// chunks of that size: the hasher refuses it instead of failing.
func TestHasherRefusesPackedValuesLargerThanAChunk(t *testing.T) {
	for _, chunk := range []int{32, 36, 40, 48, 64} {
		h := NewHasherWithAlgorithm(chunkAlgorithm(t, chunk))
		idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(64))
		h.Append(make([]byte, 64))
		h.Merkleize(idx)
		_, err := h.HashRootTo(nil)
		switch {
		case chunk == 32 || chunk == 64:
			if err != nil {
				t.Errorf("chunk %d: %v", chunk, err)
			}
		case !errors.Is(err, sszutils.ErrChunkSizeMismatch):
			t.Errorf("chunk %d: err = %v, want ErrChunkSizeMismatch", chunk, err)
		}
	}
}

// Code written for chunks of 32 bytes says nothing about the layout of its
// scopes and computes its chunk limits for 32 bytes. A hasher of 32-byte
// chunks takes it as it is; a hasher of another chunk size refuses every
// tree scope that names no layout, every legacy scope and every limit no
// scope vouches for, where it would otherwise answer with the root of another
// tree.
func TestHasherRefusesUnsizedWalks(t *testing.T) {
	walks := map[string]func(h *Hasher){
		"packed scope without a value size": func(h *Hasher) {
			idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
			h.AppendUint64(1)
			h.Merkleize(idx)
		},
		"tree scope that names no layout": func(h *Hasher) {
			idx := h.StartTree(sszutils.TreeTypeBinary)
			h.PutUint64(1)
			h.Merkleize(idx)
		},
		"limit on a scope of no shape": func(h *Hasher) {
			idx := h.StartTree(sszutils.TreeTypeNone)
			h.PutUint64(1)
			h.MerkleizeWithMixin(idx, 1, 4)
		},
		"progressive scope that names no layout": func(h *Hasher) {
			idx := h.StartTree(sszutils.TreeTypeProgressive)
			h.PutUint64(1)
			h.MerkleizeProgressive(idx)
		},
		"packed values in a tree scope, empty": func(h *Hasher) {
			idx := h.StartTree(sszutils.TreeTypeBinary)
			h.FillUpTo32()
			h.MerkleizeWithMixin(idx, 0, 3)
		},
		"packed values in a tree scope": func(h *Hasher) {
			idx := h.StartTree(sszutils.TreeTypeBinary)
			h.AppendUint32(1)
			h.AppendUint32(2)
			h.FillUpTo32()
			h.MerkleizeWithMixin(idx, 2, 3)
		},
		"wide values in a tree scope without a limit": func(h *Hasher) {
			idx := h.StartTree(sszutils.TreeTypeBinary)
			for i := range uint64(6) {
				h.AppendUint64(i)
			}
			h.FillUpTo32()
			h.Merkleize(idx)
		},
		"legacy scope": func(h *Hasher) {
			idx := h.Index()
			h.PutUint64(1)
			h.Merkleize(idx)
		},
		"limit on a legacy scope": func(h *Hasher) {
			idx := h.Index()
			h.PutUint64(1)
			h.MerkleizeWithMixin(idx, 1, 4)
		},
		"limit without a scope": func(h *Hasher) {
			idx := h.CurrentIndex()
			h.PutUint64(1)
			h.MerkleizeWithMixin(idx, 1, 4)
		},
	}
	for name, walk := range walks {
		for _, chunk := range []int{32, 40, 64} {
			h := NewHasherWithAlgorithm(chunkAlgorithm(t, chunk))
			walk(h)
			_, err := h.HashRootTo(nil)
			switch {
			case chunk == 32 && err != nil:
				t.Errorf("%s, chunk 32: %v", name, err)
			case chunk != 32 && !errors.Is(err, sszutils.ErrChunkSizeMismatch):
				t.Errorf("%s, chunk %d: err = %v, want ErrChunkSizeMismatch", name, chunk, err)
			}
		}
	}

	// A scope of no shape, an unpacked tree scope and a packed scope that
	// names its value size are taken under every chunk size, and the latter
	// two vouch for the limit.
	for _, chunk := range []int{32, 40, 64} {
		h := NewHasherWithAlgorithm(chunkAlgorithm(t, chunk))
		outer := h.StartTree(sszutils.TreeTypeNone)
		list := h.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypeUnpacked)
		h.PutUint64(1)
		h.MerkleizeWithMixin(list, 1, 4)
		packed := h.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(8))
		h.AppendUint64(1)
		h.MerkleizeWithMixin(packed, 1, 4)
		h.Merkleize(outer)
		if _, err := h.HashRootTo(nil); err != nil {
			t.Errorf("chunk %d: sized walk refused: %v", chunk, err)
		}
	}
}

// The chunks of a region are counted exactly for every chunk size and every
// buffer length of up to 48 bits.
func TestHasherChunkCount(t *testing.T) {
	for _, chunk := range []int{32, 33, 36, 40, 48, 63, 64, 100, 127, 1000, 4096, 65535, 65536, 65537, 1 << 20} {
		family := &hashFamily{}
		family.table.Store(newZeroTable(chunk))
		h := &Hasher{}
		h.bind(&Algorithm{chunk: chunk, family: family})
		if (h.recip == 0) != (chunk > maxRecipChunk) {
			t.Fatalf("chunk %d: recip %d", chunk, h.recip)
		}
		for _, length := range []uint64{0, 1, uint64(chunk) - 1, uint64(chunk), uint64(chunk) + 1, 2*uint64(chunk) - 1, 1<<20 - 1, 1 << 20, 1<<31 - 1, 1<<32 - 1, 1 << 32, 1<<40 + 12345, 1<<47 - 1, 1<<48 - 1} {
			if length > math.MaxInt-uint64(chunk) {
				// no buffer of this platform is that long
				continue
			}
			n := int(length)
			for _, m := range []int{n, n / chunk * chunk, n/chunk*chunk + chunk - 1} {
				if got := h.chunks(m); got != m/chunk {
					t.Fatalf("chunk %d: chunks(%d) = %d, want %d", chunk, m, got, m/chunk)
				}
				if got := h.rest(m); got != m%chunk {
					t.Fatalf("chunk %d: rest(%d) = %d, want %d", chunk, m, got, m%chunk)
				}
			}
		}
		for _, n := range []int{-1, -chunk + 1, -chunk, -chunk - 1, -1 << 20, math.MinInt} {
			if got := h.chunks(n); got != 0 {
				t.Fatalf("chunk %d: chunks(%d) = %d, want 0", chunk, n, got)
			}
		}
	}
}

// A scope closed below one that is still open leaves that one beginning past
// the end of the buffer. It holds nothing: a hint on it reduces nothing and
// grows nothing, with and without background hashing, and the walk ends
// reporting the scope that was never closed.
func TestHasherScopeClosedBelowOpenScope(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	defer DisableAsyncHashing()

	walks := map[string]func(h *Hasher, outer int){
		"binary scope": func(h *Hasher, outer int) {
			h.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypeUnpacked)
			h.PutUint64(3)
			h.PutUint64(4)
			h.Merkleize(outer)
			h.Collapse()
		},
		"progressive scope": func(h *Hasher, outer int) {
			h.StartTree(sszutils.TreeTypeProgressive | sszutils.TreeTypeUnpacked)
			h.PutUint64(3)
			h.PutUint64(4)
			h.Merkleize(outer)
			h.Collapse()
		},
		"packed scope appended to": func(h *Hasher, outer int) {
			h.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(8))
			h.AppendUint64(3)
			h.Merkleize(outer)
			h.AppendUint64(4)
			h.Collapse()
		},
		"collapsed binary scope": func(h *Hasher, outer int) {
			h.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypeUnpacked)
			for i := 0; i < 600; i++ {
				h.PutUint64(uint64(i))
			}
			h.Collapse()
			h.Merkleize(outer)
			h.PutUint64(5)
			h.Collapse()
		},
		"progressive scope behind its roots": func(h *Hasher, _ int) {
			inner := h.StartTree(sszutils.TreeTypeProgressive | sszutils.TreeTypeUnpacked)
			for i := 0; i < 600; i++ {
				h.PutUint64(uint64(i))
			}
			h.Collapse()
			h.Merkleize(inner + h.ChunkSize())
			h.Collapse()
		},
	}
	for _, chunk := range []int{32, 40} {
		alg := SHA256Native
		if chunk != sszutils.DefaultChunkSize {
			alg = chunkAlgorithm(t, chunk)
		}
		for _, async := range []bool{false, true} {
			DisableAsyncHashing()
			if async {
				EnableAsyncHashing(2)
			}
			for name, walk := range walks {
				h := NewHasherWithAlgorithm(alg)
				h.SetAsyncHashing(async)
				before := cap(h.buf)
				outer := h.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypeUnpacked)
				h.PutUint64(1)
				h.PutUint64(2)
				walk(h, outer)
				if cap(h.buf) != before {
					t.Errorf("chunk %d, async %v, %s: buffer grew from %d to %d bytes", chunk, async, name, before, cap(h.buf))
				}
				if _, err := h.HashRootTo(nil); err == nil || err.Error() != "unfinished hashing scopes" {
					t.Errorf("chunk %d, async %v, %s: err = %v, want the unfinished scopes", chunk, async, name, err)
				}
			}
		}
	}
}

// A scope reduced in another shape than it was opened for is refused whether
// its values fill the chunks of the hasher evenly or are laid out in chunks
// when it closes.
func TestHasherPackedScopeShape(t *testing.T) {
	closes := map[string]struct {
		shape sszutils.TreeType
		close func(h *Hasher, idx int)
	}{
		"binary as progressive":               {sszutils.TreeTypeBinary, func(h *Hasher, idx int) { h.MerkleizeProgressive(idx) }},
		"binary as progressive with mixin":    {sszutils.TreeTypeBinary, func(h *Hasher, idx int) { h.MerkleizeProgressiveWithMixin(idx, 4) }},
		"binary as progressive active fields": {sszutils.TreeTypeBinary, func(h *Hasher, idx int) { h.MerkleizeProgressiveWithActiveFields(idx, []byte{1}) }},
		"progressive as binary":               {sszutils.TreeTypeProgressive, func(h *Hasher, idx int) { h.Merkleize(idx) }},
		"progressive as binary with mixin":    {sszutils.TreeTypeProgressive, func(h *Hasher, idx int) { h.MerkleizeWithMixin(idx, 4, 8) }},
	}
	for _, chunk := range []int{32, 40} {
		alg := SHA256Native
		if chunk != sszutils.DefaultChunkSize {
			alg = chunkAlgorithm(t, chunk)
		}
		// Values of 8 bytes fill a chunk of 40 bytes evenly, values of 16 do
		// not.
		for _, size := range []int64{8, 16} {
			for name, tc := range closes {
				h := NewHasherWithAlgorithm(alg)
				idx := h.StartTree(tc.shape | sszutils.PackedTreeType(size))
				h.Append(make([]byte, 64))
				tc.close(h, idx)
				if err := h.HashErr(); !errors.Is(err, sszutils.ErrScopeShapeMismatch) {
					t.Errorf("chunk %d, values of %d bytes, %s: err = %v, want ErrScopeShapeMismatch", chunk, size, name, err)
				}

				// A scope opened without a shape takes either reduction.
				h = NewHasherWithAlgorithm(alg)
				idx = h.StartTree(sszutils.TreeTypeNone | sszutils.PackedTreeType(size))
				h.Append(make([]byte, 64))
				tc.close(h, idx)
				if err := h.HashErr(); errors.Is(err, sszutils.ErrScopeShapeMismatch) {
					t.Errorf("chunk %d, values of %d bytes, undeclared scope closed like %q: err = %v", chunk, size, name, err)
				}
			}
		}
	}
}

// A pooled hasher takes the chunk size of the Algorithm it is drawn for, and
// a hasher made from a hash.Hash that of its digest.
func TestHasherChunkSizeSources(t *testing.T) {
	wide := chunkAlgorithm(t, 40)
	h := wide.Pool().Get()
	if h.ChunkSize() != 40 || len(h.pair) != 80 || h.chunks(119) != 2 || h.rest(119) != 39 {
		t.Errorf("pooled hasher: chunk %d, pair %d, chunks %d, rest %d", h.ChunkSize(), len(h.pair), h.chunks(119), h.rest(119))
	}
	wide.Pool().Put(h)
	if sha := NewHasher(); sha.ChunkSize() != 32 || sha.chunks(95) != 2 || sha.rest(95) != 31 {
		t.Errorf("SHA256 hasher: chunk %d, chunks %d, rest %d", sha.ChunkSize(), sha.chunks(95), sha.rest(95))
	}
	// A hasher handed to the pool of another Algorithm follows it.
	other := chunkAlgorithm(t, 64)
	other.Pool().Put(NewHasherWithAlgorithm(wide))
	if h = other.Pool().Get(); h.Algorithm() != other || h.ChunkSize() != 64 || h.chunks(191) != 2 || len(h.pair) != 128 {
		t.Errorf("rebound hasher: chunk %d, chunks %d, pair %d", h.ChunkSize(), h.chunks(191), len(h.pair))
	}

	// SHA-512 digests are 64 bytes: the hasher merkleizes 64-byte chunks.
	digest := NewHasherWithHash(sha512.New())
	sha512Alg, err := AlgorithmFor(NativeHashWrapperFactory(sha512.New), 64)
	if err != nil {
		t.Fatalf("AlgorithmFor: %v", err)
	}
	walk := func(h *Hasher) {
		idx := h.StartTree(sszutils.TreeTypeNone)
		h.PutUint64(1)
		h.PutBytes(refValues(100, 1))
		h.PutUint64(3)
		h.Merkleize(idx)
	}
	walk(digest)
	got, err := digest.HashRootTo(nil)
	if want := rootOf(t, sha512Alg, walk); err != nil || !bytes.Equal(got, want) || len(got) != 64 {
		t.Errorf("hasher of a SHA-512 instance: root %x, %v; want %x", got, err, want)
	}
	if !digest.Algorithm().Compatible(sha512Alg) {
		t.Error("the hasher of a SHA-512 instance is not compatible with the SHA-512 algorithm")
	}

	// A digest below 32 bytes is no chunk a basic value fits.
	short := NewHasherWithHash(sha512.New512_224())
	for range 2 {
		short.PutUint64(1)
		if _, err = short.HashRootTo(nil); err == nil {
			t.Error("a hasher of 28-byte digests has a root")
		}
		idx := short.StartTree(sszutils.TreeTypeNone)
		short.PutUint64(2)
		short.Merkleize(idx)
		if short.HashErr() == nil {
			t.Error("a hasher of 28-byte digests hashed a pair")
		}
		short.Reset()
	}
}
