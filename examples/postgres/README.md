# Postgres

For people who already run Postgres, or want the file index in it from the
start rather than migrating later. Your files still live as plain files under
`./data/spaces/` either way — only the index moves.

```bash
mkdir -p data
export FILEYARD_UID=$(id -u) FILEYARD_GID=$(id -g)
docker compose up -d
```

The `mkdir` matters: if `./data` does not exist yet, Docker creates the bind
mount itself, owned by root, and the container -- running as you, not root --
can't write to it.

Open <http://localhost:8080> and create the admin account. Postgres's own
data lives in a named Docker volume (`postgres-data`), not a bind mount —
unlike `./data/spaces`, nothing outside Postgres is meant to read those files
directly.

## Stopping and cleaning up

```bash
docker compose down                # stop both containers, keep everything
docker compose down -v             # also delete the Postgres volume
rm -rf data                        # and your files, if you're done for good
```
