// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"sync/atomic"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// Async hashing offloads large, self-contained subtree reductions to
// background goroutines while the main goroutine keeps walking the value and
// appending chunks. It is disabled by default and enabled process-wide via
// EnableAsyncHashing.
//
// The unit of background work is a contiguous, power-of-two-chunk region of
// the buffer whose reduction result has a known size: either a complete
// aligned subtree (reduced to a single root) or a run of deferred element
// subtrees (reduced to one root per element). The region's bytes are copied
// into an input buffer from a bounded free list, a single-chunk (or
// per-element) hole is left in the hasher's buffer, and a goroutine reduces
// the copy level by level with wide hash calls. The reduction result lands
// at the front of the input buffer; the worker cannot write it into the
// hasher's buffer directly because appends may reallocate the backing array
// while the job runs — only the hole's offset is stable, not its address.
// drainJobs copies the results into the holes and runs before any operation
// that reads or restructures a region that may contain holes.
//
// All per-job state lives in a fixed FIFO ring of slots owned by the hasher,
// so steady-state hashing allocates nothing: slots and their done channels
// are reused, input buffers cycle through the free list, and jobs are
// spawned as plain method goroutines. A slot is occupied from enqueue until
// drain and the ring drains its oldest entry when full, so outstanding jobs
// are bounded by the ring size (twice the worker count). At most workers of
// them are incomplete at any moment (the semaphore is held for the duration
// of the reduction), which keeps the oldest entry of a full ring cheap to
// wait on.
const (
	// asyncMinChunks is the minimum region width (in chunks) worth
	// handing to a background reduction; smaller regions reduce inline.
	asyncMinChunks = 8192

	// lazyFlushChunks is the pending-run width at which Collapse flushes
	// deferred subtrees when async hashing is enabled. Runs this wide reduce
	// in a single background job. With async hashing disabled, Collapse
	// flushes on every call and the pending run stays at the cadence the
	// caller collapses with.
	lazyFlushChunks = 32768

	// asyncActiveChunks is the active-region width at which Collapse runs
	// progressive group finalization when async hashing is enabled.
	// Deferring finalization gives element-root jobs time to complete in the
	// background, so the drain at finalization rarely waits.
	asyncActiveChunks = 131072

	// asyncBufSize is the size of a job input buffer of chunks of
	// sszutils.DefaultChunkSize bytes. Jobs are capped at lazyFlushChunks, so
	// the buffers of one chunk size are interchangeable: wider regions reduce
	// as a sequence of cap-sized jobs whose remainder carries over to the
	// next round. A job of larger chunks gets a buffer of its own size, which
	// serves the smaller ones as well.
	asyncBufSize = lazyFlushChunks * sszutils.DefaultChunkSize
	// asyncSpareSize is the capacity job buffers are made with. A run
	// handed to a job leaves with the array it was written in, and a job
	// buffer becomes the hasher's (see enqueue): beyond the run itself it
	// has room for an eighth of a run in front of the next one, which is
	// the roots and holes a walk has there. A run with more in front of it
	// is copied.
	asyncSpareSize = asyncBufSize + asyncBufSize/8

	// asyncCapDepth is the subtree depth a full cap-sized reduction
	// produces: a lazyFlushChunks-wide run of leaves becomes one node at
	// this depth.
	asyncCapDepth = 15
)

// asyncShared is the process-wide async hashing state. sem bounds concurrent
// reductions: a runner holds a slot while it reduces a job. admit bounds the
// jobs handed to runners and not yet reduced, running or waiting, to twice
// the worker count, so a runner that finishes a job finds the next one
// waiting; a walk that finds it full reduces its run itself instead of
// waiting for a runner (see enqueue). bufs is a token free list with one
// token per job-ring slot (twice the worker count): a token is either a
// reusable input buffer or nil before the buffer is first materialized, so
// job input memory is strictly bounded.
type asyncShared struct {
	sem   chan struct{}
	admit chan struct{}
	bufs  chan asyncSpare
}

// asyncSpare is a token of the free list: a job input buffer, nil before it
// is first materialized, and the queues of deferred entries the last job it
// served carried, empty again. A hasher that hands its queues to a job goes
// on with the ones of the token it drew, so the queues circulate with the
// buffers and a hasher new to async hashing takes over grown ones.
type asyncSpare struct {
	buf    []byte
	queued deferred
}

// asyncState points to the current shared state; nil means async hashing is
// disabled. In-flight jobs keep a reference to the state they started with,
// so reconfiguration never disturbs them.
var asyncState atomic.Pointer[asyncShared]

// asyncRunners counts the persistent runner goroutines and asyncIdle the
// ones parked on the handoff channel. Runners start on demand: enabling
// spawns the first, and an enqueue that finds no idle runner adds one until
// the worker limit is reached. Runners are never stopped — the semaphore
// bounds how many are actually working, and the count stays at the highest
// demand ever seen (at most the highest worker limit configured).
var (
	asyncRunners atomic.Int64
	asyncIdle    atomic.Int64
)

// ensureAsyncRunner spawns a runner goroutine when none is idle and the
// worker limit of the given state allows another. The idle check is
// approximate: in the worst case a send waits for a busy runner to finish
// its current job, and the next enqueue tops the pool up.
func ensureAsyncRunner(st *asyncShared) {
	if asyncIdle.Load() > 0 {
		return
	}
	for {
		cur := asyncRunners.Load()
		if cur >= int64(cap(st.sem)) {
			return
		}
		if asyncRunners.CompareAndSwap(cur, cur+1) {
			go asyncJobRunner()
			return
		}
	}
}

// EnableAsyncHashing enables background subtree reduction for all hashers
// whose hash function is safe for concurrent use (hashers created via
// NewHasherWithHashFn, including the FastHasherPool). At most workers
// reductions run concurrently, and job input memory is bounded by twice
// workers pre-sized buffers of asyncSpareSize bytes. workers <= 0 disables
// async hashing.
//
// Roots are unaffected: async and synchronous hashing produce identical
// results. Peak buffer usage grows by up to a few megabytes per hasher
// because deferred subtrees accumulate into wider runs before reduction.
func EnableAsyncHashing(workers int) {
	if workers <= 0 {
		DisableAsyncHashing()
		return
	}
	st := &asyncShared{
		sem:   make(chan struct{}, workers),
		admit: make(chan struct{}, 2*workers),
		bufs:  make(chan asyncSpare, 2*workers),
	}
	for range cap(st.bufs) {
		st.bufs <- asyncSpare{}
	}
	asyncState.Store(st)
	ensureAsyncRunner(st)
}

// DisableAsyncHashing turns background subtree reduction off. Reductions
// already in flight complete independently; only new work is affected.
func DisableAsyncHashing() {
	asyncState.Store(nil)
}

// asyncShared returns the shared state when async hashing is enabled
// process-wide and this hasher is gated in via SetAsyncHashing, nil
// otherwise.
func (h *Hasher) asyncShared() *asyncShared {
	if !h.async {
		return nil
	}
	return asyncState.Load()
}

// asyncJob is one job-ring slot. done is allocated once and reused across
// jobs. in is the job's input buffer; after the done token arrived it holds
// the reduction result in its first outLen bytes. tokened records whether
// the job holds a free-list token to restore at drain.
type asyncJob struct {
	st      *asyncShared
	fn      HashFn
	in      []byte
	done    chan struct{}
	dstOff  int
	outLen  int
	chunk   int // chunk size of the hasher the job belongs to
	tokened bool
	// token is the buffer that goes back to the free list when the job is
	// drained: the job's own input buffer, or, for a run that left with the
	// hasher's array, that array when it is large enough to serve again and
	// nil otherwise.
	token []byte
	// queued holds the entries the walk had put off whose holes lie in the
	// job's region, which began at buffer offset queuedBase: the runner
	// reduces them and writes their roots into in before it reduces the
	// region, with zero as the table the list climbs go through. The queues
	// are the hasher's own, swapped for the ones of the token the job drew,
	// so a run's entries change hands without being copied; they go back to
	// the free list with the token.
	queued     deferred
	queuedBase int
	zero       *zeroTable
	// panicked carries a panic raised by fn inside the runner to the hasher
	// that drains the job, where it is raised again on the caller's
	// goroutine as a synchronous reduction would have raised it.
	panicked any
	// err carries an error fn returned inside the runner to the hasher that
	// drains the job, where it becomes that hasher's hash error as a
	// synchronous reduction's would have.
	err error
	// walk is set on a job that reduces nothing: its runner walks spans of
	// that parallel walk (see WalkParallel).
	walk *parallelWalk
}

// asyncHandoff passes fully-prepared job slots to the persistent runner
// goroutines. It is never closed — reconfiguration just adjusts how many
// runners exist and how many may work at once, so senders never race a
// shutdown. A send parks at most until a runner finishes its current job:
// the semaphore admits no more jobs than there are runners.
var asyncHandoff = make(chan *asyncJob, 64)

// enqueueReduce hands the width chunks at buf[start:] to a runner goroutine that
// reduces it pairwise, level by level, down to outChunks chunks, which
// drainJobs copies to dstOff. The region is copied into an input buffer and
// stays in place. width and outChunks must be powers of two with
// outChunks < width.
func (h *Hasher) enqueueReduce(st *asyncShared, start, width, outChunks, dstOff int) {
	h.enqueue(st, start, width, outChunks, dstOff, false)
}

// enqueueRun hands the run of width chunks at buf[start:] to a runner goroutine
// that reduces it to outChunks chunks, and shrinks the buffer to a hole of
// that size for the result, with whatever follows the run moved down behind
// it.
func (h *Hasher) enqueueRun(st *asyncShared, start, width, outChunks int) {
	h.enqueue(st, start, width, outChunks, start, true)
}

// enqueue is the work of enqueueReduce and enqueueRun. A run normally ends the
// buffer and has little in front of it, so it is not copied: the job takes
// the array the run was written in, and the hasher goes on in the job buffer
// it drew, with what preceded and followed the run copied over. The two never
// share an array, so nothing the walk appends, moves or reallocates reaches
// the bytes being reduced, and the result returns by offset when the job is
// drained. A run with more around it than in it, and one drawn against a
// buffer too small to continue in, is copied into the job buffer instead. So
// is a run in an array much larger than a job buffer: a walk that appended a
// large value whole keeps the array it grew for it, where handing it over
// would have it grow one again for the next such value.
func (h *Hasher) enqueue(st *asyncShared, start, width, outChunks, dstOff int, run bool) {
	// The walk never waits for a runner. With every admission taken, the ring
	// full of jobs still running or no job buffer free, it reduces the run
	// here, as a job would, and goes on; so it does with a job the handoff
	// queue has no room for.
	for h.jobCount >= len(h.jobRing) && h.jobCount > 0 && len(h.jobRing[h.jobHead].done) > 0 {
		h.drainOldestJob()
	}
	if h.jobCount >= len(h.jobRing) && h.jobCount > 0 {
		h.reduceInline(start, width, outChunks, dstOff, run)
		return
	}
	select {
	case st.admit <- struct{}{}:
	default:
		h.reduceInline(start, width, outChunks, dstOff, run)
		return
	}

	// Getting a buffer or ring slot can drain an earlier job and re-raise its
	// hash function's panic, and flushing what is queued can hash. The
	// worker slot and the buffer token are shared by all hashers, so both are
	// returned unless the job reached a runner.
	var (
		spare     asyncSpare
		tokened   bool
		handedOff bool
	)
	defer func() {
		if !handedOff {
			<-st.admit
			if tokened {
				spare.buf = spare.buf[:0]
				st.bufs <- spare
			}
		}
	}()

	chunk := h.chunk
	need := width * chunk
	end := start + need
	var ok bool
	if spare, tokened, ok = h.getJobBuf(st, need); !ok {
		h.reduceInline(start, width, outChunks, dstOff, run)
		return
	}
	if h.queuedEnd > start && h.queued.across(start, end, chunk) {
		// The hole belongs to neither side: everything queued is hashed
		// here, and the job carries nothing.
		h.flushQueued()
	}

	// Nothing below hashes or drains, so the claimed slot always reaches a
	// runner and the region is taken as the calls above left it.
	slot := h.claimJobSlot(st)
	slot.st = st
	slot.fn = h.hash
	slot.dstOff = dstOff
	slot.outLen = outChunks * chunk
	slot.chunk = chunk
	slot.tokened = tokened
	slot.zero = h.zero
	slot.queuedBase = start
	slot.queued = spare.queued
	if h.queuedEnd > start {
		h.queuedEnd = h.queued.carry(&slot.queued, start, end, chunk)
	}

	buf := spare.buf
	switch holeEnd, tail := start+outChunks*chunk, max(len(h.buf)-end, 0); {
	case !run:
		slot.in = buf[:need]
		slot.token = buf[:0]
		copy(slot.in, h.buf[start:end])
	case tokened && start+tail < need && cap(buf) >= holeEnd+tail+need && cap(h.buf) <= 2*asyncSpareSize:
		h.shiftQueued(end, end-holeEnd)
		old := h.buf
		buf = buf[:holeEnd+tail]
		copy(buf, old[:start])
		copy(buf[holeEnd:], old[end:])
		h.buf = buf
		slot.in = old[start:end:end]
		slot.token = nil
		if cap(old) >= asyncSpareSize {
			slot.token = old[:0]
		}
	default:
		h.shiftQueued(end, end-holeEnd)
		slot.in = buf[:need]
		slot.token = buf[:0]
		copy(slot.in, h.buf[start:end])
		copy(h.buf[holeEnd:], h.buf[end:])
		h.buf = h.buf[:holeEnd+tail]
	}

	if end := dstOff + outChunks*chunk; end > h.jobMaxEnd {
		h.jobMaxEnd = end
	}

	ensureAsyncRunner(st)
	select {
	case asyncHandoff <- slot:
	default:
		// No room in the handoff queue: the walk does the runner's part.
		reduceAsyncJob(slot)
		<-st.admit
		slot.done <- struct{}{}
	}
	handedOff = true
}

// asyncJobRunner is a persistent worker goroutine: it reduces handed-off
// jobs level by level down to their output size, releases the worker slot,
// and signals completion. The result stays at the front of the input buffer
// for drainJobs to consume. Jobs are self-contained, so which runner picks
// which slot does not matter.
func asyncJobRunner() {
	// span is the hasher this runner walks spans of parallel walks into.
	var span *Hasher
	for {
		asyncIdle.Add(1)
		slot := <-asyncHandoff
		asyncIdle.Add(-1)

		st := slot.st
		st.sem <- struct{}{}
		if slot.walk != nil {
			span = slot.walk.h.spanHasher(span)
			slot.walk.run(span, 0)
		} else {
			reduceAsyncJob(slot)
		}
		<-st.sem
		<-st.admit
		slot.done <- struct{}{}
	}
}

// reduceAsyncJob runs one job's reductions. A panic in the hash function is
// recovered and recorded on the slot so the runner survives and the waiting
// hasher can raise it on its own goroutine; an error it returns is recorded
// the same way and ends the job, since every further level would reduce
// bytes the hash function never produced.
func reduceAsyncJob(slot *asyncJob) {
	defer func() {
		if r := recover(); r != nil {
			slot.panicked = r
		}
	}()
	in := slot.in
	if err := slot.queued.reduce(slot.fn, slot.zero); err != nil {
		slot.err = err
		return
	}
	chunk := slot.chunk
	slot.queued.fill(in, slot.queuedBase, chunk)
	outChunks := slot.outLen / chunk
	for w := len(in) / chunk; w > outChunks; w /= 2 {
		if err := slot.fn(in[:w/2*chunk], in[:w*chunk]); err != nil {
			slot.err = err
			return
		}
	}
}

// shiftQueued moves the holes queued at or behind from down by shift bytes,
// with the buffer bytes they lie in.
func (h *Hasher) shiftQueued(from, shift int) {
	if h.queuedEnd <= from {
		return
	}
	h.queued.shift(from, shift)
	h.queuedEnd -= shift
}

// getJobBuf obtains a job input buffer of at least need bytes. It never
// blocks on the free list — hashers share it, and blocking while every
// hasher's tokens sit in completed-but-undrained jobs would deadlock.
// Instead it drains this hasher's own oldest job to recover a token once that
// job is reduced, and reports ok false while it is still running: the caller
// reduces its run itself. As a last resort (all tokens held by other
// hashers) it takes an untracked one-off buffer. An undersized token
// (oversized job) is also swapped for a one-off, with the token restored as
// nil at drain.
func (h *Hasher) getJobBuf(st *asyncShared, need int) (spare asyncSpare, tokened, ok bool) {
	for {
		select {
		case spare := <-st.bufs:
			if cap(spare.buf) < need {
				// Unmaterialized token, or one of smaller chunks: allocate
				// the pre-sized buffer so it joins the reuse cycle at drain.
				spare.buf = make([]byte, max(asyncSpareSize, need+need/8))
			}
			return spare, true, true
		default:
		}
		if h.jobCount == 0 {
			return asyncSpare{buf: make([]byte, need)}, false, true
		}
		if len(h.jobRing[h.jobHead].done) == 0 {
			// The tokens sit in jobs that are still running.
			return asyncSpare{}, false, false
		}
		h.drainOldestJob()
	}
}

// reduceInline does a job's work on the walking goroutine: it reduces the
// width chunks at buf[start:] in place to outChunks chunks, level by level,
// and leaves them where the job's result would have been written.
func (h *Hasher) reduceInline(start, width, outChunks, dstOff int, run bool) {
	h.flushQueued()
	chunk := h.chunk
	end := start + width*chunk
	for w := width; w > outChunks; w /= 2 {
		h.setHashErr(h.hash(h.buf[start:start+w/2*chunk], h.buf[start:start+w*chunk]))
	}
	if !run {
		if dstOff != start {
			copy(h.buf[dstOff:dstOff+outChunks*chunk], h.buf[start:start+outChunks*chunk])
		}
		return
	}
	holeEnd := start + outChunks*chunk
	tail := max(len(h.buf)-end, 0)
	copy(h.buf[holeEnd:], h.buf[end:])
	h.buf = h.buf[:holeEnd+tail]
}

// claimJobSlot returns the next free ring slot; enqueue only asks for one
// while the ring has room. The ring is allocated with the hasher's first job,
// so a hasher that never hashes in the background carries none. It is sized
// to twice the worker count and only (re)sized while empty, so slot pointers
// held by running jobs stay valid.
func (h *Hasher) claimJobSlot(st *asyncShared) *asyncJob {
	if h.jobCount == 0 && len(h.jobRing) < cap(st.bufs) {
		h.jobRing = make([]asyncJob, cap(st.bufs))
	}
	slot := &h.jobRing[(h.jobHead+h.jobCount)%len(h.jobRing)]
	h.jobCount++
	if slot.done == nil {
		slot.done = make(chan struct{}, 1)
	}
	return slot
}

// finishOldestJob waits for the ring's oldest job, optionally copies its
// result into the hole it was carved from, takes over a hash error it
// recorded, and restores the job's free-list token if it holds one: pre-sized buffers are returned for reuse, anything
// else becomes a nil token. Tokenless buffers (taken when every token was
// held by other hashers) are simply dropped.
func (h *Hasher) finishOldestJob(copyResult bool) {
	slot := &h.jobRing[h.jobHead]
	<-slot.done
	panicked := slot.panicked
	slot.panicked = nil
	jobErr := slot.err
	slot.err = nil
	if copyResult && panicked == nil {
		// The destination is expected to exist: every path that shrinks the
		// buffer below a hole drains or discards first, so an out-of-range
		// copy is an invariant violation and panics via the bounds check
		// rather than silently producing a wrong root.
		end := slot.dstOff + slot.outLen
		copy(h.buf[slot.dstOff:end], slot.in[:slot.outLen])
	}
	if slot.tokened {
		spare := asyncSpare{buf: slot.token, queued: slot.queued}
		spare.queued.reset()
		slot.st.bufs <- spare
	}
	slot.st = nil
	slot.fn = nil
	slot.in = nil
	slot.token = nil
	slot.queued = deferred{}
	slot.zero = nil
	h.jobHead = (h.jobHead + 1) % len(h.jobRing)
	h.jobCount--
	if copyResult {
		// Recorded once the slot is released: recording hashes what is
		// queued, and a panic there must not leave the ring half-updated.
		h.setHashErr(jobErr)
	}
	if panicked != nil && copyResult {
		panic(panicked)
	}
}

// drainOldestJob waits for the ring's oldest job and writes its result into
// the hole it was carved from.
func (h *Hasher) drainOldestJob() {
	h.finishOldestJob(true)
}

// drainJobs waits for all outstanding reductions and writes their results
// into the holes they were carved from. Must run before anything reads or
// restructures a buffer region that may contain holes.
func (h *Hasher) drainJobs() {
	h.flushQueued()
	for h.jobCount > 0 {
		h.drainOldestJob()
	}
	h.jobMaxEnd = 0
}

// discardJobs awaits outstanding reductions and drops their results, and
// with them the panic of a job whose hash function failed. This is for
// abandoning a computation (Reset): the buffer regions the jobs were
// destined for no longer exist.
func (h *Hasher) discardJobs() {
	for h.jobCount > 0 {
		h.finishOldestJob(false)
	}
	h.jobMaxEnd = 0
}

// drainJobsFor drains outstanding reductions only when the region starting
// at indx can overlap a hole. Holes only exist below the highest outstanding
// hole end, so scopes that operate entirely above it — every child scope
// opened after its parents' flushes — skip the wait and keep the background
// reductions overlapped with the walk.
//
// The overlap test is split out to keep this inlinable: it runs at every scope
// boundary, and a hash that never went async has no jobs to wait for.
func (h *Hasher) drainJobsFor(indx int) {
	if h.jobCount > 0 || h.queuedEnd > 0 {
		h.drainJobsOverlapping(indx)
	}
}

// drainJobsOverlapping drains when the region starting at indx reaches below the
// highest outstanding hole end. Kept out of line to keep drainJobsFor inlinable.
//
//go:noinline
func (h *Hasher) drainJobsOverlapping(indx int) {
	if indx < h.queuedEnd {
		h.flushQueued()
	}
	if indx < h.jobMaxEnd {
		h.drainJobs()
	}
}

// asyncRootCompatible reports whether a completed subtree node of nodeDepth
// may be appended for the run starting at pendStart: every leaf before the
// run must already be represented by nodes at least that deep. That both
// keeps the buffer's deepest-first node order (which the depth-driven
// collapse pairing depends on) and makes the run leaf-aligned for its node.
// counts are only meaningful once the layer has collapsed — a reused layer
// slot carries stale counts until then — so an uncollapsed layer is only
// compatible while nothing precedes the run at all.
func (h *Hasher) asyncRootCompatible(layer *treeLayer, pendStart, nodeDepth int) bool {
	before := h.chunks(pendStart - h.binaryRegionStart(layer))
	if !layer.collapsed {
		return before == 0
	}
	accounted := 0
	for d := 0; d <= layer.maxDepth; d++ {
		if d < nodeDepth && layer.counts[d] != 0 {
			return false
		}
		accounted += int(layer.counts[d])
	}
	return before == accounted
}

// flushPendingAsync reduces the layer's deferred run in cap-sized background
// jobs and leaves any sub-cap remainder pending for the next round, so every
// job matches the pre-sized input buffers exactly. A binary layer gets one
// completed subtree node per job, recorded at depth log2(elements-per-cap) —
// the layer's leaves are element roots, so the intra-element levels do not
// count. A progressive layer gets one root per element instead: progressive
// group boundaries are not aligned to run boundaries, so completed subtrees
// cannot span them. Reports whether at least one job was emitted; if not (a binary run
// whose node would not be compatible with what precedes it), the caller
// reduces synchronously.
func (h *Hasher) flushPendingAsync(st *asyncShared, layer *treeLayer) bool {
	elem := layer.pendElemChunks
	batchElems := lazyFlushChunks / elem
	nodeDepth := 0
	for c := batchElems; c > 1; c >>= 1 {
		nodeDepth++
	}
	emitted := false
	for layer.pendCount >= batchElems {
		start := layer.pendStart
		// A progressive layer gets element roots; a subtree node would be
		// taken for a leaf by its close.
		if layer.progressive {
			h.enqueueRun(st, start, lazyFlushChunks, batchElems)
			layer.pendStart = start + batchElems*h.chunk
		} else {
			if !h.asyncRootCompatible(layer, start, nodeDepth) {
				break
			}
			h.enqueueRun(st, start, lazyFlushChunks, 1)
			if !layer.collapsed {
				layer.collapsed = true
				layer.counts = [maxTreeDepth]uint32{}
				layer.maxDepth = 0
			}
			layer.counts[nodeDepth]++
			if nodeDepth > layer.maxDepth {
				layer.maxDepth = nodeDepth
			}
			layer.pendStart = start + h.chunk
		}
		layer.pendCount -= batchElems
		emitted = true
	}
	return emitted
}

// precollapseProgressiveRun replaces cap-aligned spans of a progressive
// layer's trailing depth-0 run with cap-depth nodes reduced in the
// background, so groups wider than one job buffer are later consumed from a
// handful of nodes instead of one oversized reduction. Progressive callers
// may only use this from level 8 up: every group in the active region is
// then a multiple of the cap, so cap-aligned nodes never straddle a group
// boundary. Binary layers (raw packed lists and vectors) have no group
// boundaries and use it at any size. Reports whether it left a job out: the
// caller must then leave the region untouched for the round, because the
// node holes are only stable while nothing consumes or compacts around
// them. Runs the walk reduced itself leave their nodes in place, and
// nothing to wait for.
func (h *Hasher) precollapseCapRun(st *asyncShared, layer *treeLayer) bool {
	// Account chunks appended since the last state sync. A layer that never
	// collapsed carries stale counts from a previous scope in its reused
	// slot, so its state is rebuilt from the buffer instead.
	if layer.collapsed {
		h.syncCollapseState(layer)
	} else {
		layer.counts = [maxTreeDepth]uint32{}
		layer.maxDepth = 0
		if chunks := h.chunks(len(h.buf) - h.binaryRegionStart(layer)); chunks > 0 {
			layer.counts[0] = uint32(chunks)
		}
	}

	// Everything deeper than the run must itself be a cap-depth node: that
	// guarantees the run starts cap-aligned, and it keeps the buffer's
	// deepest-first node order intact when the new nodes are recorded at
	// cap depth (nodes at depths in between would sit left of the new ones
	// positionally but be consumed after them).
	for d := 1; d <= layer.maxDepth; d++ {
		if d != asyncCapDepth && layer.counts[d] != 0 {
			return false
		}
	}
	emitted := false
	runStart := h.binaryRegionStart(layer) + int(layer.counts[asyncCapDepth])*h.chunk
	for layer.counts[0] >= lazyFlushChunks {
		h.enqueueRun(st, runStart, lazyFlushChunks, 1)
		layer.counts[0] -= lazyFlushChunks
		layer.counts[asyncCapDepth]++
		if asyncCapDepth > layer.maxDepth {
			layer.maxDepth = asyncCapDepth
		}
		layer.collapsed = true
		runStart += h.chunk
		emitted = true
	}
	return emitted && h.jobCount > 0
}
