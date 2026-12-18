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

func TestEmptyMaxLists(t *testing.T) {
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
						t.Fatalf("legacy zero bound rejected a nonempty list: %v", err)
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
					if engine.name == "generated" {
						if err := value.UnmarshalSSZ(wire); err == nil {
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

func TestEmptyMaxConflictingTags(t *testing.T) {
	for _, example := range []struct {
		tag  string
		want string
	}{
		{`ssz-max:"empty" ssz-type:"progressive-list" ssz-size:"1"`, `cannot be combined with a concrete size`},
		{`ssz-max:"empty" ssz-type:"progressive-list" dynssz-size:"N"`, `cannot be combined with a concrete size`},
		{`ssz-max:"empty" ssz-type:"progressive-list" dynssz-max:"N"`, `cannot be combined with dynssz-max`},
		{`ssz-max:"empty" ssz-type:"progressive-list" dynssz-max:"0"`, `cannot be combined with dynssz-max`},
		{`ssz-max:"empty" ssz-type:"vector" ssz-size:"1"`, `only applies to lists and bitlists`},
		{`ssz-max:"?,?,empty" ssz-type:"progressive-list"`, `only applies to lists and bitlists`},
		{`ssz-max:"?,empty" ssz-type:"bitlist"`, `cannot apply beyond the bitlist dimension`},
		{`ssz-max:"?,empty" ssz-type:"progressive-bitlist"`, `cannot apply beyond the bitlist dimension`},
	} {
		t.Run(example.tag, func(t *testing.T) {
			tag := example.tag
			want := example.want
			shape := reflect.StructOf([]reflect.StructField{{Name: "Items", Type: reflect.TypeOf([]byte(nil)), Tag: reflect.StructTag(tag)}})
			ds := dynssz.NewDynSsz(map[string]any{"N": 1}, dynssz.WithNoDelegation())
			if _, err := ds.MarshalSSZ(reflect.New(shape).Interface()); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("reflection: got %v; want %q", err, want)
			}
			field := types.NewField(token.NoPos, nil, "Items", types.NewSlice(types.Typ[types.Uint8]), false)
			if _, err := codegen.NewParser().GetTypeDescriptor(types.NewStruct([]*types.Var{field}, []string{tag}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("codegen: got %v; want %q", err, want)
			}
		})
	}
}
