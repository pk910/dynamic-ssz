package harness

import (
	"sync"
	"testing"
)

// A fuzzing engine may call a fuzz function once per input rather than once per
// process, so the seeds are built on first use and kept.
var (
	decodeSeeds = sync.OnceValue(func() [][]byte { return DecodeSeeds(2) })
	valueSeeds  = sync.OnceValue(func() [][]byte { return ValueSeeds(2) })
	walkerSeeds = sync.OnceValue(func() [][]byte { return WalkerSeeds(16) })
)

// FuzzDecode feeds a type selector and an SSZ encoding to every decoder.
func FuzzDecode(f *testing.F) {
	for _, seed := range decodeSeeds() {
		f.Add(seed)
	}

	f.Fuzz(func(_ *testing.T, data []byte) {
		Decode(data)
	})
}

// FuzzValue fills a value of the selected type from the input and runs it
// through every encoder and hasher.
func FuzzValue(f *testing.F) {
	for _, seed := range valueSeeds() {
		f.Add(seed)
	}

	f.Fuzz(func(_ *testing.T, data []byte) {
		Value(data)
	})
}

// FuzzWalker builds a sequence of hash walker calls from the input and compares
// the tree the hasher and the tree builder make of it.
func FuzzWalker(f *testing.F) {
	for _, seed := range walkerSeeds() {
		f.Add(seed)
	}

	f.Fuzz(func(_ *testing.T, data []byte) {
		Walker(data)
	})
}
