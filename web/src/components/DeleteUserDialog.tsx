import { useEffect, useState } from "react";
import { api, type AdminUser, type OwnedSpace } from "../api";
import { Loading } from "./Loading";
import { Modal } from "./Modal";

const DROP = "drop";

export function DeleteUserDialog({ user, users, onClose, onDeleted, onChanged }: {
  user: AdminUser;
  users: AdminUser[];
  onClose: () => void;
  onDeleted: () => void;
  /** Called when spaces moved but the account is still there. */
  onChanged: () => void;
}) {
  const [spaces, setSpaces] = useState<OwnedSpace[] | null>(null);
  // Space id to the new owner's id, or DROP. A space others use has no
  // default: either answer changes something for them.
  const [plan, setPlan] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    api.adminUserSpaces(user.id).then((r) => {
      setSpaces(r.spaces);
      setPlan(Object.fromEntries(r.spaces
        .filter((sp) => sp.isPersonal || sp.others === 0).map((sp) => [sp.id, DROP])));
    }).catch((err) => setError(err.message || "Could not load this person's spaces"));
  }, [user.id]);

  const heirs = users.filter((u) => u.id !== user.id && !u.disabled);

  async function confirm() {
    if (!spaces || busy) return;
    const open = spaces.filter((sp) => !plan[sp.id]);
    if (open.length > 0) {
      setError(`Choose what happens to ${open.map((sp) => sp.name).join(", ")}.`);
      return;
    }
    setBusy(true);
    setError("");
    let moved = false;
    try {
      for (const sp of spaces) {
        if (plan[sp.id] === DROP) continue;
        await api.transferSpace(sp.id, plan[sp.id]);
        moved = true;
      }
      await api.adminDeleteUser(user.id, spaces.filter((sp) => plan[sp.id] === DROP).map((sp) => sp.id));
      onDeleted();
    } catch (err: any) {
      setError(`${err.message || "That did not work"}. The account was not deleted.`);
      setBusy(false);
      if (moved) {
        onChanged();
        api.adminUserSpaces(user.id).then((r) => setSpaces(r.spaces)).catch(() => {});
      }
    }
  }

  return (
    <Modal title={`Delete ${user.email}?`} danger wide onClose={onClose}
      confirmLabel={busy ? "Deleting…" : "Delete account"}
      onConfirm={spaces ? () => void confirm() : undefined}>
      <p>
        They are signed out everywhere, and the share links and folder shares they made stop
        working. This cannot be undone. To only keep them out, use Disable instead.
      </p>
      {!spaces && !error && <Loading>Loading their spaces…</Loading>}
      {spaces && spaces.length > 0 && (
        <>
          <p>
            Spaces you do not hand over disappear from FileYard for everyone. No files are deleted:
            they stay where they are stored.
          </p>
          <table className="table stack">
            <thead><tr><th>Space</th><th>Stored in</th><th>What happens</th></tr></thead>
            <tbody>
              {spaces.map((sp) => (
                <tr key={sp.id}>
                  <td>
                    {sp.name}
                    {sp.others > 0 && (
                      <div className="hint">
                        used by {sp.others === 1 ? "1 other person" : `${sp.others} other people`}
                      </div>
                    )}
                  </td>
                  <td style={{ fontFamily: "ui-monospace, monospace", fontSize: 12.5 }}>{sp.folder}</td>
                  <td>
                    {sp.isPersonal ? (
                      <>
                        Disappears
                        <div className="hint">A personal space cannot be handed over.</div>
                      </>
                    ) : (
                      <select className="input" value={plan[sp.id] ?? ""} disabled={busy}
                        aria-label={`What happens to ${sp.name}`}
                        onChange={(e) => { setPlan({ ...plan, [sp.id]: e.target.value }); setError(""); }}>
                        {!plan[sp.id] && <option value="">Choose…</option>}
                        <option value={DROP}>
                          {sp.others > 0 ? "Disappears, others lose access" : "Disappears"}
                        </option>
                        {heirs.map((u) => <option key={u.id} value={u.id}>New owner: {u.email}</option>)}
                      </select>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      {error && <div className="banner error" role="alert">{error}</div>}
    </Modal>
  );
}
