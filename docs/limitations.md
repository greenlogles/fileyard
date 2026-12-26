[← README](../README.md)

# Limitations and roadmap

Stated plainly so nothing here is a surprise:

| Not built | Notes |
|---|---|
| **Video transcoding** | Direct play only: H.264/AAC in MP4, VP9/Opus in WebM. An MKV with DTS audio will download but not play. |
| **AVIF thumbnails** | The WASM decoder handles HEIC (HEVC), not AVIF (AV1). Browsers render AVIF natively, so it previews but has no grid tile. |
| **A virtual "online only" drive** | Implemented for Windows (Cloud Filter API, `clients/vfs/cfapi`) but not yet proven on real hardware beyond the sync-root registration and placeholder-creation round trip — local-edit detection, dehydration, and pinning are written but unverified. macOS File Provider and Linux FUSE mounts are still design notes, not code. `ModeSync` (a real folder kept in sync both directions) works on all three platforms today. |
| **WebDAV for a folder grant, or for an S3 space** | WebDAV exposes whole spaces you're a member of; a folder shared with you shows up in the web UI, not `/dav/`. S3 spaces don't mount over WebDAV at all — see [Storing a space on S3](storage.md#storing-a-space-on-s3). |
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

## Roadmap

Not built, and not promised. The full list with design notes is in [`CLAUDE.md`](../CLAUDE.md)
under "Known gaps".

- Manual verification: screen-reader and TalkBack passes, and Android folder sync
  on devices from more than one vendor.
- Restic repository detection for attached folders.
- Two-way photo sync on Android (camera-roll transfer is one-way today).
- Virtual "online only" drives on macOS and Linux; the Windows one needs
  real-hardware proof.
- An iOS app, a `.deb` package, and a public link that both lists and accepts
  uploads. SFTP and LDAP are not planned.
