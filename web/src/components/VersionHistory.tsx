import { useCallback, useEffect, useState } from "react";
import { api, formatBytes, formatDate, type Entry } from "../api";
import { Modal } from "./Modal";

type Version = NonNullable<Awaited<ReturnType<typeof api.listVersions>>["versions"]>[number];

// Previous copies of a file, kept when it is replaced through FileYard.
//
// The empty state is the important one. A user who edits files over SMB will
// find no history here, and the reason is not obvious — the old bytes were gone
// before the server heard about the change — so the panel says so rather than
// showing a bare "nothing here".
export function VersionHistory({
  spaceId, entry, canEdit, onClose, onRestored,
}: {
  spaceId: string;
  entry: Entry | null;
  canEdit: boolean;
  onClose: () => void;
  onRestored: () => void;
}) {
  const [versions, setVersions] = useState<Version[]>([]);
  const [enabled, setEnabled] = useState(true);
  const [note, setNote] = useState("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");

  const load = useCallback(async () => {
    if (!entry) return;
    setLoading(true);
    try {
      const res = await api.listVersions(spaceId, entry.path);
      setVersions(res.versions ?? []);
      setEnabled(res.enabled);
      setNote(res.note || "");
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not read the history of this file");
    } finally {
      setLoading(false);
    }
  }, [spaceId, entry]);

  useEffect(() => { void load(); }, [load]);

  if (!entry) return null;

  async function restore(v: Version) {
    if (!confirm(
      `Replace ${entry!.name} with the version from ${formatDate(v.createdAt)}?\n\n` +
      `The current contents are kept as a version first, so this can be undone.`,
    )) return;
    setBusy(v.id);
    try {
      await api.restoreVersion(spaceId, v.id);
      await load();
      onRestored();
    } catch (err: any) {
      setError(err.message || "Could not restore that version");
    } finally {
      setBusy("");
    }
  }

  async function remove(v: Version) {
    setBusy(v.id);
    try {
      await api.deleteVersion(spaceId, v.id);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not delete that version");
    } finally {
      setBusy("");
    }
  }

  return (
    <Modal title={`History of ${entry.name}`} onClose={onClose}>
      {error && <div className="banner error">{error}</div>}

      {!enabled && (
        <div className="banner warn" style={{ display: "block" }}>
          Versioning is off for this space, so no new history is being kept.
          {versions.length > 0 && " Versions kept earlier are still listed below."}
        </div>
      )}

      {loading ? (
        <div style={{ padding: 20, textAlign: "center" }}><span className="spin" /></div>
      ) : versions.length === 0 ? (
        <p className="hint">
          No previous versions of this file.
          <br />
          {note}
        </p>
      ) : (
        <>
          <table className="table">
            <thead>
              <tr><th>Replaced</th><th>Size</th><th>By</th><th></th></tr>
            </thead>
            <tbody>
              {versions.map((v) => (
                <tr key={v.id}>
                  <td style={{ whiteSpace: "nowrap" }}>{formatDate(v.createdAt)}</td>
                  <td>{formatBytes(v.size)}</td>
                  <td>{v.replacedBy || <span className="hint">&mdash;</span>}</td>
                  <td style={{ textAlign: "right", whiteSpace: "nowrap" }}>
                    <a className="btn sm" href={api.versionDownloadURL(spaceId, v.id)}>Download</a>{" "}
                    {canEdit && (
                      <>
                        <button className="btn sm" disabled={busy === v.id}
                          onClick={() => void restore(v)}>
                          {busy === v.id ? <span className="spin" /> : "Restore"}
                        </button>{" "}
                        <button className="btn sm danger" disabled={busy === v.id}
                          onClick={() => void remove(v)}>
                          Delete
                        </button>
                      </>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="hint" style={{ marginTop: 10 }}>{note}</p>
        </>
      )}
    </Modal>
  );
}
