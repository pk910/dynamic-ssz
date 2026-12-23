// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"testing"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// A scope takes as its next node one that completes the subtree its leaves
// end in, and a progressive one no more than its group has left.
func TestScopeRoomAndTake(t *testing.T) {
	binary := scope{}
	if got := binary.room(0); got != ^uint64(0) {
		t.Fatalf("empty binary scope: room %d", got)
	}
	binary.take(8)
	binary.take(8)
	binary.take(8)
	if binary.taken != 768 || binary.room(0) != 256 || binary.room(4) != 16 {
		t.Fatalf("binary scope of 768 leaves: taken %d, room %d and %d", binary.taken, binary.room(0), binary.room(4))
	}

	progressive := scope{progressive: true}
	if got := progressive.room(0); got != 1 {
		t.Fatalf("empty progressive scope: room %d", got)
	}
	progressive.take(0)
	if progressive.takenGroups != 1 || progressive.taken != 0 || progressive.room(0) != 4 {
		t.Fatalf("after the first group: group %d, taken %d, room %d", progressive.takenGroups, progressive.taken, progressive.room(0))
	}
	progressive.take(1)
	if progressive.takenGroups != 1 || progressive.room(0) != 2 || progressive.room(1) != 1 {
		t.Fatalf("half of the second group: group %d, room %d and %d", progressive.takenGroups, progressive.room(0), progressive.room(1))
	}
	progressive.take(1)
	if progressive.takenGroups != 2 || progressive.taken != 0 || progressive.room(2) != 4 {
		t.Fatalf("after the second group: group %d, taken %d, room %d", progressive.takenGroups, progressive.taken, progressive.room(2))
	}

	// Past the groups a leaf count can number, the tree of the group alone
	// bounds a node.
	last := scope{progressive: true, takenGroups: 32, taken: 1 << 20}
	if got := last.room(0); got != 1<<20 {
		t.Fatalf("group 32: room %d", got)
	}
	last.take(20)
	if last.takenGroups != 32 || last.taken != 1<<21 {
		t.Fatalf("group 32: group %d, taken %d", last.takenGroups, last.taken)
	}
}

// A scope that is reduced a piece at a time and took nothing closes on the
// root of an empty tree of its shape.
func TestFinishEmptyScope(t *testing.T) {
	for _, progressive := range []bool{false, true} {
		root := func(streamed bool) [32]byte {
			hh := NewHasher()
			outer := hh.StartTree(sszutils.TreeTypeNone)
			hh.PutUint64(1)
			shape := sszutils.TreeTypeBinary
			if progressive {
				shape = sszutils.TreeTypeProgressive
			}
			idx := hh.StartTree(shape)
			if streamed {
				hh.absorb(hh.top, false)
				if !hh.scopes[hh.top].streamed {
					t.Fatal("the scope is not reduced a piece at a time")
				}
			}
			if progressive {
				hh.MerkleizeProgressiveWithMixin(idx, 0)
			} else {
				hh.MerkleizeWithMixin(idx, 0, 1<<20)
			}
			hh.Merkleize(outer)
			res, err := hh.HashRoot()
			if err != nil {
				t.Fatalf("progressive %v: %v", progressive, err)
			}
			if len(hh.nodes) != 0 {
				t.Fatalf("progressive %v: %d bytes of nodes left", progressive, len(hh.nodes))
			}
			return res
		}

		var one, empty [32]byte
		one[0] = 1
		if !progressive {
			empty = refMerkleize(refSHA256, nil, 1<<20)
		}
		want := refSHA256(one, refMixin(refSHA256, empty, 0))
		if got := root(false); got != want {
			t.Fatalf("progressive %v: root %x, want %x", progressive, got, want)
		}
		if got := root(true); got != want {
			t.Fatalf("progressive %v: root %x of the scope in pieces, want %x", progressive, got, want)
		}
	}
}
