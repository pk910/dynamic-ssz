package engine

import (
	"bytes"
	"fmt"
	"math"
	"slices"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/tests/fuzz/corpus"
	"github.com/pk910/dynamic-ssz/treeproof"
)

func (e *Engine) oracleChecks(entry corpus.TypeEntry, ds *dynssz.DynSsz, instance any) {
	report := func(issueType IssueType, kind, detail string, data []byte) {
		e.reporter.Report(&Issue{
			Type: issueType, TypeName: entry.Name + " [" + kind + "]",
			Details: detail, Data: data,
		})
	}

	encoded, err := ds.MarshalSSZ(instance)
	if err != nil {
		return
	}
	root, err := ds.HashTreeRoot(instance)
	if err != nil {
		return
	}

	e.stats.OracleChecks.Add(1)
	if size, err := ds.SizeSSZ(instance); err == nil && size != len(encoded) {
		report(IssueSizeMismatch, "size", fmt.Sprintf("SizeSSZ=%d len(MarshalSSZ)=%d", size, len(encoded)), encoded)
	}

	if e.reference {
		detail, supported, ok := referenceCheck(instance, encoded, root)
		if supported {
			e.stats.ReferenceChecks.Add(1)
			if !ok {
				report(IssueReferenceMismatch, "reference", detail, encoded)
			}
			// A value with a root under one hash has one under every hash.
			secondRoot, secondErr := ds.HashTreeRoot(instance, dynssz.WithHashAlgorithm(secondHash))
			if secondErr != nil {
				report(IssueReferenceMismatch, "reference", fmt.Sprintf("second hash root: %v", secondErr), encoded)
			} else if detail, ok = referenceSecondHashCheck(instance, secondRoot); !ok {
				report(IssueReferenceMismatch, "reference", detail, encoded)
			}
		} else {
			e.stats.ReferenceSkips.Add(1)
		}
	}

	native := e.dsNative
	if entry.Extended {
		native = e.dsNativeExtended
	}
	if native != nil {
		if nativeRoot, err := native.HashTreeRoot(instance); err == nil && nativeRoot != root {
			e.stats.HTRMismatches.Add(1)
			report(IssueHTRMismatch, "fast-vs-native", fmt.Sprintf("fast=%x native=%x", root, nativeRoot), encoded)
		}
	}

	hh := hasher.NewHasher()
	if err := ds.HashTreeRootWith(instance, hh); err == nil {
		if suppliedRoot, err := hh.HashRoot(); err == nil && suppliedRoot != root {
			e.stats.HTRMismatches.Add(1)
			report(IssueHTRMismatch, "HashTreeRootWith", fmt.Sprintf("public=%x supplied=%x", root, suppliedRoot), encoded)
		}
	}
	for i := 0; i < 2; i++ {
		if repeated, err := ds.HashTreeRoot(instance); err == nil && repeated != root {
			report(IssueNonDeterministic, "determinism", fmt.Sprintf("initial=%x repeat-%d=%x", root, i, repeated), encoded)
			break
		}
	}

	// GetProofs gives the proofs of the tree GetTree builds, with the
	// reflection walk and with the generated one, under either hash.
	walkers := map[string]*dynssz.DynSsz{"reflection": ds, "generated": e.dsUnknown}
	if entry.Extended {
		walkers["generated"] = e.dsUnknownExtended
	}
	for name, walker := range walkers {
		if walker == nil {
			continue
		}
		var opts []dynssz.CallOption
		if e.rng.Intn(2) == 0 {
			opts = append(opts, dynssz.WithHashAlgorithm(secondHash))
		}
		_ = e.catchPanic("GetProofs["+name+"]", entry, encoded, func() error {
			if detail := e.proofCheck(walker, instance, opts); detail != "" {
				report(IssueProofMismatch, "GetProofs "+name, detail, encoded)
			}
			return nil
		})
	}
}

// proofCheck proves a few generalized indices of the value one by one and in
// one call, and one index below a leaf. It returns what differs from the
// proofs of the tree GetTree builds, or an empty string.
func (e *Engine) proofCheck(ds *dynssz.DynSsz, instance any, opts []dynssz.CallOption) string {
	tree, err := ds.GetTree(instance, opts...)
	if err != nil {
		if _, proofErr := ds.GetProofs(instance, []int{1}, opts...); proofErr == nil {
			return fmt.Sprintf("GetTree fails (%v), GetProofs does not", err)
		}
		return ""
	}

	var nodes, leaves []int
	var collect func(node *treeproof.Node, gindex int)
	collect = func(node *treeproof.Node, gindex int) {
		if node == nil {
			return
		}
		nodes = append(nodes, gindex)
		if node.IsLeaf() {
			leaves = append(leaves, gindex)
		}
		// Deeper nodes have no generalized index an int holds.
		if gindex <= math.MaxInt/4 {
			collect(node.Left(), gindex*2)
			collect(node.Right(), gindex*2+1)
		}
	}
	collect(tree, 1)

	gindices := make([]int, 0, 6)
	for i := 0; i < 5; i++ {
		gindices = append(gindices, nodes[e.rng.Intn(len(nodes))])
	}
	compare := func(gindex int, got *treeproof.Proof) string {
		want, proveErr := tree.Prove(gindex)
		if proveErr != nil {
			return fmt.Sprintf("tree.Prove(%d): %v", gindex, proveErr)
		}
		if got.Index != gindex || !bytes.Equal(got.Leaf, want.Leaf) || !slices.EqualFunc(got.Hashes, want.Hashes, bytes.Equal) {
			return fmt.Sprintf("the proof of gindex %d differs from the tree's", gindex)
		}
		return ""
	}

	batch, err := ds.GetProofs(instance, gindices, opts...)
	if err != nil {
		return fmt.Sprintf("GetProofs(%v): %v", gindices, err)
	}
	for i, gindex := range gindices {
		single, err := ds.GetProofs(instance, []int{gindex}, opts...)
		if err != nil {
			return fmt.Sprintf("GetProofs(%d): %v", gindex, err)
		}
		for _, got := range []*treeproof.Proof{single[0], batch[i]} {
			if detail := compare(gindex, got); detail != "" {
				return detail
			}
		}
	}

	// Below a leaf the tree has a node only inside zero padding, and
	// GetProofs proves what the tree proves.
	if below := leaves[e.rng.Intn(len(leaves))]; below <= math.MaxInt/4 {
		below = below*2 + e.rng.Intn(2)
		_, treeErr := tree.Prove(below)
		got, err := ds.GetProofs(instance, []int{below}, opts...)
		switch {
		case (treeErr == nil) != (err == nil):
			return fmt.Sprintf("gindex %d below a leaf: tree.Prove: %v, GetProofs: %v", below, treeErr, err)
		case err == nil:
			return compare(below, got[0])
		}
	}

	return ""
}
