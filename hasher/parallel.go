// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// Compile-time check to ensure Hasher implements ParallelWalker.
var _ sszutils.ParallelWalker = (*Hasher)(nil)

const (
	// parallelSpanShift is the depth of the node a span of a parallel walk
	// reduces to.
	parallelSpanShift = 10

	// parallelSpan is the number of elements one goroutine walks and reduces
	// to a node. It is a power of two, so a span of elements that are one
	// chunk each is a complete subtree of their scope, and it is a group of
	// a progressive scope: the groups of 1, 4, ... 256 elements come before
	// the first span, and every later group is a whole number of spans.
	parallelSpan = 1 << parallelSpanShift

	// parallelFirst is the number of elements in the progressive groups
	// narrower than a span.
	parallelFirst = (parallelSpan - 1) / 3
)

// parallelWalk is the state of the parallel walk of a hasher, shared with
// the runners that help it. A hasher keeps it for its next walk, with the
// hasher it walks its own spans into and the jobs the runners are handed.
type parallelWalk struct {
	h *Hasher
	// st is the async state the walk began with: its runners and worker
	// slots serve it to its end, whatever async hashing is set to meanwhile.
	st     *asyncShared
	data   unsafe.Pointer
	walk   any
	ranges sszutils.RangeHasher

	// The spans begin at element first. roots is where their roots go, one
	// chunk each, and scope what the hasher of a span opens for it.
	first int
	spans int
	roots []byte
	scope sszutils.TreeType

	// next is the span handed out next. A failure sets it past the last
	// span, so no further one is started.
	next atomic.Int64

	// own is the hasher the calling goroutine walks its spans into; a
	// runner walks into one it keeps. handed of the jobs are with runners,
	// each of which reports on done when it has left the walk.
	own    *Hasher
	jobs   []asyncJob
	handed int
	done   chan struct{}

	// failed is the lowest span that failed, with its error or the value it
	// panicked with. Spans are handed out in order, so every span below a
	// failed one has been started and is waited for: the lowest failure is
	// the one a walk on one goroutine would have met first.
	mu       sync.Mutex
	failed   int
	err      error
	panicked any
}

// fail records the failure of span k.
func (w *parallelWalk) fail(k int, err error, panicked any) {
	w.next.Store(int64(w.spans))
	w.mu.Lock()
	if k < w.failed {
		w.failed, w.err, w.panicked = k, err, panicked
	}
	w.mu.Unlock()
}

// run walks spans until none is left, each into sub, and stores their roots.
// The calling goroutine of the walk hands it to runners before every span,
// for as long as helpers of them are wanted; a runner runs with none.
func (w *parallelWalk) run(sub *Hasher, helpers int) {
	h := w.h
	// k is the span in work, for the recovery of a panic in it.
	k := -1
	defer func() {
		if r := recover(); r != nil {
			w.fail(k, nil, r)
		}
		sub.Reset()
		sub.hash = nil
	}()

	sub.hash = h.hash
	chunk := h.chunk
	for {
		if helpers > 0 && w.handed < helpers {
			h.handWalk(helpers)
		}
		k = int(w.next.Add(1)) - 1
		if k >= w.spans {
			return
		}

		from := w.first + k<<parallelSpanShift
		idx := sub.StartTree(w.scope)
		err := w.ranges.HashRange(sub, w.data, w.walk, from, from+parallelSpan)
		if err == nil {
			sub.Merkleize(idx)
			err = sub.finished()
		}
		if err != nil {
			w.fail(k, err, nil)
			return
		}
		copy(w.roots[k*chunk:(k+1)*chunk], sub.buf)
		sub.Reset()
		sub.hash = h.hash
	}
}

// spanHasher makes sub a hasher that compresses as h does, for one goroutine
// of a parallel walk, and makes one when sub is nil. It hashes nothing in
// the background and never starts a parallel walk of its own.
func (h *Hasher) spanHasher(sub *Hasher) *Hasher {
	switch {
	case sub == nil:
		sub = newHasher(h.alg)
		sub.spanWalker = true
	case sub.alg != h.alg:
		sub.bind(h.alg)
	}
	sub.hashErr = nil

	return sub
}

// handWalk hands the walk of h to the runners of background reductions, one
// job each, until want of them have it. A runner takes a worker slot before
// it walks, so no more goroutines walk than the shared limit allows beside
// the calling one. The walk never waits for a runner: without room for a job
// it goes on and asks again before its next span.
func (h *Hasher) handWalk(want int) {
	w := h.par
	st := w.st
	for w.handed < want {
		select {
		case st.admit <- struct{}{}:
		default:
			return
		}
		job := &w.jobs[w.handed]
		job.done = w.done
		job.st = st
		job.walk = w

		select {
		case asyncHandoff <- job:
		default:
			*job = asyncJob{}
			<-st.admit
			return
		}
		w.handed++
	}
}

// WalkParallel hashes the n elements of the innermost open scope, each of
// which leaves exactly one chunk in it, by calling ranges for ranges of
// them.
//
// With async hashing on, the elements of an untouched binary or progressive
// scope of two spans or more are walked on several goroutines: the calling
// one and the runners of background reductions, as many as the shared limit
// has workers. The list is cut into spans of parallelSpan elements, which
// the goroutines take one after the other, walk into a hasher of their own
// and reduce there; the scope takes the root of a span as a completed
// subtree node. In a progressive scope the spans begin behind the groups
// narrower than a span, which the calling goroutine walks first. What is
// left behind the last whole span it walks last. Otherwise ranges is called
// once, for all elements, with this hasher.
//
// When elements fail, the error of the first one in list order is returned,
// as from a walk on one goroutine; a panic is raised on the calling
// goroutine.
func (h *Hasher) WalkParallel(n int, data unsafe.Pointer, walk any, ranges sszutils.RangeHasher) error {
	st := h.asyncShared()
	if st == nil || h.spanWalker || h.layerCount < 0 {
		return ranges.HashRange(h, data, walk, 0, n)
	}
	layer := &h.layers[h.layerCount]
	first := 0
	if layer.progressive {
		first = parallelFirst
	}
	spans := (n - first) >> parallelSpanShift
	if spans < 2 || !layer.incremental || layer.legacy || layer.packed || layer.spread != 0 ||
		layer.collapsed || layer.pendCount > 0 || len(h.buf) != layer.bufIdx {
		return ranges.HashRange(h, data, walk, 0, n)
	}

	if first > 0 {
		// The groups in front of the spans are walked and closed here, with
		// nothing in the background, so that the spans begin a group.
		h.async = false
		err := ranges.HashRange(h, data, walk, 0, first)
		if err == nil {
			layer = &h.layers[h.layerCount]
			if layer.pendCount > 0 {
				h.flushPending(layer, false)
			}
			h.maybeCollapseProgressive(layer)
		}
		h.async = true
		if err != nil {
			return err
		}
		if layer = &h.layers[h.layerCount]; len(h.buf) != h.activeSubtreeStart(layer) {
			return ranges.HashRange(h, data, walk, first, n)
		}
	}

	chunk := h.chunk
	base := len(h.buf)
	h.appendZeros(spans * chunk)

	w := h.par
	if w == nil {
		w = &parallelWalk{h: h}
		h.par = w
	}
	w.st, w.data, w.walk, w.ranges = st, data, walk, ranges
	w.first, w.spans = first, spans
	// Nothing is appended to the buffer while the spans are walked, so the
	// goroutines write their roots straight into it.
	w.roots = h.buf[base : base+spans*chunk]
	w.scope = sszutils.TreeTypeBinary
	if layer.sized {
		w.scope |= sszutils.TreeTypeUnpacked
	}
	w.next.Store(0)
	w.handed = 0
	w.failed, w.err, w.panicked = spans, nil, nil

	// Every worker slot gets a runner: a walk is handed to as many of them
	// as there are, and a runner that walks takes no other job meanwhile.
	for cur := asyncRunners.Load(); cur < int64(cap(st.sem)); cur = asyncRunners.Load() {
		if asyncRunners.CompareAndSwap(cur, cur+1) {
			go asyncJobRunner()
		}
	}
	// The jobs keep their place while runners hold them.
	helpers := min(cap(st.sem), spans-1)
	if len(w.jobs) < helpers {
		w.jobs = append(w.jobs, make([]asyncJob, helpers-len(w.jobs))...)
		w.done = make(chan struct{}, len(w.jobs))
	}
	w.own = h.spanHasher(w.own)
	w.run(w.own, helpers)
	// Every runner has left before a job is cleared: one that still runs
	// reports through its job.
	for range w.handed {
		<-w.done
	}
	clear(w.jobs[:w.handed])

	err, panicked := w.err, w.panicked
	w.st, w.data, w.walk, w.ranges, w.roots, w.err, w.panicked = nil, nil, nil, nil, nil, nil, nil
	if panicked != nil {
		panic(panicked)
	}
	if err != nil {
		return err
	}

	// The span roots are nodes of the scope, a span's depth above its
	// leaves.
	layer = &h.layers[h.layerCount]
	layer.collapsed = true
	layer.counts = [maxTreeDepth]uint32{}
	layer.counts[parallelSpanShift] = uint32(spans)
	layer.maxDepth = parallelSpanShift
	if layer.progressive {
		// The groups the spans complete are closed on this goroutine: a
		// handful of hashes of span roots.
		h.async = false
		h.maybeCollapseProgressive(layer)
		h.async = true
	}

	return ranges.HashRange(h, data, walk, first+spans<<parallelSpanShift, n)
}
