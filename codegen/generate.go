// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package codegen

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/build"
	"go/types"
	"math/bits"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/pk910/dynamic-ssz/ssztypes"
)

// validateTypeEntry rejects generation requests that would emit colliding or
// misleading method sets: a type listed twice (its methods would be declared
// twice, whether the duplicate is in one file or spread across two files of
// the package), and a legacy fastssz surface with pieces switched off (the
// interface is all-or-nothing; a partial set misleads interface checks).
func validateTypeEntry(seenTypes map[string]string, typePkgPath, typeName, fileName string, viewOnly bool, opts *CodeGeneratorOptions) error {
	seenKey := typePkgPath + "." + typeName
	if firstFile, seen := seenTypes[seenKey]; seen {
		if firstFile == fileName {
			return fmt.Errorf("type %s is listed more than once for %s; remove the duplicate entry", typeName, fileName)
		}
		return fmt.Errorf("type %s is listed for both %s and %s; a type can be generated into one file only", typeName, firstFile, fileName)
	}
	seenTypes[seenKey] = fileName

	if opts.CreateLegacyFn && (opts.NoMarshalSSZ || opts.NoUnmarshalSSZ || opts.NoSizeSSZ || opts.NoHashTreeRoot) {
		return fmt.Errorf("type %s combines WithCreateLegacyFn with a WithNo* option: the legacy fastssz interface needs the full method set", typeName)
	}

	// View methods resolve spec expressions at runtime, so they are never
	// emitted without dynamic expressions; a view-only type would then emit
	// nothing at all.
	if viewOnly && opts.WithoutDynamicExpressions {
		return fmt.Errorf("type %s is view-only and cannot be generated without dynamic expressions: view methods resolve spec expressions at runtime", typeName)
	}

	return nil
}

// packageNameOf returns the name a package declares, or "" when its directory
// cannot be read. A reflect type carries only the import path, whose last
// element need not be the name: the root of this module lives in dynamic-ssz
// and declares dynssz, and a compat-tests archive unpacked into v1.4.0 declares
// tests. The package clause is read from the directory; build.FindOnly would
// stop before it.
func packageNameOf(pkgPath string) string {
	if pkgPath == "" {
		return ""
	}
	pkg, err := build.Import(pkgPath, "", 0)
	if err != nil {
		return ""
	}
	return pkg.Name
}

// analyzeTypes performs comprehensive type analysis and validation for all types in the generation request.
//
// This method is responsible for the critical pre-generation analysis phase, where all types
// are examined, validated, and prepared for code generation. It builds complete type descriptors,
// validates package consistency, and sets up compatibility flags for optimal code generation.
//
// The analysis process includes:
//   - Type name and package path resolution for both reflection and go/types inputs
//   - Package consistency validation (all types in a file must be from the same package)
//   - TypeDescriptor creation through either DynSsz type cache or Parser analysis
//   - SSZ compatibility flag assignment based on generation options
//   - Cross-reference setup for types that reference each other
//
// Type Analysis Modes:
//   - Reflection-based: Uses runtime type information via reflect.Type
//   - Compile-time: Uses go/types.Type for advanced static analysis
//   - Hybrid: Automatically selects the appropriate method based on available type information
//
// Validation and Error Conditions:
//   - Ensures all types have valid package paths
//   - Validates package consistency within each file
//   - Checks for SSZ compatibility and type constraint satisfaction
//   - Reports detailed errors for analysis failures
//
// Returns:
//   - error: An error if type analysis fails
//
// This method must be called before any code generation attempts, as it populates
// the essential type metadata that drives the entire generation process.
func (cg *CodeGenerator) analyzeTypes() error {
	getTypeName := func(t *CodeGeneratorTypeOptions) (string, string, string) {
		var typeName, typePkgPath, typePkgName string
		if t.ReflectType != nil {
			// An unnamed pointer type carries no name of its own; the named type is
			// the element. Without the dereference every pointer-passed type would
			// share the empty name, colliding in name-keyed bookkeeping (e.g. the
			// duplicate-entry check) and producing nameless error messages. Named
			// pointer types keep their own identity.
			namedType := t.ReflectType
			if namedType.Name() == "" && namedType.Kind() == reflect.Pointer {
				namedType = namedType.Elem()
			}
			typeName = namedType.Name()
			typePkgPath = namedType.PkgPath()
			typePkgName = packageNameOf(typePkgPath)
		} else if t.GoTypesType != nil {
			typeName = t.GoTypesType.String()
			types.TypeString(t.GoTypesType, func(pkg *types.Package) string {
				typePkgPath = pkg.Path()
				typePkgName = pkg.Name()
				return ""
			})
		}
		return typeName, typePkgPath, typePkgName
	}

	getGoTypesTypeName := func(t types.Type) string {
		return t.String()
	}

	getReflectTypeName := func(t reflect.Type) string {
		return t.Name()
	}

	hasViews := func(t *CodeGeneratorTypeOptions) bool {
		return len(t.ViewGoTypesTypes) > 0 || len(t.ViewReflectTypes) > 0
	}

	// qualifiedReflectName returns the package-qualified name the reflection
	// type cache uses for compat flag lookups ("" when unavailable).
	qualifiedReflectName := func(t reflect.Type) string {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.PkgPath() == "" || t.Name() == "" {
			return ""
		}
		return t.PkgPath() + "." + t.Name()
	}

	// add compat flags for generated types
	for _, file := range cg.files {
		for _, t := range file.Options.Types {
			typeKey, _, _ := getTypeName(t)
			compatFlags := getCompatFlags(t)

			t.compatKeys = t.compatKeys[:0]
			register := func(key string) {
				cg.compatFlags[key] = compatFlags
				t.compatKeys = append(t.compatKeys, key)
			}
			register(typeKey)

			// Reflection-driven generation resolves compat flags through the type
			// cache, which keys by package-qualified names; register that key as
			// well so cross-references between generated types delegate.
			qualifiedKey := ""
			if t.ReflectType != nil {
				if qualifiedKey = qualifiedReflectName(t.ReflectType); qualifiedKey != "" {
					register(qualifiedKey)
				}
			}

			// Also set compat flags for view types (they will have view methods available)
			for _, viewType := range t.ViewGoTypesTypes {
				viewKey := fmt.Sprintf("%v|%v", typeKey, getGoTypesTypeName(viewType))
				register(viewKey)
			}

			for _, viewType := range t.ViewReflectTypes {
				viewKey := fmt.Sprintf("%v|%v", typeKey, getReflectTypeName(viewType))
				register(viewKey)

				if qualifiedKey != "" {
					if qualifiedView := qualifiedReflectName(viewType); qualifiedView != "" {
						register(fmt.Sprintf("%v|%v", qualifiedKey, qualifiedView))
					}
				}
			}
		}
	}

	// analyze all types to build complete dependency graph
	seenTypes := map[string]string{}
	for _, file := range cg.files {
		pkgPath := ""
		pkgName := ""
		otherTypeName := ""
		for _, t := range file.Options.Types {
			typeName, typePkgPath, typePkgName := getTypeName(t)

			if typePkgPath == "" {
				return fmt.Errorf("type %s has no package path", typeName)
			}

			if err := validateTypeEntry(seenTypes, typePkgPath, typeName, file.FileName, t.IsViewOnly, &t.Options); err != nil {
				return err
			}
			if pkgPath == "" {
				pkgPath = typePkgPath
				pkgName = typePkgName
			} else if pkgPath != typePkgPath {
				return fmt.Errorf("type %s has different package path than %s. cannot combine types from different packages in a single file", typeName, otherTypeName)
			}

			otherTypeName = typeName
			t.TypeName = typeName

			// create TypeDescriptor for the data type
			var desc *ssztypes.TypeDescriptor
			var err error

			if t.ReflectType != nil {
				// Always wrap in pointer so generated methods use pointer receivers
				// (needed for unmarshal to write back modified values).
				if t.ReflectType.Kind() != reflect.Pointer {
					t.ReflectType = reflect.PointerTo(t.ReflectType)
				}
				desc, err = cg.typeCacheFor(&t.Options).GetTypeDescriptor(t.ReflectType, t.Options.SizeHints, t.Options.MaxSizeHints, t.Options.TypeHints)
			} else {
				if _, ok := t.GoTypesType.(*types.Pointer); !ok {
					t.GoTypesType = types.NewPointer(t.GoTypesType)
				}
				desc, err = cg.parserFor(&t.Options).GetTypeDescriptor(t.GoTypesType, t.Options.TypeHints, t.Options.SizeHints, t.Options.MaxSizeHints)
			}

			if err != nil {
				return fmt.Errorf("failed to analyze type %s: %w", typeName, err)
			}

			// A fully-delegated type (existing Dynamic* methods + ssz-static
			// annotation, e.g. from a previous generation run) is built as a
			// shallow descriptor without a traversed subtree; generating code
			// from it would dereference nil descriptors. Fail with a clear
			// message instead of panicking.
			if isShallowDelegatedDescriptor(desc) {
				return fmt.Errorf("type %s already implements the generated dynamic SSZ methods; its descriptor cannot be traversed for regeneration - remove the previously generated code (and its ssz-static annotation) first", typeName)
			}

			if err := validateTopLevelType(t, desc, typeName); err != nil {
				return err
			}

			t.Descriptor = desc

			// Size hints describe the dimensions of a slice-ish root; a
			// container's dimensions live on its field tags, so hints on a
			// container root would describe nothing and be dropped.
			if (desc.SszType == ssztypes.SszContainerType || desc.SszType == ssztypes.SszProgressiveContainerType) &&
				(len(t.Options.SizeHints) > 0 || len(t.Options.MaxSizeHints) > 0) {
				return fmt.Errorf("type %s is a container: size and max hints apply to non-container roots; tag the container's fields instead", typeName)
			}

			// A view-only type emits no methods of its own, and its data type
			// carries no tags because the layout lives in the view schema, so
			// every list there looks limit-less. Only the views it is analyzed
			// against say anything about its layout.
			if !t.IsViewOnly {
				cg.collectWarnings(typeName, desc)
			}

			// create TypeDescriptor for the view types
			if hasViews(t) {
				// A duplicate view would emit its methods and dispatcher case
				// twice, producing non-compiling output.
				seenViews := make(map[string]bool, len(t.ViewReflectTypes)+len(t.ViewGoTypesTypes))
				// A view identical to the data type would emit a `case *T`
				// alongside the dispatcher's own `case nil, *T`, producing a
				// duplicate type-switch case that does not compile. The base
				// type was already pointer-wrapped above, so its String() key
				// matches a normalized view key. Reserve it up front.
				baseViewKey := ""
				if t.ReflectType != nil {
					baseViewKey = t.ReflectType.String()
				} else if t.GoTypesType != nil {
					baseViewKey = t.GoTypesType.String()
				}
				for _, viewType := range t.ViewReflectTypes {
					// Pointer-wrap the view like the base type, regardless of
					// kind, so runtime and schema kinds stay aligned in the
					// descriptor build (named-slice views included). Normalize
					// before the dedup key so T and *T collide as one entry.
					if viewType.Kind() != reflect.Pointer {
						viewType = reflect.PointerTo(viewType)
					}
					if viewType.String() == baseViewKey {
						return fmt.Errorf("view type %s is the same as the data type %s; a data type cannot list itself as a view", viewType.String(), typeName)
					}
					if seenViews[viewType.String()] {
						return fmt.Errorf("view type %s is listed more than once for %s; remove the duplicate entry", viewType.String(), typeName)
					}
					seenViews[viewType.String()] = true
					viewDesc, err := cg.typeCacheFor(&t.Options).GetTypeDescriptorWithSchema(t.ReflectType, viewType, t.Options.SizeHints, t.Options.MaxSizeHints, t.Options.TypeHints)
					if err != nil {
						return fmt.Errorf("failed to analyze view type %s: %w", viewType.String(), err)
					}
					t.ViewDescriptors = append(t.ViewDescriptors, viewDesc)
					cg.collectWarnings(typeName+" view "+getReflectTypeName(viewType), viewDesc)
				}
				for _, viewType := range t.ViewGoTypesTypes {
					if _, ok := viewType.(*types.Pointer); !ok {
						viewType = types.NewPointer(viewType)
					}
					if viewType.String() == baseViewKey {
						return fmt.Errorf("view type %s is the same as the data type %s; a data type cannot list itself as a view", viewType.String(), typeName)
					}
					if seenViews[viewType.String()] {
						return fmt.Errorf("view type %s is listed more than once for %s; remove the duplicate entry", viewType.String(), typeName)
					}
					seenViews[viewType.String()] = true
					viewDesc, err := cg.parserFor(&t.Options).GetTypeDescriptorWithSchema(t.GoTypesType, viewType, t.Options.TypeHints, t.Options.SizeHints, t.Options.MaxSizeHints)
					if err != nil {
						return fmt.Errorf("failed to analyze view type %s: %w", viewType.String(), err)
					}
					t.ViewDescriptors = append(t.ViewDescriptors, viewDesc)
					cg.collectWarnings(typeName+" view "+viewType.String(), viewDesc)
				}
			}
		}

		file.Options.Package = pkgPath

		if cg.packageName != "" {
			pkgName = cg.packageName
		} else if pkgName == "" {
			// fallback: derive package name from path if not available from go/types
			pkgName = pkgPath
			if slashIdx := strings.LastIndex(pkgName, "/"); slashIdx != -1 {
				pkgName = pkgName[slashIdx+1:]
			}
		}
		file.Options.PackageName = pkgName
	}

	return nil
}

// validateTopLevelType rejects top-level types that cannot receive generated
// methods. Both work fine as struct fields, but not as standalone -types
// entries:
//   - the library's generic Union / CompatibleUnion / TypeWrapper: these are
//     nameable only via a transparent alias, so a method receiver would resolve
//     to the foreign generic type rather than a local named type.
//   - a named pointer type (type T *U): methods cannot be declared on a type
//     whose underlying type is a pointer.
//
// A user's own named type that merely carries union or wrapper *semantics* --
// a struct annotated ssz-type:"wrapper", say -- is an ordinary declared type
// and can receive methods, so it is only the generic instantiation that has to
// be rejected here, not the SSZ type it maps to.
func validateTopLevelType(t *CodeGeneratorTypeOptions, desc *ssztypes.TypeDescriptor, typeName string) error {
	// A custom type supplies every SSZ method itself; generated ones would
	// redeclare them and hash through the type's own root.
	if desc.SszType == ssztypes.SszCustomType {
		return fmt.Errorf("cannot generate SSZ methods for custom type %s: it provides its own SSZ methods; use it as a field instead", typeName)
	}

	isAliasOnlyShape := desc.SszType == ssztypes.SszUnionType ||
		desc.SszType == ssztypes.SszCompatibleUnionType ||
		desc.SszType == ssztypes.SszTypeWrapperType
	if isAliasOnlyShape && !isDeclaredNamedType(t) {
		return fmt.Errorf("cannot generate SSZ methods for top-level %s: a Union/CompatibleUnion/TypeWrapper is nameable only via a type alias and cannot receive methods; use it as a struct field instead", typeName)
	}

	// An instantiated generic cannot receive the generated methods: the
	// emitted receiver (e.g. `func (t *Box[uint64])`) would declare a type
	// parameter shadowing the argument and does not compile. Generic fields
	// inside generated containers are fine.
	genericErr := func() error {
		return fmt.Errorf("cannot generate SSZ methods for generic type instantiation %s: methods cannot be declared on an instantiated generic type; wrap it in a named struct instead", typeName)
	}

	if t.ReflectType != nil {
		rt := t.ReflectType
		if rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		if strings.Contains(rt.Name(), "[") {
			return genericErr()
		}
		if t.ReflectType.Kind() == reflect.Pointer && t.ReflectType.Name() != "" {
			return fmt.Errorf("cannot generate SSZ methods for named pointer type %s: methods cannot be declared on a pointer type", typeName)
		}
		return nil
	}

	base := t.GoTypesType
	if ptr, ok := base.(*types.Pointer); ok {
		base = ptr.Elem()
	}
	// An alias names another type; a receiver written for it would declare
	// methods on that other type, or not compile at all.
	if _, isAlias := base.(*types.Alias); isAlias {
		return fmt.Errorf("cannot generate SSZ methods for type alias %s: methods cannot be declared on an alias; generate the aliased type or declare a named type", typeName)
	}
	if named, ok := base.(*types.Named); ok {
		if named.TypeArgs().Len() > 0 {
			return genericErr()
		}
		if _, isPtr := named.Underlying().(*types.Pointer); isPtr {
			return fmt.Errorf("cannot generate SSZ methods for named pointer type %s: methods cannot be declared on a pointer type", typeName)
		}
	}
	return nil
}

// isDeclaredNamedType reports whether the top-level type is a named type
// declared in source, as opposed to an instantiation of a generic library type
// reached through a transparent alias. Only the former can carry the generated
// methods: a receiver written for `dynssz.TypeWrapper[D, T]` would name a
// foreign generic, while a receiver for a user's own `type Sidecars struct{...}`
// is an ordinary method declaration.
//
// A pointer named type is reported as declared here; validateTopLevelType
// rejects it separately with a message about the pointer.
func isDeclaredNamedType(t *CodeGeneratorTypeOptions) bool {
	if t.ReflectType != nil {
		rt := t.ReflectType
		if rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		// An instantiated generic's reflect name carries its type arguments
		// (e.g. "TypeWrapper[...]"), which no source declaration can.
		return rt.Name() != "" && !strings.Contains(rt.Name(), "[")
	}

	base := t.GoTypesType
	if ptr, ok := base.(*types.Pointer); ok {
		base = ptr.Elem()
	}
	named, ok := types.Unalias(base).(*types.Named)

	return ok && named.TypeArgs().Len() == 0
}

// isShallowDelegatedDescriptor reports whether a descriptor was shallow-built
// for a fully-delegated type (ssz-static annotation + existing Dynamic*
// methods): such descriptors carry no traversed subtree and cannot drive code
// generation.
func isShallowDelegatedDescriptor(desc *ssztypes.TypeDescriptor) bool {
	switch desc.SszType {
	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		return desc.ContainerDesc == nil
	case ssztypes.SszVectorType, ssztypes.SszListType, ssztypes.SszBitvectorType,
		ssztypes.SszBitlistType, ssztypes.SszProgressiveListType, ssztypes.SszProgressiveBitlistType:
		return desc.ElemDesc == nil
	case ssztypes.SszUnionType, ssztypes.SszCompatibleUnionType:
		return desc.UnionVariants == nil
	case ssztypes.SszUnspecifiedType:
		// The go/types parser gate returns shallow descriptors before type
		// classification, so a delegating unspecified descriptor is shallow.
		return desc.SszCompatFlags&(ssztypes.SszCompatFlagDynamicMarshaler|ssztypes.SszCompatFlagDynamicEncoder) != 0
	default:
		return false
	}
}

// staticOp describes one operation the generator emits a static method for.
type staticOp struct {
	// static are the methods a type that needs no spec value is given, owned
	// every static method of the operation the generator may emit.
	static, owned ssztypes.SszCompatFlag
	// dynamic and view are the spec-aware methods a holder calls where it
	// does not call a static one.
	dynamic, view ssztypes.SszCompatFlag
	emitted       func(opts *CodeGeneratorOptions) bool
}

var (
	marshalOp = &staticOp{
		static:  ssztypes.SszCompatFlagFastsszBufferMarshaler,
		owned:   ssztypes.SszCompatFlagFastsszBufferMarshaler | ssztypes.SszCompatFlagFastsszValueMarshaler,
		dynamic: ssztypes.SszCompatFlagDynamicMarshaler | ssztypes.SszCompatFlagDynamicEncoder,
		view:    ssztypes.SszCompatFlagDynamicViewMarshaler | ssztypes.SszCompatFlagDynamicViewEncoder,
		emitted: func(opts *CodeGeneratorOptions) bool { return !opts.NoMarshalSSZ },
	}
	unmarshalOp = &staticOp{
		static:  ssztypes.SszCompatFlagFastsszUnmarshaler,
		owned:   ssztypes.SszCompatFlagFastsszUnmarshaler,
		dynamic: ssztypes.SszCompatFlagDynamicUnmarshaler | ssztypes.SszCompatFlagDynamicDecoder,
		view:    ssztypes.SszCompatFlagDynamicViewUnmarshaler | ssztypes.SszCompatFlagDynamicViewDecoder,
		emitted: func(opts *CodeGeneratorOptions) bool { return !opts.NoUnmarshalSSZ },
	}
	sizeOp = &staticOp{
		static:  ssztypes.SszCompatFlagFastsszSizer,
		owned:   ssztypes.SszCompatFlagFastsszSizer,
		dynamic: ssztypes.SszCompatFlagDynamicSizer,
		view:    ssztypes.SszCompatFlagDynamicViewSizer,
		emitted: func(opts *CodeGeneratorOptions) bool { return !opts.NoSizeSSZ },
	}
	hashOp = &staticOp{
		static:  ssztypes.SszCompatFlagFastsszHashRoot | ssztypes.SszCompatFlagFastsszHashRootWith,
		owned:   ssztypes.SszCompatFlagFastsszHashRoot | ssztypes.SszCompatFlagFastsszHashRootWith,
		dynamic: ssztypes.SszCompatFlagDynamicHashRoot,
		view:    ssztypes.SszCompatFlagDynamicViewHashRoot,
		emitted: func(opts *CodeGeneratorOptions) bool { return !opts.NoHashTreeRoot },
	}

	staticOps = []*staticOp{marshalOp, unmarshalOp, sizeOp, hashOp}
)

// settleStaticMethods decides which static methods every requested type is
// given, before any code is emitted. A type has the static method of an
// operation when its code for it needs no spec value: no size or limit it
// reads is a spec expression, and every type it calls for the operation is
// called through a static method. The second half depends on the types it
// holds, so every type starts out with all of them and loses one whenever its
// descriptor shows it needs a spec value, until nothing changes.
//
// The result is written to every descriptor that stands for a requested type
// and to the registered compat flags, which is where the emitters read how a
// held type is called. A static method an earlier run left in the package is
// replaced by the result, so the output does not depend on it.
func (cg *CodeGenerator) settleStaticMethods() {
	// A view-only type is given no methods of its own.
	requested := make([]*CodeGeneratorTypeOptions, 0, len(cg.files))
	settled := make([]*CodeGeneratorTypeOptions, 0, len(cg.files))
	byName := make(map[string]*CodeGeneratorTypeOptions, len(cg.files))
	for _, file := range cg.files {
		for _, t := range file.Options.Types {
			requested = append(requested, t)
			if _, name := descriptorTypeName(t.Descriptor); name != "" && !t.IsViewOnly {
				byName[name] = t
				settled = append(settled, t)
			}
		}
	}

	// Every descriptor that stands for a requested type, anywhere below the
	// requested types and their views.
	standIns := make(map[*CodeGeneratorTypeOptions][]*ssztypes.TypeDescriptor, len(byName))
	seen := make(map[*ssztypes.TypeDescriptor]struct{})
	var link func(desc *ssztypes.TypeDescriptor)
	link = func(desc *ssztypes.TypeDescriptor) {
		if desc == nil {
			return
		}
		if _, ok := seen[desc]; ok {
			return
		}
		seen[desc] = struct{}{}

		// A descriptor of the type's name that lacks the methods the type
		// is registered with describes something around the type, such as an
		// optional of it, and is not called through its methods.
		if _, name := descriptorTypeName(desc); name != "" {
			if t := byName[name]; t != nil {
				if registered := getCompatFlags(t); registered != 0 && desc.SszCompatFlags&registered == registered {
					standIns[t] = append(standIns[t], desc)
				}
			}
		}
		for _, child := range descriptorChildren(desc) {
			link(child)
		}
	}
	for _, t := range requested {
		link(t.Descriptor)
		for _, viewDesc := range t.ViewDescriptors {
			link(viewDesc)
		}
	}

	owned := func(t *CodeGeneratorTypeOptions) ssztypes.SszCompatFlag {
		var flags ssztypes.SszCompatFlag
		for _, op := range staticOps {
			if op.emitted(&t.Options) {
				flags |= op.owned
			}
		}
		return flags
	}
	assign := func(t *CodeGeneratorTypeOptions, flags ssztypes.SszCompatFlag) {
		t.Options.staticMethods = flags
		mask := owned(t)
		for _, desc := range standIns[t] {
			desc.SszCompatFlags = desc.SszCompatFlags&^mask | flags
		}
		for _, key := range t.compatKeys {
			cg.compatFlags[key] = cg.compatFlags[key]&^mask | flags
		}
	}

	// A legacy or static build emits its static methods whatever they need,
	// and registered them up front. Any other build starts with all of them.
	for _, t := range settled {
		flags := getCompatFlags(t) & owned(t)
		if !t.Options.CreateLegacyFn && !t.Options.WithoutDynamicExpressions {
			for _, op := range staticOps {
				if op.emitted(&t.Options) {
					flags |= op.static
				}
			}
		}
		assign(t, flags)
	}

	for changed := true; changed; {
		changed = false
		for _, t := range settled {
			if t.Options.CreateLegacyFn || t.Options.WithoutDynamicExpressions {
				continue
			}
			for _, op := range staticOps {
				if t.Options.staticMethods&op.static != 0 && op.needsSpecs(t.Descriptor, &t.Options) {
					assign(t, t.Options.staticMethods&^op.static)
					changed = true
				}
			}
		}
	}
}

// settledStaticMethod reports whether a type is given the static method of an
// operation, as settleStaticMethods decided it. The emitters find out on their
// own whether the code they wrote needs a spec value, and a static method
// cannot take one: usedDynSpecs then contradicts the decision the types that
// hold this one were emitted against, and generation fails.
func settledStaticMethod(options *CodeGeneratorOptions, method ssztypes.SszCompatFlag, usedDynSpecs bool, typeName, methodName string) (bool, error) {
	if options.staticMethods&method == 0 {
		return false, nil
	}
	if usedDynSpecs {
		return false, fmt.Errorf("%s was given a static %s, but its code needs spec values", typeName, methodName)
	}
	return true, nil
}

// descriptorChildren returns the descriptors directly below desc.
func descriptorChildren(desc *ssztypes.TypeDescriptor) []*ssztypes.TypeDescriptor {
	var children []*ssztypes.TypeDescriptor
	if desc.ContainerDesc != nil {
		for i := range desc.ContainerDesc.Fields {
			children = append(children, desc.ContainerDesc.Fields[i].Type)
		}
	}
	if desc.ElemDesc != nil {
		children = append(children, desc.ElemDesc)
	}
	for _, variant := range desc.UnionVariants {
		children = append(children, variant)
	}
	return children
}

// needsSpecs reports whether the code of the operation for the type root
// describes needs a spec value: it reads a size or limit that is a spec
// expression, or it calls a spec-aware method of a type below it. It follows
// the emitters in how a type below the root is reached: through a static
// method, through a spec-aware one, or inline, where the types below it are
// reached in turn.
func (op *staticOp) needsSpecs(root *ssztypes.TypeDescriptor, opts *CodeGeneratorOptions) bool {
	seen := make(map[*ssztypes.TypeDescriptor]struct{})

	// inline reports whether the code emitted for desc itself and for the
	// types below it needs a spec value.
	var inline func(desc *ssztypes.TypeDescriptor) bool
	inline = func(desc *ssztypes.TypeDescriptor) bool {
		if _, ok := seen[desc]; ok {
			return false
		}
		seen[desc] = struct{}{}

		if desc.SizeExpression != nil {
			return true
		}
		if desc.MaxExpression != nil && (op != sizeOp || desc.SszType == ssztypes.SszBigIntType) {
			return true
		}

		for _, child := range descriptorChildren(desc) {
			if child == nil {
				continue
			}
			if op == sizeOp {
				reached, resolved := sizeReaches(desc, child)
				if resolved {
					return true
				}
				if !reached {
					continue
				}
			}
			switch op.reach(child, false, opts.NoFastSsz) {
			case reachDynamic:
				return true
			case reachInline:
				if inline(child) {
					return true
				}
			}
		}

		return false
	}

	return inline(root)
}

// sizeReaches reports how the size code of a type takes the size of a type
// directly below it: by reaching it as the other operations do, or, for a
// type of static size, without reaching it. The size of such a type is a
// constant, or it is resolved from the spec expressions below it.
func sizeReaches(desc, child *ssztypes.TypeDescriptor) (reached, resolved bool) {
	isStatic := child.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0
	hasSizeExpr := child.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr != 0

	switch desc.SszType {
	case ssztypes.SszOptionalType, ssztypes.SszTypeWrapperType:
		return true, false
	case ssztypes.SszOptionalListType:
		return true, isStatic && hasSizeExpr
	case ssztypes.SszVectorType, ssztypes.SszBitvectorType, ssztypes.SszUint128Type, ssztypes.SszUint256Type:
		return !isStatic, isStatic && hasSizeExpr
	default:
		return !isStatic || hasSizeExpr || child.Size == 0, false
	}
}

// How the code of an operation reaches a type below the one it is emitted for.
const (
	reachInline = iota
	reachStatic
	reachDynamic
)

// reach reports how the code of a type reaches the type desc describes, which
// it holds, for the operation. It is the one place that decides it: the
// emitters call the method it names, and settleStaticMethods follows it to
// find out which types need a spec value.
//
// A static method baked its size and limit tags in and enforces them, so a
// type with a spec expression anywhere below it is reached through a
// spec-aware method. A static build, staticBuild, never calls one: it reaches
// every static method there is, whatever noFastSsz says, and inlines a type
// that has none. A custom type has no structure to inline and is reached
// through its spec-aware method when it has one and the build may call it.
func (op *staticOp) reach(desc *ssztypes.TypeDescriptor, staticBuild, noFastSsz bool) int {
	flags := desc.SszCompatFlags
	if desc.GoTypeFlags&ssztypes.GoTypeFlagIsView != 0 {
		if flags&op.view != 0 {
			return reachDynamic
		}
		return reachInline
	}

	isCustom := desc.SszType == ssztypes.SszCustomType
	hasStatic := flags&op.owned != 0
	hasSpecExpr := desc.SszTypeFlags&(ssztypes.SszTypeFlagHasSizeExpr|ssztypes.SszTypeFlagHasMaxExpr) != 0 && !staticBuild
	useStatic := hasStatic && !hasSpecExpr && (!noFastSsz || staticBuild)

	if op == hashOp {
		// An argument-less HashTreeRoot leaves no tree on the walker, so a
		// type with a spec-aware hasher is hashed through that unless it has
		// a HashTreeRootWith, and a custom type always is.
		if isCustom {
			useStatic = hasStatic
		}
		switch {
		case flags&op.dynamic != 0 && !staticBuild && (!useStatic || flags&ssztypes.SszCompatFlagFastsszHashRootWith == 0 || isCustom):
			return reachDynamic
		case useStatic:
			return reachStatic
		default:
			return reachInline
		}
	}

	if isCustom {
		useStatic = flags&op.dynamic == 0 || (staticBuild && hasStatic)
	}
	switch {
	case useStatic:
		return reachStatic
	case staticBuild:
		return reachInline
	case flags&op.dynamic != 0:
		return reachDynamic
	default:
		return reachInline
	}
}

// getCompatFlags computes the SszCompatFlag set for a type based on its generation options.
func getCompatFlags(t *CodeGeneratorTypeOptions) ssztypes.SszCompatFlag {
	var compatFlags ssztypes.SszCompatFlag
	hasViews := len(t.ViewGoTypesTypes) > 0 || len(t.ViewReflectTypes) > 0

	// For view-only types, only set view compat flags
	if t.IsViewOnly {
		compatFlags |= viewCompatFlags(&t.Options)
	} else {
		// Data-only or data+views mode: set data compat flags
		compatFlags |= dataCompatFlags(&t.Options)

		// Data+views mode: also set view compat flags for the data type
		if hasViews {
			compatFlags |= viewCompatFlags(&t.Options)
		}
	}

	return compatFlags
}

// viewCompatFlags returns the view compat flags based on options.
func viewCompatFlags(opts *CodeGeneratorOptions) ssztypes.SszCompatFlag {
	var flags ssztypes.SszCompatFlag
	if !opts.NoMarshalSSZ && !opts.WithoutDynamicExpressions {
		flags |= ssztypes.SszCompatFlagDynamicViewMarshaler
	}
	if !opts.NoUnmarshalSSZ && !opts.WithoutDynamicExpressions {
		flags |= ssztypes.SszCompatFlagDynamicViewUnmarshaler
	}
	if !opts.NoSizeSSZ && !opts.WithoutDynamicExpressions {
		flags |= ssztypes.SszCompatFlagDynamicViewSizer
	}
	if !opts.NoHashTreeRoot && !opts.WithoutDynamicExpressions {
		flags |= ssztypes.SszCompatFlagDynamicViewHashRoot
	}
	if opts.CreateEncoderFn {
		flags |= ssztypes.SszCompatFlagDynamicViewEncoder
	}
	if opts.CreateDecoderFn {
		flags |= ssztypes.SszCompatFlagDynamicViewDecoder
	}
	return flags
}

// dataCompatFlags returns the data compat flags based on options.
func dataCompatFlags(opts *CodeGeneratorOptions) ssztypes.SszCompatFlag {
	var flags ssztypes.SszCompatFlag
	if !opts.NoMarshalSSZ && !opts.WithoutDynamicExpressions {
		flags |= ssztypes.SszCompatFlagDynamicMarshaler
	}
	if !opts.NoUnmarshalSSZ && !opts.WithoutDynamicExpressions {
		flags |= ssztypes.SszCompatFlagDynamicUnmarshaler
	}
	if !opts.NoSizeSSZ && !opts.WithoutDynamicExpressions {
		flags |= ssztypes.SszCompatFlagDynamicSizer
	}
	if !opts.NoHashTreeRoot && !opts.WithoutDynamicExpressions {
		flags |= ssztypes.SszCompatFlagDynamicHashRoot
	}
	if opts.CreateEncoderFn {
		flags |= ssztypes.SszCompatFlagDynamicEncoder
	}
	if opts.CreateDecoderFn {
		flags |= ssztypes.SszCompatFlagDynamicDecoder
	}

	// The static methods share one emission condition, so each flag follows it
	// together with the switch that suppresses its own method.
	if opts.CreateLegacyFn || opts.WithoutDynamicExpressions {
		if !opts.NoMarshalSSZ {
			flags |= ssztypes.SszCompatFlagFastsszBufferMarshaler
			if opts.CreateLegacyFn {
				flags |= ssztypes.SszCompatFlagFastsszValueMarshaler
			}
		}
		if !opts.NoUnmarshalSSZ {
			flags |= ssztypes.SszCompatFlagFastsszUnmarshaler
		}
		if !opts.NoSizeSSZ {
			flags |= ssztypes.SszCompatFlagFastsszSizer
		}
	}
	if !opts.NoHashTreeRoot && (opts.CreateLegacyFn || opts.WithoutDynamicExpressions) {
		flags |= ssztypes.SszCompatFlagFastsszHashRoot | ssztypes.SszCompatFlagFastsszHashRootWith
	}
	return flags
}

// staticTrueDeclaration is what a fixed-size generated type registers.
const staticTrueDeclaration = `ssz-static:"true"`

// delegateAnnotationFor returns the declaration a generated type registers for
// the runs that reach it fully delegated: whether it is fixed-size (ssz-static),
// which lets both engines describe it without descending into its subtree,
// and, for a variable-size type, the bytes every value holds in its fixed
// section as the emitted code frames it. ssz-minsize holds the floor when no
// spec value is defined; dynssz-minsize holds the expression the spec resolves
// to it, in which every spec-decided part carries the :fallback the type's
// own code resolves it with, so the parts resolve on their own. A static
// type declares its size the same way, for the floors of the types that hold
// it; its own decoding reads the size from its sizer.
func delegateAnnotationFor(desc *ssztypes.TypeDescriptor, options *CodeGeneratorOptions) string {
	annotation := `ssz-static:"false"`
	if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		annotation = staticTrueDeclaration
	}
	f, ok := floorDeclaration(desc, options)
	if !ok {
		return annotation
	}
	if f.lit > 0 {
		annotation += fmt.Sprintf(` ssz-minsize:"%d"`, f.lit)
	}
	if expr := f.expression(); expr != "" {
		annotation += fmt.Sprintf(" dynssz-minsize:%q", expr)
	}
	return annotation
}

// declFloor is the floor a type declares: the bytes when no spec value is
// defined, and, when one takes part, the spec-decided parts and the bytes no
// spec value decides, which the expression states as one constant.
type declFloor struct {
	lit      uint64
	parts    []string
	constant uint64
}

// expression returns the spec expression resolving the floor, or "" when no
// spec value takes part.
func (f declFloor) expression() string {
	if len(f.parts) == 0 {
		return ""
	}
	expr := strings.Join(f.parts, "+")
	if f.constant > 0 {
		expr += fmt.Sprintf("+%d", f.constant)
	}
	return expr
}

// floorDeclaration returns the bytes every value of desc holds, as minSizeExpr
// computes them for a traversed type: a static type holds exactly its size, a
// container's fixed section holds every static field and four offset bytes per
// dynamic field, a vector of dynamic elements holds one offset and one
// element floor per element, a bit list, a union, an optional or a big.Int
// holds one byte, and everything else can serialize to nothing. A static build declares no
// expression: its sizes are baked. A child described
// without its subtree contributes the floor its own generation declared. The
// result is false when the floor overflows.
func floorDeclaration(desc *ssztypes.TypeDescriptor, options *CodeGeneratorOptions) (declFloor, bool) {
	if desc == nil {
		return declFloor{}, true
	}
	if isShallowDelegatedDescriptor(desc) {
		return declaredFloor(desc, options)
	}
	if desc.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic == 0 {
		return staticFloorDeclaration(desc, options)
	}
	switch desc.SszType {
	case ssztypes.SszTypeWrapperType:
		return floorDeclaration(desc.ElemDesc, options)
	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		if desc.ContainerDesc == nil {
			return declFloor{}, true
		}
		return sumFloorDeclarations(desc.ContainerDesc.Fields, options)
	case ssztypes.SszVectorType:
		if desc.ElemDesc == nil {
			return declFloor{}, true
		}
		perElem, ok := floorDeclaration(desc.ElemDesc, options)
		if !ok {
			return declFloor{}, false
		}
		perElem.lit += 4
		perElem.constant += 4
		return scaleFloorDeclaration(desc, options, perElem)
	case ssztypes.SszBitlistType, ssztypes.SszProgressiveBitlistType, ssztypes.SszUnionType, ssztypes.SszCompatibleUnionType,
		ssztypes.SszOptionalType, ssztypes.SszBigIntType:
		// The termination bit's byte, the selector byte, the presence byte or
		// the sign byte.
		return declFloor{lit: 1, constant: 1}, true
	default:
		return declFloor{}, true
	}
}

// declaredFloor is the floor a child described without its subtree declared
// (see delegateFloor), as a part of the floor of the type holding it. The
// constant its expression ends with folds into the holder's; a static build
// keeps the literal only.
func declaredFloor(desc *ssztypes.TypeDescriptor, options *CodeGeneratorOptions) (declFloor, bool) {
	lit, expr, ok := delegateFloor(desc, options)
	if !ok {
		return declFloor{}, true
	}
	if expr == "" || options.WithoutDynamicExpressions {
		return declFloor{lit: lit, constant: lit}, true
	}
	f := declFloor{lit: lit}
	if tail := trailingConstant(expr); tail != "" {
		constant, err := strconv.ParseUint(tail, 10, 64)
		if err != nil {
			return declFloor{}, true
		}
		f.constant = constant
		expr = strings.TrimSuffix(strings.TrimSuffix(expr, tail), "+")
	}
	if expr != "" {
		f.parts = []string{expr}
	}
	return f, true
}

// trailingConstant returns the integer a floor expression ends with as a
// top-level "+N" term, or "".
func trailingConstant(expr string) string {
	i := strings.LastIndex(expr, "+")
	if i < 0 || i == len(expr)-1 {
		return ""
	}
	for _, c := range expr[i+1:] {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return expr[i+1:]
}

// staticFloorDeclaration is floorDeclaration for a static type: its size,
// which a spec value may feed through a vector length or a spec-sized field.
// A width read from a sizer at run time is not expressed.
func staticFloorDeclaration(desc *ssztypes.TypeDescriptor, options *CodeGeneratorOptions) (declFloor, bool) {
	if isShallowDelegatedDescriptor(desc) {
		return declaredFloor(desc, options)
	}
	if desc.SszTypeFlags&ssztypes.SszTypeFlagHasSizeExpr == 0 || options.WithoutDynamicExpressions {
		return declFloor{lit: uint64(desc.Size), constant: uint64(desc.Size)}, true
	}
	if desc.SszTypeFlags&ssztypes.SszTypeFlagSizerWidth != 0 {
		return declFloor{}, true
	}
	switch desc.SszType {
	case ssztypes.SszTypeWrapperType:
		return staticFloorDeclaration(desc.ElemDesc, options)
	case ssztypes.SszContainerType, ssztypes.SszProgressiveContainerType:
		if desc.ContainerDesc == nil {
			return declFloor{}, true
		}
		return sumFloorDeclarations(desc.ContainerDesc.Fields, options)
	case ssztypes.SszVectorType, ssztypes.SszBitvectorType:
		if desc.ElemDesc == nil {
			return declFloor{}, true
		}
		if desc.SszTypeFlags&ssztypes.SszTypeFlagHasBitSize != 0 && desc.SizeExpression != nil {
			// A bit count occupies the bytes that hold it: the quotient,
			// rounded up as the fallback operator rounds its operand.
			return declFloor{lit: uint64(desc.Size), parts: []string{fmt.Sprintf("(%s/8):%d", *desc.SizeExpression, desc.Size)}}, true
		}
		perElem, ok := staticFloorDeclaration(desc.ElemDesc, options)
		if !ok {
			return declFloor{}, false
		}
		return scaleFloorDeclaration(desc, options, perElem)
	default:
		return declFloor{lit: uint64(desc.Size), constant: uint64(desc.Size)}, true
	}
}

// sumFloorDeclarations sums a container's fixed section: every static field's
// floor and four offset bytes per dynamic field.
func sumFloorDeclarations(fields []ssztypes.FieldDescriptor, options *CodeGeneratorOptions) (declFloor, bool) {
	var f declFloor
	for _, field := range fields {
		if field.Type.SszTypeFlags&ssztypes.SszTypeFlagIsDynamic != 0 {
			f.lit += 4
			f.constant += 4
			continue
		}
		fieldFloor, ok := floorDeclaration(field.Type, options)
		if !ok {
			return declFloor{}, false
		}
		sum, carry := bits.Add64(f.lit, fieldFloor.lit, 0)
		if carry != 0 {
			return declFloor{}, false
		}
		f.lit = sum
		f.parts = append(f.parts, fieldFloor.parts...)
		f.constant += fieldFloor.constant
	}
	return f, true
}

// groupSum parenthesizes a part that is a top-level sum, so it multiplies as
// a whole.
func groupSum(part string) string {
	depth := 0
	for _, c := range part {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case '+', '-':
			if depth == 0 {
				return "(" + part + ")"
			}
		}
	}
	return part
}

// scaleFloorDeclaration multiplies a per-element floor by a vector's element
// count. A literal count distributes over the parts and the constant; a count
// a spec value decides, with the literal as its fallback, multiplies the
// element's whole expression.
func scaleFloorDeclaration(desc *ssztypes.TypeDescriptor, options *CodeGeneratorOptions, perElem declFloor) (declFloor, bool) {
	count := uint64(desc.Len)
	hi, lo := bits.Mul64(count, perElem.lit)
	if hi != 0 {
		return declFloor{}, false
	}
	f := declFloor{lit: lo}
	if desc.SizeExpression == nil || options.WithoutDynamicExpressions {
		if len(perElem.parts) == 0 {
			f.constant = lo
			return f, true
		}
		for _, part := range perElem.parts {
			f.parts = append(f.parts, fmt.Sprintf("%d*%s", count, groupSum(part)))
		}
		f.constant = count * perElem.constant
		return f, true
	}
	countExpr := fmt.Sprintf("(%s):%d", *desc.SizeExpression, count)
	switch {
	case len(perElem.parts) > 0:
		f.parts = []string{fmt.Sprintf("%s*(%s)", countExpr, perElem.expression())}
	case perElem.constant == 1:
		f.parts = []string{countExpr}
	case perElem.constant > 0:
		f.parts = []string{fmt.Sprintf("%s*%d", countExpr, perElem.constant)}
	}
	return f, true
}

// packageScopeNames returns the top-level identifier names declared in the
// package that owns t (pointers and aliases unwrapped). Returns nil when the
// package cannot be determined (e.g. reflection-driven types with no go/types
// information), in which case no names are reserved.
func packageScopeNames(t types.Type) []string {
	if t == nil {
		return nil
	}
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return nil
	}
	return named.Obj().Pkg().Scope().Names()
}

// generateFile creates the complete Go source code for a single file.
//
// This internal method handles the generation of one complete Go source file,
// including package declaration, imports, and all requested SSZ methods for
// the specified types. It manages import organization, code formatting,
// and ensures the generated code is valid Go.
//
// Parameters:
//   - fileName: The target file name (used for metadata in generated code)
//   - packagePath: The Go package path for the generated file
//   - opts: Complete file generation options with resolved type configurations
//
// Returns:
//   - string: The complete generated Go source code
//   - error: An error if generation fails due to code generation issues
//
// The generated file includes:
//   - File header with generation metadata and version information
//   - Package declaration
//   - Organized import statements
//   - Variable declarations for error handling
//   - Generated SSZ methods for all specified types
func (cg *CodeGenerator) generateFile(packagePath string, opts *CodeGeneratorFileOptions) (string, error) {
	if len(opts.Types) == 0 {
		return "", fmt.Errorf("no types requested for generation")
	}

	typePrinter := NewTypePrinter(packagePath)
	typePrinter.AddAlias("github.com/pk910/dynamic-ssz", "dynssz")
	// Reserve the target package's top-level identifiers so a generated import
	// alias (e.g. sszutils, hasher, binary, dynssz) never collides with one.
	for _, t := range opts.Types {
		if names := packageScopeNames(t.GoTypesType); names != nil {
			typePrinter.ReserveNames(names)
			break
		}
	}
	codeBuilder := strings.Builder{}
	annotationsBuilder := strings.Builder{}
	hashParts := [][]byte{}

	// A type listed twice for the same output would emit its method set twice and
	// fail to compile ("method already declared"). Reject the duplicate with a
	// clear error instead of producing broken code that reports success.
	seenTypes := make(map[string]struct{}, len(opts.Types))

	for _, t := range opts.Types {
		if _, dup := seenTypes[t.TypeName]; dup {
			return "", fmt.Errorf("type %s is listed more than once for the same output; remove the duplicate entry", t.TypeName)
		}
		seenTypes[t.TypeName] = struct{}{}

		if t.Descriptor == nil {
			return "", fmt.Errorf("type %s has no descriptor", t.TypeName)
		}
		if t.IsViewOnly && len(t.ViewDescriptors) == 0 {
			return "", fmt.Errorf("type %s is view-only but declares no view types; add views or drop the view-only flag", t.TypeName)
		}

		// A recursive descriptor graph is only emittable when every cycle can be
		// broken by a delegated method call; verify before emission so an
		// unsupported shape produces a clear error instead of unbounded recursion.
		// A generated child is reached through its static MarshalSSZTo either when
		// fastssz delegation is enabled, or when WithoutDynamicExpressions forces
		// the static path regardless of NoFastSsz. Dynamic* delegation only
		// terminates a cycle when the emitter actually calls those methods, which
		// it never does under WithoutDynamicExpressions (dynamic-only children are
		// inlined there).
		staticDelegation := !t.Options.NoFastSsz || t.Options.WithoutDynamicExpressions
		dynamicDelegation := !t.Options.WithoutDynamicExpressions
		if err := validateEmittableGraph(t.Descriptor, staticDelegation, dynamicDelegation); err != nil {
			return "", fmt.Errorf("cannot generate code for %s: %w", t.TypeName, err)
		}
		for _, viewDesc := range t.ViewDescriptors {
			if err := validateEmittableGraph(viewDesc, staticDelegation, dynamicDelegation); err != nil {
				return "", fmt.Errorf("cannot generate code for view of %s: %w", t.TypeName, err)
			}
		}

		t.Options.generated = cg.compatFlags
		t.Options.annotationResolver = cg.annotationResolver

		// The spec expressions of the type's methods are resolved together,
		// by one method the DynSsz instance caches the result of, and each
		// view's by a method of its own. They lead the type's methods, and
		// are known once those are generated, so the methods are collected
		// apart and appended after them.
		set := newSpecSetGenerator(typePrinter.TypeString(t.Descriptor), typePrinter.InnerTypeString(t.Descriptor), typePrinter.InnerTypeString(t.Descriptor), "buildDynSSZSpecSet")
		var viewSets []*specSetGenerator
		methodsBuilder := strings.Builder{}

		if !t.IsViewOnly {
			hash := t.Descriptor.GetTypeHash()
			hashParts = append(hashParts, hash[:])

			err := cg.generateSSZMethods(t.Descriptor, typePrinter, &methodsBuilder, "", &t.Options, set)
			if err != nil {
				return "", fmt.Errorf("failed to generate code for %s: %w", t.TypeName, err)
			}

			// Declare static/dynamic so the reflection typecache can shallow-build
			// this fully-delegated type without descending into its subtree.
			fmt.Fprintf(&annotationsBuilder, "var _ = sszutils.Annotate[%s](`%s`)\n", typePrinter.InnerTypeString(t.Descriptor), delegateAnnotationFor(t.Descriptor, &t.Options))
		}

		// View methods bake spec expressions into their bodies; without dynamic
		// expressions they would serve the default spec sizes to any spec-laden
		// DynSsz (which delegates by interface assertion). Skipping them keeps
		// the runtime on the reflection path, which sizes views correctly.
		if len(t.ViewDescriptors) > 0 && !t.Options.WithoutDynamicExpressions {
			for _, viewDesc := range t.ViewDescriptors {
				hash := viewDesc.GetTypeHash()
				hashParts = append(hashParts, hash[:])
			}

			var err error
			viewSets, err = cg.generateSSZViewMethods(t.Descriptor, t.ViewDescriptors, typePrinter, &methodsBuilder, &t.Options)
			if err != nil {
				return "", fmt.Errorf("failed to generate code for view types of %s: %w", t.TypeName, err)
			}

			// Each view schema type may have its own static/dynamic shape, so the
			// annotation is emitted per view schema type (not the base type).
			for _, viewDesc := range t.ViewDescriptors {
				fmt.Fprintf(&annotationsBuilder, "var _ = sszutils.Annotate[%s](`%s`)\n", typePrinter.ViewTypeString(viewDesc, false), delegateAnnotationFor(viewDesc, &t.Options))
			}
		}

		set.emit(&codeBuilder)
		for _, viewSet := range viewSets {
			viewSet.emit(&codeBuilder)
		}
		codeBuilder.WriteString(methodsBuilder.String())
	}

	typesHash := sha256.Sum256(bytes.Join(hashParts, []byte{}))
	typePrinter.AddImport("github.com/pk910/dynamic-ssz/sszutils", "sszutils")

	// collect & sort imports
	importsMap := typePrinter.Imports()

	sysImports := make([]TypeImport, 0, len(importsMap))
	pkgImports := make([]TypeImport, 0, len(importsMap))
	for path, alias := range importsMap {
		if presetAlias := typePrinter.Aliases()[path]; presetAlias != "" {
			alias = presetAlias
		} else if defaultAlias := typePrinter.defaultAlias(path); alias == defaultAlias {
			alias = ""
		}

		// Split third-party imports from stdlib/local paths without paying the cost
		// of compiling and running a regexp in this hot codegen path.
		if isThirdPartyImport(path) {
			pkgImports = append(pkgImports, TypeImport{
				Alias: alias,
				Path:  path,
			})
		} else {
			sysImports = append(sysImports, TypeImport{
				Alias: alias,
				Path:  path,
			})
		}
	}

	sort.Slice(sysImports, func(i, j int) bool {
		return sysImports[i].Path < sysImports[j].Path
	})

	sort.Slice(pkgImports, func(i, j int) bool {
		return pkgImports[i].Path < pkgImports[j].Path
	})

	// Build the file content directly
	mainCodeBuilder := strings.Builder{}

	// File header
	headerTemplate := cg.headerTemplate
	if headerTemplate == "" {
		headerTemplate = DefaultHeaderTemplate
	}
	header := strings.ReplaceAll(headerTemplate, "{hash}", hex.EncodeToString(typesHash[:]))
	header = strings.ReplaceAll(header, "{version}", "v"+Version)
	mainCodeBuilder.WriteString(header)
	if !strings.HasSuffix(header, "\n") {
		mainCodeBuilder.WriteString("\n")
	}
	// A blank line keeps the header from becoming the package's doc comment;
	// a template that already ends in one is left as it is.
	if !strings.HasSuffix(mainCodeBuilder.String(), "\n\n") {
		mainCodeBuilder.WriteString("\n")
	}
	fmt.Fprintf(&mainCodeBuilder, "package %s\n\n", opts.PackageName)

	// Imports
	if len(sysImports) > 0 || len(pkgImports) > 0 {
		mainCodeBuilder.WriteString("import (\n")
		for _, imp := range sysImports {
			if imp.Alias != "" {
				fmt.Fprintf(&mainCodeBuilder, "\t%s \"%s\"\n", imp.Alias, imp.Path)
			} else {
				fmt.Fprintf(&mainCodeBuilder, "\t\"%s\"\n", imp.Path)
			}
		}

		if len(sysImports) > 0 && len(pkgImports) > 0 {
			mainCodeBuilder.WriteString("\n")
		}

		for _, imp := range pkgImports {
			if imp.Alias != "" {
				fmt.Fprintf(&mainCodeBuilder, "\t%s \"%s\"\n", imp.Alias, imp.Path)
			} else {
				fmt.Fprintf(&mainCodeBuilder, "\t\"%s\"\n", imp.Path)
			}
		}
		mainCodeBuilder.WriteString(")\n\n")
	}

	// Type annotations (ssz-static declarations) up front so the reflection
	// typecache can shallow-build these fully-delegated types.
	if annotationsBuilder.Len() > 0 {
		mainCodeBuilder.WriteString(annotationsBuilder.String())
		mainCodeBuilder.WriteString("\n")
	}

	// Generated code
	generatedCode := codeBuilder.String()
	if strings.HasSuffix(generatedCode, "\n\n") {
		generatedCode = generatedCode[:len(generatedCode)-1] // trim final double line break
	}
	mainCodeBuilder.WriteString(generatedCode)

	// Normalize the assembled file to canonical gofmt formatting so template
	// spacing does not have to replicate gofmt's context-dependent rules.
	formattedCode, err := formatGoSource(mainCodeBuilder.String())
	if err != nil {
		return "", fmt.Errorf("failed to format generated code for package %s: %w", opts.PackageName, err)
	}

	return formattedCode, nil
}

// generateSSZMethods generates all SSZ methods for a single type (data or view).
//
// This internal method orchestrates the generation of all requested SSZ methods
// for a specific type. It delegates to specialized generators for each method type
// and tracks whether dynamic SSZ functionality is used.
//
// The method generates methods in a specific order to ensure proper dependencies:
//  1. Marshal methods (MarshalSSZTo, MarshalSSZDyn)
//  2. Size methods (SizeSSZ, SizeSSZDyn)
//  3. Unmarshal methods (UnmarshalSSZ, UnmarshalSSZDyn)
//  4. Hash tree root methods (HashTreeRoot, HashTreeRootDyn)
//
// Parameters:
//   - desc: Type descriptor containing all metadata for SSZ code generation
//   - typePrinter: Type string formatter for import and alias management
//   - codeBuilder: String builder to append generated code to
//   - viewName: Name of the view type for function name postfix (empty string for data type)
//   - options: Generation options controlling which methods to generate
//
// Returns:
//   - bool: True if any generated code uses dynamic SSZ functionality
//   - error: An error if any method generation fails
func (cg *CodeGenerator) generateSSZMethods(desc *ssztypes.TypeDescriptor, typePrinter *TypePrinter, codeBuilder *strings.Builder, viewName string, options *CodeGeneratorOptions, set *specSetGenerator) error {
	// Generate the actual methods using flattened generators
	var err error
	typeName := typePrinter.TypeStringWithoutTracking(desc, viewName != "")

	if !options.NoMarshalSSZ {
		err = generateMarshal(desc, codeBuilder, typePrinter, viewName, options, set)
		if err != nil {
			return fmt.Errorf("failed to generate marshal for %s: %w", typeName, err)
		}
	}

	if options.CreateEncoderFn {
		err = generateEncoder(desc, codeBuilder, typePrinter, viewName, options, set)
		if err != nil {
			return fmt.Errorf("failed to generate encoder for %s: %w", typeName, err)
		}
	}

	if !options.NoUnmarshalSSZ {
		err = generateUnmarshal(desc, codeBuilder, typePrinter, viewName, options, set)
		if err != nil {
			return fmt.Errorf("failed to generate unmarshal for %s: %w", typeName, err)
		}
	}

	if options.CreateDecoderFn {
		err = generateDecoder(desc, codeBuilder, typePrinter, viewName, options, set)
		if err != nil {
			return fmt.Errorf("failed to generate decoder for %s: %w", typeName, err)
		}
	}

	if !options.NoSizeSSZ {
		err = generateSize(desc, codeBuilder, typePrinter, viewName, options, set)
		if err != nil {
			return fmt.Errorf("failed to generate size for %s: %w", typeName, err)
		}
	}

	if !options.NoHashTreeRoot {
		err = generateHashTreeRoot(desc, codeBuilder, typePrinter, viewName, options, set)
		if err != nil {
			return fmt.Errorf("failed to generate hash tree root for %s: %w", typeName, err)
		}
	}

	return nil
}

// generateSSZViewMethods generates the view dispatchers and the methods of
// every view, and returns the spec set of each view in the views' order.
func (cg *CodeGenerator) generateSSZViewMethods(dataType *ssztypes.TypeDescriptor, views []*ssztypes.TypeDescriptor, typePrinter *TypePrinter, codeBuilder *strings.Builder, options *CodeGeneratorOptions) ([]*specSetGenerator, error) {
	recursion := newRecursionBound(dataType, options)
	// Generate the actual methods using flattened generators
	var err error

	viewFnNameMap := make(map[*ssztypes.TypeDescriptor]string)

	getViewFnName := func(desc *ssztypes.TypeDescriptor) string {
		if fnName, ok := viewFnNameMap[desc]; ok {
			return fnName
		}

		typeName := typePrinter.TypeStringWithoutTracking(desc, true)
		if idx := strings.Index(typeName, "."); idx != -1 {
			typeName = typeName[idx+1:]
		}
		typeName = strings.ReplaceAll(typeName, "-", "_")
		typeName = strings.ReplaceAll(typeName, "*", "")

		fnName := typeName
		counter := 0
		for {
			exists := false
			for _, existingName := range viewFnNameMap {
				if existingName == fnName {
					exists = true
					break
				}
			}
			if !exists {
				break
			}
			fnName = fmt.Sprintf("%s_%d", typeName, counter)
			counter++
		}

		viewFnNameMap[desc] = fnName
		return fnName
	}

	// A view's expressions are its own, keyed by the data type and the view.
	viewSets := make(map[*ssztypes.TypeDescriptor]*specSetGenerator, len(views))
	getViewSet := func(desc *ssztypes.TypeDescriptor) *specSetGenerator {
		if set, ok := viewSets[desc]; ok {
			return set
		}
		set := newSpecSetGenerator(typePrinter.TypeString(dataType), typePrinter.InnerTypeString(dataType), typePrinter.InnerViewTypeString(desc), "buildDynSSZSpecSet_"+getViewFnName(desc))
		viewSets[desc] = set
		return set
	}

	// A view dispatcher hands back a closure, which has nowhere to take a
	// nesting depth. For a type on a recursive cycle the closure instead calls
	// the depth-carrying method and supplies the depth itself: zero from the
	// public dispatcher, and the caller's depth from the unexported twin. That
	// mirrors how the non-view methods are paired, and keeps the exported view
	// interfaces unchanged.
	buildViewDispatcher := func(fnPrefix string, mainFn func() string, sig viewFnSignature, depthExpr string) {
		// A target is redirected to its twin only when its own methods carry
		// a depth: a view that leaves the recursive field out has plain
		// methods even when the data type is on a cycle. The fastssz fallback
		// is emitted as a literal closure and has no twin to name.
		wrap := func(target string, targetDesc *ssztypes.TypeDescriptor) string {
			if depthExpr == "" || !recursion.threads(targetDesc) || strings.ContainsAny(target, "(") {
				return target
			}
			return fmt.Sprintf("func(%s) %s {\n\t\treturn %s(%s, %s)\n\t}", sig.params, sig.results, depthMethodName(target), sig.args, depthExpr)
		}

		appendCode(codeBuilder, 1, "switch view.(type) {\n")

		if !options.ViewOnly {
			mainFnName := mainFn()
			if mainFnName != "" {
				appendCode(codeBuilder, 1, "case nil, %s:\n", typePrinter.TypeString(dataType))
				appendCode(codeBuilder, 2, "return %s\n", wrap(mainFnName, dataType))
			}
		}

		for _, view := range views {
			typeName := typePrinter.ViewTypeString(view, true)
			viewFnName := getViewFnName(view)
			appendCode(codeBuilder, 1, "case %s:\n", typeName)
			appendCode(codeBuilder, 2, "return %s\n", wrap(fmt.Sprintf("t.%s_%s", fnPrefix, viewFnName), view))
		}
		appendCode(codeBuilder, 1, "}\n")
	}

	// emitViewDispatcher writes the public dispatcher and, when any target's
	// methods carry a depth, the unexported twin a cyclic parent calls to keep
	// the depth advancing across the view boundary.
	// action states, for the dispatcher's doc comment, what the returned
	// function does with the type as the given view.
	emitViewDispatcher := func(publicName, fnPrefix, action string, sig viewFnSignature, mainFn func() string) {
		typeName := typePrinter.TypeString(dataType)
		cyclic := recursion.threads(dataType)
		for _, view := range views {
			cyclic = cyclic || recursion.threads(view)
		}

		depthExpr := ""
		if cyclic {
			depthExpr = "0"
		}
		appendCode(codeBuilder, 0, "// %s returns the function that %s the %s as the given view, or nil for a view it does not serve.\n", publicName, action, typeName)
		appendCode(codeBuilder, 0, "func (t %s) %s(view any) func(%s) %s {\n", typeName, publicName, sig.params, sig.results)
		buildViewDispatcher(fnPrefix, mainFn, sig, depthExpr)
		appendCode(codeBuilder, 1, "return nil\n")
		appendCode(codeBuilder, 0, "}\n\n")

		if !cyclic {
			return
		}

		appendCode(codeBuilder, 0, "// %s dispatches like %s while carrying the nesting depth of the recursive cycle %s lies on.\n",
			depthMethodName(publicName), publicName, typeName)
		appendCode(codeBuilder, 0, "func (t %s) %s(view any, depth int) func(%s) %s {\n", typeName, depthMethodName(publicName), sig.params, sig.results)
		buildViewDispatcher(fnPrefix, mainFn, sig, depthParam)
		appendCode(codeBuilder, 1, "return nil\n")
		appendCode(codeBuilder, 0, "}\n\n")
	}

	if !options.NoMarshalSSZ {
		emitViewDispatcher("MarshalSSZDynView", "marshalSSZView", "marshals", viewFnSignature{params: "ds sszutils.DynamicSpecs, buf []byte", results: "([]byte, error)", args: "ds, buf"}, func() string {
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagDynamicMarshaler != 0 {
				return "t.MarshalSSZDyn"
			}
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagFastsszBufferMarshaler != 0 {
				return "func(_ sszutils.DynamicSpecs, buf []byte) ([]byte, error) {\n\treturn t.MarshalSSZTo(buf)\n\t}"
			}
			return ""
		})

		for _, desc := range views {
			viewName := getViewFnName(desc)
			err = generateMarshal(desc, codeBuilder, typePrinter, viewName, options, getViewSet(desc))
			if err != nil {
				return nil, fmt.Errorf("failed to generate marshal for %s: %w", viewName, err)
			}
		}
	}

	if options.CreateEncoderFn {
		emitViewDispatcher("MarshalSSZEncoderView", "marshalSSZEncoderView", "encodes", viewFnSignature{params: "ds sszutils.DynamicSpecs, enc sszutils.Encoder", results: typeNameError, args: "ds, enc"}, func() string {
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagDynamicEncoder != 0 {
				return "t.MarshalSSZEncoder"
			}
			return ""
		})

		for _, desc := range views {
			viewName := getViewFnName(desc)
			err = generateEncoder(desc, codeBuilder, typePrinter, viewName, options, getViewSet(desc))
			if err != nil {
				return nil, fmt.Errorf("failed to generate encoder for %s: %w", viewName, err)
			}
		}
	}

	if !options.NoUnmarshalSSZ {
		emitViewDispatcher("UnmarshalSSZDynView", "unmarshalSSZView", "unmarshals", viewFnSignature{params: "ds sszutils.DynamicSpecs, buf []byte", results: typeNameError, args: "ds, buf"}, func() string {
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagDynamicUnmarshaler != 0 {
				return "t.UnmarshalSSZDyn"
			}
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagFastsszUnmarshaler != 0 {
				return "func(_ sszutils.DynamicSpecs, buf []byte) error {\n\treturn t.UnmarshalSSZ(buf)\n\t}"
			}
			return ""
		})

		for _, desc := range views {
			viewName := getViewFnName(desc)
			err = generateUnmarshal(desc, codeBuilder, typePrinter, viewName, options, getViewSet(desc))
			if err != nil {
				return nil, fmt.Errorf("failed to generate unmarshal for %s: %w", viewName, err)
			}
		}
	}

	if options.CreateDecoderFn {
		emitViewDispatcher("UnmarshalSSZDecoderView", "unmarshalSSZDecoderView", "decodes", viewFnSignature{params: "ds sszutils.DynamicSpecs, dec sszutils.Decoder", results: typeNameError, args: "ds, dec"}, func() string {
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagDynamicDecoder != 0 {
				return "t.UnmarshalSSZDecoder"
			}
			return ""
		})

		for _, desc := range views {
			viewName := getViewFnName(desc)
			err = generateDecoder(desc, codeBuilder, typePrinter, viewName, options, getViewSet(desc))
			if err != nil {
				return nil, fmt.Errorf("failed to generate decoder for %s: %w", viewName, err)
			}
		}
	}

	if !options.NoSizeSSZ {
		emitViewDispatcher("SizeSSZDynView", "sizeSSZView", "sizes", viewFnSignature{params: "ds sszutils.DynamicSpecs", results: typeNameInt, args: "ds"}, func() string {
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagDynamicSizer != 0 {
				return "t.SizeSSZDyn"
			}
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagFastsszSizer != 0 {
				return "func(_ sszutils.DynamicSpecs) int {\n\treturn t.SizeSSZ()\n\t}"
			}
			return ""
		})

		for _, desc := range views {
			viewName := getViewFnName(desc)
			err = generateSize(desc, codeBuilder, typePrinter, viewName, options, getViewSet(desc))
			if err != nil {
				return nil, fmt.Errorf("failed to generate size for %s: %w", viewName, err)
			}
		}
	}

	if !options.NoHashTreeRoot {
		emitViewDispatcher("HashTreeRootWithDynView", "hashTreeRootView", "hashes", viewFnSignature{params: "ds sszutils.DynamicSpecs, hh sszutils.HashWalker", results: typeNameError, args: "ds, hh"}, func() string {
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagDynamicHashRoot != 0 {
				return "t.HashTreeRootWithDyn"
			}
			if dataType.SszCompatFlags&ssztypes.SszCompatFlagFastsszHashRoot != 0 {
				if dataType.SszCompatFlags&ssztypes.SszCompatFlagFastsszHashRootWith != 0 {
					return "func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {\n\treturn t.HashTreeRootWith(hh)\n\t}"
				}
				return "func(_ sszutils.DynamicSpecs, hh sszutils.HashWalker) error {\n\tif root, err := t.HashTreeRoot(); err != nil {\n\t\treturn err\n\t} else {\n\t\thh.AppendBytes32(root[:])\n\t}\n\treturn nil\n\t}"
			}
			return ""
		})

		for _, desc := range views {
			viewName := getViewFnName(desc)
			err = generateHashTreeRoot(desc, codeBuilder, typePrinter, viewName, options, getViewSet(desc))
			if err != nil {
				return nil, fmt.Errorf("failed to generate hash tree root for %s: %w", viewName, err)
			}
		}
	}

	sets := make([]*specSetGenerator, 0, len(views))
	for _, desc := range views {
		sets = append(sets, getViewSet(desc))
	}
	return sets, nil
}

func isThirdPartyImport(path string) bool {
	before, _, ok := strings.Cut(path, "/")
	if !ok {
		return strings.Contains(path, ".")
	}
	return strings.Contains(before, ".")
}
