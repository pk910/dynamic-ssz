// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package treeproof

import (
	"cmp"
	"math/bits"
	"slices"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
)

var _ sszutils.HashWalker = (*ProofHasher)(nil)

// ProofHasher is a HashWalker that computes a value's hash tree root through
// an embedded hasher while capturing just enough of the tree to serve proofs
// for a set of generalized indices. Subtrees no proof path can run through
// pass straight through the hasher's flat, batched merkleization and never
// materialize nodes. A scope a path may run through is captured: it runs on
// the hasher's non-incremental path, so its completed children lie as a plain
// chunk sequence in the hasher's buffer, and when it closes its pruned node
// tree is assembled directly from that buffer region, with the chunk ranges
// beside the paths reduced in batched level order. Async hashing is
// supported: the buffer reads drain any background reduction overlapping the
// region.
//
// The capture follows the walker calls alone and knows nothing of the type
// that is hashed. The depth of a scope's tree arrives with the call that
// reduces it, after its children: while a child is walked, its generalized
// index is not known yet. A child is therefore captured when its position
// continues a proof path for any tree the enclosing scope may still turn out
// to have, and the paths are settled when that scope is reduced. What was
// captured beside them is dropped there.
//
// Scopes are matched to their reductions by buffer index, as the hasher
// matches its layers, so a legacy walker that reduces a closed region again
// (the fastssz mix-in pattern) folds the region's captured children into the
// node the reduction produces instead of confusing the scope stack.
//
// The capture hashes with the Algorithm of the embedded hasher, so the pruned
// tree is one of that Algorithm, whatever hash the value is walked with.
type ProofHasher struct {
	*hasher.Hasher

	scopes []proofHasherScope

	// muted holds the start indices of the open scopes inside a subtree no
	// proof path runs through: the stream is forwarded untouched, and the
	// subtree's root lands in the enclosing scope's buffer region by itself.
	muted []int

	// alg is the Algorithm of the embedded hasher, and h its function and
	// zero subtree roots: what the capture's own nodes are compressed and
	// padded with.
	alg     *hasher.Algorithm
	h       hashing
	scratch []byte
	// children is the scratch a scope of few children lists the
	// continuations of one path in.
	children []proofChild

	// captureErr records the first failure of the capture itself: a shape
	// mismatch in a captured scope, or a hash backend refusing a captured
	// subtree. The hasher records its own failures; both refuse the root.
	captureErr error
}

// proofHasherScope is one open captured scope: its start position in the
// hasher's buffer, its child ordinal in the enclosing scope, the tree type it
// was opened with, the proof paths that may run through it, and the pruned
// nodes of the children that were captured themselves.
type proofHasherScope struct {
	start    int
	ordinal  uint64
	treeType sszutils.TreeType

	// paths holds the proof paths that may run through the scope, each as
	// the generalized index of its target relative to the scope's root.
	paths []uint64
	// children lists, in ascending order of the child, every child a path
	// continues into for some tree the scope may have, with the path
	// relative to that child. A scope of few children asks the paths
	// themselves; the list is built once lookups children have asked.
	children []proofChild
	lookups  int

	childNodes map[uint64]*node
}

// proofChild is a proof path continuing into the child at an ordinal.
type proofChild struct {
	ordinal uint64
	path    uint64
}

// NewProofHasher creates a HashWalker that computes the hash tree root on
// the given hasher while capturing a pruned proof tree for the given
// generalized indices. The hasher must be freshly reset. The capture's own
// nodes — the reduced chunk ranges and the pruned branches — are compressed
// with the Algorithm of the hasher, so the proof tree is a tree of that
// Algorithm.
func NewProofHasher(gindices []int, hh *hasher.Hasher) (*ProofHasher, error) {
	ph := &ProofHasher{
		Hasher: hh,
		alg:    hh.Algorithm(),
	}
	ph.h = hashingOf(ph.alg)

	// The stream's own level is the outermost scope: a value's top-level
	// scope is its only child, a tree of no depth, and a walker that
	// reduces that level itself gives it one. The root of the tree needs
	// nothing captured below it. An Algorithm without zero subtree roots
	// captures nothing at all: the walk runs on the hasher alone and the
	// root is refused with what the Algorithm reported.
	base := proofHasherScope{}
	for _, gindex := range gindices {
		if gindex < 1 {
			return nil, sszutils.NewSszErrorf(sszutils.ErrInvalidValueRange, "invalid generalized index %d (must be >= 1)", gindex)
		}
		if gindex > 1 && ph.h.err == nil {
			base.paths = append(base.paths, uint64(gindex))
		}
	}
	ph.captureErr = ph.h.err
	ph.scopes = []proofHasherScope{base}

	return ph, nil
}

// ProofTree returns the pruned proof tree after the walk completed. A
// stream without a captured top-level subtree (a bare basic value) serves
// its root as a single leaf. The tree's root is verified against the
// hasher's root, so a divergence in the capture bookkeeping surfaces as an
// error instead of a wrong proof.
func (ph *ProofHasher) ProofTree() (*Node, error) {
	root, err := ph.HashRoot()
	if err != nil {
		return nil, err
	}

	tree := ph.scopes[0].childNodes[0]
	if tree == nil {
		tree = newLeaf(root[:])
	}

	if *ph.h.value(tree) != root {
		return nil, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "proof tree root diverges from hash tree root")
	}

	return &Node{n: tree, alg: ph.alg}, nil
}

// HashErr reports the first failure of the walk: the hasher's, or failing
// that the capture's own.
func (ph *ProofHasher) HashErr() error {
	if err := ph.Hasher.HashErr(); err != nil {
		return err
	}
	return ph.captureErr
}

// HashRoot returns the hasher's root, refused when the capture recorded a
// failure the hasher did not see itself.
func (ph *ProofHasher) HashRoot() ([32]byte, error) {
	root, err := ph.Hasher.HashRoot()
	if err != nil {
		return [32]byte{}, err
	}
	if ph.captureErr != nil {
		return [32]byte{}, ph.captureErr
	}
	return root, nil
}

// setCaptureErr records the first failure of the capture. Later ones are
// dropped: the first is the failure the caller has to act on.
func (ph *ProofHasher) setCaptureErr(err error) {
	if err != nil && ph.captureErr == nil {
		ph.captureErr = err
	}
}

// capturedScope returns the captured scope receiving current children, nil
// while the stream is inside a muted subtree.
func (ph *ProofHasher) capturedScope() *proofHasherScope {
	if len(ph.muted) > 0 {
		return nil
	}
	return &ph.scopes[len(ph.scopes)-1]
}

// childOrdinal returns the ordinal the next child takes in the given scope:
// the number of 32-byte chunks its completed children occupy in the
// hasher's buffer.
func (ph *ProofHasher) childOrdinal(scope *proofHasherScope) uint64 {
	return uint64(ph.CurrentIndex()-scope.start) / 32
}

// pairRoot compresses one sibling pair with the capture's Algorithm. A
// refusal of the hash function is recorded and refuses the root.
func (ph *ProofHasher) pairRoot(left, right []byte) [32]byte {
	var pair [64]byte
	copy(pair[:32], left)
	copy(pair[32:], right)
	ph.setCaptureErr(ph.h.fn(pair[:32], pair[:]))

	return [32]byte(pair[:32])
}

// newBranch builds a finalized branch over two finalized children.
func (ph *ProofHasher) newBranch(left, right *node) *node {
	n := newBranch(left, right)
	n.value = ph.pairRoot(ph.h.value(left)[:], ph.h.value(right)[:])
	n.hasValue = true

	return n
}

// --- proof paths ---

// pathBits splits a relative generalized index above 1 into the number of
// steps below the root and the steps themselves, the first one in the
// highest bit.
func pathBits(path uint64) (int, uint64) {
	n := bits.Len64(path) - 1
	return n, path - uint64(1)<<n
}

// pathBelow returns the path that is left after the first taken of n steps.
func pathBelow(n int, steps uint64, taken int) uint64 {
	left := n - taken
	return uint64(1)<<left | steps&(uint64(1)<<left-1)
}

// continuations appends the children the given path continues into, for
// every tree a scope may be reduced to: a binary tree of any depth or a
// progressive tree over its chunks, with or without a mix-in beside it. A
// path that ends at or above a chunk continues into no child.
func continuations(children []proofChild, path uint64) []proofChild {
	n, steps := pathBits(path)

	// A binary tree of depth d holds chunk k where its d steps spell k.
	// Below a mix-in the chunk tree is the left child: the step to the left
	// and d more spell the same k as d+1 steps do.
	for depth := 0; depth < n; depth++ {
		children = append(children, proofChild{ordinal: steps >> (n - depth), path: pathBelow(n, steps, depth)})
	}

	children = progressiveContinuation(children, n, steps, 0)
	if steps>>(n-1) == 0 {
		children = progressiveContinuation(children, n, steps, 1)
	}

	return children
}

// progressiveContinuation appends the continuation of a path of n steps into
// a progressive tree that hangs below the first skip steps. A progressive
// tree holds 4^level chunks in the binary tree of depth 2*level that hangs
// to the left below level steps to the right: the path enters the level
// where its first step to the left is.
func progressiveContinuation(children []proofChild, n int, steps uint64, skip int) []proofChild {
	first := uint64(0)
	for level := 0; skip+level*3+1 < n; level++ {
		if steps>>(n-skip-level-1)&1 == 0 {
			taken := skip + level*3 + 1
			within := steps >> (n - taken) & (uint64(1)<<(2*level) - 1)
			return append(children, proofChild{ordinal: first + within, path: pathBelow(n, steps, taken)})
		}
		first += uint64(1) << (2 * level)
	}

	return children
}

// proofChildListAfter is the number of children a scope answers from its
// paths before it lists the children of all of them.
const proofChildListAfter = 16

// compareProofChild orders continuations by child, then by path.
func compareProofChild(a, b proofChild) int {
	if c := cmp.Compare(a.ordinal, b.ordinal); c != 0 {
		return c
	}
	return cmp.Compare(a.path, b.path)
}

// childPaths returns the proof paths that may continue into the child at the
// given ordinal of the scope, relative to that child.
func (ph *ProofHasher) childPaths(scope *proofHasherScope, ordinal uint64) []uint64 {
	var paths []uint64
	scope.lookups++
	if scope.lookups <= proofChildListAfter {
		for _, path := range scope.paths {
			ph.children = continuations(ph.children[:0], path)
			for _, child := range ph.children {
				if child.ordinal == ordinal {
					paths = append(paths, child.path)
				}
			}
		}
		slices.Sort(paths)
		return slices.Compact(paths)
	}

	if scope.children == nil {
		for _, path := range scope.paths {
			scope.children = continuations(scope.children, path)
		}
		slices.SortFunc(scope.children, compareProofChild)
		scope.children = slices.Compact(scope.children)
	}
	at, _ := slices.BinarySearchFunc(scope.children, proofChild{ordinal: ordinal}, compareProofChild)
	for ; at < len(scope.children) && scope.children[at].ordinal == ordinal; at++ {
		paths = append(paths, scope.children[at].path)
	}

	return paths
}

// slots returns, in ascending order, the leaf slots of a binary chunk tree
// of the given depth the scope's paths run to. A path that ends above the
// leaves keeps the leftmost slot below its target, which makes the assembly
// build every node down to it. Both readings of a path are kept, the one
// into the chunk tree itself and the one into the chunk tree below a mix-in:
// a walker may mix a length into a region it has reduced before.
func (scope *proofHasherScope) slots(depth int) []uint64 {
	slots := make([]uint64, 0, 2*len(scope.paths))
	for _, path := range scope.paths {
		n, steps := pathBits(path)
		slots = append(slots, leafSlot(n, steps, depth))
		if steps>>(n-1) == 0 {
			slots = append(slots, leafSlot(n-1, steps, depth))
		}
	}
	slices.Sort(slots)

	return slices.Compact(slots)
}

// progressiveSlots returns, in ascending order, the leaf slots of a
// progressive chunk tree the scope's paths run to, in the tree itself and in
// the tree below a mix-in. A path that ends above the leaves of a level
// keeps the leftmost slot below its target; one that ends on the way to the
// right, where the levels hang, keeps none.
func (scope *proofHasherScope) progressiveSlots() []uint64 {
	slots := make([]uint64, 0, 2*len(scope.paths))
	for _, path := range scope.paths {
		n, steps := pathBits(path)
		slots = progressiveSlot(slots, n, steps)
		if steps>>(n-1) == 0 {
			slots = progressiveSlot(slots, n-1, steps)
		}
	}
	slices.Sort(slots)

	return slices.Compact(slots)
}

// progressiveSlot appends the leaf slot of a progressive tree that a path of
// n steps runs to, where it enters a level.
func progressiveSlot(slots []uint64, n int, steps uint64) []uint64 {
	first := uint64(0)
	for level := 0; level < n; level++ {
		if steps>>(n-level-1)&1 == 0 {
			below := n - level - 1
			return append(slots, first+leafSlot(below, steps&(uint64(1)<<below-1), 2*level))
		}
		first += uint64(1) << (2 * level)
	}

	return slots
}

// leafSlot returns the leaf slot of a binary tree of the given depth that a
// path of n steps runs to, or the leftmost one below its target.
func leafSlot(n int, steps uint64, depth int) uint64 {
	if n >= depth {
		return steps >> (n - depth)
	}
	return steps << (depth - n)
}

// --- subtree-valued put calls ---

// putCaptured reports the ordinal of the child the next Put-style subtree
// call produces, and whether a proof path may continue into it. Must be
// called before forwarding the call. Inside a packed scope the call appends
// packed bytes, not a child of its own, so the chunk slots are read from the
// buffer and nothing is captured here.
func (ph *ProofHasher) putCaptured() (uint64, bool) {
	scope := ph.capturedScope()
	if scope == nil || scope.treeType&sszutils.TreeTypePacked != 0 {
		return 0, false
	}
	ordinal := ph.childOrdinal(scope)
	return ordinal, len(ph.childPaths(scope, ordinal)) > 0
}

// putSubtree finishes a Put-style call that nets one child subtree: a child
// a proof path may continue into rebuilds its structure through a tree
// wrapper, matching the full tree's shape for these calls. A call that
// contributed no chunk (an empty value) registers nothing.
func (ph *ProofHasher) putSubtree(ordinal uint64, captured bool, replay func(w *Wrapper)) {
	if !captured {
		return
	}
	w := NewWrapper(WithAlgorithm(ph.alg))
	replay(w)
	if w.CurrentIndex() == 0 {
		return
	}
	ph.registerChild(ordinal, ph.wrapperNode(w))
}

// wrapperNode takes the finished tree of a capture wrapper, finalized with
// the capture's Algorithm. A refusal is recorded and leaves the child
// unregistered; the root is then refused with that error.
func (ph *ProofHasher) wrapperNode(w *Wrapper) *node {
	n, err := w.rootNode()
	if err == nil {
		err = n.finalize(&ph.h)
	}
	if err != nil {
		ph.setCaptureErr(err)
		return nil
	}
	return n
}

func (ph *ProofHasher) PutBytes(b []byte) {
	ordinal, captured := ph.putCaptured()
	ph.Hasher.PutBytes(b)
	ph.putSubtree(ordinal, captured, func(w *Wrapper) { w.PutBytes(b) })
}

func (ph *ProofHasher) PutBitlist(bb []byte, maxSize uint64) {
	ordinal, captured := ph.putCaptured()
	ph.Hasher.PutBitlist(bb, maxSize)
	ph.putSubtree(ordinal, captured, func(w *Wrapper) { w.PutBitlist(bb, maxSize) })
}

func (ph *ProofHasher) PutProgressiveBitlist(bb []byte) {
	ordinal, captured := ph.putCaptured()
	ph.Hasher.PutProgressiveBitlist(bb)
	ph.putSubtree(ordinal, captured, func(w *Wrapper) { w.PutProgressiveBitlist(bb) })
}

func (ph *ProofHasher) PutUint64Array(b []uint64, maxCapacity ...uint64) {
	ordinal, captured := ph.putCaptured()
	ph.Hasher.PutUint64Array(b, maxCapacity...)
	ph.putSubtree(ordinal, captured, func(w *Wrapper) { w.PutUint64Array(b, maxCapacity...) })
}

// PutRootVector is not part of the HashWalker interface; it is captured for
// callers holding the concrete type. The replay reproduces the hasher's
// root-vector structure through the wrapper's scope calls.
func (ph *ProofHasher) PutRootVector(b [][]byte, maxCapacity ...uint64) error {
	ordinal, captured := ph.putCaptured()
	if err := ph.Hasher.PutRootVector(b, maxCapacity...); err != nil {
		return err
	}
	ph.putSubtree(ordinal, captured, func(w *Wrapper) {
		idx := w.Index()
		for _, root := range b {
			w.AppendBytes32(root)
		}
		if len(maxCapacity) == 0 {
			w.Merkleize(idx)
		} else {
			numItems := uint64(len(b))
			w.MerkleizeWithMixin(idx, numItems, sszutils.CalculateLimit(maxCapacity[0], numItems, 32))
		}
	})
	return nil
}

// --- scope tracking ---

func (ph *ProofHasher) StartTree(treeType sszutils.TreeType) int {
	return ph.startScope(treeType, false)
}

// Index opens a scope like StartTree; legacy generated code uses it as its
// scope-open call. It is forwarded as the hasher's Index, which reduces the
// scope in place and never defers it, so a caller may reduce the region
// again.
func (ph *ProofHasher) Index() int {
	return ph.startScope(sszutils.TreeTypeNone, true)
}

// openHasherScope opens a scope on the hasher with the given tree type, or
// through Index for a legacy caller.
func (ph *ProofHasher) openHasherScope(treeType sszutils.TreeType, legacy bool) int {
	if legacy {
		return ph.Hasher.Index()
	}
	return ph.Hasher.StartTree(treeType)
}

func (ph *ProofHasher) startScope(treeType sszutils.TreeType, legacy bool) int {
	if len(ph.muted) > 0 {
		idx := ph.openHasherScope(treeType, legacy)
		ph.muted = append(ph.muted, idx)
		return idx
	}

	parent := &ph.scopes[len(ph.scopes)-1]
	ordinal := ph.childOrdinal(parent)

	paths := ph.childPaths(parent, ordinal)
	if len(paths) == 0 {
		idx := ph.openHasherScope(treeType, legacy)
		ph.muted = append(ph.muted, idx)
		return idx
	}

	// Captured scopes run non-incrementally, so their completed children
	// stay a plain chunk sequence in the hasher's buffer until this scope's
	// own merkleization. The packed flag travels on: it decides how the
	// scope's basic values are laid out, not how the scope reduces. The
	// declared shape is checked here at close.
	idx := ph.openHasherScope(sszutils.TreeTypeNone|treeType&sszutils.TreeTypePacked, legacy)
	ph.scopes = append(ph.scopes, proofHasherScope{
		start:    idx,
		ordinal:  ordinal,
		treeType: treeType,
		paths:    paths,
	})
	return idx
}

// proofClose describes the merkleization variant that closed a captured
// scope, so the pruned assembly reproduces the same tree shape.
type proofClose struct {
	kind         sszutils.TreeType
	mixin        bool
	num          uint64
	limit        uint64
	activeFields []byte
}

// progressive reports whether the variant reduces to the progressive shape.
func (pc proofClose) progressive() bool {
	return pc.kind == sszutils.TreeTypeProgressive
}

// closeWrapperScope reduces the wrapper scope at idx with the variant.
func closeWrapperScope(w *Wrapper, idx int, pc proofClose) {
	switch {
	case pc.progressive() && pc.activeFields != nil:
		w.MerkleizeProgressiveWithActiveFields(idx, pc.activeFields)
	case pc.progressive() && pc.mixin:
		w.MerkleizeProgressiveWithMixin(idx, pc.num)
	case pc.progressive():
		w.MerkleizeProgressive(idx)
	case pc.mixin:
		w.MerkleizeWithMixin(idx, pc.num, pc.limit)
	default:
		w.Merkleize(idx)
	}
}

func (ph *ProofHasher) Merkleize(indx int) {
	ph.closeScope(indx, proofClose{kind: sszutils.TreeTypeNone},
		func() { ph.Hasher.Merkleize(indx) })
}

func (ph *ProofHasher) MerkleizeWithMixin(indx int, num, limit uint64) {
	ph.closeScope(indx, proofClose{kind: sszutils.TreeTypeNone, mixin: true, num: num, limit: limit},
		func() { ph.Hasher.MerkleizeWithMixin(indx, num, limit) })
}

func (ph *ProofHasher) MerkleizeProgressive(indx int) {
	ph.closeScope(indx, proofClose{kind: sszutils.TreeTypeProgressive},
		func() { ph.Hasher.MerkleizeProgressive(indx) })
}

func (ph *ProofHasher) MerkleizeProgressiveWithMixin(indx int, num uint64) {
	ph.closeScope(indx, proofClose{kind: sszutils.TreeTypeProgressive, mixin: true, num: num},
		func() { ph.Hasher.MerkleizeProgressiveWithMixin(indx, num) })
}

func (ph *ProofHasher) MerkleizeProgressiveWithActiveFields(indx int, activeFields []byte) {
	ph.closeScope(indx, proofClose{kind: sszutils.TreeTypeProgressive, mixin: true, activeFields: activeFields},
		func() { ph.Hasher.MerkleizeProgressiveWithActiveFields(indx, activeFields) })
}

// clampIndex bounds a caller-supplied scope index to the hasher's buffer, as
// the hasher does before matching it against its layers.
func (ph *ProofHasher) clampIndex(indx int) int {
	if indx < 0 {
		return 0
	}
	if end := ph.CurrentIndex(); indx > end {
		return end
	}
	return indx
}

// closeScope routes a Merkleize variant through the capture bookkeeping:
// muted subtrees just unwind, and a closing captured scope assembles its
// pruned node from its buffer region before the forwarded call collapses it.
// A reduction that matches no open scope but falls inside the current
// captured scope folds the captured children of its region into the node it
// produces, keeping the capture consistent with the buffer for legacy
// walkers that reduce a region twice. One of an empty region leaves the
// root of an empty tree as a child of its own.
func (ph *ProofHasher) closeScope(indx int, pc proofClose, fwd func()) {
	indx = ph.clampIndex(indx)
	switch {
	case len(ph.muted) > 0:
		fwd()
		if ph.muted[len(ph.muted)-1] == indx {
			ph.muted = ph.muted[:len(ph.muted)-1]
		}
	case len(ph.scopes) > 1 && ph.scopes[len(ph.scopes)-1].start == indx:
		scope := ph.scopes[len(ph.scopes)-1]
		ph.scopes = ph.scopes[:len(ph.scopes)-1]
		ph.checkShape(&scope, pc)
		// The chunk region is only readable until the forwarded call
		// collapses it.
		node := ph.assemble(&scope, ph.BufferSince(scope.start), pc)
		fwd()
		ph.registerChild(scope.ordinal, node)
	case indx >= ph.scopes[len(ph.scopes)-1].start && indx < ph.CurrentIndex():
		scope := &ph.scopes[len(ph.scopes)-1]
		first := uint64(indx-scope.start) / 32
		node := ph.assembleViaWrapper(ph.foldChildren(scope, first), ph.BufferSince(indx), pc)
		fwd()
		ph.registerChild(first, node)
	case indx == ph.CurrentIndex():
		scope := &ph.scopes[len(ph.scopes)-1]
		ordinal := ph.childOrdinal(scope)
		captured := len(ph.childPaths(scope, ordinal)) > 0
		fwd()
		if captured {
			ph.registerChild(ordinal, ph.assembleViaWrapper(nil, nil, pc))
		}
	default:
		// A reduction reaching below the scope that is still open: the
		// walker left that scope unfinished, which refuses the root on the
		// hasher.
		fwd()
	}
}

// checkShape records a captured scope reduced in a shape it was not opened
// for. The hasher runs the scope undeclared, so the check it would have made
// is made here; a scope that declared no shape accepts either reduction.
func (ph *ProofHasher) checkShape(scope *proofHasherScope, pc proofClose) {
	declared := scope.treeType &^ sszutils.TreeTypePacked
	if declared == sszutils.TreeTypeNone {
		return
	}
	if (declared == sszutils.TreeTypeProgressive) != pc.progressive() {
		ph.setCaptureErr(sszutils.ErrScopeShapeMismatch)
	}
}

// foldChildren removes the captured children at ordinal first and beyond
// from the scope and returns them keyed by their slot in the folded region.
func (ph *ProofHasher) foldChildren(scope *proofHasherScope, first uint64) map[uint64]*node {
	var folded map[uint64]*node
	for ordinal, child := range scope.childNodes {
		if ordinal < first {
			continue
		}
		if folded == nil {
			folded = make(map[uint64]*node, len(scope.childNodes))
		}
		folded[ordinal-first] = child
		delete(scope.childNodes, ordinal)
	}
	return folded
}

// registerChild records a completed child subtree's pruned node in the
// innermost captured scope. Its root chunk lands in the hasher's buffer
// through the forwarded stream itself. A nil node (a refused capture) is
// not recorded; the slot then reads from the buffer.
func (ph *ProofHasher) registerChild(ordinal uint64, child *node) {
	if child == nil {
		return
	}
	scope := &ph.scopes[len(ph.scopes)-1]
	if scope.childNodes == nil {
		scope.childNodes = make(map[uint64]*node, 1)
	}
	scope.childNodes[ordinal] = child
}

// alignRegion returns the region as full 32-byte chunks, zero-padding a
// trailing partial chunk through the scratch buffer. Engine streams close
// scopes chunk-aligned, so the copy is the exception.
func (ph *ProofHasher) alignRegion(region []byte) []byte {
	if len(region)%32 == 0 {
		return region
	}
	need := (len(region)/32 + 1) * 32
	if cap(ph.scratch) < need {
		ph.scratch = make([]byte, need)
	}
	aligned := ph.scratch[:need]
	n := copy(aligned, region)
	for i := n; i < need; i++ {
		aligned[i] = 0
	}
	return aligned
}

// assemble builds the pruned node tree of a closed captured scope from its
// buffer region, its captured children's nodes, and the merkleization
// variant that closed it.
func (ph *ProofHasher) assemble(scope *proofHasherScope, region []byte, pc proofClose) *node {
	region = ph.alignRegion(region)

	var node *node
	if pc.progressive() {
		node = ph.buildProgressive(scope, scope.progressiveSlots(), region, 0, 0)
	} else {
		chunkCount := uint64(len(region)) / 32
		depth := chunkLimitDepth(chunkCount)
		if pc.mixin && pc.limit != 0 {
			depth = chunkLimitDepth(pc.limit)
		}
		node = ph.buildPruned(scope, scope.slots(depth), region, depth, 0)
	}

	switch {
	case pc.activeFields != nil:
		mixin, err := activeFieldsNode(pc.activeFields)
		if err == nil {
			err = mixin.finalize(&ph.h)
		}
		if err != nil {
			ph.setCaptureErr(err)
			return nil
		}
		node = ph.newBranch(node, mixin)
	case pc.mixin:
		var lengthChunk [32]byte
		sszutils.MarshalUint64(lengthChunk[:0], pc.num)
		node = ph.newBranch(node, newLeaf(lengthChunk[:]))
	}
	return node
}

// buildProgressive builds the pruned progressive tree over the chunks from
// leaf slot first on: the binary tree of this level, which holds 4^level
// chunks, to the left, and the tree of the following levels to the right.
// slots holds the kept slots from first on in ascending order.
func (ph *ProofHasher) buildProgressive(scope *proofHasherScope, slots []uint64, region []byte, level int, first uint64) *node {
	if first >= uint64(len(region))/32 {
		return emptyNode(0)
	}

	next := first + uint64(1)<<(2*level)
	split, _ := slices.BinarySearch(slots, next)
	left := ph.buildPruned(scope, slots[:split], region, 2*level, first)
	right := ph.buildProgressive(scope, slots[split:], region, level+1, next)
	return ph.newBranch(left, right)
}

// assembleViaWrapper rebuilds a region through the tree wrapper, each chunk
// slot a leaf or the captured node of the child that produced it, and
// closes it with the given variant. It serves the reductions that match no
// open scope.
func (ph *ProofHasher) assembleViaWrapper(childNodes map[uint64]*node, region []byte, pc proofClose) *node {
	region = ph.alignRegion(region)
	w := NewWrapper(WithAlgorithm(ph.alg))
	idx := w.StartTree(sszutils.TreeTypeNone)
	for slot := uint64(0); slot < uint64(len(region))/32; slot++ {
		if child := childNodes[slot]; child != nil {
			w.addNode(child)
		} else {
			w.addNode(newLeaf(region[slot*32 : slot*32+32]))
		}
	}
	closeWrapperScope(w, idx, pc)
	return ph.wrapperNode(w)
}

// buildPruned builds the pruned subtree of the given height starting at leaf
// slot base: ranges containing kept slots keep their branch structure,
// everything else reduces to a single value node, and slots beyond the
// region's chunks become shared zero-padding nodes. slots holds the kept
// slots of the subtree in ascending order.
func (ph *ProofHasher) buildPruned(scope *proofHasherScope, slots []uint64, region []byte, level int, base uint64) *node {
	chunkCount := uint64(len(region)) / 32

	if len(slots) == 0 {
		if base >= chunkCount {
			return emptyNode(level)
		}
		root := ph.rangeRoot(region, base, level, chunkCount)
		return newLeaf(root[:])
	}
	if level == 0 {
		if node := scope.childNodes[base]; node != nil {
			return node
		}
		if base >= chunkCount {
			return emptyNode(0)
		}
		return newLeaf(region[base*32 : base*32+32])
	}

	mid := base + uint64(1)<<(level-1)
	split, _ := slices.BinarySearch(slots, mid)
	left := ph.buildPruned(scope, slots[:split], region, level-1, base)
	right := ph.buildPruned(scope, slots[split:], region, level-1, mid)
	return ph.newBranch(left, right)
}

// rangeRoot reduces a fully off-path chunk range to its root in batched
// level order, padding odd tails and missing levels with the zero subtree
// roots of the capture's Algorithm. A refusal of the hash function is
// recorded and refuses the root.
func (ph *ProofHasher) rangeRoot(region []byte, base uint64, level int, chunkCount uint64) [32]byte {
	if base >= chunkCount {
		return ph.h.zero[level]
	}

	// A subtree of 64 levels holds more chunks than a region can.
	count := chunkCount - base
	if level < 64 && count > uint64(1)<<level {
		count = uint64(1) << level
	}

	// One extra chunk keeps room for the odd-tail zero padding. The region
	// aliases the hasher's buffer, so the reduction runs on a copy.
	if need := (int(count) + 1) * 32; cap(ph.scratch) < need {
		ph.scratch = make([]byte, need)
	}
	buf := ph.scratch[:count*32]
	copy(buf, region[base*32:])

	zero := ph.h.zero
	for l := 0; l < level; l++ {
		if count == 1 {
			root := ph.pairRoot(buf[:32], zero[l][:])
			copy(buf[:32], root[:])
			continue
		}
		if count%2 == 1 {
			buf = ph.scratch[:(count+1)*32]
			copy(buf[count*32:], zero[l][:])
			count++
		}
		ph.setCaptureErr(ph.h.fn(buf[:count/2*32], buf[:count*32]))
		count /= 2
		buf = buf[:count*32]
	}

	return [32]byte(buf[:32])
}
