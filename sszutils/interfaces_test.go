// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

import "testing"

// A packed scope names the size of its values next to its shape, and the
// flags come apart again as they went in.
func TestPackedTreeType(t *testing.T) {
	for _, size := range []int64{1, 2, 4, 8, 16, 32, 64} {
		for _, shape := range []TreeType{TreeTypeNone, TreeTypeBinary, TreeTypeProgressive} {
			treeType := shape | PackedTreeType(size)
			if treeType&TreeTypePacked == 0 || int64(treeType.PackedSize()) != size || treeType.Shape() != shape {
				t.Errorf("shape %d with values of %d bytes: packed %v, size %d, shape %d",
					shape, size, treeType&TreeTypePacked != 0, treeType.PackedSize(), treeType.Shape())
			}
		}
	}

	// A size that is no power of two of up to 64 bytes is not named.
	for _, size := range []int64{-8, 0, 3, 12, 65, 128, 1 << 40} {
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
