import { useCallback, useEffect, useRef, useState, type DragEvent } from "react";
import {
  api,
  downloadZip,
  formatBytes,
  formatDate,
  joinPath,
  parentPath,
  uploadFile,
  type Entry,
  type Space,
} from "../api";
import { Modal } from "./Modal";
import { Viewer } from "./Viewer";
import { ShareDialog } from "./ShareDialog";

interface UploadTask {
  id: number;
  name: string;
  sent: number;
  total: number;
  error?: string;
}

const canThumbnail = new Set(["jpg", "jpeg", "png", "gif", "webp", "bmp", "tif", "tiff"]);

function iconFor(e: Entry): string {
  if (e.isDir) return "\u{1F4C1}";
  switch (e.preview) {
    case "image": return "\u{1F5BC}";
    case "video": return "\u{1F3AC}";
    case "audio": return "\u{1F3B5}";
    case "pdf": return "\u{1F4C4}";
    case "text": return "\u{1F4C3}";
    default: return "\u{1F4E6}";
  }
}

export function Browser({
  space,
  spaceId,
  path,
  onNavigate,
}: {
  space: Space | null;
  spaceId: string;
  path: string;
  onNavigate: (path: string) => void;
}) {
  const [entries, setEntries] = useState<Entry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [viewing, setViewing] = useState<Entry | null>(null);
  const [layout, setLayout] = useState<"list" | "grid">(() =>
    (localStorage.getItem("dormer.layout") as "list" | "grid") || "list",
  );
  const [sort, setSort] = useState<{ by: "name" | "size" | "modTime"; dir: 1 | -1 }>({ by: "name", dir: 1 });

  const [uploads, setUploads] = useState<UploadTask[]>([]);
  const [dragging, setDragging] = useState(false);
  const [newFolderOpen, setNewFolderOpen] = useState(false);
  const [newFolderName, setNewFolderName] = useState("");
  const [renaming, setRenaming] = useState<Entry | null>(null);
  const [renameValue, setRenameValue] = useState("");
  const [sharing, setSharing] = useState<Entry | null>(null);
  const [notice, setNotice] = useState("");

  const fileInput = useRef<HTMLInputElement>(null);
  const folderInput = useRef<HTMLInputElement>(null);
  const uploadSeq = useRef(0);

  const canWrite = !space || space.role !== "viewer";
  const canManage = !space || space.role === "manager";

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await api.list(spaceId, path);
      setEntries(res.entries ?? []);
      setSelected(new Set());
    } catch (err: any) {
      setError(err.message || "Could not open this folder");
      setEntries([]);
    } finally {
      setLoading(false);
    }
  }, [spaceId, path]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    localStorage.setItem("dormer.layout", layout);
  }, [layout]);

  const sorted = [...entries].sort((a, b) => {
    // Directories always lead regardless of the active sort: mixing them into
    // a size or date ordering makes a folder tree much harder to scan.
    if (a.isDir !== b.isDir) return a.isDir ? -1 : 1;
    let cmp = 0;
    if (sort.by === "name") cmp = a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" });
    else if (sort.by === "size") cmp = a.size - b.size;
    else cmp = new Date(a.modTime).getTime() - new Date(b.modTime).getTime();
    return cmp * sort.dir;
  });

  const previewable = sorted.filter((e) => !e.isDir && e.preview);

  function toggleSort(by: "name" | "size" | "modTime") {
    setSort((s) => (s.by === by ? { by, dir: s.dir === 1 ? -1 : 1 } : { by, dir: 1 }));
  }

  function toggleSelect(p: string, additive: boolean) {
    setSelected((prev) => {
      const next = additive ? new Set(prev) : new Set<string>();
      if (prev.has(p) && additive) next.delete(p);
      else next.add(p);
      return next;
    });
  }

  function open(e: Entry) {
    if (e.isDir) onNavigate(e.path);
    else if (e.preview) setViewing(e);
    else window.location.href = api.downloadURL(spaceId, e.path);
  }

  // ---------------------------------------------------------------- uploads

  const runUpload = useCallback(
    async (file: File, targetPath: string) => {
      const id = ++uploadSeq.current;
      setUploads((u) => [...u, { id, name: file.name, sent: 0, total: file.size }]);
      try {
        await uploadFile(spaceId, targetPath, file, (sent, total) => {
          setUploads((u) => u.map((t) => (t.id === id ? { ...t, sent, total } : t)));
        });
        setUploads((u) => u.filter((t) => t.id !== id));
      } catch (err: any) {
        setUploads((u) => u.map((t) => (t.id === id ? { ...t, error: err.message || "failed" } : t)));
      }
    },
    [spaceId],
  );

  async function uploadAll(files: { file: File; relPath: string }[]) {
    // Sequential rather than parallel: a home uplink saturates on one transfer,
    // and serial uploads keep the progress figures meaningful.
    for (const f of files) {
      await runUpload(f.file, joinPath(path, f.relPath));
    }
    await load();
  }

  function onPickFiles(list: FileList | null) {
    if (!list) return;
    void uploadAll(Array.from(list).map((file) => ({ file, relPath: file.name })));
  }

  function onPickFolder(list: FileList | null) {
    if (!list) return;
    // webkitRelativePath carries the folder structure the user selected, which
    // is what makes "upload a folder" preserve its tree.
    void uploadAll(
      Array.from(list).map((file) => ({
        file,
        relPath: (file as any).webkitRelativePath || file.name,
      })),
    );
  }

  async function onDrop(e: DragEvent) {
    e.preventDefault();
    setDragging(false);
    if (!canWrite) return;

    const items = Array.from(e.dataTransfer.items ?? []);
    const collected: { file: File; relPath: string }[] = [];

    // The entries API is what allows a dropped *folder* to be walked; without
    // it a drop yields only top-level files.
    const walk = async (entry: any, prefix: string): Promise<void> => {
      if (entry.isFile) {
        const file: File = await new Promise((res, rej) => entry.file(res, rej));
        collected.push({ file, relPath: prefix ? `${prefix}/${entry.name}` : entry.name });
        return;
      }
      if (entry.isDirectory) {
        const reader = entry.createReader();
        const children: any[] = await new Promise((res) => reader.readEntries(res, () => res([])));
        for (const child of children) {
          await walk(child, prefix ? `${prefix}/${entry.name}` : entry.name);
        }
      }
    };

    const roots = items
      .map((i) => (i.webkitGetAsEntry ? i.webkitGetAsEntry() : null))
      .filter(Boolean);

    if (roots.length) {
      for (const r of roots) await walk(r, "");
      await uploadAll(collected);
      return;
    }
    onPickFiles(e.dataTransfer.files);
  }

  // ---------------------------------------------------------------- actions

  async function createFolder() {
    const name = newFolderName.trim();
    if (!name) return;
    try {
      await api.mkdir(spaceId, joinPath(path, name));
      setNewFolderOpen(false);
      setNewFolderName("");
      await load();
    } catch (err: any) {
      setError(err.message || "Could not create the folder");
    }
  }

  async function doRename() {
    if (!renaming) return;
    const name = renameValue.trim();
    if (!name || name === renaming.name) {
      setRenaming(null);
      return;
    }
    try {
      await api.move(spaceId, renaming.path, joinPath(parentPath(renaming.path), name));
      setRenaming(null);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not rename");
      setRenaming(null);
    }
  }

  async function deleteSelected() {
    const targets = Array.from(selected);
    if (!targets.length) return;
    try {
      for (const p of targets) await api.remove(spaceId, p);
      setNotice(`Moved ${targets.length} item${targets.length > 1 ? "s" : ""} to trash.`);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not delete");
    }
  }

  async function downloadSelected() {
    const targets = selected.size ? Array.from(selected) : entries.map((e) => e.path);
    if (!targets.length) return;
    // A single file needs no archive around it.
    if (targets.length === 1) {
      const only = entries.find((e) => e.path === targets[0]);
      if (only && !only.isDir) {
        window.location.href = api.downloadURL(spaceId, only.path);
        return;
      }
    }
    try {
      setNotice("Preparing archive...");
      await downloadZip(spaceId, targets);
      setNotice("");
    } catch (err: any) {
      setError(err.message || "Could not build the archive");
      setNotice("");
    }
  }

  const crumbs = path ? path.split("/") : [];

  return (
    <div
      style={{ display: "contents" }}
      onDragOver={(e) => { e.preventDefault(); if (canWrite) setDragging(true); }}
      onDragLeave={(e) => { if (e.currentTarget === e.target) setDragging(false); }}
      onDrop={onDrop}
    >
      <div className="toolbar">
        <div className="crumbs">
          <button className={`crumb${!path ? " current" : ""}`} onClick={() => onNavigate("")}>
            {space?.name ?? "Files"}
          </button>
          {crumbs.map((c, i) => (
            <span key={i} style={{ display: "contents" }}>
              <span className="crumb-sep">/</span>
              <button
                className={`crumb${i === crumbs.length - 1 ? " current" : ""}`}
                onClick={() => onNavigate(crumbs.slice(0, i + 1).join("/"))}
              >
                {c}
              </button>
            </span>
          ))}
        </div>

        <div className="spacer" />

        {selected.size > 0 && (
          <>
            <span className="badge">{selected.size} selected</span>
            {canWrite && (
              <button className="btn sm danger" onClick={deleteSelected}>Delete</button>
            )}
          </>
        )}
        <button className="btn sm" onClick={downloadSelected}>Download</button>
        {canWrite && (
          <>
            <button className="btn sm" onClick={() => fileInput.current?.click()}>Upload files</button>
            <button className="btn sm" onClick={() => folderInput.current?.click()}>Upload folder</button>
            <button className="btn sm" onClick={() => setNewFolderOpen(true)}>New folder</button>
          </>
        )}
        <button
          className="btn sm ghost"
          title={layout === "list" ? "Grid view" : "List view"}
          onClick={() => setLayout((l) => (l === "list" ? "grid" : "list"))}
        >
          {layout === "list" ? "▦" : "☰"}
        </button>
        <button className="btn sm ghost" title="Rescan this folder from disk" onClick={async () => {
          try {
            const r = await api.scanSpace(spaceId);
            setNotice(`Rescanned: ${r.added} added, ${r.updated} updated, ${r.removed} removed.`);
            await load();
          } catch (err: any) {
            setError(err.message || "Rescan failed");
          }
        }}>
          &#8635;
        </button>
      </div>

      <input ref={fileInput} type="file" multiple hidden
        onChange={(e) => { onPickFiles(e.target.files); e.target.value = ""; }} />
      <input ref={folderInput} type="file" hidden
        // @ts-expect-error non-standard but supported in every target browser
        webkitdirectory="" directory=""
        onChange={(e) => { onPickFolder(e.target.files); e.target.value = ""; }} />

      <div className="content">
        {error && <div className="banner error">{error}</div>}
        {notice && <div className="banner info">{notice}</div>}

        {loading ? (
          <div className="empty"><span className="spin" /></div>
        ) : sorted.length === 0 ? (
          <div className="empty">
            <div className="big">&#128193;</div>
            <p>This folder is empty.</p>
            {canWrite && <p className="hint">Drop files here to upload them.</p>}
          </div>
        ) : layout === "grid" ? (
          <div className="grid">
            {sorted.map((e) => (
              <div
                key={e.path}
                className={`tile${selected.has(e.path) ? " selected" : ""}`}
                onClick={(ev) => (ev.metaKey || ev.ctrlKey ? toggleSelect(e.path, true) : open(e))}
              >
                <div className="tile-media">
                  {!e.isDir && e.ext && canThumbnail.has(e.ext) ? (
                    <img src={api.thumbURL(spaceId, e.path)} alt="" loading="lazy" />
                  ) : (
                    <span>{iconFor(e)}</span>
                  )}
                </div>
                <div className="tile-name" title={e.name}>{e.name}</div>
              </div>
            ))}
          </div>
        ) : (
          <table className="files">
            <thead>
              <tr>
                <th className="col-icon"></th>
                <th onClick={() => toggleSort("name")}>Name {sort.by === "name" ? (sort.dir === 1 ? "↑" : "↓") : ""}</th>
                <th className="col-size" onClick={() => toggleSort("size")}>Size {sort.by === "size" ? (sort.dir === 1 ? "↑" : "↓") : ""}</th>
                <th className="col-date" onClick={() => toggleSort("modTime")}>Modified {sort.by === "modTime" ? (sort.dir === 1 ? "↑" : "↓") : ""}</th>
                <th className="col-actions"></th>
              </tr>
            </thead>
            <tbody>
              {sorted.map((e) => (
                <tr key={e.path} className={selected.has(e.path) ? "selected" : ""}>
                  <td className="col-icon">
                    {!e.isDir && e.ext && canThumbnail.has(e.ext) ? (
                      <img className="thumb" src={api.thumbURL(spaceId, e.path)} alt="" loading="lazy" />
                    ) : (
                      <span className="icon">{iconFor(e)}</span>
                    )}
                  </td>
                  <td>
                    <div
                      className="name-cell"
                      onClick={(ev) => (ev.metaKey || ev.ctrlKey || ev.shiftKey ? toggleSelect(e.path, true) : open(e))}
                    >
                      <span className="label" title={e.path}>{e.name}</span>
                      {e.warning && (
                        <span className="badge warn" title={e.warning}>!</span>
                      )}
                    </div>
                  </td>
                  <td className="col-size">{e.isDir ? "—" : formatBytes(e.size)}</td>
                  <td className="col-date">{formatDate(e.modTime)}</td>
                  <td className="col-actions">
                    {canManage && (
                      <button className="btn sm ghost" title="Share" onClick={() => setSharing(e)}>&#128279;</button>
                    )}
                    {canWrite && (
                      <button className="btn sm ghost" title="Rename"
                        onClick={() => { setRenaming(e); setRenameValue(e.name); }}>
                        &#9998;
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {dragging && <div className="dropzone">Drop to upload into {path || space?.name || "this space"}</div>}

      {uploads.length > 0 && (
        <div className="uploads">
          <div className="uploads-head">
            <span style={{ flex: 1 }}>
              Uploading {uploads.filter((u) => !u.error).length} file
              {uploads.filter((u) => !u.error).length === 1 ? "" : "s"}
            </span>
            <button className="btn sm ghost" onClick={() => setUploads((u) => u.filter((t) => !t.error))}>
              Clear
            </button>
          </div>
          {uploads.map((t) => (
            <div key={t.id} className={`upload-row${t.error ? " failed" : ""}`}>
              <div className="upload-name">
                <span title={t.name}>{t.name}</span>
                <span>{t.error ? t.error : `${Math.round((t.sent / Math.max(t.total, 1)) * 100)}%`}</span>
              </div>
              <div className="bar">
                <div style={{ width: `${t.error ? 100 : (t.sent / Math.max(t.total, 1)) * 100}%` }} />
              </div>
            </div>
          ))}
        </div>
      )}

      {viewing && (
        <Viewer
          spaceId={spaceId}
          entry={viewing}
          siblings={previewable}
          onClose={() => setViewing(null)}
          onNavigate={setViewing}
        />
      )}

      {newFolderOpen && (
        <Modal title="New folder" onClose={() => setNewFolderOpen(false)} onConfirm={createFolder} confirmLabel="Create">
          <div className="field">
            <label htmlFor="foldername">Name</label>
            <input id="foldername" className="input" autoFocus value={newFolderName}
              onChange={(e) => setNewFolderName(e.target.value)} />
          </div>
        </Modal>
      )}

      {renaming && (
        <Modal title="Rename" onClose={() => setRenaming(null)} onConfirm={doRename} confirmLabel="Rename">
          <div className="field">
            <label htmlFor="rename">Name</label>
            <input id="rename" className="input" autoFocus value={renameValue}
              onChange={(e) => setRenameValue(e.target.value)} />
          </div>
        </Modal>
      )}

      {sharing && (
        <ShareDialog spaceId={spaceId} entry={sharing} onClose={() => setSharing(null)} />
      )}
    </div>
  );
}
