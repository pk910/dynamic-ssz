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
	TreeTypePacked TreeType = 0x80
)

// HashWalker is our own interface that mirrors fastssz.HashWalker
// This allows us to avoid importing fastssz directly while still being
// compatible with types that implement HashTreeRootWith
type HashWalker interface {
	// Hash returns the last 32 bytes of the walker's state: the latest hash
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
	PutChunks(n int) []byte // appends n zeroed chunks for the caller to fill before its next call to the walker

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
