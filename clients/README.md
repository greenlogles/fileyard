# FileYard clients

## Windows desktop app

On Windows, `fileyard-sync` is a desktop app: launch it to open the native
settings and troubleshooting window, while the sync engine keeps running from
the notification area after that window closes. The window is built from native
Windows controls; it does not use a browser, WebView2, or a Visual C++ runtime.
It talks only to the client's existing loopback-only control listener.

The tray's **Settings** action opens the same window. Its Recent activity panel
is the first place to look for virtual-drive hydration or stale-registration
errors. The `--desktop-ui` switch is internal; use the ordinary executable.

## File manager integration (Linux)

On Linux and macOS, `fileyard-sync` listens on a Unix socket for file-manager
extensions: `$XDG_RUNTIME_DIR/fileyard-sync/socket`, or `socket` in the config
directory when the session has no runtime directory. The protocol is one JSON
object per line, documented in `shellsock/shellsock.go`. The socket is mode
0600 in a 0700 directory and carries no credentials.

For GNOME Files, install your distribution's nautilus-python package
(`python3-nautilus` on Debian/Ubuntu), then:

```sh
mkdir -p ~/.local/share/nautilus-python/extensions
cp shell/nautilus/fileyard_sync.py ~/.local/share/nautilus-python/extensions/
nautilus -q
```

Files in a synced folder get an emblem (synced, pending upload, or excluded
from sync), and a **FileYard** context menu offers **Sync now**. **Always keep
on this device** and **Free up space** appear only for a mount whose backend can
pin, so they do not appear for an ordinary synced folder, where every file is
already local. A folder's emblem reflects the folder alone, not what is inside
it.

## Console sync

`fileyard-cli` runs bidirectional sync without a tray or browser UI. An app token
created in the server's account settings is the only long-lived credential it
accepts.

The desktop client signs in through the system browser: the server's own login
page handles the password, second factor or single sign-on, and the client
receives a token over a loopback redirect protected by PKCE. That token is
scoped to file reads, file writes, and public-link management. It has no account, membership, or administration
authority. A manually created read-only token can browse but cannot run a
bidirectional mount.

List the spaces available to that token to find their IDs:

```sh
fileyard-cli spaces --server https://files.example.test --token fyd_...
```

This prints each space's ID, name, and role. Add `--json` for machine-readable
output. Server and token can come from the environment or config described
below, so with those set the command is simply `fileyard-cli spaces`.

```sh
fileyard-cli --server https://files.example.test --token fyd_... \
  --space SPACE_ID --local-path /srv/files
```

The equivalent environment variables are `FILEYARD_SERVER`, `FILEYARD_TOKEN`,
`FILEYARD_SPACE`, `FILEYARD_LOCAL_PATH`, `FILEYARD_REMOTE_PATH`,
`FILEYARD_STATE_DIR`, and `FILEYARD_POLL_INTERVAL`. Flags take precedence over
environment variables. Keep tokens out of shell history by preferring
`FILEYARD_TOKEN` or an owner-readable config file.

An optional JSON config can provide the same values:

```json
{
  "serverUrl": "https://files.example.test",
  "token": "fyd_...",
  "spaceId": "SPACE_ID",
  "remotePath": "Photos",
  "localPath": "/srv/photos",
  "stateDir": "/var/lib/fileyard-cli/photos",
  "pollInterval": "30s"
}
```

Pass it with `--config /etc/fileyard-cli.json` or `FILEYARD_CONFIG`. Precedence is
flags, then environment, then config. Sync runs continuously until interrupted;
`--once` exits after the first successful pull-and-push cycle.

Cursor and file tracking data are stored outside the synced folder. By default
the CLI uses the platform config directory; set `--state-dir` for containers or
service accounts so restarts resume from the prior cursor.

## Android folder sync

The native Android app maps a Storage Access Framework document tree to a space
or subfolder. Its first pass performs a full reconciliation; later passes apply
the server change journal before scanning and pushing local edits. Cursors and
stable file IDs live in the app-private database, not in the selected folder.
Both Android and desktop sync send the last observed etag when deleting a
tracked path; a newer server edit or rename is a 412 conflict and is preserved.
See [`android/README.md`](android/README.md) for setup, conflict behavior, tests,
and the current physical-device limitations.
