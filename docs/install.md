[← README](../README.md)

# Installing and updating

## Running from the published image

`docker-compose.yaml` pulls a prebuilt image and compiles nothing, so the host
needs neither Go nor Node:

```bash
docker compose up -d
```

For a take-and-run setup with a bind-mounted data folder instead of a named
volume, or to try Postgres or an S3-backed space without configuring anything
by hand first, see [`examples/`](../examples/).

Images are published to `ghcr.io/greenlogles/fileyard` for `linux/amd64`
and `linux/arm64`. `:latest` is the newest release. To decide yourself when
to update, pin a version:

```bash
FILEYARD_TAG=0.11.0 docker compose up -d
```

Available tags: `latest`, a released `X.Y.Z`, `main` for unreleased code, and
`sha-<commit>` for any build. Prebuilt binaries for linux, macOS and Windows, with a `SHA256SUMS` file,
are attached to each [GitHub release](https://github.com/greenlogles/fileyard/releases).

## Updating

FileYard asks GitHub once a day whether a newer version is out and tells
administrators in the app. It sends nothing about your server, but GitHub sees
its IP address. Turn it off under **Administration → Updates**, or with
`FILEYARD_UPDATE_CHECK=false`. FileYard never updates itself.

Set the new version, then `docker compose pull && docker compose up -d`.

Database changes are applied at startup and only go forward. Before the first
one, FileYard copies its SQLite database to `fileyard.db.schema-<number>`
beside it and keeps the two newest copies. Without room for the copy it does
not start and changes nothing, so the previous version still works.

**On Postgres no copy is made.** Run `pg_dump` before updating.

These copies are for undoing an update, not a replacement for
[backups](backup.md): they sit on the same disk.

### Going back a version

FileYard does not start on a database that a newer version has changed. To go
back:

1. Stop FileYard.
2. Move `fileyard.db`, `fileyard.db-wal` and `fileyard.db-shm` out of the data
   folder.
3. Rename the copy the error message names to `fileyard.db`.
4. Start the older version.

Anything changed in the database since the update is lost: accounts, sharing,
spaces, settings. Files on disk are not touched. Versions up to 0.10.0 do not
have this check and start on a newer database anyway, so do step 2 and 3 before
going back to one of them.

## Running on Kubernetes

[`deploy/kubernetes/`](../deploy/kubernetes/) has kustomize manifests for the same
image: one replica, a PersistentVolumeClaim for `/data`, a Service, and an
optional Ingress and NetworkPolicy.

```bash
cp deploy/kubernetes/secret.env.example deploy/kubernetes/secret.env  # then edit
kubectl apply -k deploy/kubernetes
```

Read its README before exposing it: behind an ingress, the login throttle needs
`FILEYARD_TRUST_PROXY` plus the NetworkPolicy, or
`FILEYARD_LOGIN_ALLOW_PRIVATE=false`.

Or with Helm, from [`deploy/helm/fileyard/`](../deploy/helm/fileyard/):

```bash
helm install fileyard deploy/helm/fileyard -n fileyard --create-namespace \
  --set secret.env.FILEYARD_ADMIN_EMAIL=admin@example.com \
  --set secret.env.FILEYARD_ADMIN_PASSWORD='change-me'
```

Settings go under `config:` in a values file; see the chart's README for
Ingress, an existing Secret, and publishing the chart to a registry.

## Running as the right user

The container never runs as root. It defaults to uid/gid 1000, which matches the
first login account on most Linux systems.

If you bind-mount a host directory, its files must be readable and writable by
that id — otherwise folders look empty and uploads fail. Two ways to change it:

```yaml
# Docker's own mechanism, and the better one: never starts as root at all.
user: "1001:1001"
```

```yaml
# For when the mounted directory's ownership cannot be changed on the host.
user: "0:0"
environment:
  PUID: 1001
  PGID: 1001
```

With `PUID`/`PGID` the entrypoint adopts those ids and drops privileges before
starting the server, so the server itself is still not root. Use one mechanism
or the other, not both. Find your ids with `id -u && id -g`.

**Administration → Storage check** verifies this: it reports the uid the server
runs as, whether every space is readable and writable, whether atomic writes
work, and free space — naming the exact paths it cannot reach. It is the fastest
way to diagnose a folder that looks empty.

## Choosing a database

SQLite is the default and is genuinely the better choice for a single-node
homelab: no extra process, no tuning, and the whole database is one file you can
copy. Postgres is supported for people who already run one.

```bash
FILEYARD_DB_DRIVER=postgres \
FILEYARD_DB_DSN='postgres://fileyard:fileyard@localhost:5432/fileyard?sslmode=disable' \
  fileyard --data /srv/files
```

Both backends run the same test suite, so the schemas do not drift. The
connection pool is deliberately small (4–16) — a homelab box runs many things,
and each Postgres connection costs a backend process.

Search differs slightly under the hood: SQLite uses FTS5, Postgres uses a
trigram index over an accent-folded column. Folding happens in Go, so no
`unaccent` extension is needed; `pg_trgm` is created by the migration and ships
with the standard contrib set.

To switch later, see [Moving between SQLite and Postgres](backup.md#moving-between-sqlite-and-postgres).

## Behind a reverse proxy

Behind a reverse proxy, set `--base-url` so share links are correct, and do not
buffer or impose a request timeout on `/mcp`, `/api/spaces/*/zip`, or file
downloads — streaming MCP responses and large transfers are legitimately
long-lived. Preserve the original `Host` header (the normal proxy default), as
MCP rejects requests for an origin other than the configured base URL.

Set `FILEYARD_TRUST_PROXY=true` only behind a proxy you control; see
[Sign-in protection](accounts.md#sign-in-protection).

### Cloudflare

Prefer a Cloudflare Tunnel over exposing port 8080 to the internet. If
`cloudflared` runs on the Docker host, bind FileYard's published port to loopback:

```yaml
ports:
  - "127.0.0.1:8080:8080"
```

If `cloudflared` runs in the same Compose project, remove `ports:` entirely and
point the tunnel at `http://fileyard:8080` on their private Docker network. In
either layout, set `FILEYARD_BASE_URL=https://files.example.com` and
`FILEYARD_TRUST_PROXY=true`; the latter makes login throttles and audit entries
use the visitor address Cloudflare forwarded instead of the `cloudflared`
process address. Enable it only while the origin is reachable exclusively
through the tunnel. Do not add a Cloudflare “Cache Everything” rule for FileYard;
API and WebDAV responses send private/no-store cache controls as a second line
of defence.

For a fresh internet-facing install, either bootstrap with
`FILEYARD_ADMIN_EMAIL` and `FILEYARD_ADMIN_PASSWORD`, or set a long random
`FILEYARD_SETUP_TOKEN` only until the first administrator is created. Browser
setup is disabled when neither option is configured. Cloudflare Access is a
useful additional gate when every user belongs to the same Access policy, but
it is not a replacement for FileYard accounts and will also gate public share
links unless those paths are explicitly bypassed.
