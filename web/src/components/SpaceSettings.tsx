import { useCallback, useEffect, useState } from "react";
import { api, formatDate, isShareInvite, type Member, type Role, type Space } from "../api";
import { UserPicker } from "./UserPicker";

// Everything about a space that is not its files: who is in it, what it is
// called, and removing it.
//
// Membership is whole-space access, distinct from the per-folder grants in
// ShareDialog. Both existed in the API from the start; this is the first UI for
// membership, without which a shared space could be created but never populated.
export function SpaceSettings({
  space,
  currentUserId,
  onClose,
  onChanged,
  onDeleted,
}: {
  space: Space;
  currentUserId: string;
  onClose: () => void;
  onChanged: () => void;
  onDeleted: () => void;
}) {
  const [members, setMembers] = useState<Member[]>([]);
  const [name, setName] = useState(space.name);
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<Role>("viewer");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [confirmOwner, setConfirmOwner] = useState<Member | null>(null);

  const isOwner = space.ownerId === currentUserId;
  const canManage = space.role === "manager";

  const load = useCallback(async () => {
    try {
      const res = await api.listMembers(space.id);
      setMembers(res.members ?? []);
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not load members");
    }
  }, [space.id]);

  useEffect(() => {
    void load();
  }, [load]);

  async function addMember() {
    const addr = email.trim();
    if (!addr) return;
    try {
      const res = await api.addMember(space.id, addr, role);
      setEmail("");
      setNotice(isShareInvite(res)
        ? `${res.note}${res.emailed ? "" : " " + res.url}`
        : `${addr} now has access to this space.`);
      setError("");
      await load();
      onChanged();
    } catch (err: any) {
      setError(err.message || "Could not add that person");
    }
  }

  async function removeMember(userId: string) {
    try {
      await api.removeMember(space.id, userId);
      setNotice("Access removed.");
      setError("");
      await load();
      onChanged();
    } catch (err: any) {
      setError(err.message || "Could not remove that person");
    }
  }

  async function transfer(m: Member) {
    try {
      await api.transferSpace(space.id, m.userId);
      setConfirmOwner(null);
      setNotice(`${m.displayName || m.email} now owns this space. You can still manage it.`);
      setError("");
      await load();
      onChanged();
    } catch (err: any) {
      setConfirmOwner(null);
      setError(err.message || "Could not transfer the space");
    }
  }

  async function rename() {
    const next = name.trim();
    if (!next || next === space.name) return;
    try {
      await api.renameSpace(space.id, next);
      setNotice("Space renamed.");
      setError("");
      onChanged();
    } catch (err: any) {
      setError(err.message || "Could not rename the space");
    }
  }

  async function remove() {
    try {
      const res = await api.deleteSpace(space.id);
      setNotice(res.note);
      onDeleted();
    } catch (err: any) {
      setError(err.message || "Could not delete the space");
      setConfirmDelete(false);
    }
  }

  return (
    <div className="modal-backdrop" onClick={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div className="modal" style={{ maxWidth: 560 }} role="dialog" aria-modal="true">
        <h2>{space.name}</h2>
        <p className="sub">
          {space.isPersonal ? "Your personal space" : "Shared space"} &middot; on disk at{" "}
          <code>spaces/{space.slug}</code>
        </p>

        {error && <div className="banner error" style={{ margin: "0 0 14px" }}>{error}</div>}
        {notice && <div className="banner info" style={{ margin: "0 0 14px", wordBreak: "break-all" }}>{notice}</div>}

        {canManage && <VersioningToggle spaceId={space.id} />}
        {canManage && <BackupStatusLine spaceId={space.id} />}

        <h3 style={{ fontSize: 13.5, margin: "0 0 8px" }}>People with access</h3>
        <p className="hint" style={{ marginBottom: 10 }}>
          Members can reach the whole space. To share a single folder instead, use
          the share button on that folder.
        </p>

        {canManage && (
          <div style={{ display: "flex", gap: 6, marginBottom: 12 }}>
            <UserPicker
              spaceId={space.id}
              value={email}
              onChange={setEmail}
              onSubmit={() => void addMember()}
              exclude={members.map((m) => m.email)}
            />
            <select className="input" value={role} onChange={(e) => setRole(e.target.value as Role)}>
              <option value="viewer">Can view</option>
              <option value="editor">Can edit</option>
              <option value="manager">Can manage</option>
            </select>
            <button className="btn primary" onClick={addMember}>Add</button>
          </div>
        )}

        <table className="table">
          <tbody>
            {members.map((m) => (
              <tr key={m.userId}>
                <td>
                  {m.displayName || m.email}
                  {m.displayName && (
                    <div className="hint">{m.email}</div>
                  )}
                </td>
                <td>
                  <span className="badge">{m.role}</span>
                  {m.isOwner && <span className="badge" style={{ marginLeft: 4 }}>owner</span>}
                </td>
                <td style={{ textAlign: "right" }}>
                  {/* The owner cannot be removed — the server refuses it too,
                      since a space with no manager is unrecoverable. */}
                  {isOwner && !space.isPersonal && !m.isOwner && (
                    <button className="btn sm" style={{ marginRight: 6 }} onClick={() => setConfirmOwner(m)}>
                      Make owner
                    </button>
                  )}
                  {canManage && !m.isOwner && (
                    <button className="btn sm danger" onClick={() => removeMember(m.userId)}>
                      Remove
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>

        {confirmOwner && (
          <div className="banner warn" style={{ margin: "12px 0 0", display: "block" }}>
            <p style={{ margin: "0 0 10px" }}>
              Make {confirmOwner.displayName || confirmOwner.email} the owner of
              &ldquo;{space.name}&rdquo;? Its files will count towards their storage
              instead of yours, and only they will be able to delete it. You stay a
              manager, and they can remove you.
            </p>
            <button className="btn primary" onClick={() => void transfer(confirmOwner)}>Transfer ownership</button>{" "}
            <button className="btn" onClick={() => setConfirmOwner(null)}>Cancel</button>
          </div>
        )}

        {canManage && (
          <>
            <h3 style={{ fontSize: 13.5, margin: "22px 0 8px" }}>Name</h3>
            <div style={{ display: "flex", gap: 6 }}>
              <input className="input" style={{ flex: 1 }} value={name}
                onChange={(e) => setName(e.target.value)} />
              <button className="btn" onClick={rename} disabled={!name.trim() || name === space.name}>
                Rename
              </button>
            </div>
            <p className="hint" style={{ marginTop: 6 }}>
              The folder on disk keeps its current name, so any backup script
              pointed at <code>spaces/{space.slug}</code> keeps working.
            </p>
          </>
        )}

        {isOwner && (
          <>
            <h3 style={{ fontSize: 13.5, margin: "22px 0 8px" }}>Delete space</h3>
            {!confirmDelete ? (
              <button className="btn danger" onClick={() => setConfirmDelete(true)}>
                Delete this space
              </button>
            ) : (
              <div className="banner warn" style={{ margin: 0 }}>
                <p style={{ margin: "0 0 10px" }}>
                  {space.isPersonal
                    ? <>Remove your personal space &ldquo;{space.name}&rdquo;? It is not recreated.</>
                    : <>Remove &ldquo;{space.name}&rdquo; and everyone&rsquo;s access to it?</>}
                  <strong> The files are not deleted</strong> — they stay on disk at{" "}
                  <code>spaces/{space.slug}</code>.
                </p>
                <button className="btn danger" onClick={remove}>Yes, remove it</button>{" "}
                <button className="btn" onClick={() => setConfirmDelete(false)}>Cancel</button>
              </div>
            )}
          </>
        )}

        <div className="modal-actions">
          <button className="btn" onClick={onClose}>Done</button>
        </div>
      </div>
    </div>
  );
}


// Whether this space keeps previous copies of overwritten files.
//
// Three states, not two: "follow the server default" is distinct from an
// explicit yes or no, because an admin changing the default should move the
// spaces that never expressed a preference and leave the others alone.
function VersioningToggle({ spaceId }: { spaceId: string }) {
  const [state, setState] = useState<Awaited<ReturnType<typeof api.spaceVersioning>> | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  const load = useCallback(async () => {
    try {
      setState(await api.spaceVersioning(spaceId));
    } catch (e: any) {
      setErr(e.message || "Could not read the versioning setting");
    }
  }, [spaceId]);

  useEffect(() => { void load(); }, [load]);

  if (!state) return null;

  const value = state.override === null ? "inherit" : state.override ? "on" : "off";

  async function change(next: string) {
    setBusy(true);
    setErr("");
    try {
      await api.setSpaceVersioning(spaceId, next === "inherit" ? null : next === "on");
      await load();
    } catch (e: any) {
      setErr(e.message || "Could not change that setting");
    } finally {
      setBusy(false);
    }
  }

  // Storage that cannot keep history at all is a different situation from
  // history being switched off, and gets different wording: there is nothing
  // here for the admin to toggle, only somewhere else to go.
  if (!state.supported) {
    return (
      <div style={{ marginBottom: 16 }}>
        <h3 style={{ fontSize: 13.5, margin: "0 0 8px" }}>File history</h3>
        <div className="banner warn" style={{ margin: 0, display: "block" }}>
          <strong>Not available for this space&rsquo;s storage.</strong>
          <p style={{ margin: "6px 0 0" }}>{state.unsupportedReason}</p>
        </div>
      </div>
    );
  }

  return (
    <div style={{ marginBottom: 16 }}>
      <h3 style={{ fontSize: 13.5, margin: "0 0 8px" }}>File history</h3>
      <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
        <select className="input" style={{ width: "auto" }} value={value} disabled={busy}
          onChange={(e) => void change(e.target.value)}>
          <option value="inherit">
            Follow the server ({state.serverDefault ? "keeping history" : "no history"})
          </option>
          <option value="on">Keep previous versions</option>
          <option value="off">Do not keep versions</option>
        </select>
        <span className="hint">
          {state.effective
            ? `Keeping up to ${state.keep} versions per file for ${state.retention}.`
            : "Overwriting a file here replaces it with no way back."}
        </span>
      </div>
      <p className="hint" style={{ marginTop: 6 }}>
        History costs little on most filesystems &mdash; a version is usually a second
        name for the old file rather than a second copy &mdash; but a space full of
        large files that change often is where it adds up.
      </p>
      {err && <div className="banner error" style={{ marginTop: 8 }}>{err}</div>}
    </div>
  );
}

// Read-only: administrators decide what is backed up and where to. A manager
// needs to know whether the space would survive the server.
function BackupStatusLine({ spaceId }: { spaceId: string }) {
  const [state, setState] = useState<Awaited<ReturnType<typeof api.spaceBackup>>["backups"] | null>(null);
  const [err, setErr] = useState("");
  useEffect(() => {
    let gone = false;
    api.spaceBackup(spaceId)
      .then((r) => { if (!gone) setState(r.backups); })
      .catch((e: any) => { if (!gone) setErr(e.message || "Could not read the backup status"); });
    return () => { gone = true; };
  }, [spaceId]);

  if (!state && !err) return null;
  return (
    <div style={{ marginBottom: 16 }}>
      <h3 style={{ fontSize: 13.5, margin: "0 0 8px" }}>Backup</h3>
      {err && <div className="banner error" style={{ margin: 0 }}>{err}</div>}
      {state?.length === 0 && (
        <p className="hint">Not backed up by FileYard. An administrator can add this space to a backup.</p>
      )}
      {state?.map((b) => (
        <p key={b.profile} className="hint" style={{ margin: "0 0 4px" }}>
          <strong>{b.profile}</strong>:{" "}
          {b.lastOkAt ? `last complete backup ${formatDate(b.lastOkAt)}` : "no complete backup yet"}
          {b.lastStatus !== "ok" && b.lastStatus !== "" && " \u2014 the latest attempt was not complete"}
          {b.paused && " \u2014 paused by an administrator"}
        </p>
      ))}
    </div>
  );
}
