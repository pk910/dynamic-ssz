// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package codegen

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/types"
	"math"
	"math/bits"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

const (
	varNameVLen     = "vlen"
	varNameElemSize = "elemSize"
)

// convSuppressComment rides emitted lines that convert a resolved ctx.exprs
// value to int. The value is bounded by the platform-size guard emitted at
// resolution, but CodeQL and gosec do not carry range facts through array
// elements, so the exact conversion is flagged. gosec requires #nosec at the
// comment start; the lgtm marker is CodeQL's end-of-line suppression form
// (codeql[...] only works as a standalone line), matched anywhere in the
// comment, and takes effect in scans that include the alert-suppression
// queries.
const convSuppressComment = " // #nosec G115 lgtm[go/incorrect-integer-conversion] -- bounded by the platform-size guard at spec resolution"

// Generated error expression constants shared across codegen files.
const (
	errCodeBitvectorPadding     = "sszutils.ErrBitvectorPaddingFn()"
	errCodeUnionTypeMismatch    = "sszutils.ErrUnionTypeMismatchFn()"
	errCodeInvalidUnionVariant  = "sszutils.ErrInvalidUnionVariantFn()"
	errCodeBitlistNotTerminated = "sszutils.ErrBitlistNotTerminatedFn()"
	errCodeTrailingData         = "sszutils.ErrTrailingDataFn(diff)"
)

// specSetGenerator collects the spec expressions that the methods of one
// schema (a data type, or one view of it) resolve, numbers them, and emits the
// builder method that resolves them all at once. Each method then fetches the
// resolved set through sszutils.GetCachedSpecSet, which the DynSsz instance
// caches per schema type, instead of resolving every expression on entry. A
// view has a set of its own, so a view never resolves what another view or
// the data type declares.
type specSetGenerator struct {
	// typeName is the receiver of the builder: the data type's methods.
	typeName string
	// innerTypeName and schemaName key the cache: the data type, and the
	// schema its methods serve (the data type itself, or a view type).
	innerTypeName string
	schemaName    string
	fnName        string
	entries       []specSetEntry
	index         map[[32]byte]int
}

type specSetEntry struct {
	expr         string
	defaultValue uint64
	// floor marks a declared floor (see delegateFloor): a bound and never a
	// refusal, so a value that does not resolve, or lies beyond the SSZ size
	// limit, is held as zero, which the region gate skips.
	floor bool
}

func newSpecSetGenerator(typeName, innerTypeName, schemaName, fnName string) *specSetGenerator {
	return &specSetGenerator{
		typeName:      typeName,
		innerTypeName: innerTypeName,
		schemaName:    schemaName,
		fnName:        fnName,
		index:         make(map[[32]byte]int),
	}
}

// indexOf returns the set index of expr with defaultValue, adding the
// expression on its first use. A floor and a value of the same expression
// are separate entries.
func (s *specSetGenerator) indexOf(expr string, defaultValue uint64, floor bool) int {
	key := sha256.Sum256(fmt.Appendf(nil, "%v\n%s\n%v", floor, expr, defaultValue))
	if idx, ok := s.index[key]; ok {
		return idx
	}
	idx := len(s.entries)
	s.entries = append(s.entries, specSetEntry{expr: expr, defaultValue: defaultValue, floor: floor})
	s.index[key] = idx
	return idx
}

// emit writes the builder method of the schema; nothing when its methods
// resolve no expression.
func (s *specSetGenerator) emit(codeBuilder *strings.Builder) {
	if len(s.entries) == 0 {
		return
	}
	served := ""
	if s.schemaName != s.innerTypeName {
		served = fmt.Sprintf(" serving the %s", s.schemaName)
	}
	appendCode(codeBuilder, 0, "// %s resolves the spec expressions the SSZ methods of the %s%s use.\n", s.fnName, s.typeName, served)
	appendCode(codeBuilder, 0, "func (t %s) %s(ds sszutils.DynamicSpecs) ([]uint64, error) {\n", s.typeName, s.fnName)
	appendCode(codeBuilder, 1, "exprs := make([]uint64, %d)\n", len(s.entries))
	// A floor resolves without an error to return; only a value needs err.
	if slices.ContainsFunc(s.entries, func(entry specSetEntry) bool { return !entry.floor }) {
		appendCode(codeBuilder, 1, "var err error\n")
	}
	for idx, entry := range s.entries {
		if entry.floor {
			appendCode(codeBuilder, 1, "if floor, floorErr := sszutils.ResolveSpecValueWithDefault(ds, \"%s\", %d); floorErr == nil && floor <= sszutils.MaxSszSize {\n", entry.expr, entry.defaultValue)
			appendCode(codeBuilder, 2, "exprs[%d] = floor\n", idx)
			appendCode(codeBuilder, 1, "}\n")
			continue
		}
		appendCode(codeBuilder, 1, "if exprs[%d], err = sszutils.ResolveSpecValueWithDefault(ds, \"%s\", %d); err != nil {\n", idx, entry.expr, entry.defaultValue)
		appendCode(codeBuilder, 2, "return nil, err\n")
		appendCode(codeBuilder, 1, "}\n")
	}
	appendCode(codeBuilder, 1, "return exprs, nil\n")
	appendCode(codeBuilder, 0, "}\n\n")
}

// exprVarGenerator names the resolved spec expressions inside one method body
// and emits the method's prelude: the fetch of the type's resolved set, the
// locals bound from it, and the bounds the body relies on.
type exprVarGenerator struct {
	prefix  string
	set     *specSetGenerator
	retVars string
	// isSlice makes the body refer to the set's elements in place, through
	// the encoder context's field named by prefix, instead of locals.
	isSlice bool
	used    bool
	codeBuf *strings.Builder
	varMap  map[[32]byte]string
}

func newExprVarGenerator(prefix string, set *specSetGenerator) *exprVarGenerator {
	return &exprVarGenerator{
		prefix:  prefix,
		set:     set,
		retVars: "err",
		codeBuf: &strings.Builder{},
		varMap:  make(map[[32]byte]string),
	}
}

// getExprVar returns the name of the resolved expression in the method body:
// a local bound from the fetched set, or the set element itself.
func (g *exprVarGenerator) getExprVar(expr string, defaultValue uint64) string {
	if expr == "" {
		return fmt.Sprintf("%v", defaultValue)
	}

	return g.entryVar(g.set.indexOf(expr, defaultValue, false))
}

// getFloorExprVar returns the name of a declared floor (see delegateFloor) in
// the method body, resolved into the set as a bound and never a refusal.
func (g *exprVarGenerator) getFloorExprVar(expr string, fallback uint64) string {
	return g.entryVar(g.set.indexOf(expr, fallback, true))
}

// entryVar names the set entry idx in the method body and, for a local, binds
// it in the prelude on first use.
func (g *exprVarGenerator) entryVar(idx int) string {
	g.used = true
	if g.isSlice {
		return fmt.Sprintf("%s[%d]", g.prefix, idx)
	}

	bindKey := sha256.Sum256(fmt.Appendf(nil, "bind\n%d", idx))
	if exprVar, ok := g.varMap[bindKey]; ok {
		return exprVar
	}

	exprVar := fmt.Sprintf("%s%d", g.prefix, idx)
	appendCode(g.codeBuf, 0, "%s := exprs[%d]\n", exprVar, idx)
	g.varMap[bindKey] = exprVar

	return exprVar
}

// getVectorLenExprVar resolves the length expression of a vector. The length
// bounds what the vector occupies, so where the element width is a literal the
// limit is divided by it here and the length carries one bound: the division
// folds at compile time, and the product that would overflow is never formed.
// A vector of variable-size elements leads with one 4-byte offset per element
// inside its fixed section, so a quarter of the limit bounds it instead. A bit
// count is measured by the bytes it occupies, as the tag parser bounds it. A
// width resolved at run time is bounded by appendVectorLenBound, which runs
// after the variable holding it exists.
func (g *exprVarGenerator) getVectorLenExprVar(expr string, defaultValue uint64, dynamicElems, bits bool, elemLiteral string) string {
	if expr == "" {
		return fmt.Sprintf("%v", defaultValue)
	}

	exprVar := g.getExprVar(expr, defaultValue)

	// countExpr and elemWidth restate the guarded value as a count of
	// fixed-width units, which is what names the limits the size it states
	// passed. A bit count is restated in bytes for that purpose; the guard
	// itself stays in bits, where it needs no division.
	bound := "sszutils.MaxSszSize"
	countExpr, elemWidth := exprVar, "1"
	switch {
	case dynamicElems:
		bound += "/4"
		elemWidth = "4"
	case bits:
		// A bit count occupies more than the limit exactly when it passes
		// eight times the limit, which states the rule without a division.
		bound += "*8"
		countExpr = fmt.Sprintf("(%s+7)/8", exprVar)
	case elemLiteral != "" && elemLiteral != "0" && elemLiteral != "1":
		bound += "/" + elemLiteral
		elemWidth = elemLiteral
	}
	guardKey := sha256.Sum256(fmt.Appendf(nil, "sizeguard\n%s\n%v\n%s\n%v", expr, defaultValue, bound, bits))
	if _, ok := g.varMap[guardKey]; ok {
		return exprVar
	}

	appendCode(g.codeBuf, 0, "if %s > %s {\n", exprVar, bound)
	// Only a caller with an error to return can carry the reason; the size
	// path refuses by return value instead.
	if strings.Contains(g.retVars, "err") {
		appendCode(g.codeBuf, 1, "err = sszutils.ErrSszSizeLimitFn(\"size expression %s\", uint64(%s), %s)\n", expr, countExpr, elemWidth)
	}
	appendCode(g.codeBuf, 1, "return %s\n", g.retVars)
	appendCode(g.codeBuf, 0, "}\n")

	g.varMap[guardKey] = exprVar
	return exprVar
}

func (g *exprVarGenerator) withRetVars(retVars string) func() {
	oldRetVars := g.retVars
	g.retVars = retVars
	return func() {
		g.retVars = oldRetVars
	}
}

// getCode returns the method's prelude: the fetch of the type's resolved set,
// followed by the locals bound from it and their bounds. Nothing when the
// body refers to no expression. A local set is declared; the encoder
// context's field is assigned.
func (g *exprVarGenerator) getCode() string {
	if !g.used {
		return ""
	}

	setVar, define := "exprs", ":"
	if g.isSlice {
		setVar, define = g.prefix, ""
	}
	codeBuf := strings.Builder{}
	fetch := fmt.Sprintf("sszutils.GetCachedSpecSet[%s]", g.set.innerTypeName)
	if g.set.schemaName != g.set.innerTypeName {
		fetch = fmt.Sprintf("sszutils.GetCachedViewSpecSet[%s, %s]", g.set.innerTypeName, g.set.schemaName)
	}
	appendCode(&codeBuf, 0, "%s, err %s= %s(ds, t.%s)\n", setVar, define, fetch, g.set.fnName)
	appendCode(&codeBuf, 0, "if err != nil {\n")
	appendCode(&codeBuf, 1, "return %s\n", g.retVars)
	appendCode(&codeBuf, 0, "}\n")
	codeBuf.WriteString(g.codeBuf.String())
	return codeBuf.String()
}

type staticSizeVarGenerator struct {
	prefix           string
	typePrinter      *TypePrinter
	options          *CodeGeneratorOptions
	exprVarGenerator *exprVarGenerator
	codeBuf          *strings.Builder
	varMap           map[[32]byte]string
	varCounter       int
	// retVars is the return statement's value list where this prelude is
	// placed; empty means the expression generator's, which is the enclosing
	// method's. A size closure returning an int sets "0".
	retVars string
}

func newStaticSizeVarGenerator(typePrinter *TypePrinter, options *CodeGeneratorOptions, exprVarGenerator *exprVarGenerator) *staticSizeVarGenerator {
	return &staticSizeVarGenerator{
		prefix:           "size",
		typePrinter:      typePrinter,
		options:          options,
		exprVarGenerator: exprVarGenerator,
		codeBuf:          &strings.Builder{},
		varMap:           make(map[[32]byte]string),
		varCounter:       0,
	}
}

// elemSizeExpr returns the byte size of a fixed-size element as the generated
// code must see it: the runtime-resolved size variable when the element is
// spec-sized and dynamic expressions are on, otherwise the static literal.
// The second result reports the literal form.
func (g *staticSizeVarGenerator) elemSizeExpr(elemDesc *ssztypes.TypeDescriptor) (string, bool, error) {
	if elemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !g.options.WithoutDynamicExpressions {
		sizeVar, err := g.getStaticSizeVar(elemDesc)
		return sizeVar, false, err
	}
	return fmt.Sprintf("%d", elemDesc.Size), true, nil
}

// appendVectorLenBound refuses a vector length that the element width takes
// past the size limit. The product is what overflows, so the limit is divided
// by the width instead of forming it; a width of zero occupies nothing whatever
// the length is, and cannot divide. A literal width folds the division at
// compile time, so the check costs a comparison once per call.
func (g *staticSizeVarGenerator) appendVectorLenBound(lenVar, elemBytes, expr string) {
	if lenVar == "" || elemBytes == "" || elemBytes == "0" || elemBytes == "1" {
		return
	}
	if _, err := strconv.ParseUint(lenVar, 10, 64); err == nil {
		// A literal length is bounded where the type is described.
		return
	}

	guard := ""
	if _, literal := strconv.ParseUint(elemBytes, 10, 64); literal != nil {
		guard = elemBytes + " > 0 && "
	}

	guardKey := sha256.Sum256(fmt.Appendf(nil, "vectorlenbound\n%s\n%s", lenVar, elemBytes))
	if _, ok := g.varMap[guardKey]; ok {
		return
	}
	g.varMap[guardKey] = lenVar

	retVars := g.retVars
	if retVars == "" {
		retVars = g.exprVarGenerator.retVars
	}
	errExpr := fmt.Sprintf("sszutils.ErrSszSizeLimitFn(\"size expression %s\", uint64(%s), uint64(%s))", expr, lenVar, elemBytes)
	appendCode(g.codeBuf, 0, "if %s%s > sszutils.MaxSszSize/%s {\n", guard, lenVar, elemBytes)
	appendCode(g.codeBuf, 1, "return %s\n", strings.Replace(retVars, "err", errExpr, 1))
	appendCode(g.codeBuf, 0, "}\n")
}

// getStaticSizeVar generates a variable name for cached static size calculations.
func (g *staticSizeVarGenerator) getStaticSizeVar(desc *ssztypes.TypeDescriptor) (string, error) {
	descCopy := *desc
	descCopy.GoTypeFlags &= ^ssztypes.GoTypeFlagIsPointer

	descJson, err := json.Marshal(descCopy)
	if err != nil {
		return "", err
	}
	// The JSON alone cannot distinguish shallow-built delegated descriptors
	// (they carry no kind/size/subtree), so include the Go type identity in
	// the dedup key; otherwise two different delegated types would share one
	// size variable.
	descJson = append(descJson, g.typePrinter.TypeStringWithoutTracking(desc, false)...)
	isView := desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if isView {
		// A view's size is the view's, so two views of one type keep
		// separate size variables.
		descJson = append(descJson, '|')
		descJson = append(descJson, g.typePrinter.TypeStringWithoutTracking(desc, true)...)
	}
	descHash := sha256.Sum256(descJson)

	if sizeVar, ok := g.varMap[descHash]; ok {
		return sizeVar, nil
	}

	g.varCounter++
	sizeVar := fmt.Sprintf("%s%d", g.prefix, g.varCounter)

	// A shallow-built, fully-delegated type (parser gate) has no traversed subtree
	// to sum: it computes its own (possibly spec-dependent) fixed size, so query
	// the type's sizer on a zero value at runtime. The gate only admits types that
	// implement DynamicSizer (fullyDelegatesSSZ requires it), or the view sizer
	// for a view (fullyDelegatesSSZView requires it), so those are the only
	// cases to handle here; a view is sized by its view sizer, as the reflection
	// type cache sizes it.
	// A custom type whose width is not a literal is the same case: its width
	// is fixed for one spec but unknown here, so it is read from the sizer too,
	// whatever static fallback it declares: under a view from its view sizer,
	// otherwise from its spec-aware or static one. The zero value never leaves
	// the stack: a static type's sizer does not keep its receiver.
	dynamicSizer := desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicSizer != 0
	staticSizer := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszSizer != 0
	viewSizer := isView && desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewSizer != 0
	widthFromSizer := ((dynamicSizer || viewSizer) && (desc.SszType == ssztypes.SszUnspecifiedType || isShallowDelegatedDescriptor(desc))) ||
		(desc.SszType == ssztypes.SszCustomType && desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 &&
			desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 && (viewSizer || (!isView && (dynamicSizer || staticSizer))))
	if widthFromSizer {
		// The sizer speaks int; a negative result is an error, as it is at
		// the entry points and in the reflection engine. The size path has no
		// error channel and reports 0.
		typeName := g.typePrinter.InnerTypeString(desc)
		retVars := g.retVars
		if retVars == "" {
			retVars = g.exprVarGenerator.retVars
		}
		switch {
		case viewSizer:
			// The view sizer is nil for a view the type does not serve.
			appendCode(g.codeBuf, 0, "%sFn := new(%s).SizeSSZDynView((%s)(nil))\n", sizeVar, typeName, g.typePrinter.ViewTypeString(desc, true))
			appendCode(g.codeBuf, 0, "if %sFn == nil {\n", sizeVar)
			if strings.Contains(retVars, "err") {
				appendCode(g.codeBuf, 1, "err := sszutils.ErrNotImplemented\n")
			}
			appendCode(g.codeBuf, 1, "return %s\n", retVars)
			appendCode(g.codeBuf, 0, "}\n")
			appendCode(g.codeBuf, 0, "%sSigned := %sFn(ds)\n", sizeVar, sizeVar)
		case dynamicSizer:
			appendCode(g.codeBuf, 0, "%sSigned := new(%s).SizeSSZDyn(ds)\n", sizeVar, typeName)
		default:
			appendCustomStaticGuard(func(indent int, code string, args ...any) {
				appendCode(g.codeBuf, indent, code, args...)
			}, 0, desc, g.exprVarGenerator, "sizer", func(errExpr string) string {
				if strings.Contains(retVars, "err") {
					return fmt.Sprintf("err := %s\n\treturn %s", errExpr, retVars)
				}
				return "return " + retVars
			})
			appendCode(g.codeBuf, 0, "%sSigned := new(%s).SizeSSZ()\n", sizeVar, typeName)
		}
		appendCode(g.codeBuf, 0, "if %sSigned < 0 || %sSigned > sszutils.MaxSszSize {\n", sizeVar, sizeVar)
		if strings.Contains(retVars, "err") {
			// Declared in the block so the prelude reads alike in a method
			// with a named error result and in one without.
			appendCode(g.codeBuf, 1, "err := sszutils.NewSszErrorf(sszutils.ErrSszSizeExceeded, \"sizer of %s returned %%d, outside the SSZ size range\", %sSigned)\n", typeName, sizeVar)
		}
		appendCode(g.codeBuf, 1, "return %s\n", retVars)
		appendCode(g.codeBuf, 0, "}\n")
		appendCode(g.codeBuf, 0, "%s := uint64(%sSigned)\n", sizeVar, sizeVar)
		g.varMap[descHash] = sizeVar
		return sizeVar, nil
	}

	// recursive resolve static size with size expressions
	switch desc.SszType {
	case ssztypes.SszTypeWrapperType:
		sizeVar, err = g.getStaticSizeVar(desc.ElemDesc)
		if err != nil {
			return "", err
		}
	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		fieldSizeVars := []string{}
		staticSize := 0
		for _, field := range desc.ContainerDesc.Fields {
			var fieldSizeVar string
			switch {
			case field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0:
				return "", fmt.Errorf("dynamic field not supported for static size calculation")
			case field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !g.options.WithoutDynamicExpressions:
				fieldSizeVar, err = g.getStaticSizeVar(field.Type)
				if err != nil {
					return "", err
				}

				fieldSizeVars = append(fieldSizeVars, fieldSizeVar)
			default:
				staticSize += int(field.Type.Size)
			}
		}

		fieldSizeVars = append(fieldSizeVars, fmt.Sprintf("%d", staticSize))
		if len(fieldSizeVars) == 1 {
			return fieldSizeVars[0], nil
		}
		appendCode(g.codeBuf, 0, "%s := %s // size expression for '%s'\n", sizeVar, strings.Join(fieldSizeVars, " + "), g.typePrinter.TypeStringWithoutTracking(desc, false))
		g.appendSizeLimitCheck(sizeVar, "container byte size")
	case ssztypes.SszVectorType, ssztypes.SszBitvectorType, ssztypes.SszUint128Type, ssztypes.SszUint256Type:
		sizeExpression := desc.SizeExpression
		if g.options.WithoutDynamicExpressions {
			sizeExpression = nil
		}

		if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			return "", fmt.Errorf("dynamic vector not supported for static size calculation")
		} else {
			itemSizeVar := ""
			if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !g.options.WithoutDynamicExpressions {
				itemSizeVar, err = g.getStaticSizeVar(desc.ElemDesc)
				if err != nil {
					return "", err
				}
			} else {
				itemSizeVar = fmt.Sprintf("%d", desc.ElemDesc.Size)
			}

			if sizeExpression != nil {
				// Bit-size expressions resolve to a bit count, so their default
				// must be the bit size (matching the marshal/unmarshal paths),
				// not the byte length.
				defaultValue := uint64(desc.Len)
				if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 {
					if desc.BitSize > 0 {
						defaultValue = uint64(desc.BitSize)
					} else {
						defaultValue = uint64(desc.Len) * 8
					}
				}
				bits := desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0
				itemLiteral := ""
				if _, err := strconv.ParseUint(itemSizeVar, 10, 64); err == nil {
					itemLiteral = itemSizeVar
				}
				exprVar := g.exprVarGenerator.getVectorLenExprVar(*sizeExpression, defaultValue, false, bits, itemLiteral)
				if !bits && itemLiteral == "" {
					g.appendVectorLenBound(exprVar, itemSizeVar, *sizeExpression)
				}

				if bits {
					exprVar = fmt.Sprintf("(%s+7)/8", exprVar)
				}

				if itemSizeVar == "1" {
					// A one-byte element: the resolved size, already bounded
					// to the SSZ size limit, is the byte size.
					appendCode(g.codeBuf, 0, "%s := uint64(%s)\n", sizeVar, exprVar)
				} else {
					appendCode(g.codeBuf, 0, "%s := uint64(%s) * uint64(%s)\n", sizeVar, itemSizeVar, exprVar)
					g.appendSizeLimitCheck(sizeVar, "vector byte size")
				}
			} else if _, lerr := strconv.ParseUint(itemSizeVar, 10, 64); lerr == nil {
				// A fully literal product needs the explicit uint64 type to
				// join the other unsigned size variables.
				appendCode(g.codeBuf, 0, "%s := uint64(%s * %d)\n", sizeVar, itemSizeVar, desc.Len)
			} else {
				appendCode(g.codeBuf, 0, "%s := %s * %d\n", sizeVar, itemSizeVar, desc.Len)
				g.appendSizeLimitCheck(sizeVar, "vector byte size")
			}
		}

	default:
		return "", fmt.Errorf("unknown type for static size calculation: %v", desc.SszType)
	}

	g.varMap[descHash] = sizeVar

	return sizeVar, nil
}

// appendSizeLimitCheck emits the refusal of a static size formed from
// resolved terms: a product of two bounded sizes fits a uint64 and a sum of
// bounded field sizes cannot wrap, so the formed value is exact and only has
// to fit the limit itself before it becomes a term elsewhere.
func (g *staticSizeVarGenerator) appendSizeLimitCheck(sizeVar, what string) {
	retVars := g.retVars
	if retVars == "" {
		retVars = g.exprVarGenerator.retVars
	}
	errExpr := fmt.Sprintf("sszutils.NewSszErrorf(sszutils.SizeLimitSentinel(uint64(%s)), \"%s %%d exceeds the SSZ size limit\", %s)", sizeVar, what, sizeVar)
	appendCode(g.codeBuf, 0, "if %s > sszutils.MaxSszSize {\n", sizeVar)
	appendCode(g.codeBuf, 1, "return %s\n", strings.Replace(retVars, "err", errExpr, 1))
	appendCode(g.codeBuf, 0, "}\n")
}

func (g *staticSizeVarGenerator) getCode() string {
	return g.codeBuf.String()
}

type typePathList []typePathSegment

type typePathSegment struct {
	tpl  string
	args []string
}

func (tp typePathList) append(tpl string, args ...string) typePathList {
	segment := typePathSegment{
		tpl:  tpl,
		args: args,
	}
	return append(tp, segment)
}

func (tp typePathList) getErrorWithArgs() (string, int) {
	pathFormat := strings.Builder{}
	pathArgs := []string{}
	for idx, segment := range tp {
		if idx > 0 && !strings.HasPrefix(segment.tpl, "[") {
			pathFormat.WriteString(".")
		}
		pathFormat.WriteString(segment.tpl)
		pathArgs = append(pathArgs, segment.args...)
	}

	if len(pathArgs) == 0 {
		return fmt.Sprintf("%q", pathFormat.String()), 0
	}

	return fmt.Sprintf("%q, %s", pathFormat.String(), strings.Join(pathArgs, ", ")), len(pathArgs)
}

func (tp typePathList) getErrorWith(err string) string {
	errArgs, argCount := tp.getErrorWithArgs()
	if len(errArgs) > 2 {
		if argCount > 0 {
			return fmt.Sprintf("sszutils.ErrorWithPathf(%s, %s)", err, errArgs)
		}
		return fmt.Sprintf("sszutils.ErrorWithPath(%s, %s)", err, errArgs)
	}
	return err
}

// minSizeExpr generates the code-generation counterpart of ssztypes.MinSize:
// an expression for the smallest a value of desc can serialize to. It returns
// the expression, a sub-expression the caller must check is non-zero before
// dividing by the result (empty when the value is always positive), and false
// when no bound can be stated.
//
// A spec-driven size must not be baked in as a constant. The generator sees the
// static tag values while the caller may run a preset that resolves them
// smaller, so those parts resolve to the same runtime size variables the rest of
// the generated method uses -- the constant and the expression would otherwise
// disagree about the same bytes. WithoutDynamicExpressions freezes every size to
// what the generator saw, so there everything folds back to constants.
func minSizeExpr(desc *ssztypes.TypeDescriptor, sizeVars *staticSizeVarGenerator, options *CodeGeneratorOptions) (expr, positiveGuard string, ok bool) {
	if desc == nil {
		return "", "", false
	}

	// A static type serializes to exactly its size, which is a constant unless a
	// spec value feeds it.
	if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr == 0 || options.WithoutDynamicExpressions {
			return fmt.Sprintf("%d", desc.Size), "", desc.Size > 0
		}

		sizeVar, err := sizeVars.getStaticSizeVar(desc)
		if err != nil {
			return "", "", false
		}

		return sizeVar, sizeVar, true
	}

	// A fully delegated type is described without its subtree; its floor is
	// what its own generation declared (see delegateAnnotationFor), resolved
	// here as that code resolves it. A declaration without one bounds nothing.
	if isShallowDelegatedDescriptor(desc) {
		lit, floorExpr, ok := delegateFloor(desc, options)
		if !ok {
			return "", "", false
		}
		if floorExpr == "" || options.WithoutDynamicExpressions {
			return fmt.Sprintf("%d", lit), "", lit > 0
		}
		floorVar := sizeVars.exprVarGenerator.getFloorExprVar(floorExpr, lit)
		return floorVar, floorVar, true
	}

	switch desc.SszType {
	case ssztypes.SszTypeWrapperType:
		return minSizeExpr(desc.ElemDesc, sizeVars, options)

	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType, ssztypes.SszUnionType, ssztypes.SszCompatibleUnionType,
		ssztypes.SszOptionalType, ssztypes.SszBigIntType:
		// The termination bit's byte, the selector byte, the presence byte or
		// the sign byte.
		return "1", "", true

	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		if desc.ContainerDesc == nil {
			return "", "", false
		}
		staticSize := 0
		sizeParts := []string{}
		for _, field := range desc.ContainerDesc.Fields {
			switch {
			case field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0:
				staticSize += 4
			case field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !options.WithoutDynamicExpressions:
				sizeVar, err := sizeVars.getStaticSizeVar(field.Type)
				if err != nil {
					return "", "", false
				}
				sizeParts = append(sizeParts, sizeVar)
			default:
				staticSize += int(field.Type.Size)
			}
		}

		if len(sizeParts) == 0 {
			return fmt.Sprintf("%d", staticSize), "", staticSize > 0
		}

		// A dynamic container has at least one dynamic field, so the constant
		// term holds that field's 4 offset bytes and the sum is never zero.
		sizeParts = append(sizeParts, fmt.Sprintf("%d", staticSize))

		return strings.Join(sizeParts, "+"), "", true

	case ssztypes.SszVectorType:
		// A vector of dynamic elements leads with one 4-byte offset per element,
		// and every element costs at least its own minimum on top of that.
		elemMin, _, elemOk := minSizeExpr(desc.ElemDesc, sizeVars, options)
		if !elemOk {
			elemMin = "0"
		}
		perElem, perElemOk := mulOrAddExpr("+", "4", elemMin)
		if !perElemOk {
			return "", "", false
		}

		// desc.Len is the element count here, not a byte size, and a count that
		// comes from a spec value can resolve to zero however the tag reads.
		if desc.SizeExpression == nil || options.WithoutDynamicExpressions {
			count := fmt.Sprintf("%d", desc.Len)
			expr, exprOk := mulOrAddExpr("*", count, perElem)

			return expr, "", exprOk && desc.Len > 0
		}

		count := sizeVars.exprVarGenerator.getVectorLenExprVar(*desc.SizeExpression, uint64(desc.Len), desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0, false, "")
		expr, exprOk := mulOrAddExpr("*", count, perElem)

		// The product is what the caller divides by, so it is what has to be
		// checked: a spec value large enough to overflow the multiplication
		// wraps to zero or a small value, neither of which bounds anything. The
		// reflection engine drops such a product for the same reason.
		return expr, expr, exprOk

	default:
		return "", "", false
	}
}

// delegateFloor reads the floor a fully-delegated type declared (see
// delegateAnnotationFor), from the annotation the generator's resolver reads
// for a go/types type or the registry holds for a reflect type.
func delegateFloor(desc *ssztypes.TypeDescriptor, options *CodeGeneratorOptions) (uint64, string, bool) {
	// A descriptor the parser built carries its go/types schema type; one the
	// type cache built carries a reflect type (and, for a view, the view
	// pointer where the parser keeps its info).
	annotation := ""
	if info, ok := codegenInfoOf(desc); ok && info.SchemaType != nil {
		if options.annotationResolver != nil {
			annotation = options.annotationResolver(types.Unalias(info.SchemaType))
		}
	} else if desc.SchemaType != nil {
		annotation, _ = sszutils.LookupAnnotation(desc.SchemaType)
	}
	return ssztypes.ParseMinSizeDeclaration(reflect.StructTag(annotation))
}

// codegenInfoOf returns the go/types information the parser attached to a
// descriptor, if the parser built it.
func codegenInfoOf(desc *ssztypes.TypeDescriptor) (*CodegenInfo, bool) {
	if desc.CodegenInfo == nil {
		return nil, false
	}
	info, ok := (*desc.CodegenInfo).(*CodegenInfo)
	return info, ok
}

// bigIntLimit states the payload limit of a big.Int as the generated code must
// see it: the resolved variable where the limit comes from the spec, the
// literal where it is fixed, and no limit where the type states none. A limit
// declared through a dynssz-max bounds the value exactly as a static one does,
// so the two are resolved the same way here.
func bigIntLimit(desc *ssztypes.TypeDescriptor, exprVars *exprVarGenerator, options *CodeGeneratorOptions) string {
	maxExpression := desc.MaxExpression
	if options.WithoutDynamicExpressions {
		maxExpression = nil
	}

	switch {
	case maxExpression != nil:
		return exprVars.getExprVar(*maxExpression, desc.Limit)
	case desc.Limit > 0:
		return fmt.Sprintf("%d", desc.Limit)
	default:
		return ""
	}
}

// emitPreludes writes what a method body refers to before its own statements:
// the spec values it resolved and the size variables formed from them, in that
// order, since a size variable may be formed from a resolved value.
func emitPreludes(codeBuilder *strings.Builder, exprVars *exprVarGenerator, sizeVars *staticSizeVarGenerator) {
	appendCode(codeBuilder, 1, exprVars.getCode())
	if sizeVars != nil {
		appendCode(codeBuilder, 1, sizeVars.getCode())
	}
}

// vectorLenVar resolves a vector's length expression and bounds it by the width
// of one element: the length decides what the vector occupies, and the product
// of the two is what would overflow. A literal width joins the length's own
// guard, where the division folds at compile time; a width resolved from the
// spec is checked once the variable holding it exists. A bit count is measured
// by the bytes it occupies, and a variable-size element by its offset.
func vectorLenVar(desc *ssztypes.TypeDescriptor, exprVars *exprVarGenerator, sizeVars *staticSizeVarGenerator, sizeExpression *string) (string, error) {
	bits := desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0
	defaultValue := uint64(desc.Len)
	if bits {
		if desc.BitSize > 0 {
			defaultValue = uint64(desc.BitSize)
		} else {
			defaultValue = uint64(desc.Len) * 8
		}
	}

	dynamicElems := desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0

	elemBytes, elemLiteral := "", ""
	if !dynamicElems {
		bytesExpr, isLiteral, err := sizeVars.elemSizeExpr(desc.ElemDesc)
		if err != nil {
			return "", err
		}
		elemBytes = bytesExpr
		if isLiteral {
			elemLiteral = bytesExpr
		}
	}

	exprVar := exprVars.getVectorLenExprVar(*sizeExpression, defaultValue, dynamicElems, bits, elemLiteral)
	if !bits && elemLiteral == "" {
		sizeVars.appendVectorLenBound(exprVar, elemBytes, *sizeExpression)
	}

	return exprVar, nil
}

// mulOrAddExpr joins two size expressions, folding them when both are literals
// so a fully static bound stays a plain number in the generated code. It reports
// false if the result would be zero, which states no bound.
func mulOrAddExpr(op, left, right string) (string, bool) {
	leftVal, leftErr := strconv.ParseUint(left, 10, 64)
	rightVal, rightErr := strconv.ParseUint(right, 10, 64)
	if leftErr == nil && rightErr == nil {
		// Folded in uint64; a product past that range states no usable bound.
		var folded uint64
		if op == "+" {
			folded = leftVal + rightVal
			if folded < leftVal {
				return "", false
			}
		} else {
			hi, lo := bits.Mul64(leftVal, rightVal)
			if hi != 0 {
				return "", false
			}
			folded = lo
		}

		return fmt.Sprintf("%d", folded), folded > 0
	}

	if op == "+" && right == "0" {
		return left, true
	}

	// Only a compound operand needs grouping; wrapping a bare number or variable
	// just makes the generated expression harder to read.
	if strings.ContainsAny(right, "+-*/") {
		right = "(" + right + ")"
	}

	return left + op + right, true
}

// indexBase parenthesizes a value expression so it can be used as an indexing
// or slicing base. A dereferenced pointer receiver (e.g. "*t") must become
// "(*t)" before "[i]" so it binds as (*t)[i] rather than *(t[i]).
func indexBase(valueVar string) string {
	if strings.HasPrefix(valueVar, "*") {
		return "(" + valueVar + ")"
	}
	return valueVar
}

// localizedVarName returns the name to bind a localized value to. The generated
// method/closure already declares "t" (its receiver or parameter), and a
// pointer nil-check localizes to "t" as well. A value rooted in a localized
// name must not redeclare that name — TypeWrapper recursion stays in the same
// brace scope — so the root identifier of the incoming value advances a
// numeric suffix instead: t -> t2 -> t3. An unrelated root shadows "t" inside
// its own block, except at the top scope where "t" is the receiver.
func localizedVarName(varName string, indent int) string {
	root := varName
	for i, r := range varName {
		if r == '.' || r == '[' {
			root = varName[:i]
			break
		}
	}
	root = strings.TrimSuffix(strings.TrimLeft(root, "(*"), ")")

	if rest, ok := strings.CutPrefix(root, "t"); ok {
		if rest == "" {
			return "t2"
		}
		if n, err := strconv.Atoi(rest); err == nil {
			return fmt.Sprintf("t%d", n+1)
		}
	}
	if indent == 0 {
		return "t2"
	}
	return "t"
}

// intCapExpr returns expr usable as an int capacity cap. A capacity above the
// platform integer range clamps to math.MaxInt — the limit check itself
// compares in uint64, so nothing is lost — while a plain conversion of a
// 64-bit limit could wrap negative. Integer literals are resolved at
// generation time: small ones pass through untouched, larger ones emit the
// runtime clamp so the generated code compiles on 32-bit platforms too. The
// qualified helper keeps the generated code clear of the bare min builtin,
// which a target package may shadow.
func intCapExpr(expr string) string {
	if v, err := strconv.ParseUint(expr, 10, 64); err == nil && v <= math.MaxInt32 {
		return expr
	}
	return fmt.Sprintf("sszutils.CapToInt(%s)", expr)
}

// uintCmpExpr renders a length comparison against a resolved size or limit.
// Expression values compare in uint64 (lengths are never negative, and the
// resolved value spans the full range); literals in the portable int range
// compare as plain int constants, sparing the pointless cast.
func uintCmpExpr(lenExpr, op, limit string) string {
	if v, err := strconv.ParseUint(limit, 10, 64); err == nil && v <= math.MaxInt32 {
		return fmt.Sprintf("%s %s %s", lenExpr, op, limit)
	}
	return fmt.Sprintf("uint64(%s) %s %s", lenExpr, op, limit)
}

// bigLiteral reports whether expr is a literal past every platform's int
// range, which a 32-bit target cannot compile in an int position.
func bigLiteral(expr string) bool {
	v, err := strconv.ParseUint(expr, 10, 64)
	return err == nil && v > math.MaxInt32
}

// posLit renders a byte position inside a container's fixed section for an
// int context: a position past the portable int range is capped so the file
// compiles on a 32-bit target, where the platform guard on the container's
// own size refuses the value before any capped position is reached.
func posLit(pos int) string {
	return intLitStr(fmt.Sprintf("%d", pos))
}

// intLitStr renders a size or count expression for an int position: a literal
// past every platform's int range is capped at run time so the file compiles
// on a 32-bit target; anything else passes through untouched. A capped
// literal is only reached behind platformGuard.
func intLitStr(expr string) string {
	if bigLiteral(expr) {
		return fmt.Sprintf("sszutils.CapToInt(%s)", expr)
	}
	return expr
}

// sizeCmpExpr renders "size op len" with the length widened to uint64 when
// the size is a literal past the portable int range, so the comparison stays
// exact on every target.
func sizeCmpExpr(sizeExpr, op, lenExpr string) string {
	if bigLiteral(sizeExpr) {
		lenExpr = "uint64(" + lenExpr + ")"
	}
	return fmt.Sprintf("%s %s %s", sizeExpr, op, lenExpr)
}

// lenCmpExpr renders "len op size" with the length widened to uint64 when
// the size is a literal past the portable int range.
func lenCmpExpr(lenExpr, op, sizeExpr string) string {
	if bigLiteral(sizeExpr) {
		lenExpr = "uint64(" + lenExpr + ")"
	}
	return fmt.Sprintf("%s %s %s", lenExpr, op, sizeExpr)
}

// lenMinusExpr renders "len - size" in uint64 when the size is a literal past
// the portable int range.
func lenMinusExpr(lenExpr, sizeExpr string) string {
	if bigLiteral(sizeExpr) {
		return fmt.Sprintf("uint64(%s) - %s", lenExpr, sizeExpr)
	}
	return fmt.Sprintf("%s - %s", lenExpr, sizeExpr)
}

// foldedProduct multiplies two size expressions, folding two literals into
// one number so the generated code never carries a constant product that
// overflows the target's int.
func foldedProduct(a, b string) string {
	av, aerr := strconv.ParseUint(a, 10, 64)
	bv, berr := strconv.ParseUint(b, 10, 64)
	if aerr == nil && berr == nil {
		hi, lo := bits.Mul64(av, bv)
		if hi == 0 {
			return fmt.Sprintf("%d", lo)
		}
	}
	return fmt.Sprintf("%s*%s", a, b)
}

// declaredVectorBytes is the wire size a fixed-length vector declares: its
// offset table for dynamic elements, its elements otherwise. The second
// result reports a product past uint64.
func declaredVectorBytes(desc *ssztypes.TypeDescriptor) (uint64, bool) {
	elem := uint64(4)
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		elem = uint64(desc.ElemDesc.Size)
	}
	hi, lo := bits.Mul64(uint64(desc.Len), elem)
	return lo, hi != 0
}

// literalListMax states a list's declared limit where generation knows its
// value: a limit resolved from the spec at run time has none to state here.
func literalListMax(desc *ssztypes.TypeDescriptor, options *CodeGeneratorOptions) string {
	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasLimit == 0 {
		return ""
	}
	if desc.MaxExpression != nil && !options.WithoutDynamicExpressions {
		return ""
	}
	return fmt.Sprintf("%d", desc.Limit)
}

// appendListLenBound refuses a list length that the element width takes past
// the size limit. The length is what the value supplies, so it carries the
// bound: the limit is divided by the width rather than the product being formed
// and inspected, so nothing overflows on the way to the check. A width of zero
// occupies nothing whatever the length is and cannot divide; a literal width
// folds the division at compile time. retStmt is the full return statement of
// the surrounding method.
func appendListLenBound(appendCode func(int, string, ...any), typePrinter *TypePrinter, indent int, lenExpr, elemBytes, declaredMax, retStmt string) {
	if lenExpr == "" || elemBytes == "" || elemBytes == "0" || elemBytes == "1" {
		return
	}
	// A declared limit already refused a longer list before this runs, so it
	// bounds the product too whenever the two multiply out inside the size
	// domain. The narrowest target decides, since one generation serves all of
	// them. A limit resolved at run time states no value to decide with.
	if maxLit, err := strconv.ParseUint(declaredMax, 10, 64); err == nil {
		if width, werr := strconv.ParseUint(elemBytes, 10, 64); werr == nil && width > 0 && maxLit <= uint64(math.MaxInt32)/width {
			return
		}
	}
	sszutilsAlias := typePrinter.AddImport("github.com/pk910/dynamic-ssz/sszutils", "sszutils")
	guard := ""
	if _, literal := strconv.ParseUint(elemBytes, 10, 64); literal != nil {
		// A width only known at run time may be zero, which cannot divide.
		guard = elemBytes + " > 0 && "
	}
	appendCode(indent, "if %s%s > %s.MaxSszSize/%s {\n\t%s\n}\n", guard, lenExpr, sszutilsAlias, elemBytes, retStmt)
}

// platformGuard emits a rejection of a declared size that cannot exist on
// the target platform, so the capped literals that follow are never reached
// there; the comparison is between constants and folds away where the size
// fits. Nothing is emitted for a size every platform holds. retStmt is the
// full return statement of the surrounding method.
func platformGuard(appendCode func(int, string, ...any), indent int, typePrinter *TypePrinter, size uint64, overflow bool, retStmt string) {
	if !overflow && size <= math.MaxInt32 {
		return
	}
	appendCode(indent, "if %d > %s.MaxInt {\n\t%s\n}\n", size, typePrinter.AddImport("math", "math"), retStmt)
}

// uintLitArg types an integer literal above the portable int range as uint64
// for splicing into an `any` argument (error constructors). An untyped
// constant there defaults to int, which does not compile for values past the
// target's int width. Variables and smaller literals pass through untouched.
func uintLitArg(expr string) string {
	if v, err := strconv.ParseUint(expr, 10, 64); err == nil && v > math.MaxInt32 {
		return fmt.Sprintf("uint64(%s)", expr)
	}
	return expr
}

// appendElemPaddingCheck emits the padding-bit check of a bit-sized bitvector
// stored element-wise: the last element (dereferenced when it is a pointer; a
// nil element holds no bits) must have no bits above the bit size. fullLenCond,
// when set, restricts the check to a value that occupies the full length (a
// shorter value is zero-padded); runtimeAlign adds the alignment test for a
// bit size only known at run time. failStmt is emitted on a violation.
func appendElemPaddingCheck(appendCode func(int, string, ...any), indent int, elemDesc *ssztypes.TypeDescriptor, valueVar, lenVar, bitlimitVar string, runtimeAlign bool, fullLenCond, failStmt string) {
	var conds []string
	if fullLenCond != "" {
		conds = append(conds, fullLenCond)
	}
	if runtimeAlign {
		conds = append(conds, fmt.Sprintf("%s %% 8 != 0", bitlimitVar))
	}
	checkIndent := indent
	if len(conds) > 0 {
		appendCode(indent, "if %s {\n", strings.Join(conds, " && "))
		checkIndent++
	}
	appendCode(checkIndent, "paddingMask := uint8((uint16(0xff) << (%s %% 8)) & 0xff)\n", bitlimitVar)
	if elemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		appendCode(checkIndent, "if last := %s[%s-1]; last != nil && uint8(*last) & paddingMask != 0 {\n\t%s\n}\n", valueVar, lenVar, failStmt)
	} else {
		appendCode(checkIndent, "if uint8(%s[%s-1]) & paddingMask != 0 {\n\t%s\n}\n", valueVar, lenVar, failStmt)
	}
	if len(conds) > 0 {
		appendCode(indent, "}\n")
	}
}

// customLacksSizer reports whether desc is a variable-size custom type held
// by the type being generated and has no sizer. Marshaling such a type takes
// its sizer as well as its marshaler: the reflection engine sizes a value
// before it marshals it, and both engines serve the same types.
func customLacksSizer(desc *ssztypes.TypeDescriptor, isRoot bool) bool {
	if isRoot || desc.SszType != ssztypes.SszCustomType || desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		return false
	}
	sizer := ssztypes.SszCompatFlagFastsszSizer | ssztypes.SszCompatFlagDynamicSizer
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0 {
		sizer = ssztypes.SszCompatFlagDynamicViewSizer
	}
	return desc.SszCompatFlags&sizer == 0
}

// customSkipOptions names, per generated operation, the option that leaves the
// operation out of a type.
var customSkipOptions = map[string]string{
	"marshaler":      "skip-marshal",
	"unmarshaler":    "skip-unmarshal",
	"sizer":          "skip-size",
	"encoder":        "skip-encoder",
	"decoder":        "skip-decoder",
	"hash tree root": "skip-hashtreeroot",
}

// errCustomMethod is the refusal for a custom type that no method serves in
// the operation being generated. A custom type has no structure to inline, so
// generated code reaches it through its own methods only: its view methods
// under a view, its static or spec-aware ones otherwise. The refusal names
// the option that generates the holding type without the operation.
func errCustomMethod(typePrinter *TypePrinter, desc *ssztypes.TypeDescriptor, operation, method string) error {
	kind := "fastssz or dynssz"
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0 {
		kind = "view"
	}
	return fmt.Errorf("cannot generate %s: custom type %s has no %s %s (generate the type that holds it with %s)",
		operation, typePrinter.TypeString(desc), kind, method, customSkipOptions[operation])
}

// appendCustomStaticGuard emits, ahead of the call to a custom type's static
// method, the refusal of that call where the spec resolves a size or limit
// the type declares differently: the method baked the declared value in, as
// the reflection engine leaves it out of the type's methods there. A width no
// spec value supplies stays the declared one, which may be none. Nothing is
// emitted for a type that declares neither from the spec. refuse returns the
// statement that returns the error expression it is given.
func appendCustomStaticGuard(appendCode func(int, string, ...any), indent int, desc *ssztypes.TypeDescriptor, exprVars *exprVarGenerator, method string, refuse func(errExpr string) string) {
	if desc.SszType != ssztypes.SszCustomType {
		return
	}
	differs := make([]string, 0, 2)
	if desc.SizeExpression != nil {
		differs = append(differs, fmt.Sprintf("%s != %d", exprVars.getFloorExprVar(*desc.SizeExpression, uint64(desc.Size)), desc.Size))
	}
	if desc.MaxExpression != nil {
		differs = append(differs, fmt.Sprintf("%s != %d", exprVars.getExprVar(*desc.MaxExpression, desc.Limit), desc.Limit))
	}
	if len(differs) == 0 {
		return
	}
	errExpr := fmt.Sprintf("sszutils.NewSszError(sszutils.ErrMissingInterface, %q)", fmt.Sprintf("custom type %s has only a static %s, which bakes in a size or limit the spec resolves differently", describeDescriptor(desc), method))
	appendCode(indent, "if %s {\n\t%s\n}\n", strings.Join(differs, " || "), refuse(errExpr))
}
