// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

import (
	"bytes"
	"testing"
)

// MarshalFixedBytesSlice bulk-appends fixed-size byte-array elements; the
// empty slice appends nothing.
func TestMarshalFixedBytesSlice(t *testing.T) {
	type root [4]byte
	got := MarshalFixedBytesSlice([]byte{0xaa}, []root{{1, 2, 3, 4}, {5, 6, 7, 8}})
	want := []byte{0xaa, 1, 2, 3, 4, 5, 6, 7, 8}
	if !bytes.Equal(got, want) {
		t.Fatalf("marshaled % x, want % x", got, want)
	}

	if got := MarshalFixedBytesSlice([]byte{0xaa}, []root{}); !bytes.Equal(got, []byte{0xaa}) {
		t.Fatalf("empty slice must append nothing, got % x", got)
	}
}

// BoolByte encodes true as 1 and false as 0.
func TestBoolByte(t *testing.T) {
	if got := BoolByte(true); got != 1 {
		t.Fatalf("true encodes as %d, want 1", got)
	}
	if got := BoolByte(false); got != 0 {
		t.Fatalf("false encodes as %d, want 0", got)
	}
}

// ExtendBytes keeps the existing bytes and adds n more, in place when the
// capacity allows and in a new array otherwise.
func TestExtendBytes(t *testing.T) {
	buf := make([]byte, 2, 8)
	buf[0], buf[1] = 0xaa, 0xbb
	got := ExtendBytes(buf, 4)
	if len(got) != 6 || &got[0] != &buf[0] || got[0] != 0xaa || got[1] != 0xbb {
		t.Fatalf("in-place extend: len %d, % x", len(got), got)
	}

	if exact := ExtendBytes(buf, 6); len(exact) != 8 || &exact[0] != &buf[0] {
		t.Fatalf("extending to the exact capacity must stay in place: len %d", len(exact))
	}

	got = ExtendBytes(buf, 7)
	if len(got) != 9 || cap(got) < 9 || &got[0] == &buf[0] || got[0] != 0xaa || got[1] != 0xbb {
		t.Fatalf("growing extend: len %d cap %d, % x", len(got), cap(got), got)
	}

	if got, want := cap(ExtendBytes(buf, 100)), cap(append(buf, make([]byte, 100)...)); got != want {
		t.Fatalf("growing extend: cap %d, append gives %d", got, want)
	}

	if got := ExtendBytes(nil, 0); len(got) != 0 {
		t.Fatalf("extending nil by 0: len %d", len(got))
	}
}
