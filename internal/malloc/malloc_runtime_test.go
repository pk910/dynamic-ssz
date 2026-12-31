// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

//go:build gc && !tinygo

package malloc

import (
	"runtime"
	"testing"
)

// TestUnzeroedBytes checks that a buffer of every size class is empty, has
// the requested capacity, takes a write to every byte and keeps its contents
// across a garbage collection.
func TestUnzeroedBytes(t *testing.T) {
	sizes := []int{0, 1, 7, 8, 1024, 32 << 10, 32<<10 + 1, 1 << 20, 64 << 20}

	for _, size := range sizes {
		buf := UnzeroedBytes(size)
		if len(buf) != 0 || cap(buf) != size {
			t.Fatalf("size %d: got len %d cap %d", size, len(buf), cap(buf))
		}

		buf = buf[:size]
		for i := range buf {
			buf[i] = byte(i)
		}

		runtime.GC()

		for i := range buf {
			if buf[i] != byte(i) {
				t.Fatalf("size %d: byte %d changed to %#x", size, i, buf[i])
			}
		}
	}
}
