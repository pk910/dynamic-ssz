// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package ssztypes

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pk910/dynamic-ssz/sszutils"
)

func TestParseHashTag(t *testing.T) {
	for tag, want := range map[string]string{
		`ssz-hash:"sha256"`:                    "sha256",
		`ssz-static:"true" ssz-hash:"my-hash"`: "my-hash",
	} {
		if got, ok := ParseHashTag(tag); !ok || got != want {
			t.Errorf("ParseHashTag(%q) = %q, %v; want %q", tag, got, ok, want)
		}
	}
	for _, tag := range []string{``, `ssz-max:"4"`, `ssz-hash:""`} {
		if got, ok := ParseHashTag(tag); ok {
			t.Errorf("ParseHashTag(%q) = %q, want no hash", tag, got)
		}
	}
}

// ssz-max:"empty" declares a limit of zero for one dimension. The numeric zero
// states no limit, so the two parse to different hints, on a struct field and
// in an annotation alike.
func TestSszMaxEmptyHint(t *testing.T) {
	ds := &dummyDynamicSpecs{specValues: map[string]uint64{"N": 4}}
	empty := SszMaxSizeHint{Empty: true}

	for tag, want := range map[string][]SszMaxSizeHint{
		`ssz-max:"empty"`:                        {empty},
		`ssz-max:" empty "`:                      {empty},
		`ssz-max:"?,empty"`:                      {{NoValue: true}, empty},
		`ssz-max:"empty,8"`:                      {empty, {Size: 8}},
		`ssz-max:"0"`:                            {{}},
		`ssz-max:"8,empty" dynssz-max:"N"`:       {{Size: 4, Custom: true, Expr: "N"}, empty},
		`ssz-max:"8,empty,8" dynssz-max:"N,?,8"`: nil,
	} {
		field := makeField("F", reflect.TypeOf([][]byte{}), reflect.StructTag(tag))
		got, err := getSszMaxSizeTag(ds, field)
		if want == nil {
			if !errors.Is(err, sszutils.ErrInvalidTag) {
				t.Errorf("field %s: err = %v, want ErrInvalidTag", tag, err)
			}
			continue
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("field %s: got %+v, %v; want %+v", tag, got, err, want)
		}
	}

	for tag, want := range map[string][]SszMaxSizeHint{
		`ssz-max:"empty"`:                  {empty},
		`ssz-max:" empty "`:                {empty},
		`ssz-max:"?,empty"`:                {{NoValue: true}, empty},
		`ssz-max:"empty,8"`:                {empty, {Size: 8}},
		`ssz-max:"0"`:                      {{}},
		`ssz-max:"8,empty" dynssz-max:"N"`: {{Size: 8, Expr: "N"}, empty},
	} {
		_, _, got, err := ParseTags(tag)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("annotation %s: got %+v, %v; want %+v", tag, got, err, want)
		}
	}

	// A dimension that is empty takes no second limit, and the keyword is
	// spelled in lower case only.
	for tag, want := range map[string]string{
		`ssz-max:"Empty"`:                    "error parsing ssz-max tag",
		`ssz-max:"empty" dynssz-max:"N"`:     "cannot be combined with dynssz-max",
		`ssz-max:"empty" dynssz-max:"0"`:     "cannot be combined with dynssz-max",
		`ssz-max:"empty" dynssz-max:"?"`:     "cannot be combined with dynssz-max",
		`ssz-max:"8,empty" dynssz-max:"8,N"`: "cannot be combined with dynssz-max",
	} {
		field := makeField("F", reflect.TypeOf([][]byte{}), reflect.StructTag(tag))
		if _, err := getSszMaxSizeTag(ds, field); !errors.Is(err, sszutils.ErrInvalidTag) || !strings.Contains(err.Error(), want) {
			t.Errorf("field %s: err = %v, want ErrInvalidTag with %q", tag, err, want)
		}
		if _, _, _, err := ParseTags(tag); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("annotation %s: err = %v, want %q", tag, err, want)
		}
	}

	if SameHints(nil, nil, nil, nil, []SszMaxSizeHint{empty}, []SszMaxSizeHint{{}}) {
		t.Error("an empty limit and a zero placeholder compare as the same hints")
	}
}

// An empty limit has to reach a list or bitlist dimension. A type with an
// element settles its own dimension and leaves the rest to the element.
func TestValidateEmptyMax(t *testing.T) {
	empty := SszMaxSizeHint{Empty: true}
	skip := SszMaxSizeHint{NoValue: true}
	dynamic := []SszSizeHint{{Dynamic: true}}

	for _, tc := range []struct {
		name  string
		typ   SszType
		sizes []SszSizeHint
		maxes []SszMaxSizeHint
		want  string
	}{
		{"no limit", SszListType, nil, nil, ""},
		{"list", SszListType, nil, []SszMaxSizeHint{empty}, ""},
		{"list with a number", SszListType, nil, []SszMaxSizeHint{{Size: 8}}, ""},
		{"list with a size placeholder", SszListType, dynamic, []SszMaxSizeHint{empty}, ""},
		{"list with a size", SszListType, []SszSizeHint{{Size: 1}}, []SszMaxSizeHint{empty}, "cannot be combined with a concrete size"},
		{"list element", SszListType, nil, []SszMaxSizeHint{skip, empty}, ""},
		{"progressive list", SszProgressiveListType, nil, []SszMaxSizeHint{empty}, ""},
		{"bitlist", SszBitlistType, nil, []SszMaxSizeHint{empty}, ""},
		{"progressive bitlist", SszProgressiveBitlistType, nil, []SszMaxSizeHint{empty}, ""},
		{"bitlist with a number", SszBitlistType, nil, []SszMaxSizeHint{{Size: 8}, {Size: 8}}, ""},
		{"past a bitlist", SszBitlistType, nil, []SszMaxSizeHint{skip, empty}, "cannot apply beyond the bitlist dimension"},
		{"past a progressive bitlist", SszProgressiveBitlistType, nil, []SszMaxSizeHint{empty, empty}, "cannot apply beyond the bitlist dimension"},
		{"optional list", SszOptionalListType, nil, []SszMaxSizeHint{empty}, ""},
		{"vector", SszVectorType, nil, []SszMaxSizeHint{empty}, "only applies to lists and bitlists"},
		{"vector element", SszVectorType, nil, []SszMaxSizeHint{skip, empty}, ""},
		{"bitvector", SszBitvectorType, nil, []SszMaxSizeHint{empty}, "only applies to lists and bitlists"},
		{"optional", SszOptionalType, nil, []SszMaxSizeHint{empty}, "only applies to lists and bitlists"},
		{"optional element", SszOptionalType, nil, []SszMaxSizeHint{skip, empty}, ""},
		{"basic", SszUint64Type, nil, []SszMaxSizeHint{empty}, "only applies to lists and bitlists"},
		{"past a container", SszContainerType, nil, []SszMaxSizeHint{skip, empty}, "only applies to lists and bitlists"},
		{"container with a number", SszContainerType, nil, []SszMaxSizeHint{{Size: 8}}, ""},
	} {
		err := ValidateEmptyMax(tc.typ, tc.sizes, tc.maxes)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", tc.name, err)
		case tc.want != "" && (!errors.Is(err, sszutils.ErrInvalidTag) || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: err = %v, want ErrInvalidTag with %q", tc.name, err, tc.want)
		}
	}
}
