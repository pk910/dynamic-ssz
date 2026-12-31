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
)

// unmarshalContext contains the state and utilities for generating unmarshal methods.
//
// This context structure maintains the necessary state during the unmarshal code generation
// process, including code building utilities, variable management, and options that control
// the generation behavior. It manages both main unmarshaling logic and helper size
// calculation code.
//
// Fields:
//   - appendCode: Function to append main unmarshaling code with proper indentation
//   - appendSizeCode: Function to append size calculation helper code
//   - typePrinter: Type name formatter and import tracker
//   - options: Code generation options controlling output behavior
//   - usedDynSpecs: Flag tracking whether generated code uses dynamic spec expressions
//   - valVarCounter: Counter for generating unique value variable names
//   - sizeVarCounter: Counter for generating unique size variable names
//   - sizeVarMap: Map tracking size variables for type descriptors to avoid duplication
type unmarshalContext struct {
	appendCode     func(indent int, code string, args ...any)
	typePrinter    *TypePrinter
	options        *CodeGeneratorOptions
	exprVars       *exprVarGenerator
	staticSizeVars *staticSizeVarGenerator
	usedDynSpecs   bool
	valVarCounter  int
	indexCounter   int
	recursion      *recursionBound
	// depthAware is set while emitting a type that lies on a recursive cycle,
	// where the body runs inside a depth-carrying method and can pass the depth
	// on to a cyclic child.
	depthAware bool
}

// generateUnmarshal generates unmarshal methods for a specific type.
//
// This function creates the complete set of unmarshal methods for a type, including:
//   - UnmarshalSSZDyn for dynamic specification support with runtime parsing
//   - UnmarshalSSZ for static/legacy compatibility with compile-time known layouts
//
// The generated methods handle SSZ decoding according to the type's descriptor,
// supporting variable-length fields, dynamic expressions, nested types, and
// proper error handling for malformed or oversized data.
//
// Parameters:
//   - rootTypeDesc: Type descriptor containing complete SSZ decoding metadata
//   - codeBuilder: String builder to append generated method code to
//   - typePrinter: Type formatter for handling imports and type names
//   - viewName: Name of the view type for function name postfix (empty string for data type)
//   - options: Generation options controlling which methods to create
//
// Returns:
//   - error: An error if code generation fails
func generateUnmarshal(rootTypeDesc *ssztypes.TypeDescriptor, codeBuilder *strings.Builder, typePrinter *TypePrinter, viewName string, options *CodeGeneratorOptions, set *specSetGenerator) error {
	codeBuf := strings.Builder{}
	ctx := &unmarshalContext{
		appendCode: func(indent int, code string, args ...any) {
			if len(args) > 0 {
				code = fmt.Sprintf(code, args...)
			}
			codeBuf.WriteString(indentStr(code, indent))
		},
		typePrinter: typePrinter,
		options:     options,
	}
	ctx.recursion = newRecursionBound(rootTypeDesc, options)
	ctx.depthAware = ctx.recursion.threads(rootTypeDesc)

	ctx.exprVars = newExprVarGenerator("expr", set)
	ctx.staticSizeVars = newStaticSizeVarGenerator(typePrinter, options, ctx.exprVars)

	// Generate main function signature
	typeName := typePrinter.TypeString(rootTypeDesc)

	// Generate unmarshal code
	if err := ctx.unmarshalType(rootTypeDesc, "t", typePathList{}, 0, true, false); err != nil {
		return err
	}

	if ctx.exprVars.used {
		ctx.usedDynSpecs = true
	}

	genDynamicFn := !options.WithoutDynamicExpressions || viewName != ""
	genStaticFn := (options.WithoutDynamicExpressions || options.CreateLegacyFn) && viewName == ""

	// A static method takes no spec value: the type keeps the one it was
	// given unless this code needs one.
	if genDynamicFn && !genStaticFn && viewName == "" {
		if ctx.usedDynSpecs {
			options.staticMethods &^= ssztypes.SszCompatFlagFastsszUnmarshaler
		}
		genStaticFn = options.staticMethods&ssztypes.SszCompatFlagFastsszUnmarshaler != 0
	}

	if genStaticFn {
		if !ctx.usedDynSpecs {
			appendCode(codeBuilder, 0, "// UnmarshalSSZ unmarshals the %s from SSZ-encoded bytes.\n", typeName)
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, "UnmarshalSSZ", "buf []byte", "buf", "err error", depthFailErr(ctx.recursion), false)
			emitPreludes(codeBuilder, ctx.exprVars, ctx.staticSizeVars)
			appendCode(codeBuilder, 1, codeBuf.String())
			appendCode(codeBuilder, 1, "return nil\n")
			appendCode(codeBuilder, 0, "}\n\n")
		} else {
			dynsszAlias := typePrinter.AddImport("github.com/pk910/dynamic-ssz", "dynssz")
			appendCode(codeBuilder, 0, "// UnmarshalSSZ unmarshals the %s from SSZ-encoded bytes.\n", typeName)
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, "UnmarshalSSZ", "buf []byte", "buf", "err error", depthFailErr(ctx.recursion), false)
			appendCode(codeBuilder, 1, "return t.%s(%s.GetGlobalDynSsz(), buf%s)\n", depthForwardName("UnmarshalSSZDyn", ctx.depthAware), dynsszAlias, depthForwardArg(ctx.depthAware))
			appendCode(codeBuilder, 0, "}\n\n")
		}
	}

	if genDynamicFn {
		fnName := "UnmarshalSSZDyn"
		if viewName != "" {
			fnName = fmt.Sprintf("unmarshalSSZView_%s", viewName)
		}
		if ctx.usedDynSpecs || viewName != "" || !genStaticFn {
			if viewName == "" {
				appendCode(codeBuilder, 0, "// UnmarshalSSZDyn unmarshals the %s from SSZ-encoded bytes using dynamic specifications.\n", typeName)
			}
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, fnName, "ds sszutils.DynamicSpecs, buf []byte", "ds, buf", "err error", depthFailErr(ctx.recursion), false)
			emitPreludes(codeBuilder, ctx.exprVars, ctx.staticSizeVars)
			appendCode(codeBuilder, 1, codeBuf.String())
			appendCode(codeBuilder, 1, "return nil\n")
			appendCode(codeBuilder, 0, "}\n\n")
		} else {
			if viewName == "" {
				appendCode(codeBuilder, 0, "// UnmarshalSSZDyn unmarshals the %s from SSZ-encoded bytes using dynamic specifications.\n", typeName)
			}
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, fnName, "ds sszutils.DynamicSpecs, buf []byte", "ds, buf", "err error", depthFailErr(ctx.recursion), true)
			appendCode(codeBuilder, 1, "return t.%s(buf%s)\n", depthForwardName("UnmarshalSSZ", ctx.depthAware), depthForwardArg(ctx.depthAware))
			appendCode(codeBuilder, 0, "}\n\n")
		}
	}

	return nil
}

// getValVar generates a unique variable name for temporary values.
func (ctx *unmarshalContext) getValVar() string {
	ctx.valVarCounter++
	return fmt.Sprintf("val%d", ctx.valVarCounter)
}

// getCastedValueVar returns the variable name for the value of a type, converting to the source type if needed
func (ctx *unmarshalContext) getCastedValueVar(desc *ssztypes.TypeDescriptor, varName, sourceType string) string {
	if targetType := ctx.typePrinter.InnerTypeString(desc); targetType != sourceType {
		varName = fmt.Sprintf("%s(%s)", targetType, varName)
	}

	return varName
}

// getValueVar returns the variable name for the value of a type, dereferencing pointer types and converting to the target type if needed
func (ctx *unmarshalContext) getValueVar(desc *ssztypes.TypeDescriptor, varName, targetType string) string {
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime == 0 {
		varName = fmt.Sprintf("*%s", varName)
	}

	if targetType != "" && ctx.typePrinter.InnerTypeString(desc) != targetType {
		varName = fmt.Sprintf("%s(%s)", targetType, varName)
	}

	return varName
}

// getIndexVar returns a unique index variable name
func (ctx *unmarshalContext) getIndexVar() (string, func()) {
	ctx.indexCounter++
	thisIndex := ctx.indexCounter
	return fmt.Sprintf("idx%d", thisIndex), func() {
		ctx.indexCounter = thisIndex - 1
	}
}

// isBulkUint64Elem reports whether elemDesc is a plain uint64 element, so a
// slice of them marshals and unmarshals as one block of little-endian words. A
// type with its own SSZ methods is reached through them.
func isBulkUint64Elem(elemDesc *ssztypes.TypeDescriptor) bool {
	return elemDesc.SszType == ssztypes.SszUint64Type && elemDesc.Kind == reflect.Uint64 &&
		elemDesc.GoTypeFlags&(ssztypes.GoTypeFlagIsTime|ssztypes.GoTypeFlagIsPointer) == 0 &&
		elemDesc.SszCompatFlags == 0
}

// isBulkBytesElem reports whether elemDesc is a byte-array element whose Go
// value is laid out exactly as its SSZ encoding, so a slice of them marshals
// and unmarshals with a single memory copy: a plain (non-pointer, non-string)
// byte vector whose declared length equals the Go array length and does not
// come from a size expression. A bitvector validates its padding bits per
// element, an array longer than its declared length, or sized by a spec
// value, would be copied at its Go width, and a type with its own SSZ methods
// is reached through them.
func isBulkBytesElem(elemDesc *ssztypes.TypeDescriptor) bool {
	if elemDesc.Kind != reflect.Array ||
		elemDesc.SszType != ssztypes.SszVectorType ||
		elemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 ||
		elemDesc.SszCompatFlags != 0 ||
		elemDesc.GoTypeFlags&(ssztypes.GoTypeFlagIsPointer|ssztypes.GoTypeFlagIsString) != 0 ||
		elemDesc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagHasSizeExpr) != 0 {
		return false
	}
	if elemDesc.CodegenInfo != nil {
		if info, ok := (*elemDesc.CodegenInfo).(*CodegenInfo); ok && info.Type != nil {
			arr, ok := info.Type.Underlying().(*types.Array)
			return ok && arr.Len() == elemDesc.Len
		}
	}
	return elemDesc.Type != nil && elemDesc.Type.Kind() == reflect.Array && int64(elemDesc.Type.Len()) == elemDesc.Len
}

// isInlinable determines if a type can be unmarshaled inline without temporary variables.
func (ctx *unmarshalContext) isInlinable(desc *ssztypes.TypeDescriptor) bool {
	// Inline primitive types
	if desc.SszType == ssztypes.SszBoolType || desc.SszType == ssztypes.SszUint8Type || desc.SszType == ssztypes.SszUint16Type || desc.SszType == ssztypes.SszUint32Type || desc.SszType == ssztypes.SszUint64Type || desc.SszType == ssztypes.SszInt8Type || desc.SszType == ssztypes.SszInt16Type || desc.SszType == ssztypes.SszInt32Type || desc.SszType == ssztypes.SszInt64Type || desc.SszType == ssztypes.SszFloat32Type || desc.SszType == ssztypes.SszFloat64Type {
		return true
	}

	// Inline byte arrays/slices
	if (desc.SszType == ssztypes.SszVectorType || desc.SszType == ssztypes.SszListType) && desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		return true
	}

	// Inline types with fastssz unmarshaler (or, under WithoutDynamicExpressions,
	// any type exposing a static UnmarshalSSZ — matching unmarshalCompatType).
	hasSpecExpr := desc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0 && !ctx.options.WithoutDynamicExpressions
	isFastsszUnmarshaler := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszUnmarshaler != 0
	useFastSsz := isFastsszUnmarshaler && !hasSpecExpr && (!ctx.options.NoFastSsz || ctx.options.WithoutDynamicExpressions)
	if !useFastSsz && desc.SszType == ssztypes.SszCustomType {
		useFastSsz = true
	}
	if useFastSsz {
		return true
	}

	// Inline types with generated unmarshal methods. Under WithoutDynamicExpressions
	// the *Dyn method is never called (the type is structurally inlined instead),
	// so its presence must not shortcut temp-var creation here.
	if !ctx.options.WithoutDynamicExpressions && desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicUnmarshaler != 0 {
		return true
	}

	return false
}

// unmarshalViewType reaches a view type through its generated view methods
// and reports whether it has any.
func (ctx *unmarshalContext) unmarshalViewType(desc *ssztypes.TypeDescriptor, varName string, indent int) bool {
	if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewUnmarshaler != 0 {
		viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDynView")
		ctx.appendCode(indent, "if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
		ctx.appendCode(indent+1, "if err = viewFn(ds, buf); err != nil {\n\treturn err\n}\n")
		ctx.appendCode(indent, "} else {\n\treturn sszutils.ErrNotImplemented\n}\n")
		ctx.usedDynSpecs = true
		return true
	}

	if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewDecoder != 0 {
		// The streaming form is bridged through a buffer decoder; like a
		// buffer unmarshaler it has to consume the whole region.
		ctx.appendCode(indent, "dec := sszutils.NewBufferDecoder(buf)\n")
		viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDecoderView")
		ctx.appendCode(indent, "if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
		ctx.appendCode(indent+1, "if err = viewFn(ds, dec); err != nil {\n\treturn err\n}\n")
		ctx.appendCode(indent, "} else {\n\treturn sszutils.ErrNotImplemented\n}\n")
		ctx.appendCode(indent, "if remaining := len(buf) - dec.GetPosition(); remaining > 0 {\n\treturn sszutils.ErrTrailingDataFn(remaining)\n}\n")
		ctx.usedDynSpecs = true
		return true
	}

	return false
}

func (ctx *unmarshalContext) unmarshalCompatType(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) (bool, error) {
	// A static method baked its size and limit tags in and enforces them, so a
	// child with a spec expression anywhere below it is reached through a
	// spec-aware one.
	hasSpecExpr := desc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0 && !ctx.options.WithoutDynamicExpressions
	isFastsszUnmarshaler := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszUnmarshaler != 0
	// Under WithoutDynamicExpressions the generated code must be fully static and
	// must never call a *Dyn method. A child exposing a static UnmarshalSSZ
	// (every dynssz-generated child in this mode, plus external fastssz types) is
	// reached through it even when fastssz delegation is otherwise disabled.
	useFastSsz := isFastsszUnmarshaler && !hasSpecExpr && (!ctx.options.NoFastSsz || ctx.options.WithoutDynamicExpressions)
	if desc.SszType == ssztypes.SszCustomType {
		// A custom type has no structure to inline: it is reached through its
		// spec-aware methods when it has them and dynamic calls are allowed,
		// otherwise through its static ones.
		useFastSsz = isFastsszUnmarshaler && (ctx.options.WithoutDynamicExpressions ||
			desc.SszCompatFlags&(ssztypes.SszCompatFlagDynamicUnmarshaler|ssztypes.SszCompatFlagDynamicDecoder) == 0)
	}

	if useFastSsz {
		if !ctx.options.WithoutDynamicExpressions {
			appendCustomStaticGuard(ctx.appendCode, indent, desc, ctx.exprVars, "unmarshaler", func(errExpr string) string {
				return "return " + typePath.getErrorWith(errExpr)
			})
		}
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZ")
		ctx.appendCode(indent, "if err = %s.%s(buf%s); err != nil {\n\treturn %s\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
		return true, nil
	}

	// Under WithoutDynamicExpressions the static buffer path must never call a
	// *Dyn method. Instead of delegating, a dynamic-only type is inlined by
	// returning "not handled" so the caller walks its structure. Types with no
	// traversable structure (custom or shallow-delegated externals) cannot be
	// inlined, so they are rejected with a clear error.
	if ctx.options.WithoutDynamicExpressions {
		if desc.SszCompatFlags&(ssztypes.SszCompatFlagDynamicUnmarshaler|ssztypes.SszCompatFlagDynamicDecoder) != 0 &&
			(desc.SszType == ssztypes.SszCustomType || isShallowDelegatedDescriptor(desc)) {
			return false, fmt.Errorf("cannot generate static unmarshaler for %s under without-dynamic-expressions: it provides only dynamic (spec-aware) SSZ methods and has no static UnmarshalSSZ or inlinable structure; add it to the generation set or provide a static unmarshaler", ctx.typePrinter.TypeString(desc))
		}
		return false, nil
	}

	if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicUnmarshaler != 0 {
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDyn")
		ctx.appendCode(indent, "if err = %s.%s(ds, buf%s); err != nil {\n\treturn %s\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
		ctx.usedDynSpecs = true
		return true, nil
	}

	if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicDecoder != 0 {
		// The streaming form is bridged through a buffer decoder; like a
		// buffer unmarshaler it has to consume the whole region.
		ctx.appendCode(indent, "dec := sszutils.NewBufferDecoder(buf)\n")
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDecoder")
		ctx.appendCode(indent, "if err = %s.%s(ds, dec%s); err != nil {\n\treturn %s\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
		ctx.appendCode(indent, "if remaining := len(buf) - dec.GetPosition(); remaining > 0 {\n\treturn %s\n}\n", typePath.getErrorWith("sszutils.ErrTrailingDataFn(remaining)"))
		ctx.usedDynSpecs = true
		return true, nil
	}

	return false, nil
}

// unmarshalType generates unmarshal code for any SSZ type, delegating to specific unmarshalers.
func (ctx *unmarshalContext) unmarshalType(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, isRoot, noBufCheck bool) error {
	if indent > maxEmitNesting {
		return errEmitNesting(ctx.typePrinter, desc)
	}

	// Handle types that have generated methods we can call
	isView := desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if !isRoot && isView {
		if ctx.unmarshalViewType(desc, varName, indent) {
			return nil
		}
	}

	if !isRoot && !isView {
		if handled, err := ctx.unmarshalCompatType(desc, varName, typePath, indent); err != nil {
			return err
		} else if handled {
			return nil
		}
	}

	// A cycle member reached without delegation is inlined here, so the level
	// it counts is charged inline (see emitInlineDepthCharge).
	emitInlineDepthCharge(ctx.depthAware, isRoot, isView, ctx.recursion, desc, ctx.appendCode, indent, depthFailErr(ctx.recursion))

	switch desc.SszType {
	case ssztypes.SszBoolType:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 1, "bool", typePath)
		}
		ctx.appendCode(indent, "if buf[0] != 1 && buf[0] != 0 {\n\treturn sszutils.ErrInvalidBoolValueFn()\n}\n")
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent, "%s = buf[0] == 1\n", ptrVarName)
	case ssztypes.SszUint8Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 1, "uint8", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc, "buf[0]", "uint8"),
		)

	case ssztypes.SszUint16Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 2, "uint16", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc,
				fmt.Sprintf("%s.LittleEndian.Uint16(buf)", ctx.typePrinter.AddImport("encoding/binary", "binary")),
				"uint16",
			),
		)

	case ssztypes.SszUint32Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 4, "uint32", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc,
				fmt.Sprintf("%s.LittleEndian.Uint32(buf)", ctx.typePrinter.AddImport("encoding/binary", "binary")),
				"uint32",
			),
		)

	case ssztypes.SszUint64Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 8, "uint64", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0 {
			ctx.appendCode(indent,
				"%s = %s\n",
				ptrVarName,
				ctx.getCastedValueVar(desc,
					fmt.Sprintf("time.Unix(int64(%s.LittleEndian.Uint64(buf)), 0).UTC()", ctx.typePrinter.AddImport("encoding/binary", "binary")),
					"time.Time",
				),
			)
			ctx.typePrinter.AddImport(pkgPathTime, pkgPathTime)
		} else {
			ctx.appendCode(indent,
				"%s = %s\n",
				ptrVarName,
				ctx.getCastedValueVar(desc,
					fmt.Sprintf("%s.LittleEndian.Uint64(buf)", ctx.typePrinter.AddImport("encoding/binary", "binary")),
					"uint64",
				),
			)
		}

	case ssztypes.SszTypeWrapperType:
		fieldName := getTypeWrapperFieldName(desc)
		if fieldName == "" {
			return fmt.Errorf("could not determine data field name for wrapper descriptor")
		}
		dataVar := fmt.Sprintf("%s.%s", varName, fieldName)
		// A pointer Data field is written through by the element codec, so it
		// must be allocated first (optionals manage their own allocation).
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && desc.ElemDesc.SszType != ssztypes.SszOptionalType && desc.ElemDesc.SszType != ssztypes.SszOptionalListType {
			ctx.appendCode(indent, "if %s == nil {\n\t%s = new(%s)\n}\n", dataVar, dataVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}
		if err := ctx.unmarshalType(desc.ElemDesc, dataVar, typePath, indent, false, noBufCheck); err != nil {
			return err
		}

	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		return ctx.unmarshalContainer(desc, varName, typePath, indent)

	case ssztypes.SszVectorType, ssztypes.SszBitvectorType, ssztypes.SszUint128Type, ssztypes.SszUint256Type:
		return ctx.unmarshalVector(desc, varName, typePath, indent, noBufCheck)

	case ssztypes.SszListType, ssztypes.SszProgressiveListType:
		return ctx.unmarshalList(desc, varName, typePath, indent)

	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType:
		return ctx.unmarshalBitlist(desc, varName, typePath, indent)

	case ssztypes.SszUnionType, ssztypes.SszCompatibleUnionType:
		return ctx.unmarshalUnion(desc, varName, typePath, indent)

	case ssztypes.SszCustomType:
		return errCustomMethod(ctx.typePrinter, desc, "unmarshaler", "unmarshaler")

	// extended types
	case ssztypes.SszInt8Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 1, "int8", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc, "int8(buf[0])", "int8"),
		)
	case ssztypes.SszInt16Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 2, "int16", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc, fmt.Sprintf("int16(%s.LittleEndian.Uint16(buf))", binaryImport), "int16"),
		)
	case ssztypes.SszInt32Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 4, "int32", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc, fmt.Sprintf("int32(%s.LittleEndian.Uint32(buf))", binaryImport), "int32"),
		)
	case ssztypes.SszInt64Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 8, "int64", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc, fmt.Sprintf("int64(%s.LittleEndian.Uint64(buf))", binaryImport), "int64"),
		)
	case ssztypes.SszFloat32Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 4, "float32", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		mathImport := ctx.typePrinter.AddImport("math", "math")
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc, fmt.Sprintf("%s.Float32frombits(%s.LittleEndian.Uint32(buf))", mathImport, binaryImport), "float32"),
		)
	case ssztypes.SszFloat64Type:
		if !noBufCheck {
			ctx.appendScalarLenCheck(indent, 8, "float64", typePath)
		}
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		mathImport := ctx.typePrinter.AddImport("math", "math")
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		ctx.appendCode(indent,
			"%s = %s\n",
			ptrVarName,
			ctx.getCastedValueVar(desc, fmt.Sprintf("%s.Float64frombits(%s.LittleEndian.Uint64(buf))", mathImport, binaryImport), "float64"),
		)
	case ssztypes.SszOptionalType:
		return ctx.unmarshalOptional(desc, varName, typePath, indent)
	case ssztypes.SszOptionalListType:
		return ctx.unmarshalOptionalList(desc, varName, typePath, indent)
	case ssztypes.SszBigIntType:
		return ctx.unmarshalBigInt(desc, varName, typePath, indent)

	default:
		return fmt.Errorf("unsupported SSZ type: %v", desc.SszType)
	}

	return nil
}

// unmarshalOptional generates unmarshal code for SSZ optional types.
func (ctx *unmarshalContext) unmarshalOptional(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	ctx.appendCode(indent, "if len(buf) < 1 {\n\treturn %s\n}\n", typePath.getErrorWith("sszutils.ErrOptionalFlagEOFFn()"))
	ctx.appendCode(indent, "switch buf[0] {\n")
	ctx.appendCode(indent, "case 0:\n")
	// An absent optional occupies exactly the single presence byte; any extra
	// bytes in its region are trailing data and must be rejected.
	absentTrailErr := "sszutils.ErrTrailingDataFn(len(buf) - 1)"
	ctx.appendCode(indent+1, "if len(buf) != 1 {\n\treturn %s\n}\n", typePath.getErrorWith(absentTrailErr))
	ctx.appendCode(indent+1, "%s = nil\n", varName)
	ctx.appendCode(indent, "case 1:\n")

	// A present fixed-size value occupies exactly the presence flag plus the
	// inner type's size, resolved at run time when it carries a size
	// expression; a variable-size value consumes the remaining bytes.
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		eofErr := typePath.getErrorWith("sszutils.ErrOptionalValueEOFFn()")
		if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
			sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
			if err != nil {
				return err
			}
			trailErr := typePath.getErrorWith(fmt.Sprintf("sszutils.ErrTrailingDataFn(uint64(len(buf)) - 1 - %s)", sizeVar))
			ctx.appendExactLenCheck(indent+1, "1+"+sizeVar, "uint64(len(buf))", eofErr, trailErr)
		} else {
			// The comparison takes the declared size as it is, against a
			// widened length, so a size past the target's int range narrows
			// neither the check nor the figure the error carries.
			sizeExpr := fmt.Sprintf("%d", 1+desc.ElemDesc.Size)
			trailErr := typePath.getErrorWith(fmt.Sprintf("sszutils.ErrTrailingDataFn(%s)", lenMinusExpr("len(buf)", sizeExpr)))
			ctx.appendExactLenCheck(indent+1, sizeExpr, "len(buf)", eofErr, trailErr)
		}
	}

	valVar := ctx.getValVar()
	ctx.appendCode(indent+1, "var %s %s\n", valVar, ctx.typePrinter.TypeString(desc.ElemDesc))
	ctx.appendCode(indent+1, "buf := buf[1:]\n")
	if err := ctx.unmarshalType(desc.ElemDesc, valVar, typePath, indent+1, false, true); err != nil {
		return err
	}
	ctx.appendCode(indent+1, "%s = &%s\n", varName, valVar)
	ctx.appendCode(indent, "default:\n")
	signErr := "sszutils.NewSszErrorf(sszutils.ErrInvalidValueRange, \"invalid optional availability byte\")"
	ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith(signErr))
	ctx.appendCode(indent, "}\n")
	return nil
}

// unmarshalOptionalList generates unmarshal code for optional-list (canonical List[T, 1]).
//
// Empty buf → nil pointer. Otherwise: if the element is dynamic, validate that
// buf has at least 4 bytes for the offset header, check the offset equals 4,
// then slice buf to skip the header. Finally allocate the pointer and
// unmarshal the single element from the remaining bytes.
func (ctx *unmarshalContext) unmarshalOptionalList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// A present fixed-size value occupies exactly the inner type's size. A
	// delegate's sizer is only known at run time; a present element of zero
	// size would be indistinguishable from an absent one.
	sizeVar := ""
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
			var err error
			sizeVar, err = ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
			if err != nil {
				return err
			}
			ctx.appendCode(indent, "if %s == 0 {\n\treturn %s\n}\n", sizeVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "optional-list element size resolved to 0")`))
		} else {
			sizeVar = fmt.Sprintf("%d", desc.ElemDesc.Size)
		}
	}
	ctx.appendCode(indent, "if len(buf) == 0 {\n")
	ctx.appendCode(indent+1, "%s = nil\n", varName)
	ctx.appendCode(indent, "} else {\n")
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
		errEOF := "sszutils.ErrListOffsetsEOFFn(len(buf), 4)"
		ctx.appendCode(indent+1, "if len(buf) < 4 {\n\treturn %s\n}\n", typePath.getErrorWith(errEOF))
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		ctx.appendCode(indent+1, "firstOffset := %s.LittleEndian.Uint32(buf[:4])\n", binaryImport)
		errOffset := "sszutils.ErrFirstOffsetMismatchFn(firstOffset, uint32(4))"
		ctx.appendCode(indent+1, "if firstOffset != 4 {\n\treturn %s\n}\n", typePath.getErrorWith(errOffset))
		ctx.appendCode(indent+1, "buf := buf[4:]\n")
	} else {
		// Reject truncated regions (which would decode zero-padded garbage or
		// index out of range) and oversized regions (trailing data), matching
		// the reflection and streaming-decoder paths.
		eofErr := typePath.getErrorWith("sszutils.ErrOptionalValueEOFFn()")
		trailErr := typePath.getErrorWith(fmt.Sprintf("sszutils.ErrTrailingDataFn(uint64(len(buf)) - %s)", sizeVar))
		ctx.appendExactLenCheck(indent+1, sizeVar, "uint64(len(buf))", eofErr, trailErr)
	}
	valVar := ctx.getValVar()
	ctx.appendCode(indent+1, "var %s %s\n", valVar, ctx.typePrinter.TypeString(desc.ElemDesc))
	if err := ctx.unmarshalType(desc.ElemDesc, valVar, typePath.append("[0]"), indent+1, false, true); err != nil {
		return err
	}
	ctx.appendCode(indent+1, "%s = &%s\n", varName, valVar)
	ctx.appendCode(indent, "}\n")
	return nil
}

// unmarshalBigInt generates unmarshal code for SSZ big int types.
func (ctx *unmarshalContext) unmarshalBigInt(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	bigImport := ctx.typePrinter.AddImport("math/big", "big")
	ptrVarName := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		ptrVarName = fmt.Sprintf("*(%s)", varName)
	}
	valVar := ctx.getValVar()
	signErr := "sszutils.NewSszErrorf(sszutils.ErrInvalidValueRange, \"invalid big.Int sign byte\")"
	emptyErr := "sszutils.NewSszError(sszutils.ErrInvalidValueRange, \"big.Int payload must contain at least a sign byte\")"
	leadZeroErr := "sszutils.NewSszError(sszutils.ErrInvalidValueRange, \"non-canonical big.Int magnitude with leading zero\")"
	negZeroErr := "sszutils.NewSszError(sszutils.ErrInvalidValueRange, \"non-canonical negative zero big.Int\")"
	// sign byte (0 = non-negative, 1 = negative) followed by the minimal big-endian magnitude
	ctx.appendCode(indent, "%s := %s.NewInt(0)\n", valVar, bigImport)
	ctx.appendCode(indent, "if len(buf) == 0 {\n\t\treturn %s\n\t}\n", typePath.getErrorWith(emptyErr))
	// Enforce a static ssz-max symmetrically with the marshaler: an over-limit
	// payload would decode into a value that can be neither re-encoded nor
	// hashed, whether the limit is static or resolved.
	if limit := bigIntLimit(desc, ctx.exprVars, ctx.options); limit != "" {
		limitErr := fmt.Sprintf("sszutils.NewSszErrorf(sszutils.ErrListTooBig, \"big.Int payload length %%d exceeds maximum %%d\", len(buf), %s)", uintLitArg(limit))
		ctx.appendCode(indent, "if %s {\n\t\treturn %s\n\t}\n", uintCmpExpr("len(buf)", ">", limit), typePath.getErrorWith(limitErr))
	}
	ctx.appendCode(indent, "if buf[0] > 1 {\n\t\treturn %s\n\t}\n", typePath.getErrorWith(signErr))
	ctx.appendCode(indent, "if len(buf) > 1 && buf[1] == 0 {\n\t\treturn %s\n\t}\n", typePath.getErrorWith(leadZeroErr))
	ctx.appendCode(indent, "if buf[0] == 1 && len(buf) == 1 {\n\t\treturn %s\n\t}\n", typePath.getErrorWith(negZeroErr))
	ctx.appendCode(indent, "%s.SetBytes(buf[1:])\n", valVar)
	ctx.appendCode(indent, "if buf[0] == 1 {\n\t\t%s.Neg(%s)\n\t}\n", valVar, valVar)
	ctx.appendCode(indent, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, fmt.Sprintf("*%s", valVar), "big.Int"))
	return nil
}

// appendScalarLenCheck emits the root-level length guard for a fixed-size
// scalar. A scalar root consumes the whole buffer, so it must be exactly size
// bytes; accepting trailing bytes would let unboundedly many byte strings
// decode to the same value.
func (ctx *unmarshalContext) appendScalarLenCheck(indent, size int, typeName string, typePath typePathList) {
	eofErr := typePath.getErrorWith(fmt.Sprintf("sszutils.ErrNeedBytesFn(%d, %q)", size, typeName))
	trailErr := typePath.getErrorWith(fmt.Sprintf("sszutils.ErrTrailingDataFn(len(buf) - %d)", size))
	ctx.appendExactLenCheck(indent, fmt.Sprintf("%d", size), "len(buf)", eofErr, trailErr)
}

// appendExactLenCheck emits a length guard for a region that must be exactly
// sizeExpr bytes long. The common (matching) case costs a single comparison;
// only a length mismatch pays for the second comparison that distinguishes a
// shortfall (eofErr) from trailing data (trailErr). Both error operands are
// expected to already be wrapped for the field path.
func (ctx *unmarshalContext) appendExactLenCheck(indent int, sizeExpr, lenExpr, eofErr, trailErr string) {
	ctx.appendCode(indent, "if %s {\n", sizeCmpExpr(sizeExpr, "!=", lenExpr))
	ctx.appendCode(indent+1, "if %s {\n\treturn %s\n}\n", sizeCmpExpr(sizeExpr, ">", lenExpr), eofErr)
	ctx.appendCode(indent+1, "return %s\n", trailErr)
	ctx.appendCode(indent, "}\n")
}

// unmarshalContainer generates unmarshal code for SSZ container (struct) types.
func (ctx *unmarshalContext) unmarshalContainer(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	staticSize := 0
	staticSizeVars := []string{}
	dynFieldCount := 0
	for _, field := range desc.ContainerDesc.Fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			staticSize += 4
			dynFieldCount++
		} else {
			if field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
				sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(field.Type)
				if err != nil {
					return err
				}
				staticSizeVars = append(staticSizeVars, sizeVar)
			} else {
				staticSize += int(field.Type.Size)
			}
		}
	}
	staticSizeVars = append(staticSizeVars, fmt.Sprintf("%d", staticSize))
	platformGuard(ctx.appendCode, indent, ctx.typePrinter, uint64(staticSize), false, "return "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"container size\", uint64(%d))", staticSize)))

	totalStaticSizeExpr := strings.Join(staticSizeVars, "+")
	if len(staticSizeVars) > 1 {
		ctx.appendCode(indent, "exproffset := uint64(0)\n")
		// The size sum stays uint64 (an adversarial spec could wrap an
		// int-converted sum negative, turning the EOF check into a pass on a
		// short buffer); buflen lives in the same domain.
		ctx.appendCode(indent, "totalSize := %s\n", totalStaticSizeExpr)
		totalStaticSizeExpr = "totalSize"
	}

	// Read fixed fields and offsets
	offset := 0
	offsetPrefix := ""
	ctx.appendCode(indent, "buflen := uint64(len(buf))\n")
	errCode := fmt.Sprintf("sszutils.ErrFixedFieldsEOFFn(buflen, %s)", uintLitArg(totalStaticSizeExpr))
	if dynFieldCount > 0 {
		// Variable-length container: only a shortfall in the fixed prefix is an
		// error; trailing bytes belong to the dynamic fields.
		ctx.appendCode(indent, "if buflen < %s {\n\treturn %s\n}\n", totalStaticSizeExpr, typePath.getErrorWith(errCode))
		if dynFieldCount > 1 {
			// Only an offset after the first checks against maxOffset (the
			// first compares against the static size). Offsets are 4-byte
			// values, so the bound lives in uint32: a region past the offset
			// range caps, since no offset can address it.
			ctx.appendCode(indent, "maxOffset := uint32(sszutils.Min(buflen, %s.MaxUint32))\n", ctx.typePrinter.AddImport("math", "math"))
		}
	} else {
		// A fully fixed container occupies exactly its size, so any extra bytes
		// are trailing data and must be rejected, as the reflection buffer path
		// does. Nested fixed containers always receive an exactly-sized slice,
		// so this only ever fires at the top-level entry. The streaming decoder
		// has no such check: it reads exactly its size and leaves the region's
		// end to the frame its caller pushed, which UnmarshalSSZReader verifies
		// for the root.
		trailErr := fmt.Sprintf("sszutils.ErrTrailingDataFn(%s)", lenMinusExpr("buflen", totalStaticSizeExpr))
		ctx.appendExactLenCheck(indent, totalStaticSizeExpr, "buflen", typePath.getErrorWith(errCode), typePath.getErrorWith(trailErr))
	}
	dynamicFields := make([]int, 0)

	for idx, field := range desc.ContainerDesc.Fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			// Read offset
			ctx.appendCode(indent, "// Field #%d '%s' (offset)\n", idx, field.Name)
			fmtSpace := ""
			if offsetPrefix != "" {
				fmtSpace = " "
			}
			binaryPkgName := ctx.typePrinter.AddImport("encoding/binary", "binary")
			ctx.appendCode(indent, "offset%d := %s.LittleEndian.Uint32(buf[%s%s%s:%s%s%s])\n", idx, binaryPkgName, offsetPrefix, posLit(offset), fmtSpace, fmtSpace, offsetPrefix, posLit(offset+4))
			fieldOffsetPath := typePath.append(fmt.Sprintf("%s:o", field.Name))
			if len(dynamicFields) > 0 {
				errCode = fmt.Sprintf("sszutils.ErrOffsetOutOfRangeFn(offset%d, offset%d, buflen)", idx, dynamicFields[len(dynamicFields)-1])
				ctx.appendCode(indent, "if offset%d < offset%d || offset%d > maxOffset {\n\treturn %s\n}\n", idx, dynamicFields[len(dynamicFields)-1], idx, fieldOffsetPath.getErrorWith(errCode))
			} else {
				errCode = fmt.Sprintf("sszutils.ErrFirstOffsetMismatchFn(offset%d, %s)", idx, uintLitArg(totalStaticSizeExpr))
				firstOffCmp := fmt.Sprintf("uint64(offset%d) != %s", idx, totalStaticSizeExpr)
				if _, lerr := strconv.ParseUint(totalStaticSizeExpr, 10, 64); lerr == nil {
					firstOffCmp = fmt.Sprintf("offset%d != %s", idx, totalStaticSizeExpr)
				}
				ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", firstOffCmp, fieldOffsetPath.getErrorWith(errCode))
			}
			offset += 4
			dynamicFields = append(dynamicFields, idx)
		} else {
			// Unmarshal fixed field
			ctx.appendCode(indent, "{ // Field #%d '%s' (static)\n", idx, field.Name)
			if field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
				fieldSizeVar, err := ctx.staticSizeVars.getStaticSizeVar(field.Type)
				if err != nil {
					return err
				}
				// The low bound is an int position, so a literal past the
				// target's int range is capped; the high bound is formed in
				// the size variable's own unsigned type.
				ctx.appendCode(indent, "\tbuf := buf[%s%s : %s%s+%d]\n", offsetPrefix, posLit(offset), offsetPrefix, fieldSizeVar, offset)
				ctx.appendCode(indent, "\texproffset += %s\n", fieldSizeVar)
				offsetPrefix = "exproffset+"
			} else {
				fmtSpace := ""
				if offsetPrefix != "" {
					fmtSpace = " "
				}
				ctx.appendCode(indent, "\tbuf := buf[%s%s%s:%s%s%s]\n", offsetPrefix, intLitStr(fmt.Sprintf("%d", offset)), fmtSpace, fmtSpace, offsetPrefix, intLitStr(fmt.Sprintf("%d", offset+int(field.Type.Size))))
				offset += int(field.Type.Size)
			}

			valVar := fmt.Sprintf("%s.%s", varName, field.Name)
			isInlinable := ctx.isInlinable(field.Type)
			if !isInlinable {
				valVar = ctx.getValVar()
				ctx.appendCode(indent, "\t%s := %s.%s\n", valVar, varName, field.Name)
			}
			// Optional and optional-list manage their own pointer allocation: nil means absent.
			if field.Type.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && field.Type.SszType != ssztypes.SszOptionalType && field.Type.SszType != ssztypes.SszOptionalListType {
				ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(field.Type))
			}

			if err := ctx.unmarshalType(field.Type, valVar, typePath.append(field.Name), indent+1, false, true); err != nil {
				return err
			}

			if !isInlinable {
				ctx.appendCode(indent, "\t%s.%s = %s\n", varName, field.Name, valVar)
			}
			ctx.appendCode(indent, "}\n")
		}
	}

	// Read dynamic fields
	for idx, fieldIdx := range dynamicFields {
		field := desc.ContainerDesc.Fields[fieldIdx]
		ctx.appendCode(indent, "{ // Field #%d '%s' (dynamic)\n", fieldIdx, field.Name)

		endOffset := ""
		if idx < len(dynamicFields)-1 {
			endOffset = fmt.Sprintf("offset%d", dynamicFields[idx+1])
		}
		ctx.appendCode(indent, "\tbuf := buf[offset%d:%s]\n", fieldIdx, endOffset)

		valVar := fmt.Sprintf("%s.%s", varName, field.Name)
		isInlinable := ctx.isInlinable(field.Type)
		if !isInlinable {
			valVar = ctx.getValVar()
			ctx.appendCode(indent, "\t%s := %s.%s\n", valVar, varName, field.Name)
		}

		// Optional and optional-list manage their own pointer allocation: nil means absent.
		if field.Type.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && field.Type.SszType != ssztypes.SszOptionalType && field.Type.SszType != ssztypes.SszOptionalListType {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(field.Type))
		}

		if err := ctx.unmarshalType(field.Type, valVar, typePath.append(field.Name), indent+1, false, true); err != nil {
			return err
		}

		if !isInlinable {
			ctx.appendCode(indent, "\t%s.%s = %s\n", varName, field.Name, valVar)
		}
		ctx.appendCode(indent, "}\n")
	}

	return nil
}

// unmarshalVector generates unmarshal code for SSZ vector (fixed-size array) types.
func (ctx *unmarshalContext) unmarshalVector(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, noBufCheck bool) error {
	sizeExpression := desc.SizeExpression
	if ctx.options.WithoutDynamicExpressions {
		sizeExpression = nil
	}

	// Set when the vector is backed by a Go array whose length has to bound the
	// resolved size; emitted once the array expression exists.
	arrayBoundPending := false

	// limitVar is the int-domain bound the buffer arithmetic uses; limit64 is
	// the uint64-domain form for length checks and error arguments.
	limitVar := ""
	limit64 := ""
	bitlimitVar := ""
	needExpression := desc.GoTypeFlags&ssztypes.GoTypeFlagIsString == 0 || !noBufCheck

	if sizeExpression != nil && needExpression {
		exprVar, lenErr := vectorLenVar(desc, ctx.exprVars, ctx.staticSizeVars, sizeExpression)
		if lenErr != nil {
			return lenErr
		}

		// The buffer arithmetic below runs in the int domain (len(buf) and
		// slice bounds), so the resolved limit binds once as int and every use
		// stays plain.
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 {
			ctx.appendCode(indent, "bitlimit := %s\n", exprVar)
			ctx.appendCode(indent, "limit := (bitlimit + 7) / 8\n")
			bitlimitVar = "bitlimit"
			limitVar = "int(limit)"
			limit64 = "limit"
		} else {
			limitVar = fmt.Sprintf("int(%s)", exprVar)
			limit64 = exprVar
		}

		if desc.Kind == reflect.Array {
			// The resolved size is the vector's length; the static ssz-size is
			// only the fallback, so the backing array is what has to hold it.
			// See marshalVector. The array expression is not built yet here, so
			// the bound is emitted below, once it is.
			arrayBoundPending = true
		}
	} else {
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 && desc.BitSize > 0 && desc.BitSize%8 != 0 {
			bitlimitVar = fmt.Sprintf("%d", desc.BitSize)
		}
		limitVar = fmt.Sprintf("%d", desc.Len)
		limit64 = limitVar
		declared, overflow := declaredVectorBytes(desc)
		platformGuard(ctx.appendCode, indent, ctx.typePrinter, declared, overflow, "return "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"vector size\", uint64(%d))", declared)))
	}

	valueVar := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		targetType := ""
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
			targetType = typeNameString
		}
		valueVar = ctx.getValueVar(desc, varName, targetType)
	}

	// indexValueVar wraps valueVar in parentheses when needed for indexing (e.g. (*t)[i])
	indexValueVar := valueVar
	if strings.HasPrefix(valueVar, "*") {
		indexValueVar = fmt.Sprintf("(%s)", valueVar)
	}

	if arrayBoundPending {
		ctx.appendCode(indent, "if %s {\n", uintCmpExpr(fmt.Sprintf("len(%s)", indexValueVar), "<", limit64))
		errCode := fmt.Sprintf("sszutils.ErrVectorSizeExceedsArrayFn(%s, len(%s))", limit64, indexValueVar)
		ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
	}

	// The slice is sized once the input has been checked against the
	// declaration, so a declared length costs nothing before the bytes it
	// claims are present.
	expandSlice := func() {
		if desc.Kind != reflect.Array && desc.GoTypeFlags&ssztypes.GoTypeFlagIsString == 0 {
			ctx.appendCode(indent, "%s = sszutils.ExpandSlice(%s, %s)\n", valueVar, valueVar, intLitStr(limitVar))
		}
	}

	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		// static byte arrays
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
			if !noBufCheck {
				// A fixed-size vector occupies exactly its size, so extra bytes are
				// trailing data and must be rejected (matching the reflection path).
				// Nested vectors always receive an exactly-sized slice, so this only
				// ever fires at the top-level entry.
				eofErr := fmt.Sprintf("sszutils.ErrByteVectorEOFFn(len(buf), %s)", uintLitArg(limitVar))
				trailErr := fmt.Sprintf("sszutils.ErrTrailingDataFn(%s)", lenMinusExpr("len(buf)", limitVar))
				ctx.appendExactLenCheck(indent, limitVar, "len(buf)", typePath.getErrorWith(eofErr), typePath.getErrorWith(trailErr))
			}
			expandSlice()
			if bitlimitVar != "" {
				// Only bit-aligned bitvectors (bit size not a multiple of 8) have
				// padding bits. For runtime-resolved bit sizes the alignment is
				// only known at runtime, so guard the check accordingly.
				checkIndent := indent
				if sizeExpression != nil {
					ctx.appendCode(indent, "if %s %% 8 != 0 {\n", bitlimitVar)
					checkIndent++
				}
				ctx.appendCode(checkIndent, "paddingMask := uint8((uint16(0xff) << (%s %% 8)) & 0xff)\n", bitlimitVar)
				ctx.appendCode(checkIndent, "if buf[%s-1] & paddingMask != 0 {\n", intLitStr(limitVar))
				errCode := errCodeBitvectorPadding
				ctx.appendCode(checkIndent, "\treturn %s\n", typePath.getErrorWith(errCode))
				ctx.appendCode(checkIndent, "}\n")
				if sizeExpression != nil {
					ctx.appendCode(indent, "}\n")
				}
			}
			switch {
			case desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0:
				typename := ctx.typePrinter.InnerTypeString(desc)
				// Assign through the plain (dereferenced) lvalue: valueVar may
				// carry a string(...) cast which is not assignable.
				assignVar := varName
				if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
					assignVar = fmt.Sprintf("*%s", varName)
				}
				ctx.appendCode(indent, "%s = %s(buf)\n", assignVar, typename)
			case storesByteArray(desc, indexValueVar):
				ctx.appendCode(indent, "%s = *(*[%d]byte)(buf)\n", indexValueVar, desc.Len)
			default:
				ctx.appendCode(indent, "copy(%s[:], buf)\n", indexValueVar)
			}
			return nil
		}

		// static elements
		var fieldSizeVar string
		var err error
		if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
			fieldSizeVar, err = ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
			if err != nil {
				return err
			}
			// The decode arithmetic below runs in the int domain, so the
			// unsigned size variable binds once as int. The bind name carries
			// the size variable's suffix: nested element scopes would otherwise
			// shadow an outer bind that is still referenced after the inner
			// declaration.
			bindVar := varNameElemSize + strings.TrimPrefix(fieldSizeVar, "size")
			ctx.appendCode(indent, bindVar+" := int(%s)\n", fieldSizeVar)
			fieldSizeVar = bindVar
		} else {
			fieldSizeVar = fmt.Sprintf("%d", desc.ElemDesc.Size)
		}

		if !noBufCheck {
			// A fixed-size vector occupies exactly its size, so extra bytes are
			// trailing data and must be rejected (matching the reflection path).
			// Nested vectors always receive an exactly-sized slice, so this only
			// ever fires at the top-level entry.
			sizeExpr := foldedProduct(limitVar, fieldSizeVar)
			eofErr := fmt.Sprintf("sszutils.ErrVectorElementsEOFFn(len(buf), %s)", uintLitArg(sizeExpr))
			trailErr := fmt.Sprintf("sszutils.ErrTrailingDataFn(%s)", lenMinusExpr("len(buf)", sizeExpr))
			ctx.appendExactLenCheck(indent, sizeExpr, "len(buf)", typePath.getErrorWith(eofErr), typePath.getErrorWith(trailErr))
		}
		expandSlice()

		// bulk uint64 lists
		if isBulkUint64Elem(desc.ElemDesc) {
			ctx.appendCode(indent, "sszutils.UnmarshalUint64Slice(%s[:%s], buf)\n", indexValueVar, intLitStr(limitVar))
			return nil
		}

		// bulk fixed byte-array elements (e.g. []Root where Root is [32]byte): the
		// elements are contiguous with no padding, so the whole slice decodes with a
		// single memory copy instead of a per-element copy loop.
		if isBulkBytesElem(desc.ElemDesc) {
			ctx.appendCode(indent, "sszutils.UnmarshalFixedBytesSlice(%s[:%s], buf)\n", indexValueVar, intLitStr(limitVar))
			return nil
		}

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "for %s := range %s {\n", indexVar, intLitStr(limitVar))

		valVar := fmt.Sprintf("%s[%s]", indexValueVar, indexVar)
		isInlinable := ctx.isInlinable(desc.ElemDesc)
		if !isInlinable {
			valVar = ctx.getValVar()
			ctx.appendCode(indent+1, "%s := %s[%s]\n", valVar, indexValueVar, indexVar)
		}
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}

		ctx.appendCode(indent, "\tbuf := buf[%s*%s : %s*(%s+1)]\n", intLitStr(fieldSizeVar), indexVar, intLitStr(fieldSizeVar), indexVar)
		if err := ctx.unmarshalType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false, true); err != nil {
			return err
		}

		if !isInlinable {
			ctx.appendCode(indent, "\t%s[%s] = %s\n", indexValueVar, indexVar, valVar)
		}
		ctx.appendCode(indent, "}\n")
		if bitlimitVar != "" {
			appendElemPaddingCheck(ctx.appendCode, indent, desc.ElemDesc, indexValueVar, intLitStr(limitVar), bitlimitVar, sizeExpression != nil, "", "return "+typePath.getErrorWith(errCodeBitvectorPadding))
		}
	} else {
		// dynamic elements
		binaryPkgName := ctx.typePrinter.AddImport("encoding/binary", "binary")
		tableSize := foldedProduct(limitVar, "4")
		errCode := fmt.Sprintf("sszutils.ErrVectorOffsetsEOFFn(len(buf), %s)", uintLitArg(tableSize))
		ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", sizeCmpExpr(tableSize, ">", "len(buf)"), typePath.getErrorWith(errCode))
		expandSlice()
		ctx.appendCode(indent, "startOffset := int(%s.LittleEndian.Uint32(buf[0:4]))\n", binaryPkgName)
		// The first offset must point past the fixed-size offset table (limit*4
		// bytes); any other value leaves bytes between the table and the first
		// element unconsumed, which the reflection path rejects.
		firstOffErr := fmt.Sprintf("sszutils.ErrFirstOffsetMismatchFn(startOffset, %s)", uintLitArg(tableSize))
		ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", lenCmpExpr("startOffset", "!=", tableSize), typePath.getErrorWith(firstOffErr))

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "for %s := range %s {\n", indexVar, intLitStr(limitVar))
		ctx.appendCode(indent, "\tvar endOffset int\n")
		ctx.appendCode(indent, "\tif %s < %s-1 {\n", indexVar, intLitStr(limitVar))
		ctx.appendCode(indent, "\t\tendOffset = int(%s.LittleEndian.Uint32(buf[(%s+1)*4 : (%s+2)*4]))\n", binaryPkgName, indexVar, indexVar)
		ctx.appendCode(indent, "\t} else {\n")
		ctx.appendCode(indent, "\t\tendOffset = len(buf)\n")
		ctx.appendCode(indent, "\t}\n")
		ctx.appendCode(indent, "\tif endOffset < startOffset || endOffset > len(buf) {\n")
		errCode = "sszutils.ErrElementOffsetOutOfRangeFn(endOffset, startOffset, len(buf))"
		ctx.appendCode(indent, "\t\treturn %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "\t}\n")
		ctx.appendCode(indent, "\tbuf := buf[startOffset:endOffset]\n")
		ctx.appendCode(indent, "\tstartOffset = endOffset\n")

		valVar := ctx.getValVar()
		ctx.appendCode(indent, "\t%s := %s[%s]\n", valVar, indexValueVar, indexVar)
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}
		if err := ctx.unmarshalType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false, true); err != nil {
			return err
		}
		ctx.appendCode(indent, "\t%s[%s] = %s\n", indexValueVar, indexVar, valVar)
		ctx.appendCode(indent, "}\n")
	}

	return nil
}

// unmarshalList generates unmarshal code for SSZ list (variable-size array) types.
func (ctx *unmarshalContext) unmarshalList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression
	if ctx.options.WithoutDynamicExpressions {
		maxExpression = nil
	}

	hasMax := false
	maxVar := ""

	switch {
	case maxExpression != nil:
		maxVar = ctx.exprVars.getExprVar(*maxExpression, desc.Limit)
		hasMax = true
	case desc.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0:
		maxVar = fmt.Sprintf("%d", desc.Limit)
		hasMax = true
	default:
		maxVar = "0"
	}

	valueVar := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		targetType := ""
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
			targetType = typeNameString
		}
		valueVar = ctx.getValueVar(desc, varName, targetType)
	}

	// indexValueVar wraps valueVar in parentheses when needed for indexing (e.g. (*t)[i])
	indexValueVar := valueVar
	if strings.HasPrefix(valueVar, "*") {
		indexValueVar = fmt.Sprintf("(%s)", valueVar)
	}

	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		// static byte arrays
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
			if hasMax {
				errCode := fmt.Sprintf("sszutils.ErrListLengthFn(len(buf), %s)", uintLitArg(maxVar))
				ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", uintCmpExpr("len(buf)", ">", maxVar), typePath.getErrorWith(errCode))
			}
			if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
				typename := ctx.typePrinter.InnerTypeString(desc)
				// Assign through the plain (dereferenced) lvalue: valueVar may
				// carry a string(...) cast which is not assignable.
				assignVar := varName
				if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
					assignVar = fmt.Sprintf("*%s", varName)
				}
				ctx.appendCode(indent, "%s = %s(buf)\n", assignVar, typename)
			} else {
				if desc.Kind != reflect.Array {
					ctx.appendCode(indent, "%s = sszutils.ExpandSlice(%s, len(buf))\n", valueVar, valueVar)
				}
				ctx.appendCode(indent, "copy(%s[:], buf)\n", indexValueVar)
			}
			return nil
		}

		// bulk uint64 lists
		if isBulkUint64Elem(desc.ElemDesc) {
			ctx.appendCode(indent, "itemCount := len(buf) / 8\n")
			errCode := "sszutils.ErrListNotAlignedFn(len(buf), 8)"
			ctx.appendCode(indent, "if len(buf)%%8 != 0 {\n\treturn %s\n}\n", typePath.getErrorWith(errCode))
			if hasMax {
				errCode = fmt.Sprintf("sszutils.ErrListLengthFn(itemCount, %s)", uintLitArg(maxVar))
				ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", uintCmpExpr("itemCount", ">", maxVar), typePath.getErrorWith(errCode))
			}
			if desc.Kind != reflect.Array {
				ctx.appendCode(indent, "%s = sszutils.ExpandSlice(%s, itemCount)\n", valueVar, valueVar)
			}
			ctx.appendCode(indent, "sszutils.UnmarshalUint64Slice(%s, buf)\n", valueVar)
			return nil
		}

		// static elements
		var fieldSizeVar string
		var err error
		if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
			fieldSizeVar, err = ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
			if err != nil {
				return err
			}
			// The decode arithmetic below runs in the int domain, so the
			// unsigned size variable binds once as int. The bind name carries
			// the size variable's suffix: nested element scopes would otherwise
			// shadow an outer bind that is still referenced after the inner
			// declaration.
			bindVar := varNameElemSize + strings.TrimPrefix(fieldSizeVar, "size")
			ctx.appendCode(indent, bindVar+" := int(%s)\n", fieldSizeVar)
			// A delegate's sizer is only known at run time; a zero size cannot
			// divide the region.
			ctx.appendCode(indent, "if %s <= 0 {\n\treturn %s\n}\n", bindVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "list element size resolved to 0")`))
			fieldSizeVar = bindVar
		} else {
			fieldSizeVar = fmt.Sprintf("%d", desc.ElemDesc.Size)
		}

		if fieldSizeVar == "1" {
			ctx.appendCode(indent, "itemCount := len(buf)\n")
		} else {
			// A declared element size past the target's int range cannot be
			// produced there; the guard above the capped literal makes the
			// division and the alignment check portable.
			platformGuard(ctx.appendCode, indent, ctx.typePrinter, uint64(desc.ElemDesc.Size), false, "return "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"list element size\", %s)", uintLitArg(fieldSizeVar))))
			ctx.appendCode(indent, "itemCount := len(buf) / %s\n", intLitStr(fieldSizeVar))
			errCode := fmt.Sprintf("sszutils.ErrListNotAlignedFn(len(buf), %s)", uintLitArg(fieldSizeVar))
			ctx.appendCode(indent, "if len(buf)%%%s != 0 {\n\treturn %s\n}\n", intLitStr(fieldSizeVar), typePath.getErrorWith(errCode))
		}
		if hasMax {
			errCode := fmt.Sprintf("sszutils.ErrListLengthFn(itemCount, %s)", uintLitArg(maxVar))
			ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", uintCmpExpr("itemCount", ">", maxVar), typePath.getErrorWith(errCode))
		}
		if desc.Kind != reflect.Array {
			ctx.appendCode(indent, "%s = sszutils.ExpandSlice(%s, itemCount)\n", valueVar, valueVar)
		}

		// bulk fixed byte-array elements (e.g. []Root where Root is [32]byte): the
		// elements are contiguous with no padding, so the whole list decodes with a
		// single memory copy instead of a per-element copy loop.
		if isBulkBytesElem(desc.ElemDesc) {
			ctx.appendCode(indent, "sszutils.UnmarshalFixedBytesSlice(%s[:itemCount], buf)\n", indexValueVar)
			return nil
		}

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "for %s := range itemCount {\n", indexVar)

		valVar := fmt.Sprintf("%s[%s]", indexValueVar, indexVar)
		isInlinable := ctx.isInlinable(desc.ElemDesc)
		if !isInlinable {
			valVar = ctx.getValVar()
			ctx.appendCode(indent, "\t%s := %s[%s]\n", valVar, indexValueVar, indexVar)
		}
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}

		ctx.appendCode(indent, "\tbuf := buf[%s*%s : %s*(%s+1)]\n", intLitStr(fieldSizeVar), indexVar, intLitStr(fieldSizeVar), indexVar)
		if err := ctx.unmarshalType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false, true); err != nil {
			return err
		}

		if !isInlinable {
			ctx.appendCode(indent, "\t%s[%s] = %s\n", indexValueVar, indexVar, valVar)
		}
		ctx.appendCode(indent, "}\n")
	} else {
		// dynamic elements
		binaryPkgName := ctx.typePrinter.AddImport("encoding/binary", "binary")
		ctx.appendCode(indent, "startOffset := int(0)\n")
		ctx.appendCode(indent, "if len(buf) != 0 {\n")
		errCode := "sszutils.ErrListOffsetsEOFFn(len(buf), 4)"
		ctx.appendCode(indent, "\tif len(buf) < 4 {\n\t\treturn %s\n\t}\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "\tfirstOffset := %s.LittleEndian.Uint32(buf[0:4])\n", binaryPkgName)
		// The offset validates in the unsigned domain, before the int conversion:
		// on a 32-bit platform a raw value past MaxInt32 would wrap negative and
		// slip through int-domain checks as an empty list. A non-empty region
		// must begin with an offset table, so the first offset is at least 4; a
		// first offset of 0 means zero items and is only valid for a zero-length
		// region, anything else leaves unconsumed trailing data that the
		// reflection path rejects.
		errCode = "sszutils.ErrInvalidListStartOffsetFn(firstOffset, len(buf))"
		ctx.appendCode(indent, "\tif firstOffset%%4 != 0 || uint64(firstOffset) > uint64(len(buf)) || firstOffset == 0 {\n\t\treturn %s\n\t}\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "\tstartOffset = int(firstOffset)\n")
		ctx.appendCode(indent, "}\n")
		ctx.appendCode(indent, "itemCount := startOffset / 4\n")
		if hasMax {
			errCode = fmt.Sprintf("sszutils.ErrListLengthFn(itemCount, %s)", uintLitArg(maxVar))
			ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", uintCmpExpr("itemCount", ">", maxVar), typePath.getErrorWith(errCode))
		}
		// The offset table declares the count, but only the region can prove the
		// bodies exist. Each costs at least the element's fixed section, so a
		// count the remaining bytes cannot cover is malformed -- and would
		// otherwise size an allocation of count * sizeof(GoElem) that the decode
		// of element 0 then fails. A zero minimum (a list or union element, which
		// may legitimately be empty) carries no such bound. A spec-driven minimum
		// is emitted as an expression, not a constant, so the bound follows the
		// preset the caller runs.
		if minElemSize, positiveGuard, ok := minSizeExpr(desc.ElemDesc, ctx.staticSizeVars, ctx.options); ok {
			guard := ""
			if positiveGuard != "" {
				guard = fmt.Sprintf("%s > 0 && ", positiveGuard)
			}
			errCode = fmt.Sprintf("sszutils.ErrListRegionTooSmallFn(itemCount, %s, len(buf)-startOffset)", uintLitArg(minElemSize))
			regionCmp := fmt.Sprintf("uint64(itemCount) > uint64(len(buf)-startOffset)/(%s)", minElemSize)
			if _, lerr := strconv.ParseUint(minElemSize, 10, 64); lerr == nil && !bigLiteral(minElemSize) {
				regionCmp = fmt.Sprintf("itemCount > (len(buf)-startOffset)/(%s)", minElemSize)
			}
			ctx.appendCode(indent, "if %s%s {\n\treturn %s\n}\n", guard, regionCmp, typePath.getErrorWith(errCode))
		}
		if desc.Kind != reflect.Array {
			ctx.appendCode(indent, "%s = sszutils.ExpandSlice(%s, itemCount)\n", valueVar, valueVar)
		}

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "for %s := range itemCount {\n", indexVar)
		ctx.appendCode(indent, "\tvar endOffset int\n")
		ctx.appendCode(indent, "\tif %s < itemCount-1 {\n", indexVar)
		ctx.appendCode(indent, "\t\tendOffset = int(%s.LittleEndian.Uint32(buf[(%s+1)*4 : (%s+2)*4]))\n", binaryPkgName, indexVar, indexVar)
		ctx.appendCode(indent, "\t} else {\n")
		ctx.appendCode(indent, "\t\tendOffset = len(buf)\n")
		ctx.appendCode(indent, "\t}\n")
		ctx.appendCode(indent, "\tif endOffset < startOffset || endOffset > len(buf) {\n")
		childTypePath := typePath.append("[%d]", indexVar)
		errCode = "sszutils.ErrElementOffsetOutOfRangeFn(endOffset, startOffset, len(buf))"
		ctx.appendCode(indent, "\t\treturn %s\n", childTypePath.getErrorWith(errCode))
		ctx.appendCode(indent, "\t}\n")
		ctx.appendCode(indent, "\tbuf := buf[startOffset:endOffset]\n")
		ctx.appendCode(indent, "\tstartOffset = endOffset\n")
		valVar := ctx.getValVar()
		ctx.appendCode(indent, "\t%s := %s[%s]\n", valVar, indexValueVar, indexVar)
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}
		if err := ctx.unmarshalType(desc.ElemDesc, valVar, childTypePath, indent+1, false, true); err != nil {
			return err
		}
		ctx.appendCode(indent, "\t%s[%s] = %s\n", indexValueVar, indexVar, valVar)
		ctx.appendCode(indent, "}\n")
	}

	return nil
}

// unmarshalBitlist generates unmarshal code for SSZ bitlist types.
func (ctx *unmarshalContext) unmarshalBitlist(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression
	if ctx.options.WithoutDynamicExpressions {
		maxExpression = nil
	}

	hasMax := false
	maxVar := ""

	switch {
	case maxExpression != nil:
		maxVar = ctx.exprVars.getExprVar(*maxExpression, desc.Limit)
		hasMax = true
	case desc.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0:
		maxVar = fmt.Sprintf("%d", desc.Limit)
		hasMax = true
	default:
		maxVar = "0"
	}

	ctx.appendCode(indent, "blen := len(buf)\n")
	ctx.appendCode(indent, "if blen == 0 || buf[blen-1] == 0x00 {\n")
	errCode := errCodeBitlistNotTerminated
	ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	if hasMax {
		bitsPkgName := ctx.typePrinter.AddImport("math/bits", "bits")
		ctx.appendCode(indent, "bitCount := uint64(blen-1)*8 + uint64(%s.Len8(buf[blen-1])) - 1\n", bitsPkgName)
		errCode := fmt.Sprintf("sszutils.ErrBitlistLengthFn(bitCount, %s)", uintLitArg(maxVar))
		ctx.appendCode(indent, "if bitCount > %s {\n\treturn %s\n}\n", maxVar, typePath.getErrorWith(errCode))
	}

	valueVar := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		valueVar = fmt.Sprintf("(*%s)", varName)
	}
	if desc.Kind != reflect.Array {
		ctx.appendCode(indent, "%s = sszutils.ExpandSlice(%s, blen)\n", valueVar, valueVar)
	}
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		ctx.appendCode(indent, "copy(%s[:], buf)\n", valueVar)
	} else {
		// A named uint8 element is viewed as a byte without copying.
		ctx.appendCode(indent, "copy(sszutils.ByteSlice(%s[:]), buf)\n", valueVar)
	}

	return nil
}

// unmarshalUnion generates unmarshal code for SSZ union types.
func (ctx *unmarshalContext) unmarshalUnion(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// Read selector
	errCode := "sszutils.ErrUnionSelectorEOFFn()"
	ctx.appendCode(indent, "if len(buf) < 1 {\n\treturn %s\n}\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "selector := buf[0]\n")
	ctx.appendCode(indent, "%s.Variant = selector\n", varName)
	ctx.appendCode(indent, "switch selector {\n")

	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
		// The None option carries no value, so its region is the bare selector byte.
		ctx.appendCode(indent, "case 0:\n")
		trailErr := typePath.getErrorWith("sszutils.ErrTrailingDataFn(len(buf) - 1)")
		ctx.appendCode(indent, "\tif len(buf) > 1 {\n\t\treturn %s\n\t}\n", trailErr)
		ctx.appendCode(indent, "\t%s.Data = nil\n", varName)
	}

	variants := make([]int, 0, len(desc.UnionVariants))
	for variant := range desc.UnionVariants {
		variants = append(variants, int(variant))
	}
	slices.Sort(variants)

	for _, variant := range variants {
		variantDesc := desc.UnionVariants[uint8(variant)]
		variantType := ctx.typePrinter.TypeString(variantDesc)
		ctx.appendCode(indent, "case %d:\n", variant)

		childTypePath := typePath.append(fmt.Sprintf("[v:%d]", variant))

		// Check that buf has enough bytes for the selector plus the variant value.
		// A fixed-size variant occupies exactly 1+variantSize bytes of the union
		// region, so any extra bytes are trailing data and must be rejected
		// (matching the reflection and streaming-decoder paths).
		// A variant whose width comes purely from a spec expression carries a
		// static size of 0, so the check is keyed on the expression as well.
		elemSize := variantDesc.Size
		hasSizeExpr := variantDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions
		if variantDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 && (elemSize > 0 || hasSizeExpr) {
			// When the variant's serialized size comes from a spec expression, its
			// byte length is resolved at runtime and must not be baked to the
			// static default: doing so under-/over-reads the union region for any
			// preset whose resolved size differs from the static fallback. Compute
			// the runtime size the same way the size/marshal paths do.
			// The size is compared against a widened length, and reported in
			// the same domain, so a declaration past the target's int range
			// neither narrows the check nor the figure the error carries.
			var sizeExpr string
			if hasSizeExpr {
				sizeVar, serr := ctx.staticSizeVars.getStaticSizeVar(variantDesc)
				if serr != nil {
					return serr
				}
				sizeExpr = fmt.Sprintf("1 + int(%s)", sizeVar)
			} else {
				sizeExpr = fmt.Sprintf("%d", 1+elemSize)
			}
			trailExpr := fmt.Sprintf("len(buf) - (%s)", sizeExpr)
			if bigLiteral(sizeExpr) {
				trailExpr = lenMinusExpr("len(buf)", sizeExpr)
			}
			eofErr := childTypePath.getErrorWith(fmt.Sprintf("sszutils.ErrUnionVariantEOFFn(len(buf), %s)", uintLitArg(sizeExpr)))
			trailErr := childTypePath.getErrorWith(fmt.Sprintf("sszutils.ErrTrailingDataFn(%s)", trailExpr))
			ctx.appendExactLenCheck(indent+1, sizeExpr, "len(buf)", eofErr, trailErr)
		}

		valVar := ctx.getValVar()
		ctx.appendCode(indent, "\tvar %s %s\n", valVar, variantType)
		// A pointer variant is written through by the element codec, so it must
		// be allocated first (optionals manage their own allocation).
		if variantDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && variantDesc.SszType != ssztypes.SszOptionalType && variantDesc.SszType != ssztypes.SszOptionalListType {
			ctx.appendCode(indent+1, "%s = new(%s)\n", valVar, ctx.typePrinter.InnerTypeString(variantDesc))
		}
		ctx.appendCode(indent, "\tbuf := buf[1:]\n")
		if err := ctx.unmarshalType(variantDesc, valVar, childTypePath, indent+1, false, true); err != nil {
			return err
		}
		ctx.appendCode(indent, "\t%s.Data = %s\n", varName, valVar)
	}

	ctx.appendCode(indent, "default:\n")
	errCode = errCodeInvalidUnionVariant
	ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	return nil
}
