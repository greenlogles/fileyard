#!/usr/bin/env bash
# One-time bootstrap for the S3-over-Garage example: generates secrets,
# starts Garage, assigns it a single-node layout, and creates a bucket and
# key -- everything Garage needs before it will serve anything, and none of
# which `docker compose up` alone does for you. Safe to re-run: it skips
# whatever is already done.
set -euo pipefail
cd "$(dirname "$0")"

if [ ! -f .env ]; then
  echo "Generating secrets into .env ..."
  cat > .env <<EOF
GARAGE_RPC_SECRET=$(openssl rand -hex 32)
GARAGE_ADMIN_TOKEN=$(openssl rand -hex 32)
FILEYARD_UID=$(id -u)
FILEYARD_GID=$(id -g)
EOF
fi

mkdir -p data garage-data garage-meta

echo "Starting Garage ..."
docker compose up -d garage
echo -n "Waiting for it to come up"
for _ in $(seq 1 30); do
  if docker compose exec -T garage /garage status >/dev/null 2>&1; then
    echo
    break
  fi
  echo -n "."
  sleep 1
done

garage() { docker compose exec -T garage /garage "$@"; }

if garage status 2>/dev/null | grep -q "NO ROLE ASSIGNED"; then
  echo "Assigning this node a single-node layout ..."
  node_id=$(garage status 2>/dev/null | awk '/NO ROLE ASSIGNED/{print $1}')
  garage layout assign -z dc1 -c 1G "$node_id"
  # `garage layout show` prints the exact command to run next, right down to
  # the version number -- read that rather than reconstructing it, since a
  # fresh cluster starts at version 0 but that is not always the right
  # version to apply (a previous partial run may have left it further along).
  apply_version=$(garage layout show 2>/dev/null \
    | grep -oE 'garage layout apply --version [0-9]+' | grep -oE '[0-9]+$')
  garage layout apply --version "$apply_version"
else
  echo "Layout already assigned."
fi

if ! garage bucket list 2>/dev/null | grep -qw fileyard; then
  echo "Creating bucket 'fileyard' ..."
  garage bucket create fileyard
else
  echo "Bucket 'fileyard' already exists."
fi

if ! garage key list 2>/dev/null | grep -q 'fileyard-key'; then
  echo "Creating key 'fileyard-key' ..."
  key_out=$(garage key create fileyard-key)
  access_key=$(echo "$key_out" | grep 'Key ID' | awk '{print $NF}')
  secret_key=$(echo "$key_out" | grep 'Secret key' | awk '{print $NF}')
  garage bucket allow --read --write --owner fileyard --key fileyard-key >/dev/null
  {
    echo "GARAGE_ACCESS_KEY=$access_key"
    echo "GARAGE_SECRET_KEY=$secret_key"
  } >> .env
else
  echo "Key 'fileyard-key' already exists."
fi

echo "Starting FileYard ..."
docker compose up -d fileyard

# shellcheck disable=SC1091
source .env
port="${FILEYARD_PORT:-8080}"
cat <<EOF

FileYard is up at http://localhost:${port} -- create the admin account there.

To add the Garage bucket as a space, use these in Administration -> Spaces ->
New space -> S3-compatible object storage (from inside the container, so the
endpoint is the compose service name, not localhost):

  Endpoint:     http://garage:3900
  Region:       garage
  Bucket:       fileyard
  Access key:   ${GARAGE_ACCESS_KEY:-<already set; see .env>}
  Secret key:   ${GARAGE_SECRET_KEY:-<already set; see .env>}
  Path-style:   on
EOF
