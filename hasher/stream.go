// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import "math/bits"

const (
	// minPiece is the smallest number of chunks of a scope that are reduced
	// to a node before the scope closes. Must be a power of 2.
	// 256 chunks = 128 pairs in the first hash call, good cgo amortization.
	minPiece = 256

	// maxPiece is the largest number of chunks the walking goroutine reduces
	// to a node in one go, level by level. Must be a power of 2. A piece of
	// this size and the hashes of its first level fit the second-level cache
	// of a core.
	maxPiece = 4096

	// syncPiece is the number of chunks a scope gathers before the walking
	// goroutine reduces them to a node, without async hashing. Must be a
	// power of 2. A piece ends in hash calls of a few pairs, down to one, so
	// the larger the pieces the fewer pairs are hashed in narrow calls,
	// which a hash function that works on several pairs at a time needs
	// filled.
	syncPiece = 32768
)

// room returns the largest node the scope takes next, in leaves shifted down
// by depth: one that fills the tree up to its next complete subtree, and for
// a progressive scope at most what its group has left.
func (s *scope) room(depth uint) uint64 {
	room := ^uint64(0)
	if s.progressive && s.takenGroups < 32 {
		room = (uint64(1)<<(2*uint(s.takenGroups)) - s.taken) >> depth
	}
	if count := s.taken >> depth; count != 0 {
		room = min(room, count&-count)
	}

	return room
}

// take records that the next leaves of the scope, as many as a node of the
// given depth stands for, are taken by a piece.
func (s *scope) take(depth uint8) {
	s.taken += uint64(1) << depth
	if s.progressive && s.takenGroups < 32 && s.taken == uint64(1)<<(2*uint(s.takenGroups)) {
		s.takenGroups++
		s.taken = 0
	}
}

// stream makes the scope of the given number one that is reduced a piece at
// a time: its nodes go to the end of the node stack. Pieces of another scope
// that are still being reduced in the background are awaited first, since
// their nodes go below.
func (h *Hasher) stream(si int) {
	if h.scopeAt(si).streamed {
		return
	}
	h.drainJobs()
	s := h.scopeAt(si)
	s.streamed = true
	s.nodes = len(h.nodes)
	s.count, s.groups = 0, 0
	s.taken, s.takenGroups = 0, 0
}

// pushNode gives the scope of the given number the node of its next
// 1<<depth leaves. It is hashed with the node of the same depth before it,
// and so on upwards, so the scope never holds two nodes of one depth. The
// node that fills the group of a progressive scope is the root of that
// group, and the next one begins.
func (h *Hasher) pushNode(si int, depth uint8, node []byte) {
	s := h.scopeAt(si)
	c := h.chunk
	h.nodes = append(h.nodes, node[:c]...)
	add := uint64(1) << depth
	for bit := add; s.count&bit != 0; bit <<= 1 {
		top := len(h.nodes) - 2*c
		h.fail(h.hash(h.nodes[top:top+c], h.nodes[top:top+2*c]))
		h.nodes = h.nodes[:top+c]
	}
	s.count += add
	if s.progressive && s.groups < 32 && s.count == uint64(1)<<(2*uint(s.groups)) {
		s.groups++
		s.count = 0
	}
}

// absorb reduces the chunks the scope of the given number holds in the
// buffer to nodes, a piece at a time, and moves what is left down to the
// start of the scope. A piece is a power of two of chunks that continues the
// tree of the scope where its nodes end. The walking goroutine reduces pieces
// of syncPiece chunks, or what the scope has room for up to its next
// complete subtree; with async hashing a piece of minPiece up to asyncPiece
// chunks goes to a job, with the queued subtrees its chunks wait for, and
// the walking goroutine reduces up to maxPiece chunks of one no job takes.
//
// closing is set when the scope closes: nothing is held back for a larger
// piece then, and a piece is minPiece chunks or more, or a whole group of a
// progressive scope.
func (h *Hasher) absorb(si int, closing bool) {
	if si >= 0 {
		h.resolveRun(si)
	}
	c := h.chunk
	s := h.scopeAt(si)
	avail := uint64(h.chunks(len(h.buf) - s.idx))
	st := h.asyncShared()
	if st != nil && !closing && h.hold(s, avail) {
		return
	}
	h.stream(si)

	// Before the scope closes a piece is as large as the scope takes one,
	// or completes what the scope has room for.
	limit, least := uint64(syncPiece), uint64(syncPiece)
	if st != nil {
		limit, least = asyncPiece, minPiece
	}
	if closing {
		least = minPiece
	}
	off := s.idx
	for avail > 0 {
		room := s.room(0)
		p := uint64(1) << (bits.Len64(min(avail, room, limit)) - 1)
		if p < least && p != room {
			break
		}
		if st == nil || !h.enqueue(st, si, off, int(p)) {
			if st != nil {
				p = min(p, maxPiece)
			}
			h.settle(off)
			h.fail(h.red.piece(h.hash, h.zero, h.buf[off:off+int(p)*c], c))
			h.deliver(si, uint8(bits.TrailingZeros64(p)), h.buf[off:off+c])
		}
		s.take(uint8(bits.TrailingZeros64(p)))
		off += int(p) * c
		avail -= p
	}
	if off != s.idx {
		n := copy(h.buf[s.idx:], h.buf[off:])
		h.buf = h.buf[:s.idx+n]
	}
}

// hold reports whether the avail chunks of a scope are left to accumulate
// for a job: until the chunks and the queued subtrees they wait for are a
// job's worth of hashing, and are a number of chunks one node stands for.
// Chunks the scope cannot take as one node any more are reduced now.
func (h *Hasher) hold(s *scope, avail uint64) bool {
	if avail >= min(s.room(0), asyncPiece) {
		return false
	}

	return uint64(h.chunks(h.set.size))+avail < asyncTargetChunks || avail&(avail-1) != 0
}

// absorbNodes gives the scope of the given number the nodes of its next
// leaves, each one chunk of nodes and 1<<depth leaves. Nodes that continue
// the tree of the scope as one subtree are reduced to its node first.
func (h *Hasher) absorbNodes(si int, nodes []byte, depth uint) {
	c := h.chunk
	h.stream(si)
	s := h.scopeAt(si)
	for avail := uint64(len(nodes) / c); avail > 0; {
		p := uint64(1) << (bits.Len64(min(avail, s.room(depth), maxPiece)) - 1)
		n := int(p) * c
		h.fail(h.red.piece(h.hash, h.zero, nodes[:n], c))
		at := uint8(depth) + uint8(bits.TrailingZeros64(p))
		h.pushNode(si, at, nodes)
		s.take(at)
		nodes = nodes[n:]
		avail -= p
	}
}

// finish reduces the scope of the given number, which began at indx, to the
// one node of everything it took, and ends its being reduced a piece at a
// time: the node replaces the chunks the scope still has in the buffer. It
// returns the level of the node above the leaves. The node of a progressive
// scope is its root, at level 0, and so is the node of a scope that took
// nothing: a zero chunk.
func (h *Hasher) finish(si, indx int) uint8 {
	h.stream(si)
	h.absorb(si, true)
	h.drainJobs()

	c := h.chunk
	s := h.scopeAt(si)
	node := h.pair[:c]
	level, have := uint8(0), false

	// What no piece took is less than minPiece chunks, at the end of the
	// tree: it is reduced to its node, and that is hashed with the nodes of
	// the pieces from the lowest one up, climbing to the depth of each
	// through the zero subtree roots.
	if rest := h.chunks(len(h.buf) - indx); rest > 0 {
		h.settle(indx)
		level, have = h.inPlace(indx, rest), true
		copy(node, h.buf[indx:])
	}
	top := len(h.nodes)
	for count := s.count; count != 0; count &= count - 1 {
		depth := uint8(bits.TrailingZeros64(count))
		top -= c
		if !have {
			copy(node, h.nodes[top:top+c])
			level, have = depth, true
			continue
		}
		level = h.climbPair(level, depth)
		copy(h.pair[c:], node)
		copy(node, h.nodes[top:top+c])
		h.fail(h.hash(node, h.pair))
		level++
	}
	h.nodes = h.nodes[:top]

	if s.progressive {
		// The node is the root of the group being filled, once it is taken
		// up to the depth of that group. The roots of the groups are folded
		// from the last one to the first, beginning with a zero chunk.
		if have {
			h.climbPair(level, uint8(2*s.groups))
			h.nodes = append(h.nodes, node...)
			s.groups++
		}
		copy(h.pair[c:], h.zero.hashes[:c])
		for g := s.groups - 1; g >= 0; g-- {
			copy(node, h.nodes[s.nodes+g*c:])
			h.fail(h.hash(node, h.pair))
			copy(h.pair[c:], node)
		}
		level, have = 0, s.groups > 0
	}
	if !have {
		copy(node, h.zero.hashes[:c])
	}

	h.nodes = h.nodes[:s.nodes]
	s.streamed = false
	h.buf = append(h.buf[:indx], node...)

	return level
}

// climbPair hashes the node in the first chunk of the pair scratch with the
// zero subtree roots from level up to depth, and returns the level it is at
// then.
func (h *Hasher) climbPair(level, depth uint8) uint8 {
	c := h.chunk
	for ; level < depth; level++ {
		copy(h.pair[c:], h.zero.at(int(level)))
		h.fail(h.hash(h.pair[:c], h.pair))
	}

	return level
}
