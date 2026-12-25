# FileYard for Android

Background camera-roll backup, full two-way folder sync, and a browser for the
spaces you can see.

The app talks to the documented HTTP API and shares no code with `clients/`
(the Go desktop client). That is deliberate: what `clients/core` is good at --
folder scanning, conflict forking, following the change journal -- cannot operate
on Android's URI-based Storage Access Framework. The Android sync engine follows
the same safety rules through `ContentResolver` without adding gomobile, an NDK
toolchain, or a second runtime to the APK.

## What it does

- **Camera-roll backup.** Every photo and video, into a space you choose, under
  WorkManager with a data-sync foreground service.
  Uploads are resumable and survive the process being killed mid-file.
- **A choice of folders for the backup.** By default the phone's own folders are
  repeated, with year and month inside: `Camera/Pictures/Telegram/2026/08/`. The
  phone's folders can be left out, and the date can be a year, a month, a day or
  nothing. After a change the app offers to move what is already on the server.
- **Browsing.** Spaces, folders, server-rendered thumbnails, and tapping a file
  saves it to Downloads.
- **ZFS snapshots.** For spaces the server attaches with `snapshots=1`:
  "Snapshots" in the drawer lists them, and the history button in a folder opens
  that folder as it was. Tap a file to save it as it was; a selection saves as
  one zip. Read-only, and untested on a device.
- **Share sheet.** "Send to FileYard" from any app puts files in `Shared/`.
- **Full folder sync.** A user-selected Android document tree maps to either a
  folder in an existing space or the root of a new space. Every file is included,
  so an Obsidian vault retains attachments, plugins, and `.obsidian` settings.
  Divergent changes are frozen and shown in the app and as a notification; the
  user can keep either copy, keep both, rename either side, or defer the choice.

## Installing

Every [release](https://github.com/greenlogles/fileyard/releases) after 0.8.0
includes `fileyard-android.apk`, for Android 10 and later. It is signed with the same key
each time, so a newer one installs over it and keeps the app's data. A debug
build from CI has a different key, and so does an install from Google Play, which
signs the app itself: uninstall either one first.

## Getting a build to test with

CI builds a debug APK on every push and attaches it to the run as an artifact
named `fileyard-android-<version>`. Download it from the GitHub Actions run and
sideload it -- that is the intended way to try an unreleased change, and it
needs no toolchain at all.

**Uninstall the previous build before installing one of these.** Each CI run
generates its own debug signing key, so Android refuses to update-install one
build over another (`INSTALL_FAILED_UPDATE_INCOMPATIBLE`). Uninstalling clears
the app's data, so you sign in again; the backup queue is rebuilt on the next
run and settles against what the server already has by name and size, so
nothing is re-uploaded. Committing a fixed debug keystore would remove the
annoyance and is the usual fix, but it puts a key file in the repository, so it
has not been done without asking.

The APK is a **debug** build: debuggable, unminified, and about 24 MB. It is
not signed for distribution; the release job publishes a separate release build.

## Building it yourself

You need a JDK 17+ and an Android SDK with platform 36 and build-tools 35;
either Android Studio or the command-line tools will do. `ANDROID_HOME` alone is
enough -- `local.properties` is only for Android Studio's convenience.

```bash
export JAVA_HOME=/path/to/jdk
export ANDROID_HOME=/path/to/android-sdk
echo "sdk.dir=$ANDROID_HOME" > local.properties

./gradlew assembleDebug     # app/build/outputs/apk/debug/app-debug.apk
./gradlew testDebugUnitTest
```

`local.properties` is machine-specific and is not committed.

`assembleRelease` produces an unsigned APK unless it is given a keystore with
`-PfileyardUploadStore` and `-PfileyardUploadStorePassword`, as CI does on a tag
from its secrets.

## Tests

`NamingTest` is pure JVM and always runs.

`ProtocolTest` talks to a **real FileYard server** and skips when one is not
configured. There is no fake server on purpose -- a hand-written fake agrees
with whatever the client misunderstands, which is exactly how the request shape
for `POST /folder` was wrong in the OpenAPI spec and in this client at the same
time, and passed.

```bash
go build -o /tmp/fileyard ./cmd/fileyard          # from the repository root
/tmp/fileyard --data /tmp/fileyard-data --addr 127.0.0.1:8099
# complete setup in a browser, then:

export FILEYARD_TEST_URL=http://127.0.0.1:8099
export FILEYARD_TEST_EMAIL=you@example.com
export FILEYARD_TEST_PASSWORD='...'
./gradlew testDebugUnitTest
```

The account must not have 2FA enabled -- the suite signs in with a password and
cannot answer a challenge. Scratch directories are deleted (to the trash) after
each test.

## Running it on an emulator

The host's `localhost` is `10.0.2.2` from inside an emulator, so a server on
`127.0.0.1:8099` is reached at `10.0.2.2:8099`. Bind the server to `0.0.0.0`,
not to loopback, or the emulator cannot see it.

## Design notes

**Sign-in goes through the browser.** A Custom Tab opens the server's own login,
so a second factor or single sign-on works without the app knowing about it, and
the browser returns a one-time code to `app.fileyard:/oauth`, which the app
trades for a token with its PKCE verifier. It works over plain HTTP. With a
certificate the phone does not trust, the browser lets you continue but the app
does not: install your certificate authority on the phone, or use `http://`.

**The server address can come from DNS** (`net/Discovery.kt`): a TXT record at
`_fileyard.<domain>`, for the domain the network hands out or the one typed. It
is only ever suggested, since any network can answer the query, and a typed
domain is looked up before anything is sent to it.

**The password form is the fallback.** It takes a password once, immediately trades it
for an app token, and forgets the session. The token is refused by the server on
every `/api/me` endpoint, so a lost phone cannot revoke the other tokens or
disable 2FA. `ProtocolTest` asserts that refusal; if it ever starts passing, the
app is shipping a credential that can lock its owner out.

The Android token explicitly requests `files:read`, `files:write`, and
`shares:write`. It cannot manage the account, users, memberships, storage, or
server settings. These scopes appear in the web token list so a lost device's
authority is visible before it is revoked.

**Cleartext HTTP and user CAs are allowed** (`res/xml/network_security_config.xml`).
A homelab server is at `http://192.168.1.x` or behind a certificate signed by the
user's own CA, and refusing either would make the app unusable on the only
network it was written for.

**Every upload is resumable, including small ones.** One code path that always
resumes beats a fast path for the case least likely to survive. The offset comes
from the server's `received` and never from what this client thinks it sent -- a
wrong offset does not fail, it writes bytes in the wrong place and publishes a
corrupt file that lists correctly.

**The camera roll is enumerated in full every run**, with the queue answering
what has already been sent. A watermark ("newest thing I have seen") is cheaper
and loses files that arrive with an older timestamp -- a photo restored from a
backup, or copied off a camera.

**Nothing is marked uploaded before the server has published it**, and a run can
be stopped at any item. The OS will stop it; that is the ordinary case.

**One backup runs at a time.** The scheduled run and "Back up now" are separate
jobs that both start when Wi-Fi returns. Side by side they shared upload
sessions, and each counted failures the other had caused.

**Already-present files are counted separately from uploaded ones.** After a
reinstall the queue is empty and every file settles by name and size without
transferring; reporting that as "backed up 4,000 items" is a confident wrong
number, and one of those teaches a user to distrust the whole screen.

**Folder-sync state stays in the app's private SQLite database**, never in the
selected vault. A new mount takes a server journal cursor and performs one full
reconciliation. Later passes pull and apply journal pages before scanning and
pushing local edits, so the server tree is not listed in full every time. The
cursor advances only after a complete page and its tracking/conflict state are
durable. If the server has pruned the cursor, the app takes a new cursor, repeats
the full reconciliation, catches up from that cursor, and only then pushes.

Remote renames carry a stable file ID and are applied as local SAF moves where
the document provider permits it. A tracked path that changed on both sides is
instead frozen as a durable conflict, and unrelated paths keep syncing.
Local deletions carry the remote etag last recorded for that path. If the server
copy was edited or renamed first, FileYard refuses the delete and records a
conflict instead of moving the newer copy to trash.
Replacement downloads are staged as sibling documents before the old document
is removed, because SAF does not expose POSIX `rename(2)`. The local document
tree is still scanned in full on each pass: SAF has no portable filesystem
change journal, and provider timestamps and move support vary.

**Long folder sync runs as foreground data-sync work.** Its notification names
the current mount, shows mount-level progress, and offers Cancel. Cancellation
is checked between journal entries and local paths; a single in-flight HTTP or
document-provider call may still need to return first. Mounts run independently:
a revoked folder grant or removed server grant pauses that mount without
preventing later mounts from running. Network/server failures request a retry,
while the mount records a readable last error for the app.

The Folder sync screen reads durable status from the private database. Each
mount shows its last successful run, running/failed state, current path and
checked count, plus a retry action scoped to that mount. Conflict notifications
deep-link to the exact durable conflict. Markdown conflicts show phone and
server previews capped at 256 KiB per copy; other files show their local tag and
server etag because a text diff would be misleading.

## Physical-device verification matrix

The automated suite proves batch isolation, retry/stop decisions, cancellation
propagation, journal durability, and protocol behavior. Release readiness also
requires the following manual matrix; unchecked rows are deliberately not
claimed as verified.

| Device/provider | OS | Initial + incremental sync | Reboot/force-stop | Permission loss | Low storage/interrupted write |
|---|---|---|---|---|---|
| Pixel / local DocumentsUI | Pending | Pending | Pending | Pending | Pending |
| Non-AOSP phone / vendor local provider | Pending | Pending | Pending | Pending | Pending |
| Supported cloud document provider | Pending | Pending | Pending | Pending | Pending |

For each row, exercise a multi-gigabyte transfer, cancel from the notification,
remove and restore the SAF grant, disconnect the network, fill destination
storage, reboot, and force-stop during a staged replacement. Existing local and
remote files must remain intact, and another configured mount must still run.

Also run each physical row with the system's largest font setting, TalkBack,
portrait and landscape rotation, and RTL developer mode. Verify every icon-only
action has a useful announcement, status/errors are announced once, controls do
not overlap, and the selected mount/conflict survives rotation.

## Known gaps

- **Background execution varies enormously between phone vendors** and is the
  most likely place this disappoints. It has not been checked across several.
- **Every sign-in mints a new app token.** Signing in repeatedly leaves stale
  tokens to clear out in the web UI.
- **HEIC and RAW thumbnails are slow to first appear.** The server generates
  them (HEIC through a WASM decoder, RAW by lifting the camera's own preview),
  and a HEIC takes about a second the first time. They are cached after that.
- **Backup is one-way and additive.** Deleting a photo on the phone leaves the
  copy on the server, which is the point, but there is no way to see or manage
  that from the app.
- **Folder sync depends on the document provider.** SAF capabilities and
  timestamp precision vary between phone vendors and cloud document providers;
  the matrix above lists what has not been checked.
- **A provider that cannot perform a remote directory move is stopped as a
  conflict.** FileYard does not emulate the move by deleting and rebuilding the
  tree, because interruption could lose data.
- **Changing the backup's folders moves only files still on the phone.** The app
  does not keep the date or phone folder of the others, so they stay where they
  are. One arrangement applies to every phone folder.
- **No list of what failed to back up.** A photo the server refuses, or the phone
  cannot read, is left out after five tries. The Backup screen counts those and
  "Back up now" tries them again, but nothing names the files yet. Outages, a
  full disk and other trouble on the server do not count as tries.
- **minSdk 29** (Android 10). Older devices are not supported at all, so that
  there is one storage model rather than two.
