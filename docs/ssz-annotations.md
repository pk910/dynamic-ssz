# SSZ Annotations

Dynamic SSZ uses struct tags to control SSZ encoding behavior. This guide covers all available annotations, how static and dynamic tags interact, and the expression language.

## Tag Overview

| Tag | Purpose | Example |
|-----|---------|---------|
| `ssz-size` | Fixed size for bytes/strings | `ssz-size:"32"` |
| `ssz-max` | Maximum size for dynamic types | `ssz-max:"1024"` |
| `ssz-type` | Explicit type specification | `ssz-type:"uint256"` |
| `ssz-bitsize` | Bit-level size for bitvectors | `ssz-bitsize:"12"` |
| `ssz-index` | Field index for progressive containers | `ssz-index:"0"` |
| `ssz-hash` | Hash algorithm of a type's own tree (type annotation) | `ssz-hash:"sha256"` |
| `dynssz-size` | Dynamic size with expressions | `dynssz-size:"EPOCH_LENGTH*32"` |
| `dynssz-max` | Dynamic maximum with expressions | `dynssz-max:"VALIDATOR_REGISTRY_LIMIT"` |
| `dynssz-bitsize` | Dynamic bit size for bitvectors | `dynssz-bitsize:"COMMITTEE_SIZE"` |

### Size Limit

SSZ offsets are 32-bit, so every size the library describes is bounded to
2^32-1 bytes (or the host's `int` where that is narrower): a declared or
spec-resolved size, a vector's length and byte size, a container's fixed
section and a delegated sizer's result past the limit are refused at type
analysis and at spec resolution, in both engines. A vector of variable-size
elements leads with one 4-byte offset per element inside its fixed section, so
its length is bounded to a quarter of the limit. Sizes derived from data are
bounded by the memory that holds the value.

## Static and Dynamic Tags

### How They Work Together

The `ssz-*` and `dynssz-*` tags are designed to be used in combination. The static tag provides a default value, and the dynamic tag overrides it when the referenced spec value can be resolved.

```go
type State struct {
    // ssz-max: static fallback (used when VALIDATOR_REGISTRY_LIMIT is not in specs)
    // dynssz-max: resolved at runtime from spec values (overrides ssz-max when available)
    Validators []Validator `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
}
```

**Resolution order:**
1. Parse the `ssz-*` tag to get the static default
2. Parse the `dynssz-*` tag and attempt to resolve the expression
3. If the expression resolves successfully, override the static value
4. If the expression cannot be resolved (spec value not provided), keep the static default

This design allows the same type definitions to work across different configurations. For example, Ethereum types can use mainnet defaults in `ssz-max` while allowing `dynssz-max` to adapt to minimal or custom presets.

**Recommended usage**: Always provide both tags for fields that need dynamic sizing:

```go
type BeaconBlockBody struct {
    Attestations []Attestation `ssz-max:"128" dynssz-max:"MAX_ATTESTATIONS"`
    Deposits     []Deposit     `ssz-max:"16"  dynssz-max:"MAX_DEPOSITS"`
}
```

If you only use `dynssz-max` without `ssz-max`, the field has no fallback: a spec that does not
define the value leaves the type asking to be bounded by a number nobody supplies, which is
reported when the type is analyzed rather than silently encoding as something else.

### Annotation Locations

#### Struct Field Tags (Standard)

The standard way to annotate SSZ fields is through Go struct tags:

```go
type BeaconState struct {
    Validators []Validator `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
}
```

#### Type Annotations with `sszutils.Annotate[T]()` (Non-Struct Types)

For top-level non-struct type definitions (e.g., named slices, arrays), Go does not allow struct tags. Use `sszutils.Annotate[T]()` to register SSZ annotations:

```go
import "github.com/pk910/dynamic-ssz/sszutils"

type Blobs []*Blob
var _ = sszutils.Annotate[Blobs](`ssz-max:"4096"`)

type BlobKZGs [][48]byte
var _ = sszutils.Annotate[BlobKZGs](`ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`)
```

The tag string uses the same `key:"value"` syntax as Go struct field tags. All SSZ tags are supported.

**How it works:**
- `Annotate[T]()` registers the tag string in a global registry at package init time
- Both the code generator and the runtime reflection path read from this registry
- The code generator discovers `Annotate` calls by scanning the source of every package it loads, the generated package and its whole import graph plus separately loaded view packages, and merges them in initialization order, as the runtime registry does

**Important:**
- Call `Annotate[T]()` at package level (in a `var` block or `init()` function) so the annotation is registered before any SSZ operation
- The tag string must use the exact struct tag format with quoted values: `ssz-max:"4096"`, not `ssz-max:4096`
- When a struct field uses an annotated type but also has its own field tags, the field tags take precedence key by key, and the field is then processed inline rather than through the type's own SSZ methods. A field tag that repeats the annotation's values changes nothing, and neither does an `ssz-type` that names, in every dimension, the SSZ type the Go type and its element types resolve to on their own (a well-known mapping, such as `uint256` for `uint256.Int`, or the Go kind): the type's declaration and methods stay in charge

## Size Annotations

### Multi-dimensional Syntax

All size and maximum annotations support comma-separated values for nested arrays:

```go
type MultiDimensional struct {
    Grid   [][]byte   `ssz-size:"8,16"`    // 8 rows, 16 bytes each
    Matrix [][]uint32 `ssz-max:"100,256"`  // max 100 rows, max 256 per row
    Data   [][]byte   `dynssz-size:"ROWS,COLS"`
}
```

### The `?` placeholder

A dimension can be written as `?` instead of a value. It does not mean "leave
this one alone" — it is a declaration in its own right:

| Tag | `?` means |
|-----|-----------|
| `ssz-size` / `dynssz-size` | the dimension is **dynamic** — a list, not a vector |
| `ssz-max` / `dynssz-max` | the dimension is **unbounded** — no limit |

Two rules follow from that, and both are enforced when the type is analyzed:

**A dimension must be declared the same way by a tag and its dynamic
counterpart.** `?` in one and a value in the other describes two different types
— a list and a vector, or a bounded and an unbounded list — and the field would
encode differently depending on which tag was consulted:

```go
// Rejected: dimension 0 is a 2-vector to ssz-size and dynamic to dynssz-size.
Bad  [2][]byte `ssz-size:"2,6" dynssz-size:"?,COLS"`

// Correct: repeat the static length; only dimension 1 is spec-driven.
Good [2][]byte `ssz-size:"2,6" dynssz-size:"2,COLS"`

// Rejected: dimension 0 has a limit statically but none dynamically.
Bad2 [][]uint64 `ssz-max:"16,8" dynssz-max:"?,ROW_LIMIT"`

// Correct: the placeholders line up, so dimension 0 is unbounded either way.
Good2 [][]uint64 `ssz-max:"?,8" dynssz-max:"?,ROW_LIMIT"`
```

**A number in the dynamic tag repeats the static value.** The dynamic tags name
spec values; a number in one only fills a dimension the static tag already
sizes, as the `2` in `Good` above does. A number that differs from the static
tag is rejected: the static value is what a fastssz-style method baked in, and
a dimension the tag pair disagrees on would be served with either value
depending on the path taken.

```go
// Rejected: the literal contradicts the static limit.
Bad3 []uint64 `ssz-max:"4" dynssz-max:"2"`

// Rejected: the placeholder promises a spec value, and a number is not one.
Bad4 []uint64 `ssz-max:"0" dynssz-max:"2"`
```

**A dimension that is `?` to both families is an unbounded list.** `ssz-size:"?"`
with `ssz-max:"?"` says dynamic and unbounded, which is what leaving both tags
off says. `ssz-max:"0"` spells the same thing explicitly: a zero limit means
no limit. All three forms encode identically and have a hash tree root only
under [extended types](extended-types.md#unbounded-lists-and-bitlists), since
`List[T, N]` needs its `N` to merkleize (see
[lists without a limit](supported-types.md#lists-without-a-limit)).

A `dynssz-max` next to the zero declares intent to bound at runtime, so a spec
value that is missing (or resolves to zero) stays an error there — a missing
limit must not silently un-bound the list. Spell explicit unboundedness
without a `dynssz-max`.

Use `ssz-max:"empty"` for a list or bitlist that must have zero elements.
This also works for progressive lists and bitlists. The field stays
variable-size, and an empty value keeps its wire encoding. Do not declare
a concrete size or `dynssz-max` for the same dimension. `ssz-max:"0"` is the
placeholder described above and states no limit.

Writing `?` is often the only way to reach a dimension further in, because the
tags are positional. A dimension whose length comes from its Go type has to be
skipped in both families to leave room for the ones that need a length and a
limit:

```go
// A 2-vector of List[8] of Vector[4]uint8. Dimension 0 is `?` to both families
// because the array type already gives it a length.
Grid [2][][]byte `ssz-size:"?,?,4" ssz-max:"?,8"`
```

`optional-list` keeps its outer cap of one and passes size and max hints to
its element. For example, `ssz-max:"empty"` on a `*[]byte` tagged
`ssz-type:"optional-list,list"` bounds the pointed-to list, not the wrapper.

### ssz-size

Specifies a fixed size for variable-length types, turning them into SSZ vectors.

**Applies to**: `[]byte`, `string`, and nested slices

```go
type Data struct {
    Hash []byte `ssz-size:"32"`    // fixed 32-byte vector
    Name string `ssz-size:"64"`    // fixed 64-byte string (null-padded)
    Grid [][]byte `ssz-size:"8,16"` // 8 rows, 16 bytes each
}
```

A value shorter than the declared length is zero-padded: the elements it does
not hold are the zeros the vector is defined to contain. That is what lets a
zero value encode at all — an empty slice in a vector field is the all-zero
vector rather than a missing one, so `Block{}` serializes. Strings are
null-padded the same way.

A value *longer* than the declared length is rejected rather than truncated,
since encoding it would drop data. Decoding always yields the full length, so a
short slice does not come back unchanged — what is encoded is the vector, not
the slice handed to it.

On a Go *array* the declared length wins, and it may be shorter than the array.
This is what lets one Go type serve several presets: an array sized for the
largest one carries a shorter vector where the spec resolves smaller. Only the
declared elements are encoded, and decoding fills only those, so anything the
caller left in the tail stays as it was and a Go value does not survive a round
trip through a vector shorter than its array. A declared length *longer* than
the array is rejected, since the array cannot hold it.

```go
Roots [8192][32]byte `ssz-size:"64,32" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT,32"` // 64 of 8192 encoded
```

A dimension is either fixed or variable, so `ssz-size` and `ssz-max` cannot
disagree about the same one — a fixed length has no capacity left to bound, and
declaring a *different* limit for it is rejected. A limit *equal* to the fixed
length is accepted: it states what the type already says, and tags being
positional, the common spelling that bounds an outer list repeats the inner
vector's length in both families. The tags combine freely across *different*
dimensions, which is the usual shape for a list of fixed-size elements:

```go
Roots   [][32]byte `ssz-size:"?,32" ssz-max:"64"`     // up to 64 roots, 32 bytes each
Commits [][48]byte `ssz-size:"?,48" ssz-max:"4096,48"` // same, with the inner 48 repeated
Bad     []byte     `ssz-size:"32" ssz-max:"64"`       // rejected: fixed at 32, bounded at 64
```

### dynssz-size

Dynamic size using runtime expressions. Used alongside `ssz-size`:

```go
type Dynamic struct {
    Data   []byte `ssz-size:"32" dynssz-size:"CHUNK_SIZE"`
    Buffer []byte `ssz-size:"256" dynssz-size:"SLOT_SIZE*EPOCH_LENGTH"`
    Matrix [][]byte `ssz-size:"8,16" dynssz-size:"ROWS,COLS"`
}
```

## Bit Size Annotations (Bitvectors)

The `ssz-bitsize` and `dynssz-bitsize` annotations specify size in **bits**. These are for bitvectors where the exact bit count matters for padding validation.

When a bitvector's bit count is not a multiple of 8, the remaining bits in the last byte are padding. Per the SSZ spec, these padding bits must be zero. Using bitsize annotations enables this validation during unmarshaling.

### ssz-bitsize

```go
type Attestation struct {
    // 12-bit bitvector in 2 bytes; bits 12-15 validated to be zero
    CommitteeBits [2]byte `ssz-type:"bitvector" ssz-bitsize:"12"`

    // 64-bit bitvector: byte-aligned, no padding validation needed
    Flags [8]byte `ssz-type:"bitvector" ssz-bitsize:"64"`
}
```

### dynssz-bitsize

Dynamic bit size using runtime expressions:

```go
type DynamicAttestation struct {
    CommitteeBits []byte `ssz-type:"bitvector" ssz-bitsize:"12" dynssz-bitsize:"COMMITTEE_SIZE"`
    SyncBits      []byte `ssz-type:"bitvector" ssz-bitsize:"512" dynssz-bitsize:"SYNC_COMMITTEE_SIZE"`
}
```

A dimension has one unit. Pair `ssz-bitsize` with `dynssz-bitsize` and `ssz-size` with `dynssz-size`; mixing the two families on the same dimension (for example `ssz-bitsize:"12" dynssz-size:"X"`) is rejected by both the reflection engine and the code generator.

The static tag is the fallback when the spec value is not defined. Without one, a Go array falls back to its own length in bits; a slice has no length to fall back to, so the reflection engine rejects the type.

## Maximum Size Annotations

### ssz-max

Specifies the maximum element count for dynamic lists. Required for secure hash tree root computation.

**Note on bitlists**: For bitlist types, `ssz-max` specifies the maximum number of **bits**, not bytes. This is consistent with the SSZ specification.

```go
type Container struct {
    Validators    []Validator `ssz-max:"1024"`   // max 1024 validators
    Participation []byte      `ssz-type:"bitlist" ssz-max:"2048"` // bitlist, max 2048 bits
    Matrix        [][]uint32  `ssz-max:"100,256"` // max 100 rows, 256 per row
}
```

### dynssz-max

Dynamic maximum using runtime expressions. Used alongside `ssz-max`:

```go
type State struct {
    Validators   []Validator   `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
    Attestations []Attestation `ssz-max:"128" dynssz-max:"MAX_ATTESTATIONS*SLOTS_PER_EPOCH"`
    Data         [][]byte      `ssz-max:"64,1073741824" dynssz-max:"SHARD_COUNT,MAX_SHARD_BLOCK_SIZE"`
}
```

## Type Annotations

### ssz-type

Explicitly specifies the SSZ type for a field. When omitted, the type is auto-detected from the Go type.

**Basic types**: `bool`, `uint8`, `uint16`, `uint32`, `uint64`, `uint128`, `uint256`

**Collection types**: `container`, `list`, `vector`, `bitlist`, `bitvector`

**Union types**: `union` (classic spec union via `dynssz.Union[T]`, 0-based positional selectors)

**Progressive types** (EIP-7916/7495): `progressive-list`, `progressive-bitlist`, `progressive-container`, `compatible-union` (EIP-8016 via `dynssz.CompatibleUnion[T]`)

**Pointer encoding**: `optional-list` — encodes a pointer as canonical `List[T, 1]`

**Extended types** (non-standard, requires `WithExtendedTypes()`): `int8`, `int16`, `int32`, `int64`, `float32`, `float64`, `bigint`, `optional`

**Special values**: `custom` (type implements SSZ interfaces), `wrapper`/`type-wrapper` (TypeWrapper pattern), `?`/`auto` (auto-detect), `-` (exclude the field)

```go
type Advanced struct {
    Balance    [32]byte    `ssz-type:"uint256"`
    Validators []Validator `ssz-type:"progressive-list" ssz-max:"1099511627776"`
    Operation  CompatibleUnion[Op] `ssz-type:"compatible-union"`
}
```

Like the size tags, `ssz-type` names one dimension per level of nesting, and a
type with no element is where they run out. Naming fewer dimensions than the
type has is fine; naming more is accepted and the surplus is ignored, as is a
numeric limit that reaches a type with no capacity (a container or a basic type):

```go
Grid  [][]uint64 `ssz-type:"list,list,uint64" ssz-max:"8,8"`  // three levels, three names
Some  [][]uint64 `ssz-type:"list" ssz-max:"8,8"`              // naming fewer is fine
Extra []uint64   `ssz-type:"list,uint64,uint32" ssz-max:"8"`  // the trailing uint32 is ignored
```

A limit on a fixed-length dimension is still rejected: a vector has no
capacity to bound. An `empty` hint must reach a list or bitlist dimension;
surplus `empty` hints are rejected.

Ignored hints do not change the encoding, but they still count as tags the
field adds: a type with its own SSZ methods is then described inline from
its fields, like any field whose tags override the type, and its methods are
not called:

```go
A Inner `ssz-type:"container,uint32"` // same bytes, but Inner's own methods are not called
```

#### Excluding a field

`ssz-type:"-"` removes a field from the SSZ layout entirely: it is not
encoded, decoded, sized or hashed, and its Go type does not need to be
SSZ-compatible. This is useful for caches, computed values, or metadata kept
alongside the SSZ data. On decode the field is left **unchanged** — it is
skipped, not reset, so when decoding into a reused object it keeps its previous
value as long as the object itself is reused (see the decoding notes in the API
reference for the list elements that are allocated fresh). Clear or
reinitialize such fields yourself if you need them zeroed.

```go
type Block struct {
    Slot uint64
    Body BlockBody
    root [32]byte        `ssz-type:"-"` // cached root, not serialized
    seen map[string]bool `ssz-type:"-"` // non-SSZ type, ignored
}
```

The struct above encodes identically to one containing only `Slot` and `Body`.
Both the reflection and code-generation engines honor the exclusion.

The plain fastssz `ssz` tag is read as well, by both engines, wherever no
`ssz-type` is given: `ssz:"-"` excludes a field and `ssz:"bitlist"` (or any
other type name) acts as `ssz-type`. Setting both `ssz` and `ssz-type` on one
field is rejected.

### ssz-index

Specifies field index for progressive containers (EIP-7495), enabling forward/backward compatibility:

```go
type BeaconState struct {
    GenesisTime uint64  `ssz-index:"0"`
    Slot        uint64  `ssz-index:"1"`
    NewField    *uint64 `ssz-index:"5"` // added in a later fork
}
```

### ssz-hash

Declares the hash a type merkleizes its own tree with. It is a type
annotation, set with `sszutils.Annotate[T]()`:

```go
type BeaconState struct {
    // ...
}

func init() {
	if err := hasher.RegisterAlgorithm("my-hash", alg); err != nil {
		panic(err)
	}
}

var _ = sszutils.Annotate[BeaconState](`ssz-hash:"my-hash"`)
```

The value is the name of a hash algorithm: `sha256`, or a name given to an
algorithm with `hasher.RegisterAlgorithm`. A name no algorithm is registered
under fails the hash with `ErrInvalidTag`. The declaration applies where the
type is the root of what is hashed: `ds.HashTreeRoot(state)`,
`ds.HashTreeRootTo(state, buf)` and `ds.GetTree(state)` use it unless the call
names an algorithm, and the generated `HashTreeRoot()` and
`HashTreeRootDyn(ds)` of the type hash with it. Those two return 32 bytes:
they fail with `ErrChunkSizeMismatch` when the chunks of the declared hash
are not 32 bytes, and `ds.HashTreeRootTo(state, buf)` returns the root of a
hash of any chunk size. A tree has one hash, so the declaration of a nested type does not apply,
and neither does `ssz-hash` as a struct field tag. See
[Hash algorithms](api-reference.md#hash-algorithms) for the order in which an
algorithm is chosen.

## Expression Language

Dynamic annotations (`dynssz-size`, `dynssz-max`, `dynssz-bitsize`) support expressions with spec values.

**Operators** (standard precedence):
1. Parentheses: `()`
2. Multiplication/Division/Modulo: `*`, `/`, `%` (modulo needs integer operands)
3. Addition/Subtraction: `+`, `-`

**Features**: Integer arithmetic only. Spec value substitution. Automatic rounding up for partial bytes.

**Fallback**: an identifier or parenthesized group followed by `:N` resolves
on its own, the way a size tag resolves against its static fallback: it takes
its value rounded up to a whole unit, or `N` when the spec does not define it
or resolves it to zero (with `:0` it is then simply zero). It binds tighter than the arithmetic around it, so
`(A/8):4*8+B:2` reads `((A/8):4)*8+(B:2)`. This is how a generated type
declares its minimum size (`dynssz-minsize`) from several independently
resolved parts.

```go
// Simple reference
`dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`

// Arithmetic
`dynssz-size:"CHUNK_SIZE*4"`

// Complex expression
`dynssz-max:"(MAX_COMMITTEES_PER_SLOT*SLOTS_PER_EPOCH)+BUFFER"`

// Multi-dimensional
`dynssz-max:"SHARD_COUNT,MAX_SHARD_BLOCK_SIZE*2"`
```

Spec values are provided when creating the `DynSsz` instance:

```go
specs := map[string]any{
    "CHUNK_SIZE":                 uint64(32),
    "SLOTS_PER_EPOCH":           uint64(32),
    "MAX_COMMITTEES_PER_SLOT":   uint64(64),
}
ds := dynssz.NewDynSsz(specs)
```

## Tag Combinations

### Valid Combinations

```go
type Valid struct {
    // Static size + dynamic override
    Data []byte `ssz-size:"32" dynssz-size:"CHUNK_SIZE"`

    // Static max + dynamic override (recommended pattern)
    Items []uint64 `ssz-max:"1024" dynssz-max:"MAX_LIST_SIZE"`

    // Bitvector with bitsize for padding validation
    Bits [2]byte `ssz-type:"bitvector" ssz-bitsize:"12"`

    // Dynamic bitvector with static fallback
    DynBits []byte `ssz-type:"bitvector" ssz-bitsize:"512" dynssz-bitsize:"COMMITTEE_SIZE"`

    // Progressive type with dynamic max
    Validators []Validator `ssz-type:"progressive-list" ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
}
```

### Invalid Combinations

```go
type Invalid struct {
    // One dimension cannot be both fixed and bounded
    Bad []byte `ssz-size:"32" ssz-max:"64"`

    // Same, reached through the Go type: the array's length is fixed
    Bad1b [8]uint64 `ssz-max:"4"`

    // A dimension declared two ways: a 2-vector statically, dynamic dynamically
    Bad2 [2][]byte `ssz-size:"2,6" dynssz-size:"?,COLS"`

    // Same for limits: bounded statically, unbounded dynamically
    Bad3 [][]uint64 `ssz-max:"16,8" dynssz-max:"?,ROW_LIMIT"`
}
```

See [the `?` placeholder](#the--placeholder) for the rules behind the last
two.

## Common Patterns

### Ethereum Types

```go
type EthereumTypes struct {
    BlockRoot  []byte      `ssz-size:"32"`     // 32-byte hash
    Signature  []byte      `ssz-size:"96"`     // BLS signature
    PublicKey  []byte      `ssz-size:"48"`     // BLS public key
    Validators []Validator `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
}
```

### Bitfields

```go
type Bitfields struct {
    Flags         [32]byte         `ssz-type:"bitvector"`
    CommitteeBits [2]byte          `ssz-type:"bitvector" ssz-bitsize:"12"`
    SyncBits      []byte           `ssz-type:"bitvector" ssz-bitsize:"512" dynssz-bitsize:"SYNC_COMMITTEE_SIZE"`
    Votes         []byte           `ssz-type:"bitlist" ssz-max:"2048"`
    Attestation   bitfield.Bitlist `ssz-max:"2048"`
}
```

### Pointer Fields

```go
type WithPointers struct {
    Value   uint64
    Pointer *uint64           // treated as regular field; initialized if nil on unmarshal
    Feature *Feature `ssz-index:"100"` // progressive container field
}
```

### Nested Arrays

```go
type Nested struct {
    Matrix [][]uint32 `ssz-max:"100,256"`
    Hashes [][32]byte `ssz-max:"1024"`
    Data   [][]byte   `ssz-max:"64,1073741824" dynssz-max:"SHARD_COUNT,MAX_SHARD_BLOCK_SIZE"`
}
```

## Troubleshooting

### "Spec value not found" / expression not resolved

The `dynssz-*` expression references a spec value that was not provided. If a positive `ssz-*`
fallback exists, it is used. If not, the type named a length or a limit that nothing supplies
and analysis fails with `is not defined and has no positive static fallback` — the tag decides
whether a dimension is a vector or a list, so a missing value is a missing number rather than a
different SSZ type. A custom type with a spec-aware sizer is the one exception: an expression-only
width nobody supplied falls back to the width its `SizeSSZDyn` reports, which is also what generated
code frames it with, whether the annotation is a field tag or an `Annotate[T]` registration.

```go
// Ensure all referenced values are provided
specs := map[string]any{
    "MISSING_VALUE": uint64(100),
}
ds := dynssz.NewDynSsz(specs)
```

### "Invalid expression" Error

Check expression syntax:
```go
// Valid
`dynssz-max:"VALUE"`
`dynssz-max:"VALUE*2"`
`dynssz-max:"(A+B)*C"`

// Invalid
`dynssz-max:"VALUE^2"`      // no exponentiation
`dynssz-max:"VALUE/2.5"`    // no floats
`dynssz-max:"VALUE OR 100"` // no logical operators
```

### Missing ssz-max for dynamic arrays

Dynamic arrays without `ssz-max` have security implications for hash tree root computation. Always specify a maximum size for production code.

## Related Documentation

- [Supported Types](supported-types.md) - Complete type reference
- [Getting Started](getting-started.md) - Basic usage
- [Code Generator](code-generator.md) - Code generation
- [API Reference](api-reference.md) - Runtime APIs
