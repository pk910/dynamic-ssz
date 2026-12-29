package engine

import (
	"bytes"
	"fmt"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
	"github.com/pk910/dynamic-ssz/tests/fuzz/corpus"
	"github.com/pk910/dynamic-ssz/treeproof"
)

// compareTrees compares the proof trees the two engines build for a value with
// each other and with its hash tree root, under SHA-256 and under one hash of
// another chunk size. The wide hash is drawn per value: every type meets all of
// them over a campaign, at the cost of one.
func (e *Engine) compareTrees(entry corpus.TypeEntry, ds *dynssz.DynSsz, instance any) {
	for _, alg := range []*hasher.Algorithm{hasher.SHA256, wideHashes[e.rng.Intn(len(wideHashes))]} {
		detail := e.checkTrees(entry, ds, instance, alg)
		if detail == "" {
			continue
		}

		e.stats.TreeMismatches.Add(1)
		// A value over a limit has no encoding, and is reported without one.
		encoded, _ := ds.MarshalSSZ(instance)
		e.reporter.Report(&Issue{
			Type:     IssueTreeMismatch,
			TypeName: fmt.Sprintf("%s [%d byte chunks]", entry.Name, alg.ChunkSize()),
			Details:  detail,
			Data:     encoded,
		})
	}
}

// checkTrees hashes a value and builds its tree with both engines, and returns
// what differs, or "" where all four agree. They have to agree on refusing a
// value too.
func (e *Engine) checkTrees(entry corpus.TypeEntry, ds *dynssz.DynSsz, instance any, alg *hasher.Algorithm) string {
	engines := []struct {
		name string
		walk func(ds *dynssz.DynSsz, source any, hh sszutils.HashWalker) error
	}{
		{"reflection", e.walkReflection},
		{"codegen", e.walkCodegen},
	}

	var (
		wantRoot []byte
		wantErr  error
		trees    []*treeproof.Node
	)
	for i, engine := range engines {
		var root, treeRoot []byte
		var tree *treeproof.Node

		hashErr := e.catchPanic(fmt.Sprintf("%s-hash[%s]", engine.name, entry.Name), entry, nil, func() error {
			return alg.WithHasher(func(hh sszutils.HashWalker) (err error) {
				if err = engine.walk(ds, instance, hh); err == nil {
					root, err = hh.HashRootTo(nil)
				}
				return err
			})
		})
		treeErr := e.catchPanic(fmt.Sprintf("%s-tree[%s]", engine.name, entry.Name), entry, nil, func() error {
			w := treeproof.NewWrapper(treeproof.WithAlgorithm(alg))
			err := engine.walk(ds, instance, w)
			if err == nil {
				tree, err = w.Root()
			}
			if err == nil {
				err = tree.Finalize()
			}
			if err == nil {
				treeRoot = tree.Hash()
			}
			return err
		})
		if isPanicError(hashErr) || isPanicError(treeErr) {
			return "" // reported by catchPanic
		}

		if i == 0 {
			wantRoot, wantErr = root, hashErr
		}
		for _, got := range []struct {
			name string
			root []byte
			err  error
		}{
			{"hash", root, hashErr},
			{"tree", treeRoot, treeErr},
		} {
			if (got.err == nil) != (wantErr == nil) {
				return fmt.Sprintf("%s %s err: %v, reflection hash err: %v", engine.name, got.name, got.err, wantErr)
			}
			if !bytes.Equal(got.root, wantRoot) {
				return fmt.Sprintf("%s %s=%x, reflection hash=%x", engine.name, got.name, got.root, wantRoot)
			}
		}
		trees = append(trees, tree)
	}
	if wantErr != nil {
		return "" // both refuse the value, which has no tree
	}

	e.stats.TreeChecks.Add(1)
	if err := sameTree(trees[0], trees[1], 1); err != nil {
		return fmt.Sprintf("reflection and codegen tree differ: %v", err)
	}
	return ""
}

// sameTree compares two trees node by node and returns the first difference.
// Equal roots do not make them equal: a subtree that was added as a single leaf
// has the right root and no proofs for what is below it. index is the
// generalized index of the nodes.
func sameTree(a, b *treeproof.Node, index uint64) error {
	if a.IsLeaf() != b.IsLeaf() || a.IsEmpty() != b.IsEmpty() {
		return fmt.Errorf("node %d: reflection leaf=%v empty=%v, codegen leaf=%v empty=%v",
			index, a.IsLeaf(), a.IsEmpty(), b.IsLeaf(), b.IsEmpty())
	}
	if a.IsLeaf() || a.IsEmpty() {
		if !bytes.Equal(a.Value(), b.Value()) {
			return fmt.Errorf("node %d: reflection=%x, codegen=%x", index, a.Value(), b.Value())
		}
		return nil
	}

	if err := sameTree(a.Left(), b.Left(), 2*index); err != nil {
		return err
	}
	return sameTree(a.Right(), b.Right(), 2*index+1)
}
