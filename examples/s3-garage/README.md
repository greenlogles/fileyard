# S3-compatible storage, via Garage

Try an S3-backed space without an AWS account or a bill: this brings up
FileYard next to [Garage](https://garagehq.deuxfleurs.fr/), a self-hosted
S3-compatible object store, and gets Garage to a working state — which
`docker compose up` alone will not do for it. Garage needs a one-time
cluster layout, a bucket, and an API key before it serves anything, so:

```bash
./setup.sh
```

That generates secrets into `.env`, starts Garage, assigns it a single-node
layout, creates a bucket called `fileyard` and a key scoped to it, then starts
FileYard and prints everything you need to paste into **Administration → Spaces
→ New space → S3-compatible object storage**. Re-run it any time — it skips
whatever is already done and won't generate new secrets or a new key.

Open <http://localhost:8080>, create the admin account, and add the space
with the values `setup.sh` printed. `FILEYARD_UID`/`FILEYARD_GID` are handled the
same way as the other examples, and were written into `.env` for you.

## Why this is worth trying even for a single-node homelab

S3 spaces trade the mirrored-tree promise (`ls` your files without the app)
for the things object storage is good at: erasure-coded or replicated
durability if you later add more Garage nodes, and no local disk sized to fit
everything. Local disk remains the default and the recommendation — this
example exists so you can see what changes (no file history, no WebDAV,
periodic-scan-only pickup of outside changes — see the README's "Storing a
space on S3" section) before deciding whether it matters for your setup.

## Stopping and cleaning up

```bash
docker compose down
rm -rf data garage-data garage-meta .env
```

Everything this example wrote lives in those four paths, all inside this
directory.

## Config notes

`garage.toml` has no secrets in it — Garage takes `rpc_secret` and
`admin_token` from the `GARAGE_RPC_SECRET` / `GARAGE_ADMIN_TOKEN` environment
variables instead (`setup.sh` puts them in `.env`, which `docker compose`
loads automatically), so nothing sensitive sits in a file meant to be read.
`replication_factor = 1` is correct for exactly this single-node setup and
would need raising on a real multi-node Garage cluster.
