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
// # The model fits, with one asymmetry
//
// FUSE hands the provider ordinary read syscalls with an offset and a length,
// which is exactly vfs.Fetcher. Partial hydration is free here -- opening a
// large video streams from the first byte with no special support -- where on
// the other platforms it is a question to be answered.
//
// The asymmetry is the opposite one: FUSE has no placeholders. There is no
// on-disk entry that the operating system will hydrate later, because there is
// no on-disk entry at all. The tree is served from memory, and "hydrated" means
// "in this client's own cache". So:
//
//   - CreatePlaceholder and friends update the in-memory tree, and the mount
//     serves from it.
//   - Dehydration is cache eviction, which this backend controls entirely
//     rather than deferring to the OS.
//   - Nothing survives the client being uninstalled. On Windows and macOS a
//     hydrated file remains an ordinary file; here the directory becomes empty
//     when the mount goes. That must be said plainly in the UI. It is also the
//     strongest argument for offering ModeSync alongside ModeVirtual.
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
//
//   - How the mount is supervised. A systemd user service is the obvious
//     answer, and it must handle the mount outliving the process after a crash,
//     which leaves a directory that returns errors until it is unmounted.
package fusefs
