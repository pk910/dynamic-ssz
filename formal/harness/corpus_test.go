package harness

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/pk910/dynamic-ssz/formal/certify/certlib"
	"github.com/pk910/dynamic-ssz/formal/harness/corpus"
	"github.com/pk910/dynamic-ssz/formal/harness/typegen"
	"pgregory.net/rapid"
)

// knownIssues lists library defects the corpus has found that are not yet
// fixed (results/ISSUES.md of the verification project): a failure of the
// listed type whose message contains the listed text is reported as a known
// issue instead of failing the test, so the corpus stays a regression gate
// for everything else. Remove an entry when the defect is fixed.
var knownIssues = map[string][]string{
	// L7: the generated HashTreeRootWith of a root [2]uint64 uint128 leaves an
	// unpadded 16-byte chunk in the hasher.
	"S1_Uint128Words":   {"generated/HashTreeRootWith"},
	"W_S1_Uint128Words": {"generated/HashTreeRootWith"},
	"H_Uint128Words":    {"generated/HashTreeRootWith"},
	// L11: generated decoders copy a bitvector whose bit size is a spec value
	// without checking its padding bits (minimal: CommitteeBits is 4 bits).
	"minimal_ElectraAttestation":             {"bitvector padding bits are not zero"},
	"minimal_ElectraAggregateAndProof":       {"bitvector padding bits are not zero"},
	"minimal_ElectraSignedAggregateAndProof": {"bitvector padding bits are not zero"},
	"minimal_FuluAttestation":                {"bitvector padding bits are not zero"},
	"minimal_FuluAggregateAndProof":          {"bitvector padding bits are not zero"},
	"minimal_FuluSignedAggregateAndProof":    {"bitvector padding bits are not zero"},
	"minimal_GloasAttestation":               {"bitvector padding bits are not zero"},
	"minimal_GloasAggregateAndProof":         {"bitvector padding bits are not zero"},
	"minimal_GloasSignedAggregateAndProof":   {"bitvector padding bits are not zero"},
}

// corpusEntries returns the generated corpus, or skips.
func corpusEntries(t *testing.T) []corpus.Entry {
	t.Helper()
	if len(corpus.Registry) == 0 {
		t.Skip("corpus not generated (formal/corpus.sh)")
	}
	return corpus.Registry
}

// TestCorpusDeclarations checks, for every spec-defined corpus type, that the
// declaration dynamic-ssz derives from the Go type's tags (through the
// reflection engine's descriptor and the certifier's translation) is the one
// the shape was generated to have — the tag language, read generically.
func TestCorpusDeclarations(t *testing.T) {
	eng := newEngineSet(typegen.Specs())
	for _, e := range corpusEntries(t) {
		desc, err := eng.refl.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(e.New()).Elem(), nil, nil, nil)
		if err != nil {
			t.Errorf("%s (%s): descriptor: %v", e.Name, e.Shape, err)
			continue
		}
		if e.Opaque {
			// a custom type's declaration lives in its methods, not in the descriptor
			if _, cerr := certlib.CertJSON(desc); cerr == nil {
				t.Errorf("%s (%s): a custom type should have no derived declaration", e.Name, e.Shape)
			}
			continue
		}
		if e.Recursive {
			// a recursive type has no finite declaration; its unrollings are
			// declared per value by TestCorpusRecursive
			if _, rerr := certlib.CertJSON(desc); !errors.Is(rerr, certlib.ErrRecursive) {
				t.Errorf("%s (%s): recursive type should have no declaration, got err=%v", e.Name, e.Shape, rerr)
			}
			continue
		}
		if cert, cerr := certlib.CertJSON(desc); cerr != nil {
			t.Errorf("%s (%s): no in-house declaration: %v", e.Name, e.Shape, cerr)
		} else if cert != e.CertDecl {
			t.Errorf("DECLARATION DIVERGENCE (in-house) %s (%s):\n  dynamic-ssz %s\n  intended    %s", e.Name, e.Shape, cert, e.CertDecl)
		}
		got, err := certlib.SpecJSON(desc)
		switch {
		case e.IllFormed:
		case e.Extended:
			if err == nil {
				t.Errorf("%s (%s): extended shape has a spec declaration %s", e.Name, e.Shape, got)
			}
		case err != nil:
			t.Errorf("%s (%s): no declaration: %v", e.Name, e.Shape, err)
		case got != e.Decl:
			t.Errorf("DECLARATION DIVERGENCE %s (%s):\n  dynamic-ssz %s\n  intended    %s", e.Name, e.Shape, got, e.Decl)
		}
	}
}

// TestCorpusLink links every corpus type generically: spec-defined shapes
// are declared to the spec oracle at run time (which proves them well-formed
// by evaluation, so EthLib's theorems apply) and checked as TestSpecLink
// checks a certified type — verdicts, canonical bytes, roots, branches and
// multiproofs on every API path of both engines, for generated values, their
// mutations and the limit probes. Extended shapes, which have no
// specification, are checked for agreement across all paths and engines and
// for decode-canonicity.
func TestCorpusLink(t *testing.T) {
	entries := corpusEntries(t)
	o := startSpecOracle(t)
	c := startCertOracle(t)
	base := newEngineSet(typegen.Specs())
	rng := rand.New(rand.NewSource(20261113))
	st := &specStats{}
	linked := map[string]int{}
	// The oracles walk lists of bytes, element by element; a value beyond
	// corpusMaxOracle bytes (random shapes at depth 4 reach tens of
	// megabytes, or hundreds of thousands of tiny elements) is held to the
	// engines alone: round trip on every path and canonical re-encoding.
	corpusMaxOracle := 256 << 10
	if v, err := strconv.Atoi(os.Getenv("CORPUS_MAX_ORACLE")); err == nil && v > 0 {
		corpusMaxOracle = v
	}
	enginesOnly := 0

	for _, a := range linkAlgorithms(t) {
		o.algorithm(a.name)
		c.algorithm(a.name)
		eng := base.under(a)
		for _, e := range entries {
			e := e
			if e.Recursive {
				continue // TestCorpusRecursive declares these per value depth
			}
			// A type declaring its own algorithm is rooted under that one
			// (TestCorpusHash); a legacy child is refused under another algorithm
			// by design (TestCorpusLegacy), so it is linked under the default only.
			if e.HashDecl != "" || (e.Legacy && !a.isDefault()) {
				continue
			}
			desc, err := eng.refl.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(e.New()).Elem(), nil, nil, nil)
			if err != nil {
				t.Errorf("%s: descriptor: %v", e.Name, err)
				continue
			}
			sub := subject{name: e.Name, newFn: e.New, spec: !e.Extended && !e.IllFormed}
			// Every shape has an in-house codec, built from the proof-carrying
			// combinators at run time.
			if ans := c.declare(e.Name, e.CertDecl); ans != "OK" {
				t.Errorf("%s (%s): in-house declaration refused: %s", e.Name, e.Shape, ans)
				continue
			}
			if e.IllFormed {
				// A shape the specification forbids: the oracle must say so; the
				// engines are then only held to agree with each other.
				if ans := o.declare(e.Name, e.Decl); !strings.HasPrefix(ans, "ILLFORMED") {
					t.Errorf("%s (%s): the specification should refuse this declaration, oracle said %s", e.Name, e.Shape, ans)
					continue
				}
			} else if sub.spec {
				if ans := o.declare(e.Name, e.Decl); ans != "OK" {
					t.Errorf("%s (%s): declaration refused: %s", e.Name, e.Shape, ans)
					continue
				}
			}
			t.Run(a.name+"/"+e.Stage+"/"+e.Name, func(t *testing.T) {
				parentO, parentC := o.t, c.t
				o.t = t
				c.t = t
				o.opaqueLeaves = e.Legacy
				defer func() { o.t = parentO; c.t = parentC; o.opaqueLeaves = false }()
				ctx := a.name + "/" + e.Stage + "/" + e.Name
				// inHouse holds the engines to the in-house certified codec:
				// verdict agreement, and the root on every path; for spec-defined
				// shapes also agreement of the two formalizations' roots.
				inHouse := func(what string, raw []byte, goAccept bool, decoded any, specRoot string) {
					accepted, root := c.decode(e.Name, raw)
					if accepted != goAccept {
						t.Errorf("VERDICT DIVERGENCE %s %s (in-house): go=%v model=%v (go: %v; bytes 0x%s)", ctx, what, goAccept, accepted, eng.goRefusal(e.New, raw), shortHex(raw))
						return
					}
					if !accepted {
						return
					}
					if specRoot != "" && specRoot != root {
						t.Errorf("MODEL DIVERGENCE %s %s: in-house root %s, specification root %s", ctx, what, root, specRoot)
					}
					eng.rootPaths(failer(t, ctx+" "+what), decoded, root)
				}
				rapid.Check(t, func(rt *rapid.T) {
					v := sub.genValue(t, rt, eng)
					enc, ok := eng.encodePaths(failer(t, ctx), v)
					if !ok {
						t.Fatalf("%s: generated value is not encodable", ctx)
					}
					mut := mutateBytes(rt, enc)
					goAccept, mutDecoded := eng.decodePaths(failer(t, ctx+" mutation"), e.New, mut)
					if len(enc) > corpusMaxOracle {
						okDec, back := eng.decodePaths(failer(t, ctx), e.New, enc)
						if !okDec {
							t.Errorf("ROUNDTRIP %s: engines reject their own encoding (%d bytes)", ctx, len(enc))
						} else if diff := EqualNormalized(v, back); diff != "" {
							t.Errorf("ROUNDTRIP %s: decoded value differs: %s", ctx, diff)
						}
						if goAccept {
							if again, ok := eng.encodePaths(failer(t, ctx+" mutation re-encode"), mutDecoded); ok && !bytes.Equal(again, mut) {
								t.Errorf("CANONICITY %s: accepted a %d-byte mutation that re-encodes differently", ctx, len(mut))
							}
						}
						enginesOnly++
						return
					}
					specRoot, mutRoot := "", ""
					if sub.spec {
						accepted, root := o.decode(e.Name, enc)
						if !accepted {
							t.Errorf("VERDICT DIVERGENCE %s: spec rejects generated encoding 0x%s", ctx, shortHex(enc))
						} else {
							specRoot = root
							o.checkValue(e.Stage, e.Name, v, enc, specRoot, eng, rng, st)
						}
						specAccept, root := o.decode(e.Name, mut)
						if goAccept != specAccept {
							t.Errorf("VERDICT DIVERGENCE %s mutation: go=%v spec=%v (bytes 0x%s)", ctx, goAccept, specAccept, shortHex(mut))
						}
						if goAccept && specAccept {
							mutRoot = root
							o.checkValue(e.Stage+"-mut", e.Name, mutDecoded, mut, mutRoot, eng, rng, st)
						}
					} else {
						// No specification: the engines must round-trip the value
						// and accept only canonical bytes (the in-house codec then
						// answers for verdicts and roots).
						okDec, back := eng.decodePaths(failer(t, ctx), e.New, enc)
						if !okDec {
							t.Errorf("ROUNDTRIP %s: engines reject their own encoding 0x%s", ctx, shortHex(enc))
						} else if diff := EqualNormalized(v, back); diff != "" {
							t.Errorf("ROUNDTRIP %s: decoded value differs: %s", ctx, diff)
						}
						if goAccept {
							again, ok := eng.encodePaths(failer(t, ctx+" mutation re-encode"), mutDecoded)
							if ok && !bytes.Equal(again, mut) {
								t.Errorf("CANONICITY %s: accepted 0x%s but re-encodes as 0x%s", ctx, shortHex(mut), shortHex(again))
							}
						}
					}
					inHouse("value", enc, true, v, specRoot)
					inHouse("mutation", mut, goAccept, mutDecoded, mutRoot)
					linked[e.Name]++
				})
				for i, probe := range limitProbes(desc) {
					goAccept, decoded := eng.decodePaths(failer(t, ctx+" limit probe"), e.New, probe)
					root := ""
					if sub.spec {
						specAccept, specRoot := o.decode(e.Name, probe)
						if goAccept != specAccept {
							t.Errorf("VERDICT DIVERGENCE %s limit probe %d: go=%v spec=%v (%d bytes)", ctx, i, goAccept, specAccept, len(probe))
						}
						if goAccept && specAccept {
							root = specRoot
							o.checkValue(e.Stage+"-limit", e.Name, decoded, probe, root, eng, rng, st)
						}
					}
					inHouse(fmt.Sprintf("limit probe %d", i), probe, goAccept, decoded, root)
				}
			})
		}
	}
	t.Logf("corpus link: %d/%d types linked; %d values rooted, %d branches, %d multiproofs, %d refusals agreed; %d values beyond %d bytes held to the engines alone",
		len(linked), len(entries), st.vectors, st.proofs, st.multiproofs, st.refusedBoth, enginesOnly, corpusMaxOracle)
}
