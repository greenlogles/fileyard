[← README](../README.md)

# Claude and ChatGPT over MCP

The remote MCP endpoint is disabled by default. Give FileYard a stable public
HTTPS origin and opt in:

```bash
FILEYARD_BASE_URL=https://files.example.com FILEYARD_MCP=true fileyard --data /srv/files
```

Add `https://files.example.com/mcp` as the remote MCP server in Claude or
ChatGPT. The client discovers FileYard's OAuth endpoints, opens a browser for
sign-in and consent, and receives a dedicated MCP token. FileYard supports both
dynamic client registration and OAuth Client ID Metadata Documents, with
authorization code + PKCE. Existing `fyd_` app tokens are deliberately not
accepted at `/mcp`.

## Connecting a client

Use the exact origin from `FILEYARD_BASE_URL`: `/mcp` answers 403 for any other
`Host`.

```bash
# Claude Code (add --scope user to make it available in every project)
claude mcp add --transport http fileyard https://files.example.com/mcp

# Codex CLI
codex mcp add fileyard --url https://files.example.com/mcp
codex mcp login fileyard
```

Then run `/mcp` in Claude Code and choose *Authenticate*; the browser opens
FileYard's sign-in and consent page. `claude mcp list` / `codex mcp list` show the
result, and `claude mcp remove fileyard` / `codex mcp remove fileyard` undo it.

Claude Code and Codex run on your machine, so they can use a LAN or VPN address
and need no public exposure. claude.ai and ChatGPT connect from their own cloud
and need a public HTTPS URL for `/mcp`, the OAuth endpoints and `/.well-known/*`.
Neither has a command: in claude.ai add a
custom connector under **Settings → Connectors**; in ChatGPT enable developer
mode and add a custom connector with the same `/mcp` URL and OAuth
authentication. ChatGPT's menu names change between releases, so follow its
current custom-connector instructions if a step differs.

Consent is per space and optionally per folder, with separate read and write
access. Every MCP call rechecks the user's current FileYard membership, so
removing a member or narrowing a grant takes effect without waiting for a token
to expire. Connected clients can be reviewed and revoked under **Settings → AI
connections**.

Read tools can search by name and path, extension, RE2 filename expression,
created or modified time, and sorting. “Created” uses an embedded capture/document date
when present and otherwise the date FileYard first indexed the file. Tools inspect
JPEG/PNG/GIF/WebP/BMP/TIFF dimensions and EXIF dates,
MP4/MOV/M4A/WebM/MKV duration, resolution, and codecs, plus ZIP/TAR/TGZ
contents; and extract text from
PDF, DOCX, XLSX, PPTX, OpenDocument, EPUB, HTML, and plain-text files. There is
no OCR. Without content indexing this happens one file at a time, when a tool
asks for that file.

Searching inside files is a separate opt-in, `FILEYARD_MCP_INDEX_CONTENT=true`.
It starts a background sweep that reads every file once and stores its
extracted text in the database, after which both MCP search and the web UI's
search box match document contents as well as names. On a large library that
is a full read of every space and can add hundreds of megabytes to the
database, which is why it is off by default even with MCP enabled. A newly
added document becomes searchable once the sweep reaches it. **Administration →
Content index** shows how much space the extracted text takes and clears it;
it is rebuilt from the files.

Write consent enables folder creation, UTF-8 text/code-file creation and
replacement (for recognized text extensions), copy, move, rename, and
recoverable deletion to trash. Replacements, moves,
copies, and trash operations require the file's current ETag, and destinations
must not already exist; the MCP server never silently overwrites a conflicting
file and exposes no permanent-delete tool.

## OAuth-authorized binary transfers

MCP clients which generate or publish images, audio, videos or other binary
files can use the same connection's access token for raw byte transfers. The
protected-resource metadata advertises the versioned capability
`fileyard_binary_transfer` (version 1), with `download_endpoint` and
`upload_endpoint` both pointing to the configured HTTPS origin's `/mcp/files`.
This is a FileYard-specific extension, not a standard MCP tool. Do not send the
token to other origins, put it in a URL, or substitute an app token.

* **GET** `/mcp/files?spaceId=…&path=…` downloads the bytes, using a URL-encoded
  space ID and space-relative file path from MCP discovery. Send
  `Authorization: Bearer <MCP access token>`. Optionally send `If-Match` with a
  single exact ETag (raw from MCP or quoted from HTTP); stale versions return
  412. Successful downloads return `application/octet-stream`, ETag and
  Content-Length. Verify the expected content hash when using a file manifest.
* **PUT** to that same endpoint streams the exact raw bytes (not multipart or
  base64); a known Content-Length is required, with a 64 MiB maximum per
  request and the configured server upload and quota limits also enforced.
  Select `If-None-Match: *` for create-only or `If-Match: <etag>` for replace-only.
  Missing preconditions return 428, stale versions or existing create-only
  destinations return 412. Create the parent folder first using MCP
  `create_folder`; binary transfers never create intervening directories.
  A successful create returns 201, replace returns 200, both with the file
  entry as JSON and the new ETag header.

Transfers are enabled only while MCP is enabled, require the dedicated OAuth
bearer (not a cookie or refresh token), and check the live connection's space,
folder and membership permissions on every request. No public links are
created and no general REST API permissions are granted. Clients may use the
normal OAuth refresh flow after a 401.
