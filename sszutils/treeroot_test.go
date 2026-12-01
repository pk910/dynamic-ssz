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

// HashUint64Slice appends the encoding MarshalUint64Slice gives, with a
// collapse hint behind every full piece but the last.
func TestHashUint64SlicePieces(t *testing.T) {
	for _, tc := range []struct {
		n     int
		hints int
	}{
		{0, 0},
		{1, 0},
		{hashUint64Step, 0},
		{hashUint64Step + 1, 1},
		{3 * hashUint64Step, 2},
		{3*hashUint64Step + 5, 3},
	} {
		values := make([]uint64, tc.n)
		for i := range values {
			values[i] = uint64(i) + 1
		}

		var pieces collapseCounter
		HashUint64Slice(&pieces, values)

		if !bytes.Equal(pieces.data, MarshalUint64Slice(nil, values)) {
			t.Errorf("%d values: the pieces differ from the encoded slice", tc.n)
		}
		if len(pieces.hints) != tc.hints {
			t.Errorf("%d values: %d collapse hints, want %d", tc.n, len(pieces.hints), tc.hints)
		}
		for i, at := range pieces.hints {
			if want := (i + 1) * hashUint64Step * 8; at != want {
				t.Errorf("%d values: hint %d after %d bytes, want %d", tc.n, i, at, want)
			}
		}
	}
}
