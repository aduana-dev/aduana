# Build from the repository root: docker build -f agent/Dockerfile .
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY proto/ proto/
COPY agent/go.mod agent/go.sum agent/
RUN cd agent && go mod download
COPY agent/ agent/
RUN cd agent && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /ek8s-agent ./cmd/ek8s-agent

FROM gcr.io/distroless/static:nonroot
COPY --from=build /ek8s-agent /ek8s-agent
ENTRYPOINT ["/ek8s-agent"]
