// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package ssztypes

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/pk910/dynamic-ssz/sszutils"
)

func TestWrapperTypeCompatible(t *testing.T) {
	type myByte byte
	type myUint64 uint64
	type myString string
	type structA struct{ A uint64 }
	type structB struct{ B uint32 }

	cases := []struct {
		name             string
		actual, expected reflect.Type
		want             bool
	}{
		{"identical", reflect.TypeOf([]byte(nil)), reflect.TypeOf([]byte(nil)), true},
		{"namedScalar", reflect.TypeOf(myUint64(0)), reflect.TypeOf(uint64(0)), true},
		{"namedString", reflect.TypeOf(myString("")), reflect.TypeOf(""), true},
		{"scalarKindMismatch", reflect.TypeOf(int32(0)), reflect.TypeOf(uint64(0)), false},
		{"sliceVsString", reflect.TypeOf(""), reflect.TypeOf([]byte(nil)), false},
		{"sliceNamedElem", reflect.TypeOf([]myByte(nil)), reflect.TypeOf([]byte(nil)), true},
		{"sliceElemMismatch", reflect.TypeOf([]uint32(nil)), reflect.TypeOf([]byte(nil)), false},
		{"ptrVsValue", reflect.TypeOf((*uint64)(nil)), reflect.TypeOf(uint64(0)), false},
		{"ptrNamedElem", reflect.TypeOf((*myUint64)(nil)), reflect.TypeOf((*uint64)(nil)), true},
		{"arraySameLen", reflect.TypeOf([8]myByte{}), reflect.TypeOf([8]byte{}), true},
		{"arrayLenMismatch", reflect.TypeOf([16]byte{}), reflect.TypeOf([8]byte{}), false},
		{"arrayElemMismatch", reflect.TypeOf([8]uint16{}), reflect.TypeOf([8]byte{}), false},
		// Composite kinds with matching Kind but different layout must not match.
		{"structMismatch", reflect.TypeOf(structA{}), reflect.TypeOf(structB{}), false},
		{"sameStruct", reflect.TypeOf(structA{}), reflect.TypeOf(structA{}), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := wrapperTypeCompatible(tc.actual, tc.expected); got != tc.want {
				t.Errorf("wrapperTypeCompatible(%v, %v) = %v, want %v", tc.actual, tc.expected, got, tc.want)
			}
		})
	}
}

// The union carrier is what the size, marshal and hash paths read the selector
// and the data from, so a shape those paths cannot read is refused here.
func TestValidateUnionCarrier(t *testing.T) {
	type carrier struct {
		Selector uint8
		Data     any
	}
	type wideSelector struct {
		Selector uint64
		Data     any
	}
	type signedSelector struct {
		Selector int8
		Data     any
	}
	type selectorOnly struct {
		Selector uint8
	}

	for _, tt := range []struct {
		name     string
		typ      reflect.Type
		accepted bool
	}{
		{"a selector and a data field", reflect.TypeOf(carrier{}), true},
		{"through a pointer", reflect.TypeOf(&carrier{}), true},
		{"not a struct", reflect.TypeOf(uint32(0)), false},
		{"no data field", reflect.TypeOf(selectorOnly{}), false},
		{"a signed selector", reflect.TypeOf(signedSelector{}), false},
		// A wider selector carries bits the walks drop when they narrow
		// field 0 to a uint8, so the carrier never holds one.
		{"a wider selector", reflect.TypeOf(wideSelector{}), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateUnionCarrier(tt.typ, "union")
			if tt.accepted {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Fatalf("err = %v, want the carrier refused", err)
			}
		})
	}
}

// A static view type whose view sizer serves no size function for the view
// has no size to state, and the type is refused for it.
func TestDelegatedStaticSizeViewSizerServesNothing(t *testing.T) {
	tc := NewTypeCache(nil)
	// A build holds buildMu when it sizes a type; the sizer runs with it
	// released and gives it back.
	tc.buildMu.Lock()
	defer tc.buildMu.Unlock()

	var view any = struct{}{}
	desc := &TypeDescriptor{GoTypeFlags: GoTypeFlagIsView, CodegenInfo: &view}
	_, sized, err := newBuilder(tc).delegatedStaticSize(desc, reflect.TypeOf(delegatedViewNilRuntime{}))
	if sized || !errors.Is(err, sszutils.ErrMissingInterface) {
		t.Fatalf("sized=%v err=%v, want ErrMissingInterface", sized, err)
	}
}

// delegatedSpecList and delegatedSpecVector serve every operation through
// spec-aware methods and declare how they frame themselves, so they are
// described without their fields.
type delegatedSpecList struct {
	D []uint64 `ssz-max:"8" dynssz-max:"DELEGATED_MAX"`
}

func (*delegatedSpecList) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (*delegatedSpecList) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*delegatedSpecList) SizeSSZDyn(sszutils.DynamicSpecs) int                { return 4 }
func (*delegatedSpecList) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type delegatedSpecVector struct {
	V []uint64 `ssz-size:"2" dynssz-size:"DELEGATED_LEN"`
}

func (*delegatedSpecVector) MarshalSSZDyn(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {
	return buf, nil
}
func (*delegatedSpecVector) UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error { return nil }
func (*delegatedSpecVector) SizeSSZDyn(sszutils.DynamicSpecs) int                { return 16 }
func (*delegatedSpecVector) HashTreeRootWithDyn(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

var (
	_ = sszutils.Annotate[delegatedSpecList](`ssz-static:"false"`)
	_ = sszutils.Annotate[delegatedSpecVector](`ssz-static:"true"`)
)

// staticHolder holds a child of type C and carries static methods only, which
// baked in what the tags below it state.
type staticHolder[C any] struct {
	X uint64
	C C
}

func (*staticHolder[C]) MarshalSSZ() ([]byte, error)                { return nil, nil }
func (*staticHolder[C]) MarshalSSZTo(buf []byte) ([]byte, error)    { return buf, nil }
func (*staticHolder[C]) UnmarshalSSZ([]byte) error                  { return nil }
func (*staticHolder[C]) SizeSSZ() int                               { return 12 }
func (*staticHolder[C]) HashTreeRoot() ([32]byte, error)            { return [32]byte{}, nil }
func (*staticHolder[C]) HashTreeRootWith(sszutils.HashWalker) error { return nil }

// A child described without its fields does not show what it takes from the
// spec, so it counts as depending on it, and a type that holds it is not
// served by its static methods, which baked in what the tags state. A type
// that holds only children described by their fields keeps them.
func TestDelegatedChildGatesStaticHolder(t *testing.T) {
	const static = SszCompatFlagFastsszSurface | SszCompatFlagFastsszHashRoot | SszCompatFlagFastsszHashRootWith
	const specFlags = SszTypeFlagHasDynamicSize | SszTypeFlagHasDynamicMax

	for _, tt := range []struct {
		name       string
		holder     any
		delegated  bool
		specFlag   SszTypeFlag
		keepStatic bool
	}{
		{"variable-size child", staticHolder[delegatedSpecList]{}, true, SszTypeFlagHasDynamicMax, false},
		{"fixed-size child", staticHolder[delegatedSpecVector]{}, true, SszTypeFlagHasDynamicSize, false},
		{"child described by its fields", staticHolder[struct{ V [2]uint64 }]{}, false, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			desc, err := NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(tt.holder), nil, nil, nil)
			if err != nil {
				t.Fatalf("GetTypeDescriptor: %v", err)
			}
			child := desc.ContainerDesc.Fields[1].Type
			if delegated := child.ContainerDesc == nil; delegated != tt.delegated {
				t.Fatalf("child described without its fields = %v, want %v", delegated, tt.delegated)
			}
			if got := child.SszTypeFlags & specFlags; got != tt.specFlag {
				t.Errorf("child spec flags = %b, want %b", got, tt.specFlag)
			}
			if got := desc.SszTypeFlags & specFlags; got != tt.specFlag {
				t.Errorf("holder spec flags = %b, want %b", got, tt.specFlag)
			}
			if kept := desc.SszCompatFlags&static != 0; kept != tt.keepStatic {
				t.Errorf("static surface kept = %v, want %v (compat flags %b)", kept, tt.keepStatic, desc.SszCompatFlags)
			}
			if hasMethod := desc.HashTreeRootWithMethod != nil; hasMethod != tt.keepStatic {
				t.Errorf("HashTreeRootWithMethod set = %v, want %v", hasMethod, tt.keepStatic)
			}
		})
	}
}

// A list or bitlist declared empty carries a limit of zero, which the
// ssz-max:"0" placeholder does not state.
func TestEmptyMaxDescriptor(t *testing.T) {
	type lists struct {
		Empty    []uint64   `ssz-max:"empty"`
		Prog     []uint64   `ssz-type:"progressive-list" ssz-size:"?" ssz-max:"empty"`
		Bits     []byte     `ssz-type:"bitlist" ssz-max:"empty"`
		Rows     [][]uint64 `ssz-max:"2,empty"`
		Optional *[]byte    `ssz-type:"optional-list,list" ssz-max:"empty"`
		Zero     []uint64   `ssz-max:"0"`
		Bounded  []uint64   `ssz-max:"4"`
	}

	desc, err := NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(lists{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}

	fields := desc.ContainerDesc.Fields
	for i, want := range []struct {
		limited bool
		limit   uint64
	}{{true, 0}, {true, 0}, {true, 0}, {true, 2}, {true, 1}, {false, 0}, {true, 4}} {
		fieldDesc := fields[i].Type
		if limited := fieldDesc.SszTypeFlags&SszTypeFlagHasLimit != 0; limited != want.limited || fieldDesc.Limit != want.limit {
			t.Errorf("%s: limited=%v limit=%d, want %v and %d", fields[i].Name, limited, fieldDesc.Limit, want.limited, want.limit)
		}
	}

	for _, inner := range []*TypeDescriptor{fields[3].Type.ElemDesc, fields[4].Type.ElemDesc} {
		if inner.SszTypeFlags&SszTypeFlagHasLimit == 0 || inner.Limit != 0 {
			t.Errorf("element %v: flags %b limit %d, want a limit of zero", inner.Type, inner.SszTypeFlags, inner.Limit)
		}
	}

	if fields[0].Type.SszTypeFlags&SszTypeFlagNoSszRoot != 0 {
		t.Error("an empty list is marked as having no SSZ root")
	}
}

// emptyMaxConflicts are the tags that declare an empty limit where it cannot
// apply, on a []byte field, with the reason each is refused for.
var emptyMaxConflicts = map[string]string{
	`ssz-max:"empty" ssz-type:"progressive-list" ssz-size:"1"`:    "cannot be combined with a concrete size",
	`ssz-max:"empty" ssz-type:"progressive-list" dynssz-size:"N"`: "cannot be combined with a concrete size",
	`ssz-max:"empty" ssz-type:"progressive-list" dynssz-max:"N"`:  "cannot be combined with dynssz-max",
	`ssz-max:"empty" ssz-type:"progressive-list" dynssz-max:"0"`:  "cannot be combined with dynssz-max",
	`ssz-max:"empty" ssz-type:"vector" ssz-size:"1"`:              "only applies to lists and bitlists",
	`ssz-max:"?,?,empty" ssz-type:"progressive-list"`:             "only applies to lists and bitlists",
	`ssz-max:"?,empty" ssz-type:"bitlist"`:                        "cannot apply beyond the bitlist dimension",
	`ssz-max:"?,empty" ssz-type:"progressive-bitlist"`:            "cannot apply beyond the bitlist dimension",
}

func TestEmptyMaxConflictingTags(t *testing.T) {
	for tag, want := range emptyMaxConflicts {
		shape := reflect.StructOf([]reflect.StructField{{Name: "Items", Type: reflect.TypeOf([]byte(nil)), Tag: reflect.StructTag(tag)}})
		tc := NewTypeCache(&dummyDynamicSpecs{specValues: map[string]uint64{"N": 1}})
		if _, err := tc.GetTypeDescriptor(shape, nil, nil, nil); !errors.Is(err, sszutils.ErrInvalidTag) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want ErrInvalidTag with %q", tag, err, want)
		}
	}
}

// optionalViewChild serves a view through its view methods.
type optionalViewChild struct{ A uint64 }

func (*optionalViewChild) MarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	return nil
}
func (*optionalViewChild) UnmarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) error {
	return nil
}
func (*optionalViewChild) SizeSSZDynView(any) func(sszutils.DynamicSpecs) int { return nil }
func (*optionalViewChild) HashTreeRootWithDynView(any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type optionalViewChildView struct{ A uint64 }

// An optional or optional-list frames its element, so its descriptor carries
// none of the element type's view methods: the element's descriptor does.
func TestOptionalViewDescriptorFramesElement(t *testing.T) {
	type holder struct {
		List *optionalViewChild
		Opt  *optionalViewChild
	}
	type view struct {
		List *optionalViewChildView `ssz-type:"optional-list"`
		Opt  *optionalViewChildView `ssz-type:"optional"`
	}

	tc := NewTypeCache(nil)
	tc.ExtendedTypes = true
	desc, err := tc.GetTypeDescriptorWithSchema(reflect.TypeOf(holder{}), reflect.TypeOf(view{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}

	for i, want := range []SszType{SszOptionalListType, SszOptionalType} {
		field := desc.ContainerDesc.Fields[i]
		if field.Type.SszType != want {
			t.Fatalf("%s: ssz type = %v, want %v", field.Name, field.Type.SszType, want)
		}
		if flags := field.Type.SszCompatFlags & SszCompatFlagDynamicViewMethods; flags != 0 {
			t.Errorf("%s: descriptor carries view methods %b", field.Name, flags)
		}
		elem := field.Type.ElemDesc
		if elem.GoTypeFlags&GoTypeFlagIsView == 0 || elem.SszCompatFlags&SszCompatFlagDynamicViewMethods == 0 {
			t.Errorf("%s: element go flags = %b, compat flags = %b, want a view with its view methods", field.Name, elem.GoTypeFlags, elem.SszCompatFlags)
		}
	}
}

// hintedViewList serves a view through its view methods.
type hintedViewList []uint64

func (*hintedViewList) MarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) ([]byte, error) {
	return nil
}
func (*hintedViewList) UnmarshalSSZDynView(any) func(sszutils.DynamicSpecs, []byte) error {
	return nil
}
func (*hintedViewList) SizeSSZDynView(any) func(sszutils.DynamicSpecs) int { return nil }
func (*hintedViewList) HashTreeRootWithDynView(any) func(sszutils.DynamicSpecs, sszutils.HashWalker) error {
	return nil
}

type hintedViewListView []uint64

// A view field that states a limit of its own is described with that limit
// and without the child's view methods, which bake the child's limit in. A
// field without tags keeps them.
func TestViewFieldHintsDropViewMethods(t *testing.T) {
	type holder struct {
		Wide  hintedViewList
		Plain hintedViewList
	}
	type view struct {
		Wide  hintedViewListView `ssz-max:"8"`
		Plain hintedViewListView
	}

	desc, err := NewTypeCache(nil).GetTypeDescriptorWithSchema(reflect.TypeOf(holder{}), reflect.TypeOf(view{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}

	wide, plain := desc.ContainerDesc.Fields[0].Type, desc.ContainerDesc.Fields[1].Type
	if wide.Limit != 8 || wide.SszCompatFlags&SszCompatFlagDynamicViewMethods != 0 {
		t.Errorf("tagged field: limit = %d, compat flags = %b, want limit 8 and no view methods", wide.Limit, wide.SszCompatFlags)
	}
	if plain.GoTypeFlags&GoTypeFlagIsView == 0 || plain.SszCompatFlags&SszCompatFlagDynamicViewMethods == 0 {
		t.Errorf("untagged field: go flags = %b, compat flags = %b, want a view with its view methods", plain.GoTypeFlags, plain.SszCompatFlags)
	}
}
