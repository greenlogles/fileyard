// Package fusefs will implement the Volume interface on Linux, using FUSE.
//
// Not implemented yet. Named fusefs rather than fuse so it does not collide
// with whichever FUSE library is chosen.
//
// # Why Linux is the easiest of the three, and the one to build first
//
// FUSE has no registration, no signing, no extension bundle, and no vendor
// approval. A mount is a process and a directory. That makes it the right
// place to prove the engine: every design error in the Volume interface will
// show up here in days rather than after a week of platform ceremony, and the
// fixes carry to the other two.
//
// It is also the platform where the developer runs. A virtual drive that
// cannot be exercised locally will not get exercised.
//
// # A pass-through mount over the real folder, not a tree served from memory
//
// The first version of this note planned an in-memory tree: FUSE has no
// placeholders, so the mount would serve entries the client held in memory and
// "hydrated" would mean "in the client's own cache". Its own stated cost was
// that nothing survives the client stopping -- the folder is empty whenever
// the mount is gone, and every downloaded file goes with it.
//
// OpenCloud's openVFS (github.com/opencloud-eu/openvfs, used by their desktop
// client's vfs_openvfs plugin) takes the other road, and it is the better one:
// the mount sits *on top of the synced folder itself* and passes every call
// through to the real files underneath. So:
//
//   - A hydrated file is an ordinary file in an ordinary directory, before,
//     during and after the mount. Uninstalling the client leaves the user's
//     downloaded files exactly where they were -- the same property Windows
//     placeholders have, and the one the in-memory design gave up.
//   - A dehydrated file is a real, zero-byte file carrying an extended
//     attribute (below) that records its real size and server identity. The
//     mount reports the recorded size, so `ls` and every application see the
//     true size; on the bare folder it is visibly empty rather than
//     plausibly-sized and full of zeros. Sparse files were considered and
//     rejected for exactly that reason: a sparse placeholder read without the
//     mount returns zeros of the right length, which an editor or a backup
//     would take as content.
//   - The local tree is the placeholder store. The state file outside the
//     folder (as for cfapi and diskfs) stays the record of ids and etags; the
//     xattr only says "this file's bytes are not here" so the mount can answer
//     without consulting the client.
//
// # The backing directory is reached through a descriptor opened before mount
//
// Mounting over the folder hides it from every path-based lookup, including
// this process's own: `open("<folder>/a.txt")` after the mount goes through
// FUSE, back into this process, and on a dehydrated file that is a request
// waiting on itself. So the backend opens the folder with O_PATH|O_DIRECTORY
// *before* mounting and performs every backing operation with the *at
// syscalls (openat, renameat, fgetxattr...) relative to that descriptor.
//
// That is also the whole answer to the self-hydration deadlock OpenCloud
// guards against on Windows (cfapiwrapper.cpp refuses FETCH_DATA from its own
// PID): this client's reads never enter the mount, so they never ask for
// hydration. It makes one rule load-bearing -- **no code in the client may
// touch a mounted folder by path**. OpenLocal, hashing, Reconcile and the
// shell socket's status checks must all go through the descriptor.
//
// Unverified: whether go-fuse's loopback node (fs.NewLoopbackRoot) can work
// from a descriptor rather than a path. It is built around a root *path*,
// which here would recurse into the mount. Expect to write a small node type
// on golang.org/x/sys/unix instead; check before assuming either way.
//
// # Hydration, pinning, and local changes
//
//   - Hydration happens on open, whole-file, matching cfapi's
//     CF_HYDRATION_POLICY_FULL. The Fetcher writes into a staging file under
//     the backing descriptor's own hidden staging directory (same filesystem),
//     fsync, renameat over the placeholder, then the xattr is cleared --
//     the repo's temp-file-plus-rename invariant, applied client-side. An open
//     with O_TRUNC needs no download at all.
//     Partial hydration (serving read ranges without materializing the file)
//     is possible on FUSE and not on the other platforms; it is deliberately
//     left out of the first version because a half-present file needs a
//     second state everywhere a whole one is assumed.
//   - Pin state lives in the xattr too, as openVFS does, so it survives a
//     restart and the shell socket can answer from the file alone.
//     Dehydration truncates through the descriptor and sets the xattr; it is
//     refused for a pinned file and for one this mount currently has open.
//   - Local edits arrive as FUSE write/rename/unlink calls and are published
//     on LocalChanges, the same shape as cfapi's NOTIFY_*_COMPLETION handlers.
//     Edits made while the mount was down went straight to the folder and
//     produced no call, so the backend also implements vfs.LocalReconciler and
//     walks the backing tree at start. A zero-byte file whose xattr marks it
//     dehydrated is never a local edit -- uploading it would replace the
//     server's copy with nothing.
//
// # What the user must be told
//
//   - Anything that reads the whole tree through the mount -- a backup tool,
//     `grep -r`, an indexer -- hydrates the whole tree. This is equally true on
//     Windows; there is no way to tell a backup from a user opening files.
//   - With the client stopped, dehydrated files are zero-byte files. Removing
//     a virtual mount (the daemon's releaseVirtualMount path) must therefore
//     delete those placeholders, and only those -- identified by the xattr and
//     a zero backing size -- so the user is not left with a folder of empty
//     files that look like data loss. Hydrated files are left untouched.
//   - Extended attributes must work on the folder's filesystem. ext4, btrfs
//     and xfs support user xattrs; FAT/exFAT do not, and NFS only from v4.2.
//     Probe at Start (set and read one on the backing directory) and report
//     the mount as unavailable with that reason, offering ModeSync instead.
//
// # Library: github.com/hanwen/go-fuse/v2
//
// Chosen over bazil.org/fuse on maintenance, not on features. go-fuse was
// released within the last month; bazil's last commit was January 2023, and
// rclone -- which still uses it by default -- has had an open issue calling it
// dead since 2022.
//
// The decisive property is that **both are pure Go**. There is no cgo here, so
// the Linux client keeps the static-binary guarantee the server has, and cross
// compiles the same way. That was the open question and the answer is the good
// one: cgo is a macOS problem only, not a Linux one.
//
// The mount runs inside fileyard-sync, not as a separate binary the way
// openVFS is. openVFS is a C++ FUSE daemon serving a Qt client and so needs a
// socket between them; here the Fetcher is a function call. If the client
// crashes the mount dies with it, which openVFS's design does not avoid
// either -- its FUSE process blocks waiting for a client that is gone.
//
// # Decisions to make before writing code
//
//   - Whether the mount works unprivileged, and what a container needs. Some
//     users will run this in a container and be told by the kernel, not by us,
//     that it cannot work -- so detect and explain it instead.
//
//     What is known: FUSE traditionally needs root or the setuid fusermount
//     helper, but since kernel 4.18 an unprivileged user can mount within their
//     own user and mount namespace. In Docker the working pattern is
//     `--cap-add SYS_ADMIN --device /dev/fuse`. /etc/fuse.conf's
//     `user_allow_other` gates only the `allow_other` option, which is a
//     narrower thing than mounting and is not needed for a single-user mount.
//     openVFS checks for /dev/fuse and a fusermount3 executable before
//     offering the mode; do the same.
//
//   - How the mount is supervised. A systemd user service is the obvious
//     answer, and it must handle the mount outliving the process after a crash,
//     which leaves a directory that returns ENOTCONN until it is unmounted.
//     openVFS's client finds its stale mounts in /proc/self/mountinfo by
//     filesystem type and lazily unmounts them (`fusermount -zu`) before
//     mounting again; the same check belongs in Start.
package fusefs
