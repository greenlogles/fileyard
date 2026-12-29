# FileYard

Self-hosted file server for homelabs. Single Go binary, embedded React UI, SQLite by
default. The reasoning behind the architecture lives in this file; read the
relevant sections before making design decisions. User documentation is in
`docs/`, one file per topic. Keep the README a short overview that links there.

The name is **FileYard** (domain `fileyard.app`). Keep it in one place
(`internal/config`) rather than hardcoding it across the tree. It replaced the
working name "Dormer", which collided with an existing iOS app of that name;
old migrations still mention `DORMER_*` variables and stay as written.
The GitHub user `fileyard` is held by someone else, so the repository and
image live under `greenlogles` (`github.com/greenlogles/fileyard`,
`ghcr.io/greenlogles/fileyard`).

## Build and run

```bash
docker compose -f docker-compose.test.yaml up --build   # primary dev workflow
docker compose -f docker-compose.test.yaml --profile tools run --rm test
make build                           # local binary with the UI embedded
make test                            # go test ./...
make release                         # cross-compiled binaries into dist/
cd web && npm run dev                # UI with hot reload, proxying to :8080
```

Two compose files, deliberately: `docker-compose.test.yaml` **builds** from the
checkout and is the dev/test one; `docker-compose.yaml` **pulls** the published
image from `ghcr.io/greenlogles/fileyard` and is what an operator runs. Never add a `build:`
key to the second — it exists so a user never needs a Go or Node toolchain.

CI lives in `.github/workflows/build.yaml` (GitHub, image to ghcr.io with
`GITHUB_TOKEN`) and `.gitea/workflows/build.yaml` (a self-hosted mirror; needs a
`REGISTRY` variable and `REGISTRY_USERNAME` / `REGISTRY_TOKEN` secrets). Keep the
two in step. In both, the SQLite, Postgres and S3 test jobs gate the multi-arch
image push and the tag release.

The Dockerfile's Go stage is pinned to `--platform=$BUILDPLATFORM` and
cross-compiles via `GOARCH=$TARGETARCH`. Do not give `ARG TARGETARCH` a default:
a default wins over the value BuildKit supplies, which yields an amd64 binary
inside an arm64 image — it runs fine on the build host and fails only on a Pi.

`make web` builds the UI into `web/dist` **and copies it to
`internal/webui/dist`**, which is the path `embed.FS` reads. Building the Go
binary without that copy embeds a stale or empty UI.

Go 1.26.11+ is required. `golang.org/x/image` already requires Go 1.25, and the
higher patch floor includes the `os.Root` security fixes used to confine every
local filesystem operation. The toolchain auto-downloads it via `GOTOOLCHAIN`;
the Docker image pins the version explicitly.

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

**The disk is never filled on purpose.** A full disk stops SQLite, and then
nobody can sign in or delete anything to make room. Every path that writes user
bytes asks `disk.Guard` first, against the directory it stages in, and streams
of unknown length ask again as they go. Moving to trash and deleting never ask.

**A WebDAV file is published only if its whole body arrived.** The webdav
library calls `Close` after a failed copy too, and `Close` is what renames.

**Path handling is security-critical.** Every client-supplied path goes through
`internal/vfs.CleanPath` before touching the filesystem. It rejects `..`, absolute
paths, NUL and control characters, and normalizes Unicode to NFC (macOS sends NFD, so
`café` from Finder and from Chrome are otherwise different byte strings). Never call
`filepath.Join` on raw user input.

**WebDAV writes are atomic too.** `internal/dav` stages into `.yf/tmp` and
renames on Close rather than writing the destination in place, because a client
may seek and rewrite arbitrary ranges. Do not "simplify" it to an `os.OpenFile`
on the real path.

**`.yf/` is invisible.** The per-space sidecar holds trash, thumbnails, and upload
temp files. It must never appear in a listing, a search result, a zip download, or a
WebDAV response. Filter it at the lowest level, not in each handler.

**Files are identified by `(space_id, path)`, not an inode or UUID.** This is a
deliberate tradeoff of the mirrored layout: moving a file outside the app breaks
shares pointing at it. Surface that as a broken-link state, never a 500.

## Desktop sync: temporary files and settling

`clients/vfs/diskfs` scans an ordinary sync folder for local edits. It must not
offer a downloader's incomplete file to the server: that can upload partial
bytes or manufacture a conflict with a remote file of the same temporary name.

The scanner therefore excludes the fixed, Nextcloud-derived local-name set:
browser partial downloads (`*.part`, `*.filepart`, `*.crdownload`), editor
locks/backups, OS metadata, and synchronizer internals. See `vfs.IsExcludedName`
for the exact list. An excluded path is neither uploaded nor treated as a
remote deletion if an older client had recorded it. Do not casually add generic
application extensions here: exclusions intentionally make matching user files
local-only. In particular, ordinary `*.tmp` files are not excluded.

For unknown temporary names, a newly discovered regular file is held in memory
until its size and modification time match for **three consecutive scans**.
Any change resets the count. This delays an ordinary new-file upload by at most
two poll intervals (normally 60 seconds), but prevents a large active download
from being uploaded mid-write. Existing tracked-file edits and new directories
remain immediate. Pending observations are deliberately not persisted; after a
restart the short settling period simply begins again.

## Layout

```
cmd/fileyard/          entrypoint, wiring, janitor
internal/vfs/        path validation -- everything from a client goes through this
internal/storage/    Backend interface, local mirrored tree, and S3 object store
internal/s3/         SigV4 signing and a minimal S3 client over net/http
internal/db/         schema, migrations, sqlite pragmas
internal/auth/       argon2id, sessions, passkeys, invites, login throttling
internal/webauthn/   passkey verification: challenges, client data, signatures
internal/space/      spaces, membership, folder grants, role resolution
internal/index/      filesystem scanner, fsnotify watcher, FTS5 search
internal/files/      file ops, trash, streamed zip, resumable uploads, mime
internal/share/      public links
internal/thumb/      thumbnail generation and cache
internal/httpapi/    handlers and middleware
internal/dav/        WebDAV: user-scoped FileSystem + Basic/token auth
internal/notify/     in-app notifications, optional email copies
internal/mail/       SMTP sender, disabled when unconfigured, and the one email layout
internal/backup/     scheduled restic backups: profiles, scheduler, purge, checks
internal/receiver/   other people's backups stored here, over restic's REST protocol
internal/maint/      backup snapshots, export/import for a backend migration
internal/disk/       free-space reserve every write respects
internal/update/     asks GitHub whether a newer release is out; only tells
internal/snapshot/   ZFS snapshots of an attached dataset, read-only
internal/dbtest/     opens SQLite or Postgres for the shared test suite
internal/webui/      embed shim for the built UI
deploy/kubernetes/   kustomize manifests for the published image (one replica, by design)
deploy/helm/fileyard/ the same deployment as a Helm chart; keep the two in step
web/                 React + TypeScript + Vite
```

## Spaces, roles and the filesystem hazards that shaped them

A **space** is the one concept that is not a folder: a storage root with an
owner and a membership list. Each new account gets a personal space unless
`--personal-spaces=false`; a shared folder is a space with more than one member. Spaces rather than shared folders mounted into
each user's tree, because a mirrored layout cannot have one directory live in two
trees without symlinks or copies, so every byte has exactly one path.

- Roles are `viewer`, `editor`, `manager` (`space.Role`), and the owner is a
  manager who cannot be removed. A sub-folder grant shares a folder at a role and
  is a DB row, never a symlink. **No per-file ACLs, no inheritance overrides, no
  deny rules**: deliberately.
- Admins are not implicit members of other users' spaces. Administering the
  install is not entitlement to read everyone's documents.
- A space's directory name (slug) is readable, chosen at creation and never
  changed (`^[a-z0-9]+(-[a-z0-9]+)*$`), because the browsable-disk promise is
  worth more than the cost of renaming a directory. A personal space is an
  ordinary space, which keeps one code path.
- The `.yf/` sidecar is the price of the mirrored layout and the only non-user
  data on disk. Deleting it loses trash, versions and thumbnails, nothing else.
  Trash is per space so a space stays self-contained and movable.
- Names that are legal on Linux but not portable (Windows device names, trailing
  space or dot, `:*?"<>|`) are allowed on disk and flagged by
  `vfs.UnsyncableReason`; they are reported, never refused, because they may
  already exist in a tree that arrived over rsync.
- Concurrent writes to one path serialize on a keyed lock (`internal/files`
  `keyedLocker`). Detecting a concurrent change is `If-Match`, not the lock.

## Why these clients, and not others

Built in order of value per unit of work: web, WebDAV, then the desktop and
Android clients. What v1 had to do to leave all of them possible was a documented
HTTP API with a change journal, a stable etag per file, and token auth for
non-browser clients.

- **WebDAV** has the broadest client support, but Windows' built-in redirector is
  slow and limits files to ~50 MB without a registry edit, so `rclone mount` is
  what to recommend there.
- **Mimicking the Nextcloud client API was rejected.** The surface is large, not
  a documented contract, and free to change under you. What those clients
  actually require has not been audited; treat it as unverified.
- **Background photo backup is app-level behavior, not a protocol**, so no
  generic protocol provides it. That is why Android is a native client and why
  there is no iOS app: iOS background upload is its own project.

## Two storage backends

A space is `local` or `s3`, chosen per space and stored on the `spaces` row.
Per space rather than per server on purpose: the mirrored-tree guarantee does
not survive an object store, and a global switch would take it from every space
to give it to one.

Three interfaces divide the work, and which one a thing belongs in is the
decision that keeps being made wrong:

- **`Backend`** is everything expressible as a virtual path. Prefer it always.
- **`SidecarStore`** is trash: moving user data in and out of `.yf`. It exists
  because `vfs.CleanPath` refuses `.yf` for client input and must keep doing so,
  so the trash needs its own door rather than a weakened check.
- **`LocalScratch()`** is upload staging and thumbnails -- rebuildable caches
  that live on local disk for *every* backend, including S3. A partially
  received upload cannot live in a bucket. For local it resolves to the space's
  own sidecar, so those paths are unchanged.

`storage.LocalTree` is the escape hatch for the few things that genuinely need a
real path: the fsnotify watcher, WebDAV, and version storage. Callers assert it
and step aside when it is absent. Reach for it only when nothing else will do --
anything expressible through the three above belongs there, or it will work on
one backend and silently not on the other.

S3 credentials are encrypted with the same `secret.Box` as TOTP secrets, and the
secret key is never returned by any read. Configuration is proved against the
bucket before a space row is written, because a wrong endpoint or a read-only
key otherwise produces a space that merely looks empty.

On S3, renaming a folder copies every object beneath it and `Create` atomicity is
emulated with multipart uploads, so folder moves on a large tree are slow. If
that becomes the main use case, a content-addressed layout is the answer and it
is a rewrite of this layer only. Rename is not versioning-specific: trash, moves,
uploads, thumbnails and WebDAV all finish with it, so S3 emulates it regardless.

Publishing a finished resumable upload keeps two branches deliberately: on a
real tree the staging file is already on the destination filesystem, so
`rename(2)` publishes it at any size, while routing it through `Backend.Create`
would copy every byte twice. Do not "simplify" that to one path.

## SQLite reads go to a second, read-only pool

The write handle is capped at one connection because SQLite allows one writer.
That cap used to apply to reads as well, so a query waited on whatever
transaction held the connection -- a scan's commit blocked session validation
and stalled every authenticated request. Measured: 2.0s versus 6ms on Postgres.

`DB.QueryContext` / `QueryRowContext` now use `d.read`, a separate pool opened
`mode=ro`; `ExecContext` and everything inside a `Tx` stay on the writer. WAL is
what makes this safe -- readers see the last committed snapshot and never block
the writer, so read-your-own-writes still holds across the two handles.

Two things to keep right:

- **Read-pool pragmas live in the DSN**, not in an `ExecContext`. A pragma
  applies to the connection that ran it, and a pool opens connections lazily, so
  a statement would configure one connection and leave the rest at defaults.
- **`mode=ro` is a guard, not a tweak.** A write accidentally routed through
  `Query` fails loudly instead of contending with the real writer.

`read` is nil on Postgres, whose pool already serves concurrent readers.

## No write holds the SQLite writer for long

Separating reads was not enough: a 180k-file first scan committed in one
transaction, and every authenticated request still stalled for minutes,
because session validation touches `last_seen_at` and queued behind it. Two
rules now, each with a test:

- **Bulk writes commit in bounded batches.** `ScanSpace` applies renames in
  one transaction, then inserts, updates and deletes `scanBatchSize` (1000)
  rows at a time, each row with its journal entry. A batch boundary is
  indistinguishable from a scan interrupted by a crash, which the next scan
  already converges. Clearing the content index batches the same way.
- **Request-path bookkeeping never waits for the writer.** The session and
  app-token touch and expired-session delete run under a 250 ms deadline and are skipped when
  it passes; the next request a minute later tries again. Do not make them
  plain `ExecContext` calls again.

## Content indexing is a separate opt-in

`internal/content` extracts text for MCP. With `FILEYARD_MCP_INDEX_CONTENT`
off (the default, even with MCP on) nothing reads the whole tree: MCP analyzes
one file when a tool asks for it, and every search -- MCP and the web UI --
matches names and paths only. Rows cached on demand must not make a file
findable by content while indexing is off, or search finds exactly the files
someone happened to open. With it on, the background sweep reads every file
once, and `/api/search` appends content matches (`contentMatch`) after name
matches. Measured on a real install: ~290 MB of database for the first 4% of
305k files, which is why it is off by default. The admin panel shows the
cache's size and clears it; the cache is rebuildable, and SQLite keeps the
freed pages for reuse rather than shrinking the file.

## The OpenAPI spec is hand-written and checked against the router

`internal/apidocs/openapi.json` is the single copy -- deliberately not also in
`api/`, because two copies drift and that trap has already been paid for once
with `web/dist`. JSON rather than YAML so neither Go nor the browser needs a
YAML parser; it is a valid OpenAPI wire format.

Hand-written rather than generated: the generators for stdlib `net/http` are
weak, and half of what a client needs is not derivable from a handler signature
-- that an absent `since` differs from `since=0`, that an absent hash means
"unknown" rather than "no hash", that a 412 is answered with a second call and
not a retry.

Coverage is a stated subset (files, sync, sharing, account). Admin, OIDC,
invites, 2FA enrolment and notifications are deliberately outside it. So
`TestSpecDocumentsOnlyRealEndpoints` checks one direction only: **the spec must
never describe a route the router does not serve**, because a client written
against a fabricated path fails at runtime with a bare 404. An undocumented
route is fine.

Serving is gated by `--api-docs` (`auth` default, `admin`, `off`) and is
**never public in any mode**. A homelab server ends up on the internet, and the
spec enumerates every endpoint and request shape -- it is the more useful half
to an attacker, not the rendered page. `off` and a non-admin under `admin` get
404, not 403, so an operator who turned it off does not have that advertised.

## Two database backends

Queries are written **once**, in SQLite's `?` placeholder style. `internal/db`
rewrites them to `$N` for Postgres, so never write dialect-specific placeholders
and never reach past `*db.DB` / `*db.Tx` to the embedded `*sql.DB`, which would
bypass the rewrite.

Every schema change needs a migration in **both** `migrations/sqlite/` and
`migrations/postgres/`, with the same table and column names. Timestamps are
BIGINT milliseconds and booleans are 0/1 integers on both, so the same Go
scanning code works either way.

**An update is undoable or it does not start** (`internal/db/update.go`). Before
the first pending migration the SQLite file is copied beside itself; if that
fails nothing is migrated. A database with a newer schema than this binary
knows is refused, naming the copy. Postgres gets the refusal but no copy.

Run the suite against Postgres before claiming a schema change works:

```bash
docker run -d --name pg -e POSTGRES_PASSWORD=fileyard -e POSTGRES_USER=fileyard \
  -e POSTGRES_DB=fileyard -p 55432:5432 postgres:17-alpine
FILEYARD_TEST_POSTGRES_DSN='postgres://fileyard:fileyard@127.0.0.1:55432/fileyard?sslmode=disable' \
  go test ./...
```

Dialect traps already hit once each, so they are worth knowing:

- `INTEGER` is 32-bit in Postgres. A Unix-millisecond timestamp overflows it;
  use `BIGINT`.
- `ON CONFLICT DO UPDATE SET x = x + 1` is ambiguous in Postgres. Qualify it:
  `SET x = tablename.x + 1`. SQLite accepts either, so this fails only on
  Postgres — and silently, if the caller swallows the error.

## Conventions

- Errors wrap with `%w` and context: `fmt.Errorf("scan %s: %w", path, err)`
- HTTP handlers stay thin — parse, call a service in `internal/`, encode. No business
  logic in `internal/httpapi`.
- Services take `context.Context` first and never touch `http.Request`.
- SQL lives in the package that owns the table. No shared query grab-bag.
- Migrations are append-only, numbered, and never edited once committed.
- Table-driven tests. Filesystem tests use `t.TempDir()`, never a fixed path.
- Every type that crosses the HTTP boundary carries explicit JSON tags. Without
  them the client receives Go field names (`ID`, not `id`), which typechecks
  fine on both sides and fails only at runtime.

## Security rules

- Passwords: argon2id via `internal/auth`. Never add a second hashing path.
- Sessions: httpOnly + SameSite cookies with CSRF tokens. Not JWTs in
  localStorage. `Secure` is per-request (`--secure-cookies=auto`), not
  unconditional: a browser discards a Secure cookie sent over plain HTTP, which
  breaks every LAN install while protecting nothing there.
- App tokens (`fyd_` prefix) authenticate the JSON API as well as WebDAV, via
  `Authorization: Bearer`. Bearer requests skip CSRF; **cookie requests never
  do**. The exemption is keyed on the header being present, not on the user or
  the route, because CSRF exists to defend ambient authority and a browser
  never attaches an `Authorization` header by itself. Do not "unify" the two
  branches of `requireSession`.
- App tokens carry scopes (`files:read`, `files:write`, `shares:write`;
  pre-scope tokens hold `legacy:full`). `tokenScopeFor` in
  `internal/httpapi/server.go` is the single map from route to required scope,
  and a route it does not list is refused to every token. `/api/me/*` (apart
  from `GET /api/me` and `/api/me/quota`), `/api/admin/*`, members, grants,
  versioning and scans are closed to tokens, so a leaked device credential
  cannot mint tokens, revoke the others, disable 2FA, or widen access.
  `legacy:full` grants any *listed* scope, never an unlisted route. Add new
  routes to that map; do not add a second check beside it.
- Public share tokens: 128-bit from `crypto/rand`, compared with
  `subtle.ConstantTimeCompare`. Never a sequential ID or a hash of the path.
- A link's download limit counts one download per visitor per file per hour,
  so a video's range requests are one download. The visitor cookie only names a
  browser; the pass it finds is server memory, ends after five times the file's
  size has been sent, and lets that one file through a reached limit. Revocation
  and expiry are checked on every request.
- Decode image dimensions with `image.DecodeConfig` and reject oversized images
  *before* decoding pixels. A 30000x30000 PNG is a ~3.6 GB allocation and a trivial
  memory-exhaustion DoS from anyone who can upload.
- Authorize on every request against the space grant, not on the previous page's
  state. There is no "trusted" internal endpoint.

## Performance notes (measured)

Benchmarked on a synthetic 4000x3000 (12 MP) image to a 320 px thumbnail. The
image was random noise, the worst case for compression and aliasing, and the
numbers come from one machine: timings and output sizes were compared, quality
was not judged by eye.

- Thumbnail cost is dominated by *decode* (~195 ms JPEG, ~200 ms PNG for 12 MP),
  not scaling (~2 ms). Don't micro-optimize the scaler.
- The stdlib has no scaler (`image/draw` copies without resizing), so
  `golang.org/x/image/draw` is required. It also supplies the BMP, TIFF and WebP
  decoders. The cost was +224 KB of binary for stdlib JPEG/PNG/GIF and +644 KB
  with x/image, on a ~6 MB binary when measured.
- Downscale in two steps: `ApproxBiLinear` to ~2x target, then `CatmullRom`. 20x
  faster than single-step CatmullRom at high reduction ratios, near-identical output.
- Thumbnails encode to **JPEG**. `golang.org/x/image/webp` is decode-only; there is no
  pure-Go WebP encoder, and cgo libwebp would break the static binary.
- Generate thumbnails asynchronously with a bounded worker pool, never inline in a
  directory listing (a 200-photo folder is ~40 s of CPU). Peak allocation is
  48-78 MB per PNG decode (18-47 MB for JPEG), so an unbounded pool will OOM a
  homelab box.
- HEIC costs ~1.2s per 9 MP photo through the WASM decoder, against ~0.2s for
  the same picture as JPEG. It is the slowest thing this server does per file.
- RAW costs almost nothing (43-180 ms measured), because no RAW is ever
  decoded -- see below.

## HEIC is decoded in a sandbox; RAW is not decoded at all

Two formats, two entirely different answers, and neither one links C.

**HEIC** is an HEVC frame in an ISO base media container, and no pure-Go HEVC
decoder exists. `internal/thumb/heic.go` runs libheif and libde265 compiled to
WebAssembly under wazero. The binary stays static and cross-compiles as before,
at +2.7 MB (16.9 -> 19.6 MB, measured with release flags).

The sandbox is the point, not the price. libde265 is a C codec parsing input
from anyone who can upload to a space; native, a memory-safety bug there is
remote code execution in the file server, and under WebAssembly it is a failed
decode. That is also why `heic.ForceWasmMode` is pinned on: the library will
otherwise use a system `libheif.so` if it finds one, giving up both the sandbox
and behaving identically on every machine.

**Camera RAW is never decoded.** A RAW file is a sensor dump; rendering it means
demosaicing and a per-body colour profile, which is what libraw exists for.
Every camera already writes a JPEG preview into the file for its own screen, so
`internal/thumb/raw.go` walks the container and lifts that out. It is the
manufacturer's rendering of their own data, and it costs one JPEG decode of a
few hundred kilobytes instead of forty megabytes.

Three rules there are load-bearing, and each has a test that fails when it is
removed:

- **A candidate is proved by decoding its header before it is believed.** In a
  Canon CR2 the *sensor data* is lossless JPEG and opens with the same SOI
  marker a preview does -- 19 MB of it. Trusting the marker means reading all of
  that to hand `image/jpeg` something it cannot read, on every request, because
  nothing is cached when generation fails.
- **The smallest sufficient preview wins**, not the largest. A NEF carries both
  1632x1080 and 4928x3280; the small one is the same picture for a ninth of the
  decode, and by construction it is never the sensor data.
- **The IFD walk keeps a visited set.** A directory pointing at itself is a
  stack overflow otherwise, and the file is attacker-supplied.

Reading is ranged rather than buffered (`thumb.Source`): structure comes from
one 1 MB head read, then the preview itself. Measured 1.2 MB read of a 20 MB
file. Do not "simplify" that back to reading the whole file -- on S3 it is the
difference between two requests and pulling the object.

`files.CanThumbnail` is the single list, and it is now sent to clients as
`thumb` on every entry. The web UI used to keep its own copy in
`Browser.tsx`, which is exactly the two-copies-drift trap; adding HEIC and RAW
server-side would have changed nothing on screen.

## File identity, and why the scanner is allowed to guess but the app is not

Every journal entry carries `file_id` — `files.id`, stable for the life of a
file. It is what lets a client tell a rename from "one file vanished and an
unrelated one appeared", and it is the difference between moving a local copy
and re-downloading a 4 GB file over a phone connection.

Two paths produce a `rename` change, and they are not interchangeable:

- **`Scanner.Rename`** is for moves made through the app. It updates the rows
  in place, keeping each `id`. It *knows*. `files.Service.Move` must call it
  rather than Remove-then-reindex, which is what it used to do.
- **`pairRenames`** is for moves made outside it — `mv`, rsync, SMB — where a
  scan sees only a before and an after. It *guesses*.

The guess is deliberately timid, and the asymmetry is the reason: missing a
rename costs a client one re-download, but pairing two unrelated files tells it
to move a file it should have kept, and data goes missing. So it pairs only
regular, non-empty files whose size+mtime is unique on both sides. Do not
loosen those conditions to catch more renames — the ones it declines are
already correct as a delete plus a create.

Renaming a directory journals every path beneath it, not just the top: a client
tracks `a/x/y` by its own path and would otherwise be left holding a file that
no longer exists anywhere.

`Scanner.Upsert` resolves the existing row before writing. It must keep the
stored `id` rather than minting one, and must journal nothing when the etag is
unchanged — otherwise re-indexing after a move reports a create for every file
that only moved, and a client re-downloads the tree it just moved.

## Hashes are never computed on the scanning path

The etag is size+mtime and stays that way: a scan touches every file, and
hashing there is what makes a large tree unscannable. `content_hash` is SHA-256,
cached on `files` against `hash_etag` — the etag it was taken from — so an
out-of-band write invalidates it automatically and there is nothing to remember
to clear. Never serve a hash when `hash_etag != etag`.

Size+mtime alone would repeat an etag: filesystems stamp mtime from a coarse
clock (measured: consecutive same-size writes shared a millisecond), and a
client holding the older etag would pass `If-Match` and overwrite the newer
file. So every local publish -- `atomicFile.Close`, `publishStaged`, WebDAV's
Close -- calls `storage.StampAfterDest` before its rename, which keeps mtimes
strictly increasing per path. That fixes it without changing the etag format,
which would make every file look modified to every client at once. Out-of-band
writes get no such guarantee. On S3, `LastModified` has one-second resolution
and cannot be set, so same-size writes within a second can still share an etag.

Hashes are filled in where the bytes are already moving: `files.Service.Write`
tees into a hasher for the cost of a memcpy. Everything else is on demand, plus
a slow background sweep (`internal/index/backfill.go`, `--hash-backfill`) for
what arrived over rsync.

That sweep has two guards which are the whole reason it is safe, and both look
like fussy detail until they are removed:

- **A batch that hashes nothing ends the pass.** The pending query is ordered,
  so a file that can never be read sits at the head of every batch — without
  this it is an infinite read loop against a user's disk.
- **`SetHash` reports whether it stored anything.** A file rewritten mid-read
  fails its `etag` guard and stays pending; counting that as success is the same
  infinite loop by another route. Never discard that bool in a loop.

Nothing depends on the sweep having finished — on-demand hashing is always
correct — so a failure there is logged and retried, never escalated.
`HashesFor` (the batch, `POST .../hashes`) is **cache-only on purpose** — making
it compute would let one small request read every byte in the space. `Hash`
(`GET .../hash`) computes, one file per request.

## Conflicts are refused, described, and never resolved by the server

A write with `If-Match` that no longer matches returns 412 carrying the server's
current entry and its content hash, so a client decides in one round trip and
can spot the identical-content case that needs no resolution. A file deleted
underneath the client is also a conflict (`"deleted": true`), not a free create
— recreating it would undo someone's delete silently.

`?onConflict=fork` is the only resolution the server offers: write the client's
copy beside the server's under a name the server chooses and reserves, because
two clients picking their own would collide. Repeated forks are numbered, never
overwritten. Do not add merging, last-writer-wins, or automatic forking — the
failure mode of the automatic approaches (Syncthing, Nextcloud) is silence, and
that is what this design rejects.

## The watcher is not the correctness mechanism

`internal/index/watch.go` exists for latency only. The periodic rescan
(`--rescan-interval`, floored at 1m) is what guarantees the index matches disk,
and it runs whether or not the watcher is up. Do not "optimize" it away when the
watcher looks reliable: inotify drops events on queue overflow, runs out of
descriptors against a host sysctl a container cannot raise, and on NFS/SMB/FUSE
reports this machine's own writes while staying silent about every change made
by another client. `DetectWatchSupport` handles that last case by filesystem
type, deliberately not by a runtime probe -- a probe's own write generates a
local event on NFS, so it would report success for exactly the case in doubt.

Keep `WatchSupport.Reason` (the watcher cannot work here) separate from
`Warning` (something else is wrong, but watching is fine). overlayfs is the
example: it delivers events normally, so it is watchable, but it usually means
the data directory is a container's writable layer and will be lost with the
container. Test `classify` against magic numbers, never the filesystem the test
machine happens to provide -- CI runs in a container where `t.TempDir()` is on
overlayfs.

## Runtime settings vs pinned configuration

`internal/settings` holds values an admin may change from the web UI, but a flag
or environment variable always wins and the panel renders the field read-only,
naming what pinned it. Never invert that: an edit that appears to save and then
reverts when the compose file is read again on restart looks like the app losing
data. `config.Editable(key)` is the single check; `editableEnv` in
`internal/config` is the whole list of what may be changed at runtime, and a
setting read once at startup must not be added to it.

An environment variable set to the empty string counts as **unset** for pinning,
because compose files habitually write `FOO: ${FOO:-}`.

## OIDC has no JWT dependency, on purpose

`internal/oidc` implements the confidential-client authorization code flow and
nothing else. The ID token is fetched by the server directly from the token
endpoint over TLS, so OIDC Core 3.1.3.7 permits skipping signature validation —
which is what keeps this stdlib-only and the binary static. The claim checks
(issuer, audience, expiry, nonce) are load-bearing precisely because the
signature is not checked; do not weaken them.

If implicit or hybrid flow is ever added, tokens would arrive via the browser
where the channel proves nothing, and signature verification becomes mandatory.

The provider comes from flags or the environment, or from the admin panel
(`oidc.Manager`, one JSON row in `settings`, the secret sealed with
`secret.Box`). An issuer in the environment pins all of it. Rules there:

- **A blank secret keeps the stored one only for the same issuer and client**,
  or retyping the issuer would send the secret to another host.
- **Take `Manager.Provider()` once per request**; an admin may swap it midway.
- **Saving proves the discovery document, not the secret**, which providers
  check only during a sign-in. The panel says so.
- **A sign-in started on another address than the callback's hops there once**
  (`canonicalOIDCStart`), because the flow cookies would not come back. The
  `hop` marker stops a loop behind a proxy that rewrites `Host`.
- Admin groups are deliberately not in the panel.

Admin sync is gated on `Provider.ManagesAdmin()`. Without that gate an install
with no configured admin groups reads "in no admin group" as "should not be an
admin" and demotes its own local admins on first SSO sign-in — caught only
because `guardLastAdmin` happened to refuse.

## Passkeys have no WebAuthn dependency either

`internal/webauthn` verifies the two ceremonies with the standard library and
no CBOR parser: the browser hands over the authenticator data and an ordinary
DER public key (`getPublicKey()`), and with no attestation requested the CBOR
object would prove nothing more. Checking attestation would change that.

- **User verification is mandatory**, because a passkey skips the second
  factor. Do not relax it to "preferred".
- **Changes go through `requireRecent`.** A passkey outlives the session that
  adds it, so a stolen cookie must not be enough. The admin section uses the
  same check.
- **A password change removes them** (`auth.RevokeCredentials`): anything that
  retires app tokens must retire passkeys.
- **Challenges are not stored when issued.** Anyone may ask for one, so each
  carries its expiry and a MAC; only answered ones are remembered, to refuse a
  replay. The key is per process (one replica by design).
- **The relying party is `BaseURL`'s host**, else the request's. The page
  compares `support.origin` with its own address and says why when they differ.
- **The offer is made by the sign-in response** (`offerPasskey`), once per
  account and never after single sign-on, whose policy it would bypass.

## Versioning rides on the atomic-write invariant

`internal/version` captures history in the window that temp-file + `rename(2)`
already creates: the old file is intact, the replacement is fully written. The
`storage.PrePublisher` hook exists for exactly that moment.

`link(2)` first, `FICLONE` next, copy last. Hard links are safe here **because
of the ordering** — the version is linked before the rename, and the rename then
points the live path at a different inode, so a later in-place write reaches only
the live file. Reverse that order (move the old file out, then rename the new one
in) and there is a window where the path does not exist. Do not reorder it.

A capture failure never fails the user's write: refusing an upload because the
history copy failed trades the file they have for the one they used to have.

Versions live under `.yf/`, so listings, search, zip and WebDAV exclude them
through the existing `vfs.IsHidden` check rather than any new filtering.

Because it rides on that invariant, versioning is a **storage capability, not a
policy**. `Backend.Capabilities()` declares it and `Backend.Unsupported()`
explains its absence; the local backend has it because `rename(2)` leaves the
old inode linkable, and an object store will not, because overwriting a key
leaves no such moment. Resolve it through `space.VersioningSupported` — never by
type-asserting a backend — and remember that support outranks preference:
`Versioning()` returns false when the storage cannot do it, whatever the admin
or the server default says. Do not "fix" that by making the toggle writable
again; a setting that saves and then does nothing is the exact failure the
pinned-configuration rule above exists to prevent.

## The container is never root

`docker-entrypoint.sh` runs as `fileyard` (uid 1000) by default. `PUID`/`PGID` are
honoured only when the container is started as root, and the script drops
privileges with `su-exec` before exec'ing the server. It deliberately does not
chown the tree recursively: on a large library that costs minutes at every
start, and on a shared bind mount it would rewrite ownership the operator set on
purpose. `internal/selfcheck` reports unreachable paths instead.

## The desktop client syncs in both directions, and the order is load-bearing

`clients/` is a separate Go module (`make release-clients`). The engine in
`clients/core` pulls the journal and then pushes local edits, **in that order,
in one goroutine per mount**. Both halves of that matter:

- Pulling first means a local edit is offered to the server only after
  everything the server knew a moment ago has been applied here, so "both sides
  touched it" is a real conflict rather than an artefact of stale state.
- Nothing runs concurrently with the local scan. A scan overlapping a pull sees
  the file the pull is in the middle of writing and reports it as the user's own
  edit -- which uploads the bytes just downloaded.

**The pull direction must never overwrite a local edit.** `diskfs` refuses with
`vfs.ErrLocallyModified` when the file on disk is not the one it last wrote, and
the engine resolves that by pushing the local version up as a conflicted copy
before calling `Overwrite`. This was found only by running the client against a
real server: it is invisible in every unit test where the volume is a fake, and
the user's edit disappears with nothing anywhere recording that it existed.
`Overwrite` is a separate method from `UpdatePlaceholder` precisely so that
destroying local bytes is always a deliberate call.

Two more that look like fussy detail and are not:

- **The scan refuses rather than reporting mass deletion it cannot account
  for** (`ErrRootMissing`). An unplugged drive or a share that mounts empty
  otherwise reads as "the user deleted everything", and the client carries that
  faithfully to the server.
- **The tracking file lives in the config directory, never in the synced
  folder.** In the folder it would be uploaded, and then it would arrive on
  every other machine.

Applying a journal entry twice must be harmless, because a failed page is
retried from its start and the journal echoes this client's own changes back.
`RenamePlaceholder` therefore treats "already at the new name" as done,
reports `vfs.ErrNotFound` when neither name exists (the engine creates the
item instead), and moves an untracked local item that holds the new name aside
under a conflicted-copy name (`vfs.LocalConflictName`) rather than letting
`os.Rename` replace it. An entry that still fails for a local reason is
skipped after `maxApplyAttempts` cycles and shown to the user, who can
Resync the folder; a transient failure (network, 5xx) is never skipped,
because skipping on an outage would leave the folder quietly different from
the server.

Uploads are conditional (`If-Match`) and conflicts are resolved by forking,
never by picking a winner. Identical content on both sides is settled with no
transfer at all, using the hash the 412 already carries -- without that check,
re-attaching a folder to the space it came from forks every file in it.

## Desktop sign-in goes through the browser

`fileyard-sync` never asks for a password. It listens on `127.0.0.1` on a
random port, opens `/oauth/desktop/authorize` in the system browser, and the
server's own web login handles the password, second factor or single sign-on
before a consent page. The browser is redirected to the loopback listener with
a one-time code, which the client trades at `/oauth/desktop/token` with its
PKCE verifier for an ordinary scoped `fyd_` token (RFC 8252). Three rules:

- **Only a loopback IP is a valid redirect** (`auth.ValidLoopbackRedirect`):
  not `localhost`, not any other host. That is what delivers the code only to
  the machine that asked for it, and what keeps the page from being an open
  redirect.
- **A code is burned by the first attempt, right or wrong.** Codes are in
  memory (one replica by design) and live five minutes.
- **The listener ignores a callback without the matching `state`** rather than
  ending the sign-in, so another page on the machine cannot cancel it.

**The Android app uses the same endpoints**, with `auth.MobileRedirect`
(`app.fileyard:/oauth`) as the only accepted non-loopback redirect, compared
exactly. A custom scheme rather than an HTTPS app link because app links are
verified against domains listed in the APK, and every install has its own.
Another app can claim the scheme and see the code: PKCE makes it useless, and
the consent page must therefore never be skipped. `GET /api/auth/setup` reports
`mobileBrowserSignIn`, which the app checks before opening a browser, because
an older server answers the redirect with a 400. The consent page preselects
"No expiry" for a phone: signing in again there drops its folder sync setup.

These are separate from MCP's OAuth (`internal/mcpauth`): they mint app
tokens, not MCP connections, and work with MCP disabled. The web login's
`oauth_return` accepts exactly the two authorize paths (`isOAuthReturn` in Go
and in `web/src/api.ts`).

## The desktop settings window is one Fyne app on Windows and Linux

`cmd/fileyard-sync/settings_fyne.go` replaced the Walk (Win32) window, so
both platforms share every screen. Four things there are load-bearing:

- **It runs in its own process** (`--desktop-ui`), never in the daemon. Fyne
  and the tray each own the main thread of their process, and the window
  reaches the daemon only through the loopback control API, like the tray.
- **Fyne needs cgo.** `make release-clients` builds a target with cgo when
  `CLIENT_CC_<os>_<arch>` names a compiler (gcc and mingw-w64 by default on
  amd64) and without it otherwise; a cgo-free build opens its settings in
  the browser (`settings_browser.go`). A named compiler that is missing fails
  the build rather than silently shipping one without its window.
- **The cgo Linux binary links libGL, X11 and Wayland at load time**, so on a
  headless server the daemon itself would not start. That is why
  `fileyard-sync-linux-amd64-headless` (cgo-free) is released beside it.
- **Fyne does not fail without a display**: it logs that GLFW could not start
  and spins an event loop with no window. `runDesktopUI` checks for
  `DISPLAY`/`WAYLAND_DISPLAY` first, so `openSettings` sees the process exit
  and falls back to the browser. Missing OpenGL with a display present is not
  detected.

## The Android app is a separate client, not a port of the desktop one

`clients/android/` is a Kotlin app against the documented HTTP API, sharing no
code with `clients/`. What `clients/core` is good at -- folder scanning,
conflict forking, following the journal -- is not what a camera-roll uploader
does, and gomobile would put an NDK toolchain and a Go runtime in the APK to
reuse the parts that do not apply. It needs a JDK and an Android SDK that no
other part of this repo needs, so it is outside `make`; CI has its own `android`
job that installs them, uploads a debug APK as an artifact, and on a tag builds
the signed `fileyard-android.apk` for the release. See
`clients/android/README.md`.

Six things there are load-bearing:

- **Sign-in goes through the browser** (`net/BrowserSignIn.kt`); the email and
  password form is the fallback for older servers and phones without a browser.
- **There, the password is used once and thrown away.** Sign-in trades it for an app
  token and drops the session, because `tokenScopeFor` refuses every token on
  the account-management routes. A test asserts the server still refuses it;
  if that refusal ever moves, the test is the thing that will notice.
- **An address found in DNS is suggested, never applied** (`net/Discovery.kt`,
  a TXT record at `_fileyard.<domain>`). Whoever runs the Wi-Fi answers that
  query, so filling it in silently would send a password to a stranger's server.
- **The upload offset is the server's `received`, never the client's count.**
  A wrong offset does not fail -- it writes bytes in the wrong place and
  publishes a corrupt file that lists correctly.
- **Files found already on the server are counted apart from uploaded ones.**
  After a reinstall the queue is empty and everything settles by name and size
  with no transfer; reporting that as "backed up 4,000 items" is the kind of
  confident wrong number that costs the user's trust in every other number on
  the screen.
- **The backup's folder layout may change under files already sent**
  (`backup/BackupLayout.kt`). A new upload is first looked for under every
  layout, or a reinstall that starts with another one sends the whole camera
  roll again. A moved file gets its phone name back for the same reason. An
  install that backed up before the choice existed keeps its old layout, and
  files move only when the user asks.

Its `ProtocolTest` runs against a **real server** (`FILEYARD_TEST_URL`, skipped
without it) rather than a fake. That is what caught `POST /folder`: the spec
documented a JSON body, the handler reads `?path=`, and a body-shaped request
is not refused -- it creates the space root and returns 201. A fake written from
the same misreading would have agreed. `TestSpecDocumentsOnlyRealEndpoints`
checks routes, not request shapes, so nothing else would have.

## Discovered spaces fail closed

`FILEYARD_ATTACH` serves existing host folders as spaces (`space.Discover`).
The model in one sentence: **a space is a folder**. FileYard either created it
under `<data>/spaces/<slug>` or discovered it from configuration, and both kinds
share one code path (same local backend, `.yf` in the space root, role
resolution). A discovered space is an ordinary local space with a different
lifecycle, and five rules there look like fussy detail and are not:

- **Hidden until the first discovery pass.** Read-only state is computed from
  the host at each pass and kept in memory, never stored. Before a pass has
  run, `Get`/`ListAll`/`Backend` treat a discovered space as absent, so a
  read-only backup target is never served writable for the first few seconds
  after a restart. `main` runs `Discover` before the first scan and before
  serving; keep it there.
- **Discovery runs before every scan.** A folder that has gone missing is
  hidden before `ScanAll` can walk it.
- **An empty folder that used to have indexed files is treated as missing**
  (`looksUnmounted`). An unmounted ZFS dataset leaves an empty mountpoint; a
  scan of it would journal every file as deleted and sync clients would carry
  that out.
- **Only discovered spaces are ever removed automatically**, after a 24h grace
  period and never when every folder under an entry vanished at once (the
  entry's mount is the likelier explanation). Created spaces never go through
  this: a wrongly mounted `/data` would otherwise delete every space's
  members and shares.
- **Read-only is a refusal in `space.Require` for `RoleEditor`, not a cap on
  the role.** A manager of a read-only space still manages members and links.
  Drop links write without `Require`, so `handlePublicUpload` checks
  `ReadOnly` itself; the read-only `storage.Local` refuses writes as the last
  layer. A read-only space writes nothing into its tree -- its thumbnails go
  to `<data>/cache/<space-id>` via `storage.ExternalScratch`.

Discovery never grants access. New folders wait in `pending_spaces` until an
admin assigns an owner; only an install with exactly one active user assigns
automatically. Admins are not implicit members of other people's spaces
(`space.Resolve`), and discovery keeps that rule. Pending folders live in their
own table so `spaces.owner_id` stays `NOT NULL` and no role-resolution path ever
meets an ownerless space. Deleting an owner cascades the space row away; the
next discovery finds the folder and it returns as pending.

Design choices behind the rest of the feature:

- **The environment variable is the allowlist.** Discovery never looks outside
  the listed paths, and there is deliberately no admin form that takes a host
  path: it would let anyone with admin access read any file the container sees.
  Options (`readonly`, `thumbs`) are added one at a time when a deployment needs
  them. `dir/*` skips hidden folders, `lost+found` and symlinks.
- **Overlapping roots are refused at startup** (`space.CheckAttach`), including
  against `<data>/spaces`. Two spaces over the same files mean two index rows,
  journals and thumbnails per file, with a share link on only one. Separate ZFS
  datasets rule a parent space out anyway: `rename(2)` across datasets fails with
  `EXDEV`, so atomic writes would be impossible.
- **Identity is the path relative to its entry.** Renaming a folder on the host
  is a disappearance plus a new discovery; accepted because device folders are
  rarely renamed. The slug is assigned once from the folder name, made unique
  with a numeric suffix, and never changes. Duplicate display names get the
  shortest parent suffix that separates them (`laptop · devices`).
- **`.yf` stays in the space root** for the same reason as created spaces:
  staging, trash and versions must share a filesystem with the files for
  `rename(2)` to be atomic. Only a read-only space is exempt (above).
- **Read-only has three sources**, all decided on the host at each pass:
  `readonly=1` on the entry, a read-only mount (`statfs`), and a folder this
  process cannot write (`access(2)`, typically created by root). The last one
  matters because opening such a backend otherwise fails at the sidecar `mkdir`
  and every listing is a 500. A read-only mount is the hard limit under all of
  these. An owner-controlled read-only toggle is deferred until someone asks.

Operator hazards, none of which FileYard warns about:

- Docker's default bind propagation is `rprivate`, so a dataset mounted on the
  host *after* the container started is invisible to it. `rslave` may fix that
  and needs the host side to be a shared mount (`findmnt -o TARGET,PROPAGATION`).
  Untested for late datasets. For `.zfs` snapshots it is verified on one host
  (2026-12): without `rslave`, listing `.zfs/snapshot` works but opening a
  snapshot fails with ELOOP; with `/media/shares:/shares:rslave` it works, and
  the container path need not match the host's.
- Apps that scan their folder recursively (photo managers with an external
  library) will ingest `.yf/thumbs/*.jpg`. Exclude `**/.yf/**` there, or use
  `thumbs=0`.
- `rsync --delete` into a writable space root deletes `.yf` on every run.
  Exclude it, or use `readonly=1`.
- An encrypted ZFS dataset that is not unlocked looks like an empty folder, which
  FileYard cannot tell from a genuinely empty one.

## ZFS snapshots are read, never kept

`internal/snapshot` serves a dataset's snapshots as file history and as a
read-only "space at that moment". Two switches turn it on: `?snapshots=1` on an
attach entry, or `FILEYARD_SNAPSHOTS=zfs` for every local space, created ones
included. Under the server-wide switch a space is only *marked* as having
snapshots when `snapshot.Find` locates a dataset with a snapshot directory
(cached a minute for created spaces, refreshed each discovery pass for
attached ones), so a non-ZFS space never offers an empty history page. A
created space can only have it when the data directory is a dataset root:
ZFS puts `.zfs` at the root alone, and the container sees nothing above
`/data`.
Nothing about a snapshot is stored: they belong to sanoid, syncoid or an admin,
are listed afresh per request, and FileYard never creates or deletes one --
deleting a snapshot version is a 409. Rules that look fussy and are not:

- **The dataset is found by device number, not by looking for `.zfs`.** The
  mountpoint is the highest ancestor sharing the space root's `st_dev`, and only
  a `statfs` reporting ZFS is believed, so a `.zfs/snapshot` folder planted on
  ext4 is never trusted.
- **Snapshot names are looked up, never joined.** A name from the client is
  accepted only if it is among the listed snapshots, and every read goes
  through `os.Root` (`storage.NewSnapshotView`), so neither a crafted name nor a
  symlink inside a snapshot leaves it.
- **Authorization is against the live space at the same path.** Grants are
  paths; a snapshot is the same tree at another time.
- **Unreadable is never empty.** ELOOP (the container cannot mount the
  snapshot) is `ErrUnreachable` and is shown as missing history with its fix;
  a history cut short by `MaxHistorySnapshots` or `HistoryTimeout` is
  `partial`. Listing `.zfs/snapshot` mounts nothing; opening inside a snapshot
  mounts it, which is the cost those caps bound.
- **Error bodies use the sentinel's text**, never `err.Error()`: the wrapped
  error names a host path.
- **`.zfs` is hidden at any depth**, unlike `.yf` which only lives at the root:
  a dataset nested inside a space has its own, and with `snapdir=visible` a scan
  would index every file once per snapshot. The watcher and self-check skip it
  too.

Built-in versioning stays on beside snapshots, deliberately overriding the
earlier design note: snapshots are typically daily or weekly, and built-in
versions are what catch overwrites through FileYard in between.

## Backups are restic's, and FileYard decides what and when

`internal/backup` runs the external `restic` binary (bundled in the image,
pinned by checksum; `FILEYARD_RESTIC` elsewhere). This replaced an earlier
position that FileYard does no backup at all. What survives of it: **FileYard
never has a backup format.** A hand-written one fails at restore time, when it
is too late; restic's can be read with nothing of this server left. Do not
import restic as a library either (its packages are internal) or write to a
repository by any other route.

A profile is one repository with one key. Rules that look fussy and are not:

- **Partial is never success.** restic exits 3 when a file was unreadable and
  still writes a snapshot without it. Such a snapshot is tagged `partial`, which
  puts it in a retention group of its own (`--group-by tags`): counted among
  the complete ones it would push out the last good copy of the file it lacks.
- **Purging waits when something looks wrong**: the space's last run was not
  complete, or it lost more than half its files (`hold`, cleared only by an
  admin). Purging is what turns an accident at the source into a loss.
- **Only spaces still in the profile are purged.** Snapshots of a deleted
  space may be the last copy.
- **An empty folder with indexed files is skipped**, the same reasoning as
  `looksUnmounted`. An empty space with an empty index is fine and makes no
  snapshot, because restic refuses an empty one.
- **After each snapshot its listing is compared with the index** (`missing`).
  A file counts only if it is on disk now and older than the run, since the
  index may lag.
- **Secrets go to the child by environment, never argv**, and the child gets
  an allowlisted environment, not the server's.
- **Restic retries an unreachable server for many minutes** without failing.
  Right for a nightly run; interactive calls give up after a few retries and
  show the reason (`repo.interactive`).
- **Upload speed is asked of the kernel** (`sent_linux.go`: bytes acknowledged
  on restic's own connections), because restic's progress counts bytes read.
  It only observes: no proxy sits in the data path, and a failure to measure
  shows no speed and changes nothing else.
- **The database is staged through its own connection** (`maint.StageServer`):
  VACUUM INTO on the server's single write handle would block every write.
- **No local-path destination in the UI**, for the same reason there is no
  attach form.
- **Only a scheduled run alerts.** One started by hand is being watched, and its
  alert would use up the weekly one. `email_alerts` switches off the email, never
  the in-app notice.
- **Nothing runs until the admin typed back part of the key.**

Restoring (`restore.go`) has rules of its own:

- **Browsing and restoring into a space belong to its managers.** An admin who
  is not a member cannot list a snapshot's files. What an admin can do is
  restore a whole snapshot as a new space with a chosen owner, audited, like
  assigning a discovered folder.
- **A snapshot ID from a client is looked up, never passed on**, and must carry
  the `space:` tag of the space in the request.
- **A restore only ever adds a new folder.** It is staged in `.yf/tmp` and
  renamed, so an interrupted one leaves nothing visible.
- **It runs beside a backup**, not behind it: a first upload can take days.
  Purging is skipped meanwhile, since it needs the repository to itself.
- Managers are not shown restic's errors, which name the destination.

The tests need real binaries (`FILEYARD_TEST_RESTIC`,
`FILEYARD_TEST_REST_SERVER`, plus the S3 variables) and skip without them; the
CI S3 job supplies all three. Bumping restic means changing the version and
both checksums in the Dockerfile and both workflows, and running them.

## A received backup is never trusted to its sender alone

`internal/receiver` serves restic's REST protocol at `/restic/<slot>/`, so a
friend's FileYard, or plain restic, can store a repository here. On disk it is
`<data>/received/<id>/repo`, a stock layout. Not a space: nothing scans,
searches or lists it.

- **A delete is a hold.** The sender purges with the same credentials an
  intruder on its server would wipe the backup with, and this side has no key to
  tell the two apart. Deleted files move to `held/` for `hold_days`, named with
  their deletion time so no database row can go missing separately.
  `Undelete` puts them back; restic accepts the result because files are named
  by their contents. Locks are the exception and go at once.
- **Nothing is replaced.** The same file again is a success (a lost answer),
  a second `config` is refused. Uploads are hashed against their name.
- **Held bytes count towards the limit**, because they occupy the disk the
  limit protects. Only `data` is refused when full: restic needs to write locks
  and indexes to purge.
- **Full answers 403, not 413.** restic retries a 413 for many minutes; 401 and
  403 it treats as final.
- **"Receiving" and "quiet" are inferred from bytes, not from locks**: a check
  takes a lock too, and a crashed restic leaves one behind. Silence counts from
  the newest file of any kind, since a first upload runs for days before its
  snapshot exists. That date is read from the files, so a restart keeps it.
- **Slot credentials are their own kind.** They are not app tokens, and
  `/restic/` accepts neither a session nor a `fyd_` token.
- A slot's data is deleted only by an admin deleting the slot. Never sweep
  directories without a row: a lost database would erase other people's backups.

Planned next: user-owned destinations and backing up S3 spaces.

## Product and UI principles

The interface should make four things obvious: **where am I** (always a space,
folder or clearly named global view), **where will this go** (upload, move,
restore, backup and share name their destination before committing), **what is
happening to my bytes** (transfers, conflicts, offline state and destructive
actions are explicit and recoverable), and **who can see or change this** (roles
and public-link capabilities in plain language). The ordinary folder tree stays
the central model and the UI must not obscure the real path on disk.

- **Honest state.** Never imply work is complete because a request started.
  Distinguish queued, uploading, processing, failed, paused and waiting for
  network, and do not merge "uploaded" and "already on server" into one number.
  State real limitations where they apply (out-of-band writes are not versioned,
  a file moved outside the app breaks its links, AVIF has no grid tile, a storage
  backend may not support versions). Success needs a completed operation, not an
  absence of errors.
- **Recoverable by default.** Trash is a move; confirm permanent deletion every
  time and name what is lost. Restore never overwrites the current file without
  an explicit conflict choice. Conflicts offer "keep both" (server-side fork),
  never silent last-writer-wins. A capability the storage lacks gets one
  explanation in space settings, not a disabled button on every file.
- **Plain role language with consequences**: Viewer can view and download; Editor
  can add, change, move and delete; Manager can also manage members; Owner
  cannot be removed. Hidden or disabled controls are guidance, never
  enforcement: authorization is rechecked on the server.
- **Vocabulary**: Space (not library, drive or bucket), Personal space, Shared
  with me, Share link, File request (an upload-only link), Move to trash versus
  Delete permanently, Photo backup (one-way) versus Two-way photo sync, Details
  (the metadata panel). Do not call one-way backup "sync".
- **Familiar before novel, and progressive disclosure.** Conventional file-manager
  behavior (click opens, checkboxes select, `...` is more actions, breadcrumbs,
  list and grid). Technical detail (backends, hashes, scanner state) stays out of
  the primary surface. Do not add Recent or Starred views until reliable data
  backs them, and no feed that guesses what matters.
- **Speed is part of the design.** Keep the shell stable while content loads, show
  progress inline, and never cover a screen with a spinner for one refreshing
  section.
- Never expose `.yf`, storage credentials, internal roots or stack traces to
  ordinary users. A dangerous action uses the danger color only at the final
  decision.
- Every data-bearing surface defines loading, empty, partial, offline, error and
  success states, and must work at 320 CSS px, 200% zoom, with keyboard only,
  under reduced motion and RTL.

## Notes: an Obsidian-style editor, and why not a Notion-style one

`.md` files open in `web/src/notes/NoteEditor.tsx`: CodeMirror 6 with a
live-preview layer (`livePreview.ts`) that hides Markdown syntax except where
the cursor is. `.txt` files open in the same editor without the Markdown
layer (no preview, links, images or PDF), and "New file" creates either
kind, create-only. **The document is the file.** Decorations change only the view;
nothing parses the note into a model and serializes it back, so saving writes
exactly what was typed and opening a note never rewrites it. A
ProseMirror-based editor (Tiptap, Milkdown, BlockNote) would normalize list
markers, emphasis and tables on every save -- a new etag, a version and a
journal entry per file merely opened, and a conflict wherever it was also
edited out of band. Do not swap the editor for one of those.

- **Links are written in standard Markdown and read in both forms.** Typing
  `[[` searches the space and inserts `[Title](relative/path.md)`, which every
  Markdown tool reads; existing `[[wikilinks]]` and `![[embeds]]` still render
  and resolve (same folder first, then shortest path -- Obsidian's rule).
- **Rendering builds DOM nodes, never `innerHTML`** (`render.ts`). Raw HTML in a
  note shows as text, a deliberate difference from Obsidian: a note may come
  from someone else's space or arrive over sync. Only `http(s):` and `mailto:`
  links are followed.
- **Saving is `If-Match`, after 15 s idle, on Ctrl+S and on close.** Each save
  is a version and history keeps a fixed number per file, so following every
  keystroke would push out the versions worth keeping. A 412 offers "keep
  both" (`onConflict=fork`), never an overwrite.
- **Inserted images never replace a file.** Uploads pick a free name and use
  `If-None-Match: *`, which the PUT handler maps to `files.WriteNew`.
- **The editor is a lazily loaded chunk** (~380 KB, ~125 KB gzipped). It builds
  its language from `markdownLanguage`'s parser rather than calling
  `markdown()`, which pulls in the HTML, CSS and JavaScript languages and made
  the chunk half again as large.
- **PDF export is the browser's print pipeline** ("Save as PDF"), and on
  Android the print framework's. No PDF library.

Android hosts the same editor (`web/src/notes/android.tsx`) in a WebView in
`notes/NoteActivity.kt`, served from the APK's assets at
`https://appassets.androidplatform.net`. **The app token never reaches page
script**: GETs are intercepted and sent from Kotlin, writes cross a
`@JavascriptInterface` bridge, and `NoteBridgePolicy` -- files in the note's own
space, name search, uploads -- is the page's entire authority. Keep it that
narrow. The assets are built by the `buildNoteEditor` Gradle task into
`app/build/generated/`, never committed, so building the APK needs Node.

## Known gaps

These are real and currently unfinished. Do not describe them as working.

- **Anyone who can manage a space can create an account by sharing to a new
  address.** The invite carries the share (`invite_shares`) and is applied by
  `applyPendingShares` on signup. There is no setting to restrict this to
  admins.
- **Out-of-band writes are not versioned**: a file replaced by rsync or SMB has
  no history, because the old bytes are gone before the scanner sees the change.
  Say so in the UI; do not imply otherwise.
- **AVIF**: no thumbnails. The WASM libheif build decodes HEVC, not AV1.
  Browsers render AVIF natively, so it previews but has no grid tile.
- **HEIC thumbnails are slow**: about 1.2s for a 9 MP photo, against 0.2s for
  the equivalent JPEG. Cached forever after, but the first view of a phone's
  photo folder is visibly gradual.
- **Canon CR3, Fuji RAF, Olympus ORF and Panasonic RW2 are written from their
  container formats and have never been tested against a real file.** DNG, NEF,
  CR2 and ARW have. Point `FILEYARD_TEST_SAMPLES` at real files to check.
- **Video transcoding**: none. Direct play only.
- **Notes editor limits.** Tables stay as source while editing (they render in
  Read mode and the PDF). Note embeds (`![[Other note]]`) are links, not
  transclusions; block references (`^id`) and backlinks do not exist. A
  wikilink resolves through the name index, so a file that arrived since the
  last scan does not resolve yet, and a missing wikilink looks like an ordinary
  link while editing until it is clicked. Public share links show a note as
  plain text. The read-only (viewer role) editor, and on Android the image
  picker, paste and the conflict banner, have not been exercised.
- **The virtual drive**: implemented for Windows (`clients/vfs/cfapi`), wired
  into `cmd/fileyard-sync`'s `startRunner` behind a GOOS split
  (`virtual_windows.go` / `virtual_other.go`), but **not proven on real
  hardware** beyond the sync-root registration and `CfCreatePlaceholders`
  round trip -- see `clients/vfs/cfapi/doc.go` for exactly what has and has
  not run. Local-edit detection (`LocalChanges`, three
  `NOTIFY_*_COMPLETION` callbacks, plus a `ReadDirectoryChangesW` watcher
  in `watch_windows.go`, because those callbacks describe placeholders only
  and never report a file the user creates; both feed a settler that waits
  for a file to stop changing and for no writer to hold it open), the
  Explorer registration through `StorageProviderSyncRootManager` (run via
  Windows PowerShell in `shellreg_windows.go`, so Explorer shows cloud states
  instead of a red X), conversion of locally created files and folders into
  in-sync placeholders (`adoptLocal`), the
  periodic reconcile fallback
  (`Volume.Reconcile`), stale-content dehydration on etag change (which
  lifts and restores a pin, since Windows refuses to dehydrate a pinned
  file), and per-mount `FreeUpSpace` are all written but unverified. Nothing
  hydrates a pinned file proactively: "always keep on this device" is
  recorded, but the bytes arrive on first open. Per-folder pinning
  has no UI -- `SetPin` works per-path but nothing walks a mount's tree to
  expose it; real Explorer shell integration (the way OneDrive/Nextcloud do
  it) is unbuilt. `fileprovider` (macOS) and `fusefs` (Linux) are still
  design notes, not implementations, so "online only" reports itself
  unavailable there. `ModeSync` -- a real folder of real files -- works on
  all three platforms.
- **The Nautilus extension** (`clients/shell/nautilus`) has never run inside
  Nautilus. Its socket client is tested against the real `shellsock` server;
  the GObject provider class, emblem display and menus are not. Folder
  emblems do not roll up their children. No Dolphin, Caja or Finder
  extension exists.
- **Deleting an account deletes its spaces' rows** (`spaces.owner_id`
  cascades). The files stay on disk. `handleAdminDeleteUser` refuses while
  other people use one of them unless the request names it, and the dialog
  offers a new owner. A personal space cannot be handed over.
- **Local renames are a delete and a create**: the client's scanner will not
  guess at a move, so renaming a large folder locally re-uploads it. The
  server's own scanner has the same restraint for the same reason.
- **WebDAV folder grants**: WebDAV exposes spaces you are a member of. A grant
  covers a subtree of someone else's space and has no mount point; grantees use
  the web UI.
- **S3 spaces over WebDAV**: not available, by declaration rather than by
  accident. WebDAV hands clients a handle they seek and rewrite in arbitrary
  order, which an object store cannot serve without buffering whole objects.
- **Moving a space between backends**: there is no convert-in-place. A space is
  created local or S3 and stays that way.
- **The Android app** is in daily use, but not on phones from several vendors, and
  background execution varies enormously between them. Its browsing is
  read-only apart from downloading, and each sign-in mints a token that is never
  cleaned up. See `clients/android/README.md` for the full list.
- **iOS**: nothing. Background upload there is its own project.
- **Discovered spaces** have run against ordinary folders only. Read-only mount
  detection and ZFS datasets mounted after the container starts (`rslave`) are
  untested. An unreadable attach entry shows in the
  admin panel but is not reported by `internal/selfcheck`.
- **ZFS snapshot history** is tested against a faked `.zfs` tree, not yet
  against a real dataset through the HTTP API (only the container automount
  was checked by hand; created spaces under `FILEYARD_SNAPSHOTS=zfs` not at
  all on real ZFS). Not covered: datasets nested inside a
  space (their `.zfs` is hidden but not read), restoring from the Snapshots
  page (it downloads; restore is per file from its history), and anything but
  Linux. On Android, snapshot browsing and downloads compile and their
  404 path passed `ProtocolTest` against a local server; the download test
  skips without a real dataset, and none of it has run on a device.
- **Restic repository detection: not built.** Intended: a folder with `config`
  plus `keys/`, `data/`, `index/` and `snapshots/` is recorded, not descended
  into, and shown with snapshot count, newest mtime and size, without ever
  taking the repository password.
- **Two-way photo sync on Android: not built.** Camera-roll transfer is one-way
  and additive (deleting either copy never deletes the other). A two-way mode
  could exist only with a per-device record of items previously matched to a
  remote file, a baseline that never propagates deletion, refusal when the
  source is unavailable or partially listed, journal-ordered tombstones, server
  deletion to trash, and a pause on bulk deletion. A permission loss or a
  reinstall must never read as "delete everything".
- **Backups:** rebuilding a whole server is a documented restic procedure, not a
  button. Spaces on S3 storage are not backed up (restic needs a real folder), nor
  are trash and versions. S3 destinations were tested against SeaweedFS only,
  not Backblaze or AWS; nothing was tested on a large library, over a slow or
  dropping link, or on arm64. After a container is recreated mid-backup,
  restic's lock can block runs for up to 30 minutes.
- **No SFTP, S3-compatible API, LDAP or `.deb` package.** SFTP was dropped
  because WebDAV and the sync clients cover interoperability with less protocol
  surface; an S3 API would fight the folder model.
- **A public link either lists or accepts uploads, never both.** A combined mode
  is the one that most easily leaks a folder to the internet and wants a
  deliberate design.
- **A WebDAV `PUT` is a single request**, so a large file fails behind a proxy
  with a request-size cap (Cloudflare's is 100 MB). The browser client chunks at
  8 MB and is unaffected.
- **Manual accessibility and device checks are outstanding**: screen-reader
  passes on web and TalkBack, and the Pixel plus non-AOSP physical-provider
  matrix for Android folder sync, are release gates recorded in the client
  READMEs rather than done.

## Out of scope

Do not add without discussion: video transcoding, collaborative editing, comments,
activity feeds, tags, chat, a plugin system, or anything requiring Redis or a separate
worker process. The product is a fast file server. Nextcloud drift is the failure mode.
