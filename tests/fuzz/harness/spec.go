package harness

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"reflect"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/tests/fuzz/corpus"
	"github.com/pk910/dynamic-ssz/tests/fuzz/engine"
	"github.com/pk910/dynamic-ssz/tests/fuzz/typegen"
)

// specHeaderLen is the length of the header that sets the spec values of an
// input: a byte whose bits say which values are defined, a byte for every size
// value and eight for every limit value.
const specHeaderLen = 1 + typegen.SpecCount + 8*typegen.SpecCount

// maxSpecSize bounds a size value. Sizes multiply through nested vectors and
// every element of a vector is encoded, so a size is a cost where a limit is
// not.
const maxSpecSize = 64

// specValues reads the spec values of a header. A value whose bit is clear is
// left undefined, so its expressions fall back to their static values.
func specValues(header []byte) map[string]any {
	specs := make(map[string]any, 2*typegen.SpecCount)

	for i := range typegen.SpecCount {
		if header[0]&(1<<i) != 0 {
			specs[typegen.SizeSpecName(i)] = uint64(header[1+i]) % (maxSpecSize + 1)
		}

		if header[0]&(1<<(typegen.SpecCount+i)) != 0 {
			specs[typegen.MaxSpecName(i)] = binary.LittleEndian.Uint64(header[1+typegen.SpecCount+8*i:])
		}
	}

	return specs
}

// selectSpecEntry splits an input into the type of the spec registry its
// selector names, the spec values of its header and the rest.
func selectSpecEntry(data []byte) (corpus.TypeEntry, map[string]any, []byte, bool) {
	entry, rest, ok := selectEntry(corpus.SpecRegistry, data)
	if !ok || len(rest) < specHeaderLen {
		return corpus.TypeEntry{}, nil, nil, false
	}

	return entry, specValues(rest), rest[specHeaderLen:], true
}

// specInstance returns an instance that resolves spec values from specs and
// reads the types of entry, by reflection alone or with their generated
// methods.
func specInstance(entry corpus.TypeEntry, specs map[string]any, reflection bool) *dynssz.DynSsz {
	opts := []dynssz.DynSszOption{dynssz.WithNoFastSsz()}
	if reflection {
		opts = append(opts, dynssz.WithNoDelegation())
	}

	if entry.Extended {
		opts = append(opts, dynssz.WithExtendedTypes())
	}

	return dynssz.NewDynSsz(specs, opts...)
}

// specTypeValid reports whether the type of entry is one under specs. A spec
// value can make it none: a size that resolves past the encodable range, an
// expression that leaves the unsigned range. Reflection refuses such a type as
// a whole and generated code only where a value reaches the part that is
// invalid, so the two are not compared on it.
func specTypeValid(entry corpus.TypeEntry, specs map[string]any) bool {
	return specInstance(entry, specs, true).ValidateType(reflect.TypeOf(entry.New())) == nil
}

// runGenerated takes value through the generated methods of a type that is
// invalid under specs, and decodes payload with them. Whatever they answer,
// they have to return.
func runGenerated(entry corpus.TypeEntry, specs map[string]any, value any, payload []byte) {
	ds := specInstance(entry, specs, false)

	_, _ = ds.MarshalSSZ(value)
	_, _ = ds.SizeSSZ(value)
	_, _ = ds.HashTreeRoot(value)
	_ = ds.UnmarshalSSZ(entry.New(), payload)
	_ = ds.UnmarshalSSZReader(entry.New(), bytes.NewReader(payload), len(payload))
	_ = ds.UnmarshalSSZReader(entry.New(), bytes.NewReader(payload), -1)
}

// SpecDecode is Decode for the types whose sizes and limits are expressions
// over spec values: a type selector, the spec values, and an SSZ encoding the
// decoders read under them.
func SpecDecode(data []byte) {
	entry, specs, payload, ok := selectSpecEntry(data)
	if !ok {
		return
	}

	if !specTypeValid(entry, specs) {
		runGenerated(entry, specs, entry.New(), payload)

		return
	}

	eng := newEngine(specs)
	eng.SetRandSource(newByteSource(nil, seedOf(data)))
	eng.FuzzEntryWithData(entry, payload)
}

// SpecValue is Value for the types whose sizes and limits are expressions over
// spec values: a type selector, the spec values, and the random choices that
// fill a value.
func SpecValue(data []byte) {
	entry, specs, payload, ok := selectSpecEntry(data)
	if !ok {
		return
	}

	if !specTypeValid(entry, specs) {
		value := entry.New()
		engine.NewFiller(rand.New(newByteSource(payload, seedOf(data)))).FillStruct(value)
		runGenerated(entry, specs, value, nil)

		return
	}

	eng := newEngine(specs)
	eng.SetRandSource(newByteSource(payload, seedOf(data)))
	eng.FuzzEntryWithValue(entry)
}

// specHeaders returns the headers a seed is written under: one that defines no
// spec value, and count that define random ones.
func specHeaders(rng *rand.Rand, count int) [][]byte {
	headers := make([][]byte, 0, 1+count)
	headers = append(headers, make([]byte, specHeaderLen))

	for range count {
		headers = append(headers, appendRandom(make([]byte, 0, specHeaderLen), rng, specHeaderLen))
	}

	return headers
}

// SpecDecodeSeeds returns inputs for SpecDecode: the encodings DecodeSeeds
// makes, of the types of the spec registry under their static values, behind
// headers that define no spec value and headers that define random ones.
func SpecDecodeSeeds(perType int) [][]byte {
	headers := specHeaders(rand.New(rand.NewSource(5)), 2)
	seeds := make([][]byte, 0, len(headers)*perType*len(corpus.SpecRegistry))

	for _, header := range headers {
		seeds = append(seeds, encodingSeeds(corpus.SpecRegistry, header, perType)...)
	}

	return seeds
}

// SpecValueSeeds returns inputs for SpecValue: perType runs of random choices
// for every type of the spec registry, under headers as SpecDecodeSeeds uses.
func SpecValueSeeds(perType int) [][]byte {
	rng := rand.New(rand.NewSource(6))

	headers := specHeaders(rng, 2)
	seeds := make([][]byte, 0, len(headers)*perType*len(corpus.SpecRegistry))

	for _, header := range headers {
		for idx := range corpus.SpecRegistry {
			for range perType {
				seed := binary.LittleEndian.AppendUint16(make([]byte, 0, selectorLen+specHeaderLen+256), uint16(idx))
				seeds = append(seeds, appendRandom(append(seed, header...), rng, 256))
			}
		}
	}

	return seeds
}
