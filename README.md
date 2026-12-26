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
thing well rather than twenty things passably. Website: <https://fileyard.app>

**What you see is what is on disk.** FileYard serves your existing folders as
they are. The tree in the web UI is the tree in the data directory: same
names, same nesting, ordinary files. Nothing is chunked, renamed or hidden in
a blob store. That makes it easy to share the same folders over SMB, NFS, SFTP
or anything else that reads a filesystem directly, and changes made that way
show up in the app. The database holds accounts, sharing and an index of the
files, never the files themselves.

<p align="center">
  <img src="docs/screenshots/grid.png" alt="A photo folder in grid view, with thumbnails" width="49%">
  <img src="docs/screenshots/list.png" alt="A personal space in list view" width="49%">
</p>
<p align="center">
  <img src="docs/screenshots/share.png" alt="Sharing a folder with people or by public link" width="70%">
</p>

## Quick start

```bash
curl -O https://raw.githubusercontent.com/greenlogles/fileyard/main/docker-compose.yaml
FILEYARD_ADMIN_EMAIL=you@example.com FILEYARD_ADMIN_PASSWORD='change-me' docker compose up -d
```

Open <http://localhost:8080> and sign in. For a server you rely on, pin a
version instead of `latest`, and set up a [backup](docs/backup.md):
[Installing and updating](docs/install.md) covers both, plus Kubernetes, Helm and
running behind a proxy. [`examples/`](examples/) has ready-made Compose setups.

Without Docker, take a binary from the
[releases](https://github.com/greenlogles/fileyard/releases) and run
`./fileyard --data /srv/files --addr :8080` with the same two variables.

## Features

**Files**
- Serves [folders you already have](docs/storage.md) without copying or importing
  them: `FILEYARD_ATTACH=/tank/photos/*` turns each subfolder into a space.
- Changes made over SMB, rsync or a shell show up in the app, usually within
  seconds.
- Resumable uploads in 8 MB pieces, so large files pass Cloudflare's 100 MB limit.
- Previews for images (HEIC and camera RAW included), video, audio, PDF and text,
  and an editor for Markdown and text files.
- Search by name and path; inside documents too, if you turn that on.
- Trash, optional [file history](docs/storage.md#file-history), and
  [ZFS snapshots](docs/zfs-snapshots.md) shown as history.
- Local disk or [S3-compatible storage](docs/storage.md#storing-a-space-on-s3),
  chosen per space.

**People**
- Viewer, editor and manager roles per space or folder.
- Public links with a password, expiry and download limit, and upload-only links.
- [Passkeys, two-factor and single sign-on](docs/accounts.md) with any OpenID
  Connect provider, invites, storage quotas and an audit log.

**Devices and backup**
- [WebDAV, desktop sync and an Android app](docs/clients.md) with photo backup and
  folder sync.
- [Scheduled encrypted backups](docs/backup.md) through restic, to cloud storage or
  to a friend's FileYard.
- [An MCP endpoint](docs/mcp.md) for Claude and ChatGPT, off by default.

**Not there:** video transcoding, an iOS app, a full "online only" drive, and
some smaller things listed in [Limitations and roadmap](docs/limitations.md).

## Documentation

| | |
|---|---|
| [Installing and updating](docs/install.md) | Docker, Kubernetes, Helm, file ownership, Postgres, reverse proxy, Cloudflare |
| [Configuration](docs/configuration.md) | Every setting |
| [Accounts and sign-in](docs/accounts.md) | Invites, two-factor, passkeys, single sign-on, lockouts, quotas |
| [Storage](docs/storage.md) | Layout on disk, existing folders, file history, S3 |
| [ZFS snapshots](docs/zfs-snapshots.md) | Showing snapshots as file history |
| [Backup and restore](docs/backup.md) | Scheduled backups, buddy backup, your own tools, moving databases |
| [WebDAV, desktop and Android](docs/clients.md) | Connecting devices, finding the server through DNS |
| [MCP](docs/mcp.md) | Claude and ChatGPT |
| [Limitations and roadmap](docs/limitations.md) | What does not work yet |

The running server also documents its HTTP API. [`CLAUDE.md`](CLAUDE.md) explains
the architecture and the reasons behind it.

## Contributing and security

See [`CONTRIBUTING.md`](CONTRIBUTING.md) for building and testing. Report
vulnerabilities privately, as described in [`SECURITY.md`](SECURITY.md).

## License

FileYard is licensed under the [GNU Affero General Public License v3.0](LICENSE).
If you run a modified copy as a service for other people, you must offer them
its source. The HEIC decoder bundles libheif and libde265 (LGPL-3.0), compiled
to WebAssembly.
