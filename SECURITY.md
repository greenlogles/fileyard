# Security policy

FileYard is meant to be reachable from the internet, so security reports are
taken seriously.

## Reporting a vulnerability

Please **do not open a public issue**. Report it privately through GitHub:
**Security → Report a vulnerability** on
[github.com/greenlogles/fileyard](https://github.com/greenlogles/fileyard/security/advisories/new).

Include what you can of:

- the affected version or commit (`fileyard version`, or the image tag)
- the configuration that matters (database, storage backend, reverse proxy,
  OIDC, WebDAV)
- steps to reproduce, and what an attacker gains

You should get an acknowledgement within a week. Fixes are released as a new
version and described in a GitHub security advisory once an update is
available.

## Supported versions

Only the latest release and `main` receive security fixes.

## Scope

Of particular interest:

- path traversal or access outside a space or a share (`vfs.CleanPath`,
  symlinks, `.yf/`)
- authentication and authorization: sessions, CSRF, app-token scopes, 2FA,
  OIDC, public share links, the desktop OAuth flow
- memory exhaustion from uploaded files (image, HEIC, RAW, PDF, archive parsing)
- anything that lets an untrusted upload execute code or script in another
  user's browser

Out of scope: issues that require an already-compromised admin account or host,
missing hardening headers without a demonstrated impact, and denial of service
by sheer request volume.

## How FileYard protects data

- Passwords are argon2id; session and share tokens are stored hashed, so a
  database dump does not yield live sessions or working share URLs.
- Sessions are httpOnly cookies with CSRF tokens, not JWTs in localStorage.
- Uploaded HTML is served as `text/plain`, and SVG as an image under its own
  `sandbox; script-src 'none'` policy, so a file one user uploads cannot script
  against another user's session.
- Symlinks inside a space that point outside it are refused, not followed.
- WebDAV app tokens are stored hashed and verified without a KDF, so a busy
  client is cheap while a leaked database still yields nothing usable. Changing
  your password revokes every device token.
- Server admins get no implicit access to other users' files. Administering the
  install is not entitlement to read everyone's documents.
