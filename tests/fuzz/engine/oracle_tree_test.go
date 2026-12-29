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

func (t *treeFixture) hashList(hh sszutils.HashWalker, limit uint64) {
	idx := hh.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(8))
	for _, v := range t.List {
		hh.AppendUint64(v)
	}
	hh.FillUpTo32()
	hh.MerkleizeWithMixin(idx, uint64(len(t.List)), limit)
}

func TestTreeOracle(t *testing.T) {
	for _, tc := range []struct {
		name  string
		inner func(t *treeFixture, hh sszutils.HashWalker) error
		chunk int    // chunk size of the list limit, 0 for the one of the walk
		sha   string // expected detail under SHA-256
		wide  string // expected detail under a wide hash
	}{
		{name: "agreeing"},
		{
			// 17 values are 5 chunks of 32 bytes and 4 of 40.
			name:  "limit of 32 byte chunks",
			chunk: 32,
			wide:  "codegen hash=",
		},
		{
			name: "child as a single leaf",
			inner: func(t *treeFixture, hh sszutils.HashWalker) error {
				if hh.ChunkSize() != sszutils.DefaultChunkSize {
					t.Inner.hash(hh)
					return nil
				}
				return hasher.WithDefaultHasher(func(child sszutils.HashWalker) error {
					t.Inner.hash(child)
					root, err := child.HashRoot()
					hh.PutBytes(root[:])
					return err
				})
			},
			sha: "tree differ: node 2: reflection leaf=false",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := &treeFixture{Inner: treeInner{A: 1, B: 2}, List: []uint64{1, 2, 3}}
			value.walk = func(v *treeFixture, hh sszutils.HashWalker) error {
				idx := hh.StartTree(sszutils.TreeTypeNone)
				if tc.inner == nil {
					v.Inner.hash(hh)
				} else if err := tc.inner(v, hh); err != nil {
					return err
				}
				chunk := hh.ChunkSize()
				if tc.chunk != 0 {
					chunk = tc.chunk
				}
				v.hashList(hh, sszutils.PackedChunkLimit(chunk, 17, uint64(len(v.List)), 8))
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

			want := map[*hasher.Algorithm]string{hasher.SHA256: tc.sha, wideHashes[0]: tc.wide}
			for alg, detail := range want {
				got := e.checkTrees(entry, ds, value, alg)
				if (got == "") != (detail == "") || !strings.Contains(got, detail) {
					t.Errorf("%d byte chunks: %q, want %q", alg.ChunkSize(), got, detail)
				}
			}
			if got := stats.TreeChecks.Load(); tc.wide == "" && got != 2 {
				t.Errorf("%d pairs of trees compared, want 2", got)
			}
			if stats.Panics.Load() != 0 {
				t.Errorf("%d panics", stats.Panics.Load())
			}
		})
	}
}
