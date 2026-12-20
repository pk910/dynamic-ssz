// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package walker

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/internal/dummyhash"
	"github.com/pk910/dynamic-ssz/treeproof"
)

// Both walkers build the same tree from the same program. The comparison runs
// after every call, so a divergence names the call that caused it rather than
// only the root at the end.
func TestWalkerParity(t *testing.T) {
	t.Parallel()
	// The seeds are independent, so they run in groups across the available
	// cores rather than one after another.
	const seeds, groups = 2000, 8
	for g := range groups {
		t.Run(fmt.Sprintf("group%d", g), func(t *testing.T) {
			t.Parallel()
			runSeeds(t, int64(g)*seeds/groups, int64(g+1)*seeds/groups)
		})
	}
}

func runSeeds(t *testing.T, from, to int64) {
	t.Helper()
	for seed := from; seed < to; seed++ {
		prog, openAfter := GenerateWithScopes(rand.New(rand.NewSource(seed)))
		// Every prefix is compared as a program of its own, closed off, so a
		// difference names the call that introduced it rather than the root at
		// the end. The whole program is the last prefix.
		for k := 1; k <= len(prog); k++ {
			full := append(append([]Op(nil), prog[:k]...), CloseScopes(openAfter[k-1])...)
			if err := Compare(full); err != nil {
				t.Fatalf("seed %d, after step %d (%s): %v\nprogram:\n%s",
					seed, k-1, prog[k-1], err, String(full))
			}
		}
	}
}

// The walkers agree under every chunk size: on chunks every value size
// divides, as those of 32 and 64 bytes, and on chunks that packed values of
// some size do not fill evenly, as those of 36, 40 and 48 bytes. The programs
// are the ones of TestWalkerParity, written as code for any chunk size is.
func TestWalkerParityChunkSizes(t *testing.T) {
	t.Parallel()
	for _, chunk := range []int{36, 40, 48, 64} {
		alg, err := hasher.AlgorithmFor(dummyhash.Pairs(chunk), chunk)
		if err != nil {
			t.Fatalf("AlgorithmFor: %v", err)
		}
		t.Run(fmt.Sprintf("chunk%d", chunk), func(t *testing.T) {
			t.Parallel()
			roots := 0
			for seed := int64(0); seed < 400; seed++ {
				prog, openAfter := GenerateWithScopes(rand.New(rand.NewSource(seed)))
				prog = Sized(prog, openAfter)
				for k := 1; k <= len(prog); k++ {
					full := append(append([]Op(nil), prog[:k]...), CloseScopes(openAfter[k-1])...)
					if err := CompareWith(alg, full); err != nil {
						t.Fatalf("seed %d, after step %d (%s): %v\nprogram:\n%s",
							seed, k-1, prog[k-1], err, String(full))
					}
				}
				if root, err := Run(hasher.NewHasherWithAlgorithm(alg), prog, nil); err == nil && len(root) == chunk {
					roots++
				}
			}
			// The programs have to reach roots, or the comparison says nothing
			// about the trees.
			if roots < 100 {
				t.Errorf("only %d of 400 programs have a root", roots)
			}
		})
	}
}

// The tree the walker builds is not only the right root: every leaf of it
// proves against that root. A program whose tree cannot be finalized is one
// the hasher also refuses, which compareWalkers already pins.
func TestWalkerParityProofs(t *testing.T) {
	for seed := int64(0); seed < 200; seed++ {
		prog := Generate(rand.New(rand.NewSource(seed)))
		w := treeproof.NewWrapper()
		if _, err := Run(w, prog, nil); err != nil {
			continue
		}
		root, err := w.Root()
		if err != nil {
			continue
		}
		if err := root.Finalize(); err != nil {
			t.Fatalf("seed %d: finalize: %v\nprogram:\n%s", seed, err, String(prog))
		}
		hash := root.Hash()
		for _, gindex := range leafIndices(root, 1, 0) {
			proof, err := root.Prove(gindex)
			if err != nil {
				t.Fatalf("seed %d: prove %d: %v", seed, gindex, err)
			}
			ok, err := treeproof.VerifyProof(hash, proof)
			if err != nil || !ok {
				t.Fatalf("seed %d: proof for %d verified = %v, %v\nprogram:\n%s", seed, gindex, ok, err, String(prog))
			}
		}
	}
}

// A program read from bytes holds the walkers to the same contract as a
// generated one, under every chunk size.
func TestWalkerParityDecoded(t *testing.T) {
	t.Parallel()

	chunks := []int{36, 40, 48, 64}
	algs := make([]*hasher.Algorithm, 1, 1+len(chunks))

	for _, chunk := range chunks {
		alg, err := hasher.AlgorithmFor(dummyhash.Pairs(chunk), chunk)
		if err != nil {
			t.Fatalf("AlgorithmFor: %v", err)
		}
		algs = append(algs, alg)
	}

	rng := rand.New(rand.NewSource(1))
	for i := range 2000 {
		data := make([]byte, rng.Intn(200))
		_, _ = rng.Read(data)

		prog, openAfter := Decode(data)
		if len(prog) != len(openAfter) || len(openAfter[len(openAfter)-1]) != 0 {
			t.Fatalf("input %d: %d calls, %d scope lists, %d scopes left open",
				i, len(prog), len(openAfter), len(openAfter[len(openAfter)-1]))
		}

		for _, alg := range algs {
			run := prog
			if alg != nil {
				run = Sized(prog, openAfter)
			}
			if err := CompareWith(alg, run); err != nil {
				t.Fatalf("input %d: %v\nprogram:\n%s", i, err, String(run))
			}
		}
	}
}

// leafIndices collects the generalized index of every leaf, bounded so a wide
// tree does not turn one program into thousands of proofs.
func leafIndices(n *treeproof.Node, gindex, depth int) []int {
	if n == nil || depth > 12 {
		return nil
	}
	if n.Left() == nil && n.Right() == nil {
		return []int{gindex}
	}
	idx := leafIndices(n.Left(), gindex*2, depth+1)
	if len(idx) < 64 {
		idx = append(idx, leafIndices(n.Right(), gindex*2+1, depth+1)...)
	}
	return idx
}
