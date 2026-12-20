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

`harness` exposes the engine as three native fuzz targets. Each takes one byte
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

```bash
go run ./cmd/generate -seed 1 -extended=true
go test ./harness -run '^$' -fuzz '^FuzzDecode$' -fuzztime 5m
```

The targets work on whatever corpus is generated, and an input only means the
same thing on the same corpus. Without a generated corpus they do nothing.

`.clusterfuzzlite` at the repository root builds the three targets as libFuzzer
binaries (`fuzz_decode`, `fuzz_value`, `fuzz_walker`) in the OSS-Fuzz layout,
on a corpus generated from the fixed parameters in its `build.sh`, with a seed
corpus from `cmd/seeds`. A binary built that way reads its input in a frame: a
4-byte big-endian length `n`, then the bytes. The target gets the first
`n mod rest` of the bytes that follow, or all of them where `n` is their
count, and 30 stands in for an `n` of 0. `go run ./cmd/seeds -framed` writes
that frame; an input such a binary reports has to be taken out of it before it
is given to `go test`.
