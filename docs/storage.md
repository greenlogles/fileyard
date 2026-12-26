[← README](../README.md)

# Storage

## On-disk layout

```
/data
├── fileyard.db                        accounts, sharing and the file index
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

If the database is lost, the files are still there and the file index is rebuilt
by scanning, but accounts, spaces, members and links are not. FileYard then
ignores the folders in `spaces/` until a space with that exact folder name is
created. So [back up](backup.md) the database along with the files.

### Changes made outside FileYard

Files added or changed over SMB, rsync or a shell are noticed by a filesystem
watcher, usually within seconds. On network storage (NFS, SMB, sshfs) the watcher
turns itself off, because it would miss changes made by other machines. There, and
as a safety net everywhere, a scan finds them: at startup, every 24 hours
(`FILEYARD_RESCAN_INTERVAL`), and when you press **Rescan**.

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

For history from ZFS, see [ZFS snapshots as history](zfs-snapshots.md).

## When the disk fills up

A full disk would stop more than uploads: the database could not record a
sign-in or a deletion, so nobody could make room. FileYard therefore stops
writing early.

- **Low** — under 10 GB free (or 10% on a disk smaller than 100 GB):
  administrators get a notification, by email too when SMTP is configured, and
  Administration shows a warning.
- **Full** — under 512 MB free (or 5% on a disk smaller than 10 GB): uploads
  and copies are refused with a message that says why. Signing in, downloading
  and deleting keep working. Previews still show but are not kept.

Every disk that holds a writable space is checked, not only `/data`. FileYard
cannot stop other programs from using up the rest of the disk. If that happens,
free some space on the host.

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
