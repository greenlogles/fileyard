# Kubernetes

Plain manifests assembled with kustomize (built into `kubectl`), running the
published image. No Helm chart, no operator: FileYard is one process with one
volume, and that fits in a Deployment, a PVC and a Service.

```bash
cp deploy/kubernetes/secret.env.example deploy/kubernetes/secret.env
$EDITOR deploy/kubernetes/secret.env     # admin email + password, at least
$EDITOR deploy/kubernetes/config.env     # FILEYARD_BASE_URL if exposed
kubectl apply -k deploy/kubernetes
kubectl -n fileyard port-forward svc/fileyard 8080:8080
```

Then open <http://localhost:8080>. `secret.env` is git-ignored; only the
`.example` is committed.

| File | What it is |
|---|---|
| `kustomization.yaml` | Namespace, image tag, and which optional pieces are on |
| `config.env` | Non-secret settings, rendered to a ConfigMap |
| `secret.env.example` | Template for credentials, rendered to a Secret |
| `deployment.yaml` | The server: one replica, non-root, read-only root filesystem |
| `pvc.yaml` | `/data`: the file tree, the SQLite database and `secret.key` |
| `service.yaml` | ClusterIP on 8080 |
| `ingress.yaml` | Optional, for ingress-nginx |
| `networkpolicy.yaml` | Optional; required if you trust proxy headers |

Every variable in the main README's configuration table works here: add it to
`config.env` (or `secret.env` for anything sensitive) and re-apply. The
ConfigMap and Secret names carry a content hash, so a re-apply after an edit
rolls the pod rather than leaving it on the old values.

## One replica, and why it stays one

`replicas: 1` and `strategy: Recreate` are not defaults to tune. FileYard is a
single-process server: SQLite takes one writer, the file watcher, the janitor
and the discovered-space state live in that process, and two pods writing the
same tree would race each other's temp-file renames. Postgres does not change
this, because the file tree is still a local volume. A rolling update would
start the new pod while the old one still holds the ReadWriteOnce volume, so an
upgrade is a stop-then-start with a few seconds of downtime.

## Storage

The PVC requests 50Gi `ReadWriteOnce` from the default storage class. Change
`storageClassName` and the size in `pvc.yaml` before the first apply; many
classes cannot resize a bound claim.

The tree under `/data/spaces/` is ordinary files, as everywhere else. If you
want to reach it without the app (rsync, SMB, restic on the host), use a
storage class whose volumes you can find on disk, such as `local-path`, or a
`hostPath`/NFS PersistentVolume you create yourself.

**On NFS- or SMB-backed volumes** the watcher turns itself off
(`FILEYARD_WATCH=auto`), because inotify there cannot see writes made by other
machines. The periodic rescan then does all the work: set
`FILEYARD_RESCAN_INTERVAL` in `config.env` to something like `5m` if files
arrive out of band.

**Ownership.** The pod runs as uid/gid 1000 with `fsGroup: 1000` and
`fsGroupChangePolicy: OnRootMismatch`, so the kubelet fixes the volume root's
group once rather than chowning the whole tree on every start. `fsGroup` has
no effect on `hostPath` and most NFS volumes; there, the directory must already
be readable and writable by the uid in `deployment.yaml`. Change `runAsUser`
and `runAsGroup` to match existing files rather than chowning them.
Administration > Storage check lists any paths the server cannot reach.
`PUID`/`PGID` do not apply: they need the container to start as root, and this
Deployment does not allow that.

## Exposing it

`ingress.yaml` is written for ingress-nginx. Enable it in
`kustomization.yaml`, set the host, and set `FILEYARD_BASE_URL` to the same
`https://` origin, or invite and share links point at the pod. Its annotations
remove nginx's 1 MB body limit (WebDAV clients `PUT` whole files), stop it
spooling uploads to its own disk, and extend the read timeout for large
downloads. Other controllers need their own equivalents of those.

TLS terminated at the ingress works with the default
`FILEYARD_SECURE_COOKIES=auto`: the server honours `X-Forwarded-Proto: https`
for the cookie's `Secure` flag.

### Visitor addresses and the login throttle

Behind an ingress, every request reaches the pod from the controller's address.
That address is in a private range, and private ranges are exempt from sign-in
lockout by default (`FILEYARD_LOGIN_ALLOW_PRIVATE=true`). So **an
internet-facing install behind an ingress has no effective login throttle until
you change one of these**:

- **`FILEYARD_TRUST_PROXY=true` together with `networkpolicy.yaml`.** The server
  then throttles by the visitor address the controller puts in
  `X-Forwarded-For`. The NetworkPolicy matters: without it, any pod in the
  cluster can reach the Service directly and send that header itself. It admits
  only the `ingress-nginx` namespace; edit the selector for another controller.
  It is enforced only by a CNI that implements NetworkPolicy (Calico, Cilium,
  k3s's bundled controller).
- **`FILEYARD_LOGIN_ALLOW_PRIVATE=false`**, if you cannot do the above. All
  visitors then share the controller's throttle budget, which is crude but not
  bypassable.

## First admin

Set `FILEYARD_ADMIN_EMAIL` and `FILEYARD_ADMIN_PASSWORD` in `secret.env`. They
are used only while the database has no accounts and ignored afterwards. The
alternative is browser setup with `FILEYARD_SETUP_TOKEN`; leave it empty unless
you use it, because it enables a public endpoint until the first admin exists.

## Postgres

Point FileYard at a Postgres you already run: set `FILEYARD_DB_DRIVER=postgres`
in `config.env` and `FILEYARD_DB_DSN` in `secret.env`. These manifests do not
deploy one. SQLite is the recommendation for a single node, and the single
replica rule above applies either way.

## Backups

```bash
kubectl -n fileyard exec deploy/fileyard -- fileyard backup --data /data
#  -> /data/backup/fileyard-<timestamp>.db
```

That snapshots the SQLite database while the server keeps running. Then back
up the volume with whatever you use (Velero, restic against the node path, a
CSI snapshot). The volume also holds `secret.key`, which encrypts 2FA secrets
and S3 credentials; a restore without it leaves those unreadable. On Postgres,
use `pg_dump` against your database instead of `fileyard backup`.

## Upgrading

Pin a released version in `kustomization.yaml` (`newTag: X.Y.Z`) rather than
running `latest`, then change it and re-apply. Migrations run at startup, after
a copy of the SQLite database is made beside it ([going back a
version](../../docs/install.md#going-back-a-version)). The
server waits up to 30 seconds for in-flight downloads on `SIGTERM`, and
`terminationGracePeriodSeconds` is 45 to cover that.

## Resources

Requests are 100m CPU and 256Mi memory; limits 2 CPUs and 1Gi. Thumbnail
decoding is the memory peak, 48-78 MB per worker, and the worker count defaults
to the CPU count capped at 4. Go reads the CPU limit from the cgroup, so the CPU
limit also bounds the worker pool. On a small node, lower the CPU limit or set
`FILEYARD_THUMB_WORKERS` rather than letting the pod hit its memory limit.

## What has been tested

These manifests were applied to a single-node k3s v1.31 cluster (in Docker,
`local-path` storage) with the published image: the pod starts with a read-only
root filesystem, bootstraps the admin from the Secret, accepts an upload and
serves it back through the Service, keeps data across a restart, and runs
`fileyard backup`. The NetworkPolicy admitted a pod in `ingress-nginx` and
refused one in `default`. The Ingress object was created but no ingress
controller was installed, so the nginx annotations have not been exercised, and
nothing has run on a multi-node cluster or on NFS-backed storage.
