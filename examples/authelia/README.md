# Single sign-on with Authelia

FileYard, [Authelia](https://www.authelia.com/) for the accounts, and
[Caddy](https://caddyserver.com/) for HTTPS. FileYard works with any OpenID
Connect provider; this example includes one so you have something to start from.

It needs Docker with Compose, `openssl`, and ports 80 and 443 free.

## Try it on this machine

```bash
./setup.sh
```

It generates the keys, creates the first Authelia account, starts everything,
and prints both addresses, a setup token and that account's password:

1. Open `https://files.fileyard.localhost` and create the administrator with the
   setup token. This account has a password of its own, so you can get in when
   Authelia is down.
2. In another browser or a private window, choose **Sign in with Authelia** and
   use the printed account. FileYard creates a matching account.

These addresses exist only on this machine, and the certificate comes from a
private authority Caddy creates, so the browser warns about it. Import
`ca/caddy-root.crt` into the browser to stop that. Passkeys do not work until
you do.

## Use your own domain

```bash
./setup.sh example.com you@example.com
```

This serves `files.example.com` and `auth.example.com`. Point both names at this
machine first, with ports 80 and 443 reachable from the internet, so Caddy can
get certificates. For names that exist only on your own network, see the comment
in [`Caddyfile`](Caddyfile). With `tls internal`, run `./setup.sh` once more
after the first start, so FileYard learns to trust the certificate.

To change the domain later, edit `DOMAIN` in `.env` and run `./setup.sh` again.

## People

Accounts are in `authelia-data/users.yml`. To add one, make a password hash and
copy the entry that is there; Authelia picks up the change by itself.

```bash
docker compose exec authelia authelia crypto hash generate argon2
```

The email decides which FileYard account someone gets at their first sign-in: an
existing one with that address, or a new one. The FileYard administrator is
never matched this way. To use Authelia for that account too, sign in with the
password and choose **Settings > Single sign-on > Connect**.

Removing someone from Authelia does not close their FileYard account. Disable
that under **Administration** as well.

## Asking for a second factor

Set `authorization_policy: 'two_factor'` in
[`authelia/configuration.yml`](authelia/configuration.yml) and run
`docker compose restart authelia`. Authelia then has people register an
authenticator app or security key first, and confirms that with a code. With no
email set up, the code is written to `authelia-data/notification.txt`.

## Changing the settings from FileYard

The provider is set in `docker-compose.yaml`, so **Administration > Single
sign-on** shows it read-only. To manage it there, remove the `FILEYARD_OIDC_`
lines, run `docker compose up -d`, and enter `https://auth.<your domain>`, the
client ID `fileyard`, and `OIDC_CLIENT_SECRET` from `.env`.

## Files and cleaning up

| Folder | What is in it |
|---|---|
| `data/` | FileYard's files and database |
| `authelia-data/` | Authelia's accounts and database |
| `secrets/`, `.env` | Generated keys. Keep them private and back them up with the rest |
| `caddy-data/`, `ca/` | Certificates |

`docker compose down` stops everything. Deleting these folders and `.env` starts
over, and throws the files in `data/` away.
