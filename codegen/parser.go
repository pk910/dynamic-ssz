// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package codegen

import (
	"fmt"
	"go/types"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

const (
	typeNameByte      = "byte"
	typeNameError     = "error"
	typeNameInt       = "int"
	typeNameByteSlice = "[]byte"
	typeNameString    = "string"
	typeNameTime      = "Time"
	pkgPathTime       = "time"
	pkgPathDynssz     = "github.com/pk910/dynamic-ssz"
)

var (
	byteType = types.Typ[types.Uint8]
)

const (
	pkgPathBig               = "math/big"
	typeNameExternalInt      = "Int"
	typeNameHashWalkerParam  = "HashWalkerParam"
	typeNameSizedWalkerParam = "SizedWalkerParam"
)

// hashWalkerMethods lists the methods of sszutils.HashWalker by name with their
// signature keys (see goTypeKey). It is spelled out rather than derived from
// reflect.Type.Method: any reachable call to that method makes the linker keep
// every exported method of every type in the program, which costs a consumer
// binary around a megabyte. TestParserWalkerParameterAcceptsHashWalker checks
// it against the interface, so a changed walker fails the test rather than
// the generator.
var hashWalkerMethods = map[string]string{
	"Append":                               "func([]uint8)()",
	"AppendBool":                           "func(bool)()",
	"AppendBytes32":                        "func([]uint8)()",
	"AppendUint16":                         "func(uint16)()",
	"AppendUint32":                         "func(uint32)()",
	"AppendUint64":                         "func(uint64)()",
	"AppendUint8":                          "func(uint8)()",
	"ChunkSize":                            "func()(int)",
	"Collapse":                             "func()()",
	"CurrentIndex":                         "func()(int)",
	"FillUpTo32":                           "func()()",
	"Hash":                                 "func()([]uint8)",
	"HashErr":                              "func()(error)",
	"HashRoot":                             "func()([32]uint8,error)",
	"HashRootTo":                           "func([]uint8)([]uint8,error)",
	"Index":                                "func()(int)",
	"Merkleize":                            "func(int)()",
	"MerkleizeProgressive":                 "func(int)()",
	"MerkleizeProgressiveWithActiveFields": "func(int,[]uint8)()",
	"MerkleizeProgressiveWithMixin":        "func(int,uint64)()",
	"MerkleizeWithMixin":                   "func(int,uint64,uint64)()",
	"PutBitlist":                           "func([]uint8,uint64)()",
	"PutBool":                              "func(bool)()",
	"PutBytes":                             "func([]uint8)()",
	"PutProgressiveBitlist":                "func([]uint8)()",
	"PutUint16":                            "func(uint16)()",
	"PutUint32":                            "func(uint32)()",
	"PutUint64":                            "func(uint64)()",
	"PutUint64Array":                       "func([]uint64,...uint64)()",
	"PutUint8":                             "func(uint8)()",
	"StartTree":                            "func(github.com/pk910/dynamic-ssz/sszutils.TreeType)(int)",
	"WithTemp":                             "func(func([]uint8)([]uint8))()",
}

// goTypeKey spells a go/types type the way reflectTypeKey (in the tests)
// spells the same reflect type; a type of a kind the walker never uses gets a
// key of its own that matches nothing.
func goTypeKey(t types.Type) string {
	switch t := types.Unalias(t).(type) {
	case *types.Pointer:
		return "*" + goTypeKey(t.Elem())
	case *types.Slice:
		return "[]" + goTypeKey(t.Elem())
	case *types.Array:
		return fmt.Sprintf("[%d]%s", t.Len(), goTypeKey(t.Elem()))
	case *types.Signature:
		params := make([]string, t.Params().Len())
		for i := range params {
			params[i] = goTypeKey(t.Params().At(i).Type())
			if t.Variadic() && i == len(params)-1 {
				params[i] = "..." + params[i][2:]
			}
		}
		results := make([]string, t.Results().Len())
		for i := range results {
			results[i] = goTypeKey(t.Results().At(i).Type())
		}
		return "func(" + strings.Join(params, ",") + ")(" + strings.Join(results, ",") + ")"
	case *types.Named:
		if t.Obj().Pkg() == nil {
			return t.Obj().Name()
		}
		return t.Obj().Pkg().Path() + "." + t.Obj().Name()
	case *types.Basic:
		return types.Typ[t.Kind()].Name()
	default:
		return "<" + t.String() + ">"
	}
}

// CodegenInfo contains type information specific to code generation from go/types analysis.
//
// This structure bridges the gap between compile-time type analysis (using go/types)
// and runtime code generation. It stores type information that was obtained through
// static analysis rather than runtime reflection, enabling more sophisticated
// code generation scenarios.
//
// Fields:
//   - Type: The types.Type from go/types package representing the analyzed type
//   - SchemaType: The types.Type representing the schema structure (may differ from Type for view descriptors)
//
// This information is embedded in TypeDescriptor.CodegenInfo to provide access
// to compile-time type information during code generation.
type CodegenInfo struct {
	Type       types.Type
	SchemaType types.Type
}

// parserHintedVariant is a cached descriptor for a (type pair, hints)
// combination; the descriptor is a pure function of both plus the parser
// configuration, so identical hints always yield an identical descriptor.
type parserHintedVariant struct {
	desc         *ssztypes.TypeDescriptor
	typeHints    []ssztypes.SszTypeHint
	sizeHints    []ssztypes.SszSizeHint
	maxSizeHints []ssztypes.SszMaxSizeHint
}

func (v *parserHintedVariant) matchesHints(typeHints []ssztypes.SszTypeHint, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint) bool {
	return slices.Equal(v.typeHints, typeHints) && slices.Equal(v.sizeHints, sizeHints) && slices.Equal(v.maxSizeHints, maxSizeHints)
}

// parserBuildEntry records a descriptor whose subtree is still being built, so
// a reference that returns to it can be recognised as a recursive cycle.
//
// Entries are matched on hints for the same reason the hinted cache is: one
// type pair can be under construction as several descriptors at once (a view
// builds the data type against a schema type, and hinted references build their
// own variants), and only the entry a reference actually returns to closes a
// cycle.
type parserBuildEntry struct {
	desc         *ssztypes.TypeDescriptor
	depth        int
	typeHints    []ssztypes.SszTypeHint
	sizeHints    []ssztypes.SszSizeHint
	maxSizeHints []ssztypes.SszMaxSizeHint
}

func (e *parserBuildEntry) matchesHints(typeHints []ssztypes.SszTypeHint, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint) bool {
	return slices.Equal(e.typeHints, typeHints) && slices.Equal(e.sizeHints, sizeHints) && slices.Equal(e.maxSizeHints, maxSizeHints)
}

// parserPendingKey records a cache insertion of the current top-level build so
// a failed build can purge it and a recursive one can fix up its flags.
type parserPendingKey struct {
	key    string
	hinted bool
	desc   *ssztypes.TypeDescriptor
}

// Parser provides compile-time type analysis for SSZ code generation.
//
// The Parser analyzes Go types using the go/types package to create TypeDescriptors
// suitable for code generation. Unlike runtime reflection, this approach can analyze
// types that may not be available at runtime and provides richer type information
// for complex code generation scenarios.
//
// Key capabilities:
//   - Compile-time type analysis using go/types
//   - SSZ type inference and validation
//   - Struct tag parsing for SSZ annotations
//   - Interface compatibility checking
//   - Type descriptor caching for performance
//
// The parser handles all SSZ-compatible types including basic types, containers,
// vectors, lists, and custom types like unions and type wrappers.
//
// Fields:
//   - cache: Type descriptor cache to avoid recomputing analysis for the same types
type Parser struct {
	cache         map[string]*ssztypes.TypeDescriptor
	CompatFlags   map[string]ssztypes.SszCompatFlag
	ExtendedTypes bool

	// building tracks descriptors currently under construction, keyed like the
	// cache and mapped to the variable-length nesting depth at which each build
	// started. dynDepth is the current such depth: it only increases while
	// descending into the element of a variable-length collection (list,
	// progressive list, optional, optional-list), which forms a legal recursion
	// boundary. A cycle re-entered without crossing one of these is an infinite
	// (non-serializable) static type and is rejected. Parsing is single-threaded,
	// so plain fields are safe.
	building map[string][]*parserBuildEntry
	// buildingTypes counts the pointer-stripped Go types with a build in
	// flight, so a fully-delegated type can tell whether its structure closes
	// a cycle with one of them.
	buildingTypes map[types.Type]int
	dynDepth      int

	// hintedCache caches builds with external hints, matched by exact hint
	// equality: the same (type pair, hints) combination recurs across every
	// container referencing the type.
	hintedCache map[string][]*parserHintedVariant

	// recursion is set when a build hands out an in-progress descriptor to close
	// a legal cycle; the top-level entry then re-derives the child-propagated
	// flags over the completed graph. pendingKeys records the cache insertions
	// of the current top-level build so a failed build can purge them — the
	// plain cache is populated before a descriptor is built, so entries from a
	// failed build are incomplete and must not be served later.
	recursion   bool
	pendingKeys []parserPendingKey

	// AnnotationResolver returns the merged ssz annotation tag for a type (or "").
	// It lets the parser read a referenced, fully-delegated type's ssz-static
	// declaration so its subtree need not be traversed or validated.
	AnnotationResolver func(types.Type) string

	// NoDelegation disables the shallow-build shortcut for fully-delegated
	// ssz-static types, forcing their subtree to be traversed. Code generated
	// without dynamic expressions must never call a delegated *Dyn method, so
	// such a type is inlined from its structure instead — which requires the
	// traversed descriptor.
	NoDelegation bool
}

// NewParser creates a new compile-time type parser for code generation.
//
// The parser is initialized with an empty cache and is ready to analyze types
// using the go/types package. The parser can be reused across multiple type
// analysis operations to benefit from caching.
//
// Returns:
//   - *Parser: A new parser instance ready for type analysis
//
// Example:
//
//	parser := NewParser()
//	desc, err := parser.GetTypeDescriptor(myGoType, nil, nil, nil)
//	if err != nil {
//	    log.Fatal("Type analysis failed:", err)
//	}
func NewParser() *Parser {
	return &Parser{
		cache:       make(map[string]*ssztypes.TypeDescriptor),
		CompatFlags: map[string]ssztypes.SszCompatFlag{},
		building:    make(map[string][]*parserBuildEntry),
		hintedCache: make(map[string][]*parserHintedVariant),

		buildingTypes: make(map[types.Type]int),
	}
}

// purgePending drops the cache entries recorded from index from on: they were
// built against an abandoned graph. Hinted variants appended during a build sit
// at their list's tail, so reverse order pops them correctly.
func (p *Parser) purgePending(from int) {
	for i := len(p.pendingKeys) - 1; i >= from; i-- {
		pending := p.pendingKeys[i]
		if !pending.hinted {
			delete(p.cache, pending.key)
			continue
		}
		variants := p.hintedCache[pending.key]
		if len(variants) <= 1 {
			delete(p.hintedCache, pending.key)
		} else {
			p.hintedCache[pending.key] = variants[:len(variants)-1]
		}
	}
	p.pendingKeys = p.pendingKeys[:from]
}

// basicShape reports the Go kind, SSZ type and byte width of a type whose
// underlying type is an SSZ basic value, or a zero width for any other type.
// Signed and floating values are basic only where extended types are enabled,
// as the reflection type cache reads them.
func basicShape(t types.Type, extended bool) (reflect.Kind, ssztypes.SszType, int64) {
	b, ok := types.Unalias(t).Underlying().(*types.Basic)
	if !ok {
		return reflect.Invalid, ssztypes.SszUnspecifiedType, 0
	}
	switch b.Kind() {
	case types.Bool:
		return reflect.Bool, ssztypes.SszBoolType, 1
	case types.Uint8:
		return reflect.Uint8, ssztypes.SszUint8Type, 1
	case types.Uint16:
		return reflect.Uint16, ssztypes.SszUint16Type, 2
	case types.Uint32:
		return reflect.Uint32, ssztypes.SszUint32Type, 4
	case types.Uint64:
		return reflect.Uint64, ssztypes.SszUint64Type, 8
	default:
		// Anything else is basic only as an extended type, below.
	}
	if !extended {
		return reflect.Invalid, ssztypes.SszUnspecifiedType, 0
	}
	switch b.Kind() {
	case types.Int8:
		return reflect.Int8, ssztypes.SszInt8Type, 1
	case types.Int16:
		return reflect.Int16, ssztypes.SszInt16Type, 2
	case types.Int32:
		return reflect.Int32, ssztypes.SszInt32Type, 4
	case types.Int64:
		return reflect.Int64, ssztypes.SszInt64Type, 8
	case types.Float32:
		return reflect.Float32, ssztypes.SszFloat32Type, 4
	case types.Float64:
		return reflect.Float64, ssztypes.SszFloat64Type, 8
	default:
		return reflect.Invalid, ssztypes.SszUnspecifiedType, 0
	}
}

// sszBasicWidth returns the byte width of a basic SSZ type, or zero for any
// other type. Signed and floating values are basic only where extended types
// are enabled.
func sszBasicWidth(t ssztypes.SszType, extended bool) int64 {
	switch t {
	case ssztypes.SszBoolType, ssztypes.SszUint8Type:
		return 1
	case ssztypes.SszUint16Type:
		return 2
	case ssztypes.SszUint32Type:
		return 4
	case ssztypes.SszUint64Type:
		return 8
	case ssztypes.SszUint128Type:
		return 16
	case ssztypes.SszUint256Type:
		return 32
	default:
		// Anything else is basic only as an extended type, below.
	}
	if !extended {
		return 0
	}
	switch t {
	case ssztypes.SszInt8Type:
		return 1
	case ssztypes.SszInt16Type:
		return 2
	case ssztypes.SszInt32Type, ssztypes.SszFloat32Type:
		return 4
	case ssztypes.SszInt64Type, ssztypes.SszFloat64Type:
		return 8
	default:
		return 0
	}
}

// goKind reports the reflect kind of a Go type, for the shapes a shallow
// descriptor can carry.
func goKind(t types.Type) reflect.Kind {
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Array:
		return reflect.Array
	case *types.Slice:
		return reflect.Slice
	case *types.Struct:
		return reflect.Struct
	case *types.Basic:
		if u.Kind() == types.String {
			return reflect.String
		}
	}
	return reflect.Invalid
}

// delegateShape reports the SSZ shape a fully-delegated type declares: the
// ssz-type of its annotation when it names a basic type, otherwise its own Go
// kind. A width of zero means the type states no basic shape, so its size is
// resolved at run time through its own sizer.
//
// The kind is always the Go kind, as the reflection type cache keeps it: the
// emitters choose their element fast paths by kind, and a declared width does
// not make a Go array a uint64. A delegated type is never traversed, in either
// front end, so neither applies the representability and extended-type rules
// that a traversed type passes; its own methods own its encoding, and the
// shape only says how a scope packs and pads it.
func (p *Parser) delegateShape(annotation string, t types.Type) (shallowShape, error) {
	kind, sszType, size := basicShape(t, true)
	shape := shallowShape{kind: kind, sszType: sszType, size: size}
	typeHints, sizeHints, _, err := ssztypes.ParseTags(annotation)
	if err != nil {
		return shape, err
	}
	shape.sizeExpr = len(sizeHints) > 0 && sizeHints[0].Expr != ""
	if len(typeHints) == 0 || typeHints[0].Type == ssztypes.SszUnspecifiedType {
		return shape, nil
	}
	if shape.kind == reflect.Invalid {
		shape.kind = goKind(t)
	}
	shape.sszType = typeHints[0].Type
	if width := sszBasicWidth(shape.sszType, true); width > 0 {
		shape.size = width
		return shape, nil
	}
	// Any other declared type keeps its identity: a custom type packs like the
	// basic type its width matches, which the emitters decide from that width.
	// The reflection type cache reads the width from an ssz-size annotation
	// when there is one and from the type's own sizer otherwise; only the
	// annotation is available here. The ssz-size of a custom type, of a
	// bitvector and of a vector of bytes counts bytes; that of any other vector
	// counts its items and a bit size counts bits, so those widths are left to
	// the sizer.
	shape.size = 0
	byteWidth := shape.sszType == ssztypes.SszCustomType || shape.sszType == ssztypes.SszBitvectorType ||
		(shape.sszType == ssztypes.SszVectorType && isByteSequence(t))
	if byteWidth && len(sizeHints) > 0 && sizeHints[0].Size > 0 && !sizeHints[0].Bits {
		shape.size = sizeHints[0].Size
	}
	return shape, nil
}

// isByteSequence reports whether a Go type is a slice or array of bytes.
func isByteSequence(t types.Type) bool {
	var elem types.Type
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Slice:
		elem = u.Elem()
	case *types.Array:
		elem = u.Elem()
	default:
		return false
	}
	basic, ok := types.Unalias(elem).Underlying().(*types.Basic)

	return ok && basic.Kind() == types.Uint8
}

// isStaticWrapper reports whether an annotation declares a fixed-size wrapper. It
// packs as its content does, so it is described with it.
func isStaticWrapper(annotation string) bool {
	typeHints, _, _, err := ssztypes.ParseTags(annotation)
	return err == nil && len(typeHints) > 0 && typeHints[0].Type == ssztypes.SszTypeWrapperType &&
		strings.Contains(annotation, staticTrueDeclaration)
}

// shallowShape is what a delegated type's annotation says about the value:
// its Go kind, the SSZ type it declares, the width it declares, and whether
// that width comes from a spec expression rather than a literal.
type shallowShape struct {
	kind     reflect.Kind
	sszType  ssztypes.SszType
	size     int64
	sizeExpr bool
}

// derefGoType strips aliases and pointers from t.
func derefGoType(t types.Type) types.Type {
	for {
		t = types.Unalias(t)
		ptr, ok := t.(*types.Pointer)
		if !ok {
			return t
		}
		t = ptr.Elem()
	}
}

// cycleWith returns a named type with a build in flight that the structure
// below t (its SSZ-visible struct fields and collection elements, through
// pointers) reaches, or nil. References back to t itself do not count: a
// cycle that stays within t is the business of t's own methods. Unnamed
// collections are the path between named types, not members of a cycle.
func (p *Parser) cycleWith(t types.Type) types.Type {
	root := derefGoType(t)
	seen := map[types.Type]bool{root: true}
	var walk func(t types.Type) types.Type
	walk = func(t types.Type) types.Type {
		t = derefGoType(t)
		if seen[t] {
			return nil
		}
		if _, named := t.(*types.Named); named && p.buildingTypes[t] > 0 {
			return t
		}
		seen[t] = true
		return p.cycleBelow(t, walk)
	}
	return p.cycleBelow(root, walk)
}

// cycleBelow applies walk to the SSZ-visible fields or element of t and
// returns the first type it reports.
func (p *Parser) cycleBelow(t types.Type, walk func(types.Type) types.Type) types.Type {
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for i := 0; i < u.NumFields(); i++ {
			f := u.Field(i)
			if !f.Exported() || f.Name() == "_" || ssztypes.IsSszExcluded(reflect.StructTag(u.Tag(i))) {
				continue
			}
			if hit := walk(f.Type()); hit != nil {
				return hit
			}
		}
	case *types.Slice:
		return walk(u.Elem())
	case *types.Array:
		return walk(u.Elem())
	}
	return nil
}

// GetTypeDescriptor analyzes a Go type and creates an SSZ type descriptor for code generation.
//
// This method is the main entry point for type analysis. It examines the provided
// go/types.Type and creates a comprehensive TypeDescriptor containing all information
// needed for SSZ code generation, including size calculations, encoding strategies,
// and interface compatibility.
//
// The analysis process includes:
//   - Type structure examination and validation
//   - SSZ type inference and mapping
//   - Size and constraint analysis from hints
//   - Interface compatibility checking
//   - Nested type analysis for containers and collections
//
// Parameters:
//   - typ: The go/types.Type to analyze
//   - typeHints: Optional hints for explicit SSZ type mapping
//   - sizeHints: Optional size constraints and expressions
//   - maxSizeHints: Optional maximum size limits for variable-length types
//
// Returns:
//   - *ssztypes.TypeDescriptor: Complete type descriptor for code generation
//   - error: An error if the type is incompatible with SSZ or analysis fails
//
// Example:
//
//	parser := NewParser()
//	typeHints := []ssztypes.SszTypeHint{{Type: ssztypes.SszListType}}
//	sizeHints := []ssztypes.SszSizeHint{{Size: 1024}}
//
//	desc, err := parser.GetTypeDescriptor(structType, typeHints, sizeHints, nil)
//	if err != nil {
//	    return fmt.Errorf("failed to analyze type: %w", err)
//	}
func (p *Parser) GetTypeDescriptor(typ types.Type, typeHints []ssztypes.SszTypeHint, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint) (*ssztypes.TypeDescriptor, error) {
	// When no view descriptor is used, runtime and schema types are the same
	return p.GetTypeDescriptorWithSchema(typ, typ, typeHints, sizeHints, maxSizeHints)
}

// GetTypeDescriptorWithSchema analyzes Go types and creates an SSZ type descriptor with separate schema and data types.
//
// This method supports fork-dependent SSZ schemas (view descriptors) where the schema type
// defines the SSZ layout while the data type holds the actual data. This allows different
// SSZ serializations of the same data based on the schema provided.
//
// When dataType == schemaType, this behaves identically to GetTypeDescriptor.
// When they differ, the descriptor is built using schema's field definitions (names, tags,
// order) but code generation targets the data type's fields.
//
// Parameters:
//   - dataType: The types.Type where actual data lives (runtime type)
//   - schemaType: The types.Type that defines SSZ layout (field order, tags, limits)
//   - typeHints: Optional hints for explicit SSZ type mapping
//   - sizeHints: Optional size constraints and expressions
//   - maxSizeHints: Optional maximum size limits for variable-length types
//
// Returns:
//   - *ssztypes.TypeDescriptor: Complete type descriptor for code generation
//   - error: An error if the type is incompatible with SSZ or analysis fails
func (p *Parser) GetTypeDescriptorWithSchema(dataType, schemaType types.Type, typeHints []ssztypes.SszTypeHint, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint) (*ssztypes.TypeDescriptor, error) {
	// This is the top-level entry of a descriptor build (nested builds recurse
	// through buildTypeDescriptor directly); recursion bookkeeping is scoped here.
	p.recursion = false
	p.pendingKeys = p.pendingKeys[:0]

	desc, err := p.buildTypeDescriptor(dataType, schemaType, typeHints, sizeHints, maxSizeHints)
	if err != nil {
		// The plain cache is populated before a descriptor is built, so a failed
		// build leaves incomplete entries behind; purge everything cached on the
		// way. Hinted variants appended during this build sit at their list's
		// tail, so reverse order pops them correctly.
		p.purgePending(0)
		return nil, err
	}

	// A build that involved a recursive cycle has descriptors that read
	// in-progress children; re-derive the child-propagated flags of every
	// descriptor it cached now that the graph is complete. Non-recursive
	// builds are already exact.
	if p.recursion {
		built := make([]*ssztypes.TypeDescriptor, 0, len(p.pendingKeys))
		for _, pending := range p.pendingKeys {
			built = append(built, pending.desc)
		}
		ssztypes.FixupRecursiveFlags(built...)
	}

	return desc, nil
}

func (p *Parser) getCompatFlag(dataType, schemaType types.Type) ssztypes.SszCompatFlag {
	typeName := dataType.String()
	if dataType != schemaType {
		typeName = fmt.Sprintf("%v|%v", dataType.String(), schemaType.String())
	}
	return p.CompatFlags[typeName]
}

// detectCompatFlags records which SSZ delegation interfaces the type implements,
// checking both the value and pointer forms. Every method the type carries is
// recorded: no spec value resolves at generation time, so whether a static
// method may answer is decided by the emitters from the expression flags.
func (p *Parser) detectCompatFlags(desc *ssztypes.TypeDescriptor, originalType, innerDataType, innerSchemaType types.Type) {
	otherType := originalType
	if ptr, ok := otherType.(*types.Pointer); ok {
		otherType = ptr.Elem()
	} else {
		otherType = types.NewPointer(otherType)
	}

	desc.SszCompatFlags |= p.getFastsszCompatFlags(originalType) | p.getFastsszCompatFlags(otherType)
	if p.getFastsszHashCompatibility(originalType) || p.getFastsszHashCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagFastsszHashRoot
	}
	if p.getHashTreeRootWithCompatibility(originalType) || p.getHashTreeRootWithCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagFastsszHashRootWith
		// A method cannot lay out chunks of a size its walker interface does
		// not report.
		if !p.getSizedHashTreeRootWithCompatibility(originalType) && !p.getSizedHashTreeRootWithCompatibility(otherType) {
			desc.SszCompatFlags |= ssztypes.SszCompatFlagFixedChunkHashRootWith
		}
	}

	// Check for dynamic interface implementations
	if p.getDynamicMarshalerCompatibility(originalType) || p.getDynamicMarshalerCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicMarshaler
	}
	if p.getDynamicUnmarshalerCompatibility(originalType) || p.getDynamicUnmarshalerCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicUnmarshaler
	}
	if p.getDynamicEncoderCompatibility(originalType) || p.getDynamicEncoderCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicEncoder
	}
	if p.getDynamicDecoderCompatibility(originalType) || p.getDynamicDecoderCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicDecoder
	}
	if p.getDynamicSizerCompatibility(originalType) || p.getDynamicSizerCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicSizer
	}
	if p.getDynamicHashRootCompatibility(originalType) || p.getDynamicHashRootCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicHashRoot
	}

	// Check for dynamic view interface implementations (for fork-dependent SSZ schemas)
	if p.getDynamicViewMarshalerCompatibility(originalType) || p.getDynamicViewMarshalerCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicViewMarshaler
	}
	if p.getDynamicViewUnmarshalerCompatibility(originalType) || p.getDynamicViewUnmarshalerCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicViewUnmarshaler
	}
	if p.getDynamicViewEncoderCompatibility(originalType) || p.getDynamicViewEncoderCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicViewEncoder
	}
	if p.getDynamicViewDecoderCompatibility(originalType) || p.getDynamicViewDecoderCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicViewDecoder
	}
	if p.getDynamicViewSizerCompatibility(originalType) || p.getDynamicViewSizerCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicViewSizer
	}
	if p.getDynamicViewHashRootCompatibility(originalType) || p.getDynamicViewHashRootCompatibility(otherType) {
		desc.SszCompatFlags |= ssztypes.SszCompatFlagDynamicViewHashRoot
	}

	desc.SszCompatFlags |= p.getCompatFlag(innerDataType, innerSchemaType)
}

// fullyDelegatesSSZ reports whether the type implements the complete set of
// dynamic SSZ operation interfaces (marshal, unmarshal, size, hash-tree-root),
// checking both value and pointer forms. Such a type handles every operation in
// its own generated code, so a reference to it need not be traversed.
func (p *Parser) fullyDelegatesSSZ(t types.Type) bool {
	other := t
	if ptr, ok := other.(*types.Pointer); ok {
		other = ptr.Elem()
	} else {
		other = types.NewPointer(other)
	}
	any2 := func(f func(types.Type) bool) bool { return f(t) || f(other) }
	return (any2(p.getDynamicMarshalerCompatibility) || any2(p.getDynamicEncoderCompatibility)) &&
		(any2(p.getDynamicUnmarshalerCompatibility) || any2(p.getDynamicDecoderCompatibility)) &&
		any2(p.getDynamicSizerCompatibility) &&
		any2(p.getDynamicHashRootCompatibility)
}

// fullyDelegatesSSZView reports whether the type implements the complete set
// of dynamic view SSZ operation interfaces, checking both value and pointer
// forms. A view of such a type is handled by the type's own view methods, so
// the pairing need not be traversed.
func (p *Parser) fullyDelegatesSSZView(t types.Type) bool {
	other := t
	if ptr, ok := other.(*types.Pointer); ok {
		other = ptr.Elem()
	} else {
		other = types.NewPointer(other)
	}
	any2 := func(f func(types.Type) bool) bool { return f(t) || f(other) }
	return (any2(p.getDynamicViewMarshalerCompatibility) || any2(p.getDynamicViewEncoderCompatibility)) &&
		(any2(p.getDynamicViewUnmarshalerCompatibility) || any2(p.getDynamicViewDecoderCompatibility)) &&
		any2(p.getDynamicViewSizerCompatibility) &&
		any2(p.getDynamicViewHashRootCompatibility)
}

// goKind maps an underlying go/types type to the reflect kind the descriptor
// records; a kind SSZ cannot represent (or an extended one while extended
// types are off) is invalid.
func (p *Parser) goKind(underlying types.Type) reflect.Kind {
	switch t := underlying.(type) {
	case *types.Basic:
		switch t.Kind() {
		case types.Bool:
			return reflect.Bool
		case types.Uint8:
			return reflect.Uint8
		case types.Uint16:
			return reflect.Uint16
		case types.Uint32:
			return reflect.Uint32
		case types.Uint64:
			return reflect.Uint64
		case types.String:
			return reflect.String
		default:
		}
		if p.ExtendedTypes {
			switch t.Kind() {
			case types.Int8:
				return reflect.Int8
			case types.Int16:
				return reflect.Int16
			case types.Int32:
				return reflect.Int32
			case types.Int64:
				return reflect.Int64
			case types.Float32:
				return reflect.Float32
			case types.Float64:
				return reflect.Float64
			default:
			}
		}
	case *types.Array:
		return reflect.Array
	case *types.Slice:
		return reflect.Slice
	case *types.Struct:
		return reflect.Struct
	}
	return reflect.Invalid
}

// hintsMatchDefault reports whether a reference's type hints name, dimension
// by dimension, the SSZ types the Go type and its element types resolve to on
// their own, as the reflection type cache decides it, with the type's own
// annotation in force. Below the type, the hints in force are what that
// annotation passes down; an element type's own annotation takes over only
// where the inherited hints are consistent with it, as the descriptor build
// applies it. Otherwise a dimension resolves to the kind. An open dimension
// names its own. A hint past the last element type names nothing the type
// has.
func (p *Parser) hintsMatchDefault(schemaType types.Type, typeHints []ssztypes.SszTypeHint) bool {
	t := schemaType
	var inForceTypes []ssztypes.SszTypeHint
	var inForceSizes []ssztypes.SszSizeHint
	var inForceMax []ssztypes.SszMaxSizeHint
	for i, hint := range typeHints {
		if t != nil {
			t = types.Unalias(t)
			for {
				ptr, ok := t.Underlying().(*types.Pointer)
				if !ok {
					break
				}
				t = types.Unalias(ptr.Elem())
			}
			if p.AnnotationResolver != nil {
				if tag := p.AnnotationResolver(t); tag != "" {
					annTypes, annSizes, annMax, err := ssztypes.ParseTags(tag)
					if err != nil {
						return false
					}
					if i == 0 || ((len(inForceSizes) == 0 || slices.Equal(inForceSizes, annSizes)) &&
						(len(inForceMax) == 0 || slices.Equal(inForceMax, annMax)) &&
						p.hintsMatchDefault(t, inForceTypes)) {
						inForceTypes, inForceSizes, inForceMax = annTypes, annSizes, annMax
					}
				}
			}
		}
		natural := ssztypes.SszUnspecifiedType
		if len(inForceTypes) > 0 {
			natural = inForceTypes[0].Type
			inForceTypes = inForceTypes[1:]
		}
		if natural == ssztypes.SszUnspecifiedType && t != nil {
			natural = p.defaultSszType(t, p.goKind(t.Underlying()), inForceSizes)
		}
		if len(inForceSizes) > 0 {
			inForceSizes = inForceSizes[1:]
		}
		if len(inForceMax) > 0 {
			inForceMax = inForceMax[1:]
		}
		if hint.Type != ssztypes.SszUnspecifiedType && hint.Type != natural {
			return false
		}
		if t != nil {
			switch elem := t.Underlying().(type) {
			case *types.Array:
				t = elem.Elem()
			case *types.Slice:
				t = elem.Elem()
			default:
				t = nil
			}
		}
	}
	return true
}

// defaultSszType returns the SSZ type a Go type resolves to without a type
// hint, as the reflection type cache resolves it: a well-known external type
// by its name, otherwise by its kind. A slice or string is a vector under a
// static size or a size expression (which fixes the length at run time; the
// type cache reaches the same result after resolving the expression) and a
// list otherwise, and a named list whose name contains "Bitlist" is a
// bitlist. A kind without an SSZ type stays unspecified.
func (p *Parser) defaultSszType(schemaType types.Type, kind reflect.Kind, sizeHints []ssztypes.SszSizeHint) ssztypes.SszType {
	named, _ := types.Unalias(schemaType).(*types.Named)
	if named != nil && named.Obj().Pkg() != nil {
		if sszType := ssztypes.WellKnownExternalType(named.Obj().Pkg().Path(), named.Obj().Name()); sszType != ssztypes.SszUnspecifiedType {
			return sszType
		}
	}
	switch kind {
	case reflect.Bool:
		return ssztypes.SszBoolType
	case reflect.Uint8:
		return ssztypes.SszUint8Type
	case reflect.Uint16:
		return ssztypes.SszUint16Type
	case reflect.Uint32:
		return ssztypes.SszUint32Type
	case reflect.Uint64:
		return ssztypes.SszUint64Type
	case reflect.Struct:
		return ssztypes.SszContainerType
	case reflect.Array:
		return ssztypes.SszVectorType
	case reflect.Slice, reflect.String:
		if len(sizeHints) > 0 && (sizeHints[0].Size > 0 || sizeHints[0].Expr != "") {
			return ssztypes.SszVectorType
		}
		if named != nil && strings.Contains(named.Obj().Name(), "Bitlist") {
			return ssztypes.SszBitlistType
		}
		return ssztypes.SszListType
	case reflect.Int8:
		return ssztypes.SszInt8Type
	case reflect.Int16:
		return ssztypes.SszInt16Type
	case reflect.Int32:
		return ssztypes.SszInt32Type
	case reflect.Int64:
		return ssztypes.SszInt64Type
	case reflect.Float32:
		return ssztypes.SszFloat32Type
	case reflect.Float64:
		return ssztypes.SszFloat64Type
	default:
		return ssztypes.SszUnspecifiedType
	}
}

// buildTypeDescriptor builds the descriptor of a type pair.
//
//nolint:gocyclo // SSZ type descriptor builder is inherently complex
func (p *Parser) buildTypeDescriptor(dataType, schemaType types.Type, typeHints []ssztypes.SszTypeHint, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint) (*ssztypes.TypeDescriptor, error) {
	// A reference whose hints read the same as the type's own annotation says
	// nothing new about the type: it is built as a bare reference, so the
	// type's declaration and methods stand and its plain descriptor is shared.
	// The annotation is read through the same reader as a tag, so the two
	// sides compare like for like. Type hints that name, dimension by
	// dimension, what the annotated type resolves to say nothing new either,
	// beside the annotation's own sizes and limits.
	if p.AnnotationResolver != nil && (len(typeHints) > 0 || len(sizeHints) > 0 || len(maxSizeHints) > 0) {
		annotatedType := types.Unalias(schemaType)
		if ptr, ok := annotatedType.(*types.Pointer); ok {
			annotatedType = types.Unalias(ptr.Elem())
		}
		if annTag := p.AnnotationResolver(annotatedType); annTag != "" {
			annType, annSize, annMax, err := ssztypes.ParseTags(annTag)
			switch {
			case err == nil && ssztypes.SameHints(typeHints, annType, sizeHints, annSize, maxSizeHints, annMax):
				typeHints, sizeHints, maxSizeHints = nil, nil, nil
			case err == nil && (len(sizeHints) == 0 || slices.Equal(sizeHints, annSize)) && (len(maxSizeHints) == 0 || slices.Equal(maxSizeHints, annMax)) && p.hintsMatchDefault(annotatedType, typeHints):
				typeHints, sizeHints, maxSizeHints = nil, nil, nil
			}
		}
	}

	// Only cache in the plain descriptor cache when types match and no hints
	// are provided; hint-carrying builds are cached per exact hint combination.
	cacheable := dataType == schemaType && len(typeHints) == 0 && len(sizeHints) == 0 && len(maxSizeHints) == 0
	typeKey := fmt.Sprintf("%v|%v", dataType.String(), schemaType.String())
	// Returning to a build still in progress closes a cycle. This is checked
	// before either cache because it applies to every build, not just the
	// cacheable ones: a view builds the data type against a schema type, and a
	// hinted reference builds its own variant, so neither reaches the plain
	// cache — and without this check a recursive view or hinted type would
	// build forever.
	for _, entry := range p.building[typeKey] {
		if !entry.matchesHints(typeHints, sizeHints, maxSizeHints) {
			continue
		}
		if p.dynDepth <= entry.depth {
			// Re-entering a type still under construction without crossing a
			// variable-length collection means it contributes to its own static
			// size — an infinite, non-serializable SSZ type. Reject it like the
			// reflection engine does instead of emitting infinitely recursive code.
			return nil, fmt.Errorf("recursive type %v is not supported", dataType.String())
		}
		// Legal cycle: hand back the descriptor still under construction. Its
		// child-derived fields are incomplete at this point; two measures keep
		// the final graph correct:
		//  - Crossing a variable-length collection to legalize the cycle means
		//    every cycle member has a variable-size field on the cycle path, so
		//    the descriptor is provably dynamic. Setting IsDynamic here lets a
		//    container or vector reading it mid-build lay the field out as a
		//    dynamic (offset) field, which matches its final state.
		//  - The remaining child-derived flags are re-derived to a fixpoint by
		//    ssztypes.FixupRecursiveFlags once the whole graph is complete.
		entry.desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
		p.recursion = true

		return entry.desc, nil
	}

	if cacheable && p.cache[typeKey] != nil {
		return p.cache[typeKey], nil
	}
	if !cacheable {
		// The same (type pair, hints) combination recurs across every reference
		// site (most container fields carry ssz-size/ssz-max tags), and the
		// descriptor depends only on the type pair, the hints and the parser
		// configuration — reuse instead of re-analyzing per reference.
		for _, variant := range p.hintedCache[typeKey] {
			if variant.matchesHints(typeHints, sizeHints, maxSizeHints) {
				return variant.desc, nil
			}
		}
	}

	// The hint parameters may be reassigned below when a type-level annotation
	// supplies them; the cache variant must be keyed by the hints the CALLER
	// passed, so capture them before any reassignment.
	callerTypeHints, callerSizeHints, callerMaxSizeHints := typeHints, sizeHints, maxSizeHints

	// Create descriptor with both data and schema types
	codegenInfo := &CodegenInfo{Type: dataType, SchemaType: schemaType}
	var anyCodegenInfo any = codegenInfo
	desc := &ssztypes.TypeDescriptor{
		CodegenInfo: &anyCodegenInfo,
	}

	if cacheable {
		p.cache[typeKey] = desc
		p.pendingKeys = append(p.pendingKeys, parserPendingKey{key: typeKey, desc: desc})
	}

	// Every build is tracked, cacheable or not, so a reference returning to any
	// of them is recognised as a cycle rather than restarting the build.
	p.building[typeKey] = append(p.building[typeKey], &parserBuildEntry{
		desc:         desc,
		depth:        p.dynDepth,
		typeHints:    callerTypeHints,
		sizeHints:    callerSizeHints,
		maxSizeHints: callerMaxSizeHints,
	})
	structType := derefGoType(dataType)
	p.buildingTypes[structType]++
	defer func() {
		entries := p.building[typeKey]
		if len(entries) <= 1 {
			delete(p.building, typeKey)
		} else {
			p.building[typeKey] = entries[:len(entries)-1]
		}
		p.buildingTypes[structType]--
		if p.buildingTypes[structType] == 0 {
			delete(p.buildingTypes, structType)
		}
	}()

	// Use schemaType for SSZ layout analysis and the type's own annotation,
	// dataType for interface checks

	originalType := dataType
	originalSchemaType := schemaType
	innerSchemaType := schemaType
	innerDataType := dataType

	var schemaNamedType, dataNamedType *types.Named

	var ptrType *types.Pointer

	for {
		// Resolve named types on either side independently: a view pairs the
		// schema's layout with the data's storage, and only the fully unwrapped
		// kinds have to agree (checked after the loop).
		schemaIsNamed := false
		if named, ok := schemaType.(*types.Named); ok {
			schemaType = named.Underlying()
			schemaNamedType = named
			schemaIsNamed = true
		}
		if named, ok := dataType.(*types.Named); ok {
			dataType = named.Underlying()
			dataNamedType = named
		}
		if schemaIsNamed {
			continue
		}

		// Resolve pointers - must match on both sides
		if ptr, ok := schemaType.(*types.Pointer); ok {
			// Reject multi-level pointers (**T). Reflection only dereferences a
			// single level; flattening the extra indirection here would emit
			// accessors against a pointer type that do not compile.
			if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
				return nil, fmt.Errorf("unsupported multi-level pointer type %v", originalType)
			}
			ptrType = ptr
			schemaType = ptr.Elem()
			desc.GoTypeFlags |= ssztypes.GoTypeFlagIsPointer
			if ptr, ok := dataType.(*types.Pointer); ok {
				dataType = ptr.Elem()
			} else {
				return nil, fmt.Errorf("incompatible types: data kind %v != schema kind %v", dataType.String(), schemaType.String())
			}
			innerSchemaType = schemaType
			innerDataType = dataType
			continue
		}

		// Resolve aliases - allow independent unwrapping. Unalias (not Underlying)
		// so an alias to a generic instantiation like `type W = TypeWrapper[X]`
		// resolves to the *types.Named instantiation the next iteration records,
		// instead of skipping straight to the raw struct and losing the wrapper /
		// union identity and any type-level annotations.
		schemaIsAlias := false
		if alias, ok := schemaType.(*types.Alias); ok {
			schemaType = types.Unalias(alias)
			schemaIsAlias = true
		}
		if alias, ok := dataType.(*types.Alias); ok {
			dataType = types.Unalias(alias)
		}
		if schemaIsAlias {
			continue
		}

		// If data type is still a named type or alias but schema is not, unwrap data
		if named, ok := dataType.(*types.Named); ok {
			dataType = named.Underlying()
			dataNamedType = named
			continue
		}
		if alias, ok := dataType.(*types.Alias); ok {
			dataType = types.Unalias(alias)
			continue
		}

		break
	}

	// A pairing is a view whenever the data type is not the schema type (an
	// alias is the same type); only the base kinds have to agree.
	if dataType != schemaType || !types.Identical(innerDataType, innerSchemaType) {
		schemaKindStr := p.getTypeKindString(schemaType)
		dataKindStr := p.getTypeKindString(dataType)
		if schemaKindStr != dataKindStr {
			return nil, fmt.Errorf("incompatible types: data kind %v != schema kind %v", dataKindStr, schemaKindStr)
		}
		desc.GoTypeFlags |= ssztypes.GoTypeFlagIsView
	}

	// A fully-delegated, already-implemented type handles every SSZ operation in
	// its own code, so the descriptor subtree below it is never consulted. When
	// such a type declares ssz-static, build a shallow descriptor from that
	// declaration and skip traversing — and validating — its subtree. A view
	// delegates through its data type's view method set and declares its own
	// ssz-static, on the view type, as in the reflection type cache.
	//
	// This only applies to EXTERNAL types: a type that is itself being generated
	// in this run is registered in CompatFlags and must be traversed so its own
	// code can be emitted, regardless of whether it appears at the top level or as
	// a field of another generated type. A generated type registers both its plain
	// data key and any data|view pairings, so it is recognized when reached through
	// either a plain or a view reference; external fully-delegated types are
	// registered under neither. A size or limit the reference supplies opts out,
	// as it does in the reflection type cache: it overrides the type's own
	// annotation and requires inline processing.
	beingGenerated := p.getCompatFlag(innerDataType, innerSchemaType) != 0 || p.getCompatFlag(innerDataType, innerDataType) != 0

	// ssz-hash is declared by the type for its own tree, on the schema type,
	// as in the reflection type cache.
	if p.AnnotationResolver != nil {
		annotationType := types.Unalias(originalSchemaType)
		if ptr, ok := annotationType.(*types.Pointer); ok {
			annotationType = types.Unalias(ptr.Elem())
		}
		desc.HashAlgorithm, _ = ssztypes.ParseHashTag(p.AnnotationResolver(annotationType))
	}

	typeHintOverride := false
	if len(sizeHints) == 0 && len(maxSizeHints) == 0 && len(typeHints) > 0 {
		annotation := ""
		if p.AnnotationResolver != nil {
			annotation = p.AnnotationResolver(types.Unalias(originalSchemaType))
		}
		if _, _, _, err := ssztypes.ParseTags(annotation); err != nil {
			return nil, fmt.Errorf("failed to parse annotation for type %v: %v", originalType, err)
		}
		typeHintOverride = !p.hintsMatchDefault(innerSchemaType, typeHints)
	}
	fullyDelegated := false
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0 {
		fullyDelegated = p.fullyDelegatesSSZView(originalType)
	} else {
		fullyDelegated = p.fullyDelegatesSSZ(originalType)
	}
	shallowDelegate := p.AnnotationResolver != nil && !p.NoDelegation && len(sizeHints) == 0 && len(maxSizeHints) == 0 && !beingGenerated && !typeHintOverride && fullyDelegated
	// A delegated type is not traversed, so a cycle through it and a type
	// described here would go unmarked and uncounted: the members of a cycle
	// are described together, by one generator run.
	delegatedWrapper := false
	if shallowDelegate {
		annotation := p.AnnotationResolver(types.Unalias(originalSchemaType))
		staticStr, ok := reflect.StructTag(annotation).Lookup("ssz-static")
		// A static wrapper is described with its content and keeps only the
		// delegation.
		delegatedWrapper = ok && isStaticWrapper(annotation)
		if ok && !delegatedWrapper {
			// A delegated type is not traversed, so a cycle through it and a
			// type described here would go unmarked and uncounted: the members
			// of a cycle are described together, by one generator run. A type
			// without the annotation is not built shallow, here or in the
			// reflection type cache, so it never reaches this check.
			if partner := p.cycleWith(originalType); partner != nil {
				return nil, fmt.Errorf("%v delegates to its own SSZ methods but forms a recursive cycle with %v, which is described here: the members of a cycle must be generated in one run", originalType, partner)
			}
			switch staticStr {
			case "true":
				// A type that states a basic SSZ shape keeps it, as the type
				// cache's shallow descriptor does, so the emitters pack, pad
				// and size it like any basic value. Any other static type
				// resolves its exact size at runtime via its own sizer, so
				// sizing and offsets are driven at runtime rather than from a
				// (here unknown) compile-time constant.
				shape, shapeErr := p.delegateShape(annotation, innerDataType)
				if shapeErr != nil {
					return nil, fmt.Errorf("failed to parse annotation for type %v: %v", originalType, shapeErr)
				}
				desc.Kind = shape.kind
				if shape.sszType != ssztypes.SszUnspecifiedType {
					desc.SszType = shape.sszType
				}
				switch {
				case shape.sizeExpr && !shape.sszType.IsBasic():
					// A width a spec supplies is read at run time from the
					// type's own sizer. Both engines decide packing from the
					// absence of a size expression, so the value takes a leaf
					// of its own rather than packing with its neighbours.
					desc.SszTypeFlags |= ssztypes.SszTypeFlagHasSizeExpr
				case shape.size > 0:
					desc.Size = shape.size
				case shape.sszType == ssztypes.SszCustomType:
					// The width is read from the sizer at run time; a width that
					// is not a literal never packs.
					desc.SszTypeFlags |= ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagSizerWidth
				default:
					desc.SszTypeFlags |= ssztypes.SszTypeFlagHasSizeExpr
				}
			case "false":
				// A delegated type is not traversed, so what a size or limit
				// below it takes from the spec is not seen. It is treated as
				// carrying a spec expression, and the types that hold it are
				// not served by a static method that baked the values in.
				desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic | ssztypes.SszTypeFlagHasMaxExpr
			default:
				return nil, fmt.Errorf("invalid ssz-static value %q for type %v (must be \"true\" or \"false\")", staticStr, originalType)
			}
			p.detectCompatFlags(desc, originalType, innerDataType, innerSchemaType)
			// Delegate through the spec-aware dynamic methods, not the fastssz ones.
			desc.SszCompatFlags &^= ssztypes.SszCompatFlagFastsszSurface | ssztypes.SszCompatFlagFastsszHashRoot | ssztypes.SszCompatFlagFastsszHashRootWith | ssztypes.SszCompatFlagFixedChunkHashRootWith
			desc.SszTypeFlags |= customSpecFlags(desc)
			// A shallow descriptor must not be cached as the type's full descriptor.
			if cacheable {
				delete(p.cache, typeKey)
			}
			// A shallow descriptor has no traversed subtree: a static one still
			// knows its size, a dynamic one holds the literal its generation
			// declared, as the reflection type cache records it, so both
			// front ends describe the type alike; the emitters resolve the
			// declaration themselves (see delegateFloor).
			desc.SetMinSize()
			if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
				if literal, expr, ok := ssztypes.ParseMinSizeDeclaration(reflect.StructTag(annotation)); ok {
					desc.MinSize = ssztypes.EvaluateMinSize(nil, literal, expr)
				}
			}
			return desc, nil
		}
	}

	// Named types can carry SSZ annotations registered via sszutils.Annotate.
	// When the reference itself provides no hints, apply the annotation's hints
	// so the layout classification matches the reflection typecache (e.g. an
	// ssz-size annotated type is a fixed-size vector and must be embedded
	// inline in containers). References with explicit field-level hints keep
	// those (they override the annotation).
	if p.AnnotationResolver != nil && len(typeHints) == 0 && len(sizeHints) == 0 && len(maxSizeHints) == 0 {
		// An alias is transparent: the annotation belongs to the type it names.
		// The layout comes from the schema type, as in the reflection type
		// cache and the hint comparison above: a view's field reads its own
		// type's annotation, not the data field's.
		annotationType := types.Unalias(originalSchemaType)
		if ptr, ok := annotationType.(*types.Pointer); ok {
			annotationType = types.Unalias(ptr.Elem())
		}
		if tag := p.AnnotationResolver(annotationType); tag != "" {
			annTypeHints, annSizeHints, annMaxSizeHints, err := ssztypes.ParseTags(tag)
			if err != nil {
				return nil, fmt.Errorf("failed to parse ssz annotation for type %v: %v", annotationType, err)
			}
			typeHints, sizeHints, maxSizeHints = annTypeHints, annSizeHints, annMaxSizeHints
		}
	}

	// Set kind based on underlying type
	desc.Kind = p.goKind(schemaType)
	if desc.Kind == reflect.String {
		desc.GoTypeFlags |= ssztypes.GoTypeFlagIsString
	}

	// Record the size and max expressions. Nothing resolves at generation
	// time, so the descriptor only ever says that an expression exists; the
	// resolved-value flags stay clear.
	if len(sizeHints) > 0 {
		if sizeHints[0].Expr != "" {
			desc.SizeExpression = &sizeHints[0].Expr
		}
		if sizeHints[0].Bits {
			desc.SszTypeFlags |= ssztypes.SszTypeFlagHasBitSize
			desc.BitSize = sizeHints[0].Size
		}
		for _, hint := range sizeHints {
			if hint.Expr != "" {
				desc.SszTypeFlags |= ssztypes.SszTypeFlagHasSizeExpr
			}
		}
	}

	if len(maxSizeHints) > 0 {
		// A numeric zero states no limit: it is the placeholder for a limit
		// that dynssz-max supplies. Only "empty" declares a limit of zero.
		if !maxSizeHints[0].NoValue && (maxSizeHints[0].Size > 0 || maxSizeHints[0].Empty) {
			desc.SszTypeFlags |= ssztypes.SszTypeFlagHasLimit
			desc.Limit = maxSizeHints[0].Size
		}
		if maxSizeHints[0].Expr != "" {
			if desc.Limit == 0 && p.NoDelegation {
				return nil, fmt.Errorf("dynssz-max %q has no positive static fallback", maxSizeHints[0].Expr)
			}
			desc.MaxExpression = &maxSizeHints[0].Expr
		}
		for _, hint := range maxSizeHints {
			if hint.Expr != "" {
				desc.SszTypeFlags |= ssztypes.SszTypeFlagHasMaxExpr
			}
		}
	}

	// Determine SSZ type - first use type hints if specified
	sszType := ssztypes.SszUnspecifiedType
	if len(typeHints) > 0 {
		sszType = typeHints[0].Type
	}

	if desc.Kind == reflect.String {
		desc.GoTypeFlags |= ssztypes.GoTypeFlagIsString
	}

	// Auto-detect ssz type if not specified
	if sszType == ssztypes.SszUnspecifiedType {
		innerSchemaType = types.Unalias(innerSchemaType)
		innerDataType = types.Unalias(innerDataType)
		sszType = p.defaultSszType(innerSchemaType, desc.Kind, sizeHints)

		// big.Int is checked in its builder, hint or not; the other well-known
		// types are handled through their underlying representation.
		if named, ok := innerSchemaType.(*types.Named); ok && named.Obj().Pkg() != nil &&
			named.Obj().Pkg().Path() == pkgPathBig && named.Obj().Name() == typeNameExternalInt && !p.ExtendedTypes {
			return nil, fmt.Errorf("big.Int is not supported in SSZ (use unsigned integers instead)")
		}
		if (desc.Kind == reflect.Slice || desc.Kind == reflect.String) && (len(sizeHints) == 0 || (sizeHints[0].Size == 0 && sizeHints[0].Expr == "")) {
			if err := rejectZeroSizeHint(sizeHints); err != nil {
				return nil, err
			}
		}
	}

	// time.Time is handled through its methods, hint or not, so a view over it
	// needs the same data type.
	if named, ok := types.Unalias(innerSchemaType).(*types.Named); ok && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == pkgPathTime && named.Obj().Name() == typeNameTime {
		if !types.Identical(types.Unalias(innerDataType), types.Unalias(innerSchemaType)) {
			return nil, fmt.Errorf("incompatible types: schema %v needs the same data type, got %v", innerSchemaType, innerDataType)
		}
		desc.GoTypeFlags |= ssztypes.GoTypeFlagIsTime
	}

	if sszType == ssztypes.SszUnspecifiedType {
		// Check for unsupported basic types
		if basic, ok := schemaType.(*types.Basic); ok {
			switch basic.Kind() {
			case types.Int, types.Uint:
				return nil, fmt.Errorf("signed or unsigned integers with unspecified size are not supported in SSZ")
			case types.Float32, types.Float64:
				return nil, fmt.Errorf("floating-point numbers are not supported in SSZ")
			case types.Complex64, types.Complex128:
				return nil, fmt.Errorf("complex numbers are not supported in SSZ")
			default:
			}
		}
		// Check for other unsupported types
		switch schemaType.(type) {
		case *types.Map:
			return nil, fmt.Errorf("maps are not supported in SSZ (use structs or arrays instead)")
		case *types.Chan:
			return nil, fmt.Errorf("channels are not supported in SSZ")
		case *types.Signature:
			return nil, fmt.Errorf("functions are not supported in SSZ")
		case *types.Interface:
			return nil, fmt.Errorf("interfaces are not supported in SSZ (use concrete types)")
		default:
			return nil, fmt.Errorf("unsupported type kind: %v", desc.Kind)
		}
	}

	if err := ssztypes.ValidateEmptyMax(sszType, sizeHints, maxSizeHints); err != nil {
		return nil, err
	}
	desc.SszType = sszType

	// Check type compatibility and build descriptor based on SSZ type
	switch sszType {
	// basic types
	case ssztypes.SszBoolType:
		if desc.Kind != reflect.Bool {
			return nil, fmt.Errorf("bool ssz type can only be represented by bool types, got %v", desc.Kind)
		}
		if len(sizeHints) > 0 && sizeHints[0].Bits {
			return nil, fmt.Errorf("bool ssz type cannot be limited by bits, use regular size tag instead")
		}
		if len(sizeHints) > 0 && sizeHints[0].Size != 1 {
			return nil, fmt.Errorf("bool ssz type must be ssz-size:1, got %v", sizeHints[0].Size)
		}
		desc.Size = 1
	case ssztypes.SszUint8Type:
		if desc.Kind != reflect.Uint8 {
			return nil, fmt.Errorf("uint8 ssz type can only be represented by uint8 types, got %v", desc.Kind)
		}
		if len(sizeHints) > 0 && sizeHints[0].Bits {
			return nil, fmt.Errorf("uint8 ssz type cannot be limited by bits, use regular size tag instead")
		}
		if len(sizeHints) > 0 && sizeHints[0].Size != 1 {
			return nil, fmt.Errorf("uint8 ssz type must be ssz-size:1, got %v", sizeHints[0].Size)
		}
		desc.Size = 1
	case ssztypes.SszUint16Type:
		if desc.Kind != reflect.Uint16 {
			return nil, fmt.Errorf("uint16 ssz type can only be represented by uint16 types, got %v", desc.Kind)
		}
		if len(sizeHints) > 0 && sizeHints[0].Bits {
			return nil, fmt.Errorf("uint16 ssz type cannot be limited by bits, use regular size tag instead")
		}
		if len(sizeHints) > 0 && sizeHints[0].Size != 2 {
			return nil, fmt.Errorf("uint16 ssz type must be ssz-size:2, got %v", sizeHints[0].Size)
		}
		desc.Size = 2
	case ssztypes.SszUint32Type:
		if desc.Kind != reflect.Uint32 {
			return nil, fmt.Errorf("uint32 ssz type can only be represented by uint32 types, got %v", desc.Kind)
		}
		if len(sizeHints) > 0 && sizeHints[0].Bits {
			return nil, fmt.Errorf("uint32 ssz type cannot be limited by bits, use regular size tag instead")
		}
		if len(sizeHints) > 0 && sizeHints[0].Size != 4 {
			return nil, fmt.Errorf("uint32 ssz type must be ssz-size:4, got %v", sizeHints[0].Size)
		}
		desc.Size = 4
	case ssztypes.SszUint64Type:
		if desc.Kind != reflect.Uint64 && desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime == 0 {
			return nil, fmt.Errorf("uint64 ssz type can only be represented by uint64 or time.Time types, got %v", desc.Kind)
		}
		if len(sizeHints) > 0 && sizeHints[0].Bits {
			return nil, fmt.Errorf("uint64 ssz type cannot be limited by bits, use regular size tag instead")
		}
		if len(sizeHints) > 0 && sizeHints[0].Size != 8 {
			return nil, fmt.Errorf("uint64 ssz type must be ssz-size:8, got %v", sizeHints[0].Size)
		}
		desc.Size = 8
	case ssztypes.SszUint128Type:
		if len(sizeHints) > 0 && sizeHints[0].Bits {
			return nil, fmt.Errorf("uint128 ssz type cannot be limited by bits, use regular size tag instead")
		}
		err := p.buildLargeUintDescriptor(desc, dataType, schemaType, 16, "uint128")
		if err != nil {
			return nil, err
		}
	case ssztypes.SszUint256Type:
		if len(sizeHints) > 0 && sizeHints[0].Bits {
			return nil, fmt.Errorf("uint256 ssz type cannot be limited by bits, use regular size tag instead")
		}
		err := p.buildLargeUintDescriptor(desc, dataType, schemaType, 32, "uint256")
		if err != nil {
			return nil, err
		}

	// complex types
	case ssztypes.SszTypeWrapperType:
		// A wrapper's constraints live in its descriptor struct; a size or
		// limit on the field holding the wrapper would silently lose to them.
		if len(sizeHints) > 0 || len(maxSizeHints) > 0 {
			return nil, sszutils.NewSszError(sszutils.ErrInvalidTag, "ssz-size/ssz-max on a TypeWrapper field are not applied: declare the constraint in the wrapper's descriptor struct")
		}
		// Resolve both data and schema types to named types
		if dataNamedType == nil {
			return nil, fmt.Errorf("data TypeWrapper must be a named type")
		}
		err := p.buildTypeWrapperDescriptor(desc, dataNamedType, schemaNamedType, typeHints, sizeHints, maxSizeHints)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		schemaStruct, ok := schemaType.(*types.Struct)
		if !ok {
			return nil, fmt.Errorf("container ssz type can only be represented by struct types, got %v", desc.Kind)
		}
		// Resolve data type to underlying struct
		dataStruct, ok := dataType.(*types.Struct)
		if !ok {
			return nil, fmt.Errorf("data container must be a struct type")
		}
		err := p.buildContainerDescriptor(desc, dataStruct, schemaStruct)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszVectorType, ssztypes.SszBitvectorType:
		// Resolve data type for element type traversal
		err := p.buildVectorDescriptor(desc, dataType, schemaType, sizeHints, maxSizeHints, typeHints)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszListType, ssztypes.SszProgressiveListType:
		// Resolve data type for element type traversal
		err := p.buildListDescriptor(desc, dataType, schemaType, sizeHints, maxSizeHints, typeHints)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType:
		err := p.buildBitlistDescriptor(desc, dataType, schemaType)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszCompatibleUnionType:
		// Resolve both data and schema types to named types
		if dataNamedType == nil {
			return nil, fmt.Errorf("data CompatibleUnion must be a named type")
		}
		err := p.buildCompatibleUnionDescriptor(desc, dataNamedType, schemaNamedType)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszUnionType:
		if dataNamedType == nil {
			return nil, fmt.Errorf("data Union must be a named type")
		}
		err := p.buildUnionDescriptor(desc, dataNamedType, schemaNamedType)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszCustomType:
		// A custom type has no structure to derive a width from. It is static
		// with a literal ssz-size, with a spec expression, or when its
		// annotation declares it static; a width that is not a literal is read
		// from the type's sizer at run time and never packs. A type generated
		// in this run declares its shape through the annotation the run emits,
		// which this build cannot see yet; its own descriptor says the same.
		hasExpr := len(sizeHints) > 0 && sizeHints[0].Expr != ""
		hasLiteral := len(sizeHints) > 0 && sizeHints[0].Size > 0
		staticByAnnotation := false
		if p.AnnotationResolver != nil {
			if staticStr, ok := reflect.StructTag(p.AnnotationResolver(types.Unalias(originalSchemaType))).Lookup("ssz-static"); ok && staticStr == "true" {
				staticByAnnotation = true
			}
		}
		// The sizer a width that is not a literal is read from: under a view
		// the view sizer.
		sizer, hasSizer := "spec-aware sizer", beingGenerated || p.getDynamicSizerCompatibility(originalType) || p.getDynamicSizerCompatibility(types.NewPointer(originalType))
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0 {
			sizer, hasSizer = "view sizer", p.getCompatFlag(innerDataType, innerSchemaType)&ssztypes.SszCompatFlagDynamicViewSizer != 0 ||
				p.getDynamicViewSizerCompatibility(originalType) || p.getDynamicViewSizerCompatibility(types.NewPointer(originalType))
		}
		switch {
		case beingGenerated && len(callerTypeHints) > 0 && !hasExpr && !hasLiteral:
			own, err := p.buildTypeDescriptor(innerDataType, innerSchemaType, nil, nil, nil)
			if err != nil {
				return nil, err
			}
			if own.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
				desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
			} else {
				desc.Size = own.Size
				desc.SszTypeFlags |= ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagSizerWidth
			}
		case hasExpr && hasSizer:
			// The width is read at run time from the type's sizer; the size
			// expression flag the hint set makes the emitters ask for it, and a
			// literal beside the expression is the static fallback.
			if p.NoDelegation && !hasLiteral {
				return nil, fmt.Errorf("custom type %v has no static width to bake for %q", originalType, sizeHints[0].Expr)
			}
			desc.Size = sizeHints[0].Size
		case hasExpr:
			return nil, fmt.Errorf("%v declares ssz-type:\"custom\" with its width from %q but has no %s: the generator cannot know that width, so declare it with a literal ssz-size", originalType, sizeHints[0].Expr, sizer)
		case hasLiteral:
			desc.Size = sizeHints[0].Size
			if sizeHints[0].Bits {
				desc.BitSize = sizeHints[0].Size
				desc.Size = int64((uint64(desc.Size) + 7) / 8) // ceil up to the next multiple of 8
			}
		case staticByAnnotation:
			if p.NoDelegation {
				return nil, fmt.Errorf("%v declares ssz-type:\"custom\" with ssz-static:\"true\" but no ssz-size: there is no static width to bake", originalType)
			}
			desc.SszTypeFlags |= ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagSizerWidth
		default:
			desc.Size = 0
			desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
		}

	// extended types
	case ssztypes.SszInt8Type:
		if !p.ExtendedTypes {
			return nil, fmt.Errorf("signed integers are not supported in SSZ (use unsigned integers instead)")
		}
		if desc.Kind != reflect.Int8 {
			return nil, fmt.Errorf("int8 ssz type can only be represented by int8 types, got %v", desc.Kind)
		}
		desc.Size = 1
	case ssztypes.SszInt16Type:
		if !p.ExtendedTypes {
			return nil, fmt.Errorf("signed integers are not supported in SSZ (use unsigned integers instead)")
		}
		if desc.Kind != reflect.Int16 {
			return nil, fmt.Errorf("int16 ssz type can only be represented by int16 types, got %v", desc.Kind)
		}
		desc.Size = 2
	case ssztypes.SszInt32Type:
		if !p.ExtendedTypes {
			return nil, fmt.Errorf("signed integers are not supported in SSZ (use unsigned integers instead)")
		}
		if desc.Kind != reflect.Int32 {
			return nil, fmt.Errorf("int32 ssz type can only be represented by int32 types, got %v", desc.Kind)
		}
		desc.Size = 4
	case ssztypes.SszInt64Type:
		if !p.ExtendedTypes {
			return nil, fmt.Errorf("signed integers are not supported in SSZ (use unsigned integers instead)")
		}
		if desc.Kind != reflect.Int64 {
			return nil, fmt.Errorf("int64 ssz type can only be represented by int64 types, got %v", desc.Kind)
		}
		desc.Size = 8
	case ssztypes.SszFloat32Type:
		if !p.ExtendedTypes {
			return nil, fmt.Errorf("floating-point numbers are not supported in SSZ (use unsigned integers instead)")
		}
		if desc.Kind != reflect.Float32 {
			return nil, fmt.Errorf("float32 ssz type can only be represented by float32 types, got %v", desc.Kind)
		}
		desc.Size = 4
	case ssztypes.SszFloat64Type:
		if !p.ExtendedTypes {
			return nil, fmt.Errorf("floating-point numbers are not supported in SSZ (use unsigned integers instead)")
		}
		if desc.Kind != reflect.Float64 {
			return nil, fmt.Errorf("float64 ssz type can only be represented by float64 types, got %v", desc.Kind)
		}
		desc.Size = 8
	case ssztypes.SszOptionalType:
		if !p.ExtendedTypes {
			return nil, fmt.Errorf("optional types are not supported in SSZ (use unsigned integers instead)")
		}
		if ptrType == nil {
			return nil, fmt.Errorf("optional ssz type can only be represented by pointer types, got %v", desc.Kind)
		}
		err := p.buildOptionalDescriptor(desc, innerDataType, innerSchemaType, sizeHints, maxSizeHints, typeHints)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszOptionalListType:
		// optional-list expresses a pointer as a canonical List[T, 1]; allowed without ExtendedTypes
		if ptrType == nil {
			return nil, fmt.Errorf("optional-list ssz type can only be represented by pointer types, got %v", desc.Kind)
		}
		err := p.buildOptionalListDescriptor(desc, innerDataType, innerSchemaType, sizeHints, maxSizeHints, typeHints)
		if err != nil {
			return nil, err
		}
	case ssztypes.SszBigIntType:
		if !p.ExtendedTypes {
			return nil, fmt.Errorf("big.Int is not supported in SSZ (use unsigned integers instead)")
		}
		err := p.buildBigIntDescriptor(desc, innerDataType)
		if err != nil {
			return nil, err
		}
	default:
	}

	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 && desc.SszType != ssztypes.SszBitvectorType && desc.SszType != ssztypes.SszBitlistType {
		return nil, fmt.Errorf("bit size tag is only allowed for bitvector or bitlist types, got %v", desc.SszType)
	}

	p.detectCompatFlags(desc, originalType, innerDataType, innerSchemaType)

	// A delegated static wrapper is reached through its spec-aware methods,
	// like any delegated type.
	if delegatedWrapper {
		desc.SszCompatFlags &^= ssztypes.SszCompatFlagFastsszSurface | ssztypes.SszCompatFlagFastsszHashRoot | ssztypes.SszCompatFlagFastsszHashRootWith | ssztypes.SszCompatFlagFixedChunkHashRootWith
	}

	// When caller-level hints override the type's own annotation, don't delegate
	// to the type's generated methods — they have the annotation's limits and
	// SSZ type baked in. Process inline instead so the hints are respected.
	// Gated on the hints the caller passed (annotation-derived hints assigned
	// above do not count), mirroring the reflection typecache.
	if (len(callerSizeHints) > 0 || len(callerMaxSizeHints) > 0 || typeHintOverride) && desc.SszType != ssztypes.SszCustomType {
		desc.SszCompatFlags &^= ssztypes.SszCompatFlagDynamicViewMethods |
			ssztypes.SszCompatFlagDynamicMarshaler |
			ssztypes.SszCompatFlagDynamicUnmarshaler |
			ssztypes.SszCompatFlagDynamicSizer |
			ssztypes.SszCompatFlagDynamicHashRoot |
			ssztypes.SszCompatFlagDynamicEncoder |
			ssztypes.SszCompatFlagDynamicDecoder |
			ssztypes.SszCompatFlagFastsszSurface |
			ssztypes.SszCompatFlagFastsszHashRoot |
			ssztypes.SszCompatFlagFastsszHashRootWith |
			ssztypes.SszCompatFlagFixedChunkHashRootWith
	}

	// Optional and optional-list reshape the encoding around the inner type
	// (presence byte / List[T,1] framing). The inner type's own SSZ methods
	// must not be invoked at this level — they would skip the framing and
	// emit the inner value as if it were the canonical encoding.
	if desc.SszType == ssztypes.SszOptionalType || desc.SszType == ssztypes.SszOptionalListType {
		desc.SszCompatFlags &^= ssztypes.SszCompatFlagDynamicViewMethods |
			ssztypes.SszCompatFlagDynamicMarshaler |
			ssztypes.SszCompatFlagDynamicUnmarshaler |
			ssztypes.SszCompatFlagDynamicSizer |
			ssztypes.SszCompatFlagDynamicHashRoot |
			ssztypes.SszCompatFlagDynamicEncoder |
			ssztypes.SszCompatFlagDynamicDecoder |
			ssztypes.SszCompatFlagFastsszSurface |
			ssztypes.SszCompatFlagFastsszHashRoot |
			ssztypes.SszCompatFlagFastsszHashRootWith |
			ssztypes.SszCompatFlagFixedChunkHashRootWith
	}

	// Per the SSZ spec, containers (including progressive containers) must have
	// at least one field. The container builder refuses a zero-field struct
	// already; this keeps the rule where the reflection type cache states it. A
	// struct's methods do not exempt it: a value its own methods serialize is a
	// custom type and declares that with an ssz-type:"custom" annotation.
	if desc.SszType == ssztypes.SszContainerType || desc.SszType == ssztypes.SszProgressiveContainerType {
		if desc.ContainerDesc != nil && len(desc.ContainerDesc.Fields) == 0 {
			return nil, fmt.Errorf("container type has no SSZ fields, which is invalid per the SSZ spec; a type serialized by its own methods declares that with an ssz-type:\"custom\" annotation")
		}
	}

	if desc.SszType == ssztypes.SszCustomType {
		// A custom type delegates every SSZ operation to its own methods: under
		// a view to its view methods, otherwise to the fastssz-style method or
		// the dynssz (Dynamic*) equivalent. A type need not serve every
		// operation: the generator refuses the methods that would reach one it
		// has no method for. A type that serves none is refused here.
		sizer := ssztypes.SszCompatFlagFastsszSizer | ssztypes.SszCompatFlagDynamicSizer
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0 {
			sizer = ssztypes.SszCompatFlagDynamicViewSizer
			if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewMethods == 0 {
				return nil, fmt.Errorf("custom ssz type %v has no view marshaler, unmarshaler, sizer or hasher to serve view %v", originalType, originalSchemaType)
			}
		} else if desc.SszCompatFlags&ssztypes.SszCompatFlagDelegateMethods == 0 {
			return nil, fmt.Errorf("custom ssz type %v has no fastssz or dynssz marshaler, unmarshaler, sizer or hasher", originalType)
		}
		// Generated code reads a width that is not declared from the sizer.
		if desc.SszTypeFlags&ssztypes.SszTypeFlagSizerWidth != 0 && desc.SszCompatFlags&sizer == 0 {
			return nil, fmt.Errorf("custom ssz type %v is static without a literal ssz-size and has no sizer to read its width from", originalType)
		}
		desc.SszTypeFlags |= customSpecFlags(desc)
	}

	if !cacheable {
		// Cache the hinted build under the caller's hints. Clone the slices: they
		// may alias a caller-owned parse result, while the cached variant must
		// own its key.
		variant := &parserHintedVariant{
			desc:         desc,
			typeHints:    slices.Clone(callerTypeHints),
			sizeHints:    slices.Clone(callerSizeHints),
			maxSizeHints: slices.Clone(callerMaxSizeHints),
		}
		p.hintedCache[typeKey] = append(p.hintedCache[typeKey], variant)
		p.pendingKeys = append(p.pendingKeys, parserPendingKey{key: typeKey, hinted: true, desc: desc})
	}

	// Completed post-order like the reflection type cache, so both front-ends
	// record identical minimum sizes and descriptor hashes.
	desc.SetMinSize()

	return desc, nil
}

// buildLargeUintDescriptor builds a descriptor for a fixed-width integer
// (uint128, uint256) stored as a slice or array of uint8 or uint64 elements.
// The schema type fixes the layout; the data type must store it with the same
// element kind and, for arrays, the same length, and a view is checked the
// same way.
func (p *Parser) buildLargeUintDescriptor(desc *ssztypes.TypeDescriptor, dataType, schemaType types.Type, byteLen int64, typeName string) error {
	elemOf := func(typ types.Type) (elem types.Type, arrayLen int64, ok bool) {
		switch t := typ.(type) {
		case *types.Array:
			return t.Elem(), t.Len(), true
		case *types.Slice:
			return t.Elem(), -1, true
		default:
			return nil, 0, false
		}
	}

	schemaElemType, schemaLen, ok := elemOf(schemaType)
	if !ok {
		return fmt.Errorf("%s ssz type can only be represented by [%d]uint8 or [%d]uint64 types", typeName, byteLen, byteLen/8)
	}
	dataElemType, dataLen, ok := elemOf(dataType)
	if !ok {
		return fmt.Errorf("%s ssz type can only be represented by [%d]uint8 or [%d]uint64 types", typeName, byteLen, byteLen/8)
	}

	// Build the element descriptor from the (data, schema) element pair; the
	// pairing itself rejects elements of different kinds.
	elemDesc, err := p.buildTypeDescriptor(dataElemType, schemaElemType, nil, nil, nil)
	if err != nil {
		return fmt.Errorf("%s ssz type can only be represented by [%d]uint8 or [%d]uint64 types: %v", typeName, byteLen, byteLen/8, err)
	}
	// The words are read and written in place, so a pointer element has no
	// place here either.
	if (elemDesc.Kind != reflect.Uint8 && elemDesc.Kind != reflect.Uint64) || elemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		return fmt.Errorf("%s ssz type can only be represented by [%d]uint8 or [%d]uint64 types, got %v elements", typeName, byteLen, byteLen/8, dataElemType)
	}
	desc.ElemDesc = elemDesc
	desc.Size = byteLen
	desc.Len = desc.Size / elemDesc.Size

	// A fixed-width uint occupies exactly desc.Len array elements, on the
	// schema and on the data array alike.
	for _, arrayLen := range []int64{schemaLen, dataLen} {
		if arrayLen >= 0 && arrayLen != desc.Len {
			return fmt.Errorf("%s ssz type can only be represented by [%d]uint8 or [%d]uint64 types, got an array of %d", typeName, byteLen, byteLen/8, arrayLen)
		}
	}

	// The bulk byte code copies through the data value as a plain []byte, so
	// the flag follows the data element type; a named uint8 element (or a
	// view whose data element is one) is emitted element-wise.
	if p.isByteType(dataElemType) {
		desc.GoTypeFlags |= ssztypes.GoTypeFlagIsByteArray
	}

	return nil
}

func (p *Parser) buildContainerDescriptor(desc *ssztypes.TypeDescriptor, dataStruct, schemaStruct *types.Struct) error {
	fields := []ssztypes.FieldDescriptor{}
	dynFields := []ssztypes.DynFieldDescriptor{}
	size := int64(0)
	isDynamic := false

	// Progressive-container detection: tracks whether any field carries an
	// ssz-index tag, and (parallel to fields) which ones do.
	hasAnyIndexTag := false
	fieldHasIndex := []bool{}

	// Check if we're using a view descriptor (data and schema types differ)
	isViewDescriptor := dataStruct != schemaStruct

	// Build a map of data field names to their types and struct positions when
	// using view descriptors
	var dataFieldMap map[string]types.Type
	var dataFieldIndex map[string]int
	if isViewDescriptor {
		dataFieldMap = make(map[string]types.Type, dataStruct.NumFields())
		dataFieldIndex = make(map[string]int, dataStruct.NumFields())
		for i := 0; i < dataStruct.NumFields(); i++ {
			dataField := dataStruct.Field(i)
			dataFieldMap[dataField.Name()] = dataField.Type()
			dataFieldIndex[dataField.Name()] = i
		}
	}

	// Iterate over schema fields (determines SSZ layout)
	for i := 0; i < schemaStruct.NumFields(); i++ {
		schemaField := schemaStruct.Field(i)
		fieldName := schemaField.Name()
		if !schemaField.Exported() || fieldName == "_" || ssztypes.IsSszExcluded(reflect.StructTag(schemaStruct.Tag(i))) {
			continue
		}

		// Determine data and schema field types
		schemaFieldType := schemaField.Type()

		typeHints, sizeHints, maxSizeHints, err := p.parseFieldTags(p.joinFieldAnnotation(schemaStruct.Tag(i), schemaFieldType))
		if err != nil {
			return fmt.Errorf("failed to parse tags for field %v: %v", schemaField.Name(), err)
		}
		// The runtime struct position, for direct field access by the
		// reflection walkers (the schema position for non-view descriptors).
		runtimeFieldIndex := i
		var dataFieldType types.Type
		if isViewDescriptor {
			// Look up corresponding data field by name
			var ok bool
			dataFieldType, ok = dataFieldMap[fieldName]
			if !ok {
				return fmt.Errorf("data type missing field %q defined in schema", fieldName)
			}
			runtimeFieldIndex = dataFieldIndex[fieldName]
		} else {
			dataFieldType = schemaFieldType
		}

		// Build type descriptor traversing both type trees
		typeDesc, err := p.buildTypeDescriptor(dataFieldType, schemaFieldType, typeHints, sizeHints, maxSizeHints)
		if err != nil {
			return fmt.Errorf("failed to build field %v descriptor: %v", schemaField.Name(), err)
		}

		fieldDesc := ssztypes.FieldDescriptor{
			Name:       schemaField.Name(),
			Type:       typeDesc,
			FieldIndex: uint32(runtimeFieldIndex),
		}

		// Handle ssz-index for progressive containers - extract from original tag parsing
		hasIndex := false
		if indexStr := p.extractSszIndex(schemaStruct.Tag(i)); indexStr != "" {
			idx, err := strconv.ParseUint(indexStr, 10, 16)
			if err != nil {
				return fmt.Errorf("invalid ssz-index: %v", indexStr)
			}
			// EIP-7495 progressive containers support at most 256 active fields
			// (a larger bitvector also has no stable single-chunk mixin), and
			// union selectors are a single byte.
			if idx > 255 {
				return fmt.Errorf("ssz-index %d for field %q exceeds the supported maximum of 255", idx, schemaField.Name())
			}
			fieldDesc.SszIndex = uint16(idx)
			hasIndex = true
			hasAnyIndexTag = true
		}

		if typeDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			// Dynamic field
			dynFieldDesc := ssztypes.DynFieldDescriptor{
				Field:        &fieldDesc,
				HeaderOffset: size,
				Index:        int32(runtimeFieldIndex), // Runtime field index for data access
			}
			dynFields = append(dynFields, dynFieldDesc)
			isDynamic = true
			size += 4
		} else {
			// A fixed section is addressed by 32-bit offsets, so it is bounded
			// to the SSZ size limit like every other size.
			if typeDesc.Size > sszutils.MaxSszSize-size {
				return fmt.Errorf("container byte size exceeds the SSZ size limit")
			}
			size += typeDesc.Size
		}

		desc.SszTypeFlags |= fieldDesc.Type.SszTypeFlags & (ssztypes.SszTypeFlagHasDynamicSize | ssztypes.SszTypeFlagHasDynamicMax | ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagHasMaxExpr | ssztypes.SszTypeFlagSizerWidth)
		fields = append(fields, fieldDesc)
		fieldHasIndex = append(fieldHasIndex, hasIndex)
	}

	// A container must have at least one SSZ-encodable (exported, non-excluded)
	// field. A zero-field container serializes to 0 bytes with an ambiguous root,
	// which the SSZ spec forbids; reflection rejects it too. Reject it here so the
	// generator cannot emit methods that bypass that validation.
	if len(fields) == 0 {
		return fmt.Errorf("container type has no SSZ fields, which is invalid per the SSZ spec")
	}

	containerDesc := &ssztypes.ContainerDescriptor{
		Fields:    fields,
		DynFields: dynFields,
	}
	desc.ContainerDesc = containerDesc

	// A container is progressive if it carries ssz-index tags or was declared
	// progressive via the ssz-type hint. Assign active-field indices: a tagged
	// field keeps its (strictly increasing) index; an untagged field takes the
	// previous field's index + 1. With no tags this yields the default 0, 1, 2, ...
	// sequence, so a progressive container never falls back to all-zero indices
	// (a 1-bit active_fields bitvector for N field roots is illegal per EIP-8016).
	if hasAnyIndexTag || desc.SszType == ssztypes.SszProgressiveContainerType {
		nextIndex := uint16(0)
		for i := range fields {
			if i < len(fieldHasIndex) && fieldHasIndex[i] {
				if fields[i].SszIndex < nextIndex {
					return fmt.Errorf("progressive container requires increasing ssz-index values (field %s has index %d, expected >= %d)",
						fields[i].Name, fields[i].SszIndex, nextIndex)
				}
			} else {
				// The auto-increment must respect the same 255 ceiling explicit
				// tags are checked against above; a higher index needs an
				// active-fields bitvector wider than the 32 bytes the hashers
				// support.
				if nextIndex > 255 {
					return fmt.Errorf("ssz-index %d assigned to field %q exceeds the supported maximum of 255", nextIndex, fields[i].Name)
				}
				fields[i].SszIndex = nextIndex
			}
			nextIndex = fields[i].SszIndex + 1
		}
		desc.SszType = ssztypes.SszProgressiveContainerType
	}

	desc.Len = size
	if isDynamic {
		desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
		desc.Size = 0
	} else {
		desc.Size = size
	}

	return nil
}

func (p *Parser) buildVectorDescriptor(desc *ssztypes.TypeDescriptor, dataType, schemaType types.Type, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint, typeHints []ssztypes.SszTypeHint) error {
	var schemaElemType types.Type
	var dataElemType types.Type
	var length int64

	arrayLen := uint64(0)
	if arrType, isArr := schemaType.(*types.Array); isArr {
		arrayLen = uint64(arrType.Len())
	}
	if err := ssztypes.RejectMaxOnVector(sizeHints, maxSizeHints, arrayLen, schemaType.String()); err != nil {
		return err
	}

	// Extract element type from schema (determines SSZ layout)
	switch t := schemaType.(type) {
	case *types.Array:
		schemaElemType = t.Elem()
		length = t.Len()
		// A concrete hint (Size > 0) or a bitvector's literal bit size (incl.
		// ssz-bitsize:"0", rejected below as a zero-length bitvector) is
		// applied, as the type cache does; a bit size named by an expression
		// nothing supplied a value for falls back to the array's own length.
		if len(sizeHints) > 0 && (sizeHints[0].Size > 0 || (sizeHints[0].Bits && sizeHints[0].Expr == "" && desc.SszType == ssztypes.SszBitvectorType)) {
			byteSize := sizeHints[0].Size
			if sizeHints[0].Bits {
				// See the SszCustomType branch above: bounded input, uint64 domain avoids overflow.
				byteSize = int64((uint64(byteSize) + 7) / 8) // ceil up to the next multiple of 8
			}
			if byteSize > length {
				return fmt.Errorf("size hint for vector type is greater than the length of the array (%d > %d)", byteSize, length)
			}
			length = byteSize
		}
	case *types.Slice:
		schemaElemType = t.Elem()
		switch {
		case len(sizeHints) > 0 && sizeHints[0].Size > 0:
			length = sizeHints[0].Size
			if sizeHints[0].Bits {
				// See the SszCustomType branch above: bounded input, uint64 domain avoids overflow.
				length = int64((uint64(length) + 7) / 8) // ceil up to the next multiple of 8
			}
		case len(sizeHints) > 0 && sizeHints[0].Expr != "":
			// Length comes purely from a runtime dynssz-size expression with no
			// static ssz-size fallback. Leave the static length at 0; the
			// generated code resolves desc.SizeExpression at runtime.
			length = 0
		default:
			return fmt.Errorf("vector slice type requires explicit size hint")
		}
	case *types.Basic:
		if t.Kind() == types.String {
			// String as vector
			switch {
			case len(sizeHints) > 0 && sizeHints[0].Size > 0:
				length = sizeHints[0].Size
				if sizeHints[0].Bits {
					// See the SszCustomType branch above: bounded input, uint64 domain avoids overflow.
					length = int64((uint64(length) + 7) / 8) // ceil up to the next multiple of 8
				}
				desc.GoTypeFlags |= ssztypes.GoTypeFlagIsByteArray
				schemaElemType = byteType
			case len(sizeHints) > 0 && sizeHints[0].Expr != "":
				length = 0
				desc.GoTypeFlags |= ssztypes.GoTypeFlagIsByteArray
				schemaElemType = byteType
			default:
				return fmt.Errorf("string vector type requires explicit size hint")
			}
		} else {
			return fmt.Errorf("unsupported vector base type: %v", t.Kind())
		}
	default:
		return fmt.Errorf("unsupported vector type: %T", schemaType)
	}

	// Extract element type from data type
	switch t := dataType.(type) {
	case *types.Array:
		dataElemType = t.Elem()
	case *types.Slice:
		dataElemType = t.Elem()
	case *types.Basic:
		if t.Kind() == types.String {
			dataElemType = byteType
		} else {
			dataElemType = schemaElemType // fallback to schema for primitives
		}
	default:
		dataElemType = schemaElemType // fallback to schema
	}

	childTypeHints := []ssztypes.SszTypeHint{}
	if len(typeHints) > 1 {
		childTypeHints = typeHints[1:]
	}
	childSizeHints := []ssztypes.SszSizeHint{}
	if len(sizeHints) > 1 {
		childSizeHints = sizeHints[1:]
	}
	childMaxSizeHints := []ssztypes.SszMaxSizeHint{}
	if len(maxSizeHints) > 1 {
		childMaxSizeHints = maxSizeHints[1:]
	}

	// Build element descriptor traversing both type trees
	elemDesc, err := p.buildTypeDescriptor(dataElemType, schemaElemType, childTypeHints, childSizeHints, childMaxSizeHints)
	if err != nil {
		return fmt.Errorf("failed to build vector element descriptor: %v", err)
	}
	desc.ElemDesc = elemDesc
	desc.Len = length

	// A bitvector is a sequence of bits stored in bytes; a string holds text.
	// The reflection type cache applies the same rule.
	if desc.SszType == ssztypes.SszBitvectorType && desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
		return fmt.Errorf("bitvector ssz type can only be represented by byte slices or arrays, got string")
	}
	if desc.SszType == ssztypes.SszBitvectorType && elemDesc.Kind != reflect.Uint8 {
		return fmt.Errorf("bitvector ssz type can only be represented by byte slices or arrays, got %v", elemDesc.Kind)
	}

	// Per the SSZ spec, Vector[type, 0] and Bitvector[0] are illegal: a vector
	// must have a length greater than zero (e.g. a [0]T array). A vector whose
	// length is supplied purely by a runtime dynssz-size expression legitimately
	// carries a static length of 0 here (the expression resolves at runtime), so
	// only reject a genuine static zero length.
	if desc.Len == 0 && (desc.SizeExpression == nil || p.NoDelegation) {
		return fmt.Errorf("vector type %v has zero length, which is invalid per the SSZ spec", schemaType)
	}

	// The bulk byte code copies through the data value as a plain []byte, so
	// the flag follows the data element type: a named uint8 element (or a
	// view whose data element is one) is emitted element-wise.
	if p.isByteType(dataElemType) {
		desc.GoTypeFlags |= ssztypes.GoTypeFlagIsByteArray
	}

	desc.SszTypeFlags |= elemDesc.SszTypeFlags & (ssztypes.SszTypeFlagHasDynamicSize | ssztypes.SszTypeFlagHasDynamicMax | ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagHasMaxExpr | ssztypes.SszTypeFlagSizerWidth)

	// Calculate size
	// A vector's length is a size itself; a vector of variable-size elements
	// also leads with one 4-byte offset per element inside its fixed section.
	if length > sszutils.MaxSszSize {
		return fmt.Errorf("vector length %d exceeds the SSZ size limit", length)
	}
	if elemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
		if length > sszutils.MaxSszSize/4 {
			return fmt.Errorf("vector length %d exceeds the SSZ offset table limit", length)
		}
		desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
		desc.Size = 0
	} else {
		// A vector's byte size is bounded to the SSZ size limit like every
		// other size. The bound is checked by division so the product itself
		// cannot wrap first.
		if length > 0 && elemDesc.Size > sszutils.MaxSszSize/length {
			return fmt.Errorf("vector byte size %d*%d exceeds the SSZ size limit", elemDesc.Size, length)
		}
		desc.Size = length * elemDesc.Size
	}

	return nil
}

func (p *Parser) buildListDescriptor(desc *ssztypes.TypeDescriptor, dataType, schemaType types.Type, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint, typeHints []ssztypes.SszTypeHint) error {
	var schemaElemType types.Type
	var dataElemType types.Type

	// Extract element type from schema (determines SSZ layout)
	switch t := schemaType.(type) {
	case *types.Slice:
		schemaElemType = t.Elem()
	case *types.Basic:
		if t.Kind() == types.String {
			// String as list - set byte array flag and make dynamic
			desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
			desc.Size = 0
			desc.GoTypeFlags |= ssztypes.GoTypeFlagIsByteArray
			schemaElemType = byteType
		} else {
			return fmt.Errorf("unsupported list base type: %v", t.Kind())
		}
	default:
		return fmt.Errorf("unsupported list type: %T", schemaType)
	}

	// Extract element type from data type
	switch t := dataType.(type) {
	case *types.Slice:
		dataElemType = t.Elem()
	case *types.Basic:
		if t.Kind() == types.String {
			dataElemType = byteType
		} else {
			dataElemType = schemaElemType // fallback to schema for primitives
		}
	default:
		dataElemType = schemaElemType // fallback to schema
	}

	childTypeHints := []ssztypes.SszTypeHint{}
	if len(typeHints) > 1 {
		childTypeHints = typeHints[1:]
	}
	childSizeHints := []ssztypes.SszSizeHint{}
	if len(sizeHints) > 1 {
		childSizeHints = sizeHints[1:]
	}
	childMaxSizeHints := []ssztypes.SszMaxSizeHint{}
	if len(maxSizeHints) > 1 {
		childMaxSizeHints = maxSizeHints[1:]
	}

	// Lists cannot have a fixed ssz-size; that's a vector.
	if len(sizeHints) > 0 && sizeHints[0].Size > 0 && !sizeHints[0].Dynamic {
		return fmt.Errorf("list types cannot have a fixed ssz-size (use ssz-max for lists, or ssz-size with vector type)")
	}

	// A list is always dynamic (offset-encoded). Mark it before descending into
	// the element so a recursive back-edge landing on this descriptor already
	// sees its final layout classification.
	desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
	desc.Size = 0

	// Build element descriptor traversing both type trees. A list is offset-encoded
	// (variable-length), so descending into its element is a legal recursion
	// boundary — bump the dynamic-nesting depth for cycle detection.
	p.dynDepth++
	elemDesc, err := p.buildTypeDescriptor(dataElemType, schemaElemType, childTypeHints, childSizeHints, childMaxSizeHints)
	p.dynDepth--
	if err != nil {
		return fmt.Errorf("failed to build list element descriptor: %v", err)
	}
	desc.ElemDesc = elemDesc

	// The bulk byte code copies through the data value as a plain []byte, so
	// the flag follows the data element type: a named uint8 element (or a
	// view whose data element is one) is emitted element-wise.
	if p.isByteType(dataElemType) {
		desc.GoTypeFlags |= ssztypes.GoTypeFlagIsByteArray
	}

	desc.SszTypeFlags |= elemDesc.SszTypeFlags & (ssztypes.SszTypeFlagHasDynamicSize | ssztypes.SszTypeFlagHasDynamicMax | ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagHasMaxExpr | ssztypes.SszTypeFlagSizerWidth)

	// The reflection type cache applies the same rule, so a type either
	// hashes in both engines or in neither.
	ssztypes.MarkNoSszRoot(p.ExtendedTypes, desc)

	return nil
}

func (p *Parser) buildBitlistDescriptor(desc *ssztypes.TypeDescriptor, dataType, schemaType types.Type) error {
	schemaSlice, ok := schemaType.(*types.Slice)
	if !ok {
		return fmt.Errorf("bitlist type can only be represented by slice types, got %T", schemaType)
	}
	dataSlice, ok := dataType.(*types.Slice)
	if !ok {
		return fmt.Errorf("bitlist type can only be represented by slice types, got %T", dataType)
	}
	dataElemType, schemaElemType := dataSlice.Elem(), schemaSlice.Elem()

	// Build the element descriptor from the (data, schema) element pair, as a
	// list does.
	elemDesc, err := p.buildTypeDescriptor(dataElemType, schemaElemType, nil, nil, nil)
	if err != nil {
		return fmt.Errorf("failed to build bitlist element descriptor: %v", err)
	}
	desc.ElemDesc = elemDesc

	// A named uint8 element is viewed as a byte without copying; a pointer
	// element has no such view.
	if elemDesc.Kind != reflect.Uint8 || elemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		return fmt.Errorf("bitlist ssz type can only be represented by byte slices, got []%v", dataElemType)
	}

	// Bitlists are always dynamic
	desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
	desc.Size = 0
	// The bulk byte code reads the data value as a plain []byte, so the flag
	// follows the data element type as it does for lists and vectors; a named
	// uint8 element (or a view whose data element is one) goes through a byte
	// view instead.
	if p.isByteType(dataElemType) {
		desc.GoTypeFlags |= ssztypes.GoTypeFlagIsByteArray
	}

	// The reflection type cache builds bitlists through its list builder, which
	// applies this there; this parser splits them into their own builder, so it
	// has to repeat it or the two engines would classify the same bitlist
	// differently.
	ssztypes.MarkNoSszRoot(p.ExtendedTypes, desc)

	return nil
}

func (p *Parser) buildCompatibleUnionDescriptor(desc *ssztypes.TypeDescriptor, dataNamed, schemaNamed *types.Named) error {
	// Extract generic type arguments from CompatibleUnion[T] for schema (determines SSZ layout)
	schemaTypeArgs := schemaNamed.TypeArgs()
	if schemaTypeArgs == nil || schemaTypeArgs.Len() != 1 {
		return fmt.Errorf("CompatibleUnion must have exactly 1 type argument")
	}

	schemaDescriptorType := schemaTypeArgs.At(0) // T - the schema descriptor struct

	// The descriptor must be a struct type
	schemaDescriptorStruct, ok := schemaDescriptorType.Underlying().(*types.Struct)
	if !ok {
		return fmt.Errorf("CompatibleUnion descriptor must be a struct, got %T", schemaDescriptorType.Underlying())
	}

	// Check if we're using a view descriptor (data and schema types differ)
	isViewDescriptor := dataNamed != schemaNamed

	// Extract data descriptor struct if using view descriptor
	var dataDescriptorStruct *types.Struct
	var dataVariantMap map[string]types.Type
	if isViewDescriptor {
		dataTypeArgs := dataNamed.TypeArgs()
		if dataTypeArgs == nil || dataTypeArgs.Len() != 1 {
			return fmt.Errorf("data CompatibleUnion must have exactly 1 type argument")
		}
		dataDescriptorType := dataTypeArgs.At(0)
		var ok bool
		dataDescriptorStruct, ok = dataDescriptorType.Underlying().(*types.Struct)
		if !ok {
			return fmt.Errorf("data CompatibleUnion descriptor must be a struct, got %T", dataDescriptorType.Underlying())
		}
		// Build map of data variant field names to types
		dataVariantMap = make(map[string]types.Type, dataDescriptorStruct.NumFields())
		for i := 0; i < dataDescriptorStruct.NumFields(); i++ {
			field := dataDescriptorStruct.Field(i)
			dataVariantMap[field.Name()] = field.Type()
		}
	}

	// An ssz-index tag assigns an explicit selector value, e.g. 1-based
	// selectors for EIP-8016 conformant unions. Mixing tagged and untagged
	// variants would silently renumber the untagged ones, so require
	// all-or-none up front.
	indexTagCount := 0
	for i := 0; i < schemaDescriptorStruct.NumFields(); i++ {
		if p.extractSszIndex(schemaDescriptorStruct.Tag(i)) != "" {
			indexTagCount++
		}
	}
	if indexTagCount > 0 && indexTagCount != schemaDescriptorStruct.NumFields() {
		return fmt.Errorf("union descriptor mixes fields with and without ssz-index tags (all variants must carry one when any does)")
	}

	// EIP-8016 restricts union selectors to 1..127: 0 and the range above 127
	// are reserved. Default numbering follows field order starting at 1, so the
	// descriptor can hold at most 127 variants.
	if schemaDescriptorStruct.NumFields() > 127 {
		return fmt.Errorf("union descriptor has %d variants, but selectors are limited to 1..127", schemaDescriptorStruct.NumFields())
	}

	// Build union variants iterating over schema (determines SSZ layout)
	variantInfo := make(map[uint8]*ssztypes.TypeDescriptor)

	for i := 0; i < schemaDescriptorStruct.NumFields(); i++ {
		schemaField := schemaDescriptorStruct.Field(i)
		variantIndex := uint8(i) + 1 // Field order determines the default variant selector, starting at 1

		// A compatible union has no empty option; the None marker only names
		// one in the classic Union.
		if p.isNoneMarkerType(schemaField.Type()) {
			return fmt.Errorf("dynssz.None is not a valid compatible union variant (field %s): only the classic Union declares an empty option", schemaField.Name())
		}

		if indexStr := p.extractSszIndex(schemaDescriptorStruct.Tag(i)); indexStr != "" {
			idx, err := strconv.ParseUint(indexStr, 10, 8)
			if err != nil {
				return fmt.Errorf("invalid ssz-index for union variant %s: %v", schemaField.Name(), indexStr)
			}
			if idx < 1 || idx > 127 {
				return fmt.Errorf("union selector %d for field %s is outside the valid range 1..127", idx, schemaField.Name())
			}
			variantIndex = uint8(idx)
		}

		if _, exists := variantInfo[variantIndex]; exists {
			return fmt.Errorf("duplicate union selector %d (field %s)", variantIndex, schemaField.Name())
		}

		// Extract SSZ annotations from the schema field
		typeHints, sizeHints, maxSizeHints, err := p.parseFieldTags(p.joinFieldAnnotation(schemaDescriptorStruct.Tag(i), schemaField.Type()))
		if err != nil {
			return fmt.Errorf("failed to parse union variant field %s tags: %v", schemaField.Name(), err)
		}

		// Determine data and schema variant types
		schemaVariantType := schemaField.Type()
		var dataVariantType types.Type
		if isViewDescriptor {
			var ok bool
			dataVariantType, ok = dataVariantMap[schemaField.Name()]
			if !ok {
				return fmt.Errorf("data union missing variant %q defined in schema", schemaField.Name())
			}
		} else {
			dataVariantType = schemaVariantType
		}

		// Build variant type descriptor traversing both type trees
		variantDesc, err := p.buildTypeDescriptor(dataVariantType, schemaVariantType, typeHints, sizeHints, maxSizeHints)
		if err != nil {
			return fmt.Errorf("failed to build union variant %d descriptor: %v", variantIndex, err)
		}

		variantInfo[variantIndex] = variantDesc
		// The flags say whether any nested value depends on a spec value.
		desc.SszTypeFlags |= variantDesc.SszTypeFlags & (ssztypes.SszTypeFlagHasDynamicSize | ssztypes.SszTypeFlagHasDynamicMax | ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagHasMaxExpr | ssztypes.SszTypeFlagSizerWidth)
	}

	if len(variantInfo) == 0 {
		return fmt.Errorf("union descriptor struct has no fields")
	}

	desc.UnionVariants = variantInfo
	desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
	desc.Size = 0

	return nil
}

// isNoneMarkerType reports whether a descriptor field type is the classic
// union None marker (dynssz.None).
func (p *Parser) isNoneMarkerType(typ types.Type) bool {
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == "None" && named.Obj().Pkg().Path() == pkgPathDynssz
}

// buildUnionDescriptor builds a descriptor for classic spec unions. Selectors
// are the descriptor struct's 0-based field positions per the SSZ spec: the
// None marker is only legal as the first field (making selector 0 the empty
// option, with at least one further variant), selectors above 127 are
// reserved, and positional numbering leaves no room for ssz-index tags.
func (p *Parser) buildUnionDescriptor(desc *ssztypes.TypeDescriptor, dataNamed, schemaNamed *types.Named) error {
	schemaTypeArgs := schemaNamed.TypeArgs()
	if schemaTypeArgs == nil || schemaTypeArgs.Len() != 1 {
		return fmt.Errorf("union must have exactly 1 type argument")
	}

	schemaDescriptorType := schemaTypeArgs.At(0)
	schemaDescriptorStruct, ok := schemaDescriptorType.Underlying().(*types.Struct)
	if !ok {
		return fmt.Errorf("union descriptor must be a struct, got %T", schemaDescriptorType.Underlying())
	}

	isViewDescriptor := dataNamed != schemaNamed

	var dataVariantMap map[string]types.Type
	if isViewDescriptor {
		dataTypeArgs := dataNamed.TypeArgs()
		if dataTypeArgs == nil || dataTypeArgs.Len() != 1 {
			return fmt.Errorf("data Union must have exactly 1 type argument")
		}
		dataDescriptorStruct, ok := dataTypeArgs.At(0).Underlying().(*types.Struct)
		if !ok {
			return fmt.Errorf("data Union descriptor must be a struct, got %T", dataTypeArgs.At(0).Underlying())
		}
		dataVariantMap = make(map[string]types.Type, dataDescriptorStruct.NumFields())
		for i := 0; i < dataDescriptorStruct.NumFields(); i++ {
			field := dataDescriptorStruct.Field(i)
			dataVariantMap[field.Name()] = field.Type()
		}
	}

	numFields := schemaDescriptorStruct.NumFields()
	if numFields == 0 {
		return fmt.Errorf("union descriptor struct has no fields")
	}
	// Selectors above 127 are reserved, so positions 0..127 bound the count.
	if numFields > 128 {
		return fmt.Errorf("union descriptor has %d variants, but selectors are limited to 0..127", numFields)
	}

	variantInfo := make(map[uint8]*ssztypes.TypeDescriptor, numFields)

	for i := 0; i < numFields; i++ {
		schemaField := schemaDescriptorStruct.Field(i)

		if p.extractSszIndex(schemaDescriptorStruct.Tag(i)) != "" {
			return fmt.Errorf("union selectors are positional; ssz-index tag on field %s is not allowed", schemaField.Name())
		}

		if p.isNoneMarkerType(schemaField.Type()) {
			if i != 0 {
				return fmt.Errorf("the None option is only legal as the first union variant (field %s is at position %d)", schemaField.Name(), i)
			}
			if numFields < 2 {
				return fmt.Errorf("a union declaring None must offer at least one further variant")
			}
			desc.SszTypeFlags |= ssztypes.SszTypeFlagHasNoneVariant
			continue
		}

		typeHints, sizeHints, maxSizeHints, err := p.parseFieldTags(p.joinFieldAnnotation(schemaDescriptorStruct.Tag(i), schemaField.Type()))
		if err != nil {
			return fmt.Errorf("failed to parse union variant field %s tags: %v", schemaField.Name(), err)
		}

		schemaVariantType := schemaField.Type()
		var dataVariantType types.Type
		if isViewDescriptor {
			var ok bool
			dataVariantType, ok = dataVariantMap[schemaField.Name()]
			if !ok {
				return fmt.Errorf("data union missing variant %q defined in schema", schemaField.Name())
			}
		} else {
			dataVariantType = schemaVariantType
		}

		variantDesc, err := p.buildTypeDescriptor(dataVariantType, schemaVariantType, typeHints, sizeHints, maxSizeHints)
		if err != nil {
			return fmt.Errorf("failed to build union variant %d descriptor: %v", i, err)
		}

		variantInfo[uint8(i)] = variantDesc
		// The flags say whether any nested value depends on a spec value.
		desc.SszTypeFlags |= variantDesc.SszTypeFlags & (ssztypes.SszTypeFlagHasDynamicSize | ssztypes.SszTypeFlagHasDynamicMax | ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagHasMaxExpr | ssztypes.SszTypeFlagSizerWidth)
	}

	desc.UnionVariants = variantInfo
	desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
	desc.Size = 0

	return nil
}

func (p *Parser) buildTypeWrapperDescriptor(desc *ssztypes.TypeDescriptor, dataNamed, schemaNamed *types.Named, _ []ssztypes.SszTypeHint, _ []ssztypes.SszSizeHint, _ []ssztypes.SszMaxSizeHint) error {
	// Extract generic type arguments from TypeWrapper[D, T] for schema (determines SSZ layout)
	var schemaDescriptorType types.Type
	var schemaWrappedType types.Type
	var isTypeWrapper = false

	schemaTypeArgs := schemaNamed.TypeArgs()
	if schemaTypeArgs != nil && schemaTypeArgs.Len() == 2 {
		schemaDescriptorType = schemaTypeArgs.At(0) // D - the schema descriptor struct
		schemaWrappedType = schemaTypeArgs.At(1)    // T - the schema wrapped type
		isTypeWrapper = true
	} else {
		schemaDescriptorType = schemaNamed
	}

	// The descriptor must be a struct type
	schemaDescriptorStruct, ok := schemaDescriptorType.Underlying().(*types.Struct)
	if !ok {
		return fmt.Errorf("TypeWrapper descriptor must be a struct, got %T", schemaDescriptorType.Underlying())
	}

	// The descriptor must have exactly 1 SSZ field; excluded fields are ignored
	schemaFieldIndex, err := singleSszFieldIndex(schemaDescriptorStruct)
	if err != nil {
		return fmt.Errorf("TypeWrapper descriptor %v", err)
	}

	// Index of the wrapped value field in the runtime struct. A generic
	// TypeWrapper always holds its value in field 0 (Data); a tagged wrapper
	// struct holds it at its single SSZ field, which excluded fields may
	// precede.
	wrappedFieldIndex := 0
	if !isTypeWrapper {
		wrappedFieldIndex = schemaFieldIndex
	}

	// Extract SSZ annotations from the schema descriptor field
	schemaField := schemaDescriptorStruct.Field(schemaFieldIndex)
	fieldTypeHints, fieldSizeHints, fieldMaxSizeHints, err := p.parseFieldTags(p.joinFieldAnnotation(schemaDescriptorStruct.Tag(schemaFieldIndex), schemaField.Type()))
	if err != nil {
		return fmt.Errorf("failed to parse TypeWrapper descriptor field tags: %v", err)
	}

	// Verify the schema field type matches the schema wrapped type
	if !isTypeWrapper {
		schemaWrappedType = schemaField.Type()
	} else if !types.Identical(schemaField.Type(), schemaWrappedType) {
		return fmt.Errorf("TypeWrapper descriptor field type %v does not match wrapped type %v", schemaField.Type(), schemaWrappedType)
	}

	// Determine data wrapped type
	var dataWrappedType types.Type
	if dataNamed != schemaNamed {
		// Extract data wrapped type from data TypeWrapper
		if isTypeWrapper {
			dataTypeArgs := dataNamed.TypeArgs()
			if dataTypeArgs == nil || dataTypeArgs.Len() != 2 {
				return fmt.Errorf("data TypeWrapper must have exactly 2 type arguments")
			}

			dataWrappedType = dataTypeArgs.At(1) // T - the data wrapped type
		} else {
			dataStruct, ok := dataNamed.Underlying().(*types.Struct)
			if !ok {
				return fmt.Errorf("data TypeWrapper descriptor must be a struct, got %T", dataNamed.Underlying())
			}
			dataFieldIndex, err2 := singleSszFieldIndex(dataStruct)
			if err2 != nil {
				return fmt.Errorf("data TypeWrapper descriptor %v", err2)
			}
			wrappedFieldIndex = dataFieldIndex

			dataField := dataStruct.Field(dataFieldIndex)
			dataWrappedType = dataField.Type()
		}
	} else {
		dataWrappedType = schemaWrappedType
	}

	// Build the wrapped type descriptor traversing both type trees
	wrappedDesc, err := p.buildTypeDescriptor(dataWrappedType, schemaWrappedType, fieldTypeHints, fieldSizeHints, fieldMaxSizeHints)
	if err != nil {
		return fmt.Errorf("failed to build TypeWrapper wrapped type descriptor: %v", err)
	}

	// Store wrapper information
	desc.ElemDesc = wrappedDesc
	desc.WrapperFieldIndex = uint32(wrappedFieldIndex)

	// The TypeWrapper inherits properties from the wrapped type
	desc.Size = wrappedDesc.Size
	desc.SszTypeFlags |= wrappedDesc.SszTypeFlags & (ssztypes.SszTypeFlagIsDynamic | ssztypes.SszTypeFlagHasDynamicSize | ssztypes.SszTypeFlagHasDynamicMax | ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagHasMaxExpr | ssztypes.SszTypeFlagSizerWidth)

	return nil
}

func (p *Parser) buildOptionalDescriptor(desc *ssztypes.TypeDescriptor, dataType, schemaType types.Type, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint, typeHints []ssztypes.SszTypeHint) error {
	// Optional is always dynamic size (1 byte for presence + variable data)
	desc.Size = 0
	desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic

	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer == 0 {
		return fmt.Errorf("optional ssz type can only be represented by pointer types, got %v", desc.Kind)
	}

	childSizeHints := []ssztypes.SszSizeHint{}
	if len(sizeHints) > 1 {
		childSizeHints = sizeHints[1:]
	}

	childMaxSizeHints := []ssztypes.SszMaxSizeHint{}
	if len(maxSizeHints) > 1 {
		childMaxSizeHints = maxSizeHints[1:]
	}

	childTypeHints := []ssztypes.SszTypeHint{}
	if len(typeHints) > 1 {
		childTypeHints = typeHints[1:]
	}

	// Optional is dynamic-size (presence-gated), a legal recursion boundary.
	p.dynDepth++
	elemDesc, err := p.buildTypeDescriptor(dataType, schemaType, childTypeHints, childSizeHints, childMaxSizeHints)
	p.dynDepth--
	if err != nil {
		return err
	}

	desc.ElemDesc = elemDesc

	// The Optional inherits properties from the child type
	desc.SszTypeFlags |= elemDesc.SszTypeFlags & (ssztypes.SszTypeFlagIsDynamic | ssztypes.SszTypeFlagHasDynamicSize | ssztypes.SszTypeFlagHasDynamicMax | ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagHasMaxExpr | ssztypes.SszTypeFlagSizerWidth)

	return nil
}

// buildOptionalListDescriptor builds a descriptor for optional-list types.
//
// An optional-list expresses a Go pointer as a canonical SSZ List[T, 1]:
// nil encodes as an empty list (no bytes), non-nil encodes as a list with a
// single element. Unlike SszOptionalType, this is a canonical SSZ encoding
// with no custom presence flag and is allowed regardless of ExtendedTypes.
func (p *Parser) buildOptionalListDescriptor(desc *ssztypes.TypeDescriptor, dataType, schemaType types.Type, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint, typeHints []ssztypes.SszTypeHint) error {
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer == 0 {
		return fmt.Errorf("optional-list ssz type can only be represented by pointer types, got %v", desc.Kind)
	}

	// The optional-list frames the Go pointer as List[T, 1]. That framing consumes
	// the leading ssz-type dimension (the "optional-list" hint itself), but it has
	// no size or max of its own — the list limit is fixed at 1 — so it consumes no
	// ssz-size / ssz-max dimension. The remaining size/max hints belong to the
	// pointed-to element T and must be forwarded in full, exactly as a plain
	// pointer forwards them (e.g. `*[]uint16 ssz-size:"2"` -> Vector[uint16,2]).
	// Peeling them here dropped the element's constraint and mis-classified a
	// fixed inner vector as a variable list.
	childSizeHints := sizeHints

	childMaxSizeHints := maxSizeHints

	childTypeHints := []ssztypes.SszTypeHint{}
	if len(typeHints) > 1 {
		childTypeHints = typeHints[1:]
	}

	// canonical List[T, 1]: always dynamic, limit fixed at 1 element. Mark it
	// before descending into the element so a recursive back-edge landing on this
	// descriptor already sees its final layout classification.
	desc.Size = 0
	desc.Limit = 1
	desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic | ssztypes.SszTypeFlagHasLimit

	// Optional-list is a canonical List[T, 1] (variable-length), a legal boundary.
	p.dynDepth++
	elemDesc, err := p.buildTypeDescriptor(dataType, schemaType, childTypeHints, childSizeHints, childMaxSizeHints)
	p.dynDepth--
	if err != nil {
		return err
	}

	desc.ElemDesc = elemDesc
	desc.SszTypeFlags |= elemDesc.SszTypeFlags & (ssztypes.SszTypeFlagHasDynamicSize | ssztypes.SszTypeFlagHasDynamicMax | ssztypes.SszTypeFlagHasSizeExpr | ssztypes.SszTypeFlagHasMaxExpr | ssztypes.SszTypeFlagSizerWidth)

	// A present element of zero size would leave the region as empty as an
	// absent one. No static zero-size element can be built here: a custom
	// type without a size hint is dynamic and a zero size hint is rejected,
	// so the generated methods check a spec-sized element at run time.

	return nil
}

func (p *Parser) buildBigIntDescriptor(desc *ssztypes.TypeDescriptor, dataType types.Type) error {
	// A big integer is read and written through big.Int's methods, whether
	// the type was detected or hinted, so the data type has to be big.Int.
	named, ok := types.Unalias(dataType).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != pkgPathBig || named.Obj().Name() != typeNameExternalInt {
		return fmt.Errorf("bigint ssz type can only be represented by math/big.Int, got %v", dataType)
	}
	desc.Size = 0
	desc.SszTypeFlags |= ssztypes.SszTypeFlagIsDynamic
	return nil
}

// joinFieldAnnotation puts a field tag in front of its type's annotation, so
// the field overrides it per key. An alias or pointer resolves to the type it
// names, as at run time.
func (p *Parser) joinFieldAnnotation(tag string, fieldType types.Type) string {
	if p.AnnotationResolver == nil {
		return tag
	}
	annotationType := types.Unalias(fieldType)
	if ptr, ok := annotationType.(*types.Pointer); ok {
		annotationType = types.Unalias(ptr.Elem())
	}
	if annTag := p.AnnotationResolver(annotationType); annTag != "" {
		return string(ssztypes.JoinFieldAnnotationTag(reflect.StructTag(tag), annTag))
	}
	return tag
}

func (p *Parser) parseFieldTags(tag string) (typeHints []ssztypes.SszTypeHint, sizeHints []ssztypes.SszSizeHint, maxSizeHints []ssztypes.SszMaxSizeHint, err error) {
	return ssztypes.ParseTags(tag)
}

// ParseTags parses SSZ annotations from a string in struct tag format.
// This is a convenience re-export of ssztypes.ParseTags for backward
// compatibility with code that imports codegen.ParseTags.
func ParseTags(tag string) ([]ssztypes.SszTypeHint, []ssztypes.SszSizeHint, []ssztypes.SszMaxSizeHint, error) {
	return ssztypes.ParseTags(tag)
}

// rejectZeroSizeHint rejects an explicit literal ssz-size:"0" on a slice or
// string: a zero-length vector is not valid SSZ, and silently degrading to an
// unbounded list would drop the intended constraint entirely. Dynamic ("?")
// and expression-based dimensions are unaffected. Mirrors the reflection
// typecache check.
func rejectZeroSizeHint(sizeHints []ssztypes.SszSizeHint) error {
	if len(sizeHints) > 0 && !sizeHints[0].Dynamic && sizeHints[0].Expr == "" && sizeHints[0].Size == 0 {
		return fmt.Errorf("ssz-size 0 is not a valid vector size (zero-length vectors are illegal in SSZ)")
	}
	return nil
}

func (p *Parser) extractSszIndex(tag string) string {
	if tag == "" {
		return ""
	}
	structTag := reflect.StructTag(tag)
	if index, ok := structTag.Lookup("ssz-index"); ok {
		return index
	}
	return ""
}

func (p *Parser) isByteType(typ types.Type) bool {
	basic, ok := types.Unalias(typ).(*types.Basic)
	return ok && basic.Kind() == types.Uint8
}

// getTypeKindString returns a string representation of a go/types type's kind.
func (p *Parser) getTypeKindString(typ types.Type) string {
	switch t := typ.(type) {
	case *types.Basic:
		return fmt.Sprintf("basic:%v", t.Kind())
	case *types.Array:
		return "array"
	case *types.Slice:
		return "slice"
	case *types.Struct:
		return "struct"
	case *types.Pointer:
		return "pointer"
	case *types.Map:
		return "map"
	case *types.Chan:
		return "chan"
	case *types.Signature:
		return "func"
	case *types.Interface:
		return "interface"
	default:
		return "unknown"
	}
}

// Interface compatibility checks using proper go/types interface implementation checking

// getFastsszCompatFlags returns the flag set naming each fastssz-style
// method the type provides. Each is probed on its own, as the reflection type
// cache probes them, so a type is delegated to for the operations it can serve.
func (p *Parser) getFastsszCompatFlags(typ types.Type) ssztypes.SszCompatFlag {
	methodSet := types.NewMethodSet(typ)

	var flags ssztypes.SszCompatFlag
	if p.hasMethodWithSignature(methodSet, "MarshalSSZ", []string{}, []string{typeNameByteSlice, "error"}) {
		flags |= ssztypes.SszCompatFlagFastsszValueMarshaler
	}
	if p.hasMethodWithSignature(methodSet, "MarshalSSZTo", []string{typeNameByteSlice}, []string{typeNameByteSlice, "error"}) {
		flags |= ssztypes.SszCompatFlagFastsszBufferMarshaler
	}
	if p.hasMethodWithSignature(methodSet, "SizeSSZ", []string{}, []string{"int"}) {
		flags |= ssztypes.SszCompatFlagFastsszSizer
	}
	if p.hasMethodWithSignature(methodSet, "UnmarshalSSZ", []string{typeNameByteSlice}, []string{"error"}) {
		flags |= ssztypes.SszCompatFlagFastsszUnmarshaler
	}

	return flags
}

func (p *Parser) getFastsszHashCompatibility(typ types.Type) bool {
	methodSet := types.NewMethodSet(typ)
	return (p.hasMethodWithSignature(methodSet, "HashTreeRoot", []string{}, []string{"[32]byte", "error"}))
}

func (p *Parser) getHashTreeRootWithCompatibility(typ types.Type) bool {
	// Check if type has HashTreeRootWith method
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "HashTreeRootWith", []string{typeNameHashWalkerParam}, []string{"error"})
}

// getSizedHashTreeRootWithCompatibility reports whether the type has a
// HashTreeRootWith method whose walker interface has the ChunkSize method.
func (p *Parser) getSizedHashTreeRootWithCompatibility(typ types.Type) bool {
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "HashTreeRootWith", []string{typeNameSizedWalkerParam}, []string{"error"})
}

func (p *Parser) getDynamicMarshalerCompatibility(typ types.Type) bool {
	// Check if type has MarshalSSZDyn method
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "MarshalSSZDyn", []string{"DynamicSpecs", typeNameByteSlice}, []string{typeNameByteSlice, "error"})
}

func (p *Parser) getDynamicUnmarshalerCompatibility(typ types.Type) bool {
	// Check if type has UnmarshalSSZDyn method
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "UnmarshalSSZDyn", []string{"DynamicSpecs", typeNameByteSlice}, []string{"error"})
}

func (p *Parser) getDynamicEncoderCompatibility(typ types.Type) bool {
	// Check if type has MarshalSSZEncoder method
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "MarshalSSZEncoder", []string{"DynamicSpecs", "Encoder"}, []string{"error"})
}

func (p *Parser) getDynamicDecoderCompatibility(typ types.Type) bool {
	// Check if type has UnmarshalSSZDecoder method
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "UnmarshalSSZDecoder", []string{"DynamicSpecs", "Decoder"}, []string{"error"})
}

func (p *Parser) getDynamicSizerCompatibility(typ types.Type) bool {
	// Check if type has SizeSSZDyn method
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "SizeSSZDyn", []string{"DynamicSpecs"}, []string{"int"})
}

func (p *Parser) getDynamicHashRootCompatibility(typ types.Type) bool {
	// Check if type has HashTreeRootWithDyn method
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "HashTreeRootWithDyn", []string{"DynamicSpecs", "HashWalker"}, []string{"error"})
}

// View interface compatibility checks for fork-dependent SSZ schemas.
// These interfaces return function pointers that can be used if the view is supported.

func (p *Parser) getDynamicViewMarshalerCompatibility(typ types.Type) bool {
	// Check if type has MarshalSSZDynView method: func(view any) func(DynamicSpecs, []byte) ([]byte, error)
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "MarshalSSZDynView", []string{"any"}, []string{"func"})
}

func (p *Parser) getDynamicViewUnmarshalerCompatibility(typ types.Type) bool {
	// Check if type has UnmarshalSSZDynView method: func(view any) func(DynamicSpecs, []byte) error
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "UnmarshalSSZDynView", []string{"any"}, []string{"func"})
}

func (p *Parser) getDynamicViewEncoderCompatibility(typ types.Type) bool {
	// Check if type has MarshalSSZEncoderView method: func(view any) func(DynamicSpecs, Encoder) error
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "MarshalSSZEncoderView", []string{"any"}, []string{"func"})
}

func (p *Parser) getDynamicViewDecoderCompatibility(typ types.Type) bool {
	// Check if type has UnmarshalSSZDecoderView method: func(view any) func(DynamicSpecs, Decoder) error
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "UnmarshalSSZDecoderView", []string{"any"}, []string{"func"})
}

func (p *Parser) getDynamicViewSizerCompatibility(typ types.Type) bool {
	// Check if type has SizeSSZDynView method: func(view any) func(DynamicSpecs) int
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "SizeSSZDynView", []string{"any"}, []string{"func"})
}

func (p *Parser) getDynamicViewHashRootCompatibility(typ types.Type) bool {
	// Check if type has HashTreeRootWithDynView method: func(view any) func(DynamicSpecs, HashWalker) error
	methodSet := types.NewMethodSet(typ)
	return p.hasMethodWithSignature(methodSet, "HashTreeRootWithDynView", []string{"any"}, []string{"func"})
}

// Interface implementation checks using go/types proper interface checking

// Simple helper to check if a type has required methods
func (p *Parser) hasMethodWithSignature(methodSet *types.MethodSet, methodName string, paramTypes, returnTypes []string) bool {
	for i := 0; i < methodSet.Len(); i++ {
		method := methodSet.At(i)
		if method.Obj().Name() != methodName {
			continue
		}

		// Only a method declared directly on the type counts as delegation. A
		// promoted method (Index length > 1) comes from an embedded field and
		// would serialize just that field, silently dropping the type's other
		// fields, so the type must be walked as a container instead.
		if len(method.Index()) != 1 {
			continue
		}

		// Check method signature
		sig, ok := method.Type().(*types.Signature)
		if !ok {
			continue
		}

		// Check parameter count and types
		if sig.Params().Len() != len(paramTypes) {
			continue
		}

		// Check return value count and types
		if sig.Results().Len() != len(returnTypes) {
			continue
		}

		// Check parameter types
		for j := 0; j < sig.Params().Len() && j < len(paramTypes); j++ {
			paramType := sig.Params().At(j).Type()
			expectedType := paramTypes[j]
			if !p.typeMatches(paramType, expectedType) {
				goto nextMethod
			}
		}

		// Check return types
		for j := 0; j < sig.Results().Len() && j < len(returnTypes); j++ {
			returnType := sig.Results().At(j).Type()
			expectedType := returnTypes[j]
			if !p.typeMatches(returnType, expectedType) {
				goto nextMethod
			}
		}

		return true

	nextMethod:
	}
	return false
}

func (p *Parser) typeMatches(typ types.Type, expectedTypeStr string) bool {
	// Method signatures spell the view parameter as any, which go/types
	// represents as an alias; the checks below inspect the aliased type.
	typ = types.Unalias(typ)

	switch expectedTypeStr {
	case "-":
		return true
	case typeNameHashWalkerParam:
		// The library's walker must implement the parameter's interface:
		// every method of it is a walker method with the same signature.
		iface, ok := typ.Underlying().(*types.Interface)
		if !ok {
			return false
		}
		for i := range iface.NumMethods() {
			method := iface.Method(i)
			if key, ok := hashWalkerMethods[method.Name()]; !ok || goTypeKey(method.Type()) != key {
				return false
			}
		}
		return true
	case typeNameSizedWalkerParam:
		iface, ok := typ.Underlying().(*types.Interface)
		if !ok || !p.typeMatches(typ, typeNameHashWalkerParam) {
			return false
		}
		for i := range iface.NumMethods() {
			if iface.Method(i).Name() == "ChunkSize" {
				return true
			}
		}
		return false
	case typeNameByteSlice:
		if slice, ok := typ.(*types.Slice); ok {
			if basic, ok := types.Unalias(slice.Elem()).(*types.Basic); ok {
				return basic.Kind() == types.Uint8
			}
		}
	case "[32]byte":
		if array, ok := typ.(*types.Array); ok && array.Len() == 32 {
			if basic, ok := types.Unalias(array.Elem()).(*types.Basic); ok {
				return basic.Kind() == types.Uint8
			}
		}
	case typeNameError:
		if named, ok := typ.(*types.Named); ok {
			return named.Obj().Name() == typeNameError && named.Obj().Pkg() == nil
		}
	case typeNameInt:
		if basic, ok := types.Unalias(typ).(*types.Basic); ok {
			return basic.Kind() == types.Int
		}
	case "DynamicSpecs", "HashWalker", "Encoder", "Decoder":
		return true
	case "any":
		// Check for interface{} or any type
		if iface, ok := typ.(*types.Interface); ok {
			return iface.Empty()
		}
	case "func":
		// Check if it's a function type (signature)
		_, ok := typ.(*types.Signature)
		return ok
	}
	return false
}

// customSpecFlags returns the flag a custom type raises for the spec values it
// may use, as the reflection type cache raises it. A custom type is not
// traversed, so its methods say whether it needs the spec: one that carries a
// spec-aware method is treated as carrying a spec expression, and the types
// that hold it are not served by a static method that baked the values in.
func customSpecFlags(desc *ssztypes.TypeDescriptor) ssztypes.SszTypeFlag {
	if desc.SszType != ssztypes.SszCustomType || desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicMethods == 0 {
		return 0
	}
	return ssztypes.SszTypeFlagHasMaxExpr
}
