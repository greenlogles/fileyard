[← README](../README.md)

# WebDAV, desktop and Android

## Mounting over WebDAV

```
Server URL:  https://your-host/dav/
Username:    your@email.address
Password:    an app token from Settings (not your account password)
```

Works with Finder, Windows "Map network drive" and rclone. The iPhone's Files app
has no WebDAV of its own; it needs an app that adds it.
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
(see [Limitations](limitations.md)). The settings page ships a "Free up space" control for a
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
public Play Store listing yet (see [`clients/android/README.md`](../clients/android/README.md)).

### Finding the server through DNS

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

### iOS

Neither client exists on iOS. Use the web UI, or WebDAV as above. Mimicking an existing sync protocol such as
Nextcloud's was rejected: it is a large surface that is not a stable contract.
See [`CLAUDE.md`](../CLAUDE.md), "Why these clients, and not others".
