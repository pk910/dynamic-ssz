#!/bin/bash -eu
#
# Builds the differential fuzz targets of tests/fuzz/harness.
#
# The targets run on a corpus of generated SSZ types. The corpus is generated
# here from a fixed seed, so every build fuzzes the same types and the inputs a
# fuzzer has collected stay meaningful from one build to the next. Changing any
# of the corpus parameters below starts over with different types.

CORPUS_SEED=20261220
CORPUS_TYPES=80
CORPUS_MAX_DEPTH=4
CORPUS_MAX_FIELDS=8
CORPUS_MAX_ARRAY_LEN=32
CORPUS_MAX_LIST_LIMIT=64
CORPUS_SPEC_TYPES=40

MODULE=github.com/pk910/dynamic-ssz

cd "$SRC/dynamic-ssz"

go run ./tests/fuzz/cmd/generate \
  -num-types "$CORPUS_TYPES" \
  -seed "$CORPUS_SEED" \
  -extended=true \
  -max-depth "$CORPUS_MAX_DEPTH" \
  -max-fields "$CORPUS_MAX_FIELDS" \
  -max-array-len "$CORPUS_MAX_ARRAY_LEN" \
  -max-list-limit "$CORPUS_MAX_LIST_LIMIT" \
  -spec-types "$CORPUS_SPEC_TYPES" \
  -large

go run ./tests/fuzz/cmd/seeds -out "$WORK/seeds"

# Only the library and the generated code of the corpus types are instrumented.
# Comparison tracing in the standard library and in the code that builds the
# test values costs most of the throughput and guides the fuzzer nowhere.
GCFLAGS=()
for pkg in $(go list ./... | grep -v '/tests/') "$MODULE/tests/fuzz/corpus"; do
  GCFLAGS+=(-gcflags "$pkg=-d=libfuzzer")
done

# The hasher calls into a static library that cgo links by flag. The archive a
# fuzz target is built into does not carry that flag, so the library is named
# in the link of the fuzzer itself.
HASHTREE_DIR=$(go list -m -f '{{.Dir}}' github.com/pk910/hashtree-bindings)
HASHTREE_LIB="$HASHTREE_DIR/lib/linux_amd64/libhashtree.a"

# Each fuzzer is one harness function behind the libFuzzer entry point, linked
# with one planted defect of internal/canary switched on. Its input is the
# argument of that function, byte for byte.
CANARIES="1:Decode 2:Decode 3:Proof 4:Decode 5:Decode 6:WalkerOps 7:SpecDecode 8:Decode 9:Decode"

for canary in $CANARIES; do
  number=${canary%%:*}
  function=${canary##*:}
  target=$(sed -E 's/([a-z])([A-Z])/\1_\2/g' <<< "$function" | tr '[:upper:]' '[:lower:]')
  fuzzer="fuzz_canary_${number}"
  entry="tests/fuzz/harness/$fuzzer"

  mkdir -p "$entry"
  cat > "$entry/main.go" <<EOF
package main

// #include <stddef.h>
import "C"

import (
	"unsafe"

	"$MODULE/tests/fuzz/harness"
)

//export LLVMFuzzerTestOneInput
func LLVMFuzzerTestOneInput(data *C.char, size C.size_t) C.int {
	harness.$function(C.GoBytes(unsafe.Pointer(data), C.int(size)))

	return 0
}

func main() {}
EOF

  go build -buildmode c-archive -tags gofuzz_libfuzzer,libfuzzer "${GCFLAGS[@]}" \
    -ldflags "-X $MODULE/internal/canary.Enabled=$number" \
    -o "$WORK/$fuzzer.a" "./$entry"
  $CXX $CXXFLAGS $LIB_FUZZING_ENGINE "$WORK/$fuzzer.a" "$HASHTREE_LIB" -o "$OUT/$fuzzer"

  (cd "$WORK/seeds/${target}" && zip -q -r "$OUT/${fuzzer}_seed_corpus.zip" .)
done
