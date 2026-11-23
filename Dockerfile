# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags "-s -w -X main.version=$VERSION" -o /out/uptimer ./cmd/uptimer

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/uptimer /uptimer
# Keep the Go runtime frugal: soft memory limit + more aggressive GC.
ENV GOMEMLIMIT=64MiB GOGC=50 LISTEN_ADDR=:8080
EXPOSE 8080
USER nonroot:nonroot
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 CMD ["/uptimer", "healthcheck"]
ENTRYPOINT ["/uptimer"]
