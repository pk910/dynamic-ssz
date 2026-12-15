package hasher

import (
	"fmt"
	rdebug "runtime/debug"
	"strings"
	"sync"
	"testing"

	"github.com/pk910/dynamic-ssz/sszutils"
	hashtree "github.com/pk910/hashtree-bindings"
)

// TestTwoHashersInterleaved drives two hashers through the progressive case
// of TestAsyncMatchesSync element by element on one goroutine, so that they
// contend for the shared job buffers and runners deterministically, and
// holds each to its synchronous root.
func TestTwoHashersInterleaved(t *testing.T) {
	t.Cleanup(DisableAsyncHashing)
	for _, c := range []struct{ elem, n, cadence int }{{3, 5461, 256}, {8, 4096, 100}, {2, 21845, 100}, {12, 50000, 256}} {
		s := asyncSequence{progressive: true, elemChunks: c.elem, n: c.n, cadence: c.cadence, limit: 1 << 40}
		DisableAsyncHashing()
		ref := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 1, false)
		EnableAsyncHashing(4)
		const k = 3
		hs := make([]*Hasher, k)
		idx := make([]int, k)
		for i := range hs {
			hs[i] = NewHasherWithHashFn(hashtree.HashByteSlice)
			hs[i].SetAsyncHashing(true)
		}
		fills := make([]func(), k)
		chunks := make([][]byte, k)
		for i := range hs {
			chunks[i] = make([]byte, 32)
			fills[i] = seqFiller(1, chunks[i])
			idx[i] = hs[i].StartTree(sszutils.TreeTypeProgressive)
		}
		for e := 0; e < c.n; e++ {
			for i, hh := range hs {
				ci := hh.StartTree(sszutils.TreeTypeNone)
				for q := 0; q < c.elem; q++ {
					fills[i]()
					hh.Append(chunks[i])
				}
				hh.Merkleize(ci)
				if c.cadence > 0 && (e+1)%c.cadence == 0 {
					hh.Collapse()
				}
			}
		}
		for i, hh := range hs {
			hh.MerkleizeProgressiveWithMixin(idx[i], uint64(c.n))
			root, err := hh.HashRoot()
			if err != nil {
				t.Errorf("%s hasher %d: HashRoot: %v", s, i, err)
				continue
			}
			if root != ref {
				t.Errorf("%s hasher %d: root %x != sync %x", s, i, root, ref)
			}
		}
		t.Logf("%s: %d interleaved hashers checked", s, k)
	}
}

// TestHashersConcurrent runs several hashers on their own goroutines at once
// (as parallel subtests of TestAsyncMatchesSync do), each through a
// progressive sequence, and holds every root to the synchronous one.
func TestHashersConcurrent(t *testing.T) {
	t.Cleanup(DisableAsyncHashing)
	cases := []asyncSequence{
		{progressive: true, elemChunks: 3, n: 5461, cadence: 256, limit: 1 << 40},
		{progressive: true, elemChunks: 8, n: 4096, cadence: 100, limit: 1 << 40},
		{progressive: true, elemChunks: 2, n: 21845, cadence: 100, limit: 1 << 40},
		{progressive: true, elemChunks: 12, n: 50000, cadence: 256, limit: 1 << 40},
		{progressive: false, elemChunks: 8, n: 8192, cadence: 256, limit: 1 << 40},
		{progressive: true, elemChunks: 5, n: 4095, cadence: 100, limit: 1 << 40},
	}
	DisableAsyncHashing()
	refs := make([][32]byte, len(cases))
	for i, s := range cases {
		refs[i] = runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 1, false)
	}
	EnableAsyncHashing(4)
	for round := 0; round < 5; round++ {
		type result struct {
			i    int
			root [32]byte
			err  any
		}
		out := make(chan result, len(cases)*2)
		for rep := 0; rep < 2; rep++ {
			for i, s := range cases {
				go func(i int, s asyncSequence) {
					defer func() {
						if r := recover(); r != nil {
							out <- result{i: i, err: r}
						}
					}()
					hh := NewHasherWithFn(hashtree.HashByteSlice)
					hh.SetAsyncHashing(true)
					out <- result{i: i, root: runAsyncSequenceNoFatal(hh, s, 1)}
				}(i, s)
			}
		}
		for k := 0; k < len(cases)*2; k++ {
			r := <-out
			if r.err != nil {
				t.Errorf("round %d %s: %v", round, cases[r.i], r.err)
			} else if r.root != refs[r.i] {
				t.Errorf("round %d %s: root %x != sync %x", round, cases[r.i], r.root, refs[r.i])
			}
		}
	}
}

func NewHasherWithFn(fn HashFn) *Hasher { return NewHasherWithHashFn(fn) }

// runAsyncSequenceNoFatal is runAsyncSequence without the testing.T: a
// HashRoot error is raised as a panic for the caller to report.
func runAsyncSequenceNoFatal(hh *Hasher, s asyncSequence, seed int64) [32]byte {
	chunk := make([]byte, 32)
	fill := seqFiller(seed, chunk)
	treeType := sszutils.TreeTypeBinary
	if s.progressive || s.activeFields {
		treeType = sszutils.TreeTypeProgressive
	}
	idx := hh.StartTree(treeType)
	for i := 0; i < s.rawPrefix; i++ {
		fill()
		hh.Append(chunk)
		if s.cadence > 0 && (i+1)%s.cadence == 0 {
			hh.Collapse()
		}
	}
	for i := 0; i < s.n; i++ {
		if s.elemChunks == 0 {
			fill()
			hh.Append(chunk)
		} else {
			ci := hh.StartTree(sszutils.TreeTypeNone)
			for c := 0; c < s.elemChunks; c++ {
				fill()
				hh.Append(chunk)
			}
			hh.Merkleize(ci)
		}
		if s.cadence > 0 && (i+1)%s.cadence == 0 {
			hh.Collapse()
		}
	}
	switch {
	case s.activeFields:
		hh.MerkleizeProgressiveWithActiveFields(idx, []byte{0xff, 0xff})
	case s.progressive:
		hh.MerkleizeProgressiveWithMixin(idx, uint64(s.n))
	default:
		hh.MerkleizeWithMixin(idx, uint64(s.n), s.limit)
	}
	root, err := hh.HashRoot()
	if err != nil {
		panic("HashRoot: " + err.Error())
	}
	return root
}

var progDumpMu sync.Mutex
var progDumps []string

func init() {
	traceProgHook = func(h *Hasher, layer *treeLayer, subtreeStart, activeChunks int) {
		var counts []uint32
		for d := 0; d <= layer.maxDepth; d++ {
			counts = append(counts, layer.counts[d])
		}
		s := fmt.Sprintf("PROGDUMP level=%d count=%d active=%d subtreeStart=%d bufIdx=%d regionStart=%d len=%d counts=%v maxDepth=%d collapsed=%v pend=%d jobs=%d jobMaxEnd=%d queuedEnd=%d async=%v hashErr=%v",
			layer.progressiveLevel, layer.progressiveCount, activeChunks, subtreeStart, layer.bufIdx, h.binaryRegionStart(layer), len(h.buf), counts, layer.maxDepth, layer.collapsed, layer.pendCount, h.jobCount, h.jobMaxEnd, h.queuedEnd, h.asyncShared() != nil, h.hashErr)
		progDumpMu.Lock()
		progDumps = append(progDumps, s)
		progDumpMu.Unlock()
	}
}

func init() {
	traceLimitHook = func(h *Hasher, layer *treeLayer, where string, chunks, limit uint64) {
		var ls string
		if layer != nil {
			var counts []uint32
			for d := 0; d <= layer.maxDepth; d++ {
				counts = append(counts, layer.counts[d])
			}
			ls = fmt.Sprintf(" layer{prog=%v level=%d count=%d bufIdx=%d counts=%v maxDepth=%d collapsed=%v pend=%d}", layer.progressive, layer.progressiveLevel, layer.progressiveCount, layer.bufIdx, counts, layer.maxDepth, layer.collapsed, layer.pendCount)
		}
		s := fmt.Sprintf("LIMITDUMP %s chunks=%d limit=%d len=%d layers=%d jobs=%d jobMaxEnd=%d queuedEnd=%d async=%v%s\nSTACK %s",
			where, chunks, limit, len(h.buf), h.layerCount+1, h.jobCount, h.jobMaxEnd, h.queuedEnd, h.asyncShared() != nil, ls, strings.ReplaceAll(string(rdebug.Stack()), "\n", " | "))
		progDumpMu.Lock()
		progDumps = append(progDumps, s)
		progDumpMu.Unlock()
	}
}

func TestZZProgDumps(t *testing.T) {
	progDumpMu.Lock()
	defer progDumpMu.Unlock()
	for _, s := range progDumps {
		t.Log(s)
	}
	progDumps = nil
}
