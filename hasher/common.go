// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
//
// This file contains code derived from https://github.com/ferranbt/fastssz/blob/v1.0.0/hasher.go
// Copyright (c) 2020 Ferran Borreguero
// Licensed under the MIT License
// The code has been modified for dynamic-ssz needs.

package hasher

import (
	"fmt"
	"hash"
	"math/bits"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/pk910/dynamic-ssz/sszutils"
	hashtree "github.com/pk910/hashtree-bindings"
)

var debug = false

// DefaultHasherPool is the hasher pool of SHA256Native
var DefaultHasherPool HasherPool

// FastHasherPool is the hasher pool of SHA256, which uses the hashtree library if cgo is enabled
var FastHasherPool HasherPool = HasherPool{
	HashFn: hashtree.HashByteSlice,
}

var zeroBytes = sszutils.ZeroBytes()

// GetZeroHashLevel returns the merkle tree depth level for a known SHA256
// zero hash. Returns the level and true if the hash is a recognized zero
// hash, or 0 and false otherwise.
func GetZeroHashLevel(hash string) (int, bool) {
	return SHA256.ZeroHashLevel([]byte(hash))
}

// GetZeroHashLevelBytes returns the merkle tree depth level for a known
// SHA256 zero hash. Returns the level and true if the hash is a recognized
// zero hash, or 0 and false otherwise.
func GetZeroHashLevelBytes(hash []byte) (int, bool) {
	return SHA256.ZeroHashLevel(hash)
}

// GetZeroHash returns a copy of the precomputed SHA256 zero hash at the given
// merkle tree depth; the caller owns it. Depths outside the supported range
// are clamped to the nearest valid level.
func GetZeroHash(depth int) []byte {
	return SHA256.ZeroHash(depth)
}

// GetZeroHashes returns the full array of precomputed SHA256 zero hashes for
// all 65 merkle tree depth levels.
func GetZeroHashes() (hashes [65][32]byte) {
	table := SHA256.zero()
	for depth := range hashes {
		copy(hashes[depth][:], table.at(depth))
	}

	return hashes
}

func logfn(format string, a ...any) {
	fmt.Printf(format, a...)
}

// HashFn is a function that hashes pairs of chunks from input into dst. It
// processes the input as consecutive pairs and writes the hash of each pair,
// one chunk, into dst. The chunk size is that of the Algorithm the function
// belongs to: 32 bytes for SHA256, so 64-byte pairs.
//
// dst and input are two buffers or overlap in one. Where they overlap, dst
// begins at or before the input: the hash of a pair may then land on that pair
// or on pairs before it, never on a pair after it. A function that works
// through the pairs front to back, and has read a pair before it writes its
// hash, supports this.
type HashFn func(dst []byte, input []byte) error

// nativeHashPairs hashes input as consecutive pairs of chunks into dst using
// the given hash.Hash instance, whose digest size is the chunk size.
func nativeHashPairs(hashFn hash.Hash, dst, input []byte) {
	chunk := hashFn.Size()
	layerLen := len(input) / chunk
	if layerLen%2 == 1 {
		layerLen++
	}
	for i := 0; i < layerLen; i += 2 {
		hashFn.Write(input[i*chunk : i*chunk+2*chunk])
		hashFn.Sum(dst[(i / 2 * chunk):][:0])
		hashFn.Reset()
	}
}

// NativeHashWrapper wraps a hash.Hash instance into a HashFn. The instance
// is stateful, so the returned function is NOT safe for concurrent use and
// the hasher carrying it must stay gated out of async hashing; use
// NativeHashWrapperFactory when that is needed.
func NativeHashWrapper(hashFn hash.Hash) HashFn {
	return func(dst []byte, input []byte) error {
		nativeHashPairs(hashFn, dst, input)
		return nil
	}
}

// NativeHashWrapperFactory wraps a hash.Hash constructor into a HashFn that
// is safe for concurrent use: every call draws its own instance from a pool.
// This is what makes the native-hash path eligible for async hashing.
func NativeHashWrapperFactory(newHash func() hash.Hash) HashFn {
	pool := &sync.Pool{New: func() any { return newHash() }}
	return func(dst []byte, input []byte) error {
		hashFn, _ := pool.Get().(hash.Hash)
		nativeHashPairs(hashFn, dst, input)
		pool.Put(hashFn)
		return nil
	}
}

// WithDefaultHasher acquires a Hasher from the FastHasherPool, passes it to
// fn, and returns it to the pool when done. This is a convenience wrapper for
// one-off hashing operations.
func WithDefaultHasher(fn func(hh sszutils.HashWalker) error) error {
	hh := FastHasherPool.Get()
	defer func() {
		FastHasherPool.Put(hh)
	}()

	return fn(hh)
}

// HasherPool may be used for pooling Hashers for similarly typed SSZs.
//
// The pool of an Algorithm is the one its Pool method returns. A pool created
// outside this package hashes with the Algorithm derived from its HashFn, as
// NewHasherWithHashFn derives it, and with SHA256Native when it has none. The
// HashFn of a pool an Algorithm returns is not what that Algorithm compresses
// with, except for FastHasherPool and DefaultHasherPool, where it installs
// another SHA256 backend.
type HasherPool struct {
	HashFn HashFn
	alg    *Algorithm
	own    atomic.Pointer[ownAlgorithm]
	pool   sync.Pool
}

// ownAlgorithm is the Algorithm a pool derived from its HashFn, with the
// function value it was derived from.
type ownAlgorithm struct {
	fn  unsafe.Pointer
	alg *Algorithm
}

// funcValue returns what identifies a function value: two closures of one
// function literal run the same code and are still two values.
func funcValue(fn HashFn) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&fn))
}

// Algorithm returns the Algorithm the hashers of the pool compress with.
func (hh *HasherPool) Algorithm() *Algorithm {
	if hh.alg != nil {
		return hh.alg
	}

	return hh.derivedAlgorithm()
}

// derivedAlgorithm returns the Algorithm of a pool that no Algorithm owns.
func (hh *HasherPool) derivedAlgorithm() *Algorithm {
	switch {
	case hh == &FastHasherPool:
		return SHA256
	case hh == &DefaultHasherPool, hh.HashFn == nil:
		return SHA256Native
	}

	fn := funcValue(hh.HashFn)
	if own := hh.own.Load(); own != nil && own.fn == fn {
		return own.alg
	}
	alg := algorithmOfFn(hh.HashFn, sszutils.DefaultChunkSize)
	if alg.family.failure == nil {
		hh.own.Store(&ownAlgorithm{fn: fn, alg: alg})
	}

	return alg
}

// CurrentHashFn reports the function the pool hands its hashers, which is the
// built-in when none was installed. Callers that hash outside a pooled Hasher
// use it so they compress with the same function a root does.
func (hh *HasherPool) CurrentHashFn() HashFn {
	if hh.HashFn != nil {
		return hh.HashFn
	}
	return defaultHash
}

// Get acquires a Hasher from the pool.
func (hh *HasherPool) Get() *Hasher {
	hasher, _ := hh.pool.Get().(*Hasher)
	alg := hh.Algorithm()
	// A pool whose Algorithm has no hash yet hands out a hasher of what its
	// function is identified as by now, asked once per checkout. Its hashers
	// never keep that Algorithm, so they get here.
	switch {
	case hasher == nil:
		hasher = newHasher(alg)
		alg = hasher.alg
	case hasher.alg != alg:
		alg = alg.identified()
		hasher.bind(alg)
	}
	// SHA256 and SHA256Native name no function: the pool's own is used,
	// which is the built-in for a pool without one.
	if alg.fn != nil {
		hasher.hash = alg.fn
	} else {
		hasher.hash = hh.CurrentHashFn()
	}

	return hasher
}

// Put releases the Hasher to the pool.
func (hh *HasherPool) Put(h *Hasher) {
	h.Reset()
	hh.pool.Put(h)
}

// ParseBitlist decodes an SSZ-encoded bitlist into its raw bit representation.
//
// SSZ bitlists include a mandatory termination bit: a single `1` bit appended
// immediately after the final data bit, then padded to a full byte. The position
// of this termination bit defines the logical length of the bitlist.
//
// This function performs the inverse transformation:
//  1. Identify the termination bit in the final byte and compute the logical
//     bitlist length (`size`).
//  2. Clear the termination bit, leaving only the actual data bits.
//  3. Trim any trailing zero bytes introduced by SSZ padding.
//  4. Return the compact raw bitlist (no termination bit, no padding) together
//     with its logical size.
//
// The returned `[]byte` contains the data bits packed little-endian in each byte,
// and `size` is the exact number of meaningful bits in that raw bitlist.
func ParseBitlist(dst, buf []byte) ([]byte, uint64) {
	if len(buf) == 0 {
		return dst, 0
	}
	msbLen := bits.Len8(buf[len(buf)-1])
	if msbLen == 0 {
		// No sentinel bit found in last byte — invalid bitlist, treat as empty
		return dst, 0
	}
	msb := uint8(msbLen) - 1
	size := uint64(len(buf)-1)*8 + uint64(msb)

	dstlen := len(dst)
	dst = append(dst, buf...)
	dst[len(dst)-1] &^= uint8(1 << msb)

	newLen := len(dst)
	for i := len(dst) - 1; i >= dstlen; i-- {
		if dst[i] != 0x00 {
			break
		}
		newLen = i
	}
	res := dst[:newLen]
	return res, size
}

// ParseBitlistWithHasher decodes an SSZ-encoded bitlist using the hasher's
// internal buffer to avoid allocations. It returns the raw bit data and the
// logical bit count, same as ParseBitlist.
//
// IMPORTANT: The returned bitlist slice references the hasher's internal buffer
// spare capacity. It must be consumed (e.g. passed to AppendBytes32) before any
// operation that may grow the buffer, as a reallocation would invalidate it.
func ParseBitlistWithHasher(hw sszutils.HashWalker, buf []byte) ([]byte, uint64) {
	if h, ok := hw.(*Hasher); ok {
		var size uint64
		buflen := len(h.buf)
		h.buf, size = ParseBitlist(h.buf, buf)
		bitlist := h.buf[buflen:]
		// Restore h.tmp to full capacity so subsequent operations (PutUint8, etc.) don't panic
		h.buf = h.buf[:buflen]
		return bitlist, size
	} else {
		var size uint64
		var bitlist []byte
		hw.WithTemp(func(tmp []byte) []byte {
			tmp, size = ParseBitlist(tmp[:0], buf)
			bitlist = tmp
			// Restore tmp to full capacity
			return tmp[:cap(tmp)]
		})
		return bitlist, size
	}
}

// ParseProgressiveBitlist decodes an SSZ-encoded bitlist for progressive
// merkleization with chunks of sszutils.DefaultChunkSize bytes.
//
// It behaves like ParseBitlist (strips the termination bit and returns the
// logical bit count), but instead of trimming trailing zero bytes it zero-pads
// the content to exactly ceil(size/256) 256-bit chunks (ceil(size/256)*32
// bytes).
//
// This distinction is essential: progressive merkleization derives the tree
// structure from the chunk count (subtree_fill_progressive recurses by chunk
// index), so an all-zero top chunk must be preserved. ParseBitlist's trimming is
// harmless for regular bitlists because they pad to a fixed chunk limit, but it
// would silently drop top chunks here and produce a wrong root.
func ParseProgressiveBitlist(dst, buf []byte) ([]byte, uint64) {
	return parseProgressiveBitlist(dst, buf, sszutils.DefaultChunkSize)
}

// parseProgressiveBitlist is ParseProgressiveBitlist for chunks of the given
// size: the content is zero-padded to the whole chunks its bits take.
func parseProgressiveBitlist(dst, buf []byte, chunk int) ([]byte, uint64) {
	dstStart := len(dst)
	dst, size := ParseBitlist(dst, buf)

	// Re-expand to the full chunk count. The content is never longer: the
	// chunks hold at least the bytes the bits take.
	chunkBits := uint64(chunk) * 8
	chunkBytes := int((size+chunkBits-1)/chunkBits) * chunk
	if pad := chunkBytes - (len(dst) - dstStart); pad > 0 {
		dst = sszutils.AppendZeroPadding(dst, pad)
	}
	return dst, size
}

// ParseProgressiveBitlistWithHasher decodes an SSZ-encoded bitlist for
// progressive merkleization using the hasher's internal buffer to avoid
// allocations. It returns the untrimmed bit data, aligned to the chunks of the
// walker, and the logical bit count.
//
// IMPORTANT: The returned bitlist slice references the hasher's internal buffer
// spare capacity. It must be consumed (e.g. passed to AppendBytes32) before any
// operation that may grow the buffer, as a reallocation would invalidate it.
func ParseProgressiveBitlistWithHasher(hw sszutils.HashWalker, buf []byte) ([]byte, uint64) {
	if h, ok := hw.(*Hasher); ok {
		var size uint64
		buflen := len(h.buf)
		h.buf, size = parseProgressiveBitlist(h.buf, buf, h.chunk)
		bitlist := h.buf[buflen:]
		// Restore h.buf to its pre-parse length so subsequent operations append
		// after the original content (the returned slice still aliases the spare).
		h.buf = h.buf[:buflen]
		return bitlist, size
	} else {
		var size uint64
		var bitlist []byte
		chunk := sszutils.ChunkSizeOf(hw)
		hw.WithTemp(func(tmp []byte) []byte {
			tmp, size = parseProgressiveBitlist(tmp[:0], buf, chunk)
			bitlist = tmp
			// Restore tmp to full capacity
			return tmp[:cap(tmp)]
		})
		return bitlist, size
	}
}
