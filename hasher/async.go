// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"math/bits"
	"sync/atomic"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// Async hashing offloads the reduction of long lists and vectors to
// background goroutines while the main goroutine keeps walking the value and
// appending chunks. It is disabled by default and enabled process-wide via
// EnableAsyncHashing.
//
// The unit of background work is a piece of a scope that is reduced a piece
// at a time (see absorb): a power of two of its chunks, which reduce to one
// node of its tree, together with the queued subtrees those chunks wait for.
// The chunks are copied into an input buffer from a bounded free list, the
// set of queued subtrees changes hands as it is, and the walk goes on with an
// empty set. A goroutine hashes the set, fills the chunks with its roots and
// reduces them level by level with wide hash calls. Nothing of the job lies
// in the buffer of the hasher: its node goes to the node stack of the scope
// when the job is drained, in the order the pieces were taken, and a job is
// drained before anything needs the nodes of its scope.
//
// All per-job state lives in a fixed FIFO ring of slots owned by the hasher,
// so steady-state hashing allocates nothing: slots and their done channels
// are reused, and input buffers and sets cycle through the free list. A slot
// is occupied from enqueue until drain. The walking goroutine reduces a piece
// itself when no job can take it; the node of such a piece waits behind the
// jobs taken before it, so the walk never waits for a runner.
const (
	// asyncMinChunks is the least hashing, in chunks of a piece and of the
	// subtrees it waits for, worth handing to a background reduction; less
	// is reduced inline.
	asyncMinChunks = 8192

	// asyncTargetChunks is the hashing, in chunks, a scope accumulates
	// before a piece of it goes to a job.
	asyncTargetChunks = 32768

	// asyncPiece is the largest number of chunks of a scope one job reduces
	// to a node. Must be a power of 2.
	asyncPiece = 32768

	// asyncBufSize is the size job input buffers are made with at least. A
	// piece of asyncPiece chunks of sszutils.DefaultChunkSize bytes fits it,
	// so the buffers of that chunk size are interchangeable.
	asyncBufSize = asyncPiece * sszutils.DefaultChunkSize
)

// asyncShared is the process-wide async hashing state. sem bounds concurrent
// reductions: a runner holds a slot while it reduces a job. admit bounds the
// jobs handed to runners and not yet reduced, running or waiting, to twice
// the worker count, so a runner that finishes a job finds the next one
// waiting; a walk that finds it full reduces its piece itself instead of
// waiting for a runner (see enqueue). bufs is a token free list with twice
// the worker count of tokens, so job input memory is strictly bounded.
type asyncShared struct {
	sem   chan struct{}
	admit chan struct{}
	bufs  chan asyncSpare
}

// asyncSpare is a token of the free list: a job input buffer and a set of
// queues, each nil before it is first materialized. A hasher that hands its
// set to a job goes on with the one of the token it drew, so the sets
// circulate with the buffers and a hasher new to async hashing takes over
// grown ones.
type asyncSpare struct {
	buf []byte
	set *queueSet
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
// workers buffers. workers <= 0 disables async hashing.
//
// Roots are unaffected: async and synchronous hashing produce identical
// results. Peak memory usage grows by up to a few megabytes per hasher
// because closed subtrees accumulate into a job's worth before reduction.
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
// jobs. in holds the chunks of the piece; after the done token arrived its
// first chunk is the node of the piece.
type asyncJob struct {
	st    *asyncShared
	fn    HashFn
	zero  *zeroTable
	chunk int // chunk size of the hasher the job belongs to
	in    []byte
	done  chan struct{}
	// depth is the depth of the node of the piece above the leaves of its
	// scope.
	depth uint8
	// set holds the queued subtrees the chunks of the piece wait for, nil
	// when they wait for none, and holes the chunks that do, by their offset
	// in in. The runner hashes the set and fills the holes before it reduces
	// the piece.
	set   *queueSet
	holes []hole
	// tokened records whether the job holds a free-list token, which spare
	// is: it goes back to the free list when the job is drained, with the
	// set emptied.
	tokened bool
	spare   asyncSpare
	// node keeps the node of the piece from the moment the input buffer is
	// given back until the scope has it.
	node []byte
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

// pendingNode is a piece of a scope whose node the scope has not been given
// yet: the piece of a job, or one the walking goroutine reduced while jobs of
// earlier pieces were outstanding, whose node is kept at offset off of the
// pending nodes of the hasher.
type pendingNode struct {
	depth uint8
	job   bool
	off   int
}

// asyncHandoff passes fully-prepared job slots to the persistent runner
// goroutines. It is never closed — reconfiguration just adjusts how many
// runners exist and how many may work at once, so senders never race a
// shutdown.
var asyncHandoff = make(chan *asyncJob, 64)

// enqueue hands the piece of p chunks at buf[off:], of the scope of the
// given number, to a runner goroutine, and reports whether it did. The
// chunks are copied into a job buffer. When holes of the buffer lie in the
// piece and nowhere else, the set of queued subtrees goes with them and the
// hasher goes on with the set of the token it drew; holes elsewhere have
// everything queued hashed here first. The caller treats the chunks as
// reduced: their node reaches the scope when the job is drained.
//
// The walk never waits for a runner. With every admission taken, a full ring
// or no job buffer free, and for a piece that is not a job's worth of
// hashing, it reports false and the caller reduces the piece itself.
func (h *Hasher) enqueue(st *asyncShared, si, off, p int) bool {
	c := h.chunk
	end := off + p*c
	// The jobs that are done give their tokens back.
	h.reapJobs()

	withSet := len(h.holes) > 0
	if withSet {
		if x := &h.holes[len(h.holes)-1]; h.holes[0].off < off || x.off+int(x.n)*c > end {
			h.flush()
			withSet = false
		}
	}
	work := p
	if withSet {
		work += h.chunks(h.set.size)
	}
	if work < asyncMinChunks || (h.jobCount > 0 && h.jobCount == len(h.jobRing)) {
		return false
	}
	select {
	case st.admit <- struct{}{}:
	default:
		return false
	}

	// Nothing below hashes or drains, so the admission and the token always
	// reach a runner.
	need := p * c
	var spare asyncSpare
	tokened := true
	select {
	case spare = <-st.bufs:
	default:
		if h.jobCount > 0 {
			// The tokens sit in jobs of this hasher that are still running.
			<-st.admit
			return false
		}
		// Every token is held by other hashers: a buffer of its own.
		tokened = false
	}
	if cap(spare.buf) < need {
		spare.buf = make([]byte, max(asyncBufSize, need))
	}

	slot := h.claimJobSlot(st, si)
	h.pend[len(h.pend)-1].depth = uint8(bits.TrailingZeros(uint(p)))
	slot.st = st
	slot.fn = h.hash
	slot.zero = h.zero
	slot.chunk = c
	slot.depth = uint8(bits.TrailingZeros(uint(p)))
	slot.tokened = tokened
	slot.in = spare.buf[:need]
	copy(slot.in, h.buf[off:end])
	slot.set = nil
	slot.holes = slot.holes[:0]
	if withSet {
		for _, x := range h.holes {
			slot.holes = append(slot.holes, hole{off: x.off - off, ref: x.ref, n: x.n})
		}
		h.holes = h.holes[:0]
		slot.set = h.set
		if h.set = spare.set; h.set == nil {
			h.set = &queueSet{}
		}
		spare.set = slot.set
	}
	slot.spare = spare

	ensureAsyncRunner(st)
	select {
	case asyncHandoff <- slot:
	default:
		// No room in the handoff queue: the walk does the runner's part.
		reduceAsyncJob(slot, &h.red)
		<-st.admit
		slot.done <- struct{}{}
	}

	return true
}

// deliver gives the scope of the given number the node of a piece the
// walking goroutine reduced. With pieces outstanding the node waits behind
// them, so the scope gets its nodes in the order of its pieces.
func (h *Hasher) deliver(si int, depth uint8, node []byte) {
	h.reapJobs()
	if h.pendHead == len(h.pend) {
		h.pushNode(si, depth, node)
		return
	}
	h.pend = append(h.pend, pendingNode{depth: depth, off: len(h.pendNodes)})
	h.pendNodes = append(h.pendNodes, node[:h.chunk]...)
}

// asyncJobRunner is a persistent worker goroutine: it reduces handed-off
// jobs, releases the worker slot, and signals completion. The node stays at
// the front of the input buffer for the drain to consume. Jobs are
// self-contained, so which runner picks which slot does not matter.
func asyncJobRunner() {
	// span is the hasher this runner walks spans of parallel walks into, and
	// red what it reduces jobs with.
	var (
		span *Hasher
		red  reducer
	)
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
			reduceAsyncJob(slot, &red)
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
func reduceAsyncJob(slot *asyncJob, red *reducer) {
	defer func() {
		if r := recover(); r != nil {
			slot.panicked = r
		}
	}()
	chunk := slot.chunk
	if slot.set != nil {
		if err := slot.set.reduce(slot.fn, slot.zero, red, chunk); err != nil {
			slot.err = err
			return
		}
		slot.set.fill(slot.in, slot.holes, chunk)
	}
	slot.err = red.piece(slot.fn, slot.zero, slot.in, chunk)
}

// claimJobSlot returns the next free ring slot, for a piece of the scope of
// the given number; a slot is only asked for while the ring has room. The
// ring is allocated with the hasher's first job, so a hasher that never
// hashes in the background carries none. It is sized to the tokens of st,
// twice the worker count, and only (re)sized while empty, so slot pointers
// held by running jobs stay valid.
func (h *Hasher) claimJobSlot(st *asyncShared, si int) *asyncJob {
	if h.jobCount == 0 && len(h.jobRing) < cap(st.bufs) {
		h.jobRing = make([]asyncJob, cap(st.bufs))
		h.jobHead = 0
	}
	slot := &h.jobRing[(h.jobHead+h.jobCount)%len(h.jobRing)]
	h.jobCount++
	h.jobScope = si
	h.pend = append(h.pend, pendingNode{job: true})
	if slot.done == nil {
		slot.done = make(chan struct{}, 1)
	}
	return slot
}

// finishOldestJob waits for the ring's oldest job and releases its slot: the
// free-list token it holds is restored, with the set emptied. With push set
// the node of the piece goes to its scope, a hash error the job recorded
// becomes that of the hasher, and a panic of its hash function is raised
// again.
func (h *Hasher) finishOldestJob(push bool) {
	slot := &h.jobRing[h.jobHead]
	<-slot.done
	panicked, jobErr := slot.panicked, slot.err
	slot.panicked, slot.err = nil, nil
	// The node is kept in the slot: the buffer it lies in goes back to the
	// free list, where another hasher may draw it.
	if push && panicked == nil {
		slot.node = append(slot.node[:0], slot.in[:slot.chunk]...)
	}
	if slot.tokened {
		spare := slot.spare
		spare.buf = spare.buf[:0]
		if spare.set != nil {
			spare.set.reset()
		}
		slot.st.bufs <- spare
	}
	slot.st, slot.fn, slot.zero, slot.in, slot.set = nil, nil, nil, nil, nil
	slot.spare = asyncSpare{}
	slot.tokened = false
	h.jobHead = (h.jobHead + 1) % len(h.jobRing)
	h.jobCount--
	if !push {
		return
	}
	// The slot is released first: a panic below must not leave the ring
	// half-updated.
	h.fail(jobErr)
	if panicked != nil {
		panic(panicked)
	}
	h.pushNode(h.jobScope, slot.depth, slot.node)
}

// drainOldest gives the scope the node of its oldest outstanding piece,
// after waiting for the job that reduces it; without push the node is
// dropped.
func (h *Hasher) drainOldest(push bool) {
	p := h.pend[h.pendHead]
	h.pendHead++
	switch {
	case p.job:
		h.finishOldestJob(push)
	case push:
		h.pushNode(h.jobScope, p.depth, h.pendNodes[p.off:p.off+h.chunk])
	}
	if h.pendHead == len(h.pend) {
		h.pend = h.pend[:0]
		h.pendHead = 0
		h.pendNodes = h.pendNodes[:0]
	}
}

// drainOldestJob waits for the oldest outstanding piece and gives its node
// to the scope.
func (h *Hasher) drainOldestJob() {
	h.drainOldest(true)
}

// reapJobs gives the scope the nodes of its oldest pieces for as long as
// none of them has to be waited for.
func (h *Hasher) reapJobs() {
	for h.pendHead < len(h.pend) && (!h.pend[h.pendHead].job || len(h.jobRing[h.jobHead].done) > 0) {
		h.drainOldest(true)
	}
}

// drainJobs waits for all outstanding reductions and gives their nodes to
// the scope. Must run before anything reads the nodes of that scope, and
// before another scope pushes nodes of its own.
func (h *Hasher) drainJobs() {
	for h.pendHead < len(h.pend) {
		h.drainOldest(true)
	}
}

// discardJobs awaits outstanding reductions and drops their results, and
// with them the panic of a job whose hash function failed. This is for
// abandoning a computation (Reset): the scope the jobs were destined for no
// longer exists.
func (h *Hasher) discardJobs() {
	for h.pendHead < len(h.pend) {
		h.drainOldest(false)
	}
}
