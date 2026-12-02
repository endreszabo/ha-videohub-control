# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/videohub-control ./cmd/videohub-control

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/videohub-control /usr/local/bin/videohub-control
USER nonroot:nonroot
# health (HTTP). Unprivileged port: the image runs as non-root.
EXPOSE 8082/tcp
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/usr/local/bin/videohub-control", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/videohub-control"]
