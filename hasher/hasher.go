// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
//
// This file contains code derived from https://github.com/ferranbt/fastssz/blob/v1.0.0/hasher.go
// Copyright (c) 2020 Ferran Borreguero
// Licensed under the MIT License
// The code has been modified for dynamic-ssz needs.

package hasher

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"math/bits"
	"sync"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// Compile-time check to ensure Hasher implements HashWalker interface
var _ sszutils.HashWalker = (*Hasher)(nil)

// noScope and rawScope stand in for the number of a scope where a region of
// the buffer is reduced that no open scope began: noScope for none at all,
// rawScope for the scratch scope of the hasher, which such a region is given
// when it is reduced a piece at a time.
const (
	noScope  = -1
	rawScope = -2
)

// progressiveMax is the largest number of chunks a progressive scope is
// reduced with as queued subtrees, one per group and one per step of the
// fold: the groups of 1, 4, 16, 64 and 256 chunks. A larger scope is reduced
// a piece at a time.
const progressiveMax = 341

// scope is one open SSZ object scope (container, list, vector, ...): the
// region of the buffer that began at idx.
//
// The chunks of a scope lie in the buffer until it closes, each one a value
// or the hole for the root of a subtree closed inside the scope. A scope that
// is reduced a piece at a time, as a long list is, has the nodes of the
// pieces on the node stack of the hasher instead, and only the chunks no
// piece has taken yet in the buffer.
type scope struct {
	idx         int  // byte offset where this scope started
	incremental bool // true if pieces of the scope may be reduced before it closes: opened via StartTree() with a tree shape, and its values need no laying out when it closes
	declared    bool // true if opened via StartTree() with a tree shape, which the reduction must match
	legacy      bool // true if opened via Index(): reduced in place, never queued
	progressive bool // true if using progressive tree shape
	packed      bool // true if the scope packs basic values: Put* appends packed bytes
	sized       bool // true if the scope says how it is laid out: by the size of its packed values or by TreeTypeUnpacked
	// spread is the size of the scope's packed values when the chunk size is
	// no multiple of it, and 0 otherwise: the values are then laid out in
	// chunks when the scope closes (see spreadValues).
	spread uint8

	// streamed is set once a piece of the scope is reduced. Its nodes lie on
	// the node stack from offset nodes on: for a progressive scope the roots
	// of the groups that are complete, groups of them, and behind them, for
	// either shape, the nodes of the binary tree being filled, one per set
	// bit of count from the highest down. count is the number of leaves
	// those nodes stand for; a progressive scope counts the leaves of the
	// group being filled.
	//
	// taken and takenGroups are count and groups with the pieces added that
	// are still being reduced in the background: where the next piece of the
	// scope begins.
	streamed    bool
	nodes       int
	count       uint64
	groups      int
	taken       uint64
	takenGroups int

	// same counts the scopes of sameWidth chunks that closed in this one,
	// one after the other, up to runAfter. From then on the scope keeps such
	// subtrees whole: run of them, of runWidth chunks each and a zero chunk
	// behind an odd number, lie behind each other in the buffer from offset
	// runIdx on, and are reduced to their roots where they lie (see keep).
	same      uint8
	sameWidth uint16
	runWidth  uint16
	run       int
	runIdx    int
}

// Hasher is a utility tool to hash SSZ structs
type Hasher struct {
	// buf is the stack of the chunks of all open scopes, innermost last. It
	// is appended to and cut off, and the chunks no piece has taken of a
	// scope that is reduced a piece at a time are moved down in it.
	buf []byte

	// tmp array used for uint64 and bitlist processing
	tmp    []byte
	tmpBuf [64]byte // inline backing to avoid heap allocation

	// alg is the Algorithm the hasher compresses with. hash and zero are its
	// function and its zero subtree roots, read from it when the hasher is
	// made or drawn from a pool.
	hash HashFn
	alg  *Algorithm
	zero *zeroTable

	// chunk is the chunk size of the Algorithm. recip is 2^64 divided by it,
	// rounded up, with which the chunks of a region are counted in one
	// multiplication (see chunks); it is 0 for a chunk size above
	// maxRecipChunk, which is divided by. pair is the scratch of one pair of
	// chunks, and aux of two single ones: a chunk taken off the buffer for a
	// while, and the chunk mixed into a root.
	chunk int
	recip uint64
	pair  []byte
	aux   []byte

	// hashErr holds the first failure recorded for this hasher: an error a
	// hash function returned, or a reduction handed more chunks than its
	// limit holds. Every reduction records it and carries on; HashRoot
	// reports it instead of a root the walk did not properly produce.
	// Cleared on Reset.
	hashErr error

	// set holds the subtrees the walk has closed and not hashed yet, and
	// holes the chunks of buf that wait for their roots, by ascending
	// offset. Both are empty together. red reduces the set, and the pieces of
	// scopes.
	set   *queueSet
	holes []hole
	red   reducer

	// parkedHeld is set while the chunk taken off the buffer is a hole, for
	// the root of the entry parkedRef names: hashing the set fills it in aux.
	parkedRef  uint32
	parkedHeld bool

	// scopes is the stack of open SSZ object scopes. StartTree() pushes,
	// Merkleize*() pops. The slice only grows; top is the index of the
	// innermost one, -1 for none. raw is the scratch scope (see rawScope).
	scopes   []scope
	top      int
	scopeBuf [16]scope // inline backing to avoid heap allocation
	raw      scope

	// nodes is the node stack: the nodes of the scopes that are reduced a
	// piece at a time, innermost scope last (see scope).
	nodes []byte

	// async gates this hasher into background subtree reduction (see
	// SetAsyncHashing). Cleared on Reset so pooled hashers never carry the
	// setting to their next user.
	async bool

	// jobRing is the FIFO of the pieces being reduced in the background
	// (see async.go). Slots are reused across jobs; the ring only resizes
	// while empty. jobHead indexes the oldest occupied slot, jobCount the
	// number of occupied slots. All of them reduce pieces of the scope
	// jobScope.
	jobRing  []asyncJob
	jobHead  int
	jobCount int
	jobScope int

	// pend lists the pieces of that scope whose nodes it has not been given
	// yet, oldest at pendHead, and pendNodes holds the nodes of those the
	// walking goroutine reduced itself.
	pend      []pendingNode
	pendHead  int
	pendNodes []byte

	// par is the state of the parallel walk of this hasher (see
	// WalkParallel), kept for its next one. spanWalker marks a hasher that
	// walks a span of another one's parallel walk.
	par        *parallelWalk
	spanWalker bool
}

// defaultHash is the SHA256 compression of the Go standard library. The
// factory builds a pool of hash instances behind a closure, so one is built
// for the process.
var defaultHash = NativeHashWrapperFactory(sha256.New)

// NewHasher creates a new Hasher of SHA256Native. The hash function draws
// per-call instances from a pool, so the hasher may be gated into async
// hashing.
//
// It takes the built-in compression whatever FastHasherPool holds, so a
// caller who installed a backend there draws the hasher from the pool with
// Get. A tree built by treeproof.NewWrapper reads the pool instead, so the two
// answer differently for the same value while only one of them is told.
func NewHasher() *Hasher {
	h := newHasher(SHA256Native)
	h.hash = defaultHash

	return h
}

// NewHasherWithHash creates a new Hasher that compresses with a hash.Hash
// instance, whose digest size is the chunk size of the hasher. hash.Hash
// instances are stateful and not safe for concurrent use, so such a hasher
// must not be gated into async hashing (see SetAsyncHashing).
//
// The hasher gets an Algorithm of its own, derived from the instance as
// NewHasherWithHashFn derives it from a function. Compressions with the
// instance are serialized, so that Algorithm is safe to share.
func NewHasherWithHash(hh hash.Hash) *Hasher {
	if hh == nil {
		return newHasherOfFn(nil, sszutils.DefaultChunkSize)
	}

	// The Algorithm of the hasher can reach other goroutines, so the one
	// instance is used by one of them at a time.
	var mu sync.Mutex

	return newHasherOfFn(func(dst, input []byte) error {
		mu.Lock()
		nativeHashPairs(hh, dst, input)
		mu.Unlock()

		return nil
	}, hh.Size())
}

// NewHasherWithHashFn creates a new Hasher that compresses with a custom
// HashFn function over chunks of sszutils.DefaultChunkSize bytes.
//
// The hasher gets an Algorithm of its own, with the zero subtree roots of the
// hash the function computes: the function is called once to find them, and
// 64 times for a hash that neither a built-in Algorithm nor one AlgorithmFor
// made computes. A function that fails one of these calls has no known hash:
// HashRoot reports the failure, and Reset asks the function again.
//
// Deprecated: use NewHasherWithAlgorithm with the Algorithm AlgorithmFor
// returns for the function, which is derived once instead of per hasher.
func NewHasherWithHashFn(hh HashFn) *Hasher {
	return newHasherOfFn(hh, sszutils.DefaultChunkSize)
}

// NewHasherWithAlgorithm creates a new Hasher that compresses with the given
// Algorithm.
func NewHasherWithAlgorithm(alg *Algorithm) *Hasher {
	return newHasher(alg)
}

func newHasherOfFn(fn HashFn, chunk int) *Hasher {
	h := newHasher(algorithmOfFn(fn, chunk))
	// A hasher made without a function has none: it fails on its first
	// compression instead of hashing with something the caller did not name.
	if fn == nil {
		h.hash = nil
	}

	return h
}

// newHasher creates a Hasher of alg. The function is read from the Algorithm
// once: it is the only thing the hasher compresses with.
func newHasher(alg *Algorithm) *Hasher {
	alg = alg.identified()
	h := &Hasher{
		hash:  alg.hashFn(),
		buf:   make([]byte, 0, 32*1024), // 32KB default buffer size
		set:   &queueSet{},
		holes: make([]hole, 0, 256),
		top:   -1,
	}
	h.bind(alg)
	h.hashErr = alg.invalid
	h.tmp = h.tmpBuf[:]
	h.scopes = h.scopeBuf[:0]
	return h
}

// bind makes alg the Algorithm of the hasher: its zero subtree roots and its
// chunk size are read from it. The function is set by the caller.
func (h *Hasher) bind(alg *Algorithm) {
	h.alg = alg
	h.zero = alg.zero()
	if h.chunk == alg.chunk {
		return
	}
	h.chunk = alg.chunk
	h.recip = 0
	if alg.chunk <= maxRecipChunk {
		h.recip = ^uint64(0)/uint64(alg.chunk) + 1
	}
	h.pair = make([]byte, 2*alg.chunk)
	h.aux = make([]byte, 2*alg.chunk)
}

// ChunkSize returns the size of the chunks the hasher hashes.
func (h *Hasher) ChunkSize() int {
	return h.chunk
}

// maxRecipChunk is the largest chunk size whose chunks are counted with a
// multiplication: the high half of n times recip is n divided by the chunk
// size for every n below 2^64 divided by the chunk size, which is every
// buffer length of 48 bits up to this size.
const maxRecipChunk = 1 << 16

// chunks returns the number of whole chunks in n bytes. A region that ends
// before it begins, which a scope closed below an open one leaves behind,
// holds none.
func (h *Hasher) chunks(n int) int {
	n = max(n, 0)
	if h.recip == 0 {
		return n / h.chunk
	}
	hi, _ := bits.Mul64(uint64(n), h.recip)
	return int(hi)
}

// rest returns the number of bytes n holds past its last whole chunk.
func (h *Hasher) rest(n int) int {
	return n - h.chunks(n)*h.chunk
}

// appendZeros extends the buffer by n zero bytes.
func (h *Hasher) appendZeros(n int) {
	h.buf = appendZeros(h.buf, n)
}

// appendZeros appends n zero bytes to buf.
func appendZeros(buf []byte, n int) []byte {
	if n <= len(zeroBytes) {
		return append(buf, zeroBytes[:n]...)
	}
	return sszutils.AppendZeroPadding(buf, n)
}

// copyChunk copies one chunk of the given size from src to dst, which may
// overlap. A chunk of sszutils.DefaultChunkSize bytes is moved through a
// local array, which takes no call.
func copyChunk(dst, src []byte, chunk int) {
	if chunk == sszutils.DefaultChunkSize {
		moved := [sszutils.DefaultChunkSize]byte(src)
		*(*[sszutils.DefaultChunkSize]byte)(dst) = moved
		return
	}
	copy(dst[:chunk], src)
}

// lengthChunk writes the chunk that mixes the length num into a root to dst.
func lengthChunk(dst []byte, num uint64, chunk int) {
	if chunk == sszutils.DefaultChunkSize {
		*(*[sszutils.DefaultChunkSize]byte)(dst) = [sszutils.DefaultChunkSize]byte{}
	} else {
		clear(dst[:chunk])
	}
	binary.LittleEndian.PutUint64(dst, num)
}

// Algorithm returns the Algorithm the hasher compresses with.
func (h *Hasher) Algorithm() *Algorithm {
	return h.alg
}

// SetAsyncHashing gates this hasher into (or out of) background subtree
// reduction. It only takes effect while async hashing is enabled process-wide
// via EnableAsyncHashing. The hash function must be safe for concurrent use —
// background goroutines call it alongside the walker. NewHasher and the
// pooled hashers qualify; a hasher wrapping a single stateful hash.Hash
// (NewHasherWithHash) must stay gated out.
// Reset clears the gate, so pool users re-apply it per acquisition.
func (h *Hasher) SetAsyncHashing(enabled bool) {
	h.async = enabled
}

// WithTemp provides access to the hasher's temporary buffer via a callback.
// The callback receives the tmp buffer and must return a (possibly reallocated)
// replacement.
func (h *Hasher) WithTemp(fn func(tmp []byte) []byte) {
	h.tmp = fn(h.tmp)
}

// setHashErr records the first failure of the walk. Later errors are dropped:
// the first one is the failure the caller has to act on, and the reductions
// after it ran over bytes it never properly produced.
func (h *Hasher) setHashErr(err error) {
	if err != nil && h.hashErr == nil {
		h.firstHashErr(err)
	}
}

// firstHashErr records err after everything queued is hashed: the queued
// subtrees come earlier in the walk, so a failure among them stays the first.
// It is kept out of line so that setHashErr inlines.
//
//go:noinline
func (h *Hasher) firstHashErr(err error) {
	h.flush()
	h.fail(err)
}

// fail records the failure of a hash call, the first one of the walk. It
// hashes nothing, so it is what a reduction that is under way records with.
func (h *Hasher) fail(err error) {
	if err != nil && h.hashErr == nil {
		h.hashErr = err
	}
}

// Reset clears the buffer, scope stack, hash error and async gate for reuse.
// Outstanding background reductions are awaited and their results discarded.
func (h *Hasher) Reset() {
	h.discardJobs()
	h.buf = h.buf[:0]
	h.nodes = h.nodes[:0]
	h.holes = h.holes[:0]
	h.parkedHeld = false
	h.set.reset()
	h.hashErr = nil
	if h.alg != nil && h.alg.family.failure != nil {
		// The function failed while its hash was identified: ask it again.
		h.bind(h.alg.identified())
		h.hash = h.alg.fn
		h.hashErr = h.alg.invalid
	}
	h.top = -1
	h.async = false
}

// AppendBytes32 appends b to the buffer, right-padding with zeros so the value
// occupies a whole number of chunks counted from where it begins. Chunks are
// always counted from the start of what is being built -- the value here, the
// region in fillRegionUpTo32 -- which is how the SSZ spec defines them and
// what keeps every region a whole number of chunks.
func (h *Hasher) AppendBytes32(b []byte) {
	h.buf = append(h.buf, b...)
	if rest := h.rest(len(b)); rest != 0 {
		h.buf = append(h.buf, h.zero.hashes[:h.chunk-rest]...)
	}
}

// FillUpTo32 pads the buffer with zero bytes to the next chunk boundary of the
// buffer. Callers use it after a value that has to occupy whole chunks; a
// reduction pads its own region through fillRegionUpTo32 and needs no call.
func (h *Hasher) FillUpTo32() {
	if rest := h.rest(len(h.buf)); rest != 0 {
		h.buf = append(h.buf, h.zero.hashes[:h.chunk-rest]...)
	}
}

// fillRegionUpTo32 pads the buffer so the region that began at indx holds a
// whole number of chunks. A reduction counts chunks from the region's own
// start, so that is the boundary its trailing bytes are padded to.
func (h *Hasher) fillRegionUpTo32(indx int) {
	if rest := h.rest(len(h.buf) - indx); rest != 0 {
		h.buf = append(h.buf, h.zero.hashes[:h.chunk-rest]...)
	}
}

// Append appends raw bytes to the buffer without padding.
func (h *Hasher) Append(i []byte) {
	if len(i) >= asyncPiece*sszutils.DefaultChunkSize && h.appendRuns(i) {
		return
	}
	h.buf = append(h.buf, i...)
}

// appendRuns appends content of more than a job's piece that opens a packed
// scope a piece at a time, collapsing the scope behind each one, and reports
// whether it did. The buffer then never holds more than a piece of the
// content unreduced, and with async hashing every piece goes to a job
// instead of being reduced when the scope closes.
func (h *Hasher) appendRuns(b []byte) bool {
	if h.top < 0 {
		return false
	}
	s := &h.scopes[h.top]
	if !s.incremental || !s.packed || s.idx != len(h.buf) {
		return false
	}
	// The last chunk is never collapsed here: it stays the tail of the
	// buffer, which Hash returns.
	run := asyncPiece * h.chunk
	for len(b) >= run+h.chunk {
		h.buf = append(h.buf, b[:run]...)
		h.Collapse()
		b = b[run:]
	}
	h.buf = append(h.buf, b...)
	return true
}

// AppendBool appends a single byte (0 or 1) to the buffer without padding.
func (h *Hasher) AppendBool(b bool) {
	if b {
		h.buf = append(h.buf, 1)
	} else {
		h.buf = append(h.buf, 0)
	}
}

// AppendUint8 appends a uint8 to the buffer without padding.
func (h *Hasher) AppendUint8(i uint8) {
	h.buf = sszutils.MarshalUint8(h.buf, i)
}

// AppendUint16 appends a little-endian uint16 to the buffer without padding.
func (h *Hasher) AppendUint16(i uint16) {
	h.buf = sszutils.MarshalUint16(h.buf, i)
}

// AppendUint32 appends a little-endian uint32 to the buffer without padding.
func (h *Hasher) AppendUint32(i uint32) {
	h.buf = sszutils.MarshalUint32(h.buf, i)
}

// AppendUint64 appends a little-endian uint64 to the buffer without padding.
func (h *Hasher) AppendUint64(i uint64) {
	h.buf = sszutils.MarshalUint64(h.buf, i)
}

// appendChunk extends the buffer by one zeroed chunk and returns its first
// sszutils.DefaultChunkSize bytes, which every chunk has. Zeroing a
// fixed-size array is a few stores, where appending zero bytes is a copy.
func (h *Hasher) appendChunk() *[sszutils.DefaultChunkSize]byte {
	n := len(h.buf)
	if h.chunk == sszutils.DefaultChunkSize && n+sszutils.DefaultChunkSize <= cap(h.buf) {
		h.buf = h.buf[:n+sszutils.DefaultChunkSize]
		c := (*[sszutils.DefaultChunkSize]byte)(h.buf[n:])
		*c = [sszutils.DefaultChunkSize]byte{}
		return c
	}
	// The table of zero subtree roots begins with the zero chunk.
	h.buf = append(h.buf, h.zero.hashes[:h.chunk]...)
	return (*[sszutils.DefaultChunkSize]byte)(h.buf[n:])
}

// PutBool appends a boolean as a zero-padded chunk, or as one packed
// byte inside a packed scope.
func (h *Hasher) PutBool(b bool) {
	if h.inPackedScope() {
		h.AppendBool(b)
		return
	}
	c := h.appendChunk()
	if b {
		c[0] = 1
	}
}

// PutUint64 appends a little-endian uint64 as a zero-padded chunk, or
// as its 8 packed bytes inside a packed scope.
func (h *Hasher) PutUint64(i uint64) {
	if h.inPackedScope() {
		h.AppendUint64(i)
		return
	}
	binary.LittleEndian.PutUint64(h.appendChunk()[:], i)
}

// PutUint32 appends a little-endian uint32 as a zero-padded chunk, or
// as its 4 packed bytes inside a packed scope.
func (h *Hasher) PutUint32(i uint32) {
	if h.inPackedScope() {
		h.AppendUint32(i)
		return
	}
	binary.LittleEndian.PutUint32(h.appendChunk()[:], i)
}

// PutUint16 appends a little-endian uint16 as a zero-padded chunk, or
// as its 2 packed bytes inside a packed scope.
func (h *Hasher) PutUint16(i uint16) {
	if h.inPackedScope() {
		h.AppendUint16(i)
		return
	}
	binary.LittleEndian.PutUint16(h.appendChunk()[:], i)
}

// PutUint8 appends a uint8 as a zero-padded chunk, or as one packed
// byte inside a packed scope.
func (h *Hasher) PutUint8(i uint8) {
	if h.inPackedScope() {
		h.AppendUint8(i)
		return
	}
	h.appendChunk()[0] = i
}

// PutBytes appends b as one chunk, or as its raw bytes inside a packed scope.
// If b exceeds a chunk, the content is merkleized to a single root without
// interacting with the scope stack: a value of up to queueMax chunks inside
// a scope is queued and hashed with the other values of its size, a longer
// one is reduced in place.
func (h *Hasher) PutBytes(b []byte) {
	c := h.chunk
	if blen := len(b); blen <= c {
		if blen == c || h.inPackedScope() {
			// Fast path: a whole chunk, no padding needed
			h.buf = append(h.buf, b...)
			return
		}
		h.AppendBytes32(b)
		return
	}

	// Values of a few chunks (a 48-byte BLS pubkey, a 96-byte signature)
	// dominate the narrow hash calls of validator and deposit lists, so they
	// go to their queue straight from the caller's bytes.
	if n := h.chunks(len(b) + c - 1); n <= queueMax && h.waits(h.top, len(h.buf)) {
		h.placeBytes(b, n)
		return
	}

	indx := len(h.buf)
	h.AppendBytes32(b)
	h.reduce(noScope, indx, 0, true)
}

// internalMerkleize is like Merkleize but does NOT interact with the scope
// stack. Used by Put* methods which are internal operations, not SSZ scopes.
func (h *Hasher) internalMerkleize(indx int) {
	h.fillRegionUpTo32(indx)
	h.reduce(noScope, indx, 0, !h.waits(h.top, indx))
}

// internalMerkleizeWithMixin is like MerkleizeWithMixin but does NOT interact
// with the scope stack.
func (h *Hasher) internalMerkleizeWithMixin(indx int, num, limit uint64) {
	h.fillRegionUpTo32(indx)
	now := !h.waits(h.top, indx)
	level, depth := h.reduce(noScope, indx, limit, now)
	h.mixLength(indx, level, depth, num, now)
}

// PutRootVector appends an array of roots, one chunk each, and merkleizes
// them. If maxCapacity is provided, the result includes a length mixin.
func (h *Hasher) PutRootVector(b [][]byte, maxCapacity ...uint64) error {
	if len(maxCapacity) > 0 && uint64(len(b)) > maxCapacity[0] {
		return sszutils.ErrListLengthFn(len(b), maxCapacity[0])
	}

	indx := len(h.buf)
	for _, i := range b {
		if len(i) != h.chunk {
			return fmt.Errorf("bad root")
		}
		h.buf = append(h.buf, i...)
	}

	if len(maxCapacity) == 0 {
		h.internalMerkleize(indx)
	} else {
		numItems := uint64(len(b))
		limit := sszutils.PackedChunkLimit(h.chunk, maxCapacity[0], numItems, uint64(h.chunk))
		h.internalMerkleizeWithMixin(indx, numItems, limit)
	}
	return nil
}

// PutUint64Array appends an array of uint64 values and merkleizes them. If
// maxCapacity is provided, the result includes a length mixin.
func (h *Hasher) PutUint64Array(b []uint64, maxCapacity ...uint64) {
	// The values are reduced right here, outside any scope of their own, so
	// they are appended whole.
	indx := len(h.buf)
	h.buf = sszutils.MarshalUint64Slice(h.buf, b)
	if h.chunk%8 != 0 {
		h.spreadValues(indx, 8)
	}

	if len(maxCapacity) == 0 {
		h.internalMerkleize(indx)
	} else {
		numItems := uint64(len(b))
		limit := sszutils.PackedChunkLimit(h.chunk, maxCapacity[0], numItems, 8)
		h.internalMerkleizeWithMixin(indx, numItems, limit)
	}
}

// PutBitlist appends an SSZ-encoded bitlist, merkleizes its content, and
// mixes in the bit count with the given maxSize limit.
func (h *Hasher) PutBitlist(bb []byte, maxSize uint64) {
	var size uint64
	h.tmp, size = ParseBitlist(h.tmp[:0], bb)
	bitlist := h.tmp
	h.tmp = h.tmp[:cap(h.tmp)]

	indx := len(h.buf)
	h.AppendBytes32(bitlist)
	h.internalMerkleizeWithMixin(indx, size, sszutils.BitlistChunkLimit(h.chunk, maxSize))
}

// PutProgressiveBitlist appends an SSZ-encoded bitlist and merkleizes it
// using the progressive algorithm with a length mixin.
func (h *Hasher) PutProgressiveBitlist(bb []byte) {
	var size uint64
	// Use the progressive parse so the content keeps all-zero top chunks: the
	// chunk count defines the progressive tree shape. See ParseProgressiveBitlist.
	h.tmp, size = parseProgressiveBitlist(h.tmp[:0], bb, h.chunk)
	bitlist := h.tmp
	h.tmp = h.tmp[:cap(h.tmp)]

	// merkleize the content with mix in length using progressive algorithm
	indx := len(h.buf)
	h.AppendBytes32(bitlist)
	h.fillRegionUpTo32(indx)
	now := !h.waits(h.top, indx)
	h.reduceProgressive(noScope, indx, now)
	h.mixLength(indx, 0, 0, size, now)
}

// spreadValues lays the packed values of size bytes each that the buffer
// holds from indx on out in chunks: a chunk takes as many whole values as fit
// it and is zero up to its end. The values are moved from the last chunk to
// the first, each to where its chunk begins, which is never before the place
// it leaves.
func (h *Hasher) spreadValues(indx, size int) {
	h.settle(indx)

	c := h.chunk
	held := c / size * size
	n := len(h.buf) - indx
	count := (n + held - 1) / held
	h.appendZeros(count*c - n)
	region := h.buf[indx:]
	for i := count - 1; i >= 0; i-- {
		src, dst := i*held, i*c
		moved := copy(region[dst:dst+held], region[src:min(src+held, n)])
		clear(region[dst+moved : dst+c])
	}
}

// pushScope opens a scope at the end of the buffer and returns it, with
// nothing but its offset set.
func (h *Hasher) pushScope() *scope {
	h.top++
	if h.top >= len(h.scopes) {
		h.scopes = append(h.scopes, scope{})
	}
	s := &h.scopes[h.top]
	*s = scope{idx: len(h.buf)}
	return s
}

// pop discards the innermost scope.
func (h *Hasher) pop() {
	if h.top >= 0 {
		h.top--
	}
}

// match returns the number of the innermost scope if it began at indx, and
// noScope otherwise.
func (h *Hasher) match(indx int) int {
	if h.top >= 0 && h.scopes[h.top].idx == indx {
		return h.top
	}
	return noScope
}

// scopeAt returns the scope of the given number.
func (h *Hasher) scopeAt(si int) *scope {
	if si == rawScope {
		return &h.raw
	}
	return &h.scopes[si]
}

const (
	// runAfter is the number of subtrees of one width that close in a scope,
	// one after the other, before the scope keeps the next ones whole. The
	// few elements of a short list are queued, where they are hashed with
	// the subtrees of their width from anywhere in the value.
	runAfter = 16

	// runCap is the number of bytes of subtrees a scope keeps whole before
	// it reduces them. They and the hashes of their first level fit the
	// second-level cache of a core.
	runCap = 256 << 10
)

// keep leaves the subtree of the scope of the given number, which began at
// indx and ends the buffer, whole in the buffer as the next one of a run of
// the scope around it, and reports whether it did. The elements of a long
// list are of one width: kept behind each other they are reduced where they
// lie, all of them in one hash call per level, and never copied to a queue.
// The chunks of a subtree that wait for a root keep waiting where they are.
//
// A scope keeps subtrees whole once runAfter of their width closed in it. A
// subtree of another width, or one that does not lie behind the last, is
// queued and leaves the run as it is until the scope reduces it.
func (h *Hasher) keep(si, indx int) bool {
	s := &h.scopes[si]
	p := &h.scopes[si-1]
	c := h.chunk
	count := h.chunks(len(h.buf) - indx)
	if count < 2 || count > queueMax || !p.incremental || p.legacy || s.streamed || s.progressive {
		return false
	}
	width := uint16(count)
	stride := (count + count&1) * c
	switch {
	case p.run > 0:
		if width != p.runWidth || indx != p.runIdx+p.run*stride {
			p.same = 0
			return false
		}
	case width != p.sameWidth:
		p.sameWidth, p.same = width, 1
		return false
	case p.same < runAfter:
		p.same++
		return false
	case h.asyncShared() != nil:
		// The subtrees of a scope whose pieces go to jobs are hashed there,
		// with the queues they wait for.
		return false
	default:
		p.runIdx, p.runWidth = indx, width
	}
	if count&1 == 1 {
		h.buf = append(h.buf, h.zero.hashes[:c]...)
	}
	p.run++
	h.top--
	if p.run*stride >= runCap {
		// The roots are chunks of the scope from here on, which it reduces
		// a piece at a time as after a hint.
		h.resolveRun(si - 1)
		h.Collapse()
	}

	return true
}

// resolveRun reduces the subtrees the scope of the given number keeps whole
// to their roots, and moves what the buffer holds behind them down to the
// roots. No scope is open in the one that is resolved.
func (h *Hasher) resolveRun(si int) {
	s := &h.scopes[si]
	if s.run == 0 {
		return
	}
	c := h.chunk
	width := int(s.runWidth)
	end := s.runIdx + s.run*(width+width&1)*c
	// Nothing from the run on waits for a root after this, so the bytes
	// behind the run are moved as they are.
	h.settle(s.runIdx)
	h.fail(h.red.entries(h.hash, h.zero, h.buf[s.runIdx:end], s.run, width, c))
	roots := s.runIdx + s.run*c
	n := copy(h.buf[roots:], h.buf[end:])
	h.buf = h.buf[:roots+n]
	s.run = 0
}

// whole prepares the region from indx on, which the scope of the given
// number began or no scope did, for being reduced: subtrees the innermost
// scope keeps whole in it are reduced to their roots. It returns where the
// region begins then.
func (h *Hasher) whole(si, indx int) int {
	if h.top < 0 || h.scopes[h.top].run == 0 {
		return indx
	}
	s := &h.scopes[h.top]
	width := int(s.runWidth)
	end := s.runIdx + s.run*(width+width&1)*h.chunk
	if indx >= end {
		// A region behind the run is reduced without it.
		return indx
	}
	h.resolveRun(h.top)
	if si == noScope {
		// A region no scope began that starts inside the run starts where
		// it did, or at the end of the buffer.
		indx = min(indx, len(h.buf))
	}

	return indx
}

// immediate reports whether the scope of the given number is reduced where
// it is when it closes, so that the buffer holds its root from then on: a
// region no scope began, a scope opened through Index, whose caller may read
// or reduce the region again, the outermost scope, behind which nothing is
// left to hash it together with, and a scope whose root the scope around it
// cannot wait for (see waits).
func (h *Hasher) immediate(si int) bool {
	return si <= 0 || h.scopes[si].legacy || !h.waits(si-1, h.scopes[si].idx)
}

// waits reports whether the scope of the given number can hold a chunk at
// indx that is hashed later. That takes a scope of chunks with one of them
// beginning at indx: the bytes of a packed scope are values, which are laid
// out when it closes, and a chunk that lies across two of the scope is torn
// apart when the scope is reduced.
func (h *Hasher) waits(si, indx int) bool {
	if si < 0 {
		return false
	}
	s := &h.scopes[si]
	return !s.packed && h.rest(indx-s.idx) == 0
}

// StartTree opens a new SSZ object scope and returns the buffer index.
// TreeTypeBinary/Progressive: the scope supports Collapse.
// TreeTypeNone: Collapse is a no-op on this scope.
//
// A packed scope whose values do not fill the chunks of the hasher evenly is
// reduced when it closes, where its values are laid out in chunks: Collapse
// is a no-op on it. A scope of a tree shape that says nothing about its
// layout, neither by the size of its packed values nor by
// sszutils.TreeTypeUnpacked, may hold values packed into chunks of
// sszutils.DefaultChunkSize bytes; a hasher of another chunk size records
// sszutils.ErrChunkSizeMismatch for it.
func (h *Hasher) StartTree(treeType sszutils.TreeType) int {
	packed := treeType&sszutils.TreeTypePacked != 0
	scopeType := treeType
	treeType = treeType.Shape()

	s := h.pushScope()
	s.incremental = treeType != sszutils.TreeTypeNone
	s.declared = s.incremental
	s.progressive = treeType == sszutils.TreeTypeProgressive
	s.packed = packed
	if h.chunk != sszutils.DefaultChunkSize {
		h.startSized(s, scopeType)
	}
	return s.idx
}

// startSized completes a scope of a hasher whose chunks are not of
// sszutils.DefaultChunkSize bytes. A packed scope has to name the size of its
// values, which a chunk must hold, and one whose values do not fill a chunk
// evenly is reduced when it closes. Any other scope of a tree shape has to be
// marked with sszutils.TreeTypeUnpacked.
func (h *Hasher) startSized(s *scope, treeType sszutils.TreeType) {
	s.sized = treeType.HasLayout()
	size := treeType.PackedSize()
	switch {
	case !s.sized && s.packed:
		h.setHashErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "packed scope names no value size"))
	case !s.sized && s.declared:
		h.setHashErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "tree scope names no layout"))
	case size > h.chunk:
		h.setHashErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "packed value is larger than a chunk"))
	case size != 0 && h.chunk%size != 0:
		s.spread = uint8(size)
		s.incremental = false
	}
}

// inPackedScope reports whether the innermost open scope packs basic values,
// in which case a Put* call appends the packed bytes instead of a chunk.
func (h *Hasher) inPackedScope() bool {
	return h.top >= 0 && h.scopes[h.top].packed
}

// Index returns the current buffer position and opens a scope that is
// reduced in place when it closes and never queued. This is how
// legacy/external code (fastssz-generated methods) opens scopes: after
// Merkleize the region holds the scope's root, so a caller may mix further
// chunks into it and reduce it again.
//
// Code that opens its scopes this way lays its values out in chunks of
// sszutils.DefaultChunkSize bytes; a hasher of another chunk size records
// sszutils.ErrChunkSizeMismatch for it.
func (h *Hasher) Index() int {
	s := h.pushScope()
	s.legacy = true
	if h.chunk != sszutils.DefaultChunkSize {
		h.setHashErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "legacy scope names no layout"))
	}
	return h.scopes[h.top].idx
}

// CurrentIndex returns the current buffer position without opening a scope.
func (h *Hasher) CurrentIndex() int {
	return len(h.buf)
}

// Collapse hints the hasher to reduce the chunks the innermost scope has
// accumulated, a piece of minPiece of them or more at a time. This is a
// no-op for scopes that do not support it or when no scope is open.
//
// The hint is optional and never changes a root, whatever the scope holds:
// a scope over its limit reduces at the depth its chunks need either way. The
// one shape it could move -- a scope opened progressive and reduced as binary,
// where the hint decides whether progressive groups or raw chunks are reduced
// -- is refused instead, through ErrScopeShapeMismatch.
func (h *Hasher) Collapse() {
	if h.top < 0 {
		return
	}
	s := &h.scopes[h.top]
	if s.run > 0 {
		// Subtrees kept whole are reduced when there are enough of them
		// (see keep), unless the run has ended: then something lies behind
		// it.
		width := int(s.runWidth)
		if s.runIdx+s.run*(width+width&1)*h.chunk == len(h.buf) {
			return
		}
		h.resolveRun(h.top)
	}
	if !s.incremental || len(h.buf)-s.idx < minPiece*h.chunk {
		return
	}
	h.absorb(h.top, false)
}

// reserve makes room for n more bytes behind the buffer.
func (h *Hasher) reserve(n int) {
	if cap(h.buf)-len(h.buf) < n {
		h.buf = append(h.buf, make([]byte, n)...)[:len(h.buf)]
	}
}

// pushHole records that the chunk of the buffer at off waits for the root of
// the entry ref names. A chunk behind a hole for the entry before that one
// extends it.
func (h *Hasher) pushHole(off int, ref uint32) {
	if n := len(h.holes); n > 0 {
		if x := &h.holes[n-1]; x.off+int(x.n)*h.chunk == off && x.ref+x.n == ref {
			x.n++
			return
		}
	}
	h.holes = append(h.holes, hole{off: off, ref: ref, n: 1})
}

// holeAt reports whether the chunk at indx, the last one of the buffer that
// can be a hole, is one, and the entry it waits for.
func (h *Hasher) holeAt(indx int) (uint32, bool) {
	if n := len(h.holes); n > 0 {
		if x := &h.holes[n-1]; x.off+int(x.n-1)*h.chunk == indx {
			return x.ref + x.n - 1, true
		}
	}
	return 0, false
}

// dropHole forgets the last chunk of the last hole.
func (h *Hasher) dropHole() {
	n := len(h.holes)
	if x := &h.holes[n-1]; x.n > 1 {
		x.n--
		return
	}
	h.holes = h.holes[:n-1]
}

// settle makes the buffer from indx on hold values only: with a hole at or
// behind indx, everything queued is hashed.
func (h *Hasher) settle(indx int) {
	if n := len(h.holes); n > 0 {
		if x := &h.holes[n-1]; x.off+int(x.n)*h.chunk > indx {
			h.flush()
		}
	}
}

// flush hashes everything queued and fills the holes of the buffer with the
// roots. The set is empty after it, and the buffer without holes.
func (h *Hasher) flush() {
	s := h.set
	if s.levels == 0 {
		return
	}
	c := h.chunk
	err := s.reduce(h.hash, h.zero, &h.red, c)
	s.fill(h.buf, h.holes, c)
	h.holes = h.holes[:0]
	if h.parkedHeld {
		at := int(h.parkedRef&refMask) * c
		copy(h.aux[:c], s.queues[h.parkedRef>>refShift].in[at:at+c])
		h.parkedHeld = false
	}
	s.reset()
	h.fail(err)
}

// ready makes room in the set for another entry: a set at its bounds is
// hashed first.
func (h *Hasher) ready() {
	if s := h.set; s.size >= setCap || len(s.queues) >= maxQueues {
		h.flush()
		s.reset()
	}
}

// takeHoles moves the holes of the buffer from indx on to the queue with the
// given number at the given level, whose entry for these chunks begins at
// offset at.
func (h *Hasher) takeHoles(indx, level int, id uint32, at int) {
	i := len(h.holes)
	for i > 0 && h.holes[i-1].off >= indx {
		i--
	}
	waits := h.set.waits[level]
	// A run of holes that began before indx is cut in two there.
	if i > 0 {
		if x := &h.holes[i-1]; x.off+int(x.n)*h.chunk > indx {
			keep := uint32(h.chunks(indx - x.off))
			waits = append(waits, wait{hole: hole{off: at, ref: x.ref + keep, n: x.n - keep}, queue: id})
			x.n = keep
		}
	}
	for _, x := range h.holes[i:] {
		waits = append(waits, wait{hole: hole{off: at + x.off - indx, ref: x.ref, n: x.n}, queue: id})
	}
	h.set.waits[level] = waits
	h.holes = h.holes[:i]
}

// levelFrom returns the dependency level of an entry made of the buffer from
// indx on: one above the highest queue a hole in it waits for, 0 without
// holes.
func (h *Hasher) levelFrom(indx int) int {
	level := 0
	for i := len(h.holes) - 1; i >= 0; i-- {
		x := &h.holes[i]
		if x.off+int(x.n)*h.chunk <= indx {
			break
		}
		level = max(level, h.set.level(x.ref)+1)
	}
	return level
}

// place queues the count chunks from indx on, which end the buffer, as one
// subtree and leaves a hole for its root at indx. It returns the level of
// that root above the chunks.
func (h *Hasher) place(indx, count int) uint8 {
	h.ready()
	c := h.chunk
	// Most subtrees hold values only: the holes of the buffer are looked at
	// when the last of them lies in the subtree.
	level, held := 0, false
	if n := len(h.holes); n > 0 {
		x := &h.holes[n-1]
		held = x.off+int(x.n)*c > indx
	}
	if held {
		if level = h.levelFrom(indx); level > maxLevel {
			h.flush()
			level, held = 0, false
		}
	}
	q, id := h.set.queue(level, count)
	at := len(q.in)
	h.set.room(&q.in, &q.inSeg, (count+1)*c)
	q.in = append(q.in, h.buf[indx:indx+count*c]...)
	if count&1 == 1 {
		q.in = append(q.in, h.zero.hashes[:c]...)
	}
	if held {
		h.takeHoles(indx, level, id, at)
	}
	h.set.size += len(q.in) - at
	h.buf = h.buf[:indx+c]
	h.pushHole(indx, id<<refShift|uint32(q.n))
	q.n++

	return uint8(bits.Len(uint(count - 1)))
}

// placeBytes queues b, a value of n chunks, as one subtree and appends a hole
// for its root.
func (h *Hasher) placeBytes(b []byte, n int) {
	h.ready()
	c := h.chunk
	q, id := h.set.queue(0, n)
	stride := (n + n&1) * c
	h.set.room(&q.in, &q.inSeg, stride)
	q.in = append(q.in, b...)
	q.in = appendZeros(q.in, stride-len(b))
	h.set.size += stride
	at := len(h.buf)
	h.buf = append(h.buf, h.zero.hashes[:c]...)
	h.pushHole(at, id<<refShift|uint32(q.n))
	q.n++
}

// inPlace reduces the count chunks from indx on, which end the buffer and
// hold no hole, to their node at indx, and returns its level above them. An
// odd number of nodes is completed with the zero subtree root of its level.
func (h *Hasher) inPlace(indx, count int) uint8 {
	c := h.chunk
	h.reserve(c)
	buf := h.buf[:cap(h.buf)]
	level := uint8(0)
	for ; count > 1; level++ {
		if count&1 == 1 {
			copy(buf[indx+count*c:indx+(count+1)*c], h.zero.at(int(level)))
			count++
		}
		h.fail(h.hash(buf[indx:indx+count/2*c], buf[indx:indx+count*c]))
		count /= 2
	}
	h.buf = h.buf[:indx+c]

	return level
}

// reduce replaces the chunks from indx on, which end the buffer, with the one
// node of their binary tree, and stops there: it returns the level that node
// sits at and the depth of the tree limit describes, with the climb between
// the two left to the caller. si is the scope the chunks belong to, which may
// have pieces of them reduced already, or noScope.
//
// The node is hashed here when now is set, and so is that of a region too
// large to queue. Otherwise the chunks are queued, and the chunk at indx is
// the hole for their root.
//
// A limit below the number of chunks describes a value that overflows its own
// type, so no depth holds it and no root is the right one. The tree then
// takes the depth the chunks need: every chunk reaches the root, so two
// values that differ cannot share one, where dropping the surplus would give
// them the same root. Both engines reject an over-capacity list before
// reaching this point, so the surplus comes from a hash method leaving more
// than one leaf per value; that is the method's contract to keep, not checked
// here.
func (h *Hasher) reduce(si, indx int, limit uint64, now bool) (level, depth uint8) {
	count := uint64(h.chunks(len(h.buf) - indx))
	total := count
	streamed := si != noScope && h.scopes[si].streamed
	if streamed && !h.scopes[si].progressive {
		total += h.scopes[si].taken
	}
	if limit == 0 {
		// No limit: the tree is exactly as deep as the chunks require. This is
		// how an unbounded list asks to be merkleized.
		limit = total
	}
	if total > limit {
		h.setHashErr(sszutils.ErrChunkLimitFn(total, limit))
		limit = total
	}
	depth = h.getDepth(limit)

	switch {
	case streamed || count > queueMax:
		if si == noScope {
			si = rawScope
			h.raw = scope{idx: indx}
		}
		level = h.finish(si, indx)
	case count == 0:
		h.buf = append(h.buf[:indx], h.zero.at(int(depth))...)
		level = depth
	case count == 1:
		if now {
			h.settle(indx)
		}
	case now:
		h.settle(indx)
		level = h.inPlace(indx, int(count))
	default:
		level = h.place(indx, int(count))
	}

	return level, max(level, depth)
}

// climb takes the node at indx, the last chunk of the buffer, from its level
// up to depth by hashing it with the zero subtree roots between the two, and
// then mixes the chunk mix into it, unless that is nil. It does so here when
// now is set; otherwise the climb is queued, to be made with the ones of
// sibling lists, and the chunk at indx is the hole for its result.
func (h *Hasher) climb(indx int, level, depth uint8, mix []byte, now bool) {
	if level >= depth && mix == nil {
		return
	}
	c := h.chunk
	if now {
		h.settle(indx)
		h.reserve(c)
		pair := h.buf[indx : indx+2*c]
		for ; level < depth; level++ {
			copy(pair[c:], h.zero.at(int(level)))
			h.fail(h.hash(pair[:c], pair))
		}
		if mix != nil {
			copy(pair[c:], mix[:c])
			h.fail(h.hash(pair[:c], pair))
		}
		return
	}

	h.ready()
	at := 0
	ref, held := h.holeAt(indx)
	if held {
		if at = h.set.level(ref) + 1; at > maxLevel {
			h.flush()
			held, at = false, 0
		}
	}
	q, id := h.set.queue(at, 1)
	node := len(q.in)
	h.set.room(&q.in, &q.inSeg, c)
	h.set.room(&q.mix, &q.mixSeg, c)
	q.in = append(q.in, h.buf[indx:indx+c]...)
	if held {
		h.dropHole()
		h.set.waits[at] = append(h.set.waits[at], wait{hole: hole{off: node, ref: ref, n: 1}, queue: id})
	}
	if q.steps == nil {
		q.steps = make([]climb, 0, 64)
	}
	q.steps = append(q.steps, climb{from: level, to: depth, mixed: mix != nil})
	if mix != nil {
		q.mix = append(q.mix, mix[:c]...)
	} else {
		q.mix = appendZeros(q.mix, c)
	}
	h.set.size += 2 * c
	h.pushHole(indx, id<<refShift|uint32(q.n))
	q.n++
}

// mixLength is climb with the length num of a list as the chunk mixed in.
func (h *Hasher) mixLength(indx int, level, depth uint8, num uint64, now bool) {
	mix := h.aux[h.chunk:]
	lengthChunk(mix, num, h.chunk)
	h.climb(indx, level, depth, mix, now)
}

// park takes the chunk at at, the last one of the buffer, off it, and unpark
// appends it again. A chunk that is a hole stays one.
func (h *Hasher) park(at int) {
	if ref, held := h.holeAt(at); held {
		h.dropHole()
		h.parkedRef, h.parkedHeld = ref, true
	} else {
		copy(h.aux[:h.chunk], h.buf[at:])
	}
	h.buf = h.buf[:at]
}

func (h *Hasher) unpark() {
	c := h.chunk
	if !h.parkedHeld {
		h.buf = append(h.buf, h.aux[:c]...)
		return
	}
	h.parkedHeld = false
	at := len(h.buf)
	h.buf = append(h.buf, h.zero.hashes[:c]...)
	h.pushHole(at, h.parkedRef)
}

// reduceProgressive replaces the chunks from indx on, which end the buffer,
// with the root of their progressive tree: the chunks are split into groups
// of 1, 4, 16, ... of them, each group is a binary tree, and the roots of the
// groups are folded from the last one to the first (subtree_fill_progressive
// of the SSZ specification). si and now are those of reduce.
func (h *Hasher) reduceProgressive(si, indx int, now bool) {
	c := h.chunk
	count := h.chunks(len(h.buf) - indx)
	streamed := si != noScope && h.scopes[si].streamed
	if streamed || count > progressiveMax {
		if si == noScope {
			si = rawScope
			h.raw = scope{idx: indx}
		}
		if s := h.scopeAt(si); !s.streamed {
			s.progressive = true
		}
		h.finish(si, indx)
		return
	}
	if count == 0 {
		// zero_node(0): exactly one zero chunk.
		h.buf = append(h.buf[:indx], h.zero.hashes[:c]...)
		return
	}

	// The last group begins at chunk start and is group number last.
	last, start := 0, 0
	for base := 1; start+base < count; base <<= 2 {
		start += base
		last++
	}
	// The groups are reduced from the last one to the first, each with the
	// fold of the groups behind it as its right sibling. That chunk lies
	// behind the group in the buffer, so it is taken off it while the group
	// is reduced.
	for g := last; ; g-- {
		base := uint64(1) << (2 * uint(g))
		at := indx + start*c
		level, depth := h.reduce(noScope, at, base, now)
		h.climb(at, level, depth, nil, now)
		if g == last {
			h.buf = append(h.buf, h.zero.hashes[:c]...)
		} else {
			h.unpark()
		}
		h.reduce(noScope, at, 0, now)
		if g == 0 {
			return
		}
		h.park(at)
		start -= int(base >> 2)
	}
}

// clampMerkleizeIndex bounds a caller-supplied scope index to the current
// buffer so an out-of-range value cannot trigger a slice-bounds panic.
func (h *Hasher) clampMerkleizeIndex(indx int) int {
	if indx < 0 {
		return 0
	}
	if indx > len(h.buf) {
		return len(h.buf)
	}
	return indx
}

// Merkleize computes the binary merkle root of the buffer from indx onwards
// and replaces that region with the root of one chunk. Pops the matching
// scope if one exists.
//
// The root is hashed here for the outermost scope, for a scope opened through
// Index and for a region no scope began. The root of any other scope is
// hashed together with the ones of the scopes closed around it, at the
// latest when the outermost scope closes or Hash is called.
func (h *Hasher) Merkleize(indx int) {
	indx = h.clampMerkleizeIndex(indx)
	si := h.match(indx)
	if si >= 0 && h.scopes[si].spread != 0 {
		h.spreadValues(indx, int(h.scopes[si].spread))
	}
	indx = h.whole(si, indx)
	// The scope is reduced as whole chunks, and a scope of packed values ends
	// on a partial one.
	h.fillRegionUpTo32(indx)
	if si >= 0 && h.scopes[si].progressive {
		h.setHashErr(sszutils.ErrScopeShapeMismatch)
	}

	now := h.immediate(si)
	if !now && h.keep(si, indx) {
		return
	}
	h.reduce(si, indx, 0, now)
	if si >= 0 {
		h.pop()
	}
}

// MerkleizeWithMixin computes the binary merkle root from indx with the given
// limit, then mixes in num as the list length. Pops the matching scope if one
// exists. A scope holding more chunks than the limit allows is reduced at the
// depth its chunks need, so every chunk reaches the root: both engines reject
// an over-capacity value before this point, so the surplus can only come from
// a hash method leaving more than one leaf per value.
//
// The limit is a number of chunks, which the caller computed for the chunk
// size of the hasher. A hasher whose chunks are not of
// sszutils.DefaultChunkSize bytes takes it only from a scope that vouches for
// that: one marked with sszutils.TreeTypeUnpacked, or a packed scope that
// names the size of its values. For any other scope it records
// sszutils.ErrChunkSizeMismatch.
func (h *Hasher) MerkleizeWithMixin(indx int, num, limit uint64) {
	indx = h.clampMerkleizeIndex(indx)
	si := h.match(indx)
	if h.chunk != sszutils.DefaultChunkSize {
		h.closeSized(indx, si)
	}
	indx = h.whole(si, indx)
	h.fillRegionUpTo32(indx)
	if si >= 0 && h.scopes[si].progressive {
		h.setHashErr(sszutils.ErrScopeShapeMismatch)
	}

	now := h.immediate(si)
	level, depth := h.reduce(si, indx, limit, now)
	if si >= 0 {
		h.pop()
	}
	h.mixLength(indx, level, depth, num, now)
}

// closeSized prepares the list scope that began at indx for its reduction by
// a hasher whose chunks are not of sszutils.DefaultChunkSize bytes: the
// packed values of a scope they do not fill evenly are laid out in chunks,
// and a scope that does not vouch for the chunk limit of its caller is
// refused.
func (h *Hasher) closeSized(indx, si int) {
	switch {
	case si < 0 || !h.scopes[si].sized:
		h.setHashErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "list scope does not vouch for its chunk limit"))
	case h.scopes[si].spread != 0:
		h.spreadValues(indx, int(h.scopes[si].spread))
	}
}

// closeProgressive reduces the scope that began at indx, or the region no
// scope began, to the root of its progressive tree, and pops the scope. It
// returns where the root lies and whether it is hashed here (see immediate).
func (h *Hasher) closeProgressive(indx int) (int, bool) {
	si := h.match(indx)
	if si >= 0 {
		s := &h.scopes[si]
		if s.spread != 0 {
			h.spreadValues(indx, int(s.spread))
		}
		if !s.progressive && s.declared {
			h.setHashErr(sszutils.ErrScopeShapeMismatch)
		}
	}
	indx = h.whole(si, indx)
	h.fillRegionUpTo32(indx)

	now := h.immediate(si)
	h.reduceProgressive(si, indx, now)
	if si >= 0 {
		h.pop()
	}
	return indx, now
}

// MerkleizeProgressive computes the progressive merkle root of the buffer
// from indx onwards. Pops the matching scope if one exists.
func (h *Hasher) MerkleizeProgressive(indx int) {
	h.closeProgressive(h.clampMerkleizeIndex(indx))
}

// MerkleizeProgressiveWithMixin computes the progressive merkle root from
// indx and mixes in num as the list length. A progressive list has no limit
// to climb to.
func (h *Hasher) MerkleizeProgressiveWithMixin(indx int, num uint64) {
	indx, now := h.closeProgressive(h.clampMerkleizeIndex(indx))
	h.mixLength(indx, 0, 0, num, now)
}

// MerkleizeProgressiveWithActiveFields computes the progressive merkle root
// from indx and mixes in the active fields bitvector.
func (h *Hasher) MerkleizeProgressiveWithActiveFields(indx int, activeFields []byte) {
	indx, now := h.closeProgressive(h.clampMerkleizeIndex(indx))

	// A bitvector of up to one chunk is that chunk, right-padded with zeros;
	// a larger one is merkleized to its root first, so the mixin is always
	// exactly one pair.
	c := h.chunk
	mix := h.aux[c:]
	if len(activeFields) > c {
		at := len(h.buf)
		h.AppendBytes32(activeFields)
		h.reduce(noScope, at, 0, true)
		copy(mix, h.buf[at:at+c])
		h.buf = h.buf[:at]
	} else {
		clear(mix[copy(mix, activeFields):])
	}
	h.climb(indx, 0, 0, mix, now)
}

// getDepth returns the tree depth needed to hold d leaves
// (ceil(log2(d))).
func (h *Hasher) getDepth(d uint64) uint8 {
	if d <= 1 {
		return 0
	}
	// One leaf less than d is numbered with as many bits as the tree is deep:
	// 64 of them for a d above 2^63.
	return uint8(bits.Len64(d - 1))
}

// Hash returns the last chunk of the buffer, with everything queued hashed
// first, so the tail holds the root of the scope closed last. The returned
// slice is only valid until the next hasher operation.
//
// The hashing is done here, so the backend can refuse it here and at no
// earlier call: the tail is a root only while HashErr, read after Hash, is
// nil.
func (h *Hasher) Hash() []byte {
	if h.top >= 0 {
		h.resolveRun(h.top)
	}
	h.flush()

	start := 0
	if len(h.buf) > h.chunk {
		start = len(h.buf) - h.chunk
	}
	return h.buf[start:]
}

// HashRoot returns the final hash root of a hasher of 32-byte chunks, or an
// error if a hash function failed, scopes are still open, or the buffer is
// not exactly one chunk. A hasher of another chunk size has no 32-byte root:
// it reports sszutils.ErrChunkSizeMismatch, and HashRootTo returns its root.
// Outstanding background reductions are awaited first, so a failure inside
// one is seen here.
func (h *Hasher) HashRoot() (res [32]byte, err error) {
	if h.chunk != len(res) {
		if err = h.HashErr(); err == nil {
			err = sszutils.NewSszErrorf(sszutils.ErrChunkSizeMismatch, "the root of the hasher is %d bytes", h.chunk)
		}
		return
	}
	if err = h.finished(); err == nil {
		copy(res[:], h.buf)
	}
	return
}

// HashRootTo appends the final hash root, one chunk, to buf and returns the
// extended slice. It reports what HashRoot reports for a walk that is not
// finished; buf is then returned as it is.
func (h *Hasher) HashRootTo(buf []byte) ([]byte, error) {
	if err := h.finished(); err != nil {
		return buf, err
	}
	return append(buf, h.buf...), nil
}

// finished reports why the buffer is not the root of a finished walk: a hash
// function failed, scopes are still open, or the buffer is not exactly one
// chunk.
func (h *Hasher) finished() error {
	if err := h.HashErr(); err != nil {
		return err
	}
	if h.top >= 0 {
		return fmt.Errorf("unfinished hashing scopes")
	}
	if len(h.buf) != h.chunk {
		return fmt.Errorf("expected %d byte size", h.chunk)
	}
	return nil
}

// HashErr reports the first error a hash function returned for this hasher, or
// nil. A failed hash leaves the bytes it would have written untouched, so a
// caller reading the buffer -- through Hash, or by caching a scope root -- takes
// a value that was never produced. HashRoot reports the same error, but a walk
// that ends without asking for the root has nothing else to consult. The
// report covers everything put so far: what is queued is hashed first, and
// the pieces being reduced in the background are awaited.
func (h *Hasher) HashErr() error {
	h.drainJobs()
	if h.top >= 0 {
		h.resolveRun(h.top)
	}
	h.flush()
	return h.hashErr
}
