# Build from the repository root: docker build -f agent/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY proto/ proto/
COPY agent/go.mod agent/go.sum agent/
RUN cd agent && go mod download
COPY agent/ agent/
RUN cd agent && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /aduana-agent ./cmd/aduana-agent

FROM gcr.io/distroless/static:nonroot
COPY --from=build /aduana-agent /aduana-agent
ENTRYPOINT ["/aduana-agent"]
