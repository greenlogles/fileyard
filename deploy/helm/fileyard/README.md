# FileYard Helm chart

The same deployment as [`deploy/kubernetes`](../../kubernetes/), packaged for
Helm: one replica, a kept PersistentVolumeClaim for `/data`, a Service, and an
optional Ingress and NetworkPolicy. Read that directory's README for the
reasoning (single replica, storage ownership, the login throttle behind an
ingress, backups); it applies unchanged.

```bash
helm install fileyard deploy/helm/fileyard -n fileyard --create-namespace \
  --set secret.env.FILEYARD_ADMIN_EMAIL=admin@example.com \
  --set secret.env.FILEYARD_ADMIN_PASSWORD='change-me'
kubectl -n fileyard port-forward svc/fileyard 8080:8080
```

Every setting from the main README goes under `config:` (or `secret.env:` for
credentials) in a values file. For anything beyond a trial, keep credentials
out of Helm's release history with a Secret you create yourself:

```bash
kubectl -n fileyard create secret generic fileyard-creds \
  --from-literal=FILEYARD_ADMIN_EMAIL=admin@example.com \
  --from-literal=FILEYARD_ADMIN_PASSWORD='change-me'
helm install fileyard deploy/helm/fileyard -n fileyard --set secret.existingSecret=fileyard-creds
```

Behind an Ingress:

```yaml
ingress:
  enabled: true
  host: files.example.com
  tlsSecretName: fileyard-tls
config:
  FILEYARD_BASE_URL: https://files.example.com
  FILEYARD_TRUST_PROXY: "true"
networkPolicy:
  enabled: true
```

`values.yaml` documents every option. There is no `replicaCount`: two pods on
one tree corrupt each other's writes, so it is not a setting.

- **Upgrades** are stop-then-start (`Recreate`), a few seconds of downtime.
  The image tag defaults to the chart's `appVersion`; set `image.tag` to pin
  another release.
- **`helm uninstall` keeps the data volume** (`helm.sh/resource-policy: keep`).
  Reinstalling under the same release name picks it up again. Delete the PVC
  yourself to remove the data.
- **Private registry**: while the image registry requires sign-in, create a
  docker-registry Secret and set `imagePullSecrets: [{name: <secret>}]`.

## Publishing

```bash
helm package deploy/helm/fileyard            # -> fileyard-<version>.tgz
helm push fileyard-<version>.tgz oci://<registry>/<namespace>
```

Bump `version` in `Chart.yaml` for every chart change and `appVersion` for
every server release. After publishing, users install with
`helm install fileyard oci://<registry>/<namespace>/fileyard`.

## What has been tested

`helm lint`, and `kubeconform -strict` on the default render and on one with
every optional piece enabled. Installed with Helm 3.16 on single-node k3s
v1.31 (in Docker, `local-path` storage): the pod starts with a read-only root
filesystem, the admin is created from the chart's Secret, a space created
through the API survives a pod restart, and survives `helm uninstall` plus a
reinstall. The Ingress, NetworkPolicy, `existingSecret`, `existingClaim` and
`extraVolumes` paths were rendered and schema-checked but not run in a
cluster. The test used a locally loaded image, because the registry refuses
anonymous pulls.
