// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

// The generator must recognise method signatures whether or not go/types
// materialises aliases such as any; the test binary pins the materialised form.
//go:debug gotypesalias=1

package codegen

import (
	"fmt"
	"go/token"
	"go/types"
	"reflect"
	"strings"
	"testing"

	"github.com/pk910/dynamic-ssz/codegen/tests"
	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
	"golang.org/x/tools/go/packages"
)

// staticTrueAnnotation is the annotation a fully-delegated fixed-size type
// carries.
const staticTrueAnnotation = `ssz-static:"true"`

// Both front ends describe a fully-delegated child the same way: a basic
// type keeps its SSZ type and width and an acyclic named slice stays a
// shallow static value. Both refuse a delegated type on a cycle with the type
// they are describing.
func TestShallowDescriptorParity(t *testing.T) {
	pkg := loadTestsPackage(t)
	parse := func(name string) (*ssztypes.TypeDescriptor, error) {
		obj := pkg.Types.Scope().Lookup(name)
		if obj == nil {
			t.Fatalf("%s not found", name)
		}
		p := NewParser()
		// The fixtures register their static annotation through
		// sszutils.Annotate; the parser sees it through this resolver.
		p.AnnotationResolver = func(t types.Type) string {
			if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
				t = ptr.Elem()
			}
			if named, ok := types.Unalias(t).(*types.Named); ok {
				switch named.Obj().Name() {
				case "shallowBasic", "edgeOpaque", "fixedOctets", "plainExtScalar", "extScalar":
					return staticTrueAnnotation
				case "amount":
					return `ssz-type:"uint128" ssz-static:"true"`
				case "declaredU64":
					return `ssz-type:"uint64" ssz-static:"true"`
				case "customPair":
					return `ssz-type:"custom" ssz-size:"2" ssz-static:"true"`
				case "dynWidthCustom":
					return `ssz-type:"custom" ssz-static:"true" ssz-size:"2" dynssz-size:"WIDTH"`
				case "staticWrap":
					return `ssz-type:"wrapper" ssz-static:"true"`
				case "byteBits":
					return `ssz-type:"bitvector" ssz-size:"2" ssz-static:"true"`
				case "byteVec":
					return `ssz-type:"vector" ssz-size:"3" ssz-static:"true"`
				}
			}
			return ""
		}
		return p.GetTypeDescriptor(types.NewPointer(obj.Type()), nil, nil, nil)
	}
	reflectDesc := func(v any) (*ssztypes.TypeDescriptor, error) {
		return ssztypes.NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(v), nil, nil, nil)
	}
	reflectElem := func(slice any) (*ssztypes.TypeDescriptor, error) {
		return ssztypes.NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(slice).Elem(), nil, nil, nil)
	}
	// What the emitters consume from a delegated descriptor: whether it is a
	// basic value and how wide, whether it packs, whether it is dynamic, and
	// whether it was built shallow. A non-basic shallow type states its size
	// at run time through its sizer in one front end and statically in the
	// other, which the emitters handle alike.
	shape := func(d *ssztypes.TypeDescriptor) string {
		size := int64(0)
		if d.SszType.IsBasic() {
			size = d.Size
		}
		return fmt.Sprintf("basic=%v width=%d packed=%d dynamic=%v shallow=%v",
			d.SszType.IsBasic(), size, packedElemSize(d), d.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0,
			d.ContainerDesc == nil && d.ElemDesc == nil)
	}
	for _, tc := range []struct {
		name  string
		value any
		elem  any
		want  string
	}{
		{name: "shallowBasic", value: tests.ShallowBasicHolder{}.A, want: "basic=true width=2 packed=2 dynamic=false shallow=true"},
		{name: "fixedOctets", value: tests.OctetParent{}.Data, want: "basic=false width=0 packed=0 dynamic=false shallow=true"},
		// A width no Go kind states, declared by annotation.
		{name: "amount", elem: tests.AmountList{}.L, want: "basic=true width=16 packed=16 dynamic=false shallow=true"},
		// A width the annotation states over a Go kind that states another.
		{name: "declaredU64", elem: tests.DeclaredU64Holder{}.L, want: "basic=true width=8 packed=8 dynamic=false shallow=true"},
		// A custom type packs like the basic type its width matches.
		{name: "customPair", elem: tests.CustomPairList{}.L, want: "basic=false width=0 packed=2 dynamic=false shallow=true"},
		// A width a spec supplies is not a literal, so the value takes a leaf
		// of its own instead of packing.
		{name: "dynWidthCustom", elem: tests.DynWidthList{}.L, want: "basic=false width=0 packed=0 dynamic=false shallow=true"},
		// A signed basic, which is basic only where extended types are on.
		{name: "plainExtScalar", elem: tests.PlainExtHolder{}.L, want: "basic=true width=4 packed=4 dynamic=false shallow=true"},
		// A fixed-size wrapper is described with what it wraps, which is how
		// it packs.
		{name: "staticWrap", elem: tests.StaticWrapListRefl{}.L, want: "basic=false width=0 packed=8 dynamic=false shallow=false"},
		{name: "byteBits", elem: tests.ByteBitsHolder{}.L, want: "basic=false width=0 packed=0 dynamic=false shallow=true"},
		{name: "byteVec", elem: tests.ByteBitsHolder{}.VL, want: "basic=false width=0 packed=0 dynamic=false shallow=true"},
	} {
		parsedRoot, err := parse(tc.name)
		if err != nil {
			t.Fatalf("parse %s: %v", tc.name, err)
		}
		var reflectedRoot *ssztypes.TypeDescriptor
		if tc.elem != nil {
			reflectedRoot, err = reflectElem(tc.elem)
		} else {
			reflectedRoot, err = reflectDesc(tc.value)
		}
		if err != nil {
			t.Fatalf("type cache %s: %v", tc.name, err)
		}
		parsed, reflected := shape(parsedRoot), shape(reflectedRoot)
		if parsed != tc.want || reflected != tc.want {
			t.Fatalf("%s: parser %s, type cache %s, want %s", tc.name, parsed, reflected, tc.want)
		}
		// Which methods each front end says the type provides decides which of
		// them the emitters call, so the two must name the same set.
		if parsedRoot.SszCompatFlags != reflectedRoot.SszCompatFlags {
			t.Errorf("%s: parser compat %b, type cache compat %b", tc.name, parsedRoot.SszCompatFlags, reflectedRoot.SszCompatFlags)
		}
		// A delegated type is reached through its spec-aware methods only,
		// described with its content or not.
		const static = ssztypes.SszCompatFlagFastsszSurface | ssztypes.SszCompatFlagFastsszHashRoot | ssztypes.SszCompatFlagFastsszHashRootWith
		if parsedRoot.SszCompatFlags&static != 0 || reflectedRoot.HashTreeRootWithMethod != nil {
			t.Errorf("%s: static methods kept, compat %b", tc.name, parsedRoot.SszCompatFlags)
		}
		// A bitvector or vector of bytes that declares its bytes has that
		// width in both.
		if width := map[string]int64{"byteBits": 2, "byteVec": 3}[tc.name]; width != 0 &&
			(parsedRoot.Size != width || reflectedRoot.Size != width || parsedRoot.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0) {
			t.Errorf("%s: parser size %d, type cache size %d, parser flags %b", tc.name, parsedRoot.Size, reflectedRoot.Size, parsedRoot.SszTypeFlags)
		}
	}

	// edgeOpaque delegates and lies on a cycle with edgeCycleA, which is
	// described here: both front ends refuse the pair by name.
	for name, build := range map[string]func() error{
		"parser":     func() error { _, err := parse("edgeCycleA"); return err },
		"type cache": func() error { _, err := reflectDesc(tests.EdgeCycleParent{}); return err },
	} {
		err := build()
		if err == nil || !strings.Contains(err.Error(), "edgeOpaque") || !strings.Contains(err.Error(), "edgeCycleA") || !strings.Contains(err.Error(), "generated in one run") {
			t.Fatalf("%s: err = %v, want the cycle between edgeOpaque and edgeCycleA refused", name, err)
		}
	}
}

// A delegated custom type that declares a fixed framing without a width is
// static, sized from its sizer at run time, and never packs.
func TestParserSizerCustomField(t *testing.T) {
	obj := loadTestsPackage(t).Types.Scope().Lookup("SizerCustomField")
	if obj == nil {
		t.Fatal("SizerCustomField not found")
	}
	p := NewParser()
	p.AnnotationResolver = func(t types.Type) string {
		if named, ok := types.Unalias(t).(*types.Named); ok && named.Obj().Name() == "sizerCustom" {
			return `ssz-type:"custom" ssz-static:"true"`
		}
		return ""
	}
	desc, err := p.GetTypeDescriptor(types.NewPointer(obj.Type()), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	field := desc.ContainerDesc.Fields[1].Type
	want := ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagSizerWidth
	if field.SszType != ssztypes.SszCustomType || field.Size != 0 || field.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|want) != want {
		t.Fatalf("field = %+v, want a static custom sized from the sizer at run time", field)
	}
}

// Shapes the type cache refuses are refused by the parser as well.
func TestParserRefusesDivergentShapes(t *testing.T) {
	pkg := loadTestsPackage(t)
	for _, tc := range []struct {
		name string
		want string
	}{
		{"BadBitsZero", "zero length"},
		{"BadCompatNone", "dynssz.None is not a valid compatible union variant"},
		{"EmptyCompat", "no fields"},
		{"BadHugeVector", "SSZ size limit"},
		{"BadHugeContainer", "SSZ size limit"},
		{"BadHugeDynVector", "SSZ size limit"},
		{"BadOffsetTable", "offset table limit"},
	} {
		obj := pkg.Types.Scope().Lookup(tc.name)
		if obj == nil {
			t.Fatalf("%s not found", tc.name)
		}
		_, err := NewParser().GetTypeDescriptor(types.NewPointer(obj.Type()), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// A Go array length past the SSZ size limit is refused by the parser; the
// fixture exists on 64-bit hosts only.
func TestParserRefusesHugeArrayLength(t *testing.T) {
	obj := loadTestsPackage(t).Types.Scope().Lookup("BadHugeArray")
	if obj == nil {
		t.Skip("the 64-bit fixture is not built on this host")
	}
	_, err := NewParser().GetTypeDescriptor(types.NewPointer(obj.Type()), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "SSZ size limit") {
		t.Fatalf("err = %v, want the SSZ size limit refusal", err)
	}
}

// The generator describes a cycle through a delegate that carries no
// annotation, as the reflection type cache does: neither builds such a type
// shallow, so the cycle refusal never applies to it.
func TestParserDescribesUnannotatedDelegateCycle(t *testing.T) {
	obj := loadTestsPackage(t).Types.Scope().Lookup("NoAnnParent")
	if obj == nil {
		t.Fatal("NoAnnParent not found")
	}
	p := NewParser()
	p.AnnotationResolver = func(types.Type) string { return "" }
	if _, err := p.GetTypeDescriptor(types.NewPointer(obj.Type()), nil, nil, nil); err != nil {
		t.Fatalf("parse NoAnnParent: %v", err)
	}
}

// badAnnotated carries an annotation the tag parser rejects.
type badAnnotated struct{ A uint64 }

var _ = sszutils.Annotate[badAnnotated](`ssz-static:"true" ssz-type:"bogus"`)

// TestParserShallowGate exercises the parser's shallow-build gate for an external,
// fully-delegated type. NestedDelegatedContainer (loaded with its generated
// methods) fully delegates and is not registered in the parser's CompatFlags, so
// the gate fires; the resolver supplies the ssz-static declaration. An invalid
// value is rejected.
func TestParserShallowGate(t *testing.T) {
	pkgs := []*packages.Package{loadTestsPackage(t)}
	container := pkgs[0].Types.Scope().Lookup("NestedDelegatedContainer")
	if container == nil {
		t.Fatal("NestedDelegatedContainer not found")
	}
	ptrType := types.NewPointer(container.Type())

	t.Run("InvalidStaticValue", func(t *testing.T) {
		p := NewParser()
		p.AnnotationResolver = func(types.Type) string { return `ssz-static:"bogus"` }
		_, err := p.GetTypeDescriptor(ptrType, nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "invalid ssz-static value") {
			t.Fatalf("expected invalid ssz-static error, got %v", err)
		}
	})

	// An annotation the tag parser rejects is refused here, as the reflection
	// type cache refuses it.
	t.Run("InvalidAnnotation", func(t *testing.T) {
		const annotation = `ssz-static:"true" ssz-type:"bogus"`
		p := NewParser()
		p.AnnotationResolver = func(types.Type) string { return annotation }
		if !p.fullyDelegatesSSZ(ptrType) {
			t.Skip("generated code not present; NestedDelegatedContainer does not fully delegate")
		}
		_, err := p.GetTypeDescriptor(ptrType, nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "bogus") {
			t.Fatalf("parser: err = %v, want the annotation refused", err)
		}
		_, cacheErr := ssztypes.NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(badAnnotated{}), nil, nil, nil)
		if cacheErr == nil || !strings.Contains(cacheErr.Error(), "bogus") {
			t.Fatalf("type cache: err = %v, want the annotation refused", cacheErr)
		}
	})

	t.Run("StaticTrueShallow", func(t *testing.T) {
		p := NewParser()
		p.AnnotationResolver = func(types.Type) string { return staticTrueAnnotation }
		// The shallow gate only fires for a fully-delegated type. When the
		// generated methods are absent (gen_*.go not produced by go generate),
		// NestedDelegatedContainer does not delegate and the gate never fires.
		if !p.fullyDelegatesSSZ(ptrType) {
			t.Skip("generated code not present; NestedDelegatedContainer does not fully delegate")
		}
		desc, err := p.GetTypeDescriptor(ptrType, nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.ContainerDesc != nil {
			t.Error("expected shallow descriptor (nil ContainerDesc) for delegated type")
		}
	})
}

// TestViewMethodDetectionWithAliasedAny checks that a view method whose
// parameter is spelled any is recognised when go/types represents any as an
// alias (the only form Go 1.27 and later produce).
func TestViewMethodDetectionWithAliasedAny(t *testing.T) {
	p := NewParser()

	// Build the alias form explicitly: the universe any is an alias node only
	// from Go 1.23 on, and only when aliases are materialised.
	anyType := types.NewAlias(types.NewTypeName(token.NoPos, nil, "any", nil), types.NewInterfaceType(nil, nil))
	if !p.typeMatches(anyType, "any") {
		t.Error("typeMatches(any alias, \"any\") = false")
	}
	if !p.typeMatches(types.NewInterfaceType(nil, nil), "any") {
		t.Error("typeMatches(interface{}, \"any\") = false")
	}

	pkg := types.NewPackage("example.com/views", "views")
	named := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "Base", nil), types.NewStruct(nil, nil), nil)
	recv := types.NewVar(token.NoPos, pkg, "t", types.NewPointer(named))
	params := types.NewTuple(types.NewVar(token.NoPos, pkg, "view", anyType))
	inner := types.NewSignatureType(nil, nil, nil, nil, nil, false)
	results := types.NewTuple(types.NewVar(token.NoPos, pkg, "", inner))
	sig := types.NewSignatureType(recv, nil, nil, params, results, false)
	named.AddMethod(types.NewFunc(token.NoPos, pkg, "MarshalSSZDynView", sig))

	if !p.getDynamicViewMarshalerCompatibility(types.NewPointer(named)) {
		t.Error("MarshalSSZDynView(view any) not detected on *Base")
	}
}

// TestByteArrayFlagFollowsDataElement checks that the bulk-byte flag is set
// only when the data element type is exactly byte: the emitted copy goes
// through the data value, so a named uint8 element, or a []byte view over a
// named-uint8 data slice, must be emitted element-wise.
func TestByteArrayFlagFollowsDataElement(t *testing.T) {
	p := NewParser()

	namedByte := types.NewNamed(types.NewTypeName(token.NoPos, nil, "namedByte", nil), types.Typ[types.Uint8], nil)
	plain := types.NewSlice(types.Typ[types.Uint8])
	named := types.NewSlice(namedByte)
	vectorHint := []ssztypes.SszSizeHint{{Size: 4}}
	listHint := []ssztypes.SszMaxSizeHint{{Size: 8}}

	cases := []struct {
		name         string
		data, schema types.Type
		size         []ssztypes.SszSizeHint
		max          []ssztypes.SszMaxSizeHint
		wantFlag     bool
	}{
		{"plain vector", plain, plain, vectorHint, nil, true},
		{"named vector", named, named, vectorHint, nil, false},
		{"named vector through byte view", named, plain, vectorHint, nil, false},
		{"plain list", plain, plain, nil, listHint, true},
		{"named list", named, named, nil, listHint, false},
		{"named list through byte view", named, plain, nil, listHint, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			desc, err := p.GetTypeDescriptorWithSchema(tc.data, tc.schema, nil, tc.size, tc.max)
			if err != nil {
				t.Fatalf("descriptor: %v", err)
			}
			if got := desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0; got != tc.wantFlag {
				t.Errorf("byte array flag = %v, want %v", got, tc.wantFlag)
			}
		})
	}
}

// A bitlist may be backed by a slice of byte or of a named uint8 type (viewed
// as bytes, without the bulk flag); a pointer element has no byte view. The
// go/types front end agrees with the reflection type cache.
func TestBitlistElementTypes(t *testing.T) {
	p := NewParser()
	namedByte := types.NewNamed(types.NewTypeName(token.NoPos, nil, "namedByte", nil), types.Typ[types.Uint8], nil)
	hint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBitlistType}}
	limit := []ssztypes.SszMaxSizeHint{{Size: 16}}

	if _, err := p.GetTypeDescriptor(types.NewSlice(types.NewPointer(types.Typ[types.Uint8])), hint, nil, limit); err == nil {
		t.Error("pointer element bitlist accepted")
	}
	desc, err := p.GetTypeDescriptor(types.NewSlice(namedByte), hint, nil, limit)
	if err != nil {
		t.Fatalf("named element bitlist: %v", err)
	}
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		t.Error("named element bitlist carries the byte array flag")
	}
	desc, err = p.GetTypeDescriptor(types.NewSlice(types.Typ[types.Uint8]), hint, nil, limit)
	if err != nil {
		t.Fatalf("byte bitlist: %v", err)
	}
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
		t.Error("byte bitlist lacks the byte array flag")
	}

	// A view pairs a data slice with a schema slice; the flag follows the
	// data element, in both directions.
	named, plain := types.NewSlice(namedByte), types.NewSlice(types.Typ[types.Uint8])
	desc, err = p.GetTypeDescriptorWithSchema(named, plain, hint, nil, limit)
	if err != nil {
		t.Fatalf("named data over byte schema: %v", err)
	}
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		t.Error("named data over byte schema carries the byte array flag")
	}
	desc, err = p.GetTypeDescriptorWithSchema(plain, named, hint, nil, limit)
	if err != nil {
		t.Fatalf("byte data over named schema: %v", err)
	}
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
		t.Error("byte data over named schema lacks the byte array flag")
	}
}

// A fixed-width integer view pairs a data array or slice with a schema one:
// the element kinds must agree by underlying type, an array must have the
// exact length on both sides, and the bulk flag follows the data element.
func TestLargeUintViewPairs(t *testing.T) {
	p := NewParser()
	hint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
	namedByte := types.NewNamed(types.NewTypeName(token.NoPos, nil, "namedByte", nil), types.Typ[types.Uint8], nil)
	namedWord := types.NewNamed(types.NewTypeName(token.NoPos, nil, "namedWord", nil), types.Typ[types.Uint64], nil)
	bytes32 := types.NewArray(types.Typ[types.Uint8], 32)
	words4 := types.NewArray(types.Typ[types.Uint64], 4)

	accepted := map[string]struct {
		data, schema types.Type
		bulk         bool
	}{
		"bytes over bytes":             {bytes32, bytes32, true},
		"named bytes over bytes":       {types.NewArray(namedByte, 32), bytes32, false},
		"named byte slice over bytes":  {types.NewSlice(namedByte), types.NewSlice(types.Typ[types.Uint8]), false},
		"named bytes over named bytes": {types.NewArray(namedByte, 32), types.NewArray(namedByte, 32), false},
		"words over words":             {words4, words4, false},
		"named words over words":       {types.NewArray(namedWord, 4), words4, false},
	}
	for name, tc := range accepted {
		desc, err := p.GetTypeDescriptorWithSchema(tc.data, tc.schema, hint, nil, nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0; got != tc.bulk {
			t.Errorf("%s: bulk flag %v, want %v", name, got, tc.bulk)
		}
		if desc.Len*desc.ElemDesc.Size != 32 {
			t.Errorf("%s: Len %d x elem size %d != 32", name, desc.Len, desc.ElemDesc.Size)
		}
	}

	rejected := map[string][2]types.Type{
		"bools over words":       {types.NewArray(types.Typ[types.Bool], 1), words4},
		"bytes over words":       {bytes32, words4},
		"short data array":       {types.NewArray(types.Typ[types.Uint64], 3), words4},
		"long data array":        {types.NewArray(types.Typ[types.Uint64], 5), words4},
		"short schema array":     {words4, types.NewArray(types.Typ[types.Uint64], 3)},
		"uint32 elements":        {types.NewArray(types.Typ[types.Uint32], 8), types.NewArray(types.Typ[types.Uint32], 8)},
		"struct elements":        {types.NewArray(types.NewStruct(nil, nil), 4), types.NewArray(types.NewStruct(nil, nil), 4)},
		"machine uint elements":  {types.NewArray(types.Typ[types.Uint], 4), types.NewArray(types.Typ[types.Uint], 4)},
		"pointer byte elements":  {types.NewArray(types.NewPointer(types.Typ[types.Uint8]), 32), types.NewArray(types.NewPointer(types.Typ[types.Uint8]), 32)},
		"pointer word elements":  {types.NewArray(types.NewPointer(types.Typ[types.Uint64]), 4), types.NewArray(types.NewPointer(types.Typ[types.Uint64]), 4)},
		"pointer word slice":     {types.NewSlice(types.NewPointer(types.Typ[types.Uint64])), types.NewSlice(types.NewPointer(types.Typ[types.Uint64]))},
		"named byte over uint64": {types.NewArray(namedByte, 32), words4},
		"scalar":                 {types.Typ[types.Uint64], types.Typ[types.Uint64]},
	}
	for name, pair := range rejected {
		if _, err := p.GetTypeDescriptorWithSchema(pair[0], pair[1], hint, nil, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// The builders only see data and schema of one kind; a scalar data type
	// next to an array schema is still refused when called directly.
	desc := &ssztypes.TypeDescriptor{Kind: reflect.Array}
	if err := p.buildLargeUintDescriptor(desc, types.Typ[types.Uint64], words4, 32, "uint256"); err == nil {
		t.Error("scalar data over array schema accepted")
	}
	if err := p.buildBitlistDescriptor(desc, types.Typ[types.Uint8], types.NewSlice(types.Typ[types.Uint8])); err == nil {
		t.Error("scalar data over slice schema accepted as bitlist")
	}
}

// Go's machine-sized integers have no SSZ width; the go/types front end
// refuses them like the reflection type cache does, alone and as elements.
func TestMachineSizedIntegersRejected(t *testing.T) {
	p := NewParser()
	for name, typ := range map[string]types.Type{
		"uint":       types.Typ[types.Uint],
		typeNameInt:  types.Typ[types.Int],
		"[]uint":     types.NewSlice(types.Typ[types.Uint]),
		"[4]uint":    types.NewArray(types.Typ[types.Uint], 4),
		"named uint": types.NewNamed(types.NewTypeName(token.NoPos, nil, "Count", nil), types.Typ[types.Uint], nil),
	} {
		_, err := p.GetTypeDescriptor(typ, nil, nil, nil)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), "unspecified size") {
			t.Errorf("%s: unexpected error: %v", name, err)
		}
	}
}

// HashTreeRootWith is only delegated to when its parameter is an interface the
// generated code's sszutils.HashWalker satisfies; a concrete foreign hasher or
// an unrelated interface falls back to HashTreeRoot(). A method over a walker
// interface without ChunkSize is flagged as laying out chunks of a fixed size.
func TestHashTreeRootWithParameter(t *testing.T) {
	p := NewParser()
	pkg := types.NewPackage("example.com/hash", "hash")
	errorType := types.Universe.Lookup("error").Type()

	withParam := func(name string, param types.Type) types.Type {
		fields := []*types.Var{types.NewField(token.NoPos, pkg, "A", types.Typ[types.Uint64], false)}
		named := types.NewNamed(types.NewTypeName(token.NoPos, pkg, name, nil), types.NewStruct(fields, nil), nil)
		recv := types.NewVar(token.NoPos, pkg, "t", types.NewPointer(named))
		params := types.NewTuple(types.NewVar(token.NoPos, pkg, "hh", param))
		results := types.NewTuple(types.NewVar(token.NoPos, pkg, "", errorType))
		named.AddMethod(types.NewFunc(token.NoPos, pkg, "HashTreeRootWith", types.NewSignatureType(recv, nil, nil, params, results, false)))
		return types.NewPointer(named)
	}
	method := func(name string, params, results []*types.Var) *types.Func {
		return types.NewFunc(token.NoPos, pkg, name, types.NewSignatureType(nil, nil, nil, types.NewTuple(params...), types.NewTuple(results...), false))
	}
	foreignHasher := types.NewPointer(types.NewNamed(types.NewTypeName(token.NoPos, pkg, "Hasher", nil), types.NewStruct(nil, nil), nil))
	walkerSubset := types.NewInterfaceType([]*types.Func{
		method("PutUint64", []*types.Var{types.NewVar(token.NoPos, pkg, "i", types.Typ[types.Uint64])}, nil),
		method("Merkleize", []*types.Var{types.NewVar(token.NoPos, pkg, "indx", types.Typ[types.Int])}, nil),
	}, nil).Complete()
	sizedSubset := types.NewInterfaceType([]*types.Func{
		method("PutUint64", []*types.Var{types.NewVar(token.NoPos, pkg, "i", types.Typ[types.Uint64])}, nil),
		method("ChunkSize", nil, []*types.Var{types.NewVar(token.NoPos, pkg, "", types.Typ[types.Int])}),
	}, nil).Complete()
	unrelated := types.NewInterfaceType([]*types.Func{method("Frobnicate", nil, nil)}, nil).Complete()
	wrongArity := types.NewInterfaceType([]*types.Func{method("PutUint64", nil, nil)}, nil).Complete()
	sizedUnrelated := types.NewInterfaceType([]*types.Func{
		method("Frobnicate", nil, nil),
		method("ChunkSize", nil, []*types.Var{types.NewVar(token.NoPos, pkg, "", types.Typ[types.Int])}),
	}, nil).Complete()

	for name, tc := range map[string]struct {
		param types.Type
		want  bool
		sized bool
	}{
		"walker subset interface":      {walkerSubset, true, false},
		"walker subset with ChunkSize": {sizedSubset, true, true},
		"empty interface":              {types.NewInterfaceType(nil, nil).Complete(), true, false},
		"foreign hasher pointer":       {foreignHasher, false, false},
		"unrelated interface":          {unrelated, false, false},
		"unrelated with ChunkSize":     {sizedUnrelated, false, false},
		"wrong arity":                  {wrongArity, false, false},
	} {
		typ := withParam(name, tc.param)
		if got := p.getHashTreeRootWithCompatibility(typ); got != tc.want {
			t.Errorf("%s: compatible = %v, want %v", name, got, tc.want)
		}
		if got := p.getSizedHashTreeRootWithCompatibility(typ); got != tc.sized {
			t.Errorf("%s: sized = %v, want %v", name, got, tc.sized)
		}

		desc, err := NewParser().GetTypeDescriptor(typ, nil, nil, nil)
		if err != nil {
			t.Fatalf("%s: descriptor: %v", name, err)
		}
		if got := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszHashRootWith != 0; got != tc.want {
			t.Errorf("%s: HashTreeRootWith flag = %v, want %v", name, got, tc.want)
		}
		if got := desc.SszCompatFlags&ssztypes.SszCompatFlagFixedChunkHashRootWith != 0; got != (tc.want && !tc.sized) {
			t.Errorf("%s: fixed chunks flag = %v, want %v", name, got, tc.want && !tc.sized)
		}
	}

	// Where the method is not delegated to, as under a field tag that
	// overrides the type, the descriptor says nothing about its chunks either.
	list := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "walkerList", nil), types.NewSlice(types.Typ[types.Uint64]), nil)
	list.AddMethod(types.NewFunc(token.NoPos, pkg, "HashTreeRootWith", types.NewSignatureType(
		types.NewVar(token.NoPos, pkg, "l", types.NewPointer(list)), nil, nil,
		types.NewTuple(types.NewVar(token.NoPos, pkg, "hh", walkerSubset)),
		types.NewTuple(types.NewVar(token.NoPos, pkg, "", errorType)), false)))
	const hashWith = ssztypes.SszCompatFlagFastsszHashRootWith | ssztypes.SszCompatFlagFixedChunkHashRootWith
	for tag, want := range map[string]ssztypes.SszCompatFlag{"": hashWith, `ssz-max:"8"`: 0} {
		holder := types.NewStruct([]*types.Var{types.NewField(token.NoPos, pkg, "L", list, false)}, []string{tag})
		desc, err := NewParser().GetTypeDescriptor(holder, nil, nil, nil)
		if err != nil {
			t.Fatalf("holder with tag %q: %v", tag, err)
		}
		if got := desc.ContainerDesc.Fields[0].Type.SszCompatFlags; got != want {
			t.Errorf("field with tag %q: flags %b, want %b", tag, got, want)
		}
	}
}

// A type-level annotation reaches a field that names the annotated type
// through an alias, directly or behind a pointer, and a top-level alias
// reference too.
func TestAnnotationThroughAlias(t *testing.T) {
	pkg := types.NewPackage("example.com/ann", "ann")
	blobs := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "Blobs", nil), types.NewSlice(types.Typ[types.Uint64]), nil)
	blobsAlias := types.NewAlias(types.NewTypeName(token.NoPos, pkg, "BlobsAlias", nil), blobs)

	p := NewParser()
	p.AnnotationResolver = func(t types.Type) string {
		if named, ok := t.(*types.Named); ok && named.Obj().Name() == "Blobs" {
			return `ssz-max:"6"`
		}
		return ""
	}

	for name, field := range map[string]types.Type{
		"alias":            blobsAlias,
		"pointer to alias": types.NewPointer(blobsAlias),
	} {
		holder := types.NewStruct([]*types.Var{types.NewField(token.NoPos, pkg, "B", field, false)}, nil)
		desc, err := p.GetTypeDescriptor(holder, nil, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		list := desc.ContainerDesc.Fields[0].Type
		if list.SszTypeFlags&ssztypes.SszTypeFlagHasLimit == 0 || list.Limit != 6 {
			t.Errorf("%s: limit %d (has limit %v), want 6 from the annotation", name, list.Limit, list.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0)
		}
	}

	desc, err := p.GetTypeDescriptor(blobsAlias, nil, nil, nil)
	if err != nil {
		t.Fatalf("top-level alias: %v", err)
	}
	if desc.Limit != 6 {
		t.Errorf("top-level alias: limit %d, want 6", desc.Limit)
	}
}

// A tag naming more dimensions than the type has is accepted and the surplus
// dropped, as in the reflection type cache.
func TestSurplusTagDimensionsIgnored(t *testing.T) {
	p := NewParser()
	pkg := types.NewPackage("example.com/surplus", "surplus")
	inner := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "Inner", nil),
		types.NewStruct([]*types.Var{types.NewField(token.NoPos, pkg, "X", types.Typ[types.Uint64], false)}, nil), nil)
	holder := types.NewStruct([]*types.Var{
		types.NewField(token.NoPos, pkg, "V", types.NewSlice(types.Typ[types.Uint64]), false),
		types.NewField(token.NoPos, pkg, "G", types.NewSlice(types.Typ[types.Uint64]), false),
		types.NewField(token.NoPos, pkg, "F", inner, false),
		types.NewField(token.NoPos, pkg, "U", types.Typ[types.Uint64], false),
	}, []string{
		`ssz-max:"64,128"`,
		`ssz-type:"list,uint64,uint32" ssz-max:"8"`,
		`ssz-max:"10"`,
		`ssz-max:"3"`,
	})
	desc, err := p.GetTypeDescriptor(holder, nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	fields := desc.ContainerDesc.Fields
	if fields[0].Type.Limit != 64 || fields[0].Type.SszType != ssztypes.SszListType {
		t.Errorf("V: %v limit %d, want list limit 64", fields[0].Type.SszType, fields[0].Type.Limit)
	}
	if fields[1].Type.Limit != 8 || fields[1].Type.ElemDesc.SszType != ssztypes.SszUint64Type {
		t.Errorf("G: limit %d elem %v, want list of uint64 limit 8", fields[1].Type.Limit, fields[1].Type.ElemDesc.SszType)
	}
	if fields[2].Type.SszType != ssztypes.SszContainerType || fields[3].Type.SszType != ssztypes.SszUint64Type {
		t.Errorf("F/U: %v / %v, want container / uint64", fields[2].Type.SszType, fields[3].Type.SszType)
	}
}

// A big.Int schema binds its data type whether it was detected or hinted.
func TestBigIntHintNeedsBigIntData(t *testing.T) {
	p := NewParser()
	p.ExtendedTypes = true
	opaque := types.NewStruct([]*types.Var{types.NewField(token.NoPos, nil, "X", types.Typ[types.Uint64], false)}, nil)
	bigInt := types.NewNamed(types.NewTypeName(token.NoPos, types.NewPackage("math/big", "big"), "Int", nil), opaque, nil)
	hint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBigIntType}}

	if _, err := p.GetTypeDescriptorWithSchema(opaque, bigInt, hint, nil, nil); err == nil {
		t.Error("bare struct over hinted big.Int accepted")
	}
	if _, err := p.GetTypeDescriptor(opaque, hint, nil, nil); err == nil {
		t.Error("bare struct hinted as bigint accepted")
	}
	if _, err := p.GetTypeDescriptor(bigInt, hint, nil, nil); err != nil {
		t.Errorf("hinted big.Int: %v", err)
	}
}

// A view only needs the fully unwrapped kinds of data and schema to agree:
// a named or aliased schema over a bare data type is as valid as the reverse,
// while a kind mismatch is still rejected. The exception is a schema handled
// through its methods (time.Time, big.Int), which needs the same data type.
func TestViewPairingNeedsMatchingKindsOnly(t *testing.T) {
	p := NewParser()
	p.ExtendedTypes = true
	bytes32 := types.NewArray(types.Typ[types.Uint8], 32)
	root := types.NewNamed(types.NewTypeName(token.NoPos, nil, "Root", nil), bytes32, nil)
	hash := types.NewNamed(types.NewTypeName(token.NoPos, nil, "Hash", nil), bytes32, nil)
	rootAlias := types.NewAlias(types.NewTypeName(token.NoPos, nil, "RootAlias", nil), bytes32)
	opaque := types.NewStruct([]*types.Var{types.NewField(token.NoPos, nil, "X", types.Typ[types.Uint64], false)}, nil)
	when := types.NewNamed(types.NewTypeName(token.NoPos, nil, "When", nil), opaque, nil)
	timeType := types.NewNamed(types.NewTypeName(token.NoPos, types.NewPackage("time", "time"), "Time", nil), opaque, nil)
	bigInt := types.NewNamed(types.NewTypeName(token.NoPos, types.NewPackage("math/big", "big"), "Int", nil), opaque, nil)

	for name, pair := range map[string][2]types.Type{
		"named schema over bare data":   {bytes32, root},
		"bare schema over named data":   {root, bytes32},
		"named schema over named data":  {hash, root},
		"alias schema over bare data":   {bytes32, rootAlias},
		"alias schema over named data":  {hash, rootAlias},
		"named schema over alias data":  {rootAlias, root},
		"pointer to named over pointer": {types.NewPointer(bytes32), types.NewPointer(root)},
		"time over time":                {timeType, timeType},
		"big.Int over big.Int":          {bigInt, bigInt},
	} {
		if _, err := p.GetTypeDescriptorWithSchema(pair[0], pair[1], nil, nil, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, pair := range map[string][2]types.Type{
		"array over slice":            {types.NewSlice(types.Typ[types.Uint8]), root},
		"pointer over value":          {types.NewPointer(bytes32), root},
		"uint64 over uint32":          {types.Typ[types.Uint64], types.Typ[types.Uint32]},
		"bare struct over time":       {opaque, timeType},
		"named struct over time":      {when, timeType},
		"bare struct over big.Int":    {opaque, bigInt},
		"named struct over big.Int":   {when, bigInt},
		"pointer to struct over time": {types.NewPointer(opaque), types.NewPointer(timeType)},
	} {
		if _, err := p.GetTypeDescriptorWithSchema(pair[0], pair[1], nil, nil, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNewParser(t *testing.T) {
	parser := NewParser()
	if parser == nil {
		t.Fatal("Expected non-nil parser")
	}
	if parser.cache == nil {
		t.Error("Expected cache to be initialized")
	}
	if parser.CompatFlags == nil {
		t.Error("Expected CompatFlags to be initialized")
	}
}

func TestGetCompatFlag(t *testing.T) {
	parser := NewParser()

	t.Run("EmptyFlags", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		flag := parser.getCompatFlag(uint64Type, uint64Type)
		if flag != 0 {
			t.Errorf("Expected 0 flag, got %v", flag)
		}
	})

	t.Run("SetFlag", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		parser.CompatFlags["uint64"] = ssztypes.SszCompatFlagFastsszBufferMarshaler
		flag := parser.getCompatFlag(uint64Type, uint64Type)
		if flag != ssztypes.SszCompatFlagFastsszBufferMarshaler {
			t.Errorf("Expected the MarshalSSZTo flag, got %v", flag)
		}
	})
}

func TestParserRejectsZeroSizeTypes(t *testing.T) {
	parser := NewParser()

	t.Run("ZeroLengthArray", func(t *testing.T) {
		// [0]uint64 is Vector[uint64, 0], which is illegal per the SSZ spec.
		_, err := parser.GetTypeDescriptor(types.NewArray(types.Typ[types.Uint64], 0), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "zero length") {
			t.Fatalf("expected zero-length vector error, got: %v", err)
		}
	})

	t.Run("EmptyContainer", func(t *testing.T) {
		// An empty struct is a container with no fields, which is illegal.
		_, err := parser.GetTypeDescriptor(types.NewStruct(nil, nil), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "no SSZ fields") {
			t.Fatalf("expected empty-container error, got: %v", err)
		}
	})
}

// Reflection only dereferences a single pointer level, so codegen must reject a
// multi-level pointer (**T) rather than flattening it and emitting accessors
// against a pointer type that fail to compile.
func TestParserRejectsMultiLevelPointer(t *testing.T) {
	inner := types.NewStruct([]*types.Var{
		types.NewField(token.NoPos, nil, "V", types.Typ[types.Uint64], false),
	}, nil)
	named := types.NewNamed(types.NewTypeName(token.NoPos, nil, "ptrPtrInner", nil), inner, nil)
	doublePtr := types.NewPointer(types.NewPointer(named))

	_, err := NewParser().GetTypeDescriptor(doublePtr, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "multi-level pointer") {
		t.Fatalf("expected multi-level pointer rejection, got: %v", err)
	}
}

// newRecursiveNamed builds a named struct type that references itself. The
// self-referencing field is described by fieldType(self) and carries fieldTag,
// letting a single helper produce both the static (pointer) and bounded (list)
// recursion shapes.
func newRecursiveNamed(name, fieldName, fieldTag string, fieldType func(self types.Type) types.Type) *types.Named {
	obj := types.NewTypeName(token.NoPos, nil, name, nil)
	named := types.NewNamed(obj, nil, nil)
	fields := []*types.Var{
		types.NewField(token.NoPos, nil, "V", types.Typ[types.Uint64], false),
		types.NewField(token.NoPos, nil, fieldName, fieldType(named), false),
	}
	named.SetUnderlying(types.NewStruct(fields, []string{"", fieldTag}))
	return named
}

// A container recursive through a transparent pointer has infinite static size
// and is not a valid SSZ type. Codegen must reject it (like reflection) instead
// of emitting infinitely recursive code that overflows the stack at runtime.
func TestParserRejectsStaticPointerRecursion(t *testing.T) {
	parser := NewParser()

	node := newRecursiveNamed("recStaticNode", "Next", "", func(self types.Type) types.Type {
		return types.NewPointer(self)
	})

	_, err := parser.GetTypeDescriptor(node, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "recursive type") {
		t.Fatalf("expected recursive-type rejection, got: %v", err)
	}
}

// Recursion through a bounded list is a legal SSZ type (the list is
// offset-encoded, giving finite static size). Codegen supports it, so the parser
// must accept it rather than rejecting it as recursive.
func TestParserAcceptsListBoundedRecursion(t *testing.T) {
	parser := NewParser()

	node := newRecursiveNamed("recListNode", "Children", `ssz-max:"4"`, func(self types.Type) types.Type {
		return types.NewSlice(self)
	})

	desc, err := parser.GetTypeDescriptor(node, nil, nil, nil)
	if err != nil {
		t.Fatalf("list-bounded recursion should be accepted, got: %v", err)
	}
	if desc == nil {
		t.Fatal("expected a descriptor for the recursive list type")
	}
}

// Hint-carrying references are cached per exact hint combination: the same
// (type, hints) pair resolves to one shared descriptor across all reference
// sites, while different hints keep distinct descriptors.
func TestParserHintedDescriptorSharing(t *testing.T) {
	newContainer := func(name, tag string) *types.Named {
		named := types.NewNamed(types.NewTypeName(token.NoPos, nil, name, nil), nil, nil)
		named.SetUnderlying(types.NewStruct(
			[]*types.Var{types.NewField(token.NoPos, nil, "F", types.NewSlice(types.Typ[types.Uint16]), false)},
			[]string{tag},
		))
		return named
	}

	parser := NewParser()
	da, err := parser.GetTypeDescriptor(newContainer("shareParentA", `ssz-max:"16"`), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor A: %v", err)
	}
	db, err := parser.GetTypeDescriptor(newContainer("shareParentB", `ssz-max:"16"`), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor B: %v", err)
	}
	dc, err := parser.GetTypeDescriptor(newContainer("shareParentC", `ssz-max:"32"`), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor C: %v", err)
	}

	if da.ContainerDesc.Fields[0].Type != db.ContainerDesc.Fields[0].Type {
		t.Error("field descriptors with identical hints should be shared")
	}
	if da.ContainerDesc.Fields[0].Type == dc.ContainerDesc.Fields[0].Type {
		t.Error("descriptors with different hints must stay distinct")
	}
	if la, lc := da.ContainerDesc.Fields[0].Type.Limit, dc.ContainerDesc.Fields[0].Type.Limit; la != 16 || lc != 32 {
		t.Errorf("distinct-hint descriptors carry wrong limits: %d/%d", la, lc)
	}
}

// A cycle that closes through a container field, with a spec expression inside
// the cycle. The member that completes before the cycle head must still end up
// with the expression flag from its subtree and a dynamic (offset) layout for
// the closing pointer field.
func TestParserContainerClosedRecursionFlags(t *testing.T) {
	newNamed := func(name string) *types.Named {
		return types.NewNamed(types.NewTypeName(token.NoPos, nil, name, nil), nil, nil)
	}
	field := func(name string, typ types.Type) *types.Var {
		return types.NewField(token.NoPos, nil, name, typ, false)
	}

	nodeA := newNamed("cycNodeA")
	nodeB := newNamed("cycNodeB")
	nodeC := newNamed("cycNodeC")

	nodeA.SetUnderlying(types.NewStruct(
		[]*types.Var{field("F1", types.NewSlice(nodeB))},
		[]string{`ssz-max:"4"`},
	))
	nodeB.SetUnderlying(types.NewStruct(
		[]*types.Var{field("F2", types.NewSlice(nodeC))},
		[]string{`ssz-max:"4" dynssz-max:"CYC_LIMIT"`},
	))
	nodeC.SetUnderlying(types.NewStruct(
		[]*types.Var{field("F3", types.NewPointer(nodeA))},
		[]string{""},
	))

	parser := NewParser()
	descA, err := parser.GetTypeDescriptor(types.NewPointer(nodeA), nil, nil, nil)
	if err != nil {
		t.Fatalf("container-closed recursion should be accepted, got: %v", err)
	}

	// Navigate A → F1 list → B → F2 list → C.
	descB := descA.ContainerDesc.Fields[0].Type.ElemDesc
	descC := descB.ContainerDesc.Fields[0].Type.ElemDesc

	if descC.SszTypeFlags&ssztypes.SszTypeFlagHasMaxExpr == 0 {
		t.Error("cycle member is missing the max-expression flag from its subtree")
	}
	if descC.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		t.Error("cycle member should be dynamic (contains a dynamic pointer field)")
	}
	if descC.ContainerDesc == nil || len(descC.ContainerDesc.DynFields) != 1 {
		t.Errorf("cycle member should have exactly 1 dynamic field, got %+v", descC.ContainerDesc)
	}
}

func TestGetTypeDescriptor(t *testing.T) {
	parser := NewParser()

	t.Run("BasicTypes", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		desc, err := parser.GetTypeDescriptor(uint64Type, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to get uint64 descriptor: %v", err)
		}
		if desc == nil {
			t.Fatal("Expected non-nil descriptor")
		}
		if desc.Size != 8 {
			t.Errorf("Expected size 8, got %d", desc.Size)
		}
		if desc.SszType != ssztypes.SszUint64Type {
			t.Errorf("Expected SszUint64Type, got %v", desc.SszType)
		}
	})

	t.Run("Caching", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		desc1, err := parser.GetTypeDescriptor(uint64Type, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to get first descriptor: %v", err)
		}
		desc2, err := parser.GetTypeDescriptor(uint64Type, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to get second descriptor: %v", err)
		}
		// Should be same object due to caching
		if desc1 != desc2 {
			t.Error("Expected descriptors to be cached and same")
		}
	})
}

func TestBuildTypeDescriptorBasicTypes(t *testing.T) {
	parser := NewParser()

	tests := []struct {
		name     string
		typeKind types.BasicKind
		expected ssztypes.SszType
		size     int64
	}{
		{"bool", types.Bool, ssztypes.SszBoolType, 1},
		{"uint8", types.Uint8, ssztypes.SszUint8Type, 1},
		{"uint16", types.Uint16, ssztypes.SszUint16Type, 2},
		{"uint32", types.Uint32, ssztypes.SszUint32Type, 4},
		{"uint64", types.Uint64, ssztypes.SszUint64Type, 8},
		{"string", types.String, ssztypes.SszListType, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			typ := types.Typ[tt.typeKind]
			desc, err := parser.buildTypeDescriptor(typ, typ, nil, nil, nil)
			if err != nil {
				t.Fatalf("Failed to build descriptor: %v", err)
			}
			if desc.SszType != tt.expected {
				t.Errorf("Expected %v, got %v", tt.expected, desc.SszType)
			}
			if tt.name != "string" && desc.Size != tt.size {
				t.Errorf("Expected size %d, got %d", tt.size, desc.Size)
			}
			if tt.name == "string" {
				if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString == 0 {
					t.Error("Expected string flag to be set")
				}
				if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
					t.Error("Expected dynamic flag for string list")
				}
			}
		})
	}
}

func TestUnsupportedTypes(t *testing.T) {
	parser := NewParser()

	// Test unsupported basic types
	unsupportedBasic := []types.BasicKind{
		types.Int, types.Int8, types.Int16, types.Int32, types.Int64,
		types.Float32, types.Float64,
		types.Complex64, types.Complex128,
	}

	for _, kind := range unsupportedBasic {
		t.Run(fmt.Sprintf("unsupported_%d", kind), func(t *testing.T) {
			typ := types.Typ[kind]
			_, err := parser.buildTypeDescriptor(typ, typ, nil, nil, nil)
			if err == nil {
				t.Errorf("Expected error for unsupported type %v", kind)
			}
		})
	}

	// Test unsupported complex types
	t.Run("Map", func(t *testing.T) {
		mapType := types.NewMap(types.Typ[types.String], types.Typ[types.Int])
		_, err := parser.buildTypeDescriptor(mapType, mapType, nil, nil, nil)
		if err == nil {
			t.Error("Expected error for map type")
		}
	})

	t.Run("Chan", func(t *testing.T) {
		chanType := types.NewChan(types.SendRecv, types.Typ[types.Int])
		_, err := parser.buildTypeDescriptor(chanType, chanType, nil, nil, nil)
		if err == nil {
			t.Error("Expected error for channel type")
		}
	})

	t.Run("Interface", func(t *testing.T) {
		interfaceType := types.NewInterfaceType(nil, nil)
		_, err := parser.buildTypeDescriptor(interfaceType, interfaceType, nil, nil, nil)
		if err == nil {
			t.Error("Expected error for interface type")
		}
	})

	t.Run("Function", func(t *testing.T) {
		signature := types.NewSignatureType(nil, nil, nil, nil, nil, false)
		_, err := parser.buildTypeDescriptor(signature, signature, nil, nil, nil)
		if err == nil {
			t.Error("Expected error for function type")
		}
	})
}

func TestSizeHints(t *testing.T) {
	parser := NewParser()

	tests := []struct {
		name      string
		typ       types.Type
		typeHints []ssztypes.SszTypeHint
		sizeHints []ssztypes.SszSizeHint
		expected  string
	}{
		// Bool tests
		{
			name:      "bool with wrong size",
			typ:       types.Typ[types.Bool],
			sizeHints: []ssztypes.SszSizeHint{{Size: 2}},
			expected:  "bool ssz type must be ssz-size:1",
		},
		{
			name:      "bool with bit size",
			typ:       types.Typ[types.Bool],
			sizeHints: []ssztypes.SszSizeHint{{Bits: true}},
			expected:  "bool ssz type cannot be limited by bits",
		},
		// Uint8 tests
		{
			name:      "uint8 with wrong size",
			typ:       types.Typ[types.Uint8],
			sizeHints: []ssztypes.SszSizeHint{{Size: 2}},
			expected:  "uint8 ssz type must be ssz-size:1",
		},
		{
			name:      "uint8 with bit size",
			typ:       types.Typ[types.Uint8],
			sizeHints: []ssztypes.SszSizeHint{{Bits: true}},
			expected:  "uint8 ssz type cannot be limited by bits",
		},
		// Uint16 tests
		{
			name:      "uint16 with wrong size",
			typ:       types.Typ[types.Uint16],
			sizeHints: []ssztypes.SszSizeHint{{Size: 4}},
			expected:  "uint16 ssz type must be ssz-size:2",
		},
		{
			name:      "uint16 with bit size",
			typ:       types.Typ[types.Uint16],
			sizeHints: []ssztypes.SszSizeHint{{Bits: true}},
			expected:  "uint16 ssz type cannot be limited by bits",
		},
		// Uint32 tests
		{
			name:      "uint32 with wrong size",
			typ:       types.Typ[types.Uint32],
			sizeHints: []ssztypes.SszSizeHint{{Size: 8}},
			expected:  "uint32 ssz type must be ssz-size:4",
		},
		{
			name:      "uint32 with bit size",
			typ:       types.Typ[types.Uint32],
			sizeHints: []ssztypes.SszSizeHint{{Bits: true}},
			expected:  "uint32 ssz type cannot be limited by bits",
		},
		// Uint64 tests
		{
			name:      "uint64 with wrong size",
			typ:       types.Typ[types.Uint64],
			sizeHints: []ssztypes.SszSizeHint{{Size: 4}},
			expected:  "uint64 ssz type must be ssz-size:8",
		},
		{
			name:      "uint64 with bit size",
			typ:       types.Typ[types.Uint64],
			sizeHints: []ssztypes.SszSizeHint{{Bits: true}},
			expected:  "uint64 ssz type cannot be limited by bits",
		},
		// Uint128 tests
		{
			name:      "uint128 with bit size",
			typ:       types.NewArray(types.Typ[types.Uint8], 16),
			typeHints: []ssztypes.SszTypeHint{{Type: ssztypes.SszUint128Type}},
			sizeHints: []ssztypes.SszSizeHint{{Bits: true}},
			expected:  "uint128 ssz type cannot be limited by bits",
		},
		// Uint256 tests
		{
			name:      "uint256 with bit size",
			typ:       types.NewArray(types.Typ[types.Uint8], 32),
			typeHints: []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}},
			sizeHints: []ssztypes.SszSizeHint{{Bits: true}},
			expected:  "uint256 ssz type cannot be limited by bits",
		},
		// Non-bitvector type with bit size
		{
			name:      "other non bitvector type with bit size",
			typ:       types.NewArray(types.Typ[types.Uint8], 16),
			sizeHints: []ssztypes.SszSizeHint{{Bits: true}},
			expected:  "bit size tag is only allowed for bitvector or bitlist types",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parser.buildTypeDescriptor(tt.typ, tt.typ, tt.typeHints, tt.sizeHints, nil)
			if err == nil {
				t.Errorf("Expected error for %s", tt.name)
				return
			}
			if !strings.Contains(err.Error(), tt.expected) {
				t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
			}
		})
	}
}

func TestMaxSizeHints(t *testing.T) {
	parser := NewParser()

	t.Run("MaxSizeWithValue", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		maxSizeHint := []ssztypes.SszMaxSizeHint{{Size: 1024}}
		desc, err := parser.buildTypeDescriptor(uint64Type, uint64Type, nil, nil, maxSizeHint)
		if err != nil {
			t.Fatalf("Failed to build descriptor with max size: %v", err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasLimit == 0 {
			t.Error("Expected limit flag to be set")
		}
		if desc.Limit != 1024 {
			t.Errorf("Expected limit 1024, got %d", desc.Limit)
		}
	})

	t.Run("MaxSizeNoValue", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		maxSizeHint := []ssztypes.SszMaxSizeHint{{NoValue: true}}
		desc, err := parser.buildTypeDescriptor(uint64Type, uint64Type, nil, nil, maxSizeHint)
		if err != nil {
			t.Fatalf("Failed to build descriptor with no max size: %v", err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0 {
			t.Error("Expected limit flag to be unset")
		}
	})

	t.Run("MaxSizeExpression", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		maxSizeHint := []ssztypes.SszMaxSizeHint{{Expr: "maxSize"}}
		desc, err := parser.buildTypeDescriptor(uint64Type, uint64Type, nil, nil, maxSizeHint)
		if err != nil {
			t.Fatalf("Failed to build descriptor with max size expression: %v", err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasDynamicMax != 0 {
			t.Error("Expected dynamic max flag to stay clear: nothing resolves at generation time")
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasMaxExpr == 0 {
			t.Error("Expected max expr flag to be set")
		}
		if desc.MaxExpression == nil || *desc.MaxExpression != "maxSize" {
			t.Error("Expected max expression to be set")
		}
	})
}

func TestTypeHints(t *testing.T) {
	parser := NewParser()

	t.Run("ExplicitTypeHint", func(t *testing.T) {
		// Force a slice to be a vector with type hint
		byteType := types.Typ[types.Uint8]
		byteSlice := types.NewSlice(byteType)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszVectorType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 32}}
		desc, err := parser.buildTypeDescriptor(byteSlice, byteSlice, typeHint, sizeHint, nil)
		if err != nil {
			t.Fatalf("Failed to build descriptor with type hint: %v", err)
		}
		if desc.SszType != ssztypes.SszVectorType {
			t.Errorf("Expected SszVectorType, got %v", desc.SszType)
		}
	})

	t.Run("TypeCompatibilityValidation", func(t *testing.T) {
		// Try to use bool type as uint8
		boolType := types.Typ[types.Bool]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint8Type}}
		_, err := parser.buildTypeDescriptor(boolType, boolType, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for incompatible type hint")
		}
	})

	tests := []struct {
		name      string
		typ       types.Type
		typeHints []ssztypes.SszTypeHint
		expected  string
	}{
		// Bool tests
		{
			name:      "bool with wrong type",
			typ:       types.Typ[types.Uint8],
			typeHints: []ssztypes.SszTypeHint{{Type: ssztypes.SszBoolType}},
			expected:  "bool ssz type can only be represented by bool types",
		},
		// Uint8 tests
		{
			name:      "uint8 with wrong type",
			typ:       types.Typ[types.Bool],
			typeHints: []ssztypes.SszTypeHint{{Type: ssztypes.SszUint8Type}},
			expected:  "uint8 ssz type can only be represented by uint8 types",
		},
		// Uint16 tests
		{
			name:      "uint16 with wrong type",
			typ:       types.Typ[types.Uint8],
			typeHints: []ssztypes.SszTypeHint{{Type: ssztypes.SszUint16Type}},
			expected:  "uint16 ssz type can only be represented by uint16 types",
		},
		// Uint32 tests
		{
			name:      "uint32 with wrong type",
			typ:       types.Typ[types.Uint8],
			typeHints: []ssztypes.SszTypeHint{{Type: ssztypes.SszUint32Type}},
			expected:  "uint32 ssz type can only be represented by uint32 types",
		},
		// Uint64 tests
		{
			name:      "uint64 with wrong type",
			typ:       types.Typ[types.Uint8],
			typeHints: []ssztypes.SszTypeHint{{Type: ssztypes.SszUint64Type}},
			expected:  "uint64 ssz type can only be represented by uint64 or time.Time types",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parser.buildTypeDescriptor(tt.typ, tt.typ, tt.typeHints, nil, nil)
			if err == nil {
				t.Errorf("Expected error for %s", tt.name)
				return
			}
			if !strings.Contains(err.Error(), tt.expected) {
				t.Errorf("Expected error containing '%s', got: %s", tt.expected, err.Error())
			}
		})
	}
}

func TestPointerTypes(t *testing.T) {
	parser := NewParser()

	t.Run("PointerType", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		ptrType := types.NewPointer(uint64Type)
		desc, err := parser.buildTypeDescriptor(ptrType, ptrType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build pointer type descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszUint64Type {
			t.Errorf("Expected SszUint64Type, got %v", desc.SszType)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer == 0 {
			t.Error("Expected pointer flag to be set")
		}
	})
}

func TestNamedTypes(t *testing.T) {
	parser := NewParser()

	t.Run("NamedBasicType", func(t *testing.T) {
		// Create a named type like "type MyInt uint64"
		pkg := types.NewPackage("test", "test")
		obj := types.NewTypeName(token.NoPos, pkg, "MyInt", nil)
		namedType := types.NewNamed(obj, types.Typ[types.Uint64], nil)

		desc, err := parser.buildTypeDescriptor(namedType, namedType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build named type descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszUint64Type {
			t.Errorf("Expected SszUint64Type, got %v", desc.SszType)
		}
	})

	t.Run("AliasType", func(t *testing.T) {
		// Create an alias type
		pkg := types.NewPackage("test", "test")
		obj := types.NewTypeName(token.NoPos, pkg, "MyIntAlias", nil)
		aliasType := types.NewAlias(obj, types.Typ[types.Uint32])

		desc, err := parser.buildTypeDescriptor(aliasType, aliasType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build alias type descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszUint32Type {
			t.Errorf("Expected SszUint32Type, got %v", desc.SszType)
		}
	})
}

func TestBuildUint128Descriptor(t *testing.T) {
	parser := NewParser()

	t.Run("Uint128Array16Bytes", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		arr := types.NewArray(byteType, 16)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint128Type}}
		desc, err := parser.buildTypeDescriptor(arr, arr, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint128 descriptor: %v", err)
		}
		if desc.Size != 16 {
			t.Errorf("Expected size 16, got %d", desc.Size)
		}
		if desc.Len != 16 {
			t.Errorf("Expected len 16, got %d", desc.Len)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			t.Error("Expected byte array flag to be set")
		}
	})

	t.Run("Uint128Array2Uint64", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		arr := types.NewArray(uint64Type, 2)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint128Type}}
		desc, err := parser.buildTypeDescriptor(arr, arr, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint128 descriptor: %v", err)
		}
		if desc.Size != 16 {
			t.Errorf("Expected size 16, got %d", desc.Size)
		}
		if desc.Len != 2 {
			t.Errorf("Expected len 2, got %d", desc.Len)
		}
	})

	t.Run("Uint128InvalidSize", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		arr := types.NewArray(byteType, 8) // Wrong size
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint128Type}}
		_, err := parser.buildTypeDescriptor(arr, arr, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for invalid uint128 size")
		}
	})

	t.Run("Uint128Slice", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		slice := types.NewSlice(byteType)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint128Type}}
		desc, err := parser.buildTypeDescriptor(slice, slice, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint128 slice descriptor: %v", err)
		}
		if desc.Size != 16 {
			t.Errorf("Expected size 16, got %d", desc.Size)
		}
	})
}

func TestBuildUint256Descriptor(t *testing.T) {
	parser := NewParser()

	t.Run("Uint256Array32Bytes", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		arr := types.NewArray(byteType, 32)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		desc, err := parser.buildTypeDescriptor(arr, arr, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint256 descriptor: %v", err)
		}
		if desc.Size != 32 {
			t.Errorf("Expected size 32, got %d", desc.Size)
		}
		if desc.Len != 32 {
			t.Errorf("Expected len 32, got %d", desc.Len)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			t.Error("Expected byte array flag to be set")
		}
	})

	t.Run("Uint256Array4Uint64", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		arr := types.NewArray(uint64Type, 4)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		desc, err := parser.buildTypeDescriptor(arr, arr, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint256 descriptor: %v", err)
		}
		if desc.Size != 32 {
			t.Errorf("Expected size 32, got %d", desc.Size)
		}
		if desc.Len != 4 {
			t.Errorf("Expected len 4, got %d", desc.Len)
		}
	})

	t.Run("Uint256InvalidSize", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		arr := types.NewArray(byteType, 16) // Wrong size
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		_, err := parser.buildTypeDescriptor(arr, arr, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for invalid uint256 size")
		}
	})
}

func TestBuildContainerDescriptor(t *testing.T) {
	parser := NewParser()

	t.Run("SimpleStruct", func(t *testing.T) {
		// Create a simple struct type
		field1 := types.NewVar(token.NoPos, nil, "Field1", types.Typ[types.Uint64])
		field2 := types.NewVar(token.NoPos, nil, "Field2", types.Typ[types.Bool])
		fields := []*types.Var{field1, field2}
		tags := []string{"", ""}
		structType := types.NewStruct(fields, tags)

		desc, err := parser.buildTypeDescriptor(structType, structType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build container descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszContainerType {
			t.Errorf("Expected SszContainerType, got %v", desc.SszType)
		}
		if desc.Size != 9 { // 8 + 1
			t.Errorf("Expected size 9, got %d", desc.Size)
		}
		if desc.ContainerDesc == nil {
			t.Error("Expected container descriptor to be set")
		}
		if len(desc.ContainerDesc.Fields) != 2 {
			t.Errorf("Expected 2 fields, got %d", len(desc.ContainerDesc.Fields))
		}
	})

	t.Run("StructWithPrivateFields", func(t *testing.T) {
		// Create struct with private field that should be ignored
		field1 := types.NewVar(token.NoPos, nil, "PublicField", types.Typ[types.Uint64])
		field2 := types.NewVar(token.NoPos, nil, "privateField", types.Typ[types.Bool])
		field3 := types.NewVar(token.NoPos, nil, "_", types.Typ[types.Uint32]) // Ignored field
		fields := []*types.Var{field1, field2, field3}
		tags := []string{"", "", ""}
		structType := types.NewStruct(fields, tags)

		desc, err := parser.buildTypeDescriptor(structType, structType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build container descriptor: %v", err)
		}
		// Should only have 1 field (the public one)
		if len(desc.ContainerDesc.Fields) != 1 {
			t.Errorf("Expected 1 field, got %d", len(desc.ContainerDesc.Fields))
		}
		if desc.ContainerDesc.Fields[0].Name != "PublicField" {
			t.Errorf("Expected field name 'PublicField', got %s", desc.ContainerDesc.Fields[0].Name)
		}
	})

	t.Run("StructWithDynamicField", func(t *testing.T) {
		// Create struct with dynamic field (slice)
		field1 := types.NewVar(token.NoPos, nil, "StaticField", types.Typ[types.Uint64])
		field2 := types.NewVar(token.NoPos, nil, "DynamicField", types.NewSlice(types.Typ[types.Uint8]))
		fields := []*types.Var{field1, field2}
		tags := []string{"", ""}
		structType := types.NewStruct(fields, tags)

		desc, err := parser.buildTypeDescriptor(structType, structType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build container descriptor: %v", err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Error("Expected dynamic flag to be set")
		}
		if desc.Size != 0 {
			t.Errorf("Expected size 0 for dynamic container, got %d", desc.Size)
		}
		if len(desc.ContainerDesc.DynFields) != 1 {
			t.Errorf("Expected 1 dynamic field, got %d", len(desc.ContainerDesc.DynFields))
		}
	})

	t.Run("StructWithTags", func(t *testing.T) {
		// Create struct with SSZ tags
		field1 := types.NewVar(token.NoPos, nil, "Field1", types.Typ[types.Uint64])
		fields := []*types.Var{field1}
		tags := []string{`ssz-index:"5"`}
		structType := types.NewStruct(fields, tags)

		desc, err := parser.buildTypeDescriptor(structType, structType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build container descriptor: %v", err)
		}
		if len(desc.ContainerDesc.Fields) != 1 {
			t.Errorf("Expected 1 field, got %d", len(desc.ContainerDesc.Fields))
		}
		if desc.ContainerDesc.Fields[0].SszIndex != 5 {
			t.Errorf("Expected ssz-index 5, got %d", desc.ContainerDesc.Fields[0].SszIndex)
		}
	})

	t.Run("InvalidSszIndex", func(t *testing.T) {
		// Create struct with invalid SSZ index
		field1 := types.NewVar(token.NoPos, nil, "Field1", types.Typ[types.Uint64])
		fields := []*types.Var{field1}
		tags := []string{`ssz-index:"invalid"`}
		structType := types.NewStruct(fields, tags)

		_, err := parser.buildTypeDescriptor(structType, structType, nil, nil, nil)
		if err == nil {
			t.Error("Expected error for invalid ssz-index")
		}
	})

	t.Run("AutoIndexPastMaximum", func(t *testing.T) {
		// An explicit ssz-index above 255 is rejected, but the auto-increment for
		// an untagged following field used to run past it and emit a 33-byte
		// active-fields bitvector — above the 32-byte maximum the hashers support.
		// The reflection typecache enforces the same bound.
		fields := []*types.Var{
			types.NewVar(token.NoPos, nil, "Field1", types.Typ[types.Uint64]),
			types.NewVar(token.NoPos, nil, "Field2", types.Typ[types.Uint64]),
		}
		structType := types.NewStruct(fields, []string{`ssz-index:"255"`, ``})

		_, err := parser.buildTypeDescriptor(structType, structType, nil, nil, nil)
		if err == nil {
			t.Fatal("Expected error for auto-index above the supported maximum")
		}
		if !strings.Contains(err.Error(), "ssz-index 256 assigned to field \"Field2\" exceeds the supported maximum of 255") {
			t.Errorf("Unexpected error: %v", err)
		}
	})

	t.Run("AutoIndexAtMaximum", func(t *testing.T) {
		// 255 itself stays valid, so the bound is off-by-one safe.
		fields := []*types.Var{
			types.NewVar(token.NoPos, nil, "Field1", types.Typ[types.Uint64]),
			types.NewVar(token.NoPos, nil, "Field2", types.Typ[types.Uint64]),
		}
		structType := types.NewStruct(fields, []string{`ssz-index:"254"`, ``})

		desc, err := parser.buildTypeDescriptor(structType, structType, nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := desc.ContainerDesc.Fields[1].SszIndex; got != 255 {
			t.Errorf("Field2 auto-index = %d; want 255", got)
		}
	})
}

func TestBuildVectorDescriptor(t *testing.T) {
	parser := NewParser()

	t.Run("ByteArray", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		arr := types.NewArray(byteType, 32)
		desc, err := parser.buildTypeDescriptor(arr, arr, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build vector descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszVectorType {
			t.Errorf("Expected SszVectorType, got %v", desc.SszType)
		}
		if desc.Size != 32 {
			t.Errorf("Expected size 32, got %d", desc.Size)
		}
		if desc.Len != 32 {
			t.Errorf("Expected len 32, got %d", desc.Len)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			t.Error("Expected byte array flag to be set")
		}
	})

	t.Run("SliceWithSizeHint", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		slice := types.NewSlice(byteType)
		sizeHint := []ssztypes.SszSizeHint{{Size: 64}}
		desc, err := parser.buildTypeDescriptor(slice, slice, nil, sizeHint, nil)
		if err != nil {
			t.Fatalf("Failed to build vector descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszVectorType {
			t.Errorf("Expected SszVectorType, got %v", desc.SszType)
		}
		if desc.Len != 64 {
			t.Errorf("Expected len 64, got %d", desc.Len)
		}
	})

	t.Run("SliceWithoutSizeHint", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		slice := types.NewSlice(byteType)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszVectorType}}
		_, err := parser.buildTypeDescriptor(slice, slice, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for slice vector without size hint")
		}
	})

	t.Run("StringVector", func(t *testing.T) {
		stringType := types.Typ[types.String]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszVectorType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 20}}
		desc, err := parser.buildTypeDescriptor(stringType, stringType, typeHint, sizeHint, nil)
		if err != nil {
			t.Fatalf("Failed to build string vector descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszVectorType {
			t.Errorf("Expected SszVectorType, got %v", desc.SszType)
		}
		if desc.Len != 20 {
			t.Errorf("Expected len 20, got %d", desc.Len)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			t.Error("Expected byte array flag to be set")
		}
	})

	t.Run("StringVectorWithoutSize", func(t *testing.T) {
		stringType := types.Typ[types.String]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszVectorType}}
		_, err := parser.buildTypeDescriptor(stringType, stringType, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for string vector without size hint")
		}
	})

	t.Run("ArraySizeHintValidation", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		arr := types.NewArray(byteType, 32)
		sizeHint := []ssztypes.SszSizeHint{{Size: 64}} // Size hint bigger than array
		_, err := parser.buildTypeDescriptor(arr, arr, nil, sizeHint, nil)
		if err == nil {
			t.Error("Expected error for size hint greater than array length")
		}
	})

	t.Run("UnsupportedVectorBaseType", func(t *testing.T) {
		uintType := types.Typ[types.Uint]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszVectorType}}
		_, err := parser.buildTypeDescriptor(uintType, uintType, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for unsupported vector base type")
		}
	})

	t.Run("VectorWithMaxOnFixedDimension", func(t *testing.T) {
		// A diverging limit on a dimension whose length is fixed describes
		// nothing, and was silently ignored -- while reading as a bounded list
		// to whoever wrote it.
		innerSlice := types.NewSlice(types.Typ[types.Uint8])
		outerArr := types.NewArray(innerSlice, 10)
		typeHints := []ssztypes.SszTypeHint{{}, {Type: ssztypes.SszVectorType}}
		sizeHints := []ssztypes.SszSizeHint{{}, {Size: 32}}
		maxSizeHints := []ssztypes.SszMaxSizeHint{{}, {Size: 1024}}
		if _, err := parser.buildTypeDescriptor(outerArr, outerArr, typeHints, sizeHints, maxSizeHints); err == nil {
			t.Error("a limit on a fixed dimension should be rejected")
		}

		// A limit equal to the fixed length states what the type already
		// says; tags being positional, the common outer-list spelling repeats
		// the inner vector's length in both families.
		equalMax := []ssztypes.SszMaxSizeHint{{}, {Size: 32}}
		if _, err := parser.buildTypeDescriptor(outerArr, outerArr, typeHints, sizeHints, equalMax); err != nil {
			t.Errorf("a limit equal to the fixed length must be accepted: %v", err)
		}
	})

	t.Run("VectorWithDynamicElements", func(t *testing.T) {
		// Vector of slices (dynamic elements)
		sliceType := types.NewSlice(types.Typ[types.Uint8])
		arr := types.NewArray(sliceType, 4)
		desc, err := parser.buildTypeDescriptor(arr, arr, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build vector with dynamic elements: %v", err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Error("Expected dynamic flag to be set")
		}
		if desc.Size != 0 {
			t.Errorf("Expected size 0 for dynamic vector, got %d", desc.Size)
		}
	})
}

func TestBuildListDescriptor(t *testing.T) {
	parser := NewParser()

	t.Run("ByteSlice", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		slice := types.NewSlice(byteType)
		desc, err := parser.buildTypeDescriptor(slice, slice, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build list descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszListType {
			t.Errorf("Expected SszListType, got %v", desc.SszType)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Error("Expected dynamic flag to be set")
		}
		if desc.Size != 0 {
			t.Errorf("Expected size 0 for dynamic list, got %d", desc.Size)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			t.Error("Expected byte array flag to be set")
		}
	})

	t.Run("StringList", func(t *testing.T) {
		stringType := types.Typ[types.String]
		desc, err := parser.buildTypeDescriptor(stringType, stringType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build string list descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszListType {
			t.Errorf("Expected SszListType, got %v", desc.SszType)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Error("Expected dynamic flag to be set")
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			t.Error("Expected byte array flag to be set")
		}
	})

	t.Run("UnsupportedListBaseType", func(t *testing.T) {
		uintType := types.Typ[types.Uint]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszListType}}
		_, err := parser.buildTypeDescriptor(uintType, uintType, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for unsupported list base type")
		}
	})
}

func TestBuildBitlistDescriptor(t *testing.T) {
	parser := NewParser()

	t.Run("ValidBitlist", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		slice := types.NewSlice(byteType)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBitlistType}}
		desc, err := parser.buildTypeDescriptor(slice, slice, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build bitlist descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszBitlistType {
			t.Errorf("Expected SszBitlistType, got %v", desc.SszType)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Error("Expected dynamic flag to be set")
		}
		if desc.Size != 0 {
			t.Errorf("Expected size 0 for dynamic bitlist, got %d", desc.Size)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			t.Error("Expected byte array flag to be set")
		}
	})

	t.Run("BitlistWrongElementType", func(t *testing.T) {
		uint16Type := types.Typ[types.Uint16]
		slice := types.NewSlice(uint16Type)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBitlistType}}
		_, err := parser.buildTypeDescriptor(slice, slice, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for bitlist with non-byte elements")
		}
	})

	t.Run("BitlistWrongBaseType", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBitlistType}}
		_, err := parser.buildTypeDescriptor(uint64Type, uint64Type, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for bitlist with non-slice type")
		}
	})
}

func TestParseFieldTags(t *testing.T) {
	parser := NewParser()

	t.Run("EmptyTags", func(t *testing.T) {
		typeHints, sizeHints, maxSizeHints, err := parser.parseFieldTags("")
		if err != nil {
			t.Fatalf("Failed to parse empty tags: %v", err)
		}
		if len(typeHints) != 0 || len(sizeHints) != 0 || len(maxSizeHints) != 0 {
			t.Error("Expected empty hints for empty tags")
		}
	})

	t.Run("SszTypeTags", func(t *testing.T) {
		tags := `ssz-type:"vector,uint8"`
		typeHints, _, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse ssz-type tags: %v", err)
		}
		if len(typeHints) != 2 {
			t.Errorf("Expected 2 type hints, got %d", len(typeHints))
		}
		if typeHints[0].Type != ssztypes.SszVectorType {
			t.Errorf("Expected SszVectorType, got %v", typeHints[0].Type)
		}
		if typeHints[1].Type != ssztypes.SszUint8Type {
			t.Errorf("Expected SszUint8Type, got %v", typeHints[1].Type)
		}
	})

	t.Run("SszSizeTags", func(t *testing.T) {
		tags := `ssz-size:"32,?"`
		_, sizeHints, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse ssz-size tags: %v", err)
		}
		if len(sizeHints) != 2 {
			t.Errorf("Expected 2 size hints, got %d", len(sizeHints))
		}
		if sizeHints[0].Size != 32 {
			t.Errorf("Expected size 32, got %d", sizeHints[0].Size)
		}
		if !sizeHints[1].Dynamic {
			t.Error("Expected second size hint to be dynamic")
		}
	})

	t.Run("SszMaxTags", func(t *testing.T) {
		tags := `ssz-max:"1024,?"`
		_, _, maxSizeHints, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse ssz-max tags: %v", err)
		}
		if len(maxSizeHints) != 2 {
			t.Errorf("Expected 2 max size hints, got %d", len(maxSizeHints))
		}
		if maxSizeHints[0].Size != 1024 {
			t.Errorf("Expected max size 1024, got %d", maxSizeHints[0].Size)
		}
		if !maxSizeHints[1].NoValue {
			t.Error("Expected second max size hint to have no value")
		}
	})

	t.Run("DynSszSizeTags", func(t *testing.T) {
		tags := `dynssz-size:"expr1,32"`
		_, sizeHints, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse dynssz-size tags: %v", err)
		}
		if len(sizeHints) != 2 {
			t.Errorf("Expected 2 size hints, got %d", len(sizeHints))
		}
		if sizeHints[0].Expr != "expr1" {
			t.Errorf("Expected expression 'expr1', got %s", sizeHints[0].Expr)
		}
		if sizeHints[0].Custom {
			t.Error("Expected first size hint not to be custom: nothing resolves at generation time")
		}
		if sizeHints[1].Size != 32 {
			t.Errorf("Expected size 32, got %d", sizeHints[1].Size)
		}
	})

	t.Run("InvalidSszTypeTag", func(t *testing.T) {
		tags := `ssz-type:"invalid_type"`
		_, _, _, err := parser.parseFieldTags(tags)
		if err == nil {
			t.Error("Expected error for invalid ssz-type tag")
		}
	})

	t.Run("InvalidSszSizeTag", func(t *testing.T) {
		tags := `ssz-size:"invalid_size"`
		_, _, _, err := parser.parseFieldTags(tags)
		if err == nil {
			t.Error("Expected error for invalid ssz-size tag")
		}
	})

	t.Run("InvalidSszMaxTag", func(t *testing.T) {
		tags := `ssz-max:"invalid_max"`
		_, _, _, err := parser.parseFieldTags(tags)
		if err == nil {
			t.Error("Expected error for invalid ssz-max tag")
		}
	})
}

func TestExtractSszIndex(t *testing.T) {
	parser := NewParser()

	t.Run("ValidIndex", func(t *testing.T) {
		tags := `ssz-index:"5"`
		index := parser.extractSszIndex(tags)
		if index != "5" {
			t.Errorf("Expected index '5', got %s", index)
		}
	})

	t.Run("NoIndex", func(t *testing.T) {
		tags := `ssz-size:"32"`
		index := parser.extractSszIndex(tags)
		if index != "" {
			t.Errorf("Expected empty index, got %s", index)
		}
	})

	t.Run("EmptyTags", func(t *testing.T) {
		index := parser.extractSszIndex("")
		if index != "" {
			t.Errorf("Expected empty index, got %s", index)
		}
	})
}

func TestIsByteType(t *testing.T) {
	parser := NewParser()

	t.Run("ByteType", func(t *testing.T) {
		byteType := types.Typ[types.Uint8]
		if !parser.isByteType(byteType) {
			t.Error("Expected uint8 to be byte type")
		}
	})

	t.Run("NonByteType", func(t *testing.T) {
		uint16Type := types.Typ[types.Uint16]
		if parser.isByteType(uint16Type) {
			t.Error("Expected uint16 to not be byte type")
		}
	})

	t.Run("NonBasicType", func(t *testing.T) {
		sliceType := types.NewSlice(types.Typ[types.Uint8])
		if parser.isByteType(sliceType) {
			t.Error("Expected slice to not be byte type")
		}
	})
}

func TestMethodSignatureChecking(t *testing.T) {
	parser := NewParser()

	// Create a type with some methods for testing
	pkg := types.NewPackage("test", "test")

	// Create a struct type
	struct1 := types.NewStruct(nil, nil)
	obj := types.NewTypeName(token.NoPos, pkg, "TestStruct", nil)
	namedType := types.NewNamed(obj, struct1, nil)

	// Add a method with signature: func (t *TestStruct) MarshalSSZTo(buf []byte) ([]byte, error)
	recv := types.NewVar(token.NoPos, pkg, "t", types.NewPointer(namedType))
	bufParam := types.NewVar(token.NoPos, pkg, "buf", types.NewSlice(types.Typ[types.Uint8]))
	bytesReturn := types.NewVar(token.NoPos, pkg, "", types.NewSlice(types.Typ[types.Uint8]))
	errorReturn := types.NewVar(token.NoPos, pkg, "", types.Universe.Lookup("error").Type())
	sig := types.NewSignatureType(recv, nil, nil, types.NewTuple(bufParam), types.NewTuple(bytesReturn, errorReturn), false)
	marshalMethod := types.NewFunc(token.NoPos, pkg, "MarshalSSZTo", sig)
	namedType.AddMethod(marshalMethod)

	// Test method detection
	methodSet := types.NewMethodSet(types.NewPointer(namedType))
	hasMethod := parser.hasMethodWithSignature(methodSet, "MarshalSSZTo", []string{"[]byte"}, []string{"[]byte", "error"})
	if !hasMethod {
		t.Error("Expected to find MarshalSSZTo method")
	}

	// Test method not found
	hasMethod = parser.hasMethodWithSignature(methodSet, "NonExistentMethod", []string{}, []string{})
	if hasMethod {
		t.Error("Expected to not find NonExistentMethod")
	}
}

func TestTypeMatches(t *testing.T) {
	parser := NewParser()

	tests := []struct {
		name     string
		typ      types.Type
		expected string
		matches  bool
	}{
		{"Wildcard", types.Typ[types.Int], "-", true},
		{"ByteSlice", types.NewSlice(types.Typ[types.Uint8]), "[]byte", true},
		{"WrongSlice", types.NewSlice(types.Typ[types.Uint16]), "[]byte", false},
		{"ByteArray", types.NewArray(types.Typ[types.Uint8], 32), "[32]byte", true},
		{"WrongArraySize", types.NewArray(types.Typ[types.Uint8], 16), "[32]byte", false},
		{"WrongArrayType", types.NewArray(types.Typ[types.Uint16], 32), "[32]byte", false},
		{"Int", types.Typ[types.Int], "int", true},
		{"WrongInt", types.Typ[types.Uint64], "int", false},
		{"DynamicSpecs", types.Typ[types.Int], "DynamicSpecs", true},
		{"HashWalker", types.Typ[types.Int], "HashWalker", true},
		{"UnknownType", types.Typ[types.Int], "unknown", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matches := parser.typeMatches(tt.typ, tt.expected)
			if matches != tt.matches {
				t.Errorf("Expected typeMatches(%v, %s) = %v, got %v", tt.typ, tt.expected, tt.matches, matches)
			}
		})
	}

	// Test error type specifically
	t.Run("ErrorType", func(t *testing.T) {
		errorType := types.Universe.Lookup("error").Type()
		matches := parser.typeMatches(errorType, "error")
		if !matches {
			t.Error("Expected error type to match")
		}
	})
}

func TestInterfaceCompatibilityChecks(t *testing.T) {
	parser := NewParser()

	// Create a simple type for testing
	uint64Type := types.Typ[types.Uint64]
	ptrType := types.NewPointer(uint64Type)

	// Test compatibility functions - these will return false for simple types,
	// but we're testing the function execution
	t.Run("FastSSZConvert", func(t *testing.T) {
		compat := parser.getFastsszCompatFlags(uint64Type)
		_ = compat // Function should execute without error
	})

	t.Run("FastSSZHash", func(t *testing.T) {
		compat := parser.getFastsszHashCompatibility(ptrType)
		_ = compat // Function should execute without error
	})

	t.Run("HashTreeRootWith", func(t *testing.T) {
		compat := parser.getHashTreeRootWithCompatibility(uint64Type)
		_ = compat // Function should execute without error
	})

	t.Run("DynamicMarshaler", func(t *testing.T) {
		compat := parser.getDynamicMarshalerCompatibility(ptrType)
		_ = compat // Function should execute without error
	})

	t.Run("DynamicUnmarshaler", func(t *testing.T) {
		compat := parser.getDynamicUnmarshalerCompatibility(uint64Type)
		_ = compat // Function should execute without error
	})

	t.Run("DynamicSizer", func(t *testing.T) {
		compat := parser.getDynamicSizerCompatibility(ptrType)
		_ = compat // Function should execute without error
	})

	t.Run("DynamicHashRoot", func(t *testing.T) {
		compat := parser.getDynamicHashRootCompatibility(uint64Type)
		_ = compat // Function should execute without error
	})
}

func TestCustomTypesAndErrors(t *testing.T) {
	parser := NewParser()

	t.Run("CustomTypeWithoutCompatibility", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		_, err := parser.buildTypeDescriptor(uint64Type, uint64Type, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for custom type without compatibility")
		}
	})

	t.Run("CustomTypeWithDynamicMethodsOnly", func(t *testing.T) {
		uint32Type := types.Typ[types.Uint32]
		parser.CompatFlags[uint32Type.String()] = ssztypes.SszCompatFlagDynamicMarshaler | ssztypes.SszCompatFlagDynamicUnmarshaler |
			ssztypes.SszCompatFlagDynamicSizer | ssztypes.SszCompatFlagDynamicHashRoot
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		if _, err := parser.buildTypeDescriptor(uint32Type, uint32Type, typeHint, nil, nil); err != nil {
			t.Fatalf("a custom type served by its dynssz methods must be accepted: %v", err)
		}
	})

	t.Run("CustomTypeServingSomeOperations", func(t *testing.T) {
		uint16Type := types.Typ[types.Uint16]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		for _, flags := range []ssztypes.SszCompatFlag{ssztypes.SszCompatFlagFastsszSurface, ssztypes.SszCompatFlagDynamicHashRoot} {
			p := NewParser()
			p.CompatFlags[uint16Type.String()] = flags
			desc, err := p.buildTypeDescriptor(uint16Type, uint16Type, typeHint, []ssztypes.SszSizeHint{{Size: 2}}, nil)
			if err != nil {
				t.Fatalf("custom type with flags %b: %v", flags, err)
			}
			if desc.SszCompatFlags&ssztypes.SszCompatFlagDelegateMethods != flags {
				t.Fatalf("custom type with flags %b: descriptor flags = %b", flags, desc.SszCompatFlags)
			}
		}
	})

	t.Run("CustomTypeUnderView", func(t *testing.T) {
		dataType := types.NewNamed(types.NewTypeName(token.NoPos, nil, "viewData", nil), types.Typ[types.Uint16], nil)
		schemaType := types.NewNamed(types.NewTypeName(token.NoPos, nil, "viewSchema", nil), types.Typ[types.Uint16], nil)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 2}}

		p := NewParser()
		p.CompatFlags[dataType.String()+"|"+schemaType.String()] = ssztypes.SszCompatFlagDelegateMethods
		_, err := p.buildTypeDescriptor(dataType, schemaType, typeHint, sizeHint, nil)
		if err == nil || !strings.Contains(err.Error(), "has no view marshaler, unmarshaler, sizer or hasher to serve view") {
			t.Fatalf("custom type without view methods under a view: err = %v, want the missing view methods named", err)
		}

		p = NewParser()
		p.CompatFlags[dataType.String()+"|"+schemaType.String()] = ssztypes.SszCompatFlagDynamicViewHashRoot
		if _, err := p.buildTypeDescriptor(dataType, schemaType, typeHint, sizeHint, nil); err != nil {
			t.Fatalf("custom type with a view hasher under a view: %v", err)
		}
	})

	t.Run("CustomTypeExpressionWidthUnderView", func(t *testing.T) {
		dataType := types.NewNamed(types.NewTypeName(token.NoPos, nil, "viewData", nil), types.Typ[types.Uint16], nil)
		schemaType := types.NewNamed(types.NewTypeName(token.NoPos, nil, "viewSchema", nil), types.Typ[types.Uint16], nil)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 2, Expr: "CUSTOM_WIDTH"}}

		// The spec-aware sizer does not stand in for the view sizer.
		p := NewParser()
		p.CompatFlags[dataType.String()+"|"+schemaType.String()] = ssztypes.SszCompatFlagDynamicViewHashRoot | ssztypes.SszCompatFlagDynamicSizer
		_, err := p.buildTypeDescriptor(dataType, schemaType, typeHint, sizeHint, nil)
		if err == nil || !strings.Contains(err.Error(), "but has no view sizer") {
			t.Fatalf("expression width without a view sizer under a view: err = %v, want the missing view sizer named", err)
		}

		p = NewParser()
		p.CompatFlags[dataType.String()+"|"+schemaType.String()] = ssztypes.SszCompatFlagDynamicViewSizer
		desc, err := p.buildTypeDescriptor(dataType, schemaType, typeHint, sizeHint, nil)
		if err != nil {
			t.Fatalf("expression width with a view sizer under a view: %v", err)
		}
		if desc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagIsDynamic) != ssztypes.SszTypeFlagHasSizeExpr {
			t.Fatalf("expression width with a view sizer under a view: flags = %b, want a static type with a size expression", desc.SszTypeFlags)
		}
	})

	t.Run("CustomTypeStaticWithoutSizer", func(t *testing.T) {
		uint16Type := types.Typ[types.Uint16]
		p := NewParser()
		p.CompatFlags[uint16Type.String()] = ssztypes.SszCompatFlagDynamicHashRoot
		p.AnnotationResolver = func(types.Type) string { return `ssz-type:"custom" ssz-static:"true"` }
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		_, err := p.buildTypeDescriptor(uint16Type, uint16Type, typeHint, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "has no sizer to read its width from") {
			t.Fatalf("static custom type without a sizer: err = %v, want the missing sizer named", err)
		}
	})

	t.Run("CustomTypeWithSizeHint", func(t *testing.T) {
		// Mock a type with FastSSZ compatibility for testing
		uint64Type := types.Typ[types.Uint64]
		parser.CompatFlags[uint64Type.String()] = ssztypes.SszCompatFlagFastsszSurface | ssztypes.SszCompatFlagFastsszHashRoot

		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 64}}
		desc, err := parser.buildTypeDescriptor(uint64Type, uint64Type, typeHint, sizeHint, nil)
		if err != nil {
			t.Fatalf("Failed to build custom type descriptor: %v", err)
		}
		if desc.Size != 64 {
			t.Errorf("Expected size 64, got %d", desc.Size)
		}
	})

	t.Run("CustomTypeWithoutSize", func(t *testing.T) {
		// A type generated in this run frames as its own descriptor does: a
		// uint64 is a static 8-byte value.
		uint64Type := types.Typ[types.Uint64]
		parser.CompatFlags[uint64Type.String()] = ssztypes.SszCompatFlagFastsszSurface | ssztypes.SszCompatFlagFastsszHashRoot

		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		desc, err := parser.buildTypeDescriptor(uint64Type, uint64Type, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build custom type descriptor: %v", err)
		}
		if desc.Size != 8 || desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			t.Errorf("Expected a static 8-byte value, got size %d flags %b", desc.Size, desc.SszTypeFlags)
		}
	})
}

func TestSpecialNamedTypes(t *testing.T) {
	parser := NewParser()

	t.Run("TimeType", func(t *testing.T) {
		// Create time.Time named type
		timePkg := types.NewPackage("time", "time")
		timeObj := types.NewTypeName(token.NoPos, timePkg, "Time", nil)
		timeType := types.NewNamed(timeObj, types.NewStruct(nil, nil), nil)

		desc, err := parser.buildTypeDescriptor(timeType, timeType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build time.Time descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszUint64Type {
			t.Errorf("Expected SszUint64Type for time.Time, got %v", desc.SszType)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime == 0 {
			t.Error("Expected time flag to be set")
		}
	})

	t.Run("WellKnownTypes", func(t *testing.T) {
		// Test detection without importing external packages
		testCases := []struct {
			pkgPath  string
			typeName string
			expected ssztypes.SszType
		}{
			{"github.com/pk910/dynamic-ssz", "CompatibleUnion", ssztypes.SszCompatibleUnionType},
			{"github.com/pk910/dynamic-ssz", "TypeWrapper", ssztypes.SszTypeWrapperType},
		}

		for _, tc := range testCases {
			t.Run(tc.typeName, func(t *testing.T) {
				pkg := types.NewPackage(tc.pkgPath, tc.pkgPath)
				obj := types.NewTypeName(token.NoPos, pkg, tc.typeName, nil)
				namedType := types.NewNamed(obj, types.NewStruct(nil, nil), nil)

				desc, err := parser.buildTypeDescriptor(namedType, namedType, nil, nil, nil)
				// These will fail because they need special handling, but we're testing detection
				_ = desc
				_ = err
			})
		}
	})
}

func TestComplexStructures(t *testing.T) {
	parser := NewParser()

	t.Run("NestedStructs", func(t *testing.T) {
		// Create inner struct
		innerField := types.NewVar(token.NoPos, nil, "InnerField", types.Typ[types.Uint32])
		innerStruct := types.NewStruct([]*types.Var{innerField}, []string{""})

		// Create outer struct with inner struct field
		field1 := types.NewVar(token.NoPos, nil, "Field1", types.Typ[types.Uint64])
		field2 := types.NewVar(token.NoPos, nil, "Inner", innerStruct)
		outerStruct := types.NewStruct([]*types.Var{field1, field2}, []string{"", ""})

		desc, err := parser.buildTypeDescriptor(outerStruct, outerStruct, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build nested struct descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszContainerType {
			t.Errorf("Expected SszContainerType, got %v", desc.SszType)
		}
		if len(desc.ContainerDesc.Fields) != 2 {
			t.Errorf("Expected 2 fields, got %d", len(desc.ContainerDesc.Fields))
		}
	})

	t.Run("ArrayOfStructs", func(t *testing.T) {
		// Create struct type
		field := types.NewVar(token.NoPos, nil, "Field", types.Typ[types.Uint64])
		structType := types.NewStruct([]*types.Var{field}, []string{""})

		// Create array of structs
		arrayType := types.NewArray(structType, 5)

		desc, err := parser.buildTypeDescriptor(arrayType, arrayType, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build array of structs descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszVectorType {
			t.Errorf("Expected SszVectorType, got %v", desc.SszType)
		}
		if desc.Len != 5 {
			t.Errorf("Expected len 5, got %d", desc.Len)
		}
	})
}

func TestCacheNotUsedWithHints(t *testing.T) {
	parser := NewParser()

	t.Run("CacheNotUsedWithHints", func(t *testing.T) {
		uint64Type := types.Typ[types.Uint64]

		// First call without hints (should be cached)
		desc1, err := parser.buildTypeDescriptor(uint64Type, uint64Type, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build first descriptor: %v", err)
		}

		// Second call with hints (should not use cache)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint64Type}}
		desc2, err := parser.buildTypeDescriptor(uint64Type, uint64Type, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build second descriptor: %v", err)
		}

		// Third call without hints again (should use cache and be same as first)
		desc3, err := parser.buildTypeDescriptor(uint64Type, uint64Type, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build third descriptor: %v", err)
		}

		// desc1 and desc3 should be same (cached), desc2 should be different
		if desc1 != desc3 {
			t.Error("Expected desc1 and desc3 to be same (cached)")
		}
		// desc2 might be different object but we can't easily test that without changing internals
		_ = desc2 // Avoid unused variable error
	})
}

func TestBuildCompatibleUnionDescriptor(t *testing.T) {
	parser := NewParser()

	t.Run("UnionWithValidDescriptor", func(t *testing.T) {
		// Create a descriptor struct with multiple variant fields
		variant0 := types.NewVar(token.NoPos, nil, "Variant0", types.Typ[types.Uint64])
		variant1 := types.NewVar(token.NoPos, nil, "Variant1", types.Typ[types.Uint32])
		descriptorStruct := types.NewStruct([]*types.Var{variant0, variant1}, []string{"", ""})

		// Create the CompatibleUnion generic type
		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParam := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		unionObj := types.NewTypeName(token.NoPos, pkg, "CompatibleUnion", nil)

		// Create the base struct for CompatibleUnion
		variantField := types.NewVar(token.NoPos, nil, "Variant", types.Typ[types.Uint8])
		dataField := types.NewVar(token.NoPos, nil, "Data", types.NewInterfaceType(nil, nil))
		unionStruct := types.NewStruct([]*types.Var{variantField, dataField}, []string{"", ""})

		unionType := types.NewNamed(unionObj, unionStruct, nil)
		unionType.SetTypeParams([]*types.TypeParam{typeParam})

		// Instantiate with the descriptor struct
		instantiated, err := types.Instantiate(nil, unionType, []types.Type{descriptorStruct}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate CompatibleUnion: %v", err)
		}

		namedInstantiated, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}

		// Create descriptor and call buildCompatibleUnionDescriptor
		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszCompatibleUnionType,
		}
		err = parser.buildCompatibleUnionDescriptor(desc, namedInstantiated, namedInstantiated)
		if err != nil {
			t.Fatalf("Failed to build CompatibleUnion descriptor: %v", err)
		}

		if len(desc.UnionVariants) != 2 {
			t.Errorf("Expected 2 union variants, got %d", len(desc.UnionVariants))
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Error("Expected dynamic flag to be set")
		}
		if desc.Size != 0 {
			t.Errorf("Expected size 0, got %d", desc.Size)
		}
	})

	t.Run("UnionWithEmptyDescriptor", func(t *testing.T) {
		// Create empty descriptor struct
		descriptorStruct := types.NewStruct(nil, nil)

		// Create the CompatibleUnion generic type
		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParam := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		unionObj := types.NewTypeName(token.NoPos, pkg, "CompatibleUnion", nil)

		variantField := types.NewVar(token.NoPos, nil, "Variant", types.Typ[types.Uint8])
		dataField := types.NewVar(token.NoPos, nil, "Data", types.NewInterfaceType(nil, nil))
		unionStruct := types.NewStruct([]*types.Var{variantField, dataField}, []string{"", ""})

		unionType := types.NewNamed(unionObj, unionStruct, nil)
		unionType.SetTypeParams([]*types.TypeParam{typeParam})

		instantiated, err := types.Instantiate(nil, unionType, []types.Type{descriptorStruct}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate CompatibleUnion: %v", err)
		}

		namedInst, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszCompatibleUnionType,
		}
		err = parser.buildCompatibleUnionDescriptor(desc, namedInst, namedInst)
		if err == nil {
			t.Error("Expected error for empty descriptor struct")
		}
		if !strings.Contains(err.Error(), "no fields") {
			t.Errorf("Expected 'no fields' error, got: %v", err)
		}
	})

	t.Run("UnionWithNonStructDescriptor", func(t *testing.T) {
		// Create union with non-struct type argument
		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParam := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		unionObj := types.NewTypeName(token.NoPos, pkg, "CompatibleUnion", nil)

		variantField := types.NewVar(token.NoPos, nil, "Variant", types.Typ[types.Uint8])
		dataField := types.NewVar(token.NoPos, nil, "Data", types.NewInterfaceType(nil, nil))
		unionStruct := types.NewStruct([]*types.Var{variantField, dataField}, []string{"", ""})

		unionType := types.NewNamed(unionObj, unionStruct, nil)
		unionType.SetTypeParams([]*types.TypeParam{typeParam})

		// Instantiate with uint64 instead of struct
		instantiated, err := types.Instantiate(nil, unionType, []types.Type{types.Typ[types.Uint64]}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate CompatibleUnion: %v", err)
		}

		namedNonStruct, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszCompatibleUnionType,
		}
		err = parser.buildCompatibleUnionDescriptor(desc, namedNonStruct, namedNonStruct)
		if err == nil {
			t.Error("Expected error for non-struct descriptor")
		}
		if !strings.Contains(err.Error(), "must be a struct") {
			t.Errorf("Expected 'must be a struct' error, got: %v", err)
		}
	})

	t.Run("UnionWithNoTypeArgs", func(t *testing.T) {
		// Create union without type args
		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		unionObj := types.NewTypeName(token.NoPos, pkg, "CompatibleUnion", nil)

		variantField := types.NewVar(token.NoPos, nil, "Variant", types.Typ[types.Uint8])
		dataField := types.NewVar(token.NoPos, nil, "Data", types.NewInterfaceType(nil, nil))
		unionStruct := types.NewStruct([]*types.Var{variantField, dataField}, []string{"", ""})

		unionType := types.NewNamed(unionObj, unionStruct, nil)

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszCompatibleUnionType,
		}
		err := parser.buildCompatibleUnionDescriptor(desc, unionType, unionType)
		if err == nil {
			t.Error("Expected error for no type args")
		}
		if !strings.Contains(err.Error(), "exactly 1 type argument") {
			t.Errorf("Expected 'exactly 1 type argument' error, got: %v", err)
		}
	})

	t.Run("UnionWithTaggedVariants", func(t *testing.T) {
		// Create descriptor with SSZ-tagged fields
		variant0 := types.NewVar(token.NoPos, nil, "ByteList", types.NewSlice(types.Typ[types.Uint8]))
		descriptorStruct := types.NewStruct([]*types.Var{variant0}, []string{`ssz-max:"1024"`})

		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParam := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		unionObj := types.NewTypeName(token.NoPos, pkg, "CompatibleUnion", nil)

		variantField := types.NewVar(token.NoPos, nil, "Variant", types.Typ[types.Uint8])
		dataField := types.NewVar(token.NoPos, nil, "Data", types.NewInterfaceType(nil, nil))
		unionStruct := types.NewStruct([]*types.Var{variantField, dataField}, []string{"", ""})

		unionType := types.NewNamed(unionObj, unionStruct, nil)
		unionType.SetTypeParams([]*types.TypeParam{typeParam})

		instantiated, err := types.Instantiate(nil, unionType, []types.Type{descriptorStruct}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate CompatibleUnion: %v", err)
		}

		namedInst, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszCompatibleUnionType,
		}
		err = parser.buildCompatibleUnionDescriptor(desc, namedInst, namedInst)
		if err != nil {
			t.Fatalf("Failed to build CompatibleUnion descriptor: %v", err)
		}

		if len(desc.UnionVariants) != 1 {
			t.Errorf("Expected 1 union variant, got %d", len(desc.UnionVariants))
		}
		// Variant should be a list type
		if desc.UnionVariants[1].SszType != ssztypes.SszListType {
			t.Errorf("Expected SszListType for variant 1, got %v", desc.UnionVariants[1].SszType)
		}
	})
}

func TestBuildUnionDescriptor(t *testing.T) {
	parser := NewParser()

	pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")

	// The dynssz.None marker as a go/types named empty struct.
	noneObj := types.NewTypeName(token.NoPos, pkg, "None", nil)
	noneType := types.NewNamed(noneObj, types.NewStruct(nil, nil), nil)

	// instantiateUnion builds dynssz.Union[descriptorStruct] as a go/types value.
	instantiateUnion := func(t *testing.T, descriptorType types.Type) *types.Named {
		t.Helper()
		typeParam := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		unionObj := types.NewTypeName(token.NoPos, pkg, "Union", nil)
		variantField := types.NewVar(token.NoPos, nil, "Variant", types.Typ[types.Uint8])
		dataField := types.NewVar(token.NoPos, nil, "Data", types.NewInterfaceType(nil, nil))
		unionStruct := types.NewStruct([]*types.Var{variantField, dataField}, []string{"", ""})
		unionType := types.NewNamed(unionObj, unionStruct, nil)
		unionType.SetTypeParams([]*types.TypeParam{typeParam})
		instantiated, err := types.Instantiate(nil, unionType, []types.Type{descriptorType}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate Union: %v", err)
		}
		namedInst, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}
		return namedInst
	}

	buildDesc := func(t *testing.T, fields []*types.Var, tags []string) (*ssztypes.TypeDescriptor, error) {
		t.Helper()
		namedInst := instantiateUnion(t, types.NewStruct(fields, tags))
		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszUnionType,
		}
		return desc, parser.buildUnionDescriptor(desc, namedInst, namedInst)
	}

	t.Run("NoneFirstDeclaresEmptyOption", func(t *testing.T) {
		desc, err := buildDesc(t, []*types.Var{
			types.NewVar(token.NoPos, nil, "N", noneType),
			types.NewVar(token.NoPos, nil, "F1", types.Typ[types.Uint32]),
			types.NewVar(token.NoPos, nil, "F2", types.Typ[types.Uint64]),
		}, []string{"", "", ""})
		if err != nil {
			t.Fatalf("Failed to build Union descriptor: %v", err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant == 0 {
			t.Error("Expected HasNoneVariant flag to be set")
		}
		if len(desc.UnionVariants) != 2 {
			t.Errorf("Expected 2 union variants, got %d", len(desc.UnionVariants))
		}
		if _, ok := desc.UnionVariants[0]; ok {
			t.Error("The None selector must not carry a variant descriptor")
		}
		if desc.UnionVariants[1].SszType != ssztypes.SszUint32Type {
			t.Errorf("Expected SszUint32Type for variant 1, got %v", desc.UnionVariants[1].SszType)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Error("Expected dynamic flag to be set")
		}
	})

	t.Run("PositionalSelectorsWithoutNone", func(t *testing.T) {
		desc, err := buildDesc(t, []*types.Var{
			types.NewVar(token.NoPos, nil, "F1", types.Typ[types.Uint32]),
			types.NewVar(token.NoPos, nil, "F2", types.Typ[types.Uint64]),
		}, []string{"", ""})
		if err != nil {
			t.Fatalf("Failed to build Union descriptor: %v", err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
			t.Error("HasNoneVariant must not be set without a None marker")
		}
		if len(desc.UnionVariants) != 2 {
			t.Errorf("Expected 2 union variants, got %d", len(desc.UnionVariants))
		}
		if desc.UnionVariants[0].SszType != ssztypes.SszUint32Type {
			t.Errorf("Expected SszUint32Type for variant 0, got %v", desc.UnionVariants[0].SszType)
		}
	})

	t.Run("NoneNotFirstRejected", func(t *testing.T) {
		_, err := buildDesc(t, []*types.Var{
			types.NewVar(token.NoPos, nil, "F1", types.Typ[types.Uint32]),
			types.NewVar(token.NoPos, nil, "N", noneType),
		}, []string{"", ""})
		if err == nil || !strings.Contains(err.Error(), "None") {
			t.Errorf("Expected None placement error, got: %v", err)
		}
	})

	t.Run("LoneNoneRejected", func(t *testing.T) {
		_, err := buildDesc(t, []*types.Var{
			types.NewVar(token.NoPos, nil, "N", noneType),
		}, []string{""})
		if err == nil || !strings.Contains(err.Error(), "None") {
			t.Errorf("Expected lone-None error, got: %v", err)
		}
	})

	t.Run("SszIndexTagRejected", func(t *testing.T) {
		_, err := buildDesc(t, []*types.Var{
			types.NewVar(token.NoPos, nil, "F1", types.Typ[types.Uint32]),
		}, []string{`ssz-index:"1"`})
		if err == nil || !strings.Contains(err.Error(), "ssz-index") {
			t.Errorf("Expected ssz-index rejection, got: %v", err)
		}
	})

	t.Run("EmptyDescriptorRejected", func(t *testing.T) {
		_, err := buildDesc(t, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "no fields") {
			t.Errorf("Expected 'no fields' error, got: %v", err)
		}
	})
}

func TestBuildTypeWrapperDescriptor(t *testing.T) {
	parser := NewParser()

	t.Run("WrapperWithValidDescriptor", func(t *testing.T) {
		// Create descriptor struct with one field matching wrapped type
		wrappedField := types.NewVar(token.NoPos, nil, "Value", types.NewSlice(types.Typ[types.Uint8]))
		descriptorStruct := types.NewStruct([]*types.Var{wrappedField}, []string{`ssz-max:"256"`})

		// Create TypeWrapper generic type
		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParamD := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "D", nil), types.NewInterfaceType(nil, nil))
		typeParamT := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		wrapperObj := types.NewTypeName(token.NoPos, pkg, "TypeWrapper", nil)

		dataField := types.NewVar(token.NoPos, nil, "Data", typeParamT)
		wrapperStruct := types.NewStruct([]*types.Var{dataField}, []string{""})

		wrapperType := types.NewNamed(wrapperObj, wrapperStruct, nil)
		wrapperType.SetTypeParams([]*types.TypeParam{typeParamD, typeParamT})

		// Instantiate with descriptor and wrapped type
		wrappedType := types.NewSlice(types.Typ[types.Uint8])
		instantiated, err := types.Instantiate(nil, wrapperType, []types.Type{descriptorStruct, wrappedType}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate TypeWrapper: %v", err)
		}

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszTypeWrapperType,
		}
		namedInst, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}
		err = parser.buildTypeWrapperDescriptor(desc, namedInst, namedInst, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build TypeWrapper descriptor: %v", err)
		}

		if desc.ElemDesc == nil {
			t.Error("Expected ElemDesc to be set")
		}
		if desc.ElemDesc.SszType != ssztypes.SszListType {
			t.Errorf("Expected SszListType for wrapped type, got %v", desc.ElemDesc.SszType)
		}
	})

	t.Run("WrapperWithNonStructDescriptor", func(t *testing.T) {
		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParamD := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "D", nil), types.NewInterfaceType(nil, nil))
		typeParamT := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		wrapperObj := types.NewTypeName(token.NoPos, pkg, "TypeWrapper", nil)

		dataField := types.NewVar(token.NoPos, nil, "Data", typeParamT)
		wrapperStruct := types.NewStruct([]*types.Var{dataField}, []string{""})

		wrapperType := types.NewNamed(wrapperObj, wrapperStruct, nil)
		wrapperType.SetTypeParams([]*types.TypeParam{typeParamD, typeParamT})

		// Instantiate with non-struct descriptor
		wrappedType := types.Typ[types.Uint64]
		instantiated, err := types.Instantiate(nil, wrapperType, []types.Type{types.Typ[types.Uint64], wrappedType}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate TypeWrapper: %v", err)
		}

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszTypeWrapperType,
		}
		namedInst, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}
		err = parser.buildTypeWrapperDescriptor(desc, namedInst, namedInst, nil, nil, nil)
		if err == nil {
			t.Error("Expected error for non-struct descriptor")
		}
		if !strings.Contains(err.Error(), "must be a struct") {
			t.Errorf("Expected 'must be a struct' error, got: %v", err)
		}
	})

	t.Run("WrapperWithWrongFieldCount", func(t *testing.T) {
		// Create descriptor with 2 fields (should have exactly 1)
		field1 := types.NewVar(token.NoPos, nil, "Field1", types.Typ[types.Uint64])
		field2 := types.NewVar(token.NoPos, nil, "Field2", types.Typ[types.Uint64])
		descriptorStruct := types.NewStruct([]*types.Var{field1, field2}, []string{"", ""})

		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParamD := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "D", nil), types.NewInterfaceType(nil, nil))
		typeParamT := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		wrapperObj := types.NewTypeName(token.NoPos, pkg, "TypeWrapper", nil)

		dataField := types.NewVar(token.NoPos, nil, "Data", typeParamT)
		wrapperStruct := types.NewStruct([]*types.Var{dataField}, []string{""})

		wrapperType := types.NewNamed(wrapperObj, wrapperStruct, nil)
		wrapperType.SetTypeParams([]*types.TypeParam{typeParamD, typeParamT})

		wrappedType := types.Typ[types.Uint64]
		instantiated, err := types.Instantiate(nil, wrapperType, []types.Type{descriptorStruct, wrappedType}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate TypeWrapper: %v", err)
		}

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszTypeWrapperType,
		}
		namedInst, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}
		err = parser.buildTypeWrapperDescriptor(desc, namedInst, namedInst, nil, nil, nil)
		if err == nil {
			t.Error("Expected error for wrong field count")
		}
		if !strings.Contains(err.Error(), "exactly 1 SSZ field") {
			t.Errorf("Expected 'exactly 1 SSZ field' error, got: %v", err)
		}
	})

	t.Run("WrapperWithMismatchedTypes", func(t *testing.T) {
		// Create descriptor with field type different from wrapped type
		wrappedField := types.NewVar(token.NoPos, nil, "Value", types.Typ[types.Uint32])
		descriptorStruct := types.NewStruct([]*types.Var{wrappedField}, []string{""})

		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParamD := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "D", nil), types.NewInterfaceType(nil, nil))
		typeParamT := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		wrapperObj := types.NewTypeName(token.NoPos, pkg, "TypeWrapper", nil)

		dataField := types.NewVar(token.NoPos, nil, "Data", typeParamT)
		wrapperStruct := types.NewStruct([]*types.Var{dataField}, []string{""})

		wrapperType := types.NewNamed(wrapperObj, wrapperStruct, nil)
		wrapperType.SetTypeParams([]*types.TypeParam{typeParamD, typeParamT})

		// Instantiate with different wrapped type (uint64 vs uint32 in descriptor)
		wrappedType := types.Typ[types.Uint64]
		instantiated, err := types.Instantiate(nil, wrapperType, []types.Type{descriptorStruct, wrappedType}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate TypeWrapper: %v", err)
		}

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszTypeWrapperType,
		}
		namedInst, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}
		err = parser.buildTypeWrapperDescriptor(desc, namedInst, namedInst, nil, nil, nil)
		if err == nil {
			t.Error("Expected error for mismatched types")
		}
		if !strings.Contains(err.Error(), "does not match") {
			t.Errorf("Expected 'does not match' error, got: %v", err)
		}
	})

	t.Run("WrapperWithStaticType", func(t *testing.T) {
		// Create descriptor with static uint64 type
		wrappedField := types.NewVar(token.NoPos, nil, "Value", types.Typ[types.Uint64])
		descriptorStruct := types.NewStruct([]*types.Var{wrappedField}, []string{""})

		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParamD := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "D", nil), types.NewInterfaceType(nil, nil))
		typeParamT := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		wrapperObj := types.NewTypeName(token.NoPos, pkg, "TypeWrapper", nil)

		dataField := types.NewVar(token.NoPos, nil, "Data", typeParamT)
		wrapperStruct := types.NewStruct([]*types.Var{dataField}, []string{""})

		wrapperType := types.NewNamed(wrapperObj, wrapperStruct, nil)
		wrapperType.SetTypeParams([]*types.TypeParam{typeParamD, typeParamT})

		wrappedType := types.Typ[types.Uint64]
		instantiated, err := types.Instantiate(nil, wrapperType, []types.Type{descriptorStruct, wrappedType}, false)
		if err != nil {
			t.Fatalf("Failed to instantiate TypeWrapper: %v", err)
		}

		desc := &ssztypes.TypeDescriptor{
			SszType: ssztypes.SszTypeWrapperType,
		}
		namedInst, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("Expected *types.Named, got %T", instantiated)
		}
		err = parser.buildTypeWrapperDescriptor(desc, namedInst, namedInst, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build TypeWrapper descriptor: %v", err)
		}

		if desc.Size != 8 {
			t.Errorf("Expected size 8, got %d", desc.Size)
		}
		if desc.ElemDesc.SszType != ssztypes.SszUint64Type {
			t.Errorf("Expected SszUint64Type for wrapped type, got %v", desc.ElemDesc.SszType)
		}
	})
}

func TestParseFieldTagsEdgeCases(t *testing.T) {
	parser := NewParser()

	t.Run("SszBitsizeTags", func(t *testing.T) {
		tags := `ssz-bitsize:"256"`
		_, sizeHints, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse ssz-bitsize tags: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Errorf("Expected 1 size hint, got %d", len(sizeHints))
		}
		if sizeHints[0].Size != 256 {
			t.Errorf("Expected size 256, got %d", sizeHints[0].Size)
		}
		if !sizeHints[0].Bits {
			t.Error("Expected Bits flag to be set")
		}
	})

	t.Run("SszBitsizeWithMultipleParts", func(t *testing.T) {
		tags := `ssz-bitsize:"128,256"`
		_, sizeHints, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse ssz-bitsize tags: %v", err)
		}
		if len(sizeHints) != 2 {
			t.Errorf("Expected 2 size hints, got %d", len(sizeHints))
		}
		if sizeHints[0].Size != 128 || !sizeHints[0].Bits {
			t.Errorf("Expected first hint to be 128 bits")
		}
		if sizeHints[1].Size != 256 || !sizeHints[1].Bits {
			t.Errorf("Expected second hint to be 256 bits")
		}
	})

	t.Run("SszSizeAndBitsizeCombined", func(t *testing.T) {
		// ssz-bitsize takes precedence when both are present for same index
		tags := `ssz-size:"32" ssz-bitsize:"256"`
		_, sizeHints, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse combined tags: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Errorf("Expected 1 size hint, got %d", len(sizeHints))
		}
		// ssz-bitsize should take precedence
		if sizeHints[0].Size != 256 || !sizeHints[0].Bits {
			t.Errorf("Expected 256 bits (from ssz-bitsize), got size=%d, bits=%v", sizeHints[0].Size, sizeHints[0].Bits)
		}
	})

	t.Run("DynSszBitsizeTags", func(t *testing.T) {
		tags := `dynssz-bitsize:"512"`
		_, sizeHints, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse dynssz-bitsize tags: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Errorf("Expected 1 size hint, got %d", len(sizeHints))
		}
		if sizeHints[0].Size != 512 {
			t.Errorf("Expected size 512, got %d", sizeHints[0].Size)
		}
		if !sizeHints[0].Bits {
			t.Error("Expected Bits flag to be set")
		}
	})

	t.Run("DynSszMaxTags", func(t *testing.T) {
		tags := `dynssz-max:"2048"`
		_, _, maxSizeHints, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse dynssz-max tags: %v", err)
		}
		if len(maxSizeHints) != 1 {
			t.Errorf("Expected 1 max size hint, got %d", len(maxSizeHints))
		}
		if maxSizeHints[0].Size != 2048 {
			t.Errorf("Expected max size 2048, got %d", maxSizeHints[0].Size)
		}
	})

	t.Run("DynSszMaxWithNoValue", func(t *testing.T) {
		tags := `dynssz-max:"?"`
		_, _, maxSizeHints, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse dynssz-max tags: %v", err)
		}
		if len(maxSizeHints) != 1 {
			t.Errorf("Expected 1 max size hint, got %d", len(maxSizeHints))
		}
		if !maxSizeHints[0].NoValue {
			t.Error("Expected NoValue flag to be set")
		}
	})

	t.Run("DynSszMaxWithExpr", func(t *testing.T) {
		tags := `ssz-max:"1024" dynssz-max:"MAX_VALIDATORS"`
		_, _, maxSizeHints, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse dynssz-max expr tags: %v", err)
		}
		if len(maxSizeHints) != 1 {
			t.Errorf("Expected 1 max size hint, got %d", len(maxSizeHints))
		}
		if maxSizeHints[0].Expr != "MAX_VALIDATORS" {
			t.Errorf("Expected expression 'MAX_VALIDATORS', got %s", maxSizeHints[0].Expr)
		}
	})

	t.Run("DynSszSizeWithDynamicMarker", func(t *testing.T) {
		tags := `dynssz-size:"?"`
		_, sizeHints, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse dynssz-size dynamic tags: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Errorf("Expected 1 size hint, got %d", len(sizeHints))
		}
		if !sizeHints[0].Dynamic {
			t.Error("Expected Dynamic flag to be set")
		}
	})

	t.Run("InvalidSszBitsizeTag", func(t *testing.T) {
		tags := `ssz-bitsize:"invalid"`
		_, _, _, err := parser.parseFieldTags(tags)
		if err == nil {
			t.Error("Expected error for invalid ssz-bitsize tag")
		}
	})

	t.Run("DynSszSizeLiteralRepeatsStatic", func(t *testing.T) {
		// A literal that differs from the static length is refused; one that
		// repeats it is the plain static hint.
		if _, _, _, err := parser.parseFieldTags(`ssz-size:"32" dynssz-size:"64"`); err == nil {
			t.Fatal("expected a differing dynssz-size literal to be refused")
		}
		_, sizeHints, _, err := parser.parseFieldTags(`ssz-size:"32" dynssz-size:"32"`)
		if err != nil {
			t.Fatalf("Failed to parse combined size tags: %v", err)
		}
		if len(sizeHints) != 1 || sizeHints[0].Size != 32 || sizeHints[0].Custom || sizeHints[0].Expr != "" {
			t.Errorf("Expected one static hint of size 32, got %+v", sizeHints)
		}
	})

	t.Run("DynSszMaxLiteralRepeatsStatic", func(t *testing.T) {
		if _, _, _, err := parser.parseFieldTags(`ssz-max:"1024" dynssz-max:"2048"`); err == nil {
			t.Fatal("expected a differing dynssz-max literal to be refused")
		}
		_, _, maxSizeHints, err := parser.parseFieldTags(`ssz-max:"1024" dynssz-max:"1024"`)
		if err != nil {
			t.Fatalf("Failed to parse combined max size tags: %v", err)
		}
		if len(maxSizeHints) != 1 || maxSizeHints[0].Size != 1024 || maxSizeHints[0].Custom || maxSizeHints[0].Expr != "" {
			t.Errorf("Expected one static hint of max 1024, got %+v", maxSizeHints)
		}
	})

	t.Run("DynSszBitsizeWithExpression", func(t *testing.T) {
		tags := `ssz-bitsize:"256" dynssz-bitsize:"SOME_EXPR"`
		_, sizeHints, _, err := parser.parseFieldTags(tags)
		if err != nil {
			t.Fatalf("Failed to parse dynssz-bitsize expr tags: %v", err)
		}
		if len(sizeHints) != 1 {
			t.Errorf("Expected 1 size hint, got %d", len(sizeHints))
		}
		if sizeHints[0].Expr != "SOME_EXPR" {
			t.Errorf("Expected expression 'SOME_EXPR', got %s", sizeHints[0].Expr)
		}
		if !sizeHints[0].Bits {
			t.Error("Expected Bits flag to be set for bitsize expression")
		}
	})
}

func TestBuildVectorDescriptorEdgeCases(t *testing.T) {
	parser := NewParser()

	t.Run("BitvectorWithBitsizeHint", func(t *testing.T) {
		// Test bitvector with bitsize hint (bits are converted to bytes)
		arr := types.NewArray(types.Typ[types.Uint8], 32)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBitvectorType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 128, Bits: true}} // 128 bits = 16 bytes
		desc, err := parser.buildTypeDescriptor(arr, arr, typeHint, sizeHint, nil)
		if err != nil {
			t.Fatalf("Failed to build bitvector descriptor: %v", err)
		}
		if desc.Len != 16 { // 128 bits = 16 bytes
			t.Errorf("Expected len 16 (128 bits), got %d", desc.Len)
		}
	})

	t.Run("BitvectorSliceWithBitsizeHint", func(t *testing.T) {
		// Test bitvector slice with bitsize hint
		slice := types.NewSlice(types.Typ[types.Uint8])
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBitvectorType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 256, Bits: true}} // 256 bits = 32 bytes
		desc, err := parser.buildTypeDescriptor(slice, slice, typeHint, sizeHint, nil)
		if err != nil {
			t.Fatalf("Failed to build bitvector descriptor: %v", err)
		}
		if desc.Len != 32 { // 256 bits = 32 bytes
			t.Errorf("Expected len 32 (256 bits), got %d", desc.Len)
		}
	})

	t.Run("BitvectorStringRejected", func(t *testing.T) {
		// A bitvector is stored in bytes, never in a string.
		stringType := types.Typ[types.String]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBitvectorType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 160, Bits: true}}
		_, err := parser.buildTypeDescriptor(stringType, stringType, typeHint, sizeHint, nil)
		if err == nil || !strings.Contains(err.Error(), "got string") {
			t.Fatalf("err = %v, want the string bitvector rejection", err)
		}
	})

	t.Run("UnsupportedVectorType", func(t *testing.T) {
		// Test unsupported type for vector (map)
		mapType := types.NewMap(types.Typ[types.String], types.Typ[types.Int])
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszVectorType}}
		sizeHint := []ssztypes.SszSizeHint{{Size: 10}}
		_, err := parser.buildTypeDescriptor(mapType, mapType, typeHint, sizeHint, nil)
		if err == nil {
			t.Error("Expected error for unsupported vector type")
		}
	})

	t.Run("VectorWithChildHints", func(t *testing.T) {
		// Test vector of vectors with child hints. The inner dimension is sized,
		// so it carries no limit: a fixed length has no capacity to bound, and
		// declaring both is rejected (see VectorWithMaxOnFixedDimension).
		innerSlice := types.NewSlice(types.Typ[types.Uint8])
		outerArr := types.NewArray(innerSlice, 10)
		typeHints := []ssztypes.SszTypeHint{{}, {Type: ssztypes.SszVectorType}}
		sizeHints := []ssztypes.SszSizeHint{{}, {Size: 32}}
		desc, err := parser.buildTypeDescriptor(outerArr, outerArr, typeHints, sizeHints, nil)
		if err != nil {
			t.Fatalf("Failed to build nested vector descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszVectorType {
			t.Errorf("Expected SszVectorType, got %v", desc.SszType)
		}
		if desc.ElemDesc.SszType != ssztypes.SszVectorType {
			t.Errorf("Expected inner SszVectorType, got %v", desc.ElemDesc.SszType)
		}
	})

	t.Run("VectorWithDynamicElements", func(t *testing.T) {
		// Test vector of dynamic elements (slices)
		innerSlice := types.NewSlice(types.Typ[types.Uint8])
		outerArr := types.NewArray(innerSlice, 5)
		desc, err := parser.buildTypeDescriptor(outerArr, outerArr, nil, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build vector of dynamic elements: %v", err)
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Error("Expected dynamic flag to be set for vector of dynamic elements")
		}
		if desc.Size != 0 {
			t.Errorf("Expected size 0 for dynamic vector, got %d", desc.Size)
		}
	})
}

func TestBuildListDescriptorEdgeCases(t *testing.T) {
	parser := NewParser()

	t.Run("ListWithChildHints", func(t *testing.T) {
		// Test list of vectors with child hints
		innerSlice := types.NewSlice(types.Typ[types.Uint8])
		outerSlice := types.NewSlice(innerSlice)
		typeHints := []ssztypes.SszTypeHint{{Type: ssztypes.SszListType}, {Type: ssztypes.SszVectorType}}
		sizeHints := []ssztypes.SszSizeHint{{}, {Size: 32}}
		maxSizeHints := []ssztypes.SszMaxSizeHint{{Size: 100}, {}}
		desc, err := parser.buildTypeDescriptor(outerSlice, outerSlice, typeHints, sizeHints, maxSizeHints)
		if err != nil {
			t.Fatalf("Failed to build nested list descriptor: %v", err)
		}
		if desc.SszType != ssztypes.SszListType {
			t.Errorf("Expected SszListType, got %v", desc.SszType)
		}
		if desc.ElemDesc.SszType != ssztypes.SszVectorType {
			t.Errorf("Expected inner SszVectorType, got %v", desc.ElemDesc.SszType)
		}
	})

	t.Run("UnsupportedListBaseType", func(t *testing.T) {
		// Test unsupported basic type for list
		uint64Type := types.Typ[types.Uint64]
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszListType}}
		_, err := parser.buildTypeDescriptor(uint64Type, uint64Type, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for unsupported list base type")
		}
	})

	t.Run("UnsupportedListType", func(t *testing.T) {
		// Test unsupported type for list (map)
		mapType := types.NewMap(types.Typ[types.String], types.Typ[types.Int])
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszListType}}
		_, err := parser.buildTypeDescriptor(mapType, mapType, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for unsupported list type")
		}
	})
}

func TestHasMethodWithSignature(t *testing.T) {
	parser := NewParser()

	// Create a simple struct type with methods for testing
	pkg := types.NewPackage("test", "test")
	obj := types.NewTypeName(token.NoPos, pkg, "TestType", nil)
	underlying := types.NewStruct(nil, nil)
	namedType := types.NewNamed(obj, underlying, nil)

	// Add methods to the type
	// Method 1: SizeSSZ() int
	sig1 := types.NewSignatureType(
		types.NewVar(token.NoPos, pkg, "", types.NewPointer(namedType)),
		nil, nil,
		types.NewTuple(),
		types.NewTuple(types.NewVar(token.NoPos, pkg, "", types.Typ[types.Int])),
		false,
	)
	method1 := types.NewFunc(token.NoPos, pkg, "SizeSSZ", sig1)
	namedType.AddMethod(method1)

	// Method 2: MarshalSSZ() ([]byte, error)
	errorType := types.Universe.Lookup("error").Type()
	byteSliceType := types.NewSlice(types.Typ[types.Uint8])
	sig2 := types.NewSignatureType(
		types.NewVar(token.NoPos, pkg, "", types.NewPointer(namedType)),
		nil, nil,
		types.NewTuple(),
		types.NewTuple(
			types.NewVar(token.NoPos, pkg, "", byteSliceType),
			types.NewVar(token.NoPos, pkg, "", errorType),
		),
		false,
	)
	method2 := types.NewFunc(token.NoPos, pkg, "MarshalSSZ", sig2)
	namedType.AddMethod(method2)

	// Method 3: HashTreeRoot() ([32]byte, error)
	byte32Type := types.NewArray(types.Typ[types.Uint8], 32)
	sig3 := types.NewSignatureType(
		types.NewVar(token.NoPos, pkg, "", types.NewPointer(namedType)),
		nil, nil,
		types.NewTuple(),
		types.NewTuple(
			types.NewVar(token.NoPos, pkg, "", byte32Type),
			types.NewVar(token.NoPos, pkg, "", errorType),
		),
		false,
	)
	method3 := types.NewFunc(token.NoPos, pkg, "HashTreeRoot", sig3)
	namedType.AddMethod(method3)

	methodSet := types.NewMethodSet(types.NewPointer(namedType))

	t.Run("MatchingSizeSSZ", func(t *testing.T) {
		found := parser.hasMethodWithSignature(methodSet, "SizeSSZ", []string{}, []string{"int"})
		if !found {
			t.Error("Expected to find SizeSSZ method")
		}
	})

	t.Run("MatchingMarshalSSZ", func(t *testing.T) {
		found := parser.hasMethodWithSignature(methodSet, "MarshalSSZ", []string{}, []string{"[]byte", "error"})
		if !found {
			t.Error("Expected to find MarshalSSZ method")
		}
	})

	t.Run("MatchingHashTreeRoot", func(t *testing.T) {
		found := parser.hasMethodWithSignature(methodSet, "HashTreeRoot", []string{}, []string{"[32]byte", "error"})
		if !found {
			t.Error("Expected to find HashTreeRoot method")
		}
	})

	t.Run("NonExistentMethod", func(t *testing.T) {
		found := parser.hasMethodWithSignature(methodSet, "NonExistent", []string{}, []string{})
		if found {
			t.Error("Expected not to find NonExistent method")
		}
	})

	t.Run("WrongParamCount", func(t *testing.T) {
		found := parser.hasMethodWithSignature(methodSet, "SizeSSZ", []string{"int"}, []string{"int"})
		if found {
			t.Error("Expected not to match with wrong param count")
		}
	})

	t.Run("WrongReturnCount", func(t *testing.T) {
		found := parser.hasMethodWithSignature(methodSet, "SizeSSZ", []string{}, []string{"int", "error"})
		if found {
			t.Error("Expected not to match with wrong return count")
		}
	})

	t.Run("WrongReturnType", func(t *testing.T) {
		found := parser.hasMethodWithSignature(methodSet, "SizeSSZ", []string{}, []string{"[]byte"})
		if found {
			t.Error("Expected not to match with wrong return type")
		}
	})

	t.Run("WildcardMatch", func(t *testing.T) {
		// "-" should match any type
		found := parser.hasMethodWithSignature(methodSet, "SizeSSZ", []string{}, []string{"-"})
		if !found {
			t.Error("Expected to match with wildcard")
		}
	})
}

func TestBuildUint256DescriptorSlices(t *testing.T) {
	parser := NewParser()

	t.Run("Uint8Slice", func(t *testing.T) {
		// Test []uint8 with uint256 type hint
		sliceType := types.NewSlice(types.Typ[types.Uint8])
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		desc, err := parser.buildTypeDescriptor(sliceType, sliceType, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint256 descriptor from []uint8: %v", err)
		}
		if desc.SszType != ssztypes.SszUint256Type {
			t.Errorf("Expected SszUint256Type, got %v", desc.SszType)
		}
		if desc.Size != 32 {
			t.Errorf("Expected size 32, got %d", desc.Size)
		}
		if desc.Len != 32 {
			t.Errorf("Expected len 32, got %d", desc.Len)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			t.Error("Expected byte array flag to be set")
		}
	})

	t.Run("Uint64Slice", func(t *testing.T) {
		// Test []uint64 with uint256 type hint
		sliceType := types.NewSlice(types.Typ[types.Uint64])
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		desc, err := parser.buildTypeDescriptor(sliceType, sliceType, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint256 descriptor from []uint64: %v", err)
		}
		if desc.SszType != ssztypes.SszUint256Type {
			t.Errorf("Expected SszUint256Type, got %v", desc.SszType)
		}
		if desc.Size != 32 {
			t.Errorf("Expected size 32, got %d", desc.Size)
		}
		if desc.Len != 4 {
			t.Errorf("Expected len 4, got %d", desc.Len)
		}
	})

	t.Run("InvalidUint256Base", func(t *testing.T) {
		// Test unsupported slice type with uint256 type hint
		sliceType := types.NewSlice(types.Typ[types.Uint32])
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		_, err := parser.buildTypeDescriptor(sliceType, sliceType, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for invalid uint256 base type")
		}
	})

	t.Run("Uint8Array32", func(t *testing.T) {
		// Test [32]uint8 with uint256 type hint
		arrayType := types.NewArray(types.Typ[types.Uint8], 32)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		desc, err := parser.buildTypeDescriptor(arrayType, arrayType, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint256 descriptor from [32]uint8: %v", err)
		}
		if desc.SszType != ssztypes.SszUint256Type {
			t.Errorf("Expected SszUint256Type, got %v", desc.SszType)
		}
		if desc.Size != 32 {
			t.Errorf("Expected size 32, got %d", desc.Size)
		}
	})

	t.Run("Uint64Array4", func(t *testing.T) {
		// Test [4]uint64 with uint256 type hint
		arrayType := types.NewArray(types.Typ[types.Uint64], 4)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		desc, err := parser.buildTypeDescriptor(arrayType, arrayType, typeHint, nil, nil)
		if err != nil {
			t.Fatalf("Failed to build uint256 descriptor from [4]uint64: %v", err)
		}
		if desc.SszType != ssztypes.SszUint256Type {
			t.Errorf("Expected SszUint256Type, got %v", desc.SszType)
		}
		if desc.Size != 32 {
			t.Errorf("Expected size 32, got %d", desc.Size)
		}
		if desc.Len != 4 {
			t.Errorf("Expected len 4, got %d", desc.Len)
		}
	})

	t.Run("WrongSizedUint8Array", func(t *testing.T) {
		// Test [16]uint8 with uint256 type hint - should fail
		arrayType := types.NewArray(types.Typ[types.Uint8], 16)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		_, err := parser.buildTypeDescriptor(arrayType, arrayType, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for wrong-sized uint8 array")
		}
	})

	t.Run("WrongSizedUint64Array", func(t *testing.T) {
		// Test [2]uint64 with uint256 type hint - should fail
		arrayType := types.NewArray(types.Typ[types.Uint64], 2)
		typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszUint256Type}}
		_, err := parser.buildTypeDescriptor(arrayType, arrayType, typeHint, nil, nil)
		if err == nil {
			t.Error("Expected error for wrong-sized uint64 array")
		}
	})
}

// TestExtendedTypesDisabled tests that extended types (signed ints, floats,
// optional, big.Int) are rejected when ExtendedTypes is false.
func TestExtendedTypesDisabled(t *testing.T) {
	parser := NewParser()
	parser.ExtendedTypes = false

	tests := []struct {
		name    string
		sszType ssztypes.SszType
		goType  types.Type
		errPart string
	}{
		{"Int8", ssztypes.SszInt8Type, types.Typ[types.Int8], "signed integers are not supported"},
		{"Int16", ssztypes.SszInt16Type, types.Typ[types.Int16], "signed integers are not supported"},
		{"Int32", ssztypes.SszInt32Type, types.Typ[types.Int32], "signed integers are not supported"},
		{"Int64", ssztypes.SszInt64Type, types.Typ[types.Int64], "signed integers are not supported"},
		{"Float32", ssztypes.SszFloat32Type, types.Typ[types.Float32], "floating-point numbers are not supported"},
		{"Float64", ssztypes.SszFloat64Type, types.Typ[types.Float64], "floating-point numbers are not supported"},
		{"Optional", ssztypes.SszOptionalType, types.NewPointer(types.Typ[types.Uint64]), "optional types are not supported"},
		{"BigInt", ssztypes.SszBigIntType, types.Typ[types.Uint64], "big.Int is not supported"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			typeHint := []ssztypes.SszTypeHint{{Type: tt.sszType}}
			_, err := parser.buildTypeDescriptor(tt.goType, tt.goType, typeHint, nil, nil)
			if err == nil {
				t.Errorf("expected error for %s with ExtendedTypes=false", tt.name)
			}
			if !strings.Contains(err.Error(), tt.errPart) {
				t.Errorf("expected error containing %q, got: %v", tt.errPart, err)
			}
		})
	}
}

// TestExtendedTypesKindMismatch tests that extended types reject wrong Go kinds.
func TestExtendedTypesKindMismatch(t *testing.T) {
	parser := NewParser()
	parser.ExtendedTypes = true

	tests := []struct {
		name    string
		sszType ssztypes.SszType
		goType  types.Type
		errPart string
	}{
		{"Int8_WrongKind", ssztypes.SszInt8Type, types.Typ[types.Uint8], "int8 ssz type can only be"},
		{"Int16_WrongKind", ssztypes.SszInt16Type, types.Typ[types.Uint16], "int16 ssz type can only be"},
		{"Int32_WrongKind", ssztypes.SszInt32Type, types.Typ[types.Uint32], "int32 ssz type can only be"},
		{"Int64_WrongKind", ssztypes.SszInt64Type, types.Typ[types.Uint64], "int64 ssz type can only be"},
		{"Float32_WrongKind", ssztypes.SszFloat32Type, types.Typ[types.Uint32], "float32 ssz type can only be"},
		{"Float64_WrongKind", ssztypes.SszFloat64Type, types.Typ[types.Uint64], "float64 ssz type can only be"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			typeHint := []ssztypes.SszTypeHint{{Type: tt.sszType}}
			_, err := parser.buildTypeDescriptor(tt.goType, tt.goType, typeHint, nil, nil)
			if err == nil {
				t.Errorf("expected error for %s", tt.name)
			}
			if !strings.Contains(err.Error(), tt.errPart) {
				t.Errorf("expected error containing %q, got: %v", tt.errPart, err)
			}
		})
	}
}

// TestOptionalNonPointer tests that optional SSZ type rejects non-pointer types.
func TestOptionalNonPointer(t *testing.T) {
	parser := NewParser()
	parser.ExtendedTypes = true

	typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszOptionalType}}
	_, err := parser.buildTypeDescriptor(types.Typ[types.Uint64], types.Typ[types.Uint64], typeHint, nil, nil)
	if err == nil {
		t.Error("expected error for optional with non-pointer type")
	}
	if !strings.Contains(err.Error(), "optional ssz type can only be represented by pointer") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestBigIntDescriptorNonStruct tests that the bigint SSZ type rejects any data
// type other than math/big.Int.
func TestBigIntDescriptorNonStruct(t *testing.T) {
	parser := NewParser()
	parser.ExtendedTypes = true

	typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszBigIntType}}
	_, err := parser.buildTypeDescriptor(types.Typ[types.Uint64], types.Typ[types.Uint64], typeHint, nil, nil)
	if err == nil {
		t.Error("expected error for big.Int with non-struct type")
	}
	if !strings.Contains(err.Error(), "bigint ssz type can only be represented by math/big.Int") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestOptionalWithHints tests buildOptionalDescriptor with child size/max/type hints.
func TestOptionalWithHints(t *testing.T) {
	parser := NewParser()
	parser.ExtendedTypes = true

	// Optional with child hints passed down
	typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszOptionalType}, {Type: ssztypes.SszUint64Type}}
	sizeHint := []ssztypes.SszSizeHint{{}, {Size: 8}}
	maxHint := []ssztypes.SszMaxSizeHint{{}, {Size: 100}}
	ptrType := types.NewPointer(types.Typ[types.Uint64])

	desc, err := parser.buildTypeDescriptor(ptrType, ptrType, typeHint, sizeHint, maxHint)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.SszType != ssztypes.SszOptionalType {
		t.Errorf("expected SszOptionalType, got %v", desc.SszType)
	}
	if desc.ElemDesc == nil {
		t.Fatal("expected ElemDesc to be set")
	}
}

// TestContainerNonStruct tests that container SSZ type rejects non-struct types.
func TestContainerNonStruct(t *testing.T) {
	parser := NewParser()

	typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszContainerType}}
	_, err := parser.buildTypeDescriptor(types.Typ[types.Uint64], types.Typ[types.Uint64], typeHint, nil, nil)
	if err == nil {
		t.Error("expected error for container with non-struct type")
	}
	if !strings.Contains(err.Error(), "container ssz type can only be represented by struct") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestCompatibleUnionNonNamed tests that CompatibleUnion rejects non-named types.
func TestCompatibleUnionNonNamed(t *testing.T) {
	parser := NewParser()

	typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszCompatibleUnionType}}
	structType := types.NewStruct(nil, nil)
	_, err := parser.buildTypeDescriptor(structType, structType, typeHint, nil, nil)
	if err == nil {
		t.Error("expected error for CompatibleUnion with non-named type")
	}
	if !strings.Contains(err.Error(), "CompatibleUnion must be a named type") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestTypeWrapperNonNamed tests that TypeWrapper rejects non-named types.
func TestTypeWrapperNonNamed(t *testing.T) {
	parser := NewParser()

	typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszTypeWrapperType}}
	structType := types.NewStruct(nil, nil)
	_, err := parser.buildTypeDescriptor(structType, structType, typeHint, nil, nil)
	if err == nil {
		t.Error("expected error for TypeWrapper with non-named type")
	}
	if !strings.Contains(err.Error(), "TypeWrapper must be a named type") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestGetTypeDescriptorError tests that GetTypeDescriptor propagates errors.
func TestGetTypeDescriptorError(t *testing.T) {
	parser := NewParser()

	// Use a type that will fail (e.g., interface)
	ifaceType := types.NewInterfaceType(nil, nil)
	_, err := parser.GetTypeDescriptor(ifaceType, nil, nil, nil)
	if err == nil {
		t.Error("expected error for interface type")
	}
}

// TestSizeHintWithCustomFlag tests that a size expression sets the expression
// flag only: the parser resolves nothing, so the resolved-value flag stays clear
// even when the hint claims a resolved value.
func TestSizeHintWithCustomFlag(t *testing.T) {
	parser := NewParser()

	sizeHint := []ssztypes.SszSizeHint{{Size: 4, Custom: true, Expr: "MY_EXPR"}}
	sliceType := types.NewSlice(types.Typ[types.Uint16])

	desc, err := parser.buildTypeDescriptor(sliceType, sliceType, nil, sizeHint, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasDynamicSize != 0 {
		t.Error("expected HasDynamicSize flag to stay clear")
	}
	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr == 0 {
		t.Error("expected HasSizeExpr flag")
	}
}

func TestParserListWithFixedSizeRejected(t *testing.T) {
	parser := NewParser()

	// ssz-type:"list" with a fixed ssz-size should be rejected
	sliceType := types.NewSlice(types.Typ[types.Uint16])
	typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszListType}}
	sizeHint := []ssztypes.SszSizeHint{{Size: 4}}

	_, err := parser.buildTypeDescriptor(sliceType, sliceType, typeHint, sizeHint, nil)
	if err == nil {
		t.Fatal("Expected error for list with fixed ssz-size")
	}
	if !strings.Contains(err.Error(), "list types cannot have a fixed ssz-size") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParserListWithDynamicSizeAccepted(t *testing.T) {
	parser := NewParser()

	// ssz-type:"list" with dynamic ssz-size:"?" should be accepted
	sliceType := types.NewSlice(types.Typ[types.Uint16])
	typeHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszListType}}
	sizeHint := []ssztypes.SszSizeHint{{Dynamic: true}}
	maxHint := []ssztypes.SszMaxSizeHint{{Size: 10}}

	desc, err := parser.buildTypeDescriptor(sliceType, sliceType, typeHint, sizeHint, maxHint)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.SszType != ssztypes.SszListType {
		t.Errorf("expected SszListType, got %v", desc.SszType)
	}
	if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		t.Error("list should have dynamic flag set")
	}
}

// TestBuildTypeWrapperArbitraryStruct covers the non-generic wrapper-struct
// paths in buildTypeWrapperDescriptor where the schema (and optionally the
// data) is a plain single-field struct rather than a generic TypeWrapper[D,T].
func TestBuildTypeWrapperArbitraryStruct(t *testing.T) {
	parser := NewParser()
	pkg := types.NewPackage("example.com/pkg", "pkg")

	makeNamedStruct := func(name string, fieldName string, fieldType types.Type, tag string) *types.Named {
		field := types.NewField(token.NoPos, pkg, fieldName, fieldType, false)
		st := types.NewStruct([]*types.Var{field}, []string{tag})
		obj := types.NewTypeName(token.NoPos, pkg, name, nil)
		return types.NewNamed(obj, st, nil)
	}

	t.Run("SchemaAndDataBothArbitraryStructs", func(t *testing.T) {
		// Both schema and data are plain single-field structs — the arbitrary
		// wrapper-struct form. dataNamed != schemaNamed drives the else branch
		// in buildTypeWrapperDescriptor.
		schemaNamed := makeNamedStruct("SchemaWrap", "Value", types.NewSlice(types.Typ[types.Uint8]), `ssz-max:"128"`)
		dataNamed := makeNamedStruct("DataWrap", "Value", types.NewSlice(types.Typ[types.Uint8]), `ssz-max:"128"`)

		desc := &ssztypes.TypeDescriptor{SszType: ssztypes.SszTypeWrapperType}
		if err := parser.buildTypeWrapperDescriptor(desc, dataNamed, schemaNamed, nil, nil, nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if desc.ElemDesc == nil {
			t.Fatal("expected ElemDesc to be set")
		}
		if desc.ElemDesc.SszType != ssztypes.SszListType {
			t.Errorf("expected wrapped list type, got %v", desc.ElemDesc.SszType)
		}
	})

	t.Run("SchemaArbitraryDataNonStructUnderlying", func(t *testing.T) {
		// Schema is an arbitrary wrapper struct; data named type has a non-struct
		// underlying (here an alias for uint64) — must error out.
		schemaNamed := makeNamedStruct("SchemaWrap2", "Value", types.Typ[types.Uint64], "")
		dataObj := types.NewTypeName(token.NoPos, pkg, "DataAlias", nil)
		dataNamed := types.NewNamed(dataObj, types.Typ[types.Uint64], nil)

		desc := &ssztypes.TypeDescriptor{SszType: ssztypes.SszTypeWrapperType}
		err := parser.buildTypeWrapperDescriptor(desc, dataNamed, schemaNamed, nil, nil, nil)
		if err == nil {
			t.Fatal("expected error for non-struct data underlying")
		}
		if !strings.Contains(err.Error(), "must be a struct") {
			t.Errorf("expected 'must be a struct' error, got %v", err)
		}
	})

	t.Run("SchemaTypeWrapperDataArbitraryStruct", func(t *testing.T) {
		// Schema is generic TypeWrapper[D,T] so isTypeWrapper=true, but data is
		// a plain struct with no type arguments — dataTypeArgs is nil, hitting
		// the "data TypeWrapper must have exactly 2 type arguments" error.
		descStructField := types.NewVar(token.NoPos, pkg, "Value", types.NewSlice(types.Typ[types.Uint8]))
		descStruct := types.NewStruct([]*types.Var{descStructField}, []string{`ssz-max:"64"`})

		typeParamD := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "D", nil), types.NewInterfaceType(nil, nil))
		typeParamT := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		wrapperObj := types.NewTypeName(token.NoPos, pkg, "TypeWrapper", nil)
		wrapperStruct := types.NewStruct([]*types.Var{
			types.NewVar(token.NoPos, nil, "Data", typeParamT),
		}, []string{""})
		schemaNamedGeneric := types.NewNamed(wrapperObj, wrapperStruct, nil)
		schemaNamedGeneric.SetTypeParams([]*types.TypeParam{typeParamD, typeParamT})
		instantiated, err := types.Instantiate(nil, schemaNamedGeneric, []types.Type{descStruct, types.NewSlice(types.Typ[types.Uint8])}, false)
		if err != nil {
			t.Fatalf("failed to instantiate TypeWrapper: %v", err)
		}
		schemaNamed, ok := instantiated.(*types.Named)
		if !ok {
			t.Fatalf("expected *types.Named, got %T", instantiated)
		}

		dataNamed := makeNamedStruct("DataWrap3", "Data", types.NewSlice(types.Typ[types.Uint8]), "")

		desc := &ssztypes.TypeDescriptor{SszType: ssztypes.SszTypeWrapperType}
		err = parser.buildTypeWrapperDescriptor(desc, dataNamed, schemaNamed, nil, nil, nil)
		if err == nil {
			t.Fatal("expected error when data is not a TypeWrapper generic")
		}
		if !strings.Contains(err.Error(), "data TypeWrapper must have exactly 2 type arguments") {
			t.Errorf("expected 'data TypeWrapper must have exactly 2 type arguments' error, got %v", err)
		}
	})
}

// An explicit ssz-size:"0" on a slice must be rejected instead of silently
// degrading to an unbounded list (zero-length vectors are illegal in SSZ).
func TestZeroSizeSliceRejected(t *testing.T) {
	parser := NewParser()
	byteSlice := types.NewSlice(types.Typ[types.Uint8])

	_, err := parser.buildTypeDescriptor(byteSlice, byteSlice, nil, []ssztypes.SszSizeHint{{Size: 0}}, nil)
	if err == nil {
		t.Fatal("expected error for ssz-size 0 on a slice")
	}

	// dynamic ("?") and expression-based dimensions stay valid
	if _, err := parser.buildTypeDescriptor(byteSlice, byteSlice, nil, []ssztypes.SszSizeHint{{Dynamic: true}}, nil); err != nil {
		t.Errorf("unexpected error for dynamic size hint: %v", err)
	}
	if _, err := parser.buildTypeDescriptor(byteSlice, byteSlice, nil, []ssztypes.SszSizeHint{{Size: 0, Expr: "SPEC_X"}}, nil); err != nil {
		t.Errorf("unexpected error for expression size hint: %v", err)
	}
}

// Union selectors assigned via ssz-index must stay inside 1..127; the parser
// rejects tags outside that range like the reflection type cache does.
func TestParserUnionSelectorRangeEnforced(t *testing.T) {
	newUnion := func(tag string) *types.Named {
		pkg := types.NewPackage("github.com/pk910/dynamic-ssz", "dynssz")
		typeParam := types.NewTypeParam(types.NewTypeName(token.NoPos, nil, "T", nil), types.NewInterfaceType(nil, nil))
		unionObj := types.NewTypeName(token.NoPos, pkg, "CompatibleUnion", nil)
		unionStruct := types.NewStruct([]*types.Var{
			types.NewField(token.NoPos, nil, "Variant", types.Typ[types.Uint8], false),
			types.NewField(token.NoPos, nil, "Data", types.NewInterfaceType(nil, nil), false),
		}, []string{"", ""})
		unionType := types.NewNamed(unionObj, unionStruct, nil)
		unionType.SetTypeParams([]*types.TypeParam{typeParam})

		descriptor := types.NewStruct([]*types.Var{
			types.NewField(token.NoPos, nil, "F1", types.Typ[types.Uint32], false),
		}, []string{tag})
		inst, err := types.Instantiate(nil, unionType, []types.Type{descriptor}, false)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		named, ok := inst.(*types.Named)
		if !ok {
			t.Fatalf("expected *types.Named, got %T", inst)
		}
		return named
	}

	for _, tag := range []string{`ssz-index:"0"`, `ssz-index:"128"`} {
		named := newUnion(tag)
		desc := &ssztypes.TypeDescriptor{SszType: ssztypes.SszCompatibleUnionType}
		if err := NewParser().buildCompatibleUnionDescriptor(desc, named, named); err == nil {
			t.Errorf("selector tag %s should be rejected", tag)
		}
	}
}

// TestRecursionCycleTypes pins which types get depth-carrying methods. Every
// type a cycle runs through — and every type a cycle sits under — has to
// thread the depth, not just the one the walk happens to close on: a call
// through a type that dropped it would restart the count and defeat the bound.
func TestRecursionCycleTypes(t *testing.T) {
	pkgs := []*packages.Package{loadTestsPackage(t)}
	scope := pkgs[0].Types.Scope()

	inCycle := func(typeName string) bool {
		obj := scope.Lookup(typeName)
		if obj == nil {
			t.Fatalf("%s not found", typeName)
		}
		parser := NewParser()
		desc, err := parser.GetTypeDescriptor(obj.Type(), nil, nil, nil)
		if err != nil {
			t.Fatalf("analyze %s: %v", typeName, err)
		}

		return newRecursionBound(desc, &CodeGeneratorOptions{}).threads(desc)
	}

	tests := []struct {
		typeName string
		want     bool
	}{
		// Self-referential through a bounded list: the cycle is this type alone.
		{"RecursiveNode", true},
		// A two-type cycle: both members must be marked.
		{"RecursiveTree", true},
		{"RecursiveTreeBranch", true},
		// Ordinary types are not on any cycle and must stay unmarked, so they
		// keep their plain method set.
		{"SimpleTypes1", false},
		{"CoverageTypes1", false},
	}

	for _, tt := range tests {
		t.Run(tt.typeName, func(t *testing.T) {
			if got := inCycle(tt.typeName); got != tt.want {
				t.Fatalf("on a recursion cycle = %v, want %v", got, tt.want)
			}
		})
	}

	// Descriptors built from reflect types come from the shared type cache and
	// carry no codegen state, so membership has to be read off the graph rather
	// than recorded while the go/types parser builds it. Both generation entry
	// points must reach the same verdict.
	t.Run("reflectBuiltDescriptors", func(t *testing.T) {
		cache := ssztypes.NewTypeCache(nil)

		reflectInCycle := func(rt reflect.Type) bool {
			desc, err := cache.GetTypeDescriptor(rt, nil, nil, nil)
			if err != nil {
				t.Fatalf("analyze %v: %v", rt, err)
			}
			return newRecursionBound(desc, &CodeGeneratorOptions{}).threads(desc)
		}

		if !reflectInCycle(reflect.TypeFor[reflectRecursionNode]()) {
			t.Error("a reflect-built recursive type must be reported as cyclic")
		}
		if reflectInCycle(reflect.TypeFor[reflectPlainNode]()) {
			t.Error("a reflect-built non-recursive type must not be reported as cyclic")
		}
	})
}

// reflectRecursionNode closes a cycle through a bounded list, the shape the
// type cache accepts as finite.
type reflectRecursionNode struct {
	Val      uint64
	Children []*reflectRecursionNode `ssz-max:"4"`
}

type reflectPlainNode struct {
	Val  uint64
	Tail []byte `ssz-max:"4"`
}

// A size or limit tag on a field holding a TypeWrapper is rejected: the
// wrapper's descriptor struct declares its constraints.
func TestParserRejectsWrapperFieldTags(t *testing.T) {
	pkgs := []*packages.Package{loadTestsPackage(t)}
	obj := pkgs[0].Types.Scope().Lookup("WrapperFieldTagHolder")
	if obj == nil {
		t.Skip("WrapperFieldTagHolder not present")
	}
	if _, err := NewParser().GetTypeDescriptor(obj.Type(), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "TypeWrapper") {
		t.Fatalf("err = %v, want the wrapper field-tag rejection", err)
	}
}

// Both descriptor front-ends record the same layout hash for the same type,
// so header hashes and regeneration detection agree whichever front-end
// produced a file. The fixtures carry no generated methods, so neither side
// shallow-builds them.
func TestFrontEndDescriptorHashParity(t *testing.T) {
	pkgs := []*packages.Package{loadTestsPackage(t)}
	scope := pkgs[0].Types.Scope()

	cases := []struct {
		name        string
		reflectType reflect.Type
	}{
		{"HashParityNode", reflect.TypeFor[tests.HashParityNode]()},
		{"HashParityShapes", reflect.TypeFor[tests.HashParityShapes]()},
		{"HashParityProg", reflect.TypeFor[tests.HashParityProg]()},
		{"HashParityWrap", reflect.TypeFor[tests.HashParityWrap]()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obj := scope.Lookup(tc.name)
			if obj == nil {
				t.Fatalf("%s not found in the tests package", tc.name)
			}
			p := NewParser()
			goDesc, err := p.GetTypeDescriptor(types.NewPointer(obj.Type()), nil, nil, nil)
			if err != nil {
				t.Fatalf("parser descriptor: %v", err)
			}
			cache := ssztypes.NewTypeCache(nil)
			reflDesc, err := cache.GetTypeDescriptor(reflect.PointerTo(tc.reflectType), nil, nil, nil)
			if err != nil {
				t.Fatalf("reflect descriptor: %v", err)
			}
			if goDesc.GetTypeHash() != reflDesc.GetTypeHash() {
				t.Errorf("descriptor hashes diverge between the go/types and reflect front-ends")
			}
			if goDesc.MinSize != reflDesc.MinSize {
				t.Errorf("MinSize diverges: go/types %d, reflect %d", goDesc.MinSize, reflDesc.MinSize)
			}
		})
	}
}

// A bitvector or bitlist is stored in bytes; a string backing, or a wider
// element, is refused as the reflection type cache refuses it.
func TestParserRejectsStringAndWideBitfields(t *testing.T) {
	parser := NewParser()

	for _, tc := range []struct {
		name     string
		typ      types.Type
		typeHint ssztypes.SszType
		sizeHint []ssztypes.SszSizeHint
		maxHint  []ssztypes.SszMaxSizeHint
		expected string
	}{
		{"bitvector as string", types.Typ[types.String], ssztypes.SszBitvectorType, []ssztypes.SszSizeHint{{Size: 4, Bits: true}}, nil, "got string"},
		{"bitvector of uint16", types.NewSlice(types.Typ[types.Uint16]), ssztypes.SszBitvectorType, []ssztypes.SszSizeHint{{Size: 16, Bits: true}}, nil, "got uint16"},
		{"bitlist as string", types.Typ[types.String], ssztypes.SszBitlistType, nil, []ssztypes.SszMaxSizeHint{{Size: 16}}, "bitlist type can only be represented by slice types"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parser.buildTypeDescriptor(tc.typ, tc.typ, []ssztypes.SszTypeHint{{Type: tc.typeHint}}, tc.sizeHint, tc.maxHint)
			if err == nil || !strings.Contains(err.Error(), tc.expected) {
				t.Fatalf("err = %v, want an error containing %q", err, tc.expected)
			}
		})
	}
}

// A HashTreeRootWith parameter qualifies as a walker interface only when the
// library's walker implements it: every method must exist on the walker with
// the same signature, not just the same name and arity.
func TestParserWalkerParameterSignatures(t *testing.T) {
	parser := NewParser()
	sig := func(variadic bool, results []types.Type, params ...types.Type) *types.Signature {
		vars := make([]*types.Var, len(params))
		for i, p := range params {
			vars[i] = types.NewVar(0, nil, "", p)
		}
		res := make([]*types.Var, len(results))
		for i, r := range results {
			res[i] = types.NewVar(0, nil, "", r)
		}
		return types.NewSignatureType(nil, nil, nil, types.NewTuple(vars...), types.NewTuple(res...), variadic)
	}
	method := func(name string, s *types.Signature) *types.Func { return types.NewFunc(0, nil, name, s) }
	iface := func(methods ...*types.Func) types.Type {
		return types.NewInterfaceType(methods, nil).Complete()
	}
	bytes := types.NewSlice(types.Typ[types.Byte])
	u64, i, str := types.Typ[types.Uint64], types.Typ[types.Int], types.Typ[types.String]

	for _, tc := range []struct {
		name string
		typ  types.Type
		want bool
	}{
		{"fastssz subset", iface(method("Index", sig(false, []types.Type{i})), method("PutUint64", sig(false, nil, u64)), method("Merkleize", sig(false, nil, i))), true},
		{"bytes and variadic", iface(method("PutBitlist", sig(false, nil, bytes, u64)), method("PutUint64Array", sig(true, nil, types.NewSlice(u64), types.NewSlice(u64)))), true},
		{"function parameter", iface(method("WithTemp", sig(false, nil, sig(false, []types.Type{bytes}, bytes)))), true},
		{"wrong parameter type", iface(method("PutUint64", sig(false, nil, str))), false},
		{"wrong parameter width", iface(method("Merkleize", sig(false, nil, u64))), false},
		{"wrong result type", iface(method("Index", sig(false, []types.Type{u64}))), false},
		{"missing variadic", iface(method("PutUint64Array", sig(false, nil, types.NewSlice(u64), types.NewSlice(u64)))), false},
		{"unknown method", iface(method("PutSomething", sig(false, nil, u64))), false},
		{"not an interface", u64, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parser.typeMatches(tc.typ, typeNameHashWalkerParam); got != tc.want {
				t.Fatalf("typeMatches = %v, want %v", got, tc.want)
			}
		})
	}
}

// reflectTypeKey spells a reflect type the way goTypeKey spells the same
// go/types type, so a signature seen through either can be compared. It lives
// in the tests because the generator must not look methods up through reflect
// (see hashWalkerMethods).
func reflectTypeKey(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + reflectTypeKey(t.Elem())
	case reflect.Slice:
		return "[]" + reflectTypeKey(t.Elem())
	case reflect.Array:
		return fmt.Sprintf("[%d]%s", t.Len(), reflectTypeKey(t.Elem()))
	case reflect.Func:
		params := make([]string, t.NumIn())
		for i := range params {
			params[i] = reflectTypeKey(t.In(i))
			if t.IsVariadic() && i == t.NumIn()-1 {
				params[i] = "..." + params[i][2:]
			}
		}
		results := make([]string, t.NumOut())
		for i := range results {
			results[i] = reflectTypeKey(t.Out(i))
		}
		return "func(" + strings.Join(params, ",") + ")(" + strings.Join(results, ",") + ")"
	default:
		// A named type, including a universe type such as error, is spelled
		// by its name; an unnamed type of another kind by the kind.
		if t.PkgPath() != "" {
			return t.PkgPath() + "." + t.Name()
		}
		if t.Name() != "" {
			return t.Name()
		}
		return t.Kind().String()
	}
}

// The library's own walker interface qualifies as a walker parameter: the
// hand-written method table lists exactly the interface's methods, and every
// method spelled through go/types matches its reflect spelling.
func TestParserWalkerParameterAcceptsHashWalker(t *testing.T) {
	walkerType := reflect.TypeOf((*sszutils.HashWalker)(nil)).Elem()
	if got, want := len(hashWalkerMethods), walkerType.NumMethod(); got != want {
		t.Errorf("hashWalkerMethods lists %d methods, HashWalker has %d", got, want)
	}
	for i := range walkerType.NumMethod() {
		method := walkerType.Method(i)
		if got, want := hashWalkerMethods[method.Name], reflectTypeKey(method.Type); got != want {
			t.Errorf("%s: hashWalkerMethods key %q != reflect key %q", method.Name, got, want)
		}
	}

	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedTypes | packages.NeedDeps | packages.NeedName}, "github.com/pk910/dynamic-ssz/sszutils")
	if err != nil {
		t.Fatalf("failed to load package: %v", err)
	}
	walker := pkgs[0].Types.Scope().Lookup("HashWalker")
	if walker == nil {
		t.Fatal("HashWalker not found")
	}
	iface, ok := walker.Type().Underlying().(*types.Interface)
	if !ok {
		t.Fatal("HashWalker is not an interface")
	}
	for i := range iface.NumMethods() {
		method := iface.Method(i)
		if got, want := goTypeKey(method.Type()), hashWalkerMethods[method.Name()]; got != want {
			t.Errorf("%s: go/types key %q != table key %q", method.Name(), got, want)
		}
	}
	if !NewParser().typeMatches(walker.Type(), typeNameHashWalkerParam) {
		t.Fatal("sszutils.HashWalker does not qualify as a walker parameter")
	}
}

// A field that carries no tag, repeats its type's annotation, or names the
// SSZ type the type resolves to on its own keeps the type's delegation flags;
// a field that changes the declared shape drops them. Mirrors the reflection
// type cache.
func TestFieldTagRepeatingAnnotationKeepsDelegation(t *testing.T) {
	pkg := types.NewPackage("annfield", "annfield")
	elem := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "annList", nil), types.NewSlice(types.Typ[types.Uint64]), nil)
	typed := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "annTypedList", nil), types.NewSlice(types.Typ[types.Uint64]), nil)
	ctr := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "annCtr", nil), types.NewStruct([]*types.Var{types.NewField(token.NoPos, pkg, "A", types.Typ[types.Uint64], false)}, nil), nil)
	plainCtr := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "plainCtr", nil), types.NewStruct([]*types.Var{types.NewField(token.NoPos, pkg, "A", types.Typ[types.Uint64], false)}, nil), nil)
	annotations := map[types.Type]string{elem: `ssz-max:"4"`, typed: `ssz-type:"list" ssz-max:"4"`, ctr: `ssz-type:"container"`}
	holder := func(field types.Type, xTag, lTag string) types.Type {
		return types.NewStruct([]*types.Var{
			types.NewField(token.NoPos, pkg, "X", types.Typ[types.Uint32], false),
			types.NewField(token.NoPos, pkg, "L", field, false),
		}, []string{xTag, lTag})
	}

	tests := []struct {
		name      string
		field     types.Type
		xTag      string
		tag       string
		delegated bool
		limit     uint64
	}{
		{"no tag", elem, "", "", true, 4},
		{"same tag", elem, "", `ssz-max:"4"`, true, 4},
		{"other tag", elem, "", `ssz-max:"8"`, false, 8},
		{"type hint naming the type's own shape", elem, "", `ssz-type:"list"`, true, 4},
		{"ssz alias naming the type's own shape", elem, "", `ssz:"list"`, true, 4},
		{"ssz alias naming the annotation's type", typed, "", `ssz:"list"`, true, 4},
		{"ssz alias with another limit", typed, "", `ssz:"list" ssz-max:"8"`, false, 8},
		{"field-only ssz-index", elem, `ssz-index:"0"`, `ssz-index:"1"`, true, 4},
		{"container annotated by type only, no tag", ctr, "", "", true, 0},
		{"container annotated by type only, same hint", ctr, "", `ssz-type:"container"`, true, 0},
		{"container annotated by type only, other hint", ctr, "", `ssz-type:"progressive-container"`, false, 0},
		{"unannotated container, other hint", plainCtr, "", `ssz-type:"progressive-container"`, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewParser()
			p.AnnotationResolver = func(typ types.Type) string { return annotations[types.Unalias(typ)] }
			p.CompatFlags[elem.String()] = ssztypes.SszCompatFlagDynamicHashRoot
			p.CompatFlags[typed.String()] = ssztypes.SszCompatFlagDynamicHashRoot
			p.CompatFlags[ctr.String()] = ssztypes.SszCompatFlagDynamicHashRoot
			p.CompatFlags[plainCtr.String()] = ssztypes.SszCompatFlagDynamicHashRoot
			desc, err := p.buildTypeDescriptor(holder(tt.field, tt.xTag, tt.tag), holder(tt.field, tt.xTag, tt.tag), nil, nil, nil)
			if err != nil {
				t.Fatalf("descriptor: %v", err)
			}
			field := desc.ContainerDesc.Fields[1].Type
			if got := field.SszCompatFlags&ssztypes.SszCompatFlagDynamicHashRoot != 0; got != tt.delegated {
				t.Fatalf("delegated = %v, want %v (compat flags %b)", got, tt.delegated, field.SszCompatFlags)
			}
			if field.Limit != tt.limit {
				t.Fatalf("limit = %d, want %d", field.Limit, tt.limit)
			}
		})
	}
}

// A custom type is static with a literal ssz-size, with a spec expression, or
// by its annotation; a width that is not a literal is read from the sizer at
// run time and never packs. An expression on a type without a spec-aware
// sizer is refused.
func TestCustomWidthSources(t *testing.T) {
	custom := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
	opaque := types.NewNamed(types.NewTypeName(0, nil, "Opaque", nil), types.NewStruct(nil, nil), nil)
	generated := types.NewNamed(types.NewTypeName(0, nil, "Generated", nil), types.NewStruct([]*types.Var{types.NewField(0, nil, "A", types.Typ[types.Uint64], false)}, nil), nil)

	parser := NewParser()
	parser.CompatFlags[generated.String()] = ssztypes.SszCompatFlagDynamicMarshaler | ssztypes.SszCompatFlagDynamicUnmarshaler |
		ssztypes.SszCompatFlagDynamicSizer | ssztypes.SszCompatFlagDynamicHashRoot
	parser.AnnotationResolver = func(t types.Type) string {
		if t == opaque {
			return `ssz-static:"true"`
		}
		return ""
	}

	if _, err := parser.buildTypeDescriptor(opaque, opaque, custom, []ssztypes.SszSizeHint{{Expr: "W"}}, nil); err == nil || !strings.Contains(err.Error(), "no spec-aware sizer") {
		t.Fatalf("static-only type, width from an expression: err = %v, want the refusal", err)
	}
	if _, err := parser.buildTypeDescriptor(opaque, opaque, custom, []ssztypes.SszSizeHint{{Size: 4, Expr: "W"}}, nil); err == nil || !strings.Contains(err.Error(), "no spec-aware sizer") {
		t.Fatalf("static-only type, width from a literal and an expression: err = %v, want the refusal", err)
	}
	desc, err := parser.buildTypeDescriptor(generated, generated, custom, []ssztypes.SszSizeHint{{Expr: "W"}}, nil)
	if err != nil || desc.Size != 0 || desc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagHasSizeExpr) != ssztypes.SszTypeFlagHasSizeExpr {
		t.Fatalf("spec-aware sizer, width from an expression: desc = %+v, err = %v, want a static value sized at run time", desc, err)
	}
	desc, err = parser.buildTypeDescriptor(generated, generated, custom, []ssztypes.SszSizeHint{{Size: 2, Expr: "W"}}, nil)
	if err != nil || desc.Size != 2 || desc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagHasSizeExpr) != ssztypes.SszTypeFlagHasSizeExpr {
		t.Fatalf("spec-aware sizer, width from an expression with a literal: desc = %+v, err = %v, want the literal kept as the static fallback", desc, err)
	}
	desc, err = parser.buildTypeDescriptor(generated, generated, custom, []ssztypes.SszSizeHint{{Size: 4}}, nil)
	if err != nil || desc.Size != 4 || desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
		t.Fatalf("literal width: desc = %+v, err = %v, want a static 4-byte custom", desc, err)
	}
	desc, err = parser.buildTypeDescriptor(generated, generated, custom, nil, nil)
	if err != nil || desc.Size != 8 || desc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagSizerWidth) != ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagSizerWidth {
		t.Fatalf("generated in this run, no width: desc = %+v, err = %v, want the type's own 8 bytes as the fallback, sized from the sizer at run time", desc, err)
	}

	sized := types.NewNamed(types.NewTypeName(0, nil, "Sized", nil), types.NewStruct([]*types.Var{types.NewField(0, nil, "V", types.NewSlice(types.Typ[types.Uint8]), false)}, []string{`ssz-size:"8" dynssz-size:"W"`}), nil)
	parser.CompatFlags[sized.String()] = parser.CompatFlags[generated.String()]
	desc, err = parser.buildTypeDescriptor(sized, sized, custom, nil, nil)
	if err != nil || desc.Size != 8 || desc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagHasSizeExpr) != ssztypes.SszTypeFlagHasSizeExpr {
		t.Fatalf("generated in this run with a spec-sized field: desc = %+v, err = %v, want the static fallback with the size expression flag", desc, err)
	}
}

// The type-hint override reads the type's annotation; an annotation the tag
// parser rejects is reported, and a same-run type referenced as custom takes
// its own descriptor's framing or its own descriptor's refusal.
func TestTypeHintOverrideAndSameRunCustom(t *testing.T) {
	custom := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
	dynamicGenerated := types.NewNamed(types.NewTypeName(0, nil, "DynamicGenerated", nil), types.NewStruct([]*types.Var{types.NewField(0, nil, "L", types.NewSlice(types.Typ[types.Uint8]), false)}, []string{`ssz-max:"4"`}), nil)
	invalidGenerated := types.NewNamed(types.NewTypeName(0, nil, "InvalidGenerated", nil), types.NewStruct([]*types.Var{types.NewField(0, nil, "S", types.Typ[types.Int64], false)}, nil), nil)
	annotated := types.NewNamed(types.NewTypeName(0, nil, "Annotated", nil), types.NewStruct([]*types.Var{types.NewField(0, nil, "A", types.Typ[types.Uint64], false)}, nil), nil)

	parser := NewParser()
	generatedFlags := ssztypes.SszCompatFlagDynamicMarshaler | ssztypes.SszCompatFlagDynamicUnmarshaler | ssztypes.SszCompatFlagDynamicSizer | ssztypes.SszCompatFlagDynamicHashRoot
	parser.CompatFlags[dynamicGenerated.String()] = generatedFlags
	parser.CompatFlags[invalidGenerated.String()] = generatedFlags
	parser.AnnotationResolver = func(t types.Type) string {
		if t == annotated {
			return `ssz-static:"true" ssz-size:"not-a-number"`
		}
		return ""
	}

	desc, err := parser.buildTypeDescriptor(dynamicGenerated, dynamicGenerated, custom, nil, nil)
	if err != nil || desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		t.Fatalf("dynamic type generated in this run, referenced as custom: desc = %+v, err = %v, want a dynamic custom", desc, err)
	}
	if _, err := parser.buildTypeDescriptor(invalidGenerated, invalidGenerated, custom, nil, nil); err == nil || !strings.Contains(err.Error(), "field S") {
		t.Fatalf("invalid type generated in this run, referenced as custom: err = %v, want its own refusal", err)
	}
	if _, err := parser.buildTypeDescriptor(annotated, annotated, []ssztypes.SszTypeHint{{Type: ssztypes.SszProgressiveContainerType}}, nil, nil); err == nil || !strings.Contains(err.Error(), "failed to parse annotation") {
		t.Fatalf("type hint over a malformed annotation: err = %v, want the annotation parse failure", err)
	}
}

// The go/types parser refuses the same spec-only bounds for a static build as
// the type cache does: a limit, a length or a custom width that only an
// expression supplies has no static value to bake.
func TestParserStaticBuildRefusesSpecOnlyBounds(t *testing.T) {
	parser := NewParser()
	parser.NoDelegation = true
	custom := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
	sized := types.NewNamed(types.NewTypeName(0, nil, "Sized", nil), types.NewStruct(nil, nil), nil)
	parser.CompatFlags[sized.String()] = ssztypes.SszCompatFlagDynamicMarshaler | ssztypes.SszCompatFlagDynamicUnmarshaler |
		ssztypes.SszCompatFlagDynamicSizer | ssztypes.SszCompatFlagDynamicHashRoot
	list := types.NewSlice(types.Typ[types.Uint64])

	if _, err := parser.buildTypeDescriptor(list, list, nil, nil, []ssztypes.SszMaxSizeHint{{Expr: "LIMIT"}}); err == nil || !strings.Contains(err.Error(), "no positive static fallback") {
		t.Fatalf("limit from an expression alone: err = %v, want the static-build refusal", err)
	}
	if _, err := parser.buildTypeDescriptor(list, list, nil, []ssztypes.SszSizeHint{{Expr: "LEN"}}, nil); err == nil || !strings.Contains(err.Error(), "zero length") {
		t.Fatalf("length from an expression alone: err = %v, want the static-build refusal", err)
	}
	if _, err := parser.buildTypeDescriptor(sized, sized, custom, []ssztypes.SszSizeHint{{Expr: "W"}}, nil); err == nil || !strings.Contains(err.Error(), "no static width") {
		t.Fatalf("custom width from an expression alone: err = %v, want the static-build refusal", err)
	}
	if desc, err := parser.buildTypeDescriptor(list, list, nil, nil, []ssztypes.SszMaxSizeHint{{Size: 4, Expr: "LIMIT"}}); err != nil || desc.Limit != 4 {
		t.Fatalf("limit with a fallback: desc = %+v, err = %v, want limit 4", desc, err)
	}
	if desc, err := parser.buildTypeDescriptor(list, list, nil, []ssztypes.SszSizeHint{{Size: 4, Expr: "LEN"}}, nil); err != nil || desc.Len != 4 {
		t.Fatalf("length with a fallback: desc = %+v, err = %v, want length 4", desc, err)
	}
}

// A view is built shallow when its data type serves views through the view
// method set, and it reads its own ssz-static declaration from the view type,
// as the reflection type cache does. A data type that delegates only its plain
// SSZ operations is traversed when viewed. The type-hint override and a custom
// type's static declaration read the view type as well.
func TestViewShallowDelegation(t *testing.T) {
	pkg := loadTestsPackage(t)
	lookup := func(name string) types.Type {
		obj := pkg.Types.Scope().Lookup(name)
		if obj == nil {
			t.Fatalf("%s not found", name)
		}
		return obj.Type()
	}
	stripPointer := func(typ types.Type) types.Type {
		if ptr, ok := typ.(*types.Pointer); ok {
			return ptr.Elem()
		}
		return typ
	}
	resolver := func(annotations map[types.Type]string) func(types.Type) string {
		return func(typ types.Type) string { return annotations[stripPointer(types.Unalias(typ))] }
	}
	isShallow := func(desc *ssztypes.TypeDescriptor) bool { return desc.ContainerDesc == nil }

	base, view1, view2 := lookup("ViewTypes1_Base"), lookup("ViewTypes1_View1"), lookup("ViewTypes1_View2")
	if !NewParser().fullyDelegatesSSZView(types.NewPointer(base)) {
		t.Skip("generated code not present; ViewTypes1_Base serves no views")
	}
	const dynamic, static = `ssz-static:"false"`, `ssz-static:"true"`
	declared := map[types.Type]string{base: dynamic, view1: static, view2: dynamic}

	t.Run("static view of a dynamic type", func(t *testing.T) {
		p := NewParser()
		p.AnnotationResolver = resolver(declared)
		desc, err := p.buildTypeDescriptor(types.NewPointer(base), types.NewPointer(view1), nil, nil, nil)
		if err != nil {
			t.Fatalf("descriptor: %v", err)
		}
		if !isShallow(desc) || desc.GoTypeFlags&ssztypes.GoTypeFlagIsView == 0 || desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			t.Fatalf("shallow = %v, go flags = %b, ssz flags = %b, want a shallow static view", isShallow(desc), desc.GoTypeFlags, desc.SszTypeFlags)
		}
		if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewSizer == 0 {
			t.Fatalf("compat flags = %b, want the view sizer", desc.SszCompatFlags)
		}
	})

	t.Run("dynamic view of a dynamic type", func(t *testing.T) {
		p := NewParser()
		p.AnnotationResolver = resolver(map[types.Type]string{base: dynamic, view2: `ssz-static:"false" ssz-minsize:"16" dynssz-minsize:"(X):2*8"`})
		desc, err := p.buildTypeDescriptor(types.NewPointer(base), types.NewPointer(view2), nil, nil, nil)
		if err != nil {
			t.Fatalf("descriptor: %v", err)
		}
		if !isShallow(desc) || desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Fatalf("shallow = %v, ssz flags = %b, want a shallow dynamic view", isShallow(desc), desc.SszTypeFlags)
		}
		// The declared literal is recorded, as the type cache records it.
		if desc.MinSize != 16 {
			t.Fatalf("MinSize = %d, want the declared 16", desc.MinSize)
		}
	})

	t.Run("plain reference reads the data type", func(t *testing.T) {
		p := NewParser()
		p.AnnotationResolver = resolver(declared)
		desc, err := p.buildTypeDescriptor(types.NewPointer(base), types.NewPointer(base), nil, nil, nil)
		if err != nil {
			t.Fatalf("descriptor: %v", err)
		}
		if !isShallow(desc) || desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0 || desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			t.Fatalf("shallow = %v, go flags = %b, ssz flags = %b, want a shallow dynamic value", isShallow(desc), desc.GoTypeFlags, desc.SszTypeFlags)
		}
	})

	t.Run("view-only data type", func(t *testing.T) {
		viewOnly, view := lookup("ViewTypes3_Base"), lookup("ViewTypes3_View1")
		p := NewParser()
		p.AnnotationResolver = resolver(map[types.Type]string{view: dynamic})
		if p.fullyDelegatesSSZ(types.NewPointer(viewOnly)) {
			t.Fatal("ViewTypes3_Base is expected to serve views only")
		}
		desc, err := p.buildTypeDescriptor(types.NewPointer(viewOnly), types.NewPointer(view), nil, nil, nil)
		if err != nil {
			t.Fatalf("view: %v", err)
		}
		if !isShallow(desc) {
			t.Fatal("view: want a shallow descriptor through the view method set")
		}
		desc, err = p.buildTypeDescriptor(types.NewPointer(viewOnly), types.NewPointer(viewOnly), nil, nil, nil)
		if err != nil {
			t.Fatalf("plain: %v", err)
		}
		if isShallow(desc) {
			t.Fatal("plain: want the type traversed, it delegates no plain operation")
		}
	})

	t.Run("plain delegate viewed through another type", func(t *testing.T) {
		container := lookup("NestedDelegatedContainer")
		containerNamed, ok := container.(*types.Named)
		if !ok {
			t.Fatal("NestedDelegatedContainer is not a named type")
		}
		// The view has the data type's layout under another name. The pair
		// is traversed, which reaches the fixture's invalid inner vector.
		view := types.NewNamed(types.NewTypeName(0, nil, "NestedDelegatedView", nil), containerNamed.Underlying(), nil)
		p := NewParser()
		p.AnnotationResolver = resolver(map[types.Type]string{container: static, view: static})
		_, err := p.buildTypeDescriptor(types.NewPointer(container), types.NewPointer(view), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "zero length") {
			t.Fatalf("err = %v, want the traversed subtree refused", err)
		}
	})

	t.Run("type hint against the view's declaration", func(t *testing.T) {
		containerHint := []ssztypes.SszTypeHint{{Type: ssztypes.SszContainerType}}
		for _, tt := range []struct {
			name    string
			base    string
			view    string
			shallow bool
		}{
			{"hint matches the view", `ssz-static:"false" ssz-type:"progressive-container"`, `ssz-static:"true" ssz-type:"container"`, true},
			{"hint matches the data type only", `ssz-static:"false" ssz-type:"container"`, `ssz-static:"true" ssz-type:"progressive-container"`, false},
		} {
			t.Run(tt.name, func(t *testing.T) {
				p := NewParser()
				p.AnnotationResolver = resolver(map[types.Type]string{base: tt.base, view1: tt.view})
				desc, err := p.buildTypeDescriptor(types.NewPointer(base), types.NewPointer(view1), containerHint, nil, nil)
				if err != nil {
					t.Fatalf("descriptor: %v", err)
				}
				if got := isShallow(desc); got != tt.shallow {
					t.Fatalf("shallow = %v, want %v", got, tt.shallow)
				}
			})
		}
	})

	t.Run("custom type static declaration", func(t *testing.T) {
		custom := []ssztypes.SszTypeHint{{Type: ssztypes.SszCustomType}}
		// Under a view a custom type is reached through its view methods,
		// and a width it does not declare is read from its view sizer.
		opaque := types.NewNamed(types.NewTypeName(0, pkg.Types, "CustomViewed", nil), types.Typ[types.Uint64], nil)
		sizeFn := types.NewSignatureType(nil, nil, nil, nil, types.NewTuple(types.NewVar(0, nil, "", types.Typ[types.Int])), false)
		opaque.AddMethod(types.NewFunc(0, pkg.Types, "SizeSSZDynView", types.NewSignatureType(
			types.NewVar(0, pkg.Types, "c", types.NewPointer(opaque)), nil, nil,
			types.NewTuple(types.NewVar(0, nil, "view", types.Universe.Lookup("any").Type())),
			types.NewTuple(types.NewVar(0, nil, "", sizeFn)), false)))
		view := types.NewNamed(types.NewTypeName(0, nil, "CustomView", nil), opaque.Underlying(), nil)
		staticFlags := ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagSizerWidth
		for _, tt := range []struct {
			name  string
			data  string
			view  string
			flags ssztypes.SszTypeFlag
		}{
			{"ssz-static on the view", "", static, staticFlags},
			{"ssz-static on the data type only", static, "", ssztypes.SszTypeFlagIsDynamic},
		} {
			t.Run(tt.name, func(t *testing.T) {
				p := NewParser()
				p.AnnotationResolver = resolver(map[types.Type]string{opaque: tt.data, view: tt.view})
				desc, err := p.buildTypeDescriptor(opaque, view, custom, nil, nil)
				if err != nil {
					t.Fatalf("descriptor: %v", err)
				}
				if got := desc.SszTypeFlags & (staticFlags | ssztypes.SszTypeFlagIsDynamic); got != tt.flags {
					t.Fatalf("flags = %b, want %b", got, tt.flags)
				}
			})
		}
	})
}

// The basic shapes a Go type states, with and without extended types.
func TestBasicShape(t *testing.T) {
	type shape struct {
		kind    reflect.Kind
		sszType ssztypes.SszType
		width   int64
	}
	none := shape{reflect.Invalid, ssztypes.SszUnspecifiedType, 0}
	for _, tt := range []struct {
		name     string
		typ      types.Type
		plain    shape
		extended shape
	}{
		{"bool", types.Typ[types.Bool], shape{reflect.Bool, ssztypes.SszBoolType, 1}, shape{reflect.Bool, ssztypes.SszBoolType, 1}},
		{"uint8", types.Typ[types.Uint8], shape{reflect.Uint8, ssztypes.SszUint8Type, 1}, shape{reflect.Uint8, ssztypes.SszUint8Type, 1}},
		{"uint16", types.Typ[types.Uint16], shape{reflect.Uint16, ssztypes.SszUint16Type, 2}, shape{reflect.Uint16, ssztypes.SszUint16Type, 2}},
		{"uint32", types.Typ[types.Uint32], shape{reflect.Uint32, ssztypes.SszUint32Type, 4}, shape{reflect.Uint32, ssztypes.SszUint32Type, 4}},
		{"uint64", types.Typ[types.Uint64], shape{reflect.Uint64, ssztypes.SszUint64Type, 8}, shape{reflect.Uint64, ssztypes.SszUint64Type, 8}},
		{"named uint64", types.NewNamed(types.NewTypeName(0, nil, "Slot", nil), types.Typ[types.Uint64], nil), shape{reflect.Uint64, ssztypes.SszUint64Type, 8}, shape{reflect.Uint64, ssztypes.SszUint64Type, 8}},
		{"alias of uint32", types.NewAlias(types.NewTypeName(0, nil, "Epoch", nil), types.Typ[types.Uint32]), shape{reflect.Uint32, ssztypes.SszUint32Type, 4}, shape{reflect.Uint32, ssztypes.SszUint32Type, 4}},
		{"int8", types.Typ[types.Int8], none, shape{reflect.Int8, ssztypes.SszInt8Type, 1}},
		{"int16", types.Typ[types.Int16], none, shape{reflect.Int16, ssztypes.SszInt16Type, 2}},
		{"int32", types.Typ[types.Int32], none, shape{reflect.Int32, ssztypes.SszInt32Type, 4}},
		{"int64", types.Typ[types.Int64], none, shape{reflect.Int64, ssztypes.SszInt64Type, 8}},
		{"float32", types.Typ[types.Float32], none, shape{reflect.Float32, ssztypes.SszFloat32Type, 4}},
		{"float64", types.Typ[types.Float64], none, shape{reflect.Float64, ssztypes.SszFloat64Type, 8}},
		{"int", types.Typ[types.Int], none, none},
		{"uint", types.Typ[types.Uint], none, none},
		{"uintptr", types.Typ[types.Uintptr], none, none},
		{"complex64", types.Typ[types.Complex64], none, none},
		{"string", types.Typ[types.String], none, none},
		{"struct", types.NewStruct(nil, nil), none, none},
		{"slice", types.NewSlice(types.Typ[types.Uint8]), none, none},
		{"array", types.NewArray(types.Typ[types.Uint8], 4), none, none},
		{"pointer", types.NewPointer(types.Typ[types.Uint64]), none, none},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for extended, want := range map[bool]shape{false: tt.plain, true: tt.extended} {
				kind, sszType, width := basicShape(tt.typ, extended)
				if got := (shape{kind, sszType, width}); got != want {
					t.Errorf("extended=%v: shape = %+v, want %+v", extended, got, want)
				}
			}
		})
	}
}

// The byte width of every basic SSZ type, with and without extended types;
// anything else is zero.
func TestSszBasicWidth(t *testing.T) {
	for _, tt := range []struct {
		sszType  ssztypes.SszType
		plain    int64
		extended int64
	}{
		{ssztypes.SszBoolType, 1, 1},
		{ssztypes.SszUint8Type, 1, 1},
		{ssztypes.SszUint16Type, 2, 2},
		{ssztypes.SszUint32Type, 4, 4},
		{ssztypes.SszUint64Type, 8, 8},
		{ssztypes.SszUint128Type, 16, 16},
		{ssztypes.SszUint256Type, 32, 32},
		{ssztypes.SszInt8Type, 0, 1},
		{ssztypes.SszInt16Type, 0, 2},
		{ssztypes.SszInt32Type, 0, 4},
		{ssztypes.SszInt64Type, 0, 8},
		{ssztypes.SszFloat32Type, 0, 4},
		{ssztypes.SszFloat64Type, 0, 8},
		{ssztypes.SszUnspecifiedType, 0, 0},
		{ssztypes.SszContainerType, 0, 0},
		{ssztypes.SszListType, 0, 0},
		{ssztypes.SszVectorType, 0, 0},
		{ssztypes.SszBitvectorType, 0, 0},
		{ssztypes.SszCustomType, 0, 0},
		{ssztypes.SszBigIntType, 0, 0},
	} {
		if got := sszBasicWidth(tt.sszType, false); got != tt.plain {
			t.Errorf("%v: width = %d, want %d", tt.sszType, got, tt.plain)
		}
		if got := sszBasicWidth(tt.sszType, true); got != tt.extended {
			t.Errorf("%v extended: width = %d, want %d", tt.sszType, got, tt.extended)
		}
	}
}

// The Go kinds a shallow descriptor can carry; anything else is invalid.
func TestGoKind(t *testing.T) {
	for _, tt := range []struct {
		name string
		typ  types.Type
		want reflect.Kind
	}{
		{"array", types.NewArray(types.Typ[types.Uint8], 4), reflect.Array},
		{"slice", types.NewSlice(types.Typ[types.Uint8]), reflect.Slice},
		{"struct", types.NewStruct(nil, nil), reflect.Struct},
		{"string", types.Typ[types.String], reflect.String},
		{"named string", types.NewNamed(types.NewTypeName(0, nil, "Name", nil), types.Typ[types.String], nil), reflect.String},
		{"alias of a slice", types.NewAlias(types.NewTypeName(0, nil, "Bytes", nil), types.NewSlice(types.Typ[types.Uint8])), reflect.Slice},
		{"uint64", types.Typ[types.Uint64], reflect.Invalid},
		{"bool", types.Typ[types.Bool], reflect.Invalid},
		{"pointer", types.NewPointer(types.NewStruct(nil, nil)), reflect.Invalid},
		{"map", types.NewMap(types.Typ[types.String], types.Typ[types.Uint64]), reflect.Invalid},
		{"interface", types.NewInterfaceType(nil, nil), reflect.Invalid},
	} {
		if got := goKind(tt.typ); got != tt.want {
			t.Errorf("%s: kind = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// time.Time hinted as the uint64 it resolves to on its own is accepted, with
// the time flag, as the type cache accepts it.
func TestTimeWithExplicitUint64Hint(t *testing.T) {
	timeType := types.NewNamed(types.NewTypeName(token.NoPos, types.NewPackage("time", "time"), "Time", nil), types.NewStruct(nil, nil), nil)
	desc, err := NewParser().GetTypeDescriptorWithSchema(timeType, timeType, []ssztypes.SszTypeHint{{Type: ssztypes.SszUint64Type}}, nil, nil)
	if err != nil {
		t.Fatalf("time.Time with ssz-type uint64: %v", err)
	}
	if desc.SszType != ssztypes.SszUint64Type || desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime == 0 {
		t.Fatalf("SSZ type %v, time flag %v, want a uint64 time", desc.SszType, desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0)
	}
}

// The hint matcher resolves each dimension as the descriptor build does: an
// outer annotation's remaining dimensions stay in force below it, and an
// element's own annotation takes over only where they are open.
func TestHintsMatchDefaultWithAnnotations(t *testing.T) {
	elem := types.NewNamed(types.NewTypeName(token.NoPos, nil, "Elem", nil), types.NewSlice(types.Typ[types.Uint64]), nil)
	outer := types.NewNamed(types.NewTypeName(token.NoPos, nil, "Outer", nil), types.NewArray(elem, 2), nil)
	outerAnn := types.NewNamed(types.NewTypeName(token.NoPos, nil, "OuterAnn", nil), types.NewArray(elem, 2), nil)
	bits := types.NewNamed(types.NewTypeName(token.NoPos, nil, "Bits", nil), types.NewSlice(types.Typ[types.Uint8]), nil)
	middle := types.NewNamed(types.NewTypeName(token.NoPos, nil, "Middle", nil), types.NewArray(bits, 2), nil)
	deep := types.NewNamed(types.NewTypeName(token.NoPos, nil, "Deep", nil), types.NewArray(middle, 2), nil)
	p := NewParser()
	p.AnnotationResolver = func(typ types.Type) string {
		switch typ {
		case elem:
			return `ssz-size:"4"`
		case outerAnn:
			return `ssz-type:"vector,list"`
		case bits:
			return `ssz-type:"bitlist" ssz-max:"64"`
		case middle:
			// The limit on the element dimension keeps Bits' own bitlist
			// declaration from taking over: the element is a list of 4.
			return `ssz-type:"vector,?" ssz-max:"?,4"`
		}
		return ""
	}
	hints := func(spec string) []ssztypes.SszTypeHint {
		th, _, _, err := ssztypes.ParseTags(`ssz-type:"` + spec + `"`)
		if err != nil {
			t.Fatal(err)
		}
		return th
	}
	for _, tc := range []struct {
		typ  types.Type
		spec string
		want bool
	}{
		{outer, "vector,vector", true},
		{outer, "vector,?", true},
		{outer, "vector,list", false},
		{outerAnn, "vector,list", true},
		{outerAnn, "vector,?", true},
		{outerAnn, "vector,vector", false},
		{outerAnn, "?", true},
		{outerAnn, "list", false},
		{deep, "vector,vector,list", true},
		{deep, "vector,vector,?", true},
		{deep, "vector,vector,bitlist", false},
		{middle, "vector,list", true},
		{middle, "vector,bitlist", false},
	} {
		if got := p.hintsMatchDefault(tc.typ, hints(tc.spec)); got != tc.want {
			t.Errorf("%v with %q: match = %v, want %v", tc.typ, tc.spec, got, tc.want)
		}
	}
}

// probeShapes pairs each probe fixture with the delegate methods it carries.
var probeShapes = []struct {
	name  string
	typ   reflect.Type
	flags ssztypes.SszCompatFlag
}{
	{
		"ProbeMarshalOnly",
		reflect.TypeFor[tests.ProbeMarshalOnly](),
		ssztypes.SszCompatFlagFastsszValueMarshaler,
	},
	{
		"ProbeStaticSurface",
		reflect.TypeFor[tests.ProbeStaticSurface](),
		ssztypes.SszCompatFlagFastsszBufferMarshaler | ssztypes.SszCompatFlagFastsszSizer | ssztypes.SszCompatFlagFastsszUnmarshaler,
	},
	{
		"ProbeNoSizer",
		reflect.TypeFor[tests.ProbeNoSizer](),
		ssztypes.SszCompatFlagFastsszBufferMarshaler | ssztypes.SszCompatFlagFastsszUnmarshaler,
	},
	{
		"ProbeFullFastssz",
		reflect.TypeFor[tests.ProbeFullFastssz](),
		ssztypes.SszCompatFlagFastsszSurface | ssztypes.SszCompatFlagFastsszHashRoot,
	},
	{
		// Every method reaches this type by promotion, so none of them answers
		// for it and none is flagged.
		"ProbePromoted",
		reflect.TypeFor[tests.ProbePromoted](),
		0,
	},
	{
		// One promoted method is enough, whichever it is.
		"ProbePromotedValue",
		reflect.TypeFor[tests.ProbePromotedValue](),
		0,
	},
	{
		// The promoted sizer answers for the embedded value and is dropped;
		// the marshaller this type declares itself is kept.
		"ProbeMixedPromotion",
		reflect.TypeFor[tests.ProbeMixedPromotion](),
		ssztypes.SszCompatFlagFastsszBufferMarshaler,
	},
}

// The two type front ends must name the same methods for the same type: a
// family flag let them disagree, which delegated a type in generated code that
// reflection walked.
func TestFastsszProbesAgreeAcrossFrontEnds(t *testing.T) {
	scope := loadTestsPackage(t).Types.Scope()

	const probed = ssztypes.SszCompatFlagFastsszSurface | ssztypes.SszCompatFlagFastsszHashRoot

	for _, shape := range probeShapes {
		t.Run(shape.name, func(t *testing.T) {
			reflDesc, err := ssztypes.NewTypeCache(nil).GetTypeDescriptor(reflect.PointerTo(shape.typ), nil, nil, nil)
			if err != nil {
				t.Fatalf("reflect descriptor: %v", err)
			}
			if got := reflDesc.SszCompatFlags & probed; got != shape.flags {
				t.Errorf("reflect front end flags = %b, want %b", got, shape.flags)
			}

			obj := scope.Lookup(shape.name)
			if obj == nil {
				t.Fatalf("%s not found in the tests package", shape.name)
			}
			goDesc, err := NewParser().GetTypeDescriptor(types.NewPointer(obj.Type()), nil, nil, nil)
			if err != nil {
				t.Fatalf("parser descriptor: %v", err)
			}
			if got := goDesc.SszCompatFlags & probed; got != shape.flags {
				t.Errorf("go/types front end flags = %b, want %b", got, shape.flags)
			}
		})
	}
}

// A field type hint naming the SSZ type a method-carrying type resolves to on
// its own leaves the type's methods in charge; a hint naming another SSZ type
// describes the field inline. Both front ends decide alike; that both engines
// then reach the methods on the same fields is checked in the harness.
func TestTypeHintOverridesOnlyAnotherType(t *testing.T) {
	const surface = ssztypes.SszCompatFlagFastsszValueMarshaler | ssztypes.SszCompatFlagFastsszUnmarshaler | ssztypes.SszCompatFlagFastsszHashRoot
	want := map[string]ssztypes.SszCompatFlag{"Plain": surface, "Same": surface, "Other": 0, "GridSame": surface, "GridElem": 0, "GridOpen": 0, "OuterSame": surface, "OuterOpen": surface, "OuterList": 0, "AnnList": surface, "LimSame": surface, "LimOther": 0}

	for _, typ := range []reflect.Type{reflect.TypeFor[tests.ProbeHintedWalked](), reflect.TypeFor[tests.ProbeHintedOverride]()} {
		reflDesc, err := ssztypes.NewTypeCache(nil).GetTypeDescriptor(typ, nil, nil, nil)
		if err != nil {
			t.Fatalf("reflect descriptor of %v: %v", typ, err)
		}
		for _, field := range reflDesc.ContainerDesc.Fields {
			if got := field.Type.SszCompatFlags & surface; got != want[field.Name] {
				t.Errorf("reflect front end, %s: flags %b, want %b", field.Name, got, want[field.Name])
			}
		}
	}

	scope := loadTestsPackage(t).Types.Scope()
	parser := NewParser()
	// The generator reads the package's Annotate calls; the parser is handed
	// the one annotation these shapes carry.
	parser.AnnotationResolver = func(typ types.Type) string {
		if named, ok := typ.(*types.Named); ok {
			switch named.Obj().Name() {
			case "ProbeHintedElem":
				return `ssz-size:"4"`
			case "ProbeHintedOuterAnn":
				return `ssz-type:"vector,list" ssz-max:"?,4"`
			case "ProbeHintedLimited":
				return `ssz-max:"4"`
			}
		}
		return ""
	}
	for _, name := range []string{"ProbeHintedWalked", "ProbeHintedOverride"} {
		obj := scope.Lookup(name)
		if obj == nil {
			t.Fatalf("%s not found in the tests package", name)
		}
		goDesc, descErr := parser.GetTypeDescriptor(obj.Type(), nil, nil, nil)
		if descErr != nil {
			t.Fatalf("parser descriptor of %s: %v", name, descErr)
		}
		for _, field := range goDesc.ContainerDesc.Fields {
			if got := field.Type.SszCompatFlags & surface; got != want[field.Name] {
				t.Errorf("go/types front end, %s: flags %b, want %b", field.Name, got, want[field.Name])
			}
		}
	}
}

// The parser reads ssz-max:"empty" as the reflection type cache does: a limit
// of zero on the list or bitlist it reaches, and a refusal anywhere else.
func TestParserEmptyMax(t *testing.T) {
	field := func(typ types.Type) *types.Var {
		return types.NewField(token.NoPos, nil, "Items", typ, false)
	}
	bytesType := types.NewSlice(types.Typ[types.Uint8])

	for tag, limited := range map[string]bool{
		`ssz-max:"empty"`: true,
		`ssz-type:"progressive-list" ssz-max:"empty"`:    true,
		`ssz-type:"bitlist" ssz-max:"empty"`:             true,
		`ssz-type:"progressive-list" ssz-max:"0"`:        false,
		`ssz-type:"progressive-list" ssz-max:"?"`:        false,
		`ssz-type:"progressive-bitlist" ssz-max:"empty"`: true,
	} {
		desc, err := NewParser().GetTypeDescriptor(types.NewStruct([]*types.Var{field(bytesType)}, []string{tag}), nil, nil, nil)
		if err != nil {
			t.Errorf("%s: %v", tag, err)
			continue
		}
		fieldDesc := desc.ContainerDesc.Fields[0].Type
		if got := fieldDesc.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0; got != limited || fieldDesc.Limit != 0 {
			t.Errorf("%s: limited=%v limit=%d, want %v and 0", tag, got, fieldDesc.Limit, limited)
		}
	}

	for tag, want := range map[string]string{
		`ssz-max:"empty" ssz-type:"progressive-list" ssz-size:"1"`:    "cannot be combined with a concrete size",
		`ssz-max:"empty" ssz-type:"progressive-list" dynssz-size:"N"`: "cannot be combined with a concrete size",
		`ssz-max:"empty" ssz-type:"progressive-list" dynssz-max:"N"`:  "cannot be combined with dynssz-max",
		`ssz-max:"empty" ssz-type:"progressive-list" dynssz-max:"0"`:  "cannot be combined with dynssz-max",
		`ssz-max:"empty" ssz-type:"vector" ssz-size:"1"`:              "only applies to lists and bitlists",
		`ssz-max:"?,?,empty" ssz-type:"progressive-list"`:             "only applies to lists and bitlists",
		`ssz-max:"?,empty" ssz-type:"bitlist"`:                        "cannot apply beyond the bitlist dimension",
		`ssz-max:"?,empty" ssz-type:"progressive-bitlist"`:            "cannot apply beyond the bitlist dimension",
	} {
		_, err := NewParser().GetTypeDescriptor(types.NewStruct([]*types.Var{field(bytesType)}, []string{tag}), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", tag, err, want)
		}
	}
}

// An optional or optional-list frames its element, so its descriptor carries
// none of the element type's view methods: the element's descriptor does.
func TestOptionalViewDescriptorFramesElement(t *testing.T) {
	pkg := loadTestsPackage(t)
	lookup := func(name string) types.Type {
		obj := pkg.Types.Scope().Lookup(name)
		if obj == nil {
			t.Fatalf("%s not found", name)
		}
		return obj.Type()
	}

	p := NewParser()
	p.ExtendedTypes = true
	if !p.getDynamicViewMarshalerCompatibility(types.NewPointer(lookup("ViewOptional_Child"))) {
		t.Skip("generated code not present; ViewOptional_Child serves no views")
	}
	desc, err := p.buildTypeDescriptor(lookup("ViewOptional_Walked"), lookup("ViewOptional_WalkedView"), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}

	for _, field := range desc.ContainerDesc.Fields[1:] {
		if field.Type.SszType != ssztypes.SszOptionalListType && field.Type.SszType != ssztypes.SszOptionalType {
			t.Fatalf("%s: ssz type = %v, want an optional", field.Name, field.Type.SszType)
		}
		if flags := field.Type.SszCompatFlags & ssztypes.SszCompatFlagDynamicViewMethods; flags != 0 {
			t.Errorf("%s: descriptor carries view methods %b", field.Name, flags)
		}
		elem := field.Type.ElemDesc
		if elem.GoTypeFlags&ssztypes.GoTypeFlagIsView == 0 || elem.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewMethods == 0 {
			t.Errorf("%s: element go flags = %b, compat flags = %b, want a view with its view methods", field.Name, elem.GoTypeFlags, elem.SszCompatFlags)
		}
	}
}

// A view field that states a limit or a length of its own is described with
// it and without the child's view methods, which bake the child's in. A field
// without tags keeps them.
func TestViewFieldHintsDropViewMethods(t *testing.T) {
	pkg := loadTestsPackage(t)
	lookup := func(name string) types.Type {
		obj := pkg.Types.Scope().Lookup(name)
		if obj == nil {
			t.Fatalf("%s not found", name)
		}
		return obj.Type()
	}

	p := NewParser()
	p.AnnotationResolver = func(typ types.Type) string {
		switch types.TypeString(types.Unalias(typ), (*types.Package).Name) {
		case "tests.ViewHint_List", "tests.ViewHint_ListView":
			return `ssz-max:"4"`
		case "tests.ViewHint_Vec", "tests.ViewHint_VecView":
			return `ssz-size:"4"`
		}
		return ""
	}
	if !p.getDynamicViewMarshalerCompatibility(types.NewPointer(lookup("ViewHint_List"))) {
		t.Skip("generated code not present; ViewHint_List serves no views")
	}
	desc, err := p.buildTypeDescriptor(lookup("ViewHint_Walked"), lookup("ViewHint_WalkedView"), nil, nil, nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}

	fields := desc.ContainerDesc.Fields
	wide, short, plain := fields[0].Type, fields[1].Type, fields[2].Type
	if wide.Limit != 8 || wide.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewMethods != 0 {
		t.Errorf("Wide: limit = %d, compat flags = %b, want limit 8 and no view methods", wide.Limit, wide.SszCompatFlags)
	}
	if short.Len != 2 || short.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewMethods != 0 {
		t.Errorf("Short: length = %d, compat flags = %b, want length 2 and no view methods", short.Len, short.SszCompatFlags)
	}
	if plain.Limit != 4 || plain.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewMethods == 0 {
		t.Errorf("Plain: limit = %d, compat flags = %b, want limit 4 and the view methods", plain.Limit, plain.SszCompatFlags)
	}
}
