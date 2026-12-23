# The multi-stage build described in the README, used by the docker workflow
# to check the image: build testdata/cli with go-treeshake, run it.
ARG TREESHAKE_IMAGE=ghcr.io/shibukawa/go-treeshake:latest
ARG GO_VERSION=1.27
FROM ${TREESHAKE_IMAGE} AS treeshake

FROM golang:${GO_VERSION} AS build
COPY --from=treeshake /go-treeshake /usr/local/bin/go-treeshake
WORKDIR /src
COPY go.mod ./
COPY . .
RUN --mount=type=cache,target=/root/.cache \
	CGO_ENABLED=0 go-treeshake build -ldflags="-s -w" -trimpath -o /out/app ./cli

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]
