// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

//go:build gc && !tinygo

// Package malloc gives the packages of this module byte buffers the runtime
// does not clear, for output that is written in full.
package malloc

import (
	"unsafe"
)

// mallocgc is the allocator of the Go runtime. A nil typ allocates memory the
// garbage collector does not scan, and needzero false leaves it uncleared.
// The runtime keeps the symbol and its signature reachable for linkname.
//
//go:linkname mallocgc runtime.mallocgc
func mallocgc(size uintptr, typ unsafe.Pointer, needzero bool) unsafe.Pointer

// UnzeroedBytes returns an empty byte slice of the given capacity whose
// memory is not cleared. Clearing is the larger part of allocating a big
// buffer. The bytes between length and capacity hold earlier heap contents:
// hand out only the part that has been written. size must not be negative.
func UnzeroedBytes(size int) []byte {
	return unsafe.Slice((*byte)(mallocgc(uintptr(size), nil, false)), size)[:0]
}
