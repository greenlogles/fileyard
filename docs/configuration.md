[← README](../README.md)

# Configuration

Settings are flags or environment variables; a flag wins over its variable. The
few without a variable show —. A setting that can also be changed in
Administration is read-only there while it is set here.

## Server

| Flag | Env | Default | Purpose |
|---|---|---|---|
| `--addr` | `FILEYARD_ADDR` | `:8080` | Listen address |
| `--data` | `FILEYARD_DATA` | `./data` | Holds `spaces/` and `fileyard.db` |
| `--base-url` | `FILEYARD_BASE_URL` | derived | External origin for share and invite links |
| `--db-driver` | `FILEYARD_DB_DRIVER` | `sqlite` | `sqlite` or `postgres` |
| `--db-dsn` | `FILEYARD_DB_DSN` | — | Connection string, required for Postgres |
| `--log-level` | `FILEYARD_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `--secure-cookies` | `FILEYARD_SECURE_COOKIES` | `auto` | `auto` sets `Secure` only when the request arrived over TLS, so a plain-HTTP LAN install still logs in. `true` forces it, `false` never sets it |
| `--trust-proxy` | `FILEYARD_TRUST_PROXY` | `false` | Trust `X-Forwarded-For`. **Only enable behind a proxy you control** — otherwise clients spoof their address and bypass login throttling |
| `--api-docs` | — | `auth` | Who may read the API reference: `auth` (anyone signed in), `admin` or `off` |

## First administrator and sign-in

| Flag | Env | Default | Purpose |
|---|---|---|---|
| — | `FILEYARD_ADMIN_EMAIL` / `_PASSWORD` | — | Creates the first admin, applied only while no users exist |
| — | `FILEYARD_SETUP_TOKEN` | — | Enables browser first-run setup and protects it with this one-time token (16+ characters) |
| — | `FILEYARD_SECRET_KEY` | `<data>/secret.key` | Base64 of 32 bytes. Encrypts two-factor, S3 and backup secrets. Set it only to keep the key off the data disk, and back it up |
| `--login-allow-cidrs` | `FILEYARD_LOGIN_ALLOW_CIDRS` | — | Comma-separated addresses or networks (`203.0.113.7,198.51.100.0/24`) never locked out for failed sign-ins. Shown read-only in Administration; an invalid entry stops startup |
| `--login-allow-private` | `FILEYARD_LOGIN_ALLOW_PRIVATE` | `true` | Keep the built-in private and loopback ranges on that list. Set `false` behind a proxy that does not pass the client address |
| `--personal-spaces` | `FILEYARD_PERSONAL_SPACES` | `true` | Create a personal space for each new account. Turn off when every user gets a named space through `FILEYARD_ATTACH`. Existing personal spaces are kept |
| `--audit-retention` | `FILEYARD_AUDIT_RETENTION` | `2160h` | How long audit entries stay searchable in the admin panel |
| `--audit-archive` | `FILEYARD_AUDIT_ARCHIVE` | `true` | Append expiring audit entries to `<data>/audit/*.jsonl` before removing them |

## Files and spaces

| Flag | Env | Default | Purpose |
|---|---|---|---|
| `--attach` | `FILEYARD_ATTACH` | — | Existing host folders to serve as spaces, `:`-separated. `dir/*` makes each subfolder a space, `dir` makes one. Options: `?readonly=1`, `?thumbs=0`, `?snapshots=1` (combine with `&`). New folders wait in Administration for an owner (or go to the only user). Overlapping entries, or one overlapping the data directory, stop startup. |
| `--snapshots` | `FILEYARD_SNAPSHOTS` | `off` | `zfs` shows ZFS snapshots as history and as a browsable space for every local space on a dataset with snapshots, created spaces included. See [ZFS snapshots as history](zfs-snapshots.md). |
| `--trash-retention` | `FILEYARD_TRASH_RETENTION` | `720h` | How long deleted files survive |
| `--versioning` | `FILEYARD_VERSIONING` | `false` | Keep previous copies of overwritten files (server-wide default; a space can override) |
| `--version-keep` | `FILEYARD_VERSION_KEEP` | `10` | Versions kept per file, 0 for unlimited |
| `--version-retention` | `FILEYARD_VERSION_RETENTION` | `720h` | Discard versions older than this, 0 to keep by count only |
| `--max-upload-bytes` | `FILEYARD_MAX_UPLOAD_BYTES` | `0` | Per-file cap, 0 for unlimited |
| `--public-upload-max-bytes` | `FILEYARD_PUBLIC_UPLOAD_MAX_BYTES` | `268435456` | Per-file cap for anonymous file-drop links; `0` disables this additional cap |

## Email

| Flag | Env | Default | Purpose |
|---|---|---|---|
| — | `FILEYARD_SMTP_HOST` / `_PORT` / `_USER` / `_PASS` / `_FROM` | — | Optional. Sends notification, invite, password-reset and two-factor emails. Requires `FILEYARD_BASE_URL`, so emailed links cannot be redirected by a forged `Host` header. Nothing breaks when unset — invites fall back to a link you copy yourself, and password reset is replaced by an admin-set temporary password |

SMTP is set with these variables, not from the web UI — but once it's set,
**Administration → Email** sends a one-off test message so you find out
whether it actually delivers before an invite silently goes nowhere. Every email carries an HTML and a
plain-text version, and loads nothing from the network.

## Single sign-on

| Flag | Env | Default | Purpose |
|---|---|---|---|
| `--oidc-issuer` | `FILEYARD_OIDC_ISSUER` | — | HTTPS OpenID Connect provider URL. Empty disables SSO; plaintext HTTP is refused |
| `--oidc-client-id` / `--oidc-client-secret` | `FILEYARD_OIDC_CLIENT_ID` / `_SECRET` | — | Credentials registered with the provider |
| `--oidc-name` | `FILEYARD_OIDC_NAME` | — | Name shown on the sign-in button |
| `--oidc-allow-signup` | `FILEYARD_OIDC_ALLOW_SIGNUP` | `false` | Create accounts for unknown identities. Off by default: an SSO provider is usually shared with other apps |
| `--oidc-admin-groups` | `FILEYARD_OIDC_ADMIN_GROUPS` | — | Comma-separated groups granting admin. Empty keeps admin entirely local |
| `--oidc-groups-claim` | `FILEYARD_OIDC_GROUPS_CLAIM` | `groups` | Claim that holds group membership |
| `--oidc-scopes` | `FILEYARD_OIDC_SCOPES` | `openid profile email` | Space-separated scopes to request |
| `--oidc-redirect-url` | `FILEYARD_OIDC_REDIRECT_URL` | from the base URL | Callback address, when it differs |

It can be set up in Administration instead; see [Single sign-on](accounts.md#single-sign-on).

## Indexing, thumbnails and backups

| Flag | Env | Default | Purpose |
|---|---|---|---|
| `--watch` | `FILEYARD_WATCH` | `auto` | Filesystem watcher. `auto` disables it on NFS/SMB/FUSE, where inotify misses other machines' changes |
| `--scan-on-start` | `FILEYARD_SCAN_ON_START` | `true` | Reconcile the index with disk at startup |
| `--update-check` | `FILEYARD_UPDATE_CHECK` | `true` | Ask GitHub once a day whether a newer version is out, and tell administrators. **Editable in Administration when neither is set** |
| `--rescan-interval` | `FILEYARD_RESCAN_INTERVAL` | `24h` | Full reconcile with disk, regardless of the watcher. Minimum `1m`. **Editable in Administration when neither the flag nor the variable is set** — set either one and the field becomes read-only, naming what pinned it |
| `--hash-backfill` | — | `true` | Slowly hash files that have no content hash yet, in the background |
| `--hash-backfill-pause` | — | `5s` | Wait between batches of that |
| `--hash-backfill-max-size` | — | `0` | Skip files larger than this many bytes, 0 for no limit |
| `--thumb-workers` | `FILEYARD_THUMB_WORKERS` | `min(NumCPU,4)` | Bounded: a PNG decode peaks at 48–78 MB |
| `--thumb-max-pixels` | `FILEYARD_THUMB_MAX_PIXELS` | `104857600` | Rejects decompression bombs before decoding |
| `--restic` | `FILEYARD_RESTIC` | `restic` | The [restic](https://restic.net) binary that [scheduled backups](backup.md#scheduled-backups) run, by name or path. The Docker image includes it. |

## MCP

| Flag | Env | Default | Purpose |
|---|---|---|---|
| `--mcp` | `FILEYARD_MCP` | `false` | Expose the OAuth-protected remote MCP endpoint. Requires an HTTPS base URL |
| `--mcp-workers` | `FILEYARD_MCP_WORKERS` | `min(NumCPU,2)` | Bounded document and media analysis workers |
| `--mcp-max-analyze-bytes` | `FILEYARD_MCP_MAX_ANALYZE_BYTES` | `67108864` | Skip content/format analysis above this size; `0` is unlimited |
| `--mcp-max-text-bytes` | `FILEYARD_MCP_MAX_TEXT_BYTES` | `1048576` | Maximum extracted or AI-created text per file |
| `--mcp-index-content` | `FILEYARD_MCP_INDEX_CONTENT` | `false` | Extract and index the text of every file, so MCP and web search match inside documents. Requires `--mcp` |
