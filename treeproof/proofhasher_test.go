// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package treeproof

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// proofHasherStream drives every HashWalker method the engines emit: two
// nested scopes, one Index-opened scope, chunk appends of all widths, and
// the Put-style subtree calls.
func proofHasherStream(hh sszutils.HashWalker) {
	root := hh.StartTree(sszutils.TreeTypeNone)

	// child 0: a scope with mixed appends
	inner := hh.StartTree(sszutils.TreeTypeNone)
	hh.AppendUint64(1)
	hh.AppendUint32(2)
	hh.AppendUint16(3)
	hh.AppendUint8(4)
	hh.AppendBool(true)
	hh.FillUpTo32()
	hh.Append([]byte{9, 9})
	hh.FillUpTo32()
	hh.AppendBytes32([]byte{5, 6, 7})
	hh.Merkleize(inner)

	// child 1: an Index-opened scope (legacy style)
	legacy := hh.Index()
	hh.PutUint64(11)
	hh.PutUint32(12)
	hh.Merkleize(legacy)

	// children 2..8: single-chunk puts and subtree puts
	hh.PutBool(true)
	hh.PutUint8(21)
	hh.PutUint16(22)
	hh.PutUint64(23)
	hh.PutBytes([]byte{1, 2, 3})
	hh.PutBytes(bytes.Repeat([]byte{7}, 96))
	hh.PutBitlist([]byte{0xaa, 0x01}, 64)

	// child 9: a list scope with a mixin; elements carry a subtree put so
	// muted regions exercise the subtree-put path too
	list := hh.StartTree(sszutils.TreeTypeBinary)
	for i := range 5 {
		elem := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutUint64(uint64(100 + i))
		hh.PutUint64(uint64(200 + i))
		hh.PutBitlist([]byte{byte(i), 0x01}, 32)
		hh.Merkleize(elem)
		hh.Collapse()
	}
	hh.MerkleizeWithMixin(list, 5, 8)

	// child 10: a progressive scope (retained whole by any schedule) with a
	// nested plain-progressive subscope
	prog := hh.StartTree(sszutils.TreeTypeProgressive)
	nested := hh.StartTree(sszutils.TreeTypeProgressive)
	hh.PutUint64(30)
	hh.MerkleizeProgressive(nested)
	hh.PutUint64(31)
	hh.PutUint64(32)
	hh.PutUint64(33)
	hh.MerkleizeProgressiveWithMixin(prog, 3)

	// child 11: a uint64 array subtree and a root vector subtree
	hh.PutUint64Array([]uint64{41, 42, 43}, 16)
	roots := [][]byte{bytes.Repeat([]byte{3}, 32), bytes.Repeat([]byte{4}, 32)}
	if rv, ok := hh.(interface {
		PutRootVector(b [][]byte, maxCapacity ...uint64) error
	}); ok {
		if err := rv.PutRootVector(roots, 8); err != nil {
			panic(err)
		}
	} else {
		// The tree wrapper has no PutRootVector; replay the same structure.
		idx := hh.Index()
		for _, r := range roots {
			hh.AppendBytes32(r)
		}
		hh.MerkleizeWithMixin(idx, uint64(len(roots)), sszutils.CalculateLimit(8, uint64(len(roots)), 32))
	}

	// children 12..13: a progressive bitlist subtree and an uncapped root
	// vector subtree
	hh.PutProgressiveBitlist([]byte{0x3c, 0x01})
	roots2 := [][]byte{bytes.Repeat([]byte{5}, 32)}
	if rv, ok := hh.(interface {
		PutRootVector(b [][]byte, maxCapacity ...uint64) error
	}); ok {
		if err := rv.PutRootVector(roots2); err != nil {
			panic(err)
		}
	} else {
		idx := hh.Index()
		hh.AppendBytes32(roots2[0])
		hh.Merkleize(idx)
	}

	hh.Merkleize(root)
}

// newTestProofHasher returns a ProofHasher for the given generalized indices.
func newTestProofHasher(t *testing.T, hh *hasher.Hasher, gindices ...int) *ProofHasher {
	t.Helper()
	ph, err := NewProofHasher(gindices, hh)
	if err != nil {
		t.Fatalf("NewProofHasher: %v", err)
	}
	return ph
}

// streamProofTree drives the stream through a ProofHasher of the given
// Algorithm for the given generalized indices and returns the pruned tree.
func streamProofTree(t *testing.T, alg *hasher.Algorithm, stream func(hh sszutils.HashWalker), gindices ...int) *Node {
	t.Helper()
	hh := alg.Pool().Get()
	defer alg.Pool().Put(hh)
	ph := newTestProofHasher(t, hh, gindices...)
	stream(ph)
	tree, err := ph.ProofTree()
	if err != nil {
		t.Fatalf("ProofTree for %v: %v", gindices, err)
	}
	return tree
}

// collectStreamGindices collects the generalized index of every node of the
// tree, and of the two positions below every leaf.
func collectStreamGindices(node *Node, gindex int, nodes, below *[]int) {
	*nodes = append(*nodes, gindex)
	if node.IsLeaf() {
		*below = append(*below, gindex*2, gindex*2+1)
		return
	}
	collectStreamGindices(node.Left(), gindex*2, nodes, below)
	collectStreamGindices(node.Right(), gindex*2+1, nodes, below)
}

func assertSameProof(t *testing.T, gindex int, want, got *Proof) {
	t.Helper()
	if !bytes.Equal(got.Leaf, want.Leaf) {
		t.Fatalf("gindex %d: leaf = %x, want %x", gindex, got.Leaf, want.Leaf)
	}
	if len(got.Hashes) != len(want.Hashes) {
		t.Fatalf("gindex %d: %d hashes, want %d", gindex, len(got.Hashes), len(want.Hashes))
	}
	for i := range got.Hashes {
		if !bytes.Equal(got.Hashes[i], want.Hashes[i]) {
			t.Fatalf("gindex %d: hash %d mismatch", gindex, i)
		}
	}
}

// assertStreamProofs compares the capture with the tree a Wrapper builds from
// the same stream: for every generalized index of that tree and for the
// positions below its leaves, each asked for on its own, the pruned tree
// proves what the full tree proves and refuses what it refuses; and asked
// for all at once, it proves every one of them.
func assertStreamProofs(t *testing.T, alg *hasher.Algorithm, stream func(hh sszutils.HashWalker)) {
	t.Helper()

	ref := NewWrapper(WithAlgorithm(alg))
	stream(ref)
	refTree, err := ref.Root()
	if err != nil {
		t.Fatalf("reference Root: %v", err)
	}
	refRoot := refTree.Hash()

	var nodes, below []int
	collectStreamGindices(refTree, 1, &nodes, &below)

	check := func(pruned *Node, gindex int) {
		t.Helper()
		if pruned.Algorithm() != alg {
			t.Fatal("the pruned tree is not a tree of the hasher's Algorithm")
		}
		if !bytes.Equal(pruned.Hash(), refRoot) {
			t.Fatalf("gindex %d: pruned root = %x, want %x", gindex, pruned.Hash(), refRoot)
		}
		want, refErr := refTree.Prove(gindex)
		got, err := pruned.Prove(gindex)
		if refErr != nil {
			if err == nil {
				t.Fatalf("gindex %d: the full tree refuses (%v), the pruned tree proves", gindex, refErr)
			}
			return
		}
		if err != nil {
			t.Fatalf("gindex %d: %v", gindex, err)
		}
		assertSameProof(t, gindex, want, got)
		if ok, verifyErr := VerifyProof(refRoot, got, WithAlgorithm(alg)); verifyErr != nil || !ok {
			t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
		}
	}

	for _, gindex := range append(nodes, below...) {
		check(streamProofTree(t, alg, stream, gindex), gindex)
	}
	all := streamProofTree(t, alg, stream, nodes...)
	for _, gindex := range nodes {
		check(all, gindex)
	}
}

// The pruned tree must reproduce the full wrapper tree's root and proofs for
// every generalized index, across all capture states: captured scopes, muted
// subtrees and Put-style subtree children. It is a tree of the hasher's
// Algorithm, under every Algorithm.
func TestProofHasherStreamParity(t *testing.T) {
	for name, alg := range testAlgorithms(t) {
		t.Run(name, func(t *testing.T) {
			assertStreamProofs(t, alg, proofHasherStream)
		})
	}

	// A proof verifies under the Algorithm of its tree and under no other.
	custom := customAlgorithm(t, 0x01, nil)
	tree := streamProofTree(t, custom, proofHasherStream, 17)
	proof, err := tree.Prove(17)
	if err != nil {
		t.Fatalf("Prove: %v", err)
	}
	if ok, _ := VerifyProof(tree.Hash(), proof, WithAlgorithm(hasher.SHA256)); ok {
		t.Fatal("the proof verifies under another hash")
	}
}

// Generalized indices below 1 name no node.
func TestNewProofHasherInvalidIndex(t *testing.T) {
	for _, gindex := range []int{0, -1} {
		if _, err := NewProofHasher([]int{2, gindex}, hasher.NewHasher()); !errors.Is(err, sszutils.ErrInvalidValueRange) {
			t.Errorf("gindex %d: err = %v, want ErrInvalidValueRange", gindex, err)
		}
	}
}

// An Algorithm whose hash could not be identified has no zero subtree roots:
// the capture stays out of the walk and the root is refused with what the
// function reported.
func TestProofHasherUnidentifiedAlgorithm(t *testing.T) {
	hh := hasher.NewHasherWithHashFn(func(_, _ []byte) error { return errBackendRefused }) //nolint:staticcheck // the hook that derives an Algorithm of no known hash
	ph := newTestProofHasher(t, hh, 2, 17)
	proofHasherStream(ph)
	if !errors.Is(ph.HashErr(), errBackendRefused) {
		t.Fatalf("HashErr = %v, want the refusal", ph.HashErr())
	}
	if _, err := ph.ProofTree(); !errors.Is(err, errBackendRefused) {
		t.Fatalf("ProofTree error = %v, want the refusal", err)
	}
}

// ProofTree reports the walk's failure modes: a stream that never produced a
// root, and a capture diverging from the hasher root.
func TestProofHasherProofTreeErrors(t *testing.T) {
	hh := hasher.FastHasherPool.Get()
	defer hasher.FastHasherPool.Put(hh)

	// No content at all: HashRoot fails.
	ph := newTestProofHasher(t, hh, 2)
	if _, err := ph.ProofTree(); err == nil {
		t.Fatal("expected error for empty stream")
	}

	// A bare chunk without any scope: served as a leaf.
	hh.Reset()
	ph = newTestProofHasher(t, hh, 2)
	ph.PutUint64(7)
	tree, err := ph.ProofTree()
	if err != nil {
		t.Fatalf("ProofTree: %v", err)
	}
	if !tree.IsLeaf() {
		t.Fatal("expected leaf tree for bare chunk")
	}

	// A corrupted captured node diverges from the hasher root.
	hh.Reset()
	ph = newTestProofHasher(t, hh, 2)
	idx := ph.StartTree(sszutils.TreeTypeNone)
	ph.PutUint64(7)
	ph.PutUint64(8)
	ph.Merkleize(idx)
	ph.scopes[0].childNodes[0].value[0] ^= 0xff
	if _, err := ph.ProofTree(); err == nil {
		t.Fatal("expected divergence error for corrupted capture")
	}
}

// rangeRoot pads odd tails and missing levels with the zero subtree roots of
// the capture's Algorithm, and records a refusal of its hash function.
func TestProofHasherRangeRoot(t *testing.T) {
	shadow := bytes.Repeat([]byte{1}, 3*32)

	for name, alg := range testAlgorithms(t) {
		t.Run(name, func(t *testing.T) {
			ph := newTestProofHasher(t, hasher.NewHasherWithAlgorithm(alg))
			pair := func(left, right []byte) []byte {
				var dst [32]byte
				if err := alg.HashPair(&dst, (*[64]byte)(append(bytes.Clone(left), right...))); err != nil {
					t.Fatalf("HashPair: %v", err)
				}
				return dst[:]
			}

			// count 1 with extra levels: zero-hash chain.
			root := ph.rangeRoot(shadow, 2, 3, 3)
			want := pair(pair(pair(shadow[64:96], alg.ZeroHash(0)), alg.ZeroHash(1)), alg.ZeroHash(2))
			if !bytes.Equal(root[:], want) {
				t.Fatalf("rangeRoot = %x, want %x", root, want)
			}

			// An odd tail is padded before the batched reduction.
			root = ph.rangeRoot(shadow, 0, 2, 3)
			want = pair(pair(shadow[:32], shadow[32:64]), pair(shadow[64:96], alg.ZeroHash(0)))
			if !bytes.Equal(root[:], want) {
				t.Fatalf("rangeRoot = %x, want %x", root, want)
			}

			// A range beyond the chunks is a zero subtree.
			if root = ph.rangeRoot(shadow, 4, 2, 3); !bytes.Equal(root[:], alg.ZeroHash(2)) {
				t.Fatalf("rangeRoot = %x, want the zero subtree root %x", root, alg.ZeroHash(2))
			}
			if ph.captureErr != nil {
				t.Fatalf("captureErr = %v", ph.captureErr)
			}
		})
	}

	// A refusal of the batched reduction is recorded.
	ph := newTestProofHasher(t, hasher.NewHasher())
	ph.h.fn = func(_, _ []byte) error { return errBackendRefused }
	ph.rangeRoot(shadow, 0, 2, 3)
	if !errors.Is(ph.captureErr, errBackendRefused) {
		t.Fatalf("captureErr = %v, want the refusal", ph.captureErr)
	}
}

// A path continues into the children whose position spells its next steps,
// for every tree a scope may be reduced to.
func TestProofPathContinuations(t *testing.T) {
	has := func(children []proofChild, ordinal, path uint64) bool {
		return slices.Contains(children, proofChild{ordinal: ordinal, path: path})
	}

	// 0b1_0110_1: five steps left-right-right-left-right.
	children := continuations(nil, 0b101101)
	for _, want := range []proofChild{
		// binary trees of depth 0 to 4, which are the binary trees of
		// depth 0 to 3 below a mix-in as well
		{0, 0b101101}, {0, 0b11101}, {1, 0b1101}, {3, 0b101}, {6, 0b11},
		// progressive: the single chunk of the first level
		{0, 0b11101},
	} {
		if !has(children, want.ordinal, want.path) {
			t.Errorf("continuations lack ordinal %d with path %b", want.ordinal, want.path)
		}
	}
	for _, child := range children {
		if child.path < 2 {
			t.Errorf("continuation into ordinal %d ends at the child itself", child.ordinal)
		}
	}

	// Progressive levels hold 1, 4 and 16 chunks: right-right-left, then
	// four steps inside the third level, then one more step.
	children = continuations(nil, 0b1_110_1011_1)
	if !has(children, 1+4+0b1011, 0b11) {
		t.Errorf("continuations lack the third progressive level: %v", children)
	}
	// Below a mix-in: left, then right-left into the second level, two
	// steps inside it, then one more step.
	children = continuations(nil, 0b1_0_10_01_1)
	if !has(children, 1+0b01, 0b11) {
		t.Errorf("continuations lack the second progressive level below a mix-in: %v", children)
	}

	// A path of one step ends at a chunk of every tree but the bare one.
	if children = continuations(nil, 0b10); !slices.Equal(children, []proofChild{{0, 0b10}}) {
		t.Errorf("continuations of a single step = %v", children)
	}
	if children = continuations(nil, 0b11); !slices.Equal(children, []proofChild{{0, 0b11}}) {
		t.Errorf("continuations of a single step to the right = %v", children)
	}
}

// The slots of a reduced scope are the leaves its paths run to, in the chunk
// tree itself and in the chunk tree below a mix-in.
func TestProofHasherScopeSlots(t *testing.T) {
	scope := &proofHasherScope{paths: []uint64{0b1011, 0b10, 0b111111}}
	// depth 2: 011 -> 01 and, below a mix-in, 11; 0 -> 00 both ways;
	// 11111 -> 11.
	if got := scope.slots(2); !slices.Equal(got, []uint64{0, 1, 3}) {
		t.Errorf("slots(2) = %v", got)
	}
	// depth 4: a path ending above the leaves keeps the leftmost slot below.
	if got := scope.slots(4); !slices.Equal(got, []uint64{0, 0b0110, 0b1100, 0b1111}) {
		t.Errorf("slots(4) = %v", got)
	}
	if got := scope.slots(0); !slices.Equal(got, []uint64{0}) {
		t.Errorf("slots(0) = %v", got)
	}
}

// A captured scope reduced to a progressive tree is pruned like any other,
// in all three progressive variants and at every level a child may sit: one
// child in the first level, four in the second, sixteen in the third.
func TestProofHasherProgressiveScopes(t *testing.T) {
	variants := []struct {
		name  string
		close func(hh sszutils.HashWalker, idx int, n uint64)
	}{
		{"plain", func(hh sszutils.HashWalker, idx int, _ uint64) { hh.MerkleizeProgressive(idx) }},
		{"mixin", func(hh sszutils.HashWalker, idx int, n uint64) { hh.MerkleizeProgressiveWithMixin(idx, n) }},
		{"active fields", func(hh sszutils.HashWalker, idx int, _ uint64) {
			hh.MerkleizeProgressiveWithActiveFields(idx, []byte{0x7f})
		}},
		{"active fields past one chunk", func(hh sszutils.HashWalker, idx int, _ uint64) {
			hh.MerkleizeProgressiveWithActiveFields(idx, bytes.Repeat([]byte{0xff}, 40))
		}},
	}
	stream := func(n int, closeScope func(hh sszutils.HashWalker, idx int, n uint64)) func(hh sszutils.HashWalker) {
		return func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(9)
			prog := hh.StartTree(sszutils.TreeTypeNone)
			for i := range n {
				child := hh.StartTree(sszutils.TreeTypeNone)
				hh.PutUint64(uint64(i + 1))
				hh.PutUint64(uint64(i + 2))
				hh.PutUint64(uint64(i + 3))
				hh.Merkleize(child)
			}
			closeScope(hh, prog, uint64(n))
			hh.Merkleize(root)
		}
	}

	for _, tt := range variants {
		for _, n := range []int{0, 1, 2, 5, 7, 23} {
			t.Run(fmt.Sprintf("%s %d", tt.name, n), func(t *testing.T) {
				assertStreamProofs(t, hasher.SHA256, stream(n, tt.close))
			})
		}
	}

	// A packed progressive list, whose chunks are read from the buffer.
	assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
		list := hh.StartTree(sszutils.TreeTypeProgressive | sszutils.TreeTypePacked)
		for i := range 90 {
			hh.AppendUint64(uint64(i + 1))
		}
		hh.FillUpTo32()
		hh.MerkleizeProgressiveWithMixin(list, 90)
	})

	// One path into a long list keeps the nodes along it, not the list.
	countNodes := func(node *Node) int {
		count := 0
		var walk func(node *Node)
		walk = func(node *Node) {
			if node != nil {
				count++
				walk(node.Left())
				walk(node.Right())
			}
		}
		walk(node)
		return count
	}
	long := stream(2000, variants[1].close)
	ref := NewWrapper()
	long(ref)
	// Root, right to the list, left of the mix-in, six levels to the right,
	// left into the level of 4096, its leftmost child, the first field.
	gindex := (((3*2)<<6|0b111111)*2<<12)*4 + 0
	if _, err := ref.Node().Prove(gindex); err != nil {
		t.Fatalf("reference Prove(%d): %v", gindex, err)
	}
	pruned := streamProofTree(t, hasher.SHA256, long, gindex)
	if _, err := pruned.Prove(gindex); err != nil {
		t.Fatalf("pruned Prove(%d): %v", gindex, err)
	}
	if full, kept := countNodes(ref.Node()), countNodes(pruned); kept > 200 || full < 10000 {
		t.Fatalf("the pruned tree keeps %d of %d nodes", kept, full)
	}

	// A hash function that refuses the active fields refuses the root.
	hh := hasher.FastHasherPool.Get()
	defer hasher.FastHasherPool.Put(hh)
	ph := newTestProofHasher(t, hh, 2)
	idx := ph.StartTree(sszutils.TreeTypeNone)
	ph.PutUint64(1)
	ph.h.fn = func(_, _ []byte) error { return errBackendRefused }
	ph.MerkleizeProgressiveWithActiveFields(idx, bytes.Repeat([]byte{0xff}, 40))
	if _, err := ph.ProofTree(); !errors.Is(err, errBackendRefused) {
		t.Fatalf("ProofTree error = %v, want the refusal", err)
	}
}

// The shapes a scope reduces to, with a captured child at every position:
// binary trees of several depths, with and without a mix-in, a limit far
// beyond the children, and no limit at all.
func TestProofHasherBinaryScopes(t *testing.T) {
	closes := map[string]func(hh sszutils.HashWalker, idx int, n uint64){
		"merkleize":        func(hh sszutils.HashWalker, idx int, _ uint64) { hh.Merkleize(idx) },
		"mixin limit":      func(hh sszutils.HashWalker, idx int, n uint64) { hh.MerkleizeWithMixin(idx, n, 64) },
		"mixin huge limit": func(hh sszutils.HashWalker, idx int, n uint64) { hh.MerkleizeWithMixin(idx, n, 1<<40) },
		"mixin no limit":   func(hh sszutils.HashWalker, idx int, n uint64) { hh.MerkleizeWithMixin(idx, n, 0) },
	}
	for name, closeScope := range closes {
		// The longest list has more children than a scope answers from
		// its paths alone.
		for _, n := range []int{0, 1, 2, 3, 5, 8, 9, 3 * proofChildListAfter} {
			t.Run(fmt.Sprintf("%s %d", name, n), func(t *testing.T) {
				assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
					root := hh.StartTree(sszutils.TreeTypeNone)
					hh.PutUint64(9)
					list := hh.StartTree(sszutils.TreeTypeBinary)
					for i := range n {
						child := hh.StartTree(sszutils.TreeTypeNone)
						hh.PutUint64(uint64(i + 1))
						hh.PutBytes(bytes.Repeat([]byte{byte(i + 1)}, 70))
						hh.Merkleize(child)
						hh.Collapse()
					}
					closeScope(hh, list, uint64(n))
					hh.PutUint64(8)
					hh.Merkleize(root)
				})
			})
		}
	}
}

// PutRootVector propagates the hasher's validation error.
func TestProofHasherPutRootVectorError(t *testing.T) {
	hh := hasher.FastHasherPool.Get()
	defer hasher.FastHasherPool.Put(hh)
	ph := newTestProofHasher(t, hh, 2)
	if err := ph.PutRootVector([][]byte{{1, 2}}); err == nil {
		t.Fatal("expected error for malformed root")
	}
	hh.Reset()
}

// alignRegion pads a trailing partial chunk; aligned regions pass through
// untouched.
func TestProofHasherAlignRegion(t *testing.T) {
	ph := &ProofHasher{}
	aligned := bytes.Repeat([]byte{1}, 64)
	if got := ph.alignRegion(aligned); &got[0] != &aligned[0] {
		t.Fatal("aligned region must pass through without copying")
	}
	got := ph.alignRegion([]byte{1, 2, 3})
	if len(got) != 32 || got[0] != 1 || got[3] != 0 || got[31] != 0 {
		t.Fatalf("misaligned region not zero-padded: %x", got)
	}
}

// A Merkleize on the base level without a tracked scope folds the region
// into the node the reduction produces: the capture stays consistent with
// the buffer, and the tree keeps the chunks the reduction consumed.
func TestProofHasherBaseMerkleize(t *testing.T) {
	assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
		hh.PutUint64(1)
		hh.PutUint64(2)
		hh.Merkleize(0)
	})

	// Scopes at the stream's own level are children of the tree the
	// reduction of that level builds.
	assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
		hh.PutUint64(1)
		for i := range 4 {
			idx := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(uint64(i + 2))
			hh.PutBytes(bytes.Repeat([]byte{byte(i + 3)}, 80))
			hh.Merkleize(idx)
		}
		hh.MerkleizeWithMixin(0, 5, 8)
	})
}

// A captured scope keeps the packed flag it was opened with: its basic
// values lay out as packed bytes, and its chunk slots are read from the
// buffer rather than captured as children of their own.
func TestProofHasherPackedScope(t *testing.T) {
	assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
		root := hh.StartTree(sszutils.TreeTypeBinary)
		list := hh.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
		for i := range 5 {
			hh.PutUint64(uint64(i + 1))
		}
		hh.PutBytes(bytes.Repeat([]byte{9}, 16))
		hh.MerkleizeWithMixin(list, 6, 4)
		hh.PutUint64(7)
		hh.Merkleize(root)
	})
}

// A captured scope runs undeclared on the hasher, so the shape check the
// hasher would have made is made by the capture: a scope reduced in a shape
// it was not opened for refuses the root, as the plain hasher does.
func TestProofHasherShapeMismatch(t *testing.T) {
	tests := []struct {
		name  string
		open  sszutils.TreeType
		close func(hh sszutils.HashWalker, idx int)
	}{
		{"binary closed progressive", sszutils.TreeTypeBinary, func(hh sszutils.HashWalker, idx int) { hh.MerkleizeProgressive(idx) }},
		{"progressive closed binary", sszutils.TreeTypeProgressive, func(hh sszutils.HashWalker, idx int) { hh.Merkleize(idx) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream := func(hh sszutils.HashWalker) {
				idx := hh.StartTree(tt.open)
				hh.PutUint64(1)
				hh.PutUint64(2)
				tt.close(hh, idx)
			}

			plain := hasher.FastHasherPool.Get()
			defer hasher.FastHasherPool.Put(plain)
			stream(plain)
			if !errors.Is(plain.HashErr(), sszutils.ErrScopeShapeMismatch) {
				t.Fatalf("plain hasher HashErr = %v", plain.HashErr())
			}

			// Captured, and muted below a captured scope, where the hasher
			// sees the declared shape itself.
			for _, gindex := range []int{2, 1} {
				hh := hasher.FastHasherPool.Get()
				ph := newTestProofHasher(t, hh, gindex)
				stream(ph)
				if !errors.Is(ph.HashErr(), sszutils.ErrScopeShapeMismatch) {
					t.Fatalf("gindex %d: HashErr = %v, want shape mismatch", gindex, ph.HashErr())
				}
				if _, err := ph.ProofTree(); !errors.Is(err, sszutils.ErrScopeShapeMismatch) {
					t.Fatalf("gindex %d: ProofTree error = %v, want shape mismatch", gindex, err)
				}
				hasher.FastHasherPool.Put(hh)
			}
		})
	}
}

// A legacy walker reduces a region, mixes a chunk into it and reduces the
// same index again. Scopes are matched by index, so the second reduction
// folds the captured children into the node it produces, below a binary
// scope and below a progressive one.
func TestProofHasherLegacyReduceAgain(t *testing.T) {
	// Every legacy scope sits behind a chunk of its enclosing scope: a scope
	// opened at its parent's own offset would match the parent on the second
	// reduction, on the hasher as on the wrapper.
	assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
		root := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutUint64(0)

		// child 1: a hand-rolled list of containers, length mixed in by hand
		list := hh.Index()
		for i := range 3 {
			elem := hh.Index()
			hh.PutUint64(uint64(i + 1))
			hh.PutUint64(uint64(i + 2))
			hh.Merkleize(elem)
		}
		hh.Merkleize(list)
		hh.PutUint64(3)
		hh.Merkleize(list)

		// child 2: the same pattern inside a progressive scope
		prog := hh.StartTree(sszutils.TreeTypeProgressive)
		hh.PutUint64(40)
		inner := hh.Index()
		hh.PutUint64(4)
		hh.PutUint64(5)
		hh.Merkleize(inner)
		hh.PutUint64(2)
		hh.Merkleize(inner)
		hh.MerkleizeProgressive(prog)

		// child 3: the same pattern inside a plain container
		cont := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutUint64(60)
		legacy := hh.Index()
		hh.PutUint64(6)
		hh.Merkleize(legacy)
		hh.PutUint64(1)
		hh.Merkleize(legacy)
		hh.PutUint64(8)
		hh.Merkleize(cont)

		hh.Merkleize(root)
	})
}

// The capture's edges: a backend refusing the capture's own nodes, a Put
// that contributes no chunk, out-of-range and empty-region reductions, and
// an unscoped reduction inside a captured scope.
func TestProofHasherCaptureEdges(t *testing.T) {
	t.Run("capture backend refusal", func(t *testing.T) {
		for name, gindex := range map[string]int{"pruned branch": 3, "progressive replay": 4, "subtree put": 12} {
			hh := hasher.FastHasherPool.Get()
			ph := newTestProofHasher(t, hh, gindex)
			ph.h.fn = func(_, _ []byte) error { return errBackendRefused }
			root := ph.StartTree(sszutils.TreeTypeNone)
			prog := ph.StartTree(sszutils.TreeTypeProgressive)
			ph.PutUint64(1)
			ph.PutUint64(2)
			ph.MerkleizeProgressive(prog)
			ph.PutUint64(3)
			ph.PutBytes(bytes.Repeat([]byte{7}, 96))
			ph.Merkleize(root)
			if err := ph.Hasher.HashErr(); err != nil {
				t.Fatalf("%s: hasher HashErr = %v", name, err)
			}
			if !errors.Is(ph.HashErr(), errBackendRefused) {
				t.Fatalf("%s: HashErr = %v, want the refusal", name, ph.HashErr())
			}
			if _, err := ph.HashRoot(); !errors.Is(err, errBackendRefused) {
				t.Fatalf("%s: HashRoot error = %v, want the refusal", name, err)
			}
			if _, err := ph.ProofTree(); !errors.Is(err, errBackendRefused) {
				t.Fatalf("%s: ProofTree error = %v, want the refusal", name, err)
			}
			hasher.FastHasherPool.Put(hh)
		}
	})

	t.Run("empty put", func(t *testing.T) {
		assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutBytes(nil)
			hh.PutUint64(1)
			hh.Merkleize(root)
		})
	})

	t.Run("clamped and empty reductions", func(t *testing.T) {
		assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(1)
			// An empty list without a scope of its own: the region is empty.
			hh.MerkleizeWithMixin(hh.CurrentIndex()+1000, 0, 8)
			hh.Merkleize(root)
			hh.PutUint64(2)
			// Below the buffer start: clamped to a fold of the whole buffer.
			hh.Merkleize(-5)
		})
	})

	t.Run("reduction below an open scope", func(t *testing.T) {
		// The inner scope is never reduced: every walker refuses the root.
		stream := func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(1)
			hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(2)
			hh.PutUint64(3)
			hh.Merkleize(root)
		}
		ref := NewWrapper()
		stream(ref)
		if _, err := ref.HashRoot(); err == nil {
			t.Fatal("the wrapper gives a root for an unfinished scope")
		}
		for _, gindex := range []int{1, 2, 5, 6} {
			hh := hasher.FastHasherPool.Get()
			ph := newTestProofHasher(t, hh, gindex)
			stream(ph)
			if _, err := ph.ProofTree(); err == nil {
				t.Fatalf("gindex %d: ProofTree gives a tree for an unfinished scope", gindex)
			}
			hasher.FastHasherPool.Put(hh)
		}
	})

	t.Run("empty reductions of every variant", func(t *testing.T) {
		assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(1)
			hh.Merkleize(hh.CurrentIndex())
			hh.MerkleizeWithMixin(hh.CurrentIndex(), 0, 16)
			hh.MerkleizeProgressive(hh.CurrentIndex())
			hh.MerkleizeProgressiveWithMixin(hh.CurrentIndex(), 0)
			hh.MerkleizeProgressiveWithActiveFields(hh.CurrentIndex(), []byte{0x01})
			hh.PutUint64(2)
			hh.Merkleize(root)
		})
	})

	t.Run("unscoped reduction in a captured scope", func(t *testing.T) {
		assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			prog := hh.StartTree(sszutils.TreeTypeProgressive)
			hh.PutUint64(1)
			mid := hh.CurrentIndex()
			hh.PutUint64(2)
			hh.PutUint64(3)
			hh.Merkleize(mid)
			hh.MerkleizeProgressive(prog)
			hh.PutUint64(4)
			// Every variant reduces a region no scope was opened for.
			for _, reduce := range []func(mid int){
				func(mid int) { hh.MerkleizeWithMixin(mid, 2, 4) },
				func(mid int) { hh.MerkleizeProgressive(mid) },
				func(mid int) { hh.MerkleizeProgressiveWithMixin(mid, 2) },
				func(mid int) { hh.MerkleizeProgressiveWithActiveFields(mid, []byte{0x03}) },
			} {
				mid = hh.CurrentIndex()
				hh.PutUint64(5)
				hh.PutUint64(6)
				reduce(mid)
			}
			hh.Merkleize(root)
		})
	})

	t.Run("fold behind captured children", func(t *testing.T) {
		assertStreamProofs(t, hasher.SHA256, func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			first := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(9)
			hh.PutUint64(8)
			hh.Merkleize(first)
			list := hh.Index()
			hh.PutUint64(1)
			hh.PutUint64(2)
			hh.Merkleize(list)
			hh.PutUint64(2)
			hh.Merkleize(list)
			hh.Merkleize(root)
		})
	})
}
