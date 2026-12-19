// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// collapseCounter is a walker that keeps what is appended and where the
// collapse hints fell.
type collapseCounter struct {
	mockHashWalker
	data  []byte
	hints []int // bytes appended when each hint arrived
}

func (c *collapseCounter) Append(b []byte) { c.data = append(c.data, b...) }
func (c *collapseCounter) Collapse()       { c.hints = append(c.hints, len(c.data)) }

// AppendUint64 is what a big-endian host appends the values through.
func (c *collapseCounter) AppendUint64(v uint64) {
	c.data = binary.LittleEndian.AppendUint64(c.data, v)
}

// HashUint64Slice appends the encoding MarshalUint64Slice gives and nothing
// else: the scope it appends to belongs to its caller, so it gives no collapse
// hint of its own, whatever the length.
func TestHashUint64SliceOnlyAppends(t *testing.T) {
	for _, n := range []int{0, 1, 1 << 17, 1<<17 + 1, 3<<17 + 5} {
		values := make([]uint64, n)
		for i := range values {
			values[i] = uint64(i) + 1
		}

		var walker collapseCounter
		HashUint64Slice(&walker, values)

		if !bytes.Equal(walker.data, MarshalUint64Slice(nil, values)) {
			t.Errorf("%d values: appended bytes differ from the encoded slice", n)
		}
		if len(walker.hints) != 0 {
			t.Errorf("%d values: %d collapse hints, want none", n, len(walker.hints))
		}
	}
}

// A chunk holds as many whole packed values as fit it, so the chunk limit of
// a list is its capacity divided by that number, rounded up. For chunks of
// DefaultChunkSize bytes that is the limit CalculateLimit computes.
func TestPackedChunkLimit(t *testing.T) {
	for _, tt := range []struct {
		chunk                    int
		maxCapacity, items, size uint64
		want                     uint64
	}{
		{32, 100, 3, 8, 25},
		{32, 101, 3, 8, 26},
		{32, 100, 3, 32, 100},
		{40, 100, 3, 8, 20},
		{40, 101, 3, 8, 21},
		{40, 100, 3, 1, 3},
		{40, 100, 3, 16, 50},  // two fit, eight bytes stay empty
		{40, 100, 3, 32, 100}, // one fits
		{36, 100, 3, 8, 25},   // four fit
		{48, 100, 3, 32, 100},
		{64, 100, 3, 32, 50},
		{40, 0, 0, 8, 1},  // no capacity: the items there are
		{40, 0, 7, 8, 7},  // no capacity: the items there are
		{40, 9, 2, 0, 2},  // no size: nothing to pack
		{40, 9, 0, 0, 1},  // no size and no items
		{40, 3, 2, 64, 3}, // a value larger than the chunk takes one each
		{40, 1<<64 - 1, 3, 8, (1<<64-1)/5 + 0},
	} {
		if got := PackedChunkLimit(tt.chunk, tt.maxCapacity, tt.items, tt.size); got != tt.want {
			t.Errorf("PackedChunkLimit(%d, %d, %d, %d) = %d, want %d", tt.chunk, tt.maxCapacity, tt.items, tt.size, got, tt.want)
		}
	}

	for _, size := range []uint64{1, 2, 4, 8, 16, 32} {
		for _, maxCapacity := range []uint64{0, 1, 5, 31, 32, 33, 1000, 1 << 40} {
			for _, items := range []uint64{0, 1, 9} {
				got := PackedChunkLimit(DefaultChunkSize, maxCapacity, items, size)
				if want := CalculateLimit(maxCapacity, items, size); got != want {
					t.Errorf("PackedChunkLimit(32, %d, %d, %d) = %d, CalculateLimit gives %d", maxCapacity, items, size, got, want)
				}
			}
		}
	}
}

// The chunk limit of a bitlist is its bit capacity divided by the bits of a
// chunk, rounded up, without wrapping near the largest capacity.
func TestBitlistChunkLimit(t *testing.T) {
	for _, tt := range []struct {
		chunk   int
		maxSize uint64
		want    uint64
	}{
		{32, 0, 0},
		{32, 1, 1},
		{32, 256, 1},
		{32, 257, 2},
		{40, 320, 1},
		{40, 321, 2},
		{40, 2048, 7},
		{40, 1<<64 - 1, (1<<64-1)/320 + 1},
	} {
		if got := BitlistChunkLimit(tt.chunk, tt.maxSize); got != tt.want {
			t.Errorf("BitlistChunkLimit(%d, %d) = %d, want %d", tt.chunk, tt.maxSize, got, tt.want)
		}
	}

	for _, maxSize := range []uint64{0, 1, 255, 256, 257, 1 << 40, 1<<64 - 256, 1<<64 - 255, 1<<64 - 1} {
		if got, want := BitlistChunkLimit(DefaultChunkSize, maxSize), CalculateBitlistLimit(maxSize); got != want {
			t.Errorf("BitlistChunkLimit(32, %d) = %d, CalculateBitlistLimit gives %d", maxSize, got, want)
		}
	}
}
