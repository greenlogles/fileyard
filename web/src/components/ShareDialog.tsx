import { useCallback, useEffect, useState } from "react";
import { api, isShareInvite, formatDate, type Entry, type Grant, type Role, type ShareLink } from "../api";
import { UserPicker } from "./UserPicker";

// Sharing has two independent halves: named users (a grant) and an unlisted
// public URL (a link). They are shown together because "share this folder" is
// one intent, but they are separate mechanisms with separate revocation.
export function ShareDialog({
  spaceId, entry, onClose,
}: {
  spaceId: string;
  entry: Entry;
  onClose: () => void;
}) {
  const [grants, setGrants] = useState<Grant[]>([]);
  const [links, setLinks] = useState<ShareLink[]>([]);
  const [error, setError] = useState("");
  const [inviteNote, setInviteNote] = useState("");

  const [email, setEmail] = useState("");
  const [role, setRole] = useState<Role>("viewer");

  const [mode, setMode] = useState<"read" | "drop">("read");
  const [password, setPassword] = useState("");
  const [expiryDays, setExpiryDays] = useState("");
  const [maxDownloads, setMaxDownloads] = useState("");
  const [freshURL, setFreshURL] = useState("");

  const load = useCallback(async () => {
    try {
      const [g, l] = await Promise.all([api.listGrants(spaceId), api.listLinks(spaceId)]);
      setGrants((g.grants ?? []).filter((x) => x.path === entry.path));
      setLinks((l.links ?? []).filter((x) => x.path === entry.path && !x.revokedAt));
    } catch (err: any) {
      setError(err.message || "Could not load sharing settings");
    }
  }, [spaceId, entry.path]);

  useEffect(() => { void load(); }, [load]);

  async function addPerson() {
    if (!email.trim()) return;
    try {
      const res = await api.addGrant(spaceId, entry.path, email.trim(), role);
      setEmail("");
      setError("");
      setInviteNote(isShareInvite(res) ? `${res.note}${res.emailed ? "" : " " + res.url}` : "");
      await load();
    } catch (err: any) {
      setError(err.message || "Could not share with that person");
    }
  }

  async function createLink() {
    try {
      const expiresAt = expiryDays
        ? new Date(Date.now() + Number(expiryDays) * 86400000).toISOString()
        : null;
      const res = await api.createLink(spaceId, {
        path: entry.path,
        mode,
        password: password || undefined,
        expiresAt,
        maxDownloads: maxDownloads ? Number(maxDownloads) : null,
      });
      // Shown once. The server stores only a hash, so this cannot be recovered.
      setFreshURL(res.url);
      setPassword("");
      setError("");
      await load();
    } catch (err: any) {
      setError(err.message || "Could not create the link");
    }
  }

  return (
    <div className="modal-backdrop" onClick={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div className="modal" style={{ maxWidth: 540 }} role="dialog" aria-modal="true">
        <h2>Share &ldquo;{entry.name}&rdquo;</h2>
        <p className="sub">{entry.isDir ? "Folder" : "File"} &middot; {entry.path || "space root"}</p>

        {error && <div className="banner error" style={{ margin: "0 0 14px" }}>{error}</div>}
        {inviteNote && <div className="banner info" style={{ margin: "0 0 14px", wordBreak: "break-all" }}>{inviteNote}</div>}

        <h3 style={{ fontSize: 13.5, margin: "0 0 8px" }}>People</h3>
        <div style={{ display: "flex", gap: 6, marginBottom: 10 }}>
          <UserPicker spaceId={spaceId} path={entry.path} value={email} onChange={setEmail}
            onSubmit={() => void addPerson()} exclude={grants.map((g) => g.userEmail)} />
          <select className="input" value={role} onChange={(e) => setRole(e.target.value as Role)}>
            <option value="viewer">Can view</option>
            <option value="editor">Can edit</option>
            <option value="manager">Can manage</option>
          </select>
          <button className="btn primary" onClick={addPerson}>Share</button>
        </div>
        {grants.length > 0 && (
          <table className="table" style={{ marginBottom: 18 }}>
            <tbody>
              {grants.map((g) => (
                <tr key={g.id}>
                  <td>
                    {g.userName || g.userEmail}
                    {g.userName && <div className="hint">{g.userEmail}</div>}
                  </td>
                  <td><span className="badge">{g.role}</span></td>
                  <td style={{ textAlign: "right" }}>
                    <button className="btn sm danger" onClick={async () => {
                      await api.removeGrant(g.id); await load();
                    }}>Remove</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        <h3 style={{ fontSize: 13.5, margin: "18px 0 8px" }}>Public link</h3>
        <p className="hint" style={{ marginBottom: 10 }}>
          Anyone with the link can open it. It is unlisted, not secret &mdash; add a
          password if the contents are sensitive.
        </p>

        <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 8, marginBottom: 10 }}>
          <div className="field" style={{ marginBottom: 0 }}>
            <label>Type</label>
            <select className="input" value={mode} onChange={(e) => setMode(e.target.value as "read" | "drop")}>
              <option value="read">Download &amp; view</option>
              {entry.isDir && <option value="drop">File drop (upload only)</option>}
            </select>
          </div>
          <div className="field" style={{ marginBottom: 0 }}>
            <label>Password (optional)</label>
            <input className="input" type="password" value={password}
              onChange={(e) => setPassword(e.target.value)} />
          </div>
          <div className="field" style={{ marginBottom: 0 }}>
            <label>Expires in (days)</label>
            <input className="input" type="number" min={1} placeholder="Never"
              value={expiryDays} onChange={(e) => setExpiryDays(e.target.value)} />
          </div>
          <div className="field" style={{ marginBottom: 0 }}>
            <label>Download limit</label>
            <input className="input" type="number" min={1} placeholder="Unlimited"
              value={maxDownloads} onChange={(e) => setMaxDownloads(e.target.value)} />
            <p className="sub">Previewing counts too. Repeats by one visitor within an hour count once.</p>
          </div>
        </div>
        <button className="btn" onClick={createLink}>Create link</button>

        {freshURL && (
          <div style={{ marginTop: 12 }}>
            <div className="banner warn" style={{ margin: "0 0 8px" }}>
              Copy this now &mdash; it cannot be shown again.
            </div>
            <div className="copy-row">
              <input className="input" readOnly value={freshURL} onFocus={(e) => e.target.select()} />
              <button className="btn" onClick={() => navigator.clipboard?.writeText(freshURL)}>Copy</button>
            </div>
          </div>
        )}

        {links.length > 0 && (
          <table className="table" style={{ marginTop: 14 }}>
            <thead>
              <tr><th>Type</th><th>Limits</th><th>Downloads</th><th></th></tr>
            </thead>
            <tbody>
              {links.map((l) => (
                <tr key={l.id}>
                  <td>
                    <span className="badge">{l.mode}</span>
                    {l.hasPassword && <span className="badge" style={{ marginLeft: 4 }}>password</span>}
                  </td>
                  <td style={{ fontSize: 12.5, color: "var(--text-muted)" }}>
                    {l.expiresAt ? `until ${formatDate(l.expiresAt)}` : "no expiry"}
                    {l.maxDownloads ? `, max ${l.maxDownloads}` : ""}
                  </td>
                  <td>{l.downloadCount}</td>
                  <td style={{ textAlign: "right" }}>
                    <button className="btn sm danger" onClick={async () => {
                      await api.deleteLink(l.id); await load();
                    }}>Revoke</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        <div className="modal-actions">
          <button className="btn" onClick={onClose}>Done</button>
        </div>
      </div>
    </div>
  );
}
