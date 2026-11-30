// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

import (
	"math"
	"math/bits"
	"unsafe"
)

// CalculateLimit computes the merkle tree chunk limit for a list or vector
// given its maximum capacity, current number of items, and per-item byte size.
//
// ceil(maxCapacity*size/32) is computed in 128-bit so a large ssz-max cannot
// overflow uint64 and collapse to a small limit (which would make unrelated list
// types share a merkleization depth and collide).
func CalculateLimit(maxCapacity, numItems, size uint64) uint64 {
	hi, lo := bits.Mul64(maxCapacity, size)
	lo, carry := bits.Add64(lo, 31, 0)
	hi += carry
	if hi>>5 != 0 {
		// (product+31)/32 exceeds uint64; clamp to the max representable limit.
		return math.MaxUint64
	}
	limit := hi<<59 | lo>>5
	if limit != 0 {
		return limit
	}
	if numItems == 0 {
		return 1
	}
	return numItems
}

// CalculateBitlistLimit computes the merkle tree chunk limit for a bitlist with
// the given maximum bit capacity as ceil(maxSize/256). The computation avoids the
// uint64 overflow that a naive (maxSize+255)/256 hits near math.MaxUint64, which
// would otherwise collapse a huge limit to a tiny one and make unrelated bitlist
// types share a merkleization depth and collide.
func CalculateBitlistLimit(maxSize uint64) uint64 {
	if maxSize > math.MaxUint64-255 {
		return maxSize/256 + 1
	}
	return (maxSize + 255) / 256
}

// NextPowerOfTwo returns the smallest power of two greater than or equal to v.
func NextPowerOfTwo(v uint64) uint64 {
	v--
	v |= v >> 1
	v |= v >> 2
	v |= v >> 4
	v |= v >> 8
	v |= v >> 16
	v |= v >> 32
	v++
	return v
}

// hashUint64Step is the number of values HashUint64Slice appends between two
// collapse hints: a megabyte, which is the run a walker that reduces in the
// background hands to one job.
const hashUint64Step = 1 << 17

// HashUint64Slice appends the little-endian encoding of a uint64 slice to the
// scope the HashWalker has open for it. On little-endian architectures (x86,
// ARM64) the values are copied as memory, avoiding per-element AppendUint64
// overhead; big-endian architectures append each element individually to keep
// the hashed representation little-endian.
//
// A slice longer than a megabyte is appended a megabyte at a time with a
// collapse hint behind each piece. The walker then never holds more than a
// piece of it unreduced, and one that reduces in the background hands every
// piece to a job instead of reducing the slice itself when the scope closes.
// The hint acts on the innermost open scope, so the slice has to be content
// of that scope, as the elements of a list are.
func HashUint64Slice[T ~uint64](hh HashWalker, s []T) {
	for len(s) > hashUint64Step {
		appendUint64Slice(hh, s[:hashUint64Step])
		hh.Collapse()
		s = s[hashUint64Step:]
	}
	appendUint64Slice(hh, s)
}

// appendUint64Slice appends the little-endian encoding of s in one piece.
func appendUint64Slice[T ~uint64](hh HashWalker, s []T) {
	if len(s) == 0 {
		return
	}
	if !hostLittleEndian {
		for _, v := range s {
			hh.AppendUint64(uint64(v))
		}
		return
	}
	hh.Append(unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(s))), len(s)*8))
}
