# syntax=docker/dockerfile:1
# Build from the repository root:  docker build -f build/package/Dockerfile .

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
ARG TARGETOS TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/ntfy-mcp ./cmd/ntfy-mcp

# Static, distroless runtime: no shell, no package manager, CA certificates included, runs as non-root.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/ntfy-mcp /ntfy-mcp
USER nonroot:nonroot
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/ntfy-mcp", "healthcheck"]
ENTRYPOINT ["/ntfy-mcp"]
