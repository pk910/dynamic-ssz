// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

// Package main demonstrates merkleization with a hash of another chunk size
// than 32 bytes: keccak320, whose digests, and with them every node, leaf and
// root of a tree, are 40 bytes. The hash comes from
// github.com/pk910/keccaktree and is made available to dynamic-ssz as a hash
// algorithm of the application's own. It is SHAKE256 with an output of 40
// bytes, the hash of the EIP-8526 draft, so the roots are those of that draft.
package main

import (
	"errors"
	"fmt"
	"log"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
	"github.com/pk910/dynamic-ssz/treeproof"
	"github.com/pk910/keccaktree"
)

// Keccak320 merkleizes with keccak320 over 40-byte chunks. The algorithm is
// made once, from the function that hashes pairs of chunks and the size of a
// chunk, and registered under the name an ssz-hash annotation calls it by.
var Keccak320 = func() *hasher.Algorithm {
	alg, err := hasher.AlgorithmFor(keccaktree.HashByteSlice320, 40)
	if err == nil {
		err = hasher.RegisterAlgorithm("keccak320", alg)
	}
	if err != nil {
		panic(err)
	}

	return alg
}()

// Checkpoint refers to a block by a 40-byte root.
type Checkpoint struct {
	Epoch uint64
	Root  [40]byte
}

// Block declares no hash: the caller names the algorithm it is hashed with.
type Block struct {
	Slot        uint64
	ParentRoot  [40]byte
	Balances    []uint64     `ssz-max:"1024"`
	Checkpoints []Checkpoint `ssz-max:"16"`
}

// SealedBlock has the layout of Block and declares keccak320 for its tree,
// which suits a type that exists under one hash only.
type SealedBlock struct {
	Slot        uint64
	ParentRoot  [40]byte
	Balances    []uint64     `ssz-max:"1024"`
	Checkpoints []Checkpoint `ssz-max:"16"`
}

var _ = sszutils.Annotate[SealedBlock](`ssz-hash:"keccak320"`)

func main() {
	fmt.Println("Dynamic SSZ keccak320 Example")
	fmt.Println("=============================")

	block := &Block{
		Slot:       12345,
		ParentRoot: [40]byte{1, 2, 3, 39: 40},
		Balances:   []uint64{32e9, 32e9, 31e9, 32e9, 33e9, 32e9, 16e9},
		Checkpoints: []Checkpoint{
			{Epoch: 385, Root: [40]byte{0xaa, 39: 0xbb}},
			{Epoch: 386, Root: [40]byte{0xcc, 39: 0xdd}},
		},
	}
	ds := dynssz.NewDynSsz(nil)

	// The root is one chunk of the algorithm: 40 bytes. HashTreeRootTo
	// appends it to the buffer it is given.
	root, err := ds.HashTreeRootTo(block, nil, dynssz.WithHashAlgorithm(Keccak320))
	if err != nil {
		log.Fatalf("keccak320 root: %v", err)
	}
	fmt.Printf("\nkeccak320 root (%d bytes): %x\n", len(root), root)

	// SHA-256 stays the default, with its 32-byte root.
	sha, err := ds.HashTreeRoot(block)
	if err != nil {
		log.Fatalf("SHA-256 root: %v", err)
	}
	fmt.Printf("SHA-256 root   (%d bytes): %x\n", len(sha), sha)

	// HashTreeRoot returns 32 bytes, so it has no root to return under an
	// algorithm of another chunk size.
	if _, err = ds.HashTreeRoot(block, dynssz.WithHashAlgorithm(Keccak320)); !errors.Is(err, sszutils.ErrChunkSizeMismatch) {
		log.Fatalf("32-byte root under keccak320: %v", err)
	}
	fmt.Printf("\nHashTreeRoot under keccak320 is refused: %v\n", err)

	// An instance can hash with keccak320 throughout, and a type can declare
	// it. Both give the root of the call above.
	keccakDs := dynssz.NewDynSsz(nil, dynssz.WithDefaultHashAlgorithm(Keccak320))
	byInstance, err := keccakDs.HashTreeRootTo(block, nil)
	if err != nil {
		log.Fatalf("root by the instance default: %v", err)
	}
	sealed := SealedBlock(*block)
	byDeclaration, err := ds.HashTreeRootTo(&sealed, nil)
	if err != nil {
		log.Fatalf("root of the declared hash: %v", err)
	}
	fmt.Printf("\nBy instance default: %x\n", byInstance)
	fmt.Printf("By ssz-hash tag:     %x\n", byDeclaration)

	// Packed values fill the chunk: five uint64 values make one 40-byte leaf,
	// so the seven balances take two leaves, where SHA-256 has four values a
	// leaf. The tree shows it, and its proofs are made of 40-byte hashes.
	tree, err := ds.GetTree(block, dynssz.WithHashAlgorithm(Keccak320))
	if err != nil {
		log.Fatalf("tree: %v", err)
	}

	// Block has four fields, so they sit at generalized indices 4 to 7. The
	// balances are field 2 (index 6): their data root is its left child (12)
	// and the list has room for ceil(1024/5) = 205 chunks, a subtree of 256
	// leaves. The first leaf of the balances is index 12*256.
	const firstBalances = 12 * 256
	proof, err := tree.Prove(firstBalances)
	if err != nil {
		log.Fatalf("proof: %v", err)
	}
	fmt.Printf("\nFirst leaf of the balances (%d bytes, five values): %x\n", len(proof.Leaf), proof.Leaf)
	fmt.Printf("Proof: %d sibling hashes of %d bytes each\n", len(proof.Hashes), len(proof.Hashes[0]))

	// A proof does not record its algorithm: the verifier names it.
	ok, err := treeproof.VerifyProof(root, proof, treeproof.WithAlgorithm(Keccak320))
	if err != nil || !ok {
		log.Fatalf("proof verification: %v, %v", ok, err)
	}
	fmt.Println("Proof verifies against the keccak320 root")
}
