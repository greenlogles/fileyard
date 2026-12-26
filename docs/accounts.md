[← README](../README.md)

# Accounts and sign-in

## Inviting people

Adding a space member or sharing a
folder to an address that is not registered creates an invitation carrying that
access, emailed when SMTP is set (otherwise the link is shown to you to send).
The access is granted when they sign up.

### Open invites and email confirmation

An invite issued without an address lets
whoever holds the link choose one. With SMTP configured, such an account cannot
sign in until the person follows a confirmation link sent to that address (valid
24 hours, reissued by signing in); until then it has no personal space and
receives none of the access waiting for that address. An unconfirmed account is
removed when its link expires, and an admin-created account or an invite
addressed to the same email replaces it immediately. Without SMTP there is no way
to prove the address, so an open-invite account is active at once but never
collects access that was shared to its email before it existed.

## Two-factor authentication

An authenticator app (TOTP, scanned from a QR
code) or emailed codes, your choice, plus ten single-use recovery codes. Nothing
is enabled until you prove a code works, so a mistyped secret cannot lock you
out. Lost the phone and the codes? An admin can reset it, which is written to
the audit log against both accounts.

## Forgotten passwords

With SMTP configured, "Forgot password?" on the sign-in
page emails a single-use link that expires in an hour; using it signs the account
out everywhere. Without SMTP the page says so and points at an administrator, who
can set a temporary password from the admin panel (typed, or generated and shown
once). The person must replace it at their next sign-in, and until they do the
session can do nothing else. Two-factor still applies after a reset.

## Passkeys

After signing in with a password for the first time, each person is offered a
passkey once. "Not now" is remembered, and passkeys can be added and removed any
time under **Settings > Passkeys**. The password keeps working beside them.

- **They need https and a domain name.** Browsers do not allow passkeys on plain
  http or on an IP address, so there the option is not shown. `http://localhost`
  is the exception.
- **They belong to one address**: the host in `FILEYARD_BASE_URL`, or the one in
  the browser when that is not set. Changing the address makes existing passkeys
  unusable, and people sign in with their password and add new ones.
- **A passkey is a complete sign-in.** The device asks for a PIN or a biometric,
  which FileYard insists on, so no second-factor code is asked for.
- **Adding or removing one needs a sign-in from the last 15 minutes**, or the
  password (and code), a passkey or single sign-on again.
- **A new password removes all of the account's passkeys**, along with its app
  tokens, whether it was changed, reset by email or set by an administrator.

People who arrive through single sign-on are not offered a passkey, because it
would let them in without the provider. They can still add one in Settings;
disable the account here, not only at the provider, to lock such a person out.

## Single sign-on

Create the first administrator with a password, then turn single sign-on on
under **Administration > Single sign-on**: register the callback address shown
there with your provider, and enter the provider's address, client ID and
secret. The secret is stored encrypted. Keep an administrator password as the
way in when the provider is down.

What the provider needs to know about FileYard: a confidential client, the
authorization code flow with PKCE (`S256`), the scopes `openid profile email`,
and the callback address. [`examples/authelia`](../examples/authelia/) is a complete
setup with a provider included.

The provider must use https with a certificate the FileYard server trusts; for
your own certificate authority, point `SSL_CERT_FILE` at a bundle containing it.

The Android app signs in through the browser, so it uses single sign-on too.
A sign-in started on another address, such as `http://192.168.1.10:8080`, moves
to the callback's address, so the phone must be able to open that one.

The provider can be set by flag or environment instead, which makes the page
read-only. Admin groups and custom scopes are available only this way:

```bash
FILEYARD_BASE_URL=https://files.example.com FILEYARD_OIDC_ISSUER=https://auth.example.com FILEYARD_OIDC_CLIENT_ID=fileyard FILEYARD_OIDC_CLIENT_SECRET=... FILEYARD_OIDC_NAME="My login"   fileyard --data /srv/files
```

Register the callback as `<base-url>/api/auth/oidc/callback` with your provider;
the exact value is printed at startup. `--base-url` (or `--oidc-redirect-url`)
is required here, because providers match the callback exactly and deriving it from
the request would make it change with however the browser reached the server.

By default SSO signs in **existing** accounts only. An identity is matched to an
account by the provider's stable subject, or on first use by email address —
and only when the provider says that address is verified, since otherwise
anyone able to set their own email at the provider could claim someone else's
account here. Administrators and accounts with two-factor authentication are
never matched by email: their owner signs in with the password and connects SSO
from Settings, because an SSO sign-in skips this server's second factor. Set
`--oidc-allow-signup` to create accounts automatically, which
is right when the provider is dedicated to this server and wrong when it is
shared with other applications.

Two-factor authentication is not asked for on top of SSO: how strongly the
person was authenticated is the provider's decision, and it already has that
policy.

## Sign-in protection

After 10 failed sign-ins an address is blocked for 15 minutes, then 30, 1 hour
and so on up to 24 hours; it is forgotten after a day without attempts. Each
account separately locks for a flat 15 minutes, so nobody can keep you out of your own
account for longer by failing as you. People already signed in are not affected.

That account lock does not apply to a browser you have signed in from before: it
carries a cookie (`fileyard_device`, sent only to the sign-in endpoints, 180 days)
that gives it a failed-password budget of its own. Someone who knows only your email
can lock out new browsers, not yours. The cookie authenticates nothing by itself. On a
new device, completing a password reset lifts the lock, and the sign-in page says so.

Password-reset email is limited so the form cannot be used to flood or sabotage a
mailbox: per account, 1, 5 and 15 minutes between emails and then hourly, at most 5
a day; per address, 10 requests an hour across all accounts. Up to three reset
links stay valid at once, so a request made by someone else does not void the one
you are about to click, and using any of them voids the rest.
**Administration** lists blocked addresses and can unblock them, and keeps a
never-block list: the private ranges (`10.0.0.0/8`, `172.16.0.0/12`,
`192.168.0.0/16`, `127.0.0.0/8`, `fc00::/7`) are on it from the start so a home
network cannot lock itself out, and you can add single addresses or subnets.
`FILEYARD_LOGIN_ALLOW_CIDRS` adds more from the environment (read-only in the
panel, so editing the list there can never be undone by a restart), and
`FILEYARD_LOGIN_ALLOW_PRIVATE=false` turns the built-in private ranges off. The
environment is also the way back in if you lock yourself out: list your address
and restart.

This relies on seeing real client addresses. Behind a reverse proxy set
`--trust-proxy`; without it every visitor looks like the proxy, which is a
private address and therefore exempt.

## Deleting an account

**Administration → Users → Delete** lists the spaces the person owns. A space
that other people use needs a decision: give it a new owner, or let it
disappear for everyone. A personal space cannot be handed over.

Nothing is deleted from disk. The files of a space that disappeared stay in the
folder the dialog names. To bring a folder under `/data/spaces` back, create a
space with the same folder name. A folder from `FILEYARD_ATTACH` returns to
**Discovered folders**, waiting for an owner.

To keep someone out but change nothing else, use **Disable**.

## Storage quotas

Unlimited by default. From Administration, set a user's cap in GB; 0 clears
it. The number charged against it is current files plus trash plus kept
versions in every space that user **owns** — a shared space's storage cost
belongs to whoever created it, not to whoever happens to upload into it,
because there is no separate per-uploader accounting to charge instead.

A write that would go over is refused before anything lands on disk — at
`Content-Length` for a single PUT, at the declared size for a resumable
upload, and at the moment a WebDAV client closes the file, before the rename
that would publish it. The JSON API answers with `507 Insufficient Storage`;
WebDAV clients see whatever their library maps a write failure to, which for
most is a generic error rather than a specific "you're full" message.

Test the whole path with `curl` before relying on it for someone else's
account:

```bash
curl -s -X PUT https://your-host/api/admin/users/<userId>/quota \
  -H "Authorization: Bearer <an-admin-app-token>" \
  -H 'Content-Type: application/json' -d '{"quotaBytes": 5368709120}'
```
