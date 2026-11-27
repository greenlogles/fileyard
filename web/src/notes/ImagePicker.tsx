import { useEffect, useState } from "react";
import { api, joinPath, parentPath, type Entry } from "../api";
import { Modal } from "../components/Modal";
import { uploadImage, nameForUpload } from "./images";

// Picks the image to insert into a note: one already in the space, or a new
// upload into the note's folder or its "images" subfolder. The destination is
// spelled out as a path before anything is written.
export function ImagePicker({
  spaceId, noteDir, initialFile, onPick, onClose,
}: {
  spaceId: string;
  noteDir: string;
  initialFile?: File;
  onPick: (path: string, alt: string) => void;
  onClose: () => void;
}) {
  const [tab, setTab] = useState<"upload" | "existing">("upload");
  const [file, setFile] = useState<File | null>(initialFile ?? null);
  const [dest, setDest] = useState<"same" | "images">(
    () => (localStorage.getItem("fileyard.noteImageDest") as "same" | "images") || "images");
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState(0);
  const [error, setError] = useState("");

  const [dir, setDir] = useState(noteDir);
  const [entries, setEntries] = useState<Entry[] | null>(null);
  const [chosen, setChosen] = useState<Entry | null>(null);

  const destDir = dest === "images" ? joinPath(noteDir, "images") : noteDir;
  const shown = (d: string) => `/${d}${d ? "/" : ""}`;

  useEffect(() => {
    if (tab !== "existing") return;
    setEntries(null);
    setChosen(null);
    api.list(spaceId, dir, undefined, 1000)
      // "derived" (HEIC, RAW) is left out: a note shows the original in an
      // <img>, which no browser can do for those.
      .then((r) => setEntries(r.entries.filter((e) => e.isDir || e.preview === "image")))
      .catch(() => { setEntries([]); setError("Could not list this folder."); });
  }, [tab, dir, spaceId]);

  async function confirm() {
    setError("");
    if (tab === "existing") {
      if (chosen) onPick(chosen.path, chosen.name.replace(/\.[^.]+$/, ""));
      return;
    }
    if (!file || busy) return;
    setBusy(true);
    try {
      localStorage.setItem("fileyard.noteImageDest", dest);
      const entry = await uploadImage(spaceId, destDir, file, (s, t) => setProgress(t ? s / t : 0));
      onPick(entry.path, entry.name.replace(/\.[^.]+$/, ""));
    } catch (err) {
      setError(err instanceof Error ? err.message : "Upload failed.");
      setBusy(false);
    }
  }

  return (
    <Modal title="Insert image" onClose={onClose} onConfirm={confirm}
      confirmLabel={tab === "upload" ? (busy ? `Uploading… ${Math.round(progress * 100)}%` : "Upload and insert") : "Insert"}>
      <div className="note-picker-tabs" role="tablist">
        <button role="tab" aria-selected={tab === "upload"} className={tab === "upload" ? "active" : ""}
          onClick={() => setTab("upload")}>Upload new</button>
        <button role="tab" aria-selected={tab === "existing"} className={tab === "existing" ? "active" : ""}
          onClick={() => setTab("existing")}>Choose existing</button>
      </div>

      {tab === "upload" && (
        <div className="note-picker-body">
          <label className="field">
            <span>{file && initialFile === file ? "Pasted image — or choose another" : "Image"}</span>
            {/* A pasted or dropped file cannot be shown in a file input, so
                the input stays empty and the line below names the file. */}
            <input type="file" accept="image/*" onChange={(e) => setFile(e.target.files?.[0] ?? initialFile ?? null)} />
          </label>
          {file && <p className="sub">Will be saved as <b>{nameForUpload(file)}</b>, or a numbered name if that is taken.</p>}
          <fieldset className="note-dest">
            <legend>Save to</legend>
            <label>
              <input type="radio" name="dest" checked={dest === "images"} onChange={() => setDest("images")} />
              <span>“images” subfolder <code>{shown(joinPath(noteDir, "images"))}</code></span>
            </label>
            <label>
              <input type="radio" name="dest" checked={dest === "same"} onChange={() => setDest("same")} />
              <span>Same folder as this note <code>{shown(noteDir)}</code></span>
            </label>
          </fieldset>
        </div>
      )}

      {tab === "existing" && (
        <div className="note-picker-body">
          <div className="note-picker-path">
            <button className="btn sm" disabled={!dir} onClick={() => setDir(parentPath(dir))}>Up</button>
            <code>{shown(dir)}</code>
          </div>
          <div className="note-picker-grid">
            {entries === null && <span className="spin" />}
            {entries?.length === 0 && <p className="sub">No images or folders here.</p>}
            {entries?.map((e) => e.isDir ? (
              <button key={e.path} className="note-picker-item dir" onClick={() => setDir(e.path)}>
                <span className="note-picker-thumb">📁</span><span className="nm">{e.name}</span>
              </button>
            ) : (
              <button key={e.path} className={`note-picker-item${chosen?.path === e.path ? " chosen" : ""}`}
                aria-pressed={chosen?.path === e.path}
                onClick={() => setChosen(e)} onDoubleClick={() => onPick(e.path, e.name.replace(/\.[^.]+$/, ""))}>
                <span className="note-picker-thumb">
                  {e.thumb ? <img src={api.thumbURL(spaceId, e.path)} alt="" loading="lazy" /> : "🖼"}
                </span>
                <span className="nm">{e.name}</span>
              </button>
            ))}
          </div>
        </div>
      )}
      {error && <div className="banner error" role="alert">{error}</div>}
    </Modal>
  );
}
