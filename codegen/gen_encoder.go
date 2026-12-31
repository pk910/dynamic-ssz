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

// encoderContext contains the state and utilities for generating marshal methods.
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
type encoderContext struct {
	appendCode        func(indent int, code string, args ...any)
	typePrinter       *TypePrinter
	options           *CodeGeneratorOptions
	exprVars          *exprVarGenerator
	staticSizeVars    *staticSizeVarGenerator
	usedDynSpecs      bool
	usedSeekable      bool
	usedBufSize       bool
	usedContext       bool
	sizeFnNameMap     map[*ssztypes.TypeDescriptor]int
	sizeFnSignature   map[string]string
	sizeFnNameCounter int
	indexCounter      int
	// noDynBufferCalls preserves the original WithoutDynamicExpressions setting.
	// The streaming encoder clears options.WithoutDynamicExpressions so it can use
	// ds-driven size expressions, but the no-*Dyn-buffer-call invariant must still
	// hold: a dynamic-only child must be inlined (or rejected), never reached via
	// MarshalSSZDyn. That decision keys off this field, not options.
	noDynBufferCalls bool
	recursion        *recursionBound
	// depthAware is set while emitting a type that lies on a recursive cycle,
	// where the body runs inside a depth-carrying method and can pass the depth
	// on to a cyclic child.
	depthAware bool
}

// generateEncoder generates encoder methods for a specific type.
//
// This function creates the complete set of encoder methods for a type, including:
//   - MarshalSSZEncoder for marshaling to a given encoder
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
func generateEncoder(rootTypeDesc *ssztypes.TypeDescriptor, codeBuilder *strings.Builder, typePrinter *TypePrinter, viewName string, options *CodeGeneratorOptions, set *specSetGenerator) error {
	// Streaming code always uses dynamic expressions since the encoder interface
	// requires DynamicSpecs. Override WithoutDynamicExpressions for this generator.
	// The no-*Dyn-buffer-call invariant is preserved separately via
	// ctx.noDynBufferCalls so a dynamic-only child is still inlined or rejected
	// rather than reached through MarshalSSZDyn.
	noDynBufferCalls := options.WithoutDynamicExpressions
	if options.WithoutDynamicExpressions {
		optsCopy := *options
		optsCopy.WithoutDynamicExpressions = false
		options = &optsCopy
	}

	codeBuf := strings.Builder{}
	ctx := &encoderContext{
		appendCode: func(indent int, code string, args ...any) {
			if len(args) > 0 {
				code = fmt.Sprintf(code, args...)
			}
			codeBuf.WriteString(indentStr(code, indent))
		},
		typePrinter:      typePrinter,
		options:          options,
		sizeFnNameMap:    make(map[*ssztypes.TypeDescriptor]int),
		sizeFnSignature:  make(map[string]string),
		noDynBufferCalls: noDynBufferCalls,
	}
	ctx.recursion = newRecursionBound(rootTypeDesc, options)
	ctx.depthAware = ctx.recursion.threads(rootTypeDesc)

	ctx.exprVars = newExprVarGenerator("ctx.exprs", set)
	ctx.exprVars.isSlice = true
	ctx.staticSizeVars = newStaticSizeVarGenerator(typePrinter, options, ctx.exprVars)

	// Generate main function signature
	typeName := typePrinter.TypeString(rootTypeDesc)

	// Generate marshaling code
	if err := ctx.marshalType(rootTypeDesc, "t", typePathList{}, 0, true); err != nil {
		return err
	}

	// Generate size function code
	sizeFnCode, err := ctx.generateSizeFnCode(0)
	if err != nil {
		return err
	}

	if ctx.exprVars.used {
		ctx.usedContext = true
		ctx.usedDynSpecs = true
	}

	fnName := "MarshalSSZEncoder"
	if viewName != "" {
		fnName = fmt.Sprintf("marshalSSZEncoderView_%s", viewName)
	}
	if viewName == "" {
		appendCode(codeBuilder, 0, "// MarshalSSZEncoder marshals the %s to the given SSZ encoder using dynamic specifications.\n", typeName)
	}
	emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, fnName, "ds sszutils.DynamicSpecs, enc sszutils.Encoder", "ds, enc", "err error", depthFailErr(ctx.recursion), false)

	if ctx.usedContext {
		appendCode(codeBuilder, 1, ctx.generateEncodeContext(0))
		appendCode(codeBuilder, 1, "ctx := &encoderCtx{ds: ds}\n")
	}

	if ctx.usedSeekable {
		appendCode(codeBuilder, 1, "canSeek := enc.Seekable()\n")
	}
	if ctx.usedBufSize {
		appendCode(codeBuilder, 1, "bufSize := enc.BufferSize()\n")
	}
	appendCode(codeBuilder, 1, ctx.exprVars.getCode())
	appendCode(codeBuilder, 1, sizeFnCode)
	appendCode(codeBuilder, 1, ctx.staticSizeVars.getCode())
	appendCode(codeBuilder, 1, codeBuf.String())
	appendCode(codeBuilder, 1, "return nil\n")
	appendCode(codeBuilder, 0, "}\n\n")

	return nil
}

// getPtrPrefix returns & for types that are heavy to copy
func (ctx *encoderContext) getPtrPrefix(desc *ssztypes.TypeDescriptor) string {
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
func (ctx *encoderContext) getValueVar(desc *ssztypes.TypeDescriptor, varName, targetType string) string {
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime == 0 {
		varName = fmt.Sprintf("*%s", varName)
	}

	if targetType != "" && ctx.typePrinter.InnerTypeString(desc) != targetType {
		varName = fmt.Sprintf("%s(%s)", targetType, varName)
	}

	return varName
}

// getIndexVar returns a unique index variable name
func (ctx *encoderContext) getIndexVar() (string, func()) {
	ctx.indexCounter++
	thisIndex := ctx.indexCounter
	return fmt.Sprintf("idx%d", thisIndex), func() {
		ctx.indexCounter = thisIndex - 1
	}
}

// isInlineable checks if a type can be inlined directly into the hash tree root code
func (ctx *encoderContext) isInlineable(desc *ssztypes.TypeDescriptor) bool {
	if desc.SszType == ssztypes.SszBoolType || desc.SszType == ssztypes.SszUint8Type || desc.SszType == ssztypes.SszUint16Type || desc.SszType == ssztypes.SszUint32Type || desc.SszType == ssztypes.SszUint64Type || desc.SszType == ssztypes.SszInt8Type || desc.SszType == ssztypes.SszInt16Type || desc.SszType == ssztypes.SszInt32Type || desc.SszType == ssztypes.SszInt64Type || desc.SszType == ssztypes.SszFloat32Type || desc.SszType == ssztypes.SszFloat64Type {
		return true
	}

	if desc.SszType == ssztypes.SszVectorType || desc.SszType == ssztypes.SszListType {
		return desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0
	}

	return false
}

// getSizeFnCall returns the call of the context's size function for the type,
// which it registers on first use.
func (ctx *encoderContext) getSizeFnCall(desc *ssztypes.TypeDescriptor, varName string) string {
	if sizeFnIdx, ok := ctx.sizeFnNameMap[desc]; ok {
		return fmt.Sprintf("ctx.sizeFn%d(ctx, %s)", sizeFnIdx, varName)
	}

	ctx.sizeFnNameCounter++
	ctx.sizeFnNameMap[desc] = ctx.sizeFnNameCounter
	ctx.usedContext = true

	return fmt.Sprintf("ctx.sizeFn%d(ctx, %s)", ctx.sizeFnNameCounter, varName)
}

func (ctx *encoderContext) generateSizeFnCode(indent int) (string, error) {
	if len(ctx.sizeFnNameMap) == 0 {
		return "", nil
	}

	codeBuf := strings.Builder{}

	fnTypeList := make([]*ssztypes.TypeDescriptor, 0, len(ctx.sizeFnNameMap))
	for desc := range ctx.sizeFnNameMap {
		fnTypeList = append(fnTypeList, desc)
	}
	slices.SortFunc(fnTypeList, func(a, b *ssztypes.TypeDescriptor) int {
		nameA := ctx.sizeFnNameMap[a]
		nameB := ctx.sizeFnNameMap[b]
		return nameA - nameB
	})

	// Expression-resolve code created while generating size closures is emitted
	// into the surrounding encoder method (which returns err), not into the
	// closures themselves, so the error-return style must stay "err".
	resetRetVars := ctx.exprVars.withRetVars("err")
	defer resetRetVars()

	for _, desc := range fnTypeList {
		fnName := fmt.Sprintf("sizeFn%d", ctx.sizeFnNameMap[desc])
		sizeCtx := newSizeContext(ctx.typePrinter, ctx.options, ctx.exprVars.set, "encoder")
		sizeCtx.exprVars = ctx.exprVars
		sizeCtx.staticSizeVars = newStaticSizeVarGenerator(ctx.typePrinter, ctx.options, ctx.exprVars)
		// The static-size prelude lands inside the closure, which returns an int.
		sizeCtx.staticSizeVars.retVars = "0"
		// The closures run inside the encoder method, so they share its nesting
		// bound and, in a static build, its children's static-only method
		// surface (see staticChildDelegation). Without either, a size walk
		// meeting a recursive cycle has no reason to delegate — it inlines the
		// cycle without end, and generation itself runs away.
		sizeCtx.recursion = ctx.recursion
		sizeCtx.depthAware = ctx.depthAware
		sizeCtx.staticChildDelegation = ctx.noDynBufferCalls

		sizeFnMap := make(map[*ssztypes.TypeDescriptor]*sizeFnPtr)
		for desc2, idx := range ctx.sizeFnNameMap {
			if desc2 == desc {
				continue
			}
			sizeFnMap[desc2] = &sizeFnPtr{
				fnName:       fmt.Sprintf("ctx.sizeFn%d", idx),
				fnArgs:       []string{"ctx"},
				needDynSpecs: false,
			}
		}
		sizeCtx.useTypeFnMap = sizeFnMap

		ctx.sizeFnSignature[fnName] = fmt.Sprintf("func(ctx *encoderCtx, t %s) int", ctx.typePrinter.TypeString(desc))

		appendCode(&codeBuf, indent, "// size for %s\n", ctx.typePrinter.TypeString(desc))
		appendCode(&codeBuf, indent, "ctx.%s = func(ctx *encoderCtx, t %s) int {\n", fnName, ctx.typePrinter.TypeString(desc))
		if err := sizeCtx.sizeType(desc, "t", sizeAccumulator, 0, false); err != nil {
			return "", err
		}
		appendCode(&codeBuf, indent+1, "var %s int64\n", sizeAccumulator)
		if sizeCtx.usedDynSpecs && strings.Contains(sizeCtx.codeBuf.String(), "(ds") {
			// The closure takes the specs from its context argument: one that
			// captured the method's ds would be allocated on every call of
			// the method.
			appendCode(&codeBuf, indent+1, "ds := ctx.ds\n")
		}
		appendCode(&codeBuf, indent+1, "%s", sizeCtx.staticSizeVars.getCode())
		appendCode(&codeBuf, indent+1, "%s", sizeCtx.codeBuf.String())
		appendCode(&codeBuf, indent+1, "%s", emitSizeReturn(ctx.typePrinter))
		appendCode(&codeBuf, indent, "}\n")
	}

	return codeBuf.String(), nil
}

func (ctx *encoderContext) generateEncodeContext(indent int) string {
	codeBuf := strings.Builder{}
	maxFnNameLen := 5 // "exprs"

	fnNameList := make([]string, 0, len(ctx.sizeFnSignature))
	for fnName := range ctx.sizeFnSignature {
		fnNameList = append(fnNameList, fnName)
		if len(fnName) > maxFnNameLen {
			maxFnNameLen = len(fnName)
		}
	}
	slices.SortFunc(fnNameList, strings.Compare)

	padField := func(field string) string {
		return field + strings.Repeat(" ", maxFnNameLen-len(field))
	}

	appendCode(&codeBuf, indent, "type encoderCtx struct {\n")
	appendCode(&codeBuf, indent, "\t%s sszutils.DynamicSpecs\n", padField("ds"))
	if ctx.exprVars.used {
		appendCode(&codeBuf, indent, "\t%s []uint64\n", padField("exprs"))
	}

	for _, fnName := range fnNameList {
		appendCode(&codeBuf, indent, "\t%s %s\n", padField(fnName), ctx.sizeFnSignature[fnName])
	}

	appendCode(&codeBuf, indent, "}\n")

	return codeBuf.String()
}

// marshalChildMethod emits the call of a child's static buffer method or of its
// streaming encoder, and reports whether it emitted one. useFastSsz says
// whether the static method may be called at all.
//
// A child with a streaming encoder is streamed when it is larger than the
// encoder's buffer: its static method holds the whole value in memory. A
// fixed size within the default buffer size takes the static method. Any
// other size is compared with the encoder's buffer size by the generated
// code, which takes the static method whenever it writes into a buffer.
func (ctx *encoderContext) marshalChildMethod(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, useFastSsz bool) bool {
	hasEncoder := desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicEncoder != 0
	sizeGate := ""
	if useFastSsz && hasEncoder {
		switch {
		case desc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagSizerWidth) == 0:
			if desc.Size > ssztypes.StreamBufferLimit {
				sizeGate = fmt.Sprintf("%d <= bufSize", desc.Size)
				ctx.usedBufSize = true
			}
		case desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszSizer == 0:
			useFastSsz = false
		default:
			fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "SizeSSZ")
			sizeGate = fmt.Sprintf("canSeek || %s.%s(%s) <= bufSize", varName, fn, strings.TrimPrefix(arg, ", "))
			ctx.usedSeekable, ctx.usedBufSize = true, true
		}
	}

	callIndent := indent
	if useFastSsz {
		if sizeGate != "" {
			ctx.appendCode(indent, "if %s {\n", sizeGate)
			callIndent++
		}
		appendCustomStaticGuard(ctx.appendCode, callIndent, desc, ctx.exprVars, "marshaler", func(errExpr string) string {
			return "return " + typePath.getErrorWith(errExpr)
		})
		if desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszBufferMarshaler == 0 {
			// A type that only marshals into a buffer of its own is appended to
			// the encoder's, which costs an allocation and a copy.
			ctx.appendCode(callIndent, "if data, err := %s.MarshalSSZ(); err != nil {\n\treturn %s\n} else {\n\tenc.SetBuffer(append(enc.GetBuffer(), data...))\n}\n", varName, typePath.getErrorWith("err"))
		} else {
			fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZTo")
			ctx.appendCode(callIndent, "if buf, err := %s.%s(enc.GetBuffer()%s); err != nil {\n\treturn %s\n} else {\n\tenc.SetBuffer(buf)\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
		}
		if sizeGate == "" {
			return true
		}
		ctx.appendCode(indent, "} else {\n")
	}

	if !hasEncoder {
		return false
	}
	fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZEncoder")
	ctx.appendCode(callIndent, "if err = %s.%s(ds, enc%s); err != nil {\n\treturn %s\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
	if sizeGate != "" {
		ctx.appendCode(indent, "}\n")
	}
	ctx.usedDynSpecs = true
	return true
}

// marshalType generates marshal code for any SSZ type, delegating to specific marshalers.
func (ctx *encoderContext) marshalType(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, isRoot bool) error {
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

	// Handle types that have generated methods we can call
	isView := desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if !isRoot && isView {
		if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewEncoder != 0 {
			viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZEncoderView")
			ctx.appendCode(indent, "if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
			ctx.appendCode(indent+1, "if err = viewFn(ds, enc); err != nil {\n\treturn err\n}\n")
			ctx.appendCode(indent, "} else {\n\treturn sszutils.ErrNotImplemented\n}\n")
			ctx.usedDynSpecs = true
			return nil
		}

		if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewMarshaler != 0 {
			viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZDynView")
			ctx.appendCode(indent, "if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
			ctx.appendCode(indent+1, "if buf, err := viewFn(ds, enc.GetBuffer()); err != nil {\n\treturn err\n} else {\n\tenc.SetBuffer(buf)\n}\n")
			ctx.appendCode(indent, "} else {\n\treturn sszutils.ErrNotImplemented\n}\n")
			ctx.usedDynSpecs = true
			return nil
		}
	}

	// A static method baked its size and limit tags in and enforces them, so a
	// child with a spec expression anywhere below it is reached through a
	// spec-aware one.
	hasSpecExpr := desc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0
	isFastsszMarshaler := desc.SszCompatFlags&(ssztypes.SszCompatFlagFastsszBufferMarshaler|ssztypes.SszCompatFlagFastsszValueMarshaler) != 0
	useFastSsz := isFastsszMarshaler && !hasSpecExpr && (!ctx.options.NoFastSsz || ctx.noDynBufferCalls)
	if desc.SszType == ssztypes.SszCustomType {
		// A custom type has no structure to inline, and its methods say
		// whether it needs the spec. A streaming method always carries the
		// spec set, in a static build too, so the type is reached through a
		// spec-aware method whenever it has one and through its static ones
		// only when it has none.
		useFastSsz = isFastsszMarshaler && desc.SszCompatFlags&(ssztypes.SszCompatFlagDynamicMarshaler|ssztypes.SszCompatFlagDynamicEncoder) == 0
	}
	if !isRoot && !isView && ctx.marshalChildMethod(desc, varName, typePath, indent, useFastSsz) {
		return nil
	}

	// The streaming encoder may take ds, but it must still never reference a *Dyn
	// buffer method under WithoutDynamicExpressions. A generated child is reached
	// via its static MarshalSSZTo or its streaming MarshalSSZEncoder above; a
	// remaining dynamic-only type is inlined by falling through to the structural
	// switch below, unless it has no traversable structure (custom or
	// shallow-delegated externals), which cannot be inlined.
	// A custom type is the exception: its spec-aware buffer method is
	// hand-written, exists whatever the build, and is how it asks for the spec.
	if ctx.noDynBufferCalls && !isRoot && !isView && desc.SszType != ssztypes.SszCustomType &&
		desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicMarshaler != 0 {
		if isShallowDelegatedDescriptor(desc) {
			return fmt.Errorf("cannot generate static encoder for %s under without-dynamic-expressions: it provides only a dynamic (spec-aware) MarshalSSZDyn and has no static MarshalSSZTo, streaming MarshalSSZEncoder, or inlinable structure; add it to the generation set or provide a static marshaler", ctx.typePrinter.TypeString(desc))
		}
		// fall through: inline the type's structure via the switch below
	} else if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicMarshaler != 0 && !isRoot && !isView {
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "MarshalSSZDyn")
		ctx.appendCode(indent, "if buf, err := %s.%s(ds, enc.GetBuffer()%s); err != nil {\n\treturn %s\n} else {\n\tenc.SetBuffer(buf)\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
		ctx.usedDynSpecs = true
		return nil
	}

	// A cycle member reached without delegation is inlined here, so the level
	// it counts is charged inline (see emitInlineDepthCharge).
	emitInlineDepthCharge(ctx.depthAware, isRoot, isView, ctx.recursion, desc, ctx.appendCode, indent, depthFailErr(ctx.recursion))

	switch desc.SszType {
	case ssztypes.SszBoolType:
		ctx.appendCode(indent, "enc.EncodeBool(%s)\n", ctx.getValueVar(desc, varName, "bool"))

	case ssztypes.SszUint8Type:
		ctx.appendCode(indent, "enc.EncodeUint8(%s)\n", ctx.getValueVar(desc, varName, "byte"))

	case ssztypes.SszUint16Type:
		ctx.appendCode(indent, "enc.EncodeUint16(%s)\n", ctx.getValueVar(desc, varName, "uint16"))

	case ssztypes.SszUint32Type:
		ctx.appendCode(indent, "enc.EncodeUint32(%s)\n", ctx.getValueVar(desc, varName, "uint32"))

	case ssztypes.SszUint64Type:
		valueVar := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0 {
			valueVar = fmt.Sprintf("%s.Unix()", varName)
		}
		ctx.appendCode(indent, "enc.EncodeUint64(%s)\n", ctx.getValueVar(desc, valueVar, "uint64"))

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
		return errCustomMethod(ctx.typePrinter, desc, "encoder", "marshaler")

	// extended types
	case ssztypes.SszInt8Type:
		ctx.appendCode(indent, "enc.EncodeUint8(%s)\n", ctx.getValueVar(desc, varName, "byte"))
	case ssztypes.SszInt16Type:
		ctx.appendCode(indent, "enc.EncodeUint16(%s)\n", ctx.getValueVar(desc, varName, "uint16"))
	case ssztypes.SszInt32Type:
		ctx.appendCode(indent, "enc.EncodeUint32(%s)\n", ctx.getValueVar(desc, varName, "uint32"))
	case ssztypes.SszInt64Type:
		ctx.appendCode(indent, "enc.EncodeUint64(%s)\n", ctx.getValueVar(desc, varName, "uint64"))
	case ssztypes.SszFloat32Type:
		mathImport := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent, "enc.EncodeUint32(%s.Float32bits(%s))\n", mathImport, ctx.getValueVar(desc, varName, "float32"))
	case ssztypes.SszFloat64Type:
		mathImport := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent, "enc.EncodeUint64(%s.Float64bits(%s))\n", mathImport, ctx.getValueVar(desc, varName, "float64"))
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
func (ctx *encoderContext) marshalOptional(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	ctx.appendCode(indent, "if %s == nil {\n", varName)
	ctx.appendCode(indent+1, "enc.EncodeBool(false)\n")
	ctx.appendCode(indent, "} else {\n")
	ctx.appendCode(indent+1, "enc.EncodeBool(true)\n")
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
func (ctx *encoderContext) marshalOptionalList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// A delegate's sizer is only known at run time; a present element of
	// zero size would be indistinguishable from an absent one.
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 &&
		desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
		sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
		if err != nil {
			return err
		}
		ctx.appendCode(indent, "if %s == 0 {\n\treturn %s\n}\n", sizeVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "optional-list element size resolved to 0")`))
	}
	ctx.appendCode(indent, "if %s != nil {\n", varName)
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
		ctx.appendCode(indent+1, "enc.EncodeOffset(4)\n")
	}
	innerVarName := fmt.Sprintf("(*%s)", varName)
	if err := ctx.marshalType(desc.ElemDesc, innerVarName, typePath.append("[0]"), indent+1, false); err != nil {
		return err
	}
	ctx.appendCode(indent, "}\n")
	return nil
}

// marshalBigInt generates marshal code for SSZ big int types.
func (ctx *encoderContext) marshalBigInt(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// Enforce the ssz-max (payload = sign byte + magnitude), whether it is
	// stated statically or resolved from the spec.
	if limit := bigIntLimit(desc, ctx.exprVars, ctx.options); limit != "" {
		errCode := fmt.Sprintf("sszutils.NewSszErrorf(sszutils.ErrListTooBig, \"big.Int payload length %%d exceeds maximum %%d\", uint64(1+len(%s.Bytes())), %s)", varName, uintLitArg(limit))
		ctx.appendCode(indent, "if uint64(1+len(%s.Bytes())) > %s {\n\treturn %s\n}\n", varName, limit, typePath.getErrorWith(errCode))
	}
	// sign byte (0 = non-negative, 1 = negative) followed by the big-endian magnitude
	ctx.appendCode(indent, "if %s.Sign() < 0 {\n\tenc.EncodeUint8(1)\n} else {\n\tenc.EncodeUint8(0)\n}\n", varName)
	ctx.appendCode(indent, "enc.EncodeBytes(%s.Bytes())\n", varName)
	return nil
}

// marshalContainer generates marshal code for SSZ container (struct) types.
func (ctx *encoderContext) marshalContainer(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// Pre-scan for dynamic fields since staticSizeVars are only needed for dynoff
	hasDynamic := false
	for _, field := range desc.ContainerDesc.Fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			hasDynamic = true
			break
		}
	}

	staticSize := 0
	staticSizeVars := []string{}
	for _, field := range desc.ContainerDesc.Fields {
		switch {
		case field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0:
			staticSize += 4
		case hasDynamic && field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0:
			sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(field.Type)
			if err != nil {
				return err
			}
			staticSizeVars = append(staticSizeVars, sizeVar)
		default:
			staticSize += int(field.Type.Size)
		}
	}
	staticSizeVars = append(staticSizeVars, fmt.Sprintf("%d", staticSize))

	// The fixed section holds the offset positions written below, so a section
	// the target's int cannot address is refused before any of them is formed,
	// as the buffer path refuses it.
	platformGuard(ctx.appendCode, indent, ctx.typePrinter, uint64(staticSize), false, "return "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"container size\", uint64(%d))", staticSize)))

	if hasDynamic {
		ctx.usedSeekable = true
		ctx.appendCode(indent, "dstlen := enc.GetPosition()\n")
		staticSizeExpr := strings.Join(staticSizeVars, " + ")
		if _, err := strconv.ParseUint(staticSizeExpr, 10, 64); err == nil {
			ctx.appendCode(indent, "dynoff := uint64(%s)\n", staticSizeExpr)
		} else {
			// The size variables are uint64, so the offset accumulator sums
			// them directly.
			ctx.appendCode(indent, "dynoff := %s\n", staticSizeExpr)
		}
	}

	// Write offsets for dynamic fields. A run of stored fields and offsets
	// (see storedRun) is written into the encoder's buffer, which is handed
	// back once: an offset of a stream is stored with the values, one of a
	// seekable encoder is left to its dynamic field. The fields up to storedEnd
	// are such a run, and storedOff is the offset of the next one in it.
	storedEnd, storedOff := 0, 0
	for idx, field := range desc.ContainerDesc.Fields {
		isDynamic := field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0
		if idx >= storedEnd {
			if end, size, _ := storedRun(desc.ContainerDesc.Fields, idx, varName, ctx.depthAware, ctx.recursion); end > idx {
				first, firstOff, off := -1, 0, 0
				for i := idx; i < end; i++ {
					next := &desc.ContainerDesc.Fields[i]
					if next.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
						off += int(next.Type.Size)
						continue
					}
					switch {
					case first >= 0:
						ctx.appendCode(indent, "offset%d := offset%d+%d\n", i, first, off-firstOff)
					case off > 0:
						ctx.appendCode(indent, "offset%d := enc.GetPosition()+%d\n", i, off)
					default:
						ctx.appendCode(indent, "offset%d := enc.GetPosition()\n", i)
					}
					if first < 0 {
						first, firstOff = i, off
					}
					off += 4
				}
				ctx.appendCode(indent, "{ // Fields #%d to #%d\n", idx, end-1)
				ctx.appendCode(indent+1, "dst := sszutils.ExtendBytes(enc.GetBuffer(), %d)\n", size)
				ctx.appendCode(indent+1, "b := (*[%d]byte)(dst[len(dst)-%d:])\n", size, size)
				storedEnd, storedOff = end, 0
			}
		}

		switch {
		case isDynamic && idx < storedEnd:
			ctx.appendCode(indent+1, "if !canSeek {\n")
			mathPkgName := ctx.typePrinter.AddImport("math", "math")
			ctx.appendCode(indent+2, "if dynoff > %s.MaxUint32 {\n", mathPkgName)
			ctx.appendCode(indent+3, "return sszutils.ErrOffsetOverflowFn(dynoff)\n")
			ctx.appendCode(indent+2, "}\n")
			ctx.appendCode(indent+2, "%s.LittleEndian.PutUint32(b[%d:%d], uint32(dynoff))\n", ctx.typePrinter.AddImport("encoding/binary", "binary"), storedOff, storedOff+4)
			sizeFnCall := ctx.getSizeFnCall(field.Type, fmt.Sprintf("%s.%s", varName, field.Name))
			ctx.appendCode(indent+2, "fieldSize%d := %s\n", idx, sizeFnCall)
			ctx.appendCode(indent+2, "if fieldSize%d < 0 {\n\treturn %s\n}\n", idx, typePath.getErrorWith(fmt.Sprintf(`sszutils.NewSszErrorf(sszutils.ErrSszSizeExceeded, "negative size %%d", fieldSize%d)`, idx)))
			ctx.appendCode(indent+2, "dynoff += uint64(fieldSize%d)\n", idx)
			ctx.appendCode(indent+1, "}\n")
			storedOff += 4
		case isDynamic:
			ctx.appendCode(indent, "// Offset #%d '%s'\n", idx, field.Name)
			ctx.appendCode(indent, "offset%d := enc.GetPosition()\n", idx)
			ctx.appendCode(indent, "if canSeek {\n")
			ctx.appendCode(indent+1, "enc.EncodeOffset(0)\n")
			ctx.appendCode(indent, "} else {\n")
			mathPkgName := ctx.typePrinter.AddImport("math", "math")
			ctx.appendCode(indent+1, "if dynoff > %s.MaxUint32 {\n", mathPkgName)
			ctx.appendCode(indent+2, "return sszutils.ErrOffsetOverflowFn(dynoff)\n")
			ctx.appendCode(indent+1, "}\n")
			ctx.appendCode(indent+1, "enc.EncodeOffset(uint32(dynoff))\n")
			sizeFnCall := ctx.getSizeFnCall(field.Type, fmt.Sprintf("%s.%s", varName, field.Name))
			ctx.appendCode(indent+1, "fieldSize%d := %s\n", idx, sizeFnCall)
			ctx.appendCode(indent+1, "if fieldSize%d < 0 {\n\treturn %s\n}\n", idx, typePath.getErrorWith(fmt.Sprintf(`sszutils.NewSszErrorf(sszutils.ErrSszSizeExceeded, "negative size %%d", fieldSize%d)`, idx)))
			ctx.appendCode(indent+1, "dynoff += uint64(fieldSize%d)\n", idx)
			ctx.appendCode(indent, "}\n")
		case idx < storedEnd:
			storeField(ctx.appendCode, ctx.typePrinter, ctx.getValueVar(field.Type, fmt.Sprintf("%s.%s", varName, field.Name), storedTarget(field.Type)), field.Type, storedOff, indent+1)
			storedOff += int(field.Type.Size)
		default:
			// Marshal fixed fields
			ctx.appendCode(indent, "{ // Field #%d '%s'\n", idx, field.Name)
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
			ctx.appendCode(indent+1, "enc.SetBuffer(dst)\n")
			ctx.appendCode(indent, "}\n")
		}
	}

	// Marshal dynamic fields
	for idx, field := range desc.ContainerDesc.Fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
			continue
		}

		ctx.appendCode(indent, "{ // Dynamic Field #%d '%s'\n", idx, field.Name)

		ctx.appendCode(indent, "\tif canSeek {\n")
		ctx.appendCode(indent, "\t\tif off := uint64(sszutils.Max(enc.GetPosition()-dstlen, 0)); off > %s.MaxUint32 {\n", ctx.typePrinter.AddImport("math", "math"))
		ctx.appendCode(indent, "\t\t\treturn sszutils.ErrOffsetOverflowFn(off)\n")
		ctx.appendCode(indent, "\t\t} else {\n")
		ctx.appendCode(indent, "\t\t\tenc.EncodeOffsetAt(offset%d, uint32(off))\n", idx)
		ctx.appendCode(indent, "\t\t}\n")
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

// marshalVector generates marshal code for SSZ vector (fixed-size array) types.
func (ctx *encoderContext) marshalVector(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	sizeExpression := desc.SizeExpression

	// limitVar is the uint64-domain resolved size (raw expression or literal);
	// intLimit is its int form for the codec sinks that require one.
	limitVar := ""
	intLimit := ""
	bitlimitVar := ""
	hasLimitVar := false
	// Rides every emitted line converting the resolved ctx.exprs value to int;
	// empty for literal limits.
	convSuppress := ""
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
		convSuppress = convSuppressComment
	} else {
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 && desc.BitSize > 0 && desc.BitSize%8 != 0 {
			bitlimitVar = fmt.Sprintf("%d", desc.BitSize)
		}
		limitVar = fmt.Sprintf("%d", desc.Len)
		intLimit = intLitStr(limitVar)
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
		ctx.appendCode(indent, "%s := len(%s)\n", varNameVLen, getValueVar(true, ""))
		ctx.appendCode(indent, "if %s {\n", uintCmpExpr(varNameVLen, ">", limitVar))
		errCode := fmt.Sprintf("sszutils.ErrVectorLengthFn(%s, %s)", varNameVLen, uintLitArg(limitVar))
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
		lenVar = varNameVLen
	case hasLimitVar:
		// The resolved size is the vector's length; the static ssz-size is only
		// the fallback. See marshalVector.
		ctx.appendCode(indent, "if %s {\n", uintCmpExpr(fmt.Sprintf("len(%s)", getValueVar(false, "")), "<", limitVar))
		errCode := fmt.Sprintf("sszutils.ErrVectorSizeExceedsArrayFn(%s, len(%s))", limitVar, getValueVar(false, ""))
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
		ctx.appendCode(indent, varNameVLen+" := %s%s\n", intLimit, convSuppress)
		lenVar = varNameVLen
	default:
		lenVar = intLimit
	}

	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		// static elements
		switch {
		case desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0:
			if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
				valueVar = fmt.Sprintf("[]byte(%s)", valueVar)
			}
			if strings.HasPrefix(valueVar, "*") {
				valueVar = fmt.Sprintf("(%s)", valueVar)
			}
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
				ctx.appendCode(checkIndent, "\treturn %s\n", typePath.getErrorWith(errCode))
				ctx.appendCode(checkIndent, "}\n")
				if len(conds) > 0 {
					ctx.appendCode(indent, "}\n")
				}
			}
			ctx.appendCode(indent, "enc.EncodeBytes(%s[:%s])\n", getValueVar(false, ""), lenVar)
		case isBulkUint64Elem(desc.ElemDesc):
			ctx.appendCode(indent, "sszutils.EncodeUint64Slice(enc, %s[:%s])\n", getValueVar(false, ""), lenVar)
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
				appendElemPaddingCheck(ctx.appendCode, indent, desc.ElemDesc, getValueVar(false, ""), lenVar, bitlimitVar, sizeExpression != nil, fullLen, "return "+typePath.getErrorWith(errCodeBitvectorPadding))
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
				ctx.appendCode(indent, "\tenc.EncodeZeroPadding((%s - %s) * %s)\n", intLimit, lenVar, intLitStr(elemSizeStr))
			} else {
				// The subtraction runs in uint64 (the size variables are
				// unsigned); the padding is at most the vector's byte size,
				// which is bounded to the SSZ size limit.
				if elemSizeStr == "1" {
					ctx.appendCode(indent, "\tpadding := %s - uint64(%s)\n", limitVar, lenVar)
				} else {
					ctx.appendCode(indent, "\tpadding := (%s - uint64(%s)) * uint64(%s)\n", limitVar, lenVar, elemSizeStr)
				}
				ctx.appendCode(indent, "\tenc.EncodeZeroPadding(int(padding))\n")
			}
			ctx.appendCode(indent, "}\n")
		}
	} else {
		// dynamic elements
		// reserve space for offsets
		ctx.appendCode(indent, "dstlen := enc.GetPosition()\n")

		ctx.usedSeekable = true
		ctx.appendCode(indent, "if canSeek {\n")
		ctx.appendCode(indent, "\tenc.EncodeZeroPadding(%s * 4)%s\n", intLimit, convSuppress)
		ctx.appendCode(indent, "} else {\n")

		// The offset header has one 4-byte entry per vector slot (limit entries),
		// so the first element's data starts at limit*4. Emit an offset for each
		// real element, then for each zero-padding slot when the vector is
		// under-filled. (Byte-identical to a full vector; correct when shorter.)
		sizeFnCall := ctx.getSizeFnCall(desc.ElemDesc, fmt.Sprintf("%s[i]", getValueVar(false, "")))
		mathPkgName := ctx.typePrinter.AddImport("math", "math")
		if _, err := strconv.ParseUint(limitVar, 10, 64); err == nil {
			ctx.appendCode(indent, "\toffset := uint64(%s) * 4\n", limitVar)
		} else {
			ctx.appendCode(indent, "\toffset := %s * 4\n", limitVar)
		}
		ctx.appendCode(indent, "\tfor i := range %s {\n", lenVar)
		ctx.appendCode(indent, "\t\tif offset > %s.MaxUint32 {\n", mathPkgName)
		ctx.appendCode(indent, "\t\t\treturn sszutils.ErrOffsetOverflowFn(offset)\n")
		ctx.appendCode(indent, "\t\t}\n")
		ctx.appendCode(indent, "\t\tenc.EncodeOffset(uint32(offset))\n")
		ctx.appendCode(indent, "\t\telemSize := %s\n", sizeFnCall)
		ctx.appendCode(indent, "\t\tif elemSize < 0 {\n\t\t\treturn %s\n\t\t}\n", typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrSszSizeExceeded, "negative size %d", elemSize)`))
		ctx.appendCode(indent, "\t\toffset += uint64(elemSize)\n")
		ctx.appendCode(indent, "\t}\n")

		if desc.Kind != reflect.Array {
			// append zero padding if we have less items than the limit. The
			// padding item is a zero value of the element's own Go type (a nil
			// pointer for pointer elements, which the element encoder handles).
			ctx.appendCode(indent, "\tif %s {\n", uintCmpExpr(lenVar, "<", limitVar))
			ctx.appendCode(indent, "\t\tvar zeroItem %s\n", ctx.typePrinter.TypeString(desc.ElemDesc))

			zeroItemSizeFnCall := ctx.getSizeFnCall(desc.ElemDesc, "zeroItem")
			ctx.appendCode(indent, "\t\tzeroSize := %s\n", zeroItemSizeFnCall)
			ctx.appendCode(indent, "\t\tif zeroSize < 0 {\n\t\t\treturn %s\n\t\t}\n", typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrSszSizeExceeded, "negative size %d", zeroSize)`))
			ctx.appendCode(indent, "\t\tfor i := %s; %s; i++ {\n", lenVar, uintCmpExpr("i", "<", limitVar))
			ctx.appendCode(indent, "\t\t\tif offset > %s.MaxUint32 {\n", mathPkgName)
			ctx.appendCode(indent, "\t\t\t\treturn sszutils.ErrOffsetOverflowFn(offset)\n")
			ctx.appendCode(indent, "\t\t\t}\n")
			ctx.appendCode(indent, "\t\t\tenc.EncodeOffset(uint32(offset))\n")
			ctx.appendCode(indent, "\t\t\toffset += uint64(zeroSize)\n")
			ctx.appendCode(indent, "\t\t}\n")
			ctx.appendCode(indent, "\t}\n")
		}

		ctx.appendCode(indent, "}\n")

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()
		ctx.appendCode(indent, "for %s := range %s {\n", indexVar, lenVar)

		ctx.appendCode(indent, "\tif canSeek {\n")
		ctx.appendCode(indent, "\t\tif off := uint64(sszutils.Max(enc.GetPosition()-dstlen, 0)); off > %s.MaxUint32 {\n", ctx.typePrinter.AddImport("math", "math"))
		ctx.appendCode(indent, "\t\t\treturn sszutils.ErrOffsetOverflowFn(off)\n")
		ctx.appendCode(indent, "\t\t} else {\n")
		ctx.appendCode(indent, "\t\t\tenc.EncodeOffsetAt(dstlen+(%s*4), uint32(off))\n", indexVar)
		ctx.appendCode(indent, "\t\t}\n")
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
			// pointer for pointer elements, which the element encoder handles); the
			// vector's own pointer-ness is irrelevant to the element type here.
			ctx.appendCode(indent, "if %s {\n", uintCmpExpr(lenVar, "<", limitVar))
			ctx.appendCode(indent, "\tvar zeroItem %s\n", ctx.typePrinter.TypeString(desc.ElemDesc))
			ctx.appendCode(indent, "\tfor %s := %s; %s; %s++ {\n", indexVar, lenVar, uintCmpExpr(indexVar, "<", limitVar), indexVar)
			ctx.appendCode(indent, "\t\tif canSeek {\n")
			ctx.appendCode(indent, "\t\t\tif off := uint64(sszutils.Max(enc.GetPosition()-dstlen, 0)); off > %s.MaxUint32 {\n", ctx.typePrinter.AddImport("math", "math"))
			ctx.appendCode(indent, "\t\t\t\treturn sszutils.ErrOffsetOverflowFn(off)\n")
			ctx.appendCode(indent, "\t\t\t} else {\n")
			ctx.appendCode(indent, "\t\t\t\tenc.EncodeOffsetAt(dstlen+(%s*4), uint32(off))\n", indexVar)
			ctx.appendCode(indent, "\t\t\t}\n")
			ctx.appendCode(indent, "\t\t}\n")
			if err := ctx.marshalType(desc.ElemDesc, "zeroItem", typePath.append("[+%d]", indexVar), indent+2, false); err != nil {
				return err
			}
			ctx.appendCode(indent, "\t}\n")
			ctx.appendCode(indent, "}\n")
		}
	}

	return nil
}

// marshalList generates marshal code for SSZ list (variable-size array) types.
func (ctx *encoderContext) marshalList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression

	hasMax := false
	// The raw spec expression variable or the untyped limit literal. Length
	// checks compare in uint64 so a limit above the int range never truncates.
	maxVar := ""
	switch {
	case maxExpression != nil:
		exprVar := ctx.exprVars.getExprVar(*maxExpression, desc.Limit)

		hasMax = true
		maxVar = exprVar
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
		ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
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
		ctx.appendCode(indent, "if %s == 0 {\n\treturn %s\n}\n", sizeVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "list element size resolved to 0")`))
	}

	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		// static elements
		switch {
		case desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0:
			if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
				valueVar = fmt.Sprintf("[]byte(%s)", valueVar)
			}
			if strings.HasPrefix(valueVar, "*") {
				valueVar = fmt.Sprintf("(%s)", valueVar)
			}
			ctx.appendCode(indent, "enc.EncodeBytes(%s[:])\n", getValueVar(false, ""))
		case isBulkUint64Elem(desc.ElemDesc):
			addVlen()
			ctx.appendCode(indent, "sszutils.EncodeUint64Slice(enc, %s[:vlen])\n", getValueVar(false, ""))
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
		ctx.usedSeekable = true
		ctx.appendCode(indent, "dstlen := enc.GetPosition()\n")
		addVlen()
		// One offset per element precedes the bodies, so the table alone can
		// pass the size limit; bound the count before the product is formed.
		appendListLenBound(ctx.appendCode, ctx.typePrinter, indent, "vlen", "4", literalListMax(desc, ctx.options),
			"return "+typePath.getErrorWith(`sszutils.ErrSszSizeLimitFn("list offset table", uint64(vlen), 4)`))
		ctx.appendCode(indent, "if canSeek {\n")
		ctx.appendCode(indent, "\tenc.EncodeZeroPadding(vlen * 4)\n")
		ctx.appendCode(indent, "} else if vlen > 0 {\n")
		sizeFnCall := ctx.getSizeFnCall(desc.ElemDesc, fmt.Sprintf("%s[i]", getValueVar(false, "")))
		mathPkgName := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent, "\toffset := uint64(vlen) * 4\n")
		ctx.appendCode(indent, "\tif offset > %s.MaxUint32 {\n", mathPkgName)
		ctx.appendCode(indent, "\t\treturn sszutils.ErrOffsetOverflowFn(offset)\n")
		ctx.appendCode(indent, "\t}\n")
		ctx.appendCode(indent, "\tenc.EncodeOffset(uint32(offset))\n")
		ctx.appendCode(indent, "\tfor i := range vlen-1 {\n")
		ctx.appendCode(indent, "\t\telemSize := %s\n", sizeFnCall)
		ctx.appendCode(indent, "\t\tif elemSize < 0 {\n\t\t\treturn %s\n\t\t}\n", typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrSszSizeExceeded, "negative size %d", elemSize)`))
		ctx.appendCode(indent, "\t\toffset += uint64(elemSize)\n")
		ctx.appendCode(indent, "\t\tif offset > %s.MaxUint32 {\n", mathPkgName)
		ctx.appendCode(indent, "\t\t\treturn sszutils.ErrOffsetOverflowFn(offset)\n")
		ctx.appendCode(indent, "\t\t}\n")
		ctx.appendCode(indent, "\t\tenc.EncodeOffset(uint32(offset))\n")
		ctx.appendCode(indent, "\t}\n")
		ctx.appendCode(indent, "}\n")

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "for %s := range vlen {\n", indexVar)
		ctx.appendCode(indent, "\tif canSeek {\n")
		ctx.appendCode(indent, "\t\tif off := uint64(sszutils.Max(enc.GetPosition()-dstlen, 0)); off > %s.MaxUint32 {\n", ctx.typePrinter.AddImport("math", "math"))
		ctx.appendCode(indent, "\t\t\treturn sszutils.ErrOffsetOverflowFn(off)\n")
		ctx.appendCode(indent, "\t\t} else {\n")
		ctx.appendCode(indent, "\t\t\tenc.EncodeOffsetAt(dstlen+(%s*4), uint32(off))\n", indexVar)
		ctx.appendCode(indent, "\t\t}\n")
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

func (ctx *encoderContext) marshalBitlist(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression

	hasMax := false
	// The raw spec expression variable or the untyped limit literal. Length
	// checks compare in uint64 so a limit above the int range never truncates.
	maxVar := ""
	switch {
	case maxExpression != nil:
		exprVar := ctx.exprVars.getExprVar(*maxExpression, desc.Limit)

		hasMax = true
		maxVar = exprVar
	case desc.SszTypeFlags&ssztypes.SszTypeFlagHasLimit != 0:
		maxVar = fmt.Sprintf("%d", desc.Limit)
		hasMax = true
	default:
		maxVar = "0"
	}

	valueVar := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		valueVar = fmt.Sprintf("(*%s)", varName)
	}

	ctx.appendCode(indent, "vlen := len(%s)\n", valueVar)

	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		ctx.appendCode(indent, "bval := []byte(%s[:])\n", valueVar)
	} else {
		// A named uint8 element is viewed as a byte without copying.
		ctx.appendCode(indent, "bval := sszutils.ByteSlice(%s[:])\n", valueVar)
	}
	ctx.appendCode(indent, "if vlen == 0 {\n")
	ctx.appendCode(indent, "\tbval = []byte{0x01}\n")
	ctx.appendCode(indent, "} else if bval[vlen-1] == 0x00 {\n")
	errCode := errCodeBitlistNotTerminated
	ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	if hasMax {
		bitsPkgName := ctx.typePrinter.AddImport("math/bits", "bits")
		ctx.appendCode(indent, "if vlen > 0 {\n")
		ctx.appendCode(indent+1, "bitCount := uint64(vlen-1)*8 + uint64(%s.Len8(bval[vlen-1])) - 1\n", bitsPkgName)
		errCode := fmt.Sprintf("sszutils.ErrBitlistLengthFn(bitCount, %s)", uintLitArg(maxVar))
		ctx.appendCode(indent+1, "if bitCount > %s {\n\treturn %s\n}\n", maxVar, typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
	}

	ctx.appendCode(indent, "enc.EncodeBytes(bval)\n")

	return nil
}

// marshalUnion generates marshal code for SSZ union types.
func (ctx *encoderContext) marshalUnion(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	ctx.appendCode(indent, "enc.EncodeUint8(%s.Variant)\n", varName)
	ctx.appendCode(indent, "switch %s.Variant {\n", varName)

	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
		// The None option carries no value and serializes as the bare selector.
		ctx.appendCode(indent, "case 0:\n")
		ctx.appendCode(indent, "\tif %s.Data != nil {\n", varName)
		ctx.appendCode(indent, "\t\treturn %s\n", typePath.getErrorWith(errCodeUnionTypeMismatch))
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
		variantPath := typePath.append(fmt.Sprintf("[v:%d]", variant))
		ctx.appendCode(indent, "case %d:\n", variant)
		ctx.appendCode(indent, "\tv, ok := %s.Data.(%s)\n", varName, variantType)
		ctx.appendCode(indent, "\tif !ok {\n")
		errCode := errCodeUnionTypeMismatch
		ctx.appendCode(indent, "\t\treturn %s\n", variantPath.getErrorWith(errCode))
		ctx.appendCode(indent, "\t}\n")
		if err := ctx.marshalType(variantDesc, "v", variantPath, indent+1, false); err != nil {
			return err
		}
	}
	ctx.appendCode(indent, "default:\n")
	errCode := errCodeInvalidUnionVariant
	ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	return nil
}
