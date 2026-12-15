package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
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
func algorithmByName(tb testing.TB, name string) *hasher.Algorithm {
	tb.Helper()
	algorithmsOnce.Do(func() {
		must := func(alg *hasher.Algorithm, err error) *hasher.Algorithm {
			if err != nil {
				tb.Fatalf("algorithm: %v", err)
			}
			return alg
		}
		swapped := must(hasher.AlgorithmFor(swappedSha256, 32))
		keccak := must(hasher.AlgorithmFor(keccaktree.HashByteSlice, 32))
		generic := must(hasher.AlgorithmFor(plainSha256, 32))
		for name, alg := range map[string]*hasher.Algorithm{"sha256-swapped": swapped, "keccak256": keccak} {
			if _, ok := hasher.AlgorithmByName(name); !ok {
				if err := hasher.RegisterAlgorithm(name, alg); err != nil {
					tb.Fatalf("register %s: %v", name, err)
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
		tb.Fatalf("unknown link algorithm %q", name)
	}
	return alg
}

// linkAlgorithms lists the algorithms the link runs under: SSZ_ALGORITHMS
// (comma-separated), by default sha256 alone. The oracles answer every
// request under the algorithm last selected, so a run is sequential per
// algorithm.
func linkAlgorithms(tb testing.TB) []hashAlgorithm {
	tb.Helper()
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
		out = append(out, hashAlgorithm{name: n, alg: algorithmByName(tb, n), registered: n == "sha256" || n == "sha256-swapped" || n == "keccak256"})
	}
	return out
}

// isDefault reports the SSZ default algorithm, under which the argument-less
// generated methods and the plain calls answer the model's root.
func (a hashAlgorithm) isDefault() bool { return a.alg.Compatible(hasher.SHA256) }

// TestAlgorithmProperties checks the hasher.Algorithm handle itself: the zero
// subtree roots of every algorithm are its own hash chain and are found by
// level, two algorithms are compatible exactly when they compute the same
// hash (sha256-generic is SHA-256 through a caller-made function; the swapped
// and the keccak256 ones are not), the same function value gives the same
// handle, a name is registered once, an unregistered name is refused by
// WithNamedHasher, and the pair hashes of keccak256 and sha256-swapped are
// what both Lean oracles (an in-house Keccak-f[1600] and EthLib's) and an
// independent implementation compute.
func TestAlgorithmProperties(t *testing.T) {
	algs := map[string]*hasher.Algorithm{}
	for _, n := range []string{"sha256", "sha256-generic", "sha256-swapped", "keccak256"} {
		algs[n] = algorithmByName(t, n)
	}
	for name, alg := range algs {
		zero := alg.ZeroHashes()
		if !bytes.Equal(zero[0], make([]byte, 32)) {
			t.Errorf("%s: ZeroHash(0) is %x, want the zero chunk", name, zero[0])
		}
		for d := 0; d < 64; d++ {
			pair := make([]byte, 64)
			copy(pair[:32], zero[d])
			copy(pair[32:], zero[d])
			parent := make([]byte, 32)
			if err := alg.HashPair(parent, pair); err != nil {
				t.Fatalf("%s: HashPair: %v", name, err)
			}
			if !bytes.Equal(parent, zero[d+1]) {
				t.Errorf("%s: ZeroHash(%d) is not the pair hash of ZeroHash(%d)", name, d+1, d)
			}
			if !bytes.Equal(alg.ZeroHash(d), zero[d][:]) {
				t.Errorf("%s: ZeroHash(%d) differs from ZeroHashes()[%d]", name, d, d)
			}
			if level, ok := alg.ZeroHashLevel(zero[d][:]); !ok || level != d {
				t.Errorf("%s: ZeroHashLevel(ZeroHash(%d)) = %d, %v", name, d, level, ok)
			}
		}
		if _, ok := alg.ZeroHashLevel(bytes.Repeat([]byte{1}, 32)); ok {
			t.Errorf("%s: ZeroHashLevel finds a level for a non-zero node", name)
		}
	}
	if !algs["sha256"].Compatible(hasher.SHA256Native) || !algs["sha256-generic"].Compatible(hasher.SHA256) || !hasher.SHA256.Compatible(algs["sha256-generic"]) {
		t.Error("SHA-256 through another function is not compatible with the built-in SHA-256")
	}
	for _, n := range []string{"sha256-swapped", "keccak256"} {
		if algs[n].Compatible(hasher.SHA256) || hasher.SHA256.Compatible(algs[n]) || algs[n].Compatible(algs["sha256-generic"]) {
			t.Errorf("%s is compatible with SHA-256", n)
		}
	}
	if algs["sha256-swapped"].Compatible(algs["keccak256"]) {
		t.Error("sha256-swapped and keccak256 are compatible")
	}
	if algs["sha256"].Native() != hasher.SHA256Native || algs["keccak256"].Native() != algs["keccak256"] {
		t.Error("Native: the built-in SHA-256 maps to SHA256Native, a caller-made algorithm to itself")
	}
	if again, err := hasher.AlgorithmFor(swappedSha256, 32); err != nil || again != algs["sha256-swapped"] {
		t.Errorf("AlgorithmFor of the same function gives another handle (%v)", err)
	}
	if again, err := hasher.AlgorithmFor(keccaktree.HashByteSlice, 32); err != nil || again != algs["keccak256"] {
		t.Errorf("AlgorithmFor(keccaktree.HashByteSlice) gives another handle (%v)", err)
	}
	if _, err := hasher.AlgorithmFor(nil, 32); err == nil {
		t.Error("AlgorithmFor(nil) succeeded")
	}
	if alg, ok := hasher.AlgorithmByName("sha256"); !ok || alg != hasher.SHA256 {
		t.Error("sha256 is not the name of the built-in SHA-256")
	}
	if alg, ok := hasher.AlgorithmByName("keccak256"); !ok || alg != algs["keccak256"] {
		t.Error("keccak256 is not registered under its name")
	}
	if err := hasher.RegisterAlgorithm("keccak256", algs["sha256-swapped"]); err == nil {
		t.Error("a second algorithm registered under keccak256")
	}
	if _, ok := hasher.AlgorithmByName("nosuch"); ok {
		t.Error("nosuch is a registered name")
	}
	if err := hasher.WithNamedHasher("nosuch", func(sszutils.HashWalker) error { return nil }); err == nil {
		t.Error("WithNamedHasher ran under an unregistered name")
	}
	ran := false
	if err := hasher.WithNamedHasher("keccak256", func(hh sszutils.HashWalker) error {
		ran = hasher.AlgorithmOf(hh) == algs["keccak256"]
		return nil
	}); err != nil || !ran {
		t.Errorf("WithNamedHasher(keccak256) did not run with a keccak256 walker (%v)", err)
	}
	pair := make([]byte, 64)
	pair[0], pair[32] = 1, 2
	out := make([]byte, 32)
	if err := algs["keccak256"].HashPair(out, pair); err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(out[:]); got != "4d4453a7d68209f18749bd417e8ede31a7869bee89327e0fb663b0e9129e4a23" {
		t.Errorf("keccak256 pair hash = %s", got)
	}
	if err := algs["sha256-swapped"].HashPair(out, pair); err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(out[:]); got != "95e73e8616bb927bb074ee055b1223f3a085f7100c97468d92e63a1c87af1c1a" {
		t.Errorf("sha256-swapped pair hash = %s", got)
	}
}
