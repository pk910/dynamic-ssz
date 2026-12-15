package hasher

import (
	"os"
	"strconv"
	"testing"

	"github.com/pk910/hashtree-bindings"
)

// TestAsyncMatchesSyncProdScale is the small-threshold failing case of
// TestAsyncMatchesSync scaled to the production thresholds (cap 32768 vs 16:
// factor 2048).
func TestAsyncMatchesSyncProdScale(t *testing.T) {
	if raceEnabled && incrementalBatchSize > 64 {
		t.Skip("production thresholds under the race detector: hours")
	}
	if os.Getenv("PRODSCALE") == "" {
		t.Skip("PRODSCALE not set")
	}
	n, _ := strconv.Atoi(os.Getenv("PRODSCALE"))
	t.Cleanup(DisableAsyncHashing)
	EnableAsyncHashing(4)
	for _, elem := range []int{3, 7} {
		s := asyncSequence{progressive: true, elemChunks: elem, n: n, cadence: 256, limit: 1 << 40}
		hh := NewHasherWithHashFn(hashtree.HashByteSlice)
		want := runAsyncSequence(t, hh, s, 1, false)
		got := runAsyncSequence(t, hh, s, 1, true)
		if got != want {
			t.Errorf("%s: async root %x != sync root %x", s, got, want)
		} else {
			t.Logf("%s: roots agree", s)
		}
	}
}
