// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

// Encoder is the interface for writing SSZ-encoded data. It supports both
// seekable (buffer-backed) and non-seekable (stream-backed) implementations.
//
// Encoder is not a supported third-party implementation interface: it exists
// for dynamic-ssz generated code and the library's own encoders, and its
// method set may change between minor releases.
type Encoder interface {
	Seekable() bool // can use EncodeOffsetAt()
	// BufferSize returns the size of the buffer the encoder writes through: a
	// value within it costs no memory beyond that buffer when it is encoded
	// in one piece. A buffer encoder holds its whole output and reports
	// math.MaxInt.
	BufferSize() int
	GetPosition() int
	GetBuffer() []byte       // return the output buffer (or a temp buffer if Seekable() is false)
	SetBuffer(buffer []byte) // set new output buffer (or write the buffer to the stream if Seekable() is false)
	EncodeBool(v bool)
	EncodeUint8(v uint8)
	EncodeUint16(v uint16)
	EncodeUint32(v uint32)
	EncodeUint64(v uint64)
	EncodeBytes(v []byte)
	EncodeOffset(v uint32)
	EncodeOffsetAt(pos int, v uint32)
	EncodeZeroPadding(n int)
}
