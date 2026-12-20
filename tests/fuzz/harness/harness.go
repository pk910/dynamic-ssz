// Package harness runs the differential engine on inputs a coverage-guided
// fuzzer supplies. Every target takes one byte string and panics on the first
// issue the engine finds in it, so the input that reaches an issue reproduces
// it.
package harness

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand"
	"sync"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/internal/dummyhash"
	"github.com/pk910/dynamic-ssz/tests/fuzz/corpus"
	"github.com/pk910/dynamic-ssz/tests/fuzz/engine"
	"github.com/pk910/dynamic-ssz/tests/fuzz/walker"
)

// selectorLen is the length of the prefix that picks the corpus type of an
// input.
const selectorLen = 2

// maxEncodingLen bounds the encoding the engine generates on its own account.
const maxEncodingLen = 4096

var (
	engineOnce sync.Once
	sharedEng  *engine.Engine
)

// Decode takes a type selector followed by an SSZ encoding. Reflection,
// generated code, the stream decoder and the unknown-length decoder must agree
// on whether the encoding is valid, and on its value, its encoding, its size
// and its root where it is.
func Decode(data []byte) {
	entry, payload, ok := selectEntry(corpus.Registry, data)
	if !ok {
		return
	}

	eng := engineFor(newByteSource(nil, seedOf(data)))
	eng.FuzzEntryWithData(entry, payload)
}

// Value takes a type selector followed by the random choices that fill a value
// of that type. The value must encode, size and hash the same way on every
// path, round-trip, and agree with the reference implementation where that
// covers its schema.
func Value(data []byte) {
	entry, payload, ok := selectEntry(corpus.Registry, data)
	if !ok {
		return
	}

	eng := engineFor(newByteSource(payload, seedOf(data)))
	eng.FuzzEntryWithValue(entry)
}

// Walker takes the random choices that build a sequence of hash walker calls.
// The hasher and the tree builder must produce the same tree from it.
func Walker(data []byte) {
	prog := walker.Generate(rand.New(newByteSource(data, seedOf(data))))
	if err := walker.Compare(prog); err != nil {
		panic(fmt.Sprintf("hash walker parity: %v\nprogram:\n%s", err, walker.String(prog)))
	}
}

// walkerChunks are the chunk sizes WalkerOps runs a program under besides the
// 32 bytes of SHA256.
var walkerChunks = []int{36, 40, 48, 64}

// WalkerOps takes a byte that picks the chunk size and a sequence of hash
// walker calls, each with its own arguments. The hasher and the tree builder
// must produce the same tree from it.
func WalkerOps(data []byte) {
	if len(data) == 0 {
		return
	}

	prog, openAfter := walker.Decode(data[1:])

	var alg *hasher.Algorithm

	if pick := int(data[0]) % (len(walkerChunks) + 1); pick > 0 {
		chunk := walkerChunks[pick-1]

		var err error
		if alg, err = hasher.AlgorithmFor(dummyhash.Pairs(chunk), chunk); err != nil {
			panic(fmt.Sprintf("algorithm of %d byte chunks: %v", chunk, err))
		}

		prog = walker.Sized(prog, openAfter)
	}

	if err := walker.CompareWith(alg, prog); err != nil {
		panic(fmt.Sprintf("hash walker parity: %v\nprogram:\n%s", err, walker.String(prog)))
	}
}

// longFills are the list lengths a seed is filled up to besides the filler's
// own, and maxSeedLen the longest encoding kept from them.
var longFills = []int{96, 4096}

const maxSeedLen = 1 << 16

// DecodeSeeds returns valid inputs for Decode: perType encodings of every
// corpus type, filled from a fixed seed, and one more for every length of
// longFills, for the types whose limits leave room for it.
func DecodeSeeds(perType int) [][]byte {
	return encodingSeeds(corpus.Registry, nil, perType)
}

// encodingSeeds returns the encodings DecodeSeeds describes for the types of
// registry, each behind its selector and header.
func encodingSeeds(registry []corpus.TypeEntry, header []byte, perType int) [][]byte {
	ds := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz())
	dsExt := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithExtendedTypes())
	filler := engine.NewFiller(rand.New(rand.NewSource(1)))
	longFiller := engine.NewFiller(rand.New(rand.NewSource(4)))

	seeds := make([][]byte, 0, perType*len(registry))
	for idx, entry := range registry {
		target := ds
		if entry.Extended {
			target = dsExt
		}

		encode := func(filler *engine.Filler, limit int) {
			instance := entry.New()
			filler.FillStruct(instance)

			encoded, err := target.MarshalSSZ(instance)
			if err != nil || len(encoded) > limit {
				return
			}

			seed := binary.LittleEndian.AppendUint16(make([]byte, 0, selectorLen+len(header)+len(encoded)), uint16(idx))
			seeds = append(seeds, append(append(seed, header...), encoded...))
		}

		for range perType {
			encode(filler, math.MaxInt)
		}

		for _, fill := range longFills {
			longFiller.SetMaxListFill(fill)
			encode(longFiller, maxSeedLen)
		}
	}

	return seeds
}

// ValueSeeds returns inputs for Value: perType runs of random choices for
// every corpus type, from a fixed seed.
func ValueSeeds(perType int) [][]byte {
	rng := rand.New(rand.NewSource(2))

	seeds := make([][]byte, 0, perType*len(corpus.Registry))
	for idx := range corpus.Registry {
		for range perType {
			seed := binary.LittleEndian.AppendUint16(make([]byte, 0, selectorLen+256), uint16(idx))
			seeds = append(seeds, appendRandom(seed, rng, 256))
		}
	}

	return seeds
}

// WalkerSeeds returns count inputs for Walker, from a fixed seed.
func WalkerSeeds(count int) [][]byte {
	rng := rand.New(rand.NewSource(3))

	seeds := make([][]byte, 0, count)
	for range count {
		seeds = append(seeds, appendRandom(make([]byte, 0, 512), rng, 512))
	}

	return seeds
}

// WalkerOpsSeeds returns count inputs for WalkerOps, of 64 to 1024 bytes, from
// a fixed seed.
func WalkerOpsSeeds(count int) [][]byte {
	rng := rand.New(rand.NewSource(8))

	seeds := make([][]byte, 0, count)
	for i := range count {
		length := 64 << (i % 5)
		seeds = append(seeds, appendRandom(make([]byte, 0, length), rng, length))
	}

	return seeds
}

func appendRandom(buf []byte, rng *rand.Rand, n int) []byte {
	for range n {
		buf = append(buf, byte(rng.Intn(256)))
	}

	return buf
}

// selectEntry splits an input into the type of registry its selector names and
// the rest. It reports false for an input too short to carry a selector, and
// for a registry that has not been generated.
func selectEntry(registry []corpus.TypeEntry, data []byte) (corpus.TypeEntry, []byte, bool) {
	if len(data) < selectorLen || len(registry) == 0 {
		return corpus.TypeEntry{}, nil, false
	}

	idx := int(binary.LittleEndian.Uint16(data)) % len(registry)

	return registry[idx], data[selectorLen:], true
}

// engineFor returns the shared engine with src as its random source, so that
// an input makes the same choices every time it runs.
func engineFor(src rand.Source) *engine.Engine {
	engineOnce.Do(func() {
		sharedEng = newEngine(nil)
	})

	sharedEng.SetRandSource(src)

	return sharedEng
}

// newEngine returns an engine whose instances resolve spec values from specs,
// and that panics on the first issue.
func newEngine(specs map[string]any) *engine.Engine {
	withOpts := func(extra ...dynssz.DynSszOption) *dynssz.DynSsz {
		return dynssz.NewDynSsz(specs, append([]dynssz.DynSszOption{dynssz.WithNoFastSsz()}, extra...)...)
	}

	// The engine reaches reflection through the type cache, which holds a full
	// descriptor for a type with generated methods only without delegation.
	// The unknown-length instances keep delegation, and a read buffer small
	// enough that the stream decoder meets open regions.
	reporter := engine.NewFailingReporter(func(issue *engine.Issue) {
		panic(fmt.Sprintf("%s in %s: %s", issue.Type, issue.TypeName, issue.Details))
	})
	eng := engine.NewEngine(
		reporter, &engine.Stats{},
		withOpts(dynssz.WithNoDelegation()),
		withOpts(dynssz.WithNoDelegation(), dynssz.WithExtendedTypes()),
		0, maxEncodingLen,
		withOpts(dynssz.WithStreamReaderBufferSize(8)),
		withOpts(dynssz.WithStreamReaderBufferSize(8), dynssz.WithExtendedTypes()),
	)
	eng.SetOracles(
		true, true,
		withOpts(dynssz.WithNoDelegation(), dynssz.WithNoFastHash()),
		withOpts(dynssz.WithNoDelegation(), dynssz.WithNoFastHash(), dynssz.WithExtendedTypes()),
	)

	return eng
}

func seedOf(data []byte) int64 {
	h := fnv.New64a()
	_, _ = h.Write(data)

	return int64(h.Sum64())
}

// byteSource is a rand.Source that hands out the bytes of a fuzz input, so the
// fuzzer steers every random choice made from it. Past the end of the input it
// continues with a generator seeded from the input.
type byteSource struct {
	data []byte
	seed int64
	tail rand.Source
}

func newByteSource(data []byte, seed int64) *byteSource {
	return &byteSource{data: data, seed: seed}
}

// Int63 returns the next 8 bytes of the input as a non-negative int64.
func (s *byteSource) Int63() int64 {
	if len(s.data) >= 8 {
		v := binary.LittleEndian.Uint64(s.data)
		s.data = s.data[8:]

		return int64(v >> 1)
	}

	if s.tail == nil {
		s.tail = rand.NewSource(s.seed)
	}

	return s.tail.Int63()
}

// Seed restarts the generator that continues past the end of the input.
func (s *byteSource) Seed(seed int64) {
	s.seed = seed
	s.tail = nil
}
