// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"encoding/binary"
	"math/bits"
)

const (
	// queueMax is the largest number of chunks a subtree may have to be
	// queued. A larger one is reduced where it is, a piece at a time.
	queueMax = 256

	// queueWidths is the number of queues a dependency level can have: one
	// per number of chunks, and the one of the climbs for a single chunk.
	queueWidths = queueMax + 1

	// maxLevel is the highest dependency level of a queue. An entry that
	// would lie above it is queued after everything queued is hashed, which
	// leaves it without anything to depend on.
	maxLevel = 255

	// refShift is the number of bits of a reference that count the entries
	// of a queue; the bits above name the queue. maxQueues is the number of
	// queues the bits above can name.
	refShift  = 20
	refMask   = 1<<refShift - 1
	maxQueues = 1 << (32 - refShift)

	// setCap is the number of bytes queued at which everything queued is
	// hashed, whatever else would have asked for it. It bounds the memory of
	// a walk that never does, and with it the entries of one queue to fewer
	// than a reference counts: an entry is at least a chunk, and a chunk at
	// least sszutils.DefaultChunkSize bytes.
	setCap = 4 << 20

	// segMin is the smallest piece of memory a queue is given for its
	// entries, in bytes, and segShift its binary logarithm. A queue that
	// outgrows its piece moves to one of twice the size. slabMin is the size
	// of the first slabs the pieces of a set are cut from; a later slab is
	// half as large as all before it together, up to slabMax.
	segShift = 8
	segMin   = 1 << segShift
	slabMin  = 64 << 10
	slabMax  = 1 << 20

	// lookupLevels is the number of dependency levels a set can name queues
	// of before its lookup grows.
	lookupLevels = 8

	// segClasses is the number of sizes a piece can have.
	segClasses = 64 - segShift
)

// hole is a run of chunks that are not hashed yet: each takes the root of an
// entry of a queue, the first one of the entry ref names and the others of
// the entries behind it in the same queue.
type hole struct {
	off int    // byte offset of the first chunk, in the buffer the hole lies in
	ref uint32 // the queue, shifted by refShift, and the entry in it
	n   uint32 // number of chunks
}

// wait is a hole in an entry of a queue: a run of chunks of the queue with
// the given number that take roots of a queue of a lower level.
type wait struct {
	hole
	queue uint32
}

// queue holds the subtrees of one shape that wait to be hashed together.
// Every subtree a walk closes while a scope is still open around it is moved
// here from the buffer of the hasher, where a hole of one chunk is left for
// its root. A subtree may hold holes of its own, for the subtrees closed
// inside it: its queue then lies a dependency level above theirs, and is
// hashed after them.
type queue struct {
	level uint8  // the dependency level
	width uint16 // chunks of an entry, 1 for a queue of climbs
	n     int    // number of entries

	// in holds the entries: of width chunks each and one zero chunk more for
	// an odd width, or the one node of a climb. When the queue is hashed it
	// holds the roots, one chunk each, from its start. mix holds, for a
	// queue of climbs, the chunk mixed in after each climb. Both are pieces
	// of the memory of the set, named by inSeg and mixSeg (see segment).
	in     []byte
	mix    []byte
	inSeg  uint64
	mixSeg uint64

	// steps says, for a queue of climbs, how far each node climbs.
	steps []climb
}

// queueSet is everything a walk has queued: the queues of every dependency
// level and shape. It is self-contained memory, so the set of a walk can be
// hashed on another goroutine while the walk goes on with an empty one.
type queueSet struct {
	queues []queue
	// lookup finds the queue of a level and width, at level*queueWidths plus
	// the width: its index in queues plus one, or 0 for none.
	lookup []uint16
	// active lists, per level, the queues that hold entries, and waits the
	// holes in their entries. levels is the number of levels with any.
	active [][]uint16
	waits  [][]wait
	levels int
	// size is the number of bytes of all entries.
	size int

	// slabs is the memory the entries lie in: the queues are given pieces of
	// it, of a power of two of bytes each. used is the number of bytes given
	// out of the last slab, total the size of all slabs, and free names, per size, the first piece a
	// queue gave back by offset and slab, plus one: a piece given back holds
	// the name of the next one of its size in its first bytes.
	slabs [][]byte
	used  int
	total int
	free  [segClasses]uint64
}

// room makes buf, a piece of the memory of the set that seg names, hold n
// more bytes: a piece too small is replaced by one of twice its size or
// more, which takes its content. The queues of a walk grow at the same time,
// so a piece one of them leaves is the next piece of another.
func (s *queueSet) room(buf *[]byte, seg *uint64, n int) {
	have := *buf
	if cap(have)-len(have) >= n {
		return
	}
	size := max(segMin, 2*cap(have))
	for size < len(have)+n {
		size *= 2
	}
	class := bits.TrailingZeros(uint(size)) - segShift

	var next []byte
	var name uint64
	if name = s.free[class]; name != 0 {
		next = s.piece(name, size)
		s.free[class] = binary.LittleEndian.Uint64(next[:8])
	} else {
		if last := len(s.slabs) - 1; last < 0 || len(s.slabs[last])-s.used < size {
			slab := max(size, min(max(slabMin, s.total/2), slabMax))
			s.slabs = append(s.slabs, make([]byte, slab))
			s.used = 0
			s.total += slab
		}
		name = uint64(len(s.slabs)-1)<<40 | uint64(s.used) + 1
		next = s.piece(name, size)
		s.used += size
	}
	next = next[:copy(next[:len(have)], have)]

	if old := cap(have); old != 0 {
		// The piece left behind is the first free one of its size.
		class = bits.TrailingZeros(uint(old)) - segShift
		binary.LittleEndian.PutUint64(have[:8], s.free[class])
		s.free[class] = *seg
	}
	*buf, *seg = next, name
}

// piece returns the piece of size bytes with the given name.
func (s *queueSet) piece(name uint64, size int) []byte {
	name--
	off := int(name & (1<<40 - 1))

	return s.slabs[name>>40][off : off+size : off+size]
}

// queue returns the queue of entries of width chunks at the given dependency
// level, and its number. The caller adds an entry to it.
func (s *queueSet) queue(level, width int) (*queue, uint32) {
	key := level*queueWidths + width
	if key >= len(s.lookup) {
		// The first levels are named at once: most values nest no deeper.
		grown := make([]uint16, max(level+1, lookupLevels)*queueWidths)
		copy(grown, s.lookup)
		s.lookup = grown
	}
	id := int(s.lookup[key])
	if id == 0 {
		// The queues are cut off rather than freed when the set is cleared
		// of them, so a new one takes over the memory of an old one.
		if len(s.queues) < cap(s.queues) {
			s.queues = s.queues[:len(s.queues)+1]
		} else {
			if s.queues == nil {
				s.queues = make([]queue, 0, 32)
			}
			s.queues = append(s.queues, queue{})
		}
		id = len(s.queues)
		s.lookup[key] = uint16(id)
		q := &s.queues[id-1]
		q.level, q.width = uint8(level), uint16(width)
	}
	q := &s.queues[id-1]
	if q.n == 0 {
		for len(s.active) <= level {
			s.active = append(s.active, make([]uint16, 0, 8))
			s.waits = append(s.waits, make([]wait, 0, 64))
		}
		s.active[level] = append(s.active[level], uint16(id-1))
		s.levels = max(s.levels, level+1)
	}

	return q, uint32(id - 1)
}

// level returns the dependency level of the queue a reference names.
func (s *queueSet) level(ref uint32) int {
	return int(s.queues[ref>>refShift].level)
}

// reduce hashes everything queued, level by level: the holes of the queues
// of a level are filled with the roots of the queues below it, and their
// entries reduced to their roots. A failure of the hash function ends it.
func (s *queueSet) reduce(fn HashFn, zero *zeroTable, r *reducer, chunk int) error {
	for level := 0; level < s.levels; level++ {
		for i := range s.waits[level] {
			x := &s.waits[level][i]
			from := int(x.ref&refMask) * chunk
			n := int(x.n) * chunk
			copy(s.queues[x.queue].in[x.off:x.off+n], s.queues[x.ref>>refShift].in[from:from+n])
		}
		for _, id := range s.active[level] {
			q := &s.queues[id]
			var err error
			if q.width == 1 {
				err = r.climbs(fn, zero, q.in, q.mix, q.steps, chunk)
			} else {
				err = r.entries(fn, zero, q.in, q.n, int(q.width), chunk)
			}
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// fill writes the roots the holes wait for into dst. The queues they name
// are hashed.
func (s *queueSet) fill(dst []byte, holes []hole, chunk int) {
	for i := range holes {
		x := &holes[i]
		from := int(x.ref&refMask) * chunk
		n := int(x.n) * chunk
		copy(dst[x.off:x.off+n], s.queues[x.ref>>refShift].in[from:from+n])
	}
}

// reset empties the queues. Their memory is kept, and so are the queues
// themselves while there is room to name more.
func (s *queueSet) reset() {
	for level := range s.active {
		for _, id := range s.active[level] {
			q := &s.queues[id]
			q.n = 0
			q.in = q.in[:0]
			q.steps = q.steps[:0]
			q.mix = q.mix[:0]
		}
		s.active[level] = s.active[level][:0]
		s.waits[level] = s.waits[level][:0]
	}
	s.levels = 0
	s.size = 0
	if len(s.queues) >= maxQueues {
		s.queues = s.queues[:0]
		clear(s.lookup)
	}
}
