#!/usr/bin/env bash
# One-time bootstrap for the Authelia example: generates the keys and secrets,
# creates the first Authelia account, and starts everything. Safe to re-run:
# it keeps whatever already exists.
#
#   ./setup.sh [domain] [your email]
set -euo pipefail
cd "$(dirname "$0")"
umask 077

if [ -f .env ]; then
  if [ $# -gt 0 ]; then
    echo ".env already exists. To change the domain, edit DOMAIN there and run this again without arguments." >&2
    exit 1
  fi
else
  domain="${1:-fileyard.localhost}"
  cat > .env <<EOF
DOMAIN=$domain
FILEYARD_UID=$(id -u)
FILEYARD_GID=$(id -g)
FILEYARD_SETUP_TOKEN=$(openssl rand -hex 16)
OIDC_CLIENT_SECRET=$(openssl rand -hex 32)
EOF
fi
# shellcheck disable=SC1091
source .env

mkdir -p data caddy-data authelia-data secrets ca

for name in session storage jwt oidc-hmac; do
  [ -s "secrets/$name" ] || openssl rand -hex 32 > "secrets/$name"
done
[ -s secrets/oidc-key.pem ] || openssl genpkey -quiet -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out secrets/oidc-key.pem

digest() {
  docker compose run --rm --no-deps -T authelia authelia crypto hash generate "$@" | sed -n 's/^Digest: //p'
}

if [ ! -s secrets/oidc-client-digest ]; then
  echo "Hashing the client secret ..."
  digest pbkdf2 --variant sha512 --password "$OIDC_CLIENT_SECRET" > secrets/oidc-client-digest
fi

if [ ! -s authelia-data/users.yml ]; then
  echo "Creating the first Authelia account ..."
  password=$(openssl rand -hex 10)
  hash=$(digest argon2 --password "$password")
  [ -n "$hash" ]
  cat > authelia-data/users.yml <<EOF
users:
  me:
    displayname: 'Me'
    email: '${2:-me@$DOMAIN}'
    password: '$hash'
EOF
fi

docker compose up -d caddy authelia

# On *.localhost Caddy signs certificates with an authority of its own, which
# FileYard has to be told to trust. A public domain has no such file.
root=caddy-data/caddy/pki/authorities/local/root.crt
case "$DOMAIN" in
  localhost | *.localhost)
    for _ in $(seq 1 30); do [ -s "$root" ] && break; sleep 1; done
    ;;
esac
if [ -s "$root" ] && ! cmp -s "$root" ca/caddy-root.crt; then
  cp "$root" ca/caddy-root.crt
  # A running FileYard has already read the certificates it trusts.
  docker compose up -d --force-recreate fileyard
fi

docker compose up -d

cat <<EOF

FileYard:  https://files.$DOMAIN
Authelia:  https://auth.$DOMAIN

1. Open FileYard and create the administrator, with this setup token:
     $FILEYARD_SETUP_TOKEN
EOF
if [ -n "${password:-}" ]; then
  cat <<EOF
2. Everyone else signs in with Authelia. The first account there:
     me / $password
   This password is shown only once.
EOF
fi
if [ -s ca/caddy-root.crt ]; then
  cat <<EOF

Your browser will warn about the certificate until it trusts
$(pwd)/ca/caddy-root.crt. Passkeys work only after that.
EOF
fi
