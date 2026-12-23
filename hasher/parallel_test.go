// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pk910/dynamic-ssz/internal/dummyhash"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// walkKey is the bytes the test elements put: 48 of them, read only.
var walkKey = func() (key [48]byte) {
	for i := range key {
		key[i] = byte(i*7 + 1)
	}
	return key
}()

// walkElem hashes the element v of a test list into hh, leaving one chunk.
type walkElem func(hh sszutils.HashWalker, v int)

// walkElems are element shapes that leave one chunk each: a container whose
// fields queue small reductions, a root, a value of two chunks, and a list
// with a length mixin.
var walkElems = map[string]walkElem{
	"container": walkContainer,
	"root": func(hh sszutils.HashWalker, v int) {
		hh.PutUint64(uint64(v) + 7)
	},
	"two chunks": func(hh sszutils.HashWalker, v int) {
		hh.PutBytes(walkKey[v%8 : v%8+40])
	},
	"list": func(hh sszutils.HashWalker, v int) {
		n := v % 5
		idx := hh.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
		for j := range n {
			hh.AppendUint64(uint64(v*8 + j))
		}
		hh.FillUpTo32()
		hh.MerkleizeWithMixin(idx, uint64(n), sszutils.CalculateLimit(16, uint64(n), 8))
	},
}

// walkContainer hashes a container of eight fields, two of them of more than
// one chunk.
func walkContainer(hh sszutils.HashWalker, v int) {
	idx := hh.StartTree(sszutils.TreeTypeNone)
	hh.PutBytes(walkKey[:])
	hh.PutBytes(walkKey[v%16 : v%16+32])
	hh.PutUint64(uint64(v) * 3)
	hh.PutBool(v%3 == 0)
	hh.PutUint64(uint64(v) + 1)
	hh.PutUint64(uint64(v) + 2)
	hh.PutUint64(uint64(v) + 3)
	hh.PutUint64(uint64(v) + 4)
	hh.Merkleize(idx)
}

// walkContainers is the loop generated code runs for a range of a list of
// containers. It captures nothing, as a generated function literal.
func walkContainers(hh sszutils.HashWalker, s []int, from, to int) error {
	for i := from; i < to; i++ {
		walkContainer(hh, s[i])
		if (i+1)%256 == 0 {
			hh.Collapse()
		}
	}
	return nil
}

// walkRange returns the loop over a range of a list of elem, which fails at
// the element of value failAt.
func walkRange(elem walkElem, failAt int) func(hh sszutils.HashWalker, s []int, from, to int) error {
	return func(hh sszutils.HashWalker, s []int, from, to int) error {
		for i := from; i < to; i++ {
			if s[i] == failAt {
				return fmt.Errorf("element %d", i)
			}
			elem(hh, s[i])
			if (i+1)%256 == 0 {
				hh.Collapse()
			}
		}
		return nil
	}
}

// walkList returns a list of n elements.
func walkList(n int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = i*3 + 1
	}
	return s
}

// listRoot hashes a list behind a leading field: a binary scope closed as a
// vector for limit 0 and with the limit otherwise, or a progressive one. The
// elements go through sszutils.WalkElements when parallel is set and through
// the plain loop otherwise.
func listRoot(t *testing.T, hh *Hasher, s []int, walk func(sszutils.HashWalker, []int, int, int) error, limit uint64, progressive, parallel bool) []byte {
	t.Helper()
	scope := sszutils.TreeTypeBinary
	if progressive {
		scope = sszutils.TreeTypeProgressive
	}
	if hh.ChunkSize() != sszutils.DefaultChunkSize {
		scope |= sszutils.TreeTypeUnpacked
	}

	outer := hh.StartTree(sszutils.TreeTypeNone)
	hh.PutUint64(42)
	idx := hh.StartTree(scope)
	var err error
	if parallel {
		err = sszutils.WalkElements(hh, s, walk)
	} else {
		err = walk(hh, s, 0, len(s))
	}
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	switch {
	case progressive:
		hh.MerkleizeProgressiveWithMixin(idx, uint64(len(s)))
	case limit == 0:
		hh.Merkleize(idx)
	default:
		hh.MerkleizeWithMixin(idx, uint64(len(s)), limit)
	}
	hh.PutUint64(43)
	hh.Merkleize(outer)
	root, err := hh.HashRootTo(nil)
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	return root
}

// A parallel walk gives the root of the plain loop, in a binary scope and in
// a progressive one: around the lengths from which a list is cut into spans,
// with and without elements behind the last whole span, and where the spans
// end with a progressive group.
func TestWalkParallelMatchesLoop(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(24)
	t.Cleanup(DisableAsyncHashing)

	// 341 elements lie in the progressive groups narrower than a span; the
	// groups behind them end at 1365, 5461 and 21845 elements.
	lengths := []int{0, 1, parallelFirst, 2*parallelSpan - 1, 2 * parallelSpan, 2*parallelSpan + 1,
		parallelFirst + 2*parallelSpan - 1, parallelFirst + 2*parallelSpan, 5000, 5460, 5461, 5462, 9000}
	for name, elem := range walkElems {
		walk := walkRange(elem, -1)
		for _, n := range lengths {
			s := walkList(n)
			for _, shape := range []struct {
				limit       uint64
				progressive bool
			}{{limit: 0}, {limit: 1 << 20}, {limit: 1 << 40}, {progressive: true}} {
				want := listRoot(t, FastHasherPool.Get(), s, walk, shape.limit, shape.progressive, false)

				hh := FastHasherPool.Get()
				hh.SetAsyncHashing(true)
				if got := listRoot(t, hh, s, walk, shape.limit, shape.progressive, true); !bytes.Equal(got, want) {
					t.Fatalf("%s, %d elements, %+v: parallel root %x, want %x", name, n, shape, got, want)
				}

				// Without async hashing the same call is the plain loop.
				if got := listRoot(t, FastHasherPool.Get(), s, walk, shape.limit, shape.progressive, true); !bytes.Equal(got, want) {
					t.Fatalf("%s, %d elements, %+v: root %x without async hashing, want %x", name, n, shape, got, want)
				}
			}
		}
	}
}

// A list that fills several progressive groups with spans has the root of
// the loop, with elements behind the last group and without.
func TestWalkParallelGroups(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(8)
	t.Cleanup(DisableAsyncHashing)

	for _, n := range []int{21845, 21846, 30000} {
		s := walkList(n)
		for _, progressive := range []bool{false, true} {
			want := listRoot(t, FastHasherPool.Get(), s, walkContainers, 1<<40, progressive, false)
			hh := FastHasherPool.Get()
			hh.SetAsyncHashing(true)
			if got := listRoot(t, hh, s, walkContainers, 1<<40, progressive, true); !bytes.Equal(got, want) {
				t.Fatalf("%d elements, progressive %v: parallel root %x, want %x", n, progressive, got, want)
			}
		}
	}
}

// A hasher of another chunk size walks in parallel with that chunk size.
func TestWalkParallelChunkSize(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(24)
	t.Cleanup(DisableAsyncHashing)

	alg, err := AlgorithmFor(HashFn(dummyhash.Pairs(40)), 40)
	if err != nil {
		t.Fatal(err)
	}
	walk := walkRange(func(hh sszutils.HashWalker, v int) {
		idx := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutUint64(uint64(v))
		hh.PutUint64(uint64(v) + 9)
		hh.Merkleize(idx)
	}, -1)

	s := walkList(6000)
	for _, progressive := range []bool{false, true} {
		want := listRoot(t, NewHasherWithAlgorithm(alg), s, walk, 1<<20, progressive, false)
		hh := NewHasherWithAlgorithm(alg)
		hh.SetAsyncHashing(true)
		if got := listRoot(t, hh, s, walk, 1<<20, progressive, true); len(got) != 40 || !bytes.Equal(got, want) {
			t.Fatalf("progressive %v: parallel root %x, want %x", progressive, got, want)
		}
	}
}

// The walk is one call with the hasher itself when async hashing is off, the
// list is too short for two spans, or the scope is not an untouched binary or
// progressive one.
func TestWalkParallelFallsBack(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	binary := func(hh *Hasher) { hh.StartTree(sszutils.TreeTypeBinary) }
	cases := []struct {
		name    string
		workers int
		async   bool
		n       int
		open    func(hh *Hasher)
	}{
		{name: "async hashing off", workers: 24, n: 1 << 16, open: binary},
		{name: "short list", workers: 24, async: true, n: 2*parallelSpan - 1, open: binary},
		{name: "short progressive list", workers: 24, async: true, n: parallelFirst + 2*parallelSpan - 1, open: func(hh *Hasher) {
			hh.StartTree(sszutils.TreeTypeProgressive)
		}},
		{name: "no scope", workers: 24, async: true, n: 1 << 16, open: func(*Hasher) {}},
		{name: "packed scope", workers: 24, async: true, n: 1 << 16, open: func(hh *Hasher) {
			hh.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
		}},
		{name: "undeclared scope", workers: 24, async: true, n: 1 << 16, open: func(hh *Hasher) {
			hh.StartTree(sszutils.TreeTypeNone)
		}},
		{name: "legacy scope", workers: 24, async: true, n: 1 << 16, open: func(hh *Hasher) { hh.Index() }},
		{name: "scope with a chunk", workers: 24, async: true, n: 1 << 16, open: func(hh *Hasher) {
			hh.StartTree(sszutils.TreeTypeBinary)
			hh.PutUint64(1)
		}},
	}

	for _, tc := range cases {
		EnableAsyncHashing(tc.workers)
		hh := NewHasher()
		hh.SetAsyncHashing(tc.async)
		tc.open(hh)

		calls := 0
		err := sszutils.WalkElements(hh, make([]int, tc.n), func(w sszutils.HashWalker, s []int, from, to int) error {
			calls++
			if w != sszutils.HashWalker(hh) || from != 0 || to != tc.n || len(s) != tc.n {
				t.Errorf("%s: walk of [%d, %d) with another walker", tc.name, from, to)
			}
			return nil
		})
		if err != nil || calls != 1 {
			t.Errorf("%s: %d calls, error %v", tc.name, calls, err)
		}
		DisableAsyncHashing()
	}
}

// When elements of several spans fail, the walk returns the error of the
// first one in list order.
func TestWalkParallelFirstError(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(24)
	t.Cleanup(DisableAsyncHashing)

	const n = 1 << 15
	s := make([]int, n)
	first := 9*parallelSpan + 100
	for i := first; i < n; i += 1000 {
		s[i] = 1
	}
	for _, progressive := range []bool{false, true} {
		for round := range 10 {
			hh := NewHasher()
			hh.SetAsyncHashing(true)
			scope := sszutils.TreeTypeBinary
			if progressive {
				scope = sszutils.TreeTypeProgressive
			}
			hh.StartTree(scope)
			err := sszutils.WalkElements(hh, s, walkRange(walkElems["root"], 1))
			if err == nil || err.Error() != fmt.Sprintf("element %d", first) {
				t.Fatalf("progressive %v, round %d: error %v, want that of element %d", progressive, round, err, first)
			}
		}
	}
}

// A hash failure in a span is the error of the walk.
func TestWalkParallelHashError(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(24)
	t.Cleanup(DisableAsyncHashing)

	errHash := errors.New("hash failed")
	var fail atomic.Bool
	hh := NewHasherWithHashFn(func(dst, input []byte) error {
		if fail.Load() {
			return errHash
		}
		return defaultHash(dst, input)
	})
	hh.SetAsyncHashing(true)
	hh.StartTree(sszutils.TreeTypeBinary)
	fail.Store(true)
	if err := sszutils.WalkElements(hh, walkList(1<<13), walkContainers); !errors.Is(err, errHash) {
		t.Fatalf("error %v, want the hash failure", err)
	}
}

// A panic in the walk of an element is raised on the calling goroutine, the
// helpers give their worker slots back, and the hasher walks again.
func TestWalkParallelPanic(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(24)
	t.Cleanup(DisableAsyncHashing)
	st := asyncState.Load()

	const n = 1 << 14
	hh := NewHasher()
	for _, at := range []int{0, 3*parallelSpan + 7, n - 1} {
		s := make([]int, n)
		s[at] = 1
		func() {
			defer func() {
				if r := recover(); r != "boom" {
					t.Errorf("panic at element %d: recovered %v", at, r)
				}
			}()
			hh.Reset()
			hh.SetAsyncHashing(true)
			hh.StartTree(sszutils.TreeTypeBinary)
			_ = sszutils.WalkElements(hh, s, func(w sszutils.HashWalker, s []int, from, to int) error {
				for i := from; i < to; i++ {
					if s[i] == 1 {
						panic("boom")
					}
					w.PutUint64(uint64(i))
				}
				return nil
			})
			t.Errorf("panic at element %d: the walk returned", at)
		}()
		if held := len(st.sem); held != 0 {
			t.Fatalf("panic at element %d: %d worker slots still held", at, held)
		}
	}

	s := walkList(n)
	want := listRoot(t, NewHasher(), s, walkContainers, 1<<20, false, false)
	hh.Reset()
	hh.SetAsyncHashing(true)
	if got := listRoot(t, hh, s, walkContainers, 1<<20, false, true); !bytes.Equal(got, want) {
		t.Fatalf("root after the panics %x, want %x", got, want)
	}
}

// A parallel walk runs on the calling goroutine and on no more runners than
// the worker limit, also when several hashers walk at once.
func TestWalkParallelWorkerLimit(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	const workers = 3
	EnableAsyncHashing(workers)
	t.Cleanup(DisableAsyncHashing)

	const walks = 4
	var running, peak atomic.Int64
	var wg sync.WaitGroup
	wg.Add(walks)
	for range walks {
		go func() {
			defer wg.Done()
			var own, ownPeak atomic.Int64
			hh := NewHasher()
			hh.SetAsyncHashing(true)
			idx := hh.StartTree(sszutils.TreeTypeBinary)
			err := sszutils.WalkElements(hh, walkList(1<<14), func(w sszutils.HashWalker, s []int, from, to int) error {
				for _, c := range [][2]*atomic.Int64{{&running, &peak}, {&own, &ownPeak}} {
					now := c[0].Add(1)
					for {
						seen := c[1].Load()
						if now <= seen || c[1].CompareAndSwap(seen, now) {
							break
						}
					}
				}
				err := walkContainers(w, s, from, to)
				running.Add(-1)
				own.Add(-1)
				return err
			})
			if err != nil {
				t.Errorf("walk: %v", err)
			}
			hh.Merkleize(idx)
			if _, err = hh.HashRoot(); err != nil {
				t.Errorf("root: %v", err)
			}
			if got := ownPeak.Load(); got > workers+1 {
				t.Errorf("%d goroutines walked one list at once, the limit is %d", got, workers+1)
			}
		}()
	}
	wg.Wait()

	if got := peak.Load(); got > walks+workers {
		t.Errorf("%d goroutines walked at once, the limit is %d callers and %d workers", got, walks, workers)
	}
	if got := peak.Load(); got < 2 {
		t.Errorf("%d goroutine walked at once: the walks were not spread", got)
	}
	st := asyncState.Load()
	if held, admitted := len(st.sem), len(st.admit); held != 0 || admitted != 0 {
		t.Fatalf("%d worker slots and %d admissions still held", held, admitted)
	}
}

// A walk under way is finished with the workers it began with when async
// hashing is switched off or set to another worker count meanwhile.
func TestWalkParallelReconfigure(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	t.Cleanup(DisableAsyncHashing)

	s := walkList(1 << 15)
	want := listRoot(t, FastHasherPool.Get(), s, walkContainers, 1<<40, false, false)

	for round := range 6 {
		EnableAsyncHashing(8)
		var once sync.Once
		hh := FastHasherPool.Get()
		hh.SetAsyncHashing(true)
		walk := func(w sszutils.HashWalker, s []int, from, to int) error {
			if from >= 8*parallelSpan {
				once.Do(func() {
					if round%2 == 0 {
						DisableAsyncHashing()
					} else {
						EnableAsyncHashing(3)
					}
				})
			}
			return walkContainers(w, s, from, to)
		}
		if got := listRoot(t, hh, s, walk, 1<<40, false, true); !bytes.Equal(got, want) {
			t.Fatalf("round %d: root %x, want %x", round, got, want)
		}
	}
}

// A warm hasher walks in parallel without allocating.
func TestWalkParallelAllocs(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(4)
	t.Cleanup(DisableAsyncHashing)

	s := walkList(1 << 14)
	for _, progressive := range []bool{false, true} {
		scope := sszutils.TreeTypeBinary
		if progressive {
			scope = sszutils.TreeTypeProgressive
		}
		hh := FastHasherPool.Get()
		run := func() {
			hh.Reset()
			hh.SetAsyncHashing(true)
			idx := hh.StartTree(scope)
			if err := sszutils.WalkElements(hh, s, walkContainers); err != nil {
				t.Fatalf("walk: %v", err)
			}
			if progressive {
				hh.MerkleizeProgressiveWithMixin(idx, uint64(len(s)))
			} else {
				hh.MerkleizeWithMixin(idx, uint64(len(s)), 1<<40)
			}
			if _, err := hh.HashRoot(); err != nil {
				t.Fatalf("root: %v", err)
			}
		}

		// testing.AllocsPerRun measures on one processor, where the walk is
		// scheduled unlike anywhere else, so the walks are counted as they
		// run. A runner makes its hasher with the first span it gets, which
		// can be late on a busy machine: rounds are run until one is
		// quiet.
		const runs = 10
		best := math.Inf(1)
		for round := 0; round < 10 && best >= 1; round++ {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for range runs {
				run()
			}
			runtime.ReadMemStats(&after)
			best = min(best, float64(after.Mallocs-before.Mallocs)/runs)
		}
		if best >= 1 {
			t.Errorf("progressive %v: %.1f allocations per walk", progressive, best)
		}
	}
}

// A progressive scope whose first elements fail, or leave something other
// than one chunk each, is walked by the calling goroutine alone.
func TestWalkParallelProgressiveFirstElements(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(8)
	t.Cleanup(DisableAsyncHashing)

	s := walkList(parallelFirst + 4*parallelSpan)
	pairs := func(hh sszutils.HashWalker, s []int, from, to int) error {
		for i := from; i < to; i++ {
			hh.PutUint64(uint64(s[i]))
			hh.PutUint64(uint64(s[i]) + 1)
		}
		return nil
	}
	want := listRoot(t, NewHasher(), s, pairs, 0, true, false)
	hh := NewHasher()
	hh.SetAsyncHashing(true)
	if got := listRoot(t, hh, s, pairs, 0, true, true); !bytes.Equal(got, want) {
		t.Fatalf("root %x, want %x", got, want)
	}

	failing := walkList(parallelFirst + 4*parallelSpan)
	failing[5] = -1
	hh = NewHasher()
	hh.SetAsyncHashing(true)
	hh.StartTree(sszutils.TreeTypeProgressive)
	err := sszutils.WalkElements(hh, failing, walkRange(walkElems["root"], -1))
	if err == nil || err.Error() != "element 5" {
		t.Fatalf("error %v, want that of element 5", err)
	}
}
