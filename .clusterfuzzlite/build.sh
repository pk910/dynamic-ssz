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

MODULE=github.com/pk910/dynamic-ssz

cd "$SRC/dynamic-ssz"

go run ./tests/fuzz/cmd/generate \
  -num-types "$CORPUS_TYPES" \
  -seed "$CORPUS_SEED" \
  -extended=true \
  -max-depth "$CORPUS_MAX_DEPTH" \
  -max-fields "$CORPUS_MAX_FIELDS" \
  -max-array-len "$CORPUS_MAX_ARRAY_LEN" \
  -max-list-limit "$CORPUS_MAX_LIST_LIMIT"

# A target built by go-118-fuzz-build reads its []byte argument from the input
# behind a 4-byte big-endian length, so the seeds are written in that frame.
go run ./tests/fuzz/cmd/seeds -framed -out "$WORK/seeds"

# Only the library and the generated code of the corpus types are instrumented.
# Comparison tracing in the standard library and in the code that builds the
# test values costs most of the throughput and guides the fuzzer nowhere.
INSTRUMENTED=$({ go list ./... | grep -v '/tests/'; echo "$MODULE/tests/fuzz/corpus"; } | paste -sd, -)

# The hasher calls into a static library that cgo links by flag. The archive a
# fuzz target is built into does not carry that flag, so the library is named
# in the link of the fuzzer itself.
HASHTREE_DIR=$(go list -m -f '{{.Dir}}' github.com/pk910/hashtree-bindings)
HASHTREE_LIB="$HASHTREE_DIR/lib/linux_amd64/libhashtree.a"

for target in decode value walker; do
  fuzzer="fuzz_${target}"

  if [[ $SANITIZER == *coverage* ]]; then
    compile_native_go_fuzzer "$MODULE/tests/fuzz/harness" "Fuzz${target^}" "$fuzzer"
  else
    go-118-fuzz-build -tags gofuzz -include "$INSTRUMENTED" \
      -o "$WORK/$fuzzer.a" -func "Fuzz${target^}" "$SRC/dynamic-ssz/tests/fuzz/harness"
    $CXX $CXXFLAGS $LIB_FUZZING_ENGINE "$WORK/$fuzzer.a" "$HASHTREE_LIB" -o "$OUT/$fuzzer"
  fi

  (cd "$WORK/seeds/${target}" && zip -q -r "$OUT/${fuzzer}_seed_corpus.zip" .)
done
