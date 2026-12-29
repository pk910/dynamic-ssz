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
- `HashTreeRootWith` and repeated root calculations must agree;
- the proof trees that `GetTree` and generated code build must have the hash tree
  root of the value and the same shape, under SHA-256 and under a hash of another
  chunk size.

The tree check covers every schema of the corpus; the status line prints it as
`tree: mismatches/compared`, where compared counts the pairs of trees that were
walked node by node. A value over a limit has no tree and is not counted.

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
