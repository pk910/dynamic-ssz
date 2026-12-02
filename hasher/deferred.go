// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"encoding/binary"
	"slices"
)

// smallFlushCount is the number of deferred roots in a synchronous batch.
const smallFlushCount = 256

// A deferred batch owns the ready hash pairs of independent roots, in walk
// order. Each root has one destination chunk and one or two pairs ready for
// the backend. The walk settles the batch before reading or moving a hole,
// or transfers it whole to the job that owns the region containing it.
type deferred struct {
	pairs []byte
	roots []pendingRoot
	end   int // end of the last destination chunk, zero for an empty batch
}

type rootStep uint8

const (
	finishRoot   rootStep = iota // one digest is the final root
	joinChildren                 // two digests form one more pair
	extendList                   // one digest needs a zero sibling or a length
)

type pendingRoot struct {
	off          int      // destination in the walker's buffer
	num          uint64   // list length to mix in
	next         rootStep // what to do with the digests of the ready pairs
	level, depth uint8    // next zero sibling and target depth of a list
}

func (d *deferred) reset() {
	d.pairs = d.pairs[:0]
	d.roots = d.roots[:0]
	d.end = 0
}

// reserve appends space for the next root's pairs. Small walks grow on
// demand. Longer walks reserve room for at least one pair per root in
// a synchronous batch.
func (d *deferred) reserve(width int) []byte {
	n := len(d.pairs)
	if n+width > cap(d.pairs) {
		count := len(d.roots)
		if count >= 16 && count < smallFlushCount {
			d.pairs = slices.Grow(d.pairs, max(width, smallFlushCount*64-n))
			d.roots = slices.Grow(d.roots, smallFlushCount-count)
		} else {
			d.pairs = slices.Grow(d.pairs, width)
		}
	}
	d.pairs = d.pairs[:n+width]
	return d.pairs[n:]
}

func (h *Hasher) deferSmall(b []byte) {
	root := pendingRoot{off: len(h.buf)}
	width := 64
	if len(b) > 64 {
		width = 128
		root.next = joinChildren
	}
	input := h.queued.reserve(width)
	n := copy(input, b)
	clear(input[n:])
	h.buf = append(h.buf, zeroBytes[:32]...)
	h.queueRoot(root)
}

func (h *Hasher) deferClimb(indx int, level, depth uint8, num uint64) {
	root := pendingRoot{off: indx, next: extendList, level: level, depth: depth, num: num}
	h.buf = h.buf[:indx+32]
	pair := h.queued.reserve(64)
	copy(pair[:32], h.buf[indx:])
	root.putSibling(pair[32:], h.zero)
	h.queueRoot(root)
}

// putSibling completes a list's next input pair and records the step to take
// after hashing it. The length is always the last sibling.
func (r *pendingRoot) putSibling(dst []byte, zero *zeroTable) {
	if r.level < r.depth {
		copy(dst, zero.hashes[r.level][:])
		r.level++
		return
	}
	binary.LittleEndian.PutUint64(dst, r.num)
	clear(dst[8:32])
	r.next = finishRoot
}

func (h *Hasher) queueRoot(root pendingRoot) {
	d := &h.queued
	d.roots = append(d.roots, root)
	d.end = root.off + 32
	// At exactly one async run, leave the batch for the next Collapse hint.
	if len(d.roots) >= smallFlushCount && (len(d.roots) > lazyFlushChunks || h.asyncShared() == nil) {
		h.flushQueued()
	}
}

func (h *Hasher) flushQueued() {
	if h.queued.end == 0 {
		return
	}
	err := h.queued.reduce(h.hash, h.zero, h.buf, 0)
	h.queued.reset()
	if err != nil && h.hashErr == nil {
		h.hashErr = err
	}
}

// reduce sends all ready pairs to the backend once per round. The digests
// occupy the front half of pairs. Consume them from the back and build the
// next round at the far end of the same array: each consumed digest frees
// one original 64-byte pair, enough for its next step. Compact the
// unfinished roots in the same order.
func (d *deferred) reduce(fn HashFn, zero *zeroTable, buf []byte, base int) error {
	pairs, roots := d.pairs, d.roots
	for len(roots) > 0 {
		sums := pairs[:len(pairs)/2]
		if err := fn(sums, pairs); err != nil {
			return err
		}
		nextPair, nextRoot := len(pairs), len(roots)
		for i := len(roots) - 1; i >= 0; i-- {
			r := &roots[i]
			if r.next == finishRoot {
				off := r.off - base
				copy(buf[off:off+32], sums[len(sums)-32:])
				sums = sums[:len(sums)-32]
				continue
			}
			nextPair -= 64
			pair := pairs[nextPair : nextPair+64]
			if r.next == joinChildren {
				copy(pair, sums[len(sums)-64:])
				sums = sums[:len(sums)-64]
				r.next = finishRoot
			} else {
				copy(pair[:32], sums[len(sums)-32:])
				sums = sums[:len(sums)-32]
				r.putSibling(pair[32:], zero)
			}
			nextRoot--
			if nextRoot != i {
				roots[nextRoot] = *r
			}
		}
		pairs = pairs[nextPair:]
		roots = roots[nextRoot:]
	}
	return nil
}
