import { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { api, formatBytes, parentPath, type Entry } from "../api";
import type { CloseGuard } from "../notes/NoteEditor";
import { findEntry } from "../notes/links";

// The editor pulls in CodeMirror, which nothing else needs: load it only when a
// note is opened so the file browser stays as small as it was.
const NoteEditor = lazy(() => import("../notes/NoteEditor"));

// Markdown opens with live preview; plain text in the same editor without it.
export const opensInEditor = (e: Entry) => !e.isDir && /\.(md|markdown|txt)$/i.test(e.name);

// Full-screen preview. Images, direct-play video, audio, and PDFs render from
// the same range-served endpoint the download button uses; text is fetched and
// shown as plain text rather than injected as HTML.
export function Viewer({
  spaceId, entry, siblings, onClose, onNavigate, publicToken, canEdit = false,
}: {
  spaceId: string;
  entry: Entry;
  siblings: Entry[];
  onClose: () => void;
  onNavigate: (e: Entry) => void;
  publicToken?: string;
  canEdit?: boolean;
}) {
  const [text, setText] = useState<string | null>(null);
  const [textError, setTextError] = useState("");

  // A public share keeps the plain-text preview: its images and links would
  // need resolving through the share token, which the editor does not do.
  const note = !publicToken && opensInEditor(entry);
  const guard = useRef<CloseGuard | null>(null);
  const [navError, setNavError] = useState("");
  const [heading, setHeading] = useState<{ path: string; heading: string } | null>(null);

  // Leaving a note saves it first; a failed save keeps it open with the reason
  // on screen rather than dropping the edits.
  const leave = useCallback(async (then: () => void) => {
    if (guard.current && !(await guard.current.flush())) return;
    then();
  }, []);
  const close = useCallback(() => { leave(onClose); }, [leave, onClose]);
  const go = useCallback((e: Entry) => { leave(() => onNavigate(e)); }, [leave, onNavigate]);

  const openNote = useCallback((p: string, h: string) => {
    leave(async () => {
      setNavError("");
      try {
        const dir = parentPath(p);
        const target = await findEntry(spaceId, dir, p.slice(dir ? dir.length + 1 : 0));
        if (target) {
          setHeading(h ? { path: target.path, heading: h } : null);
          onNavigate(target);
        }
        else setNavError(`“${p}” does not exist.`);
      } catch {
        setNavError(`Could not open “${p}”.`);
      }
    });
  }, [leave, onNavigate, spaceId]);

  const index = siblings.findIndex((s) => s.path === entry.path);
  const prev = index > 0 ? siblings[index - 1] : null;
  const next = index >= 0 && index < siblings.length - 1 ? siblings[index + 1] : null;

  const src = publicToken
    ? api.publicDownloadURL(publicToken, entry.path, true)
    : api.downloadURL(spaceId, entry.path, true);
  const downloadHref = publicToken
    ? api.publicDownloadURL(publicToken, entry.path)
    : api.downloadURL(spaceId, entry.path);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      // A dialog on top owns the keyboard; so does anything being typed in --
      // an arrow key in a note moves the cursor, not to the next file.
      if (document.querySelector(".modal")) return;
      const t = e.target as HTMLElement | null;
      const typing = !!t?.closest?.("input, textarea, select, [contenteditable='true'], .cm-editor");
      if (e.key === "Escape" && !e.defaultPrevented) close();
      if (typing) return;
      if (e.key === "ArrowLeft" && prev) go(prev);
      if (e.key === "ArrowRight" && next) go(next);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [close, go, prev, next]);

  useEffect(() => {
    setText(null);
    setTextError("");
    if (entry.preview !== "text" || note) return;
    // Cap the fetch: opening a 2 GB log file should not lock up the tab.
    if (entry.size > 2 * 1024 * 1024) {
      setTextError("This file is too large to preview. Download it instead.");
      return;
    }
    fetch(src, { credentials: "same-origin" })
      .then((r) => (r.ok ? r.text() : Promise.reject(new Error("could not load"))))
      .then(setText)
      .catch(() => setTextError("Could not load this file."));
  }, [entry.path, entry.preview, entry.size, src, note]);

  return (
    <div className="viewer">
      <div className="viewer-bar">
        <button className="viewer-nav" onClick={close} aria-label="Close">&times;</button>
        <span className="name">{entry.name}</span>
        <span style={{ opacity: 0.7, fontSize: 12.5 }}>{formatBytes(entry.size)}</span>
        <span style={{ flex: 1 }} />
        {index >= 0 && siblings.length > 1 && (
          <span style={{ opacity: 0.7, fontSize: 12.5 }}>{index + 1} / {siblings.length}</span>
        )}
        <a className="btn sm" href={downloadHref}>Download</a>
      </div>

      <div className={`viewer-body${note ? " note" : ""}`}>
        {prev && <button className="viewer-nav" onClick={() => go(prev)} aria-label="Previous">&#8249;</button>}

        {entry.preview === "image" && <img src={src} alt={entry.name} />}
        {/* No browser renders HEIC, camera RAW or TIFF, so the large thumbnail
            is the picture. A public share has no thumbnail endpoint, so there
            it stays a download. */}
        {entry.preview === "derived" && (
          publicToken
            ? <div style={{ color: "#ddd" }}>No preview for this format. Download it to open it.</div>
            : <img src={api.thumbURL(spaceId, entry.path, "large")} alt={entry.name} />
        )}
        {entry.preview === "video" && <video src={src} controls autoPlay playsInline />}
        {entry.preview === "audio" && <audio src={src} controls autoPlay style={{ width: "min(560px, 90%)" }} />}
        {/* The browser's built-in PDF viewer, rather than shipping a megabyte
            of pdf.js into a binary that has to stay small. */}
        {entry.preview === "pdf" && <iframe src={src} title={entry.name} />}
        {note && (
          <Suspense fallback={<span className="spin" />}>
            <NoteEditor key={entry.path} spaceId={spaceId} entry={entry} canEdit={canEdit} guard={guard}
              onOpenNote={openNote} onReplaced={onNavigate}
              initialHeading={heading?.path === entry.path ? heading.heading : undefined} />
          </Suspense>
        )}
        {navError && <div className="banner error viewer-toast" role="alert">{navError}</div>}
        {!note && entry.preview === "text" && (
          textError ? <div style={{ color: "#ddd" }}>{textError}</div>
            : text === null ? <span className="spin" />
            : <pre>{text}</pre>
        )}

        {next && <button className="viewer-nav" onClick={() => go(next)} aria-label="Next">&#8250;</button>}
      </div>
    </div>
  );
}
