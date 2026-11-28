package harness

import (
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/keccaktree"
)

// hashAlgorithm is one compression function the link runs under. The Lean
// models are stated for an arbitrary compression function and both oracles
// accept `A <name>`; the Go side hashes with the hasher.Algorithm.
//
// sha256 is the SSZ default (hashtree). sha256-swapped is SHA-256 over the
// two children in swapped order: a synthetic second algorithm that shares no
// node, zero root or fast path with the default, so a place that still
// hashes with SHA-256 diverges at once. keccak256 is Ethereum Keccak-256
// through keccaktree. sha256-generic is SHA-256 again, answered by the spec
// oracle through its hasher-parametric proof functions (checked against
// EthLib's originals) and by the Go side through a caller-made algorithm.
type hashAlgorithm struct {
	name string
	alg  *hasher.Algorithm
	// native reports an algorithm registered under its name, so that a
	// type can declare it with ssz-hash.
	registered bool
}

func swappedSha256(dst, input []byte) error {
	if len(input)%64 != 0 || len(dst) < len(input)/2 {
		return errors.New("swapped sha256: input is not whole pairs")
	}
	for i := 0; i+64 <= len(input); i += 64 {
		var pair [64]byte
		copy(pair[:32], input[i+32:i+64])
		copy(pair[32:], input[i:i+32])
		sum := sha256.Sum256(pair[:])
		copy(dst[i/2:i/2+32], sum[:])
	}
	return nil
}

func plainSha256(dst, input []byte) error {
	if len(input)%64 != 0 || len(dst) < len(input)/2 {
		return errors.New("sha256: input is not whole pairs")
	}
	for i := 0; i+64 <= len(input); i += 64 {
		sum := sha256.Sum256(input[i : i+64])
		copy(dst[i/2:i/2+32], sum[:])
	}
	return nil
}

var (
	algorithmsOnce sync.Once
	algorithmTable map[string]*hasher.Algorithm
)

// algorithmByName returns the Go algorithm of a link algorithm name.
func algorithmByName(t testing.TB, name string) *hasher.Algorithm {
	algorithmsOnce.Do(func() {
		must := func(alg *hasher.Algorithm, err error) *hasher.Algorithm {
			if err != nil {
				t.Fatalf("algorithm: %v", err)
			}
			return alg
		}
		swapped := must(hasher.AlgorithmFor(swappedSha256))
		keccak := must(hasher.AlgorithmFor(keccaktree.HashByteSlice))
		generic := must(hasher.AlgorithmFor(plainSha256))
		for name, alg := range map[string]*hasher.Algorithm{"sha256-swapped": swapped, "keccak256": keccak} {
			if _, ok := hasher.AlgorithmByName(name); !ok {
				if err := hasher.RegisterAlgorithm(name, alg); err != nil {
					t.Fatalf("register %s: %v", name, err)
				}
			}
		}
		algorithmTable = map[string]*hasher.Algorithm{
			"sha256":         hasher.SHA256,
			"sha256-generic": generic,
			"sha256-swapped": swapped,
			"keccak256":      keccak,
		}
	})
	alg, ok := algorithmTable[name]
	if !ok {
		t.Fatalf("unknown link algorithm %q", name)
	}
	return alg
}

// linkAlgorithms lists the algorithms the link runs under: SSZ_ALGORITHMS
// (comma-separated), by default sha256 alone. The oracles answer every
// request under the algorithm last selected, so a run is sequential per
// algorithm.
func linkAlgorithms(t testing.TB) []hashAlgorithm {
	names := strings.Split(os.Getenv("SSZ_ALGORITHMS"), ",")
	if os.Getenv("SSZ_ALGORITHMS") == "" {
		names = []string{"sha256"}
	}
	out := make([]hashAlgorithm, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		out = append(out, hashAlgorithm{name: n, alg: algorithmByName(t, n), registered: n == "sha256" || n == "sha256-swapped" || n == "keccak256"})
	}
	return out
}

// isDefault reports the SSZ default algorithm, under which the argument-less
// generated methods and the plain calls answer the model's root.
func (a hashAlgorithm) isDefault() bool { return a.alg.Compatible(hasher.SHA256) }
