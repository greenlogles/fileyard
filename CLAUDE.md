# Dormer

Self-hosted file server for homelabs. Single Go binary, embedded React UI, SQLite by
default. See `SCOPE.md` for the full feature plan and the reasoning behind the
architecture — read it before making design decisions.

"Dormer" is a working name and may change; keep the name in one place
(`internal/config`) rather than hardcoding it across the tree.

## Build and run

```bash
docker compose up --build          # primary dev workflow
docker compose run --rm test       # run the Go test suite
go build ./cmd/dormer              # local build (needs Go >= 1.25)
```

Go 1.25+ is required: `golang.org/x/image` v0.45.0 declares `go >= 1.25.0`. Local
Go may be 1.24; the toolchain auto-downloads 1.25 via `GOTOOLCHAIN`. The Docker
image pins the version explicitly.

Frontend lives in `web/`, is built by Vite, and is embedded into the binary with
`embed.FS` at compile time. There is no separate static file server in production.

## Architecture invariants

These are load-bearing. Breaking one causes data loss or corruption, not just bugs.

**Disk is the source of truth; the DB is a rebuildable index.** Files live at their
real mirrored paths under `<data>/spaces/<slug>/`. Never store file bytes only in the
DB, and never assume the DB is complete — users drop files in over rsync and SMB. The
scanner reconciles. Any feature that would make `/data` unreadable without the app is
out of bounds.

**Every write is temp-file + `rename(2)`.** Write to `.yf/tmp/`, fsync, then rename
into place. Same filesystem, so the rename is atomic. Never write a user-visible path
in place — a crash mid-write must not truncate an existing file.

**Path handling is security-critical.** Every client-supplied path goes through
`internal/vfs.CleanPath` before touching the filesystem. It rejects `..`, absolute
paths, NUL and control characters, and normalizes Unicode to NFC (macOS sends NFD, so
`café` from Finder and from Chrome are otherwise different byte strings). Never call
`filepath.Join` on raw user input.

**`.yf/` is invisible.** The per-space sidecar holds trash, thumbnails, and upload
temp files. It must never appear in a listing, a search result, a zip download, or a
WebDAV response. Filter it at the lowest level, not in each handler.

**Files are identified by `(space_id, path)`, not an inode or UUID.** This is a
deliberate tradeoff of the mirrored layout: moving a file outside the app breaks
shares pointing at it. Surface that as a broken-link state, never a 500.

## Conventions

- Errors wrap with `%w` and context: `fmt.Errorf("scan %s: %w", path, err)`
- HTTP handlers stay thin — parse, call a service in `internal/`, encode. No business
  logic in `internal/httpapi`.
- Services take `context.Context` first and never touch `http.Request`.
- SQL lives in the package that owns the table. No shared query grab-bag.
- Migrations are append-only, numbered, and never edited once committed.
- Table-driven tests. Filesystem tests use `t.TempDir()`, never a fixed path.

## Security rules

- Passwords: argon2id via `internal/auth`. Never add a second hashing path.
- Sessions: httpOnly + Secure + SameSite cookies with CSRF tokens. Not JWTs in
  localStorage.
- Public share tokens: 128-bit from `crypto/rand`, compared with
  `subtle.ConstantTimeCompare`. Never a sequential ID or a hash of the path.
- Decode image dimensions with `image.DecodeConfig` and reject oversized images
  *before* decoding pixels. A 30000x30000 PNG is a ~3.6 GB allocation and a trivial
  memory-exhaustion DoS from anyone who can upload.
- Authorize on every request against the space grant, not on the previous page's
  state. There is no "trusted" internal endpoint.

## Performance notes (measured, see SCOPE.md §3a)

- Thumbnail cost is dominated by *decode* (~195 ms for 12 MP), not scaling (~2 ms).
  Don't micro-optimize the scaler.
- Downscale in two steps: `ApproxBiLinear` to ~2x target, then `CatmullRom`. 20x
  faster than single-step CatmullRom at high reduction ratios, near-identical output.
- Thumbnails encode to **JPEG**. `golang.org/x/image/webp` is decode-only; there is no
  pure-Go WebP encoder, and cgo libwebp would break the static binary.
- Generate thumbnails asynchronously with a bounded worker pool. Peak allocation is
  48-78 MB per PNG decode, so an unbounded pool will OOM a homelab box.

## Out of scope

Do not add without discussion: video transcoding, collaborative editing, comments,
activity feeds, tags, chat, a plugin system, or anything requiring Redis or a separate
worker process. The product is a fast file server. Nextcloud drift is the failure mode.
