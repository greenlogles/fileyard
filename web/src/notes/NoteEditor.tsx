import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { autocompletion } from "@codemirror/autocomplete";
import { defaultKeymap, history, historyKeymap } from "@codemirror/commands";
import { deleteMarkupBackward, insertNewlineContinueMarkup, markdownLanguage } from "@codemirror/lang-markdown";
import { Language, LanguageSupport } from "@codemirror/language";
import type { MarkdownParser } from "@lezer/markdown";
import { EditorSelection, EditorState } from "@codemirror/state";
import { EditorView, keymap, placeholder } from "@codemirror/view";
import { api, ApiError, fetchApi, parentPath, type Entry } from "../api";
import { Modal } from "../components/Modal";
import { linkCompletion } from "./completion";
import { exportPdf, printableHtml } from "./exportPdf";
import { ImagePicker } from "./ImagePicker";
import { encodeDest, headingSlug, relativePath, WikiResolver, type LinkTarget } from "./links";
import { livePreview } from "./livePreview";
import { renderNote } from "./render";
import { frontmatter, wikiLinks } from "./syntax";

// Saving waits for a pause rather than following every keystroke: each save
// is a version, and history keeps a fixed number per file, so saving every
// few seconds would push the meaningful versions out.
const AUTOSAVE_MS = 15000;
const MAX_NOTE_BYTES = 5 * 1024 * 1024;

// Built from markdownLanguage's own parser and data facet rather than through
// markdown(): that helper drags in the HTML, CSS and JavaScript languages for
// highlighting embedded HTML, which tripled the editor's size. Sharing the
// facet keeps lang-markdown's list-continuation commands working.
const noteLanguage = new LanguageSupport(new Language(
  markdownLanguage.data,
  (markdownLanguage.parser as MarkdownParser).configure([wikiLinks, frontmatter]),
  [], "markdown",
));

type Status = "loading" | "saved" | "dirty" | "saving" | "error" | "conflict";
type Conflict = { deleted: boolean; current?: Entry };

export interface CloseGuard {
  // Saves pending edits. Resolves false when the note must stay open (a
  // conflict or a failed save), so the caller does not discard the edits.
  flush: () => Promise<boolean>;
}

export default function NoteEditor({
  spaceId, entry, canEdit, guard, onOpenNote, onReplaced, initialHeading,
  onOpenExternal = (url) => { window.open(url, "_blank", "noopener,noreferrer"); },
  onOpenFile = (path) => { window.open(api.downloadURL(spaceId, path, true), "_blank", "noopener"); },
  onExportPdf,
}: {
  spaceId: string;
  entry: Entry;
  canEdit: boolean;
  guard: React.MutableRefObject<CloseGuard | null>;
  onOpenNote: (path: string, heading: string) => void;
  onReplaced: (entry: Entry) => void;
  // Set when the note was opened through a link to one of its headings.
  initialHeading?: string;
  // Hosts without window.open or window.print (the Android WebView) supply
  // their own.
  onOpenExternal?: (url: string) => void;
  onOpenFile?: (path: string) => void;
  onExportPdf?: (title: string, html: string) => void;
}) {
  const noteDir = parentPath(entry.path);
  // A .txt file gets the same saving, conflicts and keyboard handling, but no
  // Markdown: its asterisks and brackets are text, not formatting.
  const markdown = /\.(md|markdown)$/i.test(entry.name);
  const mime = markdown ? "text/markdown" : "text/plain";
  const resolver = useMemo(() => new WikiResolver(spaceId, noteDir), [spaceId, noteDir]);

  const host = useRef<HTMLDivElement>(null);
  const readHost = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const etag = useRef(entry.etag);
  const saving = useRef<Promise<boolean> | null>(null);
  const timer = useRef<number | undefined>(undefined);
  const statusRef = useRef<Status>("loading");

  const [status, setStatusState] = useState<Status>("loading");
  const [loadError, setLoadError] = useState("");
  const [saveError, setSaveError] = useState("");
  const [conflict, setConflict] = useState<Conflict | null>(null);
  const [confirmDiscard, setConfirmDiscard] = useState(false);
  const [mode, setMode] = useState<"edit" | "read">(canEdit || !markdown ? "edit" : "read");
  const [picker, setPicker] = useState<{ file?: File } | null>(null);
  const [notice, setNotice] = useState("");
  const [exporting, setExporting] = useState(false);
  const [text, setText] = useState<string | null>(null);

  const setStatus = (s: Status) => { statusRef.current = s; setStatusState(s); };

  const save = useCallback(async (): Promise<boolean> => {
    window.clearTimeout(timer.current);
    if (saving.current) {
      await saving.current;
    }
    const v = view.current;
    if (!v || !canEdit) return true;
    if (statusRef.current === "conflict") return false;
    if (statusRef.current !== "dirty" && statusRef.current !== "error") return true;
    const doc = v.state.doc;
    const run = (async () => {
      setStatus("saving");
      setSaveError("");
      try {
        const saved = await api.writeIfMatch(spaceId, entry.path, new Blob([doc.toString()], { type: mime }), etag.current);
        etag.current = saved.etag;
        setStatus(view.current?.state.doc.eq(doc) ? "saved" : "dirty");
        if (statusRef.current === "dirty") schedule();
        return true;
      } catch (err) {
        if (err instanceof ApiError && err.status === 412) {
          setConflict({ deleted: !!err.body?.deleted, current: err.body?.current });
          setStatus("conflict");
        } else {
          setSaveError(err instanceof Error ? err.message : "Could not save.");
          setStatus("error");
        }
        return false;
      }
    })();
    saving.current = run;
    const ok = await run;
    saving.current = null;
    return ok;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [spaceId, entry.path, canEdit]);

  const saveRef = useRef(save);
  saveRef.current = save;
  function schedule() {
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => { saveRef.current(); }, AUTOSAVE_MS);
  }

  const onLink = useCallback((t: LinkTarget) => {
    if (t.kind === "external") onOpenExternal(t.url);
    else if (t.kind === "broken") setNotice(`This link is broken: ${t.reason}.`);
    else if (t.kind === "anchor") jumpToHeading(t.heading);
    else if (/\.(md|markdown)$/i.test(t.path)) {
      if (t.path === entry.path) jumpToHeading(t.heading);
      else onOpenNote(t.path, t.heading);
    } else onOpenFile(t.path);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [entry.path, spaceId, onOpenNote, mode]);

  function jumpToHeading(heading: string) {
    if (!heading) return;
    const slug = headingSlug(heading);
    const v = view.current;
    if (mode === "read") {
      readHost.current?.querySelector(`#${CSS.escape(slug)}`)?.scrollIntoView({ block: "start" });
      return;
    }
    if (!v) return;
    for (let i = 1; i <= v.state.doc.lines; i++) {
      const line = v.state.doc.line(i);
      const m = /^#{1,6}\s+(.*?)\s*#*\s*$/.exec(line.text);
      if (m && headingSlug(m[1]) === slug) {
        v.dispatch({ selection: { anchor: line.from }, effects: EditorView.scrollIntoView(line.from, { y: "start" }) });
        v.focus();
        return;
      }
    }
    setNotice(`No heading “${heading}” in this note.`);
  }

  // Load once per file.
  useEffect(() => {
    let cancelled = false;
    setStatus("loading");
    setLoadError("");
    if (entry.size > MAX_NOTE_BYTES) {
      setLoadError("This note is too large to open in the editor. Download it instead.");
      return;
    }
    fetchApi(api.downloadURL(spaceId, entry.path, true), { credentials: "same-origin", cache: "no-store" })
      .then(async (r) => {
        if (!r.ok) throw new Error("could not load");
        const tag = r.headers.get("ETag")?.replace(/^W\//, "").replace(/"/g, "");
        if (tag) etag.current = tag;
        return r.text();
      })
      .then((t) => { if (!cancelled) { setText(t); setStatus("saved"); } })
      .catch(() => { if (!cancelled) setLoadError("Could not load this note."); });
    return () => { cancelled = true; };
  }, [spaceId, entry.path, entry.size]);

  // The editor itself, created once the text has arrived.
  useEffect(() => {
    if (text === null || !host.current || view.current) return;
    const wrap = (mark: string) => (v: EditorView) => {
      v.dispatch(v.state.changeByRange((r) => ({
        changes: [{ from: r.from, insert: mark }, { from: r.to, insert: mark }],
        range: EditorSelection.range(r.from + mark.length, r.to + mark.length),
      })));
      return true;
    };
    const v = new EditorView({
      parent: host.current,
      state: EditorState.create({
        doc: text,
        extensions: [
          history(),
          markdown ? [
            noteLanguage,
            livePreview({ spaceId, noteDir, resolver, onLink: (t) => onLinkRef.current(t) }),
            autocompletion({ override: [linkCompletion(spaceId, noteDir, entry.path)], icons: false }),
          ] : [],
          keymap.of([
            { key: "Mod-s", preventDefault: true, run: () => { saveRef.current(); return true; } },
            ...(markdown ? [
              { key: "Mod-b", run: wrap("**") },
              { key: "Mod-i", run: wrap("*") },
              { key: "Enter", run: insertNewlineContinueMarkup },
              { key: "Backspace", run: deleteMarkupBackward },
            ] : []),
            ...defaultKeymap,
            ...historyKeymap,
          ]),
          EditorView.lineWrapping,
          EditorState.readOnly.of(!canEdit),
          EditorView.editable.of(canEdit),
          placeholder(markdown ? "Start writing… Type [[ to link a note." : "Start writing…"),
          EditorView.contentAttributes.of({ "aria-label": `Edit ${entry.name}` }),
          EditorView.updateListener.of((u) => {
            if (!u.docChanged) return;
            if (statusRef.current === "saved" || statusRef.current === "error") setStatus("dirty");
            if (statusRef.current === "dirty") schedule();
          }),
          EditorView.domEventHandlers({
            paste(e) {
              const f = Array.from(e.clipboardData?.files ?? []).find((x) => x.type.startsWith("image/"));
              if (!f || !canEdit || !markdown) return false;
              e.preventDefault();
              setPicker({ file: f });
              return true;
            },
            drop(e, view) {
              const f = Array.from(e.dataTransfer?.files ?? []).find((x) => x.type.startsWith("image/"));
              if (!f || !canEdit || !markdown) return false;
              e.preventDefault();
              const pos = view.posAtCoords({ x: e.clientX, y: e.clientY });
              if (pos !== null) view.dispatch({ selection: { anchor: pos } });
              setPicker({ file: f });
              return true;
            },
          }),
        ],
      }),
    });
    view.current = v;
    // Not on touch screens: focusing raises the keyboard over a note the user
    // may only have opened to read.
    if (canEdit && window.matchMedia("(pointer: fine)").matches) v.focus();
    if (initialHeading) jumpToHeading(initialHeading);
    return () => { v.destroy(); view.current = null; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [text]);

  const onLinkRef = useRef(onLink);
  onLinkRef.current = onLink;

  // Reading view: rendered from the editor's current text, not the saved file.
  useEffect(() => {
    if (mode !== "read" || !readHost.current || text === null) return;
    const src = view.current?.state.doc.toString() ?? text;
    const { root } = renderNote(src, document, { spaceId, noteDir, resolver, onLink });
    readHost.current.replaceChildren(root);
    if (initialHeading && !canEdit) {
      readHost.current.querySelector(`#${CSS.escape(headingSlug(initialHeading))}`)?.scrollIntoView({ block: "start" });
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mode, text, spaceId, noteDir, resolver, onLink]);

  useEffect(() => {
    guard.current = { flush: () => saveRef.current() };
    const beforeUnload = (e: BeforeUnloadEvent) => {
      if (["dirty", "saving", "error", "conflict"].includes(statusRef.current)) e.preventDefault();
    };
    window.addEventListener("beforeunload", beforeUnload);
    return () => {
      guard.current = null;
      window.removeEventListener("beforeunload", beforeUnload);
      window.clearTimeout(timer.current);
    };
  }, [guard]);

  function insertImage(path: string, alt: string) {
    setPicker(null);
    const v = view.current;
    if (!v) return;
    const md = `![${alt.replace(/[[\]]/g, "")}](${encodeDest(relativePath(noteDir, path))})`;
    const r = v.state.selection.main;
    const line = v.state.doc.lineAt(r.from);
    const lead = r.from > line.from && line.text.trim() ? "\n" : "";
    v.dispatch({ changes: { from: r.from, to: r.to, insert: lead + md }, selection: { anchor: r.from + lead.length + md.length } });
    v.focus();
  }

  function format(kind: "bold" | "italic" | "heading" | "task" | "link") {
    const v = view.current;
    if (!v) return;
    if (kind === "bold" || kind === "italic") {
      const mark = kind === "bold" ? "**" : "*";
      v.dispatch(v.state.changeByRange((r) => ({
        changes: [{ from: r.from, insert: mark }, { from: r.to, insert: mark }],
        range: EditorSelection.range(r.from + mark.length, r.to + mark.length),
      })));
    } else if (kind === "link") {
      const r = v.state.selection.main;
      const label = v.state.sliceDoc(r.from, r.to) || "text";
      const insert = `[${label}](https://)`;
      const urlAt = r.from + label.length + 3;
      v.dispatch({ changes: { from: r.from, to: r.to, insert }, selection: { anchor: urlAt, head: urlAt + 8 } });
    } else {
      const line = v.state.doc.lineAt(v.state.selection.main.head);
      const prefix = kind === "heading" ? "## " : "- [ ] ";
      const strip = kind === "heading" ? /^#{1,6}\s+/ : /^\s*[-*+]\s+\[[ xX]\]\s+/;
      const m = strip.exec(line.text);
      v.dispatch(m
        ? { changes: { from: line.from, to: line.from + m[0].length, insert: "" } }
        : { changes: { from: line.from, insert: prefix } });
    }
    v.focus();
  }

  async function keepBoth() {
    const v = view.current;
    if (!v) return;
    try {
      const forked = await api.writeFork(spaceId, entry.path, new Blob([v.state.doc.toString()], { type: mime }));
      setStatus("saved");
      setConflict(null);
      onReplaced(forked);
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : "Could not save a copy.");
    }
  }

  function discardMine() {
    setConfirmDiscard(false);
    setConflict(null);
    setText(null);
    setStatus("loading");
    fetchApi(api.downloadURL(spaceId, entry.path, true), { credentials: "same-origin", cache: "no-store" })
      .then(async (r) => {
        if (!r.ok) throw new Error("gone");
        const tag = r.headers.get("ETag")?.replace(/^W\//, "").replace(/"/g, "");
        if (tag) etag.current = tag;
        return r.text();
      })
      .then((t) => { setText(t); setStatus("saved"); })
      .catch(() => setLoadError("This note no longer exists on the server."));
  }

  async function doExport() {
    setExporting(true);
    try {
      const src = view.current?.state.doc.toString() ?? text ?? "";
      const title = entry.name.replace(/\.(md|markdown)$/i, "");
      if (onExportPdf) onExportPdf(title, await printableHtml(src, title, { spaceId, noteDir, resolver }));
      else await exportPdf(src, title, { spaceId, noteDir, resolver });
    } finally {
      setExporting(false);
    }
  }

  const statusLabel: Record<Status, string> = {
    loading: "Loading…", saved: "Saved", dirty: "Unsaved changes", saving: "Saving…",
    error: "Not saved", conflict: "Not saved — changed elsewhere",
  };

  if (loadError) return <div className="note-shell"><div className="banner error" role="alert">{loadError}</div></div>;

  return (
    <div className="note-shell">
      <div className="note-toolbar" role="toolbar" aria-label="Note">
        {canEdit && markdown && (
          <div className="seg" role="group" aria-label="Mode">
            <button className={mode === "edit" ? "active" : ""} aria-pressed={mode === "edit"} onClick={() => setMode("edit")}>Edit</button>
            <button className={mode === "read" ? "active" : ""} aria-pressed={mode === "read"} onClick={() => setMode("read")}>Read</button>
          </div>
        )}
        {canEdit && markdown && mode === "edit" && (
          <div className="note-format">
            <button title="Bold (Ctrl+B)" aria-label="Bold" onClick={() => format("bold")}><b>B</b></button>
            <button title="Italic (Ctrl+I)" aria-label="Italic" onClick={() => format("italic")}><i>I</i></button>
            <button title="Heading" aria-label="Heading" onClick={() => format("heading")}>H</button>
            <button title="Checklist item" aria-label="Checklist item" onClick={() => format("task")}>☐</button>
            <button title="Link" aria-label="Link" onClick={() => format("link")}>🔗</button>
            <button title="Insert image" aria-label="Insert image" onClick={() => setPicker({})}>🖼</button>
          </div>
        )}
        <span style={{ flex: 1 }} />
        {canEdit && <span className={`note-status ${status}`} role="status">{statusLabel[status]}</span>}
        {canEdit && (status === "dirty" || status === "error") && <button className="btn sm" onClick={() => save()}>Save</button>}
        {markdown && (
          <button className="btn sm" onClick={doExport} disabled={exporting || text === null}>
            {exporting ? "Preparing…" : "Export PDF"}
          </button>
        )}
      </div>

      {notice && (
        <div className="banner info" role="status">
          {notice} <button className="btn sm" onClick={() => setNotice("")}>Dismiss</button>
        </div>
      )}
      {saveError && <div className="banner error" role="alert">Could not save: {saveError}. Your text is still here; it will be retried.</div>}
      {conflict && (
        <div className="banner error note-conflict" role="alert">
          <span>
            {conflict.deleted
              ? "This note was deleted elsewhere while you were editing. Your text has not been saved."
              : "This note was changed elsewhere while you were editing. Your text has not been saved."}
          </span>
          <button className="btn sm primary" onClick={keepBoth}>Keep both (save mine as a copy)</button>
          {!conflict.deleted && <button className="btn sm" onClick={() => setConfirmDiscard(true)}>Discard mine and load theirs</button>}
        </div>
      )}

      <div className="note-page">
        {text === null && <span className="spin" />}
        <div ref={host} className={markdown ? "note-editor" : "note-editor plain"} hidden={mode !== "edit"} />
        <div ref={readHost} className="note-read" hidden={mode !== "read"} />
      </div>

      {picker && (
        <ImagePicker spaceId={spaceId} noteDir={noteDir} initialFile={picker.file}
          onPick={insertImage} onClose={() => { setPicker(null); view.current?.focus(); }} />
      )}
      {confirmDiscard && (
        <Modal title="Discard your changes?" danger confirmLabel="Discard my changes"
          onClose={() => setConfirmDiscard(false)} onConfirm={discardMine}>
          <p>Your edits since the last save will be lost, and the version saved elsewhere will be loaded. Use “Keep both” instead to save your text as a separate copy.</p>
        </Modal>
      )}
    </div>
  );
}
