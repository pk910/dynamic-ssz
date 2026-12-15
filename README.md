# Dynamic SSZ

[![Go Reference](https://pkg.go.dev/badge/github.com/pk910/dynamic-ssz.svg)](https://pkg.go.dev/github.com/pk910/dynamic-ssz)
[![Fuzzing](https://github.com/pk910/dynamic-ssz/actions/workflows/fuzz.yml/badge.svg)](https://github.com/pk910/dynamic-ssz/actions/workflows/fuzz.yml)
[![codecov](https://codecov.io/gh/pk910/dynamic-ssz/branch/master/graph/badge.svg)](https://codecov.io/gh/pk910/dynamic-ssz)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/pk910/dynamic-ssz/badge)](https://securityscorecards.dev/viewer/?uri=github.com/pk910/dynamic-ssz)
[![Latest Release](https://img.shields.io/github/v/release/pk910/dynamic-ssz)](https://github.com/pk910/dynamic-ssz/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/pk910/dynamic-ssz)](go.mod)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

Dynamic SSZ is a production-ready Go library for [SSZ](https://github.com/ethereum/ssz-specs) serialization, hashing, and Merkle proofs. Its distinguishing feature is support for **runtime-determined field sizes**: the same Go types work across different network presets (mainnet, minimal, custom testnets) by resolving size limits from a spec configuration at runtime. It combines instant reflection-based processing for flexibility with optional static code generation for maximum performance.

## Features

### Encoding, Decoding & Hashing

- **🔧 Dynamic Field Sizes** — `dynssz-size`/`dynssz-max` tags resolve limits from runtime spec values, with full math expression support (e.g. `(EPOCHS_PER_HISTORICAL_VECTOR*SLOTS_PER_EPOCH)/8`)
- **⚡ Reflection-Based Processing** — works instantly with any SSZ-compatible type, no code generation required
- **🏗️ Code Generation** — static SSZ methods via the `dynssz-gen` CLI or programmatic API (2-3x faster than reflection), configurable through flags or YAML config files
- **📡 Streaming Support** — memory-efficient encoding/decoding directly to/from `io.Reader`/`io.Writer` for large objects
- **🌲 Accelerated Hashing** — SIMD-accelerated hash tree roots via [hashtree](https://github.com/prysmaticlabs/hashtree) bindings, with a pure-Go fallback where cgo is off (`CGO_ENABLED=0`) or hashtree does not support the platform or CPU, and opt-in background subtree reduction (`WithAsyncHashing`) for large objects
- **#️⃣ Hash Algorithms** — merkleize with SHA-256 or with any other hash, chosen per call (`WithHashAlgorithm`), per instance or per type, so values from both sides of a hash-changing fork are hashed side by side
- **🔄 fastssz Hybrid** — automatically delegates to existing fastssz methods where types have no dynamic sizing, for optimal efficiency

### Beyond Serialization

- **✅ Formal Verification** — per-type machine-checked certificates (Lean 4) of decode-canonicity, round trip, tree/root agreement and Merkle-proof correctness, anchored on the official [EthLib](https://github.com/ethereum/EthLib) SSZ specification and linked to both engines by a differential harness in CI — see [docs/formal-verification.md](docs/formal-verification.md)
- **🌳 Merkle Proofs** — build full Merkle trees from any type (`GetTree`), generate single proofs and compressed multiproofs by generalized index, and verify them with the `treeproof` package
- **👁️ SSZ Views** — apply multiple SSZ schemas to the same runtime type without duplicating structs (ideal for Ethereum fork handling)
- **🎁 Type Wrapper** — attach SSZ annotations to non-struct top-level types like `TypeWrapper[Descriptor, []uint64]`

### Type System

- **📚 Complete SSZ Type Support** — vectors, lists, containers, bitvectors/bitlists (`ssz-bitsize`), `uint128`/`uint256`, multi-dimensional arrays with per-dimension limits, `time.Time`, and auto-detection of common types (`holiman/uint256`, `go-bitfield`)
- **🚀 Progressive Types** — progressive lists & bitlists ([EIP-7916](https://eips.ethereum.org/EIPS/eip-7916)) and progressive containers with `ssz-index` ([EIP-7495](https://eips.ethereum.org/EIPS/eip-7495))
- **🧬 Unions** — type-safe SSZ unions via the generic `Union[T]` (classic spec, incl. the `None` option) and `CompatibleUnion[T]` ([EIP-8016](https://eips.ethereum.org/EIPS/eip-8016)) types
- **🧩 Extended Types** — opt-in support for signed integers, floats, `big.Int`, and optional types (non-standard, disabled by default)

### Quality

- **✅ Spec Compliant** — validated against the official Ethereum consensus spec tests
- **🧪 Differential Fuzzing** — continuous fuzzing compares reflection and generated code across marshal, unmarshal, hash tree root, and streaming paths
- **📦 Minimal Dependencies** — small dependency footprint, Go 1.22+

## Production Readiness

Both processing paths are production ready. The reflection-based code is battle-tested across various Ethereum tooling, and the code generator is feature complete and continuously verified through differential fuzzing against the reflection implementation and the consensus spec tests.

### Versioning & Stability

The library follows [semantic versioning](https://semver.org/): breaking changes only occur across major versions, bigger features land in minor versions, and patch versions contain bugfixes and small improvements. Within the same major version, the public API and the behavior of generated code remain backward compatible — code generated by every previous v1.x release is archived in [codegen/compat-tests](codegen/compat-tests) and actively checked by the CI on every change. See the [security policy](SECURITY.md) for supported versions and vulnerability reporting.

## Quick Start

### Installation

```bash
go get github.com/pk910/dynamic-ssz
```

### Basic Usage

```go
import dynssz "github.com/pk910/dynamic-ssz"

// Define your types with SSZ tags
type MyStruct struct {
    FixedArray  [32]byte
    DynamicList []uint64 `ssz-max:"1000"`
    ConfigBased []byte   `ssz-max:"1024" dynssz-max:"MAX_SIZE"`
}

// Create a DynSsz instance with your configuration
specs := map[string]any{
    "MAX_SIZE": uint64(2048),
}
ds := dynssz.NewDynSsz(specs)

// Marshal
data, err := ds.MarshalSSZ(myObject)

// Unmarshal
err = ds.UnmarshalSSZ(&myObject, data)

// Hash Tree Root
root, err := ds.HashTreeRoot(myObject)

// Merkle tree & proofs
tree, err := ds.GetTree(myObject)
proof, err := tree.Prove(generalizedIndex)
```

The `ssz-max` and `dynssz-max` tags work together: `ssz-max` provides a static fallback, while `dynssz-max` references a spec value resolved at runtime. If the spec value is available it overrides the static default; otherwise the static value is used. This lets the same types work across different network presets (mainnet, minimal, custom testnets).

### Using Code Generation (Recommended for Production)

For maximum performance, use code generation with the `dynssz-gen` CLI tool:

```bash
go install github.com/pk910/dynamic-ssz/dynssz-gen@latest
```

Generate SSZ methods:
```bash
# Generate for types in current package
dynssz-gen -package . -types "MyStruct,OtherType" -output generated.go

# Generate for types in external package
dynssz-gen -package github.com/example/types -types "Block" -output block_ssz.go

# Or drive everything from a YAML config file
dynssz-gen -config dynssz.yaml
```

Generated code produces optimized SSZ methods that eliminate reflection overhead. **Important**: Always use `ds.MarshalSSZ()`, `ds.UnmarshalSSZ()`, etc. as your entry points - the runtime automatically delegates to generated methods when available. Do not call generated methods (like `MarshalSSZDyn`) directly, as this creates a circular dependency that prevents regeneration. See the [Code Generation Guide](docs/code-generator.md) for details.

## Performance

Dynamic SSZ is benchmarked against other SSZ libraries (including `fastssz`) in a dedicated benchmark repository: [pk910/ssz-benchmark](https://github.com/pk910/ssz-benchmark) ([view graphs](https://pk910.github.io/ssz-benchmark/)).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://pk910.github.io/ssz-benchmark/benchmark-table.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://pk910.github.io/ssz-benchmark/benchmark-table-light.svg">
  <img alt="SSZ Benchmark Results" src="https://pk910.github.io/ssz-benchmark/benchmark-table-light.svg">
</picture>

The benchmarks compare encoding, decoding, and hash tree root performance across different SSZ libraries using common Ethereum consensus data structures.

View interactive benchmark results and historical trends at: https://pk910.github.io/ssz-benchmark/

## Testing

The library includes comprehensive testing infrastructure:

- **Unit Tests**: Fast, isolated tests for core functionality
- **Spec Tests**: Ethereum consensus specification compliance tests
- **Fuzz Testing**: Continuous fuzzing via CI that generates random SSZ type structures and verifies correctness by comparing reflection and codegen implementations across marshal, unmarshal, hash tree root, and streaming operations
- **Examples**: Working examples that are automatically tested
- **Performance Tests**: Benchmarking and regression testing
- **Static Analysis**: golangci-lint and CodeQL scanning on every change

## Documentation

- [Getting Started Guide](docs/getting-started.md)
- [Supported Types](docs/supported-types.md)
- [Struct Tags & Annotations](docs/ssz-annotations.md)
- [Code Generation Guide](docs/code-generator.md)
- [Code Generator Config Files](docs/code-generator-config.md)
- [SSZ Views](docs/views.md)
- [Merkle Proofs](docs/merkle-proofs.md)
- [Streaming Support](docs/streaming.md)
- [Method Delegation](docs/delegation.md)
- [Type Wrapper](docs/type-wrapper.md)
- [Extended Types](docs/extended-types.md) (non-standard)
- [go-eth2-client Integration](docs/go-eth2-client-integration.md)
- [API Reference](docs/api-reference.md)
- [Performance Guide](docs/performance.md)
- [Troubleshooting](docs/troubleshooting.md)
- [Examples](examples/)

## Examples

Check out the [examples](examples/) directory for standalone, CI-tested example projects:

- [basic](examples/basic/) — simple encoding/decoding with Ethereum consensus types
- [chain-specs](examples/chain-specs/) — preset-aware serialization: load a chain config and serialize the same types under mainnet, minimal, or custom devnet presets
- [codegen](examples/codegen/) — code generation setup with a programmatic generator
- [custom-types](examples/custom-types/) — custom specifications and dynamic expressions
- [fork-views](examples/fork-views/) — one fork-agnostic type with per-fork SSZ schemas via views, plus view-only code generation
- [htr-caching](examples/htr-caching/) — application-level hash-tree-root caching on a large validator registry via the `DynamicHashRoot` delegation hook
- [merkle-proofs](examples/merkle-proofs/) — Merkle tree construction, generalized-index proofs into nested lists, multiproofs and standalone verification
- [progressive-merkleization](examples/progressive-merkleization/) — progressive lists, bitlists, and containers (EIP-7916/EIP-7495)
- [streaming](examples/streaming/) — stream SSZ to/from files and network connections without buffering the full payload
- [versioned-blocks](examples/versioned-blocks/) — handling Ethereum fork-versioned block structures

## Contributing

We welcome contributions! Please see [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines.

## License

Dynamic SSZ is licensed under the [Apache 2.0 License](LICENSE).
