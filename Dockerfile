# syntax=docker/dockerfile:1

# ---- stage 1: build the React UI -------------------------------------------
FROM node:24-alpine AS web-builder
WORKDIR /web

# install deps first so edits to source don't bust the npm cache layer
COPY web/package.json web/package-lock.json* ./
RUN --mount=type=cache,target=/root/.npm \
    if [ -f package-lock.json ]; then npm ci; else npm install; fi

COPY web/ ./
RUN npm run build


# ---- stage 2: build the Go binary with the UI embedded ---------------------
FROM golang:1.25-alpine AS go-builder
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
# CGO_ENABLED=0 keeps the binary static: modernc.org/sqlite is pure Go, and pure-Go
# image decoding means no libvips/ffmpeg linkage. See SCOPE.md 3a.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build \
      -trimpath \
      -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
      -o /out/dormer ./cmd/dormer


# ---- stage 3: test runner (docker compose run --rm test) -------------------
FROM golang:1.25-alpine AS test
WORKDIR /src
RUN apk add --no-cache git
COPY go.mod go.sum* ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
# tests don't need the real UI, only that the embed target directory exists
RUN mkdir -p internal/webui/dist && touch internal/webui/dist/index.html
CMD ["go", "test", "./...", "-count=1"]


# ---- stage 4: binary export target ----------------------------------------
# Extracts just the binary, without a container around it:
#   docker buildx build --target export -o type=local,dest=./dist .
#
# Deliberately NOT the final stage: `docker build .` with no --target builds the
# LAST stage, and a scratch image with no entrypoint fails at `docker run` with
# a bare "no command specified". The runnable image must come last.
FROM scratch AS export
COPY --from=go-builder /out/dormer /dormer


# ---- stage 5: runtime (default target) -------------------------------------
FROM alpine:3.21 AS runtime

RUN apk add --no-cache ca-certificates tzdata wget && \
    adduser -D -u 1000 -h /data dormer

COPY --from=go-builder /out/dormer /usr/local/bin/dormer

# /data holds spaces/ and the SQLite database; mount a volume here
VOLUME ["/data"]
WORKDIR /data
USER dormer

EXPOSE 8080
ENV DORMER_ADDR=":8080" \
    DORMER_DATA="/data"

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/dormer"]
