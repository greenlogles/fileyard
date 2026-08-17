import { useEffect, useState } from "react";
import { api, formatBytes, type Entry } from "../api";

// Full-screen preview. Images, direct-play video, audio, and PDFs render from
// the same range-served endpoint the download button uses; text is fetched and
// shown as plain text rather than injected as HTML.
export function Viewer({
  spaceId, entry, siblings, onClose, onNavigate, publicToken, publicPassword,
}: {
  spaceId: string;
  entry: Entry;
  siblings: Entry[];
  onClose: () => void;
  onNavigate: (e: Entry) => void;
  publicToken?: string;
  publicPassword?: string;
}) {
  const [text, setText] = useState<string | null>(null);
  const [textError, setTextError] = useState("");

  const index = siblings.findIndex((s) => s.path === entry.path);
  const prev = index > 0 ? siblings[index - 1] : null;
  const next = index >= 0 && index < siblings.length - 1 ? siblings[index + 1] : null;

  const src = publicToken
    ? api.publicDownloadURL(publicToken, entry.path, publicPassword, true)
    : api.downloadURL(spaceId, entry.path, true);
  const downloadHref = publicToken
    ? api.publicDownloadURL(publicToken, entry.path, publicPassword)
    : api.downloadURL(spaceId, entry.path);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
      if (e.key === "ArrowLeft" && prev) onNavigate(prev);
      if (e.key === "ArrowRight" && next) onNavigate(next);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose, onNavigate, prev, next]);

  useEffect(() => {
    setText(null);
    setTextError("");
    if (entry.preview !== "text") return;
    // Cap the fetch: opening a 2 GB log file should not lock up the tab.
    if (entry.size > 2 * 1024 * 1024) {
      setTextError("This file is too large to preview. Download it instead.");
      return;
    }
    fetch(src, { credentials: "same-origin" })
      .then((r) => (r.ok ? r.text() : Promise.reject(new Error("could not load"))))
      .then(setText)
      .catch(() => setTextError("Could not load this file."));
  }, [entry.path, entry.preview, entry.size, src]);

  return (
    <div className="viewer">
      <div className="viewer-bar">
        <button className="viewer-nav" onClick={onClose} aria-label="Close">&times;</button>
        <span className="name">{entry.name}</span>
        <span style={{ opacity: 0.7, fontSize: 12.5 }}>{formatBytes(entry.size)}</span>
        <span style={{ flex: 1 }} />
        {index >= 0 && siblings.length > 1 && (
          <span style={{ opacity: 0.7, fontSize: 12.5 }}>{index + 1} / {siblings.length}</span>
        )}
        <a className="btn sm" href={downloadHref}>Download</a>
      </div>

      <div className="viewer-body">
        {prev && <button className="viewer-nav" onClick={() => onNavigate(prev)} aria-label="Previous">&#8249;</button>}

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
        {entry.preview === "text" && (
          textError ? <div style={{ color: "#ddd" }}>{textError}</div>
            : text === null ? <span className="spin" />
            : <pre>{text}</pre>
        )}

        {next && <button className="viewer-nav" onClick={() => onNavigate(next)} aria-label="Next">&#8250;</button>}
      </div>
    </div>
  );
}
