import { useCallback, useEffect, useState } from "react";
import { api, formatBytes, formatDate, type AdminUser, type AllowedNetwork, type AuditEntry, type BlockedIP, type ContentIndexStats, type DiscoveryStatus, type Invite } from "../api";
import { Backups } from "./Backups";
import { DeleteUserDialog } from "./DeleteUserDialog";
import { Icon } from "./Icon";
import { Loading } from "./Loading";
import { ReceivedBackups } from "./ReceivedBackups";
import { Updates } from "./Updates";
import { SingleSignOn } from "./SingleSignOn";

export function AdminView() {
  // Null until loaded, as for the other sections: "none" and "not yet" differ.
  const [loadedUsers, setUsers] = useState<AdminUser[] | null>(null);
  const users = loadedUsers ?? [];
  // Keyed by user id, GB as typed so far. Only present while a row's quota
  // field has been touched -- otherwise the cell shows the server's value.
  // `load()` reruns after every admin action (disabling a different user,
  // say), and without this an in-progress edit on one row would be wiped out
  // by an unrelated click on another.
  const [quotaEdits, setQuotaEdits] = useState<Record<string, string>>({});
  const [invites, setInvites] = useState<Invite[] | null>(null);
  const [stats, setStats] = useState<Awaited<ReturnType<typeof api.adminStats>> | null>(null);
  const [discovery, setDiscovery] = useState<DiscoveryStatus | null>(null);
  const [settings, setSettings] = useState<Setting[]>([]);
  const [newUser, setNewUser] = useState({ email: "", password: "", displayName: "", isAdmin: false });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  const [inviteEmail, setInviteEmail] = useState("");
  const [inviteAdmin, setInviteAdmin] = useState(false);
  const [freshInvite, setFreshInvite] = useState("");

  const [deleting, setDeleting] = useState<AdminUser | null>(null);

  const [testEmailTo, setTestEmailTo] = useState("");
  const [testEmailBusy, setTestEmailBusy] = useState(false);

  // Each section appears when its own answer arrives, and one that fails
  // leaves the others alone.
  const load = useCallback(async () => {
    setLoading(true);
    const failed: string[] = [];
    const section = async <T,>(what: string, req: Promise<T>, apply: (v: T) => void) => {
      try {
        apply(await req);
      } catch (err: any) {
        failed.push(`Could not load ${what}: ${err.message || "no answer"}`);
        setError(failed.join(". "));
      }
    };
    await Promise.all([
      section("users", api.adminUsers(), (r) => setUsers(r.users ?? [])),
      section("invitations", api.adminInvites(), (r) => setInvites(r.invites ?? [])),
      section("server statistics", api.adminStats(), setStats),
      section("settings", api.adminSettings(), (r) => setSettings(r.settings ?? [])),
      section("discovered folders", api.adminDiscovery(), setDiscovery),
    ]);
    if (failed.length === 0) setError("");
    setLoading(false);
  }, []);

  useEffect(() => { void load(); }, [load]);

  async function createInvite() {
    try {
      const res = await api.adminCreateInvite(inviteEmail.trim(), inviteAdmin);
      setFreshInvite(res.url);
      setInviteEmail("");
      setInviteAdmin(false);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not create the invite");
    }
  }

  // The admin may type a password or leave it blank to have one generated. The
  // person must replace it on their next sign-in either way, and signing them
  // out everywhere is part of the action, so it is confirmed.
  async function setTempPassword(userId: string, email: string) {
    const typed = prompt(
      `Set a temporary password for ${email}.\n\nThey will be signed out everywhere and must choose a new password at their next sign-in.\n\nType one (8+ characters), or leave blank to generate one:`);
    if (typed === null) return;
    try {
      const res = await api.adminSetPassword(userId, typed.trim() || undefined);
      setNotice(res.password
        ? `Temporary password for ${email}: ${res.password} -- it will not be shown again.`
        : `Temporary password set for ${email}.`);
      setError("");
      await load();
    } catch (err: any) {
      setError(err.message || "Could not set the password");
    }
  }

  async function act(fn: () => Promise<unknown>, ok: string) {
    try {
      await fn();
      setNotice(ok);
      setError("");
      await load();
    } catch (err: any) {
      setError(err.message || "That did not work");
    }
  }

  return (
    <div className="content">
      <div className="page admin">
        <h1>Administration</h1>
        {error && <div className="banner error">{error}</div>}
        {notice && <div className="banner info">{notice}</div>}
        {stats?.lowDisks.map((d) => (
          <div key={d.id} className={`banner ${d.full ? "error" : "warn"}`}>{d.text}</div>
        ))}
        {discovery && discovery.pending.length > 0 && (
          <div className="banner info">
            {discovery.pending.length === 1 ? "1 new folder needs" : `${discovery.pending.length} new folders need`} an
            owner before anyone can open {discovery.pending.length === 1 ? "it" : "them"}.{" "}
            <a href="#discovered-folders">Assign owners</a>
          </div>
        )}

        {!stats && loading && <Loading>Calculating server statistics…</Loading>}
        {stats && (
          <div style={{ display: "flex", gap: 24, marginBottom: 8, flexWrap: "wrap" }}>
            <Stat label="Users" value={String(stats.userCount)} />
            <Stat label="Spaces" value={String(stats.spaceCount)} />
            <Stat label="Indexed data" value={formatBytes(stats.totalBytes)} />
            {stats.diskTotalBytes > 0 && <Stat label="Server disk used" value={`${formatBytes(stats.diskTotalBytes - stats.diskFreeBytes)} of ${formatBytes(stats.diskTotalBytes)}`} />}
            {stats.diskTotalBytes > 0 && <Stat label="Server disk available" value={formatBytes(stats.diskFreeBytes)} />}
          </div>
        )}

        {stats && (
          <WatcherPanel
            stats={stats}
            rescan={settings.find((x) => x.key === "rescan-interval")}
            onSaved={load}
          />
        )}

        <Updates setting={settings.find((x) => x.key === "update-check")} onSaved={load} />

        <h2>Email</h2>
        <p className="hint" style={{ marginBottom: 10 }}>
          Confirms the configured SMTP server actually delivers, not just that the
          flags parsed. Nothing here is saved -- SMTP is set with flags or environment
          variables, not from this page.
        </p>
        <div style={{ display: "flex", gap: 6, marginBottom: 20, flexWrap: "wrap" }}>
          <input className="input" style={{ flex: 1, minWidth: 200 }} placeholder="you@example.com"
            value={testEmailTo} onChange={(e) => setTestEmailTo(e.target.value)} />
          <button className="btn primary"
            disabled={!testEmailTo.trim() || testEmailBusy}
            onClick={async () => {
              setTestEmailBusy(true);
              // No reload needed -- a test send changes nothing on the server
              // worth re-fetching, unlike the rest of act()'s callers.
              try {
                await api.adminTestEmail(testEmailTo.trim());
                setNotice(`Test email sent to ${testEmailTo.trim()}.`);
                setError("");
              } catch (err: any) {
                setError(err.message || "Could not send a test email");
              } finally {
                setTestEmailBusy(false);
              }
            }}>
            {testEmailBusy ? "Sending…" : "Send test email"}
          </button>
        </div>

        <SingleSignOn />

        <h2>Invitations</h2>
        <p className="hint" style={{ marginBottom: 10 }}>
          FileYard does not send email unless SMTP is configured. Create an invite and
          send the link yourself.
        </p>
        <div style={{ display: "flex", gap: 6, marginBottom: 10, flexWrap: "wrap" }}>
          <input className="input" style={{ flex: 1, minWidth: 200 }} placeholder="their@email.address (optional)"
            value={inviteEmail} onChange={(e) => setInviteEmail(e.target.value)} />
          <label className="btn" style={{ cursor: "pointer" }}>
            <input type="checkbox" checked={inviteAdmin} onChange={(e) => setInviteAdmin(e.target.checked)} />
            Administrator
          </label>
          <button className="btn primary" onClick={createInvite}>Create invite</button>
        </div>

        {freshInvite && (
          <div style={{ marginBottom: 14 }}>
            <div className="banner warn" style={{ margin: "0 0 8px" }}>
              Copy this link now &mdash; it is stored hashed and cannot be shown again.
            </div>
            <div className="copy-row">
              <input className="input" readOnly value={freshInvite} onFocus={(e) => e.target.select()} />
              <button className="btn" onClick={() => navigator.clipboard?.writeText(freshInvite)}>Copy</button>
            </div>
          </div>
        )}

        {!invites && loading && <Loading>Loading invitations…</Loading>}
        {invites && invites.length > 0 && (
          <table className="table">
            <thead>
              <tr><th>Email</th><th>Role</th><th>Expires</th><th>Status</th><th></th></tr>
            </thead>
            <tbody>
              {invites.map((inv) => (
                <tr key={inv.ID}>
                  <td>{inv.Email || <span className="hint">any address</span>}</td>
                  <td>{inv.IsAdmin ? <span className="badge">admin</span> : "user"}</td>
                  <td>{formatDate(inv.ExpiresAt)}</td>
                  <td>{inv.AcceptedAt ? <span className="badge">used</span> : "pending"}</td>
                  <td style={{ textAlign: "right" }}>
                    {!inv.AcceptedAt && (
                      <button className="btn sm danger"
                        onClick={() => act(() => api.adminRevokeInvite(inv.ID), "Invite revoked.")}>
                        Revoke
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        <h2>Users</h2>
        <p className="hint" style={{ marginBottom: 10 }}>
          An invite link is the better path where it is practical: the account owner
          chooses their own password and you never see it. Create an account directly
          for someone who will not deal with a link.
        </p>
        <div style={{ display: "flex", gap: 6, marginBottom: 12, flexWrap: "wrap" }}>
          <input className="input" style={{ flex: 1, minWidth: 180 }} placeholder="their@email.address"
            value={newUser.email} onChange={(e) => setNewUser({ ...newUser, email: e.target.value })} />
          <input className="input" style={{ minWidth: 140 }} placeholder="Display name"
            value={newUser.displayName} onChange={(e) => setNewUser({ ...newUser, displayName: e.target.value })} />
          <input className="input" style={{ minWidth: 160 }} type="password" placeholder="Temporary password"
            autoComplete="new-password"
            value={newUser.password} onChange={(e) => setNewUser({ ...newUser, password: e.target.value })} />
          <label className="btn" style={{ cursor: "pointer" }}>
            <input type="checkbox" checked={newUser.isAdmin}
              onChange={(e) => setNewUser({ ...newUser, isAdmin: e.target.checked })} />
            Administrator
          </label>
          <button className="btn primary"
            disabled={!newUser.email.trim() || !newUser.password}
            onClick={() => act(async () => {
              await api.adminCreateUser(
                newUser.email.trim(), newUser.password,
                newUser.displayName.trim(), newUser.isAdmin,
              );
              setNewUser({ email: "", password: "", displayName: "", isAdmin: false });
            }, "Account created. Tell them to change the password at first sign-in.")}>
            Create account
          </button>
        </div>
        {!loadedUsers && loading && <Loading>Loading users and their storage…</Loading>}
        {loadedUsers && <table className="table stack">
          <thead>
            <tr><th>Email</th><th>Name</th><th>Role</th><th>Status</th><th>Storage</th><th></th></tr>
          </thead>
          <tbody>
            {users.map((u) => (
              <tr key={u.id}>
                <td>{u.email}</td>
                <td>{u.displayName}</td>
                <td>{u.isAdmin ? <span className="badge">admin</span> : "user"}</td>
                <td>{u.disabled ? <span className="badge warn">disabled</span>
                  : u.emailUnverified ? <span className="badge warn" title="Waiting for the email confirmation link; removed if it expires">unconfirmed</span>
                  : "active"}</td>
                <td style={{ whiteSpace: "nowrap" }}>
                  {formatBytes(u.usageBytes)} of{" "}
                  <input
                    type="number" min={0} step={0.1}
                    value={quotaEdits[u.id] ?? (u.quotaBytes ? String(u.quotaBytes / 1e9) : "")}
                    placeholder="no limit"
                    onChange={(e) => setQuotaEdits({ ...quotaEdits, [u.id]: e.target.value })}
                    style={{ width: 70 }}
                  />{" GB "}
                  <button className="btn sm"
                    onClick={() => act(async () => {
                      const gb = parseFloat(quotaEdits[u.id] ?? "");
                      const bytes = Number.isFinite(gb) && gb > 0 ? Math.round(gb * 1e9) : 0;
                      await api.adminSetQuota(u.id, bytes);
                      const next = { ...quotaEdits };
                      delete next[u.id];
                      setQuotaEdits(next);
                    }, "Quota updated.")}>
                    Set
                  </button>
                </td>
                <td><div className="row-actions">
                  <button className="btn sm"
                    onClick={() => act(() => api.adminSetAdmin(u.id, !u.isAdmin),
                      u.isAdmin ? "Admin rights removed." : "Admin rights granted.")}>
                    {u.isAdmin ? "Demote" : "Make admin"}
                  </button>{" "}
                  <button className="btn sm"
                    onClick={() => act(() => api.adminSetDisabled(u.id, !u.disabled),
                      u.disabled ? "Account enabled." : "Account disabled.")}>
                    {u.disabled ? "Enable" : "Disable"}
                  </button>{" "}
                  <button className="btn sm"
                    onClick={() => {
                      // Confirmed because it removes someone else's second
                      // factor: recoverable, but not something to do by a stray
                      // click on the wrong row.
                      if (confirm(`Remove two-factor authentication for ${u.email}? They will sign in with their password alone until they set it up again.`)) {
                        void act(() => api.adminResetTwoFactor(u.id),
                          `Two-factor authentication reset for ${u.email}.`);
                      }
                    }}>
                    Reset 2FA
                  </button>{" "}
                  <button className="btn sm"
                    onClick={() => void setTempPassword(u.id, u.email)}>
                    Set password
                  </button>{" "}
                  <button className="btn sm danger"
                    onClick={() => setDeleting(u)}>
                    Delete
                  </button>
                </div></td>
              </tr>
            ))}
          </tbody>
        </table>}

        {deleting && (
          <DeleteUserDialog user={deleting} users={users} onClose={() => setDeleting(null)}
            onDeleted={() => {
              setDeleting(null);
              void act(async () => {}, `Deleted the account ${deleting.email}. Files stay in their folders on the server.`);
            }}
            onChanged={load} />
        )}

        <h2>Storage</h2>
        <DiskBreakdown liveBytes={stats?.localLiveBytes} />
        {stats && <ScanStatus spaces={stats.spaces} onFinished={load} />}
        <div style={{ marginBottom: 10 }}>
          <button className="btn" onClick={() => act(() => api.adminScanAll(), "Rescan complete.")}>
            Rescan all spaces
          </button>
          <span className="hint" style={{ marginLeft: 10 }}>
            Picks up files added or removed outside FileYard, and new folders from FILEYARD_ATTACH.
          </span>
        </div>
        {!stats && loading && <Loading>Calculating the size of each space…</Loading>}
        {stats && (
          <table className="table">
            <thead>
              <tr><th>Space</th><th>Owner</th><th>Folder on disk</th><th>Size</th><th>Last scan</th></tr>
            </thead>
            <tbody>
              {stats.spaces.map((sp) => (
                <tr key={sp.id}>
                  <td>
                    {sp.name}
                    {sp.readOnly && (
                      <span title={sp.readOnly === "mount" ? "mounted read-only"
                        : sp.readOnly === "permission" ? "read-only: no write permission for the server's user"
                        : "read-only by configuration"}
                        style={{ marginLeft: 6, opacity: 0.6, verticalAlign: "middle" }}>
                        <Icon name="lock" size={13} />
                      </span>
                    )}
                  </td>
                  <td>
                    {/* A personal space is its owner's home, so the server
                        refuses to move it; show who it belongs to instead. */}
                    {sp.isPersonal ? (
                      users.find((u) => u.id === sp.ownerId)?.email ?? sp.ownerId
                    ) : (
                      <select className="input" style={{ maxWidth: 220, padding: "2px 6px" }}
                        value={sp.ownerId}
                        onChange={(e) => {
                          const to = users.find((u) => u.id === e.target.value);
                          if (!to) return;
                          void act(() => api.transferSpace(sp.id, to.id),
                            `${to.email} now owns ${sp.name}. Its files count towards their storage.`);
                        }}>
                        {users.filter((u) => !u.disabled || u.id === sp.ownerId).map((u) => (
                          <option key={u.id} value={u.id}>{u.email}</option>
                        ))}
                      </select>
                    )}
                  </td>
                  <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5 }}>{sp.folder}</td>
                  <td>{formatBytes(sp.bytes)}</td>
                  <td>{sp.scannedAt ? formatDate(sp.scannedAt) : "never"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        <Backups />
        <ReceivedBackups />

        <ContentIndex />

        {discovery?.enabled && (
          <DiscoveredFolders status={discovery} users={users} onChanged={load} />
        )}

        <StorageCheck />

        <BlockedIPs />

        <LoginAllowlist />

        <AuditLog />
      </div>
    </div>
  );
}

// On its own because the server walks the disk for it. It is not reloaded with
// the page after every admin action, and says how old its figures are.
function DiskBreakdown({ liveBytes }: { liveBytes?: number }) {
  const [usage, setUsage] = useState<Awaited<ReturnType<typeof api.adminDiskUsage>> | null>(null);
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async (refresh: boolean) => {
    setBusy(true);
    try {
      setUsage(await api.adminDiskUsage(refresh));
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not measure disk usage");
    } finally {
      setBusy(false);
    }
  }, []);
  useEffect(() => { void load(false); }, [load]);

  return (
    <div className="card" style={{ marginBottom: 14 }}>
      <h3 style={{ marginTop: 0 }}>FileYard disk breakdown</h3>
      {error && <div className="banner error">{error}</div>}
      {busy && (
        <Loading>Measuring trash, versions and previews on disk. This can take a minute on a large library.</Loading>
      )}
      {usage && (
        <div style={{ display: "flex", gap: 24, flexWrap: "wrap", marginBottom: 10 }}>
          <Stat label="Live files on this server" value={liveBytes === undefined ? "…" : formatBytes(liveBytes)} />
          <Stat label="Trash" value={formatBytes(usage.trashBytes)} />
          <Stat label="Versions" value={formatBytes(usage.versionBytes)} />
          <Stat label="Generated previews" value={formatBytes(usage.previewBytes)} />
          <Stat label="Temporary uploads" value={formatBytes(usage.temporaryBytes)} />
          <Stat label="Database and index" value={formatBytes(usage.databaseBytes)} />
        </div>
      )}
      {!busy && (
        <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
          <button className="btn sm" onClick={() => void load(true)}>{usage ? "Measure again" : "Try again"}</button>
          {usage && <span className="hint">Measured {formatDate(usage.measuredAt)}</span>}
        </div>
      )}
    </div>
  );
}

// Polled rather than loaded with the rest of the page: a first scan of a large
// tree runs for minutes, and the file it is on is the only sign it is moving.
// The endpoint reads in-memory state, so a short interval costs nothing.
function ScanStatus({ spaces, onFinished }: {
  spaces: Stats["spaces"];
  onFinished: () => Promise<void> | void;
}) {
  const [status, setStatus] = useState<Awaited<ReturnType<typeof api.adminScanStatus>> | null>(null);

  useEffect(() => {
    let cancelled = false;
    let wasRunning = false;
    let timer: ReturnType<typeof setTimeout>;
    const tick = async () => {
      try {
        const s = await api.adminScanStatus();
        if (cancelled) return;
        setStatus(s);
        const running = s.running.length > 0;
        // The space table's "Last scan" column comes from the stats call.
        if (wasRunning && !running) void onFinished();
        wasRunning = running;
      } catch {
        // Leave the last known state on screen; the next tick retries.
      }
      if (!cancelled) timer = setTimeout(tick, wasRunning ? 1000 : 5000);
    };
    void tick();
    return () => { cancelled = true; clearTimeout(timer); };
  }, [onFinished]);

  if (!status) return null;
  const name = (id: string) => spaces.find((sp) => sp.id === id)?.name ?? id;

  return (
    <div className="card" style={{ marginBottom: 14 }}>
      <div className="hint">
        Last full rescan:{" "}
        <strong>{status.lastFullScanAt ? formatDate(status.lastFullScanAt) : "not since the server started"}</strong>
      </div>
      {status.running.map((r) => (
        <div key={r.spaceId} style={{ marginTop: 6 }}>
          Scanning <strong>{name(r.spaceId)}</strong> — {r.items.toLocaleString()}{" "}
          {r.items === 1 ? "item" : "items"} so far, started {formatDate(r.startedAt)}
          <div className="hint" style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}
               title={r.current}>
            {r.current || "starting…"}
          </div>
        </div>
      ))}
    </div>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <div style={{ fontSize: 22, fontWeight: 650 }}>{value}</div>
      <div className="hint">{label}</div>
    </div>
  );
}

type Stats = NonNullable<Awaited<ReturnType<typeof api.adminStats>>>;

// How out-of-band changes reach the index, and what it costs.
//
// This is the one piece of operational state a user cannot infer from the file
// listing: when the watcher is off, a file copied in over rsync is genuinely
// absent from search and listings until the next scan, and without saying so
// the app just looks broken.
type Setting = Awaited<ReturnType<typeof api.adminSettings>>["settings"][number];

function WatcherPanel({
  stats, rescan, onSaved,
}: {
  stats: Stats;
  rescan?: Setting;
  onSaved: () => Promise<void> | void;
}) {
  const { watcher, watchMode } = stats;
  const rescanInterval = rescan?.value ?? stats.rescanInterval;

  return (
    <div style={{
      border: "1px solid var(--border)", borderRadius: 8,
      padding: "12px 14px", marginBottom: 16,
    }}>
      <h2 style={{ marginTop: 0 }}>Detecting files added outside FileYard</h2>

      {watcher.running ? (
        <p className="hint">
          <strong>Live watching is on.</strong> Files copied in over rsync, SMB, or a
          shell appear within a few seconds. Watching {watcher.watchDirs.toLocaleString()}{" "}
          {watcher.watchDirs === 1 ? "folder" : "folders"}.
        </p>
      ) : (
        <p className="hint">
          <strong>Live watching is off{watchMode === "false" ? " (disabled in configuration)" : ""}.</strong>{" "}
          {watcher.reason}
          <br />
          Changes made outside FileYard appear at the next scan — up to{" "}
          <strong>{rescanInterval}</strong> later.
        </p>
      )}

      <p className="hint">
        A full rescan runs every <strong>{rescanInterval}</strong> regardless, because a
        watcher can miss changes and the scan is what catches them. Shortening it
        (<code>FILEYARD_RESCAN_INTERVAL</code>) makes new files appear sooner, at the cost
        of walking the whole tree and checking every file that often.
        {!watcher.running && (
          <>
            {" "}
            On a network mount that walk goes over the network, so on a large tree a very
            short interval can cost more than it gains — start around 5m and adjust.
          </>
        )}{" "}
        “Rescan all spaces” below runs one immediately.
      </p>

      {rescan && <RescanIntervalField setting={rescan} onSaved={onSaved} />}
    </div>
  );
}

// The interval is editable only when the operator did not pin it. When they did,
// the field is disabled and names the flag or variable holding it, because the
// alternative -- accepting an edit that reverts at the next restart -- looks
// like the app losing the setting.
function RescanIntervalField({
  setting, onSaved,
}: {
  setting: Setting;
  onSaved: () => Promise<void> | void;
}) {
  const [value, setValue] = useState(setting.value);
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState("");
  const [ok, setOk] = useState("");

  useEffect(() => { setValue(setting.value); }, [setting.value]);

  async function save() {
    setSaving(true);
    setErr("");
    setOk("");
    try {
      await api.adminUpdateSetting(setting.key, value.trim());
      setOk("Saved. It takes effect after the current interval elapses.");
      await onSaved();
    } catch (e: any) {
      setErr(e.message || "Could not save that value");
    } finally {
      setSaving(false);
    }
  }

  return (
    <div style={{ marginTop: 12 }}>
      <label className="hint" style={{ display: "block", marginBottom: 5 }}>
        Rescan every
      </label>
      <div style={{ display: "flex", gap: 6, alignItems: "center", flexWrap: "wrap" }}>
        <input
          className="input"
          style={{ width: 120 }}
          value={value}
          disabled={!setting.editable || saving}
          onChange={(e) => setValue(e.target.value)}
          onKeyDown={(e) => { if (e.key === "Enter" && setting.editable) void save(); }}
        />
        {setting.editable && (
          <button
            className="btn primary"
            onClick={() => void save()}
            disabled={saving || value.trim() === setting.value}
          >
            {saving ? <span className="spin" /> : "Save"}
          </button>
        )}
        <span className="hint">
          {setting.editable
            ? `Between ${setting.min} and ${setting.max}. For example 15m, 1h, or 6h.`
            : `Set by ${setting.pinnedBy} — change it there, not here.`}
        </span>
      </div>
      {err && <div className="banner error" style={{ marginTop: 8 }}>{err}</div>}
      {ok && <div className="banner info" style={{ marginTop: 8 }}>{ok}</div>}
    </div>
  );
}

// Addresses the sign-in throttle is holding. Each time one uses up its attempts
// the lock doubles (up to a day), and the address is only forgotten after a
// quiet day, so this also lists ones that have served their time but would be
// locked longer next time. A lock on an account is separate and not listed.
// Folders found from FILEYARD_ATTACH. Discovery grants nobody access: each
// folder waits here until an admin names its owner (or, on a single-user
// install, goes to that user automatically).
function DiscoveredFolders({ status, users, onChanged }: {
  status: DiscoveryStatus; users: AdminUser[]; onChanged: () => Promise<void>;
}) {
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [owner, setOwner] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const active = users.filter((u) => !u.disabled);

  function toggle(path: string) {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(path)) next.delete(path); else next.add(path);
      return next;
    });
  }

  async function assign() {
    setBusy(true);
    try {
      await api.adminAssignDiscovered([...selected], owner);
      setSelected(new Set());
      setError("");
      await onChanged();
    } catch (err: any) {
      setError(err.message || "Could not assign those folders");
    } finally {
      setBusy(false);
    }
  }

  const allSelected = status.pending.length > 0 && selected.size === status.pending.length;

  return (
    <>
      <h2 id="discovered-folders">Discovered folders</h2>
      <p className="hint" style={{ marginBottom: 10 }}>
        Folders on the server listed in <code>FILEYARD_ATTACH</code>. Each becomes a space once
        it has an owner. A folder that goes missing is hidden at once and its space is removed
        after 24 hours, unless every folder under an entry vanished together -- that is treated
        as a mount problem and nothing is removed.
      </p>
      {error && <div className="banner error">{error}</div>}

      <table className="table" style={{ marginBottom: 14 }}>
        <thead>
          <tr><th>Entry</th><th>Folders</th><th>Options</th><th>Status</th></tr>
        </thead>
        <tbody>
          {status.entries.map((e) => (
            <tr key={e.entry}>
              <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5 }}>{e.dir}{e.split ? "/*" : ""}</td>
              <td>{e.folders}</td>
              <td>{[e.readOnly && "read-only", e.noThumbs && "no thumbnails"].filter(Boolean).join(", ") || "--"}</td>
              <td>
                {e.error
                  ? <span className="badge warn" title={e.error}>cannot read</span>
                  : e.guarded
                    ? <span className="badge warn">every folder missing -- check the mount</span>
                    : <span className="hint">ok</span>}
              </td>
            </tr>
          ))}
        </tbody>
      </table>

      {status.pending.length === 0 ? (
        <p className="hint">No folder is waiting for an owner.</p>
      ) : (
        <>
          <table className="table">
            <thead>
              <tr>
                <th style={{ width: 28 }}>
                  <input type="checkbox" aria-label="Select all" checked={allSelected}
                    onChange={() => setSelected(allSelected ? new Set() : new Set(status.pending.map((p) => p.path)))} />
                </th>
                <th>Name</th><th>Folder</th><th>Found</th>
              </tr>
            </thead>
            <tbody>
              {status.pending.map((p) => (
                <tr key={p.path}>
                  <td><input type="checkbox" checked={selected.has(p.path)} onChange={() => toggle(p.path)} /></td>
                  <td>{p.name}</td>
                  <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5 }}>{p.path}</td>
                  <td style={{ whiteSpace: "nowrap" }}>{formatDate(p.firstSeen)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <div style={{ display: "flex", gap: 6, margin: "10px 0 14px", flexWrap: "wrap", alignItems: "center" }}>
            <select className="input" style={{ maxWidth: 280 }} value={owner} onChange={(e) => setOwner(e.target.value)}>
              <option value="">Choose an owner…</option>
              {active.map((u) => <option key={u.id} value={u.id}>{u.displayName || u.email} ({u.email})</option>)}
            </select>
            <button className="btn primary" disabled={!owner || selected.size === 0 || busy} onClick={() => void assign()}>
              {busy ? "Assigning…" : `Assign ${selected.size || ""} to owner`}
            </button>
          </div>
        </>
      )}

      {status.missing.length > 0 && (
        <>
          <h3>Missing</h3>
          <table className="table">
            <thead><tr><th>Space</th><th>Folder</th><th>Missing since</th></tr></thead>
            <tbody>
              {status.missing.map((m) => (
                <tr key={m.id}>
                  <td>{m.name}</td>
                  <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5 }}>{m.path}</td>
                  <td>{m.missingSince ? formatDate(m.missingSince) : "kept: its entry looks unmounted"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </>
  );
}

function BlockedIPs() {
  const [ips, setIps] = useState<BlockedIP[]>([]);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      setIps((await api.adminBlockedIPs()).ips ?? []);
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not read blocked addresses");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  async function unblock(ip: string) {
    try {
      await api.adminUnblockIP(ip);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not unblock that address");
    }
  }

  return (
    <>
      <h2>Blocked addresses</h2>
      <p className="hint" style={{ marginBottom: 10 }}>
        An address is blocked from signing in after 10 failed attempts, for 15 minutes,
        then 30, 1 hour and so on up to 24 hours. People already signed in are not affected.
      </p>
      {error && <div className="banner error">{error}</div>}
      <button className="btn" style={{ marginBottom: 10 }} onClick={() => void load()} disabled={loading}>
        {loading ? <span className="spin" /> : "Refresh"}
      </button>
      {ips.length === 0 ? (
        <p className="hint">No address is blocked or carrying recent lockouts.</p>
      ) : (
        <table className="table">
          <thead>
            <tr><th>Address</th><th>Status</th><th>Lockouts</th><th>Last attempt</th><th></th></tr>
          </thead>
          <tbody>
            {ips.map((b) => (
              <tr key={b.ip}>
                <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5 }}>{b.ip}</td>
                <td>
                  {b.blocked
                    ? <span className="badge">blocked until {formatDate(b.lockedUntil!)}</span>
                    : <span className="hint">not blocked now</span>}
                </td>
                <td>{b.strikes}</td>
                <td style={{ whiteSpace: "nowrap" }}>{formatDate(b.lastFailed)}</td>
                <td style={{ textAlign: "right" }}>
                  <button className="btn sm" onClick={() => void unblock(b.ip)}>
                    {b.blocked ? "Unblock" : "Forget"}
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

// Networks that are never locked out for failed sign-ins. The private ranges
// are there from the start so a home network cannot lock itself out; they are
// ordinary entries and can be removed. An account's own lockout still applies.
function LoginAllowlist() {
  const [entries, setEntries] = useState<AllowedNetwork[]>([]);
  const [cidr, setCidr] = useState("");
  const [note, setNote] = useState("");
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    try {
      setEntries((await api.adminLoginAllowlist()).entries ?? []);
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not read the allowlist");
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  async function add() {
    if (!cidr.trim()) return;
    try {
      await api.adminAllowNetwork(cidr.trim(), note.trim());
      setCidr("");
      setNote("");
      await load();
    } catch (err: any) {
      setError(err.message || "Could not add that network");
    }
  }

  async function remove(c: string) {
    try {
      await api.adminDisallowNetwork(c);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not remove that network");
    }
  }

  return (
    <>
      <h2>Never-block list</h2>
      <p className="hint" style={{ marginBottom: 10 }}>
        Addresses here are not blocked for failed sign-ins. Each account still locks for
        15 minutes after 10 wrong passwords. Behind a reverse proxy, turn on
        <code> --trust-proxy</code>; otherwise every visitor appears to come from the proxy,
        and these private ranges would exempt them all.
      </p>
      {error && <div className="banner error">{error}</div>}
      <div style={{ display: "flex", gap: 6, marginBottom: 10, flexWrap: "wrap" }}>
        <input className="input" style={{ width: 220 }} placeholder="203.0.113.7 or 203.0.113.0/24"
          value={cidr} onChange={(e) => setCidr(e.target.value)} />
        <input className="input" style={{ flex: 1, minWidth: 160 }} placeholder="Note (optional)"
          value={note} onChange={(e) => setNote(e.target.value)} />
        <button className="btn primary" onClick={() => void add()}>Add</button>
      </div>
      {entries.length > 0 && (
        <table className="table">
          <thead><tr><th>Network</th><th>Note</th><th></th></tr></thead>
          <tbody>
            {entries.map((e) => (
              <tr key={`${e.source ?? "db"}:${e.cidr}`}>
                <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5,
                  textDecoration: e.offBy ? "line-through" : undefined }}>{e.cidr}</td>
                <td>
                  {e.note}
                  {e.builtin && <span className="badge" style={{ marginLeft: 6 }}>built in</span>}
                  {e.offBy && <span className="hint" style={{ marginLeft: 6 }}>ignored: {e.offBy}</span>}
                  {e.source && <span className="hint" style={{ marginLeft: 6 }}>set by {e.source}</span>}
                </td>
                <td style={{ textAlign: "right" }}>
                  {!e.source && (
                    <button className="btn sm danger" onClick={() => void remove(e.cidr)}>Remove</button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

// Common actions, offered as a filter so the log is usable without knowing the
// action names. The list is deliberately short: the full set lives in
// internal/audit and grows, but these are what an admin actually looks for.
const AUDIT_FILTERS = [
  { value: "", label: "Everything" },
  { value: "login.failed", label: "Failed sign-ins" },
  { value: "login.success", label: "Successful sign-ins" },
  { value: "login.blocked", label: "Blocked sign-ins" },
  { value: "2fa.failed", label: "Failed 2FA codes" },
  { value: "passkey.added", label: "Passkeys added" },
  { value: "share.link_created", label: "Public links created" },
  { value: "share.grant_added", label: "Folders shared" },
  { value: "user.created", label: "Accounts created" },
  { value: "space.owner_changed", label: "Space owners changed" },
  { value: "settings.changed", label: "Settings changed" },
];

// The audit log answers "what happened to this account" months later, which is
// exactly when nobody remembers the details. Recent entries are queryable here;
// older ones are rotated to monthly files, listed below, because keeping years
// in the table would slow every query for data nobody filters on.
function AuditLog() {
  const [entries, setEntries] = useState<AuditEntry[]>([]);
  const [archives, setArchives] = useState<Awaited<ReturnType<typeof api.adminAuditArchives>> | null>(null);
  const [action, setAction] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [open, setOpen] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [log, arc] = await Promise.all([
        api.adminAudit({ action: action || undefined, limit: 200 }),
        api.adminAuditArchives(),
      ]);
      setEntries(log.entries ?? []);
      setArchives(arc);
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not read the audit log");
    } finally {
      setLoading(false);
    }
  }, [action]);

  useEffect(() => { if (open) void load(); }, [open, load]);

  if (!open) {
    return (
      <>
        <h2>Audit log</h2>
        <button className="btn" onClick={() => setOpen(true)}>Show audit log</button>
      </>
    );
  }

  return (
    <>
      <h2>Audit log</h2>
      {error && <div className="banner error">{error}</div>}

      <div style={{ display: "flex", gap: 6, marginBottom: 10, alignItems: "center", flexWrap: "wrap" }}>
        <select className="input" style={{ width: "auto" }}
          value={action} onChange={(e) => setAction(e.target.value)}>
          {AUDIT_FILTERS.map((f) => <option key={f.value} value={f.value}>{f.label}</option>)}
        </select>
        <button className="btn" onClick={() => void load()} disabled={loading}>
          {loading ? <span className="spin" /> : "Refresh"}
        </button>
        {archives && (
          <span className="hint">
            Kept queryable for {archives.retention}
            {archives.enabled ? "; older entries are archived to files below." : "; archiving is off, so older entries are deleted."}
          </span>
        )}
      </div>

      {entries.length === 0 ? (
        <p className="hint">Nothing recorded yet for this filter.</p>
      ) : (
        <table className="table">
          <thead>
            <tr><th>When</th><th>Action</th><th>User</th><th>Detail</th><th>From</th></tr>
          </thead>
          <tbody>
            {entries.map((e) => (
              <tr key={e.id}>
                <td style={{ whiteSpace: "nowrap" }}>{formatDate(e.at)}</td>
                <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5 }}>{e.action}</td>
                <td style={{ fontSize: 12.5 }}>{e.userId || <span className="hint">—</span>}</td>
                <td style={{ fontSize: 12.5 }}>{e.detail || e.path || ""}</td>
                <td style={{ fontSize: 12.5 }}>{e.ip}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}

      {archives && archives.archives && archives.archives.length > 0 && (
        <>
          <h2>Archived audit history</h2>
          <p className="hint" style={{ marginBottom: 10 }}>
            One JSONL file per month, ready to grep or feed to a log shipper.
          </p>
          <table className="table">
            <thead><tr><th>File</th><th>Size</th><th>Last written</th></tr></thead>
            <tbody>
              {archives.archives.map((a) => (
                <tr key={a.name}>
                  <td><a href={api.adminAuditArchiveURL(a.name)}>{a.name}</a></td>
                  <td>{formatBytes(a.bytes)}</td>
                  <td>{formatDate(a.modTime)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </>
  );
}


// Verifies the server can actually reach the files it is responsible for.
//
// The failure this catches is silent: files owned by a different uid are simply
// absent from listings and skipped by scans, with nothing anywhere saying why.
// Run on demand rather than on a timer, because it walks every space.
function ContentIndex() {
  const [stats, setStats] = useState<ContentIndexStats | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [message, setMessage] = useState("");

  const load = useCallback(() => {
    api.adminContentIndex()
      .then((s) => { setStats(s); setError(""); })
      .catch((err: any) => setError(err.message || "Could not read the content index size"));
  }, []);
  useEffect(load, [load]);

  async function clear() {
    if (!stats) return;
    const refill = stats.enabled
      ? " Content indexing is on, so the background sweep will start rebuilding it within a minute."
      : "";
    if (!confirm(`Delete the extracted text of ${stats.files.toLocaleString()} files (${formatBytes(stats.bytes)})?` +
      ` Files themselves are not touched.${refill}`)) return;
    setBusy(true);
    setError("");
    setMessage("");
    try {
      const res = await api.adminClearContentIndex();
      setMessage(`Removed indexed content for ${res.removed.toLocaleString()} files.`);
      load();
    } catch (err: any) {
      setError(err.message || "Could not clear the content index");
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <h2>Content index</h2>
      {error && <div className="banner error">{error}</div>}
      {message && <div className="banner">{message}</div>}
      {!stats && !error && <Loading>Measuring the content index…</Loading>}
      {stats && (
        <div className="card" style={{ marginBottom: 14 }}>
          <div style={{ display: "flex", gap: 24, flexWrap: "wrap", marginBottom: 10 }}>
            <Stat label={stats.bytesExact ? "Space in the database" : "Extracted text (tables and index add more)"}
              value={formatBytes(stats.bytes)} />
            <Stat label="Files with extracted text or metadata" value={stats.files.toLocaleString()} />
            <Stat label="Indexing" value={stats.enabled ? "On" : "Off"} />
          </div>
          <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
            <button className="btn danger" onClick={() => void clear()} disabled={busy || stats.files === 0}>
              {busy ? <span className="spin" /> : "Clear indexed content"}
            </button>
            <span className="hint">
              {stats.enabled
                ? "Text extracted from files so search and MCP can match inside them. It is rebuilt from the files."
                : "Indexing is off (FILEYARD_MCP_INDEX_CONTENT). This is text cached earlier or by MCP reading single files."}
              {" "}The database file keeps the freed space for reuse; it does not shrink on disk.
            </span>
          </div>
        </div>
      )}
    </>
  );
}

function StorageCheck() {
  const [report, setReport] = useState<Awaited<ReturnType<typeof api.adminSelfCheck>> | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function run() {
    setBusy(true);
    setError("");
    try {
      setReport(await api.adminSelfCheck());
    } catch (err: any) {
      setError(err.message || "The check could not be run");
    } finally {
      setBusy(false);
    }
  }

  const mark = (s: string) => (s === "ok" ? "\u2713" : s === "warning" ? "!" : "\u2717");
  const colour = (s: string) =>
    s === "ok" ? "var(--ok, #2e7d32)" : s === "warning" ? "var(--warn, #b26a00)" : "var(--danger, #c62828)";

  return (
    <>
      <h2>Storage check</h2>
      <div style={{ display: "flex", gap: 10, alignItems: "center", marginBottom: 10, flexWrap: "wrap" }}>
        <button className="btn" onClick={() => void run()} disabled={busy}>
          {busy ? <span className="spin" /> : "Run check"}
        </button>
        <span className="hint">
          Confirms every space is readable and writable by the account the server runs as.
        </span>
      </div>

      {error && <div className="banner error">{error}</div>}

      {report && (
        <>
          <p className="hint" style={{ marginBottom: 8 }}>
            Running as <strong>{report.username || "?"}</strong> (uid {report.uid}, gid {report.gid}).
          </p>
          <table className="table">
            <tbody>
              {report.checks.map((c) => (
                <tr key={c.name}>
                  <td style={{ width: 24, color: colour(c.status), fontWeight: 700 }}>{mark(c.status)}</td>
                  <td style={{ whiteSpace: "nowrap" }}>{c.name}</td>
                  <td style={{ fontSize: 12.5 }}>
                    {c.detail}
                    {c.fix && (
                      <div className="hint" style={{ marginTop: 3 }}>{c.fix}</div>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </>
  );
}
