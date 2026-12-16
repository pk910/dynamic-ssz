// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package treeproof

import (
	"bytes"
	"errors"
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

// runProofHasher drives the stream through a ProofHasher of the given
// Algorithm with the given schedule and returns the pruned tree.
func runProofHasher(t *testing.T, alg *hasher.Algorithm, sched *ProofSchedule) *Node {
	t.Helper()
	hh := alg.Pool().Get()
	defer alg.Pool().Put(hh)
	ph := NewProofHasher(sched, hh)
	proofHasherStream(ph)
	tree, err := ph.ProofTree()
	if err != nil {
		t.Fatalf("ProofTree: %v", err)
	}
	return tree
}

// The pruned tree must reproduce the full wrapper tree's root and proofs for
// every retained path, across all capture states: scheduled scopes, muted
// subtrees, retained subtrees, and Put-style subtree children. It is a tree
// of the hasher's Algorithm, under every Algorithm.
func TestProofHasherStreamParity(t *testing.T) {
	for name, alg := range testAlgorithms(t) {
		t.Run(name, func(t *testing.T) {
			testProofHasherStreamParity(t, alg)
		})
	}
}

func testProofHasherStreamParity(t *testing.T, alg *hasher.Algorithm) {
	t.Helper()
	ref := NewWrapper(WithAlgorithm(alg))
	proofHasherStream(ref)
	refTree := ref.Node()
	refRoot := refTree.Hash()

	var gindices []int
	collectStreamGindices(refTree, 1, &gindices)

	// Retain everything: the pruned tree must serve every proof of the full
	// tree.
	full := runProofHasher(t, alg, retainAllSchedule)
	if full.Algorithm() != alg {
		t.Fatal("the pruned tree is not a tree of the hasher's Algorithm")
	}
	if !bytes.Equal(full.Hash(), refRoot) {
		t.Fatalf("retainAll root = %x, want %x", full.Hash(), refRoot)
	}
	for _, gindex := range gindices {
		want, refErr := refTree.Prove(gindex)
		got, err := full.Prove(gindex)
		if refErr != nil {
			if err == nil {
				t.Fatalf("gindex %d: reference errored (%v), pruned did not", gindex, refErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("gindex %d: %v", gindex, err)
		}
		assertSameProof(t, gindex, want, got)
	}

	// A partial schedule: descend into the mixed-append scope (child 0), the
	// bitlist subtree (child 8, via retainAll from a manual schedule), and
	// list element 3 (child 9 -> chunks -> slot 3). Everything else runs
	// muted through the hasher.
	sched := &ProofSchedule{children: map[uint64]*ProofSchedule{
		0:  {children: map[uint64]*ProofSchedule{1: {}}},
		7:  {children: map[uint64]*ProofSchedule{1: {}}},
		8:  {retainAll: true},
		9:  {children: map[uint64]*ProofSchedule{3: {children: map[uint64]*ProofSchedule{0: {}}}}},
		11: {retainAll: true},
		12: {retainAll: true},
		13: {retainAll: true},
	}}
	pruned := runProofHasher(t, alg, sched)
	if !bytes.Equal(pruned.Hash(), refRoot) {
		t.Fatalf("pruned root = %x, want %x", pruned.Hash(), refRoot)
	}
	// The scheduled paths serve the same proofs as the full tree.
	scopeG := 16 + 0 // child 0 of the 14-child (16-slot) root scope
	bitlistG := 16 + 8
	listElemG := (16+9)*2*8 + 3
	putBytesG := 16 + 7
	arrayG := 16 + 11
	progBitsG := 16 + 12
	rootVecG := 16 + 13
	for _, gindex := range []int{1, scopeG, scopeG*2 + 1, bitlistG, bitlistG * 2, bitlistG*2 + 1, listElemG, listElemG * 2,
		putBytesG * 2, putBytesG*2 + 1, arrayG * 2, arrayG*2 + 1, progBitsG * 2, rootVecG * 2} {
		want, refErr := refTree.Prove(gindex)
		if refErr != nil {
			t.Fatalf("reference Prove(%d): %v", gindex, refErr)
		}
		got, err := pruned.Prove(gindex)
		if err != nil {
			t.Fatalf("pruned Prove(%d): %v", gindex, err)
		}
		assertSameProof(t, gindex, want, got)

		// The proof verifies under the Algorithm of the tree and under no
		// other hash.
		if ok, verifyErr := VerifyProof(refRoot, got, WithAlgorithm(alg)); verifyErr != nil || !ok {
			t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
		}
		if gindex > 1 {
			other := hasher.SHA256
			if alg.Compatible(other) {
				other = customAlgorithm(t, 0x02, nil)
			}
			if ok, _ := VerifyProof(refRoot, got, WithAlgorithm(other)); ok {
				t.Fatalf("proof %d verifies under another hash", gindex)
			}
		}
	}
}

// An Algorithm whose hash could not be identified has no zero subtree roots:
// the capture stays out of the walk and the root is refused with what the
// function reported.
func TestProofHasherUnidentifiedAlgorithm(t *testing.T) {
	hh := hasher.NewHasherWithHashFn(func(_, _ []byte) error { return errBackendRefused }) //nolint:staticcheck // the hook that derives an Algorithm of no known hash
	ph := NewProofHasher(retainAllSchedule, hh)
	proofHasherStream(ph)
	if !errors.Is(ph.HashErr(), errBackendRefused) {
		t.Fatalf("HashErr = %v, want the refusal", ph.HashErr())
	}
	if _, err := ph.ProofTree(); !errors.Is(err, errBackendRefused) {
		t.Fatalf("ProofTree error = %v, want the refusal", err)
	}
}

func collectStreamGindices(node *Node, gindex int, out *[]int) {
	if node == nil || gindex > 1<<20 {
		return
	}
	*out = append(*out, gindex)
	collectStreamGindices(node.Left(), gindex*2, out)
	collectStreamGindices(node.Right(), gindex*2+1, out)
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

// ProofTree reports the walk's failure modes: an unclosed scope, a stream
// that never produced a root, and a shadow diverging from the hasher root.
func TestProofHasherProofTreeErrors(t *testing.T) {
	hh := hasher.FastHasherPool.Get()
	defer hasher.FastHasherPool.Put(hh)

	// No content at all: HashRoot fails.
	ph := NewProofHasher(&ProofSchedule{}, hh)
	if _, err := ph.ProofTree(); err == nil {
		t.Fatal("expected error for empty stream")
	}

	// A bare chunk without any scope: served as a leaf.
	hh.Reset()
	ph = NewProofHasher(&ProofSchedule{}, hh)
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
	ph = NewProofHasher(&ProofSchedule{}, hh)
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
			ph := NewProofHasher(&ProofSchedule{}, hasher.NewHasherWithAlgorithm(alg))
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
	ph := NewProofHasher(&ProofSchedule{}, hasher.NewHasher())
	ph.h.fn = func(_, _ []byte) error { return errBackendRefused }
	ph.rangeRoot(shadow, 0, 2, 3)
	if !errors.Is(ph.captureErr, errBackendRefused) {
		t.Fatalf("captureErr = %v, want the refusal", ph.captureErr)
	}
}

// A scheduled scope closed by a progressive variant means the stream and
// the descriptor-derived schedule disagree; the wrapper replay keeps the
// pruned tree correct for all three progressive variants.
func TestProofHasherProgressiveMismatch(t *testing.T) {
	variants := []struct {
		name  string
		close func(hh sszutils.HashWalker, idx int)
	}{
		{"plain", func(hh sszutils.HashWalker, idx int) { hh.MerkleizeProgressive(idx) }},
		{"mixin", func(hh sszutils.HashWalker, idx int) { hh.MerkleizeProgressiveWithMixin(idx, 3) }},
		{"active fields", func(hh sszutils.HashWalker, idx int) { hh.MerkleizeProgressiveWithActiveFields(idx, []byte{0x07}) }},
	}

	for _, tt := range variants {
		t.Run(tt.name, func(t *testing.T) {
			stream := func(hh sszutils.HashWalker) {
				root := hh.StartTree(sszutils.TreeTypeNone)
				child := hh.StartTree(sszutils.TreeTypeNone)
				hh.PutUint64(1)
				hh.PutUint64(2)
				hh.Merkleize(child)
				hh.PutUint64(3)
				hh.PutUint64(4)
				tt.close(hh, root)
			}

			ref := NewWrapper()
			stream(ref)
			refTree := ref.Node()
			refRoot := refTree.Hash()

			hh := hasher.FastHasherPool.Get()
			defer hasher.FastHasherPool.Put(hh)
			// The root scope is scheduled with a retained child, but the
			// stream closes it progressively.
			ph := NewProofHasher(&ProofSchedule{children: map[uint64]*ProofSchedule{0: {children: map[uint64]*ProofSchedule{0: {}}}}}, hh)
			stream(ph)
			tree, err := ph.ProofTree()
			if err != nil {
				t.Fatalf("ProofTree: %v", err)
			}
			if !bytes.Equal(tree.Hash(), refRoot) {
				t.Fatalf("root = %x, want %x", tree.Hash(), refRoot)
			}
			want, refErr := refTree.Prove(2)
			if refErr != nil {
				t.Fatalf("reference Prove: %v", refErr)
			}
			got, err := tree.Prove(2)
			if err != nil {
				t.Fatalf("pruned Prove: %v", err)
			}
			assertSameProof(t, 2, want, got)
		})
	}
}

// PutRootVector propagates the hasher's validation error.
func TestProofHasherPutRootVectorError(t *testing.T) {
	hh := hasher.FastHasherPool.Get()
	defer hasher.FastHasherPool.Put(hh)
	ph := NewProofHasher(&ProofSchedule{}, hh)
	if err := ph.PutRootVector([][]byte{{1, 2}}); err == nil {
		t.Fatal("expected error for malformed root")
	}
	hh.Reset()
}

// A stream that bypasses the proof capture entirely still serves its root
// as a single leaf: the buffer holds the truth.
func TestProofHasherProofTreeBypassedStream(t *testing.T) {
	hh := hasher.FastHasherPool.Get()
	defer hasher.FastHasherPool.Put(hh)
	ph := NewProofHasher(&ProofSchedule{}, hh)
	ph.Hasher.PutUint64(7)
	tree, err := ph.ProofTree()
	if err != nil {
		t.Fatalf("ProofTree: %v", err)
	}
	if !tree.IsLeaf() {
		t.Fatal("expected leaf tree for bypassed stream")
	}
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
	hh := hasher.FastHasherPool.Get()
	defer hasher.FastHasherPool.Put(hh)
	ph := NewProofHasher(&ProofSchedule{}, hh)
	ph.PutUint64(1)
	ph.PutUint64(2)
	ph.Merkleize(0)
	tree, err := ph.ProofTree()
	if err != nil {
		t.Fatalf("ProofTree: %v", err)
	}
	if tree.IsLeaf() {
		t.Fatal("expected the folded chunks below the root")
	}
	want := hashPair(LeafFromUint64(1).Value(), LeafFromUint64(2).Value())
	if !bytes.Equal(tree.Hash(), want) {
		t.Fatalf("root = %x, want %x", tree.Hash(), want)
	}
	if proof, proveErr := tree.Prove(3); proveErr != nil || !bytes.Equal(proof.Leaf, LeafFromUint64(2).Value()) {
		t.Fatalf("Prove(3) = %v, %v", proof, proveErr)
	}
}

// proveSubtree checks that the pruned tree serves the same proof as the
// reference for every generalized index the reference holds below gindex.
func proveSubtree(t *testing.T, ref, pruned *Node, gindex int) {
	t.Helper()
	sub, err := ref.Get(gindex)
	if err != nil {
		t.Fatalf("reference Get(%d): %v", gindex, err)
	}
	var gindices []int
	collectStreamGindices(sub, gindex, &gindices)
	for _, g := range gindices {
		want, refErr := ref.Prove(g)
		got, err := pruned.Prove(g)
		if refErr != nil {
			if err == nil {
				t.Fatalf("gindex %d: reference errored (%v), pruned did not", g, refErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("pruned Prove(%d): %v", g, err)
		}
		assertSameProof(t, g, want, got)
	}
}

// A scheduled scope keeps the packed flag it was opened with: its basic
// values lay out as packed bytes, and the chunk slots the schedule names are
// read from the buffer rather than captured as children of their own.
func TestProofHasherPackedScope(t *testing.T) {
	stream := func(hh sszutils.HashWalker) {
		root := hh.StartTree(sszutils.TreeTypeBinary)
		list := hh.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
		for i := range 5 {
			hh.PutUint64(uint64(i + 1))
		}
		hh.PutBytes(bytes.Repeat([]byte{9}, 16))
		hh.MerkleizeWithMixin(list, 6, 4)
		hh.PutUint64(7)
		hh.Merkleize(root)
	}

	ref := NewWrapper()
	stream(ref)
	refTree := ref.Node()

	hh := hasher.FastHasherPool.Get()
	defer hasher.FastHasherPool.Put(hh)
	// Root child 0 (the list) -> chunks side -> chunk slot 1.
	sched := &ProofSchedule{children: map[uint64]*ProofSchedule{0: {children: map[uint64]*ProofSchedule{0: {children: map[uint64]*ProofSchedule{1: {}}}}}}}
	ph := NewProofHasher(sched, hh)
	stream(ph)
	tree, err := ph.ProofTree()
	if err != nil {
		t.Fatalf("ProofTree: %v", err)
	}
	if !bytes.Equal(tree.Hash(), refTree.Hash()) {
		t.Fatalf("root = %x, want %x", tree.Hash(), refTree.Hash())
	}
	// Two root slots: list at 2, its chunk tree at 4 (limit 4 chunks, depth
	// 2), slot 1 at 17.
	for _, g := range []int{1, 2, 3, 4, 5, 17} {
		want, refErr := refTree.Prove(g)
		if refErr != nil {
			t.Fatalf("reference Prove(%d): %v", g, refErr)
		}
		got, err := tree.Prove(g)
		if err != nil {
			t.Fatalf("pruned Prove(%d): %v", g, err)
		}
		assertSameProof(t, g, want, got)
	}
}

// A scheduled scope runs undeclared on the hasher, so the shape check the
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

			hh := hasher.FastHasherPool.Get()
			defer hasher.FastHasherPool.Put(hh)
			ph := NewProofHasher(&ProofSchedule{children: map[uint64]*ProofSchedule{0: {}}}, hh)
			stream(ph)
			if !errors.Is(ph.HashErr(), sszutils.ErrScopeShapeMismatch) {
				t.Fatalf("HashErr = %v, want shape mismatch", ph.HashErr())
			}
			if _, err := ph.ProofTree(); !errors.Is(err, sszutils.ErrScopeShapeMismatch) {
				t.Fatalf("ProofTree error = %v, want shape mismatch", err)
			}
		})
	}
}

// A legacy walker reduces a region, mixes a chunk into it and reduces the
// same index again. Scopes are matched by index, so the second reduction
// folds the captured children into the node it produces in every capture
// state: a scheduled scope, a retained subtree and a muted subtree.
func TestProofHasherLegacyReduceAgain(t *testing.T) {
	// Every legacy scope sits behind a chunk of its enclosing scope: a scope
	// opened at its parent's own offset would match the parent on the second
	// reduction, on the hasher as on the wrapper.
	stream := func(hh sszutils.HashWalker) {
		root := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutUint64(0)

		// child 1: a hand-rolled list, length mixed in by hand
		list := hh.Index()
		hh.PutUint64(1)
		hh.PutUint64(2)
		hh.PutUint64(3)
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
	}

	ref := NewWrapper()
	stream(ref)
	refTree := ref.Node()
	refRoot := refTree.Hash()

	// Four root children in four slots: child n sits at 4+n. A pruned tree
	// serves the scheduled paths; everything beside them collapses.
	tests := []struct {
		name     string
		sched    *ProofSchedule
		gindices []int
		subtree  int
	}{
		// The list's chunk slot 0: the mixin pair, the chunk tree and the
		// slot's own pair.
		{"scheduled", &ProofSchedule{children: map[uint64]*ProofSchedule{1: {children: map[uint64]*ProofSchedule{0: {}}}}}, []int{5, 10, 11, 40, 41}, 0},
		// The progressive scope whole, the muted container beside it as a
		// leaf.
		{"retained", &ProofSchedule{children: map[uint64]*ProofSchedule{2: {retainAll: true}}}, []int{7}, 6},
		{"everything", retainAllSchedule, nil, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hh := hasher.FastHasherPool.Get()
			defer hasher.FastHasherPool.Put(hh)
			ph := NewProofHasher(tt.sched, hh)
			stream(ph)
			tree, err := ph.ProofTree()
			if err != nil {
				t.Fatalf("ProofTree: %v", err)
			}
			if !bytes.Equal(tree.Hash(), refRoot) {
				t.Fatalf("root = %x, want %x", tree.Hash(), refRoot)
			}
			for _, g := range tt.gindices {
				want, refErr := refTree.Prove(g)
				if refErr != nil {
					t.Fatalf("reference Prove(%d): %v", g, refErr)
				}
				got, err := tree.Prove(g)
				if err != nil {
					t.Fatalf("pruned Prove(%d): %v", g, err)
				}
				assertSameProof(t, g, want, got)
			}
			if tt.subtree != 0 {
				proveSubtree(t, refTree, tree, tt.subtree)
			}
		})
	}
}

// proofHasherRefRoot runs the stream through a plain wrapper and returns the
// reference tree.
func proofHasherRefTree(t *testing.T, stream func(hh sszutils.HashWalker)) *Node {
	t.Helper()
	ref := NewWrapper()
	stream(ref)
	tree, err := ref.Root()
	if err != nil {
		t.Fatalf("reference Root: %v", err)
	}
	return tree
}

// The capture's edges: a hasher failure reported through the capture, a
// backend refusing the capture's own nodes, a Put that contributes no chunk,
// out-of-range and empty-region reductions, an unscoped reduction inside a
// retained subtree, and a fold behind captured children.
func TestProofHasherCaptureEdges(t *testing.T) {
	t.Run("hasher error", func(t *testing.T) {
		hh := hasher.FastHasherPool.Get()
		defer hasher.FastHasherPool.Put(hh)
		// The child is muted, so the hasher sees its declared shape itself.
		ph := NewProofHasher(&ProofSchedule{}, hh)
		root := ph.StartTree(sszutils.TreeTypeNone)
		child := ph.StartTree(sszutils.TreeTypeBinary)
		ph.PutUint64(1)
		ph.MerkleizeProgressive(child)
		ph.Merkleize(root)
		if !errors.Is(ph.HashErr(), sszutils.ErrScopeShapeMismatch) {
			t.Fatalf("HashErr = %v", ph.HashErr())
		}
		if _, err := ph.ProofTree(); !errors.Is(err, sszutils.ErrScopeShapeMismatch) {
			t.Fatalf("ProofTree error = %v", err)
		}
	})

	t.Run("capture backend refusal", func(t *testing.T) {
		refused := errors.New("backend refused")
		failing := func(_, _ []byte) error { return refused }
		hh := hasher.FastHasherPool.Get()
		defer hasher.FastHasherPool.Put(hh)
		// The progressive child is retained and finalized through the
		// refusing function, as is the root's pruned branch; the root is
		// refused with the error.
		ph := NewProofHasher(&ProofSchedule{children: map[uint64]*ProofSchedule{0: {retainAll: true}}}, hh)
		ph.h.fn = failing
		root := ph.StartTree(sszutils.TreeTypeNone)
		prog := ph.StartTree(sszutils.TreeTypeProgressive)
		ph.PutUint64(1)
		ph.PutUint64(2)
		ph.MerkleizeProgressive(prog)
		ph.PutUint64(3)
		ph.Merkleize(root)
		if err := ph.Hasher.HashErr(); err != nil {
			t.Fatalf("hasher HashErr = %v", err)
		}
		if !errors.Is(ph.HashErr(), refused) {
			t.Fatalf("HashErr = %v, want the refusal", ph.HashErr())
		}
		if _, err := ph.HashRoot(); !errors.Is(err, refused) {
			t.Fatalf("HashRoot error = %v, want the refusal", err)
		}
		if _, err := ph.ProofTree(); !errors.Is(err, refused) {
			t.Fatalf("ProofTree error = %v, want the refusal", err)
		}
	})

	t.Run("empty put", func(t *testing.T) {
		stream := func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutBytes(nil)
			hh.PutUint64(1)
			hh.Merkleize(root)
		}
		refTree := proofHasherRefTree(t, stream)
		hh := hasher.FastHasherPool.Get()
		defer hasher.FastHasherPool.Put(hh)
		ph := NewProofHasher(&ProofSchedule{children: map[uint64]*ProofSchedule{0: {children: map[uint64]*ProofSchedule{0: {}}}}}, hh)
		stream(ph)
		tree, err := ph.ProofTree()
		if err != nil {
			t.Fatalf("ProofTree: %v", err)
		}
		if !bytes.Equal(tree.Hash(), refTree.Hash()) || !tree.IsLeaf() {
			t.Fatalf("tree = %x (leaf %v), want leaf %x", tree.Hash(), tree.IsLeaf(), refTree.Hash())
		}
	})

	t.Run("clamped and empty reductions", func(t *testing.T) {
		stream := func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(1)
			// An empty list without a scope of its own: the region is empty.
			hh.MerkleizeWithMixin(hh.CurrentIndex()+1000, 0, 8)
			hh.Merkleize(root)
			hh.PutUint64(2)
			// Below the buffer start: clamped to a fold of the whole buffer.
			hh.Merkleize(-5)
		}
		refTree := proofHasherRefTree(t, stream)
		hh := hasher.FastHasherPool.Get()
		defer hasher.FastHasherPool.Put(hh)
		ph := NewProofHasher(&ProofSchedule{children: map[uint64]*ProofSchedule{1: {}}}, hh)
		stream(ph)
		tree, err := ph.ProofTree()
		if err != nil {
			t.Fatalf("ProofTree: %v", err)
		}
		if !bytes.Equal(tree.Hash(), refTree.Hash()) {
			t.Fatalf("root = %x, want %x", tree.Hash(), refTree.Hash())
		}
		// The empty region's root is a chunk the hasher produced on its own,
		// so slot 1 is served as a leaf; the fold keeps the appended chunk.
		for _, g := range []int{2, 4, 5} {
			want, refErr := refTree.Prove(g)
			if refErr != nil {
				t.Fatalf("reference Prove(%d): %v", g, refErr)
			}
			got, err := tree.Prove(g)
			if err != nil {
				t.Fatalf("pruned Prove(%d): %v", g, err)
			}
			assertSameProof(t, g, want, got)
		}
		proveSubtree(t, refTree, tree, 3)
	})

	t.Run("unscoped reduction in retained subtree", func(t *testing.T) {
		stream := func(hh sszutils.HashWalker) {
			root := hh.StartTree(sszutils.TreeTypeNone)
			prog := hh.StartTree(sszutils.TreeTypeProgressive)
			hh.PutUint64(1)
			mid := hh.CurrentIndex()
			hh.PutUint64(2)
			hh.PutUint64(3)
			hh.Merkleize(mid)
			hh.MerkleizeProgressive(prog)
			hh.PutUint64(4)
			hh.Merkleize(root)
		}
		refTree := proofHasherRefTree(t, stream)
		hh := hasher.FastHasherPool.Get()
		defer hasher.FastHasherPool.Put(hh)
		ph := NewProofHasher(&ProofSchedule{children: map[uint64]*ProofSchedule{0: {retainAll: true}}}, hh)
		stream(ph)
		tree, err := ph.ProofTree()
		if err != nil {
			t.Fatalf("ProofTree: %v", err)
		}
		if !bytes.Equal(tree.Hash(), refTree.Hash()) {
			t.Fatalf("root = %x, want %x", tree.Hash(), refTree.Hash())
		}
		proveSubtree(t, refTree, tree, 2)
	})

	t.Run("fold behind captured children", func(t *testing.T) {
		stream := func(hh sszutils.HashWalker) {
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
		}
		refTree := proofHasherRefTree(t, stream)
		hh := hasher.FastHasherPool.Get()
		defer hasher.FastHasherPool.Put(hh)
		ph := NewProofHasher(&ProofSchedule{children: map[uint64]*ProofSchedule{
			0: {children: map[uint64]*ProofSchedule{1: {}}},
			1: {children: map[uint64]*ProofSchedule{0: {}}},
		}}, hh)
		stream(ph)
		tree, err := ph.ProofTree()
		if err != nil {
			t.Fatalf("ProofTree: %v", err)
		}
		if !bytes.Equal(tree.Hash(), refTree.Hash()) {
			t.Fatalf("root = %x, want %x", tree.Hash(), refTree.Hash())
		}
		proveSubtree(t, refTree, tree, 2)
		proveSubtree(t, refTree, tree, 3)
	})
}
