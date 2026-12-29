// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package codegen

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pk910/dynamic-ssz/ssztypes"
)

// TestGenerateDecoderUnsupportedType tests that generateDecoder returns an error
// for unsupported SSZ types.
func TestGenerateDecoderUnsupportedType(t *testing.T) {
	desc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Struct,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateEncoderFn: true}

	err := generateDecoder(desc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for unsupported SSZ type, got nil")
	}
}

// TestGenerateDecoderBigIntType tests generateDecoder with BigInt type.
func TestGenerateDecoderBigIntType(t *testing.T) {
	bigIntDesc := &ssztypes.TypeDescriptor{
		Type:         testDummyReflectType,
		SszType:      ssztypes.SszBigIntType,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
		Kind:         reflect.Struct,
		Size:         0,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateEncoderFn: true, ExtendedTypes: true}

	err := generateDecoder(bigIntDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestGenerateDecoderOptionalError tests generateDecoder error propagation for optional types.
func TestGenerateDecoderOptionalError(t *testing.T) {
	unsupportedDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Struct,
	}

	optionalDesc := &ssztypes.TypeDescriptor{
		Type:         testDummyReflectType,
		SszType:      ssztypes.SszOptionalType,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
		Kind:         reflect.Pointer,
		ElemDesc:     unsupportedDesc,
		GoTypeFlags:  ssztypes.GoTypeFlagIsPointer,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateEncoderFn: true, ExtendedTypes: true}

	err := generateDecoder(optionalDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for optional with unsupported inner type")
	}
}

// TestGenerateDecoderDynamicUnmarshaler tests the DynamicUnmarshaler compat flag path.
func TestGenerateDecoderDynamicUnmarshaler(t *testing.T) {
	childDesc := &ssztypes.TypeDescriptor{
		Type:           testDummyReflectType,
		SszType:        ssztypes.SszContainerType,
		Kind:           reflect.Struct,
		Size:           8,
		SszCompatFlags: ssztypes.SszCompatFlagDynamicUnmarshaler,
		ContainerDesc:  &ssztypes.ContainerDescriptor{},
	}

	containerDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "Child", Type: childDesc},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateEncoderFn: true}

	err := generateDecoder(containerDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestGenerateDecoderVectorError tests generateDecoder error for vector with unsupported elements.
func TestGenerateDecoderVectorError(t *testing.T) {
	unsupportedElemDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	vectorDesc := &ssztypes.TypeDescriptor{
		Type:     testDummyArrayReflectType,
		SszType:  ssztypes.SszVectorType,
		Kind:     reflect.Array,
		ElemDesc: unsupportedElemDesc,
		Len:      10,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateEncoderFn: true}

	err := generateDecoder(vectorDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for vector with unsupported element type")
	}
}

// TestGenerateDecoderListError tests generateDecoder error for list with unsupported elements.
func TestGenerateDecoderListError(t *testing.T) {
	unsupportedElemDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	listDesc := &ssztypes.TypeDescriptor{
		Type:         testDummySliceReflectType,
		SszType:      ssztypes.SszListType,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
		Kind:         reflect.Slice,
		ElemDesc:     unsupportedElemDesc,
		Limit:        100,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateEncoderFn: true}

	err := generateDecoder(listDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for list with unsupported element type")
	}
}

// TestGenerateDecoderContainerError tests generateDecoder error propagation for containers.
func TestGenerateDecoderContainerError(t *testing.T) {
	unsupportedFieldDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Struct,
	}

	containerDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "Bad", Type: unsupportedFieldDesc},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateEncoderFn: true}

	err := generateDecoder(containerDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for container with unsupported field type")
	}
}

// TestDecoderVectorWithUnsupportedElement tests error propagation from vector element generation.
func TestDecoderVectorWithUnsupportedElement(t *testing.T) {
	unsupportedElemDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	vectorDesc := &ssztypes.TypeDescriptor{
		Type:     testDummyArrayReflectType,
		SszType:  ssztypes.SszVectorType,
		Kind:     reflect.Array,
		ElemDesc: unsupportedElemDesc,
		Len:      10,
		Size:     10,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(vectorDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for vector with unsupported element type")
	}
}

// TestDecoderListWithUnsupportedElement tests error propagation from list element generation.
func TestDecoderListWithUnsupportedElement(t *testing.T) {
	unsupportedElemDesc := &ssztypes.TypeDescriptor{
		Type:         testDummyReflectType,
		SszType:      ssztypes.SszType(255),
		Kind:         reflect.Uint8,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
	}

	listDesc := &ssztypes.TypeDescriptor{
		Type:         testDummySliceReflectType,
		SszType:      ssztypes.SszListType,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
		Kind:         reflect.Slice,
		ElemDesc:     unsupportedElemDesc,
		Limit:        100,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(listDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for list with unsupported element type")
	}
}

// TestDecoderOptionalWithUnsupportedInner tests error propagation from optional inner type.
func TestDecoderOptionalWithUnsupportedInner(t *testing.T) {
	unsupportedInner := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	optDesc := &ssztypes.TypeDescriptor{
		Type:     testDummyReflectType,
		SszType:  ssztypes.SszOptionalType,
		Kind:     reflect.Pointer,
		ElemDesc: unsupportedInner,
	}

	containerDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "F", Type: optDesc},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true, ExtendedTypes: true}

	err := generateDecoder(containerDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for optional with unsupported inner type")
	}
}

// TestDecoderUnionWithUnsupportedVariant tests error propagation from union variant.
func TestDecoderUnionWithUnsupportedVariant(t *testing.T) {
	unsupportedVariant := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	unionDesc := &ssztypes.TypeDescriptor{
		Type:         testDummyReflectType,
		SszType:      ssztypes.SszCompatibleUnionType,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
		Kind:         reflect.Struct,
		UnionVariants: map[uint8]*ssztypes.TypeDescriptor{
			0: unsupportedVariant,
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(unionDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for union with unsupported variant type")
	}
}

// TestDecoderTypeWrapperSuccess exercises the decoder unmarshalType success
// path for TypeWrapper: getTypeWrapperFieldName returns the data-field name
// via reflection and unmarshalType recurses into the wrapped element.
func TestDecoderTypeWrapperSuccess(t *testing.T) {
	wrapperType := reflect.TypeFor[testWrapperListStruct]()
	itemDesc := &ssztypes.TypeDescriptor{
		Type:    reflect.TypeFor[uint32](),
		SszType: ssztypes.SszUint32Type,
		Kind:    reflect.Uint32,
		Size:    4,
	}
	elemDesc := &ssztypes.TypeDescriptor{
		Type:         wrapperType.Field(0).Type,
		SszType:      ssztypes.SszListType,
		Kind:         reflect.Slice,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
		ElemDesc:     itemDesc,
		Limit:        8,
	}

	wrapperDesc := &ssztypes.TypeDescriptor{
		Type:         wrapperType,
		SszType:      ssztypes.SszTypeWrapperType,
		Kind:         reflect.Struct,
		ElemDesc:     elemDesc,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	if err := generateDecoder(wrapperDesc, codeBuilder, typePrinter, "", options, testSpecSet()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(codeBuilder.String(), "t.Payload") {
		t.Errorf("expected generated decoder to reference t.Payload, got:\n%s", codeBuilder.String())
	}
}

// TestDecoderTypeWrapperWithUnsupportedInner tests error propagation from wrapper inner type.
func TestDecoderTypeWrapperWithUnsupportedInner(t *testing.T) {
	unsupportedInner := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	wrapperDesc := &ssztypes.TypeDescriptor{
		Type:     testDummyReflectType,
		SszType:  ssztypes.SszTypeWrapperType,
		Kind:     reflect.Struct,
		ElemDesc: unsupportedInner,
		Size:     8,
	}

	containerDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "W", Type: wrapperDesc},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(containerDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for wrapper with unsupported inner type")
	}
}

// TestDecoderContainerWithVectorOfUnsupported tests error propagation when a
// container has a vector field whose elements are unsupported.
func TestDecoderContainerWithVectorOfUnsupported(t *testing.T) {
	unsupportedElem := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	vectorField := &ssztypes.TypeDescriptor{
		Type:     testDummyArrayReflectType,
		SszType:  ssztypes.SszVectorType,
		Kind:     reflect.Array,
		ElemDesc: unsupportedElem,
		Len:      4,
		Size:     4,
	}

	containerDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "V", Type: vectorField},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(containerDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for container with vector of unsupported elements")
	}
}

// TestDecoderContainerWithListOfUnsupported tests error propagation when a
// container has a dynamic list field whose elements are unsupported.
func TestDecoderContainerWithListOfUnsupported(t *testing.T) {
	unsupportedElem := &ssztypes.TypeDescriptor{
		Type:         testDummyReflectType,
		SszType:      ssztypes.SszType(255),
		Kind:         reflect.Uint8,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
	}

	listField := &ssztypes.TypeDescriptor{
		Type:         testDummySliceReflectType,
		SszType:      ssztypes.SszListType,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
		Kind:         reflect.Slice,
		ElemDesc:     unsupportedElem,
		Limit:        10,
	}

	containerDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "L", Type: listField},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(containerDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for container with list of unsupported elements")
	}
}

// TestDecoderProgressiveContainerError tests that progressive containers
// properly propagate errors for decoder generation.
func TestDecoderProgressiveContainerError(t *testing.T) {
	unsupportedField := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	desc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszProgressiveContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "F", Type: unsupportedField},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(desc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for progressive container with unsupported field")
	}
}

// TestDecoderProgressiveListError tests that progressive lists properly
// propagate errors for decoder generation.
func TestDecoderProgressiveListError(t *testing.T) {
	unsupportedElemDesc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	listDesc := &ssztypes.TypeDescriptor{
		Type:         testDummySliceReflectType,
		SszType:      ssztypes.SszProgressiveListType,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
		Kind:         reflect.Slice,
		ElemDesc:     unsupportedElemDesc,
		Limit:        100,
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(listDesc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for progressive list with unsupported element type")
	}
}

// TestDecoderNestedContainerUnsupportedField tests that a container with a nested
// container whose field is unsupported propagates the error through two levels.
func TestDecoderNestedContainerUnsupportedField(t *testing.T) {
	unsupportedField := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszType(255),
		Kind:    reflect.Uint8,
	}

	innerContainer := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "Bad", Type: unsupportedField},
			},
		},
	}

	outerContainer := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "Inner", Type: innerContainer},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(outerContainer, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for nested container with unsupported field")
	}
}

// TestDecoderContainerStaticPlusDynamicError tests that a container with a
// static uint32 field and a dynamic unsupported field propagates the error
// from the dynamic field path.
func TestDecoderContainerStaticPlusDynamicError(t *testing.T) {
	staticField := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszUint32Type,
		Kind:    reflect.Uint32,
		Size:    4,
	}

	unsupportedDynField := &ssztypes.TypeDescriptor{
		Type:         testDummyReflectType,
		SszType:      ssztypes.SszType(255),
		Kind:         reflect.Uint8,
		SszTypeFlags: ssztypes.SszTypeFlagIsDynamic,
	}

	desc := &ssztypes.TypeDescriptor{
		Type:    testDummyReflectType,
		SszType: ssztypes.SszContainerType,
		Kind:    reflect.Struct,
		ContainerDesc: &ssztypes.ContainerDescriptor{
			Fields: []ssztypes.FieldDescriptor{
				{Name: "S", Type: staticField},
				{Name: "D", Type: unsupportedDynField},
			},
		},
	}

	codeBuilder := &strings.Builder{}
	typePrinter := NewTypePrinter("test/package")
	options := &CodeGeneratorOptions{CreateDecoderFn: true}

	err := generateDecoder(desc, codeBuilder, typePrinter, "", options, testSpecSet())
	if err == nil {
		t.Error("expected error for container with static + dynamic unsupported field")
	}
}

type genBufInner struct {
	A uint64
	B [4]byte
	C bool
}

type genBufOuter struct {
	X genBufInner
	Y [2]genBufInner
	Z uint16
}

type genBufBig struct {
	R [2049]byte
	A uint64
}

type genBufSpec struct {
	V []byte `ssz-size:"6" dynssz-size:"BUF_SPEC_SIZE"`
	A uint64
}

type genBufCap struct {
	R [2040]byte
	A uint64
}

type genBufNest struct {
	Q uint32
	H ssHolder
}

type genBufArr struct {
	A uint64
	Y [2]genBufInner
}

type genBufDyn struct {
	A uint64
	L []uint8 `ssz-max:"16"`
	B bool
}

type genBufHolder struct {
	S genBufOuter
	L []genBufInner `ssz-max:"4"`
	M []genBufOuter `ssz-max:"2"`
	X genBufCap
	B genBufBig
	D ssHolder
	N genBufNest
	E genBufSpec
	V genBufArr
}

// decoderFunc returns the generated UnmarshalSSZDecoder method of typeName.
func decoderFunc(t *testing.T, code, typeName string) string {
	t.Helper()
	start := strings.Index(code, "func (t *"+typeName+") UnmarshalSSZDecoder(")
	if start < 0 {
		t.Fatalf("no UnmarshalSSZDecoder for %s in:\n%s", typeName, code)
	}
	end := strings.Index(code[start:], "\n}\n")
	return code[start : start+end]
}

// TestGenerateDecoderReadsStaticContainers checks that the streaming decoder
// reads a fixed-size container in one piece and decodes it from those bytes,
// except when it is variable-size, larger than the default stream buffer, has a
// spec-sized field, or holds a type with its own unmarshal methods at any depth.
func TestGenerateDecoderReadsStaticContainers(t *testing.T) {
	generate := func(types ...reflect.Type) string {
		t.Helper()
		opts := make([]CodeGeneratorOption, 0, len(types))
		for _, typ := range types {
			opts = append(opts, WithReflectType(typ, WithCreateDecoderFn()))
		}
		cg := NewCodeGenerator(nil)
		cg.BuildFile("gen_buf.go", opts...)
		files, err := cg.GenerateToMap()
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		return files["gen_buf.go"]
	}
	expect := func(name, code string, want map[string]int) {
		t.Helper()
		for tok, n := range want {
			if got := strings.Count(code, tok); got != n {
				t.Errorf("%s: %d times %q, want %d:\n%s", name, got, tok, n, code)
			}
		}
	}

	// S and each element of M (41 bytes, with nested containers), each element
	// of L (13 bytes), V (34 bytes) and X (exactly 2048 bytes) are read whole, with the bool
	// checked in the buffer code and errors carrying the full path. B is larger
	// than the default stream buffer, D and N hold a child with its own
	// UnmarshalSSZ, E has a spec-sized field and genBufDyn is variable-size, so
	// they are read per field.
	code := generate(reflect.TypeFor[genBufHolder](), reflect.TypeFor[genBufDyn]())
	expect("dynamic", decoderFunc(t, code, "genBufDyn"), map[string]int{"dec.DecodeBytesBuf(": 0})
	holder := decoderFunc(t, code, "genBufHolder")
	expect("holder", holder, map[string]int{
		"dec.DecodeBytesBuf(41)":                             2,
		"dec.DecodeBytesBuf(13)":                             1,
		"dec.DecodeBytesBuf(2048)":                           1,
		"dec.DecodeBytesBuf(34)":                             1,
		"dec.DecodeBytesBuf(":                                5,
		`return sszutils.ErrorWithPath(err, "S")`:            1,
		`return sszutils.ErrorWithPathf(err, "M[%d]", idx1)`: 1,
		`"M[%d].Y[%d].C", idx1, idx2)`:                       1,
		"dec.DecodeBool()":                                   0,
		".R[:2049]); err != nil":                             1,
		"sszutils.DecodeDelegateBuffer(dec, 8)":              2,
		".V[:int(expr0)]); err != nil":                       1,
		`sszutils.ErrInvalidBoolValueFn(), "S.X.C"`:          1,
		`sszutils.ErrInvalidBoolValueFn(), "S.Y[%d].C"`:      1,
		`sszutils.ErrInvalidBoolValueFn(), "L[%d].C"`:        1,
	})

	// With the inner type generated too, S, M and V hand it to its static
	// unmarshaler and are no longer read whole; the inner type reads itself in
	// one piece.
	code = generate(reflect.TypeFor[genBufHolder](), reflect.TypeFor[genBufInner]())
	expect("holder with inner", decoderFunc(t, code, "genBufHolder"), map[string]int{
		"dec.DecodeBytesBuf(41)":   0,
		"dec.DecodeBytesBuf(34)":   0,
		"dec.DecodeBytesBuf(2048)": 1,
		".X.UnmarshalSSZ(buf)":     2,
	})
	expect("inner", decoderFunc(t, code, "genBufInner"), map[string]int{
		"dec.DecodeBytesBuf(13)":                1,
		`sszutils.ErrInvalidBoolValueFn(), "C"`: 1,
	})
}

// decDepthC and decDepthD hold each other and use no spec value, so they have
// static unmarshalers. decDepthD is generated without a streaming decoder.
type decDepthC struct {
	D []*decDepthD `ssz-max:"2"`
}

type decDepthD struct {
	C []*decDepthC `ssz-max:"2"`
}

// decDepthA and decDepthB hold each other. decDepthB reads a spec value and
// is generated without a streaming decoder.
type decDepthA struct {
	B []*decDepthB `ssz-max:"2"`
}

type decDepthB struct {
	A []*decDepthA `ssz-max:"2"`
	S []byte       `ssz-size:"4" dynssz-size:"DEC_DEPTH_SIZE"`
}

type decDepthAView struct {
	B []*decDepthBView `ssz-max:"2"`
}

type decDepthBView struct {
	A []*decDepthAView `ssz-max:"2"`
	S []byte           `ssz-size:"4" dynssz-size:"DEC_DEPTH_SIZE"`
}

// A streaming decoder that hands a type on its cycle to the type's buffer
// method passes the nesting depth on with it, whichever buffer method it is.
func TestDecoderBufferDelegateCarriesDepth(t *testing.T) {
	generate := func(t *testing.T, opts ...CodeGeneratorOption) string {
		t.Helper()
		cg := NewCodeGenerator(nil)
		cg.BuildFile("gen_depth.go", opts...)
		files, err := cg.GenerateToMap()
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		return files["gen_depth.go"]
	}

	t.Run("Static", func(t *testing.T) {
		code := generate(t,
			WithReflectType(reflect.TypeFor[decDepthC](), WithCreateDecoderFn()),
			WithReflectType(reflect.TypeFor[decDepthD]()))
		if !strings.Contains(code, "} else if err = val2.unmarshalSSZAtDepth(buf, depth+1); err != nil {") {
			t.Errorf("static unmarshaler is not reached through its depth twin:\n%s", code)
		}
	})

	t.Run("Dynamic", func(t *testing.T) {
		code := generate(t,
			WithReflectType(reflect.TypeFor[decDepthA](), WithCreateDecoderFn()),
			WithReflectType(reflect.TypeFor[decDepthB]()))
		if !strings.Contains(code, "} else if err = val2.unmarshalSSZDynAtDepth(ds, buf, depth+1); err != nil {") {
			t.Errorf("spec-aware unmarshaler is not reached through its depth twin:\n%s", code)
		}
	})

	t.Run("View", func(t *testing.T) {
		code := generate(t,
			WithReflectType(reflect.TypeFor[decDepthA](), WithCreateDecoderFn(), WithReflectViewTypes(reflect.TypeFor[decDepthAView]())),
			WithReflectType(reflect.TypeFor[decDepthB](), WithReflectViewTypes(reflect.TypeFor[decDepthBView]())))
		if !strings.Contains(code, "} else if viewFn := val2.unmarshalSSZDynViewAtDepth((*decDepthBView)(nil), depth+1); viewFn != nil {") {
			t.Errorf("view unmarshaler is not reached through its depth twin:\n%s", code)
		}
	})
}
