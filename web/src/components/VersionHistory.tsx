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
  const [snapshots, setSnapshots] = useState<Awaited<ReturnType<typeof api.listVersions>>["snapshots"]>();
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
      setSnapshots(res.snapshots);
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
    const from = v.source === "zfs"
      ? `the copy in snapshot ${v.snapshot} (${formatDate(v.createdAt)})`
      : `the version from ${formatDate(v.createdAt)}`;
    // Only true when versioning is on: with it off, nothing keeps the bytes
    // being replaced, and saying otherwise is the confident wrong answer.
    const keep = enabled
      ? "The current contents are kept as a version first, so this can be undone."
      : "Versioning is off for this space, so the current contents will not be kept.";
    if (!confirm(`Replace ${entry!.name} with ${from}?\n\n${keep}`)) return;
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

      {snapshots?.problem && (
        <div className="banner warn" style={{ display: "block" }}>
          Copies from ZFS snapshots are missing from this list. {snapshots.problem}
        </div>
      )}
      {snapshots?.partial && (
        <div className="banner info" style={{ display: "block" }}>
          Only the most recent snapshots were searched; older copies may exist.
        </div>
      )}
      {!!snapshots?.unreadable && (
        <div className="banner info" style={{ display: "block" }}>
          {snapshots.unreadable} snapshot{snapshots.unreadable === 1 ? " holds" : "s hold"} a copy
          the server is not allowed to read.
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
              <tr><th>When</th><th>Size</th><th>From</th><th></th></tr>
            </thead>
            <tbody>
              {versions.map((v) => (
                <tr key={v.id}>
                  <td style={{ whiteSpace: "nowrap" }}>{formatDate(v.createdAt)}</td>
                  <td>{formatBytes(v.size)}</td>
                  <td>
                    {v.source === "zfs" ? (
                      <span title={v.snapshotCount && v.snapshotCount > 1
                        ? `The same content is in ${v.snapshotCount} snapshots; this is the newest.` : undefined}>
                        ZFS snapshot <span className="hint">{v.snapshot}</span>
                      </span>
                    ) : v.replacedBy ? `Replaced by ${v.replacedBy}` : <span className="hint">&mdash;</span>}
                  </td>
                  <td style={{ textAlign: "right", whiteSpace: "nowrap" }}>
                    <a className="btn sm" href={api.versionDownloadURL(spaceId, v.id)}>Download</a>{" "}
                    {canEdit && (
                      <>
                        <button className="btn sm" disabled={busy === v.id}
                          onClick={() => void restore(v)}>
                          {busy === v.id ? <span className="spin" /> : "Restore"}
                        </button>{" "}
                        {v.source !== "zfs" && (
                          <button className="btn sm danger" disabled={busy === v.id}
                            onClick={() => void remove(v)}>
                            Delete
                          </button>
                        )}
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
