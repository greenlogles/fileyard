<p align="center">
  <img src="web/public/favicon.svg" alt="FileYard logo" width="96" height="96">
</p>

# FileYard

A fast, self-hosted file server for homelabs. One Go binary, an embedded web UI,
SQLite by default (Postgres optional) — no PHP, no Redis, no separate worker
process.

**Why it exists.** I got tired of waiting on Nextcloud for what is mostly
browsing, uploading and sharing files. FileYard does that one job and leaves
the rest out: no calendar, no office suite, no app store. It aims to do one
thing well rather than twenty things passably.

**What you see is what is on disk.** FileYard serves your existing folders as
they are. The tree in the web UI is the tree in the data directory: same
names, same nesting, ordinary files. Nothing is chunked, renamed or hidden in
a blob store. That makes it easy to share the same folders over SMB, NFS, SFTP
or anything else that reads a filesystem directly, and changes made that way
show up in the app. The database is only an index, and it can be rebuilt from
the folders.

### Highlights

- **Point it at folders you already have.** `FILEYARD_ATTACH=/tank/photos/*`
  turns each subfolder into a space. Nothing is copied or imported.
- **Fast on large trees.** Listings are one directory read, paged; search runs
  against a SQLite index; the filesystem watcher picks up outside changes
  within seconds; thumbnails are generated in the background, never inside a
  listing.
- **Large uploads work behind Cloudflare.** The browser uploads in 8 MB
  resumable chunks, well under the 100 MB per-request limit on Cloudflare's
  free plan, so a multi-gigabyte file goes through a tunnel.
- **Sharing that is easy to follow.** Viewer, editor and manager roles per
  space or folder, plus public links with a password, expiry and download
  limit, or upload-only file requests.
- **Local disk or S3, chosen per space.** Keep photos on local disk and an
  archive in a MinIO or B2 bucket on the same install.
- **File history.** Built-in versioning (when enabled) keeps the old copy each
  time a file is replaced, and on most filesystems costs almost no extra space.
- **Clients beyond the browser.** WebDAV, a two-way desktop sync client, an
  Android photo-backup app, and an MCP endpoint for Claude and ChatGPT.

<p align="center">
  <img src="docs/screenshots/grid.png" alt="A photo folder in grid view, with thumbnails" width="49%">
  <img src="docs/screenshots/list.png" alt="A personal space in list view" width="49%">
</p>
<p align="center">
  <img src="docs/screenshots/share.png" alt="Sharing a folder with people or by public link" width="70%">
</p>

```bash
docker compose up -d
# or
./fileyard --data /srv/files --addr :8080
```

Then open <http://localhost:8080>. On first run you create the admin account.

Website: <https://fileyard.app> · Image: `ghcr.io/greenlogles/fileyard` ·
Releases: <https://github.com/greenlogles/fileyard/releases>

---

## What works today

**Files** — browse, upload (drag-and-drop, including whole folders), download,
rename, move, copy, create folders, list or grid view, sortable columns.

**Large uploads** — chunked and resumable. A dropped connection continues from
where the server actually got to, so a multi-gigabyte transfer survives home
Wi-Fi and a server restart. The browser sends 8 MB chunks, so uploads work
through Cloudflare's free plan, which caps each request at 100 MB. (WebDAV
`PUT` is a single request and is still subject to that cap.)

**Storage backends** — each space keeps its files on local disk (the default,
plain files in a mirrored tree) or in an S3-compatible bucket such as MinIO,
Garage, Ceph, Backblaze B2 or AWS. Chosen per space when it is created; see
[Storing a space on S3](#storing-a-space-on-s3).

**Bulk download** — select anything and get a ZIP built on the fly. Nothing is
staged on disk, so downloading a 200 GB folder needs no free space.

**Trash** — deletes move into a per-space sidecar by `rename(2)`, so removing a
50 GB folder is instant and costs no extra space. Restore puts it back;
automatic purge after a configurable retention window.

**Search** — filename and path search across everything you can reach, via
SQLite FTS5. Accent-insensitive, so `cafe` finds `café`. Not full-text inside
documents.

**Preview** — image thumbnails generated and cached on demand, including HEIC
(iPhone photos, decoded in a WebAssembly sandbox so a malformed file can't
become a native-code exploit) and the embedded JPEG preview inside Canon,
Nikon and Sony RAW files. A full-screen viewer with keyboard navigation, video
and audio players with seek support, PDFs, and a text/code viewer.

**Sharing** — share a space or any folder inside it with another user as viewer,
editor, or manager. Or create an unlisted public link with an optional password,
expiry date, and download limit. "File drop" links accept uploads while showing
contributors nothing about the folder's contents.

**Multi-user** — email and password sign-in, admin-issued invite links, per-user
personal spaces, space membership with viewer/editor/manager roles, and an admin
panel for users, invites, storage usage, runtime settings, and the audit log.

**Storage quotas** — cap how much each user's spaces may hold; 0 is unlimited,
the default. Charged to whoever owns a space, so a shared space's storage cost
belongs to the person who created it. A user sees their own usage in Settings;
an admin sets and sees everyone's from Administration. The web sidebar and
Android account area always show FileYard-managed usage against the user's quota,
or against that usage plus the server's currently writable free space when no
quota is set. Host-wide disk use is admin-only; Administration separates live
files, trash, versions, generated previews, temporary uploads, and database/index
overhead.

**Restorable navigation** — web locations have durable URLs. Opening a space,
folder, Trash, search, Settings, or Administration adds browser history, so
Back/Forward work within FileYard and refreshing restores the same location.

**File history** — turn on versioning and replacing a file keeps the old copy,
restorable from the file's history. On most filesystems a version is a *second
name* for the old file rather than a second copy, so keeping history costs
almost nothing. Off by default; a space can opt in or out independently.

**ZFS snapshots** — a space whose folder is on a ZFS dataset can show the
snapshots sanoid, syncoid or you already take: beside built-in versions in a
file's history, and under **Snapshots** in the sidebar (and the Android drawer),
where a space opens as it was at any snapshot and files download one at a time
or as one zip. Read-only, nothing stored, one setting to turn on; see
[ZFS snapshots as history](#zfs-snapshots-as-history).

**Single sign-on** — any OpenID Connect provider, self-hosted or not. Password
sign-in always stays available, so a provider outage never locks you out of your
own files. Admin rights can follow a group claim, or stay entirely local.

**Passkeys** — sign in with a fingerprint, face or screen lock instead of a
password and code. Offered once, right after the first sign-in, and managed in
Settings; see [Passkeys](#passkeys).

**Two-factor authentication** — an authenticator app (TOTP, scanned from a QR
code) or emailed codes, your choice, plus ten single-use recovery codes. Nothing
is enabled until you prove a code works, so a mistyped secret cannot lock you
out. Lost the phone and the codes? An admin can reset it, which is written to
the audit log against both accounts.

**Forgotten passwords** — with SMTP configured, "Forgot password?" on the sign-in
page emails a single-use link that expires in an hour; using it signs the account
out everywhere. Without SMTP the page says so and points at an administrator, who
can set a temporary password from the admin panel (typed, or generated and shown
once). The person must replace it at their next sign-in, and until they do the
session can do nothing else. Two-factor still applies after a reset.

**Sharing with someone who has no account** — adding a space member or sharing a
folder to an address that is not registered creates an invitation carrying that
access, emailed when SMTP is set (otherwise the link is shown to you to send).
The access is granted when they sign up.

**Open invites and email confirmation** — an invite issued without an address lets
whoever holds the link choose one. With SMTP configured, such an account cannot
sign in until the person follows a confirmation link sent to that address (valid
24 hours, reissued by signing in); until then it has no personal space and
receives none of the access waiting for that address. An unconfirmed account is
removed when its link expires, and an admin-created account or an invite
addressed to the same email replaces it immediately. Without SMTP there is no way
to prove the address, so an open-invite account is active at once but never
collects access that was shared to its email before it existed.

**Audit log** — sign-ins, shares, and admin actions, filterable in the admin
panel, kept queryable for a configurable window and then rotated to monthly JSONL
files you can grep or ship elsewhere.

**Notifications** — an in-app bell when someone shares with you, uploads through
your file-drop link, or accepts your invite. Email copies go out too if SMTP is
configured; nothing depends on it working.

**WebDAV** — mount FileYard in Finder, Windows Explorer, the iOS Files app, or
rclone at `/dav/`. Generate a per-device token in Settings; account passwords
are not accepted because HTTP Basic cannot complete a second factor. The
password never reaches the client, and each device is revocable on its own.

**Sync clients** — a desktop client (Windows, macOS, Linux) that keeps a real
folder in step with a space in both directions, and an Android app for
background camera-roll backup plus browsing and uploading. See
[Sync clients](#sync-clients) below.

**Out-of-band changes** — drop files in over `rsync`, SMB, or `mv` and they show
up within seconds, via a filesystem watcher that is on by default. On network
storage (NFS, SMB, sshfs) the watcher turns itself off, because inotify there
reports this machine's writes but not another client's; a periodic scan covers
those, and its interval is yours to set. A scan also runs at startup, and
"Rescan" is a button.

**Transfer and details surfaces** — file, folder-picker, and drag/drop uploads
share one transfer tray with queued, active, completed, failed, cancelled, retry,
and cancel states. It remains visible while navigating folders. Every row's
overflow menu opens a responsive Details panel for metadata, sharing, and
version-history entry points.

**Accessibility and compact layouts** — the web workspace has keyboard-trapped
dialogs with focus restoration, announced errors/transfer progress, reduced
motion support, logical RTL positioning, and 320px/mobile adaptations. Android
uses labelled actions, live status announcements, scrollable screens, and
large-text-safe account controls. Automated production builds cover both clients;
manual TalkBack/browser-screen-reader and physical-device checks remain listed
in their test matrices.

## What does not work yet

Stated plainly so nothing here is a surprise:

| Not built | Notes |
|---|---|
| **Video transcoding** | Direct play only: H.264/AAC in MP4, VP9/Opus in WebM. An MKV with DTS audio will download but not play. |
| **AVIF thumbnails** | The WASM decoder handles HEIC (HEVC), not AVIF (AV1). Browsers render AVIF natively, so it previews but has no grid tile. |
| **A virtual "online only" drive** | Implemented for Windows (Cloud Filter API, `clients/vfs/cfapi`) but not yet proven on real hardware beyond the sync-root registration and placeholder-creation round trip — local-edit detection, dehydration, and pinning are written but unverified. macOS File Provider and Linux FUSE mounts are still design notes, not code. `ModeSync` (a real folder kept in sync both directions) works on all three platforms today. |
| **WebDAV for a folder grant, or for an S3 space** | WebDAV exposes whole spaces you're a member of; a folder shared with you shows up in the web UI, not `/dav/`. S3 spaces don't mount over WebDAV at all — see [Storing a space on S3](#storing-a-space-on-s3). |
| **Converting a space between local and S3** | A space is created as one or the other and stays that way; no in-place migration. |
| **ZFS snapshots of nested datasets** | A dataset nested inside a space has its own snapshots, which are not read. Restoring is one file at a time, from its history; the Snapshots page downloads but does not restore. Linux only. |

Two more worth knowing, both narrower than they sound:

- **Canon CR3, Fuji RAF, Olympus ORF and Panasonic RW2 previews are untested
  against real files.** DNG, NEF, CR2 and ARW have been. The mechanism is the
  same container walk for all of them; only the untested ones might turn up a
  format quirk.
- **A file replaced by `rsync` or SMB has no version history** — the old bytes
  are gone before the scanner sees the change. File history only ever sees
  writes made through the app, WebDAV, or a sync client.

A streamed ZIP also has no `Content-Length`, so your browser shows no progress
bar while it downloads. That is inherent to generating it on the fly.

## Configuration

Every flag has a `FILEYARD_`-prefixed environment variable.

| Flag | Env | Default | Purpose |
|---|---|---|---|
| `--addr` | `FILEYARD_ADDR` | `:8080` | Listen address |
| `--data` | `FILEYARD_DATA` | `./data` | Holds `spaces/` and `fileyard.db` |
| `--base-url` | `FILEYARD_BASE_URL` | derived | External origin for share and invite links |
| `--mcp` | `FILEYARD_MCP` | `false` | Expose the OAuth-protected remote MCP endpoint. Requires an HTTPS base URL |
| `--mcp-workers` | `FILEYARD_MCP_WORKERS` | `min(NumCPU,2)` | Bounded document and media analysis workers |
| `--mcp-max-analyze-bytes` | `FILEYARD_MCP_MAX_ANALYZE_BYTES` | `67108864` | Skip content/format analysis above this size; `0` is unlimited |
| `--mcp-max-text-bytes` | `FILEYARD_MCP_MAX_TEXT_BYTES` | `1048576` | Maximum extracted or AI-created text per file |
| `--mcp-index-content` | `FILEYARD_MCP_INDEX_CONTENT` | `false` | Extract and index the text of every file, so MCP and web search match inside documents. Requires `--mcp` |
| `--trash-retention` | `FILEYARD_TRASH_RETENTION` | `720h` | How long deleted files survive |
| `--max-upload-bytes` | `FILEYARD_MAX_UPLOAD_BYTES` | `0` | Per-file cap, 0 for unlimited |
| `--public-upload-max-bytes` | `FILEYARD_PUBLIC_UPLOAD_MAX_BYTES` | `268435456` | Per-file cap for anonymous file-drop links; `0` disables this additional cap |
| `--attach` | `FILEYARD_ATTACH` | — | Existing host folders to serve as spaces, `:`-separated. `dir/*` makes each subfolder a space, `dir` makes one. Options: `?readonly=1`, `?thumbs=0`, `?snapshots=1` (combine with `&`). New folders wait in Administration for an owner (or go to the only user). Overlapping entries, or one overlapping the data directory, stop startup. |
| `--snapshots` | `FILEYARD_SNAPSHOTS` | `off` | `zfs` shows ZFS snapshots as history and as a browsable space for every local space on a dataset with snapshots, created spaces included. See [ZFS snapshots as history](#zfs-snapshots-as-history). |
| `--restic` | `FILEYARD_RESTIC` | `restic` | The [restic](https://restic.net) binary that [scheduled backups](#scheduled-backups) run, by name or path. The Docker image includes it. |
| `--personal-spaces` | `FILEYARD_PERSONAL_SPACES` | `true` | Create a personal space for each new account. Turn off when every user gets a named space through `FILEYARD_ATTACH`. Existing personal spaces are kept |
| `--watch` | `FILEYARD_WATCH` | `auto` | Filesystem watcher. `auto` disables it on NFS/SMB/FUSE, where inotify misses other machines' changes |
| `--rescan-interval` | `FILEYARD_RESCAN_INTERVAL` | `24h` | Full reconcile with disk, regardless of the watcher. Minimum `1m`. **Editable in Administration when neither the flag nor the variable is set** — set either one and the field becomes read-only, naming what pinned it |
| `--thumb-workers` | `FILEYARD_THUMB_WORKERS` | `min(NumCPU,4)` | Bounded: a PNG decode peaks at 48–78 MB |
| `--thumb-max-pixels` | `FILEYARD_THUMB_MAX_PIXELS` | `104857600` | Rejects decompression bombs before decoding |
| `--secure-cookies` | `FILEYARD_SECURE_COOKIES` | `auto` | `auto` sets `Secure` only when the request arrived over TLS, so a plain-HTTP LAN install still logs in. `true` forces it, `false` never sets it |
| `--versioning` | `FILEYARD_VERSIONING` | `false` | Keep previous copies of overwritten files (server-wide default; a space can override) |
| `--version-keep` | `FILEYARD_VERSION_KEEP` | `10` | Versions kept per file, 0 for unlimited |
| `--version-retention` | `FILEYARD_VERSION_RETENTION` | `720h` | Discard versions older than this, 0 to keep by count only |
| `--oidc-issuer` | `FILEYARD_OIDC_ISSUER` | — | HTTPS OpenID Connect provider URL. Empty disables SSO; plaintext HTTP is refused |
| `--oidc-client-id` / `--oidc-client-secret` | `FILEYARD_OIDC_CLIENT_ID` / `_SECRET` | — | Credentials registered with the provider |
| `--oidc-allow-signup` | `FILEYARD_OIDC_ALLOW_SIGNUP` | `false` | Create accounts for unknown identities. Off by default: an SSO provider is usually shared with other apps |
| `--oidc-admin-groups` | `FILEYARD_OIDC_ADMIN_GROUPS` | — | Comma-separated groups granting admin. Empty keeps admin entirely local |
| `--trust-proxy` | `FILEYARD_TRUST_PROXY` | `false` | Trust `X-Forwarded-For`. **Only enable behind a proxy you control** — otherwise clients spoof their address and bypass login throttling |
| `--login-allow-cidrs` | `FILEYARD_LOGIN_ALLOW_CIDRS` | — | Comma-separated addresses or networks (`203.0.113.7,198.51.100.0/24`) never locked out for failed sign-ins. Shown read-only in Administration; an invalid entry stops startup |
| `--login-allow-private` | `FILEYARD_LOGIN_ALLOW_PRIVATE` | `true` | Keep the built-in private and loopback ranges on that list. Set `false` behind a proxy that does not pass the client address |
| — | `FILEYARD_ADMIN_EMAIL` / `_PASSWORD` | — | Creates the first admin, applied only while no users exist |
| — | `FILEYARD_SETUP_TOKEN` | — | Enables browser first-run setup and protects it with this one-time token (16+ characters) |
| — | `FILEYARD_SMTP_HOST` / `_PORT` / `_USER` / `_PASS` / `_FROM` | — | Optional. Sends notification, invite, password-reset and two-factor emails. Requires `FILEYARD_BASE_URL`, so emailed links cannot be redirected by a forged `Host` header. Nothing breaks when unset — invites fall back to a link you copy yourself, and password reset is replaced by an admin-set temporary password |

Behind a reverse proxy, set `--base-url` so share links are correct, and do not
buffer or impose a request timeout on `/mcp`, `/api/spaces/*/zip`, or file
downloads — streaming MCP responses and large transfers are legitimately
long-lived. Preserve the original `Host` header (the normal proxy default), as
MCP rejects requests for an origin other than the configured base URL.

### Sign-in protection

After 10 failed sign-ins an address is blocked for 15 minutes, then 30, 1 hour
and so on up to 24 hours; it is forgotten after a day without attempts. Each
account separately locks for a flat 15 minutes, so nobody can keep you out of your own
account for longer by failing as you. People already signed in are not affected.

That account lock does not apply to a browser you have signed in from before: it
carries a cookie (`fileyard_device`, sent only to the sign-in endpoints, 180 days)
that gives it a failed-password budget of its own. Someone who knows only your email
can lock out new browsers, not yours. The cookie authenticates nothing by itself. On a
new device, completing a password reset lifts the lock, and the sign-in page says so.

Password-reset email is limited so the form cannot be used to flood or sabotage a
mailbox: per account, 1, 5 and 15 minutes between emails and then hourly, at most 5
a day; per address, 10 requests an hour across all accounts. Up to three reset
links stay valid at once, so a request made by someone else does not void the one
you are about to click, and using any of them voids the rest.
**Administration** lists blocked addresses and can unblock them, and keeps a
never-block list: the private ranges (`10.0.0.0/8`, `172.16.0.0/12`,
`192.168.0.0/16`, `127.0.0.0/8`, `fc00::/7`) are on it from the start so a home
network cannot lock itself out, and you can add single addresses or subnets.
`FILEYARD_LOGIN_ALLOW_CIDRS` adds more from the environment (read-only in the
panel, so editing the list there can never be undone by a restart), and
`FILEYARD_LOGIN_ALLOW_PRIVATE=false` turns the built-in private ranges off. The
environment is also the way back in if you lock yourself out: list your address
and restart.

This relies on seeing real client addresses. Behind a reverse proxy set
`--trust-proxy`; without it every visitor looks like the proxy, which is a
private address and therefore exempt.

### Cloudflare

Prefer a Cloudflare Tunnel over exposing port 8080 to the internet. If
`cloudflared` runs on the Docker host, bind FileYard's published port to loopback:

```yaml
ports:
  - "127.0.0.1:8080:8080"
```

If `cloudflared` runs in the same Compose project, remove `ports:` entirely and
point the tunnel at `http://fileyard:8080` on their private Docker network. In
either layout, set `FILEYARD_BASE_URL=https://files.example.com` and
`FILEYARD_TRUST_PROXY=true`; the latter makes login throttles and audit entries
use the visitor address Cloudflare forwarded instead of the `cloudflared`
process address. Enable it only while the origin is reachable exclusively
through the tunnel. Do not add a Cloudflare “Cache Everything” rule for FileYard;
API and WebDAV responses send private/no-store cache controls as a second line
of defence.

For a fresh internet-facing install, either bootstrap with
`FILEYARD_ADMIN_EMAIL` and `FILEYARD_ADMIN_PASSWORD`, or set a long random
`FILEYARD_SETUP_TOKEN` only until the first administrator is created. Browser
setup is disabled when neither option is configured. Cloudflare Access is a
useful additional gate when every user belongs to the same Access policy, but
it is not a replacement for FileYard accounts and will also gate public share
links unless those paths are explicitly bypassed.

SMTP is set with the flags above, not from the web UI — but once it's set,
**Administration → Email** sends a one-off test message so you find out
whether it actually delivers before an invite silently goes nowhere.

## Claude and ChatGPT over MCP

The remote MCP endpoint is disabled by default. Give FileYard a stable public
HTTPS origin and opt in:

```bash
FILEYARD_BASE_URL=https://files.example.com FILEYARD_MCP=true fileyard --data /srv/files
```

Add `https://files.example.com/mcp` as the remote MCP server in Claude or
ChatGPT. The client discovers FileYard's OAuth endpoints, opens a browser for
sign-in and consent, and receives a dedicated MCP token. FileYard supports both
dynamic client registration and OAuth Client ID Metadata Documents, with
authorization code + PKCE. Existing `fyd_` app tokens are deliberately not
accepted at `/mcp`.

### Connecting a client

Use the exact origin from `FILEYARD_BASE_URL`: `/mcp` answers 403 for any other
`Host`.

```bash
# Claude Code (add --scope user to make it available in every project)
claude mcp add --transport http fileyard https://files.example.com/mcp

# Codex CLI
codex mcp add fileyard --url https://files.example.com/mcp
codex mcp login fileyard
```

Then run `/mcp` in Claude Code and choose *Authenticate*; the browser opens
FileYard's sign-in and consent page. `claude mcp list` / `codex mcp list` show the
result, and `claude mcp remove fileyard` / `codex mcp remove fileyard` undo it.

Claude Code and Codex run on your machine, so they can use a LAN or VPN address
and need no public exposure. claude.ai and ChatGPT connect from their own cloud
and need a public HTTPS URL for `/mcp`, the OAuth endpoints and `/.well-known/*`.
Neither has a command: in claude.ai add a
custom connector under **Settings → Connectors**; in ChatGPT enable developer
mode and add a custom connector with the same `/mcp` URL and OAuth
authentication. ChatGPT's menu names change between releases, so follow its
current custom-connector instructions if a step differs.

Consent is per space and optionally per folder, with separate read and write
access. Every MCP call rechecks the user's current FileYard membership, so
removing a member or narrowing a grant takes effect without waiting for a token
to expire. Connected clients can be reviewed and revoked under **Settings → AI
connections**.

Read tools can search by name and path, extension, RE2 filename expression,
created or modified time, and sorting. “Created” uses an embedded capture/document date
when present and otherwise the date FileYard first indexed the file. Tools inspect
JPEG/PNG/GIF/WebP/BMP/TIFF dimensions and EXIF dates,
MP4/MOV/M4A/WebM/MKV duration, resolution, and codecs, plus ZIP/TAR/TGZ
contents; and extract text from
PDF, DOCX, XLSX, PPTX, OpenDocument, EPUB, HTML, and plain-text files. There is
no OCR. Without content indexing this happens one file at a time, when a tool
asks for that file.

Searching inside files is a separate opt-in, `FILEYARD_MCP_INDEX_CONTENT=true`.
It starts a background sweep that reads every file once and stores its
extracted text in the database, after which both MCP search and the web UI's
search box match document contents as well as names. On a large library that
is a full read of every space and can add hundreds of megabytes to the
database, which is why it is off by default even with MCP enabled. A newly
added document becomes searchable once the sweep reaches it. **Administration →
Content index** shows how much space the extracted text takes and clears it;
it is rebuilt from the files.

Write consent enables folder creation, UTF-8 text/code-file creation and
replacement (for recognized text extensions), copy, move, rename, and
recoverable deletion to trash. Replacements, moves,
copies, and trash operations require the file's current ETag, and destinations
must not already exist; the MCP server never silently overwrites a conflicting
file and exposes no permanent-delete tool.

### OAuth-authorized binary transfers

MCP clients which generate or publish images, audio, videos or other binary
files can use the same connection's access token for raw byte transfers. The
protected-resource metadata advertises the versioned capability
`fileyard_binary_transfer` (version 1), with `download_endpoint` and
`upload_endpoint` both pointing to the configured HTTPS origin's `/mcp/files`.
This is a FileYard-specific extension, not a standard MCP tool. Do not send the
token to other origins, put it in a URL, or substitute an app token.

* **GET** `/mcp/files?spaceId=…&path=…` downloads the bytes, using a URL-encoded
  space ID and space-relative file path from MCP discovery. Send
  `Authorization: Bearer <MCP access token>`. Optionally send `If-Match` with a
  single exact ETag (raw from MCP or quoted from HTTP); stale versions return
  412. Successful downloads return `application/octet-stream`, ETag and
  Content-Length. Verify the expected content hash when using a file manifest.
* **PUT** to that same endpoint streams the exact raw bytes (not multipart or
  base64); a known Content-Length is required, with a 64 MiB maximum per
  request and the configured server upload and quota limits also enforced.
  Select `If-None-Match: *` for create-only or `If-Match: <etag>` for replace-only.
  Missing preconditions return 428, stale versions or existing create-only
  destinations return 412. Create the parent folder first using MCP
  `create_folder`; binary transfers never create intervening directories.
  A successful create returns 201, replace returns 200, both with the file
  entry as JSON and the new ETag header.

Transfers are enabled only while MCP is enabled, require the dedicated OAuth
bearer (not a cookie or refresh token), and check the live connection's space,
folder and membership permissions on every request. No public links are
created and no general REST API permissions are granted. Clients may use the
normal OAuth refresh flow after a 401.

## File history

```bash
fileyard --data /srv/files --versioning
```

Replacing a file through FileYard, WebDAV, or the API keeps the previous contents
under `<space>/.yf/versions/<path>/<timestamp>`. The last 10 versions of each
file are kept for 30 days; both limits are configurable and either can be
disabled.

It is usually free. Every write here already stages a temp file and finishes
with `rename(2)`, so at that moment the old content is still a complete file on
disk — a version is made by giving it a **second name** (`link(2)`), which
copies no data at all. After the rename, the live path points at the new file,
so a later in-place write from rsync or SMB cannot reach the history. Where hard
links are unavailable, a copy-on-write clone (`FICLONE`, on btrfs, XFS, and
OpenZFS 2.2+) is tried next, and a plain copy last.

**Changes made directly on disk cannot be versioned.** If another machine writes
over a file with `rsync --inplace` or an SMB client, the previous bytes are gone
before this server learns anything happened. The history panel says so rather
than leaving you to work it out from an empty list.

## Single sign-on

Create the first administrator with a password, then turn single sign-on on
under **Administration > Single sign-on**: register the callback address shown
there with your provider, and enter the provider's address, client ID and
secret. The secret is stored encrypted. Keep an administrator password as the
way in when the provider is down.

What the provider needs to know about FileYard: a confidential client, the
authorization code flow with PKCE (`S256`), the scopes `openid profile email`,
and the callback address. [`examples/authelia`](examples/authelia/) is a complete
setup with a provider included.

The provider must use https with a certificate the FileYard server trusts; for
your own certificate authority, point `SSL_CERT_FILE` at a bundle containing it.

The Android app signs in through the browser, so it uses single sign-on too.
A sign-in started on another address, such as `http://192.168.1.10:8080`, moves
to the callback's address, so the phone must be able to open that one.

The provider can be set by flag or environment instead, which makes the page
read-only. Admin groups and custom scopes are available only this way:

```bash
FILEYARD_BASE_URL=https://files.example.com FILEYARD_OIDC_ISSUER=https://auth.example.com FILEYARD_OIDC_CLIENT_ID=fileyard FILEYARD_OIDC_CLIENT_SECRET=... FILEYARD_OIDC_NAME="My login"   fileyard --data /srv/files
```

Register the callback as `<base-url>/api/auth/oidc/callback` with your provider;
the exact value is printed at startup. `--base-url` (or `--oidc-redirect-url`)
is required here, because providers match the callback exactly and deriving it from
the request would make it change with however the browser reached the server.

By default SSO signs in **existing** accounts only. An identity is matched to an
account by the provider's stable subject, or on first use by email address —
and only when the provider says that address is verified, since otherwise
anyone able to set their own email at the provider could claim someone else's
account here. Administrators and accounts with two-factor authentication are
never matched by email: their owner signs in with the password and connects SSO
from Settings, because an SSO sign-in skips this server's second factor. Set
`--oidc-allow-signup` to create accounts automatically, which
is right when the provider is dedicated to this server and wrong when it is
shared with other applications.

Two-factor authentication is not asked for on top of SSO: how strongly the
person was authenticated is the provider's decision, and it already has that
policy.

## Passkeys

After signing in with a password for the first time, each person is offered a
passkey once. "Not now" is remembered, and passkeys can be added and removed any
time under **Settings > Passkeys**. The password keeps working beside them.

- **They need https and a domain name.** Browsers do not allow passkeys on plain
  http or on an IP address, so there the option is not shown. `http://localhost`
  is the exception.
- **They belong to one address**: the host in `FILEYARD_BASE_URL`, or the one in
  the browser when that is not set. Changing the address makes existing passkeys
  unusable, and people sign in with their password and add new ones.
- **A passkey is a complete sign-in.** The device asks for a PIN or a biometric,
  which FileYard insists on, so no second-factor code is asked for.
- **Adding or removing one needs a sign-in from the last 15 minutes**, or the
  password (and code), a passkey or single sign-on again.
- **A new password removes all of the account's passkeys**, along with its app
  tokens, whether it was changed, reset by email or set by an administrator.

People who arrive through single sign-on are not offered a passkey, because it
would let them in without the provider. They can still add one in Settings;
disable the account here, not only at the provider, to lock such a person out.

## Storage quotas

Unlimited by default. From Administration, set a user's cap in GB; 0 clears
it. The number charged against it is current files plus trash plus kept
versions in every space that user **owns** — a shared space's storage cost
belongs to whoever created it, not to whoever happens to upload into it,
because there is no separate per-uploader accounting to charge instead.

A write that would go over is refused before anything lands on disk — at
`Content-Length` for a single PUT, at the declared size for a resumable
upload, and at the moment a WebDAV client closes the file, before the rename
that would publish it. The JSON API answers with `507 Insufficient Storage`;
WebDAV clients see whatever their library maps a write failure to, which for
most is a generic error rather than a specific "you're full" message.

Test the whole path with `curl` before relying on it for someone else's
account:

```bash
curl -s -X PUT https://your-host/api/admin/users/<userId>/quota \
  -H "Authorization: Bearer <an-admin-app-token>" \
  -H 'Content-Type: application/json' -d '{"quotaBytes": 5368709120}'
```

## Running as the right user

The container never runs as root. It defaults to uid/gid 1000, which matches the
first login account on most Linux systems.

If you bind-mount a host directory, its files must be readable and writable by
that id — otherwise folders look empty and uploads fail. Two ways to change it:

```yaml
# Docker's own mechanism, and the better one: never starts as root at all.
user: "1001:1001"
```

```yaml
# For when the mounted directory's ownership cannot be changed on the host.
user: "0:0"
environment:
  PUID: 1001
  PGID: 1001
```

With `PUID`/`PGID` the entrypoint adopts those ids and drops privileges before
starting the server, so the server itself is still not root. Use one mechanism
or the other, not both. Find your ids with `id -u && id -g`.

**Administration → Storage check** verifies this: it reports the uid the server
runs as, whether every space is readable and writable, whether atomic writes
work, and free space — naming the exact paths it cannot reach. It is the fastest
way to diagnose a folder that looks empty.

## Storing a space on S3

A space can keep its files in an S3-compatible bucket instead of on this
server's disk — MinIO, Garage, Ceph, Backblaze B2, or AWS itself. The choice is
made **per space** when an admin creates it, so one install can keep photos on
local disk and an archive in a bucket.

Local disk stays the recommendation, and the reason is the same one the whole
product is built on: local files are real files. You can `ls` them, rsync them,
and restore them without this application existing. A bucket cannot offer that.

**What is different on an S3 space**

| | Local | S3 |
|---|---|---|
| Browse, upload, download, zip | yes | yes |
| Search, shares, public links | yes | yes |
| Trash and restore | yes | yes |
| Thumbnails | yes | yes (cached on local disk) |
| File history | yes | **no** — use bucket versioning |
| WebDAV | yes | **no** |
| Live pickup of outside changes | fsnotify | periodic rescan only |
| Renaming a large folder | instant | copies every object |

File history is the one worth reading twice. FileYard keeps a version by linking
the old file aside in the instant before it is replaced, which an object store
has no equivalent of. Rather than emulate it badly, S3 spaces turn it off and
point you at the store's own feature, which does the job better:

```bash
# MinIO
mc version enable myalias/mybucket
# AWS: Properties -> Bucket Versioning -> Enable
```

Add a lifecycle rule expiring noncurrent versions, or old copies accumulate
without limit.

**Creating one.** Sign in as an admin, create a space, and switch Storage to
"S3-compatible object storage". Fill in the endpoint, bucket and keys, then use
**Test connection** — it checks the bucket answers *and* that the key can write,
before the space exists. A read-only key otherwise produces a space that looks
fine and fails on the first upload.

Set a **prefix** if several spaces share one bucket. Leave **path-style
addressing** on for MinIO, Garage, and Ceph; turn it off only for AWS or a
provider with wildcard DNS.

The secret key is encrypted with the same key that protects two-factor secrets
(`<data>/secret.key`, or `FILEYARD_SECRET_KEY`) and is never shown again. **Back
that key up** — without it a space's credentials cannot be decrypted and the
space will not open.

A space is created local or S3 and stays that way; there is no in-place
conversion.

## Choosing a database

SQLite is the default and is genuinely the better choice for a single-node
homelab: no extra process, no tuning, and the whole database is one file you can
copy. Postgres is supported for people who already run one.

```bash
FILEYARD_DB_DRIVER=postgres \
FILEYARD_DB_DSN='postgres://fileyard:fileyard@localhost:5432/fileyard?sslmode=disable' \
  fileyard --data /srv/files
```

Both backends run the same test suite, so the schemas do not drift. The
connection pool is deliberately small (4–16) — a homelab box runs many things,
and each Postgres connection costs a backend process.

Search differs slightly under the hood: SQLite uses FTS5, Postgres uses a
trigram index over an accent-folded column. Folding happens in Go, so no
`unaccent` extension is needed; `pg_trgm` is created by the migration and ships
with the standard contrib set.

## Mounting over WebDAV

```
Server URL:  https://your-host/dav/
Username:    your@email.address
Password:    an app token from Settings (not your account password)
```

Works with Finder, Windows "Map network drive", the iOS Files app, and rclone.
The root lists the spaces you belong to.

Windows' built-in WebDAV client is slow and caps files at ~50 MB without a
registry change; `rclone mount` is the better experience there. Folder shares
that were granted to you do not appear over WebDAV — only spaces you are a
member of — so use the web UI for those.

## Sync clients

`clients/` in this repo builds two things beyond the server:

**Desktop** (`fileyard-sync`, Windows/macOS/Linux) keeps a real folder on disk in
step with a space, both directions. It pulls the server's changes, then pushes
local edits, in that order, so "both sides changed it" is a real conflict and
not an artifact of stale state — never a silent last-writer-wins. Its settings
window (`fileyard-sync --open`, or the tray icon) is the same on Windows and
Linux, and a browser page elsewhere. Sign-in goes through your server's own
login page in the browser, so the app never sees your password; it receives a
device token you can revoke. Build with `make release-clients`, or
`cd clients && go build ./cmd/fileyard-sync`.

A mount is either "Always available" (a real folder, every platform) or
"Online only" — a virtual drive that shows every file but stores only what's
been opened or pinned, currently Windows-only and unverified on real hardware
(see the table above). The settings page ships a "Free up space" control for a
running virtual mount, which asks the platform to dehydrate the whole tree in
one call rather than iterating files.

**Android** backs up a phone's camera roll in the background — optionally into a
per-device subfolder, so two phones backing up to one space don't collide — and
can browse, download, and upload to any space you belong to. It can also keep a
user-selected document tree, including a complete Obsidian vault, in two-way
sync with a space or subfolder. Remote changes arrive through the change journal
before local edits are scanned and pushed; conflicts are held for an explicit
choice rather than silently overwriting either copy. Tracked deletions are
conditional too, so an offline device cannot delete a newer server edit when it
reconnects. A share-sheet target ("Send to FileYard") uploads from any other
app. Long runs use cancellable foreground data-sync work and isolate a failed
mount from the others. Per-mount status and errors survive process death, failed
mounts can be retried alone, and Markdown conflicts can be compared before
resolving. Each [release](https://github.com/greenlogles/fileyard/releases)
includes a signed `fileyard-android.apk` for Android 10 and later; there is no
public Play Store listing yet (see `clients/android/README.md`).

If you have your own domain, one DNS record lets the app find the server
address:

```
_fileyard.example.com.  TXT  "url=https://files.example.com"
```

The app looks it up when the Wi-Fi network hands out `example.com` as its domain
name (the router's DHCP setting), or when someone types `example.com` or
`me@example.com` as the server address. It shows the address and waits for a tap,
because whoever runs a network can answer for it. The record can be in public
DNS, where anyone can read it, or only in your home DNS server, which a phone
bypasses when Android's Private DNS names a specific provider.

Neither client exists on iOS. Mimicking an existing sync protocol such as
Nextcloud's was rejected: it is a large surface that is not a stable contract.
See `CLAUDE.md`, "Why these clients, and not others".

## Backup

There are two ways, and they can be combined: scheduled backups set up in the
browser, or any tool you already use on the files directly.

### Scheduled backups

**Administration > Backups** sends chosen spaces, encrypted, to another machine
or to cloud storage on a schedule. FileYard runs [restic](https://restic.net)
for this and has no backup format of its own, so a backup can be read with
stock restic when nothing of the server is left.

| Destination | Address |
|---|---|
| **Another FileYard** (a friend's, or your own second one) | a pairing code; see [Buddy backup](#buddy-backup) |
| A machine running [rest-server](https://github.com/restic/rest-server) | `http://buddy.tailnet.ts.net:8000/my-server` |
| Backblaze B2 | endpoint `s3.<region>.backblazeb2.com`, plus bucket and an application key |
| Other S3 storage | its endpoint; turn on path-style addressing for MinIO, Garage and Ceph |

Setting one up has three steps: test the destination, choose spaces and
schedule, and **save the backup key**. The key is shown once, and nothing runs
until you type back its last characters. Download the recovery kit and keep it
off the server: without the key nobody can read the backup, you included.

- **Several backups** can exist, each with its own destination, key and spaces.
  New spaces can join automatically, and a space can be excluded from all of them.
  One key opens every space in its backup; use separate backups to keep spaces
  apart.
- **The server itself** is included by default: the database and `secret.key`,
  which hold accounts, sharing and settings. (On Postgres it is the portable
  dump that `fileyard import` reads.) A key supplied through
  `FILEYARD_SECRET_KEY` is not included.
- **Old snapshots** are deleted by days, weeks and months to keep. restic also
  keeps the oldest snapshot until there is enough history to fill the policy.
  Deleting pauses for a space whose last backup was not complete, or that
  suddenly lost more than half its files, until an administrator resumes it.
  Snapshots of deleted spaces are never deleted automatically.
- **"Complete" means checked**: every file in the index was found in the
  snapshot. A file that could not be read makes the backup *incomplete*. Once a week the stored data's structure is
  checked and a share of it is read back.
- **When a scheduled backup fails** or is incomplete, administrators are notified
  in FileYard and, if [email](#configuration) is set up, by email. The email can be
  turned off for each backup in its settings. While it keeps failing they are
  told again once a week. A run started by hand sends nothing.
- **Upload speed** counts what the destination has acknowledged, not files read:
  most of a later backup is unchanged and never sent. It is measured on Linux
  only.
- Times are the server's. In Docker that is UTC unless you set `TZ`.

What is not covered: spaces on S3 storage, trash, and earlier file versions.

### Restoring

- **Files or folders:** a manager of the space opens its settings and chooses
  **Restore files**, picks a moment, and selects what to bring back. It goes into
  a new folder, `Restored from <date>`, at the top of the space; nothing that is
  there is changed. Administrators cannot browse the backups of spaces they do
  not manage.
- **A deleted space:** Administration > Backups > Snapshots > **As a new space**,
  with an owner of your choice.
- **A lost server:** with the recovery kit, before FileYard is started for the
  first time on the new machine. **The order matters:** started without its
  files, FileYard would record them all as deleted, and sync clients would
  delete their copies too.

```bash
# The image contains restic. Fill in the values from the recovery kit.
docker run --rm -it -v fileyard-data:/data --entrypoint sh ghcr.io/greenlogles/fileyard

export RESTIC_REPOSITORY='...' RESTIC_PASSWORD='...'   # and the other exports
restic restore latest --tag fileyard-server --target /data
for s in $(restic snapshots --json | grep -o 'slug:[a-z0-9-]*' | sort -u); do
  restic restore latest --tag "$s" --target "/data/spaces/${s#slug:}"
done
exit
```

Then start FileYard on that volume. Spaces deleted earlier come back as plain
folders under `spaces/`, unused by FileYard. Folders attached with
`FILEYARD_ATTACH` belong at their own path instead. On Postgres, the server
snapshot is a dump for `fileyard import`.

**Protecting the backup from the server.** FileYard holds the destination's
credentials, so someone who takes over the server could delete the backup too.
Run rest-server with `--append-only` and turn off "Delete old snapshots", or on
S3 use a bucket with versioning or Object Lock. On Backblaze, deleted data
keeps using space until a lifecycle rule removes hidden versions.

With another FileYard this is taken care of: what the sender deletes is kept
for 30 days, and the other side can bring it back.

Outside Docker, install restic 0.17 or newer on the server.

### Buddy backup

Two people with a FileYard each can hold each other's backup. On the receiving
server:

1. **Administration > Backups stored here > Make room for a friend.** Set how
   much space it may use, and the address your friend reaches this server at.
   With [Tailscale](https://tailscale.com) that is the tailnet name, and no port
   has to be opened to the internet. [`examples/tailscale`](examples/tailscale/) is
   a ready setup for both sides.
2. Send your friend the pairing code. They choose **Another FileYard** when
   setting up a backup and paste it.

The receiving side sees sizes and times, never names or contents. The code opens
that one slot and nothing else on the server. A slot is a plain restic
repository under `<data>/received/<id>/repo`, and works with restic alone too.

- **Deletions are kept for 30 days** (adjustable) before the space is freed,
  and count towards the limit meanwhile. If your friend's server is broken into
  and the backup wiped, pause the slot, choose **Bring back deleted data**, and
  give them a new pairing code.
- **Both sides show progress**: the amount sent or received so far and the
  current speed. Only the sender knows how much is left, and whether a backup
  was complete; to the receiver an incomplete one looks the same.
- **A quiet slot is reported.** When nothing has arrived for 7 days
  (adjustable), the receiving server's administrators are notified, since a
  server that has died cannot tell its owner.
- **A full slot** refuses new data and the sender is told. So does a server
  with less than 1 GB of free disk.
- `<data>/received` is not part of your own backups.
- Files are sent in pieces of about 16 MB, which passes common proxy limits.

Without FileYard on the other side, use rest-server, here with one folder and
password per person:

```bash
docker run -d --name rest-server -p 8000:8000 -v /srv/restic:/data \
  -e OPTIONS="--private-repos --append-only" restic/rest-server
docker exec -it rest-server create_user alex
```

The address is then `http://buddy:8000/alex`. A new user can sign in after about
half a minute; until then the test reports `401 Unauthorized`. The contents are encrypted, but
plain `http` shows the password to the network in between; Tailscale or another
VPN encrypts the connection.

### Your own tools

Your files are plain files, so restic, borg, kopia, rclone, rsync, and
`zfs send` all work on `/data` with no integration at all.

The one thing an external tool **cannot** do correctly is copy a live SQLite
database: with WAL enabled, `fileyard.db` on disk is not self-contained, and
copying it mid-write can produce a torn file that will not open. So take a
snapshot first:

```bash
fileyard backup --data /srv/files
#  -> /srv/files/backup/fileyard-20260815-093759.db

# in Docker:
docker compose exec fileyard fileyard backup --data /data
```

That runs `VACUUM INTO` against the live database, so **the server keeps
serving** and the result is one compacted, self-contained file. Then back up the
tree and the snapshot with whatever you already use:

```bash
restic backup /srv/files
rsync -a --delete /srv/files/ backup-host:/srv/fileyard/
```

If you would rather copy `/data` as-is, fold the write-ahead log in first so the
directory is self-consistent:

```bash
fileyard checkpoint --data /srv/files
```

On Postgres, `pg_dump` is already consistent against a running server and no
checkpoint step is needed:

```bash
docker compose exec postgres pg_dump -U fileyard --format=custom fileyard > fileyard.dump
```

`fileyard backup-help` prints the exact commands for your install.

**The file tree and the database are two halves of one backup.** Restoring one
without the other leaves shares pointing at files that are not there, or files
no account can reach. A rescan rebuilds the file index, but not users, spaces,
grants, or links.

## Moving between SQLite and Postgres

```bash
fileyard export --data /srv/files --out dump.json
fileyard import --data /srv/files --db-driver postgres \
  --db-dsn 'postgres://fileyard:fileyard@localhost:5432/fileyard?sslmode=disable' \
  --in dump.json
```

The dump carries accounts with their two-factor setup, passkeys and single
sign-on links, spaces and where they are stored, memberships, grants, public
links, invites, app tokens, trash, file history, notifications, backups and the
settings from the admin panel. The file index is deliberately excluded and
rebuilt by the first scan. The audit log, the list of past backup runs and
signed-in browsers are not carried either.

Two-factor and S3 secrets stay encrypted in the dump, so the new server needs the
old `secret.key` from the data directory (or the same `FILEYARD_SECRET_KEY`).

**Dumps written by 0.9.0 or earlier are incomplete**: they lack two-factor setup,
single sign-on links, admin settings, file history, and the storage details of S3
spaces and attached folders. `fileyard import` still reads them and warns. On
Postgres this includes the server part of backups made by those versions.

Password and token hashes move verbatim, so **everyone keeps their existing
password** and every device token keeps working. Import refuses a database that
already has users.

The dump contains those hashes, so treat the file as being as sensitive as the
database itself; `--out` writes it 0600.

## On-disk layout

```
/data
├── fileyard.db                        SQLite index (rebuildable)
└── spaces/
    └── my-files/                    one directory per space, readable slug
        ├── Documents/report.txt     your files, at their real paths
        ├── Photos/beach.jpg
        └── .yf/                     sidecar: trash, thumbnails, upload staging
```

### Folder names, and bringing in existing folders

A space's directory name (its slug) is chosen when the space is created: leave
it empty and it is made from the name, or open **Advanced → Folder name on
disk** in the New space dialog. It takes lowercase letters, digits and single
hyphens, must be unused, and cannot be changed later. A personal space uses the
account's display name, so "Alexander's Files" lives in `spaces/alexander/`.

To bring in a folder you already have, put it at `spaces/<slug>/` and create a
space with that exact folder name. FileYard keeps the files where they are,
indexes them in place and adds only the hidden `.yf/` sidecar. A folder in
`spaces/` with no space created for it is ignored. Files indexed this way have
no version history until they are next changed through FileYard.

Back up `/data` with any ordinary tool. To restore, put the tree back and start
FileYard; if the database is missing it rebuilds the index by scanning.

### ZFS snapshots as history

FileYard reads the snapshots ZFS already keeps; it never takes, deletes or
schedules one. Each dataset exposes its snapshots read-only at
`<mountpoint>/.zfs/snapshot/<name>`, with `snapdir` hidden (the default) or
visible, and that directory is the whole interface: no `zfs` command, no
library, no root.

**What you get**, for each space that has it:

- A file's **history** lists the snapshots that hold an older copy of it, next to
  FileYard's own versions. Copies with the same size and modification time in
  consecutive snapshots are shown once, and the copy matching the current file
  is left out. Download one, or restore it: restoring is an ordinary write, so
  with versioning on, the current content is kept as a version first. A
  snapshot copy cannot be deleted from FileYard.
- **Snapshots** in the sidebar lists every space with snapshot history, with how
  many snapshots each has and the newest and oldest. Opening one shows the space
  as it was at its newest snapshot; pick another from the bar at the top.
  Clicking a file downloads it as it was; several files or a folder download as
  one zip named after the snapshot. **Earlier versions** in a folder's toolbar
  opens that same folder there.
- The Android app has the same: **Snapshots** in the drawer, and a history
  button in a folder's top bar. Tapping a file saves it to Downloads.

This is also the only history FileYard can show for files changed directly on
disk (SMB, rsync, another app), as of each snapshot: its own versions are made
only for writes that pass through it.

**Requirements:**

- Linux, and one of two switches:
  - `FILEYARD_SNAPSHOTS=zfs` turns it on for **every** local space, created
    or attached, whose folder turns out to be on a dataset with snapshots.
    Spaces anywhere else are not affected and show nothing new.
  - `?snapshots=1` on an attach entry turns it on for that entry's spaces only.
- The space's folder is on ZFS. It need not be the dataset's root: FileYard
  finds the dataset holding the folder and looks under the matching path in
  each snapshot. A dataset *nested inside* a space has its own snapshots, which
  are not read.
- Inside Docker, the bind mount needs **`rslave`** propagation. Without it the
  snapshot names list but opening one fails with `Symbolic link loop`, because
  ZFS mounts a snapshot on first use, on the host, where a default (`rprivate`)
  mount never sees it. The path inside the container does not have to match
  the host's.
- The server's user (uid 1000 by default) must be able to read the files, as
  for the live folder. A snapshot keeps each file's permissions as they were.

```yaml
services:
  fileyard:
    volumes:
      - /tank/shares:/shares:rslave        # each subfolder its own dataset, or not
    environment:
      FILEYARD_ATTACH: "/shares/*?snapshots=1"   # combine options with &, e.g. ?snapshots=1&thumbs=0
```

Adding `?snapshots=1` to an entry that already exists keeps its spaces, members
and links: a discovered space is matched by its folder, not by the text of the
entry.

**Created spaces** (under `<data>/spaces/`) need `FILEYARD_SNAPSHOTS=zfs`, and
the data directory must be **the root of its own dataset**. Inside the container
FileYard sees only what is mounted at `/data`, and ZFS puts `.zfs` only at a
dataset's root: if the host folder is a subfolder of a larger dataset, its
`.zfs` is outside the container and the spaces show no snapshots.

```yaml
services:
  fileyard:
    volumes:
      - /tank/apps/fileyard/data:/data:rslave    # a dataset of its own
    environment:
      FILEYARD_SNAPSHOTS: zfs
```

Turning a folder that already holds data into a dataset means moving the data:
stop the container, rename the folder, create the dataset at the old path, copy
everything back with hard links preserved (`rsync -aHAX`: FileYard's own
versions under `.yf` are hard links, and a copy without `-H` duplicates each
one), check it, and only then delete the old copy. Spaces, members and links
are unaffected; created spaces are found by their folder name. Every snapshot
then also holds the database, trash, thumbnails and `.yf` versions. None of
those can be browsed through a snapshot: it is opened at the space's folder,
and `.yf` is hidden there as it is live.

**With built-in versions.** The two work side by side, and history lists both,
labelled: FileYard's versions catch every overwrite made through FileYard, as
it happens; snapshots catch everything else, as of each snapshot. Restoring a
snapshot copy is an ordinary write, so with versioning on, the current content
is kept as a FileYard version first and the restore can be undone.

**Checking it:**

```bash
docker compose exec fileyard env | grep -E 'FILEYARD_(ATTACH|SNAPSHOTS)'  # a switch is there
docker compose exec fileyard ls /shares/<space>/.zfs/snapshot/<name>/   # a snapshot opens
```

The second command is the same thing FileYard does. If it says `Symbolic link
loop`, add `:rslave` to the volume and recreate the container. In the browser,
`GET /api/spaces` shows `"snapshots": true` on each space that has it; if that is
there and the sidebar is not, reload the page.

**What it says when something is wrong:** "snapshots exist but cannot be opened"
is the `rslave` case above, and is never shown as an empty history. A history
cut short says so: one file's history looks at no more than the newest 200
snapshots and gives up after 10 seconds, because each snapshot is a mount the
first time it is opened. A copy the server may not read is counted, not hidden.

A dataset that appears while the server runs is noticed within a minute for a
created space, and at the next discovery pass for an attached one.

`.zfs` is hidden like `.yf`, at any depth: it never appears in a listing,
search, zip download or WebDAV, and a path through it is refused. A folder of
your own named `.zfs` is hidden the same way, on any filesystem.

## Running from the published image

`docker-compose.yaml` pulls a prebuilt image and compiles nothing, so the host
needs neither Go nor Node:

```bash
docker compose up -d
```

For a take-and-run setup with a bind-mounted data folder instead of a named
volume, or to try Postgres or an S3-backed space without configuring anything
by hand first, see [`examples/`](examples/).

Images are published to `ghcr.io/greenlogles/fileyard` for `linux/amd64`
and `linux/arm64`. `:latest` follows the tip of `main`; to hold an install still,
pin a version:

```bash
FILEYARD_TAG=0.1.0 docker compose up -d
```

Available tags: `latest`, `main`, a released `X.Y.Z`, and `sha-<commit>` for any
build. Prebuilt binaries for linux, macOS and Windows, with a `SHA256SUMS` file,
are attached to each [GitHub release](https://github.com/greenlogles/fileyard/releases).

## Running on Kubernetes

[`deploy/kubernetes/`](deploy/kubernetes/) has kustomize manifests for the same
image: one replica, a PersistentVolumeClaim for `/data`, a Service, and an
optional Ingress and NetworkPolicy.

```bash
cp deploy/kubernetes/secret.env.example deploy/kubernetes/secret.env  # then edit
kubectl apply -k deploy/kubernetes
```

Read its README before exposing it: behind an ingress, the login throttle needs
`FILEYARD_TRUST_PROXY` plus the NetworkPolicy, or
`FILEYARD_LOGIN_ALLOW_PRIVATE=false`.

Or with Helm, from [`deploy/helm/fileyard/`](deploy/helm/fileyard/):

```bash
helm install fileyard deploy/helm/fileyard -n fileyard --create-namespace \
  --set secret.env.FILEYARD_ADMIN_EMAIL=admin@example.com \
  --set secret.env.FILEYARD_ADMIN_PASSWORD='change-me'
```

Settings go under `config:` in a values file; see the chart's README for
Ingress, an existing Secret, and publishing the chart to a registry.

## Building

Needs Go 1.26.11+ (the patch floor includes security fixes used by the rooted
filesystem boundary) and Node 20+.

```bash
make build            # UI + binary, output at bin/fileyard
make test             # go test ./...
make release          # static binaries for linux/darwin/windows into dist/
make release-clients  # desktop sync client binaries into dist/
```

The Android app is a separate build with its own toolchain (JDK, Android SDK)
and is not part of `make`; see `clients/android/README.md`.

`make web` copies the Vite output into `internal/webui/dist`, which is what
`embed.FS` reads. Building Go without that step embeds a stale UI.

To build and run from a checkout instead of the registry, use the test compose
file — it is the only one with a `build:` section:

```bash
docker compose -f docker-compose.test.yaml up --build
docker compose -f docker-compose.test.yaml --profile tools run --rm test
```

CI is `.github/workflows/build.yaml`. It runs the suite against SQLite,
Postgres and a real S3 server, cross-compiles the server and desktop clients,
builds a debug Android APK, and pushes the multi-arch image to
`ghcr.io/greenlogles/fileyard` with the built-in `GITHUB_TOKEN` -- no secrets to
configure. A `v*` tag also publishes a GitHub release with the binaries.

`.gitea/workflows/build.yaml` is the same pipeline for a self-hosted Gitea
mirror. It needs a `REGISTRY` repository variable and the `REGISTRY_USERNAME` /
`REGISTRY_TOKEN` secrets (a token with the `write:package` scope).

## Security notes

- Passwords are argon2id; session and share tokens are stored hashed, so a
  database dump does not yield live sessions or working share URLs.
- Sessions are httpOnly cookies with CSRF tokens, not JWTs in localStorage.
- Uploaded HTML is served as `text/plain`, and SVG as an image under its own
  `sandbox; script-src 'none'` policy, so a file one user uploads cannot script
  against another user's session.
- Symlinks inside a space that point outside it are refused, not followed.
- WebDAV app tokens are stored hashed and verified without a KDF, so a busy
  client is cheap while a leaked database still yields nothing usable. Changing
  your password revokes every device token.
- Server admins get no implicit access to other users' files. Administering the
  install is not entitlement to read everyone's documents.

## Roadmap

Not built, and not promised. The full list with design notes is in `CLAUDE.md`
under "Known gaps".

- Manual verification: screen-reader and TalkBack passes, and Android folder sync
  on devices from more than one vendor.
- Restic repository detection for attached folders.
- Two-way photo sync on Android (camera-roll transfer is one-way today).
- Virtual "online only" drives on macOS and Linux; the Windows one needs
  real-hardware proof.
- An iOS app, a `.deb` package, and a public link that both lists and accepts
  uploads. SFTP and LDAP are not planned.

## Documentation

- `CLAUDE.md` (also `AGENTS.md`) — architecture invariants, the reasoning behind
  them, measured performance numbers, known gaps, and conventions for working on
  the code.
- `clients/README.md` and `clients/android/README.md` — the desktop and Android
  clients.
- `examples/` and `deploy/` — deployment recipes for Compose, Kubernetes and Helm.
- `internal/apidocs/openapi.json` — the HTTP API, served by the running server.

## Contributing and security

See [`CONTRIBUTING.md`](CONTRIBUTING.md). Report vulnerabilities privately as
described in [`SECURITY.md`](SECURITY.md), not in a public issue.

## License

FileYard is licensed under the [GNU Affero General Public License v3.0](LICENSE).
If you run a modified copy as a service for other people, you must offer them
its source. The HEIC decoder bundles libheif and libde265 (LGPL-3.0), compiled
to WebAssembly.

