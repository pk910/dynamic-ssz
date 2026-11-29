// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package dynssz

import (
	"bytes"
	"errors"
	"testing"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
	"github.com/pk910/dynamic-ssz/treeproof"
)

type proofsEntryInner struct {
	A uint64
	B [32]byte `ssz-size:"32"`
}

type proofsEntryContainer struct {
	Items []*proofsEntryInner `ssz-max:"8"`
	Count uint64
}

// GetProofs must return verifiable proofs matching the tree-based path; the
// reflection engine itself is tested in the reflection package.
func TestGetProofs(t *testing.T) {
	ds := NewDynSsz(nil)
	source := &proofsEntryContainer{
		Items: []*proofsEntryInner{{A: 1, B: [32]byte{1}}, {A: 2, B: [32]byte{2}}},
		Count: 2,
	}

	tree, err := ds.GetTree(source)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}
	root := tree.Hash()

	// Items element 0: field 0 of 2 slots -> chunks side -> slot 0 of 8.
	gindices := []int{1, 2*2*8 + 0, 3}
	proofs, err := ds.GetProofs(source, gindices)
	if err != nil {
		t.Fatalf("GetProofs: %v", err)
	}
	if len(proofs) != len(gindices) {
		t.Fatalf("got %d proofs, want %d", len(proofs), len(gindices))
	}
	for i, gindex := range gindices {
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
		}
		if proofs[i].Index != gindex || !bytes.Equal(proofs[i].Leaf, want.Leaf) {
			t.Fatalf("gindex %d: proof mismatch", gindex)
		}
		if ok, verifyErr := treeproof.VerifyProof(root, proofs[i]); verifyErr != nil || !ok {
			t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
		}
	}
}

func TestGetProofsInvalidInput(t *testing.T) {
	ds := NewDynSsz(nil)

	if _, err := ds.GetProofs(nil, []int{1}); err == nil {
		t.Fatal("GetProofs(nil) unexpectedly succeeded")
	}
	if _, err := ds.GetProofs(&proofsEntryContainer{}, []int{0}); err == nil {
		t.Fatal("GetProofs with gindex 0 unexpectedly succeeded")
	}
	if _, err := ds.GetProofs(make(chan int), []int{1}); err == nil {
		t.Fatal("GetProofs with unsupported type unexpectedly succeeded")
	}
}

// GetProofs hashes with the algorithm HashTreeRoot picks for the same call:
// the proofs are those of the tree GetTree builds for it, and verify under
// that algorithm only.
func TestGetProofsHashAlgorithm(t *testing.T) {
	value := newHashAlgContainer()
	declared := &hashDeclSecond{A: 5, B: []uint16{1, 2, 3}}
	second := WithHashAlgorithm(secondHash)

	tests := []struct {
		name  string
		ds    *DynSsz
		value any
		opts  []CallOption
		alg   *hasher.Algorithm
	}{
		{"call option", NewDynSsz(nil), value, []CallOption{second}, secondHash},
		{"instance default", NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash)), value, nil, secondHash},
		{"call overrides instance", NewDynSsz(nil, WithDefaultHashAlgorithm(secondHash)), value, []CallOption{WithHashAlgorithm(hasher.SHA256)}, hasher.SHA256},
		{"no fast hash", NewDynSsz(nil, WithNoFastHash()), value, []CallOption{second}, secondHash},
		{"sha256 without fast hash", NewDynSsz(nil, WithNoFastHash()), value, nil, hasher.SHA256Native},
		{"reflection", NewDynSsz(nil, WithNoFastSsz(), WithNoDelegation()), value, []CallOption{second}, secondHash},
		{"async", NewDynSsz(nil, WithAsyncHashing(0)), value, []CallOption{second}, secondHash},
		{"declared by the type", NewDynSsz(nil), declared, nil, secondHash},
		{"declared, call names sha256", NewDynSsz(nil), declared, []CallOption{WithHashAlgorithm(hasher.SHA256)}, hasher.SHA256},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree, err := tt.ds.GetTree(tt.value, tt.opts...)
			if err != nil {
				t.Fatalf("GetTree: %v", err)
			}
			if !tree.Algorithm().Compatible(tt.alg) {
				t.Fatal("the tree is of another hash than the call names")
			}
			root, err := tt.ds.HashTreeRoot(tt.value, tt.opts...)
			if err != nil || !bytes.Equal(tree.Hash(), root[:]) {
				t.Fatalf("HashTreeRoot = %x, %v; want the tree root %x", root, err, tree.Hash())
			}

			var gindices []int
			var collect func(node *treeproof.Node, gindex int)
			collect = func(node *treeproof.Node, gindex int) {
				if node == nil {
					return
				}
				gindices = append(gindices, gindex)
				collect(node.Left(), gindex*2)
				collect(node.Right(), gindex*2+1)
			}
			collect(tree, 1)

			// One by one, so that everything beside a path is reduced off
			// the tree, and all of them in one call.
			proofs, err := tt.ds.GetProofs(tt.value, gindices, tt.opts...)
			if err != nil {
				t.Fatalf("GetProofs: %v", err)
			}
			for _, gindex := range gindices {
				single, proofErr := tt.ds.GetProofs(tt.value, []int{gindex}, tt.opts...)
				if proofErr != nil {
					t.Fatalf("GetProofs(%d): %v", gindex, proofErr)
				}
				proofs = append(proofs, single[0])
			}
			other := hasher.SHA256
			if tt.alg.Compatible(other) {
				other = secondHash
			}
			for i, got := range proofs {
				gindex := gindices[i%len(gindices)]
				want, proveErr := tree.Prove(gindex)
				if proveErr != nil {
					t.Fatalf("tree.Prove(%d): %v", gindex, proveErr)
				}
				if got.Index != gindex || !bytes.Equal(got.Leaf, want.Leaf) || len(got.Hashes) != len(want.Hashes) {
					t.Fatalf("gindex %d: proof mismatch", gindex)
				}
				for j := range got.Hashes {
					if !bytes.Equal(got.Hashes[j], want.Hashes[j]) {
						t.Fatalf("gindex %d: hash %d = %x, want %x", gindex, j, got.Hashes[j], want.Hashes[j])
					}
				}
				if ok, verifyErr := treeproof.VerifyProof(root[:], got, treeproof.WithAlgorithm(tt.alg)); verifyErr != nil || !ok {
					t.Fatalf("VerifyProof(%d) = %v, %v", gindex, ok, verifyErr)
				}
				if gindex > 1 {
					if ok, _ := treeproof.VerifyProof(root[:], got, treeproof.WithAlgorithm(other)); ok {
						t.Fatalf("proof %d verifies under another hash", gindex)
					}
				}
			}
		})
	}

	// A declaration naming no registered algorithm fails the call.
	if _, err := NewDynSsz(nil).GetProofs(&hashDeclInvalid{A: 1}, []int{1}); !errors.Is(err, sszutils.ErrInvalidTag) {
		t.Fatalf("GetProofs of an unregistered declaration: %v, want ErrInvalidTag", err)
	}

	// A field with only an argument-less HashTreeRoot() is proven under
	// SHA256 and refused under another hash, as HashTreeRoot refuses it.
	type rootOnlyHolder struct {
		N uint64
		L legacyRootStruct
	}
	holder := &rootOnlyHolder{N: 1, L: legacyRootStruct{A: 2, B: 3}}
	if _, err := NewDynSsz(nil).GetProofs(holder, []int{2, 3}); err != nil {
		t.Fatalf("GetProofs under SHA256: %v", err)
	}
	if _, err := NewDynSsz(nil).GetProofs(holder, []int{2, 3}, second); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
		t.Fatalf("GetProofs under the second hash: %v, want ErrHashAlgorithmMismatch", err)
	}
}
