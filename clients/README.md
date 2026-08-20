# Dormer clients

## Windows desktop app

On Windows, `dormer-sync` is a desktop app: launch it to open the native
settings and troubleshooting window, while the sync engine keeps running from
the notification area after that window closes. The window uses the Windows
WebView2 runtime (normally already present on Windows 10/11) only to render the
same locally authenticated settings UI. It uses the existing loopback-only
control listener and does not send settings through an external browser.

The tray's **Settings** action opens the same window. Its Recent activity panel
is the first place to look for virtual-drive hydration or stale-registration
errors. The `--desktop-ui` switch is internal; use the ordinary executable.

## Console sync

`dormer-cli` runs bidirectional sync without a tray or browser UI. An app token
created in the server's account settings is the only long-lived credential it
accepts.

Password sign-in creates a client token scoped to file reads, file writes, and
public-link management. It has no account, membership, or administration
authority. A manually created read-only token can browse but cannot run a
bidirectional mount.

List the spaces available to that token to find their IDs:

```sh
dormer-cli spaces --server https://files.example.test --token dmr_...
```

This prints each space's ID, name, and role. Add `--json` for machine-readable
output. Server and token can come from the environment or config described
below, so with those set the command is simply `dormer-cli spaces`.

```sh
dormer-cli --server https://files.example.test --token dmr_... \
  --space SPACE_ID --local-path /srv/files
```

The equivalent environment variables are `DORMER_SERVER`, `DORMER_TOKEN`,
`DORMER_SPACE`, `DORMER_LOCAL_PATH`, `DORMER_REMOTE_PATH`,
`DORMER_STATE_DIR`, and `DORMER_POLL_INTERVAL`. Flags take precedence over
environment variables. Keep tokens out of shell history by preferring
`DORMER_TOKEN` or an owner-readable config file.

An optional JSON config can provide the same values:

```json
{
  "serverUrl": "https://files.example.test",
  "token": "dmr_...",
  "spaceId": "SPACE_ID",
  "remotePath": "Photos",
  "localPath": "/srv/photos",
  "stateDir": "/var/lib/dormer-cli/photos",
  "pollInterval": "30s"
}
```

Pass it with `--config /etc/dormer-cli.json` or `DORMER_CONFIG`. Precedence is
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
