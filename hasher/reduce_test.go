// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand"
	"testing"
)

// countingHash returns the SHA256 compression with the number of pairs it
// hashed counted in pairs. It fails the call numbered failAt, counted from 1.
func countingHash(pairs *int, failAt int, err error) HashFn {
	native := NativeHashWrapper(sha256.New())
	calls := 0
	return func(dst, src []byte) error {
		calls++
		if calls == failAt {
			return err
		}
		*pairs += len(src) / 64
		return native(dst, src)
	}
}

// entryChunks fills the subtrees a reduction is given: n of width chunks.
// The modes are subtrees that share nothing (0), that are all the same (1),
// that differ in their first chunk alone (2), that are the same in turns of
// two (3) and that are all zero (4).
func entryChunks(rng *rand.Rand, n, width, mode int) [][][32]byte {
	entries := make([][][32]byte, n)
	for e := range entries {
		entries[e] = make([][32]byte, width)
		for c := range entries[e] {
			switch {
			case mode == 0, mode == 2 && c == 0, mode != 4 && e == 0, mode == 3 && e == 1:
				rng.Read(entries[e][c][:])
			case mode == 3:
				entries[e][c] = entries[e-2][c]
			case mode != 4:
				entries[e][c] = entries[e-1][c]
			}
		}
	}
	return entries
}

// entryBuffer lays subtrees out as a reduction takes them: behind each
// other, each followed by a zero chunk when its width is odd.
func entryBuffer(entries [][][32]byte) []byte {
	var in []byte
	for _, entry := range entries {
		for _, chunk := range entry {
			in = append(in, chunk[:]...)
		}
		if len(entry)&1 == 1 {
			in = append(in, make([]byte, 32)...)
		}
	}
	return in
}

// Subtrees of every width reduce to the roots of their chunks, whether they
// repeat pairs of each other or not, and a pair that repeats is hashed once.
func TestReducerEntries(t *testing.T) {
	zero := SHA256.zero()
	for _, width := range []int{2, 3, 4, 5, 6, 7, 8, 9, 13, 16, 17, 31, 32, 33, 100, 255, 256} {
		for _, n := range []int{1, 2, 31, 32, 33, 100} {
			for mode := 0; mode <= 4; mode++ {
				name := fmt.Sprintf("width=%d/n=%d/mode=%d", width, n, mode)
				rng := rand.New(rand.NewSource(int64(width*1000 + n*10 + mode)))
				entries := entryChunks(rng, n, width, mode)
				in := entryBuffer(entries)

				var r reducer
				hashed := 0
				if err := r.entries(countingHash(&hashed, 0, nil), zero, in, n, width, 32); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				for e, entry := range entries {
					want := refMerkleize(refSHA256, entry, uint64(width))
					if got := [32]byte(in[e*32:]); got != want {
						t.Fatalf("%s: root %d is %x, want %x", name, e, got, want)
					}
				}

				// Hashing every pair takes as many as the tree of a subtree
				// has nodes above its chunks, without those of zero subtrees.
				plain := 0
				for nodes := width; nodes > 1; nodes = (nodes + 1) / 2 {
					plain += (nodes + 1) / 2
				}
				switch {
				case n < reuseMin || mode == 0:
					if hashed != n*plain {
						t.Errorf("%s: hashed %d pairs, want %d", name, hashed, n*plain)
					}
				case mode == 1 || mode == 4:
					// Zero subtrees repeat pairs within themselves too.
					if hashed > plain || (mode == 1 && hashed != plain) {
						t.Errorf("%s: hashed %d pairs of subtrees that are all the same, want %d", name, hashed, plain)
					}
				default:
					if hashed > n*plain {
						t.Errorf("%s: hashed %d pairs, more than the %d there are", name, hashed, n*plain)
					}
					if mode == 2 && width > 4 && hashed >= n*plain {
						t.Errorf("%s: hashed all %d pairs of subtrees that repeat most of theirs", name, hashed)
					}
				}
			}
		}
	}
}

// A piece reduces to the node of its chunks, and runs of equal chunks in it
// are hashed once per level.
func TestReducerPiece(t *testing.T) {
	zero := SHA256.zero()
	for _, chunks := range []int{1, 2, 4, 64, 256, 1024, 4096} {
		for mode := 0; mode <= 3; mode++ {
			name := fmt.Sprintf("chunks=%d/mode=%d", chunks, mode)
			rng := rand.New(rand.NewSource(int64(chunks*10 + mode)))
			leaves := make([][32]byte, chunks)
			for i := range leaves {
				switch mode {
				case 0:
					rng.Read(leaves[i][:])
				case 1:
					// all zero
				case 2:
					// values behind a run of zero chunks
					if i >= chunks/2 {
						rng.Read(leaves[i][:])
					}
				case 3:
					leaves[i][0] = byte(i / 64)
				}
			}
			in := make([]byte, 0, chunks*32)
			for i := range leaves {
				in = append(in, leaves[i][:]...)
			}

			var r reducer
			hashed := 0
			if err := r.piece(countingHash(&hashed, 0, nil), zero, in, 32); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got, want := [32]byte(in), refMerkleize(refSHA256, leaves, uint64(chunks)); got != want {
				t.Fatalf("%s: node %x, want %x", name, got, want)
			}
			if mode == 1 && chunks >= 2*reuseMin && hashed > chunks/2 {
				t.Errorf("%s: hashed %d pairs of %d zero chunks", name, hashed, chunks)
			}
			if mode == 0 && hashed != chunks-1 {
				t.Errorf("%s: hashed %d pairs, want %d", name, hashed, chunks-1)
			}
		}
	}
}

// Nodes climb to their depths through the zero subtree roots and take their
// chunk mixed in, whatever each of them has to do.
func TestReducerClimbs(t *testing.T) {
	zero := SHA256.zero()
	rng := rand.New(rand.NewSource(11))
	for _, n := range []int{1, 2, 7, 300} {
		nodes := make([]byte, n*32)
		mix := make([]byte, n*32)
		rng.Read(nodes)
		rng.Read(mix)
		steps := make([]climb, n)
		want := make([][32]byte, n)
		for i := range steps {
			from := uint8(rng.Intn(10))
			steps[i] = climb{from: from, to: from + uint8(rng.Intn(12)), mixed: rng.Intn(3) != 0}
			if n == 7 {
				// uniform climbs, as the lists of one type make them
				steps[i] = climb{from: 2, to: 9, mixed: true}
			}
			if steps[i].from == steps[i].to {
				steps[i].mixed = true
			}
			node := [32]byte(nodes[i*32:])
			for level := int(steps[i].from); level < int(steps[i].to); level++ {
				node = refSHA256(node, [32]byte(zero.at(level)))
			}
			if steps[i].mixed {
				node = refSHA256(node, [32]byte(mix[i*32:]))
			}
			want[i] = node
		}

		var r reducer
		hashed := 0
		if err := r.climbs(countingHash(&hashed, 0, nil), zero, nodes, mix, steps, 32); err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		for i := range want {
			if got := [32]byte(nodes[i*32:]); got != want[i] {
				t.Fatalf("n=%d: climb %d ends at %x, want %x", n, i, got, want[i])
			}
		}
	}
}

// A hash function that fails ends a reduction at the call it fails, whichever
// call that is.
func TestReducerHashError(t *testing.T) {
	errBackend := errors.New("hash backend unavailable")
	zero := SHA256.zero()
	rng := rand.New(rand.NewSource(5))

	for mode := 0; mode <= 1; mode++ {
		for failAt := 1; ; failAt++ {
			var r reducer
			hashed := 0
			in := entryBuffer(entryChunks(rng, 40, 7, mode))
			err := r.entries(countingHash(&hashed, failAt, errBackend), zero, in, 40, 7, 32)
			if err == nil {
				if failAt < 3 {
					t.Fatalf("mode %d: the reduction made %d hash calls, want one per level", mode, failAt-1)
				}
				break
			}
			if !errors.Is(err, errBackend) {
				t.Fatalf("mode %d: call %d failed with %v, want %v", mode, failAt, err, errBackend)
			}
		}

		for failAt := 1; ; failAt++ {
			var r reducer
			hashed := 0
			in := make([]byte, 256*32)
			if mode == 0 {
				rng.Read(in)
			}
			err := r.piece(countingHash(&hashed, failAt, errBackend), zero, in, 32)
			if err == nil {
				if failAt != 9 {
					t.Fatalf("mode %d: the piece made %d hash calls, want 8", mode, failAt-1)
				}
				break
			}
			if !errors.Is(err, errBackend) {
				t.Fatalf("mode %d: call %d failed with %v, want %v", mode, failAt, err, errBackend)
			}
		}
	}

	var r reducer
	hashed := 0
	steps := []climb{{from: 0, to: 2, mixed: true}}
	if err := r.climbs(countingHash(&hashed, 2, errBackend), zero, make([]byte, 32), make([]byte, 32), steps, 32); !errors.Is(err, errBackend) {
		t.Fatalf("climbs failed with %v, want %v", err, errBackend)
	}
}
