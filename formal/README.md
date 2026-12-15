# Formal verification of dynamic-ssz

Machine-checked models of SSZ for the types dynamic-ssz encodes, the
official Lean specification they are anchored on, an executable model of the
incremental and async hasher, and the differential links that tie the Go
code to all of them.

Two kinds of evidence are combined, and the difference matters:

* **Proved** (Lean 4, no `sorry`, standard axioms only, checked by
  `audit-axioms.sh`): properties of models — per-type codecs, EthLib's
  generic theorems instantiated per type, the layout of every certified
  Ethereum type against EthLib's own consensus containers, and the
  merkleization laws the hasher relies on.
* **Linked** (Go tests against the compiled models): the Go code itself —
  both engines on every public API path, and the hasher state-for-state.
  No deductive Go verifier accepts `reflect`/`unsafe`, so the link is
  permanent, not a stopgap. Its strength is itself measured
  (`mutation/`).

## Layout

```
formal/
  lean/                    in-house model (core Lean 4, no Mathlib)
    SszCert/Basic … Bitvector, Schema, VarList, FixedSeq, Boolean
                           the SSZ wire disciplines and their proofs
    SszCert/Codec.lean     Codec structure with proof fields; combinators for
                           every SSZ shape (containers, lists, vectors,
                           bitfields, CompatibleUnion, progressive types)
    SszCert/Extended.lean  dynamic-ssz extended types: classic Union (None
                           variant), optional, big.Int (signed ints and floats
                           certify as uintN over their bit pattern)
    SszCert/Merkle.lean    merkleization (bounded, progressive, mix-ins, trees)
    SszCert/Certified.lean generated: the harness types (70)
    SszCert/Eth.lean       generated: the Ethereum types, per preset (204)
    SszCert/Hasher/Model.lean  executable model of hasher.go/async.go
    SszCert/Hasher/Spec.lean   merkleization generic in the hash + laws
    SszCert/Hasher/*.lean      the hasher proofs, ending in Tree.lean (run_stree)
    Main.lean              ssz-oracle (verdicts, canonical re-encoding, roots)
    HasherModel.lean       hasher-model (replays hasher calls, prints state)
  spec/                    anchoring on ethereum/EthLib (Mathlib-backed proofs)
    SszSpec/Certified.lean, Eth.lean          generated EthLib declarations
    SszSpec/Theorems.lean, EthTheorems.lean   EthLib's theorems per type
    SszSpec/EthCross.lean  layout = EthLib's typed consensus container
    SszSpec/Layout.lean    layout equality (names ignored)
    SszSpec/WellFormed.lean  ssz_wf: the one place well-formedness is evaluated
    Main.lean              ssz-spec-oracle (verdicts, roots, branches, multiproofs)
  certify/                 dynssz-certify (go/types descriptors, as dynssz-gen)
  certify/certlib/         descriptor → Lean term translation (shared)
  harness/                 the differential links (own Go module)
  harness/typegen/         the type-shape grammar: every kind, representation
                           and size class; the staged enumeration; the
                           declaration each shape is meant to have
  harness/corpus/          the generated type corpus of the generic link
                           (gen-corpus + dynssz-gen; not committed)
  mutation/                planted bugs the links must catch, and their runner
  certify.sh               regenerates harness methods + certificates (CI: no diff)
  corpus.sh                generates the corpus of a stage and links it
  audit-axioms.sh          enforces standard axioms for every theorem
```

## What is proved

**Per certified type, in the in-house model** (`lake build` in `lean/`):
decode-canonicity with no side conditions (every accepted byte string is
exactly the encoding of its value — ghost gaps, non-minimal offsets,
padding bits, missing bitlist sentinels, trailing bytes, non-minimal
big.Int magnitudes, stray bytes after an absent optional: all impossible),
roundtrip, and tree/root agreement (the explicit tree a `GetTree` walk sees
hashes to the direct root). The extended types are certified here only:
nothing in EthLib defines them.

**Per certified type, in the official specification** (`lake build
SszSpecTheorems` in `spec/`): the declaration's well-formedness, then
EthLib's codec canonicality, roundtrip, injectivity, decode admissibility,
root totality and Merkle-branch correctness instantiated for it.

**Ethereum types against EthLib's consensus containers**
(`SszSpec/EthCross.lean`, 598 theorems): for every Go mirror of
`tests/spectests` (phase0 to gloas) under both presets, the declaration
dynamic-ssz derives from the Go struct tags and the preset's spec values
has the layout of EthLib's own definition of that container at that preset
and fork. This is independent of dynamic-ssz's reading of its tags. Two
equivalences are admitted, with justification in `Layout.lean`: byte-aligned
bitvectors equal byte vectors, and outside list/vector elements `uintN`
equals `ByteVector[N/8]`. 18 theorems prove a divergence instead (see
Findings).

**Hasher, generic in the hash** (`SszCert/Hasher/`, on the executable model
of `hasher.go`/`async.go` that the Go hasher is held to call by call):

* `Spec.lean`: the bounded Merkle root and its laws (pairing, zero
  expansion, zero padding, chunk levels, exact reductions, `getDepth`,
  `merkleizeImpl` = bounded root at the depth of its limit).
* `run_stree` (`Tree.lean`): for every tree of calls the engines make for a
  value — binary, non-incremental (`TreeTypeNone`), `Index` and progressive
  (EIP-7916) scopes nested to any depth; leaves; `Collapse` hints anywhere,
  each synchronous or asynchronous; children closed with `Merkleize`
  (parked in an incremental or progressive parent's deferred run exactly
  when Go defers them), `MerkleizeWithMixin`, `MerkleizeProgressive`,
  `MerkleizeProgressiveWithMixin` or `MerkleizeProgressiveWithActiveFields`
  — `HashRoot` returns the root the SSZ specification assigns (bounded,
  mixed-in, or progressive merkleization: `progRoot` in `Spec.lean`), and
  none of the model's protocol checks fires: no hole is read or moved before
  its drain, no scratch write lands on a live chunk, no impossible state is
  reached. Covered: batch collapse, `precollapseCapRun` (background cap
  jobs, ring-full drains), deferral (`pendStart/pendCount`, padding to the
  subtree width including its bit trick), `flushPending` synchronous and
  asynchronous (binary and progressive rounds), `collapseAllDepths`, the
  progressive rounds (Go's depth-greedy group count, background group
  jobs, compaction, the pre-collapse at high levels), the drains before
  every close, and `collapseProgressiveLayer`. Generic in the hash, for any
  thresholds with `ParamsOK` (Go's production constants and the
  `dynssz_smallhash` ones are shown to satisfy it).
* Structure: `Binary`/`Async`/`Close`/`Walk` (one binary scope), `Defer`/
  `Flush`/`Scope`/`Nested` (deferred runs, nesting), `Sim` (a progressive
  scope's roots moved into a passive scope below, so the binary lemmas
  apply to its region), `Prog`/`ProgOps` (progressive scopes), `Tree` (the
  grammar with every scope kind).
* Model restatements: to make the model provable, several functions were
  restated as top-level definitions (`flushPending`, the progressive
  collapse and close, the cap rounds, the batch rounds); each restatement
  was re-validated against the Go hasher with the trace test. One changed
  behaviour: a progressive round now re-reads the scope after its group
  job's enqueue, as Go (which updates its buffer in place) does.
* Not covered: misuse (a close that does not fit the scope, chunks beyond a
  mix-in's limit), which Go reports as an error.
* The queued hasher (deferred small values and climbs, PR 292):
  `Hasher/ModelQ.lean` is the model with the three queues — a small put
  (33..128 bytes) or a closed list's climb and length mix-in leaves a
  one-chunk hole and queues its value; the queues are flushed at exactly
  Go's points (per-queue thresholds, before an error is recorded, before
  `HashRoot`, before a synchronous flush, before any read or move of a
  region reaching below `queuedEnd`, and when a run handed to a job crosses
  them; entries behind a reduced run travel with it or are shifted). The
  decisions that depend on the runners' progress (drain, inline, job) are
  an explicit input, so the model is stated for every interleaving.
  `Hasher/Lazy.lean` relates it to the eager model above: a lazy state
  whose holes are filled is an eager state (`toEager`); `toEager_flushQueued`
  proves the flush is the identity on that view and keeps both errors, and
  `step_sim` is proved for `index`, `leaf` and the small put (`leafSmall`:
  hole, queue entry, possible flush, fresh ids); the other operations are
  one stated obligation (`step_sim_rest`, `sorry`, reported by
  `audit-axioms.sh`). The model's fidelity to Go is held by the trace link
  and the queue mutants (`mutation/mutants-pr292.json`).

## What is linked

`harness/` (Go module; `go test` with the oracles built):

* **The generic link (`corpus.sh`).** The spec oracle takes a declaration
  at run time (`T <name> <json>`, the JSON spelling of the ssz-specs
  conformance vectors) and evaluates `Desc.wellFormed` before answering for
  it, so a type needs no certificate file: EthLib's theorems are generic in
  the declaration. On that, `typegen` enumerates the shape space instead of
  a hand-picked zoo — stage 1: every leaf shape as a root type (every kind
  dynamic-ssz encodes, in every Go representation — arrays, slices with
  `ssz-size`, strings, `[2]uint64` words, pointer elements, dimension tags —
  at every size class the engines special-case: byte, chunk, power-of-two
  chunk and 256-chunk boundaries, aligned and unaligned bit widths, static
  and spec-parametric sizes, bounded and unbounded); stage 2: every child
  class under every parent context (container alone / between fixed fields /
  after a variable field, progressive container, vectors of three
  representations, lists with small, huge and spec-parametric limits,
  progressive list, both unions, optional, optional-list, wrapper); stage 3:
  the properties a type inherits from below (variable size, spec-parametric
  size) through every pair of parents; `random`: shapes drawn from the same
  grammar at depth 4+. Each generated type comes with the declaration it is
  *meant* to have, computed from the shape alone, and both descriptor
  builders of dynamic-ssz (reflection, and go/types as dynssz-gen uses)
  must derive exactly that declaration from the generated struct tags —
  the tag language, checked generically. Every type is then linked as the
  certified ones are (values, mutations, limit probes; verdicts, bytes,
  roots, branches, multiproofs; every API path of both engines). Shapes the
  specification forbids but dynamic-ssz accepts are declared as such: the
  oracle must refuse them (`ILLFORMED`). The in-house oracle takes
  declarations at run time as well (`SszCert.Declare`: a codec is built from
  the proof-carrying combinators, so it carries the theorems), and every
  corpus type — the extended shapes included, which have no specification —
  is linked to it on verdicts and roots; for spec-defined shapes the two
  formalizations' roots must agree. Further stages: `deleg` (method-less
  wrappers of every stage-1 root, which the engines walk by reflection and
  reach through delegation), `rec` (recursive shapes — cycles through
  lists, progressive lists, optionals, optional-lists and a second
  container — linked by the unrolling at each value's depth, with the
  nesting bound checked), `views` (two schema views of every container
  root of stages 1 and 2, serialized through `WithViewDescriptor` with
  generated view methods and by reflection), and `random`. Over every
  stage: both engines on every API path, the generated methods called
  directly, writers and readers that fail halfway, verbose and stream-capped
  engines, misuse values (nil roots, over-limit lists, long slice vectors
  and bit lists), and treeproof's public tree builders over the chunks of
  basic collections. Library defects the corpus finds are listed in the
  verification project's ISSUES.md and gated as known issues until fixed.

* **Any hash algorithm (PR 288).** Both models are stated for an
  arbitrary compression function: `SszCert` reads the parent hash from a
  `Merkle.HashAlg` instance (no theorem unfolds it, so every certificate
  and combinator theorem holds for each instance), and EthLib's
  merkleization takes a `Hasher` (its proof walk and branch verification,
  written for SHA-256, are restated with the hasher threaded through in
  `SszSpec.Hashed`, and under `sha256-generic` every answer of the copies
  is checked against the originals). Both oracles take `A <algorithm>` and
  answer the following requests under it: `sha256`, `sha256-swapped`
  (SHA-256 over the children in swapped order — a synthetic second
  algorithm sharing no node or zero root with the default, so a place that
  still hashes with SHA-256 diverges at once) and `keccak256` (an in-house
  Keccak-f[1600] in the certified model, EthLib's in the specification,
  keccaktree on the Go side). `SSZ_ALGORITHMS` runs every link under the
  listed algorithms: the engines take the algorithm as a call option
  (`WithHashAlgorithm`), as an instance default (`WithDefaultHashAlgorithm`)
  and in a caller-supplied walker, `GetTree`, `Prove`/`ProveMulti`,
  `VerifyProof`/`VerifyMultiproof`, `Compress`/`Decompress` and the
  deprecated tree builders take it through `treeproof.WithAlgorithm`, and
  the generated `HashTreeRootWith`/`HashTreeRootWithDyn` walk under the
  walker's algorithm; a walker of another algorithm than the call names is
  refused, a branch of another algorithm does not verify under SHA-256, and
  a call option is honoured over the instance default. Two corpus stages
  cover the rules the PR adds: `hash` declares every leaf with
  `ssz-hash:"keccak256"` as a root (the plain calls, `GetTree`, an instance
  with another default and the generated argument-less methods answer the
  keccak256 model root; a call option or a walker naming SHA-256 answers the
  SHA-256 root), as a field of a plain container (a nested declaration is not
  used: a tree has one hash), on a view type over a plain root and on a plain
  view over a declaring root (the view type's declaration is read first, then
  the data type's), and under an unregistered name (`ErrInvalidTag`);
  `legacy` puts every leaf behind a type offering only an argument-less
  `HashTreeRoot`: hashed through it under SHA-256, refused under keccak256
  with `ErrHashAlgorithmMismatch` by both engines unless the leaf's root
  takes no hashing (`RootIsChunk`: a basic value, a vector of basic values or
  a bitvector of up to 32 bytes — the engines' predicate is checked against
  the intended one on every leaf) or the leaf is spec-parametric (its static
  methods are not used). `TestAlgorithmProperties` holds the
  `hasher.Algorithm` handle to its zero-root chain, its families
  (`Compatible`), its identity per function value, its names and the
  reference pair hashes of Keccak-256.
* **Every public API path, both engines.** `MarshalSSZ`, `MarshalSSZTo`,
  `MarshalSSZWriter` (also with a one-byte writer), `SizeSSZ`,
  `UnmarshalSSZ`, `UnmarshalSSZReader` with known and unknown size and with
  one-byte reads, tiny stream buffers, `HashTreeRoot` with synchronous and
  asynchronous hashing, the native sha256 backend, `GetTree`, and
  `treeproof.Prove`/`ProveMulti` cross-verified with EthLib's
  `buildProof`/`buildMultiproof`. All must agree with each other and with
  the model's verdict, canonical bytes and root.
* **Values** are drawn from the reflection engine's own type descriptor,
  biased to length boundaries (empty, one, limit−1, limit, chunk and
  power-of-two-chunk boundaries, the 256-chunk batch, progressive group
  sizes), and mutated (truncation, extension, bit flips, insertions,
  element-wide appends and drops). Every list and bitlist type with a limit is
  also probed deterministically at limit−1, limit and limit+1 elements, so
  an off-by-one limit check cannot survive on an unlucky seed.
* `TestOracleLink`, `TestSpecLink`: the 70 harness types against both
  models. `TestExtendedEdgeCases`: handcrafted non-canonical encodings of
  the extended types. `TestHasherAPILink`: the public helpers no engine
  calls (`PutBitlist`, `PutUint64Array`, `PutRootVector`, …).
* `TestEthLink`: every consensus-spec-tests `ssz_static` case through every
  path, against pyspec's recorded root and both models (three independent
  anchors), plus generated values and mutations of every Ethereum type.
* `TestRuntimeCertificatesAgree`: every certificate written again from the
  reflection engine's runtime descriptor must equal the go/types one — the
  two descriptor builders of dynamic-ssz agree.

`hasher/formal_trace_test.go` (`TestFormalTrace`): random walks of hasher
calls (nested binary, none, progressive, packed and legacy scopes, uniform
element runs that defer into their parent, Collapse hints anywhere, async
hashing switched per call, partial packed chunks) run on the real hasher
and on the Lean model, and after **every call** the complete reduction
state is compared: per scope its progressive roots and level, every node
with its depth, the counted prefix, the deferred run and the tail, and the
in-flight jobs with their hole positions, and the queued reductions with
their holes. The decisions enqueue takes that depend on the runners'
progress (drain the oldest job, reduce inline, hand to a job) are recorded
by a hook and handed to the model with the operation, or drawn by a policy
so that every ordering is sampled; `appendRuns` (content wider than a job
buffer opening a packed scope) is covered with its decisions routed to the
model's collapses. The model flags a hole read or
moved before its drain and a scratch write over a live chunk. The
`dynssz_smallhash` build tag shrinks the thresholds (`hasher/params*.go`)
so that every batching and async path is reached; production thresholds
run as a second pass.

`mutation/run.py` plants each bug of `mutation/mutants.json` (or of the
file `MUTANTS` names, e.g. `mutants-pr292.json`: the queue's flush points,
hole shifts and carry split) (decoders,
generated code, hasher batching, progressive consumption, deferred runs,
mixins, async root compatibility and pre-collapse, proof generation) in a
copy of the tree and requires the links to kill it.

## Results (2026-11-08, dynamic-ssz v1.4.0 + this branch)

* Proofs: 213 in-house per-type theorems (harness) + 612 (Ethereum), 441 +
  1428 EthLib instances, 598 cross-check theorems, 459 hasher theorems
  (17 modules, ending in `run_stree`); all on standard axioms.
* Harness link: 70 types × every path, both models — zero divergences.
* Hasher trace: 3 seeds × 3000 walks (2.3 M calls) with small thresholds and
  30 walks (268 k calls) at production thresholds — zero divergences.
* Ethereum link, all forks, both presets (consensus-spec-tests
  v1.7.0-beta.4): 10,185 cases replayed through every path against pyspec's
  roots, 10,145 of them also through both models; 14,850 generated values
  with mutations; 106,575 Merkle branches and 14,850 multiproofs
  cross-verified with EthLib — zero divergences.
* Mutation testing: all 16 catalogued mutants killed.
* Generic corpus (2026-11-28, master merged, 16-core run): stage 1 180/180
  types — 20,828 values rooted, 74,603 branches, 14,639 multiproofs, 25,092
  refusals agreed, 9,500 tree-builder trees; stage 2 761/761 — 21,410 values,
  120,316 branches; stage 3 988/988 — 14,142 values, 97,416 branches; deleg
  360/360 — 16,290 values, 58,196 branches; views 95 roots / 190 views —
  3,872 values; random 50/50 — 2,355 values; rec 8 roots by unrolling.
  Ethereum link: mainnet 1,455 cases + 7,325 generated values (52,566
  branches), minimal 8,730 cases + 7,525 values (54,021 branches). Zero
  divergences beyond the gated findings L7, L9. The same matrix
  against the head of #288 merged with this branch gives the same result.
* Under every algorithm (sha256, sha256-generic, sha256-swapped, keccak256;
  2026-11-28, #288 merged): stage 1 180/180 — 83,445 values rooted, 299,173
  branches, 58,775 multiproofs, 9,500 tree-builder trees; deleg 360/360 —
  64,608 values, 230,893 branches; views 95 roots — 15,355 values; random
  50/50 — 9,375 values; Ethereum link mainnet 5,820 cases + 29,300 generated
  values (210,586 branches), minimal 34,920 cases + 30,100 values (216,318
  branches); stage 2 761/761 under each of sha256-generic, sha256-swapped and
  keccak256 (10,7xx values, ~60,000 branches each); stage 3 988/988 under
  each of the four algorithms (9,4xx values, ~65,000 branches each); stage
  hash 385 types
  and stage legacy 179 types at 20 values each (every precedence rule and
  every intended refusal). The certified types at full check counts under
  all four algorithms: inline 31,954 values rooted, 142,341 branches,
  22,140 multiproofs; spec link 12,600 vectors × 4; in-house link 14,227
  vectors × 4; random shapes from eight seeds (2–9) under each algorithm,
  ~2,300 values and ~15,000 branches per job, values beyond 256 KiB held to
  the engines alone. Zero divergences; no defect of #288 found.

## Findings

* **Minimal-preset `committee_bits` (consumer type annotations; closed by
  #273).** The Electra+ `CommitteeBits` of `tests/spectests` and of
  `ethpandaops/go-eth2-client` was tagged `bitfield.Bitvector64
  dynssz-size:"MAX_COMMITTEES_PER_SLOT/8"` without a bitvector type or bit
  size, so dynamic-ssz read it as a byte vector; under the minimal preset
  (`MAX_COMMITTEES_PER_SLOT = 4`) that is one byte whose four padding bits
  went unchecked, where the specification has `Bitvector[4]`. `EthCross.lean`
  proved the 18 affected declarations to differ from EthLib's; since #273
  declares the field `ssz-type:"bitvector" dynssz-bitsize:"MAX_COMMITTEES_PER_SLOT"`
  it proves them equal.
* **(Retracted.)** A report that generated decoders skip the padding-bit
  check of a spec-sized bitvector came from a stale, gitignored
  `tests/spectests/codegen/gen_ssz.go` on the machine running the Ethereum
  link; freshly generated code checks the padding bits on both decoders.
  The link is run against freshly generated spectests code
  (`tests/spectests/codegen/generate.sh`), as CI does.
* **Generated and reflection code pad a short slice-vector of optionals
  differently (L10; fixed by #291).** A slice-backed vector shorter than declared is
  zero-padded; for optional (and optional-list) elements the generated code
  pads with absent optionals, reflection with present zero values, so one
  value has two encodings. Found by the corpus misuse stage; gated.
* **dynssz-gen is not idempotent in one run.** It analyses the package
  including its own previous output, and the methods found there change the
  analysis of other types: from scratch the harness output takes four runs
  to reach its fixed point. `certify.sh` iterates to it.

## Trust base

The descriptor → term translation in `certify/certlib` (cross-checked: both
descriptor builders, and the Ethereum layouts against EthLib); the link's
coverage (measured by mutation testing); the hasher model's fidelity to
`hasher.go`/`async.go` (held by the call-by-call trace link, which also
re-validated every restatement made for the proofs); SHA-256 and the SIMD backend
(exercised by every root comparison, never verified); Lean's kernel and
compiler; the Go toolchain.

## Not covered

* `custom` types (user-written methods): no semantics to certify.
* Recursive types: a certificate is a finite term; the depth-bounded
  unrolling (`WithMaxNestingDepth`) would match the implementation.
* Spec-parametric sizes are certified per resolved preset (mainnet and
  minimal for the Ethereum types).
* The Go source of the generated methods is linked, not proved (Grackle-
  style translation validation would be the next rung).

## Usage

```bash
./formal/certify.sh                                  # regenerate everything
(cd formal/harness && FORMAL_UPDATE=1 go test -run 'TestEthCertificatesFresh|TestEthCrossCheckFresh' .)
(cd formal/lean && lake build)                       # in-house proofs + oracles
(cd formal/spec && lake exe cache get && lake build && lake build SszSpecTheorems)
(cd formal/harness && go test -run 'TestOracleLink|TestSpecLink|TestExtendedEdgeCases|TestHasherAPILink' .)
SSZ_ALGORITHMS=sha256,sha256-generic,sha256-swapped,keccak256 go test -run 'TestSpecLinkInline|TestOracleLink|TestSpecLink' ./formal/harness/
./formal/corpus.sh hash,legacy                        # ssz-hash declarations, legacy children
HASHER_TRACE_WALKS=3000 go test -tags dynssz_smallhash -run TestFormalTrace ./hasher/
(cd tests/spectests/codegen && ./generate.sh)       # fresh generated code for the Ethereum types
CONSENSUS_SPEC_TESTS_DIR=… go test -run TestEthLink ./formal/harness/   # tests/spectests/setup_test_data.sh
python3 formal/mutation/run.py
```

To certify your own types: `go run ./formal/certify -package <pkg> -types
A,B -output <lean file> [-spec-output <file> -spec-theorems <file>]`, then
`lake build` the packages.
