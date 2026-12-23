// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"bytes"
	"encoding/binary"
	"math/bits"

	"github.com/pk910/dynamic-ssz/sszutils"
)

const (
	// reuseMin is the number of subtrees from which a reduction looks for
	// equal pairs among them. Below it the sample costs more than a level of
	// hashing can give back.
	reuseMin = 32

	// reuseSample is the number of subtrees a reduction compares with the one
	// before them to decide whether equal pairs are worth looking for, and
	// reuseSamplePairs the pairs it compares of each.
	reuseSample      = 16
	reuseSamplePairs = 4

	// memoSize is the number of pairs of a level that are remembered at a
	// time. A pair that falls onto the place of another one replaces it.
	// Must be a power of 2.
	memoSize = 1024

	// memoMul and the ones behind it spread the bytes of a pair over the
	// places of the memo.
	memoMul  = 0x9E3779B97F4A7C15
	memoMulB = 0xC2B2AE3D27D4EB4F
	memoMulC = 0x165667B19E3779F9
	memoMulD = 0x27D4EB2F165667C5

	// memoCold is the number of pairs at one place of the subtrees that the
	// memo does not hold, one after the other, from which that place is no
	// longer looked up: a field that never repeats, as a key, costs no
	// search then.
	memoCold = 16

	// reuseShare is the share of the sampled pairs, one in so many, that has
	// to equal the pair before it for a reduction to hash equal pairs once.
	// Comparing and gathering the pairs of a level costs about an eighth of
	// hashing them.
	reuseShare = 4
)

// reducer reduces subtrees of one shape that lie behind each other to their
// roots, one hash call per level for all of them. Pairs of chunks that equal
// a pair seen before on their level are hashed once: the records of a list
// repeat most of their fields, and so most of the nodes above them.
//
// It holds the scratch memory of that, so a goroutine that reduces keeps one.
type reducer struct {
	// ids and next name, for every pair of a level, the hashed pair its hash
	// is the one of.
	ids, next []int32
	// work takes the pairs of every second level, which are gathered from
	// the hashes of the level below.
	work []byte
	// memo finds a pair seen before on the level being reduced, by a hash of
	// its content: the hashed pair it became, plus one, or 0 for none. from
	// is where the two nodes of that pair are named, on the levels above the
	// chunks.
	memo, from [memoSize]int32
	// cold counts, for every place of a subtree, the pairs in a row the memo
	// did not hold (see memoCold).
	cold [queueMax / 2]uint8
}

// entries reduces n subtrees of width chunks each to their roots, which it
// leaves as the first n chunks of in. A subtree of an odd width is followed
// by one zero chunk in in, so the subtrees are apart by an even number of
// chunks; in holds nothing else. An odd number of nodes on a level above is
// completed with the zero subtree root of that level, so a subtree costs the
// hashes its chunks need and none for padding to a power of two.
func (r *reducer) entries(fn HashFn, zero *zeroTable, in []byte, n, width, chunk int) error {
	if n >= reuseMin && repeats(in, n, width, chunk) {
		return r.reuse(fn, zero, in, n, width, chunk)
	}

	return reduceLevels(fn, zero, in, n, width, chunk)
}

// reduceLevels is entries without the search for equal pairs.
func reduceLevels(fn HashFn, zero *zeroTable, in []byte, n, width, chunk int) error {
	for level, nodes := 0, width; nodes > 1; level++ {
		stride := nodes + nodes&1
		if level > 0 && nodes&1 == 1 {
			// The nodes of a subtree lie packed behind those of the one
			// before it: they are moved apart, last subtree first, and each
			// is completed with the zero subtree root.
			pad := zero.at(level)
			for e := n - 1; e >= 0; e-- {
				at := e * stride * chunk
				copy(in[at:at+nodes*chunk], in[e*nodes*chunk:])
				copy(in[at+nodes*chunk:at+stride*chunk], pad)
			}
		}
		total := n * stride * chunk
		if err := fn(in[:total/2], in[:total]); err != nil {
			return err
		}
		nodes = stride / 2
	}

	return nil
}

// piece reduces the chunks of in, a power of two of them, to their one node,
// which it leaves as the first chunk of in. Runs of equal pairs, as the zero
// chunks of a sparse list are, are hashed once per level.
func (r *reducer) piece(fn HashFn, zero *zeroTable, in []byte, chunk int) error {
	plain := false
	for count := len(in) / chunk; count > 1; count /= 2 {
		pairs := count / 2
		// A level without equal pairs has none above it: the hashes of
		// different pairs differ.
		if !plain && pairs >= reuseMin && repeats(in, pairs, 2, chunk) {
			if err := r.reuse(fn, zero, in[:count*chunk], pairs, 2, chunk); err != nil {
				return err
			}

			continue
		}
		plain = true
		if err := fn(in[:pairs*chunk], in[:count*chunk]); err != nil {
			return err
		}
	}

	return nil
}

// repeats reports whether enough of the n subtrees of width chunks in in
// repeat pairs of the subtree before them for reuse to cost less than hashing
// every pair. It compares a sample of them.
func repeats(in []byte, n, width, chunk int) bool {
	per := (width + width&1) / 2
	size := 2 * chunk
	step := max(per/reuseSamplePairs, 1)
	hits, seen := 0, 0
	for k := 0; k < reuseSample; k++ {
		e := 1 + k*(n-1)/reuseSample
		for p := 0; p < per; p += step {
			at := (e*per + p) * size
			pair, prev := in[at:at+size], in[at-per*size:at-per*size+size]
			if equalPair(pair, prev) {
				hits++
			}
			seen++
		}
	}

	return hits*reuseShare >= seen
}

// equalPair reports whether two pairs of chunks of the same size hold the same
// bytes. Pairs of sszutils.DefaultChunkSize chunks are compared word by word,
// which takes no call.
func equalPair(a, b []byte) bool {
	if binary.LittleEndian.Uint64(a) != binary.LittleEndian.Uint64(b) {
		return false
	}
	if len(a) != 2*sszutils.DefaultChunkSize {
		return bytes.Equal(a, b)
	}
	x, y := (*[2 * sszutils.DefaultChunkSize]byte)(a), (*[2 * sszutils.DefaultChunkSize]byte)(b)
	diff := uint64(0)
	for i := 8; i < len(x); i += 8 {
		diff |= binary.LittleEndian.Uint64(x[i:]) ^ binary.LittleEndian.Uint64(y[i:])
	}

	return diff == 0
}

// pairKey mixes bytes of both chunks of a pair into a number whose high bits
// place the pair in the memo: the first and the last eight bytes of each,
// where numbers and hashes differ.
func pairKey(pair []byte, chunk int) uint64 {
	return binary.LittleEndian.Uint64(pair)*memoMul +
		binary.LittleEndian.Uint64(pair[chunk-8:])*memoMulB +
		binary.LittleEndian.Uint64(pair[chunk:])*memoMulC +
		binary.LittleEndian.Uint64(pair[2*chunk-8:])*memoMulD
}

// memoShift returns the shift that leaves of a key the bits to place one of
// the given number of pairs in the memo, and empties the places they can
// fall onto. Every place of a subtree is looked up again.
func (r *reducer) memoShift(pairs int) uint {
	places := bits.Len(uint(min(pairs, memoSize) - 1))
	clear(r.memo[:1<<places])
	r.cold = [queueMax / 2]uint8{}

	return uint(64 - places)
}

// reuse is entries for subtrees that repeat pairs. On the level of the chunks
// a pair is compared, by its bytes, with the pair at the same place of the
// subtree before it and then with the pair the memo holds for its content.
// On the levels above, a pair is the two hashes it is made of, and
// those are compared by the pairs they came from, which is two integers. Only
// pairs not found are moved together and hashed, and the roots are copied out
// to every subtree once, at the end.
func (r *reducer) reuse(fn HashFn, zero *zeroTable, in []byte, n, width, chunk int) error {
	per := (width + width&1) / 2
	size := 2 * chunk
	total := n * per
	if cap(r.ids) < total {
		r.ids = make([]int32, total)
		r.next = make([]int32, total)
	}
	ids, next := r.ids[:total], r.next[:total]

	// The chunks: every pair that is found neither way moves up behind the
	// pairs hashed so far.
	shift := r.memoShift(total)
	hashed := 0
	for e := range n {
		for p := range per {
			j := e*per + p
			pair := in[j*size : (j+1)*size]
			if e > 0 {
				if k := int(ids[j-per]); equalPair(pair, in[k*size:(k+1)*size]) {
					ids[j] = int32(k)
					continue
				}
			}
			var place *int32
			if r.cold[p] < memoCold {
				place = &r.memo[pairKey(pair, chunk)>>shift&(memoSize-1)]
				if k := int(*place) - 1; k >= 0 && equalPair(pair, in[k*size:(k+1)*size]) {
					ids[j] = int32(k)
					r.cold[p] = 0
					continue
				}
				r.cold[p]++
			}
			if hashed != j {
				to := in[hashed*size : (hashed+1)*size]
				copyChunk(to, pair, chunk)
				copyChunk(to[chunk:], pair[chunk:], chunk)
			}
			ids[j] = int32(hashed)
			hashed++
			if place != nil {
				*place = int32(hashed)
			}
		}
	}
	if err := fn(in[:hashed*chunk], in[:hashed*size]); err != nil {
		return err
	}

	// The levels above: the hashes of a level lie packed in one buffer, and
	// the pairs made of them are gathered into the other one.
	src, dst := in, r.work
	if need := n * (per + 1) * chunk; per > 1 && cap(dst) < need {
		dst = make([]byte, need)
		r.work = dst
	}
	dst = dst[:cap(dst)]
	for level, nodes := 1, per; nodes > 1; level++ {
		whole := nodes / 2
		pairs := whole + nodes&1
		pad := zero.at(level)
		out := next[:n*pairs]
		shift = r.memoShift(n * whole)
		count := 0
		var before, last []int32
		for e := range n {
			row := ids[e*nodes : (e+1)*nodes]
			res := out[e*pairs : (e+1)*pairs]
			for p := range whole {
				left, right := row[2*p], row[2*p+1]
				if e > 0 && before[2*p] == left && before[2*p+1] == right {
					res[p] = last[p]
					continue
				}
				place := -1
				if r.cold[p] < memoCold {
					key := (uint64(uint32(left))<<32 | uint64(uint32(right))) * memoMul
					place = int(key >> shift & (memoSize - 1))
					if k := r.memo[place]; k != 0 {
						if at := int(r.from[place]); ids[at] == left && ids[at+1] == right {
							res[p] = k - 1
							r.cold[p] = 0
							continue
						}
					}
					r.cold[p]++
				}
				pair := dst[count*size : (count+1)*size]
				copyChunk(pair, src[int(left)*chunk:], chunk)
				copyChunk(pair[chunk:], src[int(right)*chunk:], chunk)
				res[p] = int32(count)
				count++
				if place >= 0 {
					r.memo[place], r.from[place] = int32(count), int32(e*nodes+2*p)
				}
			}
			// A subtree with an odd number of nodes ends on a pair of one
			// node and the zero subtree root, which every subtree has there:
			// it is compared with the one of the subtree before.
			if whole < pairs {
				left := row[nodes-1]
				if e > 0 && before[nodes-1] == left {
					res[whole] = last[whole]
				} else {
					pair := dst[count*size : (count+1)*size]
					copyChunk(pair, src[int(left)*chunk:], chunk)
					copyChunk(pair[chunk:], pad, chunk)
					res[whole] = int32(count)
					count++
				}
			}
			before, last = row, res
		}
		if err := fn(dst[:count*chunk], dst[:count*size]); err != nil {
			return err
		}
		src, dst = dst, src
		ids, next = out, ids
		nodes = pairs
	}

	// The root of a subtree is a hash at or before the place it goes to
	// when the hashes lie in in, so the roots are set from the last one down.
	if &src[0] == &in[0] {
		for e := n - 1; e > 0; e-- {
			if k := int(ids[e]); k != e {
				copyChunk(in[e*chunk:], in[k*chunk:], chunk)
			}
		}

		return nil
	}
	for e := range n {
		copyChunk(in[e*chunk:], src[int(ids[e])*chunk:], chunk)
	}

	return nil
}

// climb is one entry of a queue of climbs: a node at depth from that is
// hashed with the zero subtree roots up to depth to and then, when mixed is
// set, with a chunk of its own, as the length of a list is mixed into its
// root.
type climb struct {
	from, to uint8
	mixed    bool
}

// climbs makes the climbs of the n nodes that are the chunks of nodes, each
// with the chunk of mix at its place, and leaves the results where the nodes
// were. Every round hashes one step of all climbs that have one left, in one
// call.
func (r *reducer) climbs(fn HashFn, zero *zeroTable, nodes, mix []byte, steps []climb, chunk int) error {
	n := len(steps)
	size := 2 * chunk
	if cap(r.ids) < n {
		r.ids = make([]int32, n)
		r.next = make([]int32, n)
	}
	if cap(r.work) < n*size {
		r.work = make([]byte, n*size)
	}
	left := r.ids[:n]
	for i := range left {
		left[i] = int32(i)
	}
	pairs := r.work[:n*size]

	for round := 0; len(left) > 0; round++ {
		for k, i := range left {
			at := int(i) * chunk
			pair := pairs[k*size : (k+1)*size]
			copy(pair[:chunk], nodes[at:at+chunk])
			if level := int(steps[i].from) + round; level < int(steps[i].to) {
				copy(pair[chunk:], zero.at(level))
			} else {
				copy(pair[chunk:], mix[at:at+chunk])
			}
		}
		count := len(left)
		if err := fn(pairs[:count*chunk], pairs[:count*size]); err != nil {
			return err
		}
		kept := 0
		for k, i := range left {
			at := int(i) * chunk
			copy(nodes[at:at+chunk], pairs[k*chunk:(k+1)*chunk])
			if level := int(steps[i].from) + round + 1; level < int(steps[i].to) || (level == int(steps[i].to) && steps[i].mixed) {
				left[kept] = i
				kept++
			}
		}
		left = left[:kept]
	}

	return nil
}
