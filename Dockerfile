ARG BASEDIR=/go/src/github.com/boring-registry/boring-registry

# The build stage always runs on the native platform of the builder.
# Since the final base image is distroless and we're just dropping in a binary, we can cross-compiles for the target platform.
# This avoids running the Go toolchain under QEMU emulation, which is significantly slower.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build

ARG TARGETOS
ARG TARGETARCH
ARG VERSION
ARG GIT_COMMIT
ARG BUILD_TIMESTAMP
ARG BASEDIR # use the default value

WORKDIR ${BASEDIR}

COPY . ${BASEDIR}
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags "-s -w \
    -X github.com/boring-registry/boring-registry/version.Version=${VERSION} \
    -X github.com/boring-registry/boring-registry/version.Commit=${GIT_COMMIT} \
    -X github.com/boring-registry/boring-registry/version.Date=${BUILD_TIMESTAMP}"

FROM gcr.io/distroless/static:nonroot

ARG BASEDIR
COPY --from=build ${BASEDIR}/boring-registry /

ENTRYPOINT ["/boring-registry"]
CMD ["server"]
