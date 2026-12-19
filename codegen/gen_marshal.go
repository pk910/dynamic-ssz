// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package codegen

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/pk910/dynamic-ssz/ssztypes"
)

// maxStoredByteVector is the largest byte array that generated marshal and
// unmarshal code copies as one value; up to this size the copy is no slower
// than a call to the runtime's copy routine on amd64 with every supported Go
// version, while a larger one loads slower on the older ones.
const maxStoredByteVector = 256

// marshalContext contains the state and utilities for generating marshal methods.
//
// This context structure maintains the necessary state during the marshal code generation
// process, including code building utilities, type formatting, and options that control
// the generation behavior.
//
// Fields:
//   - appendCode: Function to append formatted code with proper indentation
//   - typePrinter: Type name formatter and import tracker
//   - options: Code generation options controlling output behavior
//   - usedDynSpecs: Flag tracking whether generated code uses dynamic SSZ functionality
type marshalContext struct {
	appendCode     func(indent int, code string, args ...any)
	typePrinter    *TypePrinter
	options        *CodeGeneratorOptions
	usedDynSpecs   bool
	usedZeroBytes  bool
	indexCounter   int
	exprVars       *exprVarGenerator
	staticSizeVars *staticSizeVarGenerator
	recursion      *recursionBound
	// depthAware is set while emitting a type that lies on a recursive cycle,
	// where the body runs inside a depth-carrying method and can pass the depth
	// on to a cyclic child.
	depthAware bool
}

// generateMarshal generates marshal methods for a specific type.
//
// This function creates the complete set of marshal methods for a type, including:
//   - MarshalSSZDyn for dynamic specification support
//   - MarshalSSZTo for static/legacy compatibility
//   - MarshalSSZ for legacy fastssz compatibility (if requested)
//
// The generated methods handle SSZ encoding according to the type's descriptor,
// supporting both static and dynamic sizing, nested types, and performance
// optimizations through fastssz delegation where appropriate.
//
// Parameters:
//   - rootTypeDesc: Type descriptor containing complete SSZ encoding metadata
//   - codeBuilder: String builder to append generated method code to
//   - typePrinter: Type formatter for handling imports and type names
//   - viewName: Name of the view type for function name postfix (empty string for data type)
//   - options: Generation options controlling which methods to create
//
// Returns:
//   - error: An error if code generation fails
func generateMarshal(rootTypeDesc *ssztypes.TypeDescriptor, codeBuilder *strings.Builder, typePrinter *TypePrinter, viewName string, options *CodeGeneratorOptions, set *specSetGenerator) error {
	codeBuf := strings.Builder{}
	ctx := &marshalContext{
		appendCode: func(indent int, code string, args ...any) {
			if len(args) > 0 {
				code = fmt.Sprintf(code, args...)
			}
			codeBuf.WriteString(indentStr(code, indent))
		},
		typePrinter: typePrinter,
		options:     options,
		exprVars:    newExprVarGenerator("expr", set),
	}
	ctx.recursion = newRecursionBound(rootTypeDesc, options)
	ctx.depthAware = ctx.recursion.threads(rootTypeDesc)
	ctx.staticSizeVars = newStaticSizeVarGenerator(typePrinter, options, ctx.exprVars)

	ctx.exprVars.retVars = "dst, err"

	// Generate main function signature
	typeName := typePrinter.TypeString(rootTypeDesc)

	// Generate marshaling code
	if err := ctx.marshalType(rootTypeDesc, "t", typePathList{}, 0, true); err != nil {
		return err
	}

	if ctx.exprVars.used {
		ctx.usedDynSpecs = true
	}

	genDynamicFn := !options.WithoutDynamicExpressions || viewName != ""
	genStaticFn := (options.WithoutDynamicExpressions || options.CreateLegacyFn) && viewName == ""
	genLegacyFn := options.CreateLegacyFn && viewName == ""

	// A static method takes no spec value: the type keeps the one it was
	// given unless this code needs one.
	if genDynamicFn && !genStaticFn && viewName == "" {
		if ctx.usedDynSpecs {
			options.staticMethods &^= ssztypes.SszCompatFlagFastsszBufferMarshaler
		}
		genStaticFn = options.staticMethods&ssztypes.SszCompatFlagFastsszBufferMarshaler != 0
	}

	if genLegacyFn {
		dynsszAlias := typePrinter.AddImport("github.com/pk910/dynamic-ssz", "dynssz")
		appendCode(codeBuilder, 0, "// MarshalSSZ marshals the %s to SSZ-encoded bytes.\n", typeName)
		appendCode(codeBuilder, 0, "func (t %s) MarshalSSZ() ([]byte, error) {\n", typeName)
		appendCode(codeBuilder, 1, "return %s.GetGlobalDynSsz().MarshalSSZ(t)\n", dynsszAlias)
		appendCode(codeBuilder, 0, "}\n\n")
	}

	if genStaticFn {
		if !ctx.usedDynSpecs {
			appendCode(codeBuilder, 0, "// MarshalSSZTo marshals the %s to SSZ-encoded bytes, appending to the provided buffer.\n", typeName)
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, "MarshalSSZTo", "buf []byte", "buf", "dst []byte, err error", depthFailNilErr(ctx.recursion), false)
			appendCode(codeBuilder, 1, "dst = buf\n")
			appendCode(codeBuilder, 1, ctx.exprVars.getCode())
			appendCode(codeBuilder, 1, ctx.staticSizeVars.getCode())
			if ctx.usedZeroBytes {
				appendCode(codeBuilder, 1, "zeroBytes := sszutils.ZeroBytes()\n")
			}
			appendCode(codeBuilder, 1, codeBuf.String())
			appendCode(codeBuilder, 1, "return dst, nil\n")
			appendCode(codeBuilder, 0, "}\n\n")
		} else {
			dynsszAlias := typePrinter.AddImport("github.com/pk910/dynamic-ssz", "dynssz")
			appendCode(codeBuilder, 0, "// MarshalSSZTo marshals the %s to SSZ-encoded bytes, appending to the provided buffer.\n", typeName)
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, "MarshalSSZTo", "buf []byte", "buf", "dst []byte, err error", depthFailNilErr(ctx.recursion), false)
			appendCode(codeBuilder, 1, "return t.%s(%s.GetGlobalDynSsz(), buf%s)\n", depthForwardName("MarshalSSZDyn", ctx.depthAware), dynsszAlias, depthForwardArg(ctx.depthAware))
			appendCode(codeBuilder, 0, "}\n\n")
		}
	}

	if genDynamicFn {
		fnName := "MarshalSSZDyn"
		if viewName != "" {
			fnName = fmt.Sprintf("marshalSSZView_%s", viewName)
		}
		if ctx.usedDynSpecs || viewName != "" || !genStaticFn {
			if viewName == "" {
				appendCode(codeBuilder, 0, "// MarshalSSZDyn marshals the %s to SSZ-encoded bytes using dynamic specifications.\n", typeName)
			}
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, fnName, "ds sszutils.DynamicSpecs, buf []byte", "ds, buf", "dst []byte, err error", depthFailNilErr(ctx.recursion), false)
			appendCode(codeBuilder, 1, "dst = buf\n")
			appendCode(codeBuilder, 1, ctx.exprVars.getCode())
			appendCode(codeBuilder, 1, ctx.staticSizeVars.getCode())
			if ctx.usedZeroBytes {
				appendCode(codeBuilder, 1, "zeroBytes := sszutils.ZeroBytes()\n")
			}
			appendCode(codeBuilder, 1, codeBuf.String())
			appendCode(codeBuilder, 1, "return dst, nil\n")
			appendCode(codeBuilder, 0, "}\n\n")
		} else {
			if viewName == "" {
				appendCode(codeBuilder, 0, "// MarshalSSZDyn marshals the %s to SSZ-encoded bytes using dynamic specifications.\n", typeName)
			}
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, fnName, "ds sszutils.DynamicSpecs, buf []byte", "ds, buf", "dst []byte, err error", depthFailNilErr(ctx.recursion), true)
			appendCode(codeBuilder, 1, "return t.%s(buf%s)\n", depthForwardName("MarshalSSZTo", ctx.depthAware), depthForwardArg(ctx.depthAware))
			appendCode(codeBuilder, 0, "}\n\n")
		}
	}

	return nil
}

// getPtrPrefix returns & for types that are heavy to copy
func (ctx *marshalContext) getPtrPrefix(desc *ssztypes.TypeDescriptor) string {
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		return ""
	}
	if desc.Kind == reflect.Array {
		return "&"
	}
	if desc.Kind == reflect.Struct {
		// use pointer to struct to avoid copying
		return "&"
	}
	return ""
}

// getValueVar returns the variable name for the value of a type, dereferencing pointer types and converting to the target type if needed
func (ctx *marshalContext) getValueVar(desc *ssztypes.TypeDescriptor, varName, targetType string) string {
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime == 0 {
		varName = fmt.Sprintf("*%s", varName)
	}

	if targetType != "" && ctx.typePrinter.InnerTypeString(desc) != targetType {
		varName = fmt.Sprintf("%s(%s)", targetType, varName)
	}

	return varName
}

// getIndexVar returns a unique index variable name
func (ctx *marshalContext) getIndexVar() (string, func()) {
	ctx.indexCounter++
	thisIndex := ctx.indexCounter
	return fmt.Sprintf("idx%d", thisIndex), func() {
		ctx.indexCounter = thisIndex - 1
	}
}

// isInlineable checks if a type can be inlined directly into the hash tree root code
func (ctx *marshalContext) isInlineable(desc *ssztypes.TypeDescriptor) bool {
	if desc.SszType == ssztypes.SszBoolType || desc.SszType == ssztypes.SszUint8Type || desc.SszType == ssztypes.SszUint16Type || desc.SszType == ssztypes.SszUint32Type || desc.SszType == ssztypes.SszUint64Type || desc.SszType == ssztypes.SszInt8Type || desc.SszType == ssztypes.SszInt16Type || desc.SszType == ssztypes.SszInt32Type || desc.SszType == ssztypes.SszInt64Type || desc.SszType == ssztypes.SszFloat32Type || desc.SszType == ssztypes.SszFloat64Type {
		return true
	}

	if desc.SszType == ssztypes.SszVectorType || desc.SszType == ssztypes.SszListType {
		return desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0
	}

	return false
}

// marshalType generates marshal code for any SSZ type, delegating to specific marshalers.
func (ctx *marshalContext) marshalType(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, isRoot bool) error {
	if indent > maxEmitNesting {
		return errEmitNesting(ctx.typePrinter, desc)
	}

	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && desc.SszType != ssztypes.SszOptionalType && desc.SszType != ssztypes.SszOptionalListType {
		if strings.ContainsAny(varName, ".[") {
			// A pointer reached through a selector or index is localized first so
			// the nil fill-in stays in this method and never writes into the
			// caller's value. A bare identifier is already a local.
			local := localizedVarName(varName, indent)
			ctx.appendCode(indent, "%s := %s\n", local, varName)
			varName = local
		}
		ctx.appendCode(indent, "if %s == nil {\n\t%s = new(%s)\n}\n", varName, varName, ctx.typePrinter.InnerTypeString(desc))
	}

	// Handle types that have generated methods we can call. A static method
	// baked its size and limit tags in and enforces them, so a child with a
	// spec expression anywhere below it is reached through a spec-aware one.
	hasSpecExpr := desc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0 && !ctx.options.WithoutDynamicExpressions
	isFastsszMarshaler := desc.SszCompatFlags&(ssztypes.SszCompatFlagFastsszBufferMarshaler|ssztypes.SszCompatFlagFastsszValueMarshaler) != 0
	// Under WithoutDynamicExpressions the generated buffer code must be fully
	// static and must never call a *Dyn method. A child exposing a static
	// MarshalSSZTo (every dynssz-generated child in this mode, plus external
	// fastssz types) is reached through that static method even when fastssz
	// delegation is otherwise disabled, because the dynamic path is forbidden.
	useFastSsz := isFastsszMarshaler && !hasSpecExpr && (!ctx.options.NoFastSsz || ctx.options.WithoutDynamicExpressions)
	if desc.SszType == ssztypes.SszCustomType {
		// A custom type has no structure to inline: it is reached through its
		// spec-aware methods when it has them and dynamic calls are allowed,
		// otherwise through its static ones.
		useFastSsz = desc.SszCompatFlags&(ssztypes.SszCompatFlagDynamicMarshaler|ssztypes.SszCompatFlagDynamicEncoder) == 0 ||
			(ctx.options.WithoutDynamicExpressions && isFastsszMarshaler)
	}

	isView := desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if !isRoot && isView {
		if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewMarshaler != 0 {
			viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZDynView")
			ctx.appendCode(indent, "if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
			ctx.appendCode(indent+1, "if dst, err = viewFn(ds, dst); err != nil {\n\treturn nil, err\n}\n")
			ctx.appendCode(indent, "} else {\n\treturn nil, sszutils.ErrNotImplemented\n}\n")
			ctx.usedDynSpecs = true
			return nil
		}

		if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewEncoder != 0 {
			ctx.appendCode(indent, "enc := sszutils.NewBufferEncoder(dst)\n")
			viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZEncoderView")
			ctx.appendCode(indent, "if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
			ctx.appendCode(indent+1, "if err = viewFn(ds, enc); err != nil {\n\treturn nil, err\n}\n")
			ctx.appendCode(indent, "} else {\n\treturn nil, sszutils.ErrNotImplemented\n}\n")
			ctx.appendCode(indent, "dst = enc.GetBuffer()\n")
			ctx.usedDynSpecs = true
			return nil
		}
	}

	if useFastSsz && !isRoot && !isView {
		if desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszBufferMarshaler == 0 {
			// A type that only marshals into a buffer of its own is appended to
			// the destination, which costs an allocation and a copy.
			ctx.appendCode(indent, "if data, err := %s.MarshalSSZ(); err != nil {\n", varName)
			ctx.appendCode(indent+1, "return nil, %s\n", typePath.getErrorWith("err"))
			ctx.appendCode(indent, "} else {\n\tdst = append(dst, data...)\n}\n")
			return nil
		}
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZTo")
		ctx.appendCode(indent, "if dst, err = %s.%s(dst%s); err != nil {\n", varName, fn, arg)
		ctx.appendCode(indent+1, "return nil, %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "}\n")
		return nil
	}

	// Under WithoutDynamicExpressions the static buffer path must never call a
	// *Dyn method. Instead of delegating, the type is inlined by falling through
	// to the structural switch below (its layout is walked directly). Types that
	// have no traversable structure — custom types and shallow-delegated external
	// types — cannot be inlined, so they are rejected with a clear error.
	switch {
	case ctx.options.WithoutDynamicExpressions && !isRoot && !isView &&
		desc.SszCompatFlags&(ssztypes.SszCompatFlagDynamicMarshaler|ssztypes.SszCompatFlagDynamicEncoder) != 0:
		if desc.SszType == ssztypes.SszCustomType || isShallowDelegatedDescriptor(desc) {
			return fmt.Errorf("cannot generate static marshaler for %s under without-dynamic-expressions: it provides only dynamic (spec-aware) SSZ methods and has no static MarshalSSZTo or inlinable structure; add it to the generation set or provide a static marshaler", ctx.typePrinter.TypeString(desc))
		}
		// fall through: inline the type's structure via the switch below
	case desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicMarshaler != 0 && !isRoot && !isView:
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZDyn")
		ctx.appendCode(indent, "if dst, err = %s.%s(ds, dst%s); err != nil {\n", varName, fn, arg)
		ctx.appendCode(indent+1, "return nil, %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "}\n")
		ctx.usedDynSpecs = true
		return nil
	case desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicEncoder != 0 && !isRoot && !isView:
		ctx.appendCode(indent, "enc := sszutils.NewBufferEncoder(dst)\n")
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZEncoder")
		ctx.appendCode(indent, "if err = %s.%s(ds, enc%s); err != nil {\n", varName, fn, arg)
		ctx.appendCode(indent+1, "return nil, %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "}\n")
		ctx.appendCode(indent, "dst = enc.GetBuffer()\n")
		ctx.usedDynSpecs = true
		return nil
	}

	// A cycle member reached without delegation is inlined here, so the level
	// it counts is charged inline (see emitInlineDepthCharge).
	emitInlineDepthCharge(ctx.depthAware, isRoot, isView, ctx.recursion, desc, ctx.appendCode, indent, depthFailNilErr(ctx.recursion))

	switch desc.SszType {
	case ssztypes.SszBoolType:
		ctx.appendCode(indent,
			"dst = sszutils.MarshalBool(dst, %s)\n",
			ctx.getValueVar(desc, varName, "bool"),
		)
	case ssztypes.SszUint8Type:
		ctx.appendCode(indent,
			"dst = append(dst, %s)\n",
			ctx.getValueVar(desc, varName, "byte"),
		)
	case ssztypes.SszUint16Type:
		ctx.appendCode(indent,
			"dst = %s.LittleEndian.AppendUint16(dst, %s)\n",
			ctx.typePrinter.AddImport("encoding/binary", "binary"),
			ctx.getValueVar(desc, varName, "uint16"),
		)
	case ssztypes.SszUint32Type:
		ctx.appendCode(indent,
			"dst = %s.LittleEndian.AppendUint32(dst, %s)\n",
			ctx.typePrinter.AddImport("encoding/binary", "binary"),
			ctx.getValueVar(desc, varName, "uint32"),
		)
	case ssztypes.SszUint64Type:
		valueVar := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0 {
			valueVar = fmt.Sprintf("%s.Unix()", varName)
		}
		ctx.appendCode(indent,
			"dst = %s.LittleEndian.AppendUint64(dst, %s)\n",
			ctx.typePrinter.AddImport("encoding/binary", "binary"),
			ctx.getValueVar(desc, valueVar, "uint64"),
		)

	case ssztypes.SszTypeWrapperType:
		ctx.appendCode(indent, "{\n")
		valVar := "t"
		fieldName := getTypeWrapperFieldName(desc)
		if fieldName == "" {
			return fmt.Errorf("could not determine data field name for wrapper descriptor")
		}
		if ctx.isInlineable(desc.ElemDesc) {
			valVar = fmt.Sprintf("%s.%s", varName, fieldName)
		} else {
			ctx.appendCode(indent, "\tt := %s%s.%s\n", ctx.getPtrPrefix(desc.ElemDesc), varName, fieldName)
		}
		if err := ctx.marshalType(desc.ElemDesc, valVar, typePath, indent+1, false); err != nil {
			return err
		}
		ctx.appendCode(indent, "}\n")

	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		return ctx.marshalContainer(desc, varName, typePath, indent)

	case ssztypes.SszVectorType, ssztypes.SszBitvectorType, ssztypes.SszUint128Type, ssztypes.SszUint256Type:
		return ctx.marshalVector(desc, varName, typePath, indent)

	case ssztypes.SszListType, ssztypes.SszProgressiveListType:
		return ctx.marshalList(desc, varName, typePath, indent)

	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType:
		return ctx.marshalBitlist(desc, varName, typePath, indent)

	case ssztypes.SszUnionType, ssztypes.SszCompatibleUnionType:
		return ctx.marshalUnion(desc, varName, typePath, indent)

	case ssztypes.SszCustomType:
		ctx.appendCode(indent, "return nil, %s\n", typePath.getErrorWith(errCodeCustomTypeNotSupported))

	// extended types
	case ssztypes.SszInt8Type:
		ctx.appendCode(indent,
			"dst = append(dst, %s)\n",
			ctx.getValueVar(desc, varName, "byte"),
		)
	case ssztypes.SszInt16Type:
		ctx.appendCode(indent,
			"dst = %s.LittleEndian.AppendUint16(dst, %s)\n",
			ctx.typePrinter.AddImport("encoding/binary", "binary"),
			ctx.getValueVar(desc, varName, "uint16"),
		)
	case ssztypes.SszInt32Type:
		ctx.appendCode(indent,
			"dst = %s.LittleEndian.AppendUint32(dst, %s)\n",
			ctx.typePrinter.AddImport("encoding/binary", "binary"),
			ctx.getValueVar(desc, varName, "uint32"),
		)
	case ssztypes.SszInt64Type:
		ctx.appendCode(indent,
			"dst = %s.LittleEndian.AppendUint64(dst, %s)\n",
			ctx.typePrinter.AddImport("encoding/binary", "binary"),
			ctx.getValueVar(desc, varName, "uint64"),
		)
	case ssztypes.SszFloat32Type:
		mathImport := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent,
			"dst = %s.LittleEndian.AppendUint32(dst, %s.Float32bits(%s))\n",
			ctx.typePrinter.AddImport("encoding/binary", "binary"),
			mathImport,
			ctx.getValueVar(desc, varName, "float32"),
		)
	case ssztypes.SszFloat64Type:
		mathImport := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent,
			"dst = %s.LittleEndian.AppendUint64(dst, %s.Float64bits(%s))\n",
			ctx.typePrinter.AddImport("encoding/binary", "binary"),
			mathImport,
			ctx.getValueVar(desc, varName, "float64"),
		)
	case ssztypes.SszOptionalType:
		return ctx.marshalOptional(desc, varName, typePath, indent)
	case ssztypes.SszOptionalListType:
		return ctx.marshalOptionalList(desc, varName, typePath, indent)
	case ssztypes.SszBigIntType:
		return ctx.marshalBigInt(desc, varName, typePath, indent)

	default:
		return fmt.Errorf("unsupported SSZ type: %v", desc.SszType)
	}

	return nil
}

// marshalOptional generates marshal code for SSZ optional types.
func (ctx *marshalContext) marshalOptional(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	ctx.appendCode(indent, "if %s == nil {\n", varName)
	ctx.appendCode(indent+1, "dst = sszutils.MarshalBool(dst, false)\n")
	ctx.appendCode(indent, "} else {\n")
	ctx.appendCode(indent+1, "dst = sszutils.MarshalBool(dst, true)\n")
	innerVarName := fmt.Sprintf("(*%s)", varName)
	if err := ctx.marshalType(desc.ElemDesc, innerVarName, typePath, indent+1, false); err != nil {
		return err
	}
	ctx.appendCode(indent, "}\n")
	return nil
}

// marshalOptionalList generates marshal code for optional-list (canonical List[T, 1]).
//
// nil → empty list (no bytes); non-nil → single-element list. When the element
// is dynamic, a 4-byte offset (=4) precedes the element bytes.
func (ctx *marshalContext) marshalOptionalList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// A delegate's sizer is only known at run time; a present element of
	// zero size would be indistinguishable from an absent one.
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 &&
		desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
		sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
		if err != nil {
			return err
		}
		ctx.appendCode(indent, "if %s == 0 {\n\treturn nil, %s\n}\n", sizeVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "optional-list element size resolved to 0")`))
	}
	ctx.appendCode(indent, "if %s != nil {\n", varName)
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
		binaryPkg := ctx.typePrinter.AddImport("encoding/binary", "binary")
		ctx.appendCode(indent+1, "dst = %s.LittleEndian.AppendUint32(dst, 4)\n", binaryPkg)
	}
	innerVarName := fmt.Sprintf("(*%s)", varName)
	if err := ctx.marshalType(desc.ElemDesc, innerVarName, typePath.append("[0]"), indent+1, false); err != nil {
		return err
	}
	ctx.appendCode(indent, "}\n")
	return nil
}

// marshalBigInt generates marshal code for SSZ big int types.
func (ctx *marshalContext) marshalBigInt(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// Enforce the ssz-max (payload = sign byte + magnitude), whether it is
	// stated statically or resolved from the spec.
	if limit := bigIntLimit(desc, ctx.exprVars, ctx.options); limit != "" {
		errCode := fmt.Sprintf("sszutils.NewSszErrorf(sszutils.ErrListTooBig, \"big.Int payload length %%d exceeds maximum %%d\", uint64(1+len(%s.Bytes())), %s)", varName, uintLitArg(limit))
		ctx.appendCode(indent, "if uint64(1+len(%s.Bytes())) > %s {\n\treturn nil, %s\n}\n", varName, limit, typePath.getErrorWith(errCode))
	}
	// sign byte (0 = non-negative, 1 = negative) followed by the big-endian magnitude
	ctx.appendCode(indent, "if %s.Sign() < 0 {\n\tdst = append(dst, 1)\n} else {\n\tdst = append(dst, 0)\n}\n", varName)
	ctx.appendCode(indent, "dst = append(dst, %s.Bytes()...)\n", varName)
	return nil
}

// marshalContainer generates marshal code for SSZ container (struct) types.
func (ctx *marshalContext) marshalContainer(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	hasDynamic := false
	staticSize := 0
	for _, field := range desc.ContainerDesc.Fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			hasDynamic = true
			staticSize += 4
		} else if field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr == 0 || ctx.options.WithoutDynamicExpressions {
			staticSize += int(field.Type.Size)
		}
	}

	// The fixed section holds the offset positions written below, so a section
	// the target's int cannot address is refused before any of them is formed.
	platformGuard(ctx.appendCode, indent, ctx.typePrinter, uint64(staticSize), false, "return nil, "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"container size\", uint64(%d))", staticSize)))

	if hasDynamic {
		ctx.appendCode(indent, "dstlen := len(dst)\n")
	}

	offsetExprs := map[int]string{
		-2: "dstlen",
	}
	offsetGroup := -2
	offsetGroupDiff := 0
	offsetGroupBytes := 0
	appendOffsetBytes := func(count int) {
		switch {
		case count > 1024:
			ctx.appendCode(indent, "dst = sszutils.AppendZeroPadding(dst, %d)\n", count)
		case count == 4:
			ctx.appendCode(indent, "dst = append(dst, 0, 0, 0, 0)\n")
		case count == 8:
			ctx.appendCode(indent, "dst = append(dst, 0, 0, 0, 0, 0, 0, 0, 0)\n")
		case count > 0:
			ctx.appendCode(indent, "dst = append(dst, zeroBytes[:%d]...)\n", count)
			ctx.usedZeroBytes = true
		default:
			return
		}
	}

	// Write offsets for dynamic fields. A run of two or more consecutive
	// stored fields and offsets with a stored field among them extends the
	// buffer once: every value is stored at its own offset, and an offset is
	// left as it is for its dynamic field to write. The fields up to storedEnd
	// are such a run, and storedOff is the offset of the next one in it.
	storedEnd, storedOff := 0, 0
	for idx, field := range desc.ContainerDesc.Fields {
		isDynamic := field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0
		if idx >= storedEnd {
			if end, size, offsets := storedRun(desc.ContainerDesc.Fields, idx, varName, ctx.depthAware, ctx.recursion); end > idx {
				if offsetGroup == -1 && offsets {
					// The offsets of the run are positions from its start.
					offsetGroup = idx
					offsetGroupDiff = 0
					offsetExprs[idx] = fmt.Sprintf("offset%d", idx)
					ctx.appendCode(indent, "offset%d := len(dst)\n", idx)
				}
				ctx.appendCode(indent, "{ // Static Fields #%d to #%d\n", idx, end-1)
				ctx.appendCode(indent+1, "dst = sszutils.ExtendBytes(dst, %d)\n", size)
				ctx.appendCode(indent+1, "b := (*[%d]byte)(dst[len(dst)-%d:])\n", size, size)
				storedEnd, storedOff = end, 0
			}
		}

		switch {
		case isDynamic && idx < storedEnd:
			ctx.appendCode(indent+1, "// Offset Field #%d '%s'\n", idx, field.Name)
			if offsetGroupDiff > 0 {
				offsetExprs[idx] = fmt.Sprintf("%s+%s", offsetExprs[offsetGroup], posLit(offsetGroupDiff))
			} else {
				offsetExprs[idx] = offsetExprs[offsetGroup]
			}
			offsetGroupDiff += 4
			storedOff += 4
		case isDynamic:
			ctx.appendCode(indent, "// Offset Field #%d '%s'\n", idx, field.Name)
			if offsetGroup != -1 {
				offsetGroupBytes += 4
				if offsetGroupDiff > 0 {
					offsetExprs[idx] = fmt.Sprintf("%s+%s", offsetExprs[offsetGroup], posLit(offsetGroupDiff))
				} else {
					offsetExprs[idx] = offsetExprs[offsetGroup]
				}
				offsetGroupDiff += 4
			} else {
				offsetGroup = idx
				offsetGroupDiff = 4
				offsetGroupBytes = 4
				offsetExprs[idx] = fmt.Sprintf("offset%d", idx)
				ctx.appendCode(indent, "offset%d := len(dst)\n", idx)
			}
		case idx < storedEnd:
			ctx.appendCode(indent+1, "// Field #%d '%s'\n", idx, field.Name)
			storeField(ctx.appendCode, ctx.typePrinter, ctx.getValueVar(field.Type, fmt.Sprintf("%s.%s", varName, field.Name), storedTarget(field.Type)), field.Type, storedOff, indent+1)
			offsetGroupDiff += int(field.Type.Size)
			storedOff += int(field.Type.Size)
		default:
			if offsetGroup != -1 {
				appendOffsetBytes(offsetGroupBytes)
				offsetGroupBytes = 0
				if field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
					offsetGroup = -1
				} else {
					offsetGroupDiff += int(field.Type.Size)
				}
			}

			// Marshal fixed fields
			ctx.appendCode(indent, "{ // Static Field #%d '%s'\n", idx, field.Name)
			valVar := "t"
			if ctx.isInlineable(field.Type) {
				valVar = fmt.Sprintf("%s.%s", varName, field.Name)
			} else {
				ctx.appendCode(indent, "\tt := %s%s.%s\n", ctx.getPtrPrefix(field.Type), varName, field.Name)
			}

			if err := ctx.marshalType(field.Type, valVar, typePath.append(field.Name), indent+1, false); err != nil {
				return err
			}
			ctx.appendCode(indent, "}\n")
		}
		if idx == storedEnd-1 {
			ctx.appendCode(indent, "}\n")
		}
	}

	appendOffsetBytes(offsetGroupBytes)

	// Marshal dynamic fields
	for idx, field := range desc.ContainerDesc.Fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			continue
		}

		ctx.appendCode(indent, "{ // Dynamic Field #%d '%s'\n", idx, field.Name)
		binaryPkgName := ctx.typePrinter.AddImport("encoding/binary", "binary")
		mathPkgName := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent, "\tif off := uint64(len(dst)) - uint64(dstlen); off > %s.MaxUint32 {\n", mathPkgName)
		ctx.appendCode(indent, "\t\treturn nil, sszutils.ErrOffsetOverflowFn(off)\n")
		ctx.appendCode(indent, "\t} else {\n")
		ctx.appendCode(indent, "\t\t%s.LittleEndian.PutUint32(dst[%s:], uint32(off))\n", binaryPkgName, offsetExprs[idx])
		ctx.appendCode(indent, "\t}\n")
		valVar := "t"
		if ctx.isInlineable(field.Type) {
			valVar = fmt.Sprintf("%s.%s", varName, field.Name)
		} else {
			ctx.appendCode(indent, "\tt := %s%s.%s\n", ctx.getPtrPrefix(field.Type), varName, field.Name)
		}
		if err := ctx.marshalType(field.Type, valVar, typePath.append(field.Name), indent+1, false); err != nil {
			return err
		}
		ctx.appendCode(indent, "}\n")
	}

	return nil
}

// storedRun returns the end and the byte size of the run of container fields
// that starts at field idx, and whether it holds an offset. A run is two or
// more consecutive stored fields and offsets of dynamic fields with a stored
// field among them: its bytes are reserved in one call, every value is stored
// at its own offset and an offset is left to its dynamic field. end is idx
// where no run starts.
func storedRun(fields []ssztypes.FieldDescriptor, idx int, varName string, depthAware bool, recursion *recursionBound) (end, size int, offsets bool) {
	stored := false
	for end = idx; end < len(fields); end++ {
		field := &fields[end]
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			size += 4
			offsets = true
			continue
		}
		if !isStoredField(field.Type, fmt.Sprintf("%s.%s", varName, field.Name), depthAware, recursion) {
			break
		}
		size += int(field.Type.Size)
		stored = true
	}
	if !stored || end-idx < 2 {
		return idx, 0, false
	}
	return end, size, offsets
}

// isStoredField reports whether a container field is a value that storeField
// writes at a fixed offset: a basic value, or a byte vector that is copied as
// one array value, with no pointer to fill in, no method of its own to
// delegate to and no depth to charge. A value whose view names another type
// of the same layout is one too.
func isStoredField(desc *ssztypes.TypeDescriptor, varName string, depthAware bool, recursion *recursionBound) bool {
	if desc.GoTypeFlags&(ssztypes.GoTypeFlagIsPointer|ssztypes.GoTypeFlagIsTime) != 0 ||
		desc.SszCompatFlags != 0 {
		return false
	}
	if depthAware && recursion.countsLevel(desc) {
		return false
	}

	switch desc.SszType {
	case ssztypes.SszBoolType,
		ssztypes.SszUint8Type, ssztypes.SszUint16Type, ssztypes.SszUint32Type, ssztypes.SszUint64Type,
		ssztypes.SszInt8Type, ssztypes.SszInt16Type, ssztypes.SszInt32Type, ssztypes.SszInt64Type,
		ssztypes.SszFloat32Type, ssztypes.SszFloat64Type:
		return true
	case ssztypes.SszVectorType:
		return desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize == 0 && storesByteArray(desc, varName)
	default:
		return false
	}
}

// storedTarget returns the Go type a stored field's value is converted to
// before storeField writes it; a byte vector is stored as it is.
func storedTarget(desc *ssztypes.TypeDescriptor) string {
	switch desc.SszType {
	case ssztypes.SszBoolType:
		return "bool"
	case ssztypes.SszUint8Type, ssztypes.SszInt8Type:
		return typeNameByte
	case ssztypes.SszUint16Type, ssztypes.SszInt16Type:
		return "uint16"
	case ssztypes.SszUint32Type, ssztypes.SszInt32Type:
		return "uint32"
	case ssztypes.SszUint64Type, ssztypes.SszInt64Type:
		return "uint64"
	case ssztypes.SszFloat32Type:
		return "float32"
	case ssztypes.SszFloat64Type:
		return "float64"
	default:
		return ""
	}
}

// storeField generates the store of value, a stored field converted to its
// storedTarget, at offset off of the bytes b that a run reserved, in the
// encoding of its type. The bytes are not cleared, so every one of the value's
// is written.
func storeField(appendCode func(indent int, code string, args ...any), typePrinter *TypePrinter, value string, desc *ssztypes.TypeDescriptor, off, indent int) {
	end := off + int(desc.Size)
	switch desc.SszType {
	case ssztypes.SszVectorType:
		appendCode(indent, "*(*[%d]byte)(b[%d:%d]) = %s\n", desc.Len, off, end, value)
	case ssztypes.SszBoolType:
		appendCode(indent, "if %s {\n\tb[%d] = 1\n} else {\n\tb[%d] = 0\n}\n", value, off, off)
	case ssztypes.SszUint8Type, ssztypes.SszInt8Type:
		appendCode(indent, "b[%d] = %s\n", off, value)
	case ssztypes.SszUint16Type, ssztypes.SszInt16Type:
		appendCode(indent, "%s.LittleEndian.PutUint16(b[%d:%d], %s)\n", typePrinter.AddImport("encoding/binary", "binary"), off, end, value)
	case ssztypes.SszUint32Type, ssztypes.SszInt32Type:
		appendCode(indent, "%s.LittleEndian.PutUint32(b[%d:%d], %s)\n", typePrinter.AddImport("encoding/binary", "binary"), off, end, value)
	case ssztypes.SszFloat32Type:
		appendCode(indent, "%s.LittleEndian.PutUint32(b[%d:%d], %s.Float32bits(%s))\n", typePrinter.AddImport("encoding/binary", "binary"), off, end, typePrinter.AddImport("math", "math"), value)
	case ssztypes.SszFloat64Type:
		appendCode(indent, "%s.LittleEndian.PutUint64(b[%d:%d], %s.Float64bits(%s))\n", typePrinter.AddImport("encoding/binary", "binary"), off, end, typePrinter.AddImport("math", "math"), value)
	default:
		appendCode(indent, "%s.LittleEndian.PutUint64(b[%d:%d], %s)\n", typePrinter.AddImport("encoding/binary", "binary"), off, end, value)
	}
}

// marshalVector generates marshal code for SSZ vector (fixed-size array) types.
func (ctx *marshalContext) marshalVector(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	sizeExpression := desc.SizeExpression
	if ctx.options.WithoutDynamicExpressions {
		sizeExpression = nil
	}

	// limitVar is the uint64-domain resolved size (raw expression or literal);
	// intLimit is its int form for the codec sinks that require one.
	limitVar := ""
	intLimit := ""
	bitlimitVar := ""
	hasLimitVar := false
	if sizeExpression != nil {
		exprVar, lenErr := vectorLenVar(desc, ctx.exprVars, ctx.staticSizeVars, sizeExpression)
		if lenErr != nil {
			return lenErr
		}

		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 {
			bitlimitVar = exprVar
			limitVar = fmt.Sprintf("(%s+7)/8", exprVar)
		} else {
			limitVar = exprVar
		}
		intLimit = fmt.Sprintf("int(%s)", limitVar)

		hasLimitVar = true
	} else {
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 && desc.BitSize > 0 && desc.BitSize%8 != 0 {
			bitlimitVar = fmt.Sprintf("%d", desc.BitSize)
		}
		limitVar = fmt.Sprintf("%d", desc.Len)
		intLimit = intLitStr(limitVar)
		declared, overflow := declaredVectorBytes(desc)
		platformGuard(ctx.appendCode, indent, ctx.typePrinter, declared, overflow, "return nil, "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"vector size\", uint64(%d))", declared)))
	}

	valueVar := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		targetType := ""
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
			targetType = typeNameString
		}
		valueVar = ctx.getValueVar(desc, varName, targetType)
	}

	getValueVar := func(bracketCtx bool, ptrPrefix string) string {
		if bracketCtx {
			return fmt.Sprintf("%s%s", ptrPrefix, valueVar)
		}
		if strings.HasPrefix(valueVar, "*") {
			// The result may be used as an indexing base (e.g. &(*t)[i]), so
			// the &* cancellation shortcut would bind to the wrong expression.
			return fmt.Sprintf("%s(%s)", ptrPrefix, valueVar)
		}
		return fmt.Sprintf("%s%s", ptrPrefix, valueVar)
	}

	lenVar := ""

	switch {
	case desc.Kind != reflect.Array:
		ctx.appendCode(indent, "vlen := len(%s)\n", getValueVar(true, ""))
		ctx.appendCode(indent, "if %s {\n", uintCmpExpr("vlen", ">", limitVar))
		errCode := fmt.Sprintf("sszutils.ErrVectorLengthFn(%s, %s)", varNameVLen, uintLitArg(limitVar))
		ctx.appendCode(indent, "\treturn nil, %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
		lenVar = varNameVLen
	case hasLimitVar:
		// The resolved size is the vector's length. The static ssz-size is only
		// the fallback for when the expression does not resolve, so bounding by
		// it would truncate a vector whose spec value exceeds it. The backing
		// array is what has to hold the result, and it may be larger.
		ctx.appendCode(indent, "if %s {\n", uintCmpExpr(fmt.Sprintf("len(%s)", getValueVar(false, "")), "<", limitVar))
		errCode := fmt.Sprintf("sszutils.ErrVectorSizeExceedsArrayFn(%s, len(%s))", limitVar, getValueVar(false, ""))
		ctx.appendCode(indent, "\treturn nil, %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
		ctx.appendCode(indent, "vlen := %s\n", intLimit)
		lenVar = varNameVLen
	default:
		lenVar = intLimit
	}

	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		// static elements
		switch {
		case desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 || desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0:
			if bitlimitVar != "" {
				// Padding bits only exist when the bit size is not byte-aligned
				// (runtime-checked for expression sizes) and the value occupies
				// the full byte length — shorter values are zero-padded, so
				// their last byte is a data byte, not the boundary byte.
				conds := []string{}
				if lenVar == varNameVLen {
					conds = append(conds, uintCmpExpr(lenVar, "==", limitVar))
				}
				if sizeExpression != nil {
					conds = append(conds, fmt.Sprintf("%s %% 8 != 0", bitlimitVar))
				}
				checkIndent := indent
				if len(conds) > 0 {
					ctx.appendCode(indent, "if %s {\n", strings.Join(conds, " && "))
					checkIndent++
				}
				ctx.appendCode(checkIndent, "paddingMask := uint8((uint16(0xff) << (%s %% 8)) & 0xff)\n", bitlimitVar)
				ctx.appendCode(checkIndent, "if %s[%s-1] & paddingMask != 0 {\n", getValueVar(false, ""), lenVar)
				errCode := errCodeBitvectorPadding
				ctx.appendCode(checkIndent, "\treturn nil, %s\n", typePath.getErrorWith(errCode))
				ctx.appendCode(checkIndent, "}\n")
				if len(conds) > 0 {
					ctx.appendCode(indent, "}\n")
				}
			}
			if src := getValueVar(false, ""); storesByteArray(desc, src) {
				ctx.appendCode(indent, "dst = sszutils.ExtendBytes(dst, %d)\n", desc.Len)
				ctx.appendCode(indent, "*(*[%d]byte)(dst[len(dst)-%d:]) = %s\n", desc.Len, desc.Len, src)
			} else {
				ctx.appendCode(indent, "dst = append(dst, %s[:%s]...)\n", src, lenVar)
			}
		case isBulkUint64Elem(desc.ElemDesc):
			ctx.appendCode(indent, "dst = sszutils.MarshalUint64Slice(dst, %s[:%s])\n", getValueVar(false, ""), lenVar)
		case isBulkBytesElem(desc.ElemDesc):
			// fixed byte-array elements (e.g. []Root) are contiguous: append in one copy
			ctx.appendCode(indent, "dst = sszutils.MarshalFixedBytesSlice(dst, %s[:%s])\n", getValueVar(false, ""), lenVar)
		default:
			indexVar, indexDefer := ctx.getIndexVar()
			defer indexDefer()

			ctx.appendCode(indent, "for %s := range %s {\n", indexVar, lenVar)
			valVar := "t"
			if ctx.isInlineable(desc.ElemDesc) {
				valVar = fmt.Sprintf("%s[%s]", getValueVar(false, ""), indexVar)
			} else {
				ctx.appendCode(indent, "\tt := %s[%s]\n", getValueVar(false, ctx.getPtrPrefix(desc.ElemDesc)), indexVar)
			}
			if err := ctx.marshalType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false); err != nil {
				return err
			}
			ctx.appendCode(indent, "}\n")
			if bitlimitVar != "" {
				fullLen := ""
				if lenVar == varNameVLen {
					fullLen = uintCmpExpr(lenVar, "==", limitVar)
				}
				appendElemPaddingCheck(ctx.appendCode, indent, desc.ElemDesc, getValueVar(false, ""), lenVar, bitlimitVar, sizeExpression != nil, fullLen, "return nil, "+typePath.getErrorWith(errCodeBitvectorPadding))
			}
		}

		if desc.Kind != reflect.Array {
			// append zero padding if we have less items than the limit. The
			// per-element byte size must be the runtime-resolved size when the
			// element itself is dynssz-sized (e.g. a multi-dimensional fixed
			// vector), not the static fallback baked at generation time.
			elemSizeStr, elemIsLiteral, err := ctx.staticSizeVars.elemSizeExpr(desc.ElemDesc)
			if err != nil {
				return err
			}
			ctx.appendCode(indent, "if %s {\n", uintCmpExpr(lenVar, "<", limitVar))
			if _, limErr := strconv.ParseUint(limitVar, 10, 64); limErr == nil && elemIsLiteral {
				ctx.appendCode(indent, "\tdst = sszutils.AppendZeroPadding(dst, (%s-%s)*%s)\n", intLimit, lenVar, intLitStr(elemSizeStr))
			} else {
				// The subtraction runs in uint64 (the size variables are
				// unsigned); the padding is at most the vector's byte size,
				// which is bounded to the SSZ size limit.
				if elemSizeStr == "1" {
					ctx.appendCode(indent, "\tpadding := %s - uint64(%s)\n", limitVar, lenVar)
				} else {
					ctx.appendCode(indent, "\tpadding := (%s - uint64(%s)) * uint64(%s)\n", limitVar, lenVar, elemSizeStr)
				}
				ctx.appendCode(indent, "\tdst = sszutils.AppendZeroPadding(dst, int(padding))\n")
			}
			ctx.appendCode(indent, "}\n")
		}
	} else {
		// dynamic elements
		// reserve space for offsets
		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "dstlen := len(dst)\n")
		ctx.appendCode(indent, "dst = sszutils.AppendZeroPadding(dst, %s*4)\n", intLimit)
		ctx.appendCode(indent, "for %s := range %s {\n", indexVar, lenVar)
		binaryPkgName := ctx.typePrinter.AddImport("encoding/binary", "binary")
		mathPkgName := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent, "\tif off := uint64(len(dst)) - uint64(dstlen); off > %s.MaxUint32 {\n", mathPkgName)
		ctx.appendCode(indent, "\t\treturn nil, sszutils.ErrOffsetOverflowFn(off)\n")
		ctx.appendCode(indent, "\t} else {\n")
		ctx.appendCode(indent, "\t\t%s.LittleEndian.PutUint32(dst[dstlen+(%s*4):], uint32(off))\n", binaryPkgName, indexVar)
		ctx.appendCode(indent, "\t}\n")
		valVar := "t"
		if ctx.isInlineable(desc.ElemDesc) {
			valVar = fmt.Sprintf("%s[%s]", getValueVar(false, ""), indexVar)
		} else {
			ctx.appendCode(indent, "\tt := %s[%s]\n", getValueVar(false, ctx.getPtrPrefix(desc.ElemDesc)), indexVar)
		}
		if err := ctx.marshalType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false); err != nil {
			return err
		}
		ctx.appendCode(indent, "}\n")

		if desc.Kind != reflect.Array {
			// append zero padding if we have less items than the limit. The
			// padding item is a zero value of the element's own Go type (a nil
			// pointer for pointer elements, which the element marshaler handles).
			ctx.appendCode(indent, "if %s {\n", uintCmpExpr(lenVar, "<", limitVar))
			ctx.appendCode(indent, "\tvar zeroItem %s\n", ctx.typePrinter.TypeString(desc.ElemDesc))
			ctx.appendCode(indent, "\tfor %s := %s; %s; %s++ {\n", indexVar, lenVar, uintCmpExpr(indexVar, "<", limitVar), indexVar)
			mathPkgName := ctx.typePrinter.AddImport("math", "math")
			ctx.appendCode(indent, "\t\tif off := uint64(len(dst)) - uint64(dstlen); off > %s.MaxUint32 {\n", mathPkgName)
			ctx.appendCode(indent, "\t\t\treturn nil, sszutils.ErrOffsetOverflowFn(off)\n")
			ctx.appendCode(indent, "\t\t} else {\n")
			ctx.appendCode(indent, "\t\t\t%s.LittleEndian.PutUint32(dst[dstlen+(%s*4):], uint32(off))\n", binaryPkgName, indexVar)
			ctx.appendCode(indent, "\t\t}\n")
			if err := ctx.marshalType(desc.ElemDesc, "zeroItem", typePath.append("[+%d]", indexVar), indent+1, false); err != nil {
				return err
			}
			ctx.appendCode(indent, "\t}\n")
			ctx.appendCode(indent, "}\n")
		}
	}

	return nil
}

// marshalList generates marshal code for SSZ list (variable-size array) types.
func (ctx *marshalContext) marshalList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression
	if ctx.options.WithoutDynamicExpressions {
		maxExpression = nil
	}

	hasMax := false
	// The raw spec expression variable or the untyped limit literal. Length
	// checks compare in uint64 so a limit above the int range never truncates.
	maxVar := ""

	switch {
	case maxExpression != nil:
		exprVar := ctx.exprVars.getExprVar(*maxExpression, desc.Limit)

		hasMax = true
		maxVar = exprVar
	case desc.Limit > 0:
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

	getValueVar := func(bracketCtx bool, ptrPrefix string) string {
		if bracketCtx {
			return fmt.Sprintf("%s%s", ptrPrefix, valueVar)
		}
		if strings.HasPrefix(valueVar, "*") {
			// The result may be used as an indexing base (e.g. &(*t)[i]), so
			// the &* cancellation shortcut would bind to the wrong expression.
			return fmt.Sprintf("%s(%s)", ptrPrefix, valueVar)
		}
		return fmt.Sprintf("%s%s", ptrPrefix, valueVar)
	}

	hasVlen := false
	addVlen := func() {
		if hasVlen {
			return
		}
		ctx.appendCode(indent, "vlen := len(%s)\n", getValueVar(true, ""))
		hasVlen = true
	}

	if hasMax {
		addVlen()
		ctx.appendCode(indent, "if %s {\n", uintCmpExpr("vlen", ">", maxVar))
		errCode := fmt.Sprintf("sszutils.ErrListLengthFn(vlen, %s)", uintLitArg(maxVar))
		ctx.appendCode(indent, "\treturn nil, %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
	}

	// A static element whose width a sizer reports cannot be zero: every
	// length would encode alike, and the decoders refuse the same width. A
	// width a spec expression supplies is refused at resolution.
	if desc.ElemDesc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagSizerWidth) == ssztypes.SszTypeFlagSizerWidth && !ctx.options.WithoutDynamicExpressions {
		sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
		if err != nil {
			return err
		}
		ctx.appendCode(indent, "if %s == 0 {\n\treturn nil, %s\n}\n", sizeVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "list element size resolved to 0")`))
	}

	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		// static elements
		switch {
		case desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0:
			ctx.appendCode(indent, "dst = append(dst, %s[:]...)\n", getValueVar(false, ""))
		case isBulkUint64Elem(desc.ElemDesc):
			addVlen()
			ctx.appendCode(indent, "dst = sszutils.MarshalUint64Slice(dst, %s[:vlen])\n", getValueVar(false, ""))
		case isBulkBytesElem(desc.ElemDesc):
			// fixed byte-array elements (e.g. []Root) are contiguous: append in one copy
			addVlen()
			ctx.appendCode(indent, "dst = sszutils.MarshalFixedBytesSlice(dst, %s[:vlen])\n", getValueVar(false, ""))
		default:
			addVlen()
			indexVar, indexDefer := ctx.getIndexVar()
			defer indexDefer()

			ctx.appendCode(indent, "for %s := range vlen {\n", indexVar)
			valVar := "t"
			if ctx.isInlineable(desc.ElemDesc) {
				valVar = fmt.Sprintf("%s[%s]", getValueVar(false, ""), indexVar)
			} else {
				ctx.appendCode(indent, "\tt := %s[%s]\n", getValueVar(false, ctx.getPtrPrefix(desc.ElemDesc)), indexVar)
			}
			if err := ctx.marshalType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false); err != nil {
				return err
			}
			ctx.appendCode(indent, "}\n")
		}
	} else {
		// dynamic elements
		// reserve space for offsets
		ctx.appendCode(indent, "dstlen := len(dst)\n")
		addVlen()
		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		// One offset per element precedes the bodies, so the table alone can
		// pass the size limit; bound the count before the product is formed.
		appendListLenBound(ctx.appendCode, ctx.typePrinter, indent, "vlen", "4", literalListMax(desc, ctx.options),
			"return nil, "+typePath.getErrorWith(`sszutils.ErrSszSizeLimitFn("list offset table", uint64(vlen), 4)`))
		ctx.appendCode(indent, "dst = sszutils.AppendZeroPadding(dst, vlen*4)\n")
		ctx.appendCode(indent, "for %s := range vlen {\n", indexVar)
		binaryPkgName := ctx.typePrinter.AddImport("encoding/binary", "binary")
		mathPkgName := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent, "\tif off := uint64(len(dst)) - uint64(dstlen); off > %s.MaxUint32 {\n", mathPkgName)
		ctx.appendCode(indent, "\t\treturn nil, sszutils.ErrOffsetOverflowFn(off)\n")
		ctx.appendCode(indent, "\t} else {\n")
		ctx.appendCode(indent, "\t\t%s.LittleEndian.PutUint32(dst[dstlen+(%s*4):], uint32(off))\n", binaryPkgName, indexVar)
		ctx.appendCode(indent, "\t}\n")
		valVar := "t"
		if ctx.isInlineable(desc.ElemDesc) {
			valVar = fmt.Sprintf("%s[%s]", getValueVar(false, ""), indexVar)
		} else {
			ctx.appendCode(indent, "\tt := %s[%s]\n", getValueVar(false, ctx.getPtrPrefix(desc.ElemDesc)), indexVar)
		}
		if err := ctx.marshalType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false); err != nil {
			return err
		}
		ctx.appendCode(indent, "}\n")
	}

	return nil
}

func (ctx *marshalContext) marshalBitlist(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression
	if ctx.options.WithoutDynamicExpressions {
		maxExpression = nil
	}

	hasMax := false
	// The raw spec expression variable or the untyped limit literal. Length
	// checks compare in uint64 so a limit above the int range never truncates.
	maxVar := ""

	switch {
	case maxExpression != nil:
		exprVar := ctx.exprVars.getExprVar(*maxExpression, desc.Limit)

		hasMax = true
		maxVar = exprVar
	case desc.Limit > 0:
		maxVar = fmt.Sprintf("%d", desc.Limit)
		hasMax = true
	default:
		maxVar = "0"
	}

	valueVar := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		valueVar = ctx.getValueVar(desc, varName, "")
	}

	getValueVar := func(bracketCtx bool, ptrPrefix string) string {
		if bracketCtx {
			return fmt.Sprintf("%s%s", ptrPrefix, valueVar)
		}
		if strings.HasPrefix(valueVar, "*") {
			// The result may be used as an indexing base (e.g. &(*t)[i]), so
			// the &* cancellation shortcut would bind to the wrong expression.
			return fmt.Sprintf("%s(%s)", ptrPrefix, valueVar)
		}
		return fmt.Sprintf("%s%s", ptrPrefix, valueVar)
	}

	ctx.appendCode(indent, "vlen := len(%s)\n", getValueVar(true, ""))

	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		ctx.appendCode(indent, "bval := []byte(%s[:])\n", getValueVar(false, ""))
	} else {
		// A named uint8 element is viewed as a byte without copying.
		ctx.appendCode(indent, "bval := sszutils.ByteSlice(%s[:])\n", getValueVar(false, ""))
	}
	ctx.appendCode(indent, "if vlen == 0 {\n")
	ctx.appendCode(indent, "\tbval = []byte{0x01}\n")
	ctx.appendCode(indent, "} else if bval[vlen-1] == 0x00 {\n")
	errCode := errCodeBitlistNotTerminated
	ctx.appendCode(indent, "\treturn nil, %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	if hasMax {
		bitsPkgName := ctx.typePrinter.AddImport("math/bits", "bits")
		ctx.appendCode(indent, "if vlen > 0 {\n")
		ctx.appendCode(indent+1, "bitCount := uint64(vlen-1)*8 + uint64(%s.Len8(bval[vlen-1])) - 1\n", bitsPkgName)
		errCode := fmt.Sprintf("sszutils.ErrBitlistLengthFn(bitCount, %s)", uintLitArg(maxVar))
		ctx.appendCode(indent+1, "if bitCount > %s {\n\treturn nil, %s\n}\n", maxVar, typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
	}

	ctx.appendCode(indent, "dst = append(dst, bval...)\n")

	return nil
}

// marshalUnion generates marshal code for SSZ union types.
func (ctx *marshalContext) marshalUnion(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	ctx.appendCode(indent, "dst = append(dst, %s.Variant)\n", varName)
	ctx.appendCode(indent, "switch %s.Variant {\n", varName)

	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
		// The None option carries no value and serializes as the bare selector.
		ctx.appendCode(indent, "case 0:\n")
		ctx.appendCode(indent, "\tif %s.Data != nil {\n", varName)
		ctx.appendCode(indent, "\t\treturn nil, %s\n", typePath.getErrorWith(errCodeUnionTypeMismatch))
		ctx.appendCode(indent, "\t}\n")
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
		ctx.appendCode(indent, "\tv, ok := %s.Data.(%s)\n", varName, variantType)
		ctx.appendCode(indent, "\tif !ok {\n")
		errCode := errCodeUnionTypeMismatch
		ctx.appendCode(indent, "\t\treturn nil, %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "\t}\n")
		if err := ctx.marshalType(variantDesc, "v", typePath.append(fmt.Sprintf("[v:%d]", variant)), indent+1, false); err != nil {
			return err
		}
	}
	ctx.appendCode(indent, "default:\n")
	errCode := errCodeInvalidUnionVariant
	ctx.appendCode(indent, "\treturn nil, %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	return nil
}

// storesByteArray reports whether v, a short byte vector laid out as its
// encoding, is copied to or from the buffer as one array value: a dereferenced
// array such as (*t) may overlap the buffer, so the compiler copies it with
// memmove either way.
func storesByteArray(desc *ssztypes.TypeDescriptor, v string) bool {
	return desc.Len <= maxStoredByteVector && isBulkBytesElem(desc) && !strings.HasPrefix(v, "(*")
}
