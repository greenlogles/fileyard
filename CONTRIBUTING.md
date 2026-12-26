# Contributing to FileYard

Thanks for looking. FileYard is a fast, self-hosted file server; the most
useful contributions keep it that way.

## Before you start

- **Read [`CLAUDE.md`](CLAUDE.md).** Despite the name, it is the architecture
  document for humans too: the invariants that, if broken, cause data loss
  rather than bugs (disk is the source of truth, every write is temp-file +
  `rename(2)`, every client path goes through `vfs.CleanPath`, `.yf/` is
  invisible). A pull request that breaks one will be asked to change, however
  good the rest of it is.
- **Open an issue before a large change**, especially a new feature. The
  "Out of scope" list in `CLAUDE.md` (transcoding, collaborative editing,
  comments, activity feeds, tags, chat, plugins, anything needing Redis or a
  worker process) is deliberate; drifting toward Nextcloud is the failure mode
  this project exists to avoid.
- Bug fixes, tests for untested paths, and reports from real hardware
  (the Windows virtual drive, RAW formats listed under "Known gaps", Android
  vendors) are always welcome.

## Building and testing

```bash
docker compose -f docker-compose.test.yaml up --build              # run it
docker compose -f docker-compose.test.yaml --profile tools run --rm test
make build      # local binary with the UI embedded (needs Go 1.26.11+ and Node 24)
make test       # go test ./...
cd web && npm run dev   # UI with hot reload, proxying to :8080
```

`make web` copies the Vite output into `internal/webui/dist`, which is what
`embed.FS` reads. Building Go without that step embeds a stale UI.
`make release` cross-compiles the server into `dist/`.

A schema change must come with a migration in **both**
`internal/db/migrations/sqlite/` and `internal/db/migrations/postgres/`, and the
suite must pass against Postgres as well as SQLite:

```bash
docker run -d --name pg -e POSTGRES_PASSWORD=fileyard -e POSTGRES_USER=fileyard \
  -e POSTGRES_DB=fileyard -p 55432:5432 postgres:17-alpine
FILEYARD_TEST_POSTGRES_DSN='postgres://fileyard:fileyard@127.0.0.1:55432/fileyard?sslmode=disable' \
  go test ./...
```

The desktop clients are a separate Go module in `clients/` (`make
release-clients`); the Android app in `clients/android/` builds with Gradle and
has its own README.

### CI

CI is `.github/workflows/build.yaml`. It runs the suite against SQLite,
Postgres and a real S3 server, cross-compiles the server and desktop clients,
builds a debug Android APK, and pushes the multi-arch image to
`ghcr.io/greenlogles/fileyard` with the built-in `GITHUB_TOKEN` -- no secrets to
configure. A `v*` tag also publishes a GitHub release with the binaries.

To release, first set `appVersion` in `deploy/helm/fileyard/Chart.yaml` to the
new version (and bump the chart's own `version`), merge that, then tag the
merge commit. CI refuses a tag the chart does not match. The `latest` image is
the newest release; `main` is the tip of `main`.

`.gitea/workflows/build.yaml` is the same pipeline for a self-hosted Gitea
mirror. It needs a `REGISTRY` repository variable and the `REGISTRY_USERNAME` /
`REGISTRY_TOKEN` secrets (a token with the `write:package` scope).

## Pull requests

- Keep the diff small and on one topic. Refactors go in their own PR.
- Match the surrounding code. Errors wrap with `%w` and context, handlers stay
  thin, SQL lives in the package that owns the table, tests are table-driven and
  use `t.TempDir()`.
- Comments explain *why* when it is not obvious, not *what*.
- New API routes are added to `tokenScopeFor` in `internal/httpapi/server.go`;
  anything documented in `internal/apidocs/openapi.json` must be a route the
  router really serves.
- If a feature is partial or untested on real hardware, say so in the PR and in
  "Known gaps". Do not describe it as working.
- Commit messages: a short `area: what changed` subject, and a body that says
  why.

## License

FileYard is licensed under the [GNU Affero General Public License v3.0](LICENSE).
By submitting a contribution you agree that it is licensed under the same terms.

## Security issues

Do not open a public issue for a vulnerability. See [`SECURITY.md`](SECURITY.md).
