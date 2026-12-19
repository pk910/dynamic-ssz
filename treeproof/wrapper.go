// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
//
// This file contains code derived from https://github.com/ferranbt/fastssz/blob/v1.0.0/wrapper.go
// Copyright (c) 2020 Ferran Borreguero
// Licensed under the MIT License
// The code has been modified for dynamic-ssz proof generation needs.

package treeproof

import (
	"fmt"
	"sort"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
)

var _ sszutils.HashWalker = (*Wrapper)(nil)

// Wrapper implements the sszutils.HashWalker interface to construct a complete
// Merkle tree instead of computing a single hash. This allows generating proofs
// for any field within an SSZ structure by building the tree during the same
// traversal that would normally produce only the hash tree root.
//
// It lays its bytes out exactly as hasher.Hasher does, in one buffer, and cuts
// them into leaves only when a region is reduced. Chunks are counted from the
// start of the region being reduced, which is how the SSZ spec defines them,
// so both walkers build the same tree from any call sequence -- including one
// a delegate leaves on a partial chunk.
//
// Usage:
//
//	w := treeproof.NewWrapper()
//	// Use w as a HashWalker (e.g., via DynSsz.HashTreeRootWith or generated code)
//	myStruct.HashTreeRootWithDyn(specs, w)
//	tree := w.Node()
//	proof, _ := tree.Prove(generalizedIndex)
type Wrapper struct {
	// buf holds the same bytes hasher.Hasher would hold at the same point.
	buf []byte
	// nodes records the subtree roots that live in buf, ascending by offset:
	// the root of nodes[i] occupies the chunk at buf[nodes[i].off:]. Those
	// bytes are written only when something reads them (materialize), so a
	// subtree is hashed once, in the batched pass Node.Finalize runs.
	nodes []nodeRef
	// scopes holds one entry per open scope, in the order they were opened.
	scopes []wScope
	tmp    []byte
	// alg is the Algorithm the tree is built for. extra is what its chunk
	// size has beyond sszutils.DefaultChunkSize bytes, so that a Wrapper made
	// without NewWrapper is one of chunks of that size, as its Algorithm is
	// hasher.SHA256. zeros is one zero chunk of a wider size.
	alg   *hasher.Algorithm
	extra int
	zeros []byte

	// walkErr records the first failure of the walk: a scope reduced in a
	// shape it was not opened for, a reduction handed more chunks than its
	// limit holds, or a hash function that refused. The
	// walkers have to answer alike, and hasher.Hasher refuses the same thing.
	walkErr error

	// leaves is the scratch slice of regionLeaves; the tree builders keep
	// only its node pointers, never the slice.
	leaves []*node
	// values is memory for the values of the leaves regionLeaves cuts: a
	// region takes its chunks from it, so that the leaves of many small
	// regions share an allocation.
	values []byte
}

// leafValuesPerBlock is the number of leaf values the wrapper allocates
// together when a region asks for fewer.
const leafValuesPerBlock = 64

// nodeRef is a subtree root and the chunk of buf it occupies.
type nodeRef struct {
	off  int
	node *node
	// filled reports whether node's root bytes were written into buf.
	filled bool
}

// wScope is an open scope: where its content begins, whether it packs basic
// values, whether it names their size, and whether it was opened for the
// progressive tree shape. spread is the size of the packed values when the
// chunk size is no multiple of it, and 0 otherwise: the values are then laid
// out in chunks when the scope closes, as hasher.Hasher lays them out.
type wScope struct {
	off         int
	packed      bool
	sized       bool
	declared    bool
	progressive bool
	spread      uint8
}

// NewWrapper creates a new Wrapper ready to construct a Merkle tree, of
// hasher.SHA256 unless WithAlgorithm names another Algorithm. The tree
// answers with the root a hasher of that Algorithm gives for the same value.
func NewWrapper(opts ...Option) *Wrapper {
	w := &Wrapper{
		buf: make([]byte, 0),
		tmp: make([]byte, 64),
		alg: algorithmOf(opts),
	}
	if chunk := w.alg.ChunkSize(); chunk != sszutils.DefaultChunkSize {
		w.extra = chunk - sszutils.DefaultChunkSize
		w.zeros = make([]byte, chunk)
	}
	return w
}

// ChunkSize returns the size of the chunks of the tree: of its leaves, its
// branch hashes and its root.
func (w *Wrapper) ChunkSize() int {
	return sszutils.DefaultChunkSize + w.extra
}

// emptyChunk is one zero chunk of sszutils.DefaultChunkSize bytes.
var emptyChunk [sszutils.DefaultChunkSize]byte

// chunks returns the number of whole chunks in n bytes, and none for a
// region that ends before it begins.
func (w *Wrapper) chunks(n int) int {
	n = max(n, 0)
	if w.extra == 0 {
		return int(uint(n) / sszutils.DefaultChunkSize)
	}
	return n / w.ChunkSize()
}

// rest returns the number of bytes n holds past its last whole chunk.
func (w *Wrapper) rest(n int) int {
	if w.extra == 0 {
		return int(uint(n) % sszutils.DefaultChunkSize)
	}
	return n % w.ChunkSize()
}

// appendChunk extends the buffer by one zero chunk. A chunk of
// sszutils.DefaultChunkSize bytes is appended as an array, which takes no
// call.
func (w *Wrapper) appendChunk() {
	if w.extra == 0 {
		w.buf = append(w.buf, emptyChunk[:]...)
		return
	}
	w.buf = append(w.buf, w.zeros...)
}

// pad extends the buffer by the zero bytes that complete a chunk of which
// rest bytes are written.
func (w *Wrapper) pad(rest int) {
	zeros := emptyChunk[:]
	if w.extra != 0 {
		zeros = w.zeros
	}
	w.buf = append(w.buf, zeros[rest:]...)
}

// Algorithm returns the Algorithm the tree is built for.
func (w *Wrapper) Algorithm() *hasher.Algorithm {
	if w.alg == nil {
		return algorithmOf(nil)
	}
	return w.alg
}

// --- Wrapper implements the HashWalker interface ---

// WithTemp provides a temporary scratch buffer to the given function, allowing
// callers to perform intermediate computations without additional allocations.
func (w *Wrapper) WithTemp(fn func(tmp []byte) []byte) {
	w.tmp = fn(w.tmp)
}

// Index opens a scope at the current buffer position and returns it, like
// hasher.Hasher.Index. Close it with a Merkleize* call. Code that opens its
// scopes this way lays its values out in chunks of sszutils.DefaultChunkSize
// bytes: a tree of another chunk size records sszutils.ErrChunkSizeMismatch
// for it.
func (w *Wrapper) Index() int {
	if w.ChunkSize() != sszutils.DefaultChunkSize {
		w.setWalkErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "legacy scope names no layout"))
	}
	w.scopes = append(w.scopes, wScope{off: len(w.buf)})
	return len(w.buf)
}

// StartTree opens a new SSZ object scope at the current buffer position and
// returns it. A packed scope makes Put* append the value's packed bytes
// instead of a chunk of its own. A scope of a tree shape that says nothing
// about its layout, neither by the size of its packed values nor by
// sszutils.TreeTypeUnpacked, may hold values packed into chunks of
// sszutils.DefaultChunkSize bytes: a tree of another chunk size records
// sszutils.ErrChunkSizeMismatch for it.
func (w *Wrapper) StartTree(treeType sszutils.TreeType) int {
	shape := treeType.Shape()
	scope := wScope{
		off:         len(w.buf),
		packed:      treeType&sszutils.TreeTypePacked != 0,
		sized:       treeType.HasLayout(),
		declared:    shape != sszutils.TreeTypeNone,
		progressive: shape == sszutils.TreeTypeProgressive,
	}
	if chunk := w.ChunkSize(); chunk != sszutils.DefaultChunkSize {
		switch size := treeType.PackedSize(); {
		case !scope.sized && scope.packed:
			w.setWalkErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "packed scope names no value size"))
		case !scope.sized && scope.declared:
			w.setWalkErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "tree scope names no layout"))
		case size > chunk:
			w.setWalkErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "packed value is larger than a chunk"))
		case size != 0 && chunk%size != 0:
			scope.spread = uint8(size)
		}
	}
	w.scopes = append(w.scopes, scope)
	return len(w.buf)
}

// CurrentIndex returns the current buffer position.
func (w *Wrapper) CurrentIndex() int {
	return len(w.buf)
}

// HashErr reports the first failure the walker recorded: a scope reduced in a
// shape it was not opened for, or a reduction handed more chunks than its
// limit holds. The walk continues after such a refusal so the caller sees one
// error rather than a cascade, which leaves the state it built unusable.
func (w *Wrapper) HashErr() error {
	return w.walkErr
}

// setWalkErr records the first failure of the walk. Later ones are dropped:
// the first is the failure the caller has to act on, and what followed ran
// over bytes it never properly produced.
func (w *Wrapper) setWalkErr(err error) {
	if err != nil && w.walkErr == nil {
		w.walkErr = err
	}
}

// checkChunkLimit records a reduction handed more chunks than its limit holds.
// A limit of zero states none, which an unbounded list asks for. The reduction
// still runs, over a tree deep enough for the chunks, so the walker keeps
// answering as hasher.Hasher does; the root is refused.
func (w *Wrapper) checkChunkLimit(count, limit uint64) {
	if limit == 0 || count <= limit || w.walkErr != nil {
		return
	}
	w.walkErr = sszutils.ErrChunkLimitFn(count, limit)
}

// checkShape records a scope reduced in a shape it was not opened for. A
// scope that declared no shape accepts either reduction. The reduction still
// runs; the root is refused.
func (w *Wrapper) checkShape(indx int, progressive bool) {
	n := len(w.scopes)
	if n == 0 || w.scopes[n-1].off != indx || w.walkErr != nil {
		return
	}
	if scope := w.scopes[n-1]; scope.declared && scope.progressive != progressive {
		w.walkErr = sszutils.ErrScopeShapeMismatch
	}
}

// closeScope drops the innermost scope when it is the one being reduced, as
// hasher.Hasher only pops a layer whose start matches the reduced region.
func (w *Wrapper) closeScope(indx int) {
	if n := len(w.scopes); n > 0 && w.scopes[n-1].off == indx {
		w.scopes = w.scopes[:n-1]
	}
}

// inPackedScope reports whether the innermost open scope packs basic values.
func (w *Wrapper) inPackedScope() bool {
	n := len(w.scopes)
	return n > 0 && w.scopes[n-1].packed
}

// Collapse is a no-op for the tree proof wrapper.
func (w *Wrapper) Collapse() {}

// Append appends raw bytes to the buffer without padding.
func (w *Wrapper) Append(i []byte) {
	w.buf = append(w.buf, i...)
}

// AppendUint64 appends a little-endian uint64 (8 bytes) to the buffer.
func (w *Wrapper) AppendUint64(i uint64) {
	w.buf = sszutils.MarshalUint64(w.buf, i)
}

// AppendUint32 appends a little-endian uint32 (4 bytes) to the buffer.
func (w *Wrapper) AppendUint32(i uint32) {
	w.buf = sszutils.MarshalUint32(w.buf, i)
}

// AppendUint16 appends a little-endian uint16 (2 bytes) to the buffer.
func (w *Wrapper) AppendUint16(i uint16) {
	w.buf = sszutils.MarshalUint16(w.buf, i)
}

// AppendUint8 appends a single byte to the buffer.
func (w *Wrapper) AppendUint8(i uint8) {
	w.buf = sszutils.MarshalUint8(w.buf, i)
}

// AppendBool appends a single-byte boolean (0x00 or 0x01) to the buffer.
func (w *Wrapper) AppendBool(b bool) {
	w.buf = sszutils.MarshalBool(w.buf, b)
}

// AppendBytes32 appends b and pads it to a whole number of chunks counted from
// where the value begins, as hasher.Hasher does.
func (w *Wrapper) AppendBytes32(b []byte) {
	w.buf = append(w.buf, b...)
	if rest := w.rest(len(b)); rest != 0 {
		w.pad(rest)
	}
}

// FillUpTo32 pads the buffer with zero bytes to a chunk boundary.
func (w *Wrapper) FillUpTo32() {
	if rest := w.rest(len(w.buf)); rest != 0 {
		w.pad(rest)
	}
}

// fillRegionUpTo32 pads the buffer so the region that began at indx holds a
// whole number of chunks, which is the boundary its reduction counts from.
func (w *Wrapper) fillRegionUpTo32(indx int) {
	if rest := w.rest(len(w.buf) - indx); rest != 0 {
		w.pad(rest)
	}
}

// putChunk appends one chunk and hands write the room for the value's own
// bytes, as hasher.Hasher's Put* methods do for a basic value.
func (w *Wrapper) putChunk(size int, write func(chunk []byte)) {
	n := len(w.buf)
	w.appendChunk()
	write(w.buf[n : n+size])
}

// PutBool adds a boolean as a chunk of its own, or its packed byte inside a
// packed scope.
func (w *Wrapper) PutBool(b bool) {
	if w.inPackedScope() {
		w.AppendBool(b)
		return
	}
	w.putChunk(1, func(chunk []byte) {
		if b {
			chunk[0] = 1
		}
	})
}

// PutUint8 adds a uint8 as a chunk of its own, or its packed byte inside a
// packed scope.
func (w *Wrapper) PutUint8(i uint8) {
	if w.inPackedScope() {
		w.AppendUint8(i)
		return
	}
	w.putChunk(1, func(chunk []byte) { chunk[0] = i })
}

// PutUint16 adds a uint16 as a chunk of its own, or its packed bytes inside a
// packed scope.
func (w *Wrapper) PutUint16(i uint16) {
	if w.inPackedScope() {
		w.AppendUint16(i)
		return
	}
	w.putChunk(2, func(chunk []byte) { sszutils.MarshalUint16(chunk[:0], i) })
}

// PutUint32 adds a uint32 as a chunk of its own, or its packed bytes inside a
// packed scope.
func (w *Wrapper) PutUint32(i uint32) {
	if w.inPackedScope() {
		w.AppendUint32(i)
		return
	}
	w.putChunk(4, func(chunk []byte) { sszutils.MarshalUint32(chunk[:0], i) })
}

// PutUint64 adds a uint64 as a chunk of its own, or its packed bytes inside a
// packed scope.
func (w *Wrapper) PutUint64(i uint64) {
	if w.inPackedScope() {
		w.AppendUint64(i)
		return
	}
	w.putChunk(8, func(chunk []byte) { sszutils.MarshalUint64(chunk[:0], i) })
}

// PutBytes adds a byte value: raw bytes inside a packed scope, one chunk when
// it fits, otherwise a subtree of its chunks.
func (w *Wrapper) PutBytes(b []byte) {
	if blen, chunk := len(b), w.ChunkSize(); blen <= chunk {
		if blen == chunk || w.inPackedScope() {
			w.buf = append(w.buf, b...)
			return
		}
		// Pads to the value's own boundary, so an empty value contributes nothing.
		w.AppendBytes32(b)
		return
	}

	indx := len(w.buf)
	w.AppendBytes32(b)
	w.reduceBinary(indx)
}

// PutUint64Array adds a list or vector of uint64 values, packed, and reduces
// it. With maxCapacity the result carries a length mixin.
func (w *Wrapper) PutUint64Array(b []uint64, maxCapacity ...uint64) {
	indx := len(w.buf)
	for _, i := range b {
		w.AppendUint64(i)
	}
	chunk := w.ChunkSize()
	if chunk%8 != 0 {
		w.spreadValues(indx, 8)
	}

	if len(maxCapacity) == 0 {
		w.reduceBinary(indx)
		return
	}
	numItems := uint64(len(b))
	limit := sszutils.PackedChunkLimit(chunk, maxCapacity[0], numItems, 8)
	w.reduceBinaryWithMixin(indx, numItems, limit)
}

// PutBitlist adds a bitlist (with sentinel bit) and reduces its chunks with a
// length mixin. maxSize sets the tree limit.
func (w *Wrapper) PutBitlist(bb []byte, maxSize uint64) {
	var size uint64
	w.tmp, size = hasher.ParseBitlist(w.tmp[:0], bb)
	bitlist := w.tmp
	w.tmp = w.tmp[:cap(w.tmp)]

	indx := len(w.buf)
	w.AppendBytes32(bitlist)
	w.reduceBinaryWithMixin(indx, size, sszutils.BitlistChunkLimit(w.ChunkSize(), maxSize))
}

// PutProgressiveBitlist adds a bitlist (with sentinel bit) and reduces its
// chunks with the progressive algorithm and a length mixin.
func (w *Wrapper) PutProgressiveBitlist(bb []byte) {
	var size uint64
	// Use the progressive parse so the content keeps all-zero top chunks: the
	// chunk count defines the progressive tree shape.
	var bitlist []byte
	bitlist, size = hasher.ParseProgressiveBitlistWithHasher(w, bb)

	indx := len(w.buf)
	w.AppendBytes32(bitlist)
	w.reduceProgressiveWithMixin(indx, size)
}

// Merkleize reduces the region that began at indx into one subtree.
func (w *Wrapper) Merkleize(indx int) {
	indx = w.clampIndex(indx)
	w.checkShape(indx, false)
	w.spreadScope(indx)
	w.closeScope(indx)
	w.reduceBinary(indx)
}

// MerkleizeWithMixin reduces the region that began at indx with a length
// mixin, used for SSZ list merkleization. num and limit are uint64 so a list
// capacity above the platform int range hashes correctly instead of panicking.
//
// The limit is a number of chunks of the tree's chunk size. A tree whose
// chunks are not of sszutils.DefaultChunkSize bytes takes it only from a
// scope that vouches for that, as hasher.Hasher does, and records
// sszutils.ErrChunkSizeMismatch for any other.
func (w *Wrapper) MerkleizeWithMixin(indx int, num, limit uint64) {
	indx = w.clampIndex(indx)
	w.checkShape(indx, false)
	w.checkLimitScope(indx)
	w.spreadScope(indx)
	w.closeScope(indx)
	w.reduceBinaryWithMixin(indx, num, limit)
}

// MerkleizeProgressive reduces the region that began at indx with the
// progressive algorithm.
func (w *Wrapper) MerkleizeProgressive(indx int) {
	indx = w.clampIndex(indx)
	w.checkShape(indx, true)
	w.spreadScope(indx)
	w.closeScope(indx)
	w.reduceProgressive(indx)
}

// MerkleizeProgressiveWithMixin reduces the region progressively with a length
// mixin.
func (w *Wrapper) MerkleizeProgressiveWithMixin(indx int, num uint64) {
	indx = w.clampIndex(indx)
	w.checkShape(indx, true)
	w.spreadScope(indx)
	w.closeScope(indx)
	w.reduceProgressiveWithMixin(indx, num)
}

// MerkleizeProgressiveWithActiveFields reduces the region progressively and
// mixes in an active-fields bitvector.
func (w *Wrapper) MerkleizeProgressiveWithActiveFields(indx int, activeFields []byte) {
	indx = w.clampIndex(indx)
	w.checkShape(indx, true)
	w.spreadScope(indx)
	w.closeScope(indx)
	leaves := w.regionLeaves(indx)
	res, err := treeFromNodesProgressiveWithActiveFields(leaves, activeFields, w.ChunkSize())
	if err != nil {
		panic(err)
	}
	w.setRegionNode(indx, res)
}

// --- region reduction ---

// checkLimitScope records a list reduced with a chunk limit its scope does
// not vouch for: in a tree whose chunks are not of sszutils.DefaultChunkSize
// bytes, the scope that began at indx has to be one marked with
// sszutils.TreeTypeUnpacked or a packed scope that names the size of its
// values.
func (w *Wrapper) checkLimitScope(indx int) {
	if w.ChunkSize() == sszutils.DefaultChunkSize {
		return
	}
	if n := len(w.scopes); n > 0 && w.scopes[n-1].off == indx {
		if w.scopes[n-1].sized {
			return
		}
	}
	w.setWalkErr(sszutils.NewSszError(sszutils.ErrChunkSizeMismatch, "list scope does not vouch for its chunk limit"))
}

// spreadScope lays the packed values of the scope that began at indx out in
// chunks when the chunk size is no multiple of their size.
func (w *Wrapper) spreadScope(indx int) {
	if n := len(w.scopes); n > 0 && w.scopes[n-1].off == indx && w.scopes[n-1].spread != 0 {
		w.spreadValues(indx, int(w.scopes[n-1].spread))
	}
}

// spreadValues lays the packed values of size bytes each that the buffer
// holds from indx on out in chunks, as hasher.Hasher does: a chunk takes as
// many whole values as fit it and is zero up to its end. A subtree root in
// the region is written into the buffer first: what is laid out is bytes.
func (w *Wrapper) spreadValues(indx, size int) {
	w.materialize(indx, len(w.buf))
	w.truncateNodes(indx)

	chunk := w.ChunkSize()
	held := chunk / size * size
	n := len(w.buf) - indx
	count := (n + held - 1) / held
	w.buf = sszutils.AppendZeroPadding(w.buf, count*chunk-n)
	region := w.buf[indx:]
	for i := count - 1; i >= 0; i-- {
		src, dst := i*held, i*chunk
		moved := copy(region[dst:dst+held], region[src:min(src+held, n)])
		clear(region[dst+moved : dst+chunk])
	}
}

// regionLeaves pads the region that began at indx and cuts it into leaves: a
// chunk that begins where a subtree root sits is that subtree, every other
// chunk is a leaf of those bytes. This is the only place bytes become leaves.
func (w *Wrapper) regionLeaves(indx int) []*node {
	w.fillRegionUpTo32(indx)
	if len(w.buf) == indx {
		return nil
	}

	chunk := w.ChunkSize()
	leaves := w.leaves[:0]
	if n := w.chunks(len(w.buf) - indx); cap(leaves) < n {
		leaves = make([]*node, 0, n)
	}
	// The registry is ordered by offset and the region is walked in order, so
	// one cursor covers it: no search per chunk.
	i := sort.Search(len(w.nodes), func(i int) bool { return w.nodes[i].off+chunk > indx })
	byteLeaves := 0
	for off := indx; off < len(w.buf); off += chunk {
		for i < len(w.nodes) && w.nodes[i].off+chunk <= off {
			i++
		}
		if i < len(w.nodes) && w.nodes[i].off == off {
			leaves = append(leaves, w.nodes[i].node)
			i++
			continue
		}
		// A chunk that is not a subtree root may still overlap one, when a
		// region began off a chunk boundary; its bytes are what the hasher
		// reduces there, so they have to be in the buffer.
		for j := i; j < len(w.nodes) && w.nodes[j].off < off+chunk; j++ {
			w.materializeOne(j)
		}
		leaves = append(leaves, &pendingLeaf)
		byteLeaves++
	}

	// Leaves of the region's own bytes are allocated as one block, as
	// treeFromNodesToDepth does for branches: a node held on its own keeps its
	// block alive, and the block of values its value is part of.
	if byteLeaves > 0 {
		block := make([]node, byteLeaves)
		if len(w.values) < byteLeaves*chunk {
			w.values = make([]byte, max(byteLeaves, leafValuesPerBlock)*chunk)
		}
		values := w.values[:byteLeaves*chunk]
		w.values = w.values[byteLeaves*chunk:]
		for k := range leaves {
			if leaves[k] != &pendingLeaf {
				continue
			}
			off := indx + k*chunk
			copyChunk(values[:chunk], w.buf[off:off+chunk])
			block[0].value = &values[0]
			leaves[k] = &block[0]
			block, values = block[1:], values[chunk:]
		}
	}
	w.leaves = leaves
	return leaves
}

// pendingLeaf marks, while regionLeaves walks a region, a chunk that becomes a
// leaf of its own bytes. regionLeaves replaces every mark before returning.
var pendingLeaf node

// setRegionNode replaces the region that began at indx with res: the region's
// bytes and subtree roots are gone, and res occupies one chunk at indx.
func (w *Wrapper) setRegionNode(indx int, res *node) {
	w.truncateNodes(indx)
	w.buf = w.buf[:indx]
	w.appendChunk()
	w.nodes = append(w.nodes, nodeRef{off: indx, node: res})
}

func (w *Wrapper) reduceBinary(indx int) {
	leaves := w.regionLeaves(indx)
	res, err := treeFromNodesToDepthFn(leaves, chunkLimitDepth(uint64(len(leaves))))
	if err != nil {
		panic(err)
	}
	w.setRegionNode(indx, res)
}

func (w *Wrapper) reduceBinaryWithMixin(indx int, num, limit uint64) {
	leaves := w.regionLeaves(indx)
	w.checkChunkLimit(uint64(len(leaves)), limit)
	res, err := treeFromNodesWithMixin64(leaves, num, limit, w.ChunkSize())
	if err != nil {
		panic(err)
	}
	w.setRegionNode(indx, res)
}

func (w *Wrapper) reduceProgressive(indx int) {
	leaves := w.regionLeaves(indx)
	res, err := treeFromNodesProgressive(leaves)
	if err != nil {
		panic(err)
	}
	w.setRegionNode(indx, res)
}

func (w *Wrapper) reduceProgressiveWithMixin(indx int, num uint64) {
	leaves := w.regionLeaves(indx)
	res, err := treeFromNodesProgressiveWithMixin64(leaves, num, w.ChunkSize())
	if err != nil {
		panic(err)
	}
	w.setRegionNode(indx, res)
}

// --- subtree bookkeeping ---

// nodeIndexAt returns the index of the subtree root that begins at off, or -1.
func (w *Wrapper) nodeIndexAt(off int) int {
	i := sort.Search(len(w.nodes), func(i int) bool { return w.nodes[i].off >= off })
	if i < len(w.nodes) && w.nodes[i].off == off {
		return i
	}
	return -1
}

// truncateNodes drops every subtree root whose chunk reaches off or beyond,
// because the bytes from off on are about to be replaced. A root that begins
// below off keeps only the bytes below it, so it is written into the buffer
// first and then dropped: what is left of it is bytes, not a subtree.
func (w *Wrapper) truncateNodes(off int) {
	chunk := w.ChunkSize()
	i := sort.Search(len(w.nodes), func(i int) bool { return w.nodes[i].off+chunk > off })
	if i < len(w.nodes) && w.nodes[i].off < off {
		w.materializeOne(i)
	}
	w.nodes = w.nodes[:i]
}

// materialize writes the root bytes of every subtree overlapping [from, to)
// into the buffer, so a reader of those bytes sees what the hasher holds
// there. A subtree is hashed at most once.
func (w *Wrapper) materialize(from, to int) {
	chunk := w.ChunkSize()
	i := sort.Search(len(w.nodes), func(i int) bool { return w.nodes[i].off+chunk > from })
	for ; i < len(w.nodes) && w.nodes[i].off < to; i++ {
		w.materializeOne(i)
	}
}

// materializeOne writes one subtree's root bytes into the chunk it occupies.
func (w *Wrapper) materializeOne(i int) {
	if w.nodes[i].filled || w.nodes[i].node == nil {
		return
	}
	// A subtree the backend refused has no root to write, so the refusal is
	// recorded here where the walk can report it and the chunk is left
	// unfilled: nothing was cached, so a later call answers it once the
	// backend does.
	h := hashingOf(w.Algorithm())
	if err := w.nodes[i].node.finalize(&h); err != nil {
		w.setWalkErr(err)

		return
	}
	copy(w.buf[w.nodes[i].off:w.nodes[i].off+h.chunk], nodeValue(w.nodes[i].node, &h))
	w.nodes[i].filled = true
}

// clampIndex bounds a caller-supplied scope index to the buffer so an
// out-of-range value cannot trigger a slice-bounds panic, matching
// hasher.Hasher.
func (w *Wrapper) clampIndex(i int) int {
	if i < 0 {
		return 0
	}
	if i > len(w.buf) {
		return len(w.buf)
	}
	return i
}

// --- terminal state ---

// rootNode returns the single subtree the walker has left, or an error naming
// what is missing. The conditions are hasher.Hasher's: no scope may be open
// and the buffer must hold exactly one chunk.
func (w *Wrapper) rootNode() (*node, error) {
	if w.walkErr != nil {
		return nil, w.walkErr
	}
	if len(w.scopes) > 0 {
		return nil, fmt.Errorf("unfinished hashing scopes")
	}
	chunk := w.ChunkSize()
	if len(w.buf) != chunk {
		return nil, fmt.Errorf("incomplete merkleization: wrapper holds %d bytes, want %d", len(w.buf), chunk)
	}
	if i := w.nodeIndexAt(0); i >= 0 {
		return w.nodes[i].node, nil
	}
	return newLeaf(w.buf, chunk), nil
}

// Node returns the root of the constructed tree. It panics when the
// merkleization is incomplete.
func (w *Wrapper) Node() *Node {
	n, err := w.rootNode()
	if err != nil {
		panic(err.Error())
	}
	return &Node{n: n, alg: w.Algorithm()}
}

// Root returns the root of the constructed tree.
func (w *Wrapper) Root() (*Node, error) {
	n, err := w.rootNode()
	if err != nil {
		return nil, err
	}
	return &Node{n: n, alg: w.Algorithm()}, nil
}

// HashRoot returns the hash tree root of a tree of 32-byte chunks. A tree of
// another chunk size has no 32-byte root: it reports
// sszutils.ErrChunkSizeMismatch, and HashRootTo returns its root.
func (w *Wrapper) HashRoot() (root [32]byte, err error) {
	if chunk := w.ChunkSize(); chunk != len(root) {
		if err = w.walkErr; err == nil {
			err = sszutils.NewSszErrorf(sszutils.ErrChunkSizeMismatch, "the root of the tree is %d bytes", chunk)
		}
		return root, err
	}
	_, err = w.HashRootTo(root[:0])
	return root, err
}

// HashRootTo appends the hash tree root of the constructed tree, one chunk,
// to buf and returns the extended slice. On an error buf is returned as it
// is.
func (w *Wrapper) HashRootTo(buf []byte) ([]byte, error) {
	n, err := w.rootNode()
	if err != nil {
		return buf, err
	}
	h := hashingOf(w.Algorithm())
	if err := n.finalize(&h); err != nil {
		w.setWalkErr(err)

		return buf, err
	}

	return append(buf, nodeValue(n, &h)...), nil
}

// Hash returns the last chunk of the walker's state -- the latest reduction
// result, or the bytes appended since -- as hasher.Hasher.Hash does. The
// returned slice is only valid until the next walker operation.
//
// Materializing the chunk performs the subtree's reduction, so the backend can
// refuse it here and at no earlier call: the chunk is a root only while
// HashErr, read after Hash, is nil.
func (w *Wrapper) Hash() []byte {
	start := 0
	if chunk := w.ChunkSize(); len(w.buf) > chunk {
		start = len(w.buf) - chunk
	}
	w.materialize(start, len(w.buf))
	return w.buf[start:]
}
