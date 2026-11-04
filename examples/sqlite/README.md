# SQLite (default)

The setup to start with unless you have a reason not to: no extra services,
no tuning, and the whole database is one file you can copy.

```bash
mkdir -p data
export FILEYARD_UID=$(id -u) FILEYARD_GID=$(id -g)
docker compose up -d
```

The `mkdir` matters: if `./data` does not exist yet, Docker creates the bind
mount itself, owned by root, and the container -- running as you, not root --
can't write to it. Creating it yourself first means it's already yours.

Open <http://localhost:8080> and create the admin account. Your files land
in `./data/spaces/`, readable and writable as you, right next to this file.

## Stopping and cleaning up

```bash
docker compose down       # stop the container, keep ./data
rm -rf data                # or throw everything away and start over
```
