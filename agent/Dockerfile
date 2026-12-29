# Build from the repository root: docker build -f agent/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY proto/ proto/
COPY obs/ obs/
COPY agent/go.mod agent/go.sum agent/
RUN cd agent && go mod download
COPY agent/ agent/
# Go's build cache goes in a cache mount, not in this layer: the layer stays as small as the
# binary, and a rebuild on the same machine only compiles what changed.
RUN --mount=type=cache,target=/root/.cache/go-build \
    cd agent && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /aduana-agent ./cmd/aduana-agent

FROM gcr.io/distroless/static:nonroot
COPY --from=build /aduana-agent /aduana-agent
ENTRYPOINT ["/aduana-agent"]
