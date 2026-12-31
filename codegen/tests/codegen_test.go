package tests

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/codegen/tests/views"
	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/ssztypes"
	"github.com/pk910/dynamic-ssz/sszutils"
)

type TestPayload struct {
	Name     string         // Test name
	Payload  any            // Test payload
	View     any            // Test view
	Specs    map[string]any // Dynamic specifications
	Hash     string         // Expected hash root
	Extended bool           // Payload needs extended types to hash
}

var testMatrix = []TestPayload{
	{
		Name:    "SimpleTypes1",
		Payload: SimpleTypes1_Payload,
		Specs:   map[string]any{},
		Hash:    "bec0d5229e4833e2d8c37b1faca5ef770809daee540caf5809951676ee234f58",
	},
	{
		Name:    "SimpleTypes2",
		Payload: SimpleTypes2_Payload,
		Specs:   map[string]any{},
		Hash:    "8026899f40abd06e808372e98a47af2d87cd60ed4d9b44a495a029b825ef2b34",
	},
	{
		Name:    "SimpleTypes3",
		Payload: SimpleTypes3_Payload,
		Specs:   map[string]any{},
		Hash:    "7ae2dd701191c23929aa6e665ec82840881d2ecdbc821852c70692584653b46b",
	},
	{
		Name:    "SimpleTypesWithSpecs",
		Payload: SimpleTypesWithSpecs_Payload,
		Specs:   SimpleTypesWithSpecs_Specs,
		Hash:    "92a6c92ba823ca5421ac5d4d5652c8a79c2be2fc9b7c27cac098257a4c04871d",
	},
	{
		Name:    "SimpleTypesWithSpecs2",
		Payload: SimpleTypesWithSpecs2_Payload,
		Specs:   SimpleTypesWithSpecs_Specs,
		Hash:    "9982ff6cd691c967e02d67c5e729cb071b0f2d54735a5c26c18202c6a7a51714",
	},
	{
		Name:    "ProgressiveTypes",
		Payload: ProgressiveTypes_Payload,
		Specs:   map[string]any{},
		Hash:    "38a69cbd79a59c60505dac63c0330a57737f891a352cda1acd879cd778ca8cff",
	},
	{
		// classic spec unions: None selected (U1), a dynamic variant (U2) and
		// a value-carrying selector 0 (U3). The mix_in_selector construction
		// itself is pinned independently in TestUnionHashTreeRoot (root pkg).
		Name:    "ClassicUnionTypes",
		Payload: ClassicUnionTypes_Payload,
		Specs:   map[string]any{},
		Hash:    "87141e56fc9d1fa6b2cc3cfdd0283bcc77b744cf7d9b9bbbb5b309d0d5a67bef",
	},
	{
		// progressive container auto-detected from ssz-index tags alone
		Name:    "ProgIndexOnly",
		Payload: ProgIndexOnly_Payload,
		Specs:   map[string]any{},
		Hash:    "0c3b77007ca813db8a3d0ced4634530d9db15785e4b7a2b6c21db45c9ccd6409",
	},
	{
		// ssz-max:"0" is a no-limit placeholder, not a zero limit
		Name:     "ZeroMaxList",
		Payload:  ZeroMaxList_Payload,
		Specs:    map[string]any{},
		Extended: true,
		Hash:     "8dfcc0c61e1cfbec317bfc62c874364d717f1ba3ca13cfe07d86864883c24093",
	},
	{
		// A list element whose fixed section shrinks with the spec preset: the
		// decoders may not bound the declared count by a generated constant.
		Name:    "SpecShrunkList",
		Payload: SpecShrunkList_Payload,
		Specs:   SpecShrunkList_Specs,
		Hash:    "1d01f38b53c776df6e3a72e9594dff762175c0411c619ee60519f718c71d0f7e",
	},
	{
		// A Go array whose SSZ length resolves above its static ssz-size.
		Name:    "VecSpecLen",
		Payload: VecSpecLen_Payload,
		Specs:   VecSpecLen_Specs,
		Hash:    "2a904e56b27cee459633a119d2413867dbe38405517bd33404bf5cf597de5291",
	},
	{
		// Lists of type wrappers around basic values: transparent, so they must
		// merkleize like the plain lists they alias.
		Name:    "WrappedElemLists",
		Payload: WrappedElemLists_Payload,
		Specs:   map[string]any{},
		Hash:    "c2286724d36b75bd9e5a20a3b0af93d41da4ebfe8951aac9018741e25b481724",
	},
	{
		// A list element that is a vector of dynamic containers with a
		// spec-driven length: its minimum is the vector's offset table plus each
		// entry's fixed section.
		Name:    "SpecVecList",
		Payload: SpecVecList_Payload,
		Specs:   SpecShrunkList_Specs,
		Hash:    "00111a3bcce33ac26823df94e590d1021c3c480c9d1a7a1cd0cc966259b1473e",
	},
	{
		// EIP-7916 progressive-bitlist with an all-zero top 256-bit chunk. The
		// golden root is cross-checked against ethereum/remerkleable and an
		// independent raw-SHA256 implementation. Reflection and codegen share the
		// hasher, so this golden (not the differential check) is what guards the
		// chunk-count regression. See ProgBitlistZeroTop in types.go.
		Name:    "ProgBitlistZeroTop",
		Payload: ProgBitlistZeroTop_Payload,
		Specs:   map[string]any{},
		Hash:    "b039aa14167fdfd184839eb032e714ef89e0b42478e2db1ed1353759c200dda5",
	},
	{
		Name:    "ViewTypes_View1",
		Payload: ViewTypes1_Payload,
		View:    (*ViewTypes1_View1)(nil),
		Specs:   map[string]any{},
		Hash:    "e356af1d78a71ba3c5d8dd1d513f58bb82f6640b413bf9648d0a0435f967a5fe",
	},
	{
		Name:    "ViewTypes_View2",
		Payload: ViewTypes1_Payload,
		View:    (*ViewTypes1_View2)(nil),
		Specs:   map[string]any{},
		Hash:    "3b00274c7a34ebc3e1d9b1e63d620569cf5278848be7b15b26a848ef4d975861",
	},
	{
		Name:    "ViewTypes_View3",
		Payload: ViewTypes1_Payload,
		View:    (*views.ViewTypes1_View3)(nil),
		Specs:   map[string]any{},
		Hash:    "1bee9de04dd4f275d8c785741e5ae754bc95d6cf3d6abf1f98c3a41d066f557f",
	},
	{
		Name:    "GenCovBranches",
		Payload: GenCovBranches_Payload,
		Specs:   GenCovBranches_Specs,
		Hash:    "5467d3272bb3d7fdc5a98771df8936d8ed00c8e2bc1c8524b231f0029b3a394d",
	},
	{
		Name:    "GenCovCustomHolder2",
		Payload: GenCovCustomHolder2_Payload,
		Specs:   map[string]any{},
		Hash:    "0a3b5fb13b2a99c649c2e75acf707a67c5cb680117a3e0dcc2934b891f7f1156",
	},
	{
		Name:    "GenCovWideOffsets",
		Payload: GenCovWideOffsets_Payload,
		Specs:   map[string]any{},
		Hash:    "f1bab90ff9c8f01b31fa444c6d9b2ace4749d0dcf3d6ca1ae35f4b9e00b284cb",
	},
	{
		Name:    "ViewMixHolder",
		Payload: ViewMixHolder_Payload,
		Specs:   map[string]any{},
		Hash:    "456ee5221d38378f438da8642b94f564ed87bb8c617ee14fbc5541253719d8f1",
	},
	{
		Name:    "ViewMixHolder_View",
		Payload: ViewMixHolder_Payload,
		View:    (*ViewMixHolder_View)(nil),
		Specs:   map[string]any{},
		Hash:    "456ee5221d38378f438da8642b94f564ed87bb8c617ee14fbc5541253719d8f1",
	},
	{
		Name:    "ViewMixHolder_Specs",
		Payload: ViewMixHolder_SpecsPayload,
		Specs:   ViewMixHolder_Specs,
		Hash:    "df2cea5403681de5ab70770d29523dfc8b3bee55ee5d19aa42e7770530daa6af",
	},
	{
		Name:    "ViewMixHolder_View_Specs",
		Payload: ViewMixHolder_SpecsPayload,
		View:    (*ViewMixHolder_View)(nil),
		Specs:   ViewMixHolder_Specs,
		Hash:    "df2cea5403681de5ab70770d29523dfc8b3bee55ee5d19aa42e7770530daa6af",
	},
	{
		Name:    "AnnotatedContainer",
		Payload: AnnotatedContainer_Payload,
		Specs:   map[string]any{},
		Hash:    "683902f02e8035c2301b0eac540d4e311d24638abd660e4fd8f580db8e63a89d",
	},
	{
		Name:    "AnnotatedOverrideContainer",
		Payload: AnnotatedOverrideContainer_Payload,
		Specs:   map[string]any{},
		Hash:    "54c8f24f17a7e2d9e94b9e85fa70732fa91682e2c4b674343ae1df7bd0d17c56",
	},
	{
		Name:    "AnnotatedSpecsContainer",
		Payload: AnnotatedSpecsContainer_Payload,
		Specs:   AnnotatedSpecs,
		Hash:    "909350b0e5b120f7adc6261f9e953fba9fdb14e6b92867d5d5b00483228f2517",
	},
	{
		Name:    "AnnotatedNestedContainer",
		Payload: AnnotatedNestedContainer_Payload,
		Specs:   map[string]any{},
		Hash:    "984701b6584a109df60dc555cc22d000b724f85c3391c915ef362be9898b4b54",
	},
	{
		Name:    "TopLevelStructWrapper",
		Payload: TopLevelStructWrapper_Payload,
		Specs:   map[string]any{},
		Hash:    "0dbb6d5f4c46a2b34546ba81531263e908ea2ead013bfc0d4117f94d68ee1691",
	},
}

func TestCodegenGeneration(t *testing.T) {
	for i := range testMatrix {
		payload := &testMatrix[i]
		t.Run(payload.Name, func(t *testing.T) {
			testCodegenPayload(t, payload)
		})
	}
}

func TestCodegenExtendedTypes(t *testing.T) {
	payloads := []struct {
		name    string
		payload ExtendedTypes1
	}{
		{"WithOptionals", ExtendedTypes1_Payload1},
		{"NilOptionals", ExtendedTypes1_Payload2},
	}

	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			testCodegenPayloadByReflection(t, tc.payload, nil, dynssz.WithExtendedTypes())
		})
	}

	t.Run("OptionalCycle", func(t *testing.T) {
		testCodegenPayloadByReflection(t, RecursiveOptNode_Payload, nil, dynssz.WithExtendedTypes())
	})
}

// TestCodegenBigIntGolden pins the generated big.Int hash tree root against
// hardcoded golden values. The other codegen tests for extended types are purely
// differential (codegen vs reflection), so a simultaneous change to both engines
// would otherwise go unnoticed; these golden roots catch it. ExtendedTypes1 has a
// value big.Int field, CoverageTypes2 a pointer *big.Int.
func TestCodegenBigIntGolden(t *testing.T) {
	cases := []struct {
		name    string
		payload any
		golden  string
	}{
		{"valueBigInt", ExtendedTypes1_Payload1, "29e70bed46a1d689e21122f9a425c56cf63c05c72c307488a0626205a1b5a412"},
		{"pointerBigInt", CoverageTypes2_Payload1, "9f187208f2264c56c945c495d2b170c40e9469de661fea65d07a6aa990824fff"},
	}

	ds := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, err := ds.HashTreeRoot(tc.payload)
			if err != nil {
				t.Fatalf("HashTreeRoot: %v", err)
			}
			if got := hex.EncodeToString(root[:]); got != tc.golden {
				t.Fatalf("codegen big.Int root changed: got %s want %s", got, tc.golden)
			}
		})
	}
}

func TestCodegenCoverageTypes1(t *testing.T) {
	testCodegenPayloadByReflection(t, CoverageTypes1_Payload, SimpleTypesWithSpecs_Specs)
}

// assertRequiresDelegation verifies a payload that is only expressible through
// its generated Dynamic* methods — it carries a structurally illegal innard
// ([0]uint64) guarded by an ssz-static annotation, so the type must be
// shallow-built and delegated rather than traversed. The delegating engine must
// handle it end to end, while disabling delegation (WithNoDelegation) must make
// the reflection engine reject it: forcing a full traversal reaches the illegal
// innard, proving the type genuinely depends on delegation and is never silently
// walked.
func assertRequiresDelegation(t *testing.T, payload any) {
	t.Helper()

	genDs := dynssz.NewDynSsz(nil)
	enc, err := genDs.MarshalSSZ(payload)
	if err != nil {
		t.Fatalf("delegating MarshalSSZ failed: %v", err)
	}
	root, err := genDs.HashTreeRoot(payload)
	if err != nil {
		t.Fatalf("delegating HashTreeRoot failed: %v", err)
	}
	roundtrip := reflect.New(reflect.TypeOf(payload)).Interface()
	if err = genDs.UnmarshalSSZ(roundtrip, enc); err != nil {
		t.Fatalf("delegating UnmarshalSSZ failed: %v", err)
	}
	rtRoot, err := genDs.HashTreeRoot(roundtrip)
	if err != nil {
		t.Fatalf("delegating HashTreeRoot (roundtrip) failed: %v", err)
	}
	if root != rtRoot {
		t.Fatalf("round-trip changed the hash tree root: %x != %x", root, rtRoot)
	}

	refDs := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation())
	if _, err := refDs.MarshalSSZ(payload); err == nil {
		t.Fatal("WithNoDelegation MarshalSSZ unexpectedly succeeded; the type must be un-reflectable and require delegation")
	}
}

// TestCodegenNestedDelegated exercises the shallow-build gate. The containers
// reference fully-delegated types carrying a structurally illegal innard
// ([0]uint64). They only generate (parser gate) and delegate (reflection
// typecache gate) because both shallow-build the nested type via its ssz-static
// annotation instead of traversing — and rejecting — that innard. The Static case
// uses ssz-static:"true" (fixed, runtime delegated size); Dynamic uses "false".
func TestCodegenNestedDelegated(t *testing.T) {
	t.Run("Static", func(t *testing.T) {
		assertRequiresDelegation(t, NestedDelegatedContainer_Payload)
	})
	t.Run("Dynamic", func(t *testing.T) {
		assertRequiresDelegation(t, NestedDelegatedDynContainer_Payload)
	})
}

// TestCodegenRecursiveTypes compares the generated code against the reflection
// engine for recursive shapes: self-recursion through a bounded list, and a
// cycle closed through a container field with a spec-dependent limit inside
// the cycle.
func TestCodegenRecursiveTypes(t *testing.T) {
	t.Run("SelfRecursion", func(t *testing.T) {
		testCodegenPayloadByReflection(t, RecursiveNode_Payload, nil)
	})
	t.Run("ContainerClosedCycle", func(t *testing.T) {
		testCodegenPayloadByReflection(t, RecursiveTree_Payload, RecursiveTree_Specs)
	})
	t.Run("ContainerClosedCycleDefaultSpecs", func(t *testing.T) {
		testCodegenPayloadByReflection(t, RecursiveTree_Payload, nil)
	})
	t.Run("InlineMemberCycle", func(t *testing.T) {
		testCodegenPayloadByReflection(t, RecursiveInlineHolder_Payload, nil)
	})
	t.Run("ValueElementCycle", func(t *testing.T) {
		testCodegenPayloadByReflection(t, RecursiveValNode_Payload, nil)
	})
}

// TestCodegenAnnotatedTypes tests root-level annotated non-struct types
// and containers that use annotated types as fields.
func TestCodegenAnnotatedTypes(t *testing.T) {
	// Root-level annotated lists
	t.Run("AnnotatedList", func(t *testing.T) {
		testCodegenPayloadByReflection(t, AnnotatedList{1, 2, 3, 4, 5}, nil)
	})
	t.Run("AnnotatedList2", func(t *testing.T) {
		testCodegenPayloadByReflection(t, AnnotatedList2{100, 200, 300}, nil)
	})
	t.Run("AnnotatedByteList", func(t *testing.T) {
		testCodegenPayloadByReflection(t, AnnotatedByteList{0xaa, 0xbb, 0xcc}, nil)
	})

	// Annotated type with dynamic specs as root
	t.Run("AnnotatedWithSpecs", func(t *testing.T) {
		testCodegenPayloadByReflection(t, AnnotatedWithSpecs{1, 2, 3}, AnnotatedSpecs)
	})

	// Container with annotated fields (no field tag overrides)
	t.Run("AnnotatedContainer", func(t *testing.T) {
		testCodegenPayloadByReflection(t, AnnotatedContainer_Payload, nil)
	})

	// Container where field tag overrides the type annotation
	t.Run("AnnotatedOverrideContainer", func(t *testing.T) {
		testCodegenPayloadByReflection(t, AnnotatedOverrideContainer_Payload, nil)
	})

	// Container with dynamic-spec annotated field
	t.Run("AnnotatedSpecsContainer", func(t *testing.T) {
		testCodegenPayloadByReflection(t, AnnotatedSpecsContainer_Payload, AnnotatedSpecs)
	})

	// Nested containers with annotated types at multiple levels
	t.Run("AnnotatedNestedContainer", func(t *testing.T) {
		testCodegenPayloadByReflection(t, AnnotatedNestedContainer_Payload, nil)
	})
}

func TestCodegenCoverageTypes2(t *testing.T) {
	payloads := []struct {
		name    string
		payload CoverageTypes2
	}{
		{"WithValues", CoverageTypes2_Payload1},
		{"NilPointers", CoverageTypes2_Payload2},
	}

	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			testCodegenPayloadByReflection(t, tc.payload, nil, dynssz.WithExtendedTypes())
		})
	}
}

// TestCodegenReadOnlyMethodsKeepNilPointers checks that the generated marshal,
// encoder and hash methods leave a nil pointer field nil: they are read-only
// entry points and are called concurrently on shared values.
func TestCodegenReadOnlyMethodsKeepNilPointers(t *testing.T) {
	type marshalToer interface {
		MarshalSSZTo(dst []byte) ([]byte, error)
	}
	type hashTreeRootWither interface {
		HashTreeRootWith(hh sszutils.HashWalker) error
	}
	type hashTreeRooter interface {
		HashTreeRoot() ([32]byte, error)
	}
	if _, generated := any(&CoverageTypes2{}).(hashTreeRootWither); !generated {
		t.Skip("no generated code present")
	}

	nilFields := func(t *testing.T, v *CoverageTypes2, op string) {
		t.Helper()
		if v.I8p != nil || v.I16p != nil || v.I32p != nil || v.I64p != nil ||
			v.F32p != nil || v.F64p != nil || v.Bigp != nil {
			t.Errorf("%s allocated a nil pointer field: %+v", op, v)
		}
	}

	v := CoverageTypes2_Payload2
	marshaler, ok := any(&v).(marshalToer)
	if !ok {
		t.Fatal("generated MarshalSSZTo missing")
	}
	if _, err := marshaler.MarshalSSZTo(nil); err != nil {
		t.Fatalf("MarshalSSZTo: %v", err)
	}
	nilFields(t, &v, "MarshalSSZTo")

	v = CoverageTypes2_Payload2
	encoder, ok := any(&v).(sszutils.DynamicEncoder)
	if !ok {
		t.Fatal("generated MarshalSSZEncoder missing")
	}
	enc := sszutils.NewBufferEncoder(make([]byte, 0, 128))
	if err := encoder.MarshalSSZEncoder(dynssz.NewDynSsz(nil), enc); err != nil {
		t.Fatalf("MarshalSSZEncoder: %v", err)
	}
	nilFields(t, &v, "MarshalSSZEncoder")

	v = CoverageTypes2_Payload2
	hasherWith, ok := any(&v).(hashTreeRootWither)
	if !ok {
		t.Fatal("generated HashTreeRootWith missing")
	}
	if err := hasherWith.HashTreeRootWith(hasher.NewHasher()); err != nil {
		t.Fatalf("HashTreeRootWith: %v", err)
	}
	nilFields(t, &v, "HashTreeRootWith")

	// Concurrent hashing of one shared value must be race-free.
	shared := CoverageTypes2_Payload2
	hashRoot, ok := any(&shared).(hashTreeRooter)
	if !ok {
		t.Fatal("generated HashTreeRoot missing")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := hashRoot.HashTreeRoot(); err != nil {
				t.Errorf("HashTreeRoot: %v", err)
			}
		}()
	}
	wg.Wait()
	nilFields(t, &shared, "concurrent HashTreeRoot")
}

func TestCodegenCoverageTypes3(t *testing.T) {
	testCodegenPayloadByReflection(t, CoverageTypes3_Payload, CoverageTypes3_Specs, dynssz.WithExtendedTypes())
}

func TestCodegenCoverageTypes4(t *testing.T) {
	testCodegenPayloadByReflection(t, CoverageTypes4_Payload, nil, dynssz.WithExtendedTypes())
}

func TestCodegenCoverageTypes5(t *testing.T) {
	testCodegenPayloadByReflection(t, CoverageTypes5_Payload, nil, dynssz.WithExtendedTypes())
}

func TestCodegenCoverageTypes6(t *testing.T) {
	testCodegenPayloadByReflection(t, CoverageTypes6_Payload, nil, dynssz.WithExtendedTypes())
}

func TestCodegenCoverageTypes7(t *testing.T) {
	testCodegenPayloadByReflection(t, CoverageTypes7_Payload, CoverageTypes7_Specs)
}

func TestCodegenNoDynExprTypes(t *testing.T) {
	testCodegenPayloadByReflection(t, NoDynExprTypes_Payload, nil)
	testCodegenPayloadByReflection(t, NoDynStreamCustomHolder_Payload, nil)

	// A static build's streaming encoder resolves spec values, so the sizes
	// it writes offsets from have to be the resolved ones too.
	testCodegenPayloadByReflection(t, NoDynStreamSpecParent_Payload, nil)
	testCodegenPayloadByReflection(t, NoDynStreamSpecParent_SpecPayload, map[string]any{"NODYN_STREAM_WIDTH": uint64(3)})

	// The static batch round-trips the dual-surface custom type on the stream
	// paths. Which method set the generated code reaches it through is the
	// generator's own invariant, checked where the generator is.
	// A static build generates no MarshalSSZDyn; its streaming encoder is what
	// tells generated code from none.
	if _, generated := any(&NoDynStreamCustomHolder_Payload).(sszutils.DynamicEncoder); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	var w bytes.Buffer
	if err := ds.MarshalSSZWriter(&NoDynStreamCustomHolder_Payload, &w); err != nil {
		t.Fatalf("writer: %v", err)
	}
	var back NoDynStreamCustomHolder
	if err := ds.UnmarshalSSZReader(&back, bytes.NewReader(w.Bytes()), w.Len()); err != nil {
		t.Fatalf("reader: %v", err)
	}
	if back != NoDynStreamCustomHolder_Payload {
		t.Fatalf("stream round trip = %+v, want %+v", back, NoDynStreamCustomHolder_Payload)
	}

	// A custom type that carries spec-aware methods depends on the spec, and
	// so does the static build that holds it: every operation reaches the
	// custom type through its spec-aware methods, and a value only the
	// resolved limit admits is sized, hashed, written and read alike.
	testCodegenPayloadByReflection(t, NoDynStreamSpecCustomHolder_Payload, nil)
	specs := map[string]any{"NODYN_CUSTOM_MAX": uint64(8)}
	testCodegenPayloadByReflection(t, NoDynStreamSpecCustomHolder_SpecPayload, specs)
	ds = dynssz.NewDynSsz(specs)
	want, err := ds.MarshalSSZ(&NoDynStreamSpecCustomHolder_SpecPayload)
	if err != nil {
		t.Fatalf("spec marshal: %v", err)
	}
	for _, size := range []int{len(want), -1} {
		var specBack NoDynStreamSpecCustomHolder
		if err = ds.UnmarshalSSZReader(&specBack, bytes.NewReader(want), size); err != nil {
			t.Fatalf("spec reader (size %d): %v", size, err)
		}
		if !reflect.DeepEqual(specBack, NoDynStreamSpecCustomHolder_SpecPayload) {
			t.Fatalf("spec stream round trip (size %d) = %+v, want %+v", size, specBack, NoDynStreamSpecCustomHolder_SpecPayload)
		}
	}
}

// TestCodegenNoDynNest enforces the without-dynamic-expressions invariant on a
// set of parents nesting a generated child, generated with -with-streaming
// -without-fastssz -without-dynamic-expressions (gen_nodynnest.yaml). The
// generated file (compiled as part of this package) must contain no *Dyn buffer
// function and must round-trip against reflection for every parent shape.
func TestCodegenNoDynNest(t *testing.T) {
	testCodegenPayloadByReflection(t, NoDynRecursiveHolder_Payload, nil)
	testCodegenPayloadByReflection(t, NoDynNestProg_Payload, nil)
	testCodegenPayloadByReflection(t, NoDynNestList_Payload, nil)
	testCodegenPayloadByReflection(t, NoDynNestVec_Payload, nil)
	testCodegenPayloadByReflection(t, NoDynNestField_Payload, nil)
	testCodegenPayloadByReflection(t, NoDynNestChild{A: []byte{1, 2}, B: 9}, nil)
}

// TestCodegenAtkNest hammers the without-dynamic-expressions static/inlining
// path on richer shapes (gen_atknest.yaml, generated with -with-streaming
// -without-fastssz -without-dynamic-expressions -with-extended-types): deep
// containers-of-containers, union/wrapper/optional nesting of generated children,
// and an external well-behaved delegated type inlined from its structure. The
// generated file must contain no *Dyn buffer call (the buffer AND streaming
// paths), must round-trip byte/size/root-identical to reflection for every shape,
// and the inlined delegated region must equal what the delegated Dynamic* method
// produces.
func TestCodegenAtkNest(t *testing.T) {
	ext := dynssz.WithExtendedTypes()
	testCodegenPayloadByReflection(t, AtkNestD1_Payload, nil, ext)
	testCodegenPayloadByReflection(t, AtkNestUnion_Payload, nil, ext)
	testCodegenPayloadByReflection(t, AtkNestWrapper_Payload, nil, ext)
	testCodegenPayloadByReflection(t, AtkNestOpt_Payload, nil, ext)
	testCodegenPayloadByReflection(t, AtkNestOptList_Payload, nil, ext)
	testCodegenPayloadByReflection(t, AtkWellHolder_Payload, nil, ext)
	testCodegenPayloadByReflection(t, GenCovCustomHolder_Payload, nil, ext)
	testCodegenPayloadByReflection(t, GenCovPtrWrapper_Payload, nil, ext)

	// The inlined static encoding of the external delegated child must be
	// byte-identical to what its own Dynamic* method produces. AtkWellHolder is
	// A(uint64) N(child) V([2]child); marshal it and check each 8-byte child
	// region equals child.MarshalSSZDyn.
	genDs := dynssz.NewDynSsz(nil, ext)
	got, err := genDs.MarshalSSZ(AtkWellHolder_Payload)
	if err != nil {
		t.Fatalf("marshal AtkWellHolder: %v", err)
	}
	if len(got) != 32 {
		t.Fatalf("AtkWellHolder expected 32 bytes, got %d", len(got))
	}
	children := []atkWellDelegated{AtkWellHolder_Payload.N, AtkWellHolder_Payload.V[0], AtkWellHolder_Payload.V[1]}
	for i, child := range children {
		want, err := child.MarshalSSZDyn(nil, nil)
		if err != nil {
			t.Fatalf("child.MarshalSSZDyn: %v", err)
		}
		region := got[8+i*8 : 8+i*8+8]
		if !bytes.Equal(region, want) {
			t.Errorf("inlined child region %d = %x, delegated method = %x", i, region, want)
		}
	}
}

// A batch that mixes generation modes per type (gen_mixed.yaml) analyzes each
// type in its own mode: the static type is inlined, the default-mode type
// delegates to its opaque child instead of traversing it, and the extended
// type does not widen its neighbours.
func TestCodegenMixedModes(t *testing.T) {
	if _, generated := any(&MixedOpaqueHolder_Payload).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}

	genDs := dynssz.NewDynSsz(nil)
	got, err := genDs.MarshalSSZ(&MixedOpaqueHolder_Payload)
	if err != nil {
		t.Fatalf("marshal MixedOpaqueHolder: %v", err)
	}
	// The expected bytes are built from a local copy: the s390x assembler
	// rejects a byte-reversing load addressed straight at a package-level
	// variable's field.
	opaque := MixedOpaqueHolder_Payload
	want, err := opaque.N.MarshalSSZDyn(nil, nil)
	if err != nil {
		t.Fatalf("child MarshalSSZDyn: %v", err)
	}
	want = binary.LittleEndian.AppendUint64(want, opaque.A)
	if !bytes.Equal(got, want) {
		t.Fatalf("MixedOpaqueHolder = %x, want %x", got, want)
	}
	var back MixedOpaqueHolder
	if err = genDs.UnmarshalSSZ(&back, got); err != nil {
		t.Fatalf("unmarshal MixedOpaqueHolder: %v", err)
	}
	if back.N.V != opaque.N.V || back.A != opaque.A {
		t.Fatalf("round trip = %+v", back)
	}
	// Two leaves: the delegated child's root and the uint64 chunk.
	var chunks [64]byte
	binary.LittleEndian.PutUint64(chunks[0:], opaque.N.V)
	binary.LittleEndian.PutUint64(chunks[32:], opaque.A)
	wantRoot := sha256.Sum256(chunks[:])
	root, err := genDs.HashTreeRoot(&MixedOpaqueHolder_Payload)
	if err != nil {
		t.Fatalf("hash MixedOpaqueHolder: %v", err)
	}
	if root != wantRoot {
		t.Fatalf("MixedOpaqueHolder root = %x, want %x", root, wantRoot)
	}

	testCodegenPayloadByReflection(t, MixedStatic_Payload, nil)
	testCodegenPayloadByReflection(t, MixedExt_Payload, nil, dynssz.WithExtendedTypes())
	testCodegenPayloadByReflection(t, MixedDynCustomHolder_Payload, nil)

	// A negative delegated size is a refusal, not a size. Both engines report
	// it wherever a size is taken, and the generated sizer passes it on
	// instead of summing it into a plausible total. The generated buffer
	// marshal derives its offsets from the bytes written, so it never asks.
	neg := &MixedNegSizeHolder{A: 1, L: make([]mixedNegSizeCustom, 2)}
	genDs = dynssz.NewDynSsz(nil)
	refDs := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	for name, ds := range map[string]*dynssz.DynSsz{"generated": genDs, "reflection": refDs} {
		var w bytes.Buffer
		if err := ds.MarshalSSZWriter(neg, &w); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
			t.Errorf("%s writer: err = %v, want the SSZ size limit reported", name, err)
		}
	}
	if _, err := refDs.MarshalSSZ(neg); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("reflection marshal: err = %v, want the SSZ size limit reported", err)
	}
	if _, err := refDs.SizeSSZ(neg); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("reflection size: err = %v, want the SSZ size limit reported", err)
	}
	if _, err := genDs.SizeSSZ(neg); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Errorf("generated size: err = %v, want the SSZ size limit reported", err)
	}
	if sizer, ok := any(neg).(interface {
		SizeSSZDyn(sszutils.DynamicSpecs) int
	}); ok {
		if got := sizer.SizeSSZDyn(genDs); got != -1 {
			t.Errorf("generated SizeSSZDyn = %d, want -1 for a delegate that refuses", got)
		}
	}
}

// A declared length is a claim about the input: an 8-byte input against a
// 65536-element vector of variable-size elements, a 3-billion-byte vector
// and a 4 GiB bigint limit is refused on every decode path of both engines
// without allocating for the declaration, on 64-bit and 32-bit targets alike.
func TestCodegenDeclaredSizeBounded(t *testing.T) {
	in := []byte{4, 0, 0, 0, 0, 0, 0, 0}
	engines := map[string]*dynssz.DynSsz{
		"generated":  dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes()),
		"reflection": dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes(), dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()),
	}
	for name, ds := range engines {
		for _, shape := range []struct {
			name string
			mk   func() any
		}{
			{"DynVecDeclared", func() any { return new(DynVecDeclared) }},
			{"BigVecFixed", func() any { return new(BigVecFixed) }},
			{"BigIntLimit", func() any { return new(BigIntLimit) }},
		} {
			for _, path := range []struct {
				name string
				run  func(any) error
			}{
				{"buffer", func(v any) error { return ds.UnmarshalSSZ(v, in) }},
				{"reader", func(v any) error { return ds.UnmarshalSSZReader(v, bytes.NewReader(in), len(in)) }},
				{"reader-unknown", func(v any) error { return ds.UnmarshalSSZReader(v, bytes.NewReader(in), -1) }},
			} {
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				err := path.run(shape.mk())
				runtime.ReadMemStats(&after)
				if err == nil {
					t.Errorf("%s %s %s: an 8-byte input was accepted", name, shape.name, path.name)
				}
				if grew := after.TotalAlloc - before.TotalAlloc; grew > 1<<20 {
					t.Errorf("%s %s %s: allocated %d bytes for an 8-byte input", name, shape.name, path.name, grew)
				}
			}
		}
	}
}

// A dynssz expression that resolves to 0 must fall back to the static value in
// both engines. Previously the generated code applied the literal
// 0 limit and rejected the value while reflection fell back, diverging.
func TestCodegenResolvedZeroFallsBackToStatic(t *testing.T) {
	// dynssz-max ANNOTATED_MAX resolves to 0 -> both fall back to ssz-max:"10".
	testCodegenPayloadByReflection(t, AnnotatedWithSpecs{1, 2, 3}, map[string]any{"ANNOTATED_MAX": 0})
}

// When the dynssz expression resolves to 0 and the only static value is the
// placeholder 0 (no positive fallback), both engines must error rather than
// silently encode a zero-capacity list.
func TestCodegenZeroStaticMaxResolvesToZeroErrors(t *testing.T) {
	payload := AnnotatedZeroStaticMax{1, 2, 3}

	// A positive resolved value works in both engines and they agree.
	testCodegenPayloadByReflection(t, payload, map[string]any{"ZEROSTATIC_MAX": 8})

	// Resolving to 0 leaves no positive fallback: the reflection descriptor build
	// and the generated code must both error.
	zeroSpecs := map[string]any{"ZEROSTATIC_MAX": 0}
	refDs := dynssz.NewDynSsz(zeroSpecs, dynssz.WithNoFastSsz(), dynssz.WithNoFastHash())
	if _, err := refDs.MarshalSSZ(payload); err == nil {
		t.Error("reflection: expected error for max resolving to 0 with no positive static fallback")
	}
	genDs := dynssz.NewDynSsz(zeroSpecs)
	if _, err := genDs.MarshalSSZ(&payload); err == nil {
		t.Error("codegen: expected error for max resolving to 0 with no positive static fallback")
	}
}

// The same dead end reached the other way: the spec value is not defined at all
// rather than defined as 0. A placeholder ssz-max:"0" says the limit comes from
// the spec, so an absent key leaves nothing to encode or hash against, and both
// engines have to say so -- for an empty list as much as a full one, since it is
// the type that is unknowable, not the value.
func TestCodegenZeroStaticMaxUndefinedErrors(t *testing.T) {
	if _, generated := any(&AnnotatedZeroStaticMax{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	noSpecs := map[string]any{} // ZEROSTATIC_MAX is not defined
	refDs := dynssz.NewDynSsz(noSpecs, dynssz.WithNoFastSsz(), dynssz.WithNoFastHash(), dynssz.WithNoDelegation())
	genDs := dynssz.NewDynSsz(noSpecs)

	for _, payload := range []AnnotatedZeroStaticMax{{}, {1, 2, 3}} {
		p := payload
		if _, err := refDs.HashTreeRoot(&p); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("reflection(%d elements): err = %v, want ErrInvalidConstraint", len(p), err)
		}
		if _, err := genDs.HashTreeRoot(&p); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("codegen(%d elements): err = %v, want ErrInvalidConstraint", len(p), err)
		}
	}

	// A positive static value is a real fallback, so an undefined spec key just
	// leaves it in place.
	testCodegenPayloadByReflection(t, AnnotatedWithSpecs{1, 2, 3}, noSpecs)
}

// Refusing an undefined limit must not take away the ways to say "unbounded":
// an ssz-max:"0" with no expression, and no tag at all, both still hash under
// extended types.
func TestCodegenLimitlessRemainsExpressible(t *testing.T) {
	if _, generated := any(&ZeroMaxList{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	gen := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
	refl := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes(), dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())

	for _, tc := range []struct {
		name    string
		payload any
	}{
		{"zero max, no expression", &ZeroMaxList_Payload},
		{"no tag", &UnboundedList_Payload},
		{"no tag, bitlist", &UnboundedBitlist_Payload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			genRoot, err := gen.HashTreeRoot(tc.payload)
			if err != nil {
				t.Fatalf("generated: %v", err)
			}
			reflRoot, err := refl.HashTreeRoot(tc.payload)
			if err != nil {
				t.Fatalf("reflection: %v", err)
			}
			if genRoot != reflRoot {
				t.Errorf("generated root %x differs from reflection %x", genRoot, reflRoot)
			}
		})
	}
}

// A multi-dimensional fixed vector whose inner size is dynssz-resolved must pad
// missing outer rows with the resolved inner byte size, not the static fallback
// . Previously codegen padded with the baked static inner size,
// producing a shorter encoding than reflection.
func TestCodegenMultiDimVectorPadding(t *testing.T) {
	testCodegenPayloadByReflection(t, SpecMatrix_Payload, SpecMatrix_Specs)
}

// The generated buffer unmarshal must reject trailing data after a fixed-size
// container, matching the streaming decoder and reflection paths.
func TestCodegenRejectsTrailingData(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)
	valid, err := ds.MarshalSSZ(&ProgIndexOnly_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	trailing := append(append([]byte{}, valid...), 0xde, 0xad)

	// Buffer path must reject the trailing bytes (previously accepted them).
	var a ProgIndexOnly
	if err := ds.UnmarshalSSZ(&a, trailing); err == nil {
		t.Error("UnmarshalSSZ accepted trailing data after a fixed container")
	}
	// Streaming path must reject them too, consistently.
	var b ProgIndexOnly
	if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(trailing), len(trailing)); err == nil {
		t.Error("UnmarshalSSZReader accepted trailing data after a fixed container")
	}
	// The exact-length buffer must still decode.
	var c ProgIndexOnly
	if err := ds.UnmarshalSSZ(&c, valid); err != nil {
		t.Errorf("UnmarshalSSZ rejected the valid buffer: %v", err)
	}
}

// Lists of variable-length elements absorb extra bytes as additional valid
// elements rather than rejecting them as trailing; codegen and reflection must
// agree on this.
func TestCodegenListOfListRoundtrip(t *testing.T) {
	testCodegenPayloadByReflection(t, ListOfList_Payload, nil)
	testCodegenPayloadByReflection(t, Bytes2D_Payload, nil)
}

// A nested list of variable-size elements whose inner list declares a first
// offset of 0 over a non-empty region claims zero items and would silently drop
// the remaining bytes. Both engines must reject the unconsumed trailing data.
func TestCodegenNestedListTrailingRejected(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)
	// Bytes2D = [][]byte: container offset 4, then a 7-byte inner region whose
	// first offset is 0 (zero items) followed by 3 stray bytes.
	in := []byte{0x04, 0, 0, 0, 0, 0, 0, 0, 0x55, 0xff, 0x05}

	var a Bytes2D
	if err := ds.UnmarshalSSZ(&a, in); err == nil {
		t.Error("buffer UnmarshalSSZ accepted malformed nested-list encoding")
	}
	var b Bytes2D
	if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(in), len(in)); err == nil {
		t.Error("stream UnmarshalSSZReader accepted malformed nested-list encoding")
	}
}

// A fixed-size vector of variable-size elements must validate its inner offset
// table the same way a dynamic list does: a first offset that does not point
// past the table leaves bytes unconsumed and must be rejected by both engines.
func TestCodegenVecOfListOffsetRejected(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)
	// VecOfList = [3][]uint16: container offset 4, then a 3-entry inner offset
	// table whose first offset is 0 instead of the required 12.
	in, err := hex.DecodeString("04000000000000000c0000001800000072a4cf1b0000b61e15ac428d16b9ed914edd477c")
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	var a VecOfList
	if err := ds.UnmarshalSSZ(&a, in); err == nil {
		t.Error("buffer UnmarshalSSZ accepted malformed vector inner offset table")
	}
	var b VecOfList
	if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(in), len(in)); err == nil {
		t.Error("stream UnmarshalSSZReader accepted malformed vector inner offset table")
	}
}

// A variable-size container ending in an optional field must also reject
// trailing data in both the buffer and streaming paths.
func TestCodegenRejectsTrailingDataVariable(t *testing.T) {
	ds := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())

	// Round-trip consistency for the present and absent optional cases.
	testCodegenPayloadByReflection(t, OptU32_Payload, nil, dynssz.WithExtendedTypes())
	testCodegenPayloadByReflection(t, OptU32{Pre: 9}, nil, dynssz.WithExtendedTypes())

	valid, err := ds.MarshalSSZ(&OptU32_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	trailing := append(append([]byte{}, valid...), 0xde, 0xad)

	var a OptU32
	if err := ds.UnmarshalSSZ(&a, trailing); err == nil {
		t.Error("UnmarshalSSZ accepted trailing data after a variable container")
	}
	var b OptU32
	if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(trailing), len(trailing)); err == nil {
		t.Error("UnmarshalSSZReader accepted trailing data after a variable container")
	}
	var c OptU32
	if err := ds.UnmarshalSSZ(&c, valid); err != nil {
		t.Errorf("UnmarshalSSZ rejected the valid buffer: %v", err)
	}
}

// A bare top-level fixed-size vector receives the raw outer buffer, so its
// generated decoder must reject trailing bytes itself (the reflection path
// rejects them via its full-consumption check).
func TestCodegenTopLevelVectorTrailingRejected(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	oversized := make([]byte, 40)
	for i := range oversized {
		oversized[i] = byte(i + 1)
	}

	var v SimpleByteVec32
	if err := ds.UnmarshalSSZ(&v, oversized); err == nil {
		t.Error("byte vector accepted trailing data")
	}
	if err := ds.UnmarshalSSZ(&v, oversized[:30]); err == nil {
		t.Error("byte vector accepted a truncated buffer")
	}
	if err := ds.UnmarshalSSZ(&v, oversized[:32]); err != nil {
		t.Errorf("byte vector rejected the valid buffer: %v", err)
	}

	var u SimpleUint64Vec4
	if err := ds.UnmarshalSSZ(&u, oversized); err == nil {
		t.Error("uint64 vector accepted trailing data")
	}
	if err := ds.UnmarshalSSZ(&u, oversized[:30]); err == nil {
		t.Error("uint64 vector accepted a truncated buffer")
	}
	if err := ds.UnmarshalSSZ(&u, oversized[:32]); err != nil {
		t.Errorf("uint64 vector rejected the valid buffer: %v", err)
	}
}

// A fixed-size union variant occupies exactly 1+elemSize bytes of the union
// region; extra bytes in the region are trailing data and must be rejected
// like the reflection and streaming paths do.
func TestCodegenUnionVariantTrailingRejected(t *testing.T) {
	ds := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())

	val := CoverageTypes4_Payload
	valid, err := ds.MarshalSSZ(&val)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// CoverageTypes4 has 5 dynamic fields (offsets at 0,4,8,12,16). Insert a
	// stray byte at the end of U1's region (variant 0 = uint32, fixed-size)
	// and shift the later offsets accordingly.
	off := make([]int, 5)
	for i := range off {
		off[i] = int(binary.LittleEndian.Uint32(valid[i*4 : i*4+4]))
	}
	tampered := make([]byte, 0, len(valid)+1)
	tampered = append(tampered, valid[:off[1]]...)
	tampered = append(tampered, 0xaa)
	tampered = append(tampered, valid[off[1]:]...)
	for i := 1; i < 5; i++ {
		binary.LittleEndian.PutUint32(tampered[i*4:i*4+4], uint32(off[i]+1))
	}

	var a CoverageTypes4
	if err := ds.UnmarshalSSZ(&a, tampered); err == nil {
		t.Error("UnmarshalSSZ accepted trailing data in a fixed-size union variant region")
	}
	var c CoverageTypes4
	if err := ds.UnmarshalSSZ(&c, valid); err != nil {
		t.Errorf("UnmarshalSSZ rejected the valid buffer: %v", err)
	}
}

// A present optional-list value of fixed size occupies exactly the inner
// type's size. Truncated regions previously decoded zero-padded garbage or
// panicked with an out-of-range index; oversized regions silently dropped the
// extra bytes.
func TestCodegenOptionalListRegionSize(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	// OptionalListTypes: 2 dynamic fields -> 8-byte offset table. StaticOpt is
	// *uint32, so a present region must be exactly 4 bytes.
	short := []byte{
		0x08, 0, 0, 0, // offset StaticOpt = 8
		0x0b, 0, 0, 0, // offset DynamicOpt = 11 (region = 3 bytes)
		0x01, 0x02, 0x03,
	}
	var a OptionalListTypes
	if err := ds.UnmarshalSSZ(&a, short); err == nil {
		t.Error("UnmarshalSSZ accepted a truncated optional-list region")
	}

	long := []byte{
		0x08, 0, 0, 0,
		0x0d, 0, 0, 0, // region = 5 bytes
		0x01, 0x02, 0x03, 0x04, 0xaa,
	}
	var b OptionalListTypes
	if err := ds.UnmarshalSSZ(&b, long); err == nil {
		t.Error("UnmarshalSSZ accepted trailing data in an optional-list region")
	}

	valid := []byte{
		0x08, 0, 0, 0,
		0x0c, 0, 0, 0, // region = 4 bytes
		0x01, 0x02, 0x03, 0x04,
	}
	var c OptionalListTypes
	if err := ds.UnmarshalSSZ(&c, valid); err != nil {
		t.Errorf("UnmarshalSSZ rejected the valid buffer: %v", err)
	} else if c.StaticOpt == nil || *c.StaticOpt != 0x04030201 {
		t.Errorf("unexpected decoded value: %v", c.StaticOpt)
	}
}

// TestCodegenOptionalListTypes verifies generated code for ssz-type:"optional-list"
// matches the reflection implementation. Optional-list expresses a pointer as
// a canonical SSZ List[T, 1] and works without extended types.
func TestCodegenOptionalListTypes(t *testing.T) {
	payloads := []struct {
		name    string
		payload OptionalListTypes
	}{
		{"BothSet", OptionalListTypes_Payload1},
		{"BothNil", OptionalListTypes_Payload2},
		{"StaticOnly", OptionalListTypes_Payload3},
	}
	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			testCodegenPayloadByReflection(t, tc.payload, nil)
		})
	}
}

// TestCodegenOptionalListSliceVector is a regression test for two independent
// bugs in ssz-type:"optional-list" over a pointer to a slice made fixed-length
// via ssz-size (i.e. an inner vector, e.g. *[]uint16 ssz-size:"2"):
//
//  1. buildOptionalListDescriptor peeled the leading ssz-size/ssz-max dimension
//     before descending into the element (sizeHints[1:] / maxSizeHints[1:]),
//     dropping the element's size constraint so the inner vector degraded to a
//     variable list. That produced a wrong (12-byte) serialization and a wrong
//     root on BOTH engines — the golden checks below guard it, since a
//     reflection-vs-codegen comparison alone would not (both engines share the
//     descriptor and would agree on the wrong encoding).
//  2. the generated optional-list HTR reused the `vlen` local for its mixin
//     length, which the fixed-vector element's own `vlen := len(...)` shadowed,
//     so a present element mixed in a length of 0 — a codegen-only wrong root
//     caught by the reflection-vs-codegen comparison.
//
// Golden roots and serializations are cross-checked against remerkleable
// (List[Vector[T,N], 1]).
func TestCodegenOptionalListSliceVector(t *testing.T) {
	cases := []struct {
		name    string
		payload OptionalListSliceVector
		root    string
		ser     string
	}{
		{"BothSet", OptionalListSliceVector_Payload1, "7e7694aa13e4558ea4e91c3aaef6319a0409a80ad8ea79df3f6a2fd03d8dee92", "080000000c00000034127856aabbccdd"},
		{"BothNil", OptionalListSliceVector_Payload2, "db56114e00fdd4c1f85c892bf35ac9a89289aaecb1ebd0a96cde606a748b5d71", "0800000008000000"},
		{"U16Only", OptionalListSliceVector_Payload3, "53f263191c776497f3a21a93ec0d767753533479ce3a7e5847496c63c7baa905", "080000000c00000034127856"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Reflection-vs-codegen agreement (marshal, size, HTR, roundtrip,
			// streaming) — catches the codegen-only HTR shadowing bug once the
			// generated methods exist.
			testCodegenPayloadByReflection(t, tc.payload, nil)

			// Absolute golden values — catch a descriptor regression that would
			// make both engines agree on the wrong (variable-list) encoding.
			ds := dynssz.NewDynSsz(nil)
			root, err := ds.HashTreeRoot(tc.payload)
			if err != nil {
				t.Fatalf("HashTreeRoot: %v", err)
			}
			if got := hex.EncodeToString(root[:]); got != tc.root {
				t.Fatalf("optional-list slice-vector root changed: got %s want %s", got, tc.root)
			}
			ser, err := ds.MarshalSSZ(tc.payload)
			if err != nil {
				t.Fatalf("MarshalSSZ: %v", err)
			}
			if got := hex.EncodeToString(ser); got != tc.ser {
				t.Fatalf("optional-list slice-vector serialization changed: got %s want %s", got, tc.ser)
			}
		})
	}
}

// TestCodegenUnionExprVariantSize is a regression test for the generated union
// size code: a union variant whose size is fully determined by a dynssz-size
// expression never reads the type-asserted variant value, which previously left
// `v` declared-and-unused so the generated size method failed to compile. This
// test only exercises the compile fix once the generated methods exist (via
// go generate); the reflection comparison still validates the sizing itself.
func TestCodegenUnionExprVariantSize(t *testing.T) {
	testCodegenPayloadByReflection(t, UnionExprVariantSize_Payload, UnionExprVariantSize_Specs, dynssz.WithExtendedTypes())
}

// TestCodegenUnionExprVariantSizeCrossPreset is a regression test for the
// generated buffer decoder of a union whose fixed-size variant length comes
// from a dynssz-size expression. The decoder baked the variant's byte length to
// the static ssz-size fallback (here 4 uint16 = 8 bytes) instead of the runtime
// resolved size, so any preset whose resolved size differed from the static
// value made the generated UnmarshalSSZ reject valid encodings with an
// "incorrect offset: N bytes trailing data" (resolved > static) or an
// unexpected-EOF (resolved < static). The static-equal case (matching the
// existing UnionExprVariantSize test) accidentally masked it. Both engines must
// round-trip identically for resolved sizes above and below the static one.
func TestCodegenUnionExprVariantSizeCrossPreset(t *testing.T) {
	mk := func(n int) UnionExprVariantSize {
		data := make([]uint16, n)
		for i := range data {
			data[i] = uint16(i + 1)
		}
		return UnionExprVariantSize{
			U: dynssz.CompatibleUnion[struct {
				F0 []uint16 `ssz-size:"4" dynssz-size:"UNION_VEC_SIZE"`
			}]{Variant: 1, Data: data},
		}
	}
	for _, tc := range []struct {
		name string
		size uint64
	}{
		{"resolved_gt_static", 6},
		{"resolved_lt_static", 2},
		{"resolved_eq_static", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testCodegenPayloadByReflection(t, mk(int(tc.size)),
				map[string]any{"UNION_VEC_SIZE": tc.size}, dynssz.WithExtendedTypes())
		})
	}
}

// TestCodegenVecDynElemExprSize is a regression test for the generated stream
// decoder of a vector of dynamic-size elements whose length is a dynssz-size
// expression. The first-offset check compared a uint32 offset against a typed
// int length expression, which failed to compile without a uint32 cast. Only
// meaningful once the generated methods exist (via go generate); the reflection
// comparison still validates the decoding.
func TestCodegenVecDynElemExprSize(t *testing.T) {
	testCodegenPayloadByReflection(t, VecDynElemExprSize_Payload, VecDynElemExprSize_Specs)
}

// TestCodegenViewTypes2 tests nested view dispatch: a container whose child
// has view dispatch methods. This exercises the isView code paths in all
// generators (marshal, unmarshal, encoder, decoder, size, hash).
func TestCodegenViewTypes2(t *testing.T) {
	t.Run("View1", func(t *testing.T) {
		testCodegenPayloadWithView(t, ViewTypes2_Payload, (*ViewTypes2_View1)(nil))
	})
	t.Run("View2", func(t *testing.T) {
		testCodegenPayloadWithView(t, ViewTypes2_Payload, (*ViewTypes2_View2)(nil))
	})
}

// TestCodegenViewTypes3 tests view-only generation: the type only has
// view dispatch methods and no data methods.
func TestCodegenViewTypes3(t *testing.T) {
	testCodegenPayloadWithView(t, ViewTypes3_Payload, (*ViewTypes3_View1)(nil))
}

// TestCodegenViewTypes4 tests cross-command view detection, union views,
// and type wrapper views.
func TestCodegenViewTypes4(t *testing.T) {
	testCodegenPayloadWithView(t, ViewTypes4_Payload, (*ViewTypes4_View1)(nil))
}

// TestCodegenViewList covers a list of elements generated in an earlier batch,
// through the data type and through a view: the elements are delegated
// without their subtree, and the offset table is bounded by the fixed section
// their structure guarantees before it sizes an allocation.
func TestCodegenViewList(t *testing.T) {
	testCodegenPayloadWithView(t, ViewList_Payload, (*ViewList_View)(nil))

	gen := dynssz.NewDynSsz(nil)
	reflection := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	genBytes, err := gen.MarshalSSZ(&ViewList_Payload)
	if err != nil {
		t.Fatalf("MarshalSSZ failed: %v", err)
	}
	reflectionBytes, err := reflection.MarshalSSZ(&ViewList_Payload)
	if err != nil {
		t.Fatalf("reflection MarshalSSZ failed: %v", err)
	}
	if !bytes.Equal(genBytes, reflectionBytes) {
		t.Fatalf("generated code and reflection disagree:\n  gen=%x\n  refl=%x", genBytes, reflectionBytes)
	}
	var decoded ViewList_Base
	if err := gen.UnmarshalSSZ(&decoded, genBytes); err != nil {
		t.Fatalf("UnmarshalSSZ failed: %v", err)
	}
	if roundtrip, _ := gen.MarshalSSZ(&decoded); !bytes.Equal(roundtrip, genBytes) {
		t.Fatalf("roundtrip mismatch:\n  gen=%x\n  roundtrip=%x", genBytes, roundtrip)
	}

	// A container of one offset and Tail, then an offset table declaring three
	// elements in a 12-byte region: no element body fits. The floor is 20
	// bytes for the data type and 16 for the view, so the count is refused
	// before it sizes an allocation.
	buf := []byte{5, 0, 0, 0, 11, 12, 0, 0, 0, 16, 0, 0, 0, 20, 0, 0, 0}
	for _, tt := range []struct {
		name string
		opts []dynssz.CallOption
	}{
		{"data", nil},
		{"view", []dynssz.CallOption{dynssz.WithViewDescriptor((*ViewList_View)(nil))}},
	} {
		err := gen.UnmarshalSSZ(&ViewList_Base{}, buf, tt.opts...)
		if !errors.Is(err, sszutils.ErrOffset) || !strings.Contains(err.Error(), "elements of at least") {
			t.Fatalf("%s: err = %v, want the region refused", tt.name, err)
		}
	}
}

// TestCodegenViewFieldHints covers a view field that states a limit or a
// length of its own for a child with view methods: the field follows its own
// tags, and a field without tags follows the child's, for a generated holder
// and for one the reflection engine walks.
func TestCodegenViewFieldHints(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)
	ref := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())

	wide := ViewHint_List{1, 2, 3, 4, 5, 6}
	short := ViewHint_Vec{7, 8}
	plain := ViewHint_List{9, 10, 11}

	for _, tt := range []struct {
		name    string
		payload any
		empty   func() any
		view    any
	}{
		{"generated", &ViewHint_Base{Wide: wide, Short: short, Plain: plain},
			func() any { return &ViewHint_Base{} }, (*ViewHint_View)(nil)},
		{"walked", &ViewHint_Walked{Wide: wide, Short: short, Plain: plain},
			func() any { return &ViewHint_Walked{} }, (*ViewHint_WalkedView)(nil)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opt := dynssz.WithViewDescriptor(tt.view)

			want, err := ref.MarshalSSZ(tt.payload, opt)
			if err != nil {
				t.Fatalf("reflection MarshalSSZ failed: %v", err)
			}
			// Two offsets, the two-element vector, then six and three list
			// elements.
			if len(want) != 8+16+48+24 {
				t.Fatalf("reflection encoded %d bytes, want %d", len(want), 8+16+48+24)
			}
			wantRoot, err := ref.HashTreeRoot(tt.payload, opt)
			if err != nil {
				t.Fatalf("reflection HashTreeRoot failed: %v", err)
			}

			got, err := ds.MarshalSSZ(tt.payload, opt)
			if err != nil {
				t.Fatalf("MarshalSSZ failed: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("MarshalSSZ mismatch:\n  got=%x\n  want=%x", got, want)
			}
			size, err := ds.SizeSSZ(tt.payload, opt)
			if err != nil || size != len(want) {
				t.Fatalf("SizeSSZ = %d, %v, want %d", size, err, len(want))
			}
			var stream bytes.Buffer
			if err = ds.MarshalSSZWriter(tt.payload, &stream, opt); err != nil {
				t.Fatalf("MarshalSSZWriter failed: %v", err)
			}
			if !bytes.Equal(stream.Bytes(), want) {
				t.Fatalf("MarshalSSZWriter mismatch:\n  got=%x\n  want=%x", stream.Bytes(), want)
			}

			root, err := ds.HashTreeRoot(tt.payload, opt)
			if err != nil || root != wantRoot {
				t.Fatalf("HashTreeRoot = %x, %v, want %x", root, err, wantRoot)
			}
			tree, err := ds.GetTree(tt.payload, opt)
			if err != nil {
				t.Fatalf("GetTree failed: %v", err)
			}
			if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, wantRoot[:]) {
				t.Fatalf("GetTree root = %x, want %x", treeRoot, wantRoot)
			}

			decoded := tt.empty()
			if err = ds.UnmarshalSSZ(decoded, want, opt); err != nil {
				t.Fatalf("UnmarshalSSZ failed: %v", err)
			}
			if !reflect.DeepEqual(decoded, tt.payload) {
				t.Fatalf("UnmarshalSSZ decoded %+v, want %+v", decoded, tt.payload)
			}
			decoded = tt.empty()
			if err = ds.UnmarshalSSZReader(decoded, bytes.NewReader(want), len(want), opt); err != nil {
				t.Fatalf("UnmarshalSSZReader failed: %v", err)
			}
			if !reflect.DeepEqual(decoded, tt.payload) {
				t.Fatalf("UnmarshalSSZReader decoded %+v, want %+v", decoded, tt.payload)
			}
		})
	}

	// Plain follows the child's limit of four on both engines.
	over := &ViewHint_Base{Short: short, Plain: ViewHint_List{1, 2, 3, 4, 5}}
	for name, engine := range map[string]*dynssz.DynSsz{"generated": ds, "reflection": ref} {
		if _, err := engine.MarshalSSZ(over, dynssz.WithViewDescriptor((*ViewHint_View)(nil))); !errors.Is(err, sszutils.ErrListTooBig) {
			t.Errorf("%s: err = %v, want the child's limit enforced on a field without tags", name, err)
		}
	}
}

// TestCodegenOptionalViewFields covers children a view frames as optional-list
// and as optional: the holder frames the pointer and the child's view methods
// encode the element inside it, absent and present, for a generated holder and
// for one the reflection engine walks.
func TestCodegenOptionalViewFields(t *testing.T) {
	child := &ViewOptional_Child{A: 7, B: [20]byte{1, 2, 3}}
	ext := &ViewTypes1_Base{F1: 9, F2: []uint64{10, 11}, C1: &ViewTypes1_C1{F2: []uint64{12}}}

	ds := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
	ref := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes(), dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())

	for _, tt := range []struct {
		name    string
		payload any
		empty   func() any
		view    any
		size    int
	}{
		{"generated/absent", &ViewOptional_Base{X: 1}, func() any { return &ViewOptional_Base{} },
			(*ViewOptional_View)(nil), 22},
		{"generated/present", &ViewOptional_Base{X: 1, List: child, Opt: child, ListExt: ext, OptExt: ext},
			func() any { return &ViewOptional_Base{} }, (*ViewOptional_View)(nil), 170},
		{"walked/absent", &ViewOptional_Walked{X: 1}, func() any { return &ViewOptional_Walked{} },
			(*ViewOptional_WalkedView)(nil), 22},
		{"walked/present", &ViewOptional_Walked{X: 1, List: child, Opt: child, ListExt: ext, OptExt: ext},
			func() any { return &ViewOptional_Walked{} }, (*ViewOptional_WalkedView)(nil), 170},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opt := dynssz.WithViewDescriptor(tt.view)

			want, err := ref.MarshalSSZ(tt.payload, opt)
			if err != nil {
				t.Fatalf("reflection MarshalSSZ failed: %v", err)
			}
			if len(want) != tt.size {
				t.Fatalf("reflection encoded %d bytes, want %d", len(want), tt.size)
			}
			wantRoot, err := ref.HashTreeRoot(tt.payload, opt)
			if err != nil {
				t.Fatalf("reflection HashTreeRoot failed: %v", err)
			}

			got, err := ds.MarshalSSZ(tt.payload, opt)
			if err != nil {
				t.Fatalf("MarshalSSZ failed: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("MarshalSSZ mismatch:\n  got=%x\n  want=%x", got, want)
			}
			size, err := ds.SizeSSZ(tt.payload, opt)
			if err != nil || size != len(want) {
				t.Fatalf("SizeSSZ = %d, %v, want %d", size, err, len(want))
			}
			var stream bytes.Buffer
			if err = ds.MarshalSSZWriter(tt.payload, &stream, opt); err != nil {
				t.Fatalf("MarshalSSZWriter failed: %v", err)
			}
			if !bytes.Equal(stream.Bytes(), want) {
				t.Fatalf("MarshalSSZWriter mismatch:\n  got=%x\n  want=%x", stream.Bytes(), want)
			}

			root, err := ds.HashTreeRoot(tt.payload, opt)
			if err != nil || root != wantRoot {
				t.Fatalf("HashTreeRoot = %x, %v, want %x", root, err, wantRoot)
			}
			tree, err := ds.GetTree(tt.payload, opt)
			if err != nil {
				t.Fatalf("GetTree failed: %v", err)
			}
			if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, wantRoot[:]) {
				t.Fatalf("GetTree root = %x, want %x", treeRoot, wantRoot)
			}

			decoded := tt.empty()
			if err = ds.UnmarshalSSZ(decoded, want, opt); err != nil {
				t.Fatalf("UnmarshalSSZ failed: %v", err)
			}
			if !reflect.DeepEqual(decoded, tt.payload) {
				t.Fatalf("UnmarshalSSZ decoded %+v, want %+v", decoded, tt.payload)
			}
			decoded = tt.empty()
			if err = ds.UnmarshalSSZReader(decoded, bytes.NewReader(want), len(want), opt); err != nil {
				t.Fatalf("UnmarshalSSZReader failed: %v", err)
			}
			if !reflect.DeepEqual(decoded, tt.payload) {
				t.Fatalf("UnmarshalSSZReader decoded %+v, want %+v", decoded, tt.payload)
			}
		})
	}
}

// TestCodegenSpecSizedList covers a list of elements generated in an earlier
// batch whose fixed section a spec value decides: the list is bounded by what
// every preset guarantees, so a preset that shrinks the element below its
// static fallback still decodes.
func TestCodegenSpecSizedList(t *testing.T) {
	for _, size := range []uint64{8, 4, 2} {
		t.Run(fmt.Sprintf("VECSPEC_LEN=%d", size), func(t *testing.T) {
			specs := map[string]any{"VECSPEC_LEN": size}
			testCodegenPayloadByReflection(t, SpecSizedList_Payload, specs)

			ds := dynssz.NewDynSsz(specs)
			encoded, err := ds.MarshalSSZ(&SpecSizedList_Payload)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var decoded SpecSizedList
			if err := ds.UnmarshalSSZ(&decoded, encoded); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if roundtrip, _ := ds.MarshalSSZ(&decoded); !bytes.Equal(roundtrip, encoded) {
				t.Fatalf("roundtrip mismatch:\n  encoded=%x\n  roundtrip=%x", encoded, roundtrip)
			}
		})
	}

	// Two elements of 20 bytes each, the fixed section under VECSPEC_LEN=2:
	// the container's offset, the list's two-entry table, then each element's
	// two-word vector and its empty list's offset. Under VECSPEC_LEN=8 the
	// declared floor resolves to 68 bytes and the table is refused before any
	// element decodes.
	elem := append(make([]byte, 16), 20, 0, 0, 0)
	buf := append([]byte{4, 0, 0, 0, 8, 0, 0, 0, 28, 0, 0, 0}, append(elem, elem...)...)
	var decoded SpecSizedList
	if err := dynssz.NewDynSsz(map[string]any{"VECSPEC_LEN": 2}).UnmarshalSSZ(&decoded, buf); err != nil || len(decoded.Items) != 2 {
		t.Fatalf("VECSPEC_LEN=2: err = %v, items = %d, want the two elements decoded", err, len(decoded.Items))
	}
	err := dynssz.NewDynSsz(map[string]any{"VECSPEC_LEN": 8}).UnmarshalSSZ(&SpecSizedList{}, buf)
	if !errors.Is(err, sszutils.ErrOffset) || !strings.Contains(err.Error(), "elements of at least 68 bytes") {
		t.Fatalf("VECSPEC_LEN=8: err = %v, want the region refused by the declared floor", err)
	}
}

// TestCodegenSpecPairList covers a list of elements with three spec-decided
// widths generated in an earlier batch: the list resolves each on its own
// with its own fallback, as the element's code does, so a spec that defines
// only some of them, or a bit count the byte count rounds up, decodes the
// element's own bytes.
func TestCodegenSpecPairList(t *testing.T) {
	for _, tt := range []struct {
		name  string
		specs map[string]any
	}{
		{"defaults", nil},
		{"only A", map[string]any{"SPEC_A": uint64(8)}},
		{"only B", map[string]any{"SPEC_B": uint64(2)}},
		{"A and B", map[string]any{"SPEC_A": uint64(8), "SPEC_B": uint64(2)}},
		{"bits 4", map[string]any{"SPEC_BITS": uint64(4)}},
		{"bits 12", map[string]any{"SPEC_BITS": uint64(12)}},
		{"bits 16", map[string]any{"SPEC_BITS": uint64(16)}},
		{"bits 17", map[string]any{"SPEC_BITS": uint64(17)}},
		{"bits 64", map[string]any{"SPEC_BITS": uint64(64)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sizeA, sizeBits := 32, 20
			if v, ok := tt.specs["SPEC_A"].(uint64); ok {
				sizeA = int(v)
			}
			if v, ok := tt.specs["SPEC_BITS"].(uint64); ok {
				sizeBits = int(v)
			}
			elem := func(fill byte, list ...uint64) *SpecPairElem {
				e := &SpecPairElem{A: make([]byte, sizeA), Bits: make([]byte, (sizeBits+7)/8), L: list}
				for i := range e.A {
					e.A[i] = fill
				}
				return e
			}
			payload := SpecPairList{Items: []*SpecPairElem{elem(1, 2, 3), elem(4), {A: make([]byte, sizeA), Bits: make([]byte, (sizeBits+7)/8)}}}
			testCodegenPayloadByReflection(t, payload, tt.specs)

			ds := dynssz.NewDynSsz(tt.specs)
			encoded, err := ds.MarshalSSZ(&payload)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var decoded SpecPairList
			if err := ds.UnmarshalSSZ(&decoded, encoded); err != nil {
				t.Fatalf("unmarshal of the element's own bytes: %v", err)
			}
			if roundtrip, _ := ds.MarshalSSZ(&decoded); !bytes.Equal(roundtrip, encoded) {
				t.Fatalf("roundtrip mismatch:\n  encoded=%x\n  roundtrip=%x", encoded, roundtrip)
			}
		})
	}
}

// reflectionSpecPairList has no generated code, so the reflection engine
// decodes it and describes its elements, generated in the main batch, without
// their subtree.
type reflectionSpecPairList struct {
	Items []*SpecPairElem `ssz-max:"4"`
}

// TestSpecPairListEngineFloors: both engines bound a list of delegated
// elements by the same declared floor, resolved against the same specs, and
// refuse the same offset table with the same error.
func TestSpecPairListEngineFloors(t *testing.T) {
	if _, generated := any(&SpecPairList{}).(sszutils.DynamicSizer); !generated {
		t.Skip("no generated code present")
	}
	specs := map[string]any{"SPEC_A": uint64(8), "SPEC_B": uint64(2)}
	// Two elements declared in a 40-byte region; each holds at least
	// 8 + 16 + 3 + 4 = 31 bytes under these specs.
	buf := append([]byte{4, 0, 0, 0, 8, 0, 0, 0, 28, 0, 0, 0}, make([]byte, 40)...)
	ds := dynssz.NewDynSsz(specs)
	generatedErr := ds.UnmarshalSSZ(&SpecPairList{}, buf)
	reflectionErr := ds.UnmarshalSSZ(&reflectionSpecPairList{}, buf)
	for name, err := range map[string]error{"generated": generatedErr, "reflection": reflectionErr} {
		if !errors.Is(err, sszutils.ErrOffset) || !strings.Contains(err.Error(), "elements of at least 31 bytes") {
			t.Errorf("%s: err = %v, want the region refused by the 31-byte floor", name, err)
		}
	}
	payload := reflectionSpecPairList{Items: []*SpecPairElem{{A: make([]byte, 8), Bits: make([]byte, 3)}, {A: make([]byte, 8), Bits: make([]byte, 3), L: []uint64{1}}}}
	encoded, err := ds.MarshalSSZ(&payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded reflectionSpecPairList
	if err := ds.UnmarshalSSZ(&decoded, encoded); err != nil || len(decoded.Items) != 2 {
		t.Fatalf("reflection decode of the elements' own bytes: err = %v, items = %d", err, len(decoded.Items))
	}
}

// TestSpecPairVecReflectionFloor: a reflection-decoded list of SpecPairVec is
// bounded by its declaration, 44 bytes under the default specs and 20 under
// VECSPEC_LEN=2, and decodes the elements' own bytes.
func TestSpecPairVecReflectionFloor(t *testing.T) {
	if _, generated := any(&SpecPairVec{}).(sszutils.DynamicSizer); !generated {
		t.Skip("no generated code present")
	}
	type list struct {
		Items []*SpecPairVec `ssz-max:"4"`
	}
	ds := dynssz.NewDynSsz(nil)
	// One element declared in a 40-byte region.
	buf := append([]byte{4, 0, 0, 0, 4, 0, 0, 0}, make([]byte, 36)...)
	if err := ds.UnmarshalSSZ(&list{}, buf); !errors.Is(err, sszutils.ErrOffset) || !strings.Contains(err.Error(), "elements of at least 44 bytes") {
		t.Fatalf("err = %v, want the region refused by the 44-byte floor", err)
	}
	if err := dynssz.NewDynSsz(map[string]any{"VECSPEC_LEN": uint64(2)}).UnmarshalSSZ(&list{}, buf); err == nil || strings.Contains(err.Error(), "elements of at least") {
		t.Fatalf("VECSPEC_LEN=2: err = %v, want the 20-byte floor to admit the table", err)
	}
	elem := func() *SpecPairElem { return &SpecPairElem{A: make([]byte, 32), Bits: make([]byte, 3)} }
	payload := list{Items: []*SpecPairVec{{Pair: [2]*SpecPairElem{elem(), elem()}, L: []uint64{1}}}}
	encoded, err := ds.MarshalSSZ(&payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded list
	if err := ds.UnmarshalSSZ(&decoded, encoded); err != nil || len(decoded.Items) != 1 {
		t.Fatalf("decode of the elements' own bytes: err = %v, items = %d", err, len(decoded.Items))
	}
}

// TestSpecOnlyListFloors: a list of children whose vector has no static
// fallback encodes and decodes empty without the spec value, through
// generated code and through a reflection-decoded container, since an
// unresolvable floor is no floor; with VLEN defined both engines refuse the
// same table by the resolved 20-byte floor and decode the children's own
// bytes.
func TestSpecOnlyListFloors(t *testing.T) {
	if _, generated := any(&SpecOnlyList{}).(sszutils.DynamicSizer); !generated {
		t.Skip("no generated code present")
	}
	type reflectionList struct {
		Items []*SpecOnlyElem `ssz-max:"4"`
	}
	empty := []byte{4, 0, 0, 0}
	for name, target := range map[string]any{"generated": &SpecOnlyList{}, "reflection": &reflectionList{}} {
		ds := dynssz.NewDynSsz(nil)
		encoded, err := ds.MarshalSSZ(target)
		if err != nil || !bytes.Equal(encoded, empty) {
			t.Fatalf("%s: empty list without VLEN: %x, err = %v", name, encoded, err)
		}
		if err := ds.UnmarshalSSZ(target, empty); err != nil {
			t.Fatalf("%s: decode of the empty list without VLEN: %v", name, err)
		}
	}

	specs := map[string]any{"VLEN": uint64(16)}
	ds := dynssz.NewDynSsz(specs)
	// Two elements declared in a 24-byte region; each holds at least 20.
	buf := append([]byte{4, 0, 0, 0, 8, 0, 0, 0, 20, 0, 0, 0}, make([]byte, 24)...)
	for name, target := range map[string]any{"generated": &SpecOnlyList{}, "reflection": &reflectionList{}} {
		err := ds.UnmarshalSSZ(target, buf)
		if !errors.Is(err, sszutils.ErrOffset) || !strings.Contains(err.Error(), "elements of at least 20 bytes") {
			t.Fatalf("%s: err = %v, want the region refused by the 20-byte floor", name, err)
		}
	}
	payload := SpecOnlyList{Items: []*SpecOnlyElem{{V: make([]byte, 16), L: []uint64{1}}, {V: make([]byte, 16)}}}
	testCodegenPayloadByReflection(t, payload, specs)
	encoded, err := ds.MarshalSSZ(&payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded reflectionList
	if err := ds.UnmarshalSSZ(&decoded, encoded); err != nil || len(decoded.Items) != 2 {
		t.Fatalf("reflection decode of the elements' own bytes: err = %v, items = %d", err, len(decoded.Items))
	}
}

// TestOneByteListFloors: a list of bit lists or of unions is bounded by one
// byte per element on both engines, and both refuse the same offset table.
func TestOneByteListFloors(t *testing.T) {
	if _, generated := any(&OneByteLists{}).(sszutils.DynamicSizer); !generated {
		t.Skip("no generated code present")
	}
	type reflectionLists struct {
		Bits   [][]byte `ssz-type:"list,bitlist" ssz-max:"4,64"`
		Unions []dynssz.CompatibleUnion[struct {
			A uint32
			B uint64
		}] `ssz-max:"4"`
	}
	ds := dynssz.NewDynSsz(nil)
	// Bits: three elements declared in a 14-byte region, two bytes past the
	// table. Unions: an empty list.
	buf := append([]byte{8, 0, 0, 0, 22, 0, 0, 0, 12, 0, 0, 0, 13, 0, 0, 0, 14, 0, 0, 0}, 1, 1)
	for name, target := range map[string]any{"generated": &OneByteLists{}, "reflection": &reflectionLists{}} {
		err := ds.UnmarshalSSZ(target, buf)
		if !errors.Is(err, sszutils.ErrOffset) || !strings.Contains(err.Error(), "elements of at least 1 bytes") {
			t.Fatalf("%s: err = %v, want the region refused by the one-byte floor", name, err)
		}
	}
	payload := OneByteLists{Bits: [][]byte{{1}, {0x0f, 1}}}
	payload.Unions = append(payload.Unions, dynssz.CompatibleUnion[struct {
		A uint32
		B uint64
	}]{Variant: 1, Data: uint32(7)})
	testCodegenPayloadByReflection(t, payload, nil)
}

// testCodegenPayloadWithView tests a payload serialized through a view.
// It marshals via the view, unmarshals, and verifies roundtrip hash consistency.
func testCodegenPayloadWithView(t *testing.T, payload, view any) {
	t.Helper()
	ds := dynssz.NewDynSsz(nil)
	opts := []dynssz.CallOption{dynssz.WithViewDescriptor(view)}

	// Hash
	hashRoot, err := ds.HashTreeRoot(payload, opts...)
	if err != nil {
		t.Fatalf("HashTreeRoot failed: %v", err)
	}

	// Marshal
	sszBytes, err := ds.MarshalSSZ(payload, opts...)
	if err != nil {
		t.Fatalf("MarshalSSZ failed: %v", err)
	}
	// The reflection engine, delegating to no generated code, frames the
	// value the same way: both engines agree on the wire for every view.
	reflectionBytes, err := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()).MarshalSSZ(payload, opts...)
	if err != nil {
		t.Fatalf("reflection MarshalSSZ failed: %v", err)
	}
	if !bytes.Equal(reflectionBytes, sszBytes) {
		t.Fatalf("generated code and reflection disagree:\n  gen=%x\n  refl=%x", sszBytes, reflectionBytes)
	}

	// Unmarshal roundtrip
	obj := &struct{ Data any }{}
	reflect.ValueOf(obj).Elem().Field(0).Set(reflect.New(reflect.TypeOf(payload)))
	err = ds.UnmarshalSSZ(obj.Data, sszBytes, opts...)
	if err != nil {
		t.Fatalf("UnmarshalSSZ failed: %v", err)
	}

	// Verify roundtrip hash
	roundtripHash, err := ds.HashTreeRoot(obj.Data, opts...)
	if err != nil {
		t.Fatalf("roundtrip HashTreeRoot failed: %v", err)
	}
	if roundtripHash != hashRoot {
		t.Fatalf("roundtrip hash mismatch: expected=%x got=%x", hashRoot, roundtripHash)
	}

	// Streaming marshal
	var streamBuf bytes.Buffer
	err = ds.MarshalSSZWriter(payload, &streamBuf, opts...)
	if err != nil {
		t.Fatalf("MarshalSSZWriter failed: %v", err)
	}
	if !bytes.Equal(streamBuf.Bytes(), sszBytes) {
		t.Fatalf("streaming marshal mismatch:\n  buf=%x\n  stream=%x", sszBytes, streamBuf.Bytes())
	}

	// Streaming unmarshal
	reflect.ValueOf(obj).Elem().Field(0).Set(reflect.New(reflect.TypeOf(payload)))
	err = ds.UnmarshalSSZReader(obj.Data, bytes.NewReader(sszBytes), len(sszBytes), opts...)
	if err != nil {
		t.Fatalf("UnmarshalSSZReader failed: %v", err)
	}
	streamHash, err := ds.HashTreeRoot(obj.Data, opts...)
	if err != nil {
		t.Fatalf("stream roundtrip HashTreeRoot failed: %v", err)
	}
	if streamHash != hashRoot {
		t.Fatalf("stream roundtrip hash mismatch: expected=%x got=%x", hashRoot, streamHash)
	}
}

// testCodegenPayloadByReflection compares generated code output against
// reflection-based implementation. No pre-computed hash needed.
func testCodegenPayloadByReflection(t *testing.T, payload any, specs map[string]any, opts ...dynssz.DynSszOption) {
	t.Helper()

	// WithNoDelegation forces refDs through the reflection engine even for types
	// that implement the generated Dynamic* methods. Without it a fully-delegating
	// type would run its own generated code on both sides, turning this into a
	// codegen-vs-codegen comparison instead of reflection-vs-codegen.
	refOpts := append([]dynssz.DynSszOption{
		dynssz.WithNoFastSsz(),
		dynssz.WithNoFastHash(),
		dynssz.WithNoDelegation(),
	}, opts...)
	refDs := dynssz.NewDynSsz(specs, refOpts...)
	genDs := dynssz.NewDynSsz(specs, opts...)

	// Compare hash tree root
	refHash, err := refDs.HashTreeRoot(payload)
	if err != nil {
		t.Fatalf("reflection HashTreeRoot failed: %v", err)
	}
	genHash, err := genDs.HashTreeRoot(payload)
	if err != nil {
		t.Fatalf("generated HashTreeRoot failed: %v", err)
	}
	if refHash != genHash {
		t.Fatalf("HashTreeRoot mismatch: ref=%x gen=%x", refHash, genHash)
	}

	// Under another hash the engines agree as well. A child that is hashed
	// by its argument-less HashTreeRoot() has no root there; the reference
	// calls no such method.
	second := dynssz.WithHashAlgorithm(SecondHash)
	genSecond, err := genDs.HashTreeRoot(payload, second)
	if !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
		if err != nil {
			t.Fatalf("generated HashTreeRoot under the second hash failed: %v", err)
		}
		refSecond, refErr := refDs.HashTreeRoot(payload, second)
		if refErr != nil {
			t.Fatalf("reflection HashTreeRoot under the second hash failed: %v", refErr)
		}
		if refSecond != genSecond {
			t.Fatalf("second hash HashTreeRoot mismatch: ref=%x gen=%x", refSecond, genSecond)
		}
	}

	// Compare size
	refSize, err := refDs.SizeSSZ(payload)
	if err != nil {
		t.Fatalf("reflection SizeSSZ failed: %v", err)
	}
	genSize, err := genDs.SizeSSZ(payload)
	if err != nil {
		t.Fatalf("generated SizeSSZ failed: %v", err)
	}
	if refSize != genSize {
		t.Fatalf("SizeSSZ mismatch: ref=%d gen=%d", refSize, genSize)
	}

	// Compare marshal
	refBytes, err := refDs.MarshalSSZ(payload)
	if err != nil {
		t.Fatalf("reflection MarshalSSZ failed: %v", err)
	}
	genBytes, err := genDs.MarshalSSZ(payload)
	if err != nil {
		t.Fatalf("generated MarshalSSZ failed: %v", err)
	}
	if !bytes.Equal(refBytes, genBytes) {
		t.Fatalf("MarshalSSZ mismatch:\n  ref=%x\n  gen=%x", refBytes, genBytes)
	}

	// Unmarshal roundtrip
	unmarshaled := reflect.New(reflect.TypeOf(payload)).Interface()
	err = genDs.UnmarshalSSZ(unmarshaled, genBytes)
	if err != nil {
		t.Fatalf("generated UnmarshalSSZ failed: %v", err)
	}
	roundtripHash, err := genDs.HashTreeRoot(unmarshaled)
	if err != nil {
		t.Fatalf("roundtrip HashTreeRoot failed: %v", err)
	}
	if roundtripHash != genHash {
		t.Fatalf("roundtrip hash mismatch: expected=%x got=%x", genHash, roundtripHash)
	}

	// Streaming marshal
	var streamBuf bytes.Buffer
	err = genDs.MarshalSSZWriter(payload, &streamBuf)
	if err != nil {
		t.Fatalf("MarshalSSZWriter failed: %v", err)
	}
	if !bytes.Equal(streamBuf.Bytes(), genBytes) {
		t.Fatalf("streaming marshal mismatch:\n  ref=%x\n  gen=%x", streamBuf.Bytes(), genBytes)
	}

	// Streaming unmarshal
	streamUnmarshaled := reflect.New(reflect.TypeOf(payload)).Interface()
	err = genDs.UnmarshalSSZReader(streamUnmarshaled, bytes.NewReader(genBytes), len(genBytes))
	if err != nil {
		t.Fatalf("UnmarshalSSZReader failed: %v", err)
	}
	streamHash, err := genDs.HashTreeRoot(streamUnmarshaled)
	if err != nil {
		t.Fatalf("stream roundtrip HashTreeRoot failed: %v", err)
	}
	if streamHash != genHash {
		t.Fatalf("stream roundtrip hash mismatch: expected=%x got=%x", genHash, streamHash)
	}
}

func testCodegenPayload(t *testing.T, payload *TestPayload) {
	t.Helper()

	// The generated methods for an extended-types payload are emitted by the
	// extended batch, so they hash it whatever this DynSsz says. Reflection --
	// which is what runs before the generated code exists -- needs to be told.
	dsOpts := []dynssz.DynSszOption{}
	if payload.Extended {
		dsOpts = append(dsOpts, dynssz.WithExtendedTypes())
	}
	ds := dynssz.NewDynSsz(payload.Specs, dsOpts...)

	opts := []dynssz.CallOption{}
	if payload.View != nil {
		opts = append(opts, dynssz.WithViewDescriptor(payload.View))
	}

	hashRoot, err := ds.HashTreeRoot(payload.Payload, opts...)
	if err != nil {
		t.Fatalf("Failed to hash tree root: %v", err)
	}
	hashRootHex := hex.EncodeToString(hashRoot[:])
	if hashRootHex != payload.Hash {
		t.Fatalf("Hash root mismatch 1: expected %s, got %s", payload.Hash, hashRootHex)
	}

	sszBytes, err := ds.MarshalSSZ(payload.Payload, opts...)
	if err != nil {
		t.Fatalf("Failed to marshal payload: %v", err)
	}

	obj := &struct {
		Data any
	}{}
	reflect.ValueOf(obj).Elem().Field(0).Set(reflect.New(reflect.TypeOf(payload.Payload)))

	err = ds.UnmarshalSSZ(obj.Data, sszBytes, opts...)
	if err != nil {
		t.Fatalf("Failed to unmarshal payload: %v", err)
	}

	hashRoot, err = ds.HashTreeRoot(obj.Data, opts...)
	if err != nil {
		t.Fatalf("Failed to hash tree root: %v", err)
	}
	hashRootHex = hex.EncodeToString(hashRoot[:])
	if hashRootHex != payload.Hash {
		t.Fatalf("Hash root mismatch 2: expected %s, got %s", payload.Hash, hashRootHex)
	}

	memBuf := make([]byte, 0, len(sszBytes))
	memWriter := bytes.NewBuffer(memBuf)
	err = ds.MarshalSSZWriter(payload.Payload, memWriter, opts...)
	if err != nil {
		t.Fatalf("Failed to marshal payload: %v", err)
	}
	memBuf = memWriter.Bytes()
	if !bytes.Equal(memBuf, sszBytes) {
		t.Fatalf("MarshalSSZWriter mismatch: expected %x, got %x", sszBytes, memBuf)
	}

	reflect.ValueOf(obj).Elem().Field(0).Set(reflect.New(reflect.TypeOf(payload.Payload)))

	err = ds.UnmarshalSSZReader(obj.Data, bytes.NewReader(sszBytes), len(sszBytes), opts...)
	if err != nil {
		t.Fatalf("Failed to unmarshal payload: %v", err)
	}

	hashRoot, err = ds.HashTreeRoot(obj.Data, opts...)
	if err != nil {
		t.Fatalf("Failed to hash tree root: %v", err)
	}
	hashRootHex = hex.EncodeToString(hashRoot[:])
	if hashRootHex != payload.Hash {
		t.Fatalf("Hash root mismatch 2: expected %s, got %s", payload.Hash, hashRootHex)
	}
}

// An annotated FIXED-size type used as a container field must be embedded
// inline (static, no offset), matching the reflection layout.
func TestCodegenAnnotatedFixedContainer(t *testing.T) {
	testCodegenPayloadByReflection(t, AnnotatedFixedContainer_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&AnnotatedFixedContainer_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// 4-byte uint32 + 8-byte inline vector, no offset table
	if len(enc) != 12 {
		t.Errorf("expected 12-byte inline encoding, got %d bytes: %x", len(enc), enc)
	}
}

// SizeSSZ must match the marshaled length for a multi-dim vector with spec
// expressions even when the value is fully empty (missing rows are padded).
func TestCodegenMultiDimSpecVec(t *testing.T) {
	for _, specs := range []map[string]any{nil, {"SPEC_OUTER": uint64(2), "SPEC_INNER": uint64(4)}} {
		testCodegenPayloadByReflection(t, MultiDimSpecVec{M: [][]byte{}}, specs)
		testCodegenPayloadByReflection(t, MultiDimSpecVec{M: [][]byte{{1, 2, 3, 4}}}, specs)
		testCodegenPayloadByReflection(t, MultiDimSpecVec{M: [][]byte{{1, 2, 3, 4}, {5, 6, 7, 8}}}, specs)
	}
}

// A fixed-size vector of variable-size elements whose length is a dynssz
// expression must generate compiling streaming decoder code (the first-offset
// check compares a uint32 offset against limit*4, where limit is int(expr)).
// The package building at all is the compile regression guard; the differential
// confirms the value round-trips identically in both engines.
// A Go array longer than its declared vector length, with variable-size
// elements, serializes only the declared length in both engines.
func TestCodegenOversizedArrayDynVec(t *testing.T) {
	testCodegenPayloadByReflection(t, OversizedArrayDynVec_Payload, nil)
}

// A child with a sizer but no marshaler or encoder is inlined for marshaling,
// but its sizer is consulted for sizing, and the size equals the encoding.
func TestCodegenSizerOnlyChild(t *testing.T) {
	testCodegenPayloadByReflection(t, SizerOnlyHolder_Payload, nil)

	type sizer interface {
		SizeSSZ() int
	}
	v := SizerOnlyHolder_Payload
	sized, generated := any(&v).(sizer)
	if !generated {
		t.Skip("no generated code present")
	}
	data, err := dynssz.NewDynSsz(nil).MarshalSSZ(&v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if size := sized.SizeSSZ(); size != len(data) {
		t.Fatalf("generated SizeSSZ = %d, encoding is %d bytes", size, len(data))
	}
	if v.S.Calls == 0 {
		t.Error("generated sizer did not consult the child's SizeSSZDyn")
	}
}

// A list or vector of a named basic type with its own SSZ methods must encode,
// decode and hash like its plain twin.
func TestCodegenPackedBasicElementsHashLikePlain(t *testing.T) {
	testCodegenPayloadByReflection(t, BasicMethodsHolder_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	holder := BasicMethodsHolder_Payload
	plain := BasicMethodsPlain_Payload

	holderBytes, err := ds.MarshalSSZ(&holder)
	if err != nil {
		t.Fatalf("marshal holder: %v", err)
	}
	plainBytes, err := ds.MarshalSSZ(&plain)
	if err != nil {
		t.Fatalf("marshal plain twin: %v", err)
	}
	if !bytes.Equal(holderBytes, plainBytes) {
		t.Fatalf("holder bytes %x != plain twin bytes %x", holderBytes, plainBytes)
	}

	holderRoot, err := ds.HashTreeRoot(&holder)
	if err != nil {
		t.Fatalf("hash holder: %v", err)
	}
	plainRoot, err := ds.HashTreeRoot(&plain)
	if err != nil {
		t.Fatalf("hash plain twin: %v", err)
	}
	if holderRoot != plainRoot {
		t.Fatalf("holder root %x != plain twin root %x", holderRoot, plainRoot)
	}

	tree, err := ds.GetTree(&holder)
	if err != nil {
		t.Fatalf("tree holder: %v", err)
	}
	if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, holderRoot[:]) {
		t.Fatalf("tree root %x != root %x", treeRoot, holderRoot)
	}

	var decoded BasicMethodsHolder
	if err = ds.UnmarshalSSZ(&decoded, holderBytes); err != nil {
		t.Fatalf("unmarshal holder: %v", err)
	}
	if !reflect.DeepEqual(decoded, holder) {
		t.Fatalf("decoded %+v != payload %+v", decoded, holder)
	}
}

// An optional-list of a zero-size element could never decode presence: the
// generated decoders refuse it at run time, where the element's sizer is
// first known, and reflection refuses the type.
func TestCodegenZeroSizeOptionalListElementRejected(t *testing.T) {
	unmarshaler, ok := any(&ZeroSizeShellOptional{}).(sszutils.DynamicUnmarshaler)
	if !ok {
		t.Skip("no generated code present")
	}
	decoder, ok := any(&ZeroSizeShellOptional{}).(sszutils.DynamicDecoder)
	if !ok {
		t.Fatal("holder has no generated decoder")
	}

	ds := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
	for _, data := range [][]byte{{4, 0, 0, 0}, {4, 0, 0, 0, 0, 0}} {
		if err := unmarshaler.UnmarshalSSZDyn(ds, data); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("buffer decode of %x: err = %v, want ErrInvalidConstraint", data, err)
		}
		if err := decoder.UnmarshalSSZDecoder(ds, sszutils.NewBufferDecoder(data)); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("stream decode of %x: err = %v, want ErrInvalidConstraint", data, err)
		}
		if err := ds.UnmarshalSSZReader(&ZeroSizeShellOptional{}, bytes.NewReader(data), -1); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("open-region decode of %x: err = %v, want ErrInvalidConstraint", data, err)
		}
	}

	refl := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes(), dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	if err := refl.UnmarshalSSZ(&ZeroSizeShellOptional{}, []byte{4, 0, 0, 0}); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("reflection err = %v, want ErrInvalidConstraint", err)
	}
}

// A static method of a custom type baked the size and limit its tag declares
// in. Both engines call it while the spec leaves those values alone and
// refuse it where the spec resolves one of them differently.
func TestCodegenCustomStaticMethodsUnderDifferingSpec(t *testing.T) {
	payload := MixedStaticCustomHolder_Payload
	if _, generated := any(&payload).(sszutils.DynamicMarshaler); !generated {
		t.Skip("generated code not present")
	}

	testCodegenPayloadByReflection(t, payload, nil)
	testCodegenPayloadByReflection(t, payload, map[string]any{"MIXED_CUSTOM_WIDTH": uint64(4), "MIXED_CUSTOM_LIMIT": uint64(8)})

	encoded, err := dynssz.NewDynSsz(nil).MarshalSSZ(&payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	for _, specs := range []map[string]any{{"MIXED_CUSTOM_WIDTH": uint64(8)}, {"MIXED_CUSTOM_LIMIT": uint64(16)}} {
		genDs := dynssz.NewDynSsz(specs)
		refDs := dynssz.NewDynSsz(specs, dynssz.WithNoDelegation())

		// The generated methods are called directly: an entry point sizes the
		// value first, and a size has no error to carry the reason.
		marshaler, _ := any(&payload).(sszutils.DynamicMarshaler)
		if _, err := marshaler.MarshalSSZDyn(genDs, nil); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("%v: generated marshal: err = %v, want the static marshaler refused", specs, err)
		}
		encoder, _ := any(&payload).(sszutils.DynamicEncoder)
		if err := encoder.MarshalSSZEncoder(genDs, sszutils.NewBufferEncoder(nil)); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("%v: generated encoder: err = %v, want the static marshaler refused", specs, err)
		}
		var decoded MixedStaticCustomHolder
		unmarshaler, _ := any(&decoded).(sszutils.DynamicUnmarshaler)
		if err := unmarshaler.UnmarshalSSZDyn(genDs, encoded); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("%v: generated unmarshal: err = %v, want the static unmarshaler refused", specs, err)
		}
		decoder, _ := any(&decoded).(sszutils.DynamicDecoder)
		if err := decoder.UnmarshalSSZDecoder(genDs, sszutils.NewBufferDecoder(encoded)); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("%v: generated decoder: err = %v, want the static unmarshaler refused", specs, err)
		}
		if _, err := genDs.HashTreeRoot(&payload); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("%v: generated hash tree root: err = %v, want the static hasher refused", specs, err)
		}

		if _, err := refDs.MarshalSSZ(&payload); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("%v: reflection marshal: err = %v, want the static marshaler refused", specs, err)
		}
		if err := refDs.UnmarshalSSZ(&decoded, encoded); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("%v: reflection unmarshal: err = %v, want the static unmarshaler refused", specs, err)
		}
		if _, err := refDs.HashTreeRoot(&payload); !errors.Is(err, sszutils.ErrMissingInterface) {
			t.Errorf("%v: reflection hash tree root: err = %v, want the static hasher refused", specs, err)
		}
	}

	// The static sizer is refused with the other static methods; a size has
	// no error to carry, so the generated sizer reports no size.
	specs := map[string]any{"MIXED_CUSTOM_LIMIT": uint64(16)}
	sizer, _ := any(&payload).(sszutils.DynamicSizer)
	if size := sizer.SizeSSZDyn(dynssz.NewDynSsz(specs)); size >= 0 {
		t.Errorf("generated size under a differing limit = %d, want none", size)
	}
	if _, err := dynssz.NewDynSsz(specs, dynssz.WithNoDelegation()).SizeSSZ(&payload); !errors.Is(err, sszutils.ErrMissingInterface) {
		t.Errorf("reflection size under a differing limit: err = %v, want the static sizer refused", err)
	}
}

// A custom type whose hash method appends only its packed bytes is padded to
// a leaf as a field and packed inside lists and vectors, so the holder hashes
// like its uint16 twin in both engines; a root-level value is padded too.
func TestCodegenPackedCustomElements(t *testing.T) {
	testCodegenPayloadByReflection(t, PackedCustomHolder_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	holder := PackedCustomHolder_Payload
	plain := PackedCustomPlain_Payload

	holderBytes, err := ds.MarshalSSZ(&holder)
	if err != nil {
		t.Fatalf("marshal holder: %v", err)
	}
	plainBytes, err := ds.MarshalSSZ(&plain)
	if err != nil {
		t.Fatalf("marshal plain twin: %v", err)
	}
	if !bytes.Equal(holderBytes, plainBytes) {
		t.Fatalf("holder bytes %x != plain twin bytes %x", holderBytes, plainBytes)
	}

	holderRoot, err := ds.HashTreeRoot(&holder)
	if err != nil {
		t.Fatalf("hash holder: %v", err)
	}
	plainRoot, err := ds.HashTreeRoot(&plain)
	if err != nil {
		t.Fatalf("hash plain twin: %v", err)
	}
	if holderRoot != plainRoot {
		t.Fatalf("holder root %x != plain twin root %x", holderRoot, plainRoot)
	}

	tree, err := ds.GetTree(&holder)
	if err != nil {
		t.Fatalf("tree holder: %v", err)
	}
	if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, holderRoot[:]) {
		t.Fatalf("tree root %x != root %x", treeRoot, holderRoot)
	}

	var decoded PackedCustomHolder
	if err = ds.UnmarshalSSZ(&decoded, holderBytes); err != nil {
		t.Fatalf("unmarshal holder: %v", err)
	}
	if !reflect.DeepEqual(decoded, holder) {
		t.Fatalf("decoded %+v != payload %+v", decoded, holder)
	}

	single := PackedCustom{V: 0x1234}
	singleRoot, err := ds.HashTreeRoot(&single)
	if err != nil {
		t.Fatalf("hash root-level custom: %v", err)
	}
	var want [32]byte
	binary.LittleEndian.PutUint16(want[:], single.V)
	if singleRoot != want {
		t.Fatalf("root-level custom root %x != leaf %x", singleRoot, want)
	}
}

// A child that only implements the streaming decoder is bridged through a
// buffer decoder inside generated buffer code; the bridge must reject bytes the
// child left unread in its region, as the streaming generated code and the
// reflection engine do.
func TestCodegenDecoderBridgeRejectsTrailingBytes(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)
	payload := GenCovCustomHolder2{C: streamOnlyCustom{A: 0x11111111}, CB: bufOnlyCustom{A: 0x22222222}, D: []byte{0xdd}}
	enc, err := ds.MarshalSSZ(&payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Layout: offsets of C, CB and D at 0, 4 and 16, CS at 8..16, then C (4
	// bytes), CB (4 bytes), D (1 byte).
	if len(enc) != 29 || binary.LittleEndian.Uint32(enc[0:]) != 20 || binary.LittleEndian.Uint32(enc[4:]) != 24 || binary.LittleEndian.Uint32(enc[16:]) != 28 {
		t.Fatalf("unexpected layout: %x", enc)
	}
	// One garbage byte after C, and the following offsets moved past it.
	mutated := append(append(append([]byte{}, enc[:24]...), 0xaa), enc[24:]...)
	binary.LittleEndian.PutUint32(mutated[4:], 25)
	binary.LittleEndian.PutUint32(mutated[16:], 29)

	var viaReflection GenCovCustomHolder2
	if err := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()).UnmarshalSSZ(&viaReflection, mutated); !errors.Is(err, sszutils.ErrOffset) {
		t.Fatalf("reflection: err = %v, want ErrOffset", err)
	}

	type bufferUnmarshaler interface {
		UnmarshalSSZDyn(sszutils.DynamicSpecs, []byte) error
	}
	var generated GenCovCustomHolder2
	unmarshaler, ok := any(&generated).(bufferUnmarshaler)
	if !ok {
		t.Skip("no generated code present")
	}
	if err := unmarshaler.UnmarshalSSZDyn(ds, mutated); !errors.Is(err, sszutils.ErrOffset) {
		t.Fatalf("generated UnmarshalSSZDyn: err = %v, want ErrOffset", err)
	}
	if err := unmarshaler.UnmarshalSSZDyn(ds, enc); err != nil {
		t.Fatalf("generated UnmarshalSSZDyn on the clean encoding: %v", err)
	}
}

// Byte-array elements are copied in bulk only when the Go array is laid out
// exactly as encoded; an oversized or spec-sized backing array and a bitvector
// element go through the per-element path, so the encoding, the size and the
// padding-bit check agree with reflection.
// A field type whose HashTreeRootWith takes a concrete foreign hasher is hashed
// through HashTreeRoot() by both engines; the generated code compiles and the
// roots agree.
func TestCodegenForeignHashTreeRootWith(t *testing.T) {
	testCodegenPayloadByReflection(t, ForeignHashWithHolder_Payload, nil)

	holder := ForeignHashWithHolder_Payload
	root, err := dynssz.NewDynSsz(nil).HashTreeRoot(&holder)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	var leafF, leafY [32]byte
	binary.LittleEndian.PutUint64(leafF[:], holder.F.A)
	leafY[0] = holder.Y
	want := sha256.Sum256(append(leafF[:], leafY[:]...))
	if root != want {
		t.Fatalf("root %x != %x", root, want)
	}
}

// The plain fastssz `ssz` tag is read as ssz-type by both engines: the tagged
// type encodes and hashes like its ssz-type twin, and a bitlist without its
// termination bit is rejected by generated code as well.
func TestCodegenFastsszTag(t *testing.T) {
	testCodegenPayloadByReflection(t, FastsszTagged_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	tagged := FastsszTagged_Payload
	plain := FastsszTaggedPlain_Payload
	taggedBytes, err := ds.MarshalSSZ(&tagged)
	if err != nil {
		t.Fatalf("marshal tagged: %v", err)
	}
	plainBytes, err := ds.MarshalSSZ(&plain)
	if err != nil {
		t.Fatalf("marshal plain: %v", err)
	}
	if !bytes.Equal(taggedBytes, plainBytes) {
		t.Fatalf("tagged bytes %x != plain bytes %x", taggedBytes, plainBytes)
	}
	taggedRoot, err := ds.HashTreeRoot(&tagged)
	if err != nil {
		t.Fatalf("hash tagged: %v", err)
	}
	plainRoot, err := ds.HashTreeRoot(&plain)
	if err != nil {
		t.Fatalf("hash plain: %v", err)
	}
	if taggedRoot != plainRoot {
		t.Fatalf("tagged root %x != plain root %x", taggedRoot, plainRoot)
	}

	// Bits without a termination bit: offset (4) + Filler (1) + two zero bytes.
	unterminated := append(append([]byte{5, 0, 0, 0}, 7), 0xa5, 0x00)
	var decoded FastsszTagged
	if err := ds.UnmarshalSSZ(&decoded, unterminated); !errors.Is(err, sszutils.ErrInvalidValueRange) {
		t.Fatalf("unterminated bitlist: err = %v, want ErrInvalidValueRange", err)
	}
}

// An annotation written against an alias belongs to the aliased type in both
// engines: the holder hashes like its tagged twin and both fields enforce the
// annotated limit.
func TestCodegenAliasAnnotation(t *testing.T) {
	testCodegenPayloadByReflection(t, AliasAnnotatedHolder_Payload, nil)

	type twin struct {
		B []uint64 `ssz-max:"6"`
		C []uint64 `ssz-max:"6"`
	}
	ds := dynssz.NewDynSsz(nil)
	holder := AliasAnnotatedHolder_Payload
	holderRoot, err := ds.HashTreeRoot(&holder)
	if err != nil {
		t.Fatalf("hash holder: %v", err)
	}
	twinRoot, err := ds.HashTreeRoot(&twin{B: []uint64{1, 2, 3}, C: []uint64{4, 5}})
	if err != nil {
		t.Fatalf("hash twin: %v", err)
	}
	if holderRoot != twinRoot {
		t.Fatalf("holder root %x != twin root %x", holderRoot, twinRoot)
	}

	seven := AliasAnnotated{1, 2, 3, 4, 5, 6, 7}
	for name, v := range map[string]*AliasAnnotatedHolder{
		"B over limit": {B: seven},
		"C over limit": {C: seven},
	} {
		if _, err := ds.MarshalSSZ(v); !errors.Is(err, sszutils.ErrListTooBig) {
			t.Errorf("%s: err = %v, want ErrListTooBig", name, err)
		}
	}
}

// Surplus tag dimensions are dropped by both engines; the limits that remain
// are enforced.
func TestCodegenSurplusTagDimensions(t *testing.T) {
	testCodegenPayloadByReflection(t, SurplusTags_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	nine := make([]uint64, 9)
	if _, err := ds.MarshalSSZ(&SurplusTags{G: nine}); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Errorf("G with 9 elements: err = %v, want ErrListTooBig", err)
	}
	if _, err := ds.MarshalSSZ(&SurplusTags{H: make([]uint64, 65)}); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Errorf("H with 65 elements: err = %v, want ErrListTooBig", err)
	}
}

// A bit-sized bitvector stored element-wise has its padding bits checked like
// the byte-backed form, in both engines and on every path: a value with bits
// above the bit size is refused on marshal, hash and decode.
func TestCodegenElemBitvectorPadding(t *testing.T) {
	testCodegenPayloadByReflection(t, ElemBitvectors_Payload, ElemBitvectors_Specs)

	for name, ds := range map[string]*dynssz.DynSsz{
		"default":    dynssz.NewDynSsz(ElemBitvectors_Specs),
		"reflection": dynssz.NewDynSsz(ElemBitvectors_Specs, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()),
	} {
		clean := ElemBitvectors_Payload
		data, err := ds.MarshalSSZ(&clean)
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		// Layout: P (2) N (2) Q (2) S (2) B (2) Z (1); the second byte of
		// each bitvector carries the four padding bits.
		if len(data) != 11 {
			t.Fatalf("%s: encoding is %d bytes, want 11", name, len(data))
		}
		for field, last := range map[string]int{"P": 1, "N": 3, "Q": 5, "S": 7, "B": 9} {
			dirty := append([]byte{}, data...)
			dirty[last] |= 0xf0
			var decoded ElemBitvectors
			if err := ds.UnmarshalSSZ(&decoded, dirty); !errors.Is(err, sszutils.ErrInvalidValueRange) {
				t.Errorf("%s: %s with padding bits set decodes: err = %v", name, field, err)
			}
			var streamed ElemBitvectors
			if err := ds.UnmarshalSSZReader(&streamed, bytes.NewReader(dirty), len(dirty)); !errors.Is(err, sszutils.ErrInvalidValueRange) {
				t.Errorf("%s: %s with padding bits set streams: err = %v", name, field, err)
			}
		}

		hi := byte(0xff)
		dirtyValues := map[string]ElemBitvectors{
			"P": {P: [2]*byte{&hi, &hi}},
			"N": {N: []NamedBit{0xff, 0xff}},
			"Q": {Q: []*byte{&hi, &hi}},
			"S": {S: []*byte{&hi, &hi}},
			"B": {B: [2]byte{0xff, 0xff}},
		}
		for field, value := range dirtyValues {
			if _, err := ds.MarshalSSZ(&value); !errors.Is(err, sszutils.ErrInvalidValueRange) {
				t.Errorf("%s: marshal %s with padding bits set: err = %v", name, field, err)
			}
			var streamed bytes.Buffer
			if err := ds.MarshalSSZWriter(&value, &streamed); !errors.Is(err, sszutils.ErrInvalidValueRange) {
				t.Errorf("%s: stream marshal %s with padding bits set: err = %v", name, field, err)
			}
			if _, err := ds.HashTreeRoot(&value); !errors.Is(err, sszutils.ErrInvalidValueRange) {
				t.Errorf("%s: hash %s with padding bits set: err = %v", name, field, err)
			}
		}
	}
}

func TestCodegenBulkByteElemsUseDeclaredWidth(t *testing.T) {
	for _, specs := range []map[string]any{nil, BulkElems_Specs} {
		testCodegenPayloadByReflection(t, BulkElems_Payload, specs)
	}

	ds := dynssz.NewDynSsz(BulkElems_Specs)
	payload := BulkElems_Payload
	data, err := ds.MarshalSSZ(&payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	size, err := ds.SizeSSZ(&payload)
	if err != nil {
		t.Fatalf("size: %v", err)
	}
	// 4 offsets, then 3 x 32 + 3 x 32 + 3 x 2 + 3 x 32 element bytes.
	if want := 16 + 3*32 + 3*32 + 3*2 + 3*32; len(data) != want || size != want {
		t.Fatalf("encoding is %d bytes, SizeSSZ %d, want %d", len(data), size, want)
	}

	var decoded BulkElems
	if err = ds.UnmarshalSSZ(&decoded, data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for i := range payload.A {
		if !bytes.Equal(decoded.A[i][:32], payload.A[i][:32]) || [16]byte(decoded.A[i][32:]) != [16]byte{} {
			t.Fatalf("A[%d] decoded as %x", i, decoded.A[i])
		}
		if !bytes.Equal(decoded.B[i][:32], payload.B[i][:32]) || [16]byte(decoded.B[i][32:]) != [16]byte{} {
			t.Fatalf("B[%d] decoded as %x", i, decoded.B[i])
		}
	}

	dirty := BulkElems{C: [][2]byte{{0xff, 0xff}}}
	if _, err = ds.MarshalSSZ(&dirty); !errors.Is(err, sszutils.ErrInvalidValueRange) {
		t.Fatalf("marshal with padding bits set: err = %v, want ErrInvalidValueRange (padding bits)", err)
	}
	dirtyData := append([]byte{}, data...)
	// C's region starts after the 16 offset bytes and the 3 x 32 bytes of A
	// and B; set the padding bits of its first element.
	dirtyData[16+3*32+3*32+1] = 0xff
	if err = ds.UnmarshalSSZ(&decoded, dirtyData); !errors.Is(err, sszutils.ErrInvalidValueRange) {
		t.Fatalf("unmarshal with padding bits set: err = %v, want ErrInvalidValueRange (padding bits)", err)
	}
}

// A bitlist backed by a slice of a named uint8 type is viewed as bytes in
// both engines: it encodes, sizes, decodes and hashes like its []byte twin,
// including the lone termination byte of an empty value.
func TestCodegenNamedBitlistElements(t *testing.T) {
	testCodegenPayloadByReflection(t, NamedBitlists_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	holder := NamedBitlists_Payload
	plain := NamedBitlistsPlain_Payload

	holderBytes, err := ds.MarshalSSZ(&holder)
	if err != nil {
		t.Fatalf("marshal holder: %v", err)
	}
	plainBytes, err := ds.MarshalSSZ(&plain)
	if err != nil {
		t.Fatalf("marshal plain twin: %v", err)
	}
	if !bytes.Equal(holderBytes, plainBytes) {
		t.Fatalf("holder bytes %x != plain twin bytes %x", holderBytes, plainBytes)
	}
	size, err := ds.SizeSSZ(&holder)
	if err != nil {
		t.Fatalf("size holder: %v", err)
	}
	if size != len(holderBytes) {
		t.Fatalf("SizeSSZ %d, encoding is %d bytes", size, len(holderBytes))
	}

	holderRoot, err := ds.HashTreeRoot(&holder)
	if err != nil {
		t.Fatalf("hash holder: %v", err)
	}
	plainRoot, err := ds.HashTreeRoot(&plain)
	if err != nil {
		t.Fatalf("hash plain twin: %v", err)
	}
	if holderRoot != plainRoot {
		t.Fatalf("holder root %x != plain twin root %x", holderRoot, plainRoot)
	}

	var decoded NamedBitlists
	if err = ds.UnmarshalSSZ(&decoded, holderBytes); err != nil {
		t.Fatalf("unmarshal holder: %v", err)
	}
	if !bytes.Equal(sszutils.ByteSlice(decoded.B), sszutils.ByteSlice(holder.B)) ||
		!bytes.Equal(sszutils.ByteSlice(decoded.P), sszutils.ByteSlice(holder.P)) ||
		!bytes.Equal(sszutils.ByteSlice(decoded.E), []byte{0x01}) {
		t.Fatalf("decoded %+v != payload %+v", decoded, holder)
	}
	var streamed NamedBitlists
	if err = ds.UnmarshalSSZReader(&streamed, bytes.NewReader(holderBytes), len(holderBytes)); err != nil {
		t.Fatalf("stream unmarshal holder: %v", err)
	}
	if !bytes.Equal(sszutils.ByteSlice(streamed.B), sszutils.ByteSlice(holder.B)) {
		t.Fatalf("stream decoded %+v != payload %+v", streamed, holder)
	}

	unterminated := NamedBitlists{B: []NamedBit{0xa5, 0x00}}
	if _, err = ds.MarshalSSZ(&unterminated); !errors.Is(err, sszutils.ErrInvalidValueRange) {
		t.Fatalf("marshal without termination bit: err = %v, want ErrInvalidValueRange", err)
	}
}

func TestCodegenStreamVecDynSize(t *testing.T) {
	for _, specs := range []map[string]any{nil, StreamVecDynSize_Specs} {
		testCodegenPayloadByReflection(t, StreamVecDynSize_Payload, specs)
		testCodegenPayloadByReflection(t, StreamVecDynSize{V: []StreamVecElem{}}, specs)
	}
}

// A compatible-union whose variant is an inline container sized purely by a size
// expression must still generate compiling SizeSSZ code: the asserted variant
// value would otherwise be declared-and-unused. The package compiling is the
// regression guard; the differential confirms sizing agreement.
func TestCodegenSizeUnionExprVariant(t *testing.T) {
	testCodegenPayloadByReflection(t, SizeUnionExprVariant_Payload, SizeUnionExprVariant_Specs)
}

// A bitlist without ssz-max must produce the same root in both engines
// (length mixin with a limit derived from the serialized bit length).
func TestCodegenNoMaxBitlist(t *testing.T) {
	testCodegenPayloadByReflection(t, NoMaxBitlist{B1: []byte{0x01}}, nil)
	testCodegenPayloadByReflection(t, NoMaxBitlist{B1: []byte{0xff, 0x03}}, nil)
}

// Named *Bitlist* types must be classified as bitlists by the codegen parser
// like the reflection typecache heuristic does.
func TestCodegenNamedBitlist(t *testing.T) {
	testCodegenPayloadByReflection(t, NamedBitlistContainer{B: NamedBitlistT{0xff, 0x03}}, nil)

	ds := dynssz.NewDynSsz(nil)

	// missing termination bit
	var a NamedBitlistContainer
	if err := ds.UnmarshalSSZ(&a, []byte{0x04, 0, 0, 0, 0x00}); err == nil {
		t.Error("accepted bitlist without termination bit")
	}

	// 399 bits exceeds the 100-bit limit
	big := make([]byte, 50)
	big[49] = 0x80
	var b NamedBitlistContainer
	if err := ds.UnmarshalSSZ(&b, append([]byte{0x04, 0, 0, 0}, big...)); err == nil {
		t.Error("accepted bitlist exceeding its bit limit")
	}
}

// Bitvector edge cases: empty and short values marshal zero-padded without
// panicking, and byte-aligned runtime bit sizes accept fully-populated
// last bytes. Invalid padding bits must still be rejected.
func TestCodegenBitvectorEdgeCases(t *testing.T) {
	specs := map[string]any{"BIT_SPEC": uint64(16)}
	payloads := []BitvecEdge{
		{BV1: []byte{}, BV2: []byte{}, BV3: []byte{}},
		{BV1: []byte{0xff}, BV2: []byte{0xff}, BV3: []byte{0xff}},
		{BV1: []byte{0xff, 0xff}, BV2: []byte{0xff, 0xff}, BV3: []byte{0xff, 0x0f}},
	}
	for _, p := range payloads {
		testCodegenPayloadByReflection(t, p, nil)
		testCodegenPayloadByReflection(t, p, specs)
	}

	// round-trip through the generated buffer and stream decoders
	ds := dynssz.NewDynSsz(specs)
	full := BitvecEdge{BV1: []byte{0xff, 0xff}, BV2: []byte{0xff, 0xff}, BV3: []byte{0xff, 0x0f}}
	enc, err := ds.MarshalSSZ(&full)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back BitvecEdge
	if err := ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Errorf("buffer unmarshal rejected a valid encoding: %v", err)
	}
	var back2 BitvecEdge
	if err := ds.UnmarshalSSZReader(&back2, bytes.NewReader(enc), len(enc)); err != nil {
		t.Errorf("stream unmarshal rejected a valid encoding: %v", err)
	}

	// non-zero padding bits in the 12-bit vector must be rejected by both engines
	invalid := BitvecEdge{BV1: []byte{0xff, 0xff}, BV2: []byte{0xff, 0xff}, BV3: []byte{0xff, 0xff}}
	if _, err := ds.MarshalSSZ(&invalid); err == nil {
		t.Error("generated marshal accepted non-zero padding bits")
	}
	refDs := dynssz.NewDynSsz(specs, dynssz.WithNoFastSsz(), dynssz.WithNoFastHash())
	if _, err := refDs.MarshalSSZ(invalid); err == nil {
		t.Error("reflection marshal accepted non-zero padding bits")
	}
}

// A non-empty list-of-dynamic region whose first offset is 0 must be rejected
// by the streaming decoder just like the buffer decoder and reflection.
func TestCodegenStreamZeroFirstOffsetRejected(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	// Bytes2D: container offset table (4) + inner region with first offset 0.
	in := []byte{0x04, 0, 0, 0, 0x00, 0x00, 0x00, 0x00}

	var a Bytes2D
	if err := ds.UnmarshalSSZ(&a, in); err == nil {
		t.Error("buffer UnmarshalSSZ accepted a zero first offset in a non-empty region")
	}
	var b Bytes2D
	if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(in), len(in)); err == nil {
		t.Error("stream UnmarshalSSZReader accepted a zero first offset in a non-empty region")
	}
}

// A truncated union region must produce a clean error on the streaming path:
// the decoder must never read across the region limit (which previously led
// to bogus negative-trailing errors or out-of-range panics).
func TestCodegenStreamTruncatedUnionRegion(t *testing.T) {
	ds := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())

	val := CoverageTypes4_Payload
	valid, err := ds.MarshalSSZ(&val)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// 5 dynamic fields, offsets at 0,4,8,12,16. Truncate U1's region to k
	// bytes and shift the later offsets accordingly.
	off := make([]int, 5)
	for i := range off {
		off[i] = int(binary.LittleEndian.Uint32(valid[i*4 : i*4+4]))
	}
	u1len := off[1] - off[0]

	for k := 0; k < u1len; k++ {
		in := make([]byte, 0, len(valid))
		in = append(in, valid[:off[0]+k]...)
		in = append(in, valid[off[1]:]...)
		for i := 1; i < 5; i++ {
			binary.LittleEndian.PutUint32(in[i*4:i*4+4], uint32(off[i]-(u1len-k)))
		}

		var a CoverageTypes4
		if err := ds.UnmarshalSSZ(&a, in); err == nil {
			t.Errorf("buffer UnmarshalSSZ accepted a %d-byte union region", k)
		}
		var b CoverageTypes4
		if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(in), len(in)); err == nil {
			t.Errorf("stream UnmarshalSSZReader accepted a %d-byte union region", k)
		}
	}
}

// A type generated without dynamic expressions baked in what the tags below
// it state, also for a child generated in default mode. It is encoded,
// decoded, sized and hashed as the spec states, also where the spec resolves
// a limit or a length of that child differently.
func TestCodegenStaticHolderOfSpecChild(t *testing.T) {
	if _, generated := any(&MixedStaticListHolder{}).(interface {
		MarshalSSZTo([]byte) ([]byte, error)
	}); !generated {
		t.Skip("no generated code present")
	}

	list := func(n int) MixedStaticListHolder {
		return MixedStaticListHolder{X: 7, C: &MixedSpecList{D: make([]uint64, n)}}
	}
	vector := func(n int) MixedStaticVectorHolder {
		return MixedStaticVectorHolder{X: 7, C: &MixedSpecVector{V: make([]uint64, n)}}
	}
	wide := map[string]any{"MIXED_SPEC_MAX": uint64(64), "MIXED_SPEC_LEN": uint64(4)}

	testCodegenPayloadByReflection(t, list(4), nil)
	testCodegenPayloadByReflection(t, list(1), wide)
	testCodegenPayloadByReflection(t, list(4), wide)
	testCodegenPayloadByReflection(t, list(20), wide)
	testCodegenPayloadByReflection(t, vector(2), nil)
	testCodegenPayloadByReflection(t, vector(4), wide)

	// A list within the limit of the tag and above the limit of the spec is
	// refused by every operation.
	narrow := dynssz.NewDynSsz(map[string]any{"MIXED_SPEC_MAX": uint64(2)})
	value := list(4)
	if _, err := narrow.HashTreeRoot(&value); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Errorf("HashTreeRoot above the limit of the spec: err = %v, want ErrListTooBig", err)
	}
	if _, err := narrow.MarshalSSZ(&value); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Errorf("MarshalSSZ above the limit of the spec: err = %v, want ErrListTooBig", err)
	}
	encoded, err := dynssz.NewDynSsz(nil).MarshalSSZ(&value)
	if err != nil {
		t.Fatalf("MarshalSSZ within the limit of the tag: %v", err)
	}
	var decoded MixedStaticListHolder
	if err = narrow.UnmarshalSSZ(&decoded, encoded); !errors.Is(err, sszutils.ErrListTooBig) {
		t.Errorf("UnmarshalSSZ above the limit of the spec: err = %v, want ErrListTooBig", err)
	}
}

// Delegated static fields around a dynamic field must each be sized from
// their own type; two shallow delegated descriptors previously shared one
// size variable, making the decoder reject its own marshal output.
func TestCodegenMixedDelegatedContainer(t *testing.T) {
	assertRequiresDelegation(t, MixedDelegatedContainer_Payload)

	ds := dynssz.NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&MixedDelegatedContainer_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back MixedDelegatedContainer
	if err := ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Errorf("generated decoder rejected its own marshal output: %v", err)
	}
	if back.D.Value != 8 || back.B[2].Value != 4 {
		t.Errorf("unexpected decoded values: %+v", back)
	}
}

// A truncated union region followed by another dynamic field: the stream
// decoder must not read the selector from the next region (previously the
// overrun produced a negative remaining length and an out-of-range panic
// for variable-size variants).
func TestCodegenStreamUnionDynVariantTruncated(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	testCodegenPayloadByReflection(t, UnionDynVariant_Payload, nil)

	valid, err := ds.MarshalSSZ(&UnionDynVariant_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// 2 dynamic fields, offsets at 0 and 4. Shrink U's region to 0 bytes; the
	// next region starts with 0x01, which would select the variable-size
	// variant if the selector were read across the region boundary.
	off0 := int(binary.LittleEndian.Uint32(valid[0:4]))
	off1 := int(binary.LittleEndian.Uint32(valid[4:8]))
	in := make([]byte, 0, len(valid))
	in = append(in, valid[:off0]...)
	in = append(in, valid[off1:]...)
	binary.LittleEndian.PutUint32(in[4:8], uint32(off0))

	var a UnionDynVariant
	if err := ds.UnmarshalSSZ(&a, in); err == nil {
		t.Error("buffer UnmarshalSSZ accepted an empty union region")
	}
	var b UnionDynVariant
	if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(in), len(in)); err == nil {
		t.Error("stream UnmarshalSSZReader accepted an empty union region")
	}
}

// Explicit selector values assigned via ssz-index tags on union variant
// fields must be honored identically by codegen and reflection.
func TestCodegenUnionTaggedSelectors(t *testing.T) {
	testCodegenPayloadByReflection(t, UnionTaggedSelectors_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&UnionTaggedSelectors_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// offset (4) + selector byte 1 + uint32 payload
	if len(enc) != 9 || enc[4] != 1 {
		t.Fatalf("unexpected encoding: %x", enc)
	}

	// selector 0 is not assigned and must be rejected by both paths
	bad := append([]byte{}, enc...)
	bad[4] = 0
	var a UnionTaggedSelectors
	if err := ds.UnmarshalSSZ(&a, bad); err == nil {
		t.Error("buffer UnmarshalSSZ accepted unassigned selector 0")
	}
	var b UnionTaggedSelectors
	if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(bad), len(bad)); err == nil {
		t.Error("stream UnmarshalSSZReader accepted unassigned selector 0")
	}
}

// Classic union wire semantics through the generated code: the None option
// round-trips as the bare selector byte, trailing bytes after it and
// out-of-range selectors are rejected, and a truncated union region fails
// cleanly on both decode paths.
func TestCodegenClassicUnionWireFormat(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	testCodegenPayloadByReflection(t, ClassicUnionDynVariant_Payload, nil)

	// The zero-valued union is the None option: its region is the bare
	// selector byte 0. Layout: offsets (8) + U region + L region.
	none := ClassicUnionDynVariant{L: []byte{7}}
	enc, err := ds.MarshalSSZ(&none)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Equal(enc, []byte{8, 0, 0, 0, 9, 0, 0, 0, 0, 7}) {
		t.Fatalf("unexpected None encoding: %x", enc)
	}

	var back ClassicUnionDynVariant
	if err := ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Fatalf("buffer unmarshal: %v", err)
	}
	if back.U.Variant != 0 || back.U.Data != nil || !bytes.Equal(back.L, []byte{7}) {
		t.Fatalf("buffer None roundtrip mismatch: %+v", back)
	}
	var back2 ClassicUnionDynVariant
	if err := ds.UnmarshalSSZReader(&back2, bytes.NewReader(enc), len(enc)); err != nil {
		t.Fatalf("stream unmarshal: %v", err)
	}
	if back2.U.Variant != 0 || back2.U.Data != nil {
		t.Fatalf("stream None roundtrip mismatch: %+v", back2)
	}

	reject := func(name string, in []byte) {
		t.Run(name, func(t *testing.T) {
			var a ClassicUnionDynVariant
			if err := ds.UnmarshalSSZ(&a, in); err == nil {
				t.Errorf("buffer UnmarshalSSZ accepted %x", in)
			}
			var b ClassicUnionDynVariant
			if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(in), len(in)); err == nil {
				t.Errorf("stream UnmarshalSSZReader accepted %x", in)
			}
		})
	}

	// The None region must be exactly the selector byte.
	reject("trailingAfterNone", []byte{8, 0, 0, 0, 10, 0, 0, 0, 0, 99, 7})
	// A selector without a declared variant is rejected.
	reject("outOfRangeSelector", []byte{8, 0, 0, 0, 9, 0, 0, 0, 9, 7})
	// An empty union region has no selector byte; the stream decoder must not
	// read it from the next region.
	reject("emptyUnionRegion", []byte{8, 0, 0, 0, 8, 0, 0, 0, 7})
}

// A generated decoder must allocate a classic union's pointer variant before
// writing through it; decoding valid bytes must round-trip rather than
// nil-deref.
func TestCodegenClassicUnionPtrVariant(t *testing.T) {
	testCodegenPayloadByReflection(t, ClassicUnionPtrVariant_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&ClassicUnionPtrVariant_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var buf ClassicUnionPtrVariant
	if err := ds.UnmarshalSSZ(&buf, enc); err != nil {
		t.Fatalf("buffer unmarshal: %v", err)
	}
	uv, ok := buf.U.Data.(*uint64)
	if !ok || uv == nil || *uv != ptrUnionVal {
		t.Fatalf("buffer roundtrip mismatch: %+v", buf)
	}

	var strm ClassicUnionPtrVariant
	if err := ds.UnmarshalSSZReader(&strm, bytes.NewReader(enc), len(enc)); err != nil {
		t.Fatalf("stream unmarshal: %v", err)
	}
	sv, ok := strm.U.Data.(*uint64)
	if !ok || sv == nil || *sv != ptrUnionVal {
		t.Fatalf("stream roundtrip mismatch: %+v", strm)
	}
}

// Top-level standalone named composite types: every generated method receives
// the pointer receiver directly and must dereference it correctly on all
// paths (marshal/unmarshal/size/hash, buffer and stream).
func TestCodegenTopLevelCompositeTypes(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	roundtrip := func(name string, val any, mkEmpty func() any) {
		t.Run(name, func(t *testing.T) {
			testCodegenPayloadByReflection(t, reflect.ValueOf(val).Elem().Interface(), nil)

			enc, err := ds.MarshalSSZ(val)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			back := mkEmpty()
			if err := ds.UnmarshalSSZ(back, enc); err != nil {
				t.Fatalf("buffer unmarshal: %v", err)
			}
			if !reflect.DeepEqual(back, val) {
				t.Fatalf("buffer roundtrip mismatch: %v != %v", back, val)
			}
			back2 := mkEmpty()
			if err := ds.UnmarshalSSZReader(back2, bytes.NewReader(enc), len(enc)); err != nil {
				t.Fatalf("stream unmarshal: %v", err)
			}
			if !reflect.DeepEqual(back2, val) {
				t.Fatalf("stream roundtrip mismatch: %v != %v", back2, val)
			}
		})
	}

	str := TopLevelString("hello world")
	wrap := TopLevelWrapVarList{}
	wrap.V.Data = []OptionalListTypes_Inner{{Tag: 1, Data: []byte{9, 8}}}

	roundtrip("Bitlist", &TopLevelBitlist{0xff, 0x03}, func() any { return &TopLevelBitlist{} })
	roundtrip("ProgBitlist", &TopLevelProgBitlist{0xff, 0x03}, func() any { return &TopLevelProgBitlist{} })
	roundtrip("String", &str, func() any { return new(TopLevelString) })
	roundtrip("CtrList", &TopLevelCtrList{{F1: 1}, {F1: 2}}, func() any { return &TopLevelCtrList{} })
	roundtrip("CtrVec", &TopLevelCtrVec{{F1: 1}, {F1: 2}, {F1: 3}, {F1: 4}}, func() any { return &TopLevelCtrVec{} })
	roundtrip("VarList", &TopLevelVarList{{Tag: 1, Data: []byte{1, 2}}, {Tag: 2, Data: []byte{}}}, func() any { return &TopLevelVarList{} })
	roundtrip("ListOfList", &TopLevelListOfList{{1, 2, 3}, {}, {4}}, func() any { return &TopLevelListOfList{} })
	roundtrip("WrapVarList", &wrap, func() any { return &TopLevelWrapVarList{} })
}

// The generated stream decoder must validate a list's first offset before
// allocating the offset table sized from it, so a tiny payload with a huge
// first offset is rejected with bounded allocation rather than allocating an
// offset table for the attacker-supplied item count.
func TestCodegenStreamListOffsetNoOverAlloc(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	// Bytes2D: outer container offset (4) to field B, then B's inner list whose
	// first offset is 0x02000000 (itemCount ~= 8.4M) — but the region is tiny.
	in := []byte{0x04, 0, 0, 0, 0x00, 0x00, 0x00, 0x02}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	var v Bytes2D
	err := ds.UnmarshalSSZReader(&v, bytes.NewReader(in), len(in))
	if err == nil {
		t.Fatal("expected the malicious first offset to be rejected")
	}

	runtime.ReadMemStats(&after)
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 1<<20 {
		t.Errorf("stream decode allocated %d bytes for an 8-byte input (offset not validated before allocation)", delta)
	}
}

// A generated decoder must allocate a pointer union variant / wrapper-of-pointer
// before writing through it; decoding valid bytes must round-trip rather than
// nil-deref.
func TestCodegenPointerUnionVariantAndWrapper(t *testing.T) {
	testCodegenPayloadByReflection(t, PtrUnionVariant_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&PtrUnionVariant_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var buf PtrUnionVariant
	if err := ds.UnmarshalSSZ(&buf, enc); err != nil {
		t.Fatalf("buffer unmarshal: %v", err)
	}
	uv, ok := buf.U.Data.(*uint64)
	if !ok || uv == nil || *uv != ptrUnionVal || buf.W.Data == nil || *buf.W.Data != ptrUnionVal {
		t.Fatalf("buffer roundtrip mismatch: %+v", buf)
	}

	var strm PtrUnionVariant
	if err := ds.UnmarshalSSZReader(&strm, bytes.NewReader(enc), len(enc)); err != nil {
		t.Fatalf("stream unmarshal: %v", err)
	}
	if strm.W.Data == nil || *strm.W.Data != ptrUnionVal {
		t.Fatalf("stream roundtrip mismatch: %+v", strm)
	}
}

// Codegen compile-correctness shapes: each must generate compilable code that
// round-trips and matches the reflection engine (buffer + stream). These
// exercise pointer-receiver dereferencing, localized value naming, the
// pointer-element bulk fast-path guard, and zero-padding item typing.
func TestCodegenPointerAndPaddingShapes(t *testing.T) {
	u1, u2 := uint64(1), uint64(2)
	s := "ab"
	l := []uint16{7, 8}
	bl := [][]byte{{0x03}, {0x05}}

	uv := UnionSamePkgVariant{}
	uv.U.Variant = 2
	uv.U.Data = SimpleTypes1_C1{F1: 9}

	cuv := ClassicUnionSamePkgVariant{}
	cuv.U.Variant = 1
	cuv.U.Data = SimpleTypes1_C1{F1: 9}

	wu := WrapUnionField{}
	wu.W.Data.Variant = 1
	wu.W.Data.Data = uint32(42)

	wcu := WrapClassicUnionField{}
	wcu.W.Data.Variant = 1
	wcu.W.Data.Data = uint32(42)

	cases := []struct {
		name string
		val  any
	}{
		{"TopVecOfVar", &TopVecOfVar{{1, 2}, {3}, {}}},
		{"TopVecOfVar-underfill", &TopVecOfVar{{1, 2}}},
		{"UnionSamePkgVariant", &uv},
		{"ClassicUnionSamePkgVariant", &cuv},
		{"PtrPrimitiveList", &PtrPrimitiveList{F: []*uint64{&u1, &u2}}},
		{"FixedVecPtrStr", &FixedVecPtrStr{F: []*string{&s, &s}}},
		{"FixedVecPtrStr-underfill", &FixedVecPtrStr{F: []*string{&s}}},
		{"FixedVecPtrList", &FixedVecPtrList{F: []*[]uint16{&l, &l}}},
		{"FixedVecStr-underfill", &FixedVecStr{F: []string{"a"}}},
		{"PtrDynCollectionField", &PtrDynCollectionField{F: &bl}},
		{"WrapUnionField", &wu},
		{"WrapClassicUnionField", &wcu},
		{"ShortLargeUintVec", &ShortLargeUintVec{A: []byte{1, 2, 3}, B: []uint64{7}}},
		{"ShortLargeUintVec-full", &ShortLargeUintVec{A: make([]byte, 16), B: []uint64{1, 2, 3, 4}}},
		{"PtrSvecOfList", &PtrSvecOfList{F: &[][]uint16{{1, 2}}}},
		{"WrapPtrList", func() any { w := WrapPtrList{}; d := []uint16{5, 6}; w.W.Data = &d; return &w }()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testCodegenPayloadByReflection(t, reflect.ValueOf(tc.val).Elem().Interface(), nil)
		})
	}
}

// A field tagged ssz-type:"-" is excluded from the SSZ layout: the encoding,
// size and root match the same struct without that field, and it round-trips
// without being restored. Non-SSZ types (maps) are allowed on excluded fields.
func TestCodegenExcludedFields(t *testing.T) {
	// The generated code and reflection must agree on the excluded layout.
	testCodegenPayloadByReflection(t, ExcludedFields_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	enc, err := ds.MarshalSSZ(&ExcludedFields_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// Encoding must equal a struct with only the included fields.
	type included struct {
		A uint32
		B uint64
		L []uint16 `ssz-max:"8"`
	}
	ref, err := ds.MarshalSSZ(&included{A: 1, B: 2, L: []uint16{3, 4}})
	if err != nil {
		t.Fatalf("ref marshal: %v", err)
	}
	if !bytes.Equal(enc, ref) {
		t.Fatalf("excluded encoding mismatch:\n got=%x\n want=%x", enc, ref)
	}

	// Round-trip must not restore the excluded fields.
	var back ExcludedFields
	if err := ds.UnmarshalSSZ(&back, enc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.Cache != [32]byte{} || back.Meta != nil {
		t.Errorf("excluded fields were populated on decode: %+v", back)
	}
	if back.A != 1 || back.B != 2 || len(back.L) != 2 {
		t.Errorf("included fields wrong after roundtrip: %+v", back)
	}
}

// The generated sizer cannot return an error, so an unknown selector reports
// size 0 (matching its mismatched-data convention) instead of a
// plausible-looking partial size; the marshalers reject the value outright.
// Without generated code (this suite also runs before go generate), the
// reflection sizer serves the call and reports the invalid selector as an
// error instead.
func TestCodegenUnionInvalidSelectorSize(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	v := UnionDynVariant{}
	v.U.Variant = 99
	v.U.Data = uint32(1)

	size, err := ds.SizeSSZ(&v)
	if _, hasGeneratedCode := any(&v).(sszutils.DynamicSizer); hasGeneratedCode {
		if err != nil {
			t.Fatalf("size: %v", err)
		}
		// The whole value reports size 0: an un-sizable union aborts the
		// sizer, matching the mismatched-data convention.
		if size != 0 {
			t.Errorf("expected size 0 for an un-sizable union, got %d", size)
		}
	} else if err == nil {
		t.Fatal("reflection sizing should reject the invalid selector")
	}

	if _, err := ds.MarshalSSZ(&v); err == nil {
		t.Fatal("marshal should reject the invalid selector")
	}
}

// Scalar top-level types occupy exactly their fixed size; the generated
// unmarshal must reject trailing bytes like the reflection engine does.
func TestCodegenScalarRootTrailingRejected(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)
	refDs := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())

	cases := []struct {
		name  string
		fresh func() any
		valid []byte
	}{
		{"bool", func() any { return new(SimpleBool) }, []byte{1}},
		{"uint8", func() any { return new(SimpleUint8) }, []byte{7}},
		{"uint64", func() any { return new(SimpleUint64) }, []byte{1, 0, 0, 0, 0, 0, 0, 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trailing := append(bytes.Clone(tc.valid), 0xAA, 0xBB)

			if err := ds.UnmarshalSSZ(tc.fresh(), trailing); err == nil {
				t.Error("generated UnmarshalSSZ accepted trailing data after a scalar root")
			}
			if err := ds.UnmarshalSSZReader(tc.fresh(), bytes.NewReader(trailing), len(trailing)); err == nil {
				t.Error("generated UnmarshalSSZReader accepted trailing data after a scalar root")
			}
			if err := refDs.UnmarshalSSZ(tc.fresh(), trailing); err == nil {
				t.Error("reflection accepted trailing data after a scalar root")
			}

			if err := ds.UnmarshalSSZ(tc.fresh(), tc.valid); err != nil {
				t.Errorf("valid buffer rejected: %v", err)
			}
			if err := ds.UnmarshalSSZ(tc.fresh(), tc.valid[:len(tc.valid)-1]); err == nil {
				t.Error("generated UnmarshalSSZ accepted a short buffer")
			}
		})
	}
}

// A legal empty list of variable-size elements decodes through the generated
// streaming decoder on a seekable source; skipping the (empty) offset table
// must not move the read position backwards.
func TestCodegenDecoderEmptyDynListSeekable(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	enc, err := ds.MarshalSSZ(&ListOfList{L: [][]uint32{}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var dst ListOfList
	decoder, generated := any(&dst).(sszutils.DynamicDecoder)
	if !generated {
		// Without generated code there is no streaming decoder to exercise;
		// the reflection path reads offsets directly instead of skipping.
		t.Skip("no generated code present")
	}
	dec := sszutils.NewBufferDecoder(enc)
	dec.PushLimit(len(enc))
	if err := decoder.UnmarshalSSZDecoder(ds, dec); err != nil {
		t.Fatalf("generated decoder rejected a valid empty dynamic list: %v", err)
	}
	if diff := dec.PopLimit(); diff != 0 {
		t.Errorf("decoder left %d bytes unconsumed", diff)
	}
	if len(dst.L) != 0 {
		t.Errorf("expected empty list, got %d elements", len(dst.L))
	}
}

// An unknown-size dynamic-list offset table proves its item count before it
// proves that any item body exists. A generated stream decoder must not turn a
// small, body-less table into the full backing array for a very wide Go value.
func TestCodegenUnknownSizeDynamicListWideValueAllocationIsIncremental(t *testing.T) {
	if _, generated := any(&WideDynamicList{}).(sszutils.DynamicDecoder); !generated {
		t.Skip("no generated code present")
	}

	const itemCount = 512
	offsetTable := make([]byte, itemCount*4)
	for pos := 0; pos < len(offsetTable); pos += 4 {
		binary.LittleEndian.PutUint32(offsetTable[pos:pos+4], uint32(len(offsetTable)))
	}
	payload := make([]byte, 4+len(offsetTable))
	binary.LittleEndian.PutUint32(payload[:4], 4)
	copy(payload[4:], offsetTable)

	ds := dynssz.NewDynSsz(
		nil,
		dynssz.WithStreamReaderBufferSize(8),
		dynssz.WithMaxStreamSize(128<<20),
	)
	if _, err := ds.SizeSSZ(&WideDynamicList{}); err != nil {
		t.Fatalf("warm generated methods: %v", err)
	}

	valid := WideDynamicList{Items: make([]WideDynamicElement, 2)}
	valid.Items[0].Fixed[0] = 1
	valid.Items[0].Tail = []byte{2}
	valid.Items[1].Fixed[0] = 3
	validPayload, err := ds.MarshalSSZ(&valid)
	if err != nil {
		t.Fatalf("marshal valid list: %v", err)
	}
	var roundTrip WideDynamicList
	if err := ds.UnmarshalSSZReader(&roundTrip, bytes.NewReader(validPayload), -1); err != nil {
		t.Fatalf("incrementally decode valid list: %v", err)
	}
	if len(roundTrip.Items) != 2 ||
		cap(roundTrip.Items) != 2 ||
		roundTrip.Items[0].Fixed[0] != 1 ||
		!bytes.Equal(roundTrip.Items[0].Tail, []byte{2}) ||
		roundTrip.Items[1].Fixed[0] != 3 {
		t.Fatal("incrementally grown list did not round-trip")
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	var out WideDynamicList
	if err := ds.UnmarshalSSZReader(&out, bytes.NewReader(payload), -1); err == nil {
		t.Fatal("offset table without element bodies decoded successfully")
	}

	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	const allocationLimit = 4 << 20
	if allocated > allocationLimit {
		t.Fatalf(
			"%d bytes of malformed input allocated %d bytes, want at most %d",
			len(payload),
			allocated,
			allocationLimit,
		)
	}
}

// The generated decoders enforce the big.Int ssz-max and canonicality rules on
// both the buffer and stream paths, matching the reflection engine.
func TestCodegenBigIntDecodeValidation(t *testing.T) {
	ds := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
	refDs := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes(), dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())

	valid, err := ds.MarshalSSZ(&ExtendedBigIntMax_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var rt ExtendedBigIntMax
	if err := ds.UnmarshalSSZ(&rt, valid); err != nil {
		t.Fatalf("generated buffer decode of valid payload: %v", err)
	}
	if err := ds.UnmarshalSSZReader(&rt, bytes.NewReader(valid), len(valid)); err != nil {
		t.Fatalf("generated stream decode of valid payload: %v", err)
	}
	if rt.B.Cmp(&ExtendedBigIntMax_Payload.B) != 0 {
		t.Errorf("roundtrip value mismatch: %s", rt.B.String())
	}

	cases := []struct {
		name string
		enc  []byte
	}{
		{"overLimit", []byte{4, 0, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8}},
		{"emptyPayload", []byte{4, 0, 0, 0}},
		{"negativeZero", []byte{4, 0, 0, 0, 1}},
		{"leadingZero", []byte{4, 0, 0, 0, 0, 0, 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var a, b, c ExtendedBigIntMax
			if err := ds.UnmarshalSSZ(&a, tc.enc); err == nil {
				t.Error("generated buffer decoder accepted the payload")
			}
			if err := ds.UnmarshalSSZReader(&b, bytes.NewReader(tc.enc), len(tc.enc)); err == nil {
				t.Error("generated stream decoder accepted the payload")
			}
			if err := refDs.UnmarshalSSZ(&c, tc.enc); err == nil {
				t.Error("reflection accepted the payload")
			}
		})
	}
}

// Generated HashTreeRoot must pad short vectors into library-owned buffers:
// the caller's backing array stays untouched and the root is independent of
// whether the fields alias one array. Checked against reflection.
func TestCodegenAliasedVectorHashing(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)
	refDs := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())

	shared := make([]byte, 32)
	for i := range shared {
		shared[i] = 0xAB
	}
	before := bytes.Clone(shared)

	aliased := &AliasedVecPair{V: shared[0:2:32], W: shared[4:12:32]}
	unaliased := &AliasedVecPair{V: []byte{0xAB, 0xAB}, W: bytes.Repeat([]byte{0xAB}, 8)}

	rootAliased, err := ds.HashTreeRoot(aliased)
	if err != nil {
		t.Fatalf("HashTreeRoot aliased: %v", err)
	}
	if !bytes.Equal(shared, before) {
		t.Fatalf("generated HashTreeRoot mutated caller memory:\n before: %x\n after:  %x", before, shared)
	}

	rootUnaliased, err := ds.HashTreeRoot(unaliased)
	if err != nil {
		t.Fatalf("HashTreeRoot unaliased: %v", err)
	}
	if rootAliased != rootUnaliased {
		t.Errorf("aliasing changed the generated root: %x != %x", rootAliased, rootUnaliased)
	}

	refRoot, err := refDs.HashTreeRoot(&AliasedVecPair{V: shared[0:2:32], W: shared[4:12:32]})
	if err != nil {
		t.Fatalf("reflection HashTreeRoot: %v", err)
	}
	if refRoot != rootUnaliased {
		t.Errorf("generated root diverges from reflection: %x != %x", rootUnaliased, refRoot)
	}
	if !bytes.Equal(shared, before) {
		t.Fatalf("reflection HashTreeRoot mutated caller memory")
	}
}

// Generated SizeSSZ cannot return errors, so invalid union values size as the
// 0 sentinel — including a fixed-size variant holding mismatched data, which
// previously fabricated the declared fixed size. Reflection errors instead.
func TestCodegenUnionFixedVariantSizeValidation(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)

	var v ClassicUnionPtrVariant
	v.U.Variant = 0 // V1 uint64: a fixed-size variant
	v.U.Data = "wrong"

	if sizer, generated := any(&v).(sszutils.DynamicSizer); generated {
		if got := sizer.SizeSSZDyn(ds); got != 0 {
			t.Errorf("generated SizeSSZ = %d for mismatched fixed-variant data, want 0", got)
		}
	}

	refDs := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	if _, err := refDs.SizeSSZ(&v); err == nil {
		t.Error("reflection should reject mismatched fixed-variant data")
	}

	// A matching value sizes identically on both engines.
	var ok ClassicUnionPtrVariant
	ok.U.Variant = 0
	ok.U.Data = uint64(7)
	genSize, err := ds.SizeSSZ(&ok)
	if err != nil {
		t.Fatalf("generated SizeSSZ: %v", err)
	}
	refSize, err := refDs.SizeSSZ(&ok)
	if err != nil {
		t.Fatalf("reflection SizeSSZ: %v", err)
	}
	if genSize != refSize {
		t.Errorf("size mismatch for valid value: generated=%d reflection=%d", genSize, refSize)
	}
}

// A dynamic-list offset table proves its item count before it proves that any
// item body exists. The unknown-size path grows incrementally (see
// TestCodegenUnknownSizeDynamicListWideValueAllocationIsIncremental); the
// buffer and known-size paths keep exact allocation, so they instead have to
// reject a count the region cannot physically hold. Without that check a
// compact table sized the full backing array for a very wide Go value: 2 KB of
// offsets materialized 33 MB of WideDynamicElement.
func TestCodegenDynamicListRejectsUnbackedElementCount(t *testing.T) {
	if _, generated := any(&WideDynamicList{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}

	ds := dynssz.NewDynSsz(nil)
	if _, err := ds.SizeSSZ(&WideDynamicList{}); err != nil {
		t.Fatalf("warm generated methods: %v", err)
	}

	// 512 offsets, each pointing past the table: 512 declared elements, no
	// bodies. Each element's fixed section is 64 KiB + 4, so the region cannot
	// hold even one of them.
	const itemCount = 512
	offsetTable := make([]byte, itemCount*4)
	for pos := 0; pos < len(offsetTable); pos += 4 {
		binary.LittleEndian.PutUint32(offsetTable[pos:pos+4], uint32(len(offsetTable)))
	}
	payload := make([]byte, 4+len(offsetTable))
	binary.LittleEndian.PutUint32(payload[:4], 4)
	copy(payload[4:], offsetTable)

	// A two-element list that really does carry its bodies must still decode,
	// so the bound cannot be conservative.
	valid := WideDynamicList{Items: make([]WideDynamicElement, 2)}
	valid.Items[0].Fixed[0] = 1
	valid.Items[0].Tail = []byte{2}
	valid.Items[1].Fixed[0] = 3
	validPayload, err := ds.MarshalSSZ(&valid)
	if err != nil {
		t.Fatalf("marshal valid list: %v", err)
	}

	decodes := []struct {
		mode string
		fn   func(any, []byte) error
	}{
		{"buffer", func(v any, b []byte) error { return ds.UnmarshalSSZ(v, b) }},
		{"known-size", func(v any, b []byte) error {
			return ds.UnmarshalSSZReader(v, bytes.NewReader(b), len(b))
		}},
	}

	for _, d := range decodes {
		t.Run(d.mode, func(t *testing.T) {
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)

			if err := d.fn(new(WideDynamicList), payload); err == nil {
				t.Fatal("offset table without element bodies decoded successfully")
			}

			runtime.ReadMemStats(&after)
			const allocationLimit = 4 << 20
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > allocationLimit {
				t.Fatalf(
					"%d bytes of malformed input allocated %d bytes, want at most %d",
					len(payload), allocated, allocationLimit,
				)
			}

			var roundTrip WideDynamicList
			if err := d.fn(&roundTrip, validPayload); err != nil {
				t.Fatalf("well-formed list rejected: %v", err)
			}
			if len(roundTrip.Items) != 2 ||
				roundTrip.Items[0].Fixed[0] != 1 ||
				!bytes.Equal(roundTrip.Items[0].Tail, []byte{2}) ||
				roundTrip.Items[1].Fixed[0] != 3 {
				t.Fatal("well-formed list did not round-trip")
			}
		})
	}

	// The generated decoders must reject exactly what the reflection engine
	// rejects; a divergence here means one engine allocates where the other
	// refuses.
	t.Run("matches_reflection", func(t *testing.T) {
		refl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
		for _, in := range [][]byte{payload, validPayload} {
			reflErr := refl.UnmarshalSSZ(new(WideDynamicList), in) != nil
			cgErr := ds.UnmarshalSSZ(new(WideDynamicList), in) != nil
			if reflErr != cgErr {
				t.Fatalf("engines disagree on a %d byte input: reflection rejected=%v, codegen rejected=%v",
					len(in), reflErr, cgErr)
			}
		}
	})
}

// A user-declared struct that carries type-wrapper semantics through a
// type-level annotation must generate methods like any other top-level entry.
//
// Wrapper semantics used to be conflated with the library's generic
// TypeWrapper/Union: those are nameable only through a transparent alias, so a
// method receiver would name the foreign generic and the generator rejects
// them. The gate keyed on the SSZ type rather than on the Go type, so it also
// rejected an ordinary named struct that can perfectly well receive methods —
// a type that generated fine before the gate was introduced.
func TestCodegenTopLevelStructWrapper(t *testing.T) {
	if _, generated := any(&TopLevelStructWrapper{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}

	// Every generated method set must be present, not just the marshaler: a
	// partial emission would still satisfy the gate.
	for name, ok := range map[string]bool{
		"DynamicMarshaler":   func() bool { _, ok := any(&TopLevelStructWrapper{}).(sszutils.DynamicMarshaler); return ok }(),
		"DynamicUnmarshaler": func() bool { _, ok := any(&TopLevelStructWrapper{}).(sszutils.DynamicUnmarshaler); return ok }(),
		"DynamicHashRoot":    func() bool { _, ok := any(&TopLevelStructWrapper{}).(sszutils.DynamicHashRoot); return ok }(),
		"DynamicEncoder":     func() bool { _, ok := any(&TopLevelStructWrapper{}).(sszutils.DynamicEncoder); return ok }(),
		"DynamicDecoder":     func() bool { _, ok := any(&TopLevelStructWrapper{}).(sszutils.DynamicDecoder); return ok }(),
	} {
		if !ok {
			t.Errorf("generated code does not implement %s", name)
		}
	}

	// The wrapper is transparent: it must serialize and hash exactly as its
	// single field does, and the generated methods must agree with reflection.
	refl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
	cg := dynssz.NewDynSsz(nil)

	payload := TopLevelStructWrapper_Payload

	reflBytes, err := refl.MarshalSSZ(payload)
	if err != nil {
		t.Fatalf("reflection marshal: %v", err)
	}
	cgBytes, err := cg.MarshalSSZ(payload)
	if err != nil {
		t.Fatalf("generated marshal: %v", err)
	}
	if !bytes.Equal(reflBytes, cgBytes) {
		t.Fatalf("marshal mismatch:\n reflection %x\n codegen    %x", reflBytes, cgBytes)
	}

	reflRoot, err := refl.HashTreeRoot(payload)
	if err != nil {
		t.Fatalf("reflection hash tree root: %v", err)
	}
	cgRoot, err := cg.HashTreeRoot(payload)
	if err != nil {
		t.Fatalf("generated hash tree root: %v", err)
	}
	if reflRoot != cgRoot {
		t.Fatalf("root mismatch: reflection %x, codegen %x", reflRoot, cgRoot)
	}

	if reflSize, _ := refl.SizeSSZ(payload); reflSize != len(reflBytes) {
		t.Fatalf("reflection size %d != marshal length %d", reflSize, len(reflBytes))
	}
	if cgSize, _ := cg.SizeSSZ(payload); cgSize != len(cgBytes) {
		t.Fatalf("generated size %d != marshal length %d", cgSize, len(cgBytes))
	}

	// Buffer and stream decode must both round-trip, and both engines must
	// reach the same value.
	decoded := map[string]*TopLevelStructWrapper{}
	for _, e := range []struct {
		name string
		ds   *dynssz.DynSsz
	}{{"reflection", refl}, {"codegen", cg}} {
		buffered := new(TopLevelStructWrapper)
		if err := e.ds.UnmarshalSSZ(buffered, reflBytes); err != nil {
			t.Fatalf("%s buffer decode: %v", e.name, err)
		}
		streamed := new(TopLevelStructWrapper)
		if err := e.ds.UnmarshalSSZReader(streamed, bytes.NewReader(reflBytes), len(reflBytes)); err != nil {
			t.Fatalf("%s stream decode: %v", e.name, err)
		}
		if !reflect.DeepEqual(buffered, streamed) {
			t.Fatalf("%s buffer and stream decode disagree", e.name)
		}
		if !reflect.DeepEqual(*buffered, payload) {
			t.Fatalf("%s did not round-trip: got %+v, want %+v", e.name, *buffered, payload)
		}
		decoded[e.name] = buffered
	}
	if !reflect.DeepEqual(decoded["reflection"], decoded["codegen"]) {
		t.Fatal("engines decoded the same bytes to different values")
	}
}

// Generated methods for a type on a recursive cycle carry a nesting depth and
// refuse to descend past the configured bound.
//
// The bound exists because stack exhaustion is fatal in Go: the runtime aborts
// the process and recover() cannot contain it, so a server could not isolate
// the failure to the request that caused it. Each level costs only a handful of
// wire bytes, so a small payload can otherwise declare nesting deep enough to
// exhaust the stack.
//
// Depth counts trips round the cycle, not nesting levels: it advances where the
// emitter delegates to a child's own methods, which is the only place the
// generated code grows the stack. Inlined children are emitted into the same
// function and add no frame, and a cycle can never be inline-only -- that is
// rejected at generation time.
func TestCodegenRecursionDepthBound(t *testing.T) {
	if _, generated := any(&RecursiveNode{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}

	// RecursiveNode is Val uint64 + a Children offset, so each level costs
	// 12 bytes of fixed section plus the 4-byte offset of a one-element list.
	deepPayload := func(levels int) []byte {
		buf := make([]byte, 12)
		binary.LittleEndian.PutUint32(buf[8:12], 12)
		for range levels {
			next := make([]byte, 0, len(buf)+16)
			next = binary.LittleEndian.AppendUint64(next, 1)
			next = binary.LittleEndian.AppendUint32(next, 12)
			next = binary.LittleEndian.AppendUint32(next, 4)
			next = append(next, buf...)
			buf = next
		}
		return buf
	}

	deepValue := func(levels int) *RecursiveNode {
		node := &RecursiveNode{Val: 1}
		for range levels {
			node = &RecursiveNode{Val: 1, Children: []*RecursiveNode{node}}
		}
		return node
	}

	// Past the 1024 default, but far too shallow to exhaust a real stack: the
	// test must show the bound firing, not the process dying.
	const tooDeep = 1200

	ds := dynssz.NewDynSsz(nil)

	t.Run("decode", func(t *testing.T) {
		payload := deepPayload(tooDeep)

		t.Run("buffer", func(t *testing.T) {
			err := ds.UnmarshalSSZ(new(RecursiveNode), payload)
			if !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
				t.Fatalf("err = %v, want ErrMaxDepthExceeded", err)
			}
		})

		t.Run("stream", func(t *testing.T) {
			err := ds.UnmarshalSSZReader(new(RecursiveNode), bytes.NewReader(payload), len(payload))
			if !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
				t.Fatalf("err = %v, want ErrMaxDepthExceeded", err)
			}
		})
	})

	t.Run("encode", func(t *testing.T) {
		value := deepValue(tooDeep)

		if _, err := ds.MarshalSSZ(value); !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
			t.Errorf("MarshalSSZ err = %v, want ErrMaxDepthExceeded", err)
		}
		if _, err := ds.HashTreeRoot(value); !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
			t.Errorf("HashTreeRoot err = %v, want ErrMaxDepthExceeded", err)
		}

		var buf bytes.Buffer
		if err := ds.MarshalSSZWriter(value, &buf); !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
			t.Errorf("MarshalSSZWriter err = %v, want ErrMaxDepthExceeded", err)
		}
	})

	t.Run("mutual_cycle", func(t *testing.T) {
		// Both members of a two-type cycle carry the depth; if either were
		// left out, a call through it would restart the count.
		specs := RecursiveTree_Specs
		treeDs := dynssz.NewDynSsz(specs)

		tree := &RecursiveTree{Depth: 1}
		for range tooDeep {
			tree = &RecursiveTree{Depth: 1, Branches: []RecursiveTreeBranch{{Leaf: tree}}}
		}
		if _, err := treeDs.MarshalSSZ(tree); !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
			t.Fatalf("err = %v, want ErrMaxDepthExceeded", err)
		}
	})

	t.Run("engine_parity", func(t *testing.T) {
		// Both engines count one level per cycle member entered, so the first
		// rejected chain length must be identical — a value one engine emits
		// within the bound must never be refused by the other. Measured, not
		// assumed: the counts have diverged before without any test noticing.
		refl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
		depthErr := func(err error) bool { return errors.Is(err, sszutils.ErrMaxDepthExceeded) }

		firstFail := func(fails func(n int) bool) int {
			lo, hi := 0, 4096
			for lo < hi {
				mid := (lo + hi) / 2
				if fails(mid) {
					hi = mid
				} else {
					lo = mid + 1
				}
			}
			return lo
		}

		t.Run("self_cycle", func(t *testing.T) {
			r := firstFail(func(n int) bool { _, err := refl.MarshalSSZ(deepValue(n)); return depthErr(err) })
			c := firstFail(func(n int) bool { _, err := ds.MarshalSSZ(deepValue(n)); return depthErr(err) })
			if r != c {
				t.Fatalf("first rejected chain: reflection %d, codegen %d", r, c)
			}
		})

		t.Run("decode", func(t *testing.T) {
			r := firstFail(func(n int) bool { return depthErr(refl.UnmarshalSSZ(new(RecursiveNode), deepPayload(n))) })
			c := firstFail(func(n int) bool { return depthErr(ds.UnmarshalSSZ(new(RecursiveNode), deepPayload(n))) })
			if r != c {
				t.Fatalf("first rejected payload: reflection %d, codegen %d", r, c)
			}
		})

		t.Run("decode_stream", func(t *testing.T) {
			// The streaming decoder hands a child to the child's buffer
			// unmarshaler, and the depth goes with it.
			r := firstFail(func(n int) bool { return depthErr(refl.UnmarshalSSZ(new(RecursiveNode), deepPayload(n))) })
			c := firstFail(func(n int) bool {
				payload := deepPayload(n)
				return depthErr(ds.UnmarshalSSZReader(new(RecursiveNode), bytes.NewReader(payload), len(payload)))
			})
			if r != c {
				t.Fatalf("first rejected payload: reflection %d, codegen %d", r, c)
			}
		})

		t.Run("value_list_cycle", func(t *testing.T) {
			// The element is the recursive struct by value; the levels charged
			// per trip match the pointer-element shape.
			deepVal := func(n int) *RecursiveValNode {
				cur := &RecursiveValNode{Val: 1}
				for range n {
					cur = &RecursiveValNode{Val: 1, Kids: []RecursiveValNode{*cur}}
				}
				return cur
			}
			r := firstFail(func(n int) bool { _, err := refl.MarshalSSZ(deepVal(n)); return depthErr(err) })
			c := firstFail(func(n int) bool { _, err := ds.MarshalSSZ(deepVal(n)); return depthErr(err) })
			if r != c {
				t.Fatalf("first rejected chain: reflection %d, codegen %d", r, c)
			}
		})

		t.Run("overlapping_cycles", func(t *testing.T) {
			// Every member of two cycles that share a type charges a level in
			// both engines, so a trip A -> C -> B -> A costs three.
			deepVal := func(n int) *RecursiveOverlapA {
				cur := &RecursiveOverlapA{}
				for range n {
					cur = &RecursiveOverlapA{C: []RecursiveOverlapC{{B: []RecursiveOverlapB{{A: []RecursiveOverlapA{*cur}}}}}}
				}
				return cur
			}
			r := firstFail(func(n int) bool { _, err := refl.MarshalSSZ(deepVal(n)); return depthErr(err) })
			c := firstFail(func(n int) bool { _, err := ds.MarshalSSZ(deepVal(n)); return depthErr(err) })
			if r != c {
				t.Fatalf("first rejected chain: reflection %d, codegen %d", r, c)
			}
			if r == 0 || r > 4096/3+1 {
				t.Fatalf("first rejected chain %d does not charge every member", r)
			}
		})

		t.Run("value_root_walk", func(t *testing.T) {
			// The same value walked from a value root instead of a pointer root
			// is charged identically: the outermost value costs nothing in
			// either engine.
			deepVal := func(n int) RecursiveNode {
				cur := RecursiveNode{Val: 1}
				for range n {
					cur = RecursiveNode{Val: 1, Children: []*RecursiveNode{{Val: cur.Val, Children: cur.Children}}}
				}
				return cur
			}
			r := firstFail(func(n int) bool { _, err := refl.MarshalSSZ(deepVal(n)); return depthErr(err) })
			c := firstFail(func(n int) bool { _, err := ds.MarshalSSZ(deepVal(n)); return depthErr(err) })
			if r != c {
				t.Fatalf("first rejected chain: reflection %d, codegen %d", r, c)
			}
		})

		t.Run("optional_cycle", func(t *testing.T) {
			// A cycle closing through an optional edge charges the same levels
			// in both engines, like the list edge.
			extRefl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation(), dynssz.WithExtendedTypes())
			extDs := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
			deepOpt := func(n int) *RecursiveOptNode {
				cur := &RecursiveOptNode{Val: 1}
				for range n {
					cur = &RecursiveOptNode{Val: 1, Next: cur}
				}
				return cur
			}
			r := firstFail(func(n int) bool { _, err := extRefl.MarshalSSZ(deepOpt(n)); return depthErr(err) })
			c := firstFail(func(n int) bool { _, err := extDs.MarshalSSZ(deepOpt(n)); return depthErr(err) })
			if r != c {
				t.Fatalf("first rejected chain: reflection %d, codegen %d", r, c)
			}
		})

		t.Run("inline_member_cycle", func(t *testing.T) {
			// The cycle member without generated methods is inlined into the
			// holder's code; the level it counts must be charged there too, or
			// the generated engine would accept deeper values than reflection.
			deepInline := func(n int) *RecursiveInlineHolder {
				cur := &RecursiveInlineHolder{Val: 1}
				for range n {
					cur = &RecursiveInlineHolder{Val: 1, Next: RecursiveInlineMember{Links: []*RecursiveInlineHolder{cur}}}
				}
				return cur
			}
			r := firstFail(func(n int) bool { _, err := refl.MarshalSSZ(deepInline(n)); return depthErr(err) })
			c := firstFail(func(n int) bool { _, err := ds.MarshalSSZ(deepInline(n)); return depthErr(err) })
			if r != c {
				t.Fatalf("first rejected chain: reflection %d, codegen %d", r, c)
			}
		})
	})

	t.Run("within_bound_still_works", func(t *testing.T) {
		// The bound is a limit, not a rejection of recursive types: a value
		// inside it must round-trip, and match the reflection engine.
		value := deepValue(8)

		encoded, err := ds.MarshalSSZ(value)
		if err != nil {
			t.Fatalf("marshal a value within the bound: %v", err)
		}

		decoded := new(RecursiveNode)
		if decodeErr := ds.UnmarshalSSZ(decoded, encoded); decodeErr != nil {
			t.Fatalf("decode a value within the bound: %v", decodeErr)
		}
		reencoded, err := ds.MarshalSSZ(decoded)
		if err != nil {
			t.Fatalf("re-marshal: %v", err)
		}
		if !bytes.Equal(encoded, reencoded) {
			t.Fatal("a value within the bound did not round-trip")
		}

		refl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
		reflEncoded, err := refl.MarshalSSZ(value)
		if err != nil {
			t.Fatalf("reflection marshal: %v", err)
		}
		if !bytes.Equal(encoded, reflEncoded) {
			t.Fatal("generated and reflection encodings differ")
		}

		cgRoot, err := ds.HashTreeRoot(value)
		if err != nil {
			t.Fatalf("generated root: %v", err)
		}
		reflRoot, err := refl.HashTreeRoot(value)
		if err != nil {
			t.Fatalf("reflection root: %v", err)
		}
		if cgRoot != reflRoot {
			t.Fatalf("root mismatch: generated %x, reflection %x", cgRoot, reflRoot)
		}
	})
}

// A recursive type generated with a view analyzes and carries the depth bound
// through its view methods.
//
// Building a view means building the data type against a schema type, which is
// not a cacheable build, so the parser's cycle detection has to cover the
// hinted build path as well. Without that it never recognised the cycle and the
// generator itself died with a stack overflow.
func TestCodegenRecursiveViewDepthBound(t *testing.T) {
	if _, generated := any(&RecursiveViewNode{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}

	ds := dynssz.NewDynSsz(nil)

	t.Run("view_round_trips", func(t *testing.T) {
		payload := RecursiveViewNode_Payload

		encoded, err := ds.MarshalSSZ(&payload, dynssz.WithViewDescriptor((*RecursiveViewNode_View1)(nil)))
		if err != nil {
			t.Fatalf("marshal through the view: %v", err)
		}

		decoded := new(RecursiveViewNode)
		if err := ds.UnmarshalSSZ(decoded, encoded, dynssz.WithViewDescriptor((*RecursiveViewNode_View1)(nil))); err != nil {
			t.Fatalf("decode through the view: %v", err)
		}
		if decoded.Val != payload.Val || len(decoded.Children) != len(payload.Children) {
			t.Fatalf("view round-trip changed the value: %+v", decoded)
		}
	})

	t.Run("view_bounds_depth", func(t *testing.T) {
		// The view caps children at 2, so a chain of single children is a legal
		// value for it; nesting past the bound must error rather than abort.
		const tooDeep = 1200
		node := &RecursiveViewNode{Val: 1}
		for range tooDeep {
			node = &RecursiveViewNode{Val: 1, Children: []*RecursiveViewNode{node}}
		}

		_, err := ds.MarshalSSZ(node, dynssz.WithViewDescriptor((*RecursiveViewNode_View1)(nil)))
		if !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
			t.Fatalf("err = %v, want ErrMaxDepthExceeded", err)
		}
	})
}

// A list with no declared limit mixes in its length in generated code too, so
// the two engines agree and the root identifies the value.
//
// SSZ has no root for such a list -- List[T, N] needs N to merkleize -- and it
// used to be merkleized as a vector with no mixin, which made the root blind to
// the length: values differing only by trailing zeros shared a root.
// The offset table declares how many elements follow, but only the region can
// prove their bodies exist, so a count the remaining bytes cannot cover is
// rejected before it sizes a slice. The bound is the element's fixed section,
// which here resolves from a spec value: the generator sees 12 bytes per
// element (ssz-size:"4"), the SHRUNK_SIZE preset makes it 6, and a bound baked
// in as a constant would reject the valid encoding of the smaller one.
func TestCodegenSpecShrunkElementRegionBound(t *testing.T) {
	if _, generated := any(&SpecShrunkList{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}

	ds := dynssz.NewDynSsz(SpecShrunkList_Specs)

	// Four elements, each the 6-byte minimum: the region holds them exactly, so
	// this is the encoding a constant bound of 12 rejected.
	valid, err := ds.MarshalSSZ(&SpecShrunkList_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out SpecShrunkList
	if err := ds.UnmarshalSSZ(&out, valid); err != nil {
		t.Fatalf("a region holding exactly its elements must decode: %v", err)
	}
	if len(out.Items) != len(SpecShrunkList_Payload.Items) {
		t.Fatalf("decoded %d items, want %d", len(out.Items), len(SpecShrunkList_Payload.Items))
	}

	// Same declared count, region cut to 8 body bytes: 4 elements of 6 bytes do
	// not fit, and the count must be refused rather than sized into a slice.
	const declared = 4
	const tableBytes = declared * 4
	short := make([]byte, 4+tableBytes+8)
	binary.LittleEndian.PutUint32(short, 4)
	for i := range declared {
		binary.LittleEndian.PutUint32(short[4+i*4:], tableBytes)
	}

	shortErr := ds.UnmarshalSSZ(new(SpecShrunkList), short)
	if !errors.Is(shortErr, sszutils.ErrOffset) || !strings.Contains(shortErr.Error(), "elements of at least 6 bytes") {
		t.Fatalf("err = %v, want the region bound to reject 4 elements of 6 bytes", shortErr)
	}
}

// A list element that is itself a vector of dynamic entries costs one offset
// per entry plus each entry's own fixed section, and the vector's length comes
// from a spec value. Reading that length as a byte count -- it is an element
// count -- would bound the region twelve times too loosely here.
func TestCodegenSpecVecElementRegionBound(t *testing.T) {
	if _, generated := any(&SpecVecList{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}

	ds := dynssz.NewDynSsz(SpecShrunkList_Specs)

	valid, err := ds.MarshalSSZ(&SpecVecList_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out SpecVecList
	if err = ds.UnmarshalSSZ(&out, valid); err != nil {
		t.Fatalf("the payload's own encoding must decode: %v", err)
	}
	if len(out.Items) != len(SpecVecList_Payload.Items) {
		t.Fatalf("decoded %d items, want %d", len(out.Items), len(SpecVecList_Payload.Items))
	}

	// VEC_COUNT resolves to 3, so an element is 3*(4+4) = 24 bytes at minimum.
	// Three of them need 72 bytes; the region offers 24.
	const declared = 3
	const tableBytes = declared * 4
	short := make([]byte, 4+tableBytes+24)
	binary.LittleEndian.PutUint32(short, 4)
	for i := range declared {
		binary.LittleEndian.PutUint32(short[4+i*4:], tableBytes)
	}

	err = ds.UnmarshalSSZ(new(SpecVecList), short)
	if !errors.Is(err, sszutils.ErrOffset) || !strings.Contains(err.Error(), "elements of at least 24 bytes") {
		t.Fatalf("err = %v, want the region bound to reject 3 elements of 24 bytes", err)
	}
}

// Streaming writes bytes as it produces them, so a value that fails partway
// through leaves part of its encoding on the writer. How much depends on the
// value, the buffer size, and whether the type has generated code -- the
// reflection path happens to reject this one before writing, because it sizes
// the value first. Neither is a guarantee, which is what the documentation
// says.
//
// What a caller can rely on is the buffer path: it returns the error and no
// bytes, so nothing partial can reach a peer.
func TestCodegenStreamingMayWritePartialOutput(t *testing.T) {
	if _, generated := any(&SimpleTypes1{}).(sszutils.DynamicEncoder); !generated {
		t.Skip("no generated code present")
	}

	invalid := SimpleTypes1_Payload
	invalid.Str = "far longer than its ssz-max of 8"

	for _, tc := range []struct {
		name string
		opts []dynssz.DynSszOption
	}{
		{"generated", []dynssz.DynSszOption{dynssz.WithStreamWriterBufferSize(64)}},
		{"reflection", []dynssz.DynSszOption{dynssz.WithStreamWriterBufferSize(64), dynssz.WithNoFastSsz(), dynssz.WithNoDelegation()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := dynssz.NewDynSsz(nil, tc.opts...)

			// The buffer path is all-or-nothing.
			encoded, err := ds.MarshalSSZ(&invalid)
			if err == nil {
				t.Fatal("marshal accepted an over-long string")
			}
			if len(encoded) != 0 {
				t.Errorf("the buffer path returned %d bytes alongside its error", len(encoded))
			}

			// The streaming path reports the same failure; how many bytes
			// reached the writer is not part of the contract.
			var written bytes.Buffer
			if err := ds.MarshalSSZWriter(&invalid, &written); err == nil {
				t.Fatal("streaming accepted an over-long string")
			}
			t.Logf("%d bytes reached the writer before the error", written.Len())
		})
	}
}

// SizeSSZ is exact for a value that encodes, and that is the guarantee callers
// pre-allocate against. For a value that does not encode it means nothing: the
// generated sizer returns a bare int, so it reports 0 where reflection reports
// an error. Marshaling is what rejects such a value, in both engines.
func TestCodegenSizeIsExactForEncodableValues(t *testing.T) {
	if _, generated := any(&UnionSamePkgVariant{}).(sszutils.DynamicSizer); !generated {
		t.Skip("no generated code present")
	}

	engines := []struct {
		name string
		ds   *dynssz.DynSsz
	}{
		{"generated", dynssz.NewDynSsz(nil)},
		{"reflection", dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())},
	}

	valid := UnionSamePkgVariant{}
	valid.U.Variant = 1
	valid.U.Data = uint64(42)

	for _, engine := range engines {
		t.Run("exact/"+engine.name, func(t *testing.T) {
			size, err := engine.ds.SizeSSZ(&valid)
			if err != nil {
				t.Fatalf("size: %v", err)
			}
			encoded, err := engine.ds.MarshalSSZ(&valid)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if size != len(encoded) {
				t.Errorf("size %d does not match the %d bytes encoded", size, len(encoded))
			}
		})
	}

	// A selector with no variant behind it cannot be encoded. Sizing it is not
	// what says so -- marshaling is, in both engines.
	invalid := UnionSamePkgVariant{}
	invalid.U.Variant = 99
	invalid.U.Data = uint32(1)

	for _, engine := range engines {
		t.Run("rejected at marshal/"+engine.name, func(t *testing.T) {
			if _, err := engine.ds.MarshalSSZ(&invalid); err == nil {
				t.Error("marshal accepted a value with no such variant")
			}
		})
	}
}

// without-dynamic-expressions emits buffer methods that bake the static tag
// values and take no spec set, so they are only correct for the defaults. The
// streaming methods keep resolving from the spec set, because there is no
// expression-less streaming form -- an Encoder method is always handed a
// DynSsz.
//
// The two therefore disagree by construction when the specs are not the
// defaults, and it is the entrypoint that keeps that from mattering: it must
// not serve a value from the spec-independent methods to a spec-laden DynSsz.
func TestCodegenWithoutDynamicExpressionsRouting(t *testing.T) {
	// Held through the interface: without generated code the method does not
	// exist, so naming it directly would not compile.
	sizer, generated := any(&NoDynExprTypes_Payload).(interface{ SizeSSZ() int })
	if !generated {
		t.Skip("no generated code present")
	}

	specs := map[string]any{
		"VEC8_SIZE": uint64(6), "VEC32_SIZE": uint64(4), "BITVEC_SIZE": uint64(8),
		"LST8_MAX": uint64(4), "LST32_MAX": uint64(4), "BITLST_MAX": uint64(16), "STR_MAX": uint64(8),
	}
	payload := &NoDynExprTypes_Payload

	// The generated buffer method knows only the static values.
	baked := sizer.SizeSSZ()

	refl := dynssz.NewDynSsz(specs, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
	want, err := refl.SizeSSZ(payload)
	if err != nil {
		t.Fatalf("reflection size: %v", err)
	}
	if baked == want {
		t.Skip("the chosen spec values do not differ from the static ones")
	}

	ds := dynssz.NewDynSsz(specs)
	got, err := ds.SizeSSZ(payload)
	if err != nil {
		t.Fatalf("routed size: %v", err)
	}
	if got != want {
		t.Errorf("entrypoint sized %d, want %d: it used a method that bakes the static values", got, want)
	}

	encoded, err := ds.MarshalSSZ(payload)
	if err != nil {
		t.Fatalf("routed marshal: %v", err)
	}
	if len(encoded) != want {
		t.Errorf("entrypoint encoded %d bytes, want %d", len(encoded), want)
	}
}

// Static generation over packed wrapper elements: the generated wrapper is
// reached through its static hash method and the dynamic-only wrapper is
// inlined, and the root equals the plain twin's.
func TestCodegenWithoutDynamicExpressionsPackedWrappers(t *testing.T) {
	generated, ok := any(&NoDynWrappedHolder_Payload).(interface{ HashTreeRoot() ([32]byte, error) })
	if !ok {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)

	plainRoot, err := ds.HashTreeRoot(&NoDynWrappedPlain_Payload)
	if err != nil {
		t.Fatalf("hash plain twin: %v", err)
	}
	genRoot, err := generated.HashTreeRoot()
	if err != nil {
		t.Fatalf("generated hash: %v", err)
	}
	if genRoot != plainRoot {
		t.Fatalf("generated root %x != plain twin root %x", genRoot, plainRoot)
	}
	tree, err := ds.GetTree(&NoDynWrappedHolder_Payload)
	if err != nil {
		t.Fatalf("tree holder: %v", err)
	}
	if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, plainRoot[:]) {
		t.Fatalf("tree root %x != root %x", treeRoot, plainRoot)
	}

	for i := range 11 {
		mutated := NoDynWrappedHolder_Payload
		mutated.L = append([]NoDynWrapped(nil), mutated.L...)
		mutated.DL = append([]NoDynWrappedDyn(nil), mutated.DL...)
		switch {
		case i < 3:
			mutated.L[i].Data = 0xff
		case i < 7:
			mutated.V[i-3].Data = 0xff
		case i == 7:
			mutated.F.Data = 0xff
		case i < 10:
			mutated.DL[i-8].Data = 0xff
		default:
			mutated.DF.Data = 0xff
		}
		mutatedRoot, mutateErr := ds.HashTreeRoot(&mutated)
		if mutateErr != nil {
			t.Fatalf("hash mutated value %d: %v", i, mutateErr)
		}
		if mutatedRoot == plainRoot {
			t.Errorf("value %d does not reach the root", i)
		}
	}
}

// Static generation reaches a custom type through its static methods whether
// or not it also carries the spec-aware ones, on the buffer and the stream
// paths, and the result matches reflection.
func TestCodegenWithoutDynamicExpressionsCustomTypes(t *testing.T) {
	if _, generated := any(&NoDynCustomHolder_Payload).(interface{ SizeSSZ() int }); !generated {
		t.Skip("no generated code present")
	}
	testCodegenPayloadByReflection(t, NoDynCustomHolder_Payload, nil)
}

// Decoding reuses what the target already holds: a slice that fits keeps its
// backing array, and a non-nil pointer is decoded into rather than replaced.
// Both engines do this, in both positions -- a struct field and a slice
// element -- and the decoded value is the same either way.
func TestCodegenDecodeReusesTargetPointers(t *testing.T) {
	if _, generated := any(&SimpleTypes2{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}

	source := SimpleTypes2{F1: 7, F2: []*SimpleTypes2_C1{
		{F1: []uint16{1, 2, 3, 4}}, {F1: []uint16{5, 6, 7, 8}},
		{F1: []uint16{9, 10, 11, 12}}, {F1: []uint16{13, 14, 15, 16}},
	}}

	for _, tc := range []struct {
		name string
		opts []dynssz.DynSszOption
	}{
		{"generated", nil},
		{"reflection", []dynssz.DynSszOption{dynssz.WithNoFastSsz(), dynssz.WithNoDelegation()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := dynssz.NewDynSsz(nil, tc.opts...)
			encoded, err := ds.MarshalSSZ(&source)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			// A target already holding elements, with a reference kept to one.
			target := &SimpleTypes2{F2: []*SimpleTypes2_C1{
				{F1: []uint16{99, 99, 99, 99}}, {F1: []uint16{99, 99, 99, 99}},
				{F1: []uint16{99, 99, 99, 99}}, {F1: []uint16{99, 99, 99, 99}},
			}}
			held := target.F2[0]

			if err = ds.UnmarshalSSZ(target, encoded); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			if target.F2[0] != held {
				t.Errorf("element pointer was replaced instead of reused")
			}
			if held.F1[0] != 1 {
				t.Errorf("reused element holds %d, want the decoded value 1", held.F1[0])
			}

			// Reuse must keep allocations, not data: the result has to match a
			// decode into an empty target.
			fresh := new(SimpleTypes2)
			if err = ds.UnmarshalSSZ(fresh, encoded); err != nil {
				t.Fatalf("unmarshal into a fresh target: %v", err)
			}
			reusedBytes, err := ds.MarshalSSZ(target)
			if err != nil {
				t.Fatalf("re-marshal reused: %v", err)
			}
			freshBytes, err := ds.MarshalSSZ(fresh)
			if err != nil {
				t.Fatalf("re-marshal fresh: %v", err)
			}
			if !bytes.Equal(reusedBytes, freshBytes) {
				t.Errorf("decoding into a populated target gave a different value than into an empty one")
			}
		})
	}
}

// A Go array's SSZ length comes from the resolved dynssz-size. The static
// ssz-size is only the fallback for an unresolved expression, so a spec value
// above it is legitimate and the array -- which may be larger still -- is what
// bounds it. The generated code used to bound and iterate by the static value,
// so a preset that resolved higher was rejected outright while reflection
// encoded it.
func TestCodegenSpecSizedArrayUsesResolvedLength(t *testing.T) {
	if _, generated := any(&VecSpecLen{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}

	for _, tc := range []struct {
		name string
		size uint64
		want int // serialized bytes: size*8 for V plus size for B
	}{
		{"above the static fallback", 8, 8*8 + 8},
		{"at the static fallback", 4, 4*8 + 4},
		{"below the static fallback", 2, 2*8 + 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			specs := map[string]any{"VECSPEC_LEN": tc.size}
			testCodegenPayloadByReflection(t, VecSpecLen_Payload, specs)

			ds := dynssz.NewDynSsz(specs)
			encoded, err := ds.MarshalSSZ(&VecSpecLen_Payload)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if len(encoded) != tc.want {
				t.Errorf("encoded %d bytes, want %d", len(encoded), tc.want)
			}
		})
	}

	// The backing array is the real bound, and exceeding it is still refused --
	// by both engines, since neither can read past the array.
	tooBig := map[string]any{"VECSPEC_LEN": 9}
	for _, tc := range []struct {
		name string
		ds   *dynssz.DynSsz
	}{
		{"generated", dynssz.NewDynSsz(tooBig)},
		{"reflection", dynssz.NewDynSsz(tooBig, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())},
	} {
		t.Run("beyond the array/"+tc.name, func(t *testing.T) {
			if _, err := tc.ds.MarshalSSZ(&VecSpecLen_Payload); !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Errorf("err = %v, want ErrInvalidConstraint", err)
			}
		})
	}
}

// A type wrapper is transparent to SSZ, so a list of wrappers around a basic
// value describes the same type as the plain list and must produce the same
// root. It used to merkleize one chunk per element rather than under the packed
// chunk count, so the two disagreed at every length -- in both engines, which
// agreed with each other and with neither the spec nor any other implementation.
func TestCodegenWrappedElementListRoot(t *testing.T) {
	if _, generated := any(&WrappedElemLists{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	for _, tc := range []struct {
		name string
		opts []dynssz.DynSszOption
	}{
		{"generated", nil},
		{"reflection", []dynssz.DynSszOption{dynssz.WithNoFastSsz(), dynssz.WithNoDelegation()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := dynssz.NewDynSsz(nil, tc.opts...)

			wrapped, err := ds.HashTreeRoot(&WrappedElemLists_Payload)
			if err != nil {
				t.Fatalf("wrapped: %v", err)
			}
			plain, err := ds.HashTreeRoot(&PlainElemLists_Payload)
			if err != nil {
				t.Fatalf("plain: %v", err)
			}
			if wrapped != plain {
				t.Errorf("wrapped root %x differs from plain %x", wrapped, plain)
			}

			// The wrappers are transparent on the wire too, so the same bytes
			// have to come out.
			wrappedBytes, err := ds.MarshalSSZ(&WrappedElemLists_Payload)
			if err != nil {
				t.Fatalf("marshal wrapped: %v", err)
			}
			plainBytes, err := ds.MarshalSSZ(&PlainElemLists_Payload)
			if err != nil {
				t.Fatalf("marshal plain: %v", err)
			}
			if !bytes.Equal(wrappedBytes, plainBytes) {
				t.Errorf("wrapped encoding %x differs from plain %x", wrappedBytes, plainBytes)
			}
		})
	}
}

// A view's data type carries no tags because its layout lives in the view
// schema, so every list on it looks limit-less. That must not make the type
// unanalyzable: the limit exists, it is just written on the view. Hashing
// through the view works, hashing the bare data type does not.
func TestCodegenViewDataTypeNeedsNoLimits(t *testing.T) {
	if _, generated := any(&ViewTypes5_Base{}).(sszutils.DynamicViewHashRoot); !generated {
		t.Skip("no generated code present")
	}

	view := (*ViewTypes5_View1)(nil)
	cg := dynssz.NewDynSsz(nil)
	refl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())

	cgRoot, err := cg.HashTreeRoot(&ViewTypes5_Payload, dynssz.WithViewDescriptor(view))
	if err != nil {
		t.Fatalf("generated root through the view: %v", err)
	}
	reflRoot, err := refl.HashTreeRoot(&ViewTypes5_Payload, dynssz.WithViewDescriptor(view))
	if err != nil {
		t.Fatalf("reflection root through the view: %v", err)
	}
	if cgRoot != reflRoot {
		t.Fatalf("generated root %x differs from reflection %x", cgRoot, reflRoot)
	}

	// The view's limits are what make the root defined, so the same value has no
	// root without it -- and the error says where to look.
	_, err = refl.HashTreeRoot(&ViewTypes5_Payload)
	if !errors.Is(err, sszutils.ErrExtendedTypeDisabled) {
		t.Fatalf("err = %v, want ErrExtendedTypeDisabled", err)
	}
	if !strings.Contains(err.Error(), "through its view") {
		t.Errorf("error %q does not point at the view", err)
	}

	// Serialization never needs a limit, so the data type round-trips on its own.
	encoded, err := refl.MarshalSSZ(&ViewTypes5_Payload)
	if err != nil {
		t.Fatalf("marshal without a view: %v", err)
	}
	decoded := new(ViewTypes5_Base)
	if err := refl.UnmarshalSSZ(decoded, encoded); err != nil {
		t.Fatalf("unmarshal without a view: %v", err)
	}
	if len(decoded.F2) != len(ViewTypes5_Payload.F2) {
		t.Fatalf("decoded %d elements, want %d", len(decoded.F2), len(ViewTypes5_Payload.F2))
	}
}

// A limit-less bitlist derives its merkleization limit from the value rather
// than the type, so the two engines have to derive it identically -- and the
// root still has to commit to the bit length, or bitlists differing only in
// their terminator position would collide.
func TestCodegenLimitlessBitlistRootMatchesReflection(t *testing.T) {
	if _, generated := any(&UnboundedBitlist{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	// A limit-less bitlist has no SSZ root, so hashing one is an extension.
	cg := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
	refl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation(), dynssz.WithExtendedTypes())

	// Terminator bit at a different position each time, so every value is a
	// distinct bitlist rather than the same bits re-padded.
	values := [][]byte{{0x01}, {0x02}, {0x03}, {0x0f}, {0xff, 0x01}, {0x00, 0x02}}

	roots := map[[32]byte][]string{}
	for _, v := range values {
		payload := UnboundedBitlist{B: v}

		cgRoot, err := cg.HashTreeRoot(payload)
		if err != nil {
			t.Fatalf("%x generated root: %v", v, err)
		}
		reflRoot, err := refl.HashTreeRoot(payload)
		if err != nil {
			t.Fatalf("%x reflection root: %v", v, err)
		}
		if cgRoot != reflRoot {
			t.Fatalf("%x: generated root %x differs from reflection %x", v, cgRoot, reflRoot)
		}
		roots[cgRoot] = append(roots[cgRoot], fmt.Sprintf("%x", v))
	}

	for _, colliding := range roots {
		if len(colliding) > 1 {
			t.Errorf("distinct bitlists share a root: %v", colliding)
		}
	}

	// Without extended types the root has no definition, so it is refused
	// rather than silently derived.
	plain := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
	if _, err := plain.HashTreeRoot(UnboundedBitlist_Payload); !errors.Is(err, sszutils.ErrExtendedTypeDisabled) {
		t.Fatalf("err = %v, want ErrExtendedTypeDisabled", err)
	}
}

func TestCodegenLimitlessListRootCommitsToLength(t *testing.T) {
	if _, generated := any(&ZeroMaxList{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	// A limit-less list has no SSZ root, so hashing one is an extension.
	cg := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
	refl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation(), dynssz.WithExtendedTypes())

	values := [][]uint64{{}, {1}, {1, 0}, {1, 0, 0, 0}, {1, 2}, {1, 2, 0, 0}}

	roots := map[[32]byte][]string{}
	for _, v := range values {
		payload := ZeroMaxList{X: v}

		cgRoot, err := cg.HashTreeRoot(payload)
		if err != nil {
			t.Fatalf("%v generated root: %v", v, err)
		}
		reflRoot, err := refl.HashTreeRoot(payload)
		if err != nil {
			t.Fatalf("%v reflection root: %v", v, err)
		}
		if cgRoot != reflRoot {
			t.Fatalf("%v: generated root %x differs from reflection %x", v, cgRoot, reflRoot)
		}
		roots[cgRoot] = append(roots[cgRoot], fmt.Sprint(v))
	}

	for _, colliding := range roots {
		if len(colliding) > 1 {
			t.Errorf("distinct values share a root: %v", colliding)
		}
	}
}

// A slice standing in for a fixed vector may hold fewer elements than the
// vector: the ones it does not hold are the zeros the vector is defined to
// contain. That is what lets a zero value encode at all -- an empty slice in a
// vector field is the all-zero vector, not a missing one. Holding more than the
// vector's length is rejected instead, since encoding it would drop data.
//
// Both engines have to agree byte for byte, or a value would encode differently
// depending on whether its type had generated methods.
func TestVectorSliceShorterThanItsLength(t *testing.T) {
	ds := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())

	// Held through the interface: without generated code the method does not
	// exist, so naming it directly would not compile.
	type fastsszMarshaler interface {
		MarshalSSZTo(buf []byte) ([]byte, error)
		HashTreeRoot() ([32]byte, error)
	}

	marshalBoth := func(t *testing.T, value *SimpleTypes1) ([]byte, error) {
		t.Helper()

		encoded, err := ds.MarshalSSZ(value)
		generated, hasMethods := any(value).(fastsszMarshaler)
		if !hasMethods {
			return encoded, err
		}

		fromCode, codeErr := generated.MarshalSSZTo(nil)
		if (err == nil) != (codeErr == nil) {
			t.Fatalf("reflection err = %v, generated err = %v", err, codeErr)
		}
		if err == nil && !bytes.Equal(encoded, fromCode) {
			t.Fatalf("reflection encoded %x, generated %x", encoded, fromCode)
		}
		if err == nil {
			root, rootErr := ds.HashTreeRoot(value)
			codeRoot, codeRootErr := generated.HashTreeRoot()
			if rootErr != nil || codeRootErr != nil {
				t.Fatalf("hash tree root: %v / %v", rootErr, codeRootErr)
			}
			if root != codeRoot {
				t.Fatalf("reflection root %x, generated root %x", root, codeRoot)
			}
		}

		return encoded, err
	}

	// A zero value has an empty slice in every vector field and must encode.
	zero := SimpleTypes1{}
	encodedZero, err := marshalBoth(t, &zero)
	if err != nil {
		t.Fatalf("a zero value must encode: %v", err)
	}

	// Vec8 is ssz-size:"4"; two elements leave two zeros.
	short := SimpleTypes1{Vec8: []uint8{1, 2}}
	encodedShort, err := marshalBoth(t, &short)
	if err != nil {
		t.Fatalf("a short vector slice must encode: %v", err)
	}

	// Padding is what the spelled-out zeros would have produced.
	padded := SimpleTypes1{Vec8: []uint8{1, 2, 0, 0}}
	encodedPadded, err := marshalBoth(t, &padded)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	if !bytes.Equal(encodedShort, encodedPadded) {
		t.Errorf("short slice encoded %x, want the padded %x", encodedShort, encodedPadded)
	}
	if len(encodedZero) != len(encodedPadded) {
		t.Errorf("zero value encoded %d bytes, want the fixed %d", len(encodedZero), len(encodedPadded))
	}

	// More elements than the vector holds would have to be dropped.
	long := SimpleTypes1{Vec8: []uint8{1, 2, 3, 4, 5}}
	if _, err := marshalBoth(t, &long); !errors.Is(err, sszutils.ErrVectorLength) {
		t.Errorf("err = %v, want ErrVectorLength", err)
	}
}

// A slice-backed vector of optional or optional-list elements shorter than its
// length pads with absent optionals: the value encodes and hashes like the one
// that spells the nil elements out, on both engines, and its root survives an
// encode and decode.
func TestOptionalVectorSliceShorterThanItsLength(t *testing.T) {
	reflDs := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes(), dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
	codeDs := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())

	one, zero := uint32(1), uint32(0)
	cases := []struct {
		name    string
		value   *OptionalVectorPadding
		full    *OptionalVectorPadding
		present *OptionalVectorPadding
	}{
		{
			name:  "empty",
			value: &OptionalVectorPadding{},
			full: &OptionalVectorPadding{
				Opt:     []*uint32{nil, nil, nil},
				OptList: []*uint32{nil, nil, nil},
			},
			present: &OptionalVectorPadding{
				Opt:     []*uint32{&zero, &zero, &zero},
				OptList: []*uint32{&zero, &zero, &zero},
			},
		},
		{
			name:  "partial",
			value: &OptionalVectorPadding{Opt: []*uint32{&one}, OptList: []*uint32{&one}},
			full: &OptionalVectorPadding{
				Opt:     []*uint32{&one, nil, nil},
				OptList: []*uint32{&one, nil, nil},
			},
			present: &OptionalVectorPadding{
				Opt:     []*uint32{&one, &zero, &zero},
				OptList: []*uint32{&one, &zero, &zero},
			},
		},
		{
			name:  "nil root",
			value: nil,
			full: &OptionalVectorPadding{
				Opt:     []*uint32{nil, nil, nil},
				OptList: []*uint32{nil, nil, nil},
			},
			present: &OptionalVectorPadding{
				Opt:     []*uint32{&zero, &zero, &zero},
				OptList: []*uint32{&zero, &zero, &zero},
			},
		},
	}

	engines := []struct {
		name string
		ds   *dynssz.DynSsz
	}{
		{"reflection", reflDs},
		{"generated", codeDs},
	}

	for _, tc := range cases {
		for _, engine := range engines {
			t.Run(tc.name+"/"+engine.name, func(t *testing.T) {
				ds := engine.ds

				want, err := ds.MarshalSSZ(tc.full)
				if err != nil {
					t.Fatalf("MarshalSSZ of the spelled-out value: %v", err)
				}
				wantRoot, err := ds.HashTreeRoot(tc.full)
				if err != nil {
					t.Fatalf("HashTreeRoot of the spelled-out value: %v", err)
				}
				presentRoot, err := ds.HashTreeRoot(tc.present)
				if err != nil {
					t.Fatalf("HashTreeRoot of present zeros: %v", err)
				}
				if wantRoot == presentRoot {
					t.Fatalf("absent and present zero elements share the root %x", wantRoot)
				}

				encoded, err := ds.MarshalSSZ(tc.value)
				if err != nil {
					t.Fatalf("MarshalSSZ: %v", err)
				}
				if !bytes.Equal(encoded, want) {
					t.Errorf("encoded %x, want the absent padding %x", encoded, want)
				}
				size, err := ds.SizeSSZ(tc.value)
				if err != nil {
					t.Fatalf("SizeSSZ: %v", err)
				}
				if size != len(want) {
					t.Errorf("SizeSSZ = %d, want %d", size, len(want))
				}
				var stream bytes.Buffer
				if err = ds.MarshalSSZWriter(tc.value, &stream); err != nil {
					t.Fatalf("MarshalSSZWriter: %v", err)
				}
				if !bytes.Equal(stream.Bytes(), want) {
					t.Errorf("stream encoded %x, want %x", stream.Bytes(), want)
				}

				root, err := ds.HashTreeRoot(tc.value)
				if err != nil {
					t.Fatalf("HashTreeRoot: %v", err)
				}
				if root != wantRoot {
					t.Errorf("root %x, want the absent padding root %x", root, wantRoot)
				}

				decoded := new(OptionalVectorPadding)
				if err = ds.UnmarshalSSZ(decoded, encoded); err != nil {
					t.Fatalf("UnmarshalSSZ: %v", err)
				}
				decodedRoot, err := ds.HashTreeRoot(decoded)
				if err != nil {
					t.Fatalf("HashTreeRoot of the decoded value: %v", err)
				}
				if decodedRoot != root {
					t.Errorf("decoded value root %x, want %x", decodedRoot, root)
				}
			})
		}
	}
}

// TestCodegenDynSizeVectorNoStatic is a regression test for a codegen parser
// bug: a slice sized purely by a dynssz-size expression (no static ssz-size
// fallback) was classified as a variable List instead of a Vector. The
// reflection typecache resolves the expression to a concrete size at
// descriptor-build time and correctly treats such a slice as Vector[T, N]; the
// codegen parser, which has no spec values at generation time, keyed the
// vector/list decision on the static size alone (0 here) and emitted a
// variable-list encoding — a 4-byte offset header plus contents, ignoring the
// spec entirely (MarshalSSZDyn dropped its DynamicSpecs argument). That diverged
// from reflection and the SSZ spec on size, serialization and hash tree root.
//
// The differential leg (reflection vs codegen) catches the divergence; the
// golden serializations and roots — cross-checked against ethereum/remerkleable
// (Container{V: Vector[uint16,N], AV: Vector[Vector[uint16,N],2]}) — guard
// against a future regression that made both engines agree on the wrong
// (variable-list) encoding.
func TestCodegenDynSizeVectorNoStatic(t *testing.T) {
	cases := []struct {
		name string
		n    int
		len  uint64
		ser  string
		root string
	}{
		{
			name: "mainnet",
			n:    3,
			len:  3,
			ser:  "010002000300010002000300650066006700",
			root: "aa5624c38c6705e5c2925da004ebd588149376b911a1e00d98841566a996ea50",
		},
		{
			name: "minimal",
			n:    5,
			len:  5,
			ser:  "010002000300040005000100020003000400050065006600670068006900",
			root: "c642c4f85bb485ac64d226a098b9f9bb2df187664a746f12d0042cb8f265d91e",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			specs := map[string]any{"DSV_LEN": tc.len}
			payload := DynSizeVectorNoStaticPayload(tc.n)

			// Reflection-vs-codegen agreement across marshal, size, HTR,
			// buffer/stream round-trips.
			testCodegenPayloadByReflection(t, payload, specs)

			// Absolute golden values cross-checked with remerkleable.
			ds := dynssz.NewDynSsz(specs)
			ser, err := ds.MarshalSSZ(payload)
			if err != nil {
				t.Fatalf("MarshalSSZ: %v", err)
			}
			if got := hex.EncodeToString(ser); got != tc.ser {
				t.Fatalf("serialization changed: got %s want %s", got, tc.ser)
			}
			root, err := ds.HashTreeRoot(payload)
			if err != nil {
				t.Fatalf("HashTreeRoot: %v", err)
			}
			if got := hex.EncodeToString(root[:]); got != tc.root {
				t.Fatalf("root changed: got %s want %s", got, tc.root)
			}
		})
	}
}

// A list or vector of wrappers around a basic value, with hand-written or
// generated hash methods, must encode, decode and hash like its plain twin
// under every option set, and every element must reach the root.
func TestCodegenWrappedElementsWithMethodsPack(t *testing.T) {
	if _, generated := any(&WrappedGenerated{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	testCodegenPayloadByReflection(t, WrappedMethodsHolder_Payload, nil)

	mutate := func(holder *WrappedMethodsHolder, plain *WrappedMethodsPlain, i int, v uint64) {
		switch {
		case i < len(holder.L):
			holder.L[i].Data, plain.L[i] = v, v
		case i < len(holder.L)+len(holder.V):
			holder.V[i-len(holder.L)].Data, plain.V[i-len(holder.L)] = v, v
		case i < len(holder.L)+len(holder.V)+len(holder.GL):
			holder.GL[i-len(holder.L)-len(holder.V)].Data, plain.GL[i-len(holder.L)-len(holder.V)] = v, v
		default:
			j := i - len(holder.L) - len(holder.V) - len(holder.GL)
			holder.GV[j].Data, plain.GV[j] = v, v
		}
	}
	elements := len(WrappedMethodsHolder_Payload.L) + len(WrappedMethodsHolder_Payload.V) +
		len(WrappedMethodsHolder_Payload.GL) + len(WrappedMethodsHolder_Payload.GV)

	for _, tc := range []struct {
		name string
		opts []dynssz.DynSszOption
	}{
		{"default", nil},
		{"nofastssz", []dynssz.DynSszOption{dynssz.WithNoFastSsz()}},
		{"reflection", []dynssz.DynSszOption{dynssz.WithNoFastSsz(), dynssz.WithNoDelegation()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := dynssz.NewDynSsz(nil, tc.opts...)
			holder := WrappedMethodsHolder_Payload
			plain := WrappedMethodsPlain_Payload

			holderBytes, err := ds.MarshalSSZ(&holder)
			if err != nil {
				t.Fatalf("marshal holder: %v", err)
			}
			plainBytes, err := ds.MarshalSSZ(&plain)
			if err != nil {
				t.Fatalf("marshal plain twin: %v", err)
			}
			if !bytes.Equal(holderBytes, plainBytes) {
				t.Fatalf("holder bytes %x != plain twin bytes %x", holderBytes, plainBytes)
			}

			holderRoot, err := ds.HashTreeRoot(&holder)
			if err != nil {
				t.Fatalf("hash holder: %v", err)
			}
			plainRoot, err := ds.HashTreeRoot(&plain)
			if err != nil {
				t.Fatalf("hash plain twin: %v", err)
			}
			if holderRoot != plainRoot {
				t.Fatalf("holder root %x != plain twin root %x", holderRoot, plainRoot)
			}

			tree, err := ds.GetTree(&holder)
			if err != nil {
				t.Fatalf("tree holder: %v", err)
			}
			if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, holderRoot[:]) {
				t.Fatalf("tree root %x != root %x", treeRoot, holderRoot)
			}

			var decoded WrappedMethodsHolder
			if err = ds.UnmarshalSSZ(&decoded, holderBytes); err != nil {
				t.Fatalf("unmarshal holder: %v", err)
			}
			if !reflect.DeepEqual(decoded, holder) {
				t.Fatalf("decoded %+v != payload %+v", decoded, holder)
			}

			// Every element has to reach the root.
			for i := range elements {
				mutated, mutatedPlain := WrappedMethodsHolder_Payload, WrappedMethodsPlain_Payload
				mutated.L = append([]WrappedWithMethods(nil), mutated.L...)
				mutated.GL = append([]WrappedGenerated(nil), mutated.GL...)
				mutatedPlain.L = append([]uint64(nil), mutatedPlain.L...)
				mutatedPlain.GL = append([]uint64(nil), mutatedPlain.GL...)
				mutate(&mutated, &mutatedPlain, i, 0xff)

				mutatedRoot, mutateErr := ds.HashTreeRoot(&mutated)
				if mutateErr != nil {
					t.Fatalf("hash mutated element %d: %v", i, mutateErr)
				}
				mutatedPlainRoot, mutateErr := ds.HashTreeRoot(&mutatedPlain)
				if mutateErr != nil {
					t.Fatalf("hash mutated plain element %d: %v", i, mutateErr)
				}
				if mutatedRoot == holderRoot {
					t.Errorf("element %d does not reach the root", i)
				}
				if mutatedRoot != mutatedPlainRoot {
					t.Errorf("mutated element %d: holder root %x != plain twin root %x", i, mutatedRoot, mutatedPlainRoot)
				}
			}
		})
	}

	// The generated method of the holder must agree as well.
	hh := hasher.NewHasher()
	defer hh.Reset()
	holder := WrappedMethodsHolder_Payload
	generated, ok := any(&holder).(sszutils.DynamicHashRoot)
	if !ok {
		t.Fatal("holder has no generated hash method")
	}
	if err := generated.HashTreeRootWithDyn(dynssz.NewDynSsz(nil), hh); err != nil {
		t.Fatalf("generated hash: %v", err)
	}
	plainRoot, err := dynssz.NewDynSsz(nil).HashTreeRoot(&WrappedMethodsPlain_Payload)
	if err != nil {
		t.Fatalf("hash plain twin: %v", err)
	}
	if root := hh.Hash(); !bytes.Equal(root, plainRoot[:]) {
		t.Fatalf("generated root %x != plain twin root %x", root, plainRoot)
	}
}

// A custom element of a basic size packs like that basic type, through its
// walker method or the prefix of its root: the holder must encode, decode and
// hash like its plain twin, and every element must reach the root.
func TestCodegenBasicSizedCustomElements(t *testing.T) {
	if _, generated := any(&BasicSizedCustomHolder{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	testCodegenPayloadByReflection(t, BasicSizedCustomHolder_Payload, nil)

	elements := len(BasicSizedCustomHolder_Payload.L) + len(BasicSizedCustomHolder_Payload.V) +
		len(BasicSizedCustomHolder_Payload.R) + len(BasicSizedCustomHolder_Payload.RV)
	mutate := func(holder *BasicSizedCustomHolder, plain *BasicSizedCustomPlain, i int) {
		switch {
		case i < len(holder.L):
			holder.L[i], plain.L[i] = 0xff, 0xff
		case i < len(holder.L)+len(holder.V):
			j := i - len(holder.L)
			holder.V[j], plain.V[j] = 0xff, 0xff
		case i < len(holder.L)+len(holder.V)+len(holder.R):
			j := i - len(holder.L) - len(holder.V)
			holder.R[j].V, plain.R[j] = 0xff, 0xff
		default:
			j := i - len(holder.L) - len(holder.V) - len(holder.R)
			holder.RV[j].V, plain.RV[j] = 0xff, 0xff
		}
	}

	for _, tc := range []struct {
		name string
		opts []dynssz.DynSszOption
	}{
		{"default", nil},
		{"nofastssz", []dynssz.DynSszOption{dynssz.WithNoFastSsz()}},
		{"nodelegation", []dynssz.DynSszOption{dynssz.WithNoDelegation()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := dynssz.NewDynSsz(nil, tc.opts...)
			holder := BasicSizedCustomHolder_Payload
			plain := BasicSizedCustomPlain_Payload

			holderBytes, err := ds.MarshalSSZ(&holder)
			if err != nil {
				t.Fatalf("marshal holder: %v", err)
			}
			plainBytes, err := ds.MarshalSSZ(&plain)
			if err != nil {
				t.Fatalf("marshal plain twin: %v", err)
			}
			if !bytes.Equal(holderBytes, plainBytes) {
				t.Fatalf("holder bytes %x != plain twin bytes %x", holderBytes, plainBytes)
			}

			holderRoot, err := ds.HashTreeRoot(&holder)
			if err != nil {
				t.Fatalf("hash holder: %v", err)
			}
			plainRoot, err := ds.HashTreeRoot(&plain)
			if err != nil {
				t.Fatalf("hash plain twin: %v", err)
			}
			if holderRoot != plainRoot {
				t.Fatalf("holder root %x != plain twin root %x", holderRoot, plainRoot)
			}

			tree, err := ds.GetTree(&holder)
			if err != nil {
				t.Fatalf("tree holder: %v", err)
			}
			if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, holderRoot[:]) {
				t.Fatalf("tree root %x != root %x", treeRoot, holderRoot)
			}

			var decoded BasicSizedCustomHolder
			if err = ds.UnmarshalSSZ(&decoded, holderBytes); err != nil {
				t.Fatalf("unmarshal holder: %v", err)
			}
			if !reflect.DeepEqual(decoded, holder) {
				t.Fatalf("decoded %+v != payload %+v", decoded, holder)
			}

			for i := range elements {
				mutated, mutatedPlain := BasicSizedCustomHolder_Payload, BasicSizedCustomPlain_Payload
				mutated.L = append([]BasicSizedCustom(nil), mutated.L...)
				mutated.R = append([]RootOnlyCustom(nil), mutated.R...)
				mutatedPlain.L = append([]uint64(nil), mutatedPlain.L...)
				mutatedPlain.R = append([]uint16(nil), mutatedPlain.R...)
				mutate(&mutated, &mutatedPlain, i)

				mutatedRoot, mutateErr := ds.HashTreeRoot(&mutated)
				if mutateErr != nil {
					t.Fatalf("hash mutated element %d: %v", i, mutateErr)
				}
				mutatedPlainRoot, mutateErr := ds.HashTreeRoot(&mutatedPlain)
				if mutateErr != nil {
					t.Fatalf("hash mutated plain element %d: %v", i, mutateErr)
				}
				if mutatedRoot == holderRoot {
					t.Errorf("element %d does not reach the root", i)
				}
				if mutatedRoot != mutatedPlainRoot {
					t.Errorf("mutated element %d: holder root %x != plain twin root %x", i, mutatedRoot, mutatedPlainRoot)
				}
			}
		})
	}
}

// A custom element of a basic size whose walker method merkleizes a leaf of
// its own breaks the packed contract: the scope holds packed bytes and the
// leaf is a whole chunk, so the reduction is handed more chunks than the limit
// holds. The generated code, the reflection walk and the tree walker all
// report it.
func TestCodegenPackedLeafDelegateConsistent(t *testing.T) {
	if _, ok := any(&LeafCustomHolder_Payload).(sszutils.DynamicHashRoot); !ok {
		t.Skip("no generated code present")
	}

	ds := dynssz.NewDynSsz(nil)
	refl := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	for name, engine := range map[string]*dynssz.DynSsz{"generated": ds, "reflection": refl} {
		if _, err := engine.HashTreeRoot(&LeafCustomHolder_Payload); !errors.Is(err, sszutils.ErrChunkLimitExceeded) {
			t.Errorf("%s hash: err = %v, want the chunk limit reported", name, err)
		}
	}
	if _, err := ds.GetTree(&LeafCustomHolder_Payload); !errors.Is(err, sszutils.ErrChunkLimitExceeded) {
		t.Errorf("tree: err = %v, want the chunk limit reported", err)
	}
}

// A basic-typed view element hashes through its view method like the plain
// twin, generated and structurally; a view method that merkleizes a leaf of
// its own is rejected.
func TestCodegenPackedBasicViewElements(t *testing.T) {
	if _, generated := any(&ViewNumTypes_Base{}).(sszutils.DynamicViewHashRoot); !generated {
		t.Skip("no generated code present")
	}
	view := dynssz.WithViewDescriptor((*ViewNumTypes_View1)(nil))

	for _, tc := range []struct {
		name string
		opts []dynssz.DynSszOption
	}{
		{"generated", nil},
		{"structural", []dynssz.DynSszOption{dynssz.WithNoFastSsz(), dynssz.WithNoDelegation()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := dynssz.NewDynSsz(nil, tc.opts...)
			holderRoot, err := ds.HashTreeRoot(&ViewNumTypes_Payload, view)
			if err != nil {
				t.Fatalf("hash holder: %v", err)
			}
			plainRoot, err := ds.HashTreeRoot(&ViewNumTypes_Plain_Payload)
			if err != nil {
				t.Fatalf("hash plain twin: %v", err)
			}
			if holderRoot != plainRoot {
				t.Fatalf("holder root %x != plain twin root %x", holderRoot, plainRoot)
			}
			tree, err := ds.GetTree(&ViewNumTypes_Payload, view)
			if err != nil {
				t.Fatalf("tree holder: %v", err)
			}
			if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, holderRoot[:]) {
				t.Fatalf("tree root %x != root %x", treeRoot, holderRoot)
			}
			for i := range 4 {
				mutated := ViewNumTypes_Payload
				mutated.V = append([]ViewNum(nil), mutated.V...)
				if i < 3 {
					mutated.V[i] = 0xff
				} else {
					mutated.F = 0xff
				}
				mutatedRoot, mutateErr := ds.HashTreeRoot(&mutated, view)
				if mutateErr != nil {
					t.Fatalf("hash mutated element %d: %v", i, mutateErr)
				}
				if mutatedRoot == holderRoot {
					t.Errorf("element %d does not reach the root", i)
				}
			}
		})
	}

	// A view method that merkleizes a leaf of its own inside a packed scope
	// breaks the contract: it contributes a whole chunk where the scope holds
	// packed bytes, so the reduction is handed more chunks than the limit
	// holds. Both walkers report it.
	leafView := dynssz.WithViewDescriptor((*ViewLeafTypes_View1)(nil))
	ds := dynssz.NewDynSsz(nil)
	if _, err := ds.HashTreeRoot(&ViewLeafTypes_Payload, leafView); !errors.Is(err, sszutils.ErrChunkLimitExceeded) {
		t.Errorf("generated leaf view: err = %v, want the chunk limit reported", err)
	}
	if _, err := ds.GetTree(&ViewLeafTypes_Payload, leafView); !errors.Is(err, sszutils.ErrChunkLimitExceeded) {
		t.Errorf("generated leaf view tree: err = %v, want the chunk limit reported", err)
	}
}

// A generated parent reaches a hand-written recursive child of the same
// package through the child's public methods, and the result matches
// reflection.
func TestCodegenHandWrittenRecursiveChild(t *testing.T) {
	if _, generated := any(&HandRecursiveHolder_Payload).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	testCodegenPayloadByReflection(t, HandRecursiveHolder_Payload, nil)
}

// A cycle generated in two batches keeps its depth bound: the second batch
// reaches the first through the depth twin the earlier run emitted, so the
// generated engine refuses exactly where reflection does.
func TestCodegenCycleAcrossBatches(t *testing.T) {
	if _, generated := any(&CycleBatchB{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	gen := dynssz.NewDynSsz(nil)
	refl := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	// Chains rooted at either half of the cycle: the one rooted at the second
	// batch's type enters the first batch's code through the twin it found in
	// the package.
	roots := map[string]func(int) any{
		"A": func(hops int) any { v := CycleBatchChain(hops); return &v },
		"B": func(hops int) any { v := CycleBatchChainB(hops); return &v },
	}
	for rootName, chain := range roots {
		accepts := func(ds *dynssz.DynSsz, hops int) bool {
			_, err := ds.MarshalSSZ(chain(hops))
			return err == nil
		}
		// The deepest chain reflection accepts.
		lo, hi := 1, 3000
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if accepts(refl, mid) {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		bound := lo
		if bound < 100 || bound >= 3000 {
			t.Fatalf("root %s: reflection bound at %d hops is not a usable probe", rootName, bound)
		}
		for _, tc := range []struct {
			hops int
			ok   bool
		}{{10, true}, {bound, true}, {bound + 1, false}, {3000, false}} {
			v := chain(tc.hops)
			genBytes, genErr := gen.MarshalSSZ(v)
			if (genErr == nil) != tc.ok {
				t.Fatalf("root %s hops=%d: generated err=%v, want accepted=%v", rootName, tc.hops, genErr, tc.ok)
			}
			if _, err := gen.HashTreeRoot(v); (err == nil) != tc.ok {
				t.Fatalf("root %s hops=%d: generated root err=%v, want accepted=%v", rootName, tc.hops, err, tc.ok)
			}
			if !tc.ok {
				continue
			}
			reflBytes, err := refl.MarshalSSZ(v)
			if err != nil || !bytes.Equal(genBytes, reflBytes) {
				t.Fatalf("root %s hops=%d: generated and reflection bytes differ (%v)", rootName, tc.hops, err)
			}
			if err := gen.UnmarshalSSZ(chain(0), genBytes); err != nil {
				t.Fatalf("root %s hops=%d: unmarshal: %v", rootName, tc.hops, err)
			}
		}
		unbounded := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz(), dynssz.WithMaxNestingDepth(8*(bound+1)))
		data, err := unbounded.MarshalSSZ(chain(bound + 1))
		if err != nil {
			t.Fatalf("root %s: encode the chain past the bound: %v", rootName, err)
		}
		if err = gen.UnmarshalSSZ(chain(0), data); err == nil {
			t.Fatalf("root %s: generated unmarshal accepted a chain past the bound", rootName)
		}
	}
}

// Both members of a generated cycle carry depth twins, and the type cache
// takes a member that delegates as the shallow descriptor its methods stand
// for: its cycle partner is generated too, so nothing is left uncounted. That
// the count holds from either member is measured by the depth-bound test.
func TestCodegenCycleMemberIsShallow(t *testing.T) {
	if _, generated := any(&CycleBatchB{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	descB, err := ssztypes.NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(CycleBatchB{}), nil, nil, nil)
	if err != nil {
		t.Fatalf("build CycleBatchB: %v", err)
	}
	if descB.ContainerDesc != nil || descB.SszCompatFlags&ssztypes.SszCompatFlagDynamicMarshaler == 0 {
		t.Fatalf("traversed=%v delegated=%v, want a shallow delegated descriptor", descB.ContainerDesc != nil, descB.SszCompatFlags&ssztypes.SszCompatFlagDynamicMarshaler != 0)
	}
}

// A type without methods on a cycle with a delegated type is refused by the
// type cache; the parser refuses the same pair (see the generator's parser
// tests).
func TestTypeCacheRefusesHalfDelegatedCycle(t *testing.T) {
	_, err := dynssz.NewDynSsz(nil).MarshalSSZ(&EdgeCycleParent{})
	if err == nil || !strings.Contains(err.Error(), "edgeOpaque") || !strings.Contains(err.Error(), "edgeCycleA") {
		t.Fatalf("err = %v, want the cycle between edgeOpaque and edgeCycleA refused", err)
	}
}

// A recursive data type with a non-recursive view compiles and serves the
// view through plain methods.
func TestCodegenRecursiveDataLeafView(t *testing.T) {
	if _, generated := any(&RecursiveLeafNode{}).(sszutils.DynamicViewMarshaler); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	view := dynssz.WithViewDescriptor((*RecursiveLeafNode_View1)(nil))
	enc, err := ds.MarshalSSZ(&RecursiveLeafNode_Payload, view)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	if want := []byte{7, 0, 0, 0, 0, 0, 0, 0}; !bytes.Equal(enc, want) {
		t.Fatalf("view bytes %x, want %x", enc, want)
	}
	root, err := ds.HashTreeRoot(&RecursiveLeafNode_Payload, view)
	if err != nil {
		t.Fatalf("hash view: %v", err)
	}
	plainRoot, err := ds.HashTreeRoot(&struct{ Value uint64 }{7})
	if err != nil || root != plainRoot {
		t.Fatalf("view root %x, %v; want %x", root, err, plainRoot)
	}
	var back RecursiveLeafNode
	if err = ds.UnmarshalSSZ(&back, enc, view); err != nil || back.Value != 7 {
		t.Fatalf("unmarshal view: %+v, %v", back, err)
	}
	full, err := ds.MarshalSSZ(&RecursiveLeafNode_Payload)
	if err != nil {
		t.Fatalf("marshal data: %v", err)
	}
	var backFull RecursiveLeafNode
	if err = ds.UnmarshalSSZ(&backFull, full); err != nil || len(backFull.Children) != 1 || backFull.Children[0].Value != 8 {
		t.Fatalf("unmarshal data: %+v, %v", backFull, err)
	}
}

// Reader segmentation through generated decoders: whichever way a reader
// splits its bytes around EOF, a truncated message is rejected by the
// generated stream decoder exactly when the generated buffer decoder rejects
// it, and both agree with reflection.
func TestCodegenReaderSegmentationMatchesBuffer(t *testing.T) {
	if _, generated := any(&EOFMatrix{}).(sszutils.DynamicDecoder); !generated {
		t.Skip("no generated code present")
	}
	refl := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
	full, err := refl.MarshalSSZ(&EOFMatrix_Payload)
	if err != nil {
		t.Fatal(err)
	}
	readers := func(data []byte) map[string]io.Reader {
		return map[string]io.Reader{
			"bytes":       bytes.NewReader(data),
			"data+EOF":    iotest.DataErrReader(bytes.NewReader(data)),
			"onebyte+EOF": iotest.DataErrReader(iotest.OneByteReader(bytes.NewReader(data))),
		}
	}
	for _, bufSize := range []int{1, 8, 0} {
		gen := dynssz.NewDynSsz(nil, dynssz.WithStreamReaderBufferSize(bufSize))
		for cut := 0; cut < len(full); cut++ {
			data := full[:len(full)-cut]
			bufferOK := gen.UnmarshalSSZ(&EOFMatrix{}, data) == nil
			if reflOK := refl.UnmarshalSSZ(&EOFMatrix{}, data) == nil; reflOK != bufferOK {
				t.Errorf("cut=%d: generated buffer accepts=%v, reflection accepts=%v", cut, bufferOK, reflOK)
			}
			for _, size := range []int{-1, len(data), len(full)} {
				for name, r := range readers(data) {
					err := gen.UnmarshalSSZReader(&EOFMatrix{}, r, size)
					wantOK := bufferOK && size != len(full) || cut == 0
					if (err == nil) != wantOK {
						t.Errorf("buf=%d cut=%d size=%d reader=%s: err=%v, buffer accepts=%v", bufSize, cut, size, name, err, bufferOK)
					}
				}
			}
		}
	}
}

// A declared size is trusted, so the generated known-size stream decoder sizes
// its lists from the declaration like the generated buffer decoder does: the
// only allocations it adds are the decoder and its read buffer, never a growth
// series.
func TestCodegenKnownSizeReaderAllocatesLikeBuffer(t *testing.T) {
	if _, generated := any(&KnownSizeLists{}).(sszutils.DynamicDecoder); !generated {
		t.Skip("no generated code present")
	}
	value := KnownSizeLists{L: make([]uint32, 100000), LL: make([][]uint16, 8000)}
	for i := range value.LL {
		value.LL[i] = []uint16{uint16(i)}
	}
	// Without the static surface the reader path takes the generated
	// streaming decoder instead of bridging the whole payload into a buffer.
	ds := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz())
	full, err := ds.MarshalSSZ(&value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	buffer := testing.AllocsPerRun(5, func() {
		if err := ds.UnmarshalSSZ(&KnownSizeLists{}, full); err != nil {
			t.Fatal(err)
		}
	})
	reader := testing.AllocsPerRun(5, func() {
		if err := ds.UnmarshalSSZReader(&KnownSizeLists{}, bytes.NewReader(full), len(full)); err != nil {
			t.Fatal(err)
		}
	})
	if reader > buffer+8 {
		t.Fatalf("known-size reader decode: %v allocs, buffer decode: %v", reader, buffer)
	}
}

// Two spec-resolved dimensions whose byte product passes 2^64 are refused by
// every generated writer instead of wrapping to an empty encoding. The size
// method has no error channel, so it refuses with -1, which its caller reports
// as an error. Reflection refuses the schema at analysis. The bound passed is
// the SSZ size limit, not the platform's integer range.
func TestCodegenRuntimeSizeProductOverflow(t *testing.T) {
	if _, generated := any(&RuntimeProduct{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	specs := map[string]any{"OUTER": uint64(1) << 32, "INNER": uint64(1) << 32}
	gen := dynssz.NewDynSsz(specs)
	if _, err := gen.MarshalSSZ(&RuntimeProduct{}); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("generated MarshalSSZ err = %v, want the SSZ size limit reported", err)
	}
	if err := gen.MarshalSSZWriter(&RuntimeProduct{}, io.Discard); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("generated MarshalSSZWriter err = %v, want the SSZ size limit reported", err)
	}
	if _, err := gen.SizeSSZ(&RuntimeProduct{}); err == nil {
		t.Fatal("generated SizeSSZ accepted an overflowing product as a size")
	}
	refl := dynssz.NewDynSsz(specs, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
	if _, err := refl.MarshalSSZ(&RuntimeProduct{}); err == nil {
		t.Fatal("reflection accepted a schema whose byte size passes the platform range")
	}
}

// Two spec-resolved dimensions whose byte product passes the SSZ size limit
// without passing 2^64 are refused by every generated path, as reflection
// refuses the schema: the product is what overflows, and neither factor alone
// says so.
func TestCodegenRuntimeSizeProductOverLimit(t *testing.T) {
	if _, generated := any(&RuntimeProduct{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}

	// 65536 elements of 65536 bytes is 2^32 bytes: one past the limit, and far
	// inside the range the product is formed in.
	specs := map[string]any{"OUTER": uint64(65536), "INNER": uint64(65536)}
	gen := dynssz.NewDynSsz(specs)

	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"MarshalSSZ", func() error { _, err := gen.MarshalSSZ(&RuntimeProduct{}); return err }},
		{"MarshalSSZWriter", func() error { return gen.MarshalSSZWriter(&RuntimeProduct{}, io.Discard) }},
		{"UnmarshalSSZ", func() error { return gen.UnmarshalSSZ(&RuntimeProduct{}, nil) }},
		{"HashTreeRoot", func() error { _, err := gen.HashTreeRoot(&RuntimeProduct{}); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panicked instead of refusing the product: %v", r)
				}
			}()

			err := tc.call()
			if !errors.Is(err, sszutils.ErrSszSizeExceeded) {
				t.Errorf("err = %v, want the product refused as a size past the SSZ limit", err)
			}
			if errors.Is(err, sszutils.ErrPlatformOverflow) {
				t.Errorf("err = %v, but the bound passed is the SSZ size limit, not the platform's integer range", err)
			}
		})
	}

	refl := dynssz.NewDynSsz(specs, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
	if _, err := refl.HashTreeRoot(&RuntimeProduct{}); err == nil {
		t.Error("reflection returned a root for a value whose bytes cannot exist")
	}
}

// A delegated static child whose sizer reports a negative size is refused by
// the generated decoders, which frame the child by that size, instead of
// being framed at zero bytes.
func TestCodegenNegativeDelegatedSize(t *testing.T) {
	if _, generated := any(&NegShellHolder{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}
	gen := dynssz.NewDynSsz(nil)
	data := make([]byte, 8)
	if err := gen.UnmarshalSSZ(&NegShellHolder{}, data); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("generated UnmarshalSSZ err = %v, want the SSZ size limit reported", err)
	}
	if err := gen.UnmarshalSSZReader(&NegShellHolder{}, bytes.NewReader(data), len(data)); !errors.Is(err, sszutils.ErrSszSizeExceeded) {
		t.Fatalf("generated UnmarshalSSZReader err = %v, want the SSZ size limit reported", err)
	}
}

// merkleRoot reduces leaves (padded to a power of two with zero leaves) to
// one root with sha256, as the SSZ spec defines merkleization.
func merkleRoot(leaves [][32]byte, limit int) [32]byte {
	for len(leaves) < limit {
		leaves = append(leaves, [32]byte{})
	}
	for len(leaves) > 1 {
		next := make([][32]byte, 0, len(leaves)/2)
		for i := 0; i < len(leaves); i += 2 {
			next = append(next, sha256.Sum256(append(leaves[i][:], leaves[i+1][:]...)))
		}
		leaves = next
	}
	return leaves[0]
}

// A basic type that delegates through its own methods keeps its SSZ shape
// in both front ends: as a field it is padded to a leaf after its packed
// bytes, and a list of it packs into chunks of its width. Both engines, the
// proof tree and an independent sha256 oracle agree.
func TestCodegenShallowBasicDelegateShape(t *testing.T) {
	if _, generated := any(&ShallowBasicHolder{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)

	var pair [64]byte
	binary.LittleEndian.PutUint16(pair[:2], 0x1234)
	binary.LittleEndian.PutUint64(pair[32:40], 0x1122334455667788)
	wantHolder := sha256.Sum256(pair[:])
	for _, v := range []any{&ShallowBasicHolder{A: 0x1234, B: 0x1122334455667788}, &ShallowBasicHolderRefl{A: 0x1234, B: 0x1122334455667788}} {
		root, err := ds.HashTreeRoot(v)
		if err != nil || root != wantHolder {
			t.Fatalf("%T root = %x, %v, want %x", v, root, err, wantHolder)
		}
		tree, err := ds.GetTree(v)
		if err != nil || !bytes.Equal(tree.Hash(), wantHolder[:]) {
			t.Fatalf("%T tree root = %x, %v, want %x", v, tree.Hash(), err, wantHolder)
		}
	}

	// Two uint16 values pack into one chunk of a five-chunk list (65*2/32
	// rounded up), mixed with the length.
	var packed [32]byte
	binary.LittleEndian.PutUint16(packed[:2], 0x1234)
	binary.LittleEndian.PutUint16(packed[2:4], 0x5678)
	var length [32]byte
	length[0] = 2
	listRoot := merkleRoot([][32]byte{packed}, 8)
	wantList := sha256.Sum256(append(listRoot[:], length[:]...))
	for _, v := range []any{&ShallowBasicList{L: []shallowBasic{0x1234, 0x5678}}, &ShallowBasicListRefl{L: []shallowBasic{0x1234, 0x5678}}} {
		root, err := ds.HashTreeRoot(v)
		if err != nil || root != wantList {
			t.Fatalf("%T list root = %x, %v, want %x", v, root, err, wantList)
		}
	}
}

// A declared size the target platform cannot hold compiles there and reports
// zero rather than a wrapped count; on a host that holds it, the size is the
// sum itself. The shapes also cover the element bounds and the first offset,
// which carried the same literal.
func TestCodegenPlatformSizedDeclarations(t *testing.T) {
	if _, generated := any(&WideAggregate{}).(sszutils.DynamicSizer); !generated {
		t.Skip("no generated code present")
	}
	if _, listed := any(&WideListHolder{}).(sszutils.DynamicSizer); !listed {
		t.Fatal("the list holder was not generated")
	}
	sizer, ok := any(&WideAggregate{}).(sszutils.DynamicSizer)
	if !ok {
		t.Fatal("the generated sizer is missing")
	}
	size := sizer.SizeSSZDyn(dynssz.NewDynSsz(nil))
	if math.MaxInt == math.MaxInt32 {
		if size != -1 {
			t.Fatalf("32-bit size = %d, want -1", size)
		}
		return
	}
	if int64(size) != 3*1073741824 {
		t.Fatalf("size = %d, want %d", size, int64(3*1073741824))
	}
}

// A wrapper whose value sits past the byte-wide index range is addressed by
// both engines, which encode and hash the same bytes.
func TestCodegenWideWrapperIndex(t *testing.T) {
	if _, generated := any(&WideWrapperHolder{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	want := []byte{1, 2, 3, 4}
	gen := &WideWrapperHolder{}
	gen.W.Data = want
	refl := &WideWrapperHolderRefl{}
	refl.W.Data = want
	for _, v := range []any{gen, refl} {
		enc, err := ds.MarshalSSZ(v)
		if err != nil || !bytes.Equal(enc, want) {
			t.Fatalf("%T marshal = %x, %v, want %x", v, enc, err, want)
		}
	}
	genRoot, err := ds.HashTreeRoot(gen)
	if err != nil {
		t.Fatalf("generated hash: %v", err)
	}
	reflRoot, err := ds.HashTreeRoot(refl)
	if err != nil {
		t.Fatalf("reflection hash: %v", err)
	}
	if genRoot != reflRoot {
		t.Fatalf("generated %x, reflection %x", genRoot, reflRoot)
	}
	back := &WideWrapperHolderRefl{}
	if err := ds.UnmarshalSSZ(back, want); err != nil || !bytes.Equal(back.W.Data, want) {
		t.Fatalf("unmarshal = %x, %v, want %x", back.W.Data, err, want)
	}
}

// A delegated type's shape is kept by both front ends: a width declared by
// annotation that its Go kind does not state, and a signed basic in a batch
// generated without extended types. The emitters pick their element paths by
// the Go kind, so the generated file compiles either way.
func TestCodegenDelegatedShapeParity(t *testing.T) {
	if _, generated := any(&DeclaredU64Holder{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	for _, pair := range []struct{ gen, refl any }{
		{&DeclaredU64Holder{L: []declaredU64{{1}, {2}, {3}}}, &DeclaredU64HolderRefl{L: []declaredU64{{1}, {2}, {3}}}},
		{&PlainExtHolder{L: []plainExtScalar{-1, 2, 3}}, &PlainExtHolderRefl{L: []plainExtScalar{-1, 2, 3}}},
	} {
		genRoot, err := ds.HashTreeRoot(pair.gen)
		if err != nil {
			t.Fatalf("%T: %v", pair.gen, err)
		}
		reflRoot, err := ds.HashTreeRoot(pair.refl)
		if err != nil {
			t.Fatalf("%T: %v", pair.refl, err)
		}
		if genRoot != reflRoot {
			t.Fatalf("%T: generated %x, reflection %x", pair.gen, genRoot, reflRoot)
		}
		genBytes, err := ds.MarshalSSZ(pair.gen)
		if err != nil {
			t.Fatalf("%T marshal: %v", pair.gen, err)
		}
		reflBytes, err := ds.MarshalSSZ(pair.refl)
		if err != nil || !bytes.Equal(genBytes, reflBytes) {
			t.Fatalf("%T: generated %x, reflection %x, %v", pair.gen, genBytes, reflBytes, err)
		}
	}
}

// A custom delegate of a basic width packs with its neighbours in both
// engines, and the tree walker agrees with the hasher.
// A delegated type used as a plain struct field keeps the framing its own
// annotation declares: both fields sit inline in the fixed section, and both
// engines agree on the bytes.
func TestCodegenDelegateFieldKeepsDeclaredFraming(t *testing.T) {
	if _, generated := any(&CustomPairField{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	for _, tc := range []struct {
		gen  any
		refl any
		want string
	}{
		{gen: &CustomPairField{A: 1, C: customPair{2, 3}}, refl: &CustomPairFieldRefl{A: 1, C: customPair{2, 3}}, want: "01000000000000000203"},
		{gen: &DeclaredU64Field{A: 1, C: declaredU64{4}}, refl: &DeclaredU64FieldRefl{A: 1, C: declaredU64{4}}, want: "01000000000000000400000000000000"},
	} {
		for _, v := range []any{tc.gen, tc.refl} {
			encoded, err := ds.MarshalSSZ(v)
			if err != nil || hex.EncodeToString(encoded) != tc.want {
				t.Fatalf("%T encoded = %x, %v, want %s", v, encoded, err, tc.want)
			}
		}
		genRoot, err := ds.HashTreeRoot(tc.gen)
		if err != nil {
			t.Fatalf("%T root: %v", tc.gen, err)
		}
		reflRoot, err := ds.HashTreeRoot(tc.refl)
		if err != nil || reflRoot != genRoot {
			t.Fatalf("%T root = %x, %v, want %x", tc.refl, reflRoot, err, genRoot)
		}
	}
}

// A delegated custom type that declares a fixed framing without a width is
// framed inline by the reflection engine, which reads the width from the
// type's own sizer.
func TestReflectionSizerCustomFieldIsInline(t *testing.T) {
	ds := dynssz.NewDynSsz(nil)
	v := &SizerCustomField{A: 1, C: sizerCustom{X: 7}}
	encoded, err := ds.MarshalSSZ(v)
	if err != nil || hex.EncodeToString(encoded) != "0100000000000000070000" {
		t.Fatalf("encoded = %x, %v, want 0100000000000000070000", encoded, err)
	}
	var back SizerCustomField
	if err := ds.UnmarshalSSZ(&back, encoded); err != nil || back != *v {
		t.Fatalf("round trip = %+v, %v, want %+v", back, err, *v)
	}
}

// A custom element whose width a spec value supplies takes a leaf of its own
// rather than packing with its neighbours, and its width is read from its own
// sizer. Both engines agree on the root, the bytes and the size, at the
// fallback width and at a spec width that differs from it.
func TestCodegenSpecWidthCustomElement(t *testing.T) {
	if _, generated := any(&DynWidthList{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	items := []dynWidthCustom{{1, 2, 3, 4}, {5, 6, 7, 8}}
	for _, specs := range []map[string]any{nil, {"WIDTH": uint64(4)}} {
		ds := dynssz.NewDynSsz(specs)
		gen := &DynWidthList{L: items}
		refl := &DynWidthListRefl{L: items}

		genBytes, err := ds.MarshalSSZ(gen)
		if err != nil {
			t.Fatalf("specs %v: generated marshal: %v", specs, err)
		}
		reflBytes, err := ds.MarshalSSZ(refl)
		if err != nil {
			t.Fatalf("specs %v: reflection marshal: %v", specs, err)
		}
		if !bytes.Equal(genBytes, reflBytes) {
			t.Fatalf("specs %v: generated %x, reflection %x", specs, genBytes, reflBytes)
		}

		size, err := ds.SizeSSZ(gen)
		if err != nil || size != len(genBytes) {
			t.Fatalf("specs %v: size = %d, %v, want %d", specs, size, err, len(genBytes))
		}

		var back DynWidthList
		if err = ds.UnmarshalSSZ(&back, genBytes); err != nil {
			t.Fatalf("specs %v: generated unmarshal: %v", specs, err)
		}
		if len(back.L) != len(items) {
			t.Fatalf("specs %v: round trip gave %d elements, want %d", specs, len(back.L), len(items))
		}

		genRoot, err := ds.HashTreeRoot(gen)
		if err != nil {
			t.Fatalf("specs %v: generated root: %v", specs, err)
		}
		reflRoot, err := ds.HashTreeRoot(refl)
		if err != nil || reflRoot != genRoot {
			t.Fatalf("specs %v: reflection root = %x, %v, want %x", specs, reflRoot, err, genRoot)
		}
		tree, err := ds.GetTree(gen)
		if err != nil || !bytes.Equal(tree.Hash(), genRoot[:]) {
			t.Fatalf("specs %v: tree = %x, %v, want %x", specs, tree.Hash(), err, genRoot)
		}
	}
}

func TestCodegenCustomDelegatePacks(t *testing.T) {
	if _, generated := any(&CustomPairList{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	values := []customPair{{1, 2}, {3, 4}, {5, 6}}
	// Three two-byte elements pack into one chunk of a one-chunk list
	// (8*2/32 rounded up), mixed with the length.
	var packed [32]byte
	for i, v := range values {
		copy(packed[i*2:], v[:])
	}
	var length [32]byte
	length[0] = 3
	listRoot := merkleRoot([][32]byte{packed}, 1)
	want := sha256.Sum256(append(listRoot[:], length[:]...))
	for _, v := range []any{&CustomPairList{L: values}, &CustomPairListRefl{L: values}} {
		root, err := ds.HashTreeRoot(v)
		if err != nil || root != want {
			t.Fatalf("%T root = %x, %v, want %x", v, root, err, want)
		}
		tree, err := ds.GetTree(v)
		if err != nil || !bytes.Equal(tree.Hash(), want[:]) {
			t.Fatalf("%T tree = %x, %v, want %x", v, tree.Hash(), err, want)
		}
	}
}

// A delegate whose basic shape is declared by annotation rather than by its
// Go kind keeps that shape in both engines: a list of it packs by the declared
// width and both engines match an independently computed root.
func TestCodegenDeclaredBasicShape(t *testing.T) {
	if _, generated := any(&AmountList{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)

	// Three 16-byte elements fill one and a half chunks of a four-chunk list
	// (8*16/32), mixed with the length.
	values := []amount{{2}, {3}, {4}}
	var packed [2][32]byte
	copy(packed[0][:16], values[0][:])
	copy(packed[0][16:], values[1][:])
	copy(packed[1][:16], values[2][:])
	var length [32]byte
	length[0] = 3
	listRoot := merkleRoot(packed[:], 4)
	want := sha256.Sum256(append(listRoot[:], length[:]...))
	for _, v := range []any{&AmountList{L: values}, &AmountListRefl{L: values}} {
		root, err := ds.HashTreeRoot(v)
		if err != nil || root != want {
			t.Fatalf("%T root = %x, %v, want %x", v, root, err, want)
		}
	}
}

// A custom width named only by a spec expression frames the value by that
// value in both engines when it is defined, and by the type's sizer in both
// when it is not: the sizer is what generated code asks, and reflection asks
// it too rather than framing the value with offsets.
func TestCodegenExprOnlyCustomWidth(t *testing.T) {
	if _, generated := any(&ExprWidthHolder{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	gen := &ExprWidthHolder{E: exprWidthCustom{1, 2, 3, 4}, L: []exprWidthCustom{{5, 6, 7, 8}, {9, 10, 11, 12}}}
	refl := &ExprWidthHolderRefl{E: exprWidthCustom{1, 2, 3, 4}, L: []exprWidthCustom{{5, 6, 7, 8}, {9, 10, 11, 12}}}

	// WIDTH = 3: three bytes of E, the offset of L, then two three-byte elements.
	defined := dynssz.NewDynSsz(map[string]any{"WIDTH": uint64(3)})
	want := []byte{1, 2, 3, 7, 0, 0, 0, 5, 6, 7, 9, 10, 11}
	var roots [2][32]byte
	for i, v := range []any{gen, refl} {
		data, err := defined.MarshalSSZ(v)
		if err != nil || !bytes.Equal(data, want) {
			t.Fatalf("%T bytes = %x, %v, want %x", v, data, err, want)
		}
		root, err := defined.HashTreeRoot(v)
		if err != nil {
			t.Fatalf("%T root: %v", v, err)
		}
		roots[i] = root
	}
	if roots[0] != roots[1] {
		t.Fatalf("roots differ: generated %x, reflection %x", roots[0], roots[1])
	}
	// The wire holds three bytes per value, so the fourth comes back zero.
	wantBack := &ExprWidthHolder{E: exprWidthCustom{1, 2, 3}, L: []exprWidthCustom{{5, 6, 7}, {9, 10, 11}}}
	back := &ExprWidthHolder{}
	if err := defined.UnmarshalSSZ(back, want); err != nil || !reflect.DeepEqual(back, wantBack) {
		t.Fatalf("generated decode = %+v, %v, want %+v", back, err, wantBack)
	}

	// WIDTH undefined: the sizer's default of two bytes, on both engines.
	undefined := dynssz.NewDynSsz(nil)
	wantDefault := []byte{1, 2, 6, 0, 0, 0, 5, 6, 9, 10}
	for i, v := range []any{gen, refl} {
		data, err := undefined.MarshalSSZ(v)
		if err != nil || !bytes.Equal(data, wantDefault) {
			t.Fatalf("%T bytes with WIDTH undefined = %x, %v, want %x", v, data, err, wantDefault)
		}
		root, err := undefined.HashTreeRoot(v)
		if err != nil {
			t.Fatalf("%T root with WIDTH undefined: %v", v, err)
		}
		roots[i] = root
	}
	if roots[0] != roots[1] {
		t.Fatalf("roots with WIDTH undefined differ: generated %x, reflection %x", roots[0], roots[1])
	}
}

// The same rule holds when the expression is on the type's own annotation
// rather than on the reference.
func TestCodegenExprOnlyCustomWidthByAnnotation(t *testing.T) {
	if _, generated := any(&AnnExprWidthHolder{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	gen := &AnnExprWidthHolder{E: annExprWidthCustom{1, 2, 3, 4}, L: []annExprWidthCustom{{5, 6, 7, 8}, {9, 10, 11, 12}}}
	refl := &AnnExprWidthHolderRefl{E: annExprWidthCustom{1, 2, 3, 4}, L: []annExprWidthCustom{{5, 6, 7, 8}, {9, 10, 11, 12}}}

	for _, tt := range []struct {
		name  string
		specs map[string]any
		want  []byte
	}{
		{"WIDTH defined", map[string]any{"WIDTH": uint64(3)}, []byte{1, 2, 3, 7, 0, 0, 0, 5, 6, 7, 9, 10, 11}},
		{"WIDTH undefined", nil, []byte{1, 2, 6, 0, 0, 0, 5, 6, 9, 10}},
	} {
		ds := dynssz.NewDynSsz(tt.specs)
		var roots [2][32]byte
		for i, v := range []any{gen, refl} {
			data, err := ds.MarshalSSZ(v)
			if err != nil || !bytes.Equal(data, tt.want) {
				t.Fatalf("%s: %T bytes = %x, %v, want %x", tt.name, v, data, err, tt.want)
			}
			root, err := ds.HashTreeRoot(v)
			if err != nil {
				t.Fatalf("%s: %T root: %v", tt.name, v, err)
			}
			roots[i] = root
		}
		if roots[0] != roots[1] {
			t.Fatalf("%s: roots differ: generated %x, reflection %x", tt.name, roots[0], roots[1])
		}
	}

	// Decoding at three bytes per value leaves the fourth zero.
	wantBack := &AnnExprWidthHolder{E: annExprWidthCustom{1, 2, 3}, L: []annExprWidthCustom{{5, 6, 7}, {9, 10, 11}}}
	back := &AnnExprWidthHolder{}
	if err := dynssz.NewDynSsz(map[string]any{"WIDTH": uint64(3)}).UnmarshalSSZ(back, []byte{1, 2, 3, 7, 0, 0, 0, 5, 6, 7, 9, 10, 11}); err != nil || !reflect.DeepEqual(back, wantBack) {
		t.Fatalf("generated decode = %+v, %v, want %+v", back, err, wantBack)
	}
}

// A delegated signed basic keeps its shape where extended types are enabled,
// so both engines pack its list by the declared width and agree on the root.
func TestCodegenExtendedBasicDelegateShape(t *testing.T) {
	if _, generated := any(&ExtScalarHolder{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil, dynssz.WithExtendedTypes())
	values := []extScalar{-1, 2}
	var packed [32]byte
	binary.LittleEndian.PutUint32(packed[:4], uint32(values[0]))
	binary.LittleEndian.PutUint32(packed[4:8], uint32(values[1]))
	var length [32]byte
	length[0] = 2
	listRoot := merkleRoot([][32]byte{packed}, 1)
	var scalar [32]byte
	binary.LittleEndian.PutUint32(scalar[:4], 7)
	var pair [64]byte
	copy(pair[:32], scalar[:])
	listMixed := sha256.Sum256(append(listRoot[:], length[:]...))
	copy(pair[32:], listMixed[:])
	wantHolder := sha256.Sum256(pair[:])
	for _, v := range []any{&ExtScalarHolder{A: 7, L: values}, &ExtScalarHolderRefl{A: 7, L: values}} {
		root, err := ds.HashTreeRoot(v)
		if err != nil || root != wantHolder {
			t.Fatalf("%T root = %x, %v, want %x", v, root, err, wantHolder)
		}
	}
}

// A delegate carrying no annotation is not built shallow, here or in the
// generator, so the cycle it closes is an ordinary recursive cycle that both
// front ends describe. The generator's side is covered by its parser tests.
func TestTypeCacheDescribesUnannotatedDelegateCycle(t *testing.T) {
	if _, err := ssztypes.NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(NoAnnParent{}), nil, nil, nil); err != nil {
		t.Fatalf("build NoAnnParent: %v", err)
	}
	// Without delegation the parent is walked, so the cycle is described
	// rather than handed to the parent's own methods.
	walked := ssztypes.NewTypeCache(nil)
	walked.NoDelegation = true
	if _, err := walked.GetTypeDescriptor(reflect.TypeOf(NoAnnParent{}), nil, nil, nil); err != nil {
		t.Fatalf("build NoAnnParent without delegation: %v", err)
	}
	if _, err := dynssz.NewDynSsz(nil).HashTreeRoot(&NoAnnParent{A: noAnnDelegate{V: 7}}); err != nil {
		t.Fatalf("hash NoAnnParent: %v", err)
	}
}

// A named slice with its own fixed codec lies on no cycle and keeps its
// shallow static descriptor in both engines: nothing adds an offset in front
// of its eight bytes.
func TestCodegenDelegatedShallowFraming(t *testing.T) {
	if _, generated := any(&OctetParent{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	nine := []byte{9, 0, 0, 0, 0, 0, 0, 0}
	for _, v := range []any{&OctetParent{Data: fixedOctets{9}}, &OctetParentRefl{Data: fixedOctets{9}}} {
		if got, err := ds.MarshalSSZ(v); err != nil || !bytes.Equal(got, nine) {
			t.Fatalf("%T = %x, %v, want %x", v, got, err, nine)
		}
	}
}

// A delegate owns what it leaves on the walker. One that breaks the contract
// is not refused; both walkers lay its bytes out the same way, so the wrong
// root it produces is the same through HashTreeRoot and through GetTree, in
// both engines. One that honours the contract hashes the same everywhere.
// A delegate that leaves a partial chunk is followed by each shape that opens
// a region on it. Neither walker is asked to make sense of what the delegate
// left; they are asked to lay it out the same way, so HashTreeRoot and GetTree
// agree in both engines.
func TestPartialChunkDelegateFraming(t *testing.T) {
	if _, generated := any(&PartialVecHolder{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	for _, pair := range [][2]any{
		{&PartialVecHolder{V: [48]byte{1, 2, 3}}, &PartialVecHolderRefl{V: [48]byte{1, 2, 3}}},
		{&PartialBitlistHolder{B: []byte{0x0f}}, &PartialBitlistHolderRefl{B: []byte{0x0f}}},
		{&PartialScopeHolder{C: plainPair{A: 1, B: 2}}, &PartialScopeHolderRefl{C: plainPair{A: 1, B: 2}}},
	} {
		var roots [2][32]byte
		for i, v := range pair {
			root, err := ds.HashTreeRoot(v)
			if err != nil {
				t.Fatalf("%T HashTreeRoot: %v", v, err)
			}
			tree, err := ds.GetTree(v)
			if err != nil {
				t.Fatalf("%T GetTree: %v", v, err)
			}
			if !bytes.Equal(tree.Hash(), root[:]) {
				t.Fatalf("%T: tree %x, hasher %x", v, tree.Hash(), root)
			}
			roots[i] = root
		}
		if roots[0] != roots[1] {
			t.Fatalf("%T: generated %x, reflection %x", pair[0], roots[0], roots[1])
		}
	}
}

func TestCompositeDelegateContract(t *testing.T) {
	if _, generated := any(&PartialHolder{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	// A delegate that leaves a partial chunk, and one that leaves a partial
	// chunk and then writes a field, which flushes it.
	for _, v := range []any{&PartialHolder{N: 1, M: 2}, &PartialHolderRefl{N: 1, M: 2}, &FlushedHolder{N: 1, M: 2}, &FlushedHolderRefl{N: 1, M: 2}} {
		root, err := ds.HashTreeRoot(v)
		if err != nil {
			t.Fatalf("%T HashTreeRoot: %v", v, err)
		}
		tree, err := ds.GetTree(v)
		if err != nil {
			t.Fatalf("%T GetTree: %v", v, err)
		}
		if !bytes.Equal(tree.Hash(), root[:]) {
			t.Fatalf("%T: tree %x, hasher %x", v, tree.Hash(), root)
		}
	}

	roots := make([][32]byte, 0, 2)
	for _, v := range []any{&GoodHolder{N: 1, G: goodComposite{A: 3, B: 4}, M: 2}, &GoodHolderRefl{N: 1, G: goodComposite{A: 3, B: 4}, M: 2}} {
		root, err := ds.HashTreeRoot(v)
		if err != nil {
			t.Fatalf("%T HashTreeRoot: %v", v, err)
		}
		tree, err := ds.GetTree(v)
		if err != nil {
			t.Fatalf("%T GetTree: %v", v, err)
		}
		if !bytes.Equal(tree.Hash(), root[:]) {
			t.Fatalf("%T: tree %x, hasher %x", v, tree.Hash(), root)
		}
		roots = append(roots, root)
	}
	if roots[0] != roots[1] {
		t.Fatalf("generated %x, reflection %x", roots[0], roots[1])
	}
}

// Every size formed at run time is bounded where it enters: a vector of
// variable-size elements to a quarter of the size limit, a container's summed
// fields and a delegated sizer's result to the limit itself. Both engines
// refuse the value, and agree on one that fits.
func TestCodegenSizeInputsBounded(t *testing.T) {
	if _, generated := any(&SpecSumDelegated{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	huge := map[string]any{"COUNT": uint64(1)<<31 + 1, "SIZE_A": uint64(sszutils.MaxSszSize), "SIZE_B": uint64(sszutils.MaxSszSize)}
	sane := map[string]any{"COUNT": uint64(3), "SIZE_A": uint64(2), "SIZE_B": uint64(5)}
	for _, v := range []any{&OffsetTableSpec{}, &SpecSumInline{}, &SpecSumDelegated{}} {
		gen := dynssz.NewDynSsz(huge)
		if _, err := gen.MarshalSSZ(v); err == nil {
			t.Fatalf("%T: generated MarshalSSZ accepted a size past the limit", v)
		}
		if _, err := gen.SizeSSZ(v); err == nil {
			t.Fatalf("%T: generated SizeSSZ accepted a size past the limit", v)
		}
		refl := dynssz.NewDynSsz(huge, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
		if _, err := refl.MarshalSSZ(v); err == nil {
			t.Fatalf("%T: reflection accepted a size past the limit", v)
		}
		genBytes, err := dynssz.NewDynSsz(sane).MarshalSSZ(v)
		if err != nil {
			t.Fatalf("%T: generated MarshalSSZ: %v", v, err)
		}
		reflBytes, err := dynssz.NewDynSsz(sane, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()).MarshalSSZ(v)
		if err != nil || !bytes.Equal(genBytes, reflBytes) {
			t.Fatalf("%T: reflection %x, %v, generated %x", v, reflBytes, err, genBytes)
		}
	}
}

// Shapes the type cache refuses; the parser refuses them too (see the
// generator's parser tests).
func TestTypeCacheRefusesDivergentShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    any
		want string
	}{
		{"literal bit size zero on an array", BadBitsZero{}, "zero length"},
		{"None in a compatible union", BadCompatNone{}, "dynssz.None is not a valid compatible union variant"},
		{"empty compatible union", EmptyCompat{}, "no fields"},
		{"vector byte size past the SSZ size limit", BadHugeVector{}, "SSZ size limit"},
		{"fixed section past the SSZ size limit", BadHugeContainer{}, "SSZ size limit"},
		{"literal length past the SSZ size limit", BadHugeDynVector{}, "SSZ size limit"},
		{"offset table past the fixed section", BadOffsetTable{}, "offset table limit"},
	} {
		_, err := ssztypes.NewTypeCache(nil).GetTypeDescriptor(reflect.TypeOf(tc.v), nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// A bit-sized vector whose bit count is a spec value with no static bit size
// falls back to the array's own length in bits, on every path of both engines.
func TestCodegenBitsizeExpressionWithoutStaticFallback(t *testing.T) {
	if _, generated := any(&BitCfg_Payload).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	for _, tc := range []struct {
		name  string
		specs map[string]any
		width int // bytes of Flags on the wire
	}{
		{"undefined", nil, 4},
		{"8 bits", map[string]any{"FLAG_BITS": uint64(8)}, 1},
		{"16 bits", map[string]any{"FLAG_BITS": uint64(16)}, 2},
		{"32 bits", map[string]any{"FLAG_BITS": uint64(32)}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testCodegenPayloadByReflection(t, BitCfg_Payload, tc.specs)
			testCodegenPayloadByReflection(t, BitCfgDyn_Payload, tc.specs)

			ds := dynssz.NewDynSsz(tc.specs)
			data, err := ds.MarshalSSZ(&BitCfg_Payload)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if len(data) != tc.width+8 {
				t.Fatalf("encoded %d bytes, want %d", len(data), tc.width+8)
			}
			size, err := ds.SizeSSZ(&BitCfg_Payload)
			if err != nil {
				t.Fatalf("size: %v", err)
			}
			if size != len(data) {
				t.Fatalf("SizeSSZ = %d, encoding is %d bytes", size, len(data))
			}
		})
	}

	// A width that is not byte aligned makes the padding bits visible: a set
	// padding bit is rejected by both engines.
	specs := map[string]any{"FLAG_BITS": uint64(12)}
	padded := BitCfg{Flags: [4]byte{0xff, 0x1f}, Num: 7}
	for _, ds := range []*dynssz.DynSsz{
		dynssz.NewDynSsz(specs),
		dynssz.NewDynSsz(specs, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation()),
	} {
		if _, err := ds.MarshalSSZ(&padded); err == nil {
			t.Fatalf("marshal accepted set padding bits at 12 bits")
		}
		clean := BitCfg{Flags: [4]byte{0xff, 0x0f}, Num: 7}
		data, err := ds.MarshalSSZ(&clean)
		if err != nil {
			t.Fatalf("marshal 12-bit value: %v", err)
		}
		if len(data) != 2+8 {
			t.Fatalf("encoded %d bytes at 12 bits, want %d", len(data), 2+8)
		}
		var decoded BitCfg
		if err := ds.UnmarshalSSZ(&decoded, data); err != nil {
			t.Fatalf("unmarshal 12-bit value: %v", err)
		}
		if decoded != clean {
			t.Fatalf("decoded %+v != %+v", decoded, clean)
		}
		data[1] |= 0x10
		if err := ds.UnmarshalSSZ(&decoded, data); err == nil {
			t.Fatalf("unmarshal accepted set padding bits at 12 bits")
		}
	}
}

// A type whose only hash method is HashTreeRootWith is delegated to by both
// engines wherever it sits. Under NoFastSsz reflection hashes it
// structurally; NoDelegation keeps the generated holder out of that walk.
func TestCodegenHashTreeRootWithOnlyDelegated(t *testing.T) {
	if _, generated := any(&OnlyWithHolder_Payload).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	for _, tc := range []struct {
		name string
		mask uint64
		opts []dynssz.DynSszOption
	}{
		{"delegated", 0xffff, nil},
		{"structural", 0, []dynssz.DynSszOption{dynssz.WithNoFastSsz(), dynssz.WithNoDelegation()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := dynssz.NewDynSsz(nil, tc.opts...)
			plain := OnlyWithPlainPayload(tc.mask)
			plainRoot, err := ds.HashTreeRoot(&plain)
			if err != nil {
				t.Fatalf("hash plain twin: %v", err)
			}
			genRoot, err := ds.HashTreeRoot(&OnlyWithHolder_Payload)
			if err != nil {
				t.Fatalf("hash holder: %v", err)
			}
			if genRoot != plainRoot {
				t.Fatalf("generated root %x != plain twin root %x", genRoot, plainRoot)
			}
			reflRoot, err := ds.HashTreeRoot(&OnlyWithReflection_Payload)
			if err != nil {
				t.Fatalf("hash reflection twin: %v", err)
			}
			if reflRoot != plainRoot {
				t.Fatalf("reflection root %x != plain twin root %x", reflRoot, plainRoot)
			}
			for _, v := range []any{&OnlyWithHolder_Payload, &OnlyWithReflection_Payload} {
				tree, treeErr := ds.GetTree(v)
				if treeErr != nil {
					t.Fatalf("tree %T: %v", v, treeErr)
				}
				if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, plainRoot[:]) {
					t.Fatalf("tree root %x != root %x for %T", treeRoot, plainRoot, v)
				}
			}
		})
	}
}

// A bitlist of exactly 2^31 bits is within its limit on every platform: the
// generated buffer and stream paths accept it and agree with reflection.
// raceDetectorEnabled reports whether this binary was built with the race
// detector. A test that walks hundreds of megabytes through a single
// goroutine costs it minutes and gives it nothing to find.
func raceDetectorEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" {
			return setting.Value == "true"
		}
	}
	return false
}

func TestCodegenBitlistBitCountBeyondInt32(t *testing.T) {
	if raceDetectorEnabled() {
		// A quarter-gigabyte bitlist through one goroutine: the race detector
		// multiplies the cost by sixty and has no concurrency to inspect. The
		// builds without it run this in full.
		t.Skip("skipped under the race detector")
	}
	if _, generated := any(&HugeBitlistHolder{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	data := make([]byte, (1<<28)+1)
	data[len(data)-1] = 1
	holder := &HugeBitlistHolder{B: data}
	marshaler, _ := any(holder).(sszutils.DynamicMarshaler)
	encoder, _ := any(holder).(sszutils.DynamicEncoder)
	hashRoot, _ := any(holder).(sszutils.DynamicHashRoot)
	ds := dynssz.NewDynSsz(nil)

	encoded, err := marshaler.MarshalSSZDyn(ds, nil)
	if err != nil || len(encoded) != 4+len(data) {
		t.Fatalf("MarshalSSZDyn = %d bytes, %v; want %d", len(encoded), err, 4+len(data))
	}
	if err = encoder.MarshalSSZEncoder(ds, sszutils.NewStreamEncoder(io.Discard, 4096)); err != nil {
		t.Fatalf("MarshalSSZEncoder: %v", err)
	}

	refl := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	want, err := refl.HashTreeRoot(holder)
	if err != nil {
		t.Fatalf("reflection HashTreeRoot: %v", err)
	}
	hh := hasher.NewHasher()
	if err = hashRoot.HashTreeRootWithDyn(ds, hh); err != nil {
		t.Fatalf("HashTreeRootWithDyn: %v", err)
	}
	root, err := hh.HashRoot()
	if err != nil || root != want {
		t.Fatalf("generated root = %x, %v; want %x", root, err, want)
	}

	var decoded HugeBitlistHolder
	unmarshaler, _ := any(&decoded).(sszutils.DynamicUnmarshaler)
	if err = unmarshaler.UnmarshalSSZDyn(ds, encoded); err != nil || len(decoded.B) != len(data) {
		t.Fatalf("UnmarshalSSZDyn = %d bytes, %v; want %d", len(decoded.B), err, len(data))
	}
	decoded = HugeBitlistHolder{}
	decoder, _ := any(&decoded).(sszutils.DynamicDecoder)
	if err = decoder.UnmarshalSSZDecoder(ds, sszutils.NewBufferDecoder(encoded)); err != nil || len(decoded.B) != len(data) {
		t.Fatalf("UnmarshalSSZDecoder = %d bytes, %v; want %d", len(decoded.B), err, len(data))
	}
}

// A struct inheriting an embedded field's HashTreeRootWith is walked as a
// container by both engines, so the sibling field reaches the root.
func TestCodegenPromotedWalkerMethodKeepsSiblings(t *testing.T) {
	if _, generated := any(&WalkerOnlyOuter_Payload).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	genRoot, err := ds.HashTreeRoot(&WalkerOnlyOuter_Payload)
	if err != nil {
		t.Fatalf("generated root: %v", err)
	}
	reflRoot, err := ds.HashTreeRoot(&WalkerOnlyReflection_Payload)
	if err != nil {
		t.Fatalf("reflection root: %v", err)
	}
	if genRoot != reflRoot {
		t.Fatalf("generated root %x != reflection root %x", genRoot, reflRoot)
	}
	other := WalkerOnlyReflection{WalkerOnlyInner: WalkerOnlyInner{A: 1}, B: 99}
	otherRoot, err := ds.HashTreeRoot(&other)
	if err != nil || otherRoot == reflRoot {
		t.Fatalf("changing the sibling did not change the root (%x, %v)", otherRoot, err)
	}
	for _, v := range []any{&WalkerOnlyOuter_Payload, &WalkerOnlyReflection_Payload} {
		tree, treeErr := ds.GetTree(v)
		if treeErr != nil {
			t.Fatalf("tree %T: %v", v, treeErr)
		}
		if !bytes.Equal(tree.Hash(), genRoot[:]) {
			t.Fatalf("%T tree root %x != root %x", v, tree.Hash(), genRoot)
		}
	}
}

// A wrapper around a uint256 packs like the uint256 itself in both engines:
// a hash method that puts the 32 bytes hashes like the plain twin, one that
// puts less is refused as a packed delegate.
func TestCodegenWrappedUint256ElementsPack(t *testing.T) {
	if _, generated := any(&WrappedU256Holder_Payload).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	plainRoot, err := ds.HashTreeRoot(&WrappedU256Plain_Payload)
	if err != nil {
		t.Fatalf("hash plain twin: %v", err)
	}
	for _, v := range []any{&WrappedU256Holder_Payload, &WrappedU256Reflection_Payload} {
		root, err := ds.HashTreeRoot(v)
		if err != nil {
			t.Fatalf("hash %T: %v", v, err)
		}
		if root != plainRoot {
			t.Fatalf("%T root %x != plain twin root %x", v, root, plainRoot)
		}
		tree, err := ds.GetTree(v)
		if err != nil {
			t.Fatalf("tree %T: %v", v, err)
		}
		if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, plainRoot[:]) {
			t.Fatalf("%T tree root %x != root %x", v, treeRoot, plainRoot)
		}
	}
	// A wrapper narrower than the element it stands in for breaks the packed
	// contract; it is not refused, and both walkers agree on its root.
	for _, v := range []any{&NarrowWrappedU256Holder_Payload, &NarrowWrappedU256Reflection_Payload} {
		root, err := ds.HashTreeRoot(v)
		if err != nil {
			t.Fatalf("hash %T: %v", v, err)
		}
		tree, err := ds.GetTree(v)
		if err != nil {
			t.Fatalf("tree %T: %v", v, err)
		}
		if !bytes.Equal(tree.Hash(), root[:]) {
			t.Fatalf("%T tree %x != hasher %x", v, tree.Hash(), root)
		}
	}
}

// A uint64 element with a hash method of its own is hashed through that
// method in both engines, so the method runs once per element and its error
// reaches the caller; the roots equal the plain twin's.
func TestCodegenUint64ElementsWithMethodsAreDelegated(t *testing.T) {
	generated, ok := any(&CountedNumHolder_Payload).(sszutils.DynamicHashRoot)
	if !ok {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	elems := len(CountedNumHolder_Payload.L) + len(CountedNumHolder_Payload.P)

	plainRoot, err := ds.HashTreeRoot(&CountedNumPlain_Payload)
	if err != nil {
		t.Fatalf("hash plain twin: %v", err)
	}

	CountedNumCalls = 0
	hh := hasher.NewHasher()
	if err = generated.HashTreeRootWithDyn(ds, hh); err != nil {
		t.Fatalf("generated hash: %v", err)
	}
	genRoot, err := hh.HashRoot()
	if err != nil {
		t.Fatalf("generated root: %v", err)
	}
	if CountedNumCalls != elems {
		t.Fatalf("generated hash called the element method %d times, want %d", CountedNumCalls, elems)
	}
	if genRoot != plainRoot {
		t.Fatalf("generated root %x != plain twin root %x", genRoot, plainRoot)
	}

	CountedNumCalls = 0
	reflRoot, err := ds.HashTreeRoot(&CountedNumReflection_Payload)
	if err != nil {
		t.Fatalf("reflection hash: %v", err)
	}
	if CountedNumCalls != elems {
		t.Fatalf("reflection hash called the element method %d times, want %d", CountedNumCalls, elems)
	}
	if reflRoot != plainRoot {
		t.Fatalf("reflection root %x != plain twin root %x", reflRoot, plainRoot)
	}

	tree, err := ds.GetTree(&CountedNumHolder_Payload)
	if err != nil {
		t.Fatalf("tree holder: %v", err)
	}
	if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, plainRoot[:]) {
		t.Fatalf("tree root %x != root %x", treeRoot, plainRoot)
	}

	CountedNumErr = errors.New("element refused")
	defer func() { CountedNumErr = nil }()
	_, err = ds.HashTreeRoot(&CountedNumHolder_Payload)
	if !errors.Is(err, CountedNumErr) {
		t.Fatalf("generated hash err = %v, want the element's error", err)
	}
	if !strings.Contains(err.Error(), "L[0]") {
		t.Fatalf("generated hash err = %v, want the element path", err)
	}
	_, err = ds.HashTreeRoot(&CountedNumReflection_Payload)
	if !errors.Is(err, CountedNumErr) {
		t.Fatalf("reflection hash err = %v, want the element's error", err)
	}
}

// A uint64 view element is hashed through its view method in both engines,
// so the root commits to the values the method puts.
func TestCodegenUint64ViewElementsAreDelegated(t *testing.T) {
	if _, generated := any(&ViewNum64Types_Base{}).(sszutils.DynamicViewHashRoot); !generated {
		t.Skip("no generated code present")
	}
	view := dynssz.WithViewDescriptor((*ViewNum64Types_View1)(nil))
	ds := dynssz.NewDynSsz(nil)

	plainRoot, err := ds.HashTreeRoot(&ViewNum64Types_Plain_Payload)
	if err != nil {
		t.Fatalf("hash plain twin: %v", err)
	}
	genRoot, err := ds.HashTreeRoot(&ViewNum64Types_Payload, view)
	if err != nil {
		t.Fatalf("hash holder: %v", err)
	}
	if genRoot != plainRoot {
		t.Fatalf("generated view root %x != plain twin root %x", genRoot, plainRoot)
	}
	reflRoot, err := ds.HashTreeRoot(&ViewNum64Types_Reflection_Payload, view)
	if err != nil {
		t.Fatalf("hash reflection twin: %v", err)
	}
	if reflRoot != plainRoot {
		t.Fatalf("reflection view root %x != plain twin root %x", reflRoot, plainRoot)
	}
	tree, err := ds.GetTree(&ViewNum64Types_Payload, view)
	if err != nil {
		t.Fatalf("tree holder: %v", err)
	}
	if treeRoot := tree.Hash(); !bytes.Equal(treeRoot, plainRoot[:]) {
		t.Fatalf("tree root %x != root %x", treeRoot, plainRoot)
	}
}

// A generated view method promoted from an embedded field is never delegated
// to: the embedding struct is walked against the view schema, so its own
// shadowing field is what gets serialized.
func TestCodegenPromotedViewMethodsNotDelegated(t *testing.T) {
	if _, generated := any(&PromotedViewInner{}).(sszutils.DynamicViewMarshaler); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	view := dynssz.WithViewDescriptor((*PromotedViewSchema)(nil))
	v := &PromotedViewOuter{PromotedViewInner: PromotedViewInner{B: 1}, B: 2}
	want := []byte{2, 0, 0, 0, 0, 0, 0, 0}

	enc, err := ds.MarshalSSZ(v, view)
	if err != nil || !bytes.Equal(enc, want) {
		t.Fatalf("MarshalSSZ = %x, %v; want %x", enc, err, want)
	}
	var stream bytes.Buffer
	if err = ds.MarshalSSZWriter(v, &stream, view); err != nil || !bytes.Equal(stream.Bytes(), want) {
		t.Fatalf("MarshalSSZWriter = %x, %v; want %x", stream.Bytes(), err, want)
	}
	size, err := ds.SizeSSZ(v, view)
	if err != nil || size != 8 {
		t.Fatalf("SizeSSZ = %d, %v; want 8", size, err)
	}
	root, err := ds.HashTreeRoot(v, view)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	plainRoot, err := ds.HashTreeRoot(&PromotedViewSchema{B: 2})
	if err != nil || root != plainRoot {
		t.Fatalf("HashTreeRoot = %x, %v; want the plain root %x", root, err, plainRoot)
	}
	var back PromotedViewOuter
	if err = ds.UnmarshalSSZ(&back, want, view); err != nil || back.B != 2 || back.PromotedViewInner.B != 0 {
		t.Fatalf("UnmarshalSSZ decoded %+v, %v; want B=2 on the outer field only", back, err)
	}
	var streamed PromotedViewOuter
	if err = ds.UnmarshalSSZReader(&streamed, bytes.NewReader(want), len(want), view); err != nil || streamed.B != 2 || streamed.PromotedViewInner.B != 0 {
		t.Fatalf("UnmarshalSSZReader decoded %+v, %v; want B=2 on the outer field only", streamed, err)
	}
}

// A union carries the spec-dependence flags of its variants, so a generated
// parent reaches a child holding one through the spec-aware methods and the
// variant width follows the instance's specs, not the global ones.
func TestCodegenUnionVariantSpecFlags(t *testing.T) {
	if _, generated := any(&UnionSpecParent{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}

	testCodegenPayloadByReflection(t, UnionSpecParent_Payload, UnionSpec_Specs)
	testCodegenPayloadByReflection(t, CompatUnionSpecParent_Payload, UnionSpec_Specs)
	testCodegenPayloadByReflection(t, UnionSpecParent_Payload, nil)
	testCodegenPayloadByReflection(t, CompatUnionSpecParent_Payload, nil)

	dynssz.SetGlobalSpecs(map[string]any{"UNION_WIDTH": uint64(4)})
	defer dynssz.SetGlobalSpecs(nil)
	ds := dynssz.NewDynSsz(UnionSpec_Specs)
	structural := dynssz.NewDynSsz(UnionSpec_Specs, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())

	for _, tc := range []struct {
		name    string
		payload any
	}{
		{"union", &UnionSpecParent_Payload},
		{"compatible-union", &CompatUnionSpecParent_Payload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := structural.MarshalSSZ(tc.payload)
			if err != nil {
				t.Fatalf("structural marshal: %v", err)
			}
			if len(want) != 4+1+4+1+8 {
				t.Fatalf("structural encoding is %d bytes, want 18", len(want))
			}
			marshaler, ok := tc.payload.(sszutils.DynamicMarshaler)
			if !ok {
				t.Fatal("payload has no generated marshaler")
			}
			got, err := marshaler.MarshalSSZDyn(ds, nil)
			if err != nil {
				t.Fatalf("generated marshal: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("generated %x != structural %x", got, want)
			}
			decoded := reflect.New(reflect.TypeOf(tc.payload).Elem()).Interface()
			unmarshaler, ok := decoded.(sszutils.DynamicUnmarshaler)
			if !ok {
				t.Fatal("payload has no generated unmarshaler")
			}
			if err := unmarshaler.UnmarshalSSZDyn(ds, got); err != nil {
				t.Fatalf("generated unmarshal: %v", err)
			}
			if !reflect.DeepEqual(decoded, tc.payload) {
				t.Fatalf("decoded %+v != %+v", decoded, tc.payload)
			}
		})
	}
}

// A present optional value of a fixed-size type occupies the presence byte
// plus the width the instance's specs resolve: valid encodings at every width
// round-trip through the generated buffer decoder, and a region of another
// width is rejected by both engines.
func TestCodegenOptionalSpecSizedValue(t *testing.T) {
	if _, generated := any(&OptSpecHolder{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}

	for _, width := range []int{6, 2, 4} {
		specs := map[string]any{"OPT_INNER_LEN": uint64(width)}
		payload := optSpecHolderPayload(width)
		testCodegenPayloadByReflection(t, payload, specs, dynssz.WithExtendedTypes())
	}

	encoded := map[int][]byte{}
	for _, width := range []int{4, 6} {
		ds := dynssz.NewDynSsz(map[string]any{"OPT_INNER_LEN": uint64(width)}, dynssz.WithExtendedTypes())
		payload := optSpecHolderPayload(width)
		buf, err := ds.MarshalSSZ(&payload)
		if err != nil {
			t.Fatalf("marshal width %d: %v", width, err)
		}
		encoded[width] = buf
	}
	for _, tc := range []struct{ encodedWidth, decodeWidth int }{{4, 6}, {6, 4}} {
		ds := dynssz.NewDynSsz(map[string]any{"OPT_INNER_LEN": uint64(tc.decodeWidth)}, dynssz.WithExtendedTypes())
		refl := dynssz.NewDynSsz(map[string]any{"OPT_INNER_LEN": uint64(tc.decodeWidth)}, dynssz.WithExtendedTypes(), dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
		buf := encoded[tc.encodedWidth]
		generated, ok := any(&OptSpecHolder{}).(sszutils.DynamicUnmarshaler)
		if !ok {
			t.Fatal("holder has no generated unmarshaler")
		}
		if err := generated.UnmarshalSSZDyn(ds, buf); err == nil {
			t.Errorf("generated decoder at width %d accepted an encoding of width %d", tc.decodeWidth, tc.encodedWidth)
		}
		var reflected OptSpecHolder
		if err := refl.UnmarshalSSZ(&reflected, buf); err == nil {
			t.Errorf("reflection at width %d accepted an encoding of width %d", tc.decodeWidth, tc.encodedWidth)
		}
	}
}

// A custom type with spec-aware buffer methods is reached through them by the
// generated streaming decoder as well, so a value written at a width the
// instance's specs resolve is read back at that width on every path.
func TestCodegenCustomStreamDecoderPrefersDynamicMethods(t *testing.T) {
	if _, generated := any(&WidthCustomHolder{}).(sszutils.DynamicDecoder); !generated {
		t.Skip("no generated code present")
	}

	for _, width := range []int{3, 1, 2} {
		specs := map[string]any{"CUSTOM_WIDTH": uint64(width)}
		payload := widthCustomHolderPayload(width)
		testCodegenPayloadByReflection(t, payload, specs)

		ds := dynssz.NewDynSsz(specs)
		var stream bytes.Buffer
		if err := ds.MarshalSSZWriter(&payload, &stream); err != nil {
			t.Fatalf("width %d: stream encode: %v", width, err)
		}
		var decoded WidthCustomHolder
		if err := ds.UnmarshalSSZReader(&decoded, bytes.NewReader(stream.Bytes()), stream.Len()); err != nil {
			t.Fatalf("width %d: stream decode: %v", width, err)
		}
		if !reflect.DeepEqual(decoded, payload) {
			t.Fatalf("width %d: decoded %+v != %+v", width, decoded, payload)
		}
	}
}

// A list element whose size resolves to zero at run time cannot be counted
// from its region: the generated decoders report it, and the reflection type
// cache refuses the type.
func TestCodegenZeroSizeListElementRejected(t *testing.T) {
	unmarshaler, ok := any(&ZeroSizeShellList{}).(sszutils.DynamicUnmarshaler)
	if !ok {
		t.Skip("no generated code present")
	}
	decoder, ok := any(&ZeroSizeShellList{}).(sszutils.DynamicDecoder)
	if !ok {
		t.Fatal("holder has no generated decoder")
	}

	ds := dynssz.NewDynSsz(nil)
	for _, data := range [][]byte{{4, 0, 0, 0}, {4, 0, 0, 0, 0, 0}} {
		if err := unmarshaler.UnmarshalSSZDyn(ds, data); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("buffer decode of %x: err = %v, want ErrInvalidConstraint", data, err)
		}
		if err := decoder.UnmarshalSSZDecoder(ds, sszutils.NewBufferDecoder(data)); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("stream decode of %x: err = %v, want ErrInvalidConstraint", data, err)
		}
		if err := ds.UnmarshalSSZReader(&ZeroSizeShellList{}, bytes.NewReader(data), -1); !errors.Is(err, sszutils.ErrInvalidConstraint) {
			t.Errorf("open-region decode of %x: err = %v, want ErrInvalidConstraint", data, err)
		}
	}

	refl := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	if err := refl.UnmarshalSSZ(&ZeroSizeShellList{}, []byte{4, 0, 0, 0}); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("reflection err = %v, want ErrInvalidConstraint", err)
	}
}

// A custom element stored in a uint8 takes its declared width in every size
// and encoding path of both engines.
func TestCodegenWideByteCustomElements(t *testing.T) {
	if _, generated := any(&WideByteCustomHolder{}).(sszutils.DynamicSizer); !generated {
		t.Skip("no generated code present")
	}

	testCodegenPayloadByReflection(t, WideByteCustomHolder_Payload, nil)

	refl := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	holder := WideByteCustomHolder_Payload
	encoded, err := refl.MarshalSSZ(&holder)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if want := 4 + 3*4 + 1 + 2*4; len(encoded) != want {
		t.Fatalf("encoding is %d bytes, want %d", len(encoded), want)
	}
	if size, err := refl.SizeSSZ(&holder); err != nil || size != len(encoded) {
		t.Fatalf("size %d err %v, want %d", size, err, len(encoded))
	}
}

// A big.Int limit stated through the spec bounds the value in generated code as
// a static one does, and the resolved value is the one that counts.
func TestCodegenBigIntLimitFromSpec(t *testing.T) {
	if _, generated := any(&BigIntSpecLimit{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}

	// A 21-byte magnitude, so the payload is 22 bytes with its sign byte.
	huge := new(big.Int).Lsh(big.NewInt(1), 160)

	for _, tc := range []struct {
		name     string
		limit    uint64
		accepted bool
	}{
		{"below the payload", 5, false},
		{"above the payload", 64, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := dynssz.NewDynSsz(map[string]any{"BIGINT_SPEC_MAX": tc.limit}, dynssz.WithExtendedTypes())

			data, err := ds.MarshalSSZ(&BigIntSpecLimit{B: huge})
			if accepted := err == nil; accepted != tc.accepted {
				t.Fatalf("marshal err = %v, accepted = %v, want accepted = %v", err, accepted, tc.accepted)
			}

			// The streaming encoder is generated separately from the buffer
			// marshaller and has to reach the same verdict: writing a value the
			// buffer path refuses puts SSZ on the wire that nothing can decode,
			// and the writer reports no error of its own.
			var stream bytes.Buffer
			streamErr := ds.MarshalSSZWriter(&BigIntSpecLimit{B: huge}, &stream)
			if accepted := streamErr == nil; accepted != tc.accepted {
				t.Fatalf("MarshalSSZWriter err = %v, accepted = %v, want accepted = %v", streamErr, accepted, tc.accepted)
			}

			if !tc.accepted {
				return
			}
			if !bytes.Equal(stream.Bytes(), data) {
				t.Errorf("streamed %x, buffered %x", stream.Bytes(), data)
			}
			if err := ds.UnmarshalSSZ(&BigIntSpecLimit{}, data); err != nil {
				t.Errorf("round trip: %v", err)
			}
			if err := ds.UnmarshalSSZ(&BigIntSpecLimit{}, stream.Bytes()); err != nil {
				t.Errorf("round trip of the streamed bytes: %v", err)
			}
		})
	}
}

// A size expression resolving past the SSZ size limit is refused by both
// engines. Where the platform's int is the wider bound they name the same
// condition; where it is the narrower one the generated engine takes the size
// through a sizer, whose int return holds no room for which condition it
// refused on, so it reports the size limit while reflection still separates
// the two.
func TestSizeExpressionPastTheLimitRefusedAlikeByBothEngines(t *testing.T) {
	if _, generated := any(&SimpleTypesWithSpecs{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}

	// Four-byte elements, so a count above a quarter of the limit states a
	// vector larger than any SSZ value.
	specs := map[string]any{"VEC32_SIZE": uint64(sszutils.MaxSszSize/4) + 1}
	value := &SimpleTypesWithSpecs{}

	generated := dynssz.NewDynSsz(specs)
	reflection := dynssz.NewDynSsz(specs, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())

	_, genErr := generated.SizeSSZ(value)
	_, reflErr := reflection.SizeSSZ(value)

	if genErr == nil || reflErr == nil {
		t.Fatalf("a size past the limit was accepted: generated=%v reflection=%v", genErr, reflErr)
	}
	if !errors.Is(genErr, sszutils.ErrSszSizeExceeded) {
		t.Errorf("generated: err = %v, want the size refused", genErr)
	}
	if sszutils.MaxSszSize == math.MaxInt {
		if !errors.Is(reflErr, sszutils.ErrPlatformOverflow) {
			t.Errorf("reflection: err = %v, want a size only a wider int would hold", reflErr)
		}
		return
	}
	if !errors.Is(reflErr, sszutils.ErrSszSizeExceeded) {
		t.Errorf("reflection: err = %v, want the size refused", reflErr)
	}
	if errors.Is(genErr, sszutils.ErrPlatformOverflow) || errors.Is(reflErr, sszutils.ErrPlatformOverflow) {
		t.Errorf("the size limit was reported as a platform overflow:\n  generated  %v\n  reflection %v", genErr, reflErr)
	}
}

// TestCodegenSpecLimit checks that a generated parent enforces a nested child's
// spec-resolved limit with the caller's specs on every path: a limit resolving
// below the static tag refuses what the static tag allows, one resolving above
// it accepts what the static tag refuses, and both engines agree.
func TestCodegenSpecLimit(t *testing.T) {
	if _, generated := any(&SpecLimitParent{}).(sszutils.DynamicUnmarshaler); !generated {
		t.Skip("no generated code present")
	}

	three := SpecLimitParent{X: 1, C: SpecLimitChild{Items: []uint64{1, 2, 3}}, L: []SpecLimitChild{{Items: []uint64{4, 5, 6}}}}
	five := SpecLimitParent{X: 1, C: SpecLimitChild{Items: []uint64{1, 2, 3, 4, 5}}, L: []SpecLimitChild{{Items: []uint64{6, 7, 8, 9, 10}}}}
	wideSpecs := map[string]any{"SPEC_LIMIT_MAX": uint64(8)}

	testCodegenPayloadByReflection(t, three, nil)
	testCodegenPayloadByReflection(t, five, wideSpecs)

	wide := dynssz.NewDynSsz(wideSpecs)
	rawThree, err := wide.MarshalSSZ(&three)
	if err != nil {
		t.Fatalf("marshal three: %v", err)
	}
	rawFive, err := wide.MarshalSSZ(&five)
	if err != nil {
		t.Fatalf("marshal five: %v", err)
	}

	refuse := func(t *testing.T, ds *dynssz.DynSsz, value *SpecLimitParent, raw []byte) {
		t.Helper()
		if _, err := ds.MarshalSSZ(value); err == nil {
			t.Error("MarshalSSZ accepted a value over the resolved limit")
		}
		if err := ds.MarshalSSZWriter(value, &bytes.Buffer{}); err == nil {
			t.Error("MarshalSSZWriter accepted a value over the resolved limit")
		}
		if _, err := ds.HashTreeRoot(value); err == nil {
			t.Error("HashTreeRoot accepted a value over the resolved limit")
		}
		if err := ds.UnmarshalSSZ(&SpecLimitParent{}, raw); err == nil {
			t.Error("UnmarshalSSZ accepted input over the resolved limit")
		}
		if err := ds.UnmarshalSSZReader(&SpecLimitParent{}, bytes.NewReader(raw), len(raw)); err == nil {
			t.Error("UnmarshalSSZReader accepted input over the resolved limit")
		}
	}

	accept := func(t *testing.T, ds *dynssz.DynSsz, value *SpecLimitParent, raw []byte) {
		t.Helper()
		if out, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(out, raw) {
			t.Errorf("MarshalSSZ = %x (%v), want %x", out, err, raw)
		}
		var w bytes.Buffer
		if err := ds.MarshalSSZWriter(value, &w); err != nil || !bytes.Equal(w.Bytes(), raw) {
			t.Errorf("MarshalSSZWriter = %x (%v), want %x", w.Bytes(), err, raw)
		}
		if _, err := ds.HashTreeRoot(value); err != nil {
			t.Errorf("HashTreeRoot: %v", err)
		}
		var back SpecLimitParent
		if err := ds.UnmarshalSSZ(&back, raw); err != nil {
			t.Errorf("UnmarshalSSZ: %v", err)
		}
		var backReader SpecLimitParent
		if err := ds.UnmarshalSSZReader(&backReader, bytes.NewReader(raw), len(raw)); err != nil {
			t.Errorf("UnmarshalSSZReader: %v", err)
		}
	}

	narrow := dynssz.NewDynSsz(map[string]any{"SPEC_LIMIT_MAX": uint64(2)})
	refuse(t, narrow, &three, rawThree)

	static := dynssz.NewDynSsz(nil)
	accept(t, static, &three, rawThree)
	refuse(t, static, &five, rawFive)

	accept(t, wide, &five, rawFive)
}

// TestCodegenLegacyNoDelegationSpecs checks that WithNoDelegation doesn't call
// SpecLimitChild's -legacy static methods, which use the global specs. Results
// must match pure reflection whatever the global specs are.
func TestCodegenLegacyNoDelegationSpecs(t *testing.T) {
	if _, generated := any(&SpecLimitChild{}).(sszutils.FastsszBufferMarshaler); !generated {
		t.Skip("no generated code present")
	}
	t.Cleanup(func() { dynssz.SetGlobalSpecs(nil) })

	value := &SpecLimitParent{X: 1, C: SpecLimitChild{Items: []uint64{1, 2, 3}}, L: []SpecLimitChild{{Items: []uint64{4, 5, 6}}}}
	for _, globalMax := range []uint64{2, 64} {
		for _, local := range []map[string]any{nil, {"SPEC_LIMIT_MAX": uint64(4)}} {
			t.Run(fmt.Sprintf("global=%d/local=%v", globalMax, local), func(t *testing.T) {
				dynssz.SetGlobalSpecs(map[string]any{"SPEC_LIMIT_MAX": globalMax})

				ref := dynssz.NewDynSsz(local, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
				wantBytes, err := ref.MarshalSSZ(value)
				if err != nil {
					t.Fatalf("reference marshal: %v", err)
				}
				wantRoot, err := ref.HashTreeRoot(value)
				if err != nil {
					t.Fatalf("reference root: %v", err)
				}

				for name, ds := range map[string]*dynssz.DynSsz{
					"no-delegation": dynssz.NewDynSsz(local, dynssz.WithNoDelegation()),
					"default":       dynssz.NewDynSsz(local),
				} {
					if got, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(got, wantBytes) {
						t.Errorf("%s: MarshalSSZ = %x, %v; want %x", name, got, err, wantBytes)
					}
					var buf bytes.Buffer
					if err := ds.MarshalSSZWriter(value, &buf); err != nil || !bytes.Equal(buf.Bytes(), wantBytes) {
						t.Errorf("%s: MarshalSSZWriter = %x, %v; want %x", name, buf.Bytes(), err, wantBytes)
					}
					if got, err := ds.SizeSSZ(value); err != nil || got != len(wantBytes) {
						t.Errorf("%s: SizeSSZ = %d, %v; want %d", name, got, err, len(wantBytes))
					}
					if got, err := ds.HashTreeRoot(value); err != nil || got != wantRoot {
						t.Errorf("%s: HashTreeRoot = %x, %v; want %x", name, got, err, wantRoot)
					}
					decoded := &SpecLimitParent{}
					if err := ds.UnmarshalSSZ(decoded, wantBytes); err != nil || !reflect.DeepEqual(decoded, value) {
						t.Errorf("%s: UnmarshalSSZ = %+v, %v; want %+v", name, decoded, err, value)
					}
					decoded = &SpecLimitParent{}
					if err := ds.UnmarshalSSZReader(decoded, bytes.NewReader(wantBytes), len(wantBytes)); err != nil || !reflect.DeepEqual(decoded, value) {
						t.Errorf("%s: UnmarshalSSZReader = %+v, %v; want %+v", name, decoded, err, value)
					}
				}
			})
		}
	}
	// Results don't change while the global specs are swapped.
	t.Run("concurrent global swaps", func(t *testing.T) {
		dynssz.SetGlobalSpecs(nil)
		ref := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
		wantBytes, err := ref.MarshalSSZ(value)
		if err != nil {
			t.Fatalf("reference marshal: %v", err)
		}
		wantRoot, err := ref.HashTreeRoot(value)
		if err != nil {
			t.Fatalf("reference root: %v", err)
		}

		stop := make(chan struct{})
		swapped := make(chan struct{})
		go func() {
			defer close(swapped)
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					dynssz.SetGlobalSpecs(map[string]any{"SPEC_LIMIT_MAX": []uint64{2, 64}[i%2]})
				}
			}
		}()

		var wg sync.WaitGroup
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ds := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation())
				for i := 0; i < 200; i++ {
					if got, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(got, wantBytes) {
						t.Errorf("MarshalSSZ = %x, %v; want %x", got, err, wantBytes)
						return
					}
					if got, err := ds.HashTreeRoot(value); err != nil || got != wantRoot {
						t.Errorf("HashTreeRoot = %x, %v; want %x", got, err, wantRoot)
						return
					}
					decoded := &SpecLimitParent{}
					if err := ds.UnmarshalSSZ(decoded, wantBytes); err != nil || !reflect.DeepEqual(decoded, value) {
						t.Errorf("UnmarshalSSZ = %+v, %v; want %+v", decoded, err, value)
						return
					}
				}
			}()
		}
		wg.Wait()
		close(stop)
		<-swapped
	})
}

// TestCodegenTypeHintOverride checks that a field declaring an SSZ type for a
// generated type is described inline by the generator as it is by the
// reflection engine, instead of being delegated to the type's own methods,
// which hash its declared shape.
func TestCodegenTypeHintOverride(t *testing.T) {
	testCodegenPayloadByReflection(t, TypeHintOverride_Payload, nil)
}

// TestCodegenSameRunCustomWidth checks a same-run type with a spec-driven width,
// declared custom by its holder's fields with and without a declared width,
// against the reflection engine at the static width and at a narrower one.
func TestCodegenSameRunCustomWidth(t *testing.T) {
	if _, generated := any(&SpecWidthHolder{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	testCodegenPayloadByReflection(t, specWidthHolderPayload(8), nil)
	testCodegenPayloadByReflection(t, specWidthHolderPayload(4), map[string]any{"SPEC_WIDTH": uint64(4)})
}

// TestCodegenFastsszWidthCustom checks a static custom type with the fastssz
// surface only and no declared width: both engines read its width from
// SizeSSZ on a zero value and agree on bytes, size and root.
func TestCodegenFastsszWidthCustom(t *testing.T) {
	if _, generated := any(&FsWidthHolder{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	testCodegenPayloadByReflection(t, FsWidthHolder_Payload, nil)
}

// TestCodegenZeroWidthListElement checks that a list of custom elements whose
// run-time width is zero is refused on every generated path, as the reflection
// engine refuses the type: two lengths would otherwise share one encoding.
func TestCodegenZeroWidthListElement(t *testing.T) {
	if _, generated := any(&ZeroWidthList{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	ds := dynssz.NewDynSsz(nil)
	value := &ZeroWidthList{L: []zeroWidthCustom{{}, {}}}

	if _, err := ds.MarshalSSZ(value); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("MarshalSSZ err = %v, want the zero-width refusal", err)
	}
	if err := ds.MarshalSSZWriter(value, &bytes.Buffer{}); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("MarshalSSZWriter err = %v, want the zero-width refusal", err)
	}
	if _, err := ds.HashTreeRoot(value); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("HashTreeRoot err = %v, want the zero-width refusal", err)
	}
	if err := ds.UnmarshalSSZ(&ZeroWidthList{}, []byte{4, 0, 0, 0}); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("UnmarshalSSZ err = %v, want the zero-width refusal", err)
	}
	if err := ds.UnmarshalSSZReader(&ZeroWidthList{}, bytes.NewReader([]byte{4, 0, 0, 0}), 4); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("UnmarshalSSZReader err = %v, want the zero-width refusal", err)
	}
	if _, err := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()).MarshalSSZ(value); !errors.Is(err, sszutils.ErrInvalidConstraint) {
		t.Errorf("reflection err = %v, want the zero-width refusal", err)
	}
}

// TestCodegenZeroWidthShapes checks that a zero-width custom type reached
// through a wrapper element, a container element or an optional-list is
// refused on every generated path and by the reflection engine, one holder
// per shape so that each guard is the one that answers.
func TestCodegenZeroWidthShapes(t *testing.T) {
	if _, generated := any(&ZeroWidthWrapperList{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	shapes := map[string]struct {
		value any
		fresh func() any
	}{
		"wrapper element": {
			&ZeroWidthWrapperList{W: []dynssz.TypeWrapper[struct{ Data zeroWidthCustom }, zeroWidthCustom]{{}, {}}},
			func() any { return &ZeroWidthWrapperList{} },
		},
		"container element": {&ZeroWidthShellList{S: []ZeroWidthShell{{}, {}}}, func() any { return &ZeroWidthShellList{} }},
		"optional-list":     {&ZeroWidthOptionalList{O: &zeroWidthCustom{}}, func() any { return &ZeroWidthOptionalList{} }},
	}
	ds := dynssz.NewDynSsz(nil)
	refl := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
	raw := []byte{4, 0, 0, 0}
	for name, shape := range shapes {
		t.Run(name, func(t *testing.T) {
			if _, err := ds.MarshalSSZ(shape.value); !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Errorf("MarshalSSZ err = %v, want the zero-width refusal", err)
			}
			if err := ds.MarshalSSZWriter(shape.value, &bytes.Buffer{}); !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Errorf("MarshalSSZWriter err = %v, want the zero-width refusal", err)
			}
			if _, err := ds.HashTreeRoot(shape.value); !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Errorf("HashTreeRoot err = %v, want the zero-width refusal", err)
			}
			if err := ds.UnmarshalSSZ(shape.fresh(), raw); !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Errorf("UnmarshalSSZ err = %v, want the zero-width refusal", err)
			}
			if err := ds.UnmarshalSSZReader(shape.fresh(), bytes.NewReader(raw), len(raw)); !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Errorf("UnmarshalSSZReader err = %v, want the zero-width refusal", err)
			}
			if _, err := refl.MarshalSSZ(shape.value); !errors.Is(err, sszutils.ErrInvalidConstraint) {
				t.Errorf("reflection err = %v, want the zero-width refusal", err)
			}
		})
	}
}

// TestCodegenZeroWidthOptional checks that a zero-width custom type in a
// regular optional, whose presence byte keeps the encoding unambiguous,
// marshals, hashes and round-trips like the reflection engine.
func TestCodegenZeroWidthOptional(t *testing.T) {
	if _, generated := any(&ZeroWidthOptional{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	testCodegenPayloadByReflection(t, ZeroWidthOptional_Payload, nil, dynssz.WithExtendedTypes())
}

// plainSpecs resolves like the wrapped instance but caches no spec set, so
// generated code resolves the set on every call through it.
type plainSpecs struct {
	inner sszutils.DynamicSpecs
}

func (p plainSpecs) ResolveSpecValue(name string) (bool, uint64, error) {
	return p.inner.ResolveSpecValue(name)
}

// A generated type serializes the same bytes through the caching DynSsz and
// through a DynamicSpecs without a cache, on the first call and on repeats,
// and an instance with other spec values resolves its own set.
func TestCodegenSpecSetCache(t *testing.T) {
	marshaler, generated := any(&SimpleTypesWithSpecs_Payload).(interface {
		MarshalSSZDyn(sszutils.DynamicSpecs, []byte) ([]byte, error)
	})
	if !generated {
		t.Skip("no generated code present")
	}

	ds := dynssz.NewDynSsz(SimpleTypesWithSpecs_Specs)
	want, err := ds.MarshalSSZ(&SimpleTypesWithSpecs_Payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again, err := ds.MarshalSSZ(&SimpleTypesWithSpecs_Payload)
	if err != nil {
		t.Fatalf("second marshal: %v", err)
	}
	if !bytes.Equal(again, want) {
		t.Fatalf("second marshal encoded %x, want %x", again, want)
	}

	got, err := marshaler.MarshalSSZDyn(plainSpecs{inner: ds}, nil)
	if err != nil {
		t.Fatalf("marshal through plain specs: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("plain specs encoded %x, want %x", got, want)
	}

	// Another instance with other spec values resolves its own set: the
	// static sizes differ from the specs above, so the encoding differs.
	other, err := dynssz.NewDynSsz(nil).MarshalSSZ(&SimpleTypesWithSpecs_Payload)
	if err == nil && bytes.Equal(other, want) {
		t.Fatal("instances share a spec set")
	}
}

// A view resolves only its own expressions: with ONLY_B undefined and no
// static fallback for it, view B is refused while view A, which never
// declared ONLY_B, serializes; each view keeps a spec set of its own.
func TestCodegenSpecSetPerView(t *testing.T) {
	if _, generated := any(&SpecViewIsolation_Base{}).(sszutils.DynamicViewMarshaler); !generated {
		t.Skip("no generated code present")
	}

	ds := dynssz.NewDynSsz(map[string]any{"ONLY_A": uint64(6)})
	value := &SpecViewIsolation_Base{V: []uint16{1, 2, 3, 4, 5, 6}}

	got, err := ds.MarshalSSZ(value, dynssz.WithViewDescriptor((*SpecViewIsolation_ViewA)(nil)))
	if err != nil {
		t.Fatalf("view A: %v", err)
	}
	if len(got) != 12 {
		t.Fatalf("view A encoded %d bytes, want 12 (ONLY_A=6 elements of 2 bytes)", len(got))
	}

	// The size path has no error channel: it refuses with -1, which is
	// reported as a size the type cannot represent.
	if _, err = ds.MarshalSSZ(value, dynssz.WithViewDescriptor((*SpecViewIsolation_ViewB)(nil))); err == nil {
		t.Fatal("view B serialized without ONLY_B defined")
	}
}

// A view served by two data types keeps a spec set per type: T1 inlines the
// child, so its set numbers the child's width before the view's own length,
// while T2 delegates the child and reaches its width after the length. One
// shared set would hand each the other's values. Whichever type serializes
// first, both encode as reflection does.
func TestCodegenSpecSetSharedView(t *testing.T) {
	if _, generated := any(&SpecViewShared_T1{}).(sszutils.DynamicViewMarshaler); !generated {
		t.Skip("no generated code present")
	}

	specs := map[string]any{"SHARED_W": uint64(3), "SHARED_V": uint64(5)}
	t1 := &SpecViewShared_T1{Child: &SpecViewShared_ChildPlain{W: []uint16{1, 2, 3}}, V: []uint16{4, 5, 6, 7, 8}}
	t2 := &SpecViewShared_T2{Child: &SpecViewShared_ChildGen{W: []uint16{1, 2, 3}}, V: []uint16{4, 5, 6, 7, 8}}
	view := dynssz.WithViewDescriptor((*SpecViewShared_View)(nil))

	refl := dynssz.NewDynSsz(specs, dynssz.WithNoFastSsz(), dynssz.WithNoDelegation())
	want1, err := refl.MarshalSSZ(t1, view)
	if err != nil {
		t.Fatalf("reflection T1: %v", err)
	}
	want2, err := refl.MarshalSSZ(t2, view)
	if err != nil {
		t.Fatalf("reflection T2: %v", err)
	}
	if !bytes.Equal(want1, want2) || len(want1) != 16 {
		t.Fatalf("reflection encodings differ or are not 16 bytes: %x, %x", want1, want2)
	}

	for _, order := range []string{"T1 first", "T2 first"} {
		t.Run(order, func(t *testing.T) {
			ds := dynssz.NewDynSsz(specs)
			marshal := func() {
				got1, err := ds.MarshalSSZ(t1, view)
				if err != nil {
					t.Fatalf("T1: %v", err)
				}
				got2, err := ds.MarshalSSZ(t2, view)
				if err != nil {
					t.Fatalf("T2: %v", err)
				}
				if !bytes.Equal(got1, want1) || !bytes.Equal(got2, want2) {
					t.Fatalf("T1 %x, T2 %x, want %x", got1, got2, want1)
				}
			}
			if order == "T2 first" {
				if _, err := ds.MarshalSSZ(t2, view); err != nil {
					t.Fatalf("T2: %v", err)
				}
			}
			marshal()
			marshal()
		})
	}
}

// TestCodegenAnnotationJoin checks that the TypeWrapper and union fields of
// AnnotatedRootsHolder keep the annotation's root size under their own limit,
// in generated code and reflection. Expected bytes and root are built by hand.
func TestCodegenAnnotationJoin(t *testing.T) {
	if _, generated := any(&AnnotatedRootsHolder{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}

	roots := AnnotatedRoots{bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)}
	value := &AnnotatedRootsHolder{
		C:  AnnotatedRootsField{Data: roots},
		W:  dynssz.TypeWrapper[AnnotatedRootsField, AnnotatedRoots]{Data: roots},
		U:  dynssz.Union[AnnotatedRootsField]{Variant: 0, Data: roots},
		CU: dynssz.CompatibleUnion[AnnotatedRootsField]{Variant: 1, Data: roots},
	}

	// List[Vector[byte,32],4]: the two roots back to back, no inner offsets.
	list := append(bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)...)
	hash := func(a, b []byte) []byte {
		sum := sha256.Sum256(append(append([]byte{}, a...), b...))
		return sum[:]
	}
	word := func(v byte) []byte { w := make([]byte, 32); w[0] = v; return w }
	listRoot := hash(hash(hash(list[:32], list[32:]), hash(word(0), word(0))), word(2))

	u32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	wantBytes := bytes.Join([][]byte{
		u32(16), u32(84), u32(148), u32(213),
		u32(4), list, // C
		list,                       // W
		append([]byte{0}, list...), // U
		append([]byte{1}, list...), // CU
	}, nil)
	var wantRoot [32]byte
	copy(wantRoot[:], hash(hash(listRoot, listRoot), hash(hash(listRoot, word(0)), hash(listRoot, word(1)))))

	for name, ds := range map[string]*dynssz.DynSsz{
		"generated":  dynssz.NewDynSsz(nil),
		"reflection": dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()),
	} {
		if got, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(got, wantBytes) {
			t.Errorf("%s: MarshalSSZ = %x, %v; want %x", name, got, err, wantBytes)
		}
		var buf bytes.Buffer
		if err := ds.MarshalSSZWriter(value, &buf); err != nil || !bytes.Equal(buf.Bytes(), wantBytes) {
			t.Errorf("%s: MarshalSSZWriter = %x, %v; want %x", name, buf.Bytes(), err, wantBytes)
		}
		if size, err := ds.SizeSSZ(value); err != nil || size != len(wantBytes) {
			t.Errorf("%s: SizeSSZ = %d, %v; want %d", name, size, err, len(wantBytes))
		}
		if got, err := ds.HashTreeRoot(value); err != nil || got != wantRoot {
			t.Errorf("%s: HashTreeRoot = %x, %v; want %x", name, got, err, wantRoot)
		}
		decoded := &AnnotatedRootsHolder{}
		if err := ds.UnmarshalSSZ(decoded, wantBytes); err != nil || !reflect.DeepEqual(decoded, value) {
			t.Errorf("%s: UnmarshalSSZ = %+v, %v; want %+v", name, decoded, err, value)
		}
		decoded = &AnnotatedRootsHolder{}
		if err := ds.UnmarshalSSZReader(decoded, bytes.NewReader(wantBytes), len(wantBytes)); err != nil || !reflect.DeepEqual(decoded, value) {
			t.Errorf("%s: UnmarshalSSZReader = %+v, %v; want %+v", name, decoded, err, value)
		}
	}
}

// A union variant sized purely by a spec expression occupies exactly its
// resolved width in the union region: the generated decoders must reject a
// short region and a region with trailing bytes as the reflection engine does,
// on every variant kind and both union flavours.
func TestCodegenUnionSpecOnlyVariants(t *testing.T) {
	refDs := dynssz.NewDynSsz(UnionSpecOnly_Specs, dynssz.WithNoFastSsz(), dynssz.WithNoFastHash(), dynssz.WithNoDelegation())
	genDs := dynssz.NewDynSsz(UnionSpecOnly_Specs)

	for i, value := range UnionSpecOnly_Values {
		compat := UnionSpecOnlyCompat{U: dynssz.CompatibleUnion[UnionSpecOnlyVariants]{Variant: uint8(i + 1), Data: value.Data}}
		classic := UnionSpecOnlyClassic{U: dynssz.Union[UnionSpecOnlyVariants]{Variant: uint8(i), Data: value.Data}}
		testCodegenPayloadByReflection(t, compat, UnionSpecOnly_Specs)
		testCodegenPayloadByReflection(t, classic, UnionSpecOnly_Specs)

		for _, tc := range []struct {
			name    string
			target  func() any
			encoded []byte
		}{
			{"compat", func() any { return &UnionSpecOnlyCompat{} }, mustMarshal(t, genDs, compat)},
			{"classic", func() any { return &UnionSpecOnlyClassic{} }, mustMarshal(t, genDs, classic)},
		} {
			exact := tc.encoded
			if len(exact) != 4+1+value.Size {
				t.Fatalf("variant %d %s: encoded to %d bytes, want %d", i, tc.name, len(exact), 4+1+value.Size)
			}
			for _, in := range []struct {
				name string
				buf  []byte
				want error
			}{
				{"selector only", exact[:5], sszutils.ErrUnexpectedEOF},
				{"short", exact[:len(exact)-1], sszutils.ErrUnexpectedEOF},
				{"trailing", append(append([]byte{}, exact...), 0, 0, 0, 0, 0), sszutils.ErrOffset},
			} {
				for _, engine := range []struct {
					name string
					ds   *dynssz.DynSsz
				}{{"reflection", refDs}, {"generated", genDs}} {
					for _, path := range []struct {
						name   string
						decode func(any, []byte) error
					}{
						{"buffer", func(v any, b []byte) error { return engine.ds.UnmarshalSSZ(v, b) }},
						{"reader", func(v any, b []byte) error { return engine.ds.UnmarshalSSZReader(v, bytes.NewReader(b), len(b)) }},
					} {
						err := path.decode(tc.target(), in.buf)
						if err == nil {
							t.Errorf("variant %d %s %s %s %s: accepted %x", i, tc.name, in.name, engine.name, path.name, in.buf)
						} else if engine.name == "generated" && path.name == "buffer" && !errors.Is(err, in.want) {
							t.Errorf("variant %d %s %s %s %s: got %v, want %v", i, tc.name, in.name, engine.name, path.name, err, in.want)
						}
					}
				}
			}
		}
	}
}

func mustMarshal(t *testing.T, ds *dynssz.DynSsz, v any) []byte {
	t.Helper()
	out, err := ds.MarshalSSZ(v)
	if err != nil {
		t.Fatalf("MarshalSSZ: %v", err)
	}
	return out
}

// A named uint128 held as words with generated methods must hash like its
// inline twin wherever it sits: packed as a list or vector element, as a
// whole chunk as a field, and as a standalone root.
func TestCodegenWordUint128Element(t *testing.T) {
	if _, generated := any(&GenU128{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	testCodegenPayloadByReflection(t, GenU128Holder_Payload, nil)

	ds := dynssz.NewDynSsz(nil)
	got, err := ds.HashTreeRoot(&GenU128Holder_Payload)
	if err != nil {
		t.Fatalf("HashTreeRoot: %v", err)
	}
	want, err := ds.HashTreeRoot(&GenU128HolderRef_Payload)
	if err != nil {
		t.Fatalf("reference HashTreeRoot: %v", err)
	}
	if got != want {
		t.Fatalf("holder root %x != inline reference %x", got[:8], want[:8])
	}
	tree, err := ds.GetTree(&GenU128Holder_Payload)
	if err != nil {
		t.Fatalf("GetTree: %v", err)
	}
	if !bytes.Equal(tree.Hash(), want[:]) {
		t.Fatalf("tree root %x != inline reference %x", tree.Hash()[:8], want[:8])
	}

	for _, elem := range []any{&GenU128{11, 12}, &GenU128Wrap{Data: [2]uint64{11, 12}}} {
		hasher, ok := elem.(sszutils.FastsszHashRoot)
		if !ok {
			t.Fatalf("%T has no generated HashTreeRoot", elem)
		}
		standalone, err := hasher.HashTreeRoot()
		if err != nil {
			t.Fatalf("%T standalone HashTreeRoot: %v", elem, err)
		}
		engine, err := ds.HashTreeRoot(elem)
		if err != nil {
			t.Fatalf("%T engine HashTreeRoot: %v", elem, err)
		}
		if standalone != engine {
			t.Fatalf("%T standalone root %x != engine root %x", elem, standalone[:8], engine[:8])
		}
	}
}

// unknownViewHolder nests UnknownView_Base; its view swaps in a generated type
// UnknownView_Base was not generated for.
type unknownViewHolder struct {
	X UnknownView_Base
	Y uint8
}

type unknownViewHolderView struct {
	X UnknownView_Dyn
	Y uint8
}

// A generated type passed as a view its data type was not generated for falls
// back to the reflection walk, at the top level and as a field, while the
// type's own view still runs its generated code.
func TestCodegenUnknownGeneratedView(t *testing.T) {
	if _, generated := any(&UnknownView_Base{}).(sszutils.DynamicViewSizer); !generated {
		t.Skip("no generated code present")
	}
	value := &UnknownView_Base{A: 0x0102030405060708, B: []byte{0xaa, 0xbb}, C: 0x090a0b0c, D: [2]uint64{7, 8}}

	chunk := func(b []byte) []byte { return append(append([]byte{}, b...), make([]byte, 32-len(b))...) }
	le64 := func(v uint64) []byte { return binary.LittleEndian.AppendUint64(nil, v) }
	le32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	hash := func(a, b []byte) []byte { h := sha256.Sum256(append(append([]byte{}, a...), b...)); return h[:] }
	rootB := hash(chunk(value.B), chunk([]byte{2}))
	root := func(r []byte) (out [32]byte) { copy(out[:], r); return out }

	for _, tc := range []struct {
		name      string
		view      any
		wantBytes []byte
		wantRoot  [32]byte
	}{
		{"dynamic", (*UnknownView_Dyn)(nil),
			bytes.Join([][]byte{le64(value.A), le32(16), le32(value.C), value.B}, nil),
			root(hash(hash(chunk(le64(value.A)), rootB), hash(chunk(le32(value.C)), make([]byte, 32))))},
		{"static", (*UnknownView_Static)(nil),
			append(le64(value.A), le32(value.C)...),
			root(hash(chunk(le64(value.A)), chunk(le32(value.C))))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, ds := range map[string]*dynssz.DynSsz{
				"generated":  dynssz.NewDynSsz(nil),
				"reflection": dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()),
			} {
				opt := dynssz.WithViewDescriptor(tc.view)
				call := func(op string, fn func() error) {
					t.Helper()
					defer func() {
						if r := recover(); r != nil {
							t.Errorf("%s %s: panic: %v", name, op, r)
						}
					}()
					if err := fn(); err != nil {
						t.Errorf("%s %s: %v", name, op, err)
					}
				}
				call("MarshalSSZ", func() error {
					got, err := ds.MarshalSSZ(value, opt)
					if err == nil && !bytes.Equal(got, tc.wantBytes) {
						err = fmt.Errorf("got %x, want %x", got, tc.wantBytes)
					}
					return err
				})
				call("MarshalSSZTo", func() error {
					got, err := ds.MarshalSSZTo(value, []byte{0xee}, opt)
					if err == nil && !bytes.Equal(got, append([]byte{0xee}, tc.wantBytes...)) {
						err = fmt.Errorf("got %x", got)
					}
					return err
				})
				call("MarshalSSZWriter", func() error {
					var buf bytes.Buffer
					err := ds.MarshalSSZWriter(value, &buf, opt)
					if err == nil && !bytes.Equal(buf.Bytes(), tc.wantBytes) {
						err = fmt.Errorf("got %x", buf.Bytes())
					}
					return err
				})
				call("SizeSSZ", func() error {
					size, err := ds.SizeSSZ(value, opt)
					if err == nil && size != len(tc.wantBytes) {
						err = fmt.Errorf("got %d, want %d", size, len(tc.wantBytes))
					}
					return err
				})
				call("HashTreeRoot", func() error {
					got, err := ds.HashTreeRoot(value, opt)
					if err == nil && got != tc.wantRoot {
						err = fmt.Errorf("got %x, want %x", got, tc.wantRoot)
					}
					return err
				})
				call("GetTree", func() error {
					tree, err := ds.GetTree(value, opt)
					if err == nil && !bytes.Equal(tree.Hash(), tc.wantRoot[:]) {
						err = fmt.Errorf("got %x, want %x", tree.Hash(), tc.wantRoot)
					}
					return err
				})
				for _, reader := range []bool{false, true} {
					call(fmt.Sprintf("Unmarshal(reader=%v)", reader), func() error {
						decoded := &UnknownView_Base{}
						var err error
						if reader {
							err = ds.UnmarshalSSZReader(decoded, bytes.NewReader(tc.wantBytes), len(tc.wantBytes), opt)
						} else {
							err = ds.UnmarshalSSZ(decoded, tc.wantBytes, opt)
						}
						if err == nil && (decoded.A != value.A || decoded.C != value.C || (tc.name == "dynamic" && !bytes.Equal(decoded.B, value.B))) {
							err = fmt.Errorf("decoded %+v", decoded)
						}
						return err
					})
				}
			}
		})
	}

	t.Run("nested field", func(t *testing.T) {
		holder := &unknownViewHolder{X: *value, Y: 9}
		ref := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())
		opt := dynssz.WithViewDescriptor((*unknownViewHolderView)(nil))
		want, err := ref.MarshalSSZ(holder, opt)
		if err != nil {
			t.Fatal(err)
		}
		wantRoot, err := ref.HashTreeRoot(holder, opt)
		if err != nil {
			t.Fatal(err)
		}
		ds := dynssz.NewDynSsz(nil)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic: %v", r)
				}
			}()
			if got, err := ds.MarshalSSZ(holder, opt); err != nil || !bytes.Equal(got, want) {
				t.Errorf("MarshalSSZ = %x, %v; want %x", got, err, want)
			}
			if got, err := ds.HashTreeRoot(holder, opt); err != nil || got != wantRoot {
				t.Errorf("HashTreeRoot = %x, %v; want %x", got, err, wantRoot)
			}
		}()
	})

	t.Run("own view stays delegated", func(t *testing.T) {
		ds := dynssz.NewDynSsz(nil)
		base := reflect.TypeOf(&UnknownView_Base{})
		own, err := ds.GetTypeCache().GetTypeDescriptorWithSchema(base, reflect.TypeOf(&UnknownView_Own{}), nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if own.ContainerDesc != nil {
			t.Error("the type's own view was walked instead of delegated")
		}
		unknown, err := ds.GetTypeCache().GetTypeDescriptorWithSchema(base, reflect.TypeOf(&UnknownView_Dyn{}), nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if unknown.ContainerDesc == nil {
			t.Error("an unknown view was not walked")
		}
		got, err := ds.MarshalSSZ(value, dynssz.WithViewDescriptor((*UnknownView_Own)(nil)))
		if want := append(binary.LittleEndian.AppendUint64(nil, value.A), binary.LittleEndian.AppendUint32(nil, value.C)...); err != nil || !bytes.Equal(got, want) {
			t.Errorf("own view MarshalSSZ = %x, %v; want %x", got, err, want)
		}
	})
}

// A type that declares its hash with ssz-hash is hashed with it where it is
// the root, by both engines and by its generated argument-less methods; the
// declaration of a nested type does not apply.
func TestCodegenHashAnnotation(t *testing.T) {
	engines := map[string]*dynssz.DynSsz{
		"generated":  dynssz.NewDynSsz(nil),
		"reflection": dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()),
	}
	annotated := HashAnnotated_Payload
	plain := HashUnannotated(annotated)

	want := map[string][32]byte{}
	for name, alg := range map[string]*hasher.Algorithm{"sha256": hasher.SHA256, "second": SecondHash} {
		root, err := engines["reflection"].HashTreeRoot(&plain, dynssz.WithHashAlgorithm(alg))
		if err != nil {
			t.Fatalf("%s root of the unannotated twin: %v", name, err)
		}
		want[name] = root
	}

	for name, ds := range engines {
		if root, err := ds.HashTreeRoot(&annotated); err != nil || root != want["second"] {
			t.Errorf("%s: root %x, %v; want the root of the declared hash %x", name, root, err, want["second"])
		}
		if root, err := ds.HashTreeRoot(&annotated, dynssz.WithHashAlgorithm(hasher.SHA256)); err != nil || root != want["sha256"] {
			t.Errorf("%s with the call option: root %x, %v; want the SHA-256 root %x", name, root, err, want["sha256"])
		}
		tree, err := ds.GetTree(&annotated)
		if err != nil || [32]byte(tree.Hash()) != want["second"] {
			t.Errorf("%s: GetTree root differs from the root of the declared hash: %v", name, err)
		}
	}

	type rootMethods interface {
		HashTreeRoot() ([32]byte, error)
		HashTreeRootDyn(ds sszutils.DynamicSpecs) ([32]byte, error)
	}
	generated, ok := any(&annotated).(rootMethods)
	if !ok {
		t.Skip("no generated code present")
	}
	if root, err := generated.HashTreeRoot(); err != nil || root != want["second"] {
		t.Errorf("generated HashTreeRoot(): root %x, %v; want the root of the declared hash %x", root, err, want["second"])
	}
	if root, err := generated.HashTreeRootDyn(engines["generated"]); err != nil || root != want["second"] {
		t.Errorf("generated HashTreeRootDyn(): root %x, %v; want the root of the declared hash %x", root, err, want["second"])
	}

	// A type that declares SHA256, or none, keeps its SHA-256 methods.
	inner := annotated.Inner
	innerWant, err := engines["reflection"].HashTreeRoot(&inner, dynssz.WithHashAlgorithm(hasher.SHA256))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		value any
		want  [32]byte
	}{
		"a SHA256 type":       {&inner, innerWant},
		"an unannotated type": {&plain, want["sha256"]},
	} {
		methods, hasMethods := tc.value.(rootMethods)
		if !hasMethods {
			t.Fatalf("%s has no generated root methods", name)
		}
		if root, rootErr := methods.HashTreeRoot(); rootErr != nil || root != tc.want {
			t.Errorf("generated HashTreeRoot() of %s: root %x, %v; want %x", name, root, rootErr, tc.want)
		}
	}
}

// A type that declares a hash of another chunk size than 32 bytes is hashed
// with it by both engines: its root is one chunk of that hash, its packed
// values fill chunks of that size, and its generated argument-less methods,
// which return 32 bytes, have no root to return.
func TestCodegenHashAnnotationChunkSize(t *testing.T) {
	engines := map[string]*dynssz.DynSsz{
		"generated":  dynssz.NewDynSsz(nil),
		"reflection": dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()),
	}
	annotated := HashWide_Payload
	plain := HashWidePlain(annotated)

	want, err := engines["reflection"].HashTreeRootTo(&plain, nil, dynssz.WithHashAlgorithm(WideHash))
	if err != nil || len(want) != 40 {
		t.Fatalf("root of the unannotated twin under the hash of 40-byte chunks: %x, %v", want, err)
	}
	wantSHA256, err := engines["reflection"].HashTreeRoot(&plain)
	if err != nil {
		t.Fatalf("SHA256 root of the unannotated twin: %v", err)
	}

	for name, ds := range engines {
		if root, rootErr := ds.HashTreeRootTo(&annotated, []byte{0xaa}); rootErr != nil || !bytes.Equal(root, append([]byte{0xaa}, want...)) {
			t.Errorf("%s: root %x, %v; want the root of the declared hash %x", name, root, rootErr, want)
		}
		if root, rootErr := ds.HashTreeRootTo(&plain, nil, dynssz.WithHashAlgorithm(WideHash)); rootErr != nil || !bytes.Equal(root, want) {
			t.Errorf("%s: root of the unannotated twin %x, %v; want %x", name, root, rootErr, want)
		}
		if root, rootErr := ds.HashTreeRoot(&annotated); !errors.Is(rootErr, sszutils.ErrChunkSizeMismatch) || root != [32]byte{} {
			t.Errorf("%s: 32-byte root %x, %v; want ErrChunkSizeMismatch", name, root, rootErr)
		}
		if root, rootErr := ds.HashTreeRoot(&annotated, dynssz.WithHashAlgorithm(hasher.SHA256)); rootErr != nil || root != wantSHA256 {
			t.Errorf("%s with the call option: root %x, %v; want the SHA-256 root %x", name, root, rootErr, wantSHA256)
		}
		tree, treeErr := ds.GetTree(&annotated)
		if treeErr != nil || !bytes.Equal(tree.Hash(), want) {
			t.Errorf("%s: GetTree root differs from the root of the declared hash: %v", name, treeErr)
		}
	}

	type rootMethods interface {
		HashTreeRoot() ([32]byte, error)
		HashTreeRootDyn(ds sszutils.DynamicSpecs) ([32]byte, error)
	}
	generated, ok := any(&annotated).(rootMethods)
	if !ok {
		t.Skip("no generated code present")
	}
	if root, rootErr := generated.HashTreeRoot(); !errors.Is(rootErr, sszutils.ErrChunkSizeMismatch) || root != [32]byte{} {
		t.Errorf("generated HashTreeRoot(): root %x, %v; want ErrChunkSizeMismatch", root, rootErr)
	}
	if root, rootErr := generated.HashTreeRootDyn(engines["generated"]); !errors.Is(rootErr, sszutils.ErrChunkSizeMismatch) || root != [32]byte{} {
		t.Errorf("generated HashTreeRootDyn(): root %x, %v; want ErrChunkSizeMismatch", root, rootErr)
	}

	// The generated methods of a type that declares a hash of 32-byte chunks
	// return its root.
	second := HashAnnotated_Payload
	secondRoot, err := engines["reflection"].HashTreeRoot(&second)
	if err != nil {
		t.Fatal(err)
	}
	secondMethods, ok := any(&second).(rootMethods)
	if !ok {
		t.Fatal("a type that declares a hash of 32-byte chunks has no generated root methods")
	}
	if root, rootErr := secondMethods.HashTreeRoot(); rootErr != nil || root != secondRoot {
		t.Errorf("generated HashTreeRoot() of a 32-byte hash: root %x, %v; want %x", root, rootErr, secondRoot)
	}
	for name, value := range map[string]any{"wide": &annotated, "32-byte": &second, "undeclared": &plain} {
		if _, has := value.(interface {
			HashTreeRootTo(buf []byte) ([]byte, error)
		}); has {
			t.Errorf("%s: the type has a generated HashTreeRootTo method", name)
		}
	}
}

// Both engines build the same tree for every payload under a hash of another
// chunk size: one whose chunks hold whole packed values of every size but the
// widest (40 bytes), and one they do not fill evenly (36 bytes). The payloads
// are the ones both engines hash alike under SHA256: a hand-written root
// method answers for its value itself, and only generated code calls it.
func TestCodegenChunkSizes(t *testing.T) {
	for _, alg := range []*hasher.Algorithm{WideHash, OddHash} {
		roots := 0
		for i := range testMatrix {
			payload := &testMatrix[i]
			dsOpts := []dynssz.DynSszOption{}
			if payload.Extended {
				dsOpts = append(dsOpts, dynssz.WithExtendedTypes())
			}
			opts := []dynssz.CallOption{dynssz.WithHashAlgorithm(alg)}
			if payload.View != nil {
				opts = append(opts, dynssz.WithViewDescriptor(payload.View))
			}

			genDS := dynssz.NewDynSsz(payload.Specs, dsOpts...)
			reflDS := dynssz.NewDynSsz(payload.Specs, append(dsOpts, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz())...)
			genSHA, genErr := genDS.HashTreeRoot(payload.Payload, opts[1:]...)
			reflSHA, reflErr := reflDS.HashTreeRoot(payload.Payload, opts[1:]...)
			if genErr != nil || reflErr != nil || genSHA != reflSHA {
				continue
			}

			generated, genErr := genDS.HashTreeRootTo(payload.Payload, nil, opts...)
			if errors.Is(genErr, sszutils.ErrHashAlgorithmMismatch) {
				// A child with only an argument-less root method has no root
				// under another hash than SHA256.
				continue
			}
			reflected, reflErr := reflDS.HashTreeRootTo(payload.Payload, nil, opts...)
			if genErr != nil || reflErr != nil || len(generated) != alg.ChunkSize() || !bytes.Equal(generated, reflected) {
				t.Errorf("%s, chunks of %d bytes: generated %x (%v), reflection %x (%v)",
					payload.Name, alg.ChunkSize(), generated, genErr, reflected, reflErr)
				continue
			}

			tree, treeErr := genDS.GetTree(payload.Payload, opts...)
			if treeErr != nil || !bytes.Equal(tree.Hash(), generated) {
				t.Errorf("%s, chunks of %d bytes: tree root differs from %x: %v", payload.Name, alg.ChunkSize(), generated, treeErr)
			}
			roots++
		}
		if roots < len(testMatrix)*3/4 {
			t.Errorf("chunks of %d bytes: only %d of %d payloads have a root", alg.ChunkSize(), roots, len(testMatrix))
		}
	}
}

// A child that has only an argument-less HashTreeRoot() is hashed by its
// method under SHA256, whatever its structure, and has no root under another
// hash, with both engines.
func TestCodegenRootOnlyChildWithoutStructureRoot(t *testing.T) {
	holder := ForeignRootOnlyListHolder_Payload
	words := ForeignRootOnlyWordsHolder_Payload
	bits := ForeignRootOnlyBitsHolder_Payload
	var chunks [64]byte
	binary.LittleEndian.PutUint64(chunks[:], holder.X)
	binary.LittleEndian.PutUint64(chunks[32:], uint64(len(holder.O.L)))
	want := sha256.Sum256(chunks[:])

	for name, ds := range map[string]*dynssz.DynSsz{
		"generated":  dynssz.NewDynSsz(nil),
		"reflection": dynssz.NewDynSsz(nil, dynssz.WithNoDelegation()),
	} {
		// The list is hashed in bulk in one holder and element by element
		// in another.
		for kind, value := range map[string]any{"uint64 list": &holder, "uint32 list": &words, "bitlist": &bits} {
			if root, err := ds.HashTreeRoot(value); err != nil || root != want {
				t.Errorf("%s %s: root %x, %v; want %x", name, kind, root, err, want)
			}
			if _, err := ds.HashTreeRoot(value, dynssz.WithHashAlgorithm(SecondHash)); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
				t.Errorf("%s %s under another hash: err = %v, want ErrHashAlgorithmMismatch", name, kind, err)
			}
		}
	}
}

// A child whose HashTreeRootWith takes a walker interface without ChunkSize
// is hashed by its method under 32-byte chunks and has no root under another
// chunk size, with both engines. A child whose method takes the walker of
// this library is hashed by it under either.
func TestCodegenFixedChunkChild(t *testing.T) {
	legacy := ForeignLegacyRootsHolder_Payload
	sized := ForeignSizedRootsHolder_Payload
	plain := struct {
		X uint64
		L struct{ R [2][32]byte }
	}{X: legacy.X}
	plain.L.R = legacy.L.R
	wide := dynssz.WithHashAlgorithm(WideHash)

	walked := dynssz.NewDynSsz(nil)
	want, err := walked.HashTreeRoot(&plain)
	if err != nil {
		t.Fatalf("plain root: %v", err)
	}
	wantWide, err := walked.HashTreeRootTo(&plain, nil, wide)
	if err != nil {
		t.Fatalf("plain root of 40-byte chunks: %v", err)
	}

	for name, ds := range map[string]*dynssz.DynSsz{
		"generated":  dynssz.NewDynSsz(nil),
		"reflection": dynssz.NewDynSsz(nil, dynssz.WithNoDelegation()),
	} {
		for kind, value := range map[string]any{"legacy": &legacy, "sized": &sized} {
			if root, rootErr := ds.HashTreeRoot(value); rootErr != nil || root != want {
				t.Errorf("%s %s: root %x, %v; want %x", name, kind, root, rootErr, want)
			}
		}
		if root, rootErr := ds.HashTreeRootTo(&sized, nil, wide); rootErr != nil || !bytes.Equal(root, wantWide) {
			t.Errorf("%s sized under 40-byte chunks: root %x, %v; want %x", name, root, rootErr, wantWide)
		}
		if _, rootErr := ds.HashTreeRootTo(&legacy, nil, wide); !errors.Is(rootErr, sszutils.ErrChunkSizeMismatch) {
			t.Errorf("%s legacy under 40-byte chunks: err = %v, want ErrChunkSizeMismatch", name, rootErr)
		}
		if _, treeErr := ds.GetTree(&legacy, wide); !errors.Is(treeErr, sszutils.ErrChunkSizeMismatch) {
			t.Errorf("%s legacy tree of 40-byte chunks: err = %v, want ErrChunkSizeMismatch", name, treeErr)
		}
	}
}

// A child with an argument-less HashTreeRoot() and a limit expression is
// walked under another hash by both engines, whether the expression resolves
// to the static limit or to another one.
func TestCodegenRootOnlyChildWithExpression(t *testing.T) {
	second := dynssz.WithHashAlgorithm(SecondHash)
	generated := ForeignRootOnlySpecListHolder_Payload
	reflected := ForeignRootOnlySpecListHolderPlain(generated)

	for _, limit := range []uint64{8, 9} {
		ds := dynssz.NewDynSsz(map[string]any{"MAX_ITEMS": limit})
		want, err := ds.HashTreeRoot(&reflected, second)
		if err != nil {
			t.Fatalf("limit %d: reflection: %v", limit, err)
		}
		if got, err := ds.HashTreeRoot(&generated, second); err != nil || got != want {
			t.Errorf("limit %d: generated root %x, %v; want %x", limit, got, err, want)
		}
	}
}

// A child with an argument-less HashTreeRoot() and a spec-aware hash method
// is hashed by generated code through the second, which takes the walker and
// leaves the tree of the child on it. The reflection engine hashes it through
// the first under SHA256 and through the second under another hash.
func TestCodegenRootOnlyChildWithDynamicHashRoot(t *testing.T) {
	second := dynssz.WithHashAlgorithm(SecondHash)
	ds := dynssz.NewDynSsz(nil)
	generated := ForeignDualHashHolder_Payload
	reflected := ForeignDualHashHolderPlain(generated)

	var pair [64]byte
	binary.LittleEndian.PutUint64(pair[:], generated.F.A)
	pair[32] = generated.Y
	wantStatic := sha256.Sum256(pair[:])
	binary.LittleEndian.PutUint64(pair[:], ^generated.F.A)
	wantDynamic := sha256.Sum256(pair[:])
	var wantSecond [32]byte
	if err := SecondHash.HashPair(wantSecond[:], pair[:]); err != nil {
		t.Fatalf("HashPair: %v", err)
	}

	wantSHA256 := map[string][32]byte{"generated": wantStatic, "reflection": wantStatic}
	if _, hasCode := any(&generated).(sszutils.DynamicHashRoot); hasCode {
		wantSHA256["generated"] = wantDynamic
	}
	if root, err := dynssz.NewDynSsz(nil, dynssz.WithNoFastSsz()).HashTreeRoot(&generated, second); err != nil || root != wantSecond {
		t.Errorf("generated under another hash without fastssz: root %x, %v; want %x", root, err, wantSecond)
	}

	refusedGenerated, refusedReflected := generated, reflected
	refusedGenerated.F.A, refusedReflected.F.A = 0, 0
	for name, values := range map[string][2]any{
		"generated":  {&generated, &refusedGenerated},
		"reflection": {&reflected, &refusedReflected},
	} {
		if root, err := ds.HashTreeRoot(values[0]); err != nil || root != wantSHA256[name] {
			t.Errorf("%s under SHA256: root %x, %v; want %x", name, root, err, wantSHA256[name])
		}
		if root, err := ds.HashTreeRoot(values[0], second); err != nil || root != wantSecond {
			t.Errorf("%s under another hash: root %x, %v; want %x", name, root, err, wantSecond)
		}
		if _, err := ds.HashTreeRoot(values[1], second); !errors.Is(err, sszutils.ErrNotImplemented) {
			t.Errorf("%s under another hash: err = %v, want the refusal of the child", name, err)
		}
	}
}

// The static hash method of a recursive type that goes through the
// spec-aware one passes its nesting depth on.
func TestCodegenRecursionDepthThroughStaticHash(t *testing.T) {
	if _, generated := any(&RecursiveDualHash{}).(sszutils.DynamicHashRoot); !generated {
		t.Skip("no generated code present")
	}

	// Past the 1024 default, as in TestCodegenRecursionDepthBound.
	node := &RecursiveDualHash{F: ForeignDualHash{A: 1}}
	for range 1200 {
		node = &RecursiveDualHash{F: ForeignDualHash{A: 1}, Children: []*RecursiveDualHash{node}}
	}

	if _, err := dynssz.NewDynSsz(nil).HashTreeRoot(node); !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
		t.Errorf("HashTreeRoot err = %v, want ErrMaxDepthExceeded", err)
	}
	static, ok := any(node).(sszutils.FastsszHashRoot)
	if !ok {
		t.Fatal("the generated type has no static HashTreeRoot")
	}
	if _, err := static.HashTreeRoot(); !errors.Is(err, sszutils.ErrMaxDepthExceeded) {
		t.Errorf("static HashTreeRoot err = %v, want ErrMaxDepthExceeded", err)
	}
}

// An argument-less HashTreeRoot method computes its root with sha256. Under
// another hash both engines refuse a child that has a structure, which is
// walked where the methods are not used, and still call the method of a
// custom type, which answers for its root itself.
func TestCodegenLegacyHashRootUnderAnotherHash(t *testing.T) {
	second := dynssz.WithHashAlgorithm(SecondHash)
	engines := map[string]*dynssz.DynSsz{
		"generated":  dynssz.NewDynSsz(nil),
		"reflection": dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()),
	}

	// A structured child is refused by the engines that call its method.
	holder := ForeignHashWithHolder_Payload
	var chunks [64]byte
	binary.LittleEndian.PutUint64(chunks[:], holder.F.A)
	chunks[32] = holder.Y
	var want [32]byte
	err := SecondHash.HashPair(want[:], chunks[:])
	if err != nil {
		t.Fatalf("HashPair: %v", err)
	}
	for name, ds := range map[string]*dynssz.DynSsz{
		"generated":  engines["generated"],
		"reflection": dynssz.NewDynSsz(nil, dynssz.WithNoDelegation()),
	} {
		if _, rootErr := ds.HashTreeRoot(&holder, second); !errors.Is(rootErr, sszutils.ErrHashAlgorithmMismatch) {
			t.Errorf("%s structured child: err = %v, want ErrHashAlgorithmMismatch", name, rootErr)
		}
	}
	if root, rootErr := engines["reflection"].HashTreeRoot(&holder, second); rootErr != nil || root != want {
		t.Errorf("structured child without fastssz methods: root %x, %v; want %x", root, rootErr, want)
	}

	// A custom type is hashed through its method, declared size or not.
	for name, payload := range map[string]any{
		"sized custom type":   &BasicSizedCustomHolder_Payload,
		"unsized custom type": &CustomTypes1_Payload,
	} {
		roots := make([][32]byte, 0, len(engines))
		for engine, ds := range engines {
			root, rootErr := ds.HashTreeRoot(payload, second)
			if rootErr != nil {
				t.Errorf("%s %s: %v", engine, name, rootErr)
			}
			roots = append(roots, root)
		}
		if roots[0] != roots[1] {
			t.Errorf("%s: the engines disagree: %x != %x", name, roots[0], roots[1])
		}
	}
}

// A list or bitlist declared with ssz-max:"empty" holds nothing: every path of
// both engines refuses a value, and the empty one keeps the encoding and root
// of an empty list. The same shapes under the ssz-max:"0" placeholder state no
// limit and take the values.
func TestEmptyMaxLists(t *testing.T) {
	type legacyUnmarshaler interface {
		UnmarshalSSZ(buf []byte) error
	}
	type unbounded struct {
		Bytes    []byte   `ssz-type:"progressive-list" ssz-max:"0"`
		Words    []uint64 `ssz-type:"progressive-list" ssz-max:"0"`
		Rows     [][]byte `ssz-type:"progressive-list,progressive-list" ssz-max:"0,0"`
		Plain    []byte   `ssz-max:"0"`
		Bits     []byte   `ssz-type:"bitlist" ssz-max:"0"`
		ProgBits []byte   `ssz-type:"progressive-bitlist" ssz-max:"0"`
	}
	reflection := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation())
	// An empty progressive list has the root in the consensus-specs Deposits
	// at_limit vector: SHA-256 of a zero tree root and a zero length chunk.
	emptyListRoot := sha256.Sum256(make([]byte, 64))
	pair := func(left, right [32]byte) [32]byte { return sha256.Sum256(append(left[:], right[:]...)) }
	two := pair(emptyListRoot, emptyListRoot)
	wantRoot := pair(pair(two, two), pair(two, emptyListRoot))
	wantWire := []byte{24, 0, 0, 0, 24, 0, 0, 0, 24, 0, 0, 0, 24, 0, 0, 0, 24, 0, 0, 0, 25, 0, 0, 0, 1, 1}
	isEmpty := func(value EmptyMaxLists) bool {
		return len(value.Bytes)+len(value.Words)+len(value.Rows)+len(value.Plain) == 0 &&
			bytes.Equal(value.Bits, []byte{1}) && bytes.Equal(value.ProgBits, []byte{1})
	}

	for _, engine := range []struct {
		name string
		ds   *dynssz.DynSsz
	}{
		{"reflection", reflection},
		{"generated", dynssz.NewDynSsz(nil)},
	} {
		t.Run(engine.name, func(t *testing.T) {
			empty := EmptyMaxLists{Bits: []byte{1}, ProgBits: []byte{1}}
			legacy, generated := any(&empty).(legacyUnmarshaler)
			if engine.name == "generated" {
				if !generated {
					t.Skip("no generated code present")
				}
				if _, ok := any(&empty).(sszutils.DynamicDecoder); !ok {
					t.Fatal("missing generated streaming decoder")
				}
				if err := legacy.UnmarshalSSZ(wantWire); err != nil {
					t.Fatalf("legacy decode rejected an empty list: %v", err)
				}
			}
			wire, err := engine.ds.MarshalSSZ(&empty)
			if err != nil || !bytes.Equal(wire, wantWire) {
				t.Fatalf("empty encoding = %x, %v; want %x", wire, err, wantWire)
			}
			var buf bytes.Buffer
			if err := engine.ds.MarshalSSZWriter(&empty, &buf); err != nil || !bytes.Equal(buf.Bytes(), wantWire) {
				t.Fatalf("empty stream encoding = %x, %v; want %x", buf.Bytes(), err, wantWire)
			}
			if root, err := engine.ds.HashTreeRoot(&empty); err != nil || root != wantRoot {
				t.Fatalf("empty root = %x, %v; want %x", root, err, wantRoot)
			}

			for _, example := range []struct {
				name  string
				value unbounded
			}{
				{"bytes", unbounded{Bytes: []byte{1}}},
				{"words", unbounded{Words: []uint64{1}}},
				{"rows", unbounded{Rows: [][]byte{{}}}},
				{"plain", unbounded{Plain: []byte{1}}},
				{"bits", unbounded{Bits: []byte{2}}},
				{"progressive bits", unbounded{ProgBits: []byte{2}}},
			} {
				t.Run(example.name, func(t *testing.T) {
					if example.value.Bits == nil {
						example.value.Bits = []byte{1}
					}
					if example.value.ProgBits == nil {
						example.value.ProgBits = []byte{1}
					}
					wire, err := reflection.MarshalSSZ(&example.value)
					if err != nil {
						t.Fatalf("the ssz-max:\"0\" placeholder refused a value: %v", err)
					}
					value := EmptyMaxLists(example.value)
					if _, err := engine.ds.MarshalSSZ(&value); err == nil {
						t.Error("buffer marshal accepted a nonempty list")
					}
					if err := engine.ds.MarshalSSZWriter(&value, &bytes.Buffer{}); err == nil {
						t.Error("stream marshal accepted a nonempty list")
					}
					if _, err := engine.ds.HashTreeRoot(&value); err == nil {
						t.Error("hash accepted a nonempty list")
					}
					if err := engine.ds.UnmarshalSSZ(&value, wire); err == nil {
						t.Error("buffer decode accepted a nonempty list")
					}
					if err := engine.ds.UnmarshalSSZReader(&value, bytes.NewReader(wire), len(wire)); err == nil {
						t.Error("stream decode accepted a nonempty list")
					}
					if legacyValue, ok := any(&value).(legacyUnmarshaler); ok && engine.name == "generated" {
						if err := legacyValue.UnmarshalSSZ(wire); err == nil {
							t.Error("legacy decode accepted a nonempty list")
						}
					}
					value = EmptyMaxLists(example.value)
					if err := engine.ds.UnmarshalSSZ(&value, wantWire); err != nil || !isEmpty(value) {
						t.Fatalf("buffer decode did not clear previous contents: %+v, %v", value, err)
					}
					value = EmptyMaxLists(example.value)
					if err := engine.ds.UnmarshalSSZReader(&value, bytes.NewReader(wantWire), len(wantWire)); err != nil || !isEmpty(value) {
						t.Fatalf("stream decode did not clear previous contents: %+v, %v", value, err)
					}
				})
			}
		})
	}
}

// An empty limit past the first dimension bounds the element it reaches: the
// rows of a bounded list, and the list behind an optional-list pointer.
func TestEmptyMaxNestedLists(t *testing.T) {
	// Two dynamic fields, each containing one empty list.
	wire := []byte{8, 0, 0, 0, 12, 0, 0, 0, 4, 0, 0, 0, 4, 0, 0, 0}
	for _, engine := range []struct {
		name string
		ds   *dynssz.DynSsz
	}{
		{"reflection", dynssz.NewDynSsz(nil, dynssz.WithNoDelegation())},
		{"generated", dynssz.NewDynSsz(nil)},
	} {
		t.Run(engine.name, func(t *testing.T) {
			var value EmptyMaxNestedLists
			if _, generated := any(&value).(sszutils.DynamicMarshaler); engine.name == "generated" && !generated {
				t.Skip("no generated code present")
			}
			if err := engine.ds.UnmarshalSSZ(&value, wire); err != nil {
				t.Fatal(err)
			}
			if len(value.Rows) != 1 || len(value.Rows[0]) != 0 || value.Optional == nil || len(*value.Optional) != 0 {
				t.Fatalf("unexpected nested lists: %+v", value)
			}
			if got, err := engine.ds.MarshalSSZ(&value); err != nil || !bytes.Equal(got, wire) {
				t.Fatalf("nested encoding = %x, %v; want %x", got, err, wire)
			}
			value.Rows[0] = []byte{1}
			if _, err := engine.ds.MarshalSSZ(&value); err == nil {
				t.Error("marshal accepted a nonempty inner list")
			}
			value.Rows[0] = nil
			*value.Optional = []byte{1}
			if _, err := engine.ds.MarshalSSZ(&value); err == nil {
				t.Error("marshal accepted a nonempty optional list element")
			}
		})
	}
}

// A vector of vectors of dynamic items is padded with empty rows, which its
// size counts as the encoding writes them.
func TestShortVectorOfVectors(t *testing.T) {
	value := &ShortVectorHolder{Rows: ShortVectorRows{Rows: [][][]byte{{{1}, {2}}}}, Tail: []byte{0xaa}}
	if _, generated := any(value).(sszutils.DynamicSizer); !generated {
		t.Skip("no generated code present")
	}
	wire := []byte{
		8, 0, 0, 0, 38, 0, 0, 0, // Rows and Tail
		4, 0, 0, 0, // Rows.Rows
		8, 0, 0, 0, 18, 0, 0, 0, // the two rows
		8, 0, 0, 0, 9, 0, 0, 0, 1, 2, // the given row
		8, 0, 0, 0, 8, 0, 0, 0, // the padded row
		0xaa,
	}
	ds := dynssz.NewDynSsz(nil)
	if size, err := ds.SizeSSZ(value); err != nil || size != len(wire) {
		t.Errorf("size = %d, %v; want %d", size, err, len(wire))
	}
	if got, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(got, wire) {
		t.Errorf("encoding = %x, %v; want %x", got, err, wire)
	}
	var stream bytes.Buffer
	if err := ds.MarshalSSZWriter(value, &stream); err != nil || !bytes.Equal(stream.Bytes(), wire) {
		t.Errorf("stream = %x, %v; want %x", stream.Bytes(), err, wire)
	}
}

// A list whose items are a byte list with generated methods is sized through
// them: its description stops at the item.
func TestListOfGeneratedByteLists(t *testing.T) {
	value := &struct {
		Items []AnnotatedByteList `ssz-max:"4"`
	}{Items: []AnnotatedByteList{{1, 2}, {3}}}
	wire := []byte{4, 0, 0, 0, 8, 0, 0, 0, 10, 0, 0, 0, 1, 2, 3}
	ds := dynssz.NewDynSsz(nil)
	if size, err := ds.SizeSSZ(value); err != nil || size != len(wire) {
		t.Errorf("size = %d, %v; want %d", size, err, len(wire))
	}
	if got, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(got, wire) {
		t.Errorf("encoding = %x, %v; want %x", got, err, wire)
	}
	var stream bytes.Buffer
	if err := ds.MarshalSSZWriter(value, &stream); err != nil || !bytes.Equal(stream.Bytes(), wire) {
		t.Errorf("stream = %x, %v; want %x", stream.Bytes(), err, wire)
	}
}

// checkSizing compares the size, the encoding and the stream of a value with
// its expected encoding, and decodes it again.
func checkSizing(t *testing.T, value, target any, wire []byte) {
	t.Helper()
	ds := dynssz.NewDynSsz(nil)
	if size, err := ds.SizeSSZ(value); err != nil || size != len(wire) {
		t.Errorf("size = %d, %v; want %d", size, err, len(wire))
	}
	if got, err := ds.MarshalSSZ(value); err != nil || !bytes.Equal(got, wire) {
		t.Errorf("encoding = %x, %v; want %x", got, err, wire)
	}
	var stream bytes.Buffer
	if err := ds.MarshalSSZWriter(value, &stream); err != nil || !bytes.Equal(stream.Bytes(), wire) {
		t.Errorf("stream = %x, %v; want %x", stream.Bytes(), err, wire)
	}
	if err := ds.UnmarshalSSZ(target, wire); err != nil {
		t.Errorf("decode: %v", err)
	} else if got, err := ds.MarshalSSZ(target); err != nil || !bytes.Equal(got, wire) {
		t.Errorf("encoding of the decoded value = %x, %v; want %x", got, err, wire)
	}
}

// The width of a custom type that only its sizer states is part of the size of
// every type that holds it.
func TestSizerWidthInHolder(t *testing.T) {
	item := SizerWidthItem{N: 1, C: SizerWidthCustom{B: [6]byte{1, 2, 3, 4, 5, 6}}}
	itemWire := []byte{1, 0, 1, 2, 3, 4, 5, 6}
	t.Run("Item", func(t *testing.T) { checkSizing(t, &item, &SizerWidthItem{}, itemWire) })

	listWire := append([]byte{8, 0, 0, 0, 24, 0, 0, 0}, append(append(append([]byte{}, itemWire...), itemWire...), 0xaa)...)
	items := []SizerWidthItem{item, item}
	t.Run("Generated", func(t *testing.T) {
		checkSizing(t, &SizerWidthList{Items: items, Tail: []byte{0xaa}}, &SizerWidthList{}, listWire)
	})
	type plainList struct {
		Items []SizerWidthItem `ssz-max:"8"`
		Tail  []byte           `ssz-max:"8"`
	}
	t.Run("Reflection", func(t *testing.T) {
		checkSizing(t, &plainList{Items: items, Tail: []byte{0xaa}}, &plainList{}, listWire)
	})
}

// A nil child is encoded as its zero value, which the size has to count without
// asking a nil pointer.
func TestNilStaticChildSize(t *testing.T) {
	wire := []byte{1, 0, 10, 0, 0, 0, 14, 0, 0, 0, 4, 0, 0, 0, 0xaa}
	checkSizing(t, &NilStaticChildHolder{N: 1, D: []byte{0xaa}}, &NilStaticChildHolder{}, wire)
}

// A view of a named list or vector takes its limit or length from the
// annotation of the view type, not from the one of the data type.
func TestViewDeclaresLimit(t *testing.T) {
	generated := dynssz.NewDynSsz(nil)
	reflection := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation())
	if _, ok := any(new(ViewLimit_List)).(sszutils.DynamicViewHashRoot); !ok {
		t.Skip("no generated code present")
	}

	list, listView := &ViewLimit_List{1, 2}, &ViewLimit_ListView{1, 2}
	want, err := reflection.HashTreeRoot(listView)
	if err != nil {
		t.Fatal(err)
	}
	vec := &ViewLimit_Vec{1}
	for name, ds := range map[string]*dynssz.DynSsz{"generated": generated, "reflection": reflection} {
		view := dynssz.WithViewDescriptor((*ViewLimit_ListView)(nil))
		if got, err := ds.HashTreeRoot(list, view); err != nil || got != want {
			t.Errorf("%s: root = %x, %v; want %x", name, got, err, want)
		}
		if _, err := ds.MarshalSSZ(&ViewLimit_List{1, 2, 3, 4, 5}, view); err == nil {
			t.Errorf("%s: a list over the limit of the view was accepted", name)
		}
		got, err := ds.MarshalSSZ(vec, dynssz.WithViewDescriptor((*ViewLimit_VecView)(nil)))
		if wire := []byte{1, 0, 0, 0, 0, 0, 0, 0}; err != nil || !bytes.Equal(got, wire) {
			t.Errorf("%s: encoding = %x, %v; want %x", name, got, err, wire)
		}
	}
}

// The generated view of a holder reads a child that is only walked from a stream
// as it reads it from a buffer.
func TestViewWalksSpecSizedChild(t *testing.T) {
	view := dynssz.WithViewDescriptor((*SpecSizedHolder_View)(nil))
	wire := []byte{1, 0, 2, 0, 3, 0, 4, 0, 5, 0, 6, 0, 7, 0, 8, 0}
	want := SpecSizedHolder{
		C: SpecSizedChild{A: 8, B: []uint16{5, 6, 7}},
		P: &SpecSizedChild{A: 4, B: []uint16{1, 2, 3}},
	}
	ds := dynssz.NewDynSsz(map[string]any{"SPEC_SIZED_CHILD": uint64(3)})
	for name, decode := range map[string]func(*SpecSizedHolder) error{
		"buffer": func(v *SpecSizedHolder) error { return ds.UnmarshalSSZ(v, wire, view) },
		"stream": func(v *SpecSizedHolder) error {
			return ds.UnmarshalSSZReader(v, bytes.NewReader(wire), len(wire), view)
		},
	} {
		var got SpecSizedHolder
		if err := decode(&got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: decoded %+v, %v; want %+v", name, got, err, want)
		}
	}
	if got, err := ds.MarshalSSZ(&want, view); err != nil || !bytes.Equal(got, wire) {
		t.Errorf("encoding = %x, %v; want %x", got, err, wire)
	}
}

// A static type that declares its SSZ type has the size and the root of that
// type wherever its methods are called, from generated code and from reflection.
func TestSeparateDeclaredTypes(t *testing.T) {
	if _, generated := any(&SeparateHolder{}).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	value := SeparateHolder{
		Container:   SeparateContainer{A: 1, B: 2},
		Progressive: SeparateProgressive{A: 3, B: 4},
		Vector:      SeparateVector{5, 6, 7},
		Bitvector:   SeparateBitvector{8, 9},
		Wrapper:     SeparateWrapper{Data: 10},
		Vectors:     []SeparateVector{{11, 12, 13}},
		Wrappers:    []SeparateWrapper{{Data: 14}, {Data: 15}},
		Slots:       []SeparateSlotWrapper{{Data: 14}, {Data: 15}},
		Slot:        SeparateSlotWrapper{Data: 16},
	}
	wire := []byte{
		1, 0, 2, 3, 0, 4, 5, 0, 6, 0, 7, 0, 8, 9, 10, 0, 0, 0, 0, 0, 0, 0,
		42, 0, 0, 0, 48, 0, 0, 0, 64, 0, 0, 0,
		16, 0, 0, 0, 0, 0, 0, 0,
		11, 0, 12, 0, 13, 0,
		14, 0, 0, 0, 0, 0, 0, 0, 15, 0, 0, 0, 0, 0, 0, 0,
		14, 0, 0, 0, 0, 0, 0, 0, 15, 0, 0, 0, 0, 0, 0, 0,
	}
	// The same fields without generated code.
	type reflected SeparateHolder

	want, err := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation(), dynssz.WithNoFastSsz()).HashTreeRoot(&value)
	if err != nil {
		t.Fatal(err)
	}
	ds := dynssz.NewDynSsz(nil)
	for _, holder := range []any{&value, (*reflected)(&value)} {
		if size, sizeErr := ds.SizeSSZ(holder); sizeErr != nil || size != len(wire) {
			t.Errorf("%T: size = %d, %v; want %d", holder, size, sizeErr, len(wire))
		}
		if got, encErr := ds.MarshalSSZ(holder); encErr != nil || !bytes.Equal(got, wire) {
			t.Errorf("%T: encoding = %x, %v; want %x", holder, got, encErr, wire)
		}
		var stream bytes.Buffer
		if err = ds.MarshalSSZWriter(holder, &stream); err != nil || !bytes.Equal(stream.Bytes(), wire) {
			t.Errorf("%T: stream = %x, %v; want %x", holder, stream.Bytes(), err, wire)
		}
		if got, rootErr := ds.HashTreeRoot(holder); rootErr != nil || got != want {
			t.Errorf("%T: root = %x, %v; want %x", holder, got, rootErr, want)
		}
	}
	for _, target := range []any{new(SeparateHolder), new(reflected)} {
		if err = ds.UnmarshalSSZ(target, wire); err != nil {
			t.Errorf("%T: decode: %v", target, err)
		} else if got, encErr := ds.MarshalSSZ(target); encErr != nil || !bytes.Equal(got, wire) {
			t.Errorf("%T: encoding of the decoded value = %x, %v; want %x", target, got, encErr, wire)
		}
	}

	// A list of wrappers has the root of the list of what they wrap.
	plain, err := ds.HashTreeRoot(&struct {
		L []uint64 `ssz-max:"8"`
	}{[]uint64{14, 15}})
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range []any{
		&struct {
			L []SeparateWrapper `ssz-max:"8"`
		}{value.Wrappers},
		&struct {
			L []SeparateSlotWrapper `ssz-max:"8"`
		}{value.Slots},
		&struct {
			L []SeparateRootWrapper `ssz-max:"8"`
		}{[]SeparateRootWrapper{{Data: 14}, {Data: 15}}},
	} {
		if got, rootErr := ds.HashTreeRoot(list); rootErr != nil || got != plain {
			t.Errorf("%T: root = %x, %v; want %x", list, got, rootErr, plain)
		}
	}
	for _, wrapper := range []any{&value.Slot, &SeparateRootWrapper{Data: 16}} {
		methods, ok := wrapper.(interface {
			HashTreeRoot() ([32]byte, error)
			HashTreeRootDyn(ds sszutils.DynamicSpecs) ([32]byte, error)
		})
		if !ok {
			t.Fatalf("%T has no root methods", wrapper)
		}
		root, rootErr := methods.HashTreeRoot()
		if rootErr != nil || root != [32]byte{16} {
			t.Errorf("%T: static root = %x, %v", wrapper, root, rootErr)
		}
		root, rootErr = methods.HashTreeRootDyn(ds)
		if rootErr != nil || root != [32]byte{16} {
			t.Errorf("%T: dynamic root = %x, %v", wrapper, root, rootErr)
		}
	}
}

// A fixed-size wrapper with methods of its own is reached through its
// spec-aware methods, by generated code and by reflection, and packs in a list
// as what it wraps.
func TestStaticWrapperDelegation(t *testing.T) {
	value := StaticWrapList{W: staticWrap{Data: 1}, L: []staticWrap{{Data: 2}, {Data: 3}}}
	wire := []byte{
		1, 0, 0, 0, 0, 0, 0, 0, 12, 0, 0, 0,
		2, 0, 0, 0, 0, 0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0,
	}
	ds := dynssz.NewDynSsz(nil)
	want, err := ds.HashTreeRoot(&struct {
		W uint64
		L []uint64 `ssz-max:"8"`
	}{1, []uint64{2, 3}})
	if err != nil {
		t.Fatal(err)
	}
	for _, holder := range []any{&value, (*StaticWrapListRefl)(&value)} {
		if got, encErr := ds.MarshalSSZ(holder); encErr != nil || !bytes.Equal(got, wire) {
			t.Errorf("%T: encoding = %x, %v; want %x", holder, got, encErr, wire)
		}
		var stream bytes.Buffer
		if err = ds.MarshalSSZWriter(holder, &stream); err != nil || !bytes.Equal(stream.Bytes(), wire) {
			t.Errorf("%T: stream = %x, %v; want %x", holder, stream.Bytes(), err, wire)
		}
		if got, rootErr := ds.HashTreeRoot(holder); rootErr != nil || got != want {
			t.Errorf("%T: root = %x, %v; want %x", holder, got, rootErr, want)
		}
	}
	for _, target := range []any{new(StaticWrapList), new(StaticWrapListRefl)} {
		if err = ds.UnmarshalSSZ(target, wire); err != nil {
			t.Errorf("%T: decode: %v", target, err)
		} else if got, encErr := ds.MarshalSSZ(target); encErr != nil || !bytes.Equal(got, wire) {
			t.Errorf("%T: encoding of the decoded value = %x, %v; want %x", target, got, encErr, wire)
		}
	}
}

// A bitvector or vector of bytes that declares its bytes has a width the
// generator knows, so the type that holds it keeps its static sizer.
func TestByteBitvectorWidth(t *testing.T) {
	value := &ByteBitsHolder{B: byteBits{1, 2}, L: []byteBits{{3, 4}, {5, 6}}, V: byteVec{7, 8, 9}, VL: []byteVec{{10, 11, 12}}}
	if _, generated := any(value).(sszutils.DynamicMarshaler); !generated {
		t.Skip("no generated code present")
	}
	wire := []byte{1, 2, 13, 0, 0, 0, 7, 8, 9, 17, 0, 0, 0, 3, 4, 5, 6, 10, 11, 12}
	sizer, ok := any(value).(interface{ SizeSSZ() int })
	if !ok {
		t.Fatal("the holder has no static sizer")
	}
	if size := sizer.SizeSSZ(); size != len(wire) {
		t.Errorf("size = %d, want %d", size, len(wire))
	}
	checkSizing(t, value, &ByteBitsHolder{}, wire)
}
