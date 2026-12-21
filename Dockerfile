# syntax=docker/dockerfile:1

# ---- stage 1: build the React UI -------------------------------------------
FROM --platform=$BUILDPLATFORM node:24-alpine AS web-builder
WORKDIR /web

# install deps first so edits to source don't bust the npm cache layer
COPY web/package.json web/package-lock.json* ./
RUN --mount=type=cache,target=/root/.npm \
    if [ -f package-lock.json ]; then npm ci; else npm install; fi

COPY web/ ./
RUN npm run build


# ---- stage 2: build the Go binary with the UI embedded ---------------------
# Pinned to the *build* platform and cross-compiled with GOARCH below. A native
# Go cross-compile takes seconds; letting buildx run this stage under QEMU for
# arm64 takes minutes and gains nothing, because the output is a static binary.
FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine AS go-builder
WORKDIR /src

RUN apk add --no-cache git

# module graph first, same caching reason as above
COPY go.mod go.sum* ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

# the UI is embedded via embed.FS; it must exist before `go build` runs
COPY --from=web-builder /web/dist ./internal/webui/dist

ARG VERSION=dev
ARG COMMIT=unknown
# Filled in by BuildKit from the target platform. Declared without a default on
# purpose: a default here WINS over the value BuildKit supplies, which silently
# produces an amd64 binary inside an arm64 image. The shell falls back to the
# toolchain's own GOARCH so a legacy (non-BuildKit) build still works.
ARG TARGETARCH
ARG TARGETVARIANT
# CGO_ENABLED=0 keeps the binary static: modernc.org/sqlite is pure Go, and pure-Go
# image decoding means no libvips/ffmpeg linkage.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux \
    GOARCH="${TARGETARCH:-$(go env GOARCH)}" \
    GOARM="$(echo "${TARGETVARIANT}" | tr -d v)" \
    go build \
      -trimpath \
      -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
      -o /out/fileyard ./cmd/fileyard


# ---- stage 3: test runner (docker compose run --rm test) -------------------
FROM golang:1.26.11-alpine AS test
WORKDIR /src
RUN apk add --no-cache git
COPY go.mod go.sum* ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
# tests don't need the real UI, only that the embed target directory exists
RUN mkdir -p internal/webui/dist && touch internal/webui/dist/index.html
CMD ["go", "test", "./...", "-count=1"]


# ---- restic, the program that writes backups --------------------------------
# Pinned by checksum. Bumping the version means running the internal/backup
# tests against it: its exit codes and JSON output are parsed.
FROM --platform=$BUILDPLATFORM alpine:3.21 AS restic
ARG RESTIC_VERSION=0.20.0
ARG TARGETARCH
RUN set -eu; \
    case "${TARGETARCH:-$(apk --print-arch)}" in \
      amd64|x86_64) arch=amd64; sum=0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7 ;; \
      arm64|aarch64) arch=arm64; sum=1188daded239bccb5952a01d2ad33e77a0d3dc34f9d9fc1e7fdda618d44938ef ;; \
      *) echo "no pinned restic for ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    wget -qO /restic.bz2 "https://github.com/restic/restic/releases/download/v${RESTIC_VERSION}/restic_${RESTIC_VERSION}_linux_${arch}.bz2"; \
    echo "${sum}  /restic.bz2" | sha256sum -c -; \
    bunzip2 /restic.bz2; \
    chmod 755 /restic; \
    wget -qO /LICENSE "https://raw.githubusercontent.com/restic/restic/v${RESTIC_VERSION}/LICENSE"


# ---- stage 4: binary export target ----------------------------------------
# Extracts just the binary, without a container around it:
#   docker buildx build --target export -o type=local,dest=./dist .
#
# Deliberately NOT the final stage: `docker build .` with no --target builds the
# LAST stage, and a scratch image with no entrypoint fails at `docker run` with
# a bare "no command specified". The runnable image must come last.
FROM scratch AS export
COPY --from=go-builder /out/fileyard /fileyard


# ---- stage 5: runtime (default target) -------------------------------------
FROM alpine:3.21 AS runtime

# su-exec drops privileges in the entrypoint when PUID/PGID are used. Everything
# else is a runtime necessity, not a convenience.
RUN apk add --no-cache ca-certificates tzdata wget su-exec && \
    adduser -D -u 1000 -h /data fileyard

COPY --from=go-builder /out/fileyard /usr/local/bin/fileyard
COPY --from=restic /restic /usr/local/bin/restic
COPY --from=restic /LICENSE /usr/share/licenses/restic/LICENSE
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh

# /data holds spaces/ and the SQLite database; mount a volume here
VOLUME ["/data"]
WORKDIR /data

# Non-root by default. Override with `user:` in compose to run as another uid,
# or start as root with PUID/PGID and the entrypoint will adopt those ids and
# drop privileges before starting the server. The server never runs as root.
USER fileyard

EXPOSE 8080
ENV FILEYARD_ADDR=":8080" \
    FILEYARD_DATA="/data"

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
