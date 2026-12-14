// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

import (
	"bytes"
	"errors"
	"testing"
)

// A packed scope names the size of its values next to its shape, and the
// flags come apart again as they went in.
func TestPackedTreeType(t *testing.T) {
	for _, size := range []int{1, 2, 4, 8, 16, 32, 64} {
		for _, shape := range []TreeType{TreeTypeNone, TreeTypeBinary, TreeTypeProgressive} {
			treeType := shape | PackedTreeType(size)
			if treeType&TreeTypePacked == 0 || treeType.PackedSize() != size || treeType.Shape() != shape {
				t.Errorf("shape %d with values of %d bytes: packed %v, size %d, shape %d",
					shape, size, treeType&TreeTypePacked != 0, treeType.PackedSize(), treeType.Shape())
			}
		}
	}

	// A size that is no power of two of up to 64 bytes is not named.
	for _, size := range []int{-8, 0, 3, 12, 65, 128} {
		if treeType := TreeTypeBinary | PackedTreeType(size); treeType != TreeTypeBinary|TreeTypePacked || treeType.PackedSize() != 0 {
			t.Errorf("values of %d bytes: type %#x, size %d", size, treeType, treeType.PackedSize())
		}
	}

	// A scope that packs nothing has no value size, whatever its other bits.
	for _, treeType := range []TreeType{TreeTypeNone, TreeTypeBinary, TreeTypeProgressive, TreeTypePacked, TreeTypeBinary | treeTypeSizeMask} {
		if size := treeType.PackedSize(); size != 0 {
			t.Errorf("type %#x has values of %d bytes", treeType, size)
		}
	}
}

// chunkWalker is a walker that reports a chunk size and hands its root out
// as bytes.
type chunkWalker struct {
	mockHashWalker
	root []byte
	err  error
}

func (w *chunkWalker) ChunkSize() int { return len(w.root) }

func (w *chunkWalker) HashRootTo(buf []byte) ([]byte, error) {
	if w.err != nil {
		return buf, w.err
	}
	return append(buf, w.root...), nil
}

// rootWalker is a walker of the HashWalker interface alone, with a 32-byte
// root or a failure.
type rootWalker struct {
	mockHashWalker
	root [32]byte
	err  error
}

func (w *rootWalker) HashRoot() ([32]byte, error) { return w.root, w.err }

// A walker that reports no chunk size hashes chunks of DefaultChunkSize
// bytes, and one that does not hand its root out as bytes answers with its
// 32-byte root.
func TestWalkerChunkSizeAndRoot(t *testing.T) {
	wide := &chunkWalker{root: bytes.Repeat([]byte{7}, 40)}
	if size := ChunkSizeOf(wide); size != 40 {
		t.Errorf("chunk size of a walker that reports 40 = %d", size)
	}
	prefix := []byte{1, 2}
	if root, err := HashRootTo(wide, prefix); err != nil || !bytes.Equal(root, append([]byte{1, 2}, wide.root...)) {
		t.Errorf("root of a walker that hands it out: %x, %v", root, err)
	}
	refusal := errors.New("refused")
	wide.err = refusal
	if root, err := HashRootTo(wide, prefix); !errors.Is(err, refusal) || !bytes.Equal(root, prefix) {
		t.Errorf("root of a failing walker: %x, %v", root, err)
	}

	plain := &rootWalker{root: [32]byte{9}}
	if size := ChunkSizeOf(plain); size != DefaultChunkSize {
		t.Errorf("chunk size of a walker that reports none = %d", size)
	}
	if root, err := HashRootTo(plain, prefix); err != nil || !bytes.Equal(root, append([]byte{1, 2}, plain.root[:]...)) {
		t.Errorf("root of a walker of the interface alone: %x, %v", root, err)
	}
	plain.err = refusal
	if root, err := HashRootTo(plain, prefix); !errors.Is(err, refusal) || !bytes.Equal(root, prefix) {
		t.Errorf("root of a failing walker of the interface alone: %x, %v", root, err)
	}
}
