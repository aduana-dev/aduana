# Production image. Build from the repository root: docker build -f backend/Dockerfile .
# The build stage runs on the builder's own platform and cross-compiles.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY proto/ proto/
COPY backend/go.mod backend/go.sum backend/
RUN cd backend && go mod download
COPY backend/ backend/
RUN cd backend && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /aduana-backend ./cmd/aduana-backend

# The backend matches SBOMs with Trivy. Keep this tag the same as ADUANA_TRIVY_IMAGE, or newer.
FROM aquasec/trivy:0.76.2 AS trivy

FROM alpine:3.22
RUN apk add --no-cache ca-certificates \
 && adduser -D -H -u 65532 aduana \
 && mkdir -p /var/cache/aduana-trivy && chown 65532 /var/cache/aduana-trivy
COPY --from=trivy /usr/local/bin/trivy /usr/local/bin/trivy
COPY --from=build /aduana-backend /usr/local/bin/aduana-backend
ENV ADUANA_HTTP_ADDR=0.0.0.0:8080 \
    ADUANA_TRIVY_CACHE_DIR=/var/cache/aduana-trivy
USER 65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/aduana-backend"]
