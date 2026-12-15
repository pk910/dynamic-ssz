//go:build race

package hasher

// raceEnabled reports a race-instrumented build, under which the long
// production-threshold replays are skipped (they run for hours).
const raceEnabled = true
