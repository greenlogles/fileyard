# Tailscale, with buddy backup

FileYard at `https://fileyard.<your-tailnet>.ts.net`: reachable from your own
devices anywhere, with a real certificate and no port open on the host or the
router. Two people who each run this can hold each other's
[encrypted backup](../../docs/backup.md#buddy-backup).

It is two containers: FileYard, and a [Tailscale](https://tailscale.com) one
whose network it shares. The host needs `/dev/net/tun`, which an ordinary Linux
machine or VM has; an LXC container has to be given it first.

## Before the first start

In the [Tailscale admin console](https://login.tailscale.com/admin):

1. **DNS**: turn on MagicDNS and HTTPS Certificates, and note the tailnet name
   (`something.ts.net`). A certificate puts the server's full name in a public
   log.
2. **Settings > Keys**: generate an auth key. Leave *Ephemeral* and *Tags* off;
   a tagged machine cannot reach a server a friend shares with you.

## Start it

```bash
cp .env.example .env      # then fill it in
chmod 600 .env
mkdir -p data
docker compose up -d
```

The `mkdir` matters: Docker would otherwise create `./data` owned by root, and
the server, running as you, could not write to it.

Open `https://fileyard.<your-tailnet>.ts.net` from a device on your tailnet and
create the admin account with the setup token from `.env`. The first visit can
take a few seconds while the certificate is issued.

Then, in the admin console:

- **Check the machine's name.** If `fileyard` was taken it became `fileyard-1`.
  Set `TS_HOSTNAME` to a free name and run `docker compose up -d` again, or
  share links will point at the wrong machine.
- **Disable key expiry** for this machine. Otherwise it drops off the tailnet
  when its key expires, and backups stop with it.

## Hold each other's backup

Both of you run this example. If you are on the same tailnet, skip to step 2.

1. **Share the machines, in both directions.** Each of you opens their
   `fileyard` machine in the admin console, chooses *Share*, and sends the
   other the link. One direction is not enough for both backups: a shared
   machine can be reached but cannot open connections itself. Use the account
   that owns your own `fileyard` machine to accept, since a share is visible to
   that person only.
2. On the server that will **store** the backup: **Administration > Backups
   stored here > Make room for a friend**. Use the full `https://...ts.net`
   address; the short name does not work across tailnets. Send your friend the
   pairing code privately.
3. On the server being **backed up**: set up a backup, choose **Another
   FileYard**, and paste the code. Save the backup key it shows somewhere other
   than this server. Without it nobody can read the backup, your friend
   included.
4. Swap roles and repeat.

Sharing gives your friend the same sign-in page you see, not an account. To
allow only the HTTPS port, limit them in your tailnet's access rules.

To check that this server can reach the other one:

```bash
docker compose exec fileyard wget -qO- https://fileyard.<their-tailnet>.ts.net/healthz
```

It prints `ok`.

## Good to know

- **Public share links open only for people on your tailnet**, or people this
  machine is shared with.
- **Restart both containers together**: `docker compose restart`. If only the
  Tailscale one restarts, FileYard is left without a network until this is run.
- Email, existing folders and ZFS snapshots are commented out in
  `docker-compose.yaml`; [Configuration](../../docs/configuration.md) explains each.
- FileYard listens only inside the containers. To reach it from the LAN without
  Tailscale, use another example.

## Stopping and cleaning up

```bash
docker compose down       # keeps ./data and the machine's tailnet identity
docker compose down -v    # also forgets the identity; needs a new auth key
rm -rf data               # throws the files away, and any backup stored here
```

After `down -v`, delete the old machine in the admin console too, or the next
one is named `fileyard-1`.
