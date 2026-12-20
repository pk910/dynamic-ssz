// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

import (
	"encoding/binary"
	"slices"
	"unsafe"
)

// ---- Marshal functions ----

// MarshalUint64 marshals a little endian uint64 to dst
func MarshalUint64(dst []byte, i uint64) []byte {
	return binary.LittleEndian.AppendUint64(dst, i)
}

// MarshalUint32 marshals a little endian uint32 to dst
func MarshalUint32(dst []byte, i uint32) []byte {
	return binary.LittleEndian.AppendUint32(dst, i)
}

// MarshalUint16 marshals a little endian uint16 to dst
func MarshalUint16(dst []byte, i uint16) []byte {
	return binary.LittleEndian.AppendUint16(dst, i)
}

// MarshalUint8 marshals a little endian uint8 to dst
func MarshalUint8(dst []byte, i uint8) []byte {
	dst = append(dst, i)
	return dst
}

// MarshalBool marshals a boolean to dst
func MarshalBool(dst []byte, b bool) []byte {
	if b {
		dst = append(dst, 1)
	} else {
		dst = append(dst, 0)
	}
	return dst
}

// BoolByte returns the SSZ encoding of a boolean: 1 for true and 0 for false.
func BoolByte(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

// ExtendBytes returns dst extended by n >= 0 bytes, which are not cleared, so the
// caller must write all of them; it grows dst as append would.
func ExtendBytes(dst []byte, n int) []byte {
	l := len(dst)
	if cap(dst)-l < n {
		dst = slices.Grow(dst, n)
	}
	return dst[:l+n]
}

// MarshalUint64Slice appends the little-endian encoding of a uint64 slice to dst.
// On little-endian architectures (x86, ARM64) this is a single bulk memory copy,
// avoiding per-element encoding overhead. Big-endian architectures encode each
// element individually to keep the SSZ output little-endian.
func MarshalUint64Slice[T ~uint64](dst []byte, s []T) []byte {
	if len(s) == 0 {
		return dst
	}
	if !hostLittleEndian {
		for _, v := range s {
			dst = binary.LittleEndian.AppendUint64(dst, uint64(v))
		}
		return dst
	}
	return append(dst, unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(s))), len(s)*8)...)
}

// ByteSlice returns s viewed as a []byte without copying: T has the memory
// layout of byte, so both slices share the backing array.
func ByteSlice[T ~uint8](s []T) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(s))), len(s))
}

// BytesAs returns b viewed as a []T without copying: T has the memory layout
// of byte, so both slices share the backing array.
func BytesAs[T ~uint8](b []byte) []T {
	return unsafe.Slice((*T)(unsafe.Pointer(unsafe.SliceData(b))), len(b))
}

// MarshalFixedBytesSlice appends the raw contents of a slice whose elements are
// fixed-size byte arrays (e.g. []Root where Root is [32]byte) to dst in a single
// copy. Such elements are laid out contiguously without padding, so this avoids
// the per-element append loop. The element size is taken from the element type.
func MarshalFixedBytesSlice[T any](dst []byte, s []T) []byte {
	if len(s) == 0 {
		return dst
	}
	return append(dst, unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(s))), len(s)*int(unsafe.Sizeof(s[0])))...)
}

// EncodeUint64Slice encodes a uint64 slice to an Encoder using bulk memory copy.
// On little-endian architectures (x86, ARM64) this avoids per-element EncodeUint64
// overhead. Big-endian architectures encode each element individually to keep the
// SSZ output little-endian.
func EncodeUint64Slice[T ~uint64](enc Encoder, s []T) {
	if len(s) == 0 {
		return
	}
	if !hostLittleEndian {
		for _, v := range s {
			enc.EncodeUint64(uint64(v))
		}
		return
	}
	enc.EncodeBytes(unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(s))), len(s)*8))
}

// MarshalOffset marshals an offset to dst
func MarshalOffset(dst []byte, offset int) []byte {
	return binary.LittleEndian.AppendUint32(dst, uint32(offset))
}

// UpdateOffset updates the offset in dst
func UpdateOffset(dst []byte, offset int) {
	binary.LittleEndian.PutUint32(dst, uint32(offset))
}
