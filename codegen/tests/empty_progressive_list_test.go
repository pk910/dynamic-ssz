package tests

import (
	"bytes"
	"crypto/sha256"
	"go/token"
	"go/types"
	"reflect"
	"strings"
	"testing"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/codegen"
	"github.com/pk910/dynamic-ssz/sszutils"
)

func TestEmptyProgressiveLists(t *testing.T) {
	type unbounded struct {
		Bytes []byte   `ssz-type:"progressive-list" ssz-max:"0"`
		Words []uint64 `ssz-type:"progressive-list" ssz-max:"0"`
		Rows  [][]byte `ssz-type:"progressive-list,progressive-list" ssz-max:"0,0"`
	}
	reflection := dynssz.NewDynSsz(nil, dynssz.WithNoDelegation())
	// An empty progressive list has the root in the consensus-specs Deposits
	// at_limit vector: SHA-256 of a zero tree root and a zero length chunk.
	emptyListRoot := sha256.Sum256(make([]byte, 64))
	pair := func(left, right [32]byte) [32]byte { return sha256.Sum256(append(left[:], right[:]...)) }
	wantRoot := pair(pair(emptyListRoot, emptyListRoot), pair(emptyListRoot, [32]byte{}))
	wantWire := []byte{12, 0, 0, 0, 12, 0, 0, 0, 12, 0, 0, 0}

	for _, engine := range []struct {
		name string
		ds   *dynssz.DynSsz
	}{
		{"reflection", reflection},
		{"generated", dynssz.NewDynSsz(nil)},
	} {
		t.Run(engine.name, func(t *testing.T) {
			var empty EmptyProgressiveLists
			if engine.name == "generated" {
				if _, ok := any(&empty).(sszutils.DynamicDecoder); !ok {
					t.Fatal("missing generated streaming decoder")
				}
				if err := empty.UnmarshalSSZ(wantWire); err != nil {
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
				{"rows", unbounded{Rows: [][]byte{{1}}}},
			} {
				t.Run(example.name, func(t *testing.T) {
					wire, err := reflection.MarshalSSZ(&example.value)
					if err != nil {
						t.Fatalf("legacy zero bound rejected a nonempty list: %v", err)
					}
					value := EmptyProgressiveLists(example.value)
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
					if engine.name == "generated" {
						if err := value.UnmarshalSSZ(wire); err == nil {
							t.Error("legacy decode accepted a nonempty list")
						}
					}
					value = EmptyProgressiveLists(example.value)
					if err := engine.ds.UnmarshalSSZ(&value, wantWire); err != nil || len(value.Bytes)+len(value.Words)+len(value.Rows) != 0 {
						t.Fatalf("buffer decode did not clear previous contents: %+v, %v", value, err)
					}
					value = EmptyProgressiveLists(example.value)
					if err := engine.ds.UnmarshalSSZReader(&value, bytes.NewReader(wantWire), len(wantWire)); err != nil || len(value.Bytes)+len(value.Words)+len(value.Rows) != 0 {
						t.Fatalf("stream decode did not clear previous contents: %+v, %v", value, err)
					}
				})
			}
		})
	}
}

func TestEmptyProgressiveListConflictingTags(t *testing.T) {
	const want = "empty-progressive-list cannot also declare an outer size or limit"
	for _, constraint := range []string{`ssz-size:"1"`, `ssz-max:"0"`, `dynssz-size:"N"`, `dynssz-max:"N"`} {
		t.Run(constraint, func(t *testing.T) {
			tag := `ssz-type:"empty-progressive-list" ` + constraint
			shape := reflect.StructOf([]reflect.StructField{{Name: "Items", Type: reflect.TypeOf([]uint64(nil)), Tag: reflect.StructTag(tag)}})
			ds := dynssz.NewDynSsz(map[string]any{"N": 1}, dynssz.WithNoDelegation())
			if _, err := ds.MarshalSSZ(reflect.New(shape).Interface()); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("reflection: got %v; want %q", err, want)
			}
			field := types.NewField(token.NoPos, nil, "Items", types.NewSlice(types.Typ[types.Uint64]), false)
			if _, err := codegen.NewParser().GetTypeDescriptor(types.NewStruct([]*types.Var{field}, []string{tag}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("codegen: got %v; want %q", err, want)
			}
		})
	}
}
