[← README](../README.md)

# ZFS snapshots as history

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
