// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package codegen

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

// hashTreeRootContext contains the state and utilities for generating hash tree root methods.
//
// This context structure maintains the necessary state during the hash tree root code
// generation process, including code building utilities, variable management, and
// options that control the generation behavior.
//
// Fields:
//   - appendCode: Function to append formatted code with proper indentation
//   - typePrinter: Type name formatter and import tracker
//   - options: Code generation options controlling output behavior
//   - usedDynSpecs: Flag tracking whether generated code uses dynamic SSZ functionality
//   - valVarCounter: Counter for generating unique variable names during code generation
type hashTreeRootContext struct {
	appendCode     func(indent int, code string, args ...any)
	typePrinter    *TypePrinter
	options        *CodeGeneratorOptions
	exprVars       *exprVarGenerator
	staticSizeVars *staticSizeVarGenerator
	usedDynSpecs   bool
	// otherHashDynSpecs is set when the specs are used by nothing but a
	// branch taken under another hash than SHA256. The type keeps its static
	// methods then: they pass the global specs on.
	otherHashDynSpecs bool
	valVarCounter     int
	indexCounter      int
	recursion         *recursionBound
	// depthAware is set while emitting a type that lies on a recursive cycle,
	// where the body runs inside a depth-carrying method and can pass the depth
	// on to a cyclic child.
	depthAware bool
}

// withHasherOf returns the hasher package call that runs the argument-less
// root methods of a type: the SHA256 default, or the hash the type declares
// with ssz-hash, looked up by its name.
func withHasherOf(rootTypeDesc *ssztypes.TypeDescriptor) string {
	if name := rootTypeDesc.HashAlgorithm; name != "" && name != "sha256" {
		return fmt.Sprintf("WithNamedHasher(%q, ", name)
	}

	return "WithDefaultHasher("
}

// generateHashTreeRoot generates hash tree root methods for a specific type.
//
// This function creates the complete set of hash tree root methods for a type, including:
//   - HashTreeRootWithDyn for dynamic specification support
//   - HashTreeRootWith for static/legacy compatibility
//   - HashTreeRoot for legacy fastssz compatibility (if requested)
//
// The generated methods compute SSZ hash tree roots according to the SSZ specification,
// handling nested structures, variable-length fields, and proper Merkle tree
// construction. Hash tree roots are essential for cryptographic commitments
// and Merkle proof generation.
//
// Parameters:
//   - rootTypeDesc: Type descriptor containing complete SSZ hashing metadata
//   - codeBuilder: String builder to append generated method code to
//   - typePrinter: Type formatter for handling imports and type names
//   - viewName: Name of the view type for function name postfix (empty string for data type)
//   - options: Generation options controlling which methods to create
//
// Returns:
//   - error: An error if code generation fails
func generateHashTreeRoot(rootTypeDesc *ssztypes.TypeDescriptor, codeBuilder *strings.Builder, typePrinter *TypePrinter, viewName string, options *CodeGeneratorOptions, set *specSetGenerator) error {
	codeBuf := strings.Builder{}
	ctx := &hashTreeRootContext{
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
	ctx.staticSizeVars = newStaticSizeVarGenerator(typePrinter, options, ctx.exprVars)
	ctx.recursion = newRecursionBound(rootTypeDesc, options)
	ctx.depthAware = ctx.recursion.threads(rootTypeDesc)

	// Generate main function signature
	typeName := typePrinter.TypeString(rootTypeDesc)

	// Generate hash tree root code
	if err := ctx.hashType(rootTypeDesc, "t", typePathList{}, 0, true, false); err != nil {
		return err
	}

	if ctx.exprVars.used {
		ctx.usedDynSpecs = true
	}

	genDynamicFn := !options.WithoutDynamicExpressions || viewName != ""
	genStaticFn := (options.WithoutDynamicExpressions || options.CreateLegacyFn) && viewName == ""

	if genDynamicFn && !ctx.usedDynSpecs && viewName == "" {
		genStaticFn = true
	}
	if ctx.otherHashDynSpecs {
		ctx.usedDynSpecs = true
	}

	// Static hash tree root function
	if genStaticFn {
		hasherAlias := typePrinter.AddImport("github.com/pk910/dynamic-ssz/hasher", "hasher")
		appendCode(codeBuilder, 0, "// HashTreeRoot computes the SSZ hash tree root of the %s.\n", typeName)
		appendCode(codeBuilder, 0, "func (t %s) HashTreeRoot() (root [32]byte, err error) {\n", typeName)
		appendCode(codeBuilder, 1, "err = %s.%sfunc(hh sszutils.HashWalker) (err error) {\n", hasherAlias, withHasherOf(rootTypeDesc))
		appendCode(codeBuilder, 2, "err = t.HashTreeRootWith(hh)\n")
		appendCode(codeBuilder, 2, "if err == nil {\n")
		if packedWordRoot(rootTypeDesc) {
			appendCode(codeBuilder, 3, "hh.FillUpTo32()\n")
		}
		appendCode(codeBuilder, 3, "root, err = hh.HashRoot()\n")
		appendCode(codeBuilder, 2, "}\n")
		appendCode(codeBuilder, 2, "return\n")
		appendCode(codeBuilder, 1, "})\n")
		appendCode(codeBuilder, 1, "return\n")
		appendCode(codeBuilder, 0, "}\n\n")
	}

	if genStaticFn {
		if !ctx.usedDynSpecs {
			// The walk body carries depth charges and twin calls whenever the
			// type threads a nesting depth, so this header has to go through
			// emitMethodHeader like every other body-carrying method: it is
			// what emits the depth twin those references resolve against.
			appendCode(codeBuilder, 0, "// HashTreeRootWith computes the SSZ hash tree root of the %s using the given hash walker.\n", typeName)
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, "HashTreeRootWith", "hh sszutils.HashWalker", "hh", "error", depthFailErr(ctx.recursion), false)
			emitPreludes(codeBuilder, ctx.exprVars, ctx.staticSizeVars)
			appendCode(codeBuilder, 1, codeBuf.String())
			appendCode(codeBuilder, 1, "return nil\n")
			appendCode(codeBuilder, 0, "}\n\n")
		} else {
			dynsszAlias := typePrinter.AddImport("github.com/pk910/dynamic-ssz", "dynssz")
			appendCode(codeBuilder, 0, "// HashTreeRootWith computes the SSZ hash tree root of the %s using the given hash walker.\n", typeName)
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, "HashTreeRootWith", "hh sszutils.HashWalker", "hh", "error", depthFailErr(ctx.recursion), false)
			appendCode(codeBuilder, 1, "return t.%s(%s.GetGlobalDynSsz(), hh%s)\n", depthForwardName("HashTreeRootWithDyn", ctx.depthAware), dynsszAlias, depthForwardArg(ctx.depthAware))
			appendCode(codeBuilder, 0, "}\n\n")
		}
	}

	// Dynamic hash tree root function
	if genDynamicFn && viewName == "" {
		hasherAlias := typePrinter.AddImport("github.com/pk910/dynamic-ssz/hasher", "hasher")
		appendCode(codeBuilder, 0, "// HashTreeRootDyn computes the SSZ hash tree root of the %s using dynamic specifications.\n", typeName)
		appendCode(codeBuilder, 0, "func (t %s) HashTreeRootDyn(ds sszutils.DynamicSpecs) (root [32]byte, err error) {\n", typeName)
		appendCode(codeBuilder, 1, "err = %s.%sfunc(hh sszutils.HashWalker) (err error) {\n", hasherAlias, withHasherOf(rootTypeDesc))
		appendCode(codeBuilder, 2, "err = t.HashTreeRootWithDyn(ds, hh)\n")
		appendCode(codeBuilder, 2, "if err == nil {\n")
		if packedWordRoot(rootTypeDesc) {
			appendCode(codeBuilder, 3, "hh.FillUpTo32()\n")
		}
		appendCode(codeBuilder, 3, "root, err = hh.HashRoot()\n")
		appendCode(codeBuilder, 2, "}\n")
		appendCode(codeBuilder, 2, "return\n")
		appendCode(codeBuilder, 1, "})\n")
		appendCode(codeBuilder, 1, "return\n")
		appendCode(codeBuilder, 0, "}\n\n")
	}

	if genDynamicFn {
		fnName := "HashTreeRootWithDyn"
		if viewName != "" {
			fnName = fmt.Sprintf("hashTreeRootView_%s", viewName)
		}
		if ctx.usedDynSpecs || viewName != "" {
			if viewName == "" {
				appendCode(codeBuilder, 0, "// HashTreeRootWithDyn computes the SSZ hash tree root of the %s using dynamic specifications and the given hash walker.\n", typeName)
			}
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, fnName, "ds sszutils.DynamicSpecs, hh sszutils.HashWalker", "ds, hh", "error", depthFailErr(ctx.recursion), false)
			emitPreludes(codeBuilder, ctx.exprVars, ctx.staticSizeVars)
			appendCode(codeBuilder, 1, codeBuf.String())
			appendCode(codeBuilder, 1, "return nil\n")
			appendCode(codeBuilder, 0, "}\n\n")
		} else {
			if viewName == "" {
				appendCode(codeBuilder, 0, "// HashTreeRootWithDyn computes the SSZ hash tree root of the %s using dynamic specifications and the given hash walker.\n", typeName)
			}
			emitMethodHeader(codeBuilder, ctx.recursion, rootTypeDesc, typeName, fnName, "ds sszutils.DynamicSpecs, hh sszutils.HashWalker", "ds, hh", "error", depthFailErr(ctx.recursion), true)
			appendCode(codeBuilder, 1, "return t.%s(hh%s)\n", depthForwardName("HashTreeRootWith", ctx.depthAware), depthForwardArg(ctx.depthAware))
			appendCode(codeBuilder, 0, "}\n\n")
		}
	}

	return nil
}

// isInlineable checks if a type can be inlined directly into the hash tree root code
func (ctx *hashTreeRootContext) isInlineable(desc *ssztypes.TypeDescriptor) bool {
	if desc.SszType == ssztypes.SszBoolType || desc.SszType == ssztypes.SszUint8Type || desc.SszType == ssztypes.SszUint16Type || desc.SszType == ssztypes.SszUint32Type || desc.SszType == ssztypes.SszUint64Type || desc.SszType == ssztypes.SszInt8Type || desc.SszType == ssztypes.SszInt16Type || desc.SszType == ssztypes.SszInt32Type || desc.SszType == ssztypes.SszInt64Type || desc.SszType == ssztypes.SszFloat32Type || desc.SszType == ssztypes.SszFloat64Type {
		return true
	}

	if desc.SszType == ssztypes.SszVectorType || desc.SszType == ssztypes.SszListType {
		return desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0
	}

	return false
}

// getValVar generates a unique variable name for temporary values.
func (ctx *hashTreeRootContext) getValVar() string {
	ctx.valVarCounter++
	return fmt.Sprintf("val%d", ctx.valVarCounter)
}

// getValueVar returns the variable name for the value of a type, dereferencing pointer types and converting to the target type if needed
func (ctx *hashTreeRootContext) getValueVar(desc *ssztypes.TypeDescriptor, varName, targetType string) string {
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 && desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime == 0 {
		varName = fmt.Sprintf("*%s", varName)
	}

	if targetType != "" && ctx.typePrinter.InnerTypeString(desc) != targetType {
		varName = fmt.Sprintf("%s(%s)", targetType, varName)
	}

	return varName
}

// getIndexVar returns a unique index variable name
func (ctx *hashTreeRootContext) getIndexVar() (string, func()) {
	ctx.indexCounter++
	thisIndex := ctx.indexCounter
	return fmt.Sprintf("idx%d", thisIndex), func() {
		ctx.indexCounter = thisIndex - 1
	}
}

// getPtrPrefix returns & for types that are heavy to copy
func (ctx *hashTreeRootContext) getPtrPrefix(desc *ssztypes.TypeDescriptor, prefix string) string {
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		return ""
	}
	if desc.Kind == reflect.Array {
		return prefix
	}
	if desc.Kind == reflect.Struct {
		// use pointer to struct to avoid copying
		return prefix
	}
	return ""
}

// sha256Walker spells the test for a walker that hashes with SHA256, the hash
// an argument-less HashTreeRoot method computes its root with.
func (ctx *hashTreeRootContext) sha256Walker() string {
	hasherAlias := ctx.typePrinter.AddImport("github.com/pk910/dynamic-ssz/hasher", "hasher")
	return fmt.Sprintf("%s.AlgorithmOf(hh).Compatible(%s.SHA256)", hasherAlias, hasherAlias)
}

// hashUsesFastSsz reports whether a nested type is hashed through its static
// fastssz-style method (HashTreeRootWith / HashTreeRoot) rather than being
// inlined. Under WithoutDynamicExpressions the static method is used even when
// fastssz delegation is otherwise disabled, because the dynamic path is forbidden.
func (ctx *hashTreeRootContext) hashUsesFastSsz(desc *ssztypes.TypeDescriptor, isRoot bool) bool {
	isFastsszHasher := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszHashRoot != 0
	isFastsszHashWith := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszHashRootWith != 0
	hasDynamicSize := desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0 && !ctx.options.WithoutDynamicExpressions
	hasDynamicMax := desc.SszTypeFlags&ssztypes.SszTypeFlagHasMaxExpr != 0 && !ctx.options.WithoutDynamicExpressions

	useFastSsz := !isRoot && !hasDynamicSize && !hasDynamicMax && (isFastsszHasher || isFastsszHashWith) &&
		(!ctx.options.NoFastSsz || ctx.options.WithoutDynamicExpressions)
	if desc.SszType == ssztypes.SszCustomType {
		// A custom type has no structure to inline: it is reached through its
		// static hash method whenever it has one and the spec-aware method is
		// not taken first.
		useFastSsz = !isRoot && (isFastsszHasher || isFastsszHashWith)
	}
	return useFastSsz
}

// hashDelegated emits the call to a type's own hash method when one applies
// and reports whether it did. A delegate owns what it leaves on the walker and
// is trusted with it: both walkers lay bytes out identically, so a delegate
// that breaks the contract produces the same wrong root through HashTreeRoot
// and through GetTree. A basic-shaped or custom delegate outside a packed
// scope may leave only its packed bytes and is padded to a leaf afterwards;
// inside a packed scope it appends those bytes and the scope packs them.
//
// An argument-less HashTreeRoot method computes its root with SHA256. A
// custom type answers for its root whatever it does to produce it, and a
// root that takes no hashing is the same under every algorithm, so both are
// hashed through the method always. Any other type is hashed through it by a
// SHA256 walker only: another walker gets the spec-aware method of the type
// where it has one, which takes the walker, and is refused otherwise, as the
// reflection engine refuses it.
func (ctx *hashTreeRootContext) hashDelegated(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, isRoot, isView, pack bool) (done bool, err error) {
	padDelegate := !pack && (packedElemSize(desc) > 0 || desc.SszType == ssztypes.SszCustomType)
	appendPackedStart := func() {}
	appendPackedCheck := func() {}

	// Handle types that have generated methods we can call
	if !isRoot && isView {
		if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicViewHashRoot != 0 {
			viewFn, viewArg := descendCall(ctx.depthAware, ctx.recursion, desc, "HashTreeRootWithDynView")
			appendPackedStart()
			ctx.appendCode(indent, "if viewFn := %s.%s((%s)(nil)%s); viewFn != nil {\n", varName, viewFn, ctx.typePrinter.ViewTypeString(desc, true), viewArg)
			ctx.appendCode(indent+1, "if err := viewFn(ds, hh); err != nil {\n\treturn err\n}\n")
			ctx.appendCode(indent, "} else {\n\treturn sszutils.ErrNotImplemented\n}\n")
			if padDelegate {
				ctx.appendCode(indent, "hh.FillUpTo32()\n")
			}
			appendPackedCheck()
			ctx.usedDynSpecs = true
			return true, nil
		}
	}

	isFastsszHashWith := desc.SszCompatFlags&ssztypes.SszCompatFlagFastsszHashRootWith != 0
	useFastSsz := ctx.hashUsesFastSsz(desc, isRoot)

	if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicHashRoot != 0 && !isRoot && !isView {
		// The static hasher is taken on the same condition as the static
		// marshaler, unmarshaler and sizer: the child has one and no size or
		// limit below it depends on the spec. A custom type is reached through
		// its spec-aware hasher whenever it has one, as its other operations
		// are.
		if !ctx.options.WithoutDynamicExpressions && (!useFastSsz || desc.SszType == ssztypes.SszCustomType) {
			appendPackedStart()
			ctx.hashDynamic(desc, varName, typePath, indent, padDelegate)
			appendPackedCheck()
			return true, nil
		}
		// Static generation never calls HashTreeRootWithDyn: a type with a
		// static HashTreeRootWith is delegated below, one with inlinable
		// structure is inlined by the caller, one with neither cannot be
		// generated.
		if ctx.options.WithoutDynamicExpressions && !useFastSsz && (desc.SszType == ssztypes.SszCustomType || isShallowDelegatedDescriptor(desc)) {
			return true, fmt.Errorf("cannot generate static hash tree root for %s under without-dynamic-expressions: it provides only dynamic (spec-aware) SSZ methods and has no static HashTreeRootWith or inlinable structure; add it to the generation set or provide a static hasher", ctx.typePrinter.TypeString(desc))
		}
	}

	if useFastSsz && !isView {
		switch {
		case isFastsszHashWith:
			fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "HashTreeRootWith")
			appendPackedStart()
			ctx.appendCode(indent, "if err := %s.%s(hh%s); err != nil {\n\treturn %s\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
			if padDelegate {
				ctx.appendCode(indent, "hh.FillUpTo32()\n")
			}
			appendPackedCheck()
		case pack:
			// The root of a basic value is its packed bytes padded to a chunk,
			// so the packed bytes are its prefix; a custom type of a basic
			// size promises the same layout.
			ctx.appendCode(indent, "if root, err := %s.HashTreeRoot(); err != nil {\n\treturn %s\n} else {\n\thh.Append(root[:%d])\n}\n", varName, typePath.getErrorWith("err"), desc.Size)
		case desc.SszType == ssztypes.SszCustomType || desc.RootIsChunk():
			ctx.appendCode(indent, "if root, err := %s.HashTreeRoot(); err != nil {\n\treturn %s\n} else {\n\thh.AppendBytes32(root[:])\n}\n", varName, typePath.getErrorWith("err"))
		default:
			rootCall := fmt.Sprintf("if root, err := %s.HashTreeRoot(); err != nil {\n\treturn %s\n} else {\n\thh.AppendBytes32(root[:])\n}\n", varName, typePath.getErrorWith("err"))
			if desc.SszCompatFlags&ssztypes.SszCompatFlagDynamicHashRoot != 0 && !ctx.options.WithoutDynamicExpressions {
				// The specs are used under another hash alone, so the type
				// keeps the static methods it has without them.
				ctx.appendCode(indent, "if %s {\n", ctx.sha256Walker())
				ctx.appendCode(indent+1, rootCall)
				ctx.appendCode(indent, "} else {\n")
				usedDynSpecs := ctx.usedDynSpecs
				ctx.hashDynamic(desc, varName, typePath, indent+1, padDelegate)
				ctx.usedDynSpecs = usedDynSpecs
				ctx.otherHashDynSpecs = true
				ctx.appendCode(indent, "}\n")
			} else {
				refusal := fmt.Sprintf("sszutils.NewSszError(sszutils.ErrHashAlgorithmMismatch, %q)", describeDescriptor(desc)+" has only an argument-less HashTreeRoot(), which hashes with SHA256")
				ctx.appendCode(indent, "if !%s {\n\treturn %s\n}\n", ctx.sha256Walker(), typePath.getErrorWith(refusal))
				ctx.appendCode(indent, rootCall)
			}
		}
		return true, nil
	}

	return false, nil
}

// hashDynamic emits the call to the spec-aware hash method of a type.
func (ctx *hashTreeRootContext) hashDynamic(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, padDelegate bool) {
	fn, arg := descendCall(ctx.depthAware, ctx.recursion, desc, "HashTreeRootWithDyn")
	ctx.appendCode(indent, "if err := %s.%s(ds, hh%s); err != nil {\n\treturn %s\n}\n", varName, fn, arg, typePath.getErrorWith("err"))
	ctx.usedDynSpecs = true
	if padDelegate {
		ctx.appendCode(indent, "hh.FillUpTo32()\n")
	}
}

// hashType generates hash tree root code for any SSZ type, delegating to specific hashers.
func (ctx *hashTreeRootContext) hashType(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, isRoot, pack bool) error {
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

	isView := desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0
	if done, err := ctx.hashDelegated(desc, varName, typePath, indent, isRoot, isView, pack); done {
		return err
	}

	return ctx.hashInline(desc, varName, typePath, indent, isRoot, isView, pack)
}

// hashInline generates the walk of a type that is not hashed through a method
// of its own.
func (ctx *hashTreeRootContext) hashInline(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, isRoot, isView, pack bool) error {
	// A cycle member reached without delegation is inlined here, so the level
	// it counts is charged inline (see emitInlineDepthCharge).
	emitInlineDepthCharge(ctx.depthAware, isRoot, isView, ctx.recursion, desc, ctx.appendCode, indent, depthFailErr(ctx.recursion))

	switch desc.SszType {
	case ssztypes.SszBoolType:
		if pack {
			ctx.appendCode(indent, "hh.AppendBool(%s)\n", ctx.getValueVar(desc, varName, "bool"))
		} else {
			ctx.appendCode(indent, "hh.PutBool(%s)\n", ctx.getValueVar(desc, varName, "bool"))
		}
	case ssztypes.SszUint8Type:
		if pack {
			ctx.appendCode(indent, "hh.AppendUint8(%s)\n", ctx.getValueVar(desc, varName, "uint8"))
		} else {
			ctx.appendCode(indent, "hh.PutUint8(%s)\n", ctx.getValueVar(desc, varName, "uint8"))
		}
	case ssztypes.SszUint16Type:
		if pack {
			ctx.appendCode(indent, "hh.AppendUint16(%s)\n", ctx.getValueVar(desc, varName, "uint16"))
		} else {
			ctx.appendCode(indent, "hh.PutUint16(%s)\n", ctx.getValueVar(desc, varName, "uint16"))
		}

	case ssztypes.SszUint32Type:
		if pack {
			ctx.appendCode(indent, "hh.AppendUint32(%s)\n", ctx.getValueVar(desc, varName, "uint32"))
		} else {
			ctx.appendCode(indent, "hh.PutUint32(%s)\n", ctx.getValueVar(desc, varName, "uint32"))
		}

	case ssztypes.SszUint64Type:
		var valVar string
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsTime != 0 {
			valVar = ctx.getValueVar(desc, fmt.Sprintf("%s.Unix()", varName), "uint64")
		} else {
			valVar = ctx.getValueVar(desc, varName, "uint64")
		}
		if pack {
			ctx.appendCode(indent, "hh.AppendUint64(%s)\n", valVar)
		} else {
			ctx.appendCode(indent, "hh.PutUint64(%s)\n", valVar)
		}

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
			ctx.appendCode(indent, "\tt := %s%s.%s\n", ctx.getPtrPrefix(desc.ElemDesc, "&"), varName, fieldName)
		}
		// The wrapped value is the root's own shape: a word-form large uint
		// leaves its packed words, as it does as a root of its own.
		if err := ctx.hashType(desc.ElemDesc, valVar, typePath, indent+1, false, pack || (isRoot && packedWordRoot(desc))); err != nil {
			return err
		}
		ctx.appendCode(indent, "}\n")

	case ssztypes.SszContainerType:
		return ctx.hashContainer(desc, varName, typePath, indent)

	case ssztypes.SszProgressiveContainerType:
		return ctx.hashProgressiveContainer(desc, varName, typePath, indent)

	case ssztypes.SszUint128Type, ssztypes.SszUint256Type:
		// A root method of a word-form large uint leaves the value's packed
		// bytes and opens no scope: an enclosing packed scope takes them as
		// they are, and every other caller pads them to a chunk.
		return ctx.hashVector(desc, varName, typePath, indent, pack || (isRoot && packedWordRoot(desc)))

	case ssztypes.SszVectorType, ssztypes.SszBitvectorType:
		return ctx.hashVector(desc, varName, typePath, indent, false)

	case ssztypes.SszListType, ssztypes.SszProgressiveListType:
		return ctx.hashList(desc, varName, typePath, indent)

	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType:
		return ctx.hashBitlist(desc, varName, typePath, indent)

	case ssztypes.SszUnionType, ssztypes.SszCompatibleUnionType:
		return ctx.hashUnion(desc, varName, typePath, indent)

	case ssztypes.SszCustomType:
		ctx.appendCode(indent, "// Custom type - hash unknown\n")

	// extended types
	case ssztypes.SszInt8Type:
		if pack {
			ctx.appendCode(indent, "hh.AppendUint8(%s)\n", ctx.getValueVar(desc, varName, "uint8"))
		} else {
			ctx.appendCode(indent, "hh.PutUint8(%s)\n", ctx.getValueVar(desc, varName, "uint8"))
		}
	case ssztypes.SszInt16Type:
		if pack {
			ctx.appendCode(indent, "hh.AppendUint16(%s)\n", ctx.getValueVar(desc, varName, "uint16"))
		} else {
			ctx.appendCode(indent, "hh.PutUint16(%s)\n", ctx.getValueVar(desc, varName, "uint16"))
		}
	case ssztypes.SszInt32Type:
		if pack {
			ctx.appendCode(indent, "hh.AppendUint32(%s)\n", ctx.getValueVar(desc, varName, "uint32"))
		} else {
			ctx.appendCode(indent, "hh.PutUint32(%s)\n", ctx.getValueVar(desc, varName, "uint32"))
		}
	case ssztypes.SszInt64Type:
		if pack {
			ctx.appendCode(indent, "hh.AppendUint64(%s)\n", ctx.getValueVar(desc, varName, "uint64"))
		} else {
			ctx.appendCode(indent, "hh.PutUint64(%s)\n", ctx.getValueVar(desc, varName, "uint64"))
		}
	case ssztypes.SszFloat32Type:
		mathImport := ctx.typePrinter.AddImport("math", "math")
		valExpr := fmt.Sprintf("%s.Float32bits(%s)", mathImport, ctx.getValueVar(desc, varName, "float32"))
		if pack {
			ctx.appendCode(indent, "hh.AppendUint32(%s)\n", valExpr)
		} else {
			ctx.appendCode(indent, "hh.PutUint32(%s)\n", valExpr)
		}
	case ssztypes.SszFloat64Type:
		mathImport := ctx.typePrinter.AddImport("math", "math")
		valExpr := fmt.Sprintf("%s.Float64bits(%s)", mathImport, ctx.getValueVar(desc, varName, "float64"))
		if pack {
			ctx.appendCode(indent, "hh.AppendUint64(%s)\n", valExpr)
		} else {
			ctx.appendCode(indent, "hh.PutUint64(%s)\n", valExpr)
		}
	case ssztypes.SszOptionalType, ssztypes.SszOptionalListType:
		return ctx.hashOptional(desc, varName, typePath, indent)
	case ssztypes.SszBigIntType:
		return ctx.hashBigInt(desc, varName, typePath, indent)

	default:
		return fmt.Errorf("unsupported SSZ type: %v", desc.SszType)
	}

	return nil
}

// hashOptional generates hash tree root code for a value that may be absent,
// committing to which:
//   - Merkleize the zero or one value chunks, with a limit of 1
//   - Mix in 1 when the value is present, 0 when it is absent
//
// Both spellings of an optional use it, so they agree on the root and differ
// only on the wire: ssz-type:"optional" writes a presence flag, while
// ssz-type:"optional-list" writes the canonical List[T, 1].
//
// The mixin is what makes the root unambiguous. Without it an absent value and
// a present zero value hash alike -- the absent case contributes a zero chunk,
// and the present case contributes the value's root, which for a zero value is
// that same zero chunk -- so the root could not tell "no value" from "the zero
// value" although the two serialize differently.
func (ctx *hashTreeRootContext) hashOptional(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// Wrap in braces so `idx` and the length var don't collide with any caller's
	// locals. The length var uses a dedicated name (not `vlen`): the value is
	// hashed inline in the same `if` block and a fixed-size vector/list value
	// declares its own `vlen := len(...)` there. Reusing `vlen` here would let
	// that inner declaration shadow ours, so the mixin length assignment would
	// target the value's local and leave the outer length at 0 -- mixing in a
	// length of 0 for a present value and producing the wrong root.
	// A present optional-list element whose width a sizer reports as zero has
	// no wire form apart from an absent one, so it has no root either; a
	// regular optional carries a presence byte and is unaffected.
	if desc.SszType == ssztypes.SszOptionalListType &&
		desc.ElemDesc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagSizerWidth) == ssztypes.SszTypeFlagSizerWidth && !ctx.options.WithoutDynamicExpressions {
		sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
		if err != nil {
			return err
		}
		ctx.appendCode(indent, "if %s == 0 {\n\treturn %s\n}\n", sizeVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "optional-list element size resolved to 0")`))
	}
	packed := packedElemSize(desc.ElemDesc) > 0
	ctx.appendCode(indent, "{\n")
	ctx.appendCode(indent+1, "idx := hh.StartTree(%s)\n", treeTypeExpr(sszutils.TreeTypeBinary, packed))
	ctx.appendCode(indent+1, "optLen := uint64(0)\n")
	ctx.appendCode(indent+1, "if %s != nil {\n", varName)
	ctx.appendCode(indent+2, "optLen = 1\n")
	innerVarName := fmt.Sprintf("(*%s)", varName)
	if err := ctx.hashType(desc.ElemDesc, innerVarName, typePath, indent+2, false, packed); err != nil {
		return err
	}
	ctx.appendCode(indent+1, "}\n")
	// One value means one chunk, so the limit is 1 like List[T, 1].
	ctx.appendCode(indent+1, "hh.MerkleizeWithMixin(idx, optLen, 1)\n")
	ctx.appendCode(indent, "}\n")

	return nil
}

// hashBigInt generates hash tree root code for SSZ big int types.
func (ctx *hashTreeRootContext) hashBigInt(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// Enforce a static ssz-max (payload = sign byte + magnitude), matching the
	// buffer marshaller so HashTreeRoot does not produce a root for a value that
	// cannot be serialized, whether the limit is static or resolved.
	if limit := bigIntLimit(desc, ctx.exprVars, ctx.options); limit != "" {
		errCode := fmt.Sprintf("sszutils.NewSszErrorf(sszutils.ErrListTooBig, \"big.Int payload length %%d exceeds maximum %%d\", uint64(1+len(%s.Bytes())), %s)", varName, uintLitArg(limit))
		ctx.appendCode(indent, "if uint64(1+len(%s.Bytes())) > %s {\n\treturn %s\n}\n", varName, limit, typePath.getErrorWith(errCode))
	}
	// Hash the payload byte length, then the sign byte and big-endian magnitude.
	// Prepending the length keeps it ahead of the trailing-zero chunk padding so
	// values whose encodings differ only by trailing zeros (e.g. N and N<<8) do
	// not collide.
	ctx.appendCode(indent, "{\n")
	ctx.appendCode(indent+1, "bigIntSign := byte(0)\n")
	ctx.appendCode(indent+1, "if %s.Sign() < 0 {\n\t\tbigIntSign = 1\n\t}\n", varName)
	ctx.appendCode(indent+1, "bigIntMag := %s.Bytes()\n", varName)
	ctx.appendCode(indent+1, "bigIntBuf := sszutils.MarshalUint64(make([]byte, 0, 9+len(bigIntMag)), uint64(1+len(bigIntMag)))\n")
	ctx.appendCode(indent+1, "bigIntBuf = append(bigIntBuf, bigIntSign)\n")
	ctx.appendCode(indent+1, "bigIntBuf = append(bigIntBuf, bigIntMag...)\n")
	ctx.appendCode(indent+1, "hh.PutBytes(bigIntBuf)\n")
	ctx.appendCode(indent, "}\n")
	return nil
}

// hashContainer generates hash tree root code for SSZ container (struct) types.
func (ctx *hashTreeRootContext) hashContainer(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// A container whose declared fixed section the target's int cannot hold has
	// no serialization there, and so no root: it is refused here as the encode
	// and decode paths refuse it, rather than being hashed field by field until
	// one of them exhausts the address space.
	staticSize := 0
	for _, field := range desc.ContainerDesc.Fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			staticSize += 4
		} else if field.Type.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr == 0 || ctx.options.WithoutDynamicExpressions {
			staticSize += int(field.Type.Size)
		}
	}
	platformGuard(ctx.appendCode, indent, ctx.typePrinter, uint64(staticSize), false, "return "+typePath.getErrorWith(fmt.Sprintf("sszutils.ErrPlatformOverflowFn(\"container size\", uint64(%d))", staticSize)))

	// Start container merkleization
	ctx.appendCode(indent, "idx := hh.StartTree(sszutils.TreeTypeNone)\n")

	// Hash each field
	slots := make([]hashSlot, len(desc.ContainerDesc.Fields))
	for idx := range desc.ContainerDesc.Fields {
		slots[idx] = hashSlot{field: &desc.ContainerDesc.Fields[idx], index: idx}
	}
	if err := ctx.hashSlots(slots, varName, typePath, indent); err != nil {
		return err
	}

	// Finalize container
	ctx.appendCode(indent, "hh.Merkleize(idx)\n")

	return nil
}

// hashSlot is one chunk position of a container: a field with its position
// among the fields, or an index of a progressive container that no field
// takes.
type hashSlot struct {
	field *ssztypes.FieldDescriptor
	index int
}

// hashSlots generates the hashing of a container's chunk positions in order.
// A run of positions that are one plain chunk each -- a basic field, a byte
// vector of up to 32 bytes or an empty index -- is reserved in one call and
// every value is stored at its own offset; any other field is hashed on its
// own.
func (ctx *hashTreeRootContext) hashSlots(slots []hashSlot, varName string, typePath typePathList, indent int) error {
	for pos := 0; pos < len(slots); pos++ {
		run, stored := 0, false
		for pos+run < len(slots) {
			field := slots[pos+run].field
			if field != nil && !ctx.isChunkStored(field.Type) {
				break
			}
			stored = stored || field != nil
			run++
		}
		if run > 1 {
			ctx.appendCode(indent, "{ // Chunks #%d to #%d\n", pos, pos+run-1)
			if stored {
				ctx.appendCode(indent+1, "c := hh.PutChunks(%d)\n", run)
			} else {
				ctx.appendCode(indent+1, "hh.PutChunks(%d)\n", run)
			}
			for i, slot := range slots[pos : pos+run] {
				if slot.field == nil {
					ctx.appendCode(indent+1, "// Inactive field #%d\n", slot.index)
					continue
				}
				ctx.appendCode(indent+1, "// Field #%d '%s'\n", slot.index, slot.field.Name)
				ctx.appendCode(indent+1, "%s", ctx.chunkStore(slot.field.Type, fmt.Sprintf("%s.%s", varName, slot.field.Name), typePath.append(slot.field.Name), i*32))
			}
			ctx.appendCode(indent, "}\n")
			pos += run - 1
			continue
		}

		slot := slots[pos]
		if slot.field == nil {
			ctx.appendCode(indent, "// Inactive field #%d\n", slot.index)
			ctx.appendCode(indent, "hh.PutUint8(0)\n")
			continue
		}

		field := slot.field
		ctx.appendCode(indent, "{ // Field #%d '%s'\n", slot.index, field.Name)
		valVar := "t"
		if ctx.isInlineable(field.Type) {
			valVar = fmt.Sprintf("%s.%s", varName, field.Name)
		} else {
			ctx.appendCode(indent, "\tt := %s%s.%s\n", ctx.getPtrPrefix(field.Type, "&"), varName, field.Name)
		}
		if err := ctx.hashType(field.Type, valVar, typePath.append(field.Name), indent+1, false, false); err != nil {
			return err
		}
		ctx.appendCode(indent, "}\n")
	}

	return nil
}

// isChunkStored reports whether a container field is a value that hashType
// hashes as one chunk of its bytes: a basic value, or a byte vector of a
// static size of up to 32 bytes, with no pointer to fill in, no method of its
// own to delegate to and no depth to charge.
func (ctx *hashTreeRootContext) isChunkStored(desc *ssztypes.TypeDescriptor) bool {
	if desc.GoTypeFlags&(ssztypes.GoTypeFlagIsPointer|ssztypes.GoTypeFlagIsTime|ssztypes.GoTypeFlagIsView) != 0 {
		return false
	}
	if desc.SszCompatFlags&(ssztypes.SszCompatFlagDynamicViewHashRoot|ssztypes.SszCompatFlagDynamicHashRoot|
		ssztypes.SszCompatFlagFastsszHashRoot|ssztypes.SszCompatFlagFastsszHashRootWith) != 0 {
		return false
	}
	if ctx.depthAware && ctx.recursion.countsLevel(desc) {
		return false
	}

	switch desc.SszType {
	case ssztypes.SszBoolType,
		ssztypes.SszUint8Type, ssztypes.SszUint16Type, ssztypes.SszUint32Type, ssztypes.SszUint64Type,
		ssztypes.SszInt8Type, ssztypes.SszInt16Type, ssztypes.SszInt32Type, ssztypes.SszInt64Type,
		ssztypes.SszFloat32Type, ssztypes.SszFloat64Type:
		return true
	case ssztypes.SszVectorType:
		if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 || desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
			return false
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 {
			return false
		}
		if desc.SizeExpression != nil && !ctx.options.WithoutDynamicExpressions {
			return false
		}
		return desc.Len > 0 && desc.Len <= 32
	default:
		return false
	}
}

// chunkStore returns the statements that store a value at offset off of the
// chunks c reserved through PutChunks, in the layout the Put* method of its
// type gives the chunk. A byte slice shorter than its vector leaves the rest
// of the chunk zero, and a longer one is refused.
func (ctx *hashTreeRootContext) chunkStore(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, off int) string {
	switch desc.SszType {
	case ssztypes.SszVectorType:
		if desc.Kind == reflect.Array {
			return fmt.Sprintf("copy(c[%d:], %s[:])\n", off, varName)
		}
		errCode := fmt.Sprintf("sszutils.ErrVectorLengthFn(len(%s), %d)", varName, desc.Len)
		return fmt.Sprintf("if len(%s) > %d {\n\treturn %s\n}\ncopy(c[%d:], %s)\n", varName, desc.Len, typePath.getErrorWith(errCode), off, varName)
	case ssztypes.SszBoolType:
		return fmt.Sprintf("if %s {\n\tc[%d] = 1\n}\n", ctx.getValueVar(desc, varName, "bool"), off)
	case ssztypes.SszUint8Type, ssztypes.SszInt8Type:
		return fmt.Sprintf("c[%d] = %s\n", off, ctx.getValueVar(desc, varName, "uint8"))
	case ssztypes.SszUint16Type, ssztypes.SszInt16Type:
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		return fmt.Sprintf("%s.LittleEndian.PutUint16(c[%d:], %s)\n", binaryImport, off, ctx.getValueVar(desc, varName, "uint16"))
	case ssztypes.SszUint32Type, ssztypes.SszInt32Type:
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		return fmt.Sprintf("%s.LittleEndian.PutUint32(c[%d:], %s)\n", binaryImport, off, ctx.getValueVar(desc, varName, "uint32"))
	case ssztypes.SszFloat32Type:
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		mathImport := ctx.typePrinter.AddImport("math", "math")
		return fmt.Sprintf("%s.LittleEndian.PutUint32(c[%d:], %s.Float32bits(%s))\n", binaryImport, off, mathImport, ctx.getValueVar(desc, varName, "float32"))
	case ssztypes.SszFloat64Type:
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		mathImport := ctx.typePrinter.AddImport("math", "math")
		return fmt.Sprintf("%s.LittleEndian.PutUint64(c[%d:], %s.Float64bits(%s))\n", binaryImport, off, mathImport, ctx.getValueVar(desc, varName, "float64"))
	default:
		binaryImport := ctx.typePrinter.AddImport("encoding/binary", "binary")
		return fmt.Sprintf("%s.LittleEndian.PutUint64(c[%d:], %s)\n", binaryImport, off, ctx.getValueVar(desc, varName, "uint64"))
	}
}

// hashProgressiveContainer generates hash tree root code for progressive container types.
func (ctx *hashTreeRootContext) hashProgressiveContainer(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	// Start container merkleization
	ctx.appendCode(indent, "idx := hh.StartTree(sszutils.TreeTypeNone)\n")

	// Hash each field, with an empty chunk for every index no field takes
	slots := make([]hashSlot, 0, len(desc.ContainerDesc.Fields))
	for idx := range desc.ContainerDesc.Fields {
		field := &desc.ContainerDesc.Fields[idx]
		for len(slots) < int(field.SszIndex) {
			slots = append(slots, hashSlot{index: len(slots)})
		}
		slots = append(slots, hashSlot{field: field, index: idx})
	}
	if err := ctx.hashSlots(slots, varName, typePath, indent); err != nil {
		return err
	}

	activeFields := ctx.getActiveFieldsHex(desc)
	ctx.appendCode(indent, "hh.MerkleizeProgressiveWithActiveFields(idx, %s)\n", activeFields)

	return nil
}

// getActiveFieldsHex generates hex string representation of active fields for progressive containers.
func (ctx *hashTreeRootContext) getActiveFieldsHex(sourceType *ssztypes.TypeDescriptor) string {
	// Find the highest ssz-index to determine bitlist size
	maxIndex := uint16(0)
	for _, field := range sourceType.ContainerDesc.Fields {
		if field.SszIndex > maxIndex {
			maxIndex = field.SszIndex
		}
	}

	// Create bitlist with enough bytes to hold maxIndex+1 bits
	bytesNeeded := (int(maxIndex) + 8) / 8 // +7 for rounding up, +1 already included in maxIndex
	activeFields := make([]byte, bytesNeeded)

	// Set most significant bit for length bit
	i := uint8(1 << (maxIndex % 8))
	activeFields[maxIndex/8] |= i

	// Set bit for each field that has an ssz-index
	for _, field := range sourceType.ContainerDesc.Fields {
		byteIndex := field.SszIndex / 8
		bitIndex := field.SszIndex % 8
		if int(byteIndex) < len(activeFields) {
			activeFields[byteIndex] |= (1 << bitIndex)
		}
	}

	// Convert to hex string
	hex := "[]byte{"
	for i, b := range activeFields {
		if i > 0 {
			hex += ", "
		}
		hex += fmt.Sprintf("0x%02x", b)
	}
	hex += "}"
	return hex
}

// hashVector generates hash tree root code for SSZ vector (fixed-size array) types.
func (ctx *hashTreeRootContext) hashVector(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int, pack bool) error {
	sizeExpression := desc.SizeExpression
	if ctx.options.WithoutDynamicExpressions {
		sizeExpression = nil
	}

	// limitVar is the uint64-domain resolved size (raw expression or literal);
	// intLimit is its int form for the slicing and indexing sinks.
	limitVar := ""
	intLimit := ""
	bitlimitVar := ""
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
		ctx.appendCode(indent, "vlen := len(%s)\n", getValueVar(true, ""))
		ctx.appendCode(indent, "if %s {\n", uintCmpExpr("vlen", ">", limitVar))
		errCode := fmt.Sprintf("sszutils.ErrVectorLengthFn(%s, %s)", varNameVLen, uintLitArg(limitVar))
		ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
		lenVar = varNameVLen
	case sizeExpression != nil:
		// The resolved size is the vector's length; the static ssz-size is only
		// the fallback. See marshalVector.
		ctx.appendCode(indent, "if %s {\n", uintCmpExpr(fmt.Sprintf("len(%s)", getValueVar(false, "")), "<", limitVar))
		errCode := fmt.Sprintf("sszutils.ErrVectorSizeExceedsArrayFn(%s, len(%s))", limitVar, getValueVar(false, ""))
		ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
		lenVar = intLimit
	default:
		lenVar = intLimit
	}

	// Handle byte arrays
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 || desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0 {
		valVar := ""
		if desc.Kind != reflect.Array {
			if desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0 {
				ctx.appendCode(indent, "val := []byte(%s)\n", getValueVar(true, ""))
			} else {
				// The three-index cap keeps the zero padding below out of the
				// caller's backing array; input memory must never be mutated.
				// lenVar (vlen) already holds this slice's length (emitted above).
				ctx.appendCode(indent, "val := %s[:%s:%s]\n", getValueVar(false, ""), lenVar, lenVar)
			}
			valVar = "val"

			// append zero padding if we have less items than the limit
			ctx.appendCode(indent, "if %s {\n", uintCmpExpr(lenVar, "<", limitVar))
			ctx.appendCode(indent, "\tval = sszutils.AppendZeroPadding(val, (%s-%s)*%d)\n", intLimit, lenVar, desc.ElemDesc.Size)
			ctx.appendCode(indent, "}\n")
		} else {
			valVar = getValueVar(false, "")
		}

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
			ctx.appendCode(checkIndent, "if %s[%s-1] & paddingMask != 0 {\n", valVar, intLimit)
			errCode := errCodeBitvectorPadding
			ctx.appendCode(checkIndent, "\treturn %s\n", typePath.getErrorWith(errCode))
			ctx.appendCode(checkIndent, "}\n")
			if sizeExpression != nil {
				ctx.appendCode(indent, "}\n")
			}
		}

		if pack {
			ctx.appendCode(indent, "hh.Append(%s[:%s])\n", valVar, intLimit)
		} else {
			ctx.appendCode(indent, "hh.PutBytes(%s[:%s])\n", valVar, intLimit)
		}
	} else {
		// Hash individual elements
		packed := packedElemSize(desc.ElemDesc) > 0
		if !pack {
			// Start vector merkleization
			ctx.appendCode(indent, "idx := hh.StartTree(%s)\n", treeTypeExpr(sszutils.TreeTypeBinary, packed))
		}

		valVar := ctx.getValVar()
		valVarPtrPrefix := ctx.getPtrPrefix(desc.ElemDesc, "*")
		isPtrType := desc.ElemDesc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 || valVarPtrPrefix != ""
		emptyVarAddin := ""
		if !isPtrType {
			emptyVarAddin = fmt.Sprintf(", %sEmpty", valVar)
		}

		indexVar, indexDefer := ctx.getIndexVar()
		defer indexDefer()

		ctx.appendCode(indent, "var %s%s %s%s\n", valVar, emptyVarAddin, valVarPtrPrefix, ctx.typePrinter.TypeString(desc.ElemDesc))
		ctx.appendCode(indent, "for %s := range %s {\n", indexVar, intLimit)
		ctx.appendCode(indent, "\tif %s < %s {\n", indexVar, lenVar)
		ctx.appendCode(indent, "\t\t%s = %s[%s]\n", valVar, getValueVar(false, ctx.getPtrPrefix(desc.ElemDesc, "&")), indexVar)
		ctx.appendCode(indent, "\t} else if %s == %s {\n", indexVar, lenVar)
		switch {
		case desc.ElemDesc.SszType == ssztypes.SszOptionalType || desc.ElemDesc.SszType == ssztypes.SszOptionalListType:
			// An optional pads as its zero value, the nil pointer: absent.
			ctx.appendCode(indent, "\t\t%s = nil\n", valVar)
		case isPtrType:
			ctx.appendCode(indent, "\t\t%s = new(%s)\n", valVar, ctx.typePrinter.InnerTypeString(desc.ElemDesc))
		default:
			ctx.appendCode(indent, "\t\t%s = %sEmpty\n", valVar, valVar)
		}
		ctx.appendCode(indent, "\t}\n")

		if err := ctx.hashType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false, packed); err != nil {
			return err
		}
		ctx.appendCode(indent, "\tif (%s+1)%%256 == 0 {\n\t\thh.Collapse()\n\t}\n", indexVar)
		ctx.appendCode(indent, "}\n")
		if bitlimitVar != "" {
			fullLen := ""
			if lenVar != intLimit {
				fullLen = fmt.Sprintf("%s == %s", lenVar, intLimit)
			}
			appendElemPaddingCheck(ctx.appendCode, indent, desc.ElemDesc, getValueVar(false, ""), lenVar, bitlimitVar, sizeExpression != nil, fullLen, "return "+typePath.getErrorWith(errCodeBitvectorPadding))
		}

		if !pack {
			// Finalize vector with bit limit
			ctx.appendCode(indent, "hh.Merkleize(idx)\n")
		}
	}

	return nil
}

// hashList generates hash tree root code for SSZ list (variable-size array) types.
func (ctx *hashTreeRootContext) hashList(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression
	if ctx.options.WithoutDynamicExpressions {
		maxExpression = nil
	}

	hasMax := false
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
		ctx.appendCode(indent, "vlen := uint64(len(%s))\n", getValueVar(true, ""))
		hasVlen = true
	}

	if hasMax {
		addVlen()
		ctx.appendCode(indent, "if vlen > %s {\n", maxVar)
		errCode := fmt.Sprintf("sszutils.ErrListLengthFn(vlen, %s)", uintLitArg(maxVar))
		ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
	}

	// A static element whose width a sizer reports cannot be zero: such a
	// list has no wire form, so it has no root either. A width a spec
	// expression supplies is refused at resolution.
	if desc.ElemDesc.SszTypeFlags&(ssztypes.SszTypeFlagIsDynamic|ssztypes.SszTypeFlagSizerWidth) == ssztypes.SszTypeFlagSizerWidth && !ctx.options.WithoutDynamicExpressions {
		sizeVar, err := ctx.staticSizeVars.getStaticSizeVar(desc.ElemDesc)
		if err != nil {
			return err
		}
		ctx.appendCode(indent, "if %s == 0 {\n\treturn %s\n}\n", sizeVar, typePath.getErrorWith(`sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "list element size resolved to 0")`))
	}

	// Start list merkleization. The chunk count of a packed list derives from
	// the item size; a composite list is sized by the element limit itself.
	itemSize := int(packedElemSize(desc.ElemDesc))
	if itemSize == 0 {
		itemSize = 32
	}
	treeType := sszutils.TreeTypeBinary
	if desc.SszType == ssztypes.SszProgressiveListType {
		treeType = sszutils.TreeTypeProgressive
	}
	packed := packedElemSize(desc.ElemDesc) > 0

	// Handle byte slices
	switch {
	case desc.GoTypeFlags&ssztypes.GoTypeFlagIsString != 0:
		ctx.appendCode(indent, "idx := hh.StartTree(%s)\n", treeTypeExpr(treeType, true))
		ctx.appendCode(indent, "hh.AppendBytes32([]byte(%s))\n", getValueVar(true, ""))
		itemSize = 1
	case desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray != 0:
		ctx.appendCode(indent, "idx := hh.StartTree(%s)\n", treeTypeExpr(treeType, true))
		ctx.appendCode(indent, "hh.AppendBytes32(%s[:])\n", getValueVar(false, ""))
		itemSize = 1
	default:
		ctx.appendCode(indent, "idx := hh.StartTree(%s)\n", treeTypeExpr(treeType, packed))

		// Bulk uint64 list hashing; an element with a hash method of its own is
		// walked one by one so the method is called.
		hashMethods := ssztypes.SszCompatFlagDynamicHashRoot | ssztypes.SszCompatFlagDynamicViewHashRoot | ssztypes.SszCompatFlagFastsszHashRoot | ssztypes.SszCompatFlagFastsszHashRootWith
		if desc.ElemDesc.SszType == ssztypes.SszUint64Type && desc.ElemDesc.Kind == reflect.Uint64 && desc.ElemDesc.GoTypeFlags&(ssztypes.GoTypeFlagIsTime|ssztypes.GoTypeFlagIsPointer) == 0 && desc.ElemDesc.SszCompatFlags&hashMethods == 0 {
			ctx.appendCode(indent, "sszutils.HashUint64Slice(hh, %s)\n", getValueVar(true, ""))
		} else {
			// Hash all elements
			addVlen()

			indexVar, indexDefer := ctx.getIndexVar()
			defer indexDefer()

			ctx.appendCode(indent, "for %s := range len(%s) {\n", indexVar, getValueVar(true, ""))
			valVar := "t"
			if ctx.isInlineable(desc.ElemDesc) {
				valVar = fmt.Sprintf("%s[%s]", getValueVar(false, ""), indexVar)
			} else {
				ctx.appendCode(indent, "\tt := %s[%s]\n", getValueVar(false, ctx.getPtrPrefix(desc.ElemDesc, "&")), indexVar)
			}
			if err := ctx.hashType(desc.ElemDesc, valVar, typePath.append("[%d]", indexVar), indent+1, false, packed); err != nil {
				return err
			}
			ctx.appendCode(indent, "\tif (%s+1)%%256 == 0 {\n\t\thh.Collapse()\n\t}\n", indexVar)
			ctx.appendCode(indent, "}\n")
		}
	}

	switch {
	case desc.SszType == ssztypes.SszProgressiveListType:
		addVlen()
		ctx.appendCode(indent, "hh.MerkleizeProgressiveWithMixin(idx, vlen)\n")
	case maxVar != "0":
		addVlen()
		if itemSize > 0 {
			ctx.appendCode(indent, "hh.MerkleizeWithMixin(idx, vlen, sszutils.CalculateLimit(%s, vlen, %d))\n", maxVar, itemSize)
		} else {
			ctx.appendCode(indent, "hh.MerkleizeWithMixin(idx, vlen, %s)\n", maxVar)
		}
	default:
		// No declared limit. SSZ has no root for such a list -- List[T, N] needs
		// N to merkleize -- so hashing one is an extension, and the parser flags
		// it when extended types are off.
		if desc.SszTypeFlags&ssztypes.SszTypeFlagNoSszRoot != 0 {
			return ssztypes.NoSszRootError(desc)
		}

		// Merkleizing without the mixin would treat it as a vector and lose the
		// length, so values differing only in trailing zeros would share a root.
		// A limit of zero merkleizes to the chunks the value occupies, matching
		// the reflection engine.
		addVlen()
		ctx.appendCode(indent, "hh.MerkleizeWithMixin(idx, vlen, 0)\n")
	}

	return nil
}

// hashBitlist generates hash tree root code for SSZ bitlist types.
func (ctx *hashTreeRootContext) hashBitlist(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	maxExpression := desc.MaxExpression
	if ctx.options.WithoutDynamicExpressions {
		maxExpression = nil
	}

	maxVar := ""
	if maxExpression != nil {
		exprVar := ctx.exprVars.getExprVar(*maxExpression, desc.Limit)

		maxVar = exprVar
	} else if desc.Limit > 0 {
		maxVar = fmt.Sprintf("%d", desc.Limit)
	}

	valueVar := varName
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsPointer != 0 {
		valueVar = fmt.Sprintf("(*%s)", varName)
	}

	// reject bitlists that are missing their termination bit, consistent with
	// the marshal path and the reflection hash tree root implementation.
	ctx.appendCode(indent, "if l := len(%s); l > 0 && %s[l-1] == 0x00 {\n", valueVar, valueVar)
	ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith("sszutils.ErrBitlistNotTerminatedFn()"))
	ctx.appendCode(indent, "}\n")

	ctx.appendCode(indent, "idx := hh.StartTree(sszutils.TreeTypeNone)\n")
	hasherAlias := ctx.typePrinter.AddImport("github.com/pk910/dynamic-ssz/hasher", "hasher")
	sizeVar := "size"
	// Progressive bitlists must keep all-zero top chunks (the chunk count defines
	// the progressive tree shape), so parse without trailing-zero trimming.
	parseFn := "ParseBitlistWithHasher"
	if desc.SszType == ssztypes.SszProgressiveBitlistType {
		parseFn = "ParseProgressiveBitlistWithHasher"
	}
	bitsArg := fmt.Sprintf("%s[:]", valueVar)
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0 {
		// A named uint8 element is viewed as a byte without copying.
		bitsArg = fmt.Sprintf("sszutils.ByteSlice(%s[:])", valueVar)
	}
	ctx.appendCode(indent, "bitlist, %s := %s.%s(hh, %s)\n", sizeVar, hasherAlias, parseFn, bitsArg)

	if maxVar != "" {
		ctx.appendCode(indent, "if size > %s {\n", maxVar)
		errCode := fmt.Sprintf("sszutils.ErrBitlistLengthFn(size, %s)", uintLitArg(maxVar))
		ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
		ctx.appendCode(indent, "}\n")
	}
	ctx.appendCode(indent, "hh.AppendBytes32(bitlist)\n")

	switch {
	case desc.SszType == ssztypes.SszProgressiveBitlistType:
		ctx.appendCode(indent, "hh.MerkleizeProgressiveWithMixin(idx, size)\n")
	case maxVar != "":
		ctx.appendCode(indent, "hh.MerkleizeWithMixin(idx, size, sszutils.CalculateBitlistLimit(%s))\n", maxVar)
	default:
		// Bitlist[N] needs N to merkleize, so deriving the limit from the value
		// is an extension; the parser flags it when extended types are off.
		if desc.SszTypeFlags&ssztypes.SszTypeFlagNoSszRoot != 0 {
			return ssztypes.NoSszRootError(desc)
		}

		// No explicit limit: derive it from the serialized bit length and mix
		// in the length, matching the reflection path (buildRootFromBitlist).
		ctx.appendCode(indent, "hh.MerkleizeWithMixin(idx, size, sszutils.CalculateBitlistLimit(uint64(len(%s))*8))\n", valueVar)
	}

	return nil
}

// hashUnion generates hash tree root code for SSZ union types.
func (ctx *hashTreeRootContext) hashUnion(desc *ssztypes.TypeDescriptor, varName string, typePath typePathList, indent int) error {
	ctx.appendCode(indent, "idx := hh.StartTree(sszutils.TreeTypeNone)\n")
	ctx.appendCode(indent, "switch %s.Variant {\n", varName)

	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasNoneVariant != 0 {
		// The None option contributes a zero chunk as its data root:
		// mix_in_selector(Bytes32(), 0).
		ctx.appendCode(indent, "case 0:\n")
		ctx.appendCode(indent, "\tif %s.Data != nil {\n", varName)
		ctx.appendCode(indent, "\t\treturn %s\n", typePath.getErrorWith(errCodeUnionTypeMismatch))
		ctx.appendCode(indent, "\t}\n")
		ctx.appendCode(indent, "\thh.PutBytes(sszutils.ZeroBytes()[:32])\n")
	}

	variants := make([]int, 0, len(desc.UnionVariants))
	for variant := range desc.UnionVariants {
		variants = append(variants, int(variant))
	}
	slices.Sort(variants)

	for _, variant := range variants {
		variantDesc := desc.UnionVariants[uint8(variant)]
		variantType := ctx.typePrinter.TypeString(variantDesc)
		variantTypePath := typePath.append(fmt.Sprintf("[v:%d]", variant))
		ctx.appendCode(indent, "case %d:\n", variant)
		ctx.appendCode(indent, "\tv, ok := %s.Data.(%s)\n", varName, variantType)
		errCode := errCodeUnionTypeMismatch
		ctx.appendCode(indent, "\tif !ok {\n\t\treturn %s\n\t}\n", variantTypePath.getErrorWith(errCode))
		if err := ctx.hashType(variantDesc, "v", variantTypePath, indent+1, false, false); err != nil {
			return err
		}
	}

	ctx.appendCode(indent, "default:\n")
	errCode := errCodeInvalidUnionVariant
	ctx.appendCode(indent, "\treturn %s\n", typePath.getErrorWith(errCode))
	ctx.appendCode(indent, "}\n")

	ctx.appendCode(indent, "hh.PutUint8(%s.Variant)\n", varName)
	ctx.appendCode(indent, "hh.Merkleize(idx)\n")

	return nil
}

// packedWordRoot reports whether a root type is a large uint held as words,
// or a wrapper around one, whose root method leaves the packed words and no
// chunk.
func packedWordRoot(desc *ssztypes.TypeDescriptor) bool {
	for desc.SszType == ssztypes.SszTypeWrapperType && desc.ElemDesc != nil {
		desc = desc.ElemDesc
	}
	return (desc.SszType == ssztypes.SszUint128Type || desc.SszType == ssztypes.SszUint256Type) &&
		desc.GoTypeFlags&ssztypes.GoTypeFlagIsByteArray == 0
}

// packedElemSize returns the packed byte size of a list, vector or optional
// element, or 0 when each element occupies a chunk of its own: basic values,
// wrappers around them and custom types of a basic size (a power of two up to
// 16 bytes, without a size expression) pack. The size is a property of the
// type, as the SSZ chunk count is; the reflection engine decides the same way.
func packedElemSize(elemDesc *ssztypes.TypeDescriptor) int64 {
	for elemDesc.SszType == ssztypes.SszTypeWrapperType && elemDesc.ElemDesc != nil {
		elemDesc = elemDesc.ElemDesc
	}
	switch {
	case elemDesc.SszType.IsBasic():
		return elemDesc.Size
	case elemDesc.SszType == ssztypes.SszCustomType && elemDesc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagSizerWidth) == 0 &&
		elemDesc.Size > 0 && elemDesc.Size <= 16 && elemDesc.Size&(elemDesc.Size-1) == 0:
		return elemDesc.Size
	default:
		return 0
	}
}

// treeTypeExpr spells the StartTree argument for a scope of the given shape,
// with the packed flag when the scope packs its elements.
func treeTypeExpr(shape sszutils.TreeType, packed bool) string {
	name := "sszutils.TreeTypeBinary"
	if shape == sszutils.TreeTypeProgressive {
		name = "sszutils.TreeTypeProgressive"
	}
	if packed {
		return name + " | sszutils.TreeTypePacked"
	}
	return name
}
