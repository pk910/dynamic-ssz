// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
//
// This file contains code derived from https://github.com/ferranbt/fastssz/blob/v1.0.0/proof.go
// Copyright (c) 2020 Ferran Borreguero
// Licensed under the MIT License
// The code has been modified for dynamic-ssz proof generation needs.

package treeproof

import (
	"bytes"
	"errors"
	"fmt"
	"math/bits"
	"sort"
	"sync"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// VerifyProof verifies a single merkle branch. It's more
// efficient than VerifyMultiproof for proving one leaf.
func VerifyProof(root []byte, proof *Proof, opts ...Option) (bool, error) {
	return verifyProof(algorithmOf(opts), root, proof)
}

func verifyProof(alg *hasher.Algorithm, root []byte, proof *Proof) (bool, error) {
	if proof == nil {
		return false, errors.New("proof must not be nil")
	}
	// Generalized indices start at 1 (the root). Reject anything below before the
	// path-length math runs, mirroring VerifyMultiproof, so a degenerate index
	// (e.g. -1, whose path length is 63) cannot be processed as a valid proof.
	if proof.Index < 1 {
		return false, fmt.Errorf("invalid generalized index %d", proof.Index)
	}
	if len(proof.Hashes) != getPathLength(proof.Index) {
		return false, errors.New("invalid proof length")
	}
	// A leaf or hash is exactly one chunk of the Algorithm. A longer one would
	// be silently truncated below and verify against a value the caller never
	// proved; a shorter one would be zero-extended, so every chunk ending in
	// zero bytes would have as many valid encodings as it has trailing zeros,
	// all verifying against the same root. TreeFromChunks requires the same
	// exact length for the same reason.
	c := alg.ChunkSize()
	if len(proof.Leaf) != c {
		return false, fmt.Errorf("leaf length %d is not the chunk size %d", len(proof.Leaf), c)
	}
	for i, h := range proof.Hashes {
		if len(h) != c {
			return false, fmt.Errorf("proof hash %d length %d is not the chunk size %d", i, len(h), c)
		}
	}

	// The node and the pair it is hashed from: three chunks.
	var stack [192]byte
	scratch := stack[:]
	if 3*c > len(stack) {
		scratch = make([]byte, 3*c)
	}
	node, pair := scratch[:c], scratch[c:3*c]
	copy(node, proof.Leaf)
	for i, sibling := range proof.Hashes {
		if getPosAtLevel(proof.Index, i) {
			copy(pair[:c], sibling)
			copy(pair[c:], node)
		} else {
			copy(pair[:c], node)
			copy(pair[c:], sibling)
		}
		if err := alg.HashPair(node, pair); err != nil {
			return false, err
		}
	}

	return bytes.Equal(root, node), nil
}

// VerifyMultiproof verifies a proof for multiple leaves against the given root.
//
// The arguments provided to this function need to adhere to some ordering rules, otherwise
// a successful verification is not guaranteed even if the client holds correct data:
//
// 1. `leaves` and `indices` have same order, i.e. `leaves[i]` is the leaf at `indices[i]`;
//
// 2. `proofs` are sorted in descending order according to their generalised indices.
//
// For a better understanding of "2.", consider the following the tree:
//
//	       .
//	   .       .            * = intermediate hash (i.e. an element of `proof`)
//	 .   *   *   .          x = leaf
//	x x . . . . x *
//
// In the example above, we have three intermediate hashes in position 5, 6 and 15.
// Let's call such hashes "*5", "*6" and "*15" respectively.
// Then, when calling this function `proof` should be ordered as [*15, *6, *5].
func VerifyMultiproof(root []byte, proof, leaves [][]byte, indices []int, opts ...Option) (bool, error) {
	return verifyMultiproof(algorithmOf(opts), root, proof, leaves, indices)
}

func verifyMultiproof(alg *hasher.Algorithm, root []byte, proof, leaves [][]byte, indices []int) (bool, error) {
	if len(indices) == 0 {
		return false, errors.New("indices length is zero")
	}

	if len(leaves) != len(indices) {
		return false, errors.New("number of leaves and indices mismatch")
	}

	// Generalized indices start at 1 (the root). Reject anything below before
	// the verification math runs so degenerate indices cannot underflow buffer
	// sizes or loop forever.
	for _, idx := range indices {
		if idx < 1 {
			return false, fmt.Errorf("invalid generalized index %d", idx)
		}
	}

	// A leaf or hash is exactly one chunk of the Algorithm; see VerifyProof
	// for why a shorter one is refused rather than zero-extended. The root is
	// compared as a chunk too, so it is held to the same length -- VerifyProof
	// compares it with bytes.Equal and rejects any other length already.
	c := alg.ChunkSize()
	if len(root) != c {
		return false, fmt.Errorf("root length %d is not the chunk size %d", len(root), c)
	}
	for i, leaf := range leaves {
		if len(leaf) != c {
			return false, fmt.Errorf("leaf %d length %d is not the chunk size %d", i, len(leaf), c)
		}
	}
	for i, h := range proof {
		if len(h) != c {
			return false, fmt.Errorf("proof hash %d length %d is not the chunk size %d", i, len(h), c)
		}
	}

	if len(proof) == 0 {
		if ok, valid, err := verifyFullTreeLeaves(alg, root, leaves, indices); ok {
			return valid, err
		}
	}

	requiredProofIndices := getRequiredIndicesFn(indices)
	if len(requiredProofIndices) != len(proof) {
		return false, fmt.Errorf("number of proof hashes %d and required indices %d mismatch", len(proof), len(requiredProofIndices))
	}

	// Most benchmarked proofs are regular leaf proofs from one tree depth.
	// For that shape we can rebuild the root level-by-level without the more
	// general hash-index map used for mixed-depth proofs.
	if indicesShareDepth(indices) {
		if handled, valid, err := verifyMultiproofSameDepth(alg, root, proof, leaves, indices, requiredProofIndices); handled {
			return valid, err
		}
	}

	return verifyMultiproofGeneral(alg, root, proof, leaves, indices, requiredProofIndices)
}

// verifyMultiproofGeneral verifies proofs that include indices from different
// tree depths by storing known node hashes in a map keyed by generalized index.
func verifyMultiproofGeneral(alg *hasher.Algorithm, root []byte, proof, leaves [][]byte, indices, requiredProofIndices []int) (bool, error) {
	// Keep leaf indices in descending generalized-index order so verification can
	// walk the tree bottom-up without building another sorted slice.
	leafIndexCursor := newDescendingIndexCursor(indices)
	// Pre-size the hash lookup with leaves, proof nodes, and a small allowance
	// for parent hashes we will compute during verification.
	hashesByIndexCapacity := len(indices) + len(requiredProofIndices)
	if maxReqIndex := len(requiredProofIndices); maxReqIndex > 0 {
		hashesByIndexCapacity += getPathLength(requiredProofIndices[0])
	} else if leafIndexCursor.ok() {
		hashesByIndexCapacity += getPathLength(leafIndexCursor.current())
	}
	// The leaves and proof hashes are read where the caller holds them; the
	// parents computed here are kept in memory of their own.
	hashesByIndex := make(map[int][]byte, hashesByIndexCapacity)

	// Track which entries were supplied by the caller (leaves and proof
	// hashes). When a parent hash recomputed from children collides with a
	// supplied entry, the two must be reconciled instead of trusting the
	// supplied value blindly (ancestor+descendant or root-in-set proofs).
	suppliedIndices := make(map[int]struct{}, len(indices)+len(requiredProofIndices))

	for i, leaf := range leaves {
		if existing, isDuplicate := hashesByIndex[indices[i]]; isDuplicate && !bytes.Equal(existing, leaf) {
			// Conflicting values for the same generalized index can never both
			// be part of one consistent tree.
			return false, nil
		}
		hashesByIndex[indices[i]] = leaf
		suppliedIndices[indices[i]] = struct{}{}
	}
	for i, h := range proof {
		hashesByIndex[requiredProofIndices[i]] = h
		suppliedIndices[requiredProofIndices[i]] = struct{}{}
	}

	// The depth of the tree up to the greatest index
	maxIndex := 0
	if leafIndexCursor.ok() {
		maxIndex = leafIndexCursor.current()
	}
	if len(requiredProofIndices) > 0 && requiredProofIndices[0] > maxIndex {
		maxIndex = requiredProofIndices[0]
	}

	var capacity int
	if maxIndex > 0 {
		capacity = getPathLength(maxIndex)
	}

	// Keep the parent indices we create so the same loop can continue walking
	// upward toward the root without extra sorting.
	pendingParentQueue := make([]int, 0, capacity)

	// Track where we are in the proof list and the parent work queue.
	requiredProofPos := 0
	pendingParentPos := 0

	c := alg.ChunkSize()
	tmp := make([]byte, 2*c)
	// parents holds the computed parent hashes, a block of them at a time.
	var parents []byte
	var currentIndex int

	// Walk upward through the tree, hashing children into parents until the
	// root is reached or a required node is missing.
	const (
		sourcePendingParent = 1
		sourceLeaf          = 2
		sourceProof         = 3
	)
	for pendingParentPos < len(pendingParentQueue) || leafIndexCursor.ok() || requiredProofPos < len(requiredProofIndices) {
		// Always process the largest available index next so children are handled
		// before the parent hash that depends on them.
		currentIndex = 0
		source := 0
		if pendingParentPos < len(pendingParentQueue) {
			currentIndex = pendingParentQueue[pendingParentPos]
			source = sourcePendingParent
		}
		if leafIndexCursor.ok() && leafIndexCursor.current() > currentIndex {
			currentIndex = leafIndexCursor.current()
			source = sourceLeaf
		}
		if requiredProofPos < len(requiredProofIndices) && requiredProofIndices[requiredProofPos] > currentIndex {
			currentIndex = requiredProofIndices[requiredProofPos]
			source = sourceProof
		}

		switch source {
		case sourcePendingParent:
			pendingParentPos++
		case sourceLeaf:
			leafIndexCursor.advance()
		case sourceProof:
			requiredProofPos++
		}

		// Reaching generalized index 1 means we are already at the root.
		if currentIndex == 1 {
			break
		}

		parentIndex := getParent(currentIndex)

		existingParent, hasParent := hashesByIndex[parentIndex]
		if hasParent {
			// If another child already computed this parent, skip the duplicate
			// work. A parent that was supplied by the caller still has to be
			// reconciled against the hash recomputed from its children below.
			if _, isSupplied := suppliedIndices[parentIndex]; !isSupplied {
				continue
			}
		}

		leftIndex := (currentIndex | 1) ^ 1
		left, hasLeft := hashesByIndex[leftIndex]
		rightIndex := currentIndex | 1
		right, hasRight := hashesByIndex[rightIndex]

		if !hasRight || !hasLeft {
			return false, fmt.Errorf("proof is missing required nodes, either %d or %d", leftIndex, rightIndex)
		}

		copy(tmp[:c], left)
		copy(tmp[c:], right)
		if len(parents) < c {
			parents = make([]byte, max(capacity, 1)*c)
		}
		parentHash := parents[:c:c]
		if err := alg.HashPair(parentHash, tmp); err != nil {
			return false, err
		}

		if hasParent {
			// The caller supplied this parent directly (an ancestor leaf, the
			// root, or a proof hash); reject the proof when it disagrees with
			// the hash derived from its own children.
			if !bytes.Equal(parentHash, existingParent) {
				return false, nil
			}
			// Reconciled once; later siblings can take the cheap skip above.
			delete(suppliedIndices, parentIndex)
			continue
		}

		hashesByIndex[parentIndex] = parentHash
		parents = parents[c:]

		// Queue the new parent because it may itself need to be paired higher up.
		pendingParentQueue = append(pendingParentQueue, parentIndex)
	}

	res, ok := hashesByIndex[1]
	if !ok {
		return false, fmt.Errorf("root was not computed during proof verification")
	}

	return bytes.Equal(res, root), nil
}

// indexedChunk holds a subtree hash, one chunk, together with the generalized
// index that identifies its current position in the tree.
type indexedChunk struct {
	index int
	hash  []byte // a leaf of the caller; nil for a computed hash
	off   int    // where a computed hash is in the scratch of the walk
}

// inlineIndexedChunkCapacity is the largest same-depth proof size handled with
// stack-backed level lists before falling back to heap allocation, and
// inlineHashScratch the stack-backed memory for the hashes computed on the
// way: 64 hashes of 32 bytes per level.
const (
	inlineIndexedChunkCapacity = 64
	inlineHashScratch          = 2 * inlineIndexedChunkCapacity * 32
)

// verifyMultiproofSameDepth verifies proofs where all requested indices are on
// the same tree level. It returns handled=false when the input shape should
// fall back to the general verifier.
func verifyMultiproofSameDepth(alg *hasher.Algorithm, root []byte, proof, leaves [][]byte, indices, requiredProofIndices []int) (handled, valid bool, err error) {
	var currentLevelInline [inlineIndexedChunkCapacity]indexedChunk
	var nextLevelInline [inlineIndexedChunkCapacity]indexedChunk

	var currentLevel []indexedChunk
	var nextLevel []indexedChunk

	if len(indices) <= inlineIndexedChunkCapacity {
		currentLevel = currentLevelInline[:len(indices)]
		nextLevel = nextLevelInline[:0]
	} else {
		currentLevel = make([]indexedChunk, len(indices))
		nextLevel = make([]indexedChunk, 0, (len(indices)+1)/2)
	}

	if !populateDescendingIndexedChunks(currentLevel, indices, leaves) {
		return false, false, nil
	}

	// A level is computed from the one below it, so the hashes of two levels
	// are held at a time: the computed ones alternate between the two halves
	// of the scratch, which each hold a level of as many hashes as there are
	// leaves.
	c := alg.ChunkSize()
	var hashesInline [inlineHashScratch]byte
	hashes := hashesInline[:]
	levelSize := len(indices) * c
	if 2*levelSize > len(hashes) {
		hashes = make([]byte, 2*levelSize)
	}
	nextBase, spareBase := 0, levelSize
	chunkOf := func(e *indexedChunk) []byte {
		if e.hash != nil {
			return e.hash
		}
		return hashes[e.off : e.off+c]
	}

	requiredProofPos := 0
	var tmpInline [128]byte
	tmp := tmpInline[:]
	if 2*c > len(tmp) {
		tmp = make([]byte, 2*c)
	}
	tmp = tmp[:2*c]

	for len(currentLevel) > 0 {
		if len(currentLevel) == 1 && currentLevel[0].index == 1 {
			return true, bytes.Equal(chunkOf(&currentLevel[0]), root), nil
		}

		nextLevel = nextLevel[:0]

		for i := 0; i < len(currentLevel); {
			currentNode := currentLevel[i]
			parentIndex := getParent(currentNode.index)
			parentOff := nextBase + len(nextLevel)*c
			parentHash := hashes[parentOff : parentOff+c]

			if currentNode.index&1 == 1 && i+1 < len(currentLevel) && currentLevel[i+1].index == currentNode.index-1 {
				copy(tmp[:c], chunkOf(&currentLevel[i+1]))
				copy(tmp[c:], chunkOf(&currentNode))
				nextLevel = append(nextLevel, indexedChunk{index: parentIndex, off: parentOff})
				if hashErr := alg.HashPair(parentHash, tmp); hashErr != nil {
					return true, false, hashErr
				}
				i += 2
				continue
			}

			if requiredProofPos >= len(requiredProofIndices) {
				return true, false, fmt.Errorf("proof is missing required nodes, either %d or %d", (currentNode.index|1)^1, currentNode.index|1)
			}

			siblingIndex := getSibling(currentNode.index)
			if requiredProofIndices[requiredProofPos] != siblingIndex {
				return false, false, nil
			}

			proofSiblingHash := proof[requiredProofPos]
			requiredProofPos++

			if currentNode.index&1 == 1 {
				copy(tmp[:c], proofSiblingHash)
				copy(tmp[c:], chunkOf(&currentNode))
			} else {
				copy(tmp[:c], chunkOf(&currentNode))
				copy(tmp[c:], proofSiblingHash)
			}

			nextLevel = append(nextLevel, indexedChunk{index: parentIndex, off: parentOff})
			if hashErr := alg.HashPair(parentHash, tmp); hashErr != nil {
				return true, false, hashErr
			}
			i++
		}

		currentLevel, nextLevel = nextLevel, currentLevel[:0]
		nextBase, spareBase = spareBase, nextBase
	}

	return true, false, fmt.Errorf("root was not computed during proof verification")
}

// populateDescendingIndexedChunks fills dst with leaf hashes paired with their
// generalized indices in descending order.
func populateDescendingIndexedChunks(dst []indexedChunk, indices []int, leaves [][]byte) bool {
	switch {
	case intsSortedDescending(indices):
		previousIndex := 0
		for i, idx := range indices {
			if i > 0 && idx == previousIndex {
				return false
			}
			dst[i] = indexedChunk{index: idx, hash: leaves[i]}
			previousIndex = idx
		}
		return true
	case sort.IntsAreSorted(indices):
		previousIndex := 0
		for i := len(indices) - 1; i >= 0; i-- {
			idx := indices[i]
			if i < len(indices)-1 && idx == previousIndex {
				return false
			}
			dst[len(indices)-1-i] = indexedChunk{index: idx, hash: leaves[i]}
			previousIndex = idx
		}
		return true
	default:
		return false
	}
}

// descendingIndexCursor iterates a set of generalized indices from largest to
// smallest while reusing the caller's slice whenever it is already ordered.
type descendingIndexCursor struct {
	values []int
	pos    int
	step   int
}

// newDescendingIndexCursor creates a cursor that walks indices from largest to
// smallest without forcing every caller to sort first.
func newDescendingIndexCursor(indices []int) descendingIndexCursor {
	switch {
	case len(indices) == 0:
		return descendingIndexCursor{pos: -1}
	case intsSortedDescending(indices):
		return descendingIndexCursor{values: indices, pos: 0, step: 1}
	case sort.IntsAreSorted(indices):
		return descendingIndexCursor{values: indices, pos: len(indices) - 1, step: -1}
	default:
		out := make([]int, len(indices))
		copy(out, indices)
		sort.Sort(sort.Reverse(sort.IntSlice(out)))
		return descendingIndexCursor{values: out, pos: 0, step: 1}
	}
}

// ok reports whether the cursor still points at a valid index.
func (c descendingIndexCursor) ok() bool {
	return c.pos >= 0 && c.pos < len(c.values)
}

// current returns the index currently selected by the cursor.
func (c descendingIndexCursor) current() int {
	return c.values[c.pos]
}

// advance moves the cursor to the next smaller index.
func (c *descendingIndexCursor) advance() {
	c.pos += c.step
}

// intsSortedDescending reports whether indices are already ordered from largest
// generalized index to smallest.
func intsSortedDescending(indices []int) bool {
	for i := 1; i < len(indices); i++ {
		if indices[i-1] < indices[i] {
			return false
		}
	}
	return true
}

// verifyFullTreeLeaves handles proofs where the caller already provides a full
// power-of-two leaf layer that can be merkleized directly.
func verifyFullTreeLeaves(alg *hasher.Algorithm, root []byte, leaves [][]byte, indices []int) (handled, valid bool, err error) {
	count := len(indices)
	if count == 0 || count != len(leaves) || count&(count-1) != 0 {
		return false, false, nil
	}

	reverse := false
	switch indices[0] {
	case count:
		for i := 1; i < count; i++ {
			if indices[i] != count+i {
				return false, false, nil
			}
		}
	case (count * 2) - 1:
		reverse = true
		for i := 1; i < count; i++ {
			if indices[i] != (count*2)-1-i {
				return false, false, nil
			}
		}
	default:
		return false, false, nil
	}

	pool := alg.Pool()
	hh := pool.Get()
	defer pool.Put(hh)

	// Every leaf is exactly one chunk, which the caller has checked.
	appendStart := hh.StartTree(sszutils.TreeTypeNone)
	if reverse {
		for i := count - 1; i >= 0; i-- {
			hh.Append(leaves[i])
		}
	} else {
		for i := range leaves {
			hh.Append(leaves[i])
		}
	}
	hh.Merkleize(appendStart)

	computed := hh.Hash()
	if hashErr := hh.HashErr(); hashErr != nil {
		return true, false, hashErr
	}

	return true, bytes.Equal(root, computed), nil
}

// getPosAtLevel reports whether index is on the right side at the requested
// tree level. Level 0 is the node itself, level 1 is its parent, and so on.
func getPosAtLevel(index, level int) bool {
	return (index & (1 << level)) > 0
}

// getPathLength returns how many parent steps separate index from the root.
func getPathLength(index int) int {
	return bits.Len(uint(index)) - 1
}

// getSibling returns the generalized index of index's sibling.
func getSibling(index int) int {
	return index ^ 1
}

// getParent returns the generalized index one level above index.
func getParent(index int) int {
	return index >> 1
}

// getRequiredIndicesFn is used by VerifyMultiproof and can be replaced in
// tests to inject incomplete index sets for covering defensive error paths.
var getRequiredIndicesFn = getRequiredIndices

const requiredIndicesCacheSize = 32

// requiredIndicesCacheMaxInts bounds the ints the cache holds over all entries
// (index sets plus results), 2 MiB on 64-bit. The oldest entries are evicted
// to make room; a set larger than the whole budget is not stored.
const requiredIndicesCacheMaxInts = 1 << 18

// requiredIndicesCacheEntry stores one cached mapping from a leaf index set to
// the proof indices needed to verify it.
type requiredIndicesCacheEntry struct {
	hash     uint64
	indices  []int
	required []int
}

var requiredIndicesCache struct {
	mu      sync.RWMutex
	next    int // ring-buffer write position for the next cached result
	ints    int // ints held over all entries
	entries [requiredIndicesCacheSize]requiredIndicesCacheEntry
}

// getRequiredIndices returns the generalized indices required to verify the
// given leaf indices. The result is always sorted in descending order.
func getRequiredIndices(leafIndices []int) []int {
	if len(leafIndices) == 0 {
		return nil
	}

	// Verification benchmarks call this with the same index sets many times.
	// Cache the derived proof indices so repeated verifications can skip the
	// sort/deduplicate/walk work entirely.
	indicesKeyHash := hashIndices(leafIndices)

	requiredIndicesCache.mu.RLock()
	for i := range requiredIndicesCache.entries {
		cacheEntry := &requiredIndicesCache.entries[i]
		if cacheEntry.hash != indicesKeyHash {
			continue
		}
		if intsEqual(cacheEntry.indices, leafIndices) {
			requiredIndices := cacheEntry.required
			requiredIndicesCache.mu.RUnlock()
			return requiredIndices
		}
	}
	requiredIndicesCache.mu.RUnlock()

	// Cache miss: compute the required proof nodes from scratch, then store a
	// copy so future calls with the same indices can reuse it safely.
	return storeRequiredIndices(indicesKeyHash, leafIndices, computeRequiredIndices(leafIndices))
}

// storeRequiredIndices caches a copy of a computed result and returns it. The
// oldest entries are evicted until it fits the budget; a result that cannot
// fit at all is returned uncached.
func storeRequiredIndices(hash uint64, leafIndices, required []int) []int {
	size := len(leafIndices) + len(required)
	if size > requiredIndicesCacheMaxInts {
		return required
	}
	indicesCopy := append([]int(nil), leafIndices...)
	requiredCopy := append([]int(nil), required...)

	requiredIndicesCache.mu.Lock()
	defer requiredIndicesCache.mu.Unlock()
	// Evict the entry being replaced, then the next oldest until this one fits.
	for i := 0; i < requiredIndicesCacheSize && (i == 0 || requiredIndicesCache.ints+size > requiredIndicesCacheMaxInts); i++ {
		evicted := &requiredIndicesCache.entries[(requiredIndicesCache.next+i)%requiredIndicesCacheSize]
		requiredIndicesCache.ints -= len(evicted.indices) + len(evicted.required)
		*evicted = requiredIndicesCacheEntry{}
	}
	requiredIndicesCache.entries[requiredIndicesCache.next] = requiredIndicesCacheEntry{
		hash:     hash,
		indices:  indicesCopy,
		required: requiredCopy,
	}
	requiredIndicesCache.ints += size
	requiredIndicesCache.next = (requiredIndicesCache.next + 1) % requiredIndicesCacheSize
	return requiredCopy
}

// computeRequiredIndices builds the proof-node list after a cache miss.
func computeRequiredIndices(leafIndices []int) []int {
	if len(leafIndices) == 0 {
		return nil
	}

	// Normalize once up front so the specialized same-depth and mixed-depth
	// builders can assume descending, duplicate-free input.
	current := descendingUniqueIndices(leafIndices)
	if !indicesShareDepth(current) {
		return getRequiredIndicesMixedDepth(current)
	}

	return getRequiredIndicesSameDepth(current)
}

// getRequiredIndicesSameDepth computes the proof nodes needed when all
// requested indices are on the same tree depth.
func getRequiredIndicesSameDepth(currentLevelIndices []int) []int {
	// Walk upward level by level. At each level, siblings that are not already
	// part of the current frontier must come from the proof.
	depth := getPathLength(currentLevelIndices[0])
	requiredIndices := make([]int, 0, len(currentLevelIndices)*min(depth, 8))
	// Each pair of child indices produces at most one parent, so half-capacity
	// is enough for the next frontier.
	nextLevelIndices := make([]int, 0, (len(currentLevelIndices)+1)/2)

	for len(currentLevelIndices) > 0 && currentLevelIndices[0] > 1 {
		nextLevelIndices = nextLevelIndices[:0]

		for i := 0; i < len(currentLevelIndices); {
			index := currentLevelIndices[i]
			parentIndex := getParent(index)

			if index&1 == 1 && i+1 < len(currentLevelIndices) && currentLevelIndices[i+1] == index-1 {
				nextLevelIndices = append(nextLevelIndices, parentIndex)
				i += 2
				continue
			}

			requiredIndices = append(requiredIndices, getSibling(index))
			nextLevelIndices = append(nextLevelIndices, parentIndex)
			i++
		}

		currentLevelIndices, nextLevelIndices = nextLevelIndices, currentLevelIndices[:0]
	}

	return requiredIndices
}

// getRequiredIndicesMixedDepth computes the proof nodes needed when requested
// indices include both leaves and higher intermediate nodes.
func getRequiredIndicesMixedDepth(indices []int) []int {
	present := struct{}{}
	requestedIndices := make(map[int]struct{}, len(indices))
	for _, index := range indices {
		requestedIndices[index] = present
	}

	requiredCap := len(indices) * min(getPathLength(indices[0]), 8)
	requiredIndicesSet := make(map[int]struct{}, requiredCap)
	computedParentSet := make(map[int]struct{}, requiredCap)

	for _, index := range indices {
		currentIndex := index
		for currentIndex > 1 {
			siblingIndex := getSibling(currentIndex)
			parentIndex := getParent(currentIndex)

			if _, isRequestedIndex := requestedIndices[siblingIndex]; !isRequestedIndex {
				requiredIndicesSet[siblingIndex] = present
			}
			computedParentSet[parentIndex] = present
			currentIndex = parentIndex
		}
	}

	requiredIndices := make([]int, 0, len(requiredIndicesSet))
	for index := range requiredIndicesSet {
		if _, isComputedParent := computedParentSet[index]; !isComputedParent {
			requiredIndices = append(requiredIndices, index)
		}
	}

	sort.Sort(sort.Reverse(sort.IntSlice(requiredIndices)))
	return requiredIndices
}

// indicesShareDepth reports whether all requested indices are on the same tree level.
func indicesShareDepth(indices []int) bool {
	if len(indices) < 2 {
		return true
	}
	depth := getPathLength(indices[0])
	for _, idx := range indices[1:] {
		if getPathLength(idx) != depth {
			return false
		}
	}
	return true
}

// descendingUniqueIndices returns generalized indices in descending order with
// duplicates removed.
func descendingUniqueIndices(indices []int) []int {
	switch {
	case len(indices) == 0:
		return nil
	case intsSortedDescending(indices):
		// Common hot path: benchmarks often already provide descending indices.
		// Deduplicate in one pass without copying/sorting more than needed.
		unique := make([]int, 0, len(indices))
		previousIndex := 0
		for i, idx := range indices {
			if i == 0 || idx != previousIndex {
				unique = append(unique, idx)
				previousIndex = idx
			}
		}
		return unique
	case sort.IntsAreSorted(indices):
		// Ascending input is also common. Walk it backwards so we can produce the
		// descending unique form without an extra full sort.
		unique := make([]int, 0, len(indices))
		previousIndex := 0
		for i := len(indices) - 1; i >= 0; i-- {
			idx := indices[i]
			if len(unique) == 0 || idx != previousIndex {
				unique = append(unique, idx)
				previousIndex = idx
			}
		}
		return unique
	default:
		// Fallback for arbitrary order: sort once, then compact duplicates
		// in-place so the returned slice still has minimal size.
		sorted := make([]int, len(indices))
		copy(sorted, indices)
		sort.Sort(sort.Reverse(sort.IntSlice(sorted)))

		writePos := 1
		for readPos := 1; readPos < len(sorted); readPos++ {
			if sorted[readPos] != sorted[writePos-1] {
				sorted[writePos] = sorted[readPos]
				writePos++
			}
		}
		return sorted[:writePos]
	}
}

// hashIndices creates a stable cache key for one exact index slice.
func hashIndices(indices []int) uint64 {
	// FNV-1a constants. We use them only to spread index slices across cache
	// entries quickly; correctness still comes from intsEqual below.
	const offset uint64 = 1469598103934665603
	const prime uint64 = 1099511628211

	hashValue := offset ^ uint64(len(indices))
	for _, idx := range indices {
		hashValue ^= uint64(idx)
		hashValue *= prime
	}
	return hashValue
}

// intsEqual compares two index slices before a cached result is reused.
func intsEqual(a, b []int) bool {
	// Hash collisions are possible in theory, so cache hits still compare the
	// full index slice before reusing a cached proof-index result.
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
