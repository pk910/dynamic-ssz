// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	hashtree "github.com/pk910/hashtree-bindings"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// asyncSequence describes one engine-style hashing sequence: a list of
// uniform container elements (elemChunks each), optionally preceded by raw
// chunks appended directly into the list scope, closed with the given
// merkleization. It mirrors what the reflection and codegen engines emit.
type asyncSequence struct {
	progressive  bool
	activeFields bool // progressive container closed with active-fields mixin
	rawPrefix    int  // raw chunks appended before the first element
	elemChunks   int  // chunks per element (0 = raw chunks instead of elements)
	n            int  // element count (or raw chunk count when elemChunks==0)
	cadence      int  // Collapse() every cadence elements; 0 = never
	limit        uint64
}

func (s asyncSequence) String() string {
	return fmt.Sprintf("prog=%v af=%v raw=%d elem=%d n=%d cadence=%d limit=%d",
		s.progressive, s.activeFields, s.rawPrefix, s.elemChunks, s.n, s.cadence, s.limit)
}

// seqFiller returns a deterministic chunk filler for a sequence seed. The
// content only has to be reproducible and distinct per chunk; drawing it from
// math/rand cost a third of the async comparison's run time.
func seqFiller(seed int64, chunk []byte) func() {
	counter := uint64(seed) << 40
	return func() {
		counter++
		binary.LittleEndian.PutUint64(chunk, counter)
		binary.LittleEndian.PutUint64(chunk[24:], ^counter)
	}
}

// runAsyncSequence drives hh through the sequence and returns the root. async
// gates this hasher into background reduction; whether reductions actually run
// there also depends on the process-wide Enable/Disable toggle.
func runAsyncSequence(t *testing.T, hh *Hasher, s asyncSequence, seed int64, async bool) [32]byte {
	t.Helper()
	hh.SetAsyncHashing(async)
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
		t.Fatalf("%s: HashRoot: %v", s, err)
	}
	hh.Reset()
	return root
}

// TestAsyncMatchesSync verifies that background reduction produces exactly
// the roots the synchronous path produces, across list kinds, element
// widths, batch and progressive-group boundaries, and collapse cadences.
func TestAsyncMatchesSync(t *testing.T) { //nolint:tparallel // async hashing is a process-wide switch; a test running beside this one could flip it
	// Cleanup, not defer: the cases below run in parallel, so they start after
	// this function returns and must still find async hashing enabled.
	t.Cleanup(DisableAsyncHashing)

	cases := make([]asyncSequence, 0, 170)
	for _, prog := range []bool{false, true} {
		for _, elemChunks := range []int{8, 4, 2, 3, 5, 7, 12} {
			for _, n := range []int{0, 1, 255, 4095, 4096, 4097, 5460, 5461, 5462,
				8192, 16384, 21845, 50000} {
				for _, cadence := range []int{256, 100} {
					cases = append(cases, asyncSequence{
						progressive: prog,
						elemChunks:  elemChunks,
						n:           n,
						cadence:     cadence,
						limit:       1 << 40,
					})
				}
			}
		}
		// Raw packed chunks (uint64/byte lists): no deferred runs, but the
		// progressive variant exercises deferred group finalization and
		// background group reductions.
		for _, n := range []int{4096, 21845, 87381, 200000} {
			cases = append(cases, asyncSequence{
				progressive: prog,
				n:           n,
				cadence:     64,
				limit:       1 << 40,
			})
		}
	}
	// Raw chunks appended before the first element break run alignment in
	// the layer's leaf space; the async root flush must fall back to the
	// synchronous path for correctness.
	cases = append(cases,
		asyncSequence{rawPrefix: 3, elemChunks: 8, n: 8192, cadence: 256, limit: 1 << 40},
		asyncSequence{progressive: true, rawPrefix: 3, elemChunks: 8, n: 8192, cadence: 256, limit: 1 << 40},
		// Progressive container with an active-fields mixin.
		asyncSequence{activeFields: true, elemChunks: 4, n: 12000, cadence: 256},
		// Collapse never called: everything reduces at finalization.
		asyncSequence{elemChunks: 8, n: 10000, cadence: 0, limit: 1 << 40},
		asyncSequence{progressive: true, elemChunks: 8, n: 10000, cadence: 0},
		// The partial last group left at finalization exceeds one job cap
		// (60000 - 21845 > lazyFlushChunks), so the finalization rounds
		// emit pre-collapse jobs whose holes the partial-remainder collapse
		// must drain before reading.
		asyncSequence{progressive: true, elemChunks: 8, n: 60000, cadence: 256},
		asyncSequence{progressive: true, elemChunks: 4, n: 60000, cadence: 100},
		// A raw prefix that happens to be node-aligned: a completed subtree
		// node must still not be appended behind plain depth-0 chunks — the
		// whole run has to reduce synchronously.
		asyncSequence{rawPrefix: 4096, elemChunks: 8, n: 8192, cadence: 256, limit: 1 << 40},
		// Element sizes outside the deferral bounds: a single-chunk scope is
		// below the two-chunk minimum and a 257-chunk scope exceeds
		// incrementalBatchSize, so both merkleize immediately instead of
		// joining a deferred run.
		asyncSequence{elemChunks: 1, n: 300, cadence: 64, limit: 1 << 40},
		asyncSequence{elemChunks: 257, n: 300, cadence: 64, limit: 1 << 40},
		// A raw prefix wide enough that its collapse emits a cap-depth node
		// and leaves depth-0 chunks in front of the element run: the run's
		// completed-subtree node is incompatible with those shallower leaves,
		// so the async flush must reject it and reduce synchronously.
		asyncSequence{rawPrefix: 33024, elemChunks: 8, n: 4200, cadence: 256, limit: 1 << 40},
	)

	// Async hashing is a process-wide switch, so it is turned on once and each
	// hasher decides for itself. That keeps the two runs of a case independent
	// of every other case, which lets the cases run concurrently: each builds
	// its own hasher over its own sequence.
	EnableAsyncHashing(4)

	for i, s := range cases {
		seed := int64(i + 1)
		t.Run(s.String(), func(t *testing.T) {
			t.Parallel()
			hh := NewHasherWithHashFn(hashtree.HashByteSlice)
			want := runAsyncSequence(t, hh, s, seed, false)
			got := runAsyncSequence(t, hh, s, seed, true)
			if asyncState.Load() == nil {
				t.Fatal("async hashing was disabled while the cases ran")
			}
			if got != want {
				t.Errorf("%s: async root %x != sync root %x", s, got, want)
			}
		})
	}
}

// TestAsyncTailAfterRun appends a raw chunk after the deferred run before
// Collapse fires, so the async compaction has to move trailing bytes down
// behind the hole.
func TestAsyncTailAfterRun(t *testing.T) {
	defer DisableAsyncHashing()

	run := func() [32]byte {
		hh := NewHasherWithHashFn(hashtree.HashByteSlice)
		hh.SetAsyncHashing(true)
		rng := rand.New(rand.NewSource(11))
		chunk := make([]byte, 32)

		idx := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < 4096; i++ {
			ci := hh.StartTree(sszutils.TreeTypeNone)
			for c := 0; c < 8; c++ {
				rng.Read(chunk)
				hh.Append(chunk)
			}
			hh.Merkleize(ci)
		}
		rng.Read(chunk)
		hh.Append(chunk)
		hh.Collapse()
		hh.MerkleizeWithMixin(idx, 4097, 1<<40)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		return root
	}

	DisableAsyncHashing()
	want := run()
	EnableAsyncHashing(4)
	got := run()
	if got != want {
		t.Errorf("async root %x != sync root %x", got, want)
	}
}

// TestAsyncResetInFlight resets a hasher while background reductions are
// outstanding and verifies it is reusable and leaks nothing into the next
// computation.
func TestAsyncResetInFlight(t *testing.T) {
	EnableAsyncHashing(4)
	defer DisableAsyncHashing()

	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	hh.SetAsyncHashing(true)
	rng := rand.New(rand.NewSource(7))
	chunk := make([]byte, 32)

	hh.StartTree(sszutils.TreeTypeBinary)
	for i := 0; i < 5000; i++ {
		ci := hh.StartTree(sszutils.TreeTypeNone)
		for c := 0; c < 8; c++ {
			rng.Read(chunk)
			hh.Append(chunk)
		}
		hh.Merkleize(ci)
		if (i+1)%256 == 0 {
			hh.Collapse()
		}
	}
	// Abandon the computation with jobs likely in flight.
	hh.Reset()
	if hh.jobCount != 0 {
		t.Fatalf("job ring not drained by Reset: %d", hh.jobCount)
	}

	s := asyncSequence{elemChunks: 8, n: 8192, cadence: 256, limit: 1 << 40}
	got := runAsyncSequence(t, hh, s, 42, true)

	DisableAsyncHashing()
	want := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 42, false)
	if got != want {
		t.Errorf("root after in-flight Reset %x != sync root %x", got, want)
	}
}

// A hash function that panics inside a background reduction panics the
// hasher's caller, as a synchronous reduction would, instead of leaving the
// caller waiting for a job that never completes.
func TestAsyncPanicReachesCaller(t *testing.T) {
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	var calls atomic.Int64
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		// Small reductions run synchronously on the caller; only a job-sized
		// reduction panics, so the panic originates in a runner.
		if len(src) >= 1024*32 {
			calls.Add(1)
			panic("hash function failed")
		}
		return hashtree.HashByteSlice(dst, src)
	})
	hh.SetAsyncHashing(true)

	result := make(chan any, 1)
	go func() {
		defer func() { result <- recover() }()
		runAsyncSequence(t, hh, asyncSequence{elemChunks: 8, n: 8192, cadence: 256, limit: 1 << 40}, 42, true)
		result <- nil
	}()
	select {
	case r := <-result:
		if r != "hash function failed" {
			t.Fatalf("caller got %v, want the hash function's panic", r)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the caller is still waiting on a job whose hash function panicked")
	}
	if calls.Load() == 0 {
		t.Fatal("no job-sized reduction ran; the sequence did not exercise the runner")
	}

	// The jobs still outstanding failed the same way; abandoning them drops
	// their panics with their results.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Reset raised an abandoned job's panic: %v", r)
		}
	}()
	hh.Reset()
}

// Enqueueing can drain an earlier job and re-raise its hash function's panic.
// The worker slot it took must be returned, or every async hasher blocks on it.
func TestAsyncPanicReleasesWorkerSlot(t *testing.T) {
	EnableAsyncHashing(1)
	defer DisableAsyncHashing()

	// With one worker and two buffers, the third of four jobs drains the first
	// and re-raises its panic.
	s := asyncSequence{elemChunks: 8, n: 4 * 4096, cadence: 256, limit: 1 << 40}

	failing := NewHasherWithHashFn(func(dst, src []byte) error {
		if len(src) >= 1024*32 {
			panic("hash function failed")
		}
		return hashtree.HashByteSlice(dst, src)
	})
	func() {
		defer func() {
			if r := recover(); r != "hash function failed" {
				t.Fatalf("got %v, want the hash function's panic", r)
			}
		}()
		runAsyncSequence(t, failing, s, 42, true)
	}()
	failing.Reset()

	want := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 42, false)
	got := make(chan [32]byte, 1)
	go func() {
		got <- runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 42, true)
	}()
	select {
	case root := <-got:
		if root != want {
			t.Errorf("async root %x != sync root %x", root, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a healthy hasher is blocked on the worker slot the panicking one kept")
	}
}

// The same panic, whether it is met in a job drained for ring space or for
// its buffer token or in a run the walk reduces itself, must leave every
// worker slot, admission and token for reuse.
func TestAsyncPanicReturnsSharedState(t *testing.T) {
	EnableAsyncHashing(1) // ring and token count: 2
	defer DisableAsyncHashing()
	st := asyncState.Load()

	rng := rand.New(rand.NewSource(7))
	parker := NewHasherWithHashFn(hashtree.HashByteSlice)
	parker.SetAsyncHashing(true)
	failing := NewHasherWithHashFn(func(dst, src []byte) error {
		if len(src) >= 1024*32 {
			panic("hash function failed")
		}
		return hashtree.HashByteSlice(dst, src)
	})
	failing.SetAsyncHashing(true)

	// flush drives failing through count flushes and reports whether the hash
	// function's panic came out of them: from a run the walk reduced itself,
	// or from an earlier job drained on the way.
	flush := func(count int) (raised bool) {
		defer func() {
			if r := recover(); r != nil {
				if r != "hash function failed" {
					t.Fatalf("got %v, want the hash function's panic", r)
				}
				raised = true
			}
		}()
		driveFlushes(failing, rng, count)
		return false
	}

	// parker holds both tokens, so a job of failing is tokenless; a token
	// freed after it lets failing take a tokened one next. Whichever of its
	// runs meets the panic first -- in a job that is drained for ring space
	// or for its token, or in the walk when no runner is free -- the shared
	// state comes back whole.
	parker.StartTree(sszutils.TreeTypeBinary)
	driveFlushes(parker, rng, 2)
	failing.StartTree(sszutils.TreeTypeBinary)
	raised := flush(1)
	parker.drainOldestJob()
	raised = raised || flush(1)
	parker.drainOldestJob()
	raised = raised || flush(1)
	if !raised {
		func() {
			defer func() { raised = recover() == "hash function failed" }()
			failing.drainJobs()
		}()
	}
	if !raised {
		t.Fatal("the hash function's panic never reached the walk")
	}
	failing.Reset()
	parker.Reset()

	if n := len(st.sem); n != 0 {
		t.Errorf("%d worker slots still held", n)
	}
	if n := len(st.admit); n != 0 {
		t.Errorf("%d admissions still held", n)
	}
	if n := len(st.bufs); n != cap(st.bufs) {
		t.Errorf("%d of %d buffer tokens returned", n, cap(st.bufs))
	}
}

// TestAsyncGate verifies the two-level gating: the process-wide toggle and
// the per-hasher SetAsyncHashing flag must both be set, and Reset clears the
// per-hasher flag so pooled hashers never leak the setting to another user.
func TestAsyncGate(t *testing.T) {
	defer DisableAsyncHashing()

	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	DisableAsyncHashing()
	if hh.asyncShared() != nil {
		t.Error("hasher must be gated out by default")
	}
	hh.SetAsyncHashing(true)
	if hh.asyncShared() != nil {
		t.Error("process-wide disable must override the per-hasher gate")
	}
	EnableAsyncHashing(4)
	if hh.asyncShared() == nil {
		t.Error("gated-in hasher must see the shared state")
	}
	hh.SetAsyncHashing(false)
	if hh.asyncShared() != nil {
		t.Error("gated-out hasher must not see the shared state")
	}
	hh.SetAsyncHashing(true)
	hh.Reset()
	if hh.asyncShared() != nil {
		t.Error("Reset must clear the per-hasher gate")
	}

	// An ungated hasher hashes synchronously while async is enabled, with
	// identical roots.
	s := asyncSequence{elemChunks: 8, n: 5000, cadence: 256, limit: 1 << 40}
	got := runAsyncSequence(t, hh, s, 9, false)

	DisableAsyncHashing()
	want := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 9, false)
	if got != want {
		t.Errorf("root %x != reference root %x", got, want)
	}
}

// TestAsyncEnableDisable covers the toggle edge cases.
func TestAsyncEnableDisable(t *testing.T) {
	defer DisableAsyncHashing()

	EnableAsyncHashing(0)
	if asyncState.Load() != nil {
		t.Error("EnableAsyncHashing(0) must disable async hashing")
	}
	EnableAsyncHashing(-1)
	if asyncState.Load() != nil {
		t.Error("EnableAsyncHashing(-1) must disable async hashing")
	}
	EnableAsyncHashing(2)
	if st := asyncState.Load(); st == nil || cap(st.sem) != 2 || cap(st.bufs) != 4 {
		t.Error("EnableAsyncHashing(2) must install a 2-worker limiter with 4 buffer tokens")
	}
	DisableAsyncHashing()
	if asyncState.Load() != nil {
		t.Error("DisableAsyncHashing must remove the limiter")
	}

	// Worker-limit backstop: occupy every runner with a blocking job so none
	// is parked idle, then enable with a worker limit the pool has already
	// reached — no additional runner may spawn.
	release := make(chan struct{})
	started := make(chan struct{})
	blockFn := func(dst []byte, input []byte) error {
		started <- struct{}{}
		<-release
		return nil
	}
	EnableAsyncHashing(int(asyncRunners.Load()) + 8)
	st := asyncState.Load()
	jobs := make([]*asyncJob, 0, asyncRunners.Load())
	for int64(len(jobs)) < asyncRunners.Load() {
		st.admit <- struct{}{}
		job := &asyncJob{st: st, fn: blockFn, in: make([]byte, 64), outLen: 32, chunk: 32,
			done: make(chan struct{}, 1)}
		asyncHandoff <- job
		<-started
		jobs = append(jobs, job)
	}
	runners := asyncRunners.Load()
	EnableAsyncHashing(1)
	if got := asyncRunners.Load(); got != runners {
		t.Errorf("runner spawned past the worker limit: %d != %d", got, runners)
	}
	close(release)
	for _, job := range jobs {
		<-job.done
	}
}

// TestAsyncCollapseSubCapRemainder drives Collapse over deferred runs wider
// than one job cap but not a multiple of it, so the capped async flush
// leaves a sub-cap remainder pending: a binary layer keeps the remainder
// pending for the next round, while a progressive layer reduces it
// synchronously before group finalization. The runs are registered on the
// layer directly, mirroring the state the Merkleize deferral path builds —
// that path self-flushes at exactly the cap, so it never presents an
// over-cap run to Collapse itself.
func TestAsyncCollapseSubCapRemainder(t *testing.T) {
	defer DisableAsyncHashing()

	registerRun := func(hh *Hasher, seed int64, idx, elemChunks, n int) {
		chunk := make([]byte, 32)
		fill := seqFiller(seed, chunk)
		for i := 0; i < n*elemChunks; i++ {
			fill()
			hh.Append(chunk)
		}
		layer := &hh.layers[hh.layerCount]
		layer.pendStart = idx
		layer.pendElemChunks = elemChunks
		layer.pendCount = n
	}

	t.Run("binary", func(t *testing.T) {
		const n = 4100 // one cap-sized job of 4096 elements plus a remainder of 4
		s := asyncSequence{elemChunks: 8, n: n, limit: 1 << 40}
		DisableAsyncHashing()
		want := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 83, false)

		EnableAsyncHashing(4)
		hh := NewHasherWithHashFn(hashtree.HashByteSlice)
		hh.SetAsyncHashing(true)
		idx := hh.StartTree(sszutils.TreeTypeBinary)
		registerRun(hh, 83, idx, 8, n)
		hh.Collapse()
		if pend := hh.layers[hh.layerCount].pendCount; pend != 4 {
			t.Fatalf("remainder not kept pending after Collapse: %d != 4", pend)
		}
		hh.MerkleizeWithMixin(idx, n, 1<<40)
		got, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		if got != want {
			t.Errorf("binary remainder root %x != sync root %x", got, want)
		}
	})

	t.Run("progressive", func(t *testing.T) {
		// Eight cap-sized jobs of 16384 two-chunk elements plus a remainder
		// of 4: the flush compacts the run to 131080 chunks of element
		// roots, just past the deferred-finalization bound
		// (asyncActiveChunks), so Collapse reduces the remainder and
		// finalizes instead of returning early.
		const n = 8*16384 + 4
		s := asyncSequence{progressive: true, elemChunks: 2, n: n}
		DisableAsyncHashing()
		want := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 89, false)

		EnableAsyncHashing(4)
		hh := NewHasherWithHashFn(hashtree.HashByteSlice)
		hh.SetAsyncHashing(true)
		idx := hh.StartTree(sszutils.TreeTypeProgressive)
		registerRun(hh, 89, idx, 2, n)
		hh.Collapse()
		if pend := hh.layers[hh.layerCount].pendCount; pend != 0 {
			t.Fatalf("remainder not reduced before finalization: %d != 0", pend)
		}
		hh.MerkleizeProgressiveWithMixin(idx, n)
		got, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		if got != want {
			t.Errorf("progressive remainder root %x != sync root %x", got, want)
		}
	})
}

// TestAsyncRingFull runs enough flushes past a tiny worker limit that the
// job ring fills and enqueueing drains the oldest job to reuse its slot.
func TestAsyncRingFull(t *testing.T) {
	defer DisableAsyncHashing()

	s := asyncSequence{elemChunks: 8, n: 40960, cadence: 256, limit: 1 << 40}

	DisableAsyncHashing()
	want := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 21, false)

	EnableAsyncHashing(1)
	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	got := runAsyncSequence(t, hh, s, 21, true)
	if got != want {
		t.Errorf("ring-full async root %x != sync root %x", got, want)
	}
}

// TestAsyncReconfigure shrinks the worker count between computations, so a
// hasher whose ring was sized for the larger configuration must respect the
// smaller free list of the new shared state.
func TestAsyncReconfigure(t *testing.T) {
	defer DisableAsyncHashing()

	s := asyncSequence{elemChunks: 8, n: 40960, cadence: 256, limit: 1 << 40}

	DisableAsyncHashing()
	want := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 33, false)

	EnableAsyncHashing(8)
	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	if got := runAsyncSequence(t, hh, s, 33, true); got != want {
		t.Errorf("root with 8 workers %x != sync root %x", got, want)
	}
	EnableAsyncHashing(1)
	if got := runAsyncSequence(t, hh, s, 33, true); got != want {
		t.Errorf("root after shrink to 1 worker %x != sync root %x", got, want)
	}
}

// driveFlushes drives hh through count async flushes of 4096 8-chunk
// elements each inside an open binary list scope, without finalizing.
func driveFlushes(hh *Hasher, rng *rand.Rand, count int) {
	chunk := make([]byte, 32)
	for i := 0; i < count*4096; i++ {
		ci := hh.StartTree(sszutils.TreeTypeNone)
		for c := 0; c < 8; c++ {
			rng.Read(chunk)
			hh.Append(chunk)
		}
		hh.Merkleize(ci)
		if (i+1)%256 == 0 {
			hh.Collapse()
		}
	}
}

// TestAsyncRingOverflow drives a hasher towards a full ring that still
// finds a free token (possible when a tokenless job sits under tokened
// ones): the next run leaves as a job once the oldest one is reduced, or is
// reduced by the walk. The token distribution is orchestrated through a
// second hasher that parks while holding tokens.
func TestAsyncRingOverflow(t *testing.T) {
	EnableAsyncHashing(8) // ring and token count: 16
	defer DisableAsyncHashing()
	st := asyncState.Load()

	rng := rand.New(rand.NewSource(51))
	parker := NewHasherWithHashFn(hashtree.HashByteSlice)
	parker.SetAsyncHashing(true)
	worker := NewHasherWithHashFn(hashtree.HashByteSlice)
	worker.SetAsyncHashing(true)

	// parker takes the tokens and parks.
	parker.StartTree(sszutils.TreeTypeBinary)
	driveFlushes(parker, rng, 16)

	// worker's first job finds no token, or no admission.
	worker.StartTree(sszutils.TreeTypeBinary)
	driveFlushes(worker, rng, 1)

	// Tokens come free; worker stacks tokened jobs on the first one, up to
	// a full ring.
	for parker.jobCount > 1 {
		parker.drainOldestJob()
	}
	driveFlushes(worker, rng, 15)
	if worker.jobCount > len(worker.jobRing) {
		t.Fatalf("%d jobs in a ring of %d", worker.jobCount, len(worker.jobRing))
	}

	// One more free token, and one more run against the ring as it stands.
	for parker.jobCount > 0 {
		parker.drainOldestJob()
	}
	driveFlushes(worker, rng, 1)

	parker.Reset()
	worker.Reset()
	if parker.jobCount != 0 || worker.jobCount != 0 {
		t.Fatalf("rings not drained: parker=%d worker=%d", parker.jobCount, worker.jobCount)
	}
	if len(st.admit) != 0 || len(st.sem) != 0 || len(st.bufs) != cap(st.bufs) {
		t.Fatalf("%d admissions and %d worker slots held, %d of %d buffer tokens returned",
			len(st.admit), len(st.sem), len(st.bufs), cap(st.bufs))
	}
}

// TestAsyncLargeWorkerCount checks the job ring: a hasher has none until its
// first job, and then one of twice the worker count.
func TestAsyncLargeWorkerCount(t *testing.T) {
	defer DisableAsyncHashing()

	s := asyncSequence{elemChunks: 8, n: 40960, cadence: 256, limit: 1 << 40}

	DisableAsyncHashing()
	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	want := runAsyncSequence(t, hh, s, 61, false)
	if hh.jobRing != nil {
		t.Fatalf("a hasher that never hashed in the background has a ring of %d jobs", len(hh.jobRing))
	}

	EnableAsyncHashing(9)
	got := runAsyncSequence(t, hh, s, 61, true)
	if got != want {
		t.Errorf("large-worker async root %x != sync root %x", got, want)
	}
	if len(hh.jobRing) != 18 {
		t.Errorf("ring of %d jobs for 9 workers, want 18", len(hh.jobRing))
	}
}

// TestAsyncStaleSiblingLayer runs two sibling scopes at the same stack depth
// inside one walk: the first (a collapsed raw-chunk vector of non-aligned
// length) leaves stale counts in the reused layer slot, and the second (a
// large deferred-element list) must not let that stale state influence its
// async flush decisions. Mirrors a beacon state where historical roots
// precede the validator registry.
func TestAsyncStaleSiblingLayer(t *testing.T) {
	defer DisableAsyncHashing()

	run := func() [32]byte {
		hh := NewHasherWithHashFn(hashtree.HashByteSlice)
		hh.SetAsyncHashing(true)
		rng := rand.New(rand.NewSource(23))
		chunk := make([]byte, 32)

		outer := hh.StartTree(sszutils.TreeTypeNone)

		vec := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < 758; i++ {
			rng.Read(chunk)
			hh.Append(chunk)
			if (i+1)%256 == 0 {
				hh.Collapse()
			}
		}
		hh.Merkleize(vec)

		list := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < 12288; i++ {
			ci := hh.StartTree(sszutils.TreeTypeNone)
			for c := 0; c < 8; c++ {
				rng.Read(chunk)
				hh.Append(chunk)
			}
			hh.Merkleize(ci)
			if (i+1)%256 == 0 {
				hh.Collapse()
			}
		}
		hh.MerkleizeWithMixin(list, 12288, 1<<40)

		hh.Merkleize(outer)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		return root
	}

	DisableAsyncHashing()
	want := run()
	EnableAsyncHashing(4)
	got := run()
	if got != want {
		t.Errorf("stale-sibling async root %x != sync root %x", got, want)
	}
}

// TestAsyncAccessorsDrain covers the accessor boundary: after an async flush
// compacts a run to a single placeholder chunk, a mid-scope HashRoot must
// not mistake the 32-byte buffer for a finished computation, and Hash must
// never expose unfilled hole bytes.
func TestAsyncAccessorsDrain(t *testing.T) {
	EnableAsyncHashing(4)
	defer DisableAsyncHashing()

	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	hh.SetAsyncHashing(true)
	rng := rand.New(rand.NewSource(37))
	chunk := make([]byte, 32)

	// A declared binary scope is what compacts a run to one node; an
	// undeclared one keeps element roots, as either closer may follow.
	elems := make([][]byte, 4096)
	idx := hh.StartTree(sszutils.TreeTypeBinary)
	for i := range elems {
		ci := hh.StartTree(sszutils.TreeTypeNone)
		elems[i] = make([]byte, 0, 8*32)
		for c := 0; c < 8; c++ {
			rng.Read(chunk)
			elems[i] = append(elems[i], chunk...)
			hh.Append(chunk)
		}
		hh.Merkleize(ci)
	}
	if hh.jobCount == 0 {
		t.Fatal("expected an async reduction in flight")
	}

	// Mid-scope: the buffer holds exactly one placeholder chunk, but the
	// computation is not finished — HashRoot must refuse.
	if _, err := hh.HashRoot(); err == nil {
		t.Error("HashRoot must reject unfinished scopes")
	}

	// Hash drains before reading, so it returns the completed subtree root,
	// not the stale first chunk of the reduced run.
	got := make([]byte, 32)
	copy(got, hh.Hash())

	ref := NewHasherWithHashFn(hashtree.HashByteSlice)
	refIdx := ref.StartTree(sszutils.TreeTypeBinary)
	for _, e := range elems {
		ci := ref.StartTree(sszutils.TreeTypeNone)
		ref.Append(e)
		ref.Merkleize(ci)
	}
	ref.Merkleize(refIdx)
	if !bytes.Equal(got, ref.Hash()) {
		t.Errorf("mid-scope Hash %x != subtree root %x", got, ref.Hash())
	}

	// Finishing the scope still yields a valid root.
	hh.MerkleizeWithMixin(idx, 4096, 1<<40)
	if _, err := hh.HashRoot(); err != nil {
		t.Errorf("finished HashRoot: %v", err)
	}
	hh.Reset()
}

// TestAsyncLegacyIndexDriven drives scopes the way fastssz-generated code
// does — Index/Merkleize with no Collapse hints — and verifies those scopes,
// which are reduced in place, give the StartTree-driven root in both modes.
func TestAsyncLegacyIndexDriven(t *testing.T) {
	defer DisableAsyncHashing()

	const n = 20000
	legacy := func() [32]byte {
		hh := NewHasherWithHashFn(hashtree.HashByteSlice)
		hh.SetAsyncHashing(true)
		chunk := make([]byte, 32)
		fill := seqFiller(29, chunk)

		idx := hh.Index()
		for i := 0; i < n; i++ {
			ci := hh.Index()
			for c := 0; c < 8; c++ {
				fill()
				hh.Append(chunk)
			}
			hh.Merkleize(ci)
		}
		hh.MerkleizeWithMixin(idx, n, 1<<40)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		return root
	}

	DisableAsyncHashing()
	want := legacy()
	s := asyncSequence{elemChunks: 8, n: n, cadence: 256, limit: 1 << 40}
	if ref := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 29, false); ref != want {
		t.Errorf("legacy sync root %x != StartTree-driven root %x", want, ref)
	}

	EnableAsyncHashing(4)
	if got := legacy(); got != want {
		t.Errorf("legacy async root %x != sync root %x", got, want)
	}
}

// TestAsyncNativeFactory runs async hashing on the default native-hash
// hasher: NativeHashWrapperFactory draws per-call instances from a pool, so
// workers and walker never share hash state.
func TestAsyncNativeFactory(t *testing.T) {
	defer DisableAsyncHashing()

	s := asyncSequence{elemChunks: 8, n: 12288, cadence: 256, limit: 1 << 40}

	DisableAsyncHashing()
	want := runAsyncSequence(t, NewHasher(), s, 13, false)

	EnableAsyncHashing(4)
	got := runAsyncSequence(t, NewHasher(), s, 13, false)
	if got != want {
		t.Errorf("native async root %x != sync root %x", got, want)
	}

	DisableAsyncHashing()
	if ref := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 13, false); ref != want {
		t.Errorf("native root %x != fast root %x", want, ref)
	}
}

// TestAsyncMidStreamEnable toggles the process-wide switch on in the middle
// of a progressive computation: the synchronous rounds leave pair-compacted
// nodes at depths the pre-collapse pass cannot mix with cap-depth nodes, so
// its shape guard must reject the run and the root must still match.
func TestAsyncMidStreamEnable(t *testing.T) {
	defer DisableAsyncHashing()

	const n = 400000
	run := func(enableAt int) [32]byte {
		hh := NewHasherWithHashFn(hashtree.HashByteSlice)
		hh.SetAsyncHashing(true)
		rng := rand.New(rand.NewSource(77))
		chunk := make([]byte, 32)

		idx := hh.StartTree(sszutils.TreeTypeProgressive)
		for i := 0; i < n; i++ {
			rng.Read(chunk)
			hh.Append(chunk)
			if (i+1)%64 == 0 {
				hh.Collapse()
			}
			if i == enableAt {
				EnableAsyncHashing(4)
			}
		}
		hh.MerkleizeProgressiveWithMixin(idx, n)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		hh.Reset()
		return root
	}

	DisableAsyncHashing()
	want := run(-1)
	DisableAsyncHashing()
	got := run(200000)
	if got != want {
		t.Errorf("mid-stream enable root %x != sync root %x", got, want)
	}
}

// TestAsyncConcurrentHashers runs several hashers concurrently with async
// hashing enabled, sharing the global worker limit.
func TestAsyncConcurrentHashers(t *testing.T) {
	EnableAsyncHashing(4)
	defer DisableAsyncHashing()

	s := asyncSequence{progressive: true, elemChunks: 8, n: 21845, cadence: 256}

	DisableAsyncHashing()
	want := runAsyncSequence(t, NewHasherWithHashFn(hashtree.HashByteSlice), s, 5, false)
	EnableAsyncHashing(4)

	done := make(chan [32]byte, 8)
	for i := 0; i < 8; i++ {
		go func() {
			hh := FastHasherPool.Get()
			defer FastHasherPool.Put(hh)
			done <- runAsyncSequence(t, hh, s, 5, true)
		}()
	}
	for i := 0; i < 8; i++ {
		if got := <-done; got != want {
			t.Errorf("concurrent hasher root %x != sync root %x", got, want)
		}
	}
}

// TestAsyncHashDrainsTailHole carves an exactly cap-sized deferred run into a
// background job via Collapse, leaving the job's hole as the buffer tail, and
// verifies Hash() waits for the reduction instead of returning unfilled hole
// bytes. The final root must match a fully synchronous run of the same
// sequence.
func TestAsyncHashDrainsTailHole(t *testing.T) {
	defer DisableAsyncHashing()

	const elemChunks = 8
	elems := lazyFlushChunks / elemChunks

	chunks := make([]byte, lazyFlushChunks*32)
	rand.New(rand.NewSource(7)).Read(chunks)

	// Reference: the job reduces the raw run pairwise to a single node, which
	// equals the plain binary merkleization of the run.
	ref := NewHasherWithHashFn(hashtree.HashByteSlice)
	refIdx := ref.Index()
	ref.Append(chunks)
	ref.Merkleize(refIdx)
	wantHash, err := ref.HashRoot()
	if err != nil {
		t.Fatalf("reference HashRoot: %v", err)
	}

	run := func(async bool) [32]byte {
		hh := NewHasherWithHashFn(hashtree.HashByteSlice)
		hh.SetAsyncHashing(true)

		listIdx := hh.StartTree(sszutils.TreeTypeBinary)
		for off := 0; off < len(chunks); off += elemChunks * 32 {
			ci := hh.StartTree(sszutils.TreeTypeNone)
			hh.Append(chunks[off : off+elemChunks*32])
			hh.Merkleize(ci)
		}
		hh.Collapse()

		// Only the async run carves the whole run into a job whose hole is
		// the tail; the sync control flushes to element roots instead and
		// its Hash() value differs legitimately.
		var got [32]byte
		copy(got[:], hh.Hash())
		if async && got != wantHash {
			t.Errorf("Hash() over tail hole: got %x, want %x", got, wantHash)
		}

		hh.MerkleizeWithMixin(listIdx, uint64(elems), 1<<40)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		return root
	}

	DisableAsyncHashing()
	want := run(false)
	EnableAsyncHashing(4)
	got := run(true)
	if got != want {
		t.Errorf("async root %x != sync root %x", got, want)
	}
}

// TestAsyncHashReturnsDeferredScopeRoot runs the per-element root capture
// pattern (Merkleize a child scope, read its root back via Hash()) with async
// hashing enabled. The per-element flush keeps the pending run narrow, so
// background jobs never overlap the tail and Hash() must not stall on or
// corrupt the captured roots.
func TestAsyncHashReturnsDeferredScopeRoot(t *testing.T) {
	defer DisableAsyncHashing()
	EnableAsyncHashing(4)

	const elemChunks = 8
	const elems = 600

	expElemRoots := make([][32]byte, elems)
	for i := range expElemRoots {
		eh := NewHasherWithHashFn(hashtree.HashByteSlice)
		idx := eh.Index()
		hashScopeElem(eh, elemChunks, i)
		eh.Merkleize(idx)
		root, err := eh.HashRoot()
		if err != nil {
			t.Fatalf("element %d HashRoot: %v", i, err)
		}
		expElemRoots[i] = root
	}

	rh := NewHasherWithHashFn(hashtree.HashByteSlice)
	refIdx := rh.Index()
	for i := range expElemRoots {
		rh.PutBytes(expElemRoots[i][:])
	}
	rh.MerkleizeWithMixin(refIdx, elems, 1024)
	expListRoot, err := rh.HashRoot()
	if err != nil {
		t.Fatalf("reference HashRoot: %v", err)
	}

	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	hh.SetAsyncHashing(true)

	listIdx := hh.StartTree(sszutils.TreeTypeBinary)
	for i := 0; i < elems; i++ {
		idx := hh.StartTree(sszutils.TreeTypeNone)
		hashScopeElem(hh, elemChunks, i)
		hh.Merkleize(idx)

		var got [32]byte
		copy(got[:], hh.Hash())
		if got != expElemRoots[i] {
			t.Fatalf("element %d root via Hash(): got %x, want %x", i, got, expElemRoots[i])
		}

		if (i+1)%256 == 0 {
			hh.Collapse()
		}
	}

	hh.MerkleizeWithMixin(listIdx, elems, 1024)
	root, err := hh.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot: %v", err)
	}
	if root != expListRoot {
		t.Errorf("list root: got %x, want %x", root, expListRoot)
	}
}

// TestAsyncHashSkipsDrainBelowTail verifies Hash() leaves background
// reductions outstanding when their holes lie below the tail: after an async
// flush carves a hole, one more deferred element is appended and captured via
// Hash(), which must reduce only that element and keep the job pending.
func TestAsyncHashSkipsDrainBelowTail(t *testing.T) {
	defer DisableAsyncHashing()
	EnableAsyncHashing(4)

	const elemChunks = 8
	batchElems := lazyFlushChunks / elemChunks

	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	hh.SetAsyncHashing(true)

	listIdx := hh.StartTree(sszutils.TreeTypeBinary)
	for i := 0; i < batchElems; i++ {
		ci := hh.StartTree(sszutils.TreeTypeNone)
		hashScopeElem(hh, elemChunks, i)
		hh.Merkleize(ci)
	}
	hh.Collapse() // carves the run into a background job
	if hh.jobCount == 0 {
		t.Fatal("expected an outstanding background job after Collapse")
	}

	eh := NewHasherWithHashFn(hashtree.HashByteSlice)
	ei := eh.Index()
	hashScopeElem(eh, elemChunks, batchElems)
	eh.Merkleize(ei)
	wantElem, err := eh.HashRoot()
	if err != nil {
		t.Fatalf("element HashRoot: %v", err)
	}

	ci := hh.StartTree(sszutils.TreeTypeNone)
	hashScopeElem(hh, elemChunks, batchElems)
	hh.Merkleize(ci)

	var got [32]byte
	copy(got[:], hh.Hash())
	if got != wantElem {
		t.Errorf("element root via Hash(): got %x, want %x", got, wantElem)
	}
	if hh.jobCount == 0 {
		t.Error("Hash() drained a job whose hole lies below the tail")
	}

	hh.MerkleizeWithMixin(listIdx, uint64(batchElems)+1, 1<<40)
	if _, err := hh.HashRoot(); err != nil {
		t.Fatalf("HashRoot: %v", err)
	}
}

// A hash function that fails inside a background reduction fails the hasher's
// caller, as a synchronous reduction would, instead of handing back a root
// built from bytes the hash function never produced. Reset clears the failure
// so a pooled hasher does not carry it to its next user.
func TestAsyncHashErrorReachesCaller(t *testing.T) {
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	errBackend := errors.New("hash backend unavailable")
	var failing atomic.Bool
	var jobs atomic.Int64
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		// Small reductions run synchronously on the caller; only a job-sized
		// reduction fails, so the error originates in a runner.
		if failing.Load() && len(src) >= 1024*32 {
			jobs.Add(1)
			return errBackend
		}
		return hashtree.HashByteSlice(dst, src)
	})
	failing.Store(true)

	seq := asyncSequence{elemChunks: 8, n: 8192, cadence: 256, limit: 1 << 40}
	drive := func() ([32]byte, error) {
		hh.SetAsyncHashing(true)
		chunk := make([]byte, 32)
		fill := seqFiller(42, chunk)
		idx := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < seq.n; i++ {
			ci := hh.StartTree(sszutils.TreeTypeNone)
			for c := 0; c < seq.elemChunks; c++ {
				fill()
				hh.Append(chunk)
			}
			hh.Merkleize(ci)
			if (i+1)%seq.cadence == 0 {
				hh.Collapse()
			}
		}
		hh.MerkleizeWithMixin(idx, uint64(seq.n), seq.limit)
		return hh.HashRoot()
	}

	if _, err := drive(); !errors.Is(err, errBackend) {
		t.Fatalf("HashRoot err = %v, want %v", err, errBackend)
	}
	if jobs.Load() == 0 {
		t.Fatal("no job-sized reduction ran; the sequence did not exercise the runner")
	}

	failing.Store(false)
	hh.Reset()

	got, err := drive()
	if err != nil {
		t.Fatalf("HashRoot after Reset: %v", err)
	}
	hh.Reset()

	want := runAsyncSequence(t, NewHasher(), seq, 42, false)
	if got != want {
		t.Errorf("root after Reset %x, want %x", got, want)
	}
}

// TestAsyncUndeclaredScopeHolesNotDeferred closes Index-opened (fastssz-style)
// vectors of Index-opened elements: every such scope is reduced in place and
// hands no run to a background job, so async and sync agree on shapes on both
// sides of the run cap.
func TestAsyncUndeclaredScopeHolesNotDeferred(t *testing.T) {
	defer DisableAsyncHashing()

	walk := func(hh *Hasher, elems, fields int) [32]byte {
		outer := hh.Index()
		vec := hh.Index()
		for i := 0; i < elems; i++ {
			e := hh.Index()
			for f := 0; f < fields; f++ {
				hh.PutUint64(uint64(i*1000 + f))
			}
			hh.Merkleize(e)
		}
		hh.Merkleize(vec)
		hh.PutUint64(7)
		hh.Merkleize(outer)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("%d x %d: HashRoot: %v", elems, fields, err)
		}
		return root
	}

	for _, shape := range [][2]int{{256, 65}, {256, 128}, {128, 129}, {128, 256}, {256, 64}, {128, 128}, {384, 200}, {512, 128}} {
		DisableAsyncHashing()
		want := walk(NewHasher(), shape[0], shape[1])

		EnableAsyncHashing(4)
		hh := NewHasher()
		hh.SetAsyncHashing(true)
		if got := walk(hh, shape[0], shape[1]); got != want {
			t.Errorf("%d elements of %d chunks: async root %x != sync root %x", shape[0], shape[1], got, want)
		}
	}
}

// TestAsyncCollapseHintOnUndeclaredScope hints a scope opened through Index:
// the hint is a no-op on a non-incremental scope, so the root is the
// synchronous hint-free root past the job cap as well as below it.
func TestAsyncCollapseHintOnUndeclaredScope(t *testing.T) {
	defer DisableAsyncHashing()

	walk := func(hh *Hasher, n int, hint bool) [32]byte {
		chunk := make([]byte, 32)
		idx := hh.Index()
		for i := 0; i < n; i++ {
			ci := hh.Index()
			for c := 0; c < 8; c++ {
				chunk[0] = byte(i)
				chunk[1] = byte(i >> 8)
				chunk[2] = byte(c)
				hh.Append(chunk)
			}
			hh.Merkleize(ci)
			if hint && (i+1)%256 == 0 {
				hh.Collapse()
			}
		}
		hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("%d elements: HashRoot: %v", n, err)
		}
		return root
	}

	for _, n := range []int{4096, 33000} {
		DisableAsyncHashing()
		want := walk(NewHasher(), n, false)

		EnableAsyncHashing(4)
		hh := NewHasher()
		hh.SetAsyncHashing(true)
		if got := walk(hh, n, true); got != want {
			t.Errorf("%d elements: async root with hints %x != sync root %x", n, got, want)
		}
	}
}

// With async hashing the small values of a deferred run are reduced by the
// background job that reduces the run: the walk hands them over with the
// region and hashes none of them itself. Entries queued behind a handed-off
// run keep pointing at their holes when the run shrinks.
func TestAsyncSmallReductionsTravelWithJob(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	const elemChunks = 8
	capElems := lazyFlushChunks / elemChunks

	drive := func(hh *Hasher, n, cadence int, put func(hh *Hasher, b []byte), check func(i int)) [32]byte {
		idx := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < n; i++ {
			ci := hh.StartTree(sszutils.TreeTypeNone)
			put(hh, smallValue(i, 0, 48))
			put(hh, smallValue(i, 1, 96))
			for c := 2; c < elemChunks; c++ {
				hh.PutUint64(uint64(i*elemChunks + c))
			}
			hh.Merkleize(ci)
			if (i+1)%cadence == 0 {
				hh.Collapse()
				if check != nil {
					check(i + 1)
				}
			}
		}
		hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		return root
	}

	for _, tc := range []struct {
		name       string
		n, cadence int
	}{
		{"run of exactly one job", capElems, 256},
		{"entries queued behind the job", 2*capElems + 1500, 1000},
		{"several jobs and a remainder", 3*capElems + 77, 256},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := drive(NewHasher(), tc.n, tc.cadence,
				func(hh *Hasher, b []byte) { hh.PutBytes(smallValueRoot(b)) }, nil)

			// narrow counts the hash calls of one or two pairs made on the
			// goroutine of the walk while the list is open.
			var walking atomic.Bool
			var narrow atomic.Int64
			walker := curGoroutine()
			hh := NewHasherWithHashFn(func(dst, src []byte) error {
				if walking.Load() && len(src) <= 128 && curGoroutine() == walker {
					narrow.Add(1)
				}
				return hashtree.HashByteSlice(dst, src)
			})
			hh.SetAsyncHashing(true)

			handedOff := false
			walking.Store(true)
			got := drive(hh, tc.n, tc.cadence, func(hh *Hasher, b []byte) { hh.PutBytes(b) }, func(done int) {
				if done%capElems == 0 {
					// The whole run went to jobs, and its entries with it.
					if hh.jobCount == 0 {
						t.Errorf("no job outstanding after %d elements", done)
					}
					if queued := len(hh.queued.small[0].off) + len(hh.queued.small[1].off); queued != 0 {
						t.Errorf("%d small reductions still queued after %d elements", queued, done)
					}
					handedOff = true
				}
				if done == tc.n-tc.n%tc.cadence {
					walking.Store(false)
				}
			})
			walking.Store(false)

			if got != want {
				t.Fatalf("root %x != root of the reduced values %x", got, want)
			}
			if tc.cadence == 256 && !handedOff {
				t.Fatalf("the sequence never handed a full run to a job")
			}
			if n := narrow.Load(); n != 0 {
				t.Errorf("the walk made %d narrow hash calls, want none", n)
			}
		})
	}
}

// curGoroutine names the calling goroutine by the header line of its stack.
func curGoroutine() string {
	var buf [64]byte
	header := buf[:runtime.Stack(buf[:], false)]
	if end := bytes.IndexByte(header, '['); end > 0 {
		header = header[:end]
	}
	return string(header)
}

// Random lists around the job size, of containers and of plain values, behind
// a few small values of the enclosing container: with async hashing the root
// is the one of the same walk with every small value put as its root, whether
// its reduction went to a job whole, was split off the queue, stayed queued
// behind a job or was hashed by the walk.
func TestAsyncSmallReductionsRandomized(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(3)
	defer DisableAsyncHashing()

	sizes := []int{48, 96, 33, 64, 65, 128}
	cadences := []int{1, 7, 256, 1000, 1 << 30}

	for seed := int64(0); seed < 48; seed++ {
		rng := rand.New(rand.NewSource(seed))
		progressive := rng.Intn(3) == 0
		leading := rng.Intn(4)
		elemChunks := []int{0, 2, 4, 8, 16}[rng.Intn(5)]
		fields := make([]int, elemChunks) // 0: uint64, otherwise a small value's size
		for i := range fields {
			if rng.Intn(3) != 0 {
				fields[i] = sizes[rng.Intn(len(sizes))]
			}
		}
		perJob := lazyFlushChunks
		if elemChunks > 0 {
			perJob /= elemChunks
		}
		n := perJob*(1+rng.Intn(3)) + rng.Intn(600) - 300
		cadence := cadences[rng.Intn(len(cadences))]
		name := fmt.Sprintf("seed%d/progressive=%v/leading=%d/elem=%v/n=%d/cadence=%d", seed, progressive, leading, fields, n, cadence)

		drive := func(hh *Hasher, put func(hh *Hasher, b []byte)) [32]byte {
			outer := hh.StartTree(sszutils.TreeTypeNone)
			for i := 0; i < leading; i++ {
				put(hh, smallValue(i, 99, sizes[i%len(sizes)]))
			}
			shape := sszutils.TreeTypeBinary
			if progressive {
				shape = sszutils.TreeTypeProgressive
			}
			idx := hh.StartTree(shape)
			for i := 0; i < n; i++ {
				if elemChunks == 0 {
					put(hh, smallValue(i, 0, sizes[i%len(sizes)]))
				} else {
					ci := hh.StartTree(sszutils.TreeTypeNone)
					for f, size := range fields {
						if size == 0 {
							hh.PutUint64(uint64(i*31 + f))
						} else {
							put(hh, smallValue(i, f, size))
						}
					}
					hh.Merkleize(ci)
				}
				if (i+1)%cadence == 0 {
					hh.Collapse()
				}
			}
			if progressive {
				hh.MerkleizeProgressiveWithMixin(idx, uint64(n))
			} else {
				hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
			}
			hh.PutUint64(uint64(n))
			hh.Merkleize(outer)
			root, err := hh.HashRoot()
			if err != nil {
				t.Fatalf("%s: HashRoot: %v", name, err)
			}
			return root
		}

		want := drive(NewHasher(), func(hh *Hasher, b []byte) { hh.PutBytes(smallValueRoot(b)) })
		if got := drive(NewHasher(), func(hh *Hasher, b []byte) { hh.PutBytes(b) }); got != want {
			t.Fatalf("%s: synchronous root %x, want %x", name, got, want)
		}
		async := NewHasherWithHashFn(hashtree.HashByteSlice)
		for round := 0; round < 2; round++ {
			async.SetAsyncHashing(true)
			if got := drive(async, func(hh *Hasher, b []byte) { hh.PutBytes(b) }); got != want {
				t.Fatalf("%s: async root %x in round %d, want %x", name, got, round, want)
			}
			async.Reset()
		}
	}
}

// A run handed to a job leaves with the array it was written in: the hasher
// goes on in another one, so the two share no memory while the job runs, and
// the root is the synchronous one. A run with more in front of it than in it
// is copied instead, and so is a run in an array much larger than a job
// buffer; the hasher keeps its array then.
func TestAsyncRunLeavesWithItsArray(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	const elemChunks = 8
	capElems := lazyFlushChunks / elemChunks

	for _, tc := range []struct {
		name     string
		leading  int // chunks of the enclosing container in front of the list
		grown    int // capacity the hasher's array has before the walk
		handOver bool
	}{
		{"little in front of the run", 3, 0, true},
		{"more in front of the run than in it", lazyFlushChunks + 5, 0, false},
		{"array much larger than a job buffer", 3, 8 * asyncSpareSize, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var arrays []*byte // the hasher's array after each element that filled a run
			var jobIn []*byte  // the input of the job that run went to
			drive := func(hh *Hasher, n int, record bool) [32]byte {
				outer := hh.StartTree(sszutils.TreeTypeNone)
				for i := 0; i < tc.leading; i++ {
					hh.PutUint64(uint64(i))
				}
				idx := hh.StartTree(sszutils.TreeTypeBinary)
				for i := 0; i < n; i++ {
					ci := hh.StartTree(sszutils.TreeTypeNone)
					hh.PutBytes(smallValue(i, 0, 48))
					for c := 1; c < elemChunks; c++ {
						hh.PutUint64(uint64(i*elemChunks + c))
					}
					// The element that fills a run sends it off, either when it
					// closes or with the collapse hint behind it.
					before := &hh.buf[:1][0]
					hh.Merkleize(ci)
					if (i+1)%256 == 0 {
						hh.Collapse()
						if record && (i+1)%capElems == 0 && hh.jobCount > 0 {
							arrays = append(arrays, before, &hh.buf[:1][0])
							newest := &hh.jobRing[(hh.jobHead+hh.jobCount-1)%len(hh.jobRing)]
							jobIn = append(jobIn, &newest.in[:1][0])
						}
					}
				}
				hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
				hh.Merkleize(outer)
				root, err := hh.HashRoot()
				if err != nil {
					t.Fatalf("HashRoot: %v", err)
				}
				return root
			}

			n := 3*capElems + 100
			want := drive(NewHasher(), n, false)

			hh := NewHasherWithHashFn(hashtree.HashByteSlice)
			if tc.grown > 0 {
				hh.buf = make([]byte, 0, tc.grown)
			}
			hh.SetAsyncHashing(true)
			if got := drive(hh, n, true); got != want {
				t.Fatalf("async root %x, want %x", got, want)
			}
			if len(jobIn) == 0 {
				t.Fatalf("no run went to a job")
			}
			for i := range jobIn {
				before, after := arrays[2*i], arrays[2*i+1]
				if handedOver := before != after; handedOver != tc.handOver {
					t.Errorf("run %d: array handed over = %v, want %v", i, handedOver, tc.handOver)
				}
				if tc.grown > 0 && cap(hh.buf) != tc.grown {
					t.Errorf("run %d: the hasher's array holds %d bytes, want the %d it had", i, cap(hh.buf), tc.grown)
				}
				// The job never reduces inside the array the hasher holds.
				start := uintptr(unsafe.Pointer(after))
				if in := uintptr(unsafe.Pointer(jobIn[i])); in >= start && in < start+uintptr(cap(hh.buf)) {
					t.Errorf("run %d: the job's input lies in the hasher's array", i)
				}
			}
		})
	}
}

// With async hashing the climbs of a run of sibling lists go to the job that
// reduces the run: more inner lists than a job holds have the root of the
// synchronous walk, and the walk makes no single-pair hash call while the
// outer list is open.
func TestAsyncListClimbsTravelWithJob(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	n := 2*lazyFlushChunks + 777
	var chunk [32]byte
	drive := func(hh *Hasher, opened func()) [32]byte {
		idx := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < n; i++ {
			li := hh.StartTree(sszutils.TreeTypeBinary)
			for c := 0; c <= i%3; c++ {
				for b := range chunk {
					chunk[b] = byte(i*7 + c*3 + b + 1)
				}
				chunk[31] |= 1
				hh.PutBytes(chunk[:])
			}
			hh.MerkleizeWithMixin(li, uint64(i%3+1), 1<<20)
			if (i+1)%256 == 0 {
				hh.Collapse()
			}
		}
		if opened != nil {
			opened()
		}
		hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		return root
	}

	want := drive(NewHasher(), nil)

	var walking atomic.Bool
	var lone atomic.Int64
	walker := curGoroutine()
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		// A list of two chunks is one pair of its own; only the first step
		// of a climb and the lengths count here, which hash a node with the
		// zero chunk or with a length.
		if walking.Load() && len(src) == 64 && curGoroutine() == walker && isZeroTail(src[40:]) {
			lone.Add(1)
		}
		return hashtree.HashByteSlice(dst, src)
	})
	hh.SetAsyncHashing(true)
	walking.Store(true)
	got := drive(hh, func() { walking.Store(false) })
	if got != want {
		t.Fatalf("async root %x, want %x", got, want)
	}
	// The lists behind the last full run are flushed by the walk in batches;
	// none of them climbs alone.
	if c := lone.Load(); c > 8 {
		t.Errorf("the walk made %d single-pair length or climb calls, want next to none", c)
	}
}

// isZeroTail reports whether b holds only zero bytes, as the upper part of a
// length chunk does.
func isZeroTail(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// A small value put inside a packed scope leaves its hole off the chunk grid.
// Where that hole reaches across the end of a region that goes to a job, it
// is filled before the region is taken, and the root is the synchronous one.
func TestAsyncHoleAcrossRegionEnd(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	raw := make([]byte, asyncBufSize+1<<16)
	for i := range raw {
		raw[i] = byte(i*7 + 1)
	}
	drive := func(hh *Hasher) [32]byte {
		idx := hh.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
		hh.Append(raw[:asyncBufSize-16])
		hh.PutBytes(smallValue(5, 0, 48)) // its hole lies 16 bytes on either side of a megabyte
		hh.Append(raw[asyncBufSize-16:])
		hh.Collapse()
		hh.Merkleize(idx)
		root, err := hh.HashRoot()
		if err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		return root
	}

	want := drive(NewHasher())
	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	hh.SetAsyncHashing(true)
	if got := drive(hh); got != want {
		t.Fatalf("async root %x, want %x", got, want)
	}
}

// A hash function that panics while the hole across a region's end is filled,
// after the buffer token for the region's job was drawn, leaves the token,
// the admission and the worker slots for reuse.
func TestAsyncHoleFillPanicReturnsSharedState(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()
	st := asyncState.Load()

	raw := make([]byte, asyncBufSize+1<<16)
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		if len(src) == 64 {
			panic("hash function failed")
		}
		return hashtree.HashByteSlice(dst, src)
	})
	hh.SetAsyncHashing(true)
	func() {
		defer func() {
			if r := recover(); r != "hash function failed" {
				t.Fatalf("got %v, want the hash function's panic", r)
			}
		}()
		hh.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypePacked)
		hh.Append(raw[:asyncBufSize-16])
		hh.PutBytes(smallValue(5, 0, 48))
		hh.Append(raw[asyncBufSize-16:])
		hh.Collapse()
	}()
	hh.Reset()
	if len(st.admit) != 0 || len(st.sem) != 0 || len(st.bufs) != cap(st.bufs) {
		t.Fatalf("%d admissions and %d worker slots held, %d of %d buffer tokens returned",
			len(st.admit), len(st.sem), len(st.bufs), cap(st.bufs))
	}
}

// A hash function that fails while a job reduces the queued values it took
// with its run is reported by HashRoot.
func TestAsyncQueuedHashErrorReachesCaller(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	errBackend := errors.New("hash backend unavailable")
	walker := curGoroutine()
	var failed atomic.Int64
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		if curGoroutine() != walker {
			failed.Add(1)
			return errBackend
		}
		return hashtree.HashByteSlice(dst, src)
	})
	hh.SetAsyncHashing(true)

	const elemChunks = 8
	n := lazyFlushChunks/elemChunks + 10
	idx := hh.StartTree(sszutils.TreeTypeBinary)
	for i := 0; i < n; i++ {
		ci := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutBytes(smallValue(i, 0, 48))
		for c := 1; c < elemChunks; c++ {
			hh.PutUint64(uint64(i*elemChunks + c))
		}
		hh.Merkleize(ci)
		if (i+1)%256 == 0 {
			hh.Collapse()
		}
	}
	hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
	if _, err := hh.HashRoot(); !errors.Is(err, errBackend) {
		t.Fatalf("HashRoot err = %v, want %v", err, errBackend)
	}
	if failed.Load() == 0 {
		t.Fatal("no job hashed; the sequence did not reach a runner")
	}
}

// gatedHash returns a hash function for the calling goroutine's hasher that
// holds every other goroutine at gate before it hashes, and reports each
// call the calling goroutine makes to onWalker first.
func gatedHash(gate <-chan struct{}, onWalker func(src []byte) error) HashFn {
	walker := curGoroutine()
	return func(dst, src []byte) error {
		if curGoroutine() != walker {
			<-gate
		} else if err := onWalker(src); err != nil {
			return err
		}
		return hashtree.HashByteSlice(dst, src)
	}
}

// driveBusyList walks a list of n elements of elemChunks chunks each: small
// values, a short list and plain numbers in a container, or plain chunks for
// elemChunks 1. It calls appended once every element is in, before the list
// is closed.
func driveBusyList(
	t *testing.T, hh *Hasher, n, elemChunks, cadence int, progressive bool,
	put func(hh *Hasher, b []byte), appended func(),
) [32]byte {
	t.Helper()
	outer := hh.StartTree(sszutils.TreeTypeNone)
	put(hh, smallValue(0, 99, 96))
	shape := sszutils.TreeTypeBinary
	if progressive {
		shape = sszutils.TreeTypeProgressive
	}
	idx := hh.StartTree(shape)
	for i := 0; i < n; i++ {
		if elemChunks == 1 {
			hh.PutUint64(uint64(i))
		} else {
			ci := hh.StartTree(sszutils.TreeTypeNone)
			put(hh, smallValue(i, 0, 48))
			put(hh, smallValue(i, 1, 96))
			li := hh.StartTree(sszutils.TreeTypeBinary)
			hh.PutUint64(uint64(i))
			hh.MerkleizeWithMixin(li, 1, 1<<20)
			for c := 3; c < elemChunks; c++ {
				hh.PutUint64(uint64(i*elemChunks + c))
			}
			hh.Merkleize(ci)
		}
		if (i+1)%cadence == 0 {
			hh.Collapse()
		}
	}
	if appended != nil {
		appended()
	}
	if progressive {
		hh.MerkleizeProgressiveWithMixin(idx, uint64(n))
	} else {
		hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
	}
	hh.PutUint64(uint64(n))
	hh.Merkleize(outer)
	root, err := hh.HashRoot()
	if err != nil {
		t.Fatalf("HashRoot: %v", err)
	}
	return root
}

// A walk never waits for a runner: with every runner held in its hash
// function, the walk appends the whole list, reducing the runs no runner
// takes on its own goroutine, and the root is the synchronous one.
func TestAsyncWalkReducesBehindBusyRunners(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	defer DisableAsyncHashing()

	rootPut := func(hh *Hasher, b []byte) { hh.PutBytes(smallValueRoot(b)) }
	bytesPut := func(hh *Hasher, b []byte) { hh.PutBytes(b) }

	for _, tc := range []struct {
		name        string
		workers     int
		elemChunks  int
		cadence     int
		progressive bool
	}{
		{"containers, one worker", 1, 8, 256, false},
		{"containers, three workers", 3, 8, 1000, false},
		{"containers closed without hints", 1, 8, 1 << 30, false},
		{"progressive containers", 2, 8, 256, true},
		{"sixteen-chunk containers, every element hinted", 1, 16, 1, false},
		{"plain chunks", 1, 1, 4096, false},
		{"progressive plain chunks", 2, 1, 1 << 30, true},
	} {
		EnableAsyncHashing(tc.workers)
		st := asyncState.Load()
		n := lazyFlushChunks/tc.elemChunks*(2*tc.workers+6) + 317

		want := driveBusyList(t, NewHasher(), n, tc.elemChunks, tc.cadence, tc.progressive, rootPut, nil)

		gate := make(chan struct{})
		var (
			inline int
			stuck  atomic.Bool
		)
		hh := NewHasherWithHashFn(gatedHash(gate, func(src []byte) error {
			if len(src) == lazyFlushChunks*32 {
				inline++
			}
			return nil
		}))
		watchdog := time.AfterFunc(30*time.Second, func() {
			stuck.Store(true)
			close(gate)
		})
		for round := 0; round < 2; round++ {
			hh.SetAsyncHashing(true)
			got := driveBusyList(t, hh, n, tc.elemChunks, tc.cadence, tc.progressive, bytesPut, func() {
				if round == 0 && watchdog.Stop() {
					close(gate)
				}
			})
			if stuck.Load() {
				t.Fatalf("%s: the walk waited for a held runner", tc.name)
			}
			if got != want {
				t.Fatalf("%s: async root %x in round %d, want %x", tc.name, got, round, want)
			}
			if round == 0 && inline == 0 {
				t.Fatalf("%s: the walk reduced no run itself", tc.name)
			}
			hh.Reset()
		}
		if len(st.admit) != 0 || len(st.sem) != 0 || len(st.bufs) != cap(st.bufs) {
			t.Fatalf("%s: %d admissions and %d worker slots held, %d of %d buffer tokens returned",
				tc.name, len(st.admit), len(st.sem), len(st.bufs), cap(st.bufs))
		}
	}
}

// A progressive group that would go to a runner is reduced by the walk too
// when other hashers hold every admission, and its root lands in the group's
// slot.
func TestAsyncWalkReducesGroupBehindOtherHashers(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(1)
	defer DisableAsyncHashing()
	st := asyncState.Load()

	gate := make(chan struct{})
	parker := NewHasherWithHashFn(gatedHash(gate, func([]byte) error { return nil }))
	parker.SetAsyncHashing(true)
	parker.StartTree(sszutils.TreeTypeBinary)
	driveFlushes(parker, rand.New(rand.NewSource(3)), cap(st.admit))
	if len(st.admit) != cap(st.admit) {
		t.Fatalf("%d of %d admissions held by the parked hasher", len(st.admit), cap(st.admit))
	}

	// Raw chunks with frequent hints: the groups are finalized from plain
	// leaves once enough of them are in, the one of a job's size as a job,
	// the wider ones from megabyte runs reduced ahead of them. With no
	// runner to take either, the walk reduces them and goes on to finalize
	// the groups in the same round: the last sequence ends one chunk into
	// the group behind a complete one.
	const groupChunks = 16384
	for _, seq := range []asyncSequence{
		{progressive: true, n: 200000, cadence: 64, limit: 1 << 40},
		{progressive: true, n: 349525, cadence: 256, limit: 1 << 40},
		{progressive: true, n: 349526, cadence: 256, limit: 1 << 40},
	} {
		want := runAsyncSequence(t, NewHasher(), seq, 5, false)

		groups := 0
		hh := NewHasherWithHashFn(func(dst, src []byte) error {
			if len(src) == groupChunks*32 {
				groups++
			}
			return hashtree.HashByteSlice(dst, src)
		})
		if got := runAsyncSequence(t, hh, seq, 5, true); got != want {
			t.Errorf("%s: root %x, want %x", seq, got, want)
		}
		if groups == 0 {
			t.Errorf("%s: the walk did not reduce the group itself", seq)
		}
	}

	close(gate)
	parker.Reset()
	if len(st.admit) != 0 || len(st.bufs) != cap(st.bufs) {
		t.Errorf("%d admissions held, %d of %d buffer tokens returned",
			len(st.admit), len(st.bufs), cap(st.bufs))
	}
}

// A hash error and a panic met while the walk reduces a run itself reach the
// caller as they do from any other hash call of the walk, and leave nothing
// of the shared state held.
func TestAsyncWalkReductionFailure(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(1)
	defer DisableAsyncHashing()
	st := asyncState.Load()

	errBackend := errors.New("hash function failed")
	bytesPut := func(hh *Hasher, b []byte) { hh.PutBytes(b) }
	n := lazyFlushChunks / 8 * 8

	for _, panics := range []bool{false, true} {
		gate := make(chan struct{})
		hh := NewHasherWithHashFn(gatedHash(gate, func(src []byte) error {
			if len(src) != lazyFlushChunks*32 {
				return nil
			}
			if panics {
				panic(errBackend)
			}
			return errBackend
		}))
		hh.SetAsyncHashing(true)

		var (
			raised any
			err    error
		)
		func() {
			defer func() {
				raised = recover()
				if raised != nil {
					close(gate)
				}
			}()
			outer := hh.StartTree(sszutils.TreeTypeNone)
			idx := hh.StartTree(sszutils.TreeTypeBinary)
			for i := 0; i < n; i++ {
				ci := hh.StartTree(sszutils.TreeTypeNone)
				bytesPut(hh, smallValue(i, 0, 48))
				for c := 1; c < 8; c++ {
					hh.PutUint64(uint64(i*8 + c))
				}
				hh.Merkleize(ci)
				if (i+1)%256 == 0 {
					hh.Collapse()
				}
			}
			close(gate)
			hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
			hh.Merkleize(outer)
			_, err = hh.HashRoot()
		}()
		if panics {
			if raised != errBackend {
				t.Fatalf("recovered %v, want the hash function's panic", raised)
			}
		} else if !errors.Is(err, errBackend) {
			t.Fatalf("HashRoot err = %v, want %v", err, errBackend)
		}
		hh.Reset()
		if len(st.admit) != 0 || len(st.sem) != 0 || len(st.bufs) != cap(st.bufs) {
			t.Fatalf("panics=%v: %d admissions and %d worker slots held, %d of %d buffer tokens returned",
				panics, len(st.admit), len(st.sem), len(st.bufs), cap(st.bufs))
		}
	}

	want := driveBusyList(t, NewHasher(), 5000, 8, 256, false, bytesPut, nil)
	healthy := NewHasherWithHashFn(hashtree.HashByteSlice)
	healthy.SetAsyncHashing(true)
	if got := driveBusyList(t, healthy, 5000, 8, 256, false, bytesPut, nil); got != want {
		t.Fatalf("root %x after the failures, want %x", got, want)
	}
}

// A warm walk that outruns its single runner, and so reduces runs itself,
// allocates nothing.
func TestAsyncWalkReductionAllocFree(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(1)
	defer DisableAsyncHashing()

	values := [][]byte{smallValue(1, 0, 48), smallValue(2, 1, 96)}
	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	n := lazyFlushChunks / 8 * 12
	walk := func() {
		hh.SetAsyncHashing(true)
		idx := hh.StartTree(sszutils.TreeTypeBinary)
		for i := 0; i < n; i++ {
			ci := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutBytes(values[0])
			hh.PutBytes(values[1])
			for c := 2; c < 8; c++ {
				hh.PutUint64(uint64(i*8 + c))
			}
			hh.Merkleize(ci)
		}
		hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
		if _, err := hh.HashRoot(); err != nil {
			t.Fatalf("HashRoot: %v", err)
		}
		hh.Reset()
	}
	for i := 0; i < 4; i++ {
		walk()
	}
	if allocs := testing.AllocsPerRun(5, walk); allocs != 0 {
		t.Errorf("%v allocations per warm walk, want 0", allocs)
	}
}

// HashErr reports the failure of a small value's reduction wherever that
// reduction went: a value whose hash the backend refuses is reported while
// its scope is still open, also when a job took it along with its run.
func TestAsyncHashErrSettlesJobs(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	errBackend := errors.New("hash backend unavailable")
	const elemChunks = 8
	n := lazyFlushChunks/elemChunks + 10
	refused := smallValue(n-20, 0, 48) // among the last values of the run a job takes
	hh := NewHasherWithHashFn(func(dst, src []byte) error {
		if bytes.Contains(src, refused) {
			return errBackend
		}
		return hashtree.HashByteSlice(dst, src)
	})
	hh.SetAsyncHashing(true)

	idx := hh.StartTree(sszutils.TreeTypeBinary)
	for i := 0; i < n; i++ {
		ci := hh.StartTree(sszutils.TreeTypeNone)
		hh.PutBytes(smallValue(i, 0, 48))
		for c := 1; c < elemChunks; c++ {
			hh.PutUint64(uint64(i*elemChunks + c))
		}
		hh.Merkleize(ci)
	}
	if err := hh.HashErr(); !errors.Is(err, errBackend) {
		t.Fatalf("HashErr = %v with the list open, want %v", err, errBackend)
	}
	hh.MerkleizeWithMixin(idx, uint64(n), 1<<40)
	if _, err := hh.HashRoot(); !errors.Is(err, errBackend) {
		t.Fatalf("HashRoot err = %v, want %v", err, errBackend)
	}
}

// With every runner busy and the handoff queue full, a run that was admitted
// as a job is reduced by the walk in the runner's place: the walk does not
// wait for room in the queue.
func TestAsyncHandoffFullWalkReducesJob(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	defer DisableAsyncHashing()

	// One runner per worker slot, and admissions for the queue's length on
	// top of them.
	workers := max(cap(asyncHandoff)+1, int(asyncRunners.Load()))
	EnableAsyncHashing(workers)
	st := asyncState.Load()

	release := make(chan struct{})
	started := make(chan struct{})
	jobs := make([]*asyncJob, 0, workers+cap(asyncHandoff))
	hand := func(fn HashFn) {
		st.admit <- struct{}{}
		job := &asyncJob{st: st, fn: fn, in: make([]byte, 64), outLen: 32, chunk: 32, done: make(chan struct{}, 1)}
		ensureAsyncRunner(st)
		asyncHandoff <- job
		jobs = append(jobs, job)
	}
	for i := 0; i < workers; i++ {
		hand(func([]byte, []byte) error {
			started <- struct{}{}
			<-release
			return nil
		})
		<-started
	}
	for i := 0; i < cap(asyncHandoff); i++ {
		hand(func([]byte, []byte) error {
			<-release
			return nil
		})
	}

	bytesPut := func(hh *Hasher, b []byte) { hh.PutBytes(b) }
	n := lazyFlushChunks/8*2 + 10
	want := driveBusyList(t, NewHasher(), n, 8, 256, false, func(hh *Hasher, b []byte) { hh.PutBytes(smallValueRoot(b)) }, nil)

	// The walk runs on this goroutine; should it wait for room in the queue,
	// the watchdog lets the held jobs go so the test ends with a failure.
	var stuck atomic.Bool
	watchdog := time.AfterFunc(30*time.Second, func() {
		stuck.Store(true)
		close(release)
	})
	hh := NewHasherWithHashFn(hashtree.HashByteSlice)
	hh.SetAsyncHashing(true)
	got := driveBusyList(t, hh, n, 8, 256, false, bytesPut, nil)
	if stuck.Load() {
		t.Fatal("the walk waited for room in the handoff queue")
	}
	if got != want {
		t.Errorf("root %x, want %x", got, want)
	}

	if watchdog.Stop() {
		close(release)
	}

	for _, job := range jobs {
		<-job.done
	}
	hh.Reset()
	if len(st.admit) != 0 || len(st.sem) != 0 || len(st.bufs) != cap(st.bufs) {
		t.Errorf("%d admissions and %d worker slots held, %d of %d buffer tokens returned",
			len(st.admit), len(st.sem), len(st.bufs), cap(st.bufs))
	}
}

// A run of exactly as many queued entries as it has chunks goes to its job
// with all of them: the walk does not hash the full queue itself one entry
// before the run is handed over. Both queues are covered, the list climbs
// with a list of single-chunk lists and the small values with a list of
// 48-byte values.
func TestAsyncFullQueueTravelsWithJob(t *testing.T) { //nolint:paralleltest // async hashing is a process-wide switch
	EnableAsyncHashing(2)
	defer DisableAsyncHashing()

	const n = lazyFlushChunks
	for _, tc := range []struct {
		name string
		put  func(hh *Hasher, i int)
	}{
		{"list climbs", func(hh *Hasher, i int) {
			li := hh.StartTree(sszutils.TreeTypeBinary)
			hh.PutUint64(uint64(i) + 1)
			hh.MerkleizeWithMixin(li, 1, 1<<20)
		}},
		{"small values", func(hh *Hasher, i int) {
			hh.PutBytes(smallValue(i, 0, 48))
		}},
	} {
		drive := func(hh *Hasher) [32]byte {
			idx := hh.StartTree(sszutils.TreeTypeBinary)
			for i := 0; i < n; i++ {
				tc.put(hh, i)
				if (i+1)%256 == 0 {
					hh.Collapse()
				}
			}
			hh.MerkleizeWithMixin(idx, n, 1<<40)
			root, err := hh.HashRoot()
			if err != nil {
				t.Fatalf("%s: HashRoot: %v", tc.name, err)
			}
			return root
		}
		want := drive(NewHasher())

		walker := curGoroutine()
		var onWalker, onRunner atomic.Int64
		hh := NewHasherWithHashFn(func(dst, src []byte) error {
			if len(src) == n*64 {
				if curGoroutine() == walker {
					onWalker.Add(1)
				} else {
					onRunner.Add(1)
				}
			}
			return hashtree.HashByteSlice(dst, src)
		})
		hh.SetAsyncHashing(true)
		if got := drive(hh); got != want {
			t.Errorf("%s: async root %x, want %x", tc.name, got, want)
		}
		if onWalker.Load() != 0 || onRunner.Load() == 0 {
			t.Errorf("%s: %d full-queue hash calls on the walk and %d in a job, want all in a job",
				tc.name, onWalker.Load(), onRunner.Load())
		}
	}
}

// Background reduction hashes chunks of the hasher's size: runs, element
// subtrees and progressive groups of a hasher of another chunk size than 32
// bytes reduce to the roots its synchronous walk gives.
func TestAsyncChunkSizes(t *testing.T) {
	defer DisableAsyncHashing()

	for _, chunk := range []int{36, 40, 64} {
		alg := chunkAlgorithm(t, chunk)
		values := make([]byte, 8*300000)
		for i := range values {
			values[i] = byte(i*7 + 1)
		}

		walks := map[string]func(h *Hasher){
			"packed list appended whole": func(h *Hasher) {
				idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(8))
				h.Append(values)
				h.MerkleizeWithMixin(idx, uint64(len(values)/8), sszutils.PackedChunkLimit(chunk, 1<<30, 0, 8))
			},
			"packed list appended in pieces": func(h *Hasher) {
				idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.PackedTreeType(8))
				for off := 0; off < len(values); off += 8 * 250 {
					h.Append(values[off : off+8*250])
					h.Collapse()
				}
				h.MerkleizeWithMixin(idx, uint64(len(values)/8), sszutils.PackedChunkLimit(chunk, 1<<30, 0, 8))
			},
			"progressive packed list": func(h *Hasher) {
				idx := h.StartTree(sszutils.TreeTypeProgressive | sszutils.PackedTreeType(8))
				h.Append(values)
				h.MerkleizeProgressiveWithMixin(idx, uint64(len(values)/8))
			},
			"list of containers": func(h *Hasher) {
				idx := h.StartTree(sszutils.TreeTypeBinary | sszutils.TreeTypeUnpacked)
				for i := 0; i < 20000; i++ {
					elem := h.StartTree(sszutils.TreeTypeNone)
					for f := 0; f < 6; f++ {
						h.PutUint64(uint64(i*8 + f))
					}
					h.PutBytes(values[i : i+48])
					h.PutBytes(values[i : i+chunk])
					h.Merkleize(elem)
					if (i+1)%256 == 0 {
						h.Collapse()
					}
				}
				h.MerkleizeWithMixin(idx, 20000, 1<<20)
			},
			"progressive list of containers": func(h *Hasher) {
				idx := h.StartTree(sszutils.TreeTypeProgressive | sszutils.TreeTypeUnpacked)
				for i := 0; i < 20000; i++ {
					elem := h.StartTree(sszutils.TreeTypeNone)
					for f := 0; f < 4; f++ {
						h.PutUint64(uint64(i*4 + f))
					}
					h.Merkleize(elem)
					if (i+1)%256 == 0 {
						h.Collapse()
					}
				}
				h.MerkleizeProgressiveWithMixin(idx, 20000)
			},
		}
		for name, walk := range walks {
			DisableAsyncHashing()
			sync := NewHasherWithAlgorithm(alg)
			walk(sync)
			want, err := sync.HashRootTo(nil)
			if err != nil {
				t.Fatalf("chunk %d, %s: synchronous root: %v", chunk, name, err)
			}

			EnableAsyncHashing(4)
			async := NewHasherWithAlgorithm(alg)
			for round := 0; round < 2; round++ {
				async.SetAsyncHashing(true)
				walk(async)
				got, rootErr := async.HashRootTo(nil)
				if rootErr != nil || !bytes.Equal(got, want) {
					t.Errorf("chunk %d, %s, round %d: async root %x, %v; want %x", chunk, name, round, got, rootErr, want)
				}
				async.Reset()
			}
		}
	}
}
