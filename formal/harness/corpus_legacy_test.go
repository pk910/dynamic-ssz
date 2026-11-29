package harness

import (
	"encoding/hex"
	"errors"
	"reflect"
	"testing"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/formal/harness/corpus"
	"github.com/pk910/dynamic-ssz/formal/harness/typegen"
	"github.com/pk910/dynamic-ssz/sszutils"
	"pgregory.net/rapid"
)

// TestCorpusLegacy checks the rule for a child that offers only an
// argument-less HashTreeRoot (corpus stage legacy: every leaf behind such a
// type, as the first field of a container). The method hashes with SHA-256,
// so under SHA-256 it is called and every path answers the model root. Under
// another algorithm both engines refuse the value with
// ErrHashAlgorithmMismatch — unless the child's root takes no hashing (a
// basic value, a vector of basic values or a bit vector of up to 32 bytes:
// RootIsChunk, the same under every algorithm, so the method is still
// called) or the child is spec-parametric (its static methods are not used,
// so its structure is walked); then every path answers the model root under
// that algorithm. The engines' RootIsChunk must agree with the intended one.
func TestCorpusLegacy(t *testing.T) {
	var entries []corpus.Entry
	for _, e := range corpusEntries(t) {
		if e.Legacy {
			entries = append(entries, e)
		}
	}
	if len(entries) == 0 {
		t.Skip("no legacy types in the corpus (stage legacy)")
	}
	o := startSpecOracle(t)
	c := startCertOracle(t)
	eng := newEngineSet(typegen.Specs())
	keccak := hashAlgorithm{name: "keccak256", alg: algorithmByName(t, "keccak256")}
	engK := eng.under(keccak)
	checked, refused := 0, 0

	for _, e := range entries {
		e := e
		sub := subject{name: e.Name, newFn: e.New, spec: !e.Extended && !e.IllFormed}
		if ans := c.declare(e.Name, e.CertDecl); ans != "OK" {
			t.Errorf("%s (%s): in-house declaration refused: %s", e.Name, e.Shape, ans)
			continue
		}
		if sub.spec {
			if ans := o.declare(e.Name, e.Decl); ans != "OK" {
				t.Errorf("%s (%s): declaration refused: %s", e.Name, e.Shape, ans)
				continue
			}
		}
		desc, err := eng.refl.GetTypeCache().GetTypeDescriptor(reflect.TypeOf(e.New()).Elem(), nil, nil, nil)
		if err != nil {
			t.Errorf("%s: descriptor: %v", e.Name, err)
			continue
		}
		if got := desc.ContainerDesc.Fields[0].Type.RootIsChunk(); got != e.RootIsChunk {
			t.Errorf("%s (%s): RootIsChunk=%v, intended %v", e.Name, e.Shape, got, e.RootIsChunk)
		}
		expectRefusal := !e.RootIsChunk && !e.LegacySpec
		t.Run(e.Name, func(t *testing.T) {
			o.t, c.t = t, t
			defer func() { o.t, c.t = t, t }()
			rapid.Check(t, func(rt *rapid.T) {
				v := sub.genValue(t, rt, eng)
				enc, ok := eng.encodePaths(failer(t, e.Name), v)
				if !ok {
					t.Fatalf("%s: generated value is not encodable", e.Name)
				}
				modelRoot := func(alg string) string {
					c.algorithm(alg)
					acc, root := c.decode(e.Name, enc)
					if !acc {
						t.Fatalf("%s: in-house model rejects the generated encoding", e.Name)
					}
					if sub.spec {
						o.algorithm(alg)
						sacc, sroot := o.decode(e.Name, enc)
						if !sacc || sroot != root {
							t.Errorf("MODEL DIVERGENCE %s under %s: in-house %s, spec (%v) %s", e.Name, alg, root, sacc, sroot)
						}
					}
					return root
				}
				sha, kec := modelRoot("sha256"), modelRoot("keccak256")
				eng.rootPaths(failer(t, e.Name+" sha256"), v, sha)
				fail := failer(t, e.Name+" keccak256")
				if !expectRefusal {
					engK.rootPaths(fail, v, kec)
					checked++
					return
				}
				for _, en := range []struct {
					name string
					ds   *dynssz.DynSsz
				}{{"codegen", engK.gen}, {"reflection", engK.refl}, {"codegen-default-alg", engK.genDefault}, {"reflection-default-alg", engK.reflDefault}} {
					opts := engK.callOpts()
					if en.name == "codegen-default-alg" || en.name == "reflection-default-alg" {
						opts = nil
					}
					if r, err := en.ds.HashTreeRoot(v, opts...); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
						fail("%s/HashTreeRoot: root %x err=%v, want ErrHashAlgorithmMismatch (legacy child of %s)", en.name, r, err, e.Shape)
					}
					if tree, err := en.ds.GetTree(v, opts...); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
						root := ""
						if err == nil {
							root = hex.EncodeToString(tree.Hash())
						}
						fail("%s/GetTree: root %s err=%v, want ErrHashAlgorithmMismatch", en.name, root, err)
					}
				}
				if m, ok := v.(sszutils.FastsszHashRootWith); ok && eng.directStatic(v) {
					if root, err := engK.walk(m.HashTreeRootWith); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
						fail("generated/HashTreeRootWith with a keccak256 walker: root %s err=%v, want ErrHashAlgorithmMismatch", root, err)
					}
				}
				if m, ok := v.(sszutils.DynamicHashRoot); ok {
					if root, err := engK.walk(func(hh sszutils.HashWalker) error { return m.HashTreeRootWithDyn(eng.gen, hh) }); !errors.Is(err, sszutils.ErrHashAlgorithmMismatch) {
						fail("generated/HashTreeRootWithDyn with a keccak256 walker: root %s err=%v, want ErrHashAlgorithmMismatch", root, err)
					}
				}
				refused++
				checked++
			})
		})
	}
	t.Logf("legacy children: %d values across %d types, %d refused under keccak256 as intended", checked, len(entries), refused)
}
