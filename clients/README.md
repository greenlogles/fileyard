# Dormer clients

## Console sync

`dormer-cli` runs bidirectional sync without a tray or browser UI. An app token
created in the server's account settings is the only long-lived credential it
accepts.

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
