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
