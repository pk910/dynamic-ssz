# Differential fuzzer

The fuzzer generates a fresh Go type corpus, generates SSZ methods for it, and
then compares reflection, code generation, buffer, streaming, known-length,
and unknown-length paths over valid, mutated, and random inputs.

Valid values also run an oracle battery by default:

- a small independent SSZ encoder and hash-tree-root implementation checks the
  classic, single-dimensional subset without calling dynamic-ssz internals,
  for the SHA-256 root and the root under a second hash;
- native SHA-256 and accelerated hashing must agree;
- `SizeSSZ` must equal the marshaled length;
- `HashTreeRootWith` and repeated root calculations must agree.

The status line prints reference coverage as `ref: checked/eligible`. Skipped
schemas are visible rather than being counted as successful oracle checks. The
independent oracle deliberately skips progressive types, unions, wrappers,
multi-dimensional collections, dynamic spec expressions, and extended types;
the official `ethereum/ssz-specs` suite in `tests/sszspecs` supplies the external
oracle for progressive containers/lists/bitlists and compatible unions.

The generated corpus now includes both classic `Union` and `CompatibleUnion`
(including explicit sparse selectors), plus progressive lists of composite
elements.

Pull-request CI runs twelve 30-second rounds and regenerates the corpus between
rounds. The six minutes of actual fuzzing therefore cover twelve independent
schema universes with varied type counts, nesting depths, collection bounds,
and extended-type settings.

```bash
make fuzz DURATION=60s NUM_TYPES=100 MAX_DEPTH=4

# Differential paths only, or keep invariants but disable the reference model:
go run ./cmd/fuzz -oracles=false
go run ./cmd/fuzz -reference=false
```

## Coverage-guided targets

`harness` exposes the engine as native fuzz targets. Each takes one byte
string and panics on the first issue, so the input that reaches an issue
reproduces it:

- `FuzzDecode`: a two-byte type selector (little-endian index into the corpus
  registry, modulo its length) followed by an SSZ encoding. Reflection,
  generated code, the stream decoder and the unknown-length decoder must agree
  on the verdict and on the value.
- `FuzzValue`: the same selector followed by the random choices that fill a
  value of that type, which then runs through every encoder, hasher and oracle.
- `FuzzWalker`: the random choices that build a sequence of hash walker calls
  for the hasher and the tree builder to agree on.
- `FuzzWalkerOps`: a byte that picks the chunk size, then the hash walker calls
  themselves, each with its own lengths, limits and values.
- `FuzzSpecDecode` and `FuzzSpecValue`: `FuzzDecode` and `FuzzValue` for the
  types of the spec registry, whose sizes and limits are expressions over spec
  values. The selector is followed by a header that sets those values: a byte
  whose bits say which are defined, a byte for each of the four sizes, eight
  for each of the four limits.
- `FuzzProof`: the selector, eight bytes that pick tree nodes, and an SSZ
  encoding. The tree of the decoded value must have the root the hasher gives,
  be the same by reflection and by generated code, and prove the picked nodes.

```bash
go run ./cmd/generate -seed 1 -extended=true -spec-types 20 -large
go test ./harness -run '^$' -fuzz '^FuzzDecode$' -fuzztime 5m
```

The targets work on whatever corpus is generated, and an input only means the
same thing on the same corpus. Without a generated corpus they do nothing.

`-spec-types` generates the spec registry, and `-large` adds types with limits
of up to 2^40 and vectors of thousands of elements to the corpus registry.

`.clusterfuzzlite` at the repository root builds the targets as libFuzzer
binaries (`fuzz_decode`, `fuzz_spec_value`, ...) in the OSS-Fuzz layout,
on a corpus generated from the fixed parameters in its `build.sh`, with a seed
corpus from `cmd/seeds`. The input of such a binary is the `[]byte` argument
of the matching fuzz function, byte for byte.
