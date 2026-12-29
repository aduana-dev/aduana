# Production image. Build from the repository root: docker build -f backend/Dockerfile .
# The build stage runs on the builder's own platform and cross-compiles.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS TARGETARCH
# The release this image is built for. The backend's logs and telemetry carry it.
ARG ADUANA_VERSION=dev
WORKDIR /src
COPY proto/ proto/
COPY obs/ obs/
COPY backend/go.mod backend/go.sum backend/
RUN cd backend && go mod download
COPY backend/ backend/
# Go's build cache goes in a cache mount, not in this layer: the layer stays as small as the
# binary, and a rebuild on the same machine only compiles what changed.
RUN --mount=type=cache,target=/root/.cache/go-build \
    cd backend && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$ADUANA_VERSION" -o /aduana-backend ./cmd/aduana-backend

# The backend runs the Trivy client against the Trivy server. Keep this tag the same as ADUANA_TRIVY_IMAGE, or newer.
FROM aquasec/trivy:0.77.0 AS trivy

# Both binaries are static, so distroless is enough: CA certificates, a writable /tmp and
# the nonroot user (65532), with no shell or package manager.
FROM gcr.io/distroless/static:nonroot
COPY --from=trivy /usr/local/bin/trivy /usr/local/bin/trivy
COPY --from=build /aduana-backend /usr/local/bin/aduana-backend
ENV ADUANA_HTTP_ADDR=0.0.0.0:8080
USER 65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/aduana-backend"]
