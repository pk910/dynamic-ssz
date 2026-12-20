package engine

// This is intentionally independent of dynamic-ssz internals. It is a small,
// conservative SSZ implementation used as a fuzzing oracle for classic
// schemas. Unsupported annotations are skipped instead of being guessed at;
// official ethereum/ssz-specs vectors cover progressive types and unions.

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/internal/dummyhash"
)

type oracleTag struct {
	size []int
	max  []int
	typ  string
}

func parseOracleTag(tag reflect.StructTag) (oracleTag, bool) {
	result := oracleTag{typ: tag.Get("ssz-type")}
	for _, item := range []struct {
		name string
		dst  *[]int
	}{{"ssz-size", &result.size}, {"ssz-max", &result.max}} {
		value := tag.Get(item.name)
		if value == "" {
			continue
		}
		for _, part := range strings.Split(value, ",") {
			if part == "?" {
				*item.dst = append(*item.dst, -1)
				continue
			}
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 {
				return oracleTag{}, false
			}
			*item.dst = append(*item.dst, n)
		}
	}
	return result, true
}

func (tag oracleTag) shift() oracleTag {
	if len(tag.size) > 0 {
		tag.size = tag.size[1:]
	}
	if len(tag.max) > 0 {
		tag.max = tag.max[1:]
	}
	return tag
}

func oracleSupports(t reflect.Type, rawTag reflect.StructTag) bool {
	if rawTag.Get("dynssz-size") != "" || rawTag.Get("dynssz-max") != "" {
		return false
	}
	tag, ok := parseOracleTag(rawTag)
	if !ok || len(tag.size) > 1 || len(tag.max) > 1 {
		return false
	}
	if tag.typ != "" && tag.typ != "list" && tag.typ != "vector" {
		return false
	}
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	case reflect.Array, reflect.Slice:
		elem := t.Elem()
		if elem.Kind() == reflect.Array || elem.Kind() == reflect.Slice {
			return false
		}
		return oracleSupports(elem, "")
	case reflect.Struct:
		if t.PkgPath() == "time" || t.PkgPath() == "math/big" || t.PkgPath() == "github.com/pk910/dynamic-ssz" {
			return false
		}
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			if !field.IsExported() || field.Tag.Get("ssz-index") != "" || field.Tag.Get("ssz-excluded") != "" || !oracleSupports(field.Type, field.Tag) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func oracleDeref(value reflect.Value) reflect.Value {
	for value.Kind() == reflect.Ptr {
		if value.IsNil() {
			return reflect.Zero(value.Type().Elem())
		}
		value = value.Elem()
	}
	return value
}

func oracleFixedSize(t reflect.Type, tag oracleTag) (int, bool) {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool, reflect.Uint8:
		return 1, true
	case reflect.Uint16:
		return 2, true
	case reflect.Uint32:
		return 4, true
	case reflect.Uint64:
		return 8, true
	case reflect.Array:
		size, ok := oracleFixedSize(t.Elem(), tag.shift())
		return size * t.Len(), ok
	case reflect.Slice:
		if len(tag.size) == 0 || tag.size[0] < 0 {
			return 0, false
		}
		size, ok := oracleFixedSize(t.Elem(), tag.shift())
		return size * tag.size[0], ok
	case reflect.Struct:
		total := 0
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			fieldTag, _ := parseOracleTag(field.Tag)
			size, ok := oracleFixedSize(field.Type, fieldTag)
			if !ok {
				return 0, false
			}
			total += size
		}
		return total, true
	default:
		return 0, false
	}
}

func oracleMarshal(value reflect.Value, tag oracleTag) []byte {
	value = oracleDeref(value)
	switch value.Kind() {
	case reflect.Bool:
		if value.Bool() {
			return []byte{1}
		}
		return []byte{0}
	case reflect.Uint8:
		return []byte{byte(value.Uint())}
	case reflect.Uint16:
		out := make([]byte, 2)
		binary.LittleEndian.PutUint16(out, uint16(value.Uint()))
		return out
	case reflect.Uint32:
		out := make([]byte, 4)
		binary.LittleEndian.PutUint32(out, uint32(value.Uint()))
		return out
	case reflect.Uint64:
		out := make([]byte, 8)
		binary.LittleEndian.PutUint64(out, value.Uint())
		return out
	case reflect.Array, reflect.Slice:
		return oracleMarshalCollection(value, tag)
	case reflect.Struct:
		return oracleMarshalStruct(value)
	default:
		panic("unsupported reference kind: " + value.Kind().String())
	}
}

func oracleMarshalCollection(value reflect.Value, tag oracleTag) []byte {
	elemTag := tag.shift()
	if _, fixed := oracleFixedSize(value.Type().Elem(), elemTag); fixed {
		var out []byte
		for i := 0; i < value.Len(); i++ {
			out = append(out, oracleMarshal(value.Index(i), elemTag)...)
		}
		return out
	}
	return oracleOffsets(value.Len(), func(i int) []byte { return oracleMarshal(value.Index(i), elemTag) })
}

func oracleMarshalStruct(value reflect.Value) []byte {
	t := value.Type()
	fixedLen := 0
	parts := make([][]byte, t.NumField())
	variable := make([]bool, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag, _ := parseOracleTag(field.Tag)
		parts[i] = oracleMarshal(value.Field(i), tag)
		if _, ok := oracleFixedSize(field.Type, tag); ok {
			fixedLen += len(parts[i])
		} else {
			fixedLen += 4
			variable[i] = true
		}
	}
	var head, body []byte
	offset := fixedLen
	for i, part := range parts {
		if !variable[i] {
			head = append(head, part...)
			continue
		}
		word := make([]byte, 4)
		binary.LittleEndian.PutUint32(word, uint32(offset))
		head = append(head, word...)
		body = append(body, part...)
		offset += len(part)
	}
	return append(head, body...)
}

func oracleOffsets(count int, item func(int) []byte) []byte {
	if count == 0 {
		return nil
	}
	parts := make([][]byte, count)
	offset := count * 4
	out := make([]byte, 0, offset)
	for i := 0; i < count; i++ {
		parts[i] = item(i)
		word := make([]byte, 4)
		binary.LittleEndian.PutUint32(word, uint32(offset))
		out = append(out, word...)
		offset += len(parts[i])
	}
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

// oracleTree is the hash a tree is merkleized with: the function that
// compresses one pair of chunks into one, and the size of a chunk, which is
// the size of every node, leaf and root.
type oracleTree struct {
	hash  func(pair []byte) []byte
	chunk int
}

// The trees the oracle merkleizes with: the SHA256 of the specification, a
// second hash of the same chunk size, and stand-in hashes of chunks that hold
// five packed uint64 values (40 bytes) and four and a rest (36 bytes).
var (
	oracleSHA256 = oracleTree{chunk: 32, hash: func(pair []byte) []byte {
		sum := sha256.Sum256(pair)
		return sum[:]
	}}
	oracleSHA512256 = oracleTree{chunk: 32, hash: func(pair []byte) []byte {
		sum := sha512.Sum512_256(pair)
		return sum[:]
	}}
	oracleWide = []oracleTree{
		{chunk: 40, hash: dummyhash.Sum},
		{chunk: 36, hash: dummyhash.Sum},
	}
)

func oracleHTR(value reflect.Value, tag oracleTag, tree oracleTree) []byte {
	value = oracleDeref(value)
	switch value.Kind() {
	case reflect.Bool, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		root := make([]byte, tree.chunk)
		copy(root, oracleMarshal(value, tag))
		return root
	case reflect.Array, reflect.Slice:
		return oracleCollectionHTR(value, tag, tree)
	case reflect.Struct:
		roots := make([][]byte, value.NumField())
		for i := range roots {
			fieldTag, _ := parseOracleTag(value.Type().Field(i).Tag)
			roots[i] = oracleHTR(value.Field(i), fieldTag, tree)
		}
		return oracleMerkleize(roots, len(roots), tree)
	default:
		panic("unsupported reference kind: " + value.Kind().String())
	}
}

func oracleCollectionHTR(value reflect.Value, tag oracleTag, tree oracleTree) []byte {
	elem := value.Type().Elem()
	isVector := value.Kind() == reflect.Array || (len(tag.size) > 0 && tag.size[0] >= 0)
	limit := value.Len()
	if isVector && value.Kind() == reflect.Slice {
		limit = tag.size[0]
	}
	if !isVector && len(tag.max) > 0 {
		limit = tag.max[0]
	}

	var root []byte
	if oracleBasic(elem.Kind()) {
		// A chunk holds as many whole values as fit it.
		perChunk := tree.chunk / oracleBasicSize(elem.Kind())
		chunks := oraclePack(oracleMarshal(value, tag), oracleBasicSize(elem.Kind()), tree.chunk)
		root = oracleMerkleize(chunks, (limit+perChunk-1)/perChunk, tree)
	} else {
		roots := make([][]byte, value.Len())
		for i := range roots {
			roots[i] = oracleHTR(value.Index(i), tag.shift(), tree)
		}
		root = oracleMerkleize(roots, limit, tree)
	}
	if !isVector {
		root = oracleMixIn(root, uint64(value.Len()), tree)
	}
	return root
}

func oracleBasic(kind reflect.Kind) bool {
	return kind == reflect.Bool || kind == reflect.Uint8 || kind == reflect.Uint16 || kind == reflect.Uint32 || kind == reflect.Uint64
}

func oracleBasicSize(kind reflect.Kind) int {
	switch kind {
	case reflect.Bool, reflect.Uint8:
		return 1
	case reflect.Uint16:
		return 2
	case reflect.Uint32:
		return 4
	case reflect.Uint64:
		return 8
	default:
		return 0
	}
}

// secondHash is the Algorithm of the oracle's second hash, SHA-512/256: roots
// under it show that a value is merkleized with the algorithm a call names.
var secondHash = func() *hasher.Algorithm {
	alg, err := hasher.AlgorithmFor(func(dst, input []byte) error {
		for i := 0; i+64 <= len(input); i += 64 {
			sum := sha512.Sum512_256(input[i : i+64])
			copy(dst[i/2:], sum[:])
		}
		return nil
	}, 32)
	if err != nil {
		panic(err)
	}
	return alg
}()

// wideHashes are the Algorithms of the oracle's stand-in hashes of other
// chunk sizes, in the order of oracleWide.
var wideHashes = func() []*hasher.Algorithm {
	algs := make([]*hasher.Algorithm, len(oracleWide))
	for i, tree := range oracleWide {
		alg, err := hasher.AlgorithmFor(dummyhash.Pairs(tree.chunk), tree.chunk)
		if err != nil {
			panic(err)
		}
		algs[i] = alg
	}
	return algs
}()

// oraclePack cuts the serialization of basic values of size bytes each into
// chunks: a chunk holds as many whole values as fit it and is zero up to its
// end.
func oraclePack(data []byte, size, chunk int) [][]byte {
	held := chunk / size * size
	chunks := make([][]byte, (len(data)+held-1)/held)
	for i := range chunks {
		chunks[i] = make([]byte, chunk)
		copy(chunks[i], data[i*held:min(len(data), (i+1)*held)])
	}
	return chunks
}

// oracleMerkleize reduces chunks as the leaves of a tree wide enough for limit
// of them. A level holds the nodes with a chunk below them only: everything to
// their right is the root of an all-zero subtree of that level, so the cost
// follows the chunks and not the limit.
func oracleMerkleize(chunks [][]byte, limit int, tree oracleTree) []byte {
	count := max(len(chunks), limit)
	level := chunks
	zero := make([]byte, tree.chunk)
	pair := func(left, right []byte) []byte {
		return tree.hash(append(append(make([]byte, 0, 2*tree.chunk), left...), right...))
	}

	for width := 1; width < count; width <<= 1 {
		next := make([][]byte, (len(level)+1)/2)
		for i := range next {
			right := zero
			if 2*i+1 < len(level) {
				right = level[2*i+1]
			}
			next[i] = pair(level[2*i], right)
		}
		level, zero = next, pair(zero, zero)
	}

	if len(level) == 0 {
		return zero
	}
	return level[0]
}

func oracleMixIn(root []byte, length uint64, tree oracleTree) []byte {
	pair := make([]byte, 2*tree.chunk)
	copy(pair, root)
	binary.LittleEndian.PutUint64(pair[tree.chunk:], length)
	return tree.hash(pair)
}

// referenceCheck returns supported=false when the independent oracle does not
// model the schema. A supported mismatch is always reported.
func referenceCheck(value any, encoded []byte, root [32]byte) (detail string, supported, ok bool) {
	t := reflect.TypeOf(value)
	if !oracleSupports(t, "") {
		return "", false, true
	}
	rv := reflect.ValueOf(value)
	defer func() {
		if recovered := recover(); recovered != nil {
			detail = fmt.Sprintf("reference oracle panic: %v", recovered)
			supported = true
			ok = false
		}
	}()
	wantBytes := oracleMarshal(rv, oracleTag{})
	if !reflect.DeepEqual(wantBytes, encoded) {
		return fmt.Sprintf("marshal: dynssz=%x reference=%x", encoded, wantBytes), true, false
	}
	wantRoot := oracleHTR(rv, oracleTag{}, oracleSHA256)
	if !bytes.Equal(wantRoot, root[:]) {
		return fmt.Sprintf("root: dynssz=%x reference=%x", root, wantRoot), true, false
	}
	return "", true, true
}

// referenceSecondHashCheck compares a root under the oracle's second hash,
// of a schema the oracle models, with the oracle's own.
func referenceSecondHashCheck(value any, root [32]byte) (detail string, ok bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			detail = fmt.Sprintf("reference oracle panic: %v", recovered)
			ok = false
		}
	}()
	wantRoot := oracleHTR(reflect.ValueOf(value), oracleTag{}, oracleSHA512256)
	if !bytes.Equal(wantRoot, root[:]) {
		return fmt.Sprintf("second hash root: dynssz=%x reference=%x", root, wantRoot), false
	}
	return "", true
}

// referenceWideHashCheck compares a root under one of the oracle's hashes of
// another chunk size, of a schema the oracle models, with the oracle's own.
func referenceWideHashCheck(value any, tree oracleTree, root []byte) (detail string, ok bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			detail = fmt.Sprintf("reference oracle panic: %v", recovered)
			ok = false
		}
	}()
	wantRoot := oracleHTR(reflect.ValueOf(value), oracleTag{}, tree)
	if !bytes.Equal(wantRoot, root) {
		return fmt.Sprintf("root of %d byte chunks: dynssz=%x reference=%x", tree.chunk, root, wantRoot), false
	}
	return "", true
}
