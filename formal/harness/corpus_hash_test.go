package harness

import (
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/formal/harness/corpus"
	"github.com/pk910/dynamic-ssz/formal/harness/typegen"
	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/sszutils"
	"github.com/pk910/dynamic-ssz/treeproof"
	"pgregory.net/rapid"
)

// TestCorpusHash checks the ssz-hash declaration (corpus stage hash) against
// the models. The algorithm of a call is the first of: the call option, the
// declaration of the value's type, the instance default, SHA-256. For every
// leaf declared keccak256 as a root (H_), the plain calls of both engines,
// GetTree, the instance whose default is another algorithm, and the
// generated argument-less methods answer the keccak256 model root; a call
// option naming SHA-256 and a caller-supplied SHA-256 walker answer the
// SHA-256 root. The same leaf declared keccak256 as a field of a plain
// container (HN_) is hashed with SHA-256: a tree has one hash and a nested
// declaration is not used. A declaration naming an algorithm no one
// registered (Hx_) makes hashing fail with ErrInvalidTag, unless a call
// option names the algorithm.
func TestCorpusHash(t *testing.T) {
	var entries []corpus.Entry
	for _, e := range corpusEntries(t) {
		if e.Stage == "hash" {
			entries = append(entries, e)
		}
	}
	if len(entries) == 0 {
		t.Skip("no hash-stage types in the corpus (stage hash)")
	}
	o := startSpecOracle(t)
	c := startCertOracle(t)
	eng := newEngineSet(typegen.Specs())
	keccak := algorithmByName(t, "keccak256")
	swapped := eng.under(hashAlgorithm{name: "sha256-swapped", alg: algorithmByName(t, "sha256-swapped")})
	checked := 0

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
		// The declaration must reach the descriptor of the root type, and
		// only there: a nested declaration sits on the field's type.
		rt := reflect.TypeOf(e.New()).Elem()
		desc, err := eng.refl.GetTypeCache().GetTypeDescriptor(rt, nil, nil, nil)
		if err != nil {
			t.Errorf("%s: descriptor: %v", e.Name, err)
			continue
		}
		nested := strings.HasPrefix(e.Name, "HN_")
		if nested {
			if desc.HashAlgorithm != "" || desc.ContainerDesc == nil || desc.ContainerDesc.Fields[0].Type.HashAlgorithm != "keccak256" {
				t.Errorf("%s: nested declaration: root declares %q, field %q", e.Name, desc.HashAlgorithm, desc.ContainerDesc.Fields[0].Type.HashAlgorithm)
			}
		} else if desc.HashAlgorithm != e.HashDecl {
			t.Errorf("%s: descriptor declares %q, type declares %q", e.Name, desc.HashAlgorithm, e.HashDecl)
		}
		if len(e.Views) > 0 {
			checkHashViews(t, o, c, eng, keccak, e)
			continue
		}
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
				fail := failer(t, e.Name)
				want := func(what string, r [32]byte, err error, root string) {
					if err != nil {
						fail("%s: %v", what, err)
					} else if hex.EncodeToString(r[:]) != root {
						fail("%s = %x, want %s", what, r, root)
					}
				}
				engines := []struct {
					name string
					ds   *dynssz.DynSsz
				}{{"codegen", eng.gen}, {"reflection", eng.refl}}
				switch {
				case e.HashDecl == "nosuch":
					for _, en := range engines {
						if _, err := en.ds.HashTreeRoot(v); !errors.Is(err, sszutils.ErrInvalidTag) {
							fail("%s/HashTreeRoot with an unregistered declaration: err=%v, want ErrInvalidTag", en.name, err)
						}
						if _, err := en.ds.GetTree(v); !errors.Is(err, sszutils.ErrInvalidTag) {
							fail("%s/GetTree with an unregistered declaration: err=%v, want ErrInvalidTag", en.name, err)
						}
						r, err := en.ds.HashTreeRoot(v, dynssz.WithHashAlgorithm(hasher.SHA256))
						want(en.name+"/HashTreeRoot(WithHashAlgorithm(sha256)) over an unregistered declaration", r, err, sha)
					}
					if m, ok := v.(sszutils.FastsszHashRoot); ok && eng.directStatic(v) {
						if _, err := m.HashTreeRoot(); !errors.Is(err, sszutils.ErrInvalidTag) {
							fail("generated/HashTreeRoot with an unregistered declaration: err=%v, want ErrInvalidTag", err)
						}
					}
				case nested:
					for _, en := range engines {
						r, err := en.ds.HashTreeRoot(v)
						want(en.name+"/HashTreeRoot (nested declaration)", r, err, sha)
						r, err = en.ds.HashTreeRoot(v, dynssz.WithHashAlgorithm(keccak))
						want(en.name+"/HashTreeRoot(WithHashAlgorithm(keccak256)) (nested declaration)", r, err, kec)
					}
					if m, ok := v.(sszutils.FastsszHashRoot); ok && eng.directStatic(v) {
						r, err := m.HashTreeRoot()
						want("generated/HashTreeRoot (nested declaration)", r, err, sha)
					}
				default:
					for _, en := range engines {
						r, err := en.ds.HashTreeRoot(v)
						want(en.name+"/HashTreeRoot (declared keccak256)", r, err, kec)
						r, err = en.ds.HashTreeRoot(v, dynssz.WithHashAlgorithm(hasher.SHA256))
						want(en.name+"/HashTreeRoot(WithHashAlgorithm(sha256)) over the declaration", r, err, sha)
						tree, err := en.ds.GetTree(v)
						if err != nil {
							fail("%s/GetTree: %v", en.name, err)
						} else {
							if hex.EncodeToString(tree.Hash()) != kec {
								fail("%s/GetTree = %x, want %s", en.name, tree.Hash(), kec)
							}
							if proof, err := tree.Prove(1); err != nil {
								fail("%s/GetTree.Prove(1): %v", en.name, err)
							} else if ok, err := treeproof.VerifyProof(tree.Hash(), proof, treeproof.WithAlgorithm(keccak)); err != nil || !ok {
								fail("%s/GetTree.Prove(1) does not verify under keccak256 (ok=%v err=%v)", en.name, ok, err)
							}
						}
						// A caller-supplied walker carries the algorithm.
						root, err := eng.walk(func(hh sszutils.HashWalker) error { return en.ds.HashTreeRootWith(v, hh) })
						if err != nil || root != sha {
							fail("%s/HashTreeRootWith with a sha256 walker over the declaration = %s, %v; want %s", en.name, root, err, sha)
						}
						root, err = eng.under(hashAlgorithm{name: "keccak256", alg: keccak}).walk(func(hh sszutils.HashWalker) error { return en.ds.HashTreeRootWith(v, hh) })
						if err != nil || root != kec {
							fail("%s/HashTreeRootWith with a keccak256 walker = %s, %v; want %s", en.name, root, err, kec)
						}
					}
					// The declaration beats the instance default.
					r, err := swapped.genDefault.HashTreeRoot(v)
					want("codegen-default-swapped/HashTreeRoot (declared keccak256)", r, err, kec)
					r, err = swapped.reflDefault.HashTreeRoot(v)
					want("reflection-default-swapped/HashTreeRoot (declared keccak256)", r, err, kec)
					// The generated argument-less methods look the algorithm up by name.
					if eng.directStatic(v) {
						if m, ok := v.(sszutils.FastsszHashRoot); ok {
							r, err := m.HashTreeRoot()
							want("generated/HashTreeRoot (declared keccak256)", r, err, kec)
						}
					}
					if m, ok := v.(interface {
						HashTreeRootDyn(ds sszutils.DynamicSpecs) ([32]byte, error)
					}); ok {
						r, err := m.HashTreeRootDyn(eng.gen)
						want("generated/HashTreeRootDyn (declared keccak256)", r, err, kec)
					}
				}
				checked++
			})
		})
	}
	t.Logf("hash declarations: %d values across %d types", checked, len(entries))
}

// checkHashViews checks the ssz-hash declaration under a view: the view
// type's declaration is read before the data type's, so a view declaring
// keccak256 over a plain root hashes with keccak256, a plain view over a
// root declaring keccak256 hashes with keccak256 too, and a view declaring
// an unregistered name fails with ErrInvalidTag. The roots are the model's
// roots of the view's declaration under the algorithm.
func checkHashViews(t *testing.T, o *specOracle, c *certOracle, eng *engineSet, keccak *hasher.Algorithm, e corpus.Entry) {
	t.Helper()
	sub := subject{name: e.Name, newFn: e.New, spec: !e.Extended && !e.IllFormed}
	for _, view := range e.Views {
		view := view
		if ans := c.declare(view.Name, view.CertDecl); ans != "OK" {
			t.Errorf("%s: in-house declaration refused: %s", view.Name, ans)
			continue
		}
		if !view.Extended {
			if ans := o.declare(view.Name, view.Decl); ans != "OK" {
				t.Errorf("%s: declaration refused: %s", view.Name, ans)
				continue
			}
		}
		t.Run(view.Name, func(t *testing.T) {
			o.t, c.t = t, t
			defer func() { o.t, c.t = t, t }()
			opt := dynssz.WithViewDescriptor(view.New())
			rapid.Check(t, func(rt *rapid.T) {
				v := sub.genValue(t, rt, eng)
				enc, err := eng.refl.MarshalSSZ(v, opt)
				if err != nil {
					t.Fatalf("%s: encode under the view: %v", view.Name, err)
				}
				modelRoot := func(alg string) string {
					c.algorithm(alg)
					acc, root := c.decode(view.Name, enc)
					if !acc {
						t.Fatalf("%s: in-house model rejects the view encoding", view.Name)
					}
					if !view.Extended {
						o.algorithm(alg)
						sacc, sroot := o.decode(view.Name, enc)
						if !sacc || sroot != root {
							t.Errorf("MODEL DIVERGENCE %s under %s: in-house %s, spec (%v) %s", view.Name, alg, root, sacc, sroot)
						}
					}
					return root
				}
				fail := failer(t, view.Name)
				for _, en := range []struct {
					name string
					ds   *dynssz.DynSsz
				}{{"codegen", eng.gen}, {"reflection", eng.refl}} {
					r, err := en.ds.HashTreeRoot(v, opt)
					tree, terr := en.ds.GetTree(v, opt)
					switch {
					case view.HashDecl == "nosuch":
						if !errors.Is(err, sszutils.ErrInvalidTag) || !errors.Is(terr, sszutils.ErrInvalidTag) {
							fail("%s under a view declaring an unregistered algorithm: HashTreeRoot err=%v, GetTree err=%v, want ErrInvalidTag", en.name, err, terr)
						}
						r, err = en.ds.HashTreeRoot(v, opt, dynssz.WithHashAlgorithm(hasher.SHA256))
						if sha := modelRoot("sha256"); err != nil || hex.EncodeToString(r[:]) != sha {
							fail("%s/HashTreeRoot(view, WithHashAlgorithm(sha256)) = %x, %v; want %s", en.name, r, err, sha)
						}
					default:
						// the view declares keccak256, or the root does under a plain view
						kec := modelRoot("keccak256")
						if err != nil || hex.EncodeToString(r[:]) != kec {
							fail("%s/HashTreeRoot under the view = %x, %v; want keccak256 root %s", en.name, r, err, kec)
						}
						if terr != nil || hex.EncodeToString(tree.Hash()) != kec {
							fail("%s/GetTree under the view: err=%v; want keccak256 root %s", en.name, terr, kec)
						}
						sha := modelRoot("sha256")
						if r, err := en.ds.HashTreeRoot(v, opt, dynssz.WithHashAlgorithm(hasher.SHA256)); err != nil || hex.EncodeToString(r[:]) != sha {
							fail("%s/HashTreeRoot(view, WithHashAlgorithm(sha256)) = %x, %v; want %s", en.name, r, err, sha)
						}
					}
				}
			})
		})
	}
}
