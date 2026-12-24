# syntax=docker/dockerfile:1
#
# An image that carries the go-treeshake binary, to be copied into the build
# stage of a multi-stage Dockerfile:
#
#   FROM golang:1.27 AS build
#   COPY --from=ghcr.io/shibukawa/go-treeshake:latest /go-treeshake /usr/local/bin/go-treeshake
#
# go-treeshake parses the toolchain's standard library with the go/parser and
# go/types it was built with, so it must be built with a Go at least as new
# (major.minor) as the build stage's: GO_VERSION.
#
# The build context is the whole checkout, .git included and nothing excluded
# (no .dockerignore): at a tagged, unmodified commit the go command then
# records the tag as the module version (go version -m shows v0.1.2, not
# (devel) or v0.1.2+dirty).
ARG GO_VERSION=1.27

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION} AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
	go build -trimpath -ldflags="-s -w" -o /out/go-treeshake ./cmd/go-treeshake

FROM scratch
COPY --from=build /out/go-treeshake /go-treeshake
COPY LICENSE /LICENSE
ENTRYPOINT ["/go-treeshake"]
