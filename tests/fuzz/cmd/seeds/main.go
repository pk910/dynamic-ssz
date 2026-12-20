// Command seeds writes the seed corpus of every harness target: one directory
// per target below the output directory, one file per input.
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/pk910/dynamic-ssz/tests/fuzz/corpus"
	"github.com/pk910/dynamic-ssz/tests/fuzz/harness"
)

func main() {
	var (
		outDir  = flag.String("out", "fuzz-seeds", "Output directory")
		perType = flag.Int("per-type", 4, "Inputs per corpus type")
		walkers = flag.Int("walkers", 64, "Inputs for the hash walker target")
		framed  = flag.Bool("framed", false, "Prefix every input with its length, as go-118-fuzz-build reads a []byte argument")
	)
	flag.Parse()

	if len(corpus.Registry) == 0 {
		log.Fatal("No types in corpus registry. Run 'go run ./tests/fuzz/cmd/generate' first.")
	}

	for target, seeds := range map[string][][]byte{
		"decode": harness.DecodeSeeds(*perType),
		"value":  harness.ValueSeeds(*perType),
		"walker": harness.WalkerSeeds(*walkers),
	} {
		dir := filepath.Join(*outDir, target)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatalf("Failed to create %s: %v", dir, err)
		}

		for i, seed := range seeds {
			if *framed {
				seed = append(binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(seed)), uint32(len(seed))), seed...)
			}

			path := filepath.Join(dir, fmt.Sprintf("seed-%05d", i))
			if err := os.WriteFile(path, seed, 0o600); err != nil {
				log.Fatalf("Failed to write %s: %v", path, err)
			}
		}

		log.Printf("Wrote %d inputs to %s", len(seeds), dir)
	}
}
