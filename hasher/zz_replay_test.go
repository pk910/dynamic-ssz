package hasher

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// seqOps builds the operations of an asyncSequence as the trace spells them.
func seqOps(g *walkGen, elem, n, cadence int, async bool) {
	a := b01(async)
	g.open(sszutils.TreeTypeProgressive, false)
	for i := 0; i < n; i++ {
		g.open(sszutils.TreeTypeNone, false)
		for j := 0; j < elem; j++ {
			ch := g.leafChunk()
			g.emit(fmt.Sprintf("lf %016x", chunkFP(ch[:])), func(r *walkRun) { r.h.Append(ch[:]) })
		}
		g.emit("mz "+a, func(r *walkRun) { r.h.SetAsyncHashing(async); r.h.Merkleize(r.pop()) })
		if cadence > 0 && (i+1)%cadence == 0 {
			g.emit("co "+a, func(r *walkRun) { r.h.SetAsyncHashing(async); r.h.Collapse() })
		}
	}
	g.emit(fmt.Sprintf("mpm %d %s", n, a), func(r *walkRun) { r.h.SetAsyncHashing(async); r.h.MerkleizeProgressiveWithMixin(r.pop(), uint64(n)) })
}

// runWalkOn is runWalk on a hasher the caller provides (reused across runs,
// as TestAsyncMatchesSync reuses it).
func runWalkOn(t *testing.T, m *modelProc, h *Hasher, w int, ops []traceOp) bool {
	t.Helper()
	r := &walkRun{h: h}
	m.ask("R", false)
	var history []string
	var decisions []byte
	traceJobHook = func(ev byte) { decisions = append(decisions, ev) }
	policySeed, _ := strconv.ParseInt(os.Getenv("HASHER_TRACE_POLICY_SEED"), 10, 64)
	prng := rand.New(rand.NewSource(int64(w)*7919 + 1 + policySeed))
	traceJobPolicy = func() byte {
		switch prng.Intn(6) {
		case 0:
			return 'd'
		case 1:
			return 'i'
		default:
			return 'j'
		}
	}
	if os.Getenv("HASHER_TRACE_OBSERVE") != "" {
		traceJobPolicy = nil
	}
	defer func() { traceJobHook = nil; traceJobPolicy = nil }()
	for i, op := range ops {
		decisions = decisions[:0]
		op.apply(r)
		if op.model == "" {
			continue
		}
		modelOp := op.model
		if len(decisions) > 0 {
			modelOp += " /" + string(decisions)
		}
		history = append(history, modelOp)
		want := m.ask(modelOp, true)
		got := renderHasher(h)
		if strings.Contains(want, " ERR ") || strings.HasPrefix(want, "ERR") {
			t.Errorf("walk %d op %d (%s): the model flags a protocol violation:\n  model: %s\n  go:    %s\n  last ops: %s",
				w, i, modelOp, want, got, strings.Join(history[max(0, len(history)-12):], " ; "))
			return false
		}
		if got != want {
			t.Errorf("walk %d op %d (%s): STATE DIVERGENCE\n  model: %s\n  go:    %s\n  last ops: %s",
				w, i, modelOp, want, got, strings.Join(history[max(0, len(history)-12):], " ; "))
			return false
		}
	}
	root, err := h.HashRoot()
	want := m.ask("HR", true)
	gotLine := fmt.Sprintf("ROOT %016x", chunkFP(root[:]))
	if err != nil {
		gotLine = "NOROOT " + err.Error()
	}
	if (err == nil) != strings.HasPrefix(want, "ROOT ") || (err == nil && gotLine != want) {
		t.Errorf("walk %d: ROOT DIVERGENCE model=%q go=%q", w, want, gotLine)
		return false
	}
	return true
}

// TestFormalTraceReplayProg replays TestAsyncMatchesSync's progressive cases
// against the model: the synchronous pass first on a hasher, then (after
// Reset) the asynchronous pass on the same hasher, op by op.
func TestFormalTraceReplayProg(t *testing.T) {
	if raceEnabled && incrementalBatchSize > 64 {
		t.Skip("production thresholds under the race detector: hours")
	}
	modelPath := os.Getenv("HASHER_MODEL")
	if modelPath == "" {
		t.Skip("HASHER_MODEL not set")
	}
	const workers = 4
	EnableAsyncHashing(workers)
	t.Cleanup(DisableAsyncHashing)
	m := startModel(t, modelPath)
	m.ask(fmt.Sprintf("P %d %d %d %d %d %d %d %d", incrementalBatchSize, asyncMinChunks, lazyFlushChunks,
		asyncCapDepth, asyncActiveChunks, asyncPrecollapseLevel, 2*workers, smallFlushCount), false)
	cases := []struct{ elem, n, cadence int }{{3, 5461, 256}, {7, 5461, 256}, {5, 4096, 100}, {2, 5461, 256}, {8, 4096, 256}}
	if os.Getenv("REPLAY_ONLY") != "" {
		cases = cases[:1]
	}
	for _, c := range cases {
		h := NewHasherWithAlgorithm(mixAlgorithm())
		// synchronous pass, untraced
		gs := &walkGen{rng: rand.New(rand.NewSource(7)), asyncMode: 0}
		seqOps(gs, c.elem, c.n, c.cadence, false)
		rs := &walkRun{h: h}
		for _, op := range gs.ops {
			op.apply(rs)
		}
		if _, err := h.HashRoot(); err != nil {
			t.Fatalf("sync pass: %v", err)
		}
		h.Reset()
		g := &walkGen{rng: rand.New(rand.NewSource(7)), asyncMode: 1}
		seqOps(g, c.elem, c.n, c.cadence, true)
		if !runWalkOn(t, m, h, c.n, g.ops) {
			t.Logf("case elem=%d n=%d cadence=%d diverged", c.elem, c.n, c.cadence)
			return
		}
		t.Logf("case elem=%d n=%d cadence=%d: %d ops agree", c.elem, c.n, c.cadence, len(g.ops))
	}
}
