FROM gcr.io/oss-fuzz-base/base-builder-go

# The build context is this directory, so the module is cloned.
RUN git clone --depth 1 --branch pk910/ffuzz-harness \
      https://github.com/pk910/dynamic-ssz $SRC/dynamic-ssz
WORKDIR $SRC/dynamic-ssz

# Everything the build needs from the network is fetched here, so build.sh
# works from the module cache alone.
RUN go mod download

COPY build.sh $SRC/
