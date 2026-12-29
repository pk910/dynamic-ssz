package engine

import (
	"strings"
	"testing"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
	"github.com/pk910/dynamic-ssz/tests/fuzz/corpus"
)

type treeInner struct {
	A uint64
	B uint64
}

// treeFixture stands in for a type with generated methods; walk is what they do.
type treeFixture struct {
	Inner treeInner
	List  []uint64 `ssz-max:"17"`

	walk func(t *treeFixture, hh sszutils.HashWalker) error `ssz-type:"-"`
}

func (t *treeFixture) HashTreeRootWithDyn(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {
	return t.walk(t, hh)
}

func (t *treeInner) hash(hh sszutils.HashWalker) {
	idx := hh.StartTree(sszutils.TreeTypeNone)
	hh.PutUint64(t.A)
	hh.PutUint64(t.B)
	hh.Merkleize(idx)
}

// hashList hashes the list with a limit counted in chunks of the given size.
func (t *treeFixture) hashList(hh sszutils.HashWalker, chunk int) {
	idx := hh.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(8))
	for _, v := range t.List {
		hh.AppendUint64(v)
	}
	hh.FillUpTo32()
	hh.MerkleizeWithMixin(idx, uint64(len(t.List)), sszutils.PackedChunkLimit(chunk, 17, uint64(len(t.List)), 8))
}

// asLeaf leaves the root of a walk alone, without the tree below it.
func asLeaf(hh sszutils.HashWalker, walk func(hh sszutils.HashWalker)) error {
	return hasher.WithDefaultHasher(func(child sszutils.HashWalker) error {
		walk(child)
		root, err := child.HashRoot()
		hh.PutBytes(root[:])
		return err
	})
}

func TestTreeOracle(t *testing.T) {
	inner := func(v *treeFixture, hh sszutils.HashWalker) error { v.Inner.hash(hh); return nil }
	list := func(v *treeFixture, hh sszutils.HashWalker) error { v.hashList(hh, hh.ChunkSize()); return nil }
	sha := func(hh sszutils.HashWalker) bool { return hh.ChunkSize() == sszutils.DefaultChunkSize }

	for _, tc := range []struct {
		name        string
		inner, list func(v *treeFixture, hh sszutils.HashWalker) error
		values      int
		sha, wide   string // expected detail under SHA-256 and under a wide hash
		compared    uint64 // pairs of trees under all hashes
	}{
		{name: "agreeing", inner: inner, list: list, values: 3, compared: 3},
		{name: "over the limit", inner: inner, values: 18, list: func(*treeFixture, sszutils.HashWalker) error {
			return sszutils.ErrListTooBig
		}},
		{
			name: "over the limit and accepted", inner: inner, values: 18, list: list,
			sha: "codegen hash err: <nil>", wide: "codegen hash err: <nil>",
		},
		{
			name: "limit of other chunks", inner: inner, values: 3, compared: 1,
			list: func(v *treeFixture, hh sszutils.HashWalker) error {
				if sha(hh) {
					return list(v, hh)
				}
				v.hashList(hh, 8)
				return nil
			},
			wide: "codegen hash=",
		},
		{
			name: "left child as a leaf", list: list, values: 3, compared: 3,
			inner: func(v *treeFixture, hh sszutils.HashWalker) error {
				if !sha(hh) {
					return inner(v, hh)
				}
				return asLeaf(hh, v.Inner.hash)
			},
			sha: "tree differ: node 2: reflection leaf=false",
		},
		{
			name: "right child as a leaf", inner: inner, values: 3, compared: 3,
			list: func(v *treeFixture, hh sszutils.HashWalker) error {
				if !sha(hh) {
					return list(v, hh)
				}
				return asLeaf(hh, func(hh sszutils.HashWalker) { v.hashList(hh, 32) })
			},
			sha: "tree differ: node 3: reflection leaf=false",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := &treeFixture{Inner: treeInner{A: 1, B: 2}, List: make([]uint64, tc.values)}
			value.walk = func(v *treeFixture, hh sszutils.HashWalker) error {
				idx := hh.StartTree(sszutils.TreeTypeNone)
				if err := tc.inner(v, hh); err != nil {
					return err
				}
				if err := tc.list(v, hh); err != nil {
					return err
				}
				hh.Merkleize(idx)
				return nil
			}

			reporter, err := NewReporter(t.TempDir(), 10)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reporter.Close() }()
			ds := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
			stats := &Stats{}
			e := NewEngine(reporter, stats, ds, ds, 1, 64)
			entry := corpus.TypeEntry{Name: "treeFixture"}

			for _, alg := range append([]*hasher.Algorithm{hasher.SHA256}, wideHashes...) {
				want := tc.wide
				if alg == hasher.SHA256 {
					want = tc.sha
				}
				got := e.checkTrees(entry, ds, value, alg)
				if (got == "") != (want == "") || !strings.Contains(got, want) {
					t.Errorf("%d byte chunks: %q, want %q", alg.ChunkSize(), got, want)
				}
			}
			if got := stats.TreeChecks.Load(); got != tc.compared {
				t.Errorf("%d pairs of trees compared, want %d", got, tc.compared)
			}
			if stats.Panics.Load() != 0 {
				t.Errorf("%d panics", stats.Panics.Load())
			}

			// One value is compared under SHA-256 and under one wide hash.
			var want uint64
			for _, detail := range []string{tc.sha, tc.wide} {
				if detail != "" {
					want++
				}
			}
			e.compareTrees(entry, ds, value)
			if got := stats.TreeMismatches.Load(); got != want || uint64(reporter.IssueCount()) != want {
				t.Errorf("%d mismatches counted and %d reported, want %d", got, reporter.IssueCount(), want)
			}
		})
	}
}
