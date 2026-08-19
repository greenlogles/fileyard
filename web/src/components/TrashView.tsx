import { useCallback, useEffect, useState } from "react";
import { api, formatBytes, formatDate, type TrashItem } from "../api";
import { Icon } from "./Icon";

export function TrashView({ spaceId, onRestored }: { spaceId: string; onRestored: () => void }) {
  const [items, setItems] = useState<TrashItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const res = await api.listTrash(spaceId);
      setItems(res.items ?? []);
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not load the trash");
    } finally {
      setLoading(false);
    }
  }, [spaceId]);

  useEffect(() => { void load(); }, [load]);

  async function restore(id: string) {
    try {
      await api.restore(spaceId, id);
      await load();
      onRestored();
    } catch (err: any) {
      setError(err.message || "Could not restore");
    }
  }

  async function purge(id: string) {
    try {
      await api.purgeTrashItem(spaceId, id);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not delete permanently");
    }
  }

  return (
    <div className="content">
      <div className="page">
        <h1>Trash</h1>
        {error && <div className="banner error">{error}</div>}

        {loading ? (
          <span className="spin" />
        ) : items.length === 0 ? (
          <div className="empty">
            <div className="big"><Icon name="trash" size={44} /></div>
            <p>The trash is empty.</p>
          </div>
        ) : (
          <>
            <p className="hint" style={{ marginBottom: 12 }}>
              Deleted items are kept until their purge date, then removed automatically.
            </p>
            <table className="table">
              <thead>
                <tr>
                  <th>Name</th><th>Original location</th><th>Size</th>
                  <th>Deleted</th><th>Purged after</th><th></th>
                </tr>
              </thead>
              <tbody>
                {items.map((it) => (
                  <tr key={it.id}>
                    <td>{it.isDir ? "\u{1F4C1} " : ""}{it.name}</td>
                    <td style={{ color: "var(--text-muted)" }}>{it.origPath}</td>
                    <td>{it.isDir ? "—" : formatBytes(it.size)}</td>
                    <td>{formatDate(it.deletedAt)}</td>
                    <td>{formatDate(it.purgeAt)}</td>
                    <td style={{ textAlign: "right", whiteSpace: "nowrap" }}>
                      <button className="btn sm" onClick={() => restore(it.id)}>Restore</button>{" "}
                      <button className="btn sm danger" onClick={() => purge(it.id)}>Delete</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            <div style={{ marginTop: 16 }}>
              <button className="btn danger" onClick={async () => {
                try { await api.emptyTrash(spaceId); await load(); }
                catch (err: any) { setError(err.message || "Could not empty the trash"); }
              }}>
                Empty trash
              </button>
            </div>
          </>
        )}
      </div>
    </div>
  );
}
