FROM gcr.io/oss-fuzz-base/base-builder-go

# The build context is this directory, so the module is cloned.
RUN git clone --depth 1 --branch pk910/ffuzz-harness \
      https://github.com/pk910/dynamic-ssz $SRC/dynamic-ssz
WORKDIR $SRC/dynamic-ssz

# compile_native_go_fuzzer builds a fuzz target against a replacement of the
# testing package, which the module has to require. The requirement is added to
# this copy of the module only. Everything the build needs from the network is
# fetched here, so build.sh works from the module cache alone.
RUN printf 'package harness\n\nimport _ "github.com/AdamKorcz/go-118-fuzz-build/testing"\n' \
      > tests/fuzz/harness/register.go && \
    go get github.com/AdamKorcz/go-118-fuzz-build/testing && \
    go mod download

COPY build.sh $SRC/
