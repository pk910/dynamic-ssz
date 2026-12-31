// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

//go:build !gc || tinygo

// Package malloc gives the packages of this module byte buffers the runtime
// does not clear, for output that is written in full.
package malloc

// UnzeroedBytes returns an empty byte slice of the given capacity. This build
// has no allocator that leaves memory uncleared, so the buffer is zeroed.
// size must not be negative.
func UnzeroedBytes(size int) []byte {
	return make([]byte, 0, size)
}
