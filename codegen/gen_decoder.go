// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package codegen

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// decoderContext contains the state and utilities for generating unmarshal methods.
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
type decoderContext struct {
	appendCode         func(indent int, code string, args ...any)
	typePrinter        *TypePrinter
	options            *CodeGeneratorOptions
	exprVars           *exprVarGenerator
	staticSizeVars     *staticSizeVarGenerator
	usedDynSpecs       bool
	useSeekable        bool
	useBufSize         bool
	valVarCounter      int
	startPosVarCounter int
	offsetSliceCounter int
	offsetSliceLimit   int
	indexCounter       int
	// noDynBufferCalls preserves the original WithoutDynamicExpressions setting.
	// The streaming decoder clears options.WithoutDynamicExpressions so it can use
	// ds-driven size expressions, but the no-*Dyn-buffer-call invariant must still
	// hold: a dynamic-only child must be inlined (or rejected), never reached via
	// UnmarshalSSZDyn. That decision keys off this field, not options.
	noDynBufferCalls bool
	recursion        *recursionBound
	// depthAware is set while emitting a type that lies on a recursive cycle,
	// where the body runs inside a depth-carrying method and can pass the depth
	// on to a cyclic child.
	depthAware bool
}

// generateDecoder generates decoder methods for a specific type.
//
// This function creates the complete set of decoder methods for a type, including:
//   - UnmarshalSSZDecoder for dynamic specification support with runtime parsing
//
// Parameters:
//   - rootTypeDesc: Type descriptor containing complete SSZ decoder metadata
//   - codeBuilder: String builder to append generated method code to
//   - typePrinter: Type formatter for handling imports and type names
//   - viewName: Name of the view type for function name postfix (empty string for data type)
//   - options: Generation options controlling which methods to create
//
// Returns:
//   - error: An error if code generation fails
func generateDecoder(rootTypeDesc *ssztypes.TypeDescriptor, codeBuilder *strings.Builder, typePrinter *TypePrinter, viewName string, options *CodeGeneratorOptions, set *specSetGenerator) error {
	// Streaming code always uses dynamic expressions since the decoder interface
	// requires DynamicSpecs. Override WithoutDynamicExpressions for this generator.
	// The no-*Dyn-buffer-call invariant is preserved separately via
	// ctx.noDynBufferCalls so a dynamic-only child is still inlined or rejected
	// rather than reached through UnmarshalSSZDyn.
	noDynBufferCalls := options.WithoutDynamicExpressions
	if options.WithoutDynamicExpressions {
		optsCopy := *options
		optsCopy.WithoutDynamicExpressions = false
		options = &optsCopy
	}

	codeBuf := strings.Builder{}
	ctx := &decoderContext{
		appendCode: func(indent int, code string, args ...any) {
			if len(args) > 0 {
				code = fmt.Sprintf(code, args...)
			}
			codeBuf.WriteString(indentStr(code, indent))
		},
		typePrinter:      typePrinter,
		options:          options,
		noDynBufferCalls: noDynBufferCalls,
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

	fnName := "UnmarshalSSZDecoder"
	if viewName != "" {
		fnName = fmt.Sprintf("unmarshalSSZDecoderView_%s", viewName)
	}
	if viewName == "" {
		appendCode(codeBuilder, 0, "// UnmarshalSSZDecoder unmarshals the %s from the given SSZ decoder using dynamic specifications.\n", typeName)
	}

	emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, fnName, "ds sszutils.DynamicSpecs, dec sszutils.Decoder", "ds, dec", "err error", depthFailErr(ctx.recursion), false)
	appendCode(codeBuilder, 1, ctx.exprVars.getCode())
	appendCode(codeBuilder, 1, ctx.staticSizeVars.getCode())
	if ctx.useSeekable {
		appendCode(codeBuilder, 1, "canSeek := dec.Seekable()\n")
	}
	if ctx.useBufSize {
		appendCode(codeBuilder, 1, "bufSize := dec.BufferSize()\n")
	}
	if ctx.offsetSliceLimit > 0 {
		appendCode(codeBuilder, 1, "offsetSlices := [%d][]uint32{\n", ctx.offsetSliceLimit)
		for i := 0; i < ctx.offsetSliceLimit; i++ {
			appendCode(codeBuilder, 2, "sszutils.GetOffsetSlice(0),\n")
		}
		appendCode(codeBuilder, 1, "}\n")
		appendCode(codeBuilder, 1, "defer func() {\n")
		for i := 0; i < ctx.offsetSliceLimit; i++ {
			appendCode(codeBuilder, 2, "sszutils.PutOffsetSlice(offsetSlices[%d])\n", i)
		}
		appendCode(codeBuilder, 1, "}()\n")
	}
	appendCode(codeBuilder, 1, codeBuf.String())
	appendCode(codeBuilder, 1, "return nil\n")
	appendCode(codeBuilder, 0, "}\n\n")

	return nil
}

// getValueVar returns the variable name for the value of a type, dereferencing pointer types and converting to the target type if needed
func (ctx *decoderContext) getValueVar(desc *ssztypes.TypeDescriptor, varName, targetType string) string {
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime == 0 {
		varName = fmt.Sprintf("*%s", varName)
	}

	if targetType != "" && ctx.typePrinter.InnerTypeString(desc) != targetType {
		varName = fmt.Sprintf("%s(%s)", targetType, varName)
	}

	return varName
}

// getValVar generates a unique variable name for temporary values.
func (ctx *decoderContext) getValVar() string {
	ctx.valVarCounter++
	return fmt.Sprintf("val%d", ctx.valVarCounter)
}

// getCastedValueVar returns the variable name for the value of a type, converting to the source type if needed
func (ctx *decoderContext) getCastedValueVar(desc *ssztypes.TypeDescriptor, varName, sourceType string) string {
	if targetType := ctx.typePrinter.InnerTypeString(desc); targetType != sourceType {
		varName = fmt.Sprintf("%s(%s)", targetType, varName)
	}

	return varName
}

// getIndexVar returns a unique index variable name
func (ctx *decoderContext) getIndexVar() (string, func()) {
	ctx.indexCounter++
	thisIndex := ctx.indexCounter
	return fmt.Sprintf("idx%d", thisIndex), func() {
		ctx.indexCounter = thisIndex - 1
	}
}

// isInlinable determines if a type can be unmarshaled inline without temporary variables.
func (ctx *decoderContext) isInlinable(desc *ssztypes.TypeDescriptor) bool {
	// Inline primitive types
	if desc.SszType == ssztypes.SszBoolType || desc.SszType == ssztypes.SszUint8Type || desc.SszType == ssztypes.SszUint16Type || desc.SszType == ssztypes.SszUint32Type || desc.SszType == ssztypes.SszUint64Type || desc.SszType == ssztypes.SszInt8Type || desc.SszType == ssztypes.SszInt16Type || desc.SszType == ssztypes.SszInt32Type || desc.SszType == ssztypes.SszInt64Type || desc.SszType == ssztypes.SszFloat32Type || desc.SszType == ssztypes.SszFloat64Type {
		return true
	}

	// Inline byte arrays/slices
	if (desc.SszType == ssztypes.SszVectorType || desc.SszType == ssztypes.SszListType) && desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		return true
	}

	// Inline types with fastssz unmarshaler
	hasSpecExpr := desc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0
	isFastsszUnmarshaler := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszUnmarshaler != 0
	useFastSsz := isFastsszUnmarshaler && !hasSpecExpr && (!ctx.options.NoFastSsz || ctx.noDynBufferCalls)
	if !useFastSsz && desc.SszType == ssztypes.SszCustomType {
		useFastSsz = true
	}
	if useFastSsz {
		return true
	}

	// Inline types with generated unmarshal methods. Under WithoutDynamicExpressions
	// the *Dyn buffer method is never called (the type is structurally inlined
	// instead), so its presence must not shortcut temp-var creation here. Keyed off
	// noDynBufferCalls because the streaming decoder clears options.WithoutDynamicExpressions.
	if !ctx.noDynBufferCalls && desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicUnmarshaler != 0 {
		return true
	}

	// Inline types with generated decoder methods (streaming; still used under
	// WithoutDynamicExpressions).
	if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicDecoder != 0 {
		return true
	}

	return false
}

// unmarshalDelegatedMethod emits a delegation to a nested type's generated
// decoder/unmarshaler when one is available and returns handled=true; it returns
// handled=false to signal the caller should inline the type's structure via the
// structural switch. It must only be called for non-root, non-view types.
func (ctx *decoderContext) unmarshalDelegatedMethod(desc *ssztypes.TypeDescriptor, varName string, indent int) (handled bool, err error) {
	if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicDecoder != 0 {
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDecoder")
		ctx.appendCode(indent, "if err = %s.%s(ds, dec%s); err != nil {\n\treturn err\n}\n", varName, fn, arg)
		ctx.usedDynSpecs = true
		return true, nil
	}

	// The streaming decoder may take ds, but it must still never reference a
	// *Dyn buffer method under WithoutDynamicExpressions. A generated child is
	// reached via its static UnmarshalSSZ or its streaming UnmarshalSSZDecoder
	// above; a remaining dynamic-only type is inlined by falling through to the
	// structural switch below, unless it has no traversable structure (custom
	// or shallow-delegated externals), which cannot be inlined. Keyed off
	// noDynBufferCalls because the streaming decoder clears WithoutDynamicExpressions.
	// A custom type is the exception: its spec-aware buffer method is
	// hand-written, exists whatever the build, and is how it asks for the spec.
	if ctx.noDynBufferCalls && desc.SszType != ssztypes.SszCustomType &&
		desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicUnmarshaler != 0 {
		if isShallowDelegatedDescriptor(desc) {
			return false, fmt.Errorf("cannot generate static decoder for %s under without-dynamic-expressions: it provides only a dynamic (spec-aware) UnmarshalSSZDyn and has no static UnmarshalSSZ, streaming UnmarshalSSZDecoder, or inlinable structure; add it to the generation set or provide a static unmarshaler", ctx.typePrinter.TypeString(desc))
		}
		// fall through: inline the type's structure via the switch below
	} else if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicUnmarshaler != 0 {
		sizeStr := "-1"
		switch {
		case desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 &&
			desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions:
			// A delegated fixed-size type carrying a size expression occupies its
			// RUNTIME-resolved size, which is what the (always runtime-resolving)
			// streaming encoder used to write it. Frame the delegated region with
			// that runtime size, NOT the baked static desc.Size: preferring the
			// static size here makes the streaming decoder under-/over-read the
			// region whenever the runtime specs differ from the static default,
			// so it cannot decode its own valid output (ws14-01). This branch is
			// checked before the static one precisely because such a type has both
			// a concrete desc.Size and a size expression. A shallow delegated type
			// (desc.Size == 0) also lands here.
			sizeVar, verr := ctx.staticSizeVars.getStaticSizeVar(desc)
			if verr != nil {
				return false, verr
			}
			sizeStr = fmt.Sprintf("int(%s)", sizeVar)
		case desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0:
			// A fixed-size delegate is framed at its size, even when that is
			// zero; only a variable-size delegate consumes the region.
			sizeStr = intLitStr(fmt.Sprintf("%d", desc.Size))
		}
		ctx.appendCode(indent, "if buf, err := sszutils.DecodeDelegateBuffer(dec, %s); err != nil {\n", sizeStr)
		ctx.appendCode(indent+1, "return err\n")
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDyn")
		ctx.appendCode(indent, "} else if err = %s.%s(ds, buf%s); err != nil {\n", varName, fn, arg)
		ctx.appendCode(indent+1, "return err\n")
		ctx.appendCode(indent, "}\n")
		ctx.usedDynSpecs = true
		return true, nil
	}

	return false, nil
}

// unmarshalChildMethod emits the call of a child's static buffer method or of
// its streaming decoder, and reports whether it emitted one. useFastSsz says
// whether the static method may be called at all.
//
// A child with a streaming decoder is streamed when it is larger than the
// decoder's buffer: its static method reads the whole value into memory. A
// fixed size within the default buffer size takes the static method. Any
// other size is compared with the decoder's buffer size by the generated
// code, which takes the static method for a region of known length within it
// and whenever it reads from a buffer.
func (ctx *decoderContext) unmarshalChildMethod(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, useFastSsz bool) (bool, error) {
	hasDecoder := desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicDecoder != 0
	sizeGate := ""
	if useFastSsz && hasDecoder {
		if desc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagSizerWidth) != 0 {
			sizeGate = "canSeek || (dec.LengthKnown() && dec.GetLength() <= bufSize)"
			ctx.useSeekable, ctx.useBufSize = true, true
		} else if desc.Size > ssztypes.StreamBufferLimit {
			sizeGate = fmt.Sprintf("%d <= bufSize", desc.Size)
			ctx.useBufSize = true
		}
	}

	callIndent := indent
	if useFastSsz {
		if sizeGate != "" {
			ctx.appendCode(indent, "if %s {\n", sizeGate)
			callIndent++
		}
		appendCustomStaticGuard(ctx.appendCode, callIndent, desc, ctx.exprVars, "unmarshaler", func(errExpr string) string {
			return "return " + typePath.getErrorWith(errExpr)
		})
		sizeStr := "-1"
		switch {
		case desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 &&
			desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions:
			// A fixed-size delegate whose width is read at run time is framed
			// at that width, as the spec-aware branch frames it.
			sizeVar, verr := ctx.staticSizeVars.getStaticSizeVar(desc)
			if verr != nil {
				return false, verr
			}
			sizeStr = fmt.Sprintf("int(%s)", sizeVar)
		case desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0:
			sizeStr = intLitStr(fmt.Sprintf("%d", desc.Size))
		}
		ctx.appendCode(callIndent, "if buf, err := sszutils.DecodeDelegateBuffer(dec, %s); err != nil {\n", sizeStr)
		ctx.appendCode(callIndent+1, "return %s\n", typePath.getErrorWith("err"))
		fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZ")
		ctx.appendCode(callIndent, "} else if err = %s.%s(buf%s); err != nil {\n", varName, fn, arg)
		ctx.appendCode(callIndent+1, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(callIndent, "}\n")
		if sizeGate == "" {
			return true, nil
		}
		ctx.appendCode(indent, "} else {\n")
	}

	if !hasDecoder {
		return false, nil
	}
	fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDecoder")
	ctx.appendCode(callIndent, "if err = %s.%s(ds, dec%s); err != nil {\n\treturn %s\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
	if sizeGate != "" {
		ctx.appendCode(indent, "}\n")
	}
	ctx.usedDynSpecs = true
	return true, nil
}

// unmarshalType generates unmarshal code for any SSZ type, delegating to specific unmarshalers.
func (ctx *decoderContext) unmarshalType(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, isRoot, noBufCheck bool) error {
	if indent > maxEmitNesting {
		return errEmitNesting(ctx.typePrinter, desc)
	}

	// Handle types that have generated methods we can call
	isView := desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if !isRoot && isView {
		if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewDecoder != 0 {
			viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDecoderView")
			ctx.appendCode(indent, "if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
			ctx.appendCode(indent+1, "if err = viewFn(ds, dec); err != nil {\n\treturn err\n}\n")
			ctx.appendCode(indent, "} else {\n\treturn sszutils.ErrNotImplemented\n}\n")
			ctx.usedDynSpecs = true
			return nil
		}

		if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewUnmarshaler != 0 {
			sizeStr := "-1"
			switch {
			case desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 &&
				desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions:
				// A fixed-size view carrying a size expression occupies its
				// runtime-resolved size (see the unmarshaler delegate below).
				sizeVar, verr := ctx.staticSizeVars.getStaticSizeVar(desc)
				if verr != nil {
					return verr
				}
				sizeStr = fmt.Sprintf("int(%s)", sizeVar)
			case desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0:
				sizeStr = intLitStr(fmt.Sprintf("%d", desc.Size))
			}
			ctx.appendCode(indent, "if buf, err := sszutils.DecodeDelegateBuffer(dec, %s); err != nil {\n", sizeStr)
			ctx.appendCode(indent+1, "return err\n")
			viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "UnmarshalSSZDynView")
			ctx.appendCode(indent, "} else if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
			ctx.appendCode(indent+1, "if err = viewFn(ds, buf); err != nil {\n\treturn err\n}\n")
			ctx.appendCode(indent, "} else {\n\treturn sszutils.ErrNotImplemented\n}\n")
			ctx.usedDynSpecs = true
			return nil
		}
	}

	// A static method baked its size and limit tags in and enforces them, so a
	// child with a spec expression anywhere below it is reached through a
	// spec-aware one.
	hasSpecExpr := desc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0
	isFastsszUnmarshaler := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszUnmarshaler != 0
	useFastSsz := isFastsszUnmarshaler && !hasSpecExpr && (!ctx.options.NoFastSsz || ctx.noDynBufferCalls)
	if desc.SszType == ssztypes.SszCustomType {
		// A custom type has no structure to inline, and its methods say
		// whether it needs the spec. A streaming method always carries the
		// spec set, in a static build too, so the type is reached through a
		// spec-aware method whenever it has one and through its static ones
		// only when it has none.
		useFastSsz = isFastsszUnmarshaler && desc.SszCompatFlags&(ssztypes.SszCompatFlagDynamicUnmarshaler|ssztypes.SszCompatFlagDynamicDecoder) == 0
	}
	if !isRoot && !isView {
		done, err := ctx.unmarshalChildMethod(desc, varName, typePath, indent, useFastSsz)
		if err != nil || done {
			return err
		}
	}

	if !isRoot && !isView {
		handled, err := ctx.unmarshalDelegatedMethod(desc, varName, indent)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
	}

	// A cycle member reached without delegation is inlined here, so the level
	// it counts is charged inline (see emitInlineDepthCharge).
	emitInlineDepthCharge(ctx.depthAware, isRoot, isView, ctx.recursion, desc, ctx.appendCode, indent, depthFailErr(ctx.recursion))

	switch desc.SszType {
	case ssztypes.SszBoolType:
		ctx.appendCode(indent, "if val, err := dec.DecodeBool(); err != nil {\n")
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "} else {\n")
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent+1, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, "val", "bool"))
		ctx.appendCode(indent, "}\n")
	case ssztypes.SszUint8Type, ssztypes.SszInt8Type:
		ctx.appendCode(indent, "if val, err := dec.DecodeUint8(); err != nil {\n")
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "} else {\n")
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent+1, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, "val", "uint8"))
		ctx.appendCode(indent, "}\n")

	case ssztypes.SszUint16Type, ssztypes.SszInt16Type:
		ctx.appendCode(indent, "if val, err := dec.DecodeUint16(); err != nil {\n")
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "} else {\n")
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent+1, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, "val", "uint16"))
		ctx.appendCode(indent, "}\n")

	case ssztypes.SszUint32Type, ssztypes.SszInt32Type:
		ctx.appendCode(indent, "if val, err := dec.DecodeUint32(); err != nil {\n")
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "} else {\n")
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		ctx.appendCode(indent+1, "%s = %s(val)\n", ptrVarName, ctx.typePrinter.InnerTypeString(desc))
		ctx.appendCode(indent, "}\n")

	case ssztypes.SszUint64Type, ssztypes.SszInt64Type:
		ctx.appendCode(indent, "if val, err := dec.DecodeUint64(); err != nil {\n")
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "} else {\n")
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0 {
			timeImport := ctx.typePrinter.AddImport(pkgPathTime, pkgPathTime)
			ctx.appendCode(indent+1, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, fmt.Sprintf("%s.Unix(int64(val), 0).UTC()", timeImport), fmt.Sprintf("%s.Time", timeImport)))
		} else {
			ctx.appendCode(indent+1, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, "val", "uint64"))
		}
		ctx.appendCode(indent, "}\n")

	case ssztypes.SszTypeWrapperType:
		if err := ctx.unmarshalTypeWrapper(desc, varName, typePath, indent, noBufCheck); err != nil {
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
		return errCustomMethod(ctx.typePrinter, desc, "decoder", "unmarshaler")

	// extended types
	case ssztypes.SszFloat32Type:
		ctx.appendCode(indent, "if val, err := dec.DecodeUint32(); err != nil {\n")
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "} else {\n")
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		mathImport := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent+1, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, fmt.Sprintf("%s.Float32frombits(val)", mathImport), "float32"))
		ctx.appendCode(indent, "}\n")
	case ssztypes.SszFloat64Type:
		ctx.appendCode(indent, "if val, err := dec.DecodeUint64(); err != nil {\n")
		ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "} else {\n")
		ptrVarName := varName
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ptrVarName = fmt.Sprintf("*(%s)", varName)
		}
		mathImport := ctx.typePrinter.AddImport("math", "math")
		ctx.appendCode(indent+1, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, fmt.Sprintf("%s.Float64frombits(val)", mathImport), "float64"))
		ctx.appendCode(indent, "}\n")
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

// unmarshalTypeWrapper generates decode code for a TypeWrapper, decoding into
// its Data field.
func (ctx *decoderContext) unmarshalTypeWrapper(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, noBufCheck bool) error {
	fieldName := getTypeWrapperFieldName(desc)
	if fieldName == "" {
		return fmt.Errorf("could not determine data field name for wrapper descriptor")
	}
	dataVar := fmt.Sprintf("%s.%s", varName, fieldName)
	// A pointer Data field is written through by the element codec, so it must
	// be allocated first (optionals manage their own allocation).
	if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && desc.ElemDesc.SszType != ssztypes.SszOptionalType && desc.ElemDesc.SszType != ssztypes.SszOptionalListType {
		ctx.appendCode(indent, "if %s == nil {\n\t%s = new(%s)\n}\n", dataVar, dataVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
	}
	return ctx.unmarshalType(desc.ElemDesc, dataVar, typePath, indent, false, noBufCheck)
}

// unmarshalContainer generates unmarshal code for SSZ container (struct) types.
func (ctx *decoderContext) unmarshalContainer(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	staticSize := int64(0)
	staticSizeVars := []string{}
	dynFieldCount := 0
	for _, field := range desc.ContainerDesc.Fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			staticSize += 4
			dynFieldCount++
		} else {
			if field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 {
				sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(field.Type)
				if err != nil {
					return err
				}
				staticSizeVars = append(staticSizeVars, sizeVar)
			} else {
				staticSize += field.Type.Size
			}
		}
	}
	staticSizeVars = append(staticSizeVars, fmt.Sprintf("%d", staticSize))
	platformGuard(ctx.appendCode, indent, ctx.typePrinter, uint64(staticSize), false, "return "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"container size\", uint64(%d))", staticSize)))

	totalStaticSizeExpr := strings.Join(staticSizeVars, "+")
	lenExpr := "dec.GetLength()"
	if len(staticSizeVars) > 1 {
		// The size sum stays uint64 and the comparisons promote the length
		// side instead: an adversarial spec could wrap an int-converted sum
		// negative, turning the EOF check into a pass on a short region.
		ctx.appendCode(indent, "totalSize := %s\n", totalStaticSizeExpr)
		totalStaticSizeExpr = "totalSize"
		lenExpr = "uint64(dec.GetLength())"
	}

	// Read fixed fields and offsets

	startPosVar := fmt.Sprintf("startPos%d", ctx.startPosVarCounter)
	if dynFieldCount > 0 {
		ctx.appendCode(indent, "%s := dec.GetPosition()\n", startPosVar)
		ctx.startPosVarCounter++
	}
	errCode := fmt.Sprintf("sszutils.ErrFixedFieldsEOFFn(dec.GetLength(), %s)", uintLitArg(totalStaticSizeExpr))
	ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", sizeCmpExpr(totalStaticSizeExpr, ">", lenExpr), typePath.getErrorWith(errCode))
	if staticSize <= maxBufferedContainer && decodesAsBuffer(desc) {
		return ctx.unmarshalContainerBuffer(desc, varName, typePath, indent, staticSize)
	}
	// Only an offset after the first checks against maxOffset (the first
	// compares against the static size), so the bound is emitted for two or
	// more dynamic fields. Offsets are 4-byte values, so the bound lives in
	// uint32: a region past the offset range caps, since no offset can
	// address it.
	if dynFieldCount > 1 {
		ctx.appendCode(indent, "maxOffset := uint32(sszutils.Min(uint64(dec.GetLength()), %s.MaxUint32))\n", ctx.typePrinter.AddImport("math", "math"))
	}
	dynamicFields := make([]int, 0)

	for idx, field := range desc.ContainerDesc.Fields {
		fieldPath := typePath.append(field.Name)
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			// Read offset
			ctx.appendCode(indent, "// Field #%d '%s' (offset)\n", idx, field.Name)
			ctx.appendCode(indent, "offset%d, err := dec.DecodeOffset()\n", idx)
			ctx.appendCode(indent, "if err != nil {\n\treturn %s\n}\n", fieldPath.getErrorWith("err"))
			if len(dynamicFields) > 0 {
				errCode = fmt.Sprintf("sszutils.ErrOffsetOutOfRangeFn(offset%d, offset%d, maxOffset)", idx, dynamicFields[len(dynamicFields)-1])
				ctx.appendCode(indent, "if offset%d < offset%d || offset%d > maxOffset {\n\treturn %s\n}\n", idx, dynamicFields[len(dynamicFields)-1], idx, fieldPath.getErrorWith(errCode))
			} else {
				errCode = fmt.Sprintf("sszutils.ErrFirstOffsetMismatchFn(offset%d, %s)", idx, uintLitArg(totalStaticSizeExpr))
				firstOffCmp := fmt.Sprintf("uint64(offset%d) != %s", idx, totalStaticSizeExpr)
				if _, lerr := strconv.ParseUint(totalStaticSizeExpr, 10, 64); lerr == nil {
					firstOffCmp = fmt.Sprintf("offset%d != %s", idx, totalStaticSizeExpr)
				}
				ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", firstOffCmp, fieldPath.getErrorWith(errCode))
			}
			dynamicFields = append(dynamicFields, idx)
		} else {
			// Unmarshal fixed field
			valVar := fmt.Sprintf("%s.%s", varName, field.Name)
			inlineIndent := 0
			isInlinable := ctx.isInlinable(field.Type)
			if !isInlinable {
				valVar = ctx.getValVar()
				ctx.appendCode(indent, "{ // Field #%d '%s' (static)\n", idx, field.Name)
				ctx.appendCode(indent+1, "%s := %s.%s\n", valVar, varName, field.Name)
				inlineIndent = 1
			} else {
				ctx.appendCode(indent, "// Field #%d '%s' (static)\n", idx, field.Name)
			}
			// Optional and optional-list manage their own pointer allocation: nil means absent.
			if field.Type.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && field.Type.SszType != ssztypes.SszOptionalType && field.Type.SszType != ssztypes.SszOptionalListType {
				ctx.appendCode(indent+inlineIndent, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(field.Type))
			}

			if err := ctx.unmarshalType(field.Type, valVar, fieldPath, indent+inlineIndent, false, true); err != nil {
				return err
			}

			if !isInlinable {
				ctx.appendCode(indent, "\t%s.%s = %s\n", varName, field.Name, valVar)
				ctx.appendCode(indent, "}\n")
			}
		}
	}

	// Read dynamic fields
	for idx, fieldIdx := range dynamicFields {
		field := desc.ContainerDesc.Fields[fieldIdx]
		fieldPath := typePath.append(field.Name)
		ctx.appendCode(indent, "{ // Field #%d '%s' (dynamic)\n", fieldIdx, field.Name)
		errCode := fmt.Sprintf("sszutils.ErrFieldNotConsumedFn(dec.GetPosition(), %s+int(offset%d))", startPosVar, fieldIdx)
		ctx.appendCode(indent+1, "if dec.GetPosition() != %s+int(offset%d) {\n\treturn %s\n}\n", startPosVar, fieldIdx, fieldPath.getErrorWith(errCode))

		// The trailing dynamic field runs to the end of the container. An open
		// region expresses that directly: it spans whatever remains of the
		// enclosing region, which equals maxOffset-offsetK when the length is
		// known and is the only correct choice when it is not.
		isTrailing := idx == len(dynamicFields)-1
		if isTrailing {
			ctx.appendCode(indent+1, "dec.PushOpenLimit()\n")
		} else {
			ctx.appendCode(indent+1, "dec.PushLimit(int(offset%d - offset%d))\n", dynamicFields[idx+1], fieldIdx)
		}

		valVar := ctx.getValVar()
		ctx.appendCode(indent+1, "%s := %s.%s\n", valVar, varName, field.Name)

		// Optional and optional-list manage their own pointer allocation: nil means absent.
		if field.Type.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && field.Type.SszType != ssztypes.SszOptionalType && field.Type.SszType != ssztypes.SszOptionalListType {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(field.Type))
		}

		if err := ctx.unmarshalType(field.Type, valVar, fieldPath, indent+1, false, true); err != nil {
			return err
		}

		if isTrailing {
			// An open region's end can only be established by probing for more
			// input, so the trailing field closes with an explicit assertion.
			ctx.appendCode(indent+1, "if err := dec.FinishRegion(); err != nil {\n\treturn %s\n}\n", fieldPath.getErrorWith("err"))
		} else {
			errCode = errCodeTrailingData
			ctx.appendCode(indent+1, "if diff := dec.PopLimit(); diff != 0 {\n\treturn %s\n}\n", fieldPath.getErrorWith(errCode))
		}
		ctx.appendCode(indent+1, "%s.%s = %s\n", varName, field.Name, valVar)
		ctx.appendCode(indent, "}\n")
	}

	return nil
}

// maxBufferedContainer is the largest fixed-size container the decoder reads in
// one piece: the stream decoder's default buffer size, so the read never grows
// a default-sized buffer.
const maxBufferedContainer = sszutils.DefaultStreamDecoderBufSize

// unmarshalDelegateFlags are the methods through which the decoder or the
// buffer unmarshal code may hand a type to its own unmarshal code.
const unmarshalDelegateFlags = ssztypes.SszCompatFlagFastsszUnmarshaler | ssztypes.SszCompatFlagDynamicUnmarshaler |
	ssztypes.SszCompatFlagDynamicDecoder | ssztypes.SszCompatFlagDynamicViewUnmarshaler | ssztypes.SszCompatFlagDynamicViewDecoder

// decodesAsBuffer reports whether desc, a fixed-size type, decodes the same
// from its bytes as from the decoder: nothing in it has a spec expression, and
// nothing below it has its own unmarshal methods (a custom type always does),
// which the buffer code would reach through other methods than the decoder.
func decodesAsBuffer(desc *ssztypes.TypeDescriptor) bool {
	if desc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0 {
		return false
	}
	var children []*ssztypes.TypeDescriptor
	if desc.ContainerDesc != nil {
		for _, field := range desc.ContainerDesc.Fields {
			children = append(children, field.Type)
		}
	}
	if desc.ElemDesc != nil {
		children = append(children, desc.ElemDesc)
	}
	for _, child := range children {
		if child.SszCompatFlags&unmarshalDelegateFlags != 0 || !decodesAsBuffer(child) {
			return false
		}
	}
	return true
}

// unmarshalContainerBuffer reads a fixed-size container in one piece and
// decodes it with the buffer unmarshal code: one decoder call instead of one
// per field. The caller has checked the region holds size bytes.
func (ctx *decoderContext) unmarshalContainerBuffer(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, size int64) error {
	ctx.appendCode(indent, "{\n")
	ctx.appendCode(indent+1, "buf, err := dec.DecodeBytesBuf(%d)\n", size)
	ctx.appendCode(indent+1, "if err != nil {\n\treturn %s\n}\n", typePath.getErrorWith("err"))
	bufCtx := &unmarshalContext{
		appendCode:     ctx.appendCode,
		typePrinter:    ctx.typePrinter,
		options:        ctx.options,
		exprVars:       ctx.exprVars,
		staticSizeVars: ctx.staticSizeVars,
		recursion:      ctx.recursion,
		valVarCounter:  ctx.valVarCounter,
		indexCounter:   ctx.indexCounter,
	}
	if err := bufCtx.unmarshalContainer(desc, varName, typePath, indent+1); err != nil {
		return err
	}
	ctx.valVarCounter = bufCtx.valVarCounter
	ctx.appendCode(indent, "}\n")
	return nil
}

// unmarshalVector generates unmarshal code for SSZ vector (fixed-size array) types.
func (ctx *decoderContext) unmarshalVector(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, noBufCheck bool) error {
	sizeExpression := desc.SizeExpression

	// Set when the vector is backed by a Go array whose length has to bound the
	// resolved size; emitted once the array expression exists.
	arrayBoundPending := false

	// limitVar is the int-domain bound the decode arithmetic uses; limit64 is
	// the uint64-domain form for length checks and error arguments.
	limitVar := ""
	limit64 := ""
	bitlimitVar := ""

	if sizeExpression != nil {
		exprVar, lenErr := vectorLenVar(desc, ctx.exprVars, ctx.staticSizeVars, sizeExpression)
		if lenErr != nil {
			return lenErr
		}

		// The decode arithmetic below runs in the int domain, so the resolved
		// limit binds once as int and every use stays plain.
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
			// the bound is emitted where the length is used.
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
				errCode := fmt.Sprintf("sszutils.ErrByteVectorEOFFn(dec.GetLength(), %s)", uintLitArg(limitVar))
				ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", sizeCmpExpr(limitVar, ">", "dec.GetLength()"), typePath.getErrorWith(errCode))
			}
			expandSlice()
			if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
				ctx.appendCode(indent, "if buf, err := dec.DecodeBytesBuf(%s); err != nil {\n", intLitStr(limitVar))
				ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
				ctx.appendCode(indent, "} else {\n")
				// Assign through the plain (dereferenced) lvalue: valueVar may
				// carry a string(...) cast which is not assignable.
				assignVar := varName
				if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
					assignVar = fmt.Sprintf("*%s", varName)
				}
				ctx.appendCode(indent+1, "%s = %s\n", assignVar, ctx.getCastedValueVar(desc, "buf", ""))
				ctx.appendCode(indent, "}\n")
			} else {
				ctx.appendCode(indent, "if _, err = dec.DecodeBytes(%s[:%s]); err != nil {\n\treturn err\n}\n", indexValueVar, intLitStr(limitVar))
				if bitlimitVar != "" {
					// Only bit-aligned bitvectors (bit size not a multiple of 8)
					// have padding bits. For runtime-resolved bit sizes the
					// alignment is only known at runtime, so guard accordingly.
					checkIndent := indent
					if sizeExpression != nil {
						ctx.appendCode(indent, "if %s %% 8 != 0 {\n", bitlimitVar)
						checkIndent++
					}
					ctx.appendCode(checkIndent, "paddingMask := uint8((uint16(0xff) << (%s %% 8)) & 0xff)\n", bitlimitVar)
					ctx.appendCode(checkIndent, "if %s[%s-1] & paddingMask != 0 {\n", indexValueVar, intLitStr(limitVar))
					errCode := errCodeBitvectorPadding
					ctx.appendCode(checkIndent, "\treturn %s\n", typePath.getErrorWith(errCode))
					ctx.appendCode(checkIndent, "}\n")
					if sizeExpression != nil {
						ctx.appendCode(indent, "}\n")
					}
				}
			}
			return nil
		}

		// static elements
		var fieldSizeVar string
		var err error
		if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 {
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
			sizeExpr := foldedProduct(limitVar, fieldSizeVar)
			errCode := fmt.Sprintf("sszutils.ErrVectorElementsEOFFn(dec.GetLength(), %s)", uintLitArg(sizeExpr))
			ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", sizeCmpExpr(sizeExpr, ">", "dec.GetLength()"), typePath.getErrorWith(errCode))
		}
		expandSlice()

		// bulk uint64 lists
		if isBulkUint64Elem(desc.ElemDesc) {
			ctx.appendCode(indent, "if err = sszutils.DecodeUint64Slice(dec, %s[:%s]); err != nil {\n\treturn %s\n}\n", indexValueVar, intLitStr(limitVar), typePath.getErrorWith("err"))
			return nil
		}

		startPosVar := fmt.Sprintf("startPos%d", ctx.startPosVarCounter)
		ctx.startPosVarCounter++
		ctx.appendCode(indent, "%s := dec.GetPosition()\n", startPosVar)

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "for %s := range %s {\n", indexVar, intLitStr(limitVar))

		valVar := fmt.Sprintf("%s[%s]", indexValueVar, indexVar)
		isInlinable := ctx.isInlinable(desc.ElemDesc)
		if !isInlinable {
			valVar = ctx.getValVar()
			ctx.appendCode(indent, "\t%s := %s[%s]\n", valVar, indexValueVar, indexVar)
		}
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}

		fieldPath := typePath.append("[%d]", indexVar)
		if err := ctx.unmarshalType(desc.ElemDesc, valVar, fieldPath, indent+1, false, true); err != nil {
			return err
		}

		ctx.appendCode(indent+1, "if dec.GetPosition() != %s+int(%s*(%s+1)) {\n", startPosVar, intLitStr(fieldSizeVar), indexVar)
		errCode := fmt.Sprintf("sszutils.ErrStaticElementNotConsumedFn(dec.GetPosition(), %s+int(%s*(%s+1)))", startPosVar, intLitStr(fieldSizeVar), indexVar)
		ctx.appendCode(indent+2, "return %s\n", fieldPath.getErrorWith(errCode))
		ctx.appendCode(indent+1, "}\n")

		if !isInlinable {
			ctx.appendCode(indent, "\t%s[%s] = %s\n", indexValueVar, indexVar, valVar)
		}
		ctx.appendCode(indent, "}\n")
		if bitlimitVar != "" {
			appendElemPaddingCheck(ctx.appendCode, indent, desc.ElemDesc, indexValueVar, intLitStr(limitVar), bitlimitVar, sizeExpression != nil, "", "return "+typePath.getErrorWith(errCodeBitvectorPadding))
		}
	} else {
		// dynamic elements
		ctx.appendCode(indent, "sszLen := dec.GetLength()\n")
		tableSize := foldedProduct(limitVar, "4")
		errCode := fmt.Sprintf("sszutils.ErrVectorOffsetsEOFFn(dec.GetLength(), %s)", uintLitArg(tableSize))
		ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", sizeCmpExpr(tableSize, ">", "sszLen"), typePath.getErrorWith(errCode))
		startPosVar := fmt.Sprintf("startPos%d", ctx.startPosVarCounter)
		ctx.startPosVarCounter++
		ctx.appendCode(indent, "%s := dec.GetPosition()\n", startPosVar)

		// check first offset
		ctx.appendCode(indent, "firstOffset, err := dec.DecodeOffset()\n")
		ctx.appendCode(indent, "if err != nil {\n\treturn %s\n}\n", typePath.getErrorWith("err"))
		errCode = fmt.Sprintf("sszutils.ErrFirstOffsetMismatchFn(firstOffset, %s)", uintLitArg(tableSize))
		ctx.appendCode(indent, "if %s {\n\treturn %s\n}\n", lenCmpExpr("int(firstOffset)", "!=", tableSize), typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "startOffset := int(firstOffset)\n")

		// read offsets
		ctx.appendCode(indent, "var offsets []uint32\n")
		ctx.appendCode(indent, "if canSeek {\n")
		ctx.appendCode(indent+1, "dec.SkipBytes((%s - 1) * 4)\n", intLitStr(limitVar))
		ctx.appendCode(indent, "} else if %s > 1 {\n", limitVar)
		// The declared length is a claim about the input, not a witness of it.
		// Seed the table from the bytes that have arrived and grow as the
		// offsets are read -- each costs four bytes.
		ctx.appendCode(indent+1, "offsetSlices[%d] = sszutils.ExpandSlice(offsetSlices[%d], sszutils.CredibleCount(dec, %s-1, 4))\n", ctx.offsetSliceCounter, ctx.offsetSliceCounter, intLitStr(limitVar))
		ctx.appendCode(indent+1, "offsets = offsetSlices[%d]\n", ctx.offsetSliceCounter)

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent+1, "for %s := range %s-1 {\n", indexVar, intLitStr(limitVar))
		ctx.appendCode(indent+2, "offset, err := dec.DecodeOffset()\n")
		ctx.appendCode(indent+2, "if err != nil {\n")
		ctx.appendCode(indent+3, "return %s\n", typePath.append("[%d:o]", indexVar).getErrorWith("err"))
		ctx.appendCode(indent+2, "}\n")
		ctx.appendCode(indent+2, "offsets = sszutils.GrowSlice(offsets, %s+1, %s-1)\n", indexVar, intLitStr(limitVar))
		ctx.appendCode(indent+2, "offsets[%s] = offset\n", indexVar)
		ctx.appendCode(indent+1, "}\n")
		ctx.appendCode(indent+1, "offsetSlices[%d] = offsets\n", ctx.offsetSliceCounter)
		ctx.appendCode(indent, "}\n")
		ctx.useSeekable = true
		ctx.offsetSliceCounter++
		if ctx.offsetSliceCounter > ctx.offsetSliceLimit {
			ctx.offsetSliceLimit = ctx.offsetSliceCounter
		}

		expandSlice()
		ctx.appendCode(indent, "for %s := range %s {\n", indexVar, intLitStr(limitVar))

		fieldPath := typePath.append("[%d]", indexVar)

		ctx.appendCode(indent+1, "var endOffset int\n")
		ctx.appendCode(indent+1, "if %s < %s-1 {\n", indexVar, intLitStr(limitVar))
		ctx.appendCode(indent+2, "if canSeek {\n")
		ctx.appendCode(indent+3, "endOffset = int(dec.DecodeOffsetAt(%s + int((%s+1)*4)))\n", startPosVar, indexVar)
		ctx.appendCode(indent+2, "} else {\n")
		ctx.appendCode(indent+3, "endOffset = int(offsets[%s])\n", indexVar)
		ctx.appendCode(indent+2, "}\n")
		ctx.appendCode(indent+1, "} else {\n")
		ctx.appendCode(indent+2, "endOffset = sszLen\n")
		ctx.appendCode(indent+1, "}\n")

		ctx.appendCode(indent+1, "if endOffset < startOffset || endOffset > sszLen {\n")
		errCode = "sszutils.ErrElementOffsetOutOfRangeFn(endOffset, startOffset, sszLen)"
		ctx.appendCode(indent+2, "return %s\n", fieldPath.getErrorWith(errCode))
		ctx.appendCode(indent+1, "}\n")

		// The trailing element runs to the end of the vector, so it takes an
		// open region: the whole remainder of the enclosing region, whether or
		// not that region's extent is known yet.
		ctx.appendCode(indent+1, "if %s < %s-1 {\n", indexVar, intLitStr(limitVar))
		ctx.appendCode(indent+2, "dec.PushLimit(endOffset - startOffset)\n")
		ctx.appendCode(indent+1, "} else {\n")
		ctx.appendCode(indent+2, "dec.PushOpenLimit()\n")
		ctx.appendCode(indent+1, "}\n")
		ctx.appendCode(indent+1, "startOffset = endOffset\n")

		valVar := ctx.getValVar()
		ctx.appendCode(indent+1, "%s := %s[%s]\n", valVar, indexValueVar, indexVar)
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}

		if err := ctx.unmarshalType(desc.ElemDesc, valVar, fieldPath, indent+1, false, true); err != nil {
			return err
		}

		ctx.appendCode(indent+1, "if %s < %s-1 {\n", indexVar, intLitStr(limitVar))
		errCode = errCodeTrailingData
		ctx.appendCode(indent+2, "if diff := dec.PopLimit(); diff != 0 {\n\treturn %s\n}\n", fieldPath.getErrorWith(errCode))
		ctx.appendCode(indent+1, "} else if err := dec.FinishRegion(); err != nil {\n")
		ctx.appendCode(indent+2, "return %s\n", fieldPath.getErrorWith("err"))
		ctx.appendCode(indent+1, "}\n")

		ctx.appendCode(indent+1, "%s[%s] = %s\n", indexValueVar, indexVar, valVar)
		ctx.appendCode(indent, "}\n")

		ctx.offsetSliceCounter--
	}

	return nil
}

// unmarshalList generates unmarshal code for SSZ list (variable-size array) types.
func (ctx *decoderContext) unmarshalList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression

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
	cappedMaxVar := func() string {
		return intCapExpr(maxVar)
	}
	growthLimit := func() string {
		if hasMax {
			return cappedMaxVar()
		}
		return "-1"
	}

	valueVar := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		targetType := ""
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
			targetType = typeNameString
		}
		valueVar = ctx.getValueVar(desc, varName, targetType)
	}

	indexValueVar := valueVar
	if strings.HasPrefix(valueVar, "*") {
		indexValueVar = fmt.Sprintf("(%s)", valueVar)
	}

	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		// static byte arrays
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
			// A byte list runs to the end of its region, so its length is only
			// knowable at EOF when the region is open. DecodeByteListInto covers
			// both regimes: it reuses the destination slice when the length is
			// known and reads to EOF otherwise, applying ssz-max as a read cap
			// either way so an over-long payload is never allocated.
			maxArg := "-1"
			if hasMax {
				maxArg = cappedMaxVar()
			}
			if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
				ctx.appendCode(indent, "if buf, err := sszutils.DecodeByteListInto(dec, nil, %s); err != nil {\n", maxArg)
				ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
				ctx.appendCode(indent, "} else {\n")
				// Assign through the plain (dereferenced) lvalue: valueVar may
				// carry a string(...) cast which is not assignable.
				assignVar := varName
				if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
					assignVar = fmt.Sprintf("*%s", varName)
				}
				ctx.appendCode(indent+1, "%s = %s\n", assignVar, ctx.getCastedValueVar(desc, "buf", ""))
				ctx.appendCode(indent, "}\n")
				return nil
			}

			ctx.appendCode(indent, "if buf, err := sszutils.DecodeByteListInto(dec, %s, %s); err != nil {\n", indexValueVar, maxArg)
			ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
			ctx.appendCode(indent, "} else {\n")
			ctx.appendCode(indent+1, "%s = %s\n", valueVar, ctx.getCastedValueVar(desc, "buf", ""))
			ctx.appendCode(indent, "}\n")
			return nil
		}

		// bulk uint64 lists
		if isBulkUint64Elem(desc.ElemDesc) {
			maxArg := "-1"
			if hasMax {
				maxArg = cappedMaxVar()
			}
			ctx.appendCode(indent, "if buf, err := sszutils.DecodeUint64ListInto(dec, %s, %s); err != nil {\n", valueVar, maxArg)
			ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
			ctx.appendCode(indent, "} else {\n")
			ctx.appendCode(indent+1, "%s = buf\n", valueVar)
			ctx.appendCode(indent, "}\n")
			return nil
		}

		// static elements
		var fieldSizeVar string
		var err error
		if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 {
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

		// fieldSizeVar is non-zero: a literal is never 0 and a dynssz-size
		// resolving to 0 is rejected unless a positive static fallback takes
		// over, while a run-time size is checked above. So the division below
		// cannot trap and the until-EOF loop always makes progress.

		// The element count comes from the region length, which is not knowable
		// up front when the region is open. In that case itemCount stays -1 and
		// the loop below consumes elements until the input runs out, applying
		// ssz-max per element instead of once up front.
		//
		// A region only lacks a declared element count when it is open, which
		// happens for the trailing dynamic child alone. Everything else has the
		// count from its region length, so the alignment and ssz-max checks
		// still apply -- they cost nothing and reject a malformed declaration
		// immediately. Only the allocation has to distrust the count, since a
		// declared extent is not evidence the bytes arrived.
		// A declared element size past the target's int range cannot be
		// produced there; the guard above the capped literal makes the
		// division, the alignment check and the sizing portable.
		platformGuard(ctx.appendCode, indent, ctx.typePrinter, uint64(desc.ElemDesc.Size), false, "return "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"list element size\", %s)", uintLitArg(fieldSizeVar))))
		ctx.appendCode(indent, "itemCount := -1\n")
		ctx.appendCode(indent, "if !dec.RegionOpen() {\n")
		if fieldSizeVar == "1" {
			ctx.appendCode(indent+1, "itemCount = dec.GetLength()\n")
		} else {
			ctx.appendCode(indent+1, "sszLen := dec.GetLength()\n")
			errCode := fmt.Sprintf("sszutils.ErrListNotAlignedFn(sszLen, %s)", uintLitArg(fieldSizeVar))
			ctx.appendCode(indent+1, "if sszLen%%%s != 0 {\n\treturn %s\n}\n", intLitStr(fieldSizeVar), typePath.getErrorWith(errCode))
			ctx.appendCode(indent+1, "itemCount = sszLen / %s\n", intLitStr(fieldSizeVar))
		}
		if hasMax {
			errCode := fmt.Sprintf("sszutils.ErrListLengthFn(itemCount, %s)", uintLitArg(maxVar))
			ctx.appendCode(indent+1, "if %s {\n\treturn %s\n}\n", uintCmpExpr("itemCount", ">", maxVar), typePath.getErrorWith(errCode))
		}
		ctx.appendCode(indent+1, "%s = sszutils.SizeListSlice(dec, %s, itemCount, %s)\n", valueVar, valueVar, intLitStr(fieldSizeVar))
		ctx.appendCode(indent, "} else {\n")
		ctx.appendCode(indent+1, "%s = sszutils.GrowSlice(%s, 0, %s)\n", valueVar, valueVar, growthLimit())
		ctx.appendCode(indent, "}\n")

		startPosVar := fmt.Sprintf("startPos%d", ctx.startPosVarCounter)
		ctx.startPosVarCounter++
		ctx.appendCode(indent, "%s := dec.GetPosition()\n", startPosVar)

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "for %s := 0; itemCount < 0 || %s < itemCount; %s++ {\n", indexVar, indexVar, indexVar)
		// Open region: stop at end of input, and bound growth per element.
		ctx.appendCode(indent+1, "if itemCount < 0 {\n")
		ctx.appendCode(indent+2, "if more, err := dec.More(); err != nil {\n")
		ctx.appendCode(indent+3, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent+2, "} else if !more {\n")
		ctx.appendCode(indent+3, "break\n")
		ctx.appendCode(indent+2, "}\n")
		// ssz-max bounds the list while its extent is still unknown.
		if hasMax {
			errCode := fmt.Sprintf("sszutils.ErrListLengthFn(%s+1, %s)", indexVar, uintLitArg(maxVar))
			ctx.appendCode(indent+2, "if uint64(%s) >= %s {\n\treturn %s\n}\n", indexVar, maxVar, typePath.getErrorWith(errCode))
		}
		ctx.appendCode(indent+2, "%s = sszutils.GrowSlice(%s, %s+1, %s)\n", valueVar, valueVar, indexVar, growthLimit())
		ctx.appendCode(indent+1, "}\n")
		// The count was declared rather than witnessed, so the slice was seeded
		// from delivered bytes; extend it as the rest arrives. When the extent
		// was known this is already full length and never taken.
		ctx.appendCode(indent+1, "if %s >= len(%s) {\n", indexVar, indexValueVar)
		ctx.appendCode(indent+2, "%s = sszutils.GrowSlice(%s, %s+1, %s)\n", valueVar, valueVar, indexVar, growthLimit())
		ctx.appendCode(indent+1, "}\n")

		valVar := fmt.Sprintf("%s[%s]", indexValueVar, indexVar)
		isInlinable := ctx.isInlinable(desc.ElemDesc)
		if !isInlinable {
			valVar = ctx.getValVar()
			ctx.appendCode(indent+1, "%s := %s[%s]\n", valVar, indexValueVar, indexVar)
		}
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}

		fieldPath := typePath.append("[%d]", indexVar)
		if err := ctx.unmarshalType(desc.ElemDesc, valVar, fieldPath, indent+1, false, true); err != nil {
			return err
		}

		ctx.appendCode(indent+1, "if dec.GetPosition() != %s+int(%s*(%s+1)) {\n", startPosVar, intLitStr(fieldSizeVar), indexVar)
		errCode := fmt.Sprintf("sszutils.ErrStaticElementNotConsumedFn(dec.GetPosition(), %s+int(%s*(%s+1)))", startPosVar, intLitStr(fieldSizeVar), indexVar)
		ctx.appendCode(indent+2, "return %s\n", fieldPath.getErrorWith(errCode))
		ctx.appendCode(indent+1, "}\n")

		if !isInlinable {
			ctx.appendCode(indent+1, "%s[%s] = %s\n", indexValueVar, indexVar, valVar)
		}
		ctx.appendCode(indent, "}\n")
	} else {
		// dynamic elements

		// check first offset
		ctx.appendCode(indent, "startOffset := uint32(0)\n")
		startPosVar := fmt.Sprintf("startPos%d", ctx.startPosVarCounter)
		ctx.startPosVarCounter++
		ctx.appendCode(indent, "%s := dec.GetPosition()\n", startPosVar)
		// An empty region means "empty list", so emptiness is a semantic
		// discriminator and has to be answered by probing the reader when the
		// region's extent is not yet known. The probe may discover EOF, which
		// makes the length exact, so sszLen is read afterwards.
		ctx.appendCode(indent, "listEmpty, err := sszutils.RegionEmpty(dec)\n")
		ctx.appendCode(indent, "if err != nil {\n\treturn %s\n}\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "sszLen := dec.GetLength()\n")
		ctx.appendCode(indent, "if !listEmpty {\n")
		ctx.appendCode(indent+1, "startOffset, err = dec.DecodeOffset()\n")
		ctx.appendCode(indent+1, "if err != nil {\n\treturn %s\n}\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent, "}\n")
		ctx.appendCode(indent, "itemCount := int(startOffset / 4)\n")

		// itemCount is derived from the untrusted first offset, so the range
		// check must gate the offset-table allocation below; validating here
		// (before the allocation) bounds it to the actual region length, as the
		// reflection path does.
		errCode := "sszutils.ErrInvalidListStartOffsetFn(startOffset, sszLen)"
		// A zero first offset in a non-empty region is rejected (it would
		// otherwise decode as an empty list), matching the buffer path. The
		// length bound compares in the unsigned domain: on a 32-bit platform
		// int(startOffset) can wrap negative and would slip through.
		ctx.appendCode(indent, "if startOffset%%4 != 0 || uint64(startOffset) > uint64(sszLen) || (sszLen != 0 && startOffset == 0) {\n\treturn %s\n}\n", typePath.getErrorWith(errCode))
		if hasMax {
			errCode = fmt.Sprintf("sszutils.ErrListLengthFn(itemCount, %s)", uintLitArg(maxVar))
			ctx.appendCode(indent, "if uint64(startOffset)/4 > %s {\n\treturn %s\n}\n", maxVar, typePath.getErrorWith(errCode))
		}
		// The offset table declares the count, but only the region can prove the
		// bodies exist -- see the buffer path. LengthKnown is re-read here because
		// the RegionEmpty probe above may have discovered EOF, which collapses an
		// open region to a known length; without a known length sszLen is the
		// stream allowance rather than the region, and bounds nothing.
		// A spec-driven minimum is emitted as an expression, not a constant; see
		// the buffer path.
		if minElemSize, positiveGuard, ok := minSizeExpr(desc.ElemDesc, ctx.staticSizeVars, ctx.options); ok {
			guard := ""
			if positiveGuard != "" {
				guard = fmt.Sprintf("%s > 0 && ", positiveGuard)
			}
			errCode = fmt.Sprintf("sszutils.ErrListRegionTooSmallFn(itemCount, %s, sszLen-int(startOffset))", uintLitArg(minElemSize))
			regionCmp := fmt.Sprintf("uint64(itemCount) > uint64(sszLen-int(startOffset))/(%s)", minElemSize)
			if _, lerr := strconv.ParseUint(minElemSize, 10, 64); lerr == nil && !bigLiteral(minElemSize) {
				regionCmp = fmt.Sprintf("itemCount > (sszLen-int(startOffset))/(%s)", minElemSize)
			}
			ctx.appendCode(indent, "if dec.LengthKnown() && %s%s {\n\treturn %s\n}\n", guard, regionCmp, typePath.getErrorWith(errCode))
		}

		// read offsets
		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "var offsets []uint32\n")
		ctx.appendCode(indent, "if itemCount > 1 {\n")
		ctx.appendCode(indent+1, "if canSeek {\n")
		ctx.appendCode(indent+2, "dec.SkipBytes((itemCount - 1) * 4)\n")
		ctx.appendCode(indent+1, "} else {\n")
		// itemCount is derived from the first offset, so it is declared by the
		// input rather than witnessed by it. Seed the table from the bytes that
		// have arrived and grow as the offsets are read -- each costs four bytes.
		ctx.appendCode(indent+2, "offsetSlices[%d] = sszutils.ExpandSlice(offsetSlices[%d], sszutils.CredibleCount(dec, itemCount-1, 4))\n", ctx.offsetSliceCounter, ctx.offsetSliceCounter)
		ctx.appendCode(indent+2, "offsets = offsetSlices[%d]\n", ctx.offsetSliceCounter)
		ctx.appendCode(indent+2, "for %s := range itemCount-1 {\n", indexVar)
		ctx.appendCode(indent+3, "offset, err := dec.DecodeOffset()\n")
		ctx.appendCode(indent+3, "if err != nil {\n")
		ctx.appendCode(indent+4, "return %s\n", typePath.append("[%d:o]", indexVar).getErrorWith("err"))
		ctx.appendCode(indent+3, "}\n")
		ctx.appendCode(indent+3, "offsets = sszutils.GrowSlice(offsets, %s+1, itemCount-1)\n", indexVar)
		ctx.appendCode(indent+3, "offsets[%s] = offset\n", indexVar)
		ctx.appendCode(indent+2, "}\n")
		ctx.appendCode(indent+2, "offsetSlices[%d] = offsets\n", ctx.offsetSliceCounter)
		ctx.appendCode(indent+1, "}\n")
		ctx.appendCode(indent, "}\n")
		ctx.useSeekable = true
		ctx.offsetSliceCounter++
		if ctx.offsetSliceCounter > ctx.offsetSliceLimit {
			ctx.offsetSliceLimit = ctx.offsetSliceCounter
		}

		ctx.appendCode(indent, "%s = sszutils.PreallocateDecodeSlice(dec, %s, itemCount)\n", valueVar, valueVar)

		fieldPath := typePath.append("[%d]", indexVar)
		// Bind the last index to a uniquely named variable before the loop. A
		// nested list declares its own itemCount inside this loop body, between
		// the push and the pop, so reading "itemCount" at both points would
		// silently compare against two different lists.
		lastIdxVar := fmt.Sprintf("lastIdx%d", ctx.startPosVarCounter)
		ctx.startPosVarCounter++
		ctx.appendCode(indent, "%s := itemCount - 1\n", lastIdxVar)
		ctx.appendCode(indent, "curOffset := int(startOffset)\n")
		ctx.appendCode(indent, "for %s := range itemCount {\n", indexVar)

		ctx.appendCode(indent+1, "var endOffset int\n")
		ctx.appendCode(indent+1, "if %s < %s {\n", indexVar, lastIdxVar)
		ctx.appendCode(indent+2, "if canSeek {\n")
		ctx.appendCode(indent+3, "endOffset = int(dec.DecodeOffsetAt(%s + int((%s+1)*4)))\n", startPosVar, indexVar)
		ctx.appendCode(indent+2, "} else {\n")
		ctx.appendCode(indent+3, "endOffset = int(offsets[%s])\n", indexVar)
		ctx.appendCode(indent+2, "}\n")
		ctx.appendCode(indent+1, "} else {\n")
		ctx.appendCode(indent+2, "endOffset = sszLen\n")
		ctx.appendCode(indent+1, "}\n")
		ctx.appendCode(indent+1, "if endOffset < curOffset || endOffset > sszLen {\n")
		errCode = "sszutils.ErrElementOffsetOutOfRangeFn(endOffset, curOffset, sszLen)"
		ctx.appendCode(indent+2, "return %s\n", fieldPath.getErrorWith(errCode))
		ctx.appendCode(indent+1, "}\n")
		ctx.appendCode(indent+1, "if %s >= len(%s) {\n", indexVar, indexValueVar)
		ctx.appendCode(indent+2, "chunkLen := cap(%s)\n", indexValueVar)
		ctx.appendCode(indent+2, "if chunkLen == len(%s) {\n", indexValueVar)
		ctx.appendCode(indent+3, "chunkLen = sszutils.Max(sszutils.Max(%s+1, 8), len(%s)*2)\n", indexVar, indexValueVar)
		ctx.appendCode(indent+2, "}\n")
		ctx.appendCode(indent+2, "%s = sszutils.GrowSlice(%s, sszutils.Min(itemCount, chunkLen), itemCount)\n", valueVar, valueVar)
		ctx.appendCode(indent+1, "}\n")

		// The trailing element runs to the end of the list, so it takes an open
		// region: the whole remainder of the enclosing region, whether or not
		// that region's extent is known yet.
		ctx.appendCode(indent+1, "if %s < %s {\n", indexVar, lastIdxVar)
		ctx.appendCode(indent+2, "dec.PushLimit(endOffset - curOffset)\n")
		ctx.appendCode(indent+1, "} else {\n")
		ctx.appendCode(indent+2, "dec.PushOpenLimit()\n")
		ctx.appendCode(indent+1, "}\n")
		ctx.appendCode(indent+1, "curOffset = endOffset\n")

		valVar := ctx.getValVar()
		ctx.appendCode(indent+1, "%s := %s[%s]\n", valVar, indexValueVar, indexVar)
		if desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
			ctx.appendCode(indent+1, "if %s == nil {\n\t%s = new(%s)\n}\n", valVar, valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		}
		if err := ctx.unmarshalType(desc.ElemDesc, valVar, fieldPath, indent+1, false, true); err != nil {
			return err
		}
		ctx.appendCode(indent+1, "if %s < %s {\n", indexVar, lastIdxVar)
		errCode = errCodeTrailingData
		ctx.appendCode(indent+2, "if diff := dec.PopLimit(); diff != 0 {\n\treturn %s\n}\n", fieldPath.getErrorWith(errCode))
		ctx.appendCode(indent+1, "} else if err := dec.FinishRegion(); err != nil {\n")
		ctx.appendCode(indent+2, "return %s\n", fieldPath.getErrorWith("err"))
		ctx.appendCode(indent+1, "}\n")
		ctx.appendCode(indent+1, "%s[%s] = %s\n", indexValueVar, indexVar, valVar)
		ctx.appendCode(indent, "}\n")

		ctx.offsetSliceCounter--
	}

	return nil
}

// unmarshalBitlist generates unmarshal code for SSZ bitlist types.
func (ctx *decoderContext) unmarshalBitlist(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression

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
		valueVar = fmt.Sprintf("(*%s)", varName)
	}
	// A bitlist has no internal framing -- its terminator is the last byte of
	// the region -- so the payload always runs to the region end, which is only
	// discoverable at EOF when the region is open. The ssz-max bound is a byte
	// count either way (Limit/8+1 including the termination bit), so it doubles
	// as a read cap and an over-long payload is never allocated.
	bitlistMaxArg := "-1"
	if hasMax {
		// The byte cap divides in uint64 before capping to int; capping the bit
		// limit first would round the cap down a byte for limits past MaxInt.
		var bitlistCap string
		switch v, err := strconv.ParseUint(maxVar, 10, 64); {
		case err == nil && v/8 >= math.MaxInt32:
			bitlistCap = fmt.Sprintf("sszutils.CapToInt(%d)", v/8+1)
		case err == nil:
			bitlistCap = fmt.Sprintf("(%s / 8) + 1", maxVar)
		default:
			bitlistCap = fmt.Sprintf("sszutils.CapToInt(%s/8 + 1)", maxVar)
		}
		ctx.appendCode(indent, "bitlistMaxBytes := %s\n", bitlistCap)
		bitlistMaxArg = "bitlistMaxBytes"
	}
	dstArg, decoded := valueVar, "buf"
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
		// A named uint8 element is viewed as a byte without copying, in both
		// directions.
		dstArg = fmt.Sprintf("sszutils.ByteSlice(%s[:])", valueVar)
		decoded = fmt.Sprintf("sszutils.BytesAs[%s](buf)", ctx.typePrinter.TypeString(desc.ElemDesc))
	}
	ctx.appendCode(indent, "if buf, err := sszutils.DecodeByteListInto(dec, %s, %s); err != nil {\n", dstArg, bitlistMaxArg)
	ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
	ctx.appendCode(indent, "} else {\n")
	ctx.appendCode(indent+1, "%s = %s\n", valueVar, ctx.getCastedValueVar(desc, decoded, ""))
	ctx.appendCode(indent, "}\n")
	ctx.appendCode(indent, "blen := len(%s)\n", valueVar)
	ctx.appendCode(indent, "if blen == 0 || %s[blen-1] == 0x00 {\n", valueVar)
	errCode := errCodeBitlistNotTerminated
	ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	if hasMax {
		bitsPkgName := ctx.typePrinter.AddImport("math/bits", "bits")
		lastByte := fmt.Sprintf("%s[blen-1]", valueVar)
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
			lastByte = "uint8(" + lastByte + ")"
		}
		ctx.appendCode(indent, "bitCount := uint64(blen-1)*8 + uint64(%s.Len8(%s)) - 1\n", bitsPkgName, lastByte)
		errCode := fmt.Sprintf("sszutils.ErrBitlistLengthFn(bitCount, %s)", uintLitArg(maxVar))
		ctx.appendCode(indent, "if bitCount > %s {\n\treturn %s\n}\n", maxVar, typePath.getErrorWith(errCode))
	}

	return nil
}

// unmarshalUnion generates unmarshal code for SSZ union types.
func (ctx *decoderContext) unmarshalUnion(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// Read selector
	ctx.appendCode(indent, "selector, err := dec.DecodeUint8()\n")
	ctx.appendCode(indent, "if err != nil {\n\treturn %s\n}\n", typePath.getErrorWith("err"))
	ctx.appendCode(indent, "%s.Variant = selector\n", varName)
	ctx.appendCode(indent, "switch selector {\n")

	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
		// The None option carries no value, so its region is the bare selector
		// byte (trailing bytes surface through the surrounding region checks).
		ctx.appendCode(indent, "case 0:\n")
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
		valVar := ctx.getValVar()
		ctx.appendCode(indent, "\tvar %s %s\n", valVar, variantType)
		// A pointer variant is written through by the element codec, so it must
		// be allocated first (optionals manage their own allocation).
		if variantDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && variantDesc.SszType != ssztypes.SszOptionalType && variantDesc.SszType != ssztypes.SszOptionalListType {
			ctx.appendCode(indent+1, "%s = new(%s)\n", valVar, ctx.typePrinter.InnerTypeString(variantDesc))
		}
		if err := ctx.unmarshalType(variantDesc, valVar, typePath.append(fmt.Sprintf("[v:%d]", variant)), indent+1, false, true); err != nil {
			return err
		}
		ctx.appendCode(indent, "\t%s.Data = %s\n", varName, valVar)
	}

	ctx.appendCode(indent, "default:\n")
	errCode := errCodeInvalidUnionVariant
	ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	return nil
}

// unmarshalOptional generates unmarshal code for SSZ optional types.
func (ctx *decoderContext) unmarshalOptional(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	ctx.appendCode(indent, "if hasVal, err := dec.DecodeBool(); err != nil {\n")
	ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
	ctx.appendCode(indent, "} else if hasVal {\n")
	valVar := ctx.getValVar()
	ctx.appendCode(indent+1, "var %s %s\n", valVar, ctx.typePrinter.TypeString(desc.ElemDesc))
	if err := ctx.unmarshalType(desc.ElemDesc, valVar, typePath, indent+1, false, true); err != nil {
		return err
	}
	// Assign a fresh pointer rather than dereferencing varName — varName may be
	// nil here since optional manages its own allocation.
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		ctx.appendCode(indent+1, "%s = &%s\n", varName, valVar)
	} else {
		ctx.appendCode(indent+1, "%s = %s\n", varName, valVar)
	}
	ctx.appendCode(indent, "} else {\n")
	ctx.appendCode(indent+1, "%s = nil\n", varName)
	ctx.appendCode(indent, "}\n")
	return nil
}

// unmarshalOptionalList generates unmarshal code for optional-list (canonical List[T, 1]).
//
// Empty buffer → nil pointer. Otherwise: if the element is dynamic, read and
// validate a 4-byte offset header (must equal 4); then unmarshal the single
// element and assign a fresh pointer to it.
func (ctx *decoderContext) unmarshalOptionalList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 &&
		desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions {
		// A delegate's sizer is only known at run time; a present element of
		// zero size would be indistinguishable from an absent one.
		sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
		if err != nil {
			return err
		}
		ctx.appendCode(indent, "if %s == 0 {\n\treturn %s\n}\n", sizeVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "optional-list element size resolved to 0")`))
	}
	// An empty region means "absent", so emptiness is a semantic discriminator
	// here rather than a validation check and has to be answered by probing the
	// reader when the region's extent is not yet known.
	ctx.appendCode(indent, "optEmpty, err := sszutils.RegionEmpty(dec)\n")
	ctx.appendCode(indent, "if err != nil {\n\treturn %s\n}\n", typePath.getErrorWith("err"))
	ctx.appendCode(indent, "if optEmpty {\n")
	ctx.appendCode(indent+1, "%s = nil\n", varName)
	ctx.appendCode(indent, "} else {\n")
	if desc.ElemDesc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
		errCodeEOF := "sszutils.ErrListOffsetsEOFFn(dec.GetLength(), 4)"
		ctx.appendCode(indent+1, "if dec.LengthKnown() && dec.GetLength() < 4 {\n\treturn %s\n}\n", typePath.getErrorWith(errCodeEOF))
		ctx.appendCode(indent+1, "if firstOffset, err := dec.DecodeOffset(); err != nil {\n")
		ctx.appendCode(indent+2, "return %s\n", typePath.getErrorWith("err"))
		ctx.appendCode(indent+1, "} else if firstOffset != 4 {\n")
		errCodeOffset := "sszutils.ErrFirstOffsetMismatchFn(firstOffset, uint32(4))"
		ctx.appendCode(indent+2, "return %s\n", typePath.getErrorWith(errCodeOffset))
		ctx.appendCode(indent+1, "}\n")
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
func (ctx *decoderContext) unmarshalBigInt(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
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
	// Enforce the ssz-max before reading the region, symmetrically with the
	// buffer path, whether the limit is static or resolved from the spec.
	bigIntMaxArg := "-1"
	if limit := bigIntLimit(desc, ctx.exprVars, ctx.options); limit != "" {
		limitErr := fmt.Sprintf("sszutils.NewSszErrorf(sszutils.ErrListTooBig, \"big.Int payload length %%d exceeds maximum %%d\", dec.GetLength(), %s)", uintLitArg(limit))
		ctx.appendCode(indent, "if dec.LengthKnown() && uint64(dec.GetLength()) > %s {\n\treturn %s\n}\n", limit, typePath.getErrorWith(limitErr))
		// The read cap is an int; a limit past the platform's range caps to
		// it, which the comparison above has already shown the region to fit.
		bigIntMaxArg = intCapExpr(limit)
	}
	// The magnitude has no internal framing, so the payload runs to the region
	// end -- only discoverable at EOF when the region is open. The ssz-max bound
	// doubles as a read cap so an over-long payload is never allocated.
	// sign byte (0 = non-negative, 1 = negative) followed by the minimal
	// big-endian magnitude; the same canonicality checks as the buffer path.
	ctx.appendCode(indent, "if buf, err := sszutils.DecodeByteListInto(dec, nil, %s); err != nil {\n", bigIntMaxArg)
	ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith("err"))
	ctx.appendCode(indent, "} else if len(buf) == 0 {\n")
	ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith(emptyErr))
	ctx.appendCode(indent, "} else if buf[0] > 1 {\n")
	ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith(signErr))
	ctx.appendCode(indent, "} else if len(buf) > 1 && buf[1] == 0 {\n")
	ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith(leadZeroErr))
	ctx.appendCode(indent, "} else if buf[0] == 1 && len(buf) == 1 {\n")
	ctx.appendCode(indent+1, "return %s\n", typePath.getErrorWith(negZeroErr))
	ctx.appendCode(indent, "} else {\n")
	ctx.appendCode(indent+1, "%s := %s.NewInt(0)\n", valVar, bigImport)
	ctx.appendCode(indent+1, "%s.SetBytes(buf[1:])\n", valVar)
	ctx.appendCode(indent+1, "if buf[0] == 1 {\n\t\t%s.Neg(%s)\n\t}\n", valVar, valVar)
	ctx.appendCode(indent+1, "%s = %s\n", ptrVarName, ctx.getCastedValueVar(desc, fmt.Sprintf("*%s", valVar), "big.Int"))
	ctx.appendCode(indent, "}\n")
	return nil
}
