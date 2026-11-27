import { StrictMode, Suspense, useCallback, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { parentPath, setApiFetch, type Entry } from "../api";
import NoteEditor, { type CloseGuard } from "./NoteEditor";
import { findEntry } from "./links";
import "../styles.css";

// Entry point for the note editor inside the Android app's WebView. The page
// is served from the APK's assets; every request it makes is carried by the
// app: GETs are intercepted and sent with the app token, everything else goes
// through the bridge below. The token itself never reaches this page.

interface Bridge {
  request(id: string, method: string, url: string, headersJson: string, bodyBase64: string): void;
  openExternal(url: string): void;
  openFile(path: string): void;
  print(title: string, html: string): void;
  closed(): void;
}

declare global {
  interface Window {
    FileYardAndroid?: Bridge;
    __fyResolve?: (id: string, status: number, headersJson: string, bodyBase64: string) => void;
    fyBack?: () => void;
    fyFlush?: () => void;
  }
}

const bridge = window.FileYardAndroid;
const pending = new Map<string, (r: Response) => void>();
let seq = 0;

function toBase64(bytes: Uint8Array): string {
  let s = "";
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(s);
}

function fromBase64(b64: string): Uint8Array<ArrayBuffer> {
  const s = atob(b64);
  const out = new Uint8Array(new ArrayBuffer(s.length));
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);
  return out;
}

window.__fyResolve = (id, status, headersJson, bodyBase64) => {
  const done = pending.get(id);
  if (!done) return;
  pending.delete(id);
  const body = status === 204 || status === 304 || !bodyBase64 ? null : fromBase64(bodyBase64);
  // status 0 is the bridge reporting a network failure, which fetch reports
  // as a rejected promise rather than a response.
  done(new Response(body, { status: status || 599, headers: JSON.parse(headersJson || "{}") }));
};

if (bridge) {
  setApiFetch(async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.pathname + input.search : input.url;
    const method = (init?.method ?? "GET").toUpperCase();
    if (method === "GET" || method === "HEAD") return fetch(input, init);
    let body = "";
    const b = init?.body;
    if (b instanceof Blob) body = toBase64(new Uint8Array(await b.arrayBuffer()));
    else if (typeof b === "string") body = toBase64(new TextEncoder().encode(b));
    else if (b instanceof ArrayBuffer) body = toBase64(new Uint8Array(b));
    const headers: Record<string, string> = {};
    new Headers(init?.headers).forEach((v, k) => { headers[k] = v; });
    const id = String(++seq);
    const res = await new Promise<Response>((resolve) => {
      pending.set(id, resolve);
      bridge.request(id, method, new URL(url, location.href).pathname + new URL(url, location.href).search, JSON.stringify(headers), body);
    });
    if (res.status === 599) throw new TypeError("network request failed");
    return res;
  });
}

function App() {
  const params = new URLSearchParams(location.hash.slice(1));
  const spaceId = params.get("space") ?? "";
  const canEdit = params.get("edit") === "1";
  const [entry, setEntry] = useState<Entry>(() => ({
    path: params.get("path") ?? "",
    name: params.get("name") ?? "",
    size: Number(params.get("size") ?? 0),
    etag: params.get("etag") ?? "",
    modTime: "",
    isDir: false,
  }));
  const [heading, setHeading] = useState<string | undefined>();
  const [error, setError] = useState("");
  const guard = useRef<CloseGuard | null>(null);

  const flush = useCallback(async () => (guard.current ? guard.current.flush() : true), []);
  window.fyFlush = () => { flush(); };
  window.fyBack = () => { flush().then((ok) => { if (ok) bridge?.closed(); }); };

  const openNote = useCallback(async (p: string, h: string) => {
    if (!(await flush())) return;
    setError("");
    try {
      const dir = parentPath(p);
      const target = await findEntry(spaceId, dir, p.slice(dir ? dir.length + 1 : 0));
      if (!target) { setError(`“${p}” does not exist.`); return; }
      setHeading(h || undefined);
      setEntry(target);
    } catch {
      setError(`Could not open “${p}”.`);
    }
  }, [flush, spaceId]);

  return (
    <div className="note-android">
      <header className="note-android-bar">
        <button className="note-android-back" aria-label="Back" onClick={() => window.fyBack?.()}>‹</button>
        <span className="name">{entry.name}</span>
      </header>
      {error && <div className="banner error" role="alert">{error}</div>}
      <Suspense fallback={<span className="spin" />}>
        <NoteEditor key={entry.path} spaceId={spaceId} entry={entry} canEdit={canEdit} guard={guard}
          initialHeading={heading}
          onOpenNote={openNote}
          onReplaced={(e) => { setHeading(undefined); setEntry(e); }}
          onOpenExternal={(url) => bridge?.openExternal(url)}
          onOpenFile={(path) => bridge?.openFile(path)}
          onExportPdf={(title, html) => bridge?.print(title, html)} />
      </Suspense>
    </div>
  );
}

createRoot(document.getElementById("root")!).render(<StrictMode><App /></StrictMode>);
