import { useCallback, useEffect, useState } from "react";
import { api, formatBytes, formatDate, type Invite, type User } from "../api";

export function AdminView() {
  const [users, setUsers] = useState<User[]>([]);
  const [invites, setInvites] = useState<Invite[]>([]);
  const [stats, setStats] = useState<Awaited<ReturnType<typeof api.adminStats>> | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  const [inviteEmail, setInviteEmail] = useState("");
  const [inviteAdmin, setInviteAdmin] = useState(false);
  const [freshInvite, setFreshInvite] = useState("");

  const load = useCallback(async () => {
    try {
      const [u, i, s] = await Promise.all([api.adminUsers(), api.adminInvites(), api.adminStats()]);
      setUsers(u.users ?? []);
      setInvites(i.invites ?? []);
      setStats(s);
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not load administration data");
    }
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
      <div className="page">
        <h1>Administration</h1>
        {error && <div className="banner error">{error}</div>}
        {notice && <div className="banner info">{notice}</div>}

        {stats && (
          <div style={{ display: "flex", gap: 24, marginBottom: 8, flexWrap: "wrap" }}>
            <Stat label="Users" value={String(stats.userCount)} />
            <Stat label="Spaces" value={String(stats.spaceCount)} />
            <Stat label="Indexed data" value={formatBytes(stats.totalBytes)} />
          </div>
        )}

        <h2>Invitations</h2>
        <p className="hint" style={{ marginBottom: 10 }}>
          Dormer does not send email unless SMTP is configured. Create an invite and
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

        {invites.length > 0 && (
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
        <table className="table">
          <thead>
            <tr><th>Email</th><th>Name</th><th>Role</th><th>Status</th><th></th></tr>
          </thead>
          <tbody>
            {users.map((u) => (
              <tr key={u.id}>
                <td>{u.email}</td>
                <td>{u.displayName}</td>
                <td>{u.isAdmin ? <span className="badge">admin</span> : "user"}</td>
                <td>{u.disabled ? <span className="badge warn">disabled</span> : "active"}</td>
                <td style={{ textAlign: "right", whiteSpace: "nowrap" }}>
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
                  <button className="btn sm danger"
                    onClick={() => act(() => api.adminDeleteUser(u.id),
                      "Account deleted. Their files remain on disk.")}>
                    Delete
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>

        <h2>Storage</h2>
        <div style={{ marginBottom: 10 }}>
          <button className="btn" onClick={() => act(() => api.adminScanAll(), "Rescan complete.")}>
            Rescan all spaces
          </button>
          <span className="hint" style={{ marginLeft: 10 }}>
            Picks up files added or removed outside Dormer.
          </span>
        </div>
        {stats && (
          <table className="table">
            <thead>
              <tr><th>Space</th><th>Folder on disk</th><th>Size</th><th>Last scan</th></tr>
            </thead>
            <tbody>
              {stats.spaces.map((sp) => (
                <tr key={sp.id}>
                  <td>{sp.name}</td>
                  <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5 }}>spaces/{sp.slug}</td>
                  <td>{formatBytes(sp.bytes)}</td>
                  <td>{sp.scannedAt ? formatDate(sp.scannedAt) : "never"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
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
