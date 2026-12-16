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
	"sort"
	"sync"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// Compile-time check to ensure Hasher implements HashWalker interface
var _ sszutils.HashWalker = (*Hasher)(nil)

// incrementalBatchSize is the number of same-depth chunks to accumulate before
// collapsing them into the next depth level. Must be a power of 2.
// 256 chunks = 128 pairs per hash call, fits in L1 cache, good cgo amortization.
const incrementalBatchSize = 256

// smallFlushCount is the number of entries of one queue, small reductions of
// one width or list climbs, that are hashed together when nothing else
// flushes them first.
const smallFlushCount = 256

// maxTreeDepth is the maximum supported tree depth for incremental hashing.
// 40 levels covers trees up to 2^40 ≈ 1 trillion leaves.
const maxTreeDepth = 40

// treeLayer tracks the state of one open SSZ object scope (container, list,
// vector, etc.) during hash tree root computation.
//
// Buffer layout for a binary incremental layer (buf[bufIdx...]):
//
//	[depth-N roots] [depth-(N-1) roots] ... [depth-1 roots] [depth-0 leaves]
//	 ← oldest/deepest                               newest/shallowest →
//
// Buffer layout for a progressive incremental layer (buf[bufIdx...]):
//
//	[prog_root_0] [prog_root_1] ... [prog_root_K] [binary subtree chunks...]
//	 ← completed progressive roots →               ← active binary subtree →
//
// counts[d] tracks per-depth chunk counts for the active binary subtree.
// When any depth reaches incrementalBatchSize, chunks are hashed in-place
// to half as many at the next depth. This cascades without memory movement.
type treeLayer struct {
	bufIdx      int  // byte offset where this scope started
	incremental bool // true if opened via StartTree() with a tree shape, which the reduction must match; supports collapse
	legacy      bool // true if opened via Index(): reduced in place, never deferred into the parent
	collapsed   bool // true once at least one binary batch has been collapsed
	progressive bool // true if using progressive tree shape
	packed      bool // true if the scope packs basic values: Put* appends packed bytes

	// Binary collapse state (active subtree)
	counts   [maxTreeDepth]uint32
	maxDepth int

	// Progressive state: completed binary subtree roots stored at the
	// left side of the buffer. Each root has depth = progressiveLevel*2.
	// Progressive base sizes: 1, 4, 16, 64, 256, 1024, ...  (1 << level*2)
	progressiveCount int // number of completed progressive roots at buf left
	progressiveLevel int // current level (determines base_size for active subtree)

	// Deferred child-subtree batching. When a child container scope is closed via
	// Merkleize and this (parent) layer is incremental, the child's raw leaf
	// chunks are left in the buffer instead of being reduced immediately, and
	// pendCount is bumped. Sibling subtrees thus accumulate and are reduced
	// together, level-by-level, in one wide SIMD pass (flushPending) — far fewer
	// and far larger hash calls than reducing each child on its own. All pending
	// subtrees in a layer are uniform (pendElemChunks chunks each, a power of
	// two), which holds because list/vector elements share a single type.
	pendCount      int // number of deferred child subtrees not yet reduced to roots
	pendElemChunks int // chunk count of each deferred subtree (power of two)
	pendStart      int // byte offset of the first deferred subtree in the buffer
}

// smallQueue holds the deferred reductions of byte values of one width: 64
// bytes per entry for the two-chunk queue, 128 for the four-chunk one. A
// value appended through PutBytes leaves a one-chunk hole in the buffer and
// its zero-padded bytes here; a flush reduces every queued entry level by
// level, one hash call per level, and writes the roots into the holes (see
// deferred for when).
type smallQueue struct {
	in  []byte // the entries, zero padded to the queue's width
	off []int  // buffer offset of each entry's hole, ascending
}

// Hasher is a utility tool to hash SSZ structs
type Hasher struct {
	// buffer array to store hashing values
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

	// hashErr holds the first failure recorded for this hasher: an error a
	// hash function returned, or a reduction handed more chunks than its
	// limit holds. Every reduction records it and carries on; HashRoot
	// reports it instead of a root the walk did not properly produce.
	// Cleared on Reset.
	hashErr error

	// queued holds what the walk has put off so that it is hashed many at a
	// time: the reductions of small byte values and the climbs of closed
	// lists (see deferred). queuedEnd is the end of the highest hole a queued
	// entry left in buf, 0 when nothing is queued.
	queued    deferred
	queuedEnd int

	// layers is the stack of open SSZ object scopes. StartTree() pushes,
	// Merkleize*() pops. The slice only grows; layerCount tracks the
	// current top (-1 = empty).
	layers     []treeLayer
	layerCount int           // index of the current top layer, -1 when empty
	layerBuf   [16]treeLayer // inline backing to avoid heap allocation

	// async gates this hasher into background subtree reduction (see
	// SetAsyncHashing). Cleared on Reset so pooled hashers never carry the
	// setting to their next user.
	async bool

	// jobRing is the FIFO of in-flight background subtree reductions (see
	// async.go). Slots are reused across jobs; the ring only resizes while
	// empty. jobHead indexes the oldest occupied slot, jobCount the number
	// of occupied slots. jobMaxEnd tracks the end of the highest outstanding
	// hole, so drains can be skipped for regions above every hole.
	jobRing   []asyncJob
	jobHead   int
	jobCount  int
	jobMaxEnd int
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
// instance. hash.Hash instances are stateful and not safe for concurrent
// use, so such a hasher must not be gated into async hashing (see
// SetAsyncHashing).
//
// The hasher gets an Algorithm of its own, derived from the instance as
// NewHasherWithHashFn derives it from a function. Compressions with the
// instance are serialized, so that Algorithm is safe to share.
func NewHasherWithHash(hh hash.Hash) *Hasher {
	if hh == nil {
		return newHasherOfFn(nil)
	}

	// The Algorithm of the hasher can reach other goroutines, so the one
	// instance is used by one of them at a time.
	var mu sync.Mutex

	return newHasherOfFn(func(dst, input []byte) error {
		mu.Lock()
		nativeHashPairs(hh, dst, input)
		mu.Unlock()

		return nil
	})
}

// NewHasherWithHashFn creates a new Hasher that compresses with a custom
// HashFn function.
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
	return newHasherOfFn(hh)
}

// NewHasherWithAlgorithm creates a new Hasher that compresses with the given
// Algorithm.
func NewHasherWithAlgorithm(alg *Algorithm) *Hasher {
	return newHasher(alg)
}

func newHasherOfFn(fn HashFn) *Hasher {
	h := newHasher(algorithmOfFn(fn))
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
		hash:       alg.hashFn(),
		alg:        alg,
		zero:       alg.zero(),
		buf:        make([]byte, 0, 32*1024), // 32KB default buffer size
		layerCount: -1,
	}
	h.tmp = h.tmpBuf[:]
	h.layers = h.layerBuf[:0]
	return h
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
// entries come earlier in the walk, so a failure among them stays the first. It
// is kept out of line so that setHashErr inlines.
//
//go:noinline
func (h *Hasher) firstHashErr(err error) {
	h.flushQueued()
	if h.hashErr == nil {
		h.hashErr = err
	}
}

// Reset clears the buffer, layer stack, hash error and async gate for reuse.
// Outstanding background reductions are awaited and their results discarded.
func (h *Hasher) Reset() {
	h.buf = h.buf[:0]
	h.queued.reset()
	h.queuedEnd = 0
	h.hashErr = nil
	if h.alg != nil && h.alg.family.failure != nil {
		// The function failed while its hash was identified: ask it again.
		h.alg = h.alg.identified()
		h.hash = h.alg.fn
		h.zero = h.alg.zero()
	}
	h.discardJobs()
	h.layerCount = -1
	h.async = false
}

// AppendBytes32 appends b to the buffer, right-padding with zeros so the value
// occupies a whole number of chunks counted from where it begins. Chunks are
// always counted from the start of what is being built -- the value here, the
// region in fillRegionUpTo32 -- which is how the SSZ spec defines them and
// what keeps every region a whole number of chunks.
func (h *Hasher) AppendBytes32(b []byte) {
	h.buf = append(h.buf, b...)
	if rest := len(b) % 32; rest != 0 {
		h.buf = append(h.buf, zeroBytes[:32-rest]...)
	}
}

// FillUpTo32 pads the buffer with zero bytes to the next chunk boundary of the
// buffer. Callers use it after a value that has to occupy whole chunks; a
// reduction pads its own region through fillRegionUpTo32 and needs no call.
func (h *Hasher) FillUpTo32() {
	if rest := len(h.buf) % 32; rest != 0 {
		h.buf = append(h.buf, zeroBytes[:32-rest]...)
	}
}

// fillRegionUpTo32 pads the buffer so the region that began at indx holds a
// whole number of chunks. A reduction counts chunks from the region's own
// start, so that is the boundary its trailing bytes are padded to.
func (h *Hasher) fillRegionUpTo32(indx int) {
	if rest := (len(h.buf) - indx) % 32; rest != 0 {
		h.buf = append(h.buf, zeroBytes[:32-rest]...)
	}
}

// Append appends raw bytes to the buffer without padding.
func (h *Hasher) Append(i []byte) {
	if len(i) >= asyncBufSize+32 && h.appendRuns(i) {
		return
	}
	h.buf = append(h.buf, i...)
}

// appendRuns appends content of more than a megabyte that opens a packed
// scope a megabyte at a time, collapsing the scope behind each piece, and
// reports whether it did. The buffer then never holds more than a piece of
// the content unreduced, and with async hashing every piece goes to a job
// instead of being reduced when the scope closes. Only content that opens
// its scope is taken this way: nothing precedes it there that a caller could
// reduce again, which a collapse would have moved.
func (h *Hasher) appendRuns(b []byte) bool {
	if h.layerCount < 0 {
		return false
	}
	layer := &h.layers[h.layerCount]
	if !layer.incremental || !layer.packed || layer.bufIdx != len(h.buf) {
		return false
	}
	// The last 32 bytes are never collapsed here: they stay the tail of
	// the buffer, which Hash returns.
	for len(b) >= asyncBufSize+32 {
		h.buf = append(h.buf, b[:asyncBufSize]...)
		h.Collapse()
		b = b[asyncBufSize:]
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

// appendChunk extends the buffer by one zeroed chunk and returns it. Zeroing
// a fixed-size array is a few stores, where appending zero bytes is a copy.
func (h *Hasher) appendChunk() []byte {
	n := len(h.buf)
	if cap(h.buf)-n < 32 {
		h.buf = append(h.buf, zeroBytes[:32]...)
	} else {
		h.buf = h.buf[:n+32]
		*(*[32]byte)(h.buf[n:]) = [32]byte{}
	}
	return h.buf[n : n+32]
}

// PutBool appends a boolean as a 32-byte zero-padded chunk, or as one packed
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

// PutUint64 appends a little-endian uint64 as a 32-byte zero-padded chunk, or
// as its 8 packed bytes inside a packed scope.
func (h *Hasher) PutUint64(i uint64) {
	if h.inPackedScope() {
		h.AppendUint64(i)
		return
	}
	binary.LittleEndian.PutUint64(h.appendChunk(), i)
}

// PutUint32 appends a little-endian uint32 as a 32-byte zero-padded chunk, or
// as its 4 packed bytes inside a packed scope.
func (h *Hasher) PutUint32(i uint32) {
	if h.inPackedScope() {
		h.AppendUint32(i)
		return
	}
	binary.LittleEndian.PutUint32(h.appendChunk(), i)
}

// PutUint16 appends a little-endian uint16 as a 32-byte zero-padded chunk, or
// as its 2 packed bytes inside a packed scope.
func (h *Hasher) PutUint16(i uint16) {
	if h.inPackedScope() {
		h.AppendUint16(i)
		return
	}
	binary.LittleEndian.PutUint16(h.appendChunk(), i)
}

// PutUint8 appends a uint8 as a 32-byte zero-padded chunk, or as one packed
// byte inside a packed scope.
func (h *Hasher) PutUint8(i uint8) {
	if h.inPackedScope() {
		h.AppendUint8(i)
		return
	}
	h.appendChunk()[0] = i
}

// PutBytes appends b as a 32-byte chunk, or as its raw bytes inside a packed
// scope. If b exceeds 32 bytes, the content is merkleized to a single root
// without interacting with the layer stack: a value of up to four chunks
// through the queue of small reductions, a longer one in place.
func (h *Hasher) PutBytes(b []byte) {
	if blen := len(b); blen <= 32 {
		if blen == 32 || h.inPackedScope() {
			// Fast path: exactly 32 bytes, no padding needed
			h.buf = append(h.buf, b...)
			return
		}
		h.AppendBytes32(b)
		return
	}

	// Values of two to four chunks (a 48-byte BLS pubkey, a 96-byte
	// signature) dominate the narrow hash calls of validator and deposit
	// lists, so their reductions are queued and hashed together.
	if len(b) <= 128 {
		h.deferSmall(b)
		return
	}

	indx := len(h.buf)
	h.AppendBytes32(b)

	// Longer content: merkleize in place. Use merkleizeImpl directly to avoid
	// interacting with the layer stack (PutBytes is an internal operation, not an
	// SSZ object scope).
	input := h.buf[indx:]
	input = h.merkleizeImpl(input[:0], input, 0)
	h.buf = append(h.buf[:indx], input...)
}

// internalMerkleize is like Merkleize but does NOT interact with the layer
// stack. Used by Put* methods which are internal operations, not SSZ scopes.
func (h *Hasher) internalMerkleize(indx int) {
	h.fillRegionUpTo32(indx)
	if len(h.buf) == cap(h.buf) {
		h.buf = append(h.buf, zeroBytes[:32]...)
		h.buf = h.buf[:len(h.buf)-32]
	}
	input := h.buf[indx:]
	input = h.merkleizeImpl(input[:0], input, 0)
	h.buf = append(h.buf[:indx], input...)
}

// internalMerkleizeWithMixin is like MerkleizeWithMixin but does NOT interact
// with the layer stack.
func (h *Hasher) internalMerkleizeWithMixin(indx int, num, limit uint64) {
	h.fillRegionUpTo32(indx)
	input := h.buf[indx:]
	input, level, depth := h.merkleizeNode(input[:0], input, limit)
	h.buf = append(h.buf[:indx], input...)
	h.deferClimb(indx, level, depth, num)
}

// PutRootVector appends an array of 32-byte roots and merkleizes them. If
// maxCapacity is provided, the result includes a length mixin.
func (h *Hasher) PutRootVector(b [][]byte, maxCapacity ...uint64) error {
	if len(maxCapacity) > 0 && uint64(len(b)) > maxCapacity[0] {
		return sszutils.ErrListLengthFn(len(b), maxCapacity[0])
	}

	indx := len(h.buf)
	for _, i := range b {
		if len(i) != 32 {
			return fmt.Errorf("bad root")
		}
		h.buf = append(h.buf, i...)
	}

	if len(maxCapacity) == 0 {
		h.internalMerkleize(indx)
	} else {
		numItems := uint64(len(b))
		limit := sszutils.CalculateLimit(maxCapacity[0], numItems, 32)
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

	if len(maxCapacity) == 0 {
		h.internalMerkleize(indx)
	} else {
		numItems := uint64(len(b))
		limit := sszutils.CalculateLimit(maxCapacity[0], numItems, 8)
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
	h.internalMerkleizeWithMixin(indx, size, sszutils.CalculateBitlistLimit(maxSize))
}

// PutProgressiveBitlist appends an SSZ-encoded bitlist and merkleizes it
// using the progressive algorithm with a length mixin.
func (h *Hasher) PutProgressiveBitlist(bb []byte) {
	var size uint64
	// Use the progressive parse so the content keeps all-zero top chunks: the
	// chunk count defines the progressive tree shape. See ParseProgressiveBitlist.
	h.tmp, size = ParseProgressiveBitlist(h.tmp[:0], bb)
	bitlist := h.tmp
	h.tmp = h.tmp[:cap(h.tmp)]

	// merkleize the content with mix in length using progressive algorithm
	indx := len(h.buf)
	h.AppendBytes32(bitlist)
	h.fillRegionUpTo32(indx)
	input := h.buf[indx:]
	input = h.merkleizeProgressiveImpl(input[:0], input, 0)

	n := len(input)
	input = append(input, zeroBytes[:32]...)
	binary.LittleEndian.PutUint64(input[n:], size)
	h.setHashErr(h.hash(input[:32], input))
	h.buf = append(h.buf[:indx], input[:32]...)
}

// pushLayer grows the layer stack if needed and returns a pointer to the new
// top layer with collapsed/progressive cleared. The caller must set the
// remaining fields (bufIdx, incremental).
func (h *Hasher) pushLayer() *treeLayer {
	h.layerCount++
	if h.layerCount >= len(h.layers) {
		h.layers = append(h.layers, treeLayer{})
	}
	layer := &h.layers[h.layerCount]
	layer.collapsed = false
	layer.progressive = false
	layer.packed = false
	// Reset the deferred-batching state. In the normal flow this is already 0
	// (every incremental layer is flushed before it is popped), but clearing it
	// here keeps a reused slot clean even if a prior hash was abandoned mid-way
	// (e.g. an error returned before finalize, then Reset + pool reuse).
	layer.pendCount = 0
	layer.pendElemChunks = 0
	layer.pendStart = 0
	// Progressive root bookkeeping is read by scope-position helpers before
	// the first collapse initializes it, so a reused slot must not carry the
	// previous scope's values. counts/maxDepth stay lazily initialized:
	// everything reading them is gated on the collapsed flag.
	layer.progressiveCount = 0
	layer.progressiveLevel = 0
	return layer
}

// deferrableElemChunks reports whether a just-closed scope of scopeBytes
// bytes is eligible for deferred batched reduction, returning the complete
// subtree width the scope occupies once padded: a whole number of chunks in
// [2, incrementalBatchSize], rounded up to the next power of two. A scope
// with a non-power-of-two chunk count zero-pads to that width — the merkle
// root over zero-padded leaves is identical, because a zero subtree hashes
// to exactly the zero hash the per-level padding would use.
func deferrableElemChunks(scopeBytes int) (int, bool) {
	if scopeBytes < 64 || scopeBytes%32 != 0 {
		return 0, false
	}
	c := scopeBytes / 32
	if c > incrementalBatchSize {
		return 0, false
	}
	if c&(c-1) != 0 {
		c = 1 << bits.Len(uint(c))
	}
	return c, true
}

// flushPending reduces a layer's deferred child subtrees (pendCount subtrees of
// pendElemChunks chunks each, starting at pendStart) to pendCount roots,
// hashing one whole level across all subtrees per call. This realises the
// batching win: a few wide hash calls instead of one tiny merkleization per
// element. The roots replace the raw chunks in place; any bytes appended after
// the pending run (e.g. raw chunks of later siblings) are moved down to stay
// adjacent to the reduced roots.
//
// When allowAsync is set (only from Collapse: other callers depend on the
// run shrinking to exactly pendCount roots) and async hashing is enabled,
// the run is reduced in cap-sized background jobs instead, with any sub-cap
// remainder left pending for the next round.
func (h *Hasher) flushPending(layer *treeLayer, allowAsync bool) {
	elem := layer.pendElemChunks
	if allowAsync && layer.pendCount > 0 &&
		elem > 0 && elem <= lazyFlushChunks && elem&(elem-1) == 0 {
		if st := h.asyncShared(); st != nil && h.flushPendingAsync(st, layer) {
			return
		}
	}
	// The run is reduced and what follows it is moved here, so the holes of
	// queued entries are filled first.
	h.flushQueued()
	count := layer.pendCount
	start := layer.pendStart
	layer.pendCount = 0
	layer.pendElemChunks = 0
	layer.pendStart = 0
	if count == 0 {
		return
	}
	width := count * elem
	for width > count {
		half := (width / 2) * 32
		h.setHashErr(h.hash(h.buf[start:start+half], h.buf[start:start+width*32]))
		width /= 2
	}
	// Move anything that was appended after the pending run down so the buffer
	// stays contiguous after the run shrank to count roots.
	runEnd := start + count*elem*32
	rootsEnd := start + count*32
	if tail := len(h.buf) - runEnd; tail > 0 {
		copy(h.buf[rootsEnd:], h.buf[runEnd:])
		h.buf = h.buf[:rootsEnd+tail]
	} else {
		h.buf = h.buf[:rootsEnd]
	}
}

// deferSmall queues the reduction of a value of 33 to 128 bytes and appends
// the hole its root is written to.
func (h *Hasher) deferSmall(b []byte) {
	class := 0
	if len(b) > 64 {
		class = 1
	}
	q := &h.queued.small[class]
	if len(q.off) == cap(q.off) {
		// A queue grows in two steps and not entry by entry: to one
		// synchronous flush first, and with async hashing, where it holds
		// the entries of a whole run, to a run of eight-chunk elements.
		grown := smallFlushCount
		if cap(q.off) >= grown {
			grown = max(2*cap(q.off), lazyFlushChunks/8)
		}
		q.in = append(make([]byte, 0, grown*(64<<class)), q.in...)
		q.off = append(make([]int, 0, grown), q.off...)
	}
	q.in = append(q.in, b...)
	q.in = append(q.in, zeroBytes[:64<<class-len(b)]...)
	q.off = append(q.off, len(h.buf))
	h.buf = append(h.buf, zeroBytes[:32]...)
	h.queuedEnd = len(h.buf)

	// With async hashing the queue keeps growing with the pending run or
	// chunk run it belongs to, so the background job that reduces the run
	// takes the entries with it.
	if len(q.off) >= smallFlushCount && (len(q.off) > lazyFlushChunks || h.asyncShared() == nil) {
		h.flushQueued()
	}
}

// reduceSmall reduces n entries of size bytes each to their roots, which land
// at the front of in, one hash call per tree level.
func reduceSmall(fn HashFn, in []byte, n, size int) error {
	for w := size; w > 32; w /= 2 {
		if err := fn(in[:n*w/2], in[:n*w]); err != nil {
			return err
		}
	}

	return nil
}

// flushQueued reduces everything queued and writes the roots into their
// holes. The queues are empty before a failure is recorded, so recording it
// does not come back here.
func (h *Hasher) flushQueued() {
	if h.queuedEnd == 0 {
		return
	}
	err := h.queued.reduce(h.hash, h.zero)
	h.queued.fill(h.buf, 0)
	h.queued.reset()
	h.queuedEnd = 0
	if err != nil && h.hashErr == nil {
		h.hashErr = err
	}
}

// deferred is what a walk has put off: the reductions of small byte values,
// one queue per width, and the climbs of closed lists. Every entry left a
// one-chunk hole in the buffer for its root. The holes are filled before
// anything reads or moves the buffer region they lie in (drainJobsFor,
// drainJobs, flushPending), or by the background job that reduces that region
// (enqueue), which takes the entries with it.
//
// It reduces without a hasher, so a job's runner can: all it needs travels
// with it.
type deferred struct {
	small  [2]smallQueue
	climbs climbQueue
}

// reset empties the queues and keeps their memory.
func (d *deferred) reset() {
	for class := range d.small {
		d.small[class].in = d.small[class].in[:0]
		d.small[class].off = d.small[class].off[:0]
	}
	d.climbs.reset()
}

// reduce computes the root of every entry, left at the entry's place in its
// queue, and returns the first failure of the hash function.
func (d *deferred) reduce(fn HashFn, zero *zeroTable) error {
	var err error
	for class := range d.small {
		if q := &d.small[class]; len(q.off) > 0 {
			if e := reduceSmall(fn, q.in, len(q.off), 64<<class); err == nil {
				err = e
			}
		}
	}
	if len(d.climbs.off) > 0 {
		if e := d.climbs.reduce(fn, zero); err == nil {
			err = e
		}
	}
	return err
}

// fill writes the roots reduce left into their holes in buf, which begins at
// buffer offset base.
func (d *deferred) fill(buf []byte, base int) {
	for class := range d.small {
		q := &d.small[class]
		for i, off := range q.off {
			copy(buf[off-base:off-base+32], q.in[i*32:])
		}
	}
	for i, off := range d.climbs.off {
		copy(buf[off-base:off-base+32], d.climbs.node[i*32:])
	}
}

// holeRange returns the entries of off, which is ascending, whose holes begin
// in [start, end), and whether a hole reaches across either of the two ends.
func holeRange(off []int, start, end int) (lo, hi int, across bool) {
	lo = sort.SearchInts(off, start)
	hi = sort.SearchInts(off, end)
	return lo, hi, (lo > 0 && off[lo-1]+32 > start) || (hi > lo && off[hi-1]+32 > end)
}

// across reports whether the hole of an entry reaches across either end of
// buf[start:end]: such a hole belongs neither to the region nor to what
// surrounds it. Holes are whole chunks of the scope they sit in, so only a
// value put inside a packed scope does that.
func (d *deferred) across(start, end int) bool {
	for class := range d.small {
		if _, _, across := holeRange(d.small[class].off, start, end); across {
			return true
		}
	}
	_, _, across := holeRange(d.climbs.off, start, end)
	return across
}

// carry moves the entries whose holes lie in buf[start:end] to dst, whose
// queues are empty, and returns the end of the highest hole left. A queue
// that lies in the region as a whole, which is what a run of elements leaves,
// is swapped with the empty one of dst; only a queue that also holds entries
// outside the region is split by copying. No hole reaches across an end of
// the region.
func (d *deferred) carry(dst *deferred, start, end int) (left int) {
	for class := range d.small {
		q, c := &d.small[class], &dst.small[class]
		size := 64 << class
		switch lo, hi, _ := holeRange(q.off, start, end); {
		case hi == lo:
		case lo == 0 && hi == len(q.off):
			*q, *c = *c, *q
		default:
			c.in = append(c.in, q.in[lo*size:hi*size]...)
			c.off = append(c.off, q.off[lo:hi]...)
			q.in = append(q.in[:lo*size], q.in[hi*size:]...)
			q.off = append(q.off[:lo], q.off[hi:]...)
		}
		if n := len(q.off); n > 0 {
			left = max(left, q.off[n-1]+32)
		}
	}

	q, c := &d.climbs, &dst.climbs
	switch lo, hi, _ := holeRange(q.off, start, end); {
	case hi == lo:
	case lo == 0 && hi == len(q.off):
		*q, *c = *c, *q
	default:
		c.node = append(c.node, q.node[lo*32:hi*32]...)
		c.off = append(c.off, q.off[lo:hi]...)
		c.meta = append(c.meta, q.meta[lo:hi]...)
		q.node = append(q.node[:lo*32], q.node[hi*32:]...)
		q.off = append(q.off[:lo], q.off[hi:]...)
		q.meta = append(q.meta[:lo], q.meta[hi:]...)
	}
	if n := len(q.off); n > 0 {
		left = max(left, q.off[n-1]+32)
	}
	return left
}

// shift moves the holes at or behind from down by the given number of bytes,
// with the buffer bytes they lie in.
func (d *deferred) shift(from, by int) {
	for class := range d.small {
		off := d.small[class].off
		for i := sort.SearchInts(off, from); i < len(off); i++ {
			off[i] -= by
		}
	}
	off := d.climbs.off
	for i := sort.SearchInts(off, from); i < len(off); i++ {
		off[i] -= by
	}
}

// climbQueue holds the roots of closed lists that have not climbed yet. A
// list whose chunks are reduced to one node sits below the depth of its limit:
// the node still has to be hashed with a zero hash once per level up to that
// depth, and then with the list's length. Each of those hashes needs the one
// before, so a list alone makes them one pair at a time. The lists of a run of
// siblings, the transactions of a block for one, are queued instead and climb
// together, one hash call per level across all of them and one for the
// lengths.
//
// An entry leaves a hole in the buffer like a small reduction does, and the
// same rules fill it (see deferred).
type climbQueue struct {
	node []byte      // the node each climb starts from, 32 bytes per entry
	off  []int       // buffer offset of each entry's hole, ascending
	meta []climbMeta // where each climb starts and ends, and the length

	// Scratch of reduce: the pairs of one level, the nodes in the order they
	// join the climb, that order, and the entries a level selects.
	pairs, work []byte
	order, pick []int32
}

// climbMeta is one entry of a climbQueue: the node sits at level of a tree of
// depth, and num is the length mixed in above it.
type climbMeta struct {
	num          uint64
	level, depth uint8
}

// reset empties the queue and keeps its memory.
func (q *climbQueue) reset() {
	q.node = q.node[:0]
	q.off = q.off[:0]
	q.meta = q.meta[:0]
}

// reduce takes every queued node to the root of its list, left in node at the
// entry's place. The entries are ordered by the level they start at, so the
// ones climbing at a level are the first of that order; a level is one hash
// call over them, and the lengths are one more call over all entries.
func (q *climbQueue) reduce(fn HashFn, zero *zeroTable) error {
	n := len(q.off)
	if n == 1 {
		// A list on its own climbs in place, one pair per level, and needs
		// none of the arrays a batch is ordered in.
		if cap(q.pairs) < 64 {
			q.pairs = make([]byte, 64)
		}
		m := q.meta[0]
		pair := q.pairs[:64]
		copy(pair, q.node[:32])
		for level := m.level; level < m.depth; level++ {
			copy(pair[32:], zero.hashes[level][:])
			if err := fn(pair[:32], pair); err != nil {
				return err
			}
		}
		binary.LittleEndian.PutUint64(pair[32:], m.num)
		clear(pair[40:])
		if err := fn(pair[:32], pair); err != nil {
			return err
		}
		copy(q.node[:32], pair[:32])
		return nil
	}

	// Lists that sit at the depth of their limit, as every progressive list
	// does, only mix in their lengths. A queue of them alone is one hash call
	// over the nodes as they are queued and needs no order.
	climbs := false
	for i := range q.meta {
		if q.meta[i].level < q.meta[i].depth {
			climbs = true
			break
		}
	}
	if !climbs {
		if cap(q.pairs) < n*64 {
			q.pairs = make([]byte, max(n, smallFlushCount)*64)
		}
		pairs := q.pairs[:n*64]
		for i := range q.meta {
			pair := pairs[i*64 : i*64+64]
			copy(pair, q.node[i*32:i*32+32])
			binary.LittleEndian.PutUint64(pair[32:], q.meta[i].num)
			clear(pair[40:])
		}
		return fn(q.node[:n*32], pairs)
	}

	if cap(q.work) < n*32 {
		q.pairs = make([]byte, max(n, smallFlushCount)*64)
		q.work = make([]byte, max(n, smallFlushCount)*32)
		q.order = make([]int32, max(n, smallFlushCount))
		q.pick = make([]int32, max(n, smallFlushCount))
	}
	pairs, work := q.pairs[:n*64], q.work[:n*32]

	// Order the entries by starting level with a counting sort, and note
	// whether they all end at one depth, as the lists of one type do.
	var starts [zeroHashDepths + 1]int32
	low, high, uniform := uint8(zeroHashDepths), uint8(0), true
	for i := range q.meta {
		m := &q.meta[i]
		starts[min(int(m.level), zeroHashDepths)]++
		if m.level < m.depth {
			low = min(low, m.level)
			high = max(high, m.depth)
		}
		uniform = uniform && m.depth == q.meta[0].depth
	}
	joining := starts
	var next int32
	for level := range starts {
		starts[level], next = next, next+starts[level]
	}
	order := q.order[:n]
	for i := range q.meta {
		level := min(int(q.meta[i].level), zeroHashDepths)
		order[starts[level]] = int32(i)
		starts[level]++
	}
	for j, i := range order {
		copy(work[j*32:j*32+32], q.node[int(i)*32:])
	}

	// Entries that start below the lowest climb have nothing to climb; they
	// lead the order all the same.
	climbing := 0
	for level := 0; level < int(low) && level < len(joining); level++ {
		climbing += int(joining[level])
	}
	for level := low; level < high; level++ {
		climbing += int(joining[level])
		z := zero.hashes[level][:]
		if uniform {
			// Every entry that has joined is still below the common depth.
			for j := 0; j < climbing; j++ {
				copy(pairs[j*64:j*64+32], work[j*32:j*32+32])
				copy(pairs[j*64+32:j*64+64], z)
			}
			if err := fn(work[:climbing*32], pairs[:climbing*64]); err != nil {
				return err
			}
			continue
		}
		picked := 0
		for j := 0; j < climbing; j++ {
			if q.meta[order[j]].depth > level {
				copy(pairs[picked*64:picked*64+32], work[j*32:j*32+32])
				copy(pairs[picked*64+32:picked*64+64], z)
				q.pick[picked] = int32(j)
				picked++
			}
		}
		if picked == 0 {
			continue
		}
		if err := fn(pairs[:picked*32], pairs[:picked*64]); err != nil {
			return err
		}
		for t := 0; t < picked; t++ {
			j := int(q.pick[t])
			copy(work[j*32:j*32+32], pairs[t*32:t*32+32])
		}
	}

	// The lengths.
	for j, i := range order {
		pair := pairs[j*64 : j*64+64]
		copy(pair, work[j*32:j*32+32])
		binary.LittleEndian.PutUint64(pair[32:], q.meta[i].num)
		clear(pair[40:])
	}
	if err := fn(work, pairs); err != nil {
		return err
	}
	for j, i := range order {
		copy(q.node[int(i)*32:int(i)*32+32], work[j*32:j*32+32])
	}
	return nil
}

// deferClimb queues the climb and the length mixin of the list whose chunks
// are reduced to the node at buf[indx:indx+32], which sits at level of a tree
// of depth. The node's chunk becomes the hole of the list's root.
func (h *Hasher) deferClimb(indx int, level, depth uint8, num uint64) {
	q := &h.queued.climbs
	q.node = append(q.node, h.buf[indx:indx+32]...)
	q.off = append(q.off, indx)
	q.meta = append(q.meta, climbMeta{num: num, level: level, depth: depth})
	h.buf = h.buf[:indx+32]
	h.queuedEnd = indx + 32

	if len(q.off) >= smallFlushCount && (len(q.off) > lazyFlushChunks || h.asyncShared() == nil) {
		h.flushQueued()
	}
}

// StartTree opens a new SSZ object scope and returns the buffer index.
// TreeTypeBinary/Progressive: pushes an incremental layer (supports Collapse).
// TreeTypeNone: pushes a non-incremental layer (Collapse is a no-op on this scope).
func (h *Hasher) StartTree(treeType sszutils.TreeType) int {
	packed := treeType&sszutils.TreeTypePacked != 0
	treeType &^= sszutils.TreeTypePacked

	// An incremental child may be merkleized in place rather than deferred into
	// this parent (Merkleize defers it only while it is still untouched by any
	// collapse or deferral of its own), and a root reduced in place would land
	// after any deferred siblings and break the "pending chunks are a
	// contiguous tail run" invariant. Flush first. Uniform list/vector elements
	// all defer or none, so batching is unaffected; this only guards
	// interleaved API usage.
	if treeType != sszutils.TreeTypeNone && h.layerCount >= 0 {
		if top := &h.layers[h.layerCount]; top.pendCount > 0 {
			h.flushPending(top, false)
		}
	}

	idx := len(h.buf)
	layer := h.pushLayer()
	layer.bufIdx = idx
	layer.incremental = treeType != sszutils.TreeTypeNone
	layer.legacy = false
	layer.progressive = treeType == sszutils.TreeTypeProgressive
	layer.packed = packed
	return idx
}

// inPackedScope reports whether the innermost open scope packs basic values,
// in which case a Put* call appends the packed bytes instead of a chunk.
func (h *Hasher) inPackedScope() bool {
	return h.layerCount >= 0 && h.layers[h.layerCount].packed
}

// Index returns the current buffer position and pushes a non-incremental
// layer that is reduced in place when it closes and never deferred into the
// enclosing scope. This is how legacy/external code (fastssz-generated
// methods) opens scopes: after Merkleize the region holds the scope's root,
// so a caller may mix further chunks into it and reduce it again. Unlike
// StartTree, no pending flush is forced on the enclosing scope.
func (h *Hasher) Index() int {
	idx := len(h.buf)
	layer := h.pushLayer()
	layer.bufIdx = idx
	layer.incremental = false
	layer.legacy = true
	return idx
}

// CurrentIndex returns the current buffer position without pushing a layer.
func (h *Hasher) CurrentIndex() int {
	return len(h.buf)
}

// BufferSince returns the buffer contents from the given index (a value
// previously returned by StartTree) to the current position, draining any
// background reduction overlapping the region first. The returned slice is
// only valid until the next walker operation. Intended for stream observers
// reading a non-incremental scope's completed chunks: incremental scopes
// collapse and defer within their region, so their contents are not the
// plain chunk sequence this returns.
func (h *Hasher) BufferSince(indx int) []byte {
	h.drainJobsFor(indx)
	return h.buf[indx:]
}

// Collapse hints the hasher to collapse accumulated chunks in the current
// layer if the batch threshold is reached. This is a no-op for
// non-incremental layers or when no layer is active.
//
// The hint is optional and never changes a root, whatever the scope holds:
// a scope over its limit reduces at the depth its chunks need either way. The
// one shape it could move -- a scope opened progressive and reduced as binary,
// where the hint decides whether progressive groups or raw chunks are reduced
// -- is refused instead, through ErrScopeShapeMismatch.
func (h *Hasher) Collapse() {
	if h.layerCount < 0 {
		return
	}

	layer := &h.layers[h.layerCount]
	if !layer.incremental {
		return
	}

	ast := h.asyncShared()
	async := ast != nil

	if layer.pendCount > 0 {
		// With async hashing, Collapse is treated as a hint: the pending run
		// keeps accumulating until it is wide enough that its reduction is
		// worth a background job.
		if async && layer.pendCount*layer.pendElemChunks < lazyFlushChunks {
			return
		}
		h.flushPending(layer, async)
	}

	if layer.progressive {
		// With async hashing, group finalization is deferred so element-root
		// jobs complete in the background before the finalization drain.
		// The active region is bounded by asyncActiveChunks.
		if async && (len(h.buf)-h.activeSubtreeStart(layer))/32 < asyncActiveChunks {
			return
		}
		if layer.pendCount > 0 {
			// A sub-cap remainder from the capped async flush reduces
			// synchronously: finalization must only see completed roots.
			h.flushPending(layer, false)
		}
		h.maybeCollapseProgressive(layer)
	} else {
		if layer.pendCount > 0 {
			// Sub-cap remainder from the capped async flush; it accumulates
			// toward the next cap-sized job.
			return
		}
		if async {
			// Raw chunk runs (packed primitive lists and vectors) reduce as
			// cap-sized background jobs too. The synchronous batch collapse
			// stays out of the way: its shallower nodes would break the cap
			// alignment, and acting on the region would stall on the holes.
			h.precollapseCapRun(ast, layer)
			return
		}
		h.maybeCollapseBinary(layer)
	}
}

// getMatchingLayer returns a pointer to the top layer if its bufIdx matches
// indx, or nil otherwise. Does not modify the layer stack.
func (h *Hasher) getMatchingLayer(indx int) *treeLayer {
	if h.layerCount >= 0 && h.layers[h.layerCount].bufIdx == indx {
		return &h.layers[h.layerCount]
	}
	return nil
}

// popTopLayer decrements layerCount to discard the top layer.
func (h *Hasher) popTopLayer() {
	if h.layerCount >= 0 {
		h.layerCount--
	}
}

// maybeCollapseBinary collapses depth-0 chunks into higher depths when the
// batch threshold is reached. On first call (collapsed==false), initializes
// the per-depth tracking state from the buffer contents.
func (h *Hasher) maybeCollapseBinary(layer *treeLayer) {
	regionStart := h.binaryRegionStart(layer)
	totalChunks := (len(h.buf) - regionStart) / 32
	// Only depth-0 chunks count toward the batch trigger: batching bounds the
	// raw-chunk backlog, while completed deeper nodes are 32 bytes each and
	// collapsing them early would stall on their in-flight reductions.
	d0Chunks := totalChunks
	if layer.collapsed {
		for d := 1; d <= layer.maxDepth; d++ {
			d0Chunks -= int(layer.counts[d])
		}
	}
	if d0Chunks < incrementalBatchSize {
		return
	}

	// About to hash and shift regions that may contain async holes.
	h.drainJobsFor(regionStart)

	if !layer.collapsed {
		layer.collapsed = true
		layer.maxDepth = 0
		layer.counts = [maxTreeDepth]uint32{uint32(totalChunks)}
	} else {
		h.syncCollapseState(layer)
	}

	for d := 0; d < maxTreeDepth-1; d++ {
		if layer.counts[d] < incrementalBatchSize {
			break
		}

		count := int(layer.counts[d])
		batchCount := (count / incrementalBatchSize) * incrementalBatchSize
		batchBytes := batchCount * 32
		produced := batchCount / 2

		// Find start of depth-d group (after all higher-depth groups)
		dStart := h.binaryRegionStart(layer)
		for dd := layer.maxDepth; dd > d; dd-- {
			dStart += int(layer.counts[dd]) * 32
		}

		// Hash leftmost batchCount entries in-place
		h.setHashErr(h.hash(h.buf[dStart:dStart+batchBytes/2], h.buf[dStart:dStart+batchBytes]))

		// Shift tail (remainder of depth-d + all lower depths) left
		afterBatch := dStart + batchBytes
		afterProduced := dStart + produced*32
		tailLen := len(h.buf) - afterBatch
		if tailLen > 0 && afterProduced != afterBatch {
			copy(h.buf[afterProduced:], h.buf[afterBatch:afterBatch+tailLen])
		}
		h.buf = h.buf[:afterProduced+tailLen]

		layer.counts[d] -= uint32(batchCount)
		layer.counts[d+1] += uint32(produced)
		if d+1 > layer.maxDepth {
			layer.maxDepth = d + 1
		}
	}
}

// maybeCollapseProgressive finalizes complete progressive groups and falls
// back to binary collapse for any remainder. On first call (collapsed==false),
// clears stale state from a reused layer slot.
func (h *Hasher) maybeCollapseProgressive(layer *treeLayer) {
	// Group finalization reads and compacts the active region; any holes
	// from element-root jobs must be filled first.
	h.drainJobsFor(layer.bufIdx)

	// Sync collapse state so counts reflect all buffer data
	if layer.collapsed {
		h.syncCollapseState(layer)
	} else {
		// First progressive collapse — clear stale state from reused slot
		layer.counts = [maxTreeDepth]uint32{}
		layer.maxDepth = 0
		layer.progressiveCount = 0
		layer.progressiveLevel = 0

		// Compute d0 count from buffer
		regionStart := h.binaryRegionStart(layer)
		chunks := (len(h.buf) - regionStart) / 32
		if chunks > 0 {
			layer.counts[0] = uint32(chunks)
		}
	}

	// A group wider than one job buffer is never reduced as a single job:
	// the pre-collapse pass turns the trailing depth-0 run into cap-depth
	// nodes first, so consumption later needs only a handful of small
	// hashes. Below level 8 the groups themselves are narrower than the
	// cap, so nothing needs pre-collapsing there. When jobs were emitted,
	// consumption waits for a later round: it would move (or read) the node
	// holes while the reductions are still in flight.
	ast := h.asyncShared()
	if ast != nil && layer.progressiveLevel >= 8 && h.precollapseCapRun(ast, layer) {
		return
	}

	readPos := h.activeSubtreeStart(layer)
	writePos := readPos
	finalized := false

	// Step 1: finalize complete progressive groups
	for {
		// Compute leaf count from current counts
		var leafCount uint64
		for d := 0; d <= layer.maxDepth; d++ {
			leafCount += uint64(layer.counts[d]) << uint(d)
		}

		baseSize := progressiveBaseSize(layer.progressiveLevel)
		if leafCount < baseSize {
			break
		}
		finalized = true

		// Consume exactly baseSize leaves from buf[readPos:] left-to-right
		// (greedy from highest depth). Track consumed counts for collapseAllDepths.
		consumePos := readPos
		consumed := uint64(0)
		var consumedCounts [maxTreeDepth]uint32
		consumedMaxDepth := 0
		for d := layer.maxDepth; d >= 0; d-- {
			for layer.counts[d] > 0 && consumed+uint64(1<<uint(d)) <= baseSize {
				consumed += uint64(1 << uint(d))
				layer.counts[d]--
				consumedCounts[d]++
				if d > consumedMaxDepth {
					consumedMaxDepth = d
				}
				consumePos += 32
			}
			if consumed == baseSize {
				break
			}
		}

		if consumed == 0 {
			break // safety
		}

		// Merkleize the consumed entries to a single root. A cap-or-smaller
		// group of plain depth-0 leaves is a complete power-of-two subtree
		// whose reduction can run in the background; the group root slot at
		// writePos is only read by the final fold, which drains first.
		// Wider groups reach this point as pre-collapsed cap-depth nodes
		// and reduce synchronously in a few hashes.
		if ast != nil && consumedMaxDepth == 0 && consumed == baseSize &&
			baseSize >= asyncMinChunks && baseSize <= lazyFlushChunks {
			h.enqueueReduce(ast, readPos, int(baseSize), 1, writePos)
		} else {
			// collapseAllDepths works within buf[readPos:consumePos] only,
			// leaving the unconsumed tail untouched. Root lands at
			// buf[readPos].
			tmpLayer := treeLayer{
				bufIdx:    readPos,
				collapsed: consumedMaxDepth > 0,
				counts:    consumedCounts,
				maxDepth:  consumedMaxDepth,
			}
			h.collapseAllDepths(&tmpLayer, readPos, consumePos, baseSize)
			if writePos != readPos {
				copy(h.buf[writePos:writePos+32], h.buf[readPos:readPos+32])
			}
		}
		writePos += 32
		readPos = consumePos

		layer.progressiveCount++
		layer.progressiveLevel++

		// Update maxDepth (some depths may now be empty)
		for layer.maxDepth > 0 && layer.counts[layer.maxDepth] == 0 {
			layer.maxDepth--
		}
	}

	if !finalized {
		// No groups finalized — try binary collapse directly. With async
		// hashing the pre-collapse pass already bounds the depth-0 run, and
		// binary batching would break its cap alignment.
		if ast == nil {
			h.maybeCollapseBinary(layer)
		}
		return
	}

	if ast != nil {
		// Step 2, async variant: move the remainder down unchanged.
		// Pair-compaction would break the cap alignment the pre-collapse
		// pass relies on, and cap-sized runs reduce in the background
		// anyway.
		if writePos != readPos {
			copy(h.buf[writePos:], h.buf[readPos:])
			h.buf = h.buf[:len(h.buf)-(readPos-writePos)]
		}
		layer.collapsed = true
		return
	}

	// Step 2: compact remainder from readPos to writePos with depth-aware hash-copy
	// Remainder is buf[readPos:len(h.buf)] with layout [high-depth...low-depth]
	var newCounts [maxTreeDepth]uint32
	newMaxDepth := 0

	for d := layer.maxDepth; d >= 0; d-- {
		n := int(layer.counts[d])
		if n == 0 {
			continue
		}

		pairs := n / 2
		odd := n % 2

		if pairs > 0 {
			h.setHashErr(h.hash(h.buf[writePos:writePos+pairs*32], h.buf[readPos:readPos+pairs*2*32]))
			writePos += pairs * 32
			readPos += pairs * 2 * 32
			newCounts[d+1] += uint32(pairs)
			if d+1 > newMaxDepth {
				newMaxDepth = d + 1
			}
		}

		if odd == 1 {
			copy(h.buf[writePos:writePos+32], h.buf[readPos:readPos+32])
			writePos += 32
			readPos += 32
			newCounts[d] = 1
			if d > newMaxDepth {
				newMaxDepth = d
			}
		}
	}

	// Carry any partial-chunk tail: the counts only cover complete chunks, so
	// unaligned bytes sit past the counted region and would be dropped by the
	// truncation below (the binary collapse preserves its tail the same way).
	if tailLen := len(h.buf) - readPos; tailLen > 0 {
		copy(h.buf[writePos:writePos+tailLen], h.buf[readPos:])
		writePos += tailLen
	}

	h.buf = h.buf[:writePos]
	layer.counts = newCounts
	layer.maxDepth = newMaxDepth
	layer.collapsed = true // compacted data has mixed depths

	// Step 3: binary collapse on the compacted remainder
	h.maybeCollapseBinary(layer)
}

// progressiveBaseSize returns the leaf count for a progressive level:
// 1, 4, 16, 64, 256, 1024, ... (1 << level*2).
func progressiveBaseSize(level int) uint64 {
	return 1 << (uint(level) * 2)
}

// activeSubtreeStart returns the buffer offset where the active binary
// subtree begins, after any completed progressive roots.
func (h *Hasher) activeSubtreeStart(layer *treeLayer) int {
	return layer.bufIdx + layer.progressiveCount*32
}

// binaryRegionStart returns the buffer offset where the binary collapse
// region begins for the given layer.
func (h *Hasher) binaryRegionStart(layer *treeLayer) int {
	if layer.progressive {
		return h.activeSubtreeStart(layer)
	}
	return layer.bufIdx
}

// syncCollapseState updates counts[0] to account for any new chunks appended
// since the last collapse.
func (h *Hasher) syncCollapseState(layer *treeLayer) {
	h.syncCollapseStateWithEnd(layer, len(h.buf))
}

// syncCollapseStateWithEnd updates counts[0] to account for new chunks
// appended up to bufEnd.
func (h *Hasher) syncCollapseStateWithEnd(layer *treeLayer, bufEnd int) {
	totalChunks := (bufEnd - h.binaryRegionStart(layer)) / 32
	var accounted int
	for d := 0; d <= layer.maxDepth; d++ {
		accounted += int(layer.counts[d])
	}
	if diff := totalChunks - accounted; diff > 0 {
		layer.counts[0] += uint32(diff)
	}
}

// collapseAllDepths reduces all tracked depth levels within buf[indx:bufEnd]
// to a single root. If limit > 0, the root is expanded to the target tree
// depth using zero hashes.
func (h *Hasher) collapseAllDepths(layer *treeLayer, indx, bufEnd int, limit uint64) {
	h.collapseToNode(layer, indx, bufEnd, limit, true)
}

// collapseToNode is collapseAllDepths with the expansion to the limit's depth
// left to the caller when climb is unset: it returns the depth the root sits
// at and the depth of the limit, for the climb to be queued.
func (h *Hasher) collapseToNode(layer *treeLayer, indx, bufEnd int, limit uint64, climb bool) (level, depth uint8) {
	// Ensure spare capacity for zero-hash padding and depth expansion.
	// The loop below may write a 32-byte zero hash at buf[bufEnd] for odd
	// counts, and the limit expansion needs a 64-byte workspace.
	if needed := bufEnd + 64; needed > cap(h.buf) {
		newBuf := make([]byte, len(h.buf), needed)
		copy(newBuf, h.buf)
		h.buf = newBuf
	}

	h.syncCollapseStateWithEnd(layer, bufEnd)

	// The nodes are read back from bufEnd, which for a scope closed out of
	// order can reach below indx, so a hole of a small reduction there is
	// filled first.
	if h.queuedEnd > 0 {
		from := bufEnd
		for d := 0; d <= layer.maxDepth; d++ {
			from -= int(layer.counts[d]) * 32
		}
		if from < h.queuedEnd {
			h.flushQueued()
		}
	}

	// A limit below the chunks the scope holds is what merkleizeImpl reports
	// for a scope that was never collapsed. A node tracked at depth d stands
	// for 1<<d of those chunks, so the figure is the same one either path
	// reduces, and a hint that collapses a scope cannot change whether the
	// walk is refused.
	if limit > 0 {
		var chunks uint64
		for d := 0; d <= layer.maxDepth; d++ {
			chunks += uint64(layer.counts[d]) << uint(d)
		}
		if chunks > limit {
			h.setHashErr(sszutils.ErrChunkLimitFn(chunks, limit))
		}
	}

	for {
		lowestDepth := -1
		for d := 0; d <= layer.maxDepth; d++ {
			if layer.counts[d] > 0 {
				lowestDepth = d
				break
			}
		}
		if lowestDepth < 0 {
			break
		}

		count := int(layer.counts[lowestDepth])

		if count == 1 {
			done := true
			for d := lowestDepth + 1; d <= layer.maxDepth; d++ {
				if layer.counts[d] > 0 {
					done = false
					break
				}
			}
			if done {
				break
			}
		}

		if count%2 == 1 {
			// Need space for zero hash pad. Use the buffer at bufEnd
			// (which is within our working region or just past it).
			copy(h.buf[bufEnd:bufEnd+32], h.zero.hashes[lowestDepth][:])
			count++
			bufEnd += 32
		}

		chunkBytes := count * 32
		batchStart := bufEnd - chunkBytes
		h.setHashErr(h.hash(h.buf[batchStart:batchStart+chunkBytes/2], h.buf[batchStart:batchStart+chunkBytes]))
		bufEnd = batchStart + chunkBytes/2

		layer.counts[lowestDepth] = 0
		layer.counts[lowestDepth+1] += uint32(count / 2)
		if lowestDepth+1 > layer.maxDepth {
			layer.maxDepth = lowestDepth + 1
		}
	}

	// Expand to target depth if a limit is specified
	if limit > 0 {
		targetDepth := h.getDepth(limit)
		currentDepth := uint8(0)
		for d := 0; d <= layer.maxDepth; d++ {
			if layer.counts[d] == 1 {
				currentDepth = uint8(d)
				break
			}
		}
		level, depth = currentDepth, max(currentDepth, targetDepth)
		// Expand using 64-byte workspace at bufEnd (safe — caller ensures space)
		pos := bufEnd - 32
		zero := &h.zero.hashes

		for climb && currentDepth < targetDepth {
			copy(h.buf[pos+32:pos+64], zero[currentDepth][:])
			h.setHashErr(h.hash(h.buf[pos:pos+32], h.buf[pos:pos+64]))
			currentDepth++
		}
		bufEnd = pos + 32
	}

	// Move final root to indx (within the working region, no tail corruption)
	if bufEnd-32 != indx {
		copy(h.buf[indx:indx+32], h.buf[bufEnd-32:bufEnd])
	}
	// Don't truncate h.buf — caller manages buffer length
	return level, depth
}

// collapseProgressiveLayer finalizes all progressive groups and the partial
// remainder, then folds the resulting roots right-to-left into a single root
// at buf[indx].
func (h *Hasher) collapseProgressiveLayer(layer *treeLayer, indx int) {
	// 1. Finalize all complete progressive groups and compact remainder.
	h.maybeCollapseProgressive(layer)
	if h.jobCount > 0 {
		// The round emitted pre-collapse jobs and skipped consumption (or
		// left group reductions in flight); with the results drained,
		// consumption can complete.
		h.drainJobs()
		h.maybeCollapseProgressive(layer)
	}

	// 2. Handle the partial remainder (the last unfilled group). The
	// consumption rounds above may have emitted pre-collapse jobs over the
	// remainder; their holes must be filled before the region is read.
	h.drainJobs()
	subtreeStart := h.activeSubtreeStart(layer)
	activeChunks := (len(h.buf) - subtreeStart) / 32

	if activeChunks > 0 {
		baseSize := progressiveBaseSize(layer.progressiveLevel)

		// Sync collapse state: maybeCollapseProgressive above always sets
		// collapsed=true when there are active chunks (level 0 has baseSize=1,
		// so any chunk triggers finalization and the Step 2 compact).
		h.syncCollapseState(layer)
		h.collapseAllDepths(layer, subtreeStart, len(h.buf), baseSize)
		h.buf = h.buf[:subtreeStart+32]
		layer.progressiveCount++
	}

	// 3. Fold progressive roots right-to-left. The fold reads the group-root
	// region, so any background group reductions must land first.
	h.drainJobs()

	nRoots := layer.progressiveCount
	if nRoots == 0 {
		h.buf = h.buf[:indx]
		h.buf = append(h.buf, zeroBytes[:32]...)
		return
	}

	// accumulator starts as zero_node(0)
	copy(h.tmp[32:64], h.zero.hashes[0][:])
	for i := nRoots - 1; i >= 0; i-- {
		rootPos := indx + i*32
		copy(h.tmp[:32], h.buf[rootPos:rootPos+32])
		h.setHashErr(h.hash(h.tmp[:32], h.tmp[:64]))
		copy(h.tmp[32:64], h.tmp[:32])
	}

	h.buf = h.buf[:indx]
	h.buf = append(h.buf, h.tmp[:32]...)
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
// and replaces that region with the 32-byte root. Pops the matching layer
// if one exists.
func (h *Hasher) Merkleize(indx int) {
	indx = h.clampMerkleizeIndex(indx)
	// The scope is reduced as whole chunks, and a scope of packed values ends
	// on a partial one; padding it first keeps the scope eligible for the
	// batched reduction below, which counts whole chunks.
	h.fillRegionUpTo32(indx)
	layer := h.getMatchingLayer(indx)

	if layer != nil {
		if layer.progressive {
			h.setHashErr(sszutils.ErrScopeShapeMismatch)
		}
		// Defer a container scope into its incremental parent so it batches with
		// its siblings (single getMatchingLayer keeps the hot path cheap for the
		// many small containers in a block). A scope holds plain chunks — and is
		// therefore deferrable — when it is non-incremental, or incremental but
		// still untouched by any collapse or deferral of its own. A scope opened
		// through Index is reduced in place instead: its caller may read or
		// reduce the region again.
		deferrable := !layer.legacy && (!layer.incremental ||
			(!layer.progressive && !layer.collapsed && layer.pendCount == 0))
		if deferrable && h.layerCount >= 1 {
			parent := &h.layers[h.layerCount-1]
			if parent.incremental {
				if c, ok := deferrableElemChunks(len(h.buf) - indx); ok {
					// Pad a non-power-of-two scope up to its complete subtree
					// width so the run stays uniform (elements share one
					// type, so they all pad identically).
					if pad := indx + c*32 - len(h.buf); pad > 0 {
						h.buf = sszutils.AppendZeroPadding(h.buf, pad)
					}
					// The pending run must stay one contiguous region of uniform
					// subtrees. If this scope does not extend the current run
					// (different chunk count, or raw chunks were appended in
					// between), flush the old run first — that shifts this
					// scope's chunks down, so adjust indx accordingly.
					if parent.pendCount > 0 &&
						(parent.pendElemChunks != c || parent.pendStart+parent.pendCount*c*32 != indx) {
						shift := parent.pendCount * (parent.pendElemChunks - 1) * 32
						h.flushPending(parent, false)
						indx -= shift
					}
					if parent.pendCount == 0 {
						parent.pendStart = indx
					}
					parent.pendElemChunks = c
					parent.pendCount++
					h.popTopLayer()
					// Legacy callers never send Collapse hints, so the run is
					// bounded here: once it reaches the job cap it flushes —
					// in the background when async hashing is on, otherwise as
					// one wide synchronous pass. Collapse-driven engines flush
					// before this ever fires in synchronous mode.
					if parent.pendCount*c >= lazyFlushChunks {
						h.flushPending(parent, true)
					}
					return
				}
			}
		}

		if layer.pendCount > 0 {
			h.flushPending(layer, false)
		}
		h.drainJobsFor(indx)

		if layer.collapsed {
			// The collapse counts whole chunks; a partial chunk of packed
			// values at the end of the scope is padded first so it is reduced
			// like the non-collapsed path and the mixin variants do.
			h.fillRegionUpTo32(indx)
			h.collapseAllDepths(layer, indx, len(h.buf), 0)
			h.buf = h.buf[:indx+32]
			h.popTopLayer()
			return
		}
		h.popTopLayer()
	}
	h.drainJobsFor(indx)

	// merkleizeImpl treats the region as whole 32-byte chunks (a single chunk
	// is returned via input[:32]), so the region must be zero-padded to a chunk
	// boundary first — otherwise a sub-32-byte region reads into the buffer's
	// uninitialized spare capacity.
	h.fillRegionUpTo32(indx)

	input := h.buf[indx:]

	if debug {
		logfn("merkleize: %x ", input)
	}

	input = h.merkleizeImpl(input[:0], input, 0)
	h.buf = append(h.buf[:indx], input...)

	if debug {
		logfn("-> %x\n", input)
	}
}

// MerkleizeWithMixin computes the binary merkle root from indx with the given
// limit, then mixes in num as the list length. Pops the matching layer if one
// exists. A scope holding more chunks than the limit allows is reduced at the
// depth its chunks need, so every chunk reaches the root: both engines reject
// an over-capacity value before this point, so the surplus can only come from
// a hash method leaving more than one leaf per value.
func (h *Hasher) MerkleizeWithMixin(indx int, num, limit uint64) {
	indx = h.clampMerkleizeIndex(indx)
	h.fillRegionUpTo32(indx)

	layer := h.getMatchingLayer(indx)

	if layer != nil {
		if layer.progressive {
			h.setHashErr(sszutils.ErrScopeShapeMismatch)
		}
		if layer.pendCount > 0 {
			h.flushPending(layer, false)
		}
	}
	h.drainJobsFor(indx)

	// The scope is reduced to the root of its chunks here. The climb from
	// there to the depth of the limit and the length mixin are queued, so
	// sibling lists make them together.
	var level, depth uint8
	if layer != nil && layer.collapsed {
		level, depth = h.collapseToNode(layer, indx, len(h.buf), limit, false)
		h.buf = h.buf[:indx+32]
		h.popTopLayer()
	} else {
		if layer != nil {
			h.popTopLayer()
		}
		// Standard merkleize
		input := h.buf[indx:]
		input, level, depth = h.merkleizeNode(input[:0], input, limit)
		h.buf = append(h.buf[:indx], input...)
	}

	if debug {
		logfn("merkleize-mixin: %x (%d, %d) at level %d of %d\n", h.buf[indx:indx+32], num, limit, level, depth)
	}
	h.deferClimb(indx, level, depth, num)
}

// MerkleizeProgressive computes the progressive merkle root of the buffer
// from indx onwards. If incremental progressive data was accumulated via
// Collapse, it is finalized; otherwise the standard recursive algorithm is
// used.
func (h *Hasher) MerkleizeProgressive(indx int) {
	indx = h.clampMerkleizeIndex(indx)
	layer := h.getMatchingLayer(indx)

	if layer != nil {
		if !layer.progressive && layer.incremental {
			h.setHashErr(sszutils.ErrScopeShapeMismatch)
		}
		if layer.pendCount > 0 {
			h.flushPending(layer, false)
		}
	}
	h.drainJobsFor(indx)

	if layer != nil && layer.progressive {
		// Pad an unaligned partial chunk before collapsing, like the mixin
		// variants do; the collapse floor-counts complete chunks and would
		// silently drop the tail otherwise.
		h.fillRegionUpTo32(indx)
		h.collapseProgressiveLayer(layer, indx)
		h.popTopLayer()
		return
	}
	if layer != nil {
		h.popTopLayer()
	}

	// Standard path (no incremental progressive data)
	h.fillRegionUpTo32(indx)
	h.buf = append(h.buf, zeroBytes...)
	h.buf = h.buf[:len(h.buf)-len(zeroBytes)]
	input := h.buf[indx:]

	if debug {
		logfn("merkleize-progressive: %x ", input)
	}

	input = h.merkleizeProgressiveImpl(input[:0], input, 0)
	h.buf = append(h.buf[:indx], input...)

	if debug {
		logfn("-> %x\n", input)
	}
}

// MerkleizeProgressiveWithMixin computes the progressive merkle root from
// indx and mixes in num as the list length.
func (h *Hasher) MerkleizeProgressiveWithMixin(indx int, num uint64) {
	indx = h.clampMerkleizeIndex(indx)
	layer := h.getMatchingLayer(indx)

	if layer != nil {
		if !layer.progressive && layer.incremental {
			h.setHashErr(sszutils.ErrScopeShapeMismatch)
		}
		if layer.pendCount > 0 {
			h.flushPending(layer, false)
		}
	}
	h.drainJobsFor(indx)

	if layer != nil && layer.progressive && layer.progressiveCount > 0 {
		h.fillRegionUpTo32(indx)
		h.collapseProgressiveLayer(layer, indx)
		h.popTopLayer()
	} else {
		if layer != nil {
			h.popTopLayer()
		}
		h.fillRegionUpTo32(indx)
		input := h.buf[indx:]
		input = h.merkleizeProgressiveImpl(input[:0], input, 0)
		h.buf = append(h.buf[:indx], input...)
	}

	// Now buf[indx:indx+32] has the progressive root. The length mixin is
	// queued with the ones of sibling lists (same as MerkleizeWithMixin); a
	// progressive list has no limit to climb to.
	if debug {
		logfn("merkleize-progressive-mixin: %x (%d)\n", h.buf[indx:indx+32], num)
	}
	h.buf = h.buf[:indx+32]
	h.deferClimb(indx, 0, 0, num)
}

// MerkleizeProgressiveWithActiveFields computes the progressive merkle root
// from indx and mixes in the active fields bitvector.
func (h *Hasher) MerkleizeProgressiveWithActiveFields(indx int, activeFields []byte) {
	indx = h.clampMerkleizeIndex(indx)
	layer := h.getMatchingLayer(indx)

	if layer != nil {
		if !layer.progressive && layer.incremental {
			h.setHashErr(sszutils.ErrScopeShapeMismatch)
		}
		if layer.pendCount > 0 {
			h.flushPending(layer, false)
		}
	}
	h.drainJobsFor(indx)

	if layer != nil && layer.progressive && layer.progressiveCount > 0 {
		h.fillRegionUpTo32(indx)
		h.collapseProgressiveLayer(layer, indx)
		h.popTopLayer()
	} else {
		if layer != nil {
			h.popTopLayer()
		}
		h.fillRegionUpTo32(indx)
		input := h.buf[indx:]
		if debug {
			logfn("merkleize-progressive-active-fields: %x ", input)
		}
		input = h.merkleizeProgressiveImpl(input[:0], input, 0)
		h.buf = append(h.buf[:indx], input...)
	}

	// Now buf[indx:indx+32] has the progressive root.
	input := h.buf[indx : indx+32]

	if debug {
		logfn("-> %x (%x)", input, activeFields)
	}

	// Mixin with the active fields bitvector. Up to 256 bits fit a single
	// chunk; a larger bitvector is merkleized to its root first so the mixin
	// input is always exactly 64 bytes (hashing an oversized block in one call
	// is backend-dependent and would yield different roots per hash backend).
	if len(activeFields) > 32 {
		afIdx := len(h.buf)
		h.buf = append(h.buf, activeFields...)
		if rest := len(activeFields) % 32; rest != 0 {
			h.buf = append(h.buf, zeroBytes[:32-rest]...)
		}
		afChunks := h.buf[afIdx:]
		afChunks = h.merkleizeImpl(afChunks[:0], afChunks, 0)
		h.buf = append(h.buf[:afIdx], afChunks...)
		input = h.buf[indx : indx+32]
		input = append(input, h.buf[afIdx:afIdx+32]...)
	} else {
		input = append(input, activeFields...)
		// Right-pad the active-fields chunk to a full 32 bytes so the mixin
		// input is exactly 64 bytes. An empty (or short) bitvector otherwise
		// leaves the hash reading uninitialized bytes past the input.
		if len(activeFields) < 32 {
			input = append(input, zeroBytes[:32-len(activeFields)]...)
		}
	}

	// input is of the form [<progressive_root><active_fields_root>] of 64 bytes
	h.setHashErr(h.hash(input[:32], input))
	h.buf = append(h.buf[:indx], input[:32]...)

	if debug {
		logfn("-> %x\n", input[:32])
	}
}

// getDepth returns the tree depth needed to hold d leaves
// (ceil(log2(nextPow2(d)))).
func (h *Hasher) getDepth(d uint64) uint8 {
	if d <= 1 {
		return 0
	}
	i := sszutils.NextPowerOfTwo(d)
	if i == 0 {
		// d exceeds 2^63, so the next power of two (2^64) does not fit in uint64
		// and NextPowerOfTwo wraps to 0. The deepest representable tree is 64.
		return 64
	}
	return 64 - uint8(bits.LeadingZeros64(i)) - 1
}

// merkleizeImpl performs standard binary merkleization of input into dst. If
// limit > 0, the tree is padded with zero hashes to that depth.
func (h *Hasher) merkleizeImpl(dst, input []byte, limit uint64) []byte {
	node, level, depth := h.merkleizeNode(dst, input, limit)

	// The climb: the one node is hashed with the zero hash of every level it
	// still has below the depth of the limit.
	zero := &h.zero.hashes
	for ; level < depth; level++ {
		n := len(node)
		node = append(node, zero[level][:]...)
		h.setHashErr(h.hash(node[n-32:n], node[n-32:]))
		node = node[:n]
	}
	return node
}

// merkleizeNode reduces the chunks of input to their one node, appended to
// dst, and stops there: it returns the level that node sits at and the depth
// of the tree limit describes, with the climb between the two left to the
// caller. The levels are equal when the chunks fill the tree.
func (h *Hasher) merkleizeNode(dst, input []byte, limit uint64) (node []byte, level, depth uint8) {
	// count is the number of 32 byte chunks from the input, after right-padding
	// with zeroes to the next multiple of 32 bytes when the input is not aligned
	// to a multiple of 32 bytes.
	count := uint64((len(input) + 31) / 32)
	if limit == 0 {
		// No limit: the tree is exactly as deep as the chunks require. This is
		// how an unbounded list asks to be merkleized.
		limit = count
	}

	// A limit below the chunk count describes a value that overflows its own
	// type, so no depth holds it and no root is the right one. The tree then
	// takes the depth the chunks need: every chunk reaches the root, so two
	// values that differ cannot share one, where dropping the surplus would
	// give them the same root. It is also what the collapsed reduction does
	// with the same input, so a Collapse hint cannot move the result. Both
	// engines reject an over-capacity list before reaching this point, so the
	// surplus comes from a hash method leaving more than one leaf per value;
	// that is the method's contract to keep, not checked here.
	if count > limit {
		h.setHashErr(sszutils.ErrChunkLimitFn(count, limit))
		limit = count
	}

	if limit == 0 {
		return append(dst, zeroBytes[:32]...), 0, 0
	}
	if limit == 1 {
		if count >= 1 {
			return append(dst, input[:32]...), 0, 0
		}
		return append(dst, zeroBytes[:32]...), 0, 0
	}

	depth = h.getDepth(limit)
	if len(input) == 0 {
		return append(dst, h.zero.hashes[depth][:]...), depth, depth
	}

	// The table is read through a local: the hash call in the loop would
	// otherwise have the hasher's field loaded again on every level.
	zero := &h.zero.hashes

	for ; level < depth; level++ {
		layerLen := len(input) / 32
		if layerLen == 1 {
			// One node left below the depth: the rest is the climb.
			break
		}
		oddNodeLength := layerLen%2 == 1

		if oddNodeLength {
			// is odd length
			input = append(input, zero[level][:]...)
			layerLen++
		}

		outputLen := (layerLen / 2) * 32

		h.setHashErr(h.hash(input[:outputLen], input))
		input = input[:outputLen]
	}

	// A tree of this depth reduces to one chunk unless the input overflowed the
	// limit, in which case the surplus is what is left over and dropped here.
	return append(dst, input[:32]...), level, depth
}

// merkleizeProgressiveImpl performs recursive progressive merkleization
// (subtree_fill_progressive). It splits chunks into exponentially growing
// groups, binary-merkleizes each, and hashes the results together.
func (h *Hasher) merkleizeProgressiveImpl(dst, chunks []byte, depth uint8) []byte {
	count := uint64((len(chunks) + 31) / 32)

	if count == 0 {
		// zero_node(0): exactly one 32-byte zero chunk (zeroBytes is a shared
		// 1KB scratch slice, so it must be sliced down).
		return append(dst, zeroBytes[:32]...)
	}

	// This implements subtree_fill_progressive from remerkleable
	// def subtree_fill_progressive(nodes: PyList[Node], depth=0) -> Node:
	//     if len(nodes) == 0:
	//         return zero_node(0)
	//     base_size = 1 << depth
	//     return PairNode(
	//         subtree_fill_to_contents(nodes[:base_size], depth),
	//         subtree_fill_progressive(nodes[base_size:], depth + 2),
	//     )

	// Calculate base_size = 1 << depth (1, 4, 16, 64, 256...)
	baseSize := uint64(1) << depth

	// Split chunks: first baseSize chunks go to LEFT (binary), rest go to RIGHT (progressive)
	splitBytes := baseSize * 32
	splitPoint := len(chunks)
	if splitBytes < uint64(splitPoint) {
		splitPoint = int(splitBytes)
	}

	// Left child: subtree_fill_to_contents(nodes[:base_size], depth) - binary merkleization
	leftChunks := chunks[:splitPoint]

	// Ensure leftChunks are properly padded to 32-byte boundaries
	if len(leftChunks) > 0 && len(leftChunks)%32 != 0 {
		padNeeded := 32 - (len(leftChunks) % 32)
		leftChunks = append(leftChunks, zeroBytes[:padNeeded]...)
	}

	leftRoot := h.merkleizeImpl(leftChunks[:0], leftChunks, baseSize)

	// Right child: subtree_fill_progressive(nodes[base_size:], depth + 2) - recursive progressive
	rightChunks := chunks[splitPoint:]
	var rightRoot []byte
	if len(rightChunks) == 0 {
		rightRoot = h.zero.hashes[0][:]
	} else {
		// Ensure rightChunks are properly padded to 32-byte boundaries
		if len(rightChunks)%32 != 0 {
			padNeeded := 32 - (len(rightChunks) % 32)
			rightChunks = append(rightChunks, zeroBytes[:padNeeded]...)
		}

		rightRoot = h.merkleizeProgressiveImpl(rightChunks[:0], rightChunks, depth+2)
	}

	if len(h.tmp) < 64 {
		if len(h.tmp) < 32 {
			padNeeded := 32 - len(h.tmp)
			h.tmp = append(h.tmp, zeroBytes[:padNeeded]...)
		}
		padNeeded := 64 - len(h.tmp)
		h.tmp = append(h.tmp, zeroBytes[:padNeeded]...)
	}

	// PairNode(left, right) - hash(left, right)
	copy(h.tmp[:32], leftRoot)
	copy(h.tmp[32:], rightRoot)
	h.setHashErr(h.hash(h.tmp[:32], h.tmp[0:64]))

	return append(dst, h.tmp[:32]...)
}

// Hash returns the last 32 bytes of the buffer, flushing pending deferred
// chunks first so the tail holds the latest merkleize result. Outstanding
// background reductions are awaited only when their hole can overlap the
// tail; holes below it are left to fill in the background. The returned
// slice is only valid until the next hasher operation.
//
// The flush performs the scope's reduction, so the backend can refuse it here
// and at no earlier call: the tail is a root only while HashErr, read after
// Hash, is nil.
func (h *Hasher) Hash() []byte {
	if h.layerCount >= 0 {
		layer := &h.layers[h.layerCount]
		if layer.pendCount > 0 {
			h.flushPending(layer, false)
		}
	}

	start := 0
	if len(h.buf) > 32 {
		start = len(h.buf) - 32
	}
	h.drainJobsFor(start)
	return h.buf[start:]
}

// HashRoot returns the final 32-byte hash root, or an error if a hash
// function failed, scopes are still open, or the buffer is not exactly 32
// bytes. Outstanding background reductions are drained first so no unfilled
// hole can be exposed and a failure inside one is seen here — with async
// hashing, a buffer of the right length is not otherwise evidence of a
// finished computation.
func (h *Hasher) HashRoot() (res [32]byte, err error) {
	h.drainJobs()
	if h.hashErr != nil {
		err = h.hashErr
		return
	}
	if h.layerCount >= 0 {
		err = fmt.Errorf("unfinished hashing scopes")
		return
	}
	if len(h.buf) != 32 {
		err = fmt.Errorf("expected 32 byte size")
		return
	}
	copy(res[:], h.buf)
	return
}

// HashErr reports the first error a hash function returned for this hasher, or
// nil. A failed hash leaves the bytes it would have written untouched, so a
// caller reading the buffer -- through Hash, or by caching a scope root -- takes
// a value that was never produced. HashRoot reports the same error, but a walk
// that ends without asking for the root has nothing else to consult. The
// report covers everything put so far: queued entries are hashed first, and
// the jobs that took runs and queued entries along are awaited.
func (h *Hasher) HashErr() error {
	h.drainJobs()
	return h.hashErr
}
