// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"crypto/sha256"
	"errors"
	"math/rand"
	"testing"
)

// A queue is found again by its level and width while the set holds it, is
// listed as active once per round, and keeps its number over a reset.
func TestQueueSetQueue(t *testing.T) {
	var s queueSet

	q, id := s.queue(0, 2)
	q.n++
	again, sameID := s.queue(0, 2)
	if again != q || sameID != id {
		t.Fatalf("second lookup: queue %d, want %d", sameID, id)
	}
	if len(s.active[0]) != 1 || s.levels != 1 {
		t.Fatalf("active %v, levels %d, want one queue on one level", s.active[0], s.levels)
	}

	high, highID := s.queue(3, 5)
	high.n++
	if highID == id || s.levels != 4 {
		t.Fatalf("queue %d on level 3, levels %d", highID, s.levels)
	}
	if got := s.level(highID<<refShift | 7); got != 3 {
		t.Fatalf("level of a reference: %d, want 3", got)
	}
	if high.level != 3 || high.width != 5 {
		t.Fatalf("queue of level %d and width %d, want 3 and 5", high.level, high.width)
	}

	q, _ = s.queue(0, 2)
	q.in = append(q.in, 1, 2, 3)
	s.size = 3
	s.reset()
	if s.levels != 0 || s.size != 0 || len(s.active[0]) != 0 || len(s.active[3]) != 0 {
		t.Fatalf("after reset: levels %d, size %d", s.levels, s.size)
	}
	q, sameID = s.queue(0, 2)
	if sameID != id || q.n != 0 || len(q.in) != 0 || cap(q.in) == 0 {
		t.Fatalf("after reset: queue %d with %d entries, %d bytes of %d", sameID, q.n, len(q.in), cap(q.in))
	}
	if len(s.active[0]) != 1 || s.levels != 1 {
		t.Fatalf("after reset: active %v, levels %d", s.active[0], s.levels)
	}
}

// A set that names as many queues as a reference can hold forgets them at
// its reset, so the next walk names its own.
func TestQueueSetResetAtQueueLimit(t *testing.T) {
	var s queueSet
	for level := 0; len(s.queues) < maxQueues; level++ {
		for width := 1; width <= queueMax && len(s.queues) < maxQueues; width++ {
			q, _ := s.queue(level, width)
			q.n++
		}
	}
	s.reset()
	if len(s.queues) != 0 {
		t.Fatalf("%d queues after the reset of a full set", len(s.queues))
	}
	for key, id := range s.lookup {
		if id != 0 {
			t.Fatalf("lookup %d names queue %d after the reset of a full set", key, id)
		}
	}
	q, id := s.queue(2, 9)
	if id != 0 || q.level != 2 || q.width != 9 || q.n != 0 {
		t.Fatalf("first queue of the emptied set: %d, level %d, width %d, %d entries", id, q.level, q.width, q.n)
	}
}

// The queues of a set are hashed from the lowest level up, each after the
// roots it waits for are written into its holes.
func TestQueueSetReduce(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var a, b, c, d, e, x, mix [32]byte
	for _, chunk := range []*[32]byte{&a, &b, &c, &d, &e, &x, &mix} {
		rng.Read(chunk[:])
	}
	var zero [32]byte
	zero1 := refSHA256(zero, zero)

	var s queueSet
	pairs, pairsID := s.queue(0, 2)
	pairs.in = append(pairs.in, a[:]...)
	pairs.in = append(pairs.in, b[:]...)
	pairs.in = append(pairs.in, c[:]...)
	pairs.in = append(pairs.in, d[:]...)
	pairs.n = 2

	climbs, climbsID := s.queue(0, 1)
	climbs.in = append(climbs.in, x[:]...)
	climbs.steps = append(climbs.steps, climb{from: 0, to: 2, mixed: true})
	climbs.mix = append(climbs.mix, mix[:]...)
	climbs.n = 1

	// Three chunks: the roots of the two pairs, and a value. The fourth chunk
	// is the zero chunk an odd width is followed by.
	above, aboveID := s.queue(1, 3)
	above.in = append(above.in, make([]byte, 64)...)
	above.in = append(above.in, e[:]...)
	above.in = append(above.in, zero[:]...)
	s.waits[1] = append(s.waits[1], wait{hole: hole{off: 0, ref: pairsID << refShift, n: 2}, queue: aboveID})
	above.n = 1

	// A climb of the root of that, one level higher again.
	top, topID := s.queue(2, 1)
	top.in = append(top.in, zero[:]...)
	s.waits[2] = append(s.waits[2], wait{hole: hole{off: 0, ref: aboveID << refShift, n: 1}, queue: topID})
	top.steps = append(top.steps, climb{from: 2, to: 2, mixed: true})
	top.mix = append(top.mix, mix[:]...)
	top.n = 1

	var r reducer
	if err := s.reduce(NativeHashWrapper(sha256.New()), SHA256.zero(), &r, 32); err != nil {
		t.Fatalf("reduce: %v", err)
	}

	wantAbove := refSHA256(refSHA256(refSHA256(a, b), refSHA256(c, d)), refSHA256(e, zero))
	wantClimb := refSHA256(refSHA256(refSHA256(x, zero), zero1), mix)
	wantTop := refSHA256(wantAbove, mix)

	dst := make([]byte, 4*32)
	s.fill(dst, []hole{
		{off: 0, ref: aboveID << refShift, n: 1},
		{off: 32, ref: climbsID << refShift, n: 1},
		{off: 64, ref: topID << refShift, n: 1},
		{off: 96, ref: pairsID<<refShift | 1, n: 1},
	}, 32)
	for i, want := range [][32]byte{wantAbove, wantClimb, wantTop, refSHA256(c, d)} {
		if got := [32]byte(dst[i*32:]); got != want {
			t.Fatalf("root %d: got %x, want %x", i, got, want)
		}
	}
}

// A failure of the hash function ends the reduction of a set with it, in a
// queue of subtrees as in a queue of climbs.
func TestQueueSetReduceError(t *testing.T) {
	refused := errors.New("refused")
	for _, width := range []int{1, 2} {
		var s queueSet
		q, _ := s.queue(0, width)
		q.in = append(q.in, make([]byte, width*32)...)
		q.steps = append(q.steps, climb{from: 0, to: 1})
		q.mix = append(q.mix, make([]byte, 32)...)
		q.n = 1

		var r reducer
		hashed := 0
		err := s.reduce(countingHash(&hashed, 1, refused), SHA256.zero(), &r, 32)
		if !errors.Is(err, refused) {
			t.Fatalf("width %d: got %v, want the refusal", width, err)
		}
	}
}

// The queues of a set take their memory from its slabs in pieces: a queue
// that outgrows its piece moves to a larger one with what it holds, and the
// piece it leaves is the next one another queue is given.
func TestQueueSetRoom(t *testing.T) {
	var s queueSet
	var first, second []byte
	var firstSeg, secondSeg uint64

	s.room(&first, &firstSeg, 10)
	if cap(first) != segMin || len(first) != 0 || len(s.slabs) != 1 {
		t.Fatalf("first piece of %d bytes in %d slabs", cap(first), len(s.slabs))
	}
	first = append(first, 1, 2, 3)
	s.room(&first, &firstSeg, segMin-3)
	if cap(first) != segMin {
		t.Fatalf("a piece with room grew to %d bytes", cap(first))
	}
	left := firstSeg
	s.room(&first, &firstSeg, segMin)
	if cap(first) != 2*segMin || len(first) != 3 || first[2] != 3 || firstSeg == left {
		t.Fatalf("grown piece of %d bytes holding %v", cap(first), first)
	}

	// The piece left behind is given out again.
	s.room(&second, &secondSeg, 1)
	if secondSeg != left || len(second) != 0 || cap(second) != segMin {
		t.Fatalf("second queue got piece %d of %d bytes, want the one left, %d", secondSeg, cap(second), left)
	}
	second = second[:1]
	second[0] = 9
	s.room(&second, &secondSeg, 3*segMin)
	if cap(second) != 4*segMin || second[0] != 9 {
		t.Fatalf("piece of %d bytes holding %v, want room for three times the least", cap(second), second)
	}
	// The piece of the least size is free again: it is given out before the
	// slab is cut for another one.
	used := s.used
	var third, fourth []byte
	var thirdSeg, fourthSeg uint64
	s.room(&third, &thirdSeg, 1)
	if thirdSeg != left || s.used != used {
		t.Fatalf("piece %d given out with %d bytes of the slab used, want %d and %d bytes", thirdSeg, s.used, left, used)
	}
	s.room(&fourth, &fourthSeg, 1)
	if fourthSeg == left || s.used != used+segMin {
		t.Fatalf("piece %d given out with %d bytes of the slab used", fourthSeg, s.used)
	}

	// A piece larger than a slab gets its own, and pieces that a slab has
	// no room for open the next one.
	slabs := len(s.slabs)
	var big []byte
	var bigSeg uint64
	s.room(&big, &bigSeg, 4*slabMax)
	if len(s.slabs) != slabs+1 || cap(big) != 4*slabMax {
		t.Fatalf("%d slabs after a piece of %d bytes", len(s.slabs), cap(big))
	}
	first = append(first[:0], 7)
	for range 2 * slabMin / segMin {
		var piece []byte
		var seg uint64
		s.room(&piece, &seg, segMin)
		piece = piece[:1]
		piece[0] = 1
		if &piece[0] == &first[0] || &piece[0] == &second[0] {
			t.Fatal("a piece in use was given out again")
		}
	}
	if len(s.slabs) < slabs+2 {
		t.Fatalf("%d slabs after more pieces than one holds", len(s.slabs))
	}
	if first[0] != 7 || second[0] != 9 {
		t.Fatalf("pieces in use hold %d and %d", first[0], second[0])
	}
}
