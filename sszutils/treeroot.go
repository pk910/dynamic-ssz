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

// PackedChunkLimit computes the merkle tree chunk limit of a list of packed
// basic values for chunks of chunkSize bytes, given the maximum capacity of
// the list, its current number of items and the byte size of an item. A chunk
// holds as many whole items as fit it, so the limit is
// ceil(maxCapacity/floor(chunkSize/size)). For chunks of DefaultChunkSize
// bytes it is the limit CalculateLimit computes.
func PackedChunkLimit(chunkSize int, maxCapacity, numItems, size uint64) uint64 {
	var limit uint64
	if size != 0 {
		limit = maxCapacity
		if perChunk := uint64(chunkSize) / size; perChunk > 1 {
			limit = maxCapacity / perChunk
			if maxCapacity%perChunk != 0 {
				limit++
			}
		}
	}
	if limit != 0 {
		return limit
	}
	if numItems == 0 {
		return 1
	}
	return numItems
}

// BitlistChunkLimit computes the merkle tree chunk limit of a bitlist with the
// given maximum bit capacity for chunks of chunkSize bytes, as
// ceil(maxSize/(8*chunkSize)). For chunks of DefaultChunkSize bytes it is the
// limit CalculateBitlistLimit computes.
func BitlistChunkLimit(chunkSize int, maxSize uint64) uint64 {
	chunkBits := uint64(chunkSize) * 8
	limit := maxSize / chunkBits
	if maxSize%chunkBits != 0 {
		limit++
	}
	return limit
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

// HashUint64Slice appends the little-endian encoding of a uint64 slice directly
// to a HashWalker's buffer. On little-endian architectures (x86, ARM64) this is
// a single bulk memory copy, avoiding per-element AppendUint64 overhead.
// Big-endian architectures append each element individually to keep the hashed
// representation little-endian.
func HashUint64Slice[T ~uint64](hh HashWalker, s []T) {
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

// ParallelWalkMin is the element count from which the elements of a list are
// offered to the walker for a parallel walk.
const ParallelWalkMin = 4096

// RangeHasher hashes ranges of the elements of one list for a parallel walk:
// the elements [from, to) into hh. data and walk are what the walk was
// started with.
type RangeHasher interface {
	HashRange(hh HashWalker, data unsafe.Pointer, walk any, from, to int) error
}

// ParallelWalker is an optional capability of a HashWalker: hashing the n
// elements of the innermost open scope on several goroutines. Each element
// leaves exactly one chunk in the scope. ranges hashes a range of them into
// the walker it is called with, from several goroutines at once, each with a
// walker of its own, and only reads the value. data and walk are handed back
// to it with every call and are kept until the walk returns.
type ParallelWalker interface {
	WalkParallel(n int, data unsafe.Pointer, walk any, ranges RangeHasher) error
}

// sliceRanges is the RangeHasher of a slice of type S and a function that
// hashes a range of it: data is the first element and walk the function.
type sliceRanges[S ~[]E, E any] struct{}

func (sliceRanges[S, E]) HashRange(hh HashWalker, data unsafe.Pointer, walk any, from, to int) error {
	fn, ok := walk.(func(HashWalker, S, int, int) error)
	if !ok {
		return NewSszErrorf(ErrTypeMismatch, "parallel walk of %T with %T", S(nil), walk)
	}

	return fn(hh, S(unsafe.Slice((*E)(data), to)), from, to)
}

// WalkElements hashes the elements of the list s into the innermost open
// scope of hh, each of which leaves exactly one chunk in it, by calling walk
// for ranges of them. A list of ParallelWalkMin elements or more goes to the
// parallel walk of a walker that has one; otherwise walk is called once, for
// all elements, with hh.
//
// walk is called from several goroutines and should capture nothing: a
// function literal without captured variables is not allocated.
func WalkElements[S ~[]E, E any](hh HashWalker, s S, walk func(hh HashWalker, s S, from, to int) error) error {
	if len(s) >= ParallelWalkMin {
		if pw, ok := hh.(ParallelWalker); ok {
			return pw.WalkParallel(len(s), unsafe.Pointer(unsafe.SliceData(s)), walk, sliceRanges[S, E]{})
		}
	}

	return walk(hh, s, 0, len(s))
}
