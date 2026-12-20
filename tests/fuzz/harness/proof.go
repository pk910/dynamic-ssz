package harness

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"slices"
	"sync"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/tests/fuzz/corpus"
	"github.com/pk910/dynamic-ssz/treeproof"
)

// proofPicksLen is the length of the header that picks the nodes an input
// proves.
const proofPicksLen = 8

// maxProofNodes is the number of nodes one input proves.
const maxProofNodes = 4

// proofInstances returns the instance that walks a value by reflection and the
// one that hands it to its generated methods.
var proofInstances = sync.OnceValue(func() map[bool][2]*dynssz.DynSsz {
	return map[bool][2]*dynssz.DynSsz{
		false: {
			dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation()),
			dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz()),
		},
		true: {
			dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation(), dynssz.WithExtendedTypes()),
			dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithExtendedTypes()),
		},
	}
})

// Proof takes a type selector, eight bytes that pick nodes, and an SSZ
// encoding. The tree of the value it decodes to must have the root the hasher
// gives, be the same tree by reflection and by generated code, and prove every
// picked node: alone and together, against that root, and not once a proof is
// changed.
func Proof(data []byte) {
	entry, rest, ok := selectEntry(corpus.Registry, data)
	if !ok || len(rest) < proofPicksLen {
		return
	}

	instances := proofInstances()[entry.Extended]
	reflection, generated := instances[0], instances[1]

	value := entry.New()
	if err := reflection.UnmarshalSSZ(value, rest[proofPicksLen:]); err != nil {
		return
	}

	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("proof of %s: %s", entry.Name, fmt.Sprintf(format, args...)))
	}

	root, rootErr := reflection.HashTreeRoot(value)
	tree, treeErr := reflection.GetTree(value)

	if (rootErr == nil) != (treeErr == nil) {
		fail("root err = %v, tree err = %v", rootErr, treeErr)
	}

	if rootErr != nil {
		return
	}

	if !bytes.Equal(tree.Hash(), root[:]) {
		fail("tree root %x, hash tree root %x", tree.Hash(), root)
	}

	generatedTree, err := generated.GetTree(value)
	if err != nil {
		fail("tree by generated code: %v", err)
	}

	if !bytes.Equal(generatedTree.Hash(), root[:]) {
		fail("tree root by generated code %x, hash tree root %x", generatedTree.Hash(), root)
	}

	picks := binary.LittleEndian.Uint64(rest)
	rng := rand.New(rand.NewSource(int64(picks)))
	indices := make([]int, 0, maxProofNodes)

	for range 1 + rng.Intn(maxProofNodes) {
		index := pickNode(tree, rng)
		if !slices.Contains(indices, index) {
			indices = append(indices, index)
		}
	}

	for _, index := range indices {
		proof, err := tree.Prove(index)
		if err != nil {
			fail("prove %d: %v", index, err)
		}

		checkProof(fail, root[:], proof, true)

		generatedProof, err := generatedTree.Prove(index)
		if err != nil {
			fail("prove %d by generated code: %v", index, err)
		}

		if !bytes.Equal(proof.Leaf, generatedProof.Leaf) || !slices.EqualFunc(proof.Hashes, generatedProof.Hashes, bytes.Equal) {
			fail("proof of %d differs between reflection and generated code", index)
		}

		changeProof(proof, rng)
		checkProof(fail, root[:], proof, false)
	}

	checkMultiproof(fail, tree, root[:], indices, rng)

	// An index nothing vouches for is refused or proven, whatever it is.
	if proof, err := tree.Prove(int(int64(picks))); err == nil {
		checkProof(fail, root[:], proof, true)
	}
}

// pickNode walks from the root of tree a random number of steps down a random
// path and returns the generalized index of the node it stops at.
func pickNode(tree *treeproof.Node, rng *rand.Rand) int {
	index := 1

	for range rng.Intn(64) {
		if tree.IsLeaf() {
			break
		}

		next, step := tree.Left(), 0
		if rng.Intn(2) == 1 {
			next, step = tree.Right(), 1
		}

		if next == nil {
			break
		}

		tree, index = next, index*2+step
	}

	return index
}

// checkProof verifies proof against root and requires the given verdict.
func checkProof(fail func(string, ...any), root []byte, proof *treeproof.Proof, valid bool) {
	ok, err := treeproof.VerifyProof(root, proof)
	if ok != valid || (valid && err != nil) {
		fail("proof of %d verified = %v (%v), want %v", proof.Index, ok, err, valid)
	}
}

// changeProof flips one bit of the leaf of proof or of one of its hashes.
func changeProof(proof *treeproof.Proof, rng *rand.Rand) {
	target := proof.Leaf
	if pick := rng.Intn(len(proof.Hashes) + 1); pick > 0 {
		target = proof.Hashes[pick-1]
	}

	target[rng.Intn(len(target))] ^= 1 << rng.Intn(8)
}

// checkMultiproof proves indices together where the tree does that, and
// requires the proof to verify, to survive compression, and to fail once a
// leaf no other index covers is changed.
func checkMultiproof(fail func(string, ...any), tree *treeproof.Node, root []byte, indices []int, rng *rand.Rand) {
	proof, err := tree.ProveMulti(indices)
	if err != nil {
		return
	}

	verify := func(proof *treeproof.Multiproof) bool {
		ok, err := treeproof.VerifyMultiproof(root, proof.Hashes, proof.Leaves, proof.Indices)

		return ok && err == nil
	}

	if !verify(proof) {
		fail("multiproof of %v does not verify", indices)
	}

	restored := proof.Compress().Decompress()
	if !slices.Equal(restored.Indices, proof.Indices) ||
		!slices.EqualFunc(restored.Leaves, proof.Leaves, bytes.Equal) ||
		!slices.EqualFunc(restored.Hashes, proof.Hashes, bytes.Equal) {
		fail("multiproof of %v changes under compression", indices)
	}

	for i, index := range proof.Indices {
		for j, other := range proof.Indices {
			for ancestor := other / 2; i != j && ancestor > 0; ancestor /= 2 {
				if ancestor == index {
					return
				}
			}
		}
	}

	leaf := proof.Leaves[rng.Intn(len(proof.Leaves))]
	leaf[rng.Intn(len(leaf))] ^= 1 << rng.Intn(8)

	if verify(proof) {
		fail("multiproof of %v verifies with a changed leaf", indices)
	}
}

// ProofSeeds returns inputs for Proof: the inputs of DecodeSeeds with a header
// of node picks.
func ProofSeeds(perType int) [][]byte {
	rng := rand.New(rand.NewSource(7))
	seeds := DecodeSeeds(perType)

	for i, seed := range seeds {
		picks := appendRandom(make([]byte, 0, proofPicksLen), rng, proofPicksLen)
		seeds[i] = slices.Concat(seed[:selectorLen], picks, seed[selectorLen:])
	}

	return seeds
}
