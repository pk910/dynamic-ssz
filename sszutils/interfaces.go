// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

// Package sszutils provides shared interfaces, encoding/decoding primitives,
// and utility functions for SSZ (Simple Serialize) operations.
//
// It defines the core interfaces used across the dynamic-ssz library:
// encoder/decoder abstractions for both buffer and stream modes, hash walker
// for merkle tree computation, and compatibility interfaces for interoperating
// with fastssz and dynamic SSZ implementations.
package sszutils

import "math/bits"

// FastsszValueMarshaler is the interface implemented by types that marshal
// themselves into a buffer of their own.
type FastsszValueMarshaler interface {
	MarshalSSZ() ([]byte, error)
}

// FastsszBufferMarshaler is the interface implemented by types that marshal
// themselves by appending to the caller's buffer.
type FastsszBufferMarshaler interface {
	MarshalSSZTo(dst []byte) ([]byte, error)
}

// FastsszSizer is the interface implemented by types that report their own SSZ
// encoded size.
type FastsszSizer interface {
	SizeSSZ() int
}

// FastsszMarshaler is the interface implemented by types that can marshal themselves into valid SZZ using fastssz.
// Each of its methods is also an interface of its own, since a type may provide
// any of them alone and is delegated to for what it provides.
type FastsszMarshaler interface {
	FastsszBufferMarshaler
	FastsszValueMarshaler
	FastsszSizer
}

// FastsszUnmarshaler is the interface implemented by types that can unmarshal a SSZ description of themselves
type FastsszUnmarshaler interface {
	UnmarshalSSZ(buf []byte) error
}

// FastsszHashRoot is the interface implemented by types that can compute their
// SSZ hash tree root using fastssz.
type FastsszHashRoot interface {
	HashTreeRoot() ([32]byte, error)
}

// FastsszHashRootWith is the interface implemented by types that hash themselves
// into a walker the caller supplies. A type whose method takes an equivalent
// walker interface from another package (fastssz's ssz.HashWalker, say) is
// called the same way, so the library probes the method's signature rather than
// this interface; it names the canonical form.
type FastsszHashRootWith interface {
	HashTreeRootWith(hw HashWalker) error
}

// DynamicMarshaler is the interface implemented by types that can marshal themselves using dynamic SSZ
type DynamicMarshaler interface {
	MarshalSSZDyn(ds DynamicSpecs, buf []byte) ([]byte, error)
}

// DynamicEncoder is the interface implemented by types that can marshal themselves using dynamic SSZ and an encoder
type DynamicEncoder interface {
	MarshalSSZEncoder(ds DynamicSpecs, encoder Encoder) error
}

// DynamicUnmarshaler is the interface implemented by types that can unmarshal using dynamic SSZ
type DynamicUnmarshaler interface {
	UnmarshalSSZDyn(ds DynamicSpecs, buf []byte) error
}

// DynamicDecoder is the interface implemented by types that can unmarshal using dynamic SSZ and a decoder
type DynamicDecoder interface {
	UnmarshalSSZDecoder(ds DynamicSpecs, decoder Decoder) error
}

// DynamicSizer is the interface implemented by types that can calculate their own SSZ size dynamically.
//
// The size is exact for a value that encodes. It is returned on its own,
// matching the fastssz shape, so an implementation has no way to report a value
// it cannot size and returns 0 instead -- indistinguishable from a value that
// really is zero bytes long. Callers should rely on marshaling, not on this, to
// reject a value that cannot be encoded.
type DynamicSizer interface {
	SizeSSZDyn(ds DynamicSpecs) int
}

// DynamicHashRoot is the interface implemented by types that can compute their
// SSZ hash tree root using dynamic specification values and a HashWalker.
type DynamicHashRoot interface {
	HashTreeRootWithDyn(ds DynamicSpecs, hh HashWalker) error
}

// DynamicViewMarshaler is the interface implemented by types that can marshal themselves using dynamic SSZ and a view.
// Returns nil if the view is not supported, otherwise returns the marshal function.
type DynamicViewMarshaler interface {
	MarshalSSZDynView(view any) func(ds DynamicSpecs, buf []byte) ([]byte, error)
}

// DynamicViewEncoder is the interface implemented by types that can marshal themselves using dynamic SSZ, an encoder, and a view.
// Returns nil if the view is not supported, otherwise returns the encode function.
type DynamicViewEncoder interface {
	MarshalSSZEncoderView(view any) func(ds DynamicSpecs, encoder Encoder) error
}

// DynamicViewUnmarshaler is the interface implemented by types that can unmarshal using dynamic SSZ and a view.
// Returns nil if the view is not supported, otherwise returns the unmarshal function.
type DynamicViewUnmarshaler interface {
	UnmarshalSSZDynView(view any) func(ds DynamicSpecs, buf []byte) error
}

// DynamicViewDecoder is the interface implemented by types that can unmarshal using dynamic SSZ, a decoder, and a view.
// Returns nil if the view is not supported, otherwise returns the decode function.
type DynamicViewDecoder interface {
	UnmarshalSSZDecoderView(view any) func(ds DynamicSpecs, decoder Decoder) error
}

// DynamicViewSizer is the interface implemented by types that can calculate their own SSZ size dynamically with a view.
// Returns nil if the view is not supported, otherwise returns the size function.
type DynamicViewSizer interface {
	SizeSSZDynView(view any) func(ds DynamicSpecs) int
}

// DynamicViewHashRoot is the interface implemented by types that can calculate their own SSZ hash tree root dynamically.
// Returns nil if the view is not supported, otherwise returns the hash function.
type DynamicViewHashRoot interface {
	HashTreeRootWithDynView(view any) func(ds DynamicSpecs, hh HashWalker) error
}

// DynamicSpecs is the interface for resolving dynamic specification values at
// runtime. Implementations provide named values (e.g., "SYNC_COMMITTEE_SIZE")
// that control SSZ field sizes.
//
// ResolveSpecValue returns whether the named value exists, its uint64 value,
// and any error. The name may be a simple identifier or a mathematical
// expression referencing other spec values.
//
// Implementations must be safe for concurrent use: a static type's sizer is
// handed the specs and may run while another goroutine resolves a value.
// ResolveSpecValue must not call back into the instance it serves: the type
// cache calls it while it holds its build lock.
type DynamicSpecs interface {
	ResolveSpecValue(name string) (bool, uint64, error)
}

// TreeType specifies the merkle tree shape for an SSZ object scope.
type TreeType uint8

const (
	// TreeTypeNone disables incremental hashing for this scope.
	TreeTypeNone TreeType = iota
	// TreeTypeBinary is the standard SSZ binary merkle tree.
	TreeTypeBinary
	// TreeTypeProgressive is the progressive merkle tree (subtree_fill_progressive).
	TreeTypeProgressive

	// TreeTypePacked marks a scope whose elements are packed basic values; it
	// is combined with the shape (TreeTypeBinary|TreeTypePacked). Inside a
	// packed scope the walker's Put* methods append the value's packed bytes
	// instead of a padded chunk; the scope pads the trailing chunk itself.
	//
	// A chunk holds as many whole values as fit it, so a walker has to know
	// the size of the values to lay them out: PackedTreeType names it. A
	// packed scope without a size is one of chunks of DefaultChunkSize bytes,
	// which every basic value size divides; a walker of another chunk size
	// refuses it.
	TreeTypePacked TreeType = 0x80

	// treeTypeSizeMask holds the size of the values of a packed scope: the
	// bit length of the size, which is a power of two, and 0 for none.
	treeTypeSizeMask TreeType = 0x70
)

// treeTypeSizeShift is the position of treeTypeSizeMask in a TreeType.
const treeTypeSizeShift = 4

// DefaultChunkSize is the chunk size of the SHA256 merkleization of the
// consensus specification, and of a hash walker that reports none.
const DefaultChunkSize = 32

// PackedTreeType returns the flags of a scope that packs basic values of size
// bytes each, to be combined with the shape of the scope
// (TreeTypeBinary|PackedTreeType(8)). The size is a power of two of up to 64
// bytes; any other size gives TreeTypePacked without a size.
func PackedTreeType(size int) TreeType {
	if size <= 0 || size > 64 || size&(size-1) != 0 {
		return TreeTypePacked
	}

	return TreeTypePacked | TreeType(bits.Len8(uint8(size)))<<treeTypeSizeShift
}

// PackedSize returns the size in bytes of the values a packed scope of this
// type holds, and 0 for a scope that names none.
func (t TreeType) PackedSize() int {
	if t&TreeTypePacked == 0 || t&treeTypeSizeMask == 0 {
		return 0
	}

	return 1 << ((t&treeTypeSizeMask)>>treeTypeSizeShift - 1)
}

// Shape returns the tree shape of the scope without its packing flags.
func (t TreeType) Shape() TreeType {
	return t &^ (TreeTypePacked | treeTypeSizeMask)
}

// ChunkSizer is implemented by hash walkers that report the size of the
// chunks they hash: of every node, leaf and root of their tree. A walker
// without it hashes chunks of DefaultChunkSize bytes.
type ChunkSizer interface {
	ChunkSize() int
}

// RootAppender is implemented by hash walkers that hand their root out as
// bytes, whatever its size: HashRoot of the HashWalker interface returns a
// 32-byte root and reports ErrChunkSizeMismatch for a walker of another chunk
// size.
type RootAppender interface {
	HashRootTo(buf []byte) ([]byte, error)
}

// HashRootTo appends the root of the given walker, one chunk, to buf and
// returns the extended slice. A walker that is no RootAppender answers with
// its 32-byte HashRoot. On an error buf is returned as it is.
func HashRootTo(hw HashWalker, buf []byte) ([]byte, error) {
	if appender, ok := hw.(RootAppender); ok {
		return appender.HashRootTo(buf)
	}
	root, err := hw.HashRoot()
	if err != nil {
		return buf, err
	}

	return append(buf, root[:]...), nil
}

// ChunkSizeOf returns the size of the chunks the given walker hashes.
func ChunkSizeOf(hw HashWalker) int {
	if sizer, ok := hw.(ChunkSizer); ok {
		return sizer.ChunkSize()
	}

	return DefaultChunkSize
}

// HashWalker is our own interface that mirrors fastssz.HashWalker
// This allows us to avoid importing fastssz directly while still being
// compatible with types that implement HashTreeRootWith
type HashWalker interface {
	// Hash returns the last chunk of the walker's state: the latest hash
	// generated during merkleize, or bytes appended since that are not
	// merkleized yet; deferred reductions are completed first. The returned
	// slice is only valid until the next walker operation.
	Hash() []byte

	// HashErr reports the first failure the walker recorded, or nil.
	HashErr() error

	// Methods for appending single values
	AppendBool(b bool)
	AppendUint8(i uint8)
	AppendUint16(i uint16)
	AppendUint32(i uint32)
	AppendUint64(i uint64)
	AppendBytes32(b []byte)

	// Methods for putting values into the buffer
	PutUint64Array(b []uint64, maxCapacity ...uint64)
	PutUint64(i uint64)
	PutUint32(i uint32)
	PutUint16(i uint16)
	PutUint8(i uint8)
	PutBitlist(bb []byte, maxSize uint64)
	PutProgressiveBitlist(bb []byte)
	PutBool(b bool)
	PutBytes(b []byte)

	// Buffer manipulation methods
	FillUpTo32()
	Append(i []byte)
	Index() int                      // deprecated: opens a scope like StartTree(TreeTypeNone) but without flushing the enclosing scope's pending reductions
	CurrentIndex() int               // returns the current buffer index (debug only)
	StartTree(treeType TreeType) int // start a new SSZ object scope and return the buffer index (close with Merkleize*)
	Collapse()                       // Hint to collapse accumulated chunks if threshold is reached

	// temporary buffer methods
	WithTemp(func(tmp []byte) []byte)

	// Merkleization methods. Each reduce pads a partial trailing chunk of the
	// scope to a full chunk before reducing, so a scope of packed values or a
	// short value needs no FillUpTo32 before it.
	Merkleize(indx int)
	MerkleizeWithMixin(indx int, num, limit uint64)
	MerkleizeProgressive(indx int)
	MerkleizeProgressiveWithMixin(indx int, num uint64)
	MerkleizeProgressiveWithActiveFields(indx int, activeFields []byte)

	// HashRoot methods
	HashRoot() ([32]byte, error)
}
