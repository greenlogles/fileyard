import { useCallback, useEffect, useState } from "react";
import { api, downloadSnapshotZip, formatBytes, formatDate, type Entry, type Snapshot, type Space } from "../api";
import { Icon } from "./Icon";

// A space as it was in one ZFS snapshot: browse it, pick files, download them
// one at a time or as one archive. Nothing here writes; restoring a single
// file is in that file's history, where it is kept as a version first.
//
// The banner is the point of the page. Every listing here looks like the
// live one, so it must never be unclear which moment is on screen.
export function SnapshotView({
  space, spaceId, snapshot, path, onNavigate, onOpenLive, onBack,
}: {
  space: Space | null;
  spaceId: string;
  snapshot: string;
  path: string;
  onNavigate: (snapshot: string, path: string, replace?: boolean) => void;
  onOpenLive: (path: string) => void;
  onBack: () => void;
}) {
  const [snapshots, setSnapshots] = useState<Snapshot[] | null>(null);
  const [listError, setListError] = useState("");
  const [entries, setEntries] = useState<Entry[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [zipping, setZipping] = useState(false);

  useEffect(() => {
    let live = true;
    api.listSnapshots(spaceId, path)
      .then((res) => {
        if (!live) return;
        const list = res.snapshots ?? [];
        setSnapshots(list);
        setListError("");
        // Open the newest when none is named yet: it is the one most often
        // wanted, and an empty page with a picker asks a question for nothing.
        if (!snapshot && list.length) onNavigate(list[0].name, path, true);
      })
      .catch((err: any) => { if (live) setListError(err.message || "Could not list the snapshots"); });
    return () => { live = false; };
    // Listed once per space; the folder does not change which snapshots exist.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [spaceId]);

  const load = useCallback(async () => {
    if (!snapshot) return;
    setLoading(true);
    setSelected(new Set());
    try {
      const res = await api.listSnapshotFiles(spaceId, snapshot, path);
      setEntries(res.entries ?? []);
      setError("");
    } catch (err: any) {
      setEntries([]);
      setError(err.message || "Could not read this folder in the snapshot");
    } finally {
      setLoading(false);
    }
  }, [spaceId, snapshot, path]);

  useEffect(() => { void load(); }, [load]);

  const current = snapshots?.find((s) => s.name === snapshot);
  const crumbs = path ? path.split("/") : [];

  function toggle(p: string) {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(p)) next.delete(p); else next.add(p);
      return next;
    });
  }

  // One file needs no archive: the browser saves it under its own name.
  function downloadFile(p: string) {
    const a = document.createElement("a");
    a.href = api.snapshotFileURL(spaceId, snapshot, p);
    a.download = "";
    document.body.appendChild(a);
    a.click();
    a.remove();
  }

  async function downloadSelected() {
    const paths = selected.size ? Array.from(selected) : [path];
    const only = paths.length === 1 ? entries.find((e) => e.path === paths[0]) : undefined;
    if (only && !only.isDir) {
      downloadFile(only.path);
      return;
    }
    setZipping(true);
    try {
      await downloadSnapshotZip(spaceId, snapshot, paths);
    } catch (err: any) {
      setError(err.message || "Could not build the archive");
    } finally {
      setZipping(false);
    }
  }

  return (
    <div className="content">
      <div className="page">
        <button className="btn sm ghost" onClick={onBack} style={{ marginBottom: 8 }}>
          <Icon name="back" size={16} /> All spaces with snapshots
        </button>
        <h1>Snapshots{space ? ` of ${space.name}` : ""}</h1>

        {listError && <div className="banner error">{listError}</div>}

        {snapshots && snapshots.length === 0 && (
          <div className="empty">
            <div className="big"><Icon name="versions" size={44} /></div>
            <p>This space's dataset has no snapshots yet.</p>
          </div>
        )}

        {snapshots && snapshots.length > 0 && (
          <>
            <div className="banner" style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
              <Icon name="lock" size={16} />
              <span style={{ flex: 1, minWidth: 0 }}>
                {current
                  ? <>Read-only view of this space as it was on <strong>{formatDate(current.createdAt)}</strong>.</>
                  : "Choose a snapshot."}
              </span>
              <label className="hint" htmlFor="snapshot-pick">Snapshot</label>
              <select
                id="snapshot-pick"
                className="input"
                value={snapshot}
                onChange={(ev) => onNavigate(ev.target.value, path)}
              >
                {snapshots.map((s) => (
                  <option key={s.name} value={s.name}>
                    {formatDate(s.createdAt)} — {s.name}
                  </option>
                ))}
              </select>
              <button className="btn sm" onClick={() => onOpenLive(path)}>Open current files</button>
            </div>

            <div className="toolbar browser-toolbar">
              <div className="crumbs">
                <button className={`crumb${!path ? " current" : ""}`} onClick={() => onNavigate(snapshot, "")}>
                  {space?.name ?? "Files"}
                </button>
                {crumbs.map((c, i) => (
                  <span key={i} style={{ display: "contents" }}>
                    <span className="crumb-sep">/</span>
                    <button
                      className={`crumb${i === crumbs.length - 1 ? " current" : ""}`}
                      onClick={() => onNavigate(snapshot, crumbs.slice(0, i + 1).join("/"))}
                    >
                      {c}
                    </button>
                  </span>
                ))}
              </div>
              <div className="browser-actions" aria-label="Snapshot actions">
                {selected.size > 0 && <span className="badge">{selected.size} selected</span>}
                <button className="btn sm" disabled={zipping || loading || (!!error && !entries.length)}
                  onClick={() => void downloadSelected()}>
                  {zipping ? <span className="spin" /> : <Icon name="download" size={16} />}{" "}
                  {selected.size === 0 ? "Download this folder (zip)"
                    : selected.size === 1 && !entries.find((e) => selected.has(e.path))?.isDir ? "Download"
                    : "Download selected (zip)"}
                </button>
              </div>
            </div>

            {error && <div className="banner error">{error}</div>}

            {loading ? (
              <div style={{ padding: 20, textAlign: "center" }}><span className="spin" /></div>
            ) : !error && entries.length === 0 ? (
              <div className="empty"><p>This folder was empty in this snapshot.</p></div>
            ) : entries.length > 0 && (
              <table className="files">
                <thead>
                  <tr>
                    <th className="col-check">
                      <input
                        type="checkbox"
                        aria-label="Select all"
                        checked={selected.size === entries.length}
                        ref={(el) => {
                          if (el) el.indeterminate = selected.size > 0 && selected.size < entries.length;
                        }}
                        onChange={(ev) =>
                          setSelected(ev.target.checked ? new Set(entries.map((e) => e.path)) : new Set())
                        }
                      />
                    </th>
                    <th className="col-icon"></th>
                    <th>Name</th>
                    <th className="col-size">Size</th>
                    <th className="col-date">Modified</th>
                    <th className="col-actions"></th>
                  </tr>
                </thead>
                <tbody>
                  {entries.map((e) => (
                    <tr key={e.path} className={selected.has(e.path) ? "selected" : ""}>
                      <td className="col-check">
                        <input
                          type="checkbox"
                          aria-label={`Select ${e.name}`}
                          checked={selected.has(e.path)}
                          onChange={() => toggle(e.path)}
                        />
                      </td>
                      <td className="col-icon">
                        <span className="icon"><Icon name={e.isDir ? "folder" : "file"} size={22} /></span>
                      </td>
                      <td>
                        {e.isDir ? (
                          <div className="name-cell" role="button" tabIndex={0}
                            onClick={() => onNavigate(snapshot, e.path)}
                            onKeyDown={(ev) => { if (ev.key === "Enter") onNavigate(snapshot, e.path); }}>
                            <span className="label" title={e.path}>{e.name}</span>
                          </div>
                        ) : (
                          <div className="name-cell" role="button" tabIndex={0}
                            title={`Download ${e.name} as it was in this snapshot`}
                            onClick={() => downloadFile(e.path)}
                            onKeyDown={(ev) => { if (ev.key === "Enter") downloadFile(e.path); }}>
                            <span className="label">{e.name}</span>
                          </div>
                        )}
                      </td>
                      <td className="col-size">{e.isDir ? "—" : formatBytes(e.size)}</td>
                      <td className="col-date">{formatDate(e.modTime)}</td>
                      <td className="col-actions">
                        {!e.isDir && (
                          <a className="btn sm" href={api.snapshotFileURL(spaceId, snapshot, e.path)} download
                            aria-label={`Download ${e.name} from this snapshot`}>
                            <Icon name="download" size={16} /><span className="snapshot-dl-label"> Download</span>
                          </a>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            <p className="hint" style={{ marginTop: 12 }}>
              Click a file to download it as it was. Several files or a folder download as one zip.
              Snapshots are taken by ZFS on the server, not by FileYard; to put a file back, restore it
              from its history in the current files.
            </p>
          </>
        )}
      </div>
    </div>
  );
}
