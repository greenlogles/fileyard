# YourFiles — Scope & Feature Plan

A fast, single-binary, self-hosted file server for homelabs. Web UI first.
Not a groupware suite. Not a platform. A file server that is pleasant to use.

**Positioning:** what Seafile does well, without the licensing ceiling; what Nextcloud
promised, without PHP, 40 services, and a 4-second page load.

---

## 1. Locked decisions

| Decision | Choice | Consequence |
|---|---|---|
| On-disk layout | Plain mirrored files | Disk is browsable/rsync-able; DB is a rebuildable index |
| Language | Go 1.26.11+ | Single static binary, UI embedded via `embed.FS`; patched `os.Root` confinement |
| Database | SQLite default, Postgres optional | Homelab installs need zero external services |
| Frontend | React + TypeScript + Vite | Built at compile time, embedded in the binary |
| Current client story | Web, WebDAV, desktop sync, Android | iOS and non-Windows virtual drives remain future work |
| Core data controls | Trash, search, versioning, quotas | Out-of-band replacements cannot preserve old bytes |

Deploy target: `docker run -v /data:/data -p 8080:8080 yourfiles` or a bare binary
with `--data /data`. No reverse-proxy requirement, no Redis, no separate worker.

---

## 2. Core model

### Spaces

The one concept that isn't a folder. A **space** is a storage root with an owner
and a membership list.

- Every user gets a personal space on creation.
- Shared folders are just spaces with more than one member.
- Inside a space, the folder tree is the user's own tree, mirrored verbatim on disk.

```
/data/
  spaces/
    alice-a7f3/            # personal space, slug + short id
      Photos/2026/img.jpg
      Docs/taxes.pdf
      .yf/                 # sidecar, hidden from all listings
        trash/<uuid>/taxes.pdf
        thumbs/<hash>-320.jpg
        tmp/<upload-id>.part
    family-photos-b21c/    # shared space
  yourfiles.db
```

Why spaces rather than mounting shared folders into each user's tree: a mirrored
disk layout can't have one directory live in two trees without symlinks or copies.
Spaces keep the disk honest — every byte has exactly one path.

The `.yf/` sidecar is the price of the mirrored layout. It is the only non-user
data on disk, it is per-space, and deleting it loses only trash and thumbnails.

### Identity and permissions

- Users: email + password (argon2id), `admin` boolean. No org/group system in v1.
- Space membership roles: **viewer** (read, download), **editor** (write, delete),
  **manager** (write + manage members). Owner is a manager who can't be removed.
- Sub-folder grants: share any folder inside your space with another user at a role.
  Stored as a DB grant, never a symlink.
- No per-file ACLs, no inheritance overrides, no deny rules. Deliberately.

### Disk is the source of truth

The DB indexes the filesystem; it does not own it. This is what makes the mirrored
layout worth its costs:

- Rebuild the index from a bare `/data` at any time.
- Users can drop files in over rsync/SMB/`mv` and they appear.
- Backups are `restic`/`rsync` on a plain tree. Restore doesn't need the app.

**The tax, stated plainly:** the app must reconcile with out-of-band changes.
- Full scan at startup (and a "Rescan" button per space).
- `fsnotify` watcher for live pickup, with the known caveats — inotify watch limits
  on large trees, no recursion on Linux, unreliable over NFS/CIFS. The watcher is an
  optimization; the scan is the guarantee.
- Files are identified by `(space_id, path)`. Moving a file outside the app breaks
  any share link pointing at it. Accepted, documented, surfaced as a broken-link
  state in the UI rather than a 500.

### Filesystem hazards to handle from day one

These are cheap now and miserable to retrofit:

- Reject `..`, NUL, and control characters in any client-supplied path segment.
- Normalize Unicode to NFC on write — macOS clients send NFD, so `café` from Finder
  and `café` from Chrome are different byte strings otherwise.
- Case-insensitive collisions: Linux allows `Photo.jpg` and `photo.jpg` side by side;
  Windows and macOS clients cannot see both. Warn on create.
- Reserved Windows names (`CON`, `NUL`, `LPT1`, trailing dots/spaces) — allow on disk,
  flag in the UI as unsyncable.
- All writes go to `.yf/tmp/` and land via `rename(2)` — atomic, same filesystem.
- Per-path mutex for concurrent writes to one file; last-writer-wins with an mtime
  precondition (`If-Unmodified-Since` equivalent) so the UI can say "changed under you".

---

## 3. v1 feature scope

### Files
- Browse, rename, move, copy, delete, create folder
- Multi-select, drag-and-drop move, keyboard navigation
- **Folder upload** — `webkitdirectory` + File System Access API where available
- **Chunked resumable upload** — tus-style; 20 GB files and flaky Wi-Fi must work
- **Bulk download as ZIP**, streamed on the fly (ZIP64, `store` for media, `deflate`
  for text). No `Content-Length` on a streamed zip, so the browser shows no progress
  bar — a known, accepted UX cost.
- **Trash** — soft delete to `.yf/trash/`, restore to original path, auto-purge after
  N days (configurable, default 30)
- **Search** — filename and path, scoped to spaces you can see. SQLite FTS5 on a
  `files` table; Postgres path uses `pg_trgm`. Not full-text-inside-documents.

### Sharing
- Share a space or a folder with another user at viewer/editor/manager
- "Shared with me" view
- **Public links** — unguessable token (`crypto/rand`, 128-bit, base64url), optional
  password, optional expiry, optional max-download count, revocable
- **File drop** — a public link that accepts uploads but grants no listing

### Preview
- **Images** — on-demand thumbnails cached in `.yf/thumbs/`, full-size lightbox.
  See §3a for measurements. HEIC now decodes through sandboxed WebAssembly, and
  camera RAW thumbnails extract the embedded JPEG preview; neither adds a native
  C dependency to the static binary. AVIF thumbnails remain unsupported.
- **Video** — HTML5 `<video>` with byte-range serving. Direct play only: H.264/AAC in
  MP4, VP9/Opus in WebM. **No transcoding.** Your MKV with DTS audio will not play,
  and that is the correct v1 answer — server-side transcoding is a project of its own.
- **PDF** — pdf.js, bundled, no CDN
- **Text/code** — read-only viewer with syntax highlighting

### 3a. Thumbnail pipeline — measured, not estimated

Benchmarked on this machine (Go 1.25.13, linux/amd64, 16 threads) against a synthetic
4000×3000 (12 MP) image — a typical phone photo. Method and caveats at the end.

**Dependencies.** Stdlib gives `image/jpeg`, `image/png`, `image/gif`. It does **not**
give a scaler — `image/draw` has no `Scale`, `draw.Draw` copies pixels without
resizing. You need `golang.org/x/image/draw` for `NearestNeighbor` / `ApproxBiLinear`
/ `CatmullRom`. That module (v0.45.0) requires Go ≥ 1.25, which is why the stack row
above moved off 1.24. It also brings BMP, TIFF, and WebP decode along for free.

**Binary weight** (`-ldflags="-s -w"`, static):

| Build | Size | Delta |
|---|---|---|
| `net/http` only, no image code | 5,570,852 B (5.31 MB) | baseline |
| `+ jpeg, png, gif, image/draw` (stdlib only) | 5,800,228 B (5.53 MB) | **+224 KB** |
| `+ x/image` scalers, webp, tiff, bmp decode | 6,230,308 B (5.94 MB) | **+644 KB** |

So: JPEG and PNG thumbnailing costs **224 KB** of binary. The full useful set —
quality scalers plus four more decodable formats — costs **644 KB**. On a ~6 MB
binary that is noise. There is no reason to leave it out of v1.

**CPU and memory**, one 12 MP image to a 320 px thumbnail:

| Stage | JPEG source | PNG source |
|---|---|---|
| Decode | ~195 ms | ~200 ms |
| Scale (ApproxBiLinear, 1 step) | ~2 ms | ~1 ms |
| Scale (CatmullRom, 1 step) | ~233 ms | ~147 ms |
| Scale (two-step, see below) | ~11.5 ms | — |
| JPEG encode of thumbnail | ~2 ms | ~2 ms |
| Allocations, decode+scale | 18–47 MB | 48–78 MB |

**The finding that matters: decode dominates, scaling is nearly free.** ~195 ms of a
~200 ms job is decoding the source. So don't optimize the scaler — just pick a good one.

**Do a two-step downscale.** One-step CatmullRom at a 12.5× reduction costs 235 ms;
ApproxBiLinear down to 2× target followed by CatmullRom for the last step costs
11.5 ms — **20× faster**, while output size (27.3 KB vs 24.4 KB for pure CatmullRom,
39.2 KB for pure ApproxBiLinear) suggests it retains the smoothing that single-step
bilinear loses at high reduction ratios. Against a 195 ms decode, 11.5 ms is free.
Take the quality.

**Cache thumbnails as JPEG, not WebP.** The doc previously said `.webp`; that was
wrong. `golang.org/x/image/webp` is **decode-only** — it has no `Encode` function
(verified: no `func Encode` anywhere in the package). Pure-Go WebP *encoding* would
mean a cgo libwebp binding, which breaks the static binary. Stdlib `image/jpeg`
encodes fine and every browser renders it. Quality 82, ~25–40 KB per thumbnail.

**Operational consequences for the design:**
- Generate thumbnails **asynchronously**, on upload and during scan — never inline in
  a directory-listing request. A 200-photo folder is ~40 s of CPU.
- **Bound the worker pool.** Peak allocation is 48–78 MB per PNG decode; eight
  concurrent workers on a homelab box is ~500 MB. Default to `min(GOMAXPROCS, 4)`,
  make it configurable.
- Cache key on content hash + size, in `.yf/thumbs/`. Never regenerate.
- Reject absurd dimensions before decoding (a 30000×30000 PNG is a ~3.6 GB
  allocation and a trivial memory-exhaustion DoS from any user who can upload).
  `image.DecodeConfig` reads dimensions from the header without decoding pixels —
  use it as a gate.
- Serve the thumbnail with a long `Cache-Control` and an etag; the second load of a
  folder should hit zero server CPU.

*Caveats: the test image is synthetic random noise, which is the worst case for both
compression and aliasing — real photos will decode to smaller thumbnails and may
alias less. I compared timings and output byte sizes; I did not do a perceptual
quality comparison. Numbers are single-machine, not averaged across hardware.*

### Auth & admin
- Email + password login, argon2id, per-IP and per-account login rate limiting
- Sessions as httpOnly + Secure + SameSite cookies with CSRF tokens.
  Not JWTs in localStorage.
- **Admin invites** — generate a single-use invite link with a copy button.
  SMTP is optional config; if unset, the admin copies the link by hand. This is the
  right default for homelabs where outbound mail is usually broken anyway.
- Admin: user list, disable/delete user, space list, storage usage report, rescan

---

## 4. Original v1 deferrals

This table records the original scope boundary. Several entries have since shipped;
the status column is authoritative for the current build.

| Item | Current status |
|---|---|
| File versioning | Built for local spaces; out-of-band replacements and S3 spaces do not preserve history |
| Per-user quotas | Built, including versions, trash, and in-progress uploads |
| S3 backend | Built as a per-space choice (see §6) |
| Native desktop clients | Two-way sync is built; the Windows virtual drive remains hardware-unverified |
| Mobile apps | Android browsing, backup, and two-way folder sync are built; iOS remains future work |
| Video transcoding | ffmpeg dependency, job queue, storage for renditions |
| HEIC/RAW thumbnails | Built without native C: HEIC uses sandboxed WASM and RAW extracts embedded previews |
| Full-text document search | Needs extractors per format + an index |
| Collaborative editing / OnlyOffice | Different product |
| Comments, activity feeds, tags, favorites | Nextcloud-ward drift |
| SSO / OIDC / LDAP | OIDC is built; LDAP is not |
| 2FA | TOTP, email codes, and recovery codes are built |

---

## 5. Client strategy — the "reuse existing apps" question

You asked whether mimicking a protocol gets you clients for free. Partly. Ranked by
value per unit of work:

**1. WebDAV — do this first after web (v1.1).**
Broadest client support of anything: macOS Finder, Windows "Map network drive",
iOS Files app, rclone, Cyberduck, many Android file managers. Go has usable
server-side building blocks (`golang.org/x/net/webdav`) though the locking and
property storage generally need custom implementations for a real backend.

Caveats you should know before promising "map as a drive on Windows":
the built-in Windows WebDAV redirector is slow and ships with a default file-size
limit around 50 MB that requires a registry edit to raise. It is a checkbox feature,
not a good one. `rclone mount` is the experience you'd actually recommend to users.

**2. SFTP — surprisingly cheap, worth considering (v1.1).**
`golang.org/x/crypto/ssh` + `github.com/pkg/sftp` gets a server in a few hundred
lines. Mounts on Linux/macOS trivially, WinSCP on Windows, and it is fast and
well-understood. Complements WebDAV rather than replacing it.

**3. S3-compatible API — later, if at all.**
Unlocks rclone/Cyberduck/tooling, but SigV4 auth is real work and S3 semantics
(no directories, no atomic rename) fight the folder model. Low priority given
WebDAV already gets you rclone.

**4. Mimicking the Nextcloud client API — I'd advise against it.**
It would in principle let existing Nextcloud desktop/mobile clients connect, but the
surface is large, undocumented as a contract, and free to change under you. I have not
audited what those clients actually require, and I'd want to before anyone plans
around it. Treat as unverified.

### Immich-style background photo backup

This is the feature you singled out, and no generic protocol gives it to you —
background upload on Android/iOS is app-level behavior, not a protocol.

- **Original v1 answer:** none. This is retained as planning history; the Android
  app now provides background photo backup and full folder sync.
- **Cheap interim:** point an existing scheduled-sync Android app at your WebDAV
  endpoint. FolderSync is the usual recommendation for this. I have not verified its
  current background behavior under modern Android background-execution limits —
  worth testing before you put it in your README.
- **Real answer:** a small native app whose only jobs are background camera-roll
  upload and remote browsing. Immich's scope is a photo manager; yours would be a
  thin uploader against your existing chunked-upload API. That is a separate project
  with its own scope doc, and it should not gate v1.

#### Mobile media transfer modes

The native mobile client has since grown beyond the original thin-uploader plan, but
automatic camera-roll transfer still has two deliberately different contracts:

1. **Photo backup (default, implemented direction).** This is one-way and additive.
   New photos and videos are uploaded into a configured `space / folder`. Deleting a
   local item from the phone never deletes the server copy, and deleting the server
   copy does not delete the phone original. This is the safe default and is called
   *backup*, never sync.
2. **Two-way photo sync (advanced, planned; not implemented).** This is an explicit
   opt-in for users who want a configured device collection and remote folder to
   converge. Creates, supported changes, and deletions flow in both directions.
   A deletion becomes a server trash operation, then propagates to every enrolled
   device syncing that same space/folder. The settings warning must say: **“Deleted
   photos and videos will be deleted on the server and on every device syncing this
   folder.”** Enabling it requires a separate confirmation after choosing the exact
   source collection and remote destination.

Two-way sync cannot be implemented as “anything absent locally is deleted remotely.”
Android/iOS permissions can disappear, removable storage can be unmounted, a media
query can fail or return an incomplete result, and reinstalling the app loses local
history. Treating any of those as deletion would turn a permission problem into mass
data loss. The feature therefore requires all of these guards:

- a durable per-device record that an item was previously observed and matched to a
  specific remote file ID/path; only a real deletion event or confirmed absence from
  a complete, healthy scan may create a tombstone;
- a first-run/enrolment baseline that never propagates deletion, including after app
  reinstall, database loss, permission restoration, destination change, or relink;
- `ErrRootMissing`-style refusal when the source collection is unavailable, empty in
  an unexplained way, permission-limited, or only partially enumerated;
- server journal/tombstone processing so an offline device learns about deletions in
  order rather than inferring them from a listing;
- conditional operations and the existing conflict policy; a changed item is never
  silently destroyed to satisfy a deletion;
- server deletion goes to trash, preserving the normal retention and restore path;
- restoration is itself a new journaled change that can re-create the item on synced
  devices rather than fighting an old tombstone;
- a visible scope and health state per enrolled device, plus a way to pause/unlink a
  device without deleting either side;
- an editor-or-higher role for the destination and a pause if that permission is lost;
- a large/bursty deletion safeguard that pauses propagation and asks for confirmation
  rather than immediately deleting an unexpected share of the collection.

This mode applies only to the explicitly configured media collection and remote
folder. It does not make the entire phone, space, or ordinary mobile file browser a
two-way filesystem mirror. Multiple devices may enroll in one destination only with
the stated all-devices deletion semantics; the UI must list those devices before the
user enables the mode.

**What v1 must do to not foreclose any of this:** ship a clean, documented HTTP API
with a change journal (`/changes?since=<seq>`), a stable etag per file, and
token-based auth for non-browser clients. Every client above becomes additive.

#### Ordinary Android folder sync (implemented)

This is separate from camera-roll backup and the still-planned destructive
two-way *photo collection* mode above. The Android client can map any
user-selected SAF document tree -- including an Obsidian vault with attachments
and `.obsidian` metadata -- to a space root or subfolder.

The first pass takes a server cursor and performs a full reconciliation. Later
passes page the change journal and apply it before scanning and pushing local
edits. The cursor is stored per mount only after a whole page and its tracking or
conflict state are durable; a pruned cursor triggers a new full reconciliation.
Stable file IDs let a remote rename become a local move rather than a download.
The local side is still scanned in full because SAF exposes no portable change
journal. The implementation and protocol tests cover journal parsing,
pagination, interruption, stale cursors, path filtering, and rename identity;
physical/vendor document-provider verification remains open.

Folder sync is scheduled through WorkManager and promoted to a foreground
`dataSync` service for long runs. The notification exposes cancellation, the
runner checks it between paths and journal changes, and failures are isolated per
mount. Revoked local/server permissions and low-storage/provider failures are
recorded as recoverable mount states rather than allowing one bad mount to stop
the rest. Emulator and automated behavior is verified; the Pixel plus non-AOSP
physical-provider matrix remains an explicit release gate in the Android README.

The private sync database also owns the user-visible mount state: last success,
running/failed state, current path, checked count, and last error. A retry can
target one mount. Conflict review reads at most 256 KiB from each Markdown copy
for comparison; binary conflicts show validators and resolution choices without
claiming to provide a meaningful diff. Notification intents identify the exact
durable conflict row, so review survives process death.

---

## 6. Storage backend interface

The backend seam now supports local mirrored trees and per-space S3 storage:

```go
type Backend interface {
    Stat(ctx, path) (FileInfo, error)
    List(ctx, path) ([]FileInfo, error)
    Open(ctx, path, offset, length int64) (io.ReadCloser, error)
    Create(ctx, path) (io.WriteCloser, error)   // atomic on Close
    Rename(ctx, old, new string) error
    Remove(ctx, path) error
    Mkdir(ctx, path) error
}
```

Known future cost, recorded now so it isn't a surprise: on S3, `Rename` of a folder
is a copy of every object underneath, and `Create` atomicity has to be emulated with
multipart uploads. A mirrored key layout on S3 works fine for reads and single-file
writes; folder moves on large trees will be slow. If that becomes the main use case,
the content-addressed layout is the right answer and it's a rewrite of this layer only.

### Capabilities, and why file history is not one of them on S3

Not every backend can do everything, so `Backend` declares what it supports through
`Caps` rather than letting a feature quietly do nothing:

```go
Capabilities() Caps        // CapVersioning today
Unsupported(c Caps) string // why it is missing, and what to do instead
```

Versioning is the first case, and it is a property of the storage rather than a
policy. The local backend publishes with `rename(2)`, which leaves the old inode
intact and linkable in the instant the replacement is ready — that moment is the
entire requirement, and `link(2)` makes the copy free. An object store publishes by
overwriting a key. There is no such moment, so there is nothing to hook, and
emulating one would mean reading the old object back and rewriting it: a full copy
over the network on every single overwrite.

S3 already solves this natively and better, so the backend declares no
`CapVersioning` and `Unsupported` returns `storage.ObjectStoreVersioningNote`,
which tells the admin to enable bucket versioning and add a lifecycle rule
expiring noncurrent versions. `space.VersioningSupported` resolves this once;
`Versioning()` folds it in, so the toggle in space settings renders as an
explanation instead of a control, the API refuses a `PUT` that would store a
preference nothing acts on, and the history modal explains itself rather than
showing an empty list. This is the same rule as pinned configuration in §runtime
settings: a setting that appears to save and then does nothing is worse than a
setting that is visibly unavailable.

Note that rename is *not* versioning-specific — trash, moves, uploads, thumbnails
and WebDAV all finish with it, so an S3 backend has to emulate it regardless.
Dropping history buys nothing there; it is dropped because the capture point
genuinely does not exist.

---

## 7. Milestones

**M0 — Skeleton (walking skeleton, deployable)**
Go service, embedded React shell, SQLite schema+migrations, argon2id auth, sessions,
Docker image, single-binary build. Log in, see an empty file list.

**M1 — Files**
Scanner + reconciler, browse/rename/move/delete, chunked upload, folder upload,
download, streamed ZIP, trash, search. *This is the point where it becomes useful to
you personally — dogfood here before building anything else.*

**M2 — Multiuser & sharing**
Spaces, membership roles, folder grants, "shared with me", public links with
password/expiry/limits, file drop, admin invites, admin panel.

**M3 — Preview**
Async thumbnail pipeline + cache (§3a), image lightbox, range-served video player
(direct play, no transcoding), pdf.js, text/code viewer.

**M4 — Ship**
Rate limiting, audit log, config file + env, healthcheck, backup/restore docs,
reverse-proxy examples (Caddy/Traefik/nginx), first release.

**Original post-v1 order:** WebDAV → TOTP 2FA → SFTP → versioning → quotas →
OIDC → S3 backend → mobile uploader. Everything except SFTP has since shipped.

---

## 8. Open questions

1. **Space slugs on disk** — readable (`alice-a7f3`) or opaque UUID? Readable is
   friendlier to the browsable-disk promise; renaming a space then means renaming a
   directory. Leaning readable.
2. **Does a personal space need to be a space at all**, or is `/data/users/<name>/`
   a special case? One code path is simpler; leaning "everything is a space."
3. **Trash placement** — per-space `.yf/trash` (proposed) or a single global trash?
   Per-space keeps a space self-contained and movable.
4. **Watcher on by default?** On large trees inotify limits bite. Proposal: on by
   default, auto-degrade to periodic scan with a UI warning when watch registration fails.
5. **Name.** "YourFiles" is a working title only; a real name is wanted. Criteria: one
   word, short enough to be the binary and the docker image, evocative of home storage,
   not already a well-known project. Shortlist:

   Checked against GitHub (top repos by stars), the npm registry, and Docker Hub:

   | Name | GitHub top hit | npm | Verdict |
   |---|---|---|---|
   | **FileYard** | `olajowon/fileyard-web`, 3★ | free | **Recommended.** Effectively unclaimed. `fileyard.io` available |
   | **Larder** | `theycallmemac/larder`, 20★ | taken (irrelevant to Go) | Strong second. `larder.io`, `larder.sh` available |
   | Rafter | `andrewjstone/rafter`, 270★ (dormant) | taken | Drop — reads as Raft consensus to infra people |
   | Loft | `loft-sh/devpod` 15,065★, `loft-sh/vcluster` 11,260★ | taken | **Drop.** Loft Labs is an active company in adjacent self-hosted dev-infra |
   | Attic / AtticFiles | `attic-labs/noms` 7,424★ (archived), `spring-attic/*` | attic taken | **Drop** — see below |
   | Cubby / Shelf / Kist / Garret | contested | taken | Drop |

   **Why not Attic, or AtticFiles.** In open source, "the Attic" is where dead projects
   go — the Apache Attic, `spring-attic`. Two of the three top GitHub hits for "attic"
   are an archive namespace. A new project named Attic reads as abandoned to exactly
   the audience it needs, and a `-Files` suffix does not fix it: people will shorten it
   back to "Attic". The suffix is also the same generic filler as the `YourFiles`
   placeholder, and it must lowercase to `atticfiles` for a Docker image.

   **FileYard** is the recommendation: a fileyard is the window projecting from a sloping
   roof — an attic window. It keeps the attic imagery, adds a "lets light into where
   you keep your things" reading that suits a file browser, and is unclaimed.

   *Still unverified: trademark registries, and `.app`/`.dev`/`.com` availability
   (the RDAP check was inconclusive for those TLDs). Settle this before M0 — renaming
   after a release is far more expensive.*

---

---

## 9. Build status

M0 through M3 are built and green. What follows is what actually exists, not the
plan.

**Implemented and verified against a running server:** mirrored on-disk layout,
spaces with membership and folder grants, argon2id auth with sessions, CSRF, and
login throttling, admin invite links, file CRUD, chunked resumable uploads,
folder upload and drag-and-drop, streamed ZIP, trash with restore and automatic
purge, FTS5 filename search, on-demand cached thumbnails, image/video/audio/PDF/
text viewers, public links with password, expiry, and download limits, file-drop
links, the admin panel, and the filesystem scanner for out-of-band changes.

**Test coverage:** 60+ tests across vfs, storage, db, auth, space, index, thumb,
and share. The security-critical paths carry the most: path traversal, symlink
escape, grant boundaries, invite races, share-link limits under concurrency.

**Deviations from this plan, and why:**

- **PDF viewer uses the browser's built-in renderer, not pdf.js** (§3 said
  pdf.js). Bundling a megabyte of dependency into a binary whose selling point
  is being small was the wrong trade; every target browser has a PDF viewer.
- **Thumbnails cache as JPEG, not WebP** — see §3a. `x/image/webp` is
  decode-only.
- **Go 1.26.11+** — `golang.org/x/image` requires Go 1.25, and the higher patch
  floor includes the `os.Root` security fixes that enforce filesystem confinement.
- **Postgres is supported.** Every migration is maintained for SQLite and
  Postgres, and CI's shared database suite exercises both dialects.
- **The fsnotify watcher is built for latency.** It disables itself on network
  filesystems where remote changes are not observable; periodic scans remain
  the correctness mechanism everywhere.
- **SMTP is optional and wired for notifications and 2FA codes.** Invite email
  delivery is still not implemented: admins copy the invite link themselves.

**Still open from §8:** the name (FileYard is provisional), and whether personal
spaces should stay ordinary spaces (they do today, and the single code path has
held up well).

The web file workspace now consolidates uploads in one transfer tray. File
picker, folder picker, and drag/drop tasks use the same sequential concurrency
policy and expose queued, active, complete, failed, cancelled, retry, and cancel
states while folder navigation continues. A responsive Details panel is
available from every row and centralizes supported metadata plus the existing
sharing and version-history workflows.

The responsive/accessibility pass added modal focus containment and restoration,
announced errors and transfer progress, reduced-motion behavior, logical RTL
positioning, compact transfer/Details layouts, Android live status semantics, and
large-text-safe account controls. Web and Android production compilation pass;
manual screen-reader, rotation, and physical-provider checks remain explicit
release gates rather than being inferred from compilation.

Workspace navigation is URL-backed: folders and global views survive refresh
and participate in browser Back/Forward history. User-facing storage meters show
only FileYard-managed data against quota or writable remaining capacity. Physical
host-disk totals and the breakdown for trash, versions, previews, temporary
uploads, and database/index overhead are restricted to Administration.

### Second pass: P0–P2 delivered

Everything in §10 below has since been built:

- **P0** — space members panel, named grantees, settings page. Also fixed a real
  authorization hole found while auditing: grant and link deletion took any ID
  the caller supplied.
- **P1** — "shared by me" in Settings, in-app notifications with a bell, and
  optional SMTP. Web Push was skipped for the reasons given.
- **P2** — cursor-based directory pagination, keyboard navigation, shift-range
  selection, drag-to-move, a copy button, and **WebDAV** with per-device app
  tokens (a refinement on the original plan, which assumed the account password).

### Third pass: security, operations, CI

- **TOTP 2FA** — authenticator app or emailed codes, ten single-use recovery
  codes, admin reset for a locked-out user. Secrets encrypted at rest (the one
  value that cannot be hashed); everything else stays hashed.
- **Audit log** — recorded, filterable in the admin panel, rotated to monthly
  JSONL beyond a configurable retention window.
- **fsnotify watcher** — on by default, auto-disabled on filesystems where
  inotify cannot see other machines' writes, with the periodic scan as the
  correctness guarantee underneath.
- **Runtime settings** — the rescan interval is editable in the admin panel
  unless a flag or environment variable pinned it.
- **Postgres** as a real second backend, verified by the whole suite.
- **Backup/restore** — consistent SQLite snapshots, export/import between
  backends.
- **CI** — Gitea Actions: tests on both backends, cross-compiled binaries, and a
  multi-arch image push.

Also fixed along the way: session cookies were sent with `Secure`
unconditionally, which a browser discards over plain HTTP -- every LAN install
could sign in and then immediately could not.

**Delivery sequence used:** sync foundations → API documentation → quotas →
sync clients. These are built; SFTP remains deferred.

Reordered once S3 landed. SFTP overlaps heavily with the WebDAV already built,
and sync clients supersede both, so it moved behind the work those clients
need. Two of those are cheap now and painful later, because every write path
added afterwards has to honour them:

1. **Change journal** — built. `GET /api/spaces/{id}/changes?since=N`.
2. **App tokens on the JSON API** — built. `Authorization: Bearer fyd_...` is
   accepted by `requireSession` alongside the session cookie. Until then the
   journal existed but nothing that was not a browser could reach it: the API
   was cookie-only and app tokens were honoured solely by WebDAV, which carries
   no journal.

   Bearer requests are exempt from CSRF, and the exemption is tied to the
   *header*, not the user or the route — a cookie is ambient authority a browser
   attaches to a cross-site request on its own, an `Authorization` header never
   is. A request bearing only a cookie still takes the CSRF path.
3. **Stable file identity across renames** — built. Every change now carries
   `fileId`, and a move is journalled as a `rename` with `oldPath` instead of a
   delete plus a create, so a client moves its local copy rather than
   downloading the file again.

   Two mechanisms, and the difference between them matters. `Scanner.Rename`
   handles moves made *through the app*: it updates the index rows in place, so
   it knows rather than guesses. `pairRenames` handles moves made *outside* it —
   `mv`, rsync, SMB — where the scanner sees only a before and an after and has
   to infer. That inference is deliberately timid, because the two failure modes
   are not symmetric: missing a rename costs one re-download, while pairing two
   unrelated files tells a client to move a file it should have kept. So it
   pairs only regular, non-empty files with a unique matching size+mtime on both
   sides, and leaves everything else as a delete plus a create.

   `Upsert` was fixed as part of this. It generated a fresh ID on every call and
   journalled a create even when the row already existed, so a file changed
   identity on every interactive write — the journal would have been reporting
   nonsense to a client from the day it shipped.
4. **Content hashes** — built. SHA-256, stdlib, cached on `files` against the
   etag they were taken from, so an out-of-band write invalidates them with
   nothing to remember to clear.

   Never computed while scanning — that is what the etag is for, and hashing a
   whole tree on every pass is the thing the etag exists to avoid. They are
   filled in when the bytes are already moving (an interactive write hashes with
   a `TeeReader`, for the cost of a memcpy against a disk write) and otherwise on
   request. `POST /api/spaces/{id}/hashes` is deliberately cache-only, so one
   cheap-looking request cannot read every byte in the space;
   `GET /api/spaces/{id}/hash` computes, one file at a time, for the files a
   client is actually about to transfer.

   A background sweep (`--hash-backfill`, on by default) fills in files that
   arrived over rsync and were indexed without one. It is deliberately
   unhurried: small batches with a pause between them, smallest files first so
   useful answers arrive soonest, and a size limit for the disk images nobody
   will ask about. Progress is the `content_hash` column itself rather than a
   cursor, so it is resumable and idempotent for free.

   Two guards matter more than the feature. A batch that hashes nothing stops
   the pass -- the query is ordered, so an unreadable file would otherwise sit
   at the head of every batch and turn into an infinite read loop. And `SetHash`
   reports whether it actually stored anything, because a file rewritten
   mid-read must count as no progress; treating it as success while the row
   stays pending is the same infinite loop by another route.

**Token scopes are built.** `files:read`, `files:write`, and `shares:write` are
enforced in one bearer-authorization map before handlers run, and WebDAV applies
the same read/write distinction. Account, membership, and administration routes
have no issuable app-token scope. Android password exchange and desktop browser
sign-in (`/oauth/desktop/*`) request only their client scopes; Settings exposes the choices and lists each token's
authority. Tokens predating the migration receive `legacy:full`, preserving
their previous non-account behavior without silently granting new authority.

**Conflict resolution**, researched before deciding: Syncthing renames the
loser to `.sync-conflict-<date>-<device>` automatically and propagates it,
telling no one; Nextcloud keeps the conflicted copy *local* and does not upload
it, on the theory that the author should resolve it; Dropbox uploads the
conflicted copy so everyone sees it. The failure mode of the automatic
approaches is silence — conflicts pile up unnoticed, and Syncthing can even
produce conflicts on conflicts.

The chosen model is server-authoritative and explicit, and it is now built. A
client writes or deletes a tracked path with `If-Match: <etag>`, and an operation
that would clobber someone else's change is refused with 412. Interactive
browser deletion may omit the header and remains unconditional for compatibility;
sync clients always send their recorded validator. Resolution is a deliberate
second call, never something the server guesses.

Two details make that workable rather than merely strict:

- **The refusal carries the server's state** — etag, size, mtime, and the
  content hash when it is cached. A client decides in one round trip, and can
  discover that the "conflict" is two copies of identical content, which is the
  common case after a restore or a copy between machines and needs no resolution
  at all.
- **`?onConflict=fork`** writes the client's version beside the server's under a
  name the *server* chooses and reserves. A client picking its own name races
  every other client doing the same. The name is readable — `notes (conflicted
  copy from laptop 2026-08-16).txt` — because a user meets it in an ordinary
  folder listing with no other explanation. Repeated forks on the same day are
  numbered rather than overwritten, since overwriting one would destroy exactly
  what the mechanism exists to preserve.

A deleted file is a conflict too, not a free create: recreating it would undo
someone's delete and tell nobody. The 412 says `"deleted": true` for that case.

What the server never does is merge, pick a winner, or resolve silently.
Versioning and OIDC are built.

**Remote MCP is built and opt-in.** `/mcp` uses stateless Streamable HTTP and a
dedicated OAuth authorization-code flow with PKCE; dynamic client registration
and Client ID Metadata Documents cover Claude, ChatGPT, and other conforming
clients without pre-provisioned secrets. MCP credentials are deliberately
distinct from `fyd_` app tokens. Consent records read or write access per space
(and preserves any live folder cap), while every tool call intersects that cap
with the user's current FileYard role.

The read surface combines live directory listings with a rebuildable, bounded
content index: full-text/document extraction, filename/extension/date filters,
image and common-video metadata, and ZIP/TAR manifests. It never runs extraction
on the filesystem scanner's hot path. The write surface creates folders and
UTF-8 text/code files, conditionally replaces content, conditionally moves or
copies paths, and moves deletions to recoverable trash. Existing-path changes
require an ETag and create/copy destinations must be absent; permanent deletion
is intentionally not exposed.

### Backlog

Raised and not yet built. Ordered roughly by how much they change the shape of
the product.

| Item | Notes |
|---|---|
| ~~**S3 storage backend**~~ | **Built.** Per-space choice, as predicted. `internal/s3` signs its own requests; `storage.S3` implements `Backend` and `SidecarStore`. No file history (bucket versioning instead) and no WebDAV; trash, thumbnails, search, shares and zip all work. |
| ~~**OpenAPI spec and a browsable API reference**~~ | **Built.** The hand-written `internal/apidocs/openapi.json` is checked against the router and served from the binary under authenticated/admin/off policy. |
| ~~**Token scopes**~~ | **Built.** Central bearer scope enforcement, scoped WebDAV, least-privilege client issuance, visible/revocable authorities, and a compatibility scope for existing tokens. |
| ~~**User quotas**~~ | **Built.** Usage includes live files, versions, trash, and in-progress uploads; enforcement covers direct/resumable uploads and WebDAV. |
| **`.deb` package** | `make release` already cross-compiles the binaries; this is packaging, a systemd unit, and a postinst that creates the service user. |
| ~~**`examples/` deployment recipes**~~ | **Built.** `examples/sqlite`, `examples/postgres`, `examples/s3-garage` -- each a take-and-run compose file with a bind-mounted `./data` (not a named volume) and `FILEYARD_UID`/`FILEYARD_GID` defaulting to the invoking user. The Garage one ships a `setup.sh`, since Garage needs a one-time cluster layout, bucket and key before it serves anything and `docker compose up` alone can't do that part. |
| **ARM builds** | Already done — CI publishes `linux/arm64`, and `make release` covers arm64 for Linux and macOS. Nothing outstanding unless 32-bit armv7 is wanted. |
| **Public link that both lists and accepts uploads** | Today a link is read-only or a blind drop. A combined mode is a real gap, but it is also the one that most easily leaks a folder to the internet, so it wants a deliberate design. |
| **Chunked WebDAV uploads** | A WebDAV `PUT` is a single request, so a large file fails behind a proxy with a request-size cap (Cloudflare's is 100 MB). The browser client already chunks at 8 MB and is unaffected. No clean fix inside WebDAV itself; document the proxy setting instead. |

Verified while triaging this list, and *not* outstanding:

- **Resumable uploads** exist. Files over 8 MB are chunked into 8 MB `PATCH`
  requests that resume from the server's real offset, so a Cloudflare tunnel's
  100 MB per-request cap is never approached from the browser.
- **Read-only vs read-write sharing** exists: `viewer` / `editor` / `manager`
  roles for user shares, and `read` / `drop` modes for public links. Two small gaps sit outside that list and are worth taking first:
invite emails (SMTP is wired up, invites are still copy-paste) and a warning
when the browser reaches the server on an origin other than the configured
base URL.

---

## 10. Roadmap after the first working build

Written after auditing the shipped code, not from the original plan. Ordered by
what blocks a real homelab user first.

### Already built — do not re-scope

Auth (argon2id, sessions, CSRF, login throttling, admin invites), multiuser,
spaces with membership roles, folder grants with subtree resolution, public
links with password/expiry/download-limit, file-drop links, and a "Shared with
me" section in the sidebar. All covered by tests.

### P0 — historical sharing/UI delivery record

All P0 and P1 items below are built. Their original problem statements remain to
record why the work was prioritized; present-tense gap language is historical.

These are not new features. They are backends with no front door, which makes
the shipped multiuser support close to unusable in a browser.

1. **Space members panel.** `AddMember`, `RemoveMember`, and `ListMembers` are
   implemented, tested, and exposed over HTTP, and `web/src/api.ts` has client
   methods for all three — **called by zero components**. Today you can create a
   shared space and then have no way to put anyone in it without curl. This is
   the single biggest gap in the multiuser feature.
2. **Show who a grant is for.** `ShareDialog` renders `g.userId.slice(0,8)…`
   because the grants API returns only a user ID. Add email and display name to
   the grant DTO and render those. Sharing is unusable when the list of people
   you shared with is a column of hex.
3. **Settings page.** `POST /api/me/password` exists and works; nothing in the
   UI calls it. A user currently cannot change their own password. Also the home
   for future 2FA and session management.

### P1 — the outgoing-share and notification work

4. **"Shared by me".** One place listing everything a user has shared outward,
   across all spaces: folder grants plus public links, with revoke buttons and
   download counts. The backend queries now exist —
   `space.ListGrantsCreatedBy` and `share.ListForUser` — and neither is wired to
   a route yet. Belongs in Settings, not the file sidebar: it is an account-level
   view, not a place files live.

5. **In-app notifications.** New `notifications` table
   (`id, user_id, kind, actor_id, space_id, path, read_at, created_at`), written
   when someone shares a folder or space with you, when someone uploads through
   your file-drop link, and when an invite you sent is accepted. A bell with an
   unread count in the toolbar, opening a list.

   *Delivery:* poll `GET /api/notifications` on an interval. SSE gives instant
   delivery and less traffic, but long-lived connections are exactly what
   homelab reverse-proxy defaults buffer and break; polling every 30–60s is
   robust, and at homelab user counts the cost is irrelevant. Revisit if it ever
   matters.

   *Coalescing matters:* sharing a folder containing 50 files must produce one
   notification about the folder, never 50. Notify on the share action, not on
   the files underneath it.

6. **Email notifications and SMTP — built for notifications and 2FA.** Delivery
   is asynchronous, failures are logged without failing the triggering action,
   and the UI does not claim delivery when SMTP is unconfigured. Invite emails
   remain unimplemented, so invitations are still copy-paste links. Homelab
   outbound mail is broken more often than it works, which is why copy-paste
   invites remain the default and email is the enhancement.

   *Not recommended:* Web Push. It needs HTTPS, a service worker, and VAPID
   keys, and a large share of homelabs run on a LAN with a self-signed
   certificate where it simply will not work. Poor value for the complexity.

### P2 — delivered scale and interaction work

7. **Directory pagination — built.** Directory listings use cursor pagination
   and the web client incrementally loads results.
8. **File-workspace interactions — built.** Drag-to-move, shift-range selection,
   keyboard navigation, and copy are exposed in the web UI.
9. **WebDAV — built.** It exposes local whole-space memberships with scoped app
   tokens; folder grants and S3 spaces remain deliberately unsupported.

### P3 — historical status

Built since this plan was written: fsnotify, TOTP 2FA, file versioning, per-user
quotas, OIDC, per-space S3, and the Android background uploader. SFTP remains
deferred because WebDAV and the sync clients cover the main interoperability
need with substantially less protocol surface.

### Original suggested order

P0 items 1–3 first: they are small, and until they exist the multiuser features
that are already written cannot be used. Then 4 and 5, which complete the
sharing loop the product is about. SMTP (6) after that, since it is optional by
design. Then pagination (7) before WebDAV (9), because a client that mounts a
50k-file directory will expose the pagination problem immediately.

## 11. Discovered spaces (phase 1 built; phases 0, 2, 3 not)

**Status (2026-11-14):** phase 1 is implemented and tested against ordinary
folders: `internal/space/attach.go` and `discover.go`, migrations 022 (SQLite)
and 021 (Postgres), the admin "Discovered folders" panel, and the read-only
marker in the UI. The phase-0 spikes have not been run, so everything that
depends on real ZFS -- `rslave`, read-only mounts, `.zfs` -- is still
unverified. Where the build departed from the plan below, the text has been
updated to describe what was built.

**Goal:** serve folders that already exist on the host as spaces, without
copying them under `<data>/spaces/`. A configured entry can turn every
subfolder of a path into its own space. Typical uses: a folder of per-machine
backup targets, the library folders of other self-hosted apps (a photo manager,
a document archive), or a media share that already lives elsewhere on the
server.

The model in one sentence: **a space is a folder.** FileYard either created it
(under `<data>/spaces/<slug>`, as today) or discovered it from configuration.
Both kinds share one code path: the same local backend, `.yf` in the space's
root folder, snapshot detection, and role resolution. What differs is the
lifecycle -- how a space appears, who owns it, and when it goes away.

An example layout, as a homelab with a ZFS pool might have it:

```
/tank/backups/                           <- one ZFS dataset
  machines/<name>/                       <- each machine is its own dataset
    <repo>/{config,keys/,data/,index/,snapshots/}   <- a restic repository
    Documents/...                        <- an rsync/SFTP target: plain files
/tank/apps/<app>/                        <- other apps' folders, plain dirs
/srv/media/                              <- an existing media share
```

### Configuration

One environment variable, colon-separated entries, pinned (shown read-only in
the admin panel, per the settings rule in CLAUDE.md):

```
FILEYARD_ATTACH=/tank/backups/machines/*?readonly=1:/tank/apps/*?thumbs=0:/srv/media
```

- `dir/*` -- every immediate subfolder of `dir` is one space. Hidden folders
  and `lost+found` are skipped.
- `dir` -- `dir` itself is one space.
- Options after `?`, parsed with `net/url.ParseQuery`. Two in v1:
  `readonly=1` and `thumbs=0`. More are added one at a time, when a real
  deployment needs them, not in advance.

The variable is also the allowlist: discovery never looks outside the listed
paths, and there is no admin form that takes a host path. Such a form would let
anyone with admin access read any file the container can see.

**Overlapping roots are refused at startup.** No space root may sit inside
another space's root, including `<data>/spaces/`. Two spaces over the same
files would mean two index rows, two journals and two thumbnails per file, with
a share link pointing at only one of them. ZFS rules it out anyway when the
subfolders are separate datasets: `rename(2)` across datasets fails with
`EXDEV`, so a parent space over them could not do atomic writes. "Everything
under the pool" is an admin view that groups spaces by entry, not a space.

### Names and identity

- A discovered space is identified by its path relative to its entry. Renaming
  a folder on the host is a disappearance plus a new discovery (see
  "Lifecycle"); device folders are rarely renamed, so v1 accepts that.
- The **slug** is assigned once, from the folder name, made unique with a
  numeric suffix, and never changes. It is what URLs, WebDAV mounts and clients
  use. Today the slug is also the directory name under `<data>/spaces/`; for a
  discovered space the folder path is stored separately.
- The **display name** is the folder name. When two spaces share one, each gets
  the shortest parent suffix that makes it unique: `laptop · devices` and
  `laptop · backups`.

### `.yf` lives in the space's root folder

Same as created spaces, for the same reason: staging, trash and versions must be
on the same filesystem as the files for `rename(2)` to be atomic and instant.
A separate metadata location would turn every publish and every delete into a
cross-filesystem copy.

One exception: **a read-only space writes nothing into its tree**, whichever
reason made it read-only. Its thumbnail cache goes to `<data>/cache/<space-id>/`
instead. On a read-only mount `.yf` could not be created anyway, and on a
backup target marked `readonly=1` it would be the next sync's job to delete it
again. A read-only space needs no staging, trash or versions, so nothing else
has to move.

### Ownership: discovered spaces start pending

Discovery does not grant access to anyone. Admins are not implicitly members of
other people's spaces (`Resolve`), and discovery keeps that rule.

- A newly found folder goes into a **pending list**, not into `spaces`: path,
  entry, display name, first seen. (Size was dropped: a folder's size costs a
  walk of the tree, and `statfs` gives the whole filesystem's usage for a
  folder that is not its own dataset.) Admins see a persistent badge ("3 new folders need an
  owner") and assign an owner per folder, or "assign all to…" for the first
  start, which discovers a batch at once. Assignment creates the `spaces` row
  with that owner. A popup would be missed when no admin is signed in.
- **Exactly one user on the install:** assign automatically. Asking "who
  should own this?" on a single-user server has one possible answer.
- A pending folder shows name, path and size, and cannot be browsed.
- Deleting the owner deletes the space row (`ON DELETE CASCADE`); the next scan
  finds the folder again and it returns as pending. No special handling.

Keeping pending folders out of `spaces` means `owner_id` stays `NOT NULL`, and
no role-resolution path ever meets a space without an owner.

### Read-only

Three sources, all decided on the host, all enforced the same way:

- **`readonly=1` on the entry.** The intended setting for backup targets: an
  edit made through FileYard leaves the next backup disagreeing with the device.
- **A read-only mount, detected** with `statfs` at each rescan. Without the
  check, the space would look writable and every write would fail with `EROFS`.
- **A folder the server's user cannot write**, detected with `access(2)` at
  each rescan -- typically one created by root on the host. It covers the
  folder and any `.yf` already in it. Without the check, opening the backend
  fails at the sidecar `mkdir` and every listing of the space is a 500.

Enforcement, as built:

1. **`space.Require` refuses `RoleEditor` on a read-only space.** It is a
   refusal, not a cap on the role: capping at viewer would also take member
   and share-link management from the space's manager, and those change
   nothing on disk. Every write path checked -- the JSON API, resumable
   uploads, WebDAV, MCP, version restore -- asks `Require` for editor first.
2. **Drop links** write without `Require` (the anonymous uploader has no
   role), so `handlePublicUpload` checks `ReadOnly` itself.
3. **The read-only `storage.Local`** refuses `Create`, `Mkdir`, `Rename`,
   `Remove*` and the sidecar moves with `storage.ErrReadOnly`, and reports no
   versioning capability.
4. **The mount**, when it is `:ro`, is the hard limit under all of these.

The UI marks a read-only space with an icon, and says why: "read-only (set by
the server)" or "read-only (mounted read-only)".

An owner-controlled read-only toggle stored in the database is deferred until
someone asks for it.

### Lifecycle: a missing folder is hidden, then removed

Removing a space row cascades to members, shares, grants, the index and the
change journal. When the folder comes back it is a new space: share links are
dead, clients lose their mounts, and the owner prompt returns. A temporary
disappearance -- the container starting before ZFS has mounted the datasets, a
host reboot, a propagation gap after a remount -- must not cause that.

- **Grace period.** A discovered space whose folder is missing is hidden from
  every listing at once. Its row is deleted only after the folder has been
  missing for 24 hours (`missing_since`). If it returns sooner, it reappears
  unchanged.
- **Mass-disappearance guard.** If every space under one entry is missing at
  once, or the entry's directory itself cannot be read, treat it as a mount
  problem: show it in the admin panel ("every folder missing -- check the
  mount") and start no grace timers. Same reasoning as the desktop client's
  `ErrRootMissing`. (Reporting it in selfcheck is not built.)
- **An empty mountpoint is not the folder.** A known space whose folder is
  completely empty -- not even `.yf` -- while the index still holds files for
  it counts as missing, guard included. That is what an unmounted dataset
  looks like, and scanning it would journal every file as deleted.
- **Created spaces never go through this.** If `/data` is mounted wrong at
  startup, every created space would look missing; deleting those rows would
  wipe the install's sharing and memberships. They keep today's behaviour.

### ZFS snapshots as versions

`FILEYARD_SNAPSHOTS=off|zfs` (default `off`). Applies to created and discovered
spaces alike.

**Detection, without the `zfs` command.** At each rescan, walk up from the space
root until `<dir>/.zfs/snapshot` exists, staying inside the entry (or `<data>`).
Cache `{snapdir, prefix}` per space, where `prefix` is the space root's path
inside the dataset: empty for a folder that is its own dataset, `<app>` for an
app folder that is a plain directory inside `/tank/apps`. `.zfs` at a space root is hidden the way `.yf`
is; with `snapdir=visible` a scan would otherwise index every file in every
snapshot.

**One version list, two sources.** A file's history merges built-in versions
(`file_versions`, captured on overwrite) and snapshot versions (stat
`<snapdir>/<snap>/<prefix>/<path>` for each snapshot), newest first, each marked
with its source. They answer different questions, so both are worth having:

| | built-in versions | ZFS snapshots |
|---|---|---|
| captures | every overwrite made through FileYard | the whole dataset, on the snapshot schedule |
| edits between captures | all kept | only the last one before each snapshot |
| writes by rsync, SMB, apps | not captured (known gap) | captured |
| deleted files | trash | still in the snapshot |
| storage | FileYard's, pruned by FileYard | the pool's, pruned by whoever takes the snapshots |

Snapshot entries are **collapsed by size and mtime**: 200 hourly snapshots of an
unchanged file are one version, not 200.

**Which is on.** No new setting. The per-space `versioning` column is already
NULL for "inherit the server default". When a space has at least one snapshot,
the inherited value becomes *off*, so the two do not duplicate each other by
default. An explicit per-space choice still wins: setting it on gives both,
which suits a space edited all day over WebDAV under hourly snapshots. The
decision is made on snapshots existing, not on `.zfs` existing -- `.zfs` is on
every ZFS dataset, including one with no snapshots, and turning versioning off
there would leave nothing in its place.

**Restore** copies the snapshot's bytes into the live tree through the normal
write path (temp file + rename). If built-in capture is on, the current file is
captured first, so a restore is itself undoable. On a read-only space, snapshot
versions are download-only. Snapshots are never deleted from FileYard; they
belong to whoever made them.

**Shown in the UI:** a snapshot badge on the space, and in its settings "42
snapshots, newest 2 h ago". Each version row shows its source.

**Risks that need a spike before any code:**

- Snapshot folders mount automatically on first access, which has been
  unreliable inside container mount namespaces; the kernel may mount them in
  the host's namespace. If so, `rslave` (below) may carry them into the
  container, so one propagation setting could fix both problems. Untested.
- Listing a file's history touches every snapshot, and the first touch of each
  is a mount. Cap the count per request and measure with the real number of
  snapshots per dataset.
- Snapshot time: the snapshot folder's mtime may not be its creation time.
  Check on a real pool whether names carry a timestamp.
- Fallback if automount cannot work in the container: the operator mounts the
  snapshots (or clones of them) at a known path and FileYard reads that path.
  It costs a manual or scripted step on the host, so it stays a fallback.

### Restic repository detection

While walking a tree, the scanner treats a folder containing a `config` file
plus `keys/`, `data/`, `index/` and `snapshots/` as a **restic repository**. It
records the folder and does not descend: a repository's `data/` holds thousands
of encrypted pack files that are useless to browse and expensive to index.

| shown | how, without the password |
|---|---|
| snapshot count | number of files in `snapshots/` |
| last backup | newest mtime in `snapshots/` |
| size | sum of file sizes under the repository |

Summaries go in a `repositories` table (`space_id, path, kind, snapshots,
last_backup, bytes, scanned_at`). A listing marks the folder `kind: "restic"`,
and opening it shows the summary. Zip and download refuse the whole repository.
Repository passwords never reach FileYard; opening a repository would make it a
restic client, which is out of scope.

### Deployment notes

- **Datasets mounted after the container starts.** A dataset created later
  (a new machine's backup target, say) is mounted on the host *under* the
  already bind-mounted folder. Docker's default bind propagation is
  `rprivate`, so the running container does not see it, and a host remount
  leaves the container holding the old, empty mountpoint:

  ```yaml
  volumes:
    - type: bind
      source: /tank/backups
      target: /attach/backups
      bind:
        propagation: rslave
  ```

  `rslave` only receives mounts if the host side is a shared mount
  (`findmnt -o TARGET,PROPAGATION <path>`). Untested; it is the first spike.
- **Backup targets:** mount them `:ro` and use `readonly=1`, e.g.
  `/attach/backups/machines/*?readonly=1`.
- **Apps that scan their folder recursively** (photo managers with an
  "external library", document importers) will pick up `.yf/thumbs/*.jpg` as
  new photos. Exclude `**/.yf/**` in the app, or use `thumbs=0` on that entry.
  Neither side warns about it.
- **rsync with `--delete`** into a writable space root deletes `.yf` on every
  run. Either exclude `.yf` in the rsync job, or use `readonly=1`, which keeps
  the thumbnail cache out of the tree.
- **Encrypted ZFS datasets that are not unlocked** (for example a raw
  `zfs receive` from another machine) look like an empty folder from inside the
  container. FileYard cannot tell that apart from a folder that is genuinely
  empty.

### Data model

Both dialects, append-only migrations.

- `spaces`: add `origin` (`created`|`discovered`), `disk_path` (absolute,
  discovered only, unique), `attach_entry` (the configuration entry it came
  from), `missing_since` (BIGINT ms, nullable).
- `pending_spaces`: `disk_path, attach_entry, name, first_seen`. Rebuilt by
  discovery; losing it loses nothing.
- A space belongs to whichever current entry yields its folder, matched by
  path, so editing an entry's options does not orphan its spaces.
- `repositories`: as above.
- Read-only state and snapshot location are computed at each rescan and kept in
  memory, not stored: both describe the host right now, and a stored copy would
  only go stale.

### Phases

0. **Spikes, no product code.** (a) `rslave`: mount and unmount a dataset on
   the host while the container runs; it must appear and disappear inside.
   (b) `.zfs` automount from inside the container, with and without `rslave`,
   on a `:ro` bind. (c) Detection against a real restic repository. (d) Time a per-file history across the real number of snapshots.
1. **Discovered spaces. Built**, except selfcheck reporting (the admin panel
   shows an unreadable entry instead). `FILEYARD_ATTACH` parsing, overlap
   refusal, the pending list with single-user auto-assign, naming, `readonly=1`
   and `:ro` detection, the `<data>/cache` exception, hide plus grace removal
   with the mass-disappearance and empty-mountpoint guards. The admin Rescan
   button runs discovery too.
2. **Snapshots as versions.** Detection, merged history, collapse, the changed
   default, restore by copy, the badge.
3. **Restic detection** and the summary card.

### Deferred until asked

- Owner-controlled read-only toggle in space settings.
- A per-folder manifest (`.fileyard-space.json`: stable id, label,
  availability) for identity that survives renames, and for whatever creates
  the folders to withdraw one by omitting it.
- Browsing a whole snapshot as a folder, to recover files deleted out of band.
- An app's import folder (a document archive's "consume" folder, say) as an
  upload-only drop target.
