// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

// Package dynssz provides dynamic SSZ encoding and decoding with runtime reflection support.
package dynssz

import (
	"cmp"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"reflect"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/reflection"
	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
	"github.com/pk910/dynamic-ssz/treeproof"
)

// DynSsz is a dynamic SSZ encoder/decoder that uses runtime reflection to handle dynamic field sizes.
// It provides flexible SSZ encoding/decoding for any Go data structures that can adapt to different
// specifications through dynamic field sizing. While commonly used with Ethereum data structures
// and presets (mainnet, minimal, custom), it works with any SSZ-compatible types.
//
// The instance maintains caches for type descriptors and specification values to optimize performance.
// It's recommended to reuse the same DynSsz instance across operations to benefit from caching.
//
// Key features:
//   - Hybrid approach: automatically uses fastssz for static types, reflection for dynamic types
//   - Type caching: reduces overhead for repeated operations on the same types
//   - Specification support: handles dynamic field sizes based on runtime specifications
//   - Thread-safe: can be safely used from multiple goroutines
//
// Example usage:
//
//	specs := map[string]any{
//	    "SLOTS_PER_HISTORICAL_ROOT": uint64(8192),
//	    "SYNC_COMMITTEE_SIZE":       uint64(512),
//	}
//	ds := dynssz.NewDynSsz(specs)
//
//	// Marshal
//	data, err := ds.MarshalSSZ(myStruct)
//
//	// Unmarshal
//	err = ds.UnmarshalSSZ(&myStruct, data)
//
//	// Hash tree root
//	root, err := ds.HashTreeRoot(myStruct)
type DynSsz struct {
	typeCache      *ssztypes.TypeCache         // Cache for type descriptors
	specValues     map[string]any              // Dynamic specification values
	specValueCache map[string]*cachedSpecValue // Cache for parsed specification expressions
	specCacheMutex sync.RWMutex
	// specSets holds the resolved spec set of generated types by the identity
	// of their key type. A set is read on every entry of a generated method
	// and stored once per type, so readers load an immutable map without a
	// lock, and a store publishes a copy under specCacheMutex.
	specSets atomic.Pointer[map[unsafe.Pointer][]uint64]
	options  *DynSszOptions

	// Idle encoders and decoders of the entry points.
	bufferEncoders sync.Pool
	bufferDecoders sync.Pool
	streamEncoders sync.Pool
	streamDecoders sync.Pool
}

// defaultLogCb is where verbose logging goes when a caller names no sink.
func defaultLogCb(format string, args ...any) {
	slog.Debug(fmt.Sprintf(format, args...))
}

// NewDynSsz creates a new instance of the DynSsz encoder/decoder.
//
// The specs map contains dynamic properties and configurations that control SSZ serialization
// and deserialization. These specifications allow the library to handle different configurations
// by defining dynamic field sizes at runtime. While commonly used with Ethereum presets
// (mainnet, minimal, custom), they can define any dynamic sizing parameters for your data structures.
//
// For non-Ethereum use cases, you can define any specifications relevant to your data structures.
//
// The library supports mathematical expressions in dynssz-size tags that reference these
// specification values, enabling complex dynamic sizing behavior.
//
// Parameters:
//   - specs: A map of specification names to their values. Can be nil for default behavior.
//
// Returns:
//   - *DynSsz: A new DynSsz instance ready for encoding/decoding operations
//
// Example:
//
//	// Ethereum mainnet specifications
//	specs := map[string]any{
//	    "SLOTS_PER_HISTORICAL_ROOT": uint64(8192),
//	    "SYNC_COMMITTEE_SIZE":       uint64(512),
//	}
//	ds := dynssz.NewDynSsz(specs)
//
//	// Custom application specifications
//	customSpecs := map[string]any{
//	    "MAX_ITEMS":           uint64(1000),
//	    "BUFFER_SIZE":         uint64(4096),
//	    "CUSTOM_ARRAY_LENGTH": uint64(256),
//	}
//	dsCustom := dynssz.NewDynSsz(customSpecs)
func NewDynSsz(specs map[string]any, options ...DynSszOption) *DynSsz {
	if specs == nil {
		specs = map[string]any{}
	}

	opts := &DynSszOptions{LogCb: defaultLogCb}

	for _, option := range options {
		if option == nil {
			continue
		}
		option(opts)
	}

	if opts.LogCb == nil {
		opts.LogCb = defaultLogCb
	}

	if opts.AsyncHashing && opts.AsyncHashingWorkers > 0 {
		hasher.EnableAsyncHashing(opts.AsyncHashingWorkers)
	}

	// The stream bound is load-bearing and cannot be switched off: a
	// non-positive setting selects the default.
	if opts.MaxStreamSize <= 0 {
		opts.MaxStreamSize = sszutils.DefaultMaxStreamSize
	}

	// The caller keeps its map and may go on writing to it; a concurrent read
	// of a map being written is fatal in Go, and this type is safe to use from
	// several goroutines, so the library reads a copy nobody else holds. A
	// big.Int is the one spec value that is a pointer to something the caller
	// can still change, so it is copied too: every other accepted value is
	// immutable once handed over.
	ownSpecs := make(map[string]any, len(specs))
	for name, value := range specs {
		if n, ok := value.(*big.Int); ok && n != nil {
			value = new(big.Int).Set(n)
		}
		ownSpecs[name] = value
	}

	dynssz := &DynSsz{
		specValues:     ownSpecs,
		specValueCache: map[string]*cachedSpecValue{},
		options:        opts,
	}
	dynssz.typeCache = ssztypes.NewTypeCache(dynssz)
	dynssz.typeCache.ExtendedTypes = opts.ExtendedTypes
	dynssz.typeCache.NoDelegation = opts.NoDelegation

	return dynssz
}

// GetTypeCache returns the type cache for the DynSsz instance.
//
// The type cache stores computed type descriptors for types used in encoding/decoding operations.
// Type descriptors contain optimized information about how to serialize/deserialize specific types,
// including field offsets, size information, and whether fastssz can be used.
//
// The cache is an internal component that is exposed for debugging and
// performance analysis. GetTypeDescriptor is its supported surface; the
// inspection and removal methods (GetAllTypes, RemoveType, RemoveTypeKey,
// RemoveAllTypes) are deprecated debugging aids and must not be relied on by
// program logic.
//
// Returns:
//   - *TypeCache: The type cache instance containing all cached type descriptors
//
// Example:
//
//	ds := dynssz.NewDynSsz(specs)
//	cache := ds.GetTypeCache()
//
//	// Inspect the descriptor of one type
//	desc, err := cache.GetTypeDescriptor(reflect.TypeOf(myStruct), nil, nil, nil)
func (d *DynSsz) GetTypeCache() *ssztypes.TypeCache {
	return d.typeCache
}

// resolveSchemaType determines the schema type to use for SSZ operations.
//
// This method implements view descriptor selection:
//   - If callConfig has a viewDescriptor, use that type
//   - Otherwise, default to the runtime type (schema == runtime)
//
// Parameters:
//   - runtimeType: The reflect.Type of the actual data (where data lives)
//   - cfg: The call configuration containing optional viewDescriptor
//
// Returns:
//   - reflect.Type: The schema type to use for SSZ layout definition
func (d *DynSsz) resolveSchemaType(runtimeType reflect.Type, cfg *callConfig) reflect.Type {
	// Check for explicit view descriptor from call options
	if cfg != nil && cfg.viewDescriptor != nil {
		viewType := reflect.TypeOf(cfg.viewDescriptor)
		// Handle both pointer and value forms
		if viewType.Kind() == reflect.Ptr && runtimeType.Kind() != reflect.Ptr {
			viewType = viewType.Elem()
		} else if viewType.Kind() != reflect.Ptr && runtimeType.Kind() == reflect.Ptr {
			viewType = reflect.New(viewType).Type()
		}
		return viewType
	}

	// Default to runtime type (schema == runtime)
	return runtimeType
}

// delegable reports whether the named delegation method on v is the type's
// own declaration rather than a wrapper promoted from an embedded field, which
// would serialize just the embedded field and drop the siblings; v is walked
// as a container instead, and the embedded field still delegates during the
// walk.
func (d *DynSsz) delegable(v any, method string) bool {
	return !d.typeCache.PromotedDelegationMethods(reflect.TypeOf(v))[method]
}

// acquireBufferEncoder returns an idle buffer encoder writing into buf.
func (d *DynSsz) acquireBufferEncoder(buf []byte) *sszutils.BufferEncoder {
	if enc, ok := d.bufferEncoders.Get().(*sszutils.BufferEncoder); ok {
		enc.Reset(buf)
		return enc
	}
	return sszutils.NewBufferEncoder(buf)
}

// releaseBufferEncoder returns enc to the idle encoders, without the buffer
// it wrote, which belongs to the caller.
func (d *DynSsz) releaseBufferEncoder(enc *sszutils.BufferEncoder) {
	enc.Reset(nil)
	d.bufferEncoders.Put(enc)
}

// MarshalSSZ serializes the given source into its SSZ (Simple Serialize) representation.
//
// This method dynamically handles the serialization of Go types to SSZ format, supporting both
// static and dynamic field sizes. For types without dynamic specifications, it automatically
// uses fastssz for optimal performance. For types with dynamic field sizes (based on runtime
// specifications), it uses reflection-based processing.
//
// The method allocates a new byte slice for the result. For high-performance scenarios with
// frequent allocations, consider using MarshalSSZTo with a pre-allocated buffer.
//
// Parameters:
//   - source: Any Go value to be serialized. Must be a type supported by SSZ encoding.
//
// Returns:
//   - []byte: The SSZ-encoded data as a new byte slice
//   - error: An error if serialization fails due to unsupported types, encoding errors, or size mismatches
//
// Supported types include:
//   - Basic types: bool, uint8, uint16, uint32, uint64
//   - Arrays and slices of supported types
//   - Structs with appropriate SSZ tags
//   - Pointers to supported types
//   - Types implementing any of the fastssz marshalling interfaces
//
// Example:
//
//	header := &phase0.BeaconBlockHeader{
//	    Slot:          12345,
//	    ProposerIndex: 42,
//	    // ... other fields
//	}
//
//	data, err := ds.MarshalSSZ(header)
//	if err != nil {
//	    log.Fatal("Failed to marshal:", err)
//	}
//	fmt.Printf("Encoded %d bytes\n", len(data))
func (d *DynSsz) MarshalSSZ(source any, opts ...CallOption) ([]byte, error) {
	if source == nil {
		return nil, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}
	cfg := applyCallOptions(opts)

	// Types carrying their own dynamic methods handle their serialization
	// themselves. This entry point prefers the buffer form and bridges the streaming form
	// through a buffer encoder; the stream entry point prefers the streaming
	// form, so both reach the same method set, each through its own form
	// first.
	if cfg == nil || cfg.viewDescriptor == nil {
		marshaler, hasMarshaler := source.(sszutils.DynamicMarshaler)
		sszEncoder, hasEncoder := source.(sszutils.DynamicEncoder)
		// One lookup answers for the three methods asked about below.
		var promoted map[string]bool
		if hasMarshaler || hasEncoder {
			promoted = d.typeCache.PromotedDelegationMethods(reflect.TypeOf(source))
		}
		hasMarshaler = hasMarshaler && !promoted["MarshalSSZDyn"]
		hasEncoder = hasEncoder && !promoted["MarshalSSZEncoder"]
		if (hasMarshaler || hasEncoder) && !d.options.NoDelegation {
			var buf []byte
			if sizer, ok := source.(sszutils.DynamicSizer); ok && !promoted["SizeSSZDyn"] {
				size := sizer.SizeSSZDyn(d)
				if err := checkDelegatedSize(source, size); err != nil {
					return nil, err
				}
				buf = make([]byte, 0, size)
			} else {
				buf = make([]byte, 0, 1024)
			}
			if hasMarshaler {
				return marshaler.MarshalSSZDyn(d, buf)
			}
			enc := d.acquireBufferEncoder(buf)
			err := sszEncoder.MarshalSSZEncoder(d, enc)
			newBuf := enc.GetBuffer()
			d.releaseBufferEncoder(enc)
			if err != nil {
				return nil, err
			}
			return newBuf, nil
		}
	} else if viewMarshaler, ok := source.(sszutils.DynamicViewMarshaler); ok && !d.options.NoDelegation && d.delegable(source, "MarshalSSZDynView") {
		if marshalFn := viewMarshaler.MarshalSSZDynView(cfg.viewDescriptor); marshalFn != nil {
			var buf []byte
			if sizer, ok := source.(sszutils.DynamicViewSizer); ok && d.delegable(source, "SizeSSZDynView") {
				sizeFn := sizer.SizeSSZDynView(cfg.viewDescriptor)
				if sizeFn != nil {
					size := sizeFn(d)
					if err := checkDelegatedSize(source, size); err != nil {
						return nil, err
					}
					buf = make([]byte, 0, size)
				} else {
					buf = make([]byte, 0, 1024)
				}
			} else {
				buf = make([]byte, 0, 1024)
			}
			return marshalFn(d, buf)
		}
	}

	sourceType := reflect.TypeOf(source)
	sourceValue := reflect.ValueOf(source)

	// Resolve schema type from view descriptor option
	schemaType := d.resolveSchemaType(sourceType, cfg)

	sourceTypeDesc, err := d.typeCache.GetTypeDescriptorWithSchema(sourceType, schemaType, nil, nil, nil)
	if err != nil {
		return nil, err
	}

	ctx := reflection.NewReflectionCtx(d, d.options.LogCb, d.options.Verbose, d.options.NoFastSsz, d.options.NoDelegation, d.options.MaxNestingDepth)

	size, err := ctx.SizeSSZ(sourceTypeDesc, sourceValue)
	if err != nil {
		return nil, err
	}

	// The type cache bounds every static size to the platform int at analysis
	// and a delegated sizer speaks int, so the size fits here.
	buf := make([]byte, 0, size)
	encoder := d.acquireBufferEncoder(buf)
	err = ctx.MarshalSSZ(sourceTypeDesc, sourceValue, encoder)
	newBuf := encoder.GetBuffer()
	d.releaseBufferEncoder(encoder)
	if err != nil {
		return nil, err
	}

	if int64(len(newBuf)) != size {
		return nil, sszutils.NewSszErrorf(sszutils.ErrInvalidValueRange, "ssz length does not match expected length (expected: %v, got: %v)", size, len(newBuf))
	}

	return newBuf, nil
}

// checkDelegatedSize validates a size a value reported through its own sizer:
// negative would drive the offset table below its own start, and past the SSZ
// size limit is a size no encoding can refer to.
func checkDelegatedSize(source any, size int) error {
	if size < 0 {
		return sszutils.NewSszErrorf(sszutils.ErrSszSizeExceeded, "sizer of %T returned %d: no size it can represent", source, size)
	}
	if size > sszutils.MaxSszSize {
		return sszutils.NewSszErrorf(sszutils.SizeLimitSentinel(uint64(size)), "sizer of %T returned size %d, past the SSZ size limit", source, size)
	}
	return nil
}

// MarshalSSZTo serializes the given source into its SSZ (Simple Serialize) representation and writes the output to the provided buffer.
//
// This method provides direct control over the output buffer, enabling performance optimizations such as buffer reuse
// across multiple serialization operations. Like MarshalSSZ, it dynamically handles serialization for types with both
// static and dynamic field sizes, automatically using fastssz when possible for optimal performance.
//
// The method appends the serialized data to the provided buffer, which allows for efficient concatenation of multiple
// serialized objects without additional allocations.
//
// Parameters:
//   - source: Any Go value to be serialized. Must be a type supported by SSZ encoding.
//   - buf: Pre-allocated byte slice where the serialized data will be appended. Can be nil or empty.
//
// Returns:
//   - []byte: The updated buffer containing the original data plus the newly serialized data
//   - error: An error if serialization fails due to unsupported types, encoding errors, or size mismatches
//
// Example:
//
//	buf := make([]byte, 0, 1024) // Pre-allocate with expected capacity
//	for _, block := range blocks {
//	    buf, err = ds.MarshalSSZTo(block, buf)
//	    if err != nil {
//	        log.Fatal("Failed to marshal block:", err)
//	    }
//	}
//	fmt.Printf("Serialized %d blocks into %d bytes\n", len(blocks), len(buf))
func (d *DynSsz) MarshalSSZTo(source any, buf []byte, opts ...CallOption) ([]byte, error) {
	if source == nil {
		return nil, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}
	cfg := applyCallOptions(opts)

	// This entry point prefers the buffer form and bridges the streaming form
	// through a buffer encoder; the stream entry point prefers the streaming
	// form, so both reach the same method set, each through its own form
	// first.
	if cfg == nil || cfg.viewDescriptor == nil {
		if !d.options.NoDelegation {
			if marshaler, ok := source.(sszutils.DynamicMarshaler); ok && d.delegable(source, "MarshalSSZDyn") {
				return marshaler.MarshalSSZDyn(d, buf)
			}
			if sszEncoder, ok := source.(sszutils.DynamicEncoder); ok && d.delegable(source, "MarshalSSZEncoder") {
				enc := d.acquireBufferEncoder(buf)
				err := sszEncoder.MarshalSSZEncoder(d, enc)
				newBuf := enc.GetBuffer()
				d.releaseBufferEncoder(enc)
				if err != nil {
					return nil, err
				}
				return newBuf, nil
			}
		}
	} else if viewMarshaler, ok := source.(sszutils.DynamicViewMarshaler); ok && !d.options.NoDelegation && d.delegable(source, "MarshalSSZDynView") {
		if marshalFn := viewMarshaler.MarshalSSZDynView(cfg.viewDescriptor); marshalFn != nil {
			return marshalFn(d, buf)
		}
	}

	sourceType := reflect.TypeOf(source)
	sourceValue := reflect.ValueOf(source)

	// Resolve schema type from view descriptor option
	schemaType := d.resolveSchemaType(sourceType, cfg)

	sourceTypeDesc, err := d.typeCache.GetTypeDescriptorWithSchema(sourceType, schemaType, nil, nil, nil)
	if err != nil {
		return nil, err
	}

	ctx := reflection.NewReflectionCtx(d, d.options.LogCb, d.options.Verbose, d.options.NoFastSsz, d.options.NoDelegation, d.options.MaxNestingDepth)

	// Grow buf so the serialized data can be appended without overrunning its
	// capacity (BufferEncoder writes at len(buf) using cap(buf) directly).
	size, err := ctx.SizeSSZ(sourceTypeDesc, sourceValue)
	if err != nil {
		return nil, err
	}
	// Every size is bounded to the SSZ size limit, which on a host whose int
	// is no wider is the whole int range: the bytes already in buf then take
	// the sum past it.
	if size > int64(math.MaxInt)-int64(len(buf)) {
		return nil, sszutils.ErrPlatformOverflowWidthFn("SSZ size", uint64(size))
	}
	needed := len(buf) + int(size)
	if cap(buf) < needed {
		grown := make([]byte, len(buf), needed)
		copy(grown, buf)
		buf = grown
	}

	encoder := d.acquireBufferEncoder(buf)
	err = ctx.MarshalSSZ(sourceTypeDesc, sourceValue, encoder)
	newBuf := encoder.GetBuffer()
	d.releaseBufferEncoder(encoder)
	if err != nil {
		return nil, err
	}

	if int64(len(newBuf)-len(buf)) != size {
		return nil, sszutils.NewSszErrorf(sszutils.ErrInvalidValueRange, "ssz length does not match expected length (expected: %v, got: %v)", size, len(newBuf)-len(buf))
	}

	return newBuf, nil
}

// acquireStreamEncoder returns an idle stream encoder writing to w. It keeps
// the buffers of its previous use: a value with a child that marshals through
// the scratch buffer would otherwise grow it from nothing on every call.
func (d *DynSsz) acquireStreamEncoder(w io.Writer) *sszutils.StreamEncoder {
	if enc, ok := d.streamEncoders.Get().(*sszutils.StreamEncoder); ok {
		enc.Reset(w)
		return enc
	}
	return sszutils.NewStreamEncoder(w, d.options.StreamWriterBufferSize)
}

// releaseStreamEncoder returns enc to the idle stream encoders, with its
// buffers.
func (d *DynSsz) releaseStreamEncoder(enc *sszutils.StreamEncoder) {
	enc.Reset(nil)
	d.streamEncoders.Put(enc)
}

// MarshalSSZWriter serializes the given source into its SSZ representation and writes it directly to an io.Writer.
//
// This method provides memory-efficient streaming serialization for SSZ encoding, particularly beneficial
// for large data structures that would be expensive to buffer entirely in memory. Unlike MarshalSSZ which
// returns a complete byte slice, this method writes data incrementally to the provided writer, enabling
// direct output to files, network connections, or other I/O destinations.
//
// The implementation employs several optimizations:
//   - Internal buffering (default 1KB) to reduce system call overhead for small writes
//   - Automatic delegation to regular MarshalSSZ for structures smaller than the buffer size
//   - Seamless integration with fastssz for types without dynamic fields
//
// A stream cannot be seeked to patch offsets in, so the offsets of a value's
// dynamic children are computed from their sizes before the children are
// written. Each nesting level sizes its own children, so a deeply nested value
// is sized once per level it is nested in; on consensus-shaped values the cost
// is on par with MarshalSSZ.
//
// Parameters:
//   - source: Any Go value to be serialized. Must be a type supported by SSZ encoding.
//   - w: The io.Writer destination for the SSZ-encoded output. Common writers include:
//   - os.File for file output
//   - net.Conn for network transmission
//   - bytes.Buffer for in-memory buffering
//   - Any custom io.Writer implementation
//
// Returns:
//   - error: An error if serialization fails due to:
//   - Type validation errors
//   - I/O write failures
//   - Size calculation errors for dynamic fields
//   - Unsupported type structures
//
// On error the writer may already hold part of the encoding. Bytes are written
// as they are produced, so whatever was encoded before the failure is gone --
// and how much that is depends on the value, the buffer size and whether the
// type has generated code, which reaches the writer sooner. A write failure
// leaves a partial encoding regardless of any of that.
//
// So a failed call leaves the stream in an unusable state: discard it, or reset
// it to where it was, rather than writing anything further. A peer reading it
// has no way to tell a truncated encoding from a complete one. When the reader
// must see all of it or none, encode with MarshalSSZ and write the result.
//
// Example usage:
//
//	// Write directly to a file
//	file, err := os.Create("beacon_state.ssz")
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer file.Close()
//
//	err = ds.MarshalSSZWriter(state, file)
//	if err != nil {
//	    log.Fatal("Failed to write state:", err)
//	}
//
//	// Stream over network
//	conn, err := net.Dial("tcp", "localhost:8080")
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer conn.Close()
//
//	err = ds.MarshalSSZWriter(block, conn)
func (d *DynSsz) MarshalSSZWriter(source any, w io.Writer, opts ...CallOption) error {
	if source == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}
	if w == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "writer must not be nil")
	}
	cfg := applyCallOptions(opts)

	encoder := d.acquireStreamEncoder(w)
	err := d.marshalSSZWriter(source, encoder, cfg)
	d.releaseStreamEncoder(encoder)

	return err
}

// marshalSSZWriter is MarshalSSZWriter on the encoder it took.
func (d *DynSsz) marshalSSZWriter(source any, encoder *sszutils.StreamEncoder, cfg *callConfig) error {
	// This entry point prefers the streaming form and bridges the buffer form
	// through the encoder's buffer; the buffer entry point prefers the buffer
	// form, so both reach the same method set, each through its own form
	// first.
	if cfg == nil || cfg.viewDescriptor == nil {
		if !d.options.NoDelegation {
			if sszEncoder, ok := source.(sszutils.DynamicEncoder); ok && d.delegable(source, "MarshalSSZEncoder") {
				err := sszEncoder.MarshalSSZEncoder(d, encoder)
				if err != nil {
					return err
				}

				encoder.Flush()
				return encoder.GetWriteError()
			}
			if marshaler, ok := source.(sszutils.DynamicMarshaler); ok && d.delegable(source, "MarshalSSZDyn") {
				newBuf, err := marshaler.MarshalSSZDyn(d, encoder.GetBuffer())
				if err != nil {
					return err
				}
				encoder.SetBuffer(newBuf)

				encoder.Flush()
				return encoder.GetWriteError()
			}
		}
	} else if viewEncoder, ok := source.(sszutils.DynamicViewEncoder); ok && !d.options.NoDelegation && d.delegable(source, "MarshalSSZEncoderView") {
		if marshalFn := viewEncoder.MarshalSSZEncoderView(cfg.viewDescriptor); marshalFn != nil {
			err := marshalFn(d, encoder)
			if err != nil {
				return err
			}

			encoder.Flush()
			return encoder.GetWriteError()
		}
	}

	sourceType := reflect.TypeOf(source)
	sourceValue := reflect.ValueOf(source)

	// Resolve schema type from view descriptor option
	schemaType := d.resolveSchemaType(sourceType, cfg)

	sourceTypeDesc, err := d.typeCache.GetTypeDescriptorWithSchema(sourceType, schemaType, nil, nil, nil)
	if err != nil {
		return err
	}

	ctx := reflection.NewReflectionCtx(d, d.options.LogCb, d.options.Verbose, d.options.NoFastSsz, d.options.NoDelegation, d.options.MaxNestingDepth)

	// The size is computed up front only to weigh the output against it. That
	// costs a second walk of the value, which streaming would otherwise not
	// need, and it is paid because the walk and the size pass can disagree:
	// a type whose own methods answer for a different value than the one being
	// marshalled produces bytes no decoder accepts, and streaming has already
	// put them on the wire by the time anything else could notice.
	size, err := ctx.SizeSSZ(sourceTypeDesc, sourceValue)
	if err != nil {
		return err
	}

	err = ctx.MarshalSSZ(sourceTypeDesc, sourceValue, encoder)
	if err != nil {
		return err
	}

	encoder.Flush()
	if werr := encoder.GetWriteError(); werr != nil {
		return werr
	}

	if int64(encoder.GetPosition()) != size {
		return sszutils.NewSszErrorf(sszutils.ErrInvalidValueRange, "ssz length does not match expected length (expected: %v, got: %v)", size, encoder.GetPosition())
	}
	return nil
}

// SizeSSZ calculates the size of the given source object when serialized using SSZ encoding.
//
// This method is useful for pre-allocating buffers with the exact size needed for serialization,
// avoiding unnecessary allocations and resizing. It dynamically evaluates the size based on the
// actual values in the source object, accurately handling variable-length fields such as slices
// and dynamic arrays.
//
// For types without dynamic fields, the size is calculated using the optimized fastssz SizeSSZ method
// when available. For types with dynamic fields, it traverses the entire structure to compute the
// exact serialized size.
//
// Parameters:
//   - source: Any Go value whose SSZ-encoded size needs to be calculated
//
// Returns:
//   - int: The exact number of bytes that would be produced by MarshalSSZ for this source
//   - error: An error if the size calculation fails due to unsupported types or invalid data
//
// For a value that encodes, the size is exact: it is the length MarshalSSZ
// produces, and both engines agree on it.
//
// For a value that does not encode -- a union holding data that does not match
// its selector, or a list past its limit, say -- the number means nothing, and
// what comes back depends on which engine ran. A type with generated code sizes
// itself through DynamicSizer, which returns a bare int and so cannot report the
// problem: it answers with whatever the shape adds up to, a plausible number
// that no encoding of the value will ever match, or with 0 where the shape
// itself is refused. The reflection engine returns an error for these two, but
// not for every value MarshalSSZ refuses: a bitvector with padding bits set, a
// bitlist with no termination bit or a bitlist past its limit is sized without
// one.
//
// So use this to size a buffer, not to decide whether a value is encodable.
// MarshalSSZ rejects such a value in either engine.
//
// Example:
//
//	state := &phase0.BeaconState{
//	    // ... populated state fields
//	}
//
//	size, err := ds.SizeSSZ(state)
//	if err != nil {
//	    log.Fatal("Failed to calculate size:", err)
//	}
//
//	// Pre-allocate buffer with exact size
//	buf := make([]byte, 0, size)
//	buf, err = ds.MarshalSSZTo(state, buf)
func (d *DynSsz) SizeSSZ(source any, opts ...CallOption) (int, error) {
	if source == nil {
		return 0, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}
	cfg := applyCallOptions(opts)

	// Skip view descriptor logic for types implementing DynamicSizer
	if cfg == nil || cfg.viewDescriptor == nil {
		if sizer, ok := source.(sszutils.DynamicSizer); ok && !d.options.NoDelegation && d.delegable(source, "SizeSSZDyn") {
			size := sizer.SizeSSZDyn(d)
			if err := checkDelegatedSize(source, size); err != nil {
				return 0, err
			}
			return size, nil
		}
	} else if viewSizer, ok := source.(sszutils.DynamicViewSizer); ok && !d.options.NoDelegation && d.delegable(source, "SizeSSZDynView") {
		sizeFn := viewSizer.SizeSSZDynView(cfg.viewDescriptor)
		if sizeFn != nil {
			size := sizeFn(d)
			if err := checkDelegatedSize(source, size); err != nil {
				return 0, err
			}
			return size, nil
		}
	}

	sourceType := reflect.TypeOf(source)
	sourceValue := reflect.ValueOf(source)

	// Resolve schema type from view descriptor option
	schemaType := d.resolveSchemaType(sourceType, cfg)

	sourceTypeDesc, err := d.typeCache.GetTypeDescriptorWithSchema(sourceType, schemaType, nil, nil, nil)
	if err != nil {
		return 0, err
	}

	ctx := reflection.NewReflectionCtx(d, d.options.LogCb, d.options.Verbose, d.options.NoFastSsz, d.options.NoDelegation, d.options.MaxNestingDepth)

	size, err := ctx.SizeSSZ(sourceTypeDesc, sourceValue)
	// Every size is bounded to the SSZ size limit where it enters the size
	// domain, and that limit is the platform int where the int is narrower, so
	// the value fits; the bound is stated where the conversion is made.
	if err != nil || size > math.MaxInt {
		return 0, cmp.Or(err, sszutils.ErrPlatformOverflowWidthFn("SSZ size", uint64(size)))
	}
	return int(size), nil
}

// acquireBufferDecoder returns an idle buffer decoder reading buf.
func (d *DynSsz) acquireBufferDecoder(buf []byte) *sszutils.BufferDecoder {
	if dec, ok := d.bufferDecoders.Get().(*sszutils.BufferDecoder); ok {
		dec.Reset(buf)
		return dec
	}
	return sszutils.NewBufferDecoder(buf)
}

// releaseBufferDecoder returns dec to the idle decoders, without the input
// it read, which belongs to the caller.
func (d *DynSsz) releaseBufferDecoder(dec *sszutils.BufferDecoder) {
	dec.Reset(nil)
	d.bufferDecoders.Put(dec)
}

// UnmarshalSSZ decodes the given SSZ-encoded data into the target object.
//
// This method is the counterpart to MarshalSSZ, reconstructing Go values from their SSZ representation.
// It dynamically handles decoding for types with both static and dynamic field sizes, automatically
// using fastssz for optimal performance when applicable.
//
// The target must be a pointer to a value of the appropriate type. The method will allocate memory
// for slices and initialize pointer fields as needed during decoding.
//
// Parameters:
//   - target: A pointer to the Go value where the decoded data will be stored. Must be a pointer.
//   - ssz: The SSZ-encoded data to decode
//
// Returns:
//   - error: An error if decoding fails due to:
//   - Invalid SSZ format
//   - Type mismatches between the data and target
//   - Insufficient or excess data
//   - Unsupported types
//
// The method ensures that all bytes in the ssz parameter are consumed during decoding. If there are
// leftover bytes, an error is returned indicating incomplete consumption.
//
// Example:
//
//	var header phase0.BeaconBlockHeader
//	err := ds.UnmarshalSSZ(&header, encodedData)
//	if err != nil {
//	    log.Fatal("Failed to unmarshal:", err)
//	}
//	fmt.Printf("Decoded header for slot %d\n", header.Slot)
func (d *DynSsz) UnmarshalSSZ(target any, ssz []byte, opts ...CallOption) error {
	if target == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "target must not be nil")
	}
	cfg := applyCallOptions(opts)

	// A nil typed pointer cannot receive a decode through any path; the
	// delegate methods would dereference it.
	if targetValue := reflect.ValueOf(target); targetValue.Kind() == reflect.Ptr && targetValue.IsNil() {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "target pointer must not be nil")
	}

	// This entry point prefers the buffer form and bridges the streaming form
	// through a buffer decoder; the reader entry point prefers the streaming
	// form, so both reach the same method set, each through its own form
	// first. The bridged decode must consume the whole buffer, as a
	// buffer unmarshaler does.
	if cfg == nil || cfg.viewDescriptor == nil {
		if !d.options.NoDelegation {
			if unmarshaler, ok := target.(sszutils.DynamicUnmarshaler); ok && d.delegable(target, "UnmarshalSSZDyn") {
				return unmarshaler.UnmarshalSSZDyn(d, ssz)
			}
			if sszDecoder, ok := target.(sszutils.DynamicDecoder); ok && d.delegable(target, "UnmarshalSSZDecoder") {
				dec := d.acquireBufferDecoder(ssz)
				err := sszDecoder.UnmarshalSSZDecoder(d, dec)
				remaining := len(ssz) - dec.GetPosition()
				d.releaseBufferDecoder(dec)
				if err != nil {
					return err
				}
				if remaining > 0 {
					return sszutils.ErrTrailingDataFn(remaining)
				}
				return nil
			}
		}
	} else if viewUnmarshaler, ok := target.(sszutils.DynamicViewUnmarshaler); ok && !d.options.NoDelegation && d.delegable(target, "UnmarshalSSZDynView") {
		if unmarshalFn := viewUnmarshaler.UnmarshalSSZDynView(cfg.viewDescriptor); unmarshalFn != nil {
			return unmarshalFn(d, ssz)
		}
	}

	targetType := reflect.TypeOf(target)
	targetValue := reflect.ValueOf(target)

	// Resolve schema type from view descriptor option
	schemaType := d.resolveSchemaType(targetType, cfg)

	targetTypeDesc, err := d.typeCache.GetTypeDescriptorWithSchema(targetType, schemaType, nil, nil, nil)
	if err != nil {
		return err
	}

	if targetTypeDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer == 0 {
		return sszutils.NewSszError(sszutils.ErrTypeMismatch, "target must be a pointer")
	}

	ctx := reflection.NewReflectionCtx(d, d.options.LogCb, d.options.Verbose, d.options.NoFastSsz, d.options.NoDelegation, d.options.MaxNestingDepth)

	decoder := d.acquireBufferDecoder(ssz)
	decoder.PushLimit(len(ssz))

	err = ctx.UnmarshalSSZ(targetTypeDesc, targetValue, decoder)
	if err != nil {
		d.releaseBufferDecoder(decoder)
		return err
	}

	consumedDiff := decoder.PopLimit()
	d.releaseBufferDecoder(decoder)
	if consumedDiff != 0 {
		return sszutils.NewSszErrorf(sszutils.ErrOffset, "did not consume full ssz range (diff: %v, ssz size: %v)", consumedDiff, len(ssz))
	}

	return nil
}

// acquireStreamDecoder returns an idle stream decoder reading r: size bytes
// of it, or for a negative size a stream of unknown length up to
// maxStreamSize. It keeps the read buffer of its previous use.
func (d *DynSsz) acquireStreamDecoder(r io.Reader, size, maxStreamSize int) *sszutils.StreamDecoder {
	bufSize := d.options.StreamReaderBufferSize
	dec, reused := d.streamDecoders.Get().(*sszutils.StreamDecoder)
	switch {
	case reused && size >= 0:
		dec.Reset(r, size, bufSize)
	case reused:
		dec.ResetUnknown(r, bufSize, maxStreamSize)
	case size >= 0:
		dec = sszutils.NewStreamDecoder(r, size, bufSize)
	default:
		dec = sszutils.NewUnknownStreamDecoder(r, bufSize, maxStreamSize)
	}
	return dec
}

// releaseStreamDecoder returns dec to the idle stream decoders, with its read
// buffer.
func (d *DynSsz) releaseStreamDecoder(dec *sszutils.StreamDecoder) {
	dec.Reset(nil, 0, d.options.StreamReaderBufferSize)
	d.streamDecoders.Put(dec)
}

// UnmarshalSSZReader decodes SSZ-encoded data from an io.Reader directly into the target object.
//
// This method implements memory-efficient streaming deserialization for SSZ data, reading incrementally
// from any io.Reader source. Unlike UnmarshalSSZ which requires the complete data in memory as a byte
// slice, this method processes data in chunks, making it ideal for large files, network streams, or
// memory-constrained environments.
//
// The implementation handles SSZ's offset-based encoding for dynamic fields by:
//   - Reading offsets to determine field boundaries for variable-length data
//   - Using limited readers to enforce exact byte consumption per field
//   - Processing static fields directly from the stream
//   - Dynamically allocating slices based on discovered sizes
//
// Parameters:
//   - target: A pointer to the Go value where decoded data will be stored. Must be a pointer
//     to a type compatible with SSZ decoding. The method will allocate memory for slices
//     and initialize pointer fields as needed during decoding.
//   - r: An io.Reader source containing the SSZ-encoded data. Common readers include:
//   - os.File for file input
//   - net.Conn for network reception
//   - bytes.Reader for in-memory data
//   - Any custom io.Reader implementation
//   - size: The expected total size of the SSZ data in bytes. A negative size enables
//     "unknown size" mode: the payload is consumed to EOF without being materialised,
//     so the memory savings of streaming still apply.
//
// A non-negative size is trusted input. It is the extent every region is
// measured against and the most that is read from r, and the decoder sizes its
// allocations from it before the bytes arrive; it is not subject to
// WithMaxStreamSize. It must therefore come from a source you control, such as
// the stat() result of a local file or a length your own protocol has already
// validated, never from an untrusted remote peer. A size taken from untrusted
// framing lets the peer choose how much memory the decode commits before
// sending anything: the heap reserved for a list is the declared element
// count times the Go element size, so a few bytes carrying a declared 64 MiB
// list of pointer elements reserve 512 MiB up front and hold it for as long as
// the peer keeps the connection open. For input that cannot be trusted pass a
// negative size and bound the decode with WithMaxStreamSize or
// WithStreamSizeLimit instead.
//
// Unknown-size mode is possible because SSZ is self-delimiting for every region
// except the trailing one, so the missing length only ever affects the last
// dynamic child at each nesting level. It is bounded by WithMaxStreamSize, or
// by WithStreamSizeLimit when the call passes one.
// That is a wire-byte allowance, not a deadline, cancellation mechanism, or
// decoded-object heap limit. Use the smallest application-specific cap your
// schema permits.
//
// EOF is the message boundary in unknown-size mode. A raw connection is safe
// only when it carries one SSZ payload and EOF unambiguously ends that payload.
// Long-lived network readers need protocol framing instead; every network
// reader also needs a deadline or cancellation mechanism, since a peer can stay
// below the byte allowance while withholding EOF forever. io.Reader itself has
// no context support, so cancellation usually closes the reader/connection.
//
// Two caveats apply to unknown-size mode:
//   - Errors are less precise. Checks that a known length would catch up front —
//     a truncated fixed section, an offset past the end, a misaligned list —
//     instead surface as ErrUnexpectedEOF when the read runs out. The accept/reject
//     decision is unchanged; only the diagnostic differs.
//   - Types whose SSZ methods were produced by dynamic-ssz v1.3.2 or earlier must be
//     regenerated before decoding without a size. Older generated decoders size
//     the trailing region from the remaining-length estimate, so they reject
//     valid input or allocate up to WithMaxStreamSize before failing. Passing an
//     explicit size keeps working with them.
//
// Returns:
//   - error: An error if decoding fails due to:
//   - I/O read failures
//   - Invalid SSZ format or structure
//   - Type mismatches between data and target
//   - Unexpected EOF or excess data
//   - Size constraint violations
//
// The method ensures strict compliance with SSZ specifications, validating that:
//   - All expected bytes are consumed (when size is specified)
//   - Dynamic field offsets are valid and properly ordered
//   - Field boundaries are respected
//   - No data is left unread
//
// Example usage:
//
//	// Read from file
//	file, err := os.Open("beacon_state.ssz")
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer file.Close()
//
//	// Get file size for exact reading
//	info, _ := file.Stat()
//	var state phase0.BeaconState
//	err = ds.UnmarshalSSZReader(&state, file, info.Size())
//	if err != nil {
//	    log.Fatal("Failed to read state:", err)
//	}
//
//	// Read one EOF-framed payload from a connection. A deadline is required:
//	// WithMaxStreamSize limits bytes, not how long the peer may withhold EOF.
//	conn, _ := net.Dial("tcp", "localhost:8080")
//	defer conn.Close()
//	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
//	var block phase0.BeaconBlock
//	err = ds.UnmarshalSSZReader(&block, conn, -1)
func (d *DynSsz) UnmarshalSSZReader(target any, r io.Reader, size int, opts ...CallOption) error {
	if target == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "target must not be nil")
	}
	if r == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "reader must not be nil")
	}

	cfg := applyCallOptions(opts)

	// A negative size selects unknown-length mode: the payload is consumed to
	// EOF without being materialised. SSZ is self-delimiting for every region
	// except the trailing one, so the missing length only ever affects the last
	// dynamic child at each nesting level.
	knownSize := size >= 0
	var decoder *sszutils.StreamDecoder
	if knownSize {
		// The declared size is trusted input: it bounds the regions and the
		// reads and sizes the allocations, so it has no ceiling of its own.
		decoder = d.acquireStreamDecoder(r, size, 0)
		decoder.PushLimit(size)
	} else {
		maxStreamSize := d.options.MaxStreamSize
		if cfg != nil && cfg.maxStreamSize > 0 {
			maxStreamSize = cfg.maxStreamSize
		}
		decoder = d.acquireStreamDecoder(r, size, maxStreamSize)
		// Fill the read buffer once up front. If the whole payload fits, EOF is
		// observed immediately and the length becomes exact, so the decode runs
		// on the known-length path with all of its fail-fast validation intact.
		if err := decoder.Prefill(); err != nil {
			d.releaseStreamDecoder(decoder)
			return err
		}
		decoder.PushOpenLimit()
	}

	err := d.unmarshalSSZReader(target, decoder, size, cfg)
	d.releaseStreamDecoder(decoder)

	return err
}

// unmarshalSSZReader is UnmarshalSSZReader on the decoder it took, positioned
// in the root region.
func (d *DynSsz) unmarshalSSZReader(target any, decoder *sszutils.StreamDecoder, size int, cfg *callConfig) error {
	knownSize := size >= 0

	// finish closes the root region, asserting the input was fully consumed.
	finish := func() error {
		if !knownSize {
			return decoder.FinishRegion()
		}
		if consumedDiff := decoder.PopLimit(); consumedDiff != 0 {
			return sszutils.NewSszErrorf(sszutils.ErrOffset, "did not consume full ssz range (diff: %v, ssz size: %v)", consumedDiff, size)
		}
		return nil
	}

	// A nil typed pointer cannot receive a decode through any path; the
	// delegate methods would dereference it.
	if targetValue := reflect.ValueOf(target); targetValue.Kind() == reflect.Ptr && targetValue.IsNil() {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "target pointer must not be nil")
	}

	// This entry point prefers the streaming form and bridges the buffer form
	// by reading the full region first; the buffer entry point prefers the
	// buffer form, so both reach the same method set, each through its own
	// form first.
	if cfg == nil || cfg.viewDescriptor == nil {
		if !d.options.NoDelegation {
			if sszDecoder, ok := target.(sszutils.DynamicDecoder); ok && d.delegable(target, "UnmarshalSSZDecoder") {
				err := sszDecoder.UnmarshalSSZDecoder(d, decoder)
				if err != nil {
					return err
				}

				return finish()
			}
			if unmarshaler, ok := target.(sszutils.DynamicUnmarshaler); ok && d.delegable(target, "UnmarshalSSZDyn") {
				var sszBuf []byte
				var err error
				if decoder.LengthKnown() {
					sszBuf, err = decoder.DecodeBytesBuf(decoder.GetLength())
				} else {
					sszBuf, err = decoder.DecodeRemaining(-1)
				}
				if err != nil {
					return err
				}
				if err := unmarshaler.UnmarshalSSZDyn(d, sszBuf); err != nil {
					return err
				}

				return finish()
			}
		}
	} else if viewDecoder, ok := target.(sszutils.DynamicViewDecoder); ok && !d.options.NoDelegation && d.delegable(target, "UnmarshalSSZDecoderView") {
		if unmarshalFn := viewDecoder.UnmarshalSSZDecoderView(cfg.viewDescriptor); unmarshalFn != nil {
			err := unmarshalFn(d, decoder)
			if err != nil {
				return err
			}

			return finish()
		}
	}

	targetType := reflect.TypeOf(target)
	targetValue := reflect.ValueOf(target)

	// Resolve schema type from view descriptor option
	schemaType := d.resolveSchemaType(targetType, cfg)

	targetTypeDesc, err := d.typeCache.GetTypeDescriptorWithSchema(targetType, schemaType, nil, nil, nil)
	if err != nil {
		return err
	}

	if targetTypeDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer == 0 {
		return sszutils.NewSszError(sszutils.ErrTypeMismatch, "target must be a pointer")
	}

	ctx := reflection.NewReflectionCtx(d, d.options.LogCb, d.options.Verbose, d.options.NoFastSsz, d.options.NoDelegation, d.options.MaxNestingDepth)

	err = ctx.UnmarshalSSZ(targetTypeDesc, targetValue, decoder)
	if err != nil {
		return err
	}

	return finish()
}

// HashTreeRoot computes the hash tree root of the given source object according to SSZ specifications.
//
// The hash tree root is a cryptographic commitment to the entire data structure, used extensively
// in Ethereum's consensus layer for creating Merkle proofs and maintaining state roots. This method
// implements the SSZ hash tree root algorithm, which recursively hashes all fields and combines
// them using binary Merkle trees.
//
// For optimal performance, the method uses a hasher pool to reuse hasher instances across calls.
// When NoFastHash is false (default), it uses the optimized gohashtree implementation. For types
// without dynamic fields, it automatically delegates to fastssz's HashTreeRoot method when available.
//
// The root is computed with SHA256 unless the instance or the call names
// another hash algorithm (WithDefaultHashAlgorithm, WithHashAlgorithm). A
// hash algorithm whose chunks are not 32 bytes has no root this method can
// return: it fails with sszutils.ErrChunkSizeMismatch, and HashTreeRootTo
// returns the root of any size.
//
// Parameters:
//   - source: Any Go value for which to compute the hash tree root
//
// Returns:
//   - [32]byte: The computed hash tree root
//   - error: An error if the computation fails due to unsupported types or hashing errors
//
// The method handles all SSZ-supported types including:
//   - Basic types (bool, uint8, uint16, uint32, uint64)
//   - Fixed-size and variable-size arrays
//   - Structs with nested fields
//   - Slices with proper limit handling
//   - Bitlists with maximum size constraints
//
// Example:
//
//	block := &phase0.BeaconBlock{
//	    Slot:          12345,
//	    ProposerIndex: 42,
//	    // ... other fields
//	}
//
//	root, err := ds.HashTreeRoot(block)
//	if err != nil {
//	    log.Fatal("Failed to compute root:", err)
//	}
//	fmt.Printf("Block root: %x\n", root)
func (d *DynSsz) HashTreeRoot(source any, opts ...CallOption) (root [32]byte, err error) {
	if source == nil {
		return root, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}
	cfg := applyCallOptions(opts)
	alg, err := d.hashAlgorithm(source, cfg)
	if err != nil {
		return root, err
	}
	if chunk := alg.ChunkSize(); chunk != len(root) {
		return root, sszutils.NewSszErrorf(sszutils.ErrChunkSizeMismatch, "the hash algorithm gives a root of %d bytes", chunk)
	}
	pool := alg.Pool()
	hh := pool.Get()
	defer func() {
		pool.Put(hh)
	}()

	if walkErr := d.walkRoot(source, hh, cfg); walkErr != nil {
		return root, walkErr
	}

	return hh.HashRoot()
}

// HashTreeRootTo computes the hash tree root of the given source object and
// appends it to buf, returning the extended slice.
//
// It is HashTreeRoot for a root of any size: the root is one chunk of the
// hash algorithm the value is merkleized with, which the instance, the call
// (WithHashAlgorithm) or the type of the value (ssz-hash) names, and 32 bytes
// for SHA256. On an error buf is returned as it is.
//
// Example:
//
//	root, err := ds.HashTreeRootTo(block, nil, dynssz.WithHashAlgorithm(alg))
func (d *DynSsz) HashTreeRootTo(source any, buf []byte, opts ...CallOption) ([]byte, error) {
	if source == nil {
		return buf, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}
	cfg := applyCallOptions(opts)
	alg, err := d.hashAlgorithm(source, cfg)
	if err != nil {
		return buf, err
	}

	pool := alg.Pool()
	hh := pool.Get()
	defer func() {
		pool.Put(hh)
	}()

	if walkErr := d.walkRoot(source, hh, cfg); walkErr != nil {
		return buf, walkErr
	}

	return hh.HashRootTo(buf)
}

// walkRoot merkleizes source into a pooled hasher, which is gated into async
// hashing when the instance asks for it.
func (d *DynSsz) walkRoot(source any, hh *hasher.Hasher, cfg *callConfig) error {
	if d.options.AsyncHashing {
		hh.SetAsyncHashing(true)
	}

	return d.hashTreeRootWith(source, hh, cfg)
}

// HashTreeRootWith computes the hash tree root of the given source object according to SSZ specifications.
//
// This method is similar to HashTreeRoot, but allows for custom hasher instances to be used.
// It dynamically handles hashing for types with both static and dynamic field sizes, automatically
// using fastssz for optimal performance when applicable.
//
// Parameters:
//   - source: Any Go value for which to compute the hash tree root
//   - hh: The HashWalker instance to use for hashing. It may be a clean walker
//     or an in-progress one; the source is merkleized as a subtree at the
//     walker's current position. On a non-nil error the walker is left in an
//     indeterminate state (unbalanced scopes / partial buffer); the caller must
//     reset or discard it before reusing it, otherwise a subsequent root is
//     corrupted. (The pooled HashTreeRoot entry point handles this
//     automatically.)
//
// Returns:
//   - error: An error if the computation fails due to unsupported types or hashing errors
//
// The method handles all SSZ-supported types including:
//   - Basic types (bool, uint8, uint16, uint32, uint64)
//   - Fixed-size and variable-size arrays
//   - Structs with nested fields
//   - Slices with proper limit handling
//   - Bitlists with maximum size constraints
//
// Example:
//
//	block := &phase0.BeaconBlock{
//	    Slot:          12345,
//	    ProposerIndex: 42,
//	    // ... other fields
//	}
//
//	hh := &hasher.Hasher{}
//	err := ds.HashTreeRootWith(block, hh)
//	if err != nil {
//	    log.Fatal("Failed to compute root:", err)
//	}
//	fmt.Printf("Block root: %x\n", hh.HashRoot())
func (d *DynSsz) HashTreeRootWith(source any, hh sszutils.HashWalker, opts ...CallOption) error {
	if source == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}
	if hh == nil {
		return sszutils.NewSszError(sszutils.ErrInvalidValueRange, "hash walker must not be nil")
	}
	cfg := applyCallOptions(opts)
	if cfg != nil && cfg.hashAlgorithm != nil && !hasher.AlgorithmOf(hh).Compatible(cfg.hashAlgorithm) {
		return sszutils.NewSszError(sszutils.ErrHashAlgorithmMismatch, "the walker hashes with another algorithm than the call names")
	}

	return d.hashTreeRootWith(source, hh, cfg)
}

// hashTreeRootWith merkleizes source into hh under the parsed call options.
func (d *DynSsz) hashTreeRootWith(source any, hh sszutils.HashWalker, cfg *callConfig) error {
	// Skip view descriptor logic for types implementing DynamicHashRoot
	if cfg == nil || cfg.viewDescriptor == nil {
		if hasher, ok := source.(sszutils.DynamicHashRoot); ok && !d.options.NoDelegation && d.delegable(source, "HashTreeRootWithDyn") {
			err := hasher.HashTreeRootWithDyn(d, hh)
			if err != nil {
				return err
			}
			// A delegate may leave only the packed bytes of its value; the
			// root is one leaf.
			hh.FillUpTo32()
			return hh.HashErr()
		}
	} else if viewHasher, ok := source.(sszutils.DynamicViewHashRoot); ok && !d.options.NoDelegation && d.delegable(source, "HashTreeRootWithDynView") {
		if hashFn := viewHasher.HashTreeRootWithDynView(cfg.viewDescriptor); hashFn != nil {
			err := hashFn(d, hh)
			if err != nil {
				return err
			}
			hh.FillUpTo32()
			return hh.HashErr()
		}
	}

	sourceType := reflect.TypeOf(source)
	sourceValue := reflect.ValueOf(source)

	// Resolve schema type from view descriptor option
	schemaType := d.resolveSchemaType(sourceType, cfg)

	sourceTypeDesc, err := d.typeCache.GetTypeDescriptorWithSchema(sourceType, schemaType, nil, nil, nil)
	if err != nil {
		return err
	}

	ctx := reflection.NewReflectionCtx(d, d.options.LogCb, d.options.Verbose, d.options.NoFastSsz, d.options.NoDelegation, d.options.MaxNestingDepth)

	err = ctx.HashTreeRoot(sourceTypeDesc, sourceValue, hh)
	if err != nil {
		return err
	}

	return hh.HashErr()
}

// GetTree builds and returns the complete Merkle tree for the given value.
//
// This method constructs a full Merkle tree representation of the SSZ-encoded structure,
// which is useful for proof generation, debugging, and understanding the internal tree structure.
// The returned tree can be used to generate Merkle proofs for any field or value within the structure.
//
// The tree construction follows the same SSZ merkleization rules as HashTreeRoot, but instead
// of returning just the root hash, it provides access to the complete tree with all intermediate
// nodes. This enables:
//   - Generating Merkle proofs for specific fields using tree.Prove(index)
//   - Debugging tree structure with tree.Show(maxDepth)
//   - Understanding how different fields map to generalized indices
//   - Analyzing the progressive vs binary tree structures
//
// Parameters:
//   - source: Any Go value to be converted to a Merkle tree. Must be SSZ-compatible.
//
// Returns:
//   - *treeproof.Node: The root node of the complete Merkle tree
//   - error: An error if tree construction fails due to unsupported types or encoding errors
//
// The returned tree supports:
//   - Navigation: Use Get(index) to fetch nodes by generalized index
//   - Proof generation: Use Prove(index) to generate Merkle proofs
//   - Debugging: Use Show(maxDepth) to visualize the tree structure
//   - Multi-proofs: Use ProveMulti(indices) for efficient batch proofs
//
// Example:
//
//	// Build tree for a beacon block
//	tree, err := ds.GetTree(beaconBlock)
//	if err != nil {
//	    log.Fatal("Failed to build tree:", err)
//	}
//
//	// Show tree structure (limited to 3 levels deep)
//	tree.Show(3)
//
//	// Generate proof for a specific field at generalized index 25
//	proof, err := tree.Prove(25)
//	if err != nil {
//	    log.Fatal("Failed to generate proof:", err)
//	}
//
//	// Verify the proof against the tree root
//	isValid, err := treeproof.VerifyProof(tree.Hash(), proof)
//
// Note: For progressive containers (with ssz-index tags), the tree structure will be
// progressive rather than binary, which affects the generalized indices of fields.
//
// On success the returned tree is fully hashed: every branch node already
// holds its cached hash, so the tree is read-only and safe to share across
// goroutines for concurrent Prove/ProveMulti/Hash/Value calls. On error the
// tree is returned alongside it but may be only partially finalized: every
// hash cached in it is valid, and a later Finalize resumes from those
// caches, but it must not be shared across goroutines until one succeeds.
func (d *DynSsz) GetTree(source any, opts ...CallOption) (*treeproof.Node, error) {
	if source == nil {
		return nil, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}
	// The tree is compressed with the algorithm this call hashes with, so one
	// value gives one root whichever entry point a caller reaches for.
	cfg := applyCallOptions(opts)
	alg, err := d.hashAlgorithm(source, cfg)
	if err != nil {
		return nil, err
	}
	w := treeproof.NewWrapper(treeproof.WithAlgorithm(alg))

	if walkErr := d.hashTreeRootWith(source, w, cfg); walkErr != nil {
		return nil, walkErr
	}

	// Finalize all node hashes up front: batched hashing during finalization
	// is cheaper than the lazy per-pair path, and the finalized tree is
	// immutable and safe for concurrent proof generation.
	node, err := w.Root()
	if err != nil {
		return nil, err
	}
	// On a finalization error the partially finalized tree is returned
	// alongside the error; every hash cached in it is valid.
	finalizeErr := node.Finalize()

	return node, finalizeErr
}

// hashAlgorithm is the algorithm a call hashes source with: the one the call
// names, else the one the type of source declares with ssz-hash, else the
// default of the instance, else SHA256. Under a view the declaration of the
// view type is read before that of the data type. NoFastHash selects the
// pure Go counterpart.
func (d *DynSsz) hashAlgorithm(source any, cfg *callConfig) (*hasher.Algorithm, error) {
	var alg *hasher.Algorithm
	if cfg != nil {
		alg = cfg.hashAlgorithm
	}
	if alg == nil {
		declared, err := d.declaredHashAlgorithm(source, cfg)
		if err != nil {
			return nil, err
		}
		alg = declared
	}
	if alg == nil {
		alg = d.options.HashAlgorithm
	}
	if alg == nil {
		alg = hasher.SHA256
	}
	if d.options.NoFastHash {
		return alg.Native(), nil
	}

	return alg, nil
}

// declaredHashAlgorithm returns the algorithm the type of source declares
// with an ssz-hash annotation, or nil when it declares none.
func (d *DynSsz) declaredHashAlgorithm(source any, cfg *callConfig) (*hasher.Algorithm, error) {
	name, declared := "", false
	if cfg != nil && cfg.viewDescriptor != nil {
		name, declared = sszutils.LookupHashAnnotation(reflect.TypeOf(cfg.viewDescriptor))
	}
	if !declared {
		name, declared = sszutils.LookupHashAnnotation(reflect.TypeOf(source))
	}
	if !declared {
		return nil, nil
	}

	alg, ok := hasher.AlgorithmByName(name)
	if !ok {
		return nil, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "ssz-hash names %q, which is no registered hash algorithm", name)
	}

	return alg, nil
}

// ValidateType validates whether a given type is compatible with SSZ encoding/decoding.
//
// This method performs a comprehensive analysis of the provided type to determine if it can be
// successfully serialized and deserialized according to SSZ specifications. It recursively
// validates all nested types within structs, arrays, and slices, ensuring complete compatibility
// throughout the type hierarchy.
//
// The validation process checks for:
//   - Supported primitive types (bool, uint8, uint16, uint32, uint64)
//   - Valid composite types (arrays, slices, structs)
//   - Proper SSZ tags on slice fields (ssz-size, ssz-max, dynssz-size, dynssz-max)
//   - Correct tag syntax and values
//   - No unsupported types (maps, channels, functions, multi-level pointers;
//     signed integers and floats need WithExtendedTypes)
//
// When a view descriptor is provided via WithViewDescriptor option, the method validates:
//   - The schema type (view descriptor) is compatible with SSZ
//   - Schema fields can be mapped to corresponding runtime fields by name
//   - Field type compatibility between schema and runtime types
//
// This method is particularly useful for:
//   - Pre-validation before attempting marshalling/unmarshalling operations
//   - Development-time type checking to catch errors early
//   - Runtime validation of dynamically constructed types
//   - Ensuring type compatibility when integrating with external systems
//   - Validating view descriptor compatibility with runtime types
//
// Parameters:
//   - t: The reflect.Type to validate for SSZ compatibility
//   - opts: Optional CallOptions, including WithViewDescriptor for fork-dependent validation
//
// Returns:
//   - error: nil if the type is valid for SSZ encoding/decoding, or a descriptive error
//     explaining why the type is incompatible. The error message includes details about
//     the specific field or type that caused the validation failure.
//
// A type can be valid for encoding yet refuse a hash tree root: a list or
// bitlist without an ssz-max limit encodes, but has no standard SSZ hash tree
// root unless extended types hash it as an unbounded list. ValidateType
// answers the encoding question.
//
// Example usage:
//
//	type MyStruct struct {
//	    ValidField   uint64
//	    InvalidField map[string]int  // maps cannot be serialized
//	}
//
//	err := ds.ValidateType(reflect.TypeOf(MyStruct{}))
//	if err != nil {
//	    log.Fatal("Type validation failed:", err)
//	}
//
//	// With view descriptor validation:
//	err = ds.ValidateType(reflect.TypeOf(RuntimeBody{}), WithViewDescriptor(&AltairBodyView{}))
//
// The method validates at the type level without requiring an instance of the type,
// making it suitable for early validation scenarios. For performance-critical paths,
// validation results can be cached as type compatibility doesn't change at runtime.
func (d *DynSsz) ValidateType(t reflect.Type, opts ...CallOption) error {
	cfg := applyCallOptions(opts)
	schemaType := d.resolveSchemaType(t, cfg)

	// Attempt to get type descriptor which will validate the type structure.
	// When a view descriptor is specified, this validates the schema/runtime pairing.
	_, err := d.typeCache.GetTypeDescriptorWithSchema(t, schemaType, nil, nil, nil)
	if err != nil {
		return fmt.Errorf("type validation failed: %w", err)
	}

	return nil
}

// GetProofs generates Merkle proofs for the given generalized indices
// without materializing the value's proof tree. The value is hashed through
// the regular optimized hashing path while a proof capture shadows just the
// subtrees the requested paths descend into, so the cost stays close to a
// plain HashTreeRoot and memory stays bounded by the retained proof paths
// (plus any subtree whose layout depends on runtime data, which is kept
// whole). All SSZ shapes are supported, and the walk delegates to generated
// code exactly like HashTreeRoot does.
//
// The value is hashed with the algorithm HashTreeRoot picks for the same
// call. The proofs are returned in the order of the given indices and verify
// against the value's HashTreeRoot via treeproof.VerifyProof, which is given
// that algorithm (treeproof.WithAlgorithm) when it is not SHA256.
func (d *DynSsz) GetProofs(source any, gindices []int, opts ...CallOption) ([]*treeproof.Proof, error) {
	if source == nil {
		return nil, sszutils.NewSszError(sszutils.ErrInvalidValueRange, "source must not be nil")
	}

	cfg := applyCallOptions(opts)
	sourceType := reflect.TypeOf(source)
	schemaType := d.resolveSchemaType(sourceType, cfg)

	sourceTypeDesc, err := d.typeCache.GetTypeDescriptorWithSchema(sourceType, schemaType, nil, nil, nil)
	if err != nil {
		return nil, err
	}

	sched, err := treeproof.BuildProofSchedule(sourceTypeDesc, gindices)
	if err != nil {
		return nil, err
	}

	// The hasher and the capture compress with the algorithm this call hashes
	// with, so the pruned tree answers with the root every other entry point
	// gives.
	alg, err := d.hashAlgorithm(source, cfg)
	if err != nil {
		return nil, err
	}
	pool := alg.Pool()
	hh := pool.Get()
	defer pool.Put(hh)
	if d.options.AsyncHashing {
		hh.SetAsyncHashing(true)
	}

	w := treeproof.NewProofHasher(sched, hh)
	err = d.hashTreeRootWith(source, w, cfg)
	if err != nil {
		return nil, err
	}
	tree, err := w.ProofTree()
	if err != nil {
		return nil, err
	}

	proofs := make([]*treeproof.Proof, len(gindices))
	for i, gindex := range gindices {
		proof, err := tree.Prove(gindex)
		if err != nil {
			return nil, err
		}
		proofs[i] = proof
	}

	return proofs, nil
}
