# FileYard implementation plan

This is the live roadmap. `SCOPE.md` remains the architecture and historical
feature plan; `design.md` remains the product-design contract. This file tracks
the next implementation sequence and must describe the code as it exists.

Packaging work and new media-format support are deliberately outside this pass.

## Definition of done for every item

An item is complete only when all of the following are true:

1. The implementation preserves the architecture and security invariants in
   `AGENTS.md` and `SCOPE.md`.
2. Unit and integration tests cover the success path, interruption/failure, and
   the data-loss boundary relevant to the feature.
3. The applicable build passes: Go suite, web production build, and/or Android
   compilation and tests.
4. Documentation is reviewed after the code. At minimum check `README.md`,
   `SCOPE.md`, `design.md`, `clients/README.md`, `clients/android/README.md`,
   the hand-written OpenAPI spec, examples, and configuration tables. Update
   every statement made stale by the feature; do not merely add a new paragraph.
5. Known limitations are stated plainly and are not presented as working.

## 1. Android journal-based folder sync and protocol tests

Status: complete (implementation and automated tests; physical-provider testing
is intentionally tracked by item 3)

Replace the complete remote-tree walk on every periodic pass with the server's
change journal. A new mount still performs one initial reconciliation; subsequent
passes pull journal pages and then scan/push local changes, in that order.

Acceptance criteria:

- Persist a cursor per mount and advance it only after all covered changes are
  applied and their tracking state is durable.
- Page until `more` is false.
- On `resyncRequired`, perform a complete reconciliation and restart from the
  returned cursor.
- Apply stable-ID renames locally instead of downloading them again.
- Filter changes to the mount's remote subfolder and translate paths safely.
- Never overlap pull and local scan for the same mount.
- A single bad file does not silently advance the cursor past unapplied work.
- Add protocol/parser tests and sync-state tests for create, update, delete,
  rename, pagination, restart, stale cursor, and interruption.
- Document performance and remaining Storage Access Framework limitations.

## 2. Conditional deletion

Status: complete

Make deletion carry the identity/etag last observed by a sync client, matching
the existing conditional-write rule.

Acceptance criteria:

- The server refuses a stale delete with 412 and returns current/deleted state.
- Browser and ordinary interactive deletion remain compatible.
- Desktop and Android sync clients send the validator for tracked deletes.
- Delete-versus-edit and delete-versus-rename races have integration tests.
- OpenAPI conflict documentation and client documentation are updated.

## 3. Android background-sync hardening and device verification

Status: implementation complete; physical-device matrix pending

Make long-running folder synchronization conform to Android background execution
rules and prove it against real document providers.

Acceptance criteria:

- Long manual/periodic transfers run as foreground data-sync work with useful
  progress and cancellation behavior.
- Failures are isolated per mount; one mount cannot prevent later mounts.
- Revoked permissions, missing roots, low storage, force-stop, reboot, network
  loss, and interrupted writes produce explicit recoverable states.
- Verify at least Pixel/AOSP and one non-AOSP vendor on physical hardware.
- Record tested OS/provider combinations and remaining limitations.

## 4. Android sync status, progress, and Markdown conflict comparison

Status: complete

Give the user enough durable information to trust and resolve synchronization.

Acceptance criteria:

- Per-mount last success, current state, current path/progress, and last error.
- Failed items are visible and individually retryable.
- Conflict review can compare local and server Markdown text before choosing.
- Binary conflicts show useful metadata without pretending a diff exists.
- Notifications deep-link to the exact mount/conflict and avoid destructive
  notification actions.
- Transfer/status state survives process death where it remains meaningful.

## 5. App-token scopes

Status: complete

Replace the hand-maintained token-auth fence with explicit least-privilege
scopes suitable for browser-independent clients.

Acceptance criteria:

- Schema and migrations for SQLite and Postgres.
- Existing tokens migrate to a documented compatibility scope without silently
  gaining authority.
- New WebDAV, desktop-sync, and Android tokens request only required scopes.
- Authorization is enforced centrally rather than by endpoint deny-lists.
- Account-management and cross-user escalation tests cover stolen tokens.
- UI explains each token's authority and supports revocation.

## 6. Web transfer center and Details panel

Status: complete

Consolidate transient upload state and fragmented file metadata/actions into the
two durable surfaces specified by `design.md`.

Acceptance criteria:

- Transfers survive navigation and expose queued, active, completed, failed,
  cancelled, and retry states.
- Folder and file uploads use the same presentation and concurrency policy.
- Details shows supported metadata, sharing, and version history without
  duplicating business rules.
- Selection, focus, and return location survive opening and closing Details.
- Responsive layouts do not cover primary content or actions.

## 7. Accessibility and responsive-state audit

Status: implementation complete; manual screen-reader and physical-device matrix
pending

Apply the acceptance checklist in `design.md` to the web and Android product,
fixing findings rather than producing a report alone.

Acceptance criteria:

- Web works at 320 CSS px and 200% zoom with keyboard-only operation.
- Android works with large font scale, TalkBack, rotation, and narrow screens.
- Loading, empty, partial, offline, authentication-expired, retry, and success
  states are explicit and preserve useful existing content.
- Focus restoration, announcements, contrast, reduced motion, RTL, and long
  labels are tested and documented.

## 8. Documentation reconciliation

Status: complete

Perform a final repository-wide truth audit after items 1–7. Earlier items must
still update their own documentation; this pass catches cross-document drift.

Acceptance criteria:

- Remove stale claims that Postgres, fsnotify, SMTP, OpenAPI, quotas, S3,
  versioning, OIDC, or clients are absent.
- Describe Android folder sync and its verified limitations consistently.
- Reconcile the invite-email implementation with the authoritative known-gap
  statement and verify it end to end before claiming it works.
- Align `SCOPE.md`, `design.md`, root/client READMEs, OpenAPI, examples, and
  configuration documentation.
- Leave packaging and new media-format work explicitly deferred.
