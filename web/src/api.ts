// Typed client for the FileYard API.
//
// The CSRF token is held in module scope and attached to every unsafe request.
// It is deliberately not persisted: it lives as long as the tab, and a reload
// re-fetches it from /api/me alongside the session check.

export type Role = "viewer" | "editor" | "manager";

export interface User {
  id: string;
  email: string;
  displayName: string;
  isAdmin: boolean;
  disabled?: boolean;
  mustChangePassword?: boolean;
  emailUnverified?: boolean;
}

export interface AdminUser extends User {
  /** 0 means unlimited. */
  quotaBytes: number;
  usageBytes: number;
}

export interface UpdateStatus {
  current: string;
  enabled: boolean;
  /** False for a build that is no release, which is never compared. */
  release: boolean;
  available?: string;
  url?: string;
  checkedAt?: string;
  failed: boolean;
}

/** A space that goes away with its owner's account. */
export interface OwnedSpace {
  id: string;
  name: string;
  isPersonal: boolean;
  folder: string;
  /** People besides the owner who can open it or a folder in it. */
  others: number;
}

export interface Space {
  id: string;
  slug: string;
  name: string;
  ownerId: string;
  isPersonal: boolean;
  createdAt: string;
  scannedAt?: string;
  role?: Role;
  // "created" lives under <data>/spaces; "discovered" is a host folder found
  // from FILEYARD_ATTACH.
  origin?: "created" | "discovered";
  // Why writes are refused: "server" (the attach entry says readonly=1) or
  // "mount" (the folder is on a read-only mount), or "permission" (the server's
  // user cannot write the folder). Absent when writable.
  readOnly?: "server" | "mount" | "permission";
  noThumbs?: boolean;
  // The attach entry turned on ZFS snapshot history (snapshots=1). Whether
  // the snapshots can actually be read is answered per request.
  snapshots?: boolean;
}

export interface Snapshot {
  name: string;
  createdAt: string;
}

export function readOnlyReason(sp: Space): string {
  if (sp.readOnly === "server") return "Read-only: set by the server's configuration";
  if (sp.readOnly === "mount") return "Read-only: the folder is mounted read-only";
  if (sp.readOnly === "permission") return "Read-only: the server has no write permission on the folder";
  return "";
}

export interface AttachEntryStatus {
  entry: string;
  dir: string;
  split: boolean;
  readOnly: boolean;
  noThumbs: boolean;
  folders: number;
  error?: string;
  guarded?: boolean;
}

export interface PendingSpace {
  path: string;
  entry: string;
  name: string;
  firstSeen: string;
}

export interface MissingSpace {
  id: string;
  name: string;
  path: string;
  missingSince?: string;
}

export interface DiscoveryStatus {
  enabled: boolean;
  entries: AttachEntryStatus[];
  pending: PendingSpace[];
  missing: MissingSpace[];
}

export interface BackupSettings {
  name: string;
  enabled: boolean;
  includeNew: boolean;
  includeServer: boolean;
  everyHours: number;
  // Minutes after midnight, server time.
  atMinute: number;
  purge: boolean;
  keepDaily: number;
  keepWeekly: number;
  keepMonthly: number;
  checkPercent: number;
  limitKiB: number;
  emailAlerts: boolean;
}

export interface BackupDestination {
  // "fileyard" is a slot on another FileYard, entered as a pairing code.
  kind: "s3" | "rest" | "fileyard";
  endpoint: string;
  region?: string;
  bucket?: string;
  prefix?: string;
  pathStyle?: boolean;
  username?: string;
  // These go in and are never returned.
  secret?: string;
  code?: string;
}

// Room on this server for someone else's backup.
export interface BackupSlot {
  id: string;
  name: string;
  limitBytes: number;
  holdDays: number;
  enabled: boolean;
  createdAt: string;
  storedBytes: number;
  // Deleted by the sender, kept until holdDays pass. Counts towards the limit.
  heldBytes: number;
  snapshots: number;
  lastSnapshotAt?: string;
  // The last file of any kind, which a first upload has long before a snapshot.
  lastReceivedAt?: string;
  // Days without anything arriving before a warning; 0 is never.
  warnDays: number;
  silent: boolean;
  receiving: { startedAt: string; bytes: number; speed: number } | null;
}

// Shown once. All but the code are for someone using plain restic.
export interface BackupPairing {
  code: string;
  repository: string;
  username: string;
  password: string;
}

// "partial" is not success: a snapshot exists, but something is missing.
export type BackupStatus = "" | "running" | "ok" | "partial" | "failed" | "skipped";

export interface BackupProfile extends BackupSettings {
  id: string;
  destination: BackupDestination;
  confirmed: boolean;
  createdAt: string;
  lastStartAt?: string;
  lastOkAt?: string;
  lastStatus: BackupStatus;
  lastError?: string;
  lastPurgeAt?: string;
  lastCheckAt?: string;
  nextRunAt?: string;
  remoteBytes: number;
  rawBytes: number;
  snapshots: number;
  spaces: {
    spaceId: string; lastOkAt?: string; lastStatus: BackupStatus; lastError?: string;
    lastFiles: number; hold?: string;
  }[];
}

export interface BackupActivity {
  profileId: string;
  step: string;
  spaceName?: string;
  percent: number;
  startedAt: string;
  // Zero where the server cannot measure it. Speed is bytes per second.
  sentBytes: number;
  speed: number;
}

export interface RestoreActivity {
  spaceId: string;
  spaceName: string;
  percent: number;
}

export interface SpaceBackupState {
  backups: { profile: string; lastOkAt?: string; lastStatus: BackupStatus; paused: boolean }[];
  restore: RestoreActivity | null;
  // detail is the folder the files went into.
  lastRestore: { id: string; status: BackupStatus; startedAt: string; files: number; detail?: string } | null;
}

export interface SpaceSnapshot {
  id: string;
  profileId: string;
  profile: string;
  time: string;
  partial?: boolean;
  files: number;
  bytes: number;
}

export interface SnapshotEntry {
  name: string;
  path: string;
  isDir: boolean;
  size: number;
  modTime: string;
}

export interface BackupSpace {
  id: string;
  name: string;
  slug: string;
  excluded: boolean;
  unsupported?: string;
}

export interface BackupOverview {
  version: string;
  unavailable?: string;
  mailEnabled: boolean;
  profiles: BackupProfile[];
  spaces: BackupSpace[];
  activity: BackupActivity | null;
  restore: RestoreActivity | null;
}

export interface BackupRun {
  id: string;
  kind: "backup" | "purge" | "check" | "restore";
  spaceName?: string;
  status: BackupStatus;
  startedAt: string;
  finishedAt?: string;
  files: number;
  changed: number;
  addedBytes: number;
  problems: number;
  error?: string;
  detail?: string;
}

export interface BackupSnapshot {
  id: string;
  time: string;
  spaceId?: string;
  slug?: string;
  server?: boolean;
  partial?: boolean;
  files: number;
  bytes: number;
}

export interface Entry {
  path: string;
  name: string;
  size: number;
  modTime: string;
  isDir: boolean;
  etag: string;
  ext?: string;
  mimeType?: string;
  // "derived" is a picture the browser cannot open -- HEIC, camera RAW, TIFF.
  // The server has a thumbnail for it; the original bytes must never be put in
  // an <img>, which is what "image" means.
  preview?: "image" | "derived" | "video" | "audio" | "pdf" | "text" | "";
  // Whether the server can produce a thumbnail. Sent by the server so no
  // client keeps its own list of formats to fall out of date.
  thumb?: boolean;
  warning?: string;
}

export interface TrashItem {
  id: string;
  spaceId: string;
  origPath: string;
  name: string;
  size: number;
  isDir: boolean;
  deletedAt: string;
  purgeAt: string;
}

export interface Grant {
  id: string;
  spaceId: string;
  spaceName: string;
  path: string;
  userId: string;
  userEmail: string;
  userName: string;
  role: Role;
  createdBy: string;
  createdByEmail: string;
  createdByName: string;
  createdAt: string;
}

export interface Member {
  userId: string;
  email: string;
  displayName: string;
  role: Role;
  isOwner: boolean;
}

export interface UserSuggestion {
  id: string;
  email: string;
  displayName: string;
}

export interface ShareLink {
  id: string;
  spaceId: string;
  path: string;
  mode: "read" | "drop";
  hasPassword: boolean;
  expiresAt?: string;
  maxDownloads?: number;
  downloadCount: number;
  createdAt: string;
  revokedAt?: string;
}

export interface SearchHit extends Entry {
  spaceId: string;
  spaceName: string;
  /** Found in the file's extracted text rather than its name or path. */
  contentMatch?: boolean;
}

export interface ContentIndexStats {
  enabled: boolean;
  files: number;
  bytes: number;
  bytesExact: boolean;
}

// StepUp is the proof a sensitive change asks for: the password, and with
// two-factor on, a challenge from twoFAConfirmation plus its code.
export interface StepUp {
  password: string;
  challenge?: string;
  code?: string;
}

export interface SessionInfo {
  id: string;
  userAgent: string;
  ip: string;
  lastIp: string;
  createdAt: string;
  lastSeenAt: string;
  current: boolean;
}

export interface AppToken {
  id: string;
  name: string;
  createdAt: string;
  lastUsedAt?: string;
  expiresAt?: string;
  token?: string;
  scopes: string[];
}

export interface MCPConnection {
  id: string;
  clientId: string;
  name: string;
  scope: string;
  createdAt: string;
  lastUsedAt?: string;
  grants: Array<{ spaceId: string; spaceName: string; path: string; access: "read" | "write" }>;
}

export interface Notification {
  id: string;
  kind: "share_grant" | "share_space" | "drop_upload" | "invite_accepted" | "space_owner" | "backup_failed" | "backup_silent" | "disk_low" | "update_available" | "restore_done";
  actorName: string;
  spaceId?: string;
  spaceName?: string;
  path?: string;
  detail?: string;
  readAt?: string;
  createdAt: string;
}

export interface BlockedIP {
  ip: string;
  failures: number;
  strikes: number;
  lastFailed: string;
  lockedUntil?: string;
  blocked: boolean;
}

export interface AllowedNetwork {
  cidr: string;
  note: string;
  createdAt: string;
  builtin: boolean;
  /** Set when the server's configuration lists this network; it is read-only here. */
  source?: string;
  /** Set when a built-in range is being ignored, naming the setting responsible. */
  offBy?: string;
}

export interface AuditEntry {
  id: number;
  at: string;
  userId?: string;
  action: string;
  spaceId?: string;
  path?: string;
  detail?: string;
  ip?: string;
}

export interface Invite {
  ID: string;
  Email: string;
  IsAdmin: boolean;
  CreatedAt: string;
  ExpiresAt: string;
  AcceptedAt?: string;
}

let csrfToken = "";

// The function every API request goes through. The Android app hosts the note
// editor in a WebView and swaps this for a bridge, so its app token stays in
// Kotlin and never reaches page script.
let apiFetch: typeof fetch = (input, init) => fetch(input, init);
export function setApiFetch(f: typeof fetch) {
  apiFetch = f;
}
export const fetchApi: typeof fetch = (input, init) => apiFetch(input, init);

export function setCSRF(token: string) {
  csrfToken = token;
}

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
    public body?: any,
  ) {
    super(message);
  }
}

// The admin section answers reauthRequired once the session's last proof of
// credentials is too old. The app registers a prompt here; the request that
// hit it waits for the prompt and is retried once. Concurrent requests share
// one prompt.
let reauthHandler: (() => Promise<boolean>) | null = null;
let reauthPending: Promise<boolean> | null = null;

export function setReauthHandler(fn: (() => Promise<boolean>) | null) {
  reauthHandler = fn;
}

async function request<T>(method: string, url: string, body?: unknown, extraHeaders?: Record<string, string>): Promise<T> {
  try {
    return await requestOnce<T>(method, url, body, extraHeaders);
  } catch (err) {
    if (!(err instanceof ApiError) || err.status !== 403 || !err.body?.reauthRequired || !reauthHandler) throw err;
    if (!reauthPending) {
      reauthPending = reauthHandler().finally(() => { reauthPending = null; });
    }
    if (!(await reauthPending)) throw err;
    return requestOnce<T>(method, url, body, extraHeaders);
  }
}

async function requestOnce<T>(method: string, url: string, body?: unknown, extraHeaders?: Record<string, string>): Promise<T> {
  const headers: Record<string, string> = { ...extraHeaders };
  if (body !== undefined && !(body instanceof Blob) && !(body instanceof ArrayBuffer)) {
    headers["Content-Type"] = "application/json";
  }
  if (method !== "GET" && method !== "HEAD") {
    headers["X-CSRF-Token"] = csrfToken;
  }

  const res = await apiFetch(url, {
    method,
    headers,
    credentials: "same-origin",
    body:
      body === undefined
        ? undefined
        : body instanceof Blob || body instanceof ArrayBuffer
          ? (body as BodyInit)
          : JSON.stringify(body),
  });

  if (res.status === 204) return undefined as T;

  const text = await res.text();
  let parsed: any = undefined;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = text;
    }
  }

  if (!res.ok) {
    throw new ApiError(res.status, parsed?.error ?? res.statusText, parsed);
  }
  return parsed as T;
}

// Where a space keeps its bytes. The secret key travels one way only: it is
// sent when configuring and is never returned by a read.
export type S3Settings = {
  endpoint: string;
  region: string;
  bucket: string;
  prefix: string;
  accessKey: string;
  secretKey?: string;
  pathStyle: boolean;
};

export type StorageConfig = { kind: "local" | "s3"; s3: S3Settings };

// What the server answers when a share names an address with no account: an
// invitation was created instead, and the link is returned for the sharer to
// pass on when email could not deliver it.
export type ShareInvite = { invited: true; emailed: boolean; url: string; note: string };
export const isShareInvite = (x: unknown): x is ShareInvite =>
  !!x && typeof x === "object" && (x as ShareInvite).invited === true;

export type SSOStatus = {
  enabled: boolean;
  editable: boolean;
  pinnedBy: string;
  callbackPath: string;
  // The server's configuration decides the callback, so it cannot be edited.
  callbackFixed: boolean;
  settings: {
    issuer: string; clientId: string; name: string; redirectUrl: string;
    allowSignup: boolean; hasSecret: boolean;
  };
};

export type PasskeySupport = {
  available: boolean;
  // The only address passkeys work on.
  origin?: string;
  rpId?: string;
  reason?: string;
};

export type Passkey = {
  id: string; name: string; rpId: string; credentialId: string;
  createdAt: string; lastUsedAt: string | null;
};

type SignedPasskey = {
  credentialId: string; clientDataJSON: string; authenticatorData: string; signature: string;
};

// A completed sign-in. offerPasskey is set when the account should be shown
// the one-time passkey offer, if this page can use passkeys.
export type SignedIn = { user: User; csrfToken: string; offerPasskey?: PasskeySupport };

export const api = {
  // --- auth
  setupStatus: () =>
    request<{
      needsSetup: boolean; setupEnabled: boolean; appName: string;
      originHint?: string; configuredOrigin?: string;
      sso?: { enabled: boolean; name?: string };
      passkeys?: PasskeySupport;
      mailEnabled?: boolean;
    }>("GET", "/api/auth/setup"),
  setup: (email: string, password: string, displayName: string, setupToken: string) =>
    request<SignedIn>("POST", "/api/auth/setup", { email, password, displayName, setupToken }),
  // Login returns EITHER a session or a two-factor challenge. The challenge
  // carries no cookie, so a caller that ignores the distinction is simply not
  // signed in rather than partly signed in.
  login: (email: string, password: string) =>
    request<
      | SignedIn & { twoFactorRequired?: false }
      | { twoFactorRequired: true; challenge: string; method: "totp" | "email"; sentTo?: string }
    >("POST", "/api/auth/login", { email, password }),
  loginTwoFactor: (challenge: string, code: string) =>
    request<SignedIn>("POST", "/api/auth/login/2fa", { challenge, code }),

  // --- passkeys; web/src/passkey.ts drives the browser side
  passkeyLoginBegin: () => request<{ challenge: string; rpId: string }>("POST", "/api/auth/passkey/begin", {}),
  passkeyLogin: (signed: SignedPasskey) => request<SignedIn>("POST", "/api/auth/passkey", signed),
  listPasskeys: () => request<{ support: PasskeySupport; passkeys: Passkey[] }>("GET", "/api/me/passkeys"),
  passkeyAddBegin: () => request<{
    challenge: string; rpId: string; userHandle: string; algorithms: number[]; exclude: string[];
  }>("POST", "/api/me/passkeys/begin"),
  passkeyAdd: (body: { name: string; clientDataJSON: string; authenticatorData: string; publicKey: string }) =>
    request<Passkey>("POST", "/api/me/passkeys", body),
  passkeyDecline: () => request<void>("POST", "/api/me/passkeys/decline"),
  passkeyRemove: (id: string) => request<void>("DELETE", `/api/me/passkeys/${id}`),
  passkeyReauthBegin: () =>
    request<{ challenge: string; rpId: string; allow: string[] }>("POST", "/api/me/reauth/passkey/begin"),
  passkeyReauth: (signed: SignedPasskey) => request<{ ok: boolean }>("POST", "/api/me/reauth/passkey", signed),

  // --- two-factor authentication
  twoFAStatus: () =>
    request<{
      enabled: boolean; method?: "totp" | "email";
      confirmedAt?: string; recoveryRemaining: number; emailAvailable: boolean;
    }>("GET", "/api/me/2fa"),
  twoFABegin: (method: "totp" | "email", password: string) =>
    request<{
      method: "totp" | "email";
      secret?: string; secretFormatted?: string; uri?: string; sentTo?: string;
    }>("POST", "/api/me/2fa/begin", { method, password }),
  twoFAConfirm: (code: string) =>
    request<{ recoveryCodes: string[]; note: string }>("POST", "/api/me/2fa/confirm", { code }),
  // Starts a second-factor check for a signed-in user; emails a code when that
  // is the enrolled method. The challenge goes back with the code.
  twoFAConfirmation: () =>
    request<{ challenge: string; method: "totp" | "email"; sentTo?: string }>("POST", "/api/me/2fa/confirmation"),
  reauth: (proof: StepUp) => request<{ ok: boolean }>("POST", "/api/me/reauth", proof),
  twoFADisable: (proof: StepUp) =>
    request<{ ok: boolean }>("POST", "/api/me/2fa/disable", proof),
  twoFARegenerateRecovery: (proof: StepUp) =>
    request<{ recoveryCodes: string[]; note: string }>("POST", "/api/me/2fa/recovery", proof),
  logout: () => request<void>("POST", "/api/auth/logout"),
  me: () => request<{ user: User; csrfToken: string }>("GET", "/api/me"),
  meQuota: () => request<{
    quotaBytes: number; usageBytes: number; liveBytes: number; trashBytes: number;
    versionBytes: number; freeBytes: number; totalBytes: number;
  }>("GET", "/api/me/quota"),
  changePassword: (current: string, next: string) =>
    request<void>("POST", "/api/me/password", { current, new: next }),
  forgotPassword: (email: string) =>
    request<{ ok: boolean }>("POST", "/api/auth/forgot-password", { email }),
  resetPassword: (token: string, password: string) =>
    request<{ ok: boolean }>("POST", `/api/auth/reset/${token}`, { password }),
  adminSetPassword: (userId: string, password?: string) =>
    request<{ ok: boolean; password?: string }>("POST", `/api/admin/users/${userId}/password`, { password: password ?? "" }),

  // --- app tokens for WebDAV and other non-browser clients
  listSessions: () =>
    request<{ current_ip: string; sessions: SessionInfo[] | null }>("GET", "/api/me/sessions"),
  revokeSession: (id: string) => request<void>("DELETE", `/api/me/sessions/${encodeURIComponent(id)}`),
  revokeOtherSessions: () => request<{ revoked: number }>("DELETE", "/api/me/sessions"),
  listAppTokens: () => request<{ tokens: AppToken[] | null }>("GET", "/api/me/tokens"),
  createAppToken: (name: string, days: number, scopes: string[]) =>
    request<{ token: AppToken; username: string; davURL: string; note: string }>(
      "POST", "/api/me/tokens", { name, days, scopes }),
  revokeAppToken: (id: string) => request<void>(`DELETE`, `/api/me/tokens/${id}`),
  listMCPConnections: () =>
    request<{ enabled: boolean; connections: MCPConnection[] | null }>("GET", "/api/me/mcp-connections"),
  revokeMCPConnection: (id: string) =>
    request<void>("DELETE", `/api/me/mcp-connections/${id}`),
  lookupInvite: (token: string) =>
    request<{ email: string; isAdmin: boolean; expiresAt: string }>("GET", `/api/auth/invite/${token}`),
  // An open invite on a server with email answers verificationRequired: the
  // account waits for its confirmation link and no session is issued.
  acceptInvite: (token: string, email: string, password: string, displayName: string) =>
    request<
      | SignedIn
      | { verificationRequired: true; email: string; emailed: boolean }
    >("POST", `/api/auth/invite/${token}`, {
      email,
      password,
      displayName,
    }),
  // Sent with a JSON body on purpose: the server refuses anything else, so a
  // hostile page cannot sign a visitor into an attacker's account with it.
  verifyEmail: (token: string) =>
    request<SignedIn>("POST", `/api/auth/verify-email/${token}`, {}),

  // --- spaces
  listSpaces: () => request<{ spaces: Space[] }>("GET", "/api/spaces"),
  createSpace: (name: string, storage?: StorageConfig, slug?: string) =>
    request<Space>("POST", "/api/spaces", { name, ...(slug ? { slug } : {}), ...(storage ? { storage } : {}) }),
  spaceStorage: (spaceId: string) =>
    request<StorageConfig>("GET", `/api/spaces/${spaceId}/storage`),
  testStorage: (s3: S3Settings) =>
    request<{ ok: boolean; message: string }>("POST", "/api/admin/storage/test", s3),
  renameSpace: (id: string, name: string) => request<Space>("PATCH", `/api/spaces/${id}`, { name }),
  deleteSpace: (id: string) => request<{ note: string }>("DELETE", `/api/spaces/${id}`),
  transferSpace: (id: string, userId: string) =>
    request<{ ownerId: string }>("PUT", `/api/spaces/${id}/owner`, { userId }),
  scanSpace: (id: string) =>
    request<{ added: number; updated: number; removed: number }>("POST", `/api/spaces/${id}/scan`),
  listMembers: (id: string) => request<{ members: Member[] }>("GET", `/api/spaces/${id}/members`),
  addMember: (id: string, email: string, role: Role) =>
    request<ShareInvite | undefined>("POST", `/api/spaces/${id}/members`, { email, role }),
  removeMember: (id: string, userId: string) =>
    request<void>("DELETE", `/api/spaces/${id}/members/${userId}`),
  memberCandidates: (id: string, q: string, path = "") =>
    request<{ users: UserSuggestion[] }>("GET",
      `/api/spaces/${id}/members/candidates?q=${encodeURIComponent(q)}&path=${encodeURIComponent(path)}`),

  // --- files
  list: (spaceId: string, path: string, cursor?: string, limit?: number) => {
    const q = new URLSearchParams({ path });
    if (cursor) q.set("cursor", cursor);
    if (limit) q.set("limit", String(limit));
    return request<{ path: string; entries: Entry[]; total: number; nextCursor?: string }>(
      "GET", `/api/spaces/${spaceId}/files?${q}`);
  },
  mkdir: (spaceId: string, path: string) =>
    request<Entry>("POST", `/api/spaces/${spaceId}/folder?path=${encodeURIComponent(path)}`),
  move: (spaceId: string, from: string, to: string) =>
    request<Entry>("POST", `/api/spaces/${spaceId}/move`, { from, to }),
  copy: (spaceId: string, from: string, to: string) =>
    request<Entry>("POST", `/api/spaces/${spaceId}/copy`, { from, to }),
  remove: (spaceId: string, path: string) =>
    request<TrashItem>("DELETE", `/api/spaces/${spaceId}/file?path=${encodeURIComponent(path)}`),

  // Overwrites only the version the caller loaded: a 412 carries the server's
  // current entry (body.current) or body.deleted.
  writeIfMatch: (spaceId: string, path: string, body: Blob, etag: string) =>
    request<Entry>("PUT", `/api/spaces/${spaceId}/file?path=${encodeURIComponent(path)}`, body, { "If-Match": `"${etag}"` }),
  // "Keep both" after a 412: the server writes this copy under a name it picks.
  writeFork: (spaceId: string, path: string, body: Blob) =>
    request<Entry>("PUT", `/api/spaces/${spaceId}/file?path=${encodeURIComponent(path)}&onConflict=fork&device=web`, body),
  // Create-only: 409 if anything is already at the path.
  writeNew: (spaceId: string, path: string, body: Blob) =>
    request<Entry>("PUT", `/api/spaces/${spaceId}/file?path=${encodeURIComponent(path)}`, body, { "If-None-Match": "*" }),

  downloadURL: (spaceId: string, path: string, inline = false) =>
    `/api/spaces/${spaceId}/file?path=${encodeURIComponent(path)}${inline ? "&inline=1" : ""}`,
  thumbURL: (spaceId: string, path: string, size: "small" | "large" = "small") =>
    `/api/spaces/${spaceId}/thumb?path=${encodeURIComponent(path)}&size=${size}`,

  // --- trash
  listTrash: (spaceId: string) => request<{ items: TrashItem[] }>("GET", `/api/spaces/${spaceId}/trash`),
  restore: (spaceId: string, itemId: string) =>
    request<Entry>("POST", `/api/spaces/${spaceId}/trash/${itemId}/restore`),
  purgeTrashItem: (spaceId: string, itemId: string) =>
    request<void>("DELETE", `/api/spaces/${spaceId}/trash/${itemId}`),
  emptyTrash: (spaceId: string) => request<void>("DELETE", `/api/spaces/${spaceId}/trash`),

  // --- search & sharing
  search: (q: string) =>
    request<{ hits: SearchHit[] | null; contentSearched?: boolean }>("GET", `/api/search?q=${encodeURIComponent(q)}`),
  sharedWithMe: () => request<{ grants: Grant[] | null }>("GET", "/api/shared"),
  listGrants: (spaceId: string) => request<{ grants: Grant[] | null }>("GET", `/api/spaces/${spaceId}/grants`),
  addGrant: (spaceId: string, path: string, email: string, role: Role) =>
    request<Grant | ShareInvite>("POST", `/api/spaces/${spaceId}/grants`, { path, email, role }),
  removeGrant: (grantId: string) => request<void>("DELETE", `/api/grants/${grantId}`),

  listLinks: (spaceId: string) => request<{ links: ShareLink[] | null }>("GET", `/api/spaces/${spaceId}/links`),
  createLink: (
    spaceId: string,
    opts: { path: string; mode?: "read" | "drop"; password?: string; expiresAt?: string | null; maxDownloads?: number | null },
  ) => request<{ link: ShareLink; url: string }>("POST", `/api/spaces/${spaceId}/links`, opts),
  deleteLink: (linkId: string) => request<void>("DELETE", `/api/links/${linkId}`),

  // --- admin
  adminUsers: () => request<{ users: AdminUser[] }>("GET", "/api/admin/users"),
  adminSetDisabled: (userId: string, disabled: boolean) =>
    request<void>("POST", `/api/admin/users/${userId}/disabled`, { disabled }),
  adminSetAdmin: (userId: string, isAdmin: boolean) =>
    request<void>("POST", `/api/admin/users/${userId}/admin`, { isAdmin }),
  /** 0 clears the cap. */
  adminSetQuota: (userId: string, quotaBytes: number) =>
    request<void>("PUT", `/api/admin/users/${userId}/quota`, { quotaBytes }),
  adminUserSpaces: (userId: string) =>
    request<{ spaces: OwnedSpace[] }>("GET", `/api/admin/users/${userId}/spaces`),
  /** `drop` names the spaces other people use and will lose. */
  adminDeleteUser: (userId: string, drop: string[]) =>
    request<void>("DELETE", `/api/admin/users/${userId}?${drop.map((id) => `drop=${encodeURIComponent(id)}`).join("&")}`),
  adminInvites: () => request<{ invites: Invite[] | null }>("GET", "/api/admin/invites"),
  adminCreateInvite: (email: string, isAdmin: boolean) =>
    request<{ url: string; note: string }>("POST", "/api/admin/invites", { email, isAdmin }),
  adminRevokeInvite: (id: string) => request<void>("DELETE", `/api/admin/invites/${id}`),
  adminTestEmail: (to: string) => request<void>("POST", "/api/admin/mail/test", { to }),
  adminStats: () =>
    request<{
      appName: string;
      userCount: number;
      spaceCount: number;
      totalBytes: number;
      localLiveBytes: number;
      lowDisks: { id: string; full: boolean; text: string }[];
      diskFreeBytes: number;
      diskTotalBytes: number;
      spaces: {
        id: string; name: string; slug: string; bytes: number; scannedAt?: string;
        ownerId: string; isPersonal: boolean;
        origin: "created" | "discovered"; folder: string; readOnly?: "server" | "mount" | "permission";
      }[];
      watcher: { running: boolean; degraded: boolean; reason?: string; watchDirs: number };
      watchMode: string;
      rescanInterval: string;
    }>("GET", "/api/admin/stats"),
  /** Slow the first time: the server walks its trash, versions and previews. Later calls return that result unless refresh is set. */
  adminDiskUsage: (refresh = false) =>
    request<{
      trashBytes: number; versionBytes: number; previewBytes: number;
      temporaryBytes: number; databaseBytes: number; measuredAt: string;
    }>("GET", `/api/admin/disk-usage${refresh ? "?refresh=1" : ""}`),
  adminScanAll: () => request<{ results: unknown[] }>("POST", "/api/admin/scan"),
  adminScanStatus: () =>
    request<{
      running: { spaceId: string; startedAt: string; current: string; items: number }[];
      lastFullScanAt: string | null;
    }>("GET", "/api/admin/scan/status"),
  adminContentIndex: () => request<ContentIndexStats>("GET", "/api/admin/content-index"),
  adminClearContentIndex: () => request<{ removed: number }>("DELETE", "/api/admin/content-index"),
  adminDiscovery: () => request<DiscoveryStatus>("GET", "/api/admin/discovery"),
  adminAssignDiscovered: (paths: string[], ownerId: string) =>
    request<{ spaces: Space[] }>("POST", "/api/admin/discovery/assign", { paths, ownerId }),
  // --- backups
  backupOverview: () => request<BackupOverview>("GET", "/api/admin/backup"),
  backupActivity: () => request<{ activity: BackupActivity | null; restore: RestoreActivity | null }>("GET", "/api/admin/backup/activity"),
  backupTest: (d: BackupDestination) =>
    request<{ ok: boolean; message: string }>("POST", "/api/admin/backup/test", d),
  backupCreate: (settings: BackupSettings, destination: BackupDestination, existingKey: string) =>
    request<{ profile: BackupProfile; key?: string; kit?: string }>(
      "POST", "/api/admin/backup/profiles", { settings, destination, existingKey }),
  backupConfirm: (id: string, check: string) =>
    request<{ ok: boolean }>("POST", `/api/admin/backup/profiles/${id}/confirm`, { check }),
  backupUpdate: (id: string, settings: BackupSettings) =>
    request<{ ok: boolean }>("PUT", `/api/admin/backup/profiles/${id}`, settings),
  backupCredentials: (id: string, c: { username: string; secret: string; code: string }) =>
    request<{ ok: boolean }>("PUT", `/api/admin/backup/profiles/${id}/credentials`, c),
  backupSetSpaces: (id: string, spaceIds: string[]) =>
    request<{ ok: boolean }>("PUT", `/api/admin/backup/profiles/${id}/spaces`, { spaceIds }),
  backupDelete: (id: string) => request<{ ok: boolean }>("DELETE", `/api/admin/backup/profiles/${id}`),
  backupExclude: (spaceId: string, excluded: boolean) =>
    request<{ ok: boolean }>("PUT", `/api/admin/backup/excluded/${spaceId}`, { excluded }),
  backupReleaseHold: (id: string, spaceId: string) =>
    request<{ ok: boolean }>("DELETE", `/api/admin/backup/profiles/${id}/holds/${spaceId}`),
  backupRun: (id: string) =>
    request<{ activity: BackupActivity | null }>("POST", `/api/admin/backup/profiles/${id}/run`),
  backupCheck: (id: string) =>
    request<{ activity: BackupActivity | null }>("POST", `/api/admin/backup/profiles/${id}/check`),
  backupStop: () => request<{ ok: boolean }>("POST", "/api/admin/backup/stop"),
  backupPurgePreview: (id: string, settings: BackupSettings) =>
    request<{ spaces: { spaceId: string; keep: number; remove: number; paused?: string }[] }>(
      "POST", `/api/admin/backup/profiles/${id}/purge-preview`, settings),
  backupSnapshots: (id: string) =>
    request<{ snapshots: BackupSnapshot[] }>("GET", `/api/admin/backup/profiles/${id}/snapshots`),
  backupRuns: (id: string) =>
    request<{ runs: BackupRun[] }>("GET", `/api/admin/backup/profiles/${id}/runs`),
  backupSlots: () => request<{ slots: BackupSlot[]; address: string }>("GET", "/api/admin/backup/slots"),
  backupSlotCreate: (s: { name: string; limitBytes: number; holdDays: number; warnDays: number; address: string }) =>
    request<{ slot: BackupSlot; pairing: BackupPairing }>("POST", "/api/admin/backup/slots", s),
  backupSlotUpdate: (id: string, s: { name: string; limitBytes: number; holdDays: number; warnDays: number; enabled: boolean }) =>
    request<{ ok: boolean }>("PUT", `/api/admin/backup/slots/${id}`, s),
  backupSlotCode: (id: string, address: string) =>
    request<{ pairing: BackupPairing }>("POST", `/api/admin/backup/slots/${id}/code`, { address }),
  backupSlotUndelete: (id: string) =>
    request<{ restored: number }>("POST", `/api/admin/backup/slots/${id}/undelete`),
  backupSlotDelete: (id: string) => request<{ ok: boolean }>("DELETE", `/api/admin/backup/slots/${id}`),
  backupRestoreAsSpace: (id: string, snapshotId: string, name: string, ownerId: string) =>
    request<{ space: Space }>("POST", `/api/admin/backup/profiles/${id}/snapshots/${snapshotId}/restore`, { name, ownerId }),
  spaceBackup: (spaceId: string) => request<SpaceBackupState>("GET", `/api/spaces/${spaceId}/backup`),
  spaceSnapshots: (spaceId: string) =>
    request<{ snapshots: SpaceSnapshot[]; unreachable: string[] }>("GET", `/api/spaces/${spaceId}/backup/snapshots`),
  spaceSnapshotFiles: (spaceId: string, sn: SpaceSnapshot, path: string) =>
    request<{ entries: SnapshotEntry[] }>("GET",
      `/api/spaces/${spaceId}/backup/files?${new URLSearchParams({ profile: sn.profileId, snapshot: sn.id, path })}`),
  // No paths means everything.
  spaceRestore: (spaceId: string, sn: SpaceSnapshot, paths: string[]) =>
    request<{ ok: boolean }>("POST", `/api/spaces/${spaceId}/backup/restore`,
      { profileId: sn.profileId, snapshotId: sn.id, paths }),
  spaceRestoreStop: (spaceId: string) => request<{ ok: boolean }>("DELETE", `/api/spaces/${spaceId}/backup/restore`),
  // --- file versions
  listVersions: (spaceId: string, path: string) =>
    request<{
      versions: {
        id: string; path: string; size: number; createdAt: string;
        // "fileyard": kept when the file was replaced through FileYard.
        // "zfs": found in a ZFS snapshot; never deletable from here.
        source?: "fileyard" | "zfs";
        method?: string; replacedBy?: string;
        snapshot?: string; snapshotCount?: number; modifiedAt?: string;
      }[] | null;
      enabled: boolean;
      note: string;
      // Present on spaces with snapshot history. problem means snapshot
      // copies are missing from the list, which is not "no history".
      snapshots?: { enabled: boolean; partial?: boolean; unreadable?: number; problem?: string };
    }>("GET", `/api/spaces/${spaceId}/versions?path=${encodeURIComponent(path)}`),
  versionDownloadURL: (spaceId: string, versionId: string) =>
    `/api/spaces/${spaceId}/versions/${versionId}?path=`,
  restoreVersion: (spaceId: string, versionId: string) =>
    request<unknown>("POST", `/api/spaces/${spaceId}/versions/${versionId}/restore?path=`),
  deleteVersion: (spaceId: string, versionId: string) =>
    request<void>("DELETE", `/api/spaces/${spaceId}/versions/${versionId}?path=`),
  // --- ZFS snapshots, read-only
  listSnapshots: (spaceId: string, path: string) =>
    request<{ snapshots: Snapshot[] | null }>(
      "GET", `/api/spaces/${spaceId}/snapshots?path=${encodeURIComponent(path)}`),
  listSnapshotFiles: (spaceId: string, snapshot: string, path: string) =>
    request<{ snapshot: Snapshot; path: string; entries: Entry[] | null }>(
      "GET", `/api/spaces/${spaceId}/snapshots/${encodeURIComponent(snapshot)}/files?path=${encodeURIComponent(path)}`),
  snapshotFileURL: (spaceId: string, snapshot: string, path: string) =>
    `/api/spaces/${spaceId}/snapshots/${encodeURIComponent(snapshot)}/file?path=${encodeURIComponent(path)}`,
  spaceVersioning: (spaceId: string) =>
    request<{
      override: boolean | null; serverDefault: boolean; effective: boolean;
      keep: number; retention: string;
      // supported is about the storage, not the setting: false means this
      // space's backend cannot keep history at all, and unsupportedReason says
      // what to do instead.
      supported: boolean; unsupportedReason: string;
    }>("GET", `/api/spaces/${spaceId}/versioning`),
  setSpaceVersioning: (spaceId: string, override: boolean | null) =>
    request<{ override: boolean | null; effective: boolean }>(
      "PUT", `/api/spaces/${spaceId}/versioning`, { override }),

  adminCreateUser: (email: string, password: string, displayName: string, isAdmin: boolean) =>
    request<User>("POST", "/api/admin/users", { email, password, displayName, isAdmin }),
  adminResetTwoFactor: (userId: string) =>
    request<{ ok: boolean }>("DELETE", `/api/admin/users/${userId}/2fa`),
  adminAudit: (params: { user?: string; action?: string; limit?: number } = {}) => {
    const q = new URLSearchParams();
    if (params.user) q.set("user", params.user);
    if (params.action) q.set("action", params.action);
    if (params.limit) q.set("limit", String(params.limit));
    return request<{ entries: AuditEntry[] | null }>("GET", `/api/admin/audit?${q}`);
  },
  adminBlockedIPs: () => request<{ ips: BlockedIP[] | null }>("GET", "/api/admin/blocked-ips"),
  adminUnblockIP: (ip: string) =>
    request<void>("DELETE", `/api/admin/blocked-ips/${encodeURIComponent(ip)}`),
  adminLoginAllowlist: () =>
    request<{ entries: AllowedNetwork[] | null }>("GET", "/api/admin/login-allowlist"),
  adminAllowNetwork: (cidr: string, note: string) =>
    request<{ cidr: string }>("POST", "/api/admin/login-allowlist", { cidr, note }),
  adminDisallowNetwork: (cidr: string) =>
    request<void>("DELETE", `/api/admin/login-allowlist?cidr=${encodeURIComponent(cidr)}`),
  adminAuditArchives: () =>
    request<{
      archives: { name: string; bytes: number; modTime: string }[] | null;
      retention: string; enabled: boolean;
    }>("GET", "/api/admin/audit/archives"),
  adminAuditArchiveURL: (name: string) => `/api/admin/audit/archives/${encodeURIComponent(name)}`,
  adminSelfCheck: () =>
    request<{
      status: "ok" | "warning" | "error";
      uid: number; gid: number; username?: string;
      checks: { name: string; status: "ok" | "warning" | "error"; detail: string; fix?: string }[];
    }>("POST", "/api/admin/selfcheck"),
  adminUpdates: () => request<UpdateStatus>("GET", "/api/admin/updates"),
  adminSettings: () =>
    request<{
      settings: {
        key: string; value: string; editable: boolean;
        pinnedBy?: string; min?: string; max?: string;
      }[];
    }>("GET", "/api/admin/settings"),
  adminUpdateSetting: (key: string, value: string) =>
    request<{ key: string; value: string }>("PUT", `/api/admin/settings/${encodeURIComponent(key)}`, { value }),

  adminSSO: () => request<SSOStatus>("GET", "/api/admin/sso"),
  // An empty clientSecret keeps the saved one.
  adminSetSSO: (body: {
    issuer: string; clientId: string; name: string; redirectUrl: string; allowSignup: boolean; clientSecret: string;
  }) => request<SSOStatus>("PUT", "/api/admin/sso", body),
  adminDisableSSO: () => request<SSOStatus>("DELETE", "/api/admin/sso"),

  // --- notifications
  listNotifications: () =>
    request<{ notifications: Notification[] | null; unread: number }>("GET", "/api/notifications"),
  // Polled on an interval, so it is a single count rather than the whole list.
  unreadCount: () => request<{ unread: number }>("GET", "/api/notifications/count"),
  markNotificationsRead: (id?: string) =>
    request<void>("POST", "/api/notifications/read", { id: id ?? "" }),

  // --- outgoing shares (account-level, "things I have shared")
  mySharedGrants: () => request<{ grants: Grant[] | null }>("GET", "/api/shares/grants"),
  mySharedLinks: () => request<{ links: ShareLink[] | null }>("GET", "/api/shares/links"),

  // --- public share links
  publicInfo: (token: string, password?: string) =>
    request<any>("POST", `/api/public/${token}`, { password: password ?? "" }),
  publicList: (token: string, path: string, password?: string) =>
    request<{ path: string; entries: Entry[] }>("POST", `/api/public/${token}/list`, {
      path,
      password: password ?? "",
    }),
  publicDownloadURL: (token: string, path: string, inline = false) => {
    const p = new URLSearchParams();
    if (path) p.set("path", path);
    if (inline) p.set("inline", "1");
    return `/api/public/${token}/download?${p}`;
  },
  publicZipURL: (token: string, path: string) => {
    const p = new URLSearchParams();
    if (path) p.set("path", path);
    return `/api/public/${token}/zip?${p}`;
  },
};

// downloadZip posts a selection and hands the browser the resulting stream.
//
// A plain link cannot be used: the request needs a CSRF header and a JSON body.
// The blob is materialized in memory, which is the accepted cost of not being
// able to authenticate a bare <a href>.
export async function downloadZip(spaceId: string, paths: string[]) {
  return postZip(`/api/spaces/${spaceId}/zip`, paths);
}

// downloadSnapshotZip is downloadZip from a snapshot: the archive holds the
// files as they were, and is named after the snapshot.
export async function downloadSnapshotZip(spaceId: string, snapshot: string, paths: string[]) {
  return postZip(`/api/spaces/${spaceId}/snapshots/${encodeURIComponent(snapshot)}/zip`, paths);
}

async function postZip(endpoint: string, paths: string[]) {
  const res = await fetch(endpoint, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
    credentials: "same-origin",
    body: JSON.stringify({ paths }),
  });
  if (!res.ok) throw new ApiError(res.status, "could not build the archive");

  const disposition = res.headers.get("Content-Disposition") ?? "";
  const match = /filename="([^"]+)"/.exec(disposition);
  const filename = match ? match[1] : "download.zip";

  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

// uploadFile sends one file through the resumable endpoints.
//
// Chunked rather than a single PUT so a dropped connection resumes instead of
// restarting, which is what makes a multi-gigabyte upload survivable on home
// Wi-Fi. onProgress reports bytes accepted by the server, not bytes buffered
// locally, so the bar reflects real progress.
export async function uploadFile(
  spaceId: string,
  path: string,
  file: File,
  onProgress?: (sent: number, total: number) => void,
  signal?: AbortSignal,
): Promise<Entry> {
  const CHUNK = 8 * 1024 * 1024;

  // Small files are not worth three round trips.
  if (file.size <= CHUNK) {
    const res = await apiFetch(`/api/spaces/${spaceId}/file?path=${encodeURIComponent(path)}`, {
      method: "PUT",
      headers: { "X-CSRF-Token": csrfToken },
      credentials: "same-origin",
      body: file,
      signal,
    });
    if (!res.ok) {
      const body = await res.json().catch(() => ({}));
      throw new ApiError(res.status, body.error ?? "upload failed");
    }
    onProgress?.(file.size, file.size);
    return res.json();
  }

  const session = await request<{ id: string }>("POST", `/api/spaces/${spaceId}/uploads`, {
    path,
    size: file.size,
  });

  let offset = 0;
  while (offset < file.size) {
    const end = Math.min(offset + CHUNK, file.size);
    const res = await apiFetch(`/api/uploads/${session.id}`, {
      method: "PATCH",
      headers: { "X-CSRF-Token": csrfToken, "Upload-Offset": String(offset) },
      credentials: "same-origin",
      body: file.slice(offset, end),
      signal,
    });
    if (!res.ok) {
      const body = await res.json().catch(() => ({}));
      throw new ApiError(res.status, body.error ?? "chunk upload failed");
    }
    // Trust the server's offset rather than the local counter: it is the side
    // that knows how much actually landed.
    const accepted = Number(res.headers.get("Upload-Offset") ?? end);
    offset = accepted;
    onProgress?.(offset, file.size);
  }

  return request<Entry>("POST", `/api/uploads/${session.id}/complete`);
}

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ["KB", "MB", "GB", "TB", "PB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${units[i]}`;
}

export function formatDate(iso: string): string {
  const d = new Date(iso);
  const now = new Date();
  const sameYear = d.getFullYear() === now.getFullYear();
  return d.toLocaleDateString(undefined, {
    year: sameYear ? undefined : "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

export function parentPath(p: string): string {
  const i = p.lastIndexOf("/");
  return i < 0 ? "" : p.slice(0, i);
}

export function joinPath(dir: string, name: string): string {
  return dir ? `${dir}/${name}` : name;
}

// A post-login return path the app may follow: one of the two server-rendered
// authorize pages (MCP and the desktop client). Anything else is ignored, or
// the login page would be an open redirect.
export function isOAuthReturn(p: string | null | undefined): p is string {
  return !!p && (p.startsWith("/oauth/authorize?") || p.startsWith("/oauth/desktop/authorize?"));
}
