// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/pk910/dynamic-ssz/internal/zerohash"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// zeroHashDepths is the number of zero subtree roots a hash has: one per tree
// depth from 0 to 64.
const zeroHashDepths = 65

// zeroTable holds the zero subtree roots of one hash, one chunk per depth.
type zeroTable struct {
	chunk  int
	hashes []byte
	levels map[string]int
}

// newZeroTable returns a table of chunks of the given size, all zero.
func newZeroTable(chunk int) *zeroTable {
	return &zeroTable{
		chunk:  chunk,
		hashes: make([]byte, zeroHashDepths*chunk),
		levels: make(map[string]int, zeroHashDepths),
	}
}

// at returns the zero subtree root of the given depth. It is the table's own
// memory and must not be written.
func (t *zeroTable) at(depth int) []byte {
	return t.hashes[depth*t.chunk : (depth+1)*t.chunk : (depth+1)*t.chunk]
}

// fingerprint tells one hash from another: what it gives for a pair of zero
// chunks and for the probe pair. Both are one chunk, so hashes of different
// chunk sizes never share a fingerprint.
type fingerprint struct {
	zero, probe string
}

// probePair returns the pair of chunks a hash of the given chunk size is
// identified by next to the pair of zero chunks.
func probePair(chunk int) []byte {
	// The chunks differ and the first is the larger one, so a hash that
	// orders or swaps its input is told from one that does not.
	pair := make([]byte, 2*chunk)
	for i := range pair {
		pair[i] = byte(0xff - i)
	}

	return pair
}

// hashFamily is one hash, whatever computes it: the Algorithms that compute
// the same hash share a family, and with it the zero subtree roots.
type hashFamily struct {
	fingerprint fingerprint
	// build computes the zero subtree roots when they are first needed.
	build HashFn
	table atomic.Pointer[zeroTable]
	// failure is what a function reported while its hash was identified:
	// the family is then no hash another Algorithm computes, and it has no
	// zero subtree roots.
	failure error
	// identified is the Algorithm of build from the first time the function
	// answered after that failure.
	identified atomic.Pointer[Algorithm]
}

// sha256Family is the hash of the consensus specification.
var sha256Family = &hashFamily{fingerprint: sha256Fingerprint, build: defaultHash}

// Algorithm is a merkleization hash: a function that compresses two chunks
// into one, with the size of those chunks, the zero subtree roots and the
// hasher pool derived from it. The chunk size is the size of every node, leaf
// and root of a tree: a leaf holds as many whole basic values as fit it, so
// the tree shape of packed values follows the chunk size, and a root is
// meaningful only together with the Algorithm that produced it.
//
// An Algorithm is safe for concurrent use. The zero subtree roots of a
// built-in hash are computed when they are first needed. An Algorithm derived
// from a function that failed while its hash was identified, as
// NewHasherWithHashFn and a HasherPool derive it, has no hash yet: it asks the
// function again whenever it is used, and answers with what the function
// reports until then.
type Algorithm struct {
	// fn is the function the Algorithm compresses with. SHA256 and
	// SHA256Native have none: they compress with the function installed in
	// their pool.
	fn     HashFn
	pool   *HasherPool
	native *Algorithm
	family *hashFamily
	// chunk is the size in bytes of the chunks the Algorithm hashes.
	chunk int
	// invalid is why the Algorithm hashes nothing at all: its function is one
	// of chunks too small to hold a basic value. A hasher of it has no root.
	invalid error
	// pairs holds the copies HashPair hands the function: two chunks each.
	pairs sync.Pool
	// stock is the function a built-in Algorithm comes with: while its pool
	// still holds it, a pair is hashed with the Go standard library.
	stock unsafe.Pointer
}

// SHA256 is the SSZ merkleization hash of the consensus specification,
// computed by the accelerated hashtree backend. Its pool is FastHasherPool.
var SHA256 = &Algorithm{pool: &FastHasherPool, family: sha256Family, chunk: sszutils.DefaultChunkSize}

// SHA256Native is SHA256 computed by the Go standard library. Its pool is
// DefaultHasherPool.
var SHA256Native = &Algorithm{pool: &DefaultHasherPool, family: sha256Family, chunk: sszutils.DefaultChunkSize}

func init() {
	registerBuiltIn("sha256", SHA256, SHA256Native)

	zerohash.Hashing = func(algorithm any) (func(dst, input []byte) error, []byte, int, error) {
		alg, ok := algorithm.(*Algorithm)
		if !ok || alg == nil {
			return nil, nil, 0, errors.New("not a hash algorithm")
		}
		if alg = alg.identified(); alg.family.failure != nil {
			return alg.fn, nil, alg.chunk, alg.family.failure
		}

		return alg.hashFn(), alg.zero().hashes, alg.chunk, nil
	}
}

// registerBuiltIn makes an accelerated Algorithm and its pure Go counterpart
// known: each is the Algorithm of its pool and of its function, and name is
// what an ssz-hash annotation calls the accelerated one.
func registerBuiltIn(name string, alg, native *Algorithm) {
	for _, twin := range []*Algorithm{alg, native} {
		twin.pool.alg = twin
		twin.native = native
		twin.stock = funcValue(twin.pool.HashFn)
		addKnownAlgorithm(algorithmEntry{fn: funcValue(twin.HashFn()), alg: twin})
	}
	// A built-in name is registered once, during package initialization.
	_ = RegisterAlgorithm(name, alg)
}

// sha256Fingerprint is what tells a function that computes SHA256 from any
// other.
var sha256Fingerprint = func() fingerprint {
	probe := sha256.Sum256(probePair(sszutils.DefaultChunkSize))

	return fingerprint{
		zero: string([]byte{
			0xf5, 0xa5, 0xfd, 0x42, 0xd1, 0x6a, 0x20, 0x30, 0x27, 0x98, 0xef, 0x6e, 0xd3, 0x09, 0x97, 0x9b,
			0x43, 0x00, 0x3d, 0x23, 0x20, 0xd9, 0xf0, 0xe8, 0xea, 0x98, 0x31, 0xa9, 0x27, 0x59, 0xfb, 0x4b,
		}),
		probe: string(probe[:]),
	}
}()

// fingerprintOf returns the fingerprint of the hash fn computes over chunks
// of the given size. Both pairs are hashed in one call.
func fingerprintOf(fn HashFn, chunk int) (fingerprint, error) {
	buf := make([]byte, 4*chunk)
	copy(buf[2*chunk:], probePair(chunk))
	if err := fn(buf[:2*chunk], buf); err != nil {
		return fingerprint{}, err
	}

	return fingerprint{zero: string(buf[:chunk]), probe: string(buf[chunk : 2*chunk])}, nil
}

// buildZeroTable computes the zero subtree roots above the given hash of a
// pair of zero chunks.
func buildZeroTable(zeroPair string, fn HashFn) (*zeroTable, error) {
	chunk := len(zeroPair)
	t := newZeroTable(chunk)
	t.levels[string(t.at(0))] = 0
	copy(t.at(1), zeroPair)
	t.levels[zeroPair] = 1

	buf := make([]byte, 2*chunk)
	for i := 2; i < zeroHashDepths; i++ {
		copy(buf[:chunk], t.at(i-1))
		copy(buf[chunk:], t.at(i-1))
		if err := fn(buf[:chunk], buf); err != nil {
			return nil, err
		}
		copy(t.at(i), buf[:chunk])
		t.levels[string(buf[:chunk])] = i
	}

	return t, nil
}

// zero returns the zero subtree roots of the hash.
func (f *hashFamily) zero() *zeroTable {
	if t := f.table.Load(); t != nil {
		return t
	}

	// Only a built-in hash comes without its table, and its function does
	// not fail. Hashers that get here together each build the table; the
	// first one stored is the one all of them use.
	t, _ := buildZeroTable(f.fingerprint.zero, f.build)
	f.table.CompareAndSwap(nil, t)

	return f.table.Load()
}

// familyOf returns the family of the hash with the given fingerprint, which
// fn computes: the family of an Algorithm that computes the same hash, or a
// new one. The zero subtree roots of a new family are computed here, so a
// function that fails reports it.
func familyOf(fn HashFn, id fingerprint) (*hashFamily, error) {
	if known := knownAlgorithms.Load(); known != nil {
		for i := range *known {
			if family := (*known)[i].alg.family; family.fingerprint == id {
				return family, nil
			}
		}
	}

	t, err := buildZeroTable(id.zero, fn)
	if err != nil {
		return nil, err
	}
	family := &hashFamily{fingerprint: id, build: fn}
	family.table.Store(t)

	return family, nil
}

// algorithmEntry is an Algorithm AlgorithmFor returns, with the function
// value it was made for. The entry holds the function, so its value is not
// given to another function while the Algorithm exists.
type algorithmEntry struct {
	fn  unsafe.Pointer
	alg *Algorithm
}

// knownAlgorithms holds the built-in Algorithms and those AlgorithmFor has
// returned. The list is never changed in place: a longer copy replaces it.
var knownAlgorithms atomic.Pointer[[]algorithmEntry]

// addKnownAlgorithm appends an entry to the known Algorithms.
func addKnownAlgorithm(entry algorithmEntry) {
	for {
		known := knownAlgorithms.Load()
		var longer []algorithmEntry
		if known != nil {
			longer = append(make([]algorithmEntry, 0, len(*known)+1), *known...)
		}
		longer = append(longer, entry)
		if knownAlgorithms.CompareAndSwap(known, &longer) {
			return
		}
	}
}

// namedAlgorithm is an Algorithm an ssz-hash annotation can name.
type namedAlgorithm struct {
	name string
	alg  *Algorithm
}

// namedAlgorithms holds the registered names. The list is never changed in
// place: a longer copy replaces it.
var namedAlgorithms atomic.Pointer[[]namedAlgorithm]

// RegisterAlgorithm gives an Algorithm the name an ssz-hash annotation calls
// it by. "sha256" names SHA256. A name belongs to one hash: registering it
// for an Algorithm of another hash fails, and registering it again for an
// Algorithm of the same hash keeps the one registered first. Register at
// package initialization, before a value is hashed.
func RegisterAlgorithm(name string, alg *Algorithm) error {
	if name == "" || alg == nil {
		return errors.New("a hash algorithm is registered with a name and an algorithm")
	}

	for {
		named := namedAlgorithms.Load()
		var longer []namedAlgorithm
		if named != nil {
			for i := range *named {
				if entry := &(*named)[i]; entry.name == name {
					if entry.alg.Compatible(alg) {
						return nil
					}
					return fmt.Errorf("hash algorithm name %q is registered for another hash", name)
				}
			}
			longer = append(make([]namedAlgorithm, 0, len(*named)+1), *named...)
		}
		longer = append(longer, namedAlgorithm{name: name, alg: alg})
		if namedAlgorithms.CompareAndSwap(named, &longer) {
			return nil
		}
	}
}

// AlgorithmByName returns the Algorithm registered under the given name.
func AlgorithmByName(name string) (*Algorithm, bool) {
	if named := namedAlgorithms.Load(); named != nil {
		for i := range *named {
			if entry := &(*named)[i]; entry.name == name {
				return entry.alg, true
			}
		}
	}

	return nil, false
}

// WithNamedHasher acquires a Hasher from the pool of the Algorithm registered
// under the given name, passes it to fn, and returns it to the pool when
// done. It fails when no Algorithm is registered under that name.
func WithNamedHasher(name string, fn func(hh sszutils.HashWalker) error) error {
	alg, ok := AlgorithmByName(name)
	if !ok {
		return sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "no hash algorithm is registered as %q", name)
	}

	return alg.WithHasher(fn)
}

// AlgorithmFor returns the Algorithm that compresses with fn into chunks of
// chunkSize bytes. fn hashes its input as consecutive pairs of chunks into
// dst, one chunk per pair; it must be deterministic, safe for concurrent use
// and support the overlapping buffers HashFn describes. A function around
// one hash.Hash instance, as NativeHashWrapper makes it, is not safe for
// concurrent use: NativeHashWrapperFactory makes one that is.
//
// The chunk size is the size of every node, leaf and root of a tree hashed
// with the Algorithm; fn reads pairs of twice that size. It is at least
// sszutils.DefaultChunkSize bytes, so every basic value fits one chunk.
//
// The same function value gives the same Algorithm, and the function of a
// built-in Algorithm gives that Algorithm. Two closures are two function
// values, also where they run the same code: each gets an Algorithm of its
// own, and Algorithms that compute the same hash are compatible and share
// its zero subtree roots. A function is the Algorithm of one chunk size: it is
// refused for another. An Algorithm is kept for the life of the process, so a
// caller makes it once and keeps it. Making it costs one call of fn,
// and 64 for a hash no Algorithm computes yet, whose zero subtree roots are
// computed then. An error fn reports in these calls is returned.
func AlgorithmFor(fn HashFn, chunkSize int) (*Algorithm, error) {
	if fn == nil {
		return nil, errors.New("hash function must not be nil")
	}
	if chunkSize < sszutils.DefaultChunkSize {
		return nil, fmt.Errorf("chunk size %d is below the %d bytes a basic value takes", chunkSize, sszutils.DefaultChunkSize)
	}
	value := funcValue(fn)

	var created *Algorithm
	for {
		known := knownAlgorithms.Load()
		for i := range *known {
			if entry := &(*known)[i]; entry.fn == value {
				if entry.alg.chunk != chunkSize {
					return nil, fmt.Errorf("hash function is the algorithm of %d byte chunks", entry.alg.chunk)
				}
				return entry.alg, nil
			}
		}

		if created == nil {
			id, err := fingerprintOf(fn, chunkSize)
			if err != nil {
				return nil, err
			}
			if created, err = newAlgorithm(fn, id); err != nil {
				return nil, err
			}
		}
		longer := append(make([]algorithmEntry, 0, len(*known)+1), *known...)
		longer = append(longer, algorithmEntry{fn: value, alg: created})
		if knownAlgorithms.CompareAndSwap(known, &longer) {
			return created, nil
		}
	}
}

// newAlgorithm makes an Algorithm of its own for fn, whose hash has the given
// fingerprint.
func newAlgorithm(fn HashFn, id fingerprint) (*Algorithm, error) {
	family, err := familyOf(fn, id)
	if err != nil {
		return nil, err
	}
	alg := &Algorithm{fn: fn, pool: &HasherPool{HashFn: fn}, family: family, chunk: len(id.zero)}
	alg.pool.alg = alg
	alg.native = alg

	return alg, nil
}

// algorithmOfFn makes an Algorithm of its own for fn, which hashes chunks of
// the given size. Without a function it is one of SHA256. A function that
// fails while its hash is identified gives an Algorithm of no known hash,
// whose own function answers with that failure; its family keeps the
// function, which is asked again when the Algorithm is used (see identified).
// A function of chunks too small to hold a basic value is one that fails
// whenever it is asked.
func algorithmOfFn(fn HashFn, chunk int) *Algorithm {
	family := sha256Family
	if fn != nil {
		var sizeErr error
		if chunk < sszutils.DefaultChunkSize {
			sizeErr = fmt.Errorf("chunk size %d is below the %d bytes a basic value takes", chunk, sszutils.DefaultChunkSize)
			chunk = sszutils.DefaultChunkSize
			fn = func(_, _ []byte) error { return sizeErr }
		}
		id, err := fingerprintOf(fn, chunk)
		if err == nil {
			var alg *Algorithm
			if alg, err = newAlgorithm(fn, id); err == nil {
				return alg
			}
		}

		family = &hashFamily{build: fn, failure: err}
		family.table.Store(newZeroTable(chunk))
		fn = func(_, _ []byte) error { return err }

		alg := &Algorithm{fn: fn, pool: &HasherPool{HashFn: fn}, family: family, chunk: chunk, invalid: sizeErr}
		alg.pool.alg = alg
		alg.native = alg

		return alg
	}

	alg := &Algorithm{pool: &HasherPool{}, family: family, chunk: chunk}
	alg.pool.alg = alg
	alg.native = alg

	return alg
}

// identified returns the Algorithm to hash with in place of a: a itself when
// its hash is known. Otherwise the function is asked again: the Algorithm it
// gives is kept from the first time it answers, and one that carries the new
// failure is returned while it does not.
func (a *Algorithm) identified() *Algorithm {
	family := a.family
	if family.failure == nil {
		return a
	}
	if alg := family.identified.Load(); alg != nil {
		return alg
	}
	alg := algorithmOfFn(family.build, a.chunk)
	if alg.family.failure != nil {
		alg.invalid = a.invalid
		return alg
	}
	family.identified.CompareAndSwap(nil, alg)

	return family.identified.Load()
}

// Compatible reports whether both Algorithms compute the same hash, so a tree
// has one root under either of them. Algorithms that differ only in their
// backend, as SHA256 and SHA256Native do, are compatible. A hash is told
// from another by what it gives for two fixed pairs of chunks.
func (a *Algorithm) Compatible(other *Algorithm) bool {
	if other == nil {
		return false
	}
	if a.family == other.family {
		return true
	}
	a, other = a.identified(), other.identified()

	return a.family == other.family || (a.family.failure == nil && a.family.fingerprint == other.family.fingerprint)
}

// ChunkSize returns the size in bytes of the chunks the Algorithm hashes: of
// every node, leaf and root of a tree hashed with it.
func (a *Algorithm) ChunkSize() int {
	return a.chunk
}

// Native returns the pure Go counterpart of a built-in Algorithm, and the
// Algorithm itself where it has none.
func (a *Algorithm) Native() *Algorithm {
	return a.native
}

// Pool returns the pool of hashers that compress with the Algorithm.
func (a *Algorithm) Pool() *HasherPool {
	return a.pool
}

// HashFn returns the function the Algorithm compresses with.
func (a *Algorithm) HashFn() HashFn {
	return a.identified().hashFn()
}

// hashFn returns the function of the Algorithm as it is, without asking a
// function that failed while its hash was identified again: what reads the
// function next to the zero subtree roots reads both from one Algorithm.
func (a *Algorithm) hashFn() HashFn {
	if a.fn != nil {
		return a.fn
	}

	return a.pool.CurrentHashFn()
}

// zero returns the zero subtree roots of the Algorithm.
func (a *Algorithm) zero() *zeroTable {
	return a.family.zero()
}

// HashPair compresses one pair of chunks into dst: pair holds two chunks, and
// the first chunk of dst receives their hash. SHA256 and SHA256Native compute
// it with the Go standard library, which reads the caller's pair in place, as
// long as no other function is installed in their pool; every other Algorithm
// goes through its function, which gets a copy.
func (a *Algorithm) HashPair(dst, pair []byte) error {
	chunk := a.chunk
	if len(dst) < chunk || len(pair) != 2*chunk {
		return fmt.Errorf("a pair of %d bytes does not hash into %d bytes", len(pair), len(dst))
	}

	fn := a.fn
	if fn == nil {
		if funcValue(a.pool.HashFn) == a.stock {
			sum := sha256.Sum256(pair)
			copy(dst, sum[:])

			return nil
		}
		fn = a.pool.CurrentHashFn()
	} else if a.family.failure != nil {
		// The function failed while its hash was identified: ask it again.
		fn = a.identified().fn
	}
	p, _ := a.pairs.Get().(*[]byte)
	if p == nil {
		buf := make([]byte, 2*chunk)
		p = &buf
	}
	copy(*p, pair)
	err := fn((*p)[:chunk], *p)
	copy(dst, (*p)[:chunk])
	a.pairs.Put(p)

	return err
}

// ZeroHash returns a copy of the zero subtree root at the given depth; the
// caller owns it. Depths outside the supported range are clamped to the
// nearest valid level. An Algorithm whose hash could not be identified has
// no zero subtree roots: it returns nil.
func (a *Algorithm) ZeroHash(depth int) []byte {
	if a = a.identified(); a.family.failure != nil {
		return nil
	}
	if depth < 0 {
		depth = 0
	} else if depth >= zeroHashDepths {
		depth = zeroHashDepths - 1
	}

	return bytes.Clone(a.zero().at(depth))
}

// ZeroHashes returns copies of the zero subtree roots of all 65 depths, one
// chunk per depth; the caller owns them. They are all zero for an Algorithm
// whose hash could not be identified.
func (a *Algorithm) ZeroHashes() [][]byte {
	table := a.identified().zero()
	buf := bytes.Clone(table.hashes)
	hashes := make([][]byte, zeroHashDepths)
	for depth := range hashes {
		hashes[depth] = buf[depth*table.chunk : (depth+1)*table.chunk : (depth+1)*table.chunk]
	}

	return hashes
}

// ZeroHashLevel returns the depth of the zero subtree with the given root.
// It reports false when hash is not a zero subtree root of the Algorithm.
func (a *Algorithm) ZeroHashLevel(hash []byte) (int, bool) {
	if len(hash) != a.chunk {
		return 0, false
	}
	level, ok := a.identified().zero().levels[string(hash)]

	return level, ok
}

// WithHasher acquires a Hasher from the pool of the Algorithm, passes it to
// fn, and returns it to the pool when done.
func (a *Algorithm) WithHasher(fn func(hh sszutils.HashWalker) error) error {
	hh := a.pool.Get()
	defer a.pool.Put(hh)

	return fn(hh)
}

// AlgorithmWalker is implemented by hash walkers that report the Algorithm
// they compress with. A walker without it compresses with SHA256.
type AlgorithmWalker interface {
	Algorithm() *Algorithm
}

// AlgorithmOf returns the Algorithm the given walker compresses with.
func AlgorithmOf(hw sszutils.HashWalker) *Algorithm {
	if aw, ok := hw.(AlgorithmWalker); ok {
		return aw.Algorithm()
	}

	return SHA256
}
