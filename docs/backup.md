[← README](../README.md)

# Backup and restore

There are two ways, and they can be combined: scheduled backups set up in the
browser, or any tool you already use on the files directly.

## Scheduled backups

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
  in FileYard and, if [email](configuration.md#email) is set up, by email. The email can be
  turned off for each backup in its settings. While it keeps failing they are
  told again once a week. A run started by hand sends nothing.
- **Upload speed** counts what the destination has acknowledged, not files read:
  most of a later backup is unchanged and never sent. It is measured on Linux
  only.
- Times are the server's. In Docker that is UTC unless you set `TZ`.

What is not covered: spaces on S3 storage, trash, and earlier file versions.

## Restoring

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

## Buddy backup

Two people with a FileYard each can hold each other's backup. On the receiving
server:

1. **Administration > Backups stored here > Make room for a friend.** Set how
   much space it may use, and the address your friend reaches this server at.
   With [Tailscale](https://tailscale.com) that is the tailnet name, and no port
   has to be opened to the internet. [`examples/tailscale`](../examples/tailscale/) is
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

## Your own tools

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
