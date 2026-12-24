# Deployment examples

Take-and-run setups: one per storage backend, one for reaching the server over
Tailscale, and one with single sign-on. Each is self-contained — copy the directory, run the commands
its README shows, and you have a working server. Only the Tailscale one has
settings to fill in first.

| Example | What it's for |
|---|---|
| [`sqlite/`](sqlite/) | The default, and the one to start with. No extra services. |
| [`postgres/`](postgres/) | FileYard plus a Postgres container, for people who already run one or want it from day one. |
| [`s3-garage/`](s3-garage/) | FileYard plus [Garage](https://garagehq.deuxfleurs.fr/), a self-hosted S3-compatible store — the cheapest way to try an S3 space with no cloud account and no AWS bill. |
| [`tailscale/`](tailscale/) | FileYard on your tailnet with HTTPS and no open ports, ready for two people to hold each other's backup. |
| [`authelia/`](authelia/) | FileYard with single sign-on from [Authelia](https://www.authelia.com/), and HTTPS from Caddy. Runs on this machine as is, or on your own domain. |

These are deliberately separate from the two compose files at the repository
root, which have different jobs: `docker-compose.yaml` there is what an
existing install runs against the published image, and
`docker-compose.test.yaml` builds from a checkout for development. These
`examples/` are for someone evaluating FileYard for the first time.

## What they have in common

**A bind-mounted `./data` folder, not a named Docker volume.** You can `ls`
it, point `restic` at it, or delete the directory to start over — a named
volume hides all of that behind `docker volume` commands. This is the same
promise the rest of the product makes about your files, applied to the
example that introduces you to it.

**The container runs as your own user, not a fixed uid.** Docker writes
files as whatever `user:` says, and a mismatch between that and your login is
the single most common "why is my folder empty" report for any self-hosted
app that bind-mounts a directory. Export your ids before the first run and
every example already defaults to them:

```bash
export FILEYARD_UID=$(id -u) FILEYARD_GID=$(id -g)
```

Put that in your shell's rc file, or repeat it before `docker compose up` —
whichever you'd rather do. Leave it unset and the containers fall back to
`1000:1000`, matching the root compose file's own default.

## Cleaning up

Every example writes only to its own `./data` (and `./garage-data` /
`./garage-meta` in the S3 one, a few folders its README lists in the Authelia
one, and a small volume for the machine's identity in the Tailscale one). `docker compose down` stops the containers;
`rm -rf data` throws the data away. Nothing here touches anything outside
its own directory.
