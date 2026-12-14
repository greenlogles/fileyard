import { useCallback, useEffect, useRef, useState, type DragEvent } from "react";
import {
  readOnlyReason,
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
import { opensInEditor, Viewer } from "./Viewer";
import { ShareDialog } from "./ShareDialog";
import { VersionHistory } from "./VersionHistory";
import { FileBadge, Icon } from "./Icon";

interface UploadTask {
  id: number;
  name: string;
  sent: number;
  total: number;
  file: File;
  targetPath: string;
  state: "queued" | "active" | "complete" | "failed" | "cancelled";
  error?: string;
}

// Page sizes offered in the footer. 100 is the default because rendering is
// the bottleneck, not the request: a 50k-file folder returns quickly and then
// locks the tab up laying out 50k rows.
const PAGE_SIZES = [100, 250, 500, 1000];

const SORT_KEYS = ["name", "size", "modTime"] as const;
type SortKey = (typeof SORT_KEYS)[number];
type Sort = { by: SortKey; dir: 1 | -1 };
// Matches MaxPageSize in internal/files: asking for more is silently clamped,
// so "show all" pages at the largest size the server will actually honour.
const MAX_PAGE_SIZE = 2000;

export function Browser({
  space,
  spaceId,
  path,
  onNavigate,
  onOpenSnapshots,
}: {
  space: Space | null;
  spaceId: string;
  path: string;
  onNavigate: (path: string) => void;
  onOpenSnapshots?: (path: string) => void;
}) {
  const [entries, setEntries] = useState<Entry[]>([]);
  const [total, setTotal] = useState(0);
  const [cursor, setCursor] = useState<string | undefined>(undefined);
  const [loadingMore, setLoadingMore] = useState(false);
  // How many entries to fetch at a time. Kept modest by default: a folder with
  // 50k files renders 50k rows otherwise, and the browser, not the server, is
  // what stalls. "All" is offered because sorting and select-all only cover
  // what has actually been loaded.
  const [pageSize, setPageSize] = useState<number>(() => {
    const saved = Number(localStorage.getItem("fileyard.pageSize"));
    return PAGE_SIZES.includes(saved) ? saved : 100;
  });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  // Anchor for shift-click range selection, and the row the keyboard is on.
  const [anchor, setAnchor] = useState<string | null>(null);
  const [focusIdx, setFocusIdx] = useState(-1);
  const [dragOver, setDragOver] = useState<string | null>(null);
  const [viewing, setViewing] = useState<Entry | null>(null);
  const [layout, setLayout] = useState<"list" | "grid">(() =>
    (localStorage.getItem("fileyard.layout") as "list" | "grid") || "list",
  );
  // One order for every folder and space, kept across reloads: re-sorting on
  // each folder is what makes a sort feel like it was forgotten.
  const [sort, setSort] = useState<Sort>(() => {
    const [by, dir] = (localStorage.getItem("fileyard.sort") || "").split(":");
    return SORT_KEYS.includes(by as SortKey) && (dir === "1" || dir === "-1")
      ? { by: by as SortKey, dir: Number(dir) as 1 | -1 }
      : { by: "name", dir: 1 };
  });

  const [uploads, setUploads] = useState<UploadTask[]>([]);
  const [dragging, setDragging] = useState(false);
  const [newFolderOpen, setNewFolderOpen] = useState(false);
  const [newFolderName, setNewFolderName] = useState("");
  const [newNoteOpen, setNewNoteOpen] = useState(false);
  const [newNoteName, setNewNoteName] = useState("");
  const [newNoteKind, setNewNoteKind] = useState<"md" | "txt">("md");
  const [renaming, setRenaming] = useState<Entry | null>(null);
  const [renameValue, setRenameValue] = useState("");
  const [sharing, setSharing] = useState<Entry | null>(null);
  const [history, setHistory] = useState<Entry | null>(null);
  const [details, setDetails] = useState<Entry | null>(null);
  // full: the grid has no inline Share/Trash buttons, so its menu carries them
  // at every width rather than only on narrow screens.
  const [actionMenu, setActionMenu] = useState<{ entry: Entry; top: number; right: number; full: boolean } | null>(null);
  const [notice, setNotice] = useState("");
  const [uploadMenuOpen, setUploadMenuOpen] = useState(false);
  // Fixed rather than absolute: below 1100px the action row scrolls
  // horizontally, and overflow-x:auto clips an absolutely placed menu to
  // nothing, so on a phone the button appeared to do nothing.
  const [uploadMenuPos, setUploadMenuPos] = useState<{ top: number; right: number } | null>(null);

  const fileInput = useRef<HTMLInputElement>(null);
  const folderInput = useRef<HTMLInputElement>(null);
  const uploadSeq = useRef(0);
  const uploadControllers = useRef(new Map<number, AbortController>());
  const detailsReturnFocus = useRef<HTMLElement | null>(null);
  const detailsClose = useRef<HTMLButtonElement>(null);
  // The key handler is bound once; these refs let it read current state without
  // tearing down and rebinding the listener on every render.
  const sortedRef = useRef<Entry[]>([]);
  const focusIdxRef = useRef(-1);
  const actionMenuRef = useRef<HTMLDivElement>(null);

  // A read-only space refuses writes whatever the role; hiding the controls
  // beats offering an upload that the server then answers with 403.
  const canWrite = !space || (space.role !== "viewer" && !space.readOnly);
  const canManage = !space || space.role === "manager";

  useEffect(() => {
    if (!actionMenu) return;

    actionMenuRef.current?.querySelector<HTMLButtonElement>("button")?.focus();
    const closeOutside = (ev: PointerEvent) => {
      if (!(ev.target as Element).closest("[data-file-actions]")) setActionMenu(null);
    };
    const closeOnEscape = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") setActionMenu(null);
    };
    const closeOnViewportChange = () => setActionMenu(null);

    document.addEventListener("pointerdown", closeOutside);
    document.addEventListener("keydown", closeOnEscape);
    window.addEventListener("resize", closeOnViewportChange);
    document.addEventListener("scroll", closeOnViewportChange, true);
    return () => {
      document.removeEventListener("pointerdown", closeOutside);
      document.removeEventListener("keydown", closeOnEscape);
      window.removeEventListener("resize", closeOnViewportChange);
      document.removeEventListener("scroll", closeOnViewportChange, true);
    };
  }, [actionMenu]);

  useEffect(() => {
    if (!uploadMenuOpen) return;
    const closeOutside = (ev: PointerEvent) => {
      if (!(ev.target as Element).closest("[data-upload-menu]")) setUploadMenuOpen(false);
    };
    const closeOnEscape = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") setUploadMenuOpen(false);
    };
    const close = () => setUploadMenuOpen(false);
    document.addEventListener("pointerdown", closeOutside);
    document.addEventListener("keydown", closeOnEscape);
    document.addEventListener("scroll", close, true);
    window.addEventListener("resize", close);
    return () => {
      document.removeEventListener("pointerdown", closeOutside);
      document.removeEventListener("keydown", closeOnEscape);
      document.removeEventListener("scroll", close, true);
      window.removeEventListener("resize", close);
    };
  }, [uploadMenuOpen]);

  function toggleActionMenu(entry: Entry, button: HTMLButtonElement, full = false) {
    if (actionMenu?.entry.path === entry.path) {
      setActionMenu(null);
      return;
    }
    const rect = button.getBoundingClientRect();
    const showAll = full || window.matchMedia("(max-width: 720px)").matches;
    const itemCount = 1 + (showAll && canManage ? 1 : 0) + (!entry.isDir ? 1 : 0)
      + (canWrite ? 1 : 0) + (showAll && canWrite ? 1 : 0);
    const estimatedHeight = 10 + itemCount * 38 + (showAll && canWrite ? 5 : 0);
    const top = window.innerHeight - rect.bottom >= estimatedHeight
      ? rect.bottom + 4
      : Math.max(8, rect.top - estimatedHeight - 4);
    setActionMenu({ entry, top, right: Math.max(8, window.innerWidth - rect.right), full });
  }

  function renderActions(e: Entry, full = false) {
    const narrowOnly = full ? "" : "mobile-menu-action";
    return (
      <span className="file-actions" data-file-actions>
        <button className="btn sm ghost more-action" title="More actions"
          aria-label={`More actions for ${e.name}`}
          aria-haspopup="menu"
          aria-expanded={actionMenu?.entry.path === e.path}
          aria-controls={actionMenu?.entry.path === e.path ? "file-action-menu" : undefined}
          onClick={(ev) => toggleActionMenu(e, ev.currentTarget, full)}>
          <Icon name="more" size={18} />
        </button>
        {actionMenu?.entry.path === e.path && (
          <div id="file-action-menu" ref={actionMenuRef} className="file-action-menu" role="menu"
            style={{ top: actionMenu.top, insetInlineEnd: actionMenu.right }}>
            <button role="menuitem" onClick={() => {
              openDetails(e); setActionMenu(null);
            }}><Icon name="file" size={17} /> Details</button>
            {canManage && (
              <button className={narrowOnly} role="menuitem" onClick={() => {
                setActionMenu(null); setSharing(e);
              }}><Icon name="share" size={17} /> Share</button>
            )}
            {!e.isDir && (
              // Viewer-level: reading history is reading the file, and
              // restoring from the dialog checks editor rights itself.
              <button role="menuitem" onClick={() => {
                setActionMenu(null); setHistory(e);
              }}><Icon name="versions" size={17} /> Version history</button>
            )}
            {canWrite && (
              <button role="menuitem" onClick={() => {
                setActionMenu(null); setRenaming(e); setRenameValue(e.name);
              }}><Icon name="edit" size={17} /> Rename</button>
            )}
            {canWrite && (
              <button className={`danger separated ${narrowOnly}`} role="menuitem" onClick={() => {
                setActionMenu(null); void deleteEntries([e.path]);
              }}><Icon name="trash" size={17} /> Move to trash</button>
            )}
          </div>
        )}
      </span>
    );
  }

  function openDetails(entry: Entry) {
    detailsReturnFocus.current = document.activeElement as HTMLElement | null;
    setDetails(entry);
  }

  function closeDetails() {
    setDetails(null);
    requestAnimationFrame(() => detailsReturnFocus.current?.focus());
  }

  useEffect(() => {
    if (!details) return;
    detailsClose.current?.focus();
    const escape = (e: KeyboardEvent) => { if (e.key === "Escape") closeDetails(); };
    window.addEventListener("keydown", escape);
    return () => window.removeEventListener("keydown", escape);
  }, [details]);

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await api.list(spaceId, path, undefined, pageSize);
      setEntries(res.entries ?? []);
      setTotal(res.total ?? (res.entries ?? []).length);
      setCursor(res.nextCursor);
      setSelected(new Set());
      setAnchor(null);
      setFocusIdx(-1);
    } catch (err: any) {
      setError(err.message || "Could not open this folder");
      setEntries([]);
      setTotal(0);
      setCursor(undefined);
    } finally {
      setLoading(false);
    }
  }, [spaceId, path, pageSize]);

  // Fetch the next page. The cursor names the last entry seen rather than an
  // offset, so entries added or removed mid-scroll do not shift the window.
  const loadMore = useCallback(async () => {
    if (!cursor || loadingMore) return;
    setLoadingMore(true);
    try {
      const res = await api.list(spaceId, path, cursor, pageSize);
      setEntries((prev) => [...prev, ...(res.entries ?? [])]);
      setCursor(res.nextCursor);
    } catch (err: any) {
      setError(err.message || "Could not load more");
    } finally {
      setLoadingMore(false);
    }
  }, [spaceId, path, cursor, pageSize, loadingMore]);

  // Fetch every remaining page. The server caps a single response, so "show
  // all" is a loop rather than one large request; each round trip appends, so
  // the count climbs visibly instead of hanging on a blank screen.
  const loadAll = useCallback(async () => {
    if (!cursor || loadingMore) return;
    setLoadingMore(true);
    try {
      let next: string | undefined = cursor;
      while (next) {
        const res = await api.list(spaceId, path, next, MAX_PAGE_SIZE);
        setEntries((prev) => [...prev, ...(res.entries ?? [])]);
        next = res.nextCursor;
        setCursor(next);
      }
    } catch (err: any) {
      setError(err.message || "Could not load the rest of this folder");
    } finally {
      setLoadingMore(false);
    }
  }, [spaceId, path, cursor, loadingMore]);

  const changePageSize = useCallback((n: number) => {
    localStorage.setItem("fileyard.pageSize", String(n));
    setPageSize(n);
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    localStorage.setItem("fileyard.layout", layout);
  }, [layout]);

  useEffect(() => {
    localStorage.setItem("fileyard.sort", `${sort.by}:${sort.dir}`);
  }, [sort]);

  // Keyboard navigation. Bound to the window rather than a focused list so it
  // works immediately on arrival, but it stands aside whenever a text field or
  // a dialog has focus, so typing in a filename box still types.
  useEffect(() => {
    const onKey = (ev: KeyboardEvent) => {
      const el = document.activeElement;
      const typing = el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement ||
        el instanceof HTMLSelectElement || (el as HTMLElement | null)?.isContentEditable;
      if (typing || viewing || renaming || sharing || newFolderOpen || newNoteOpen) return;
      if (ev.metaKey || ev.ctrlKey || ev.altKey) return;

      const list = sortedRef.current;
      if (!list.length) return;

      switch (ev.key) {
        case "ArrowDown":
          ev.preventDefault();
          setFocusIdx((i) => Math.min(i + 1, list.length - 1));
          break;
        case "ArrowUp":
          ev.preventDefault();
          setFocusIdx((i) => Math.max(i - 1, 0));
          break;
        case "Home":
          ev.preventDefault();
          setFocusIdx(0);
          break;
        case "End":
          ev.preventDefault();
          setFocusIdx(list.length - 1);
          break;
        case "Enter": {
          const e = list[focusIdxRef.current];
          if (e) { ev.preventDefault(); open(e); }
          break;
        }
        case " ": {
          const e = list[focusIdxRef.current];
          if (e) { ev.preventDefault(); toggleSelect(e.path, true); }
          break;
        }
        case "Backspace":
          if (path) { ev.preventDefault(); onNavigate(parentPath(path)); }
          break;
        case "Escape":
          setSelected(new Set());
          setFocusIdx(-1);
          break;
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [viewing, renaming, sharing, newFolderOpen, newNoteOpen, path]);

  // Keep the focused row on screen as the arrows move it.
  useEffect(() => {
    if (focusIdx < 0) return;
    document.querySelector(`[data-row="${focusIdx}"]`)?.scrollIntoView({ block: "nearest" });
  }, [focusIdx]);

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

  sortedRef.current = sorted;
  focusIdxRef.current = focusIdx;

  const previewable = sorted.filter((e) => !e.isDir && e.preview);

  function toggleSort(by: SortKey) {
    setSort((s) => (s.by === by ? { by, dir: s.dir === 1 ? -1 : 1 } : { by, dir: 1 }));
  }

  function toggleSelect(p: string, additive: boolean) {
    setSelected((prev) => {
      const next = additive ? new Set(prev) : new Set<string>();
      if (prev.has(p) && additive) next.delete(p);
      else next.add(p);
      return next;
    });
    setAnchor(p);
  }

  // Shift-click selects everything between the anchor and the clicked row, the
  // behaviour every file manager has.
  function selectRange(to: string) {
    const from = anchor ?? sorted[0]?.path;
    if (!from) return;
    const a = sorted.findIndex((e) => e.path === from);
    const b = sorted.findIndex((e) => e.path === to);
    if (a < 0 || b < 0) return;
    const [lo, hi] = a <= b ? [a, b] : [b, a];
    setSelected(new Set(sorted.slice(lo, hi + 1).map((e) => e.path)));
  }

  function onRowClick(e: Entry, ev: { metaKey: boolean; ctrlKey: boolean; shiftKey: boolean }) {
    if (ev.shiftKey) selectRange(e.path);
    else if (ev.metaKey || ev.ctrlKey) toggleSelect(e.path, true);
    else open(e);
  }

  function open(e: Entry) {
    if (e.isDir) onNavigate(e.path);
    else if (e.preview) setViewing(e);
    else window.location.href = api.downloadURL(spaceId, e.path);
  }

  // ---------------------------------------------------------------- uploads

  const runUpload = useCallback(
    async (file: File, targetPath: string, retryId?: number) => {
      const id = retryId ?? ++uploadSeq.current;
      const controller = new AbortController();
      uploadControllers.current.set(id, controller);
      setUploads((u) => retryId
        ? u.map((t) => t.id === id ? { ...t, sent: 0, error: undefined, state: "active" } : t)
        : [...u, { id, name: file.name, file, targetPath, sent: 0, total: file.size, state: "active" }]);
      try {
        await uploadFile(spaceId, targetPath, file, (sent, total) => {
          setUploads((u) => u.map((t) => (t.id === id ? { ...t, sent, total } : t)));
        }, controller.signal);
        setUploads((u) => u.map((t) => t.id === id ? { ...t, sent: t.total, state: "complete" } : t));
      } catch (err: any) {
        const cancelled = controller.signal.aborted;
        setUploads((u) => u.map((t) => (t.id === id ? { ...t,
          state: cancelled ? "cancelled" : "failed", error: cancelled ? "Cancelled" : err.message || "Failed" } : t)));
      } finally {
        uploadControllers.current.delete(id);
      }
    },
    [spaceId],
  );

  async function uploadAll(files: { file: File; relPath: string }[]) {
    // Sequential rather than parallel: a home uplink saturates on one transfer,
    // and serial uploads keep the progress figures meaningful.
    const queued = files.map((f) => ({
      id: ++uploadSeq.current, name: f.file.name, file: f.file,
      targetPath: joinPath(path, f.relPath), sent: 0, total: f.file.size,
      state: "queued" as const,
    }));
    setUploads((old) => [...old, ...queued]);
    for (const task of queued) {
      await runUpload(task.file, task.targetPath, task.id);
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

  // Create-only, so a name that is already taken is refused rather than
  // emptying the existing note.
  async function createNote() {
    let name = newNoteName.trim();
    if (!name) return;
    if (!/\.(md|markdown|txt)$/i.test(name)) name += `.${newNoteKind}`;
    const type = /\.txt$/i.test(name) ? "text/plain" : "text/markdown";
    try {
      const entry = await api.writeNew(spaceId, joinPath(path, name), new Blob([], { type }));
      setNewNoteOpen(false);
      setNewNoteName("");
      await load();
      setViewing(entry);
    } catch (err: any) {
      setError(err?.status === 409 ? `“${name}” already exists here.` : err.message || "Could not create the file");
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

  async function deleteEntries(targets: string[]) {
    if (!targets.length) return;
    try {
      for (const p of targets) await api.remove(spaceId, p);
      setNotice(`Moved ${targets.length} item${targets.length > 1 ? "s" : ""} to trash.`);
      setSelected(new Set());
      await load();
    } catch (err: any) {
      setError(err.message || "Could not delete");
    }
  }

  function deleteSelected() {
    void deleteEntries(Array.from(selected));
  }

  // Dropping onto a breadcrumb moves items up the tree. Rows can only ever be
  // dropped onto a folder that happens to be listed in the current directory,
  // so without this there is no way to move anything *out* of where it is.
  //
  // The marker is prefixed with NUL so a breadcrumb highlight can never collide
  // with a real path in the same dragOver state.
  function crumbDragOver(ev: React.DragEvent, target: string, marker: string) {
    if (!canWrite) return;
    if (!ev.dataTransfer.types.includes("application/x-fileyard-paths")) return;
    // Dropping into the folder you are already in would be a no-op.
    if (target === path) return;
    ev.preventDefault();
    ev.stopPropagation();
    setDragOver(marker);
  }

  function crumbDrop(ev: React.DragEvent, target: string) {
    const raw = ev.dataTransfer.getData("application/x-fileyard-paths");
    if (!raw || target === path) return;
    ev.preventDefault();
    ev.stopPropagation();
    setDragOver(null);
    setDragging(false);
    void moveInto(target, JSON.parse(raw));
  }

  // Move by dropping a selection onto a folder row.
  async function moveInto(targetDir: string, paths: string[]) {
    try {
      for (const p of paths) {
        const name = p.split("/").pop()!;
        const dest = targetDir ? `${targetDir}/${name}` : name;
        if (dest === p) continue;
        await api.move(spaceId, p, dest);
      }
      setNotice(`Moved ${paths.length} item${paths.length > 1 ? "s" : ""} into ${targetDir || "the space root"}.`);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not move");
    }
  }

  async function copySelected() {
    const targets = Array.from(selected);
    if (!targets.length) return;
    try {
      for (const p of targets) {
        const ext = p.includes(".") ? p.slice(p.lastIndexOf(".")) : "";
        const base = ext ? p.slice(0, -ext.length) : p;
        await api.copy(spaceId, p, `${base} (copy)${ext}`);
      }
      setNotice(`Copied ${targets.length} item${targets.length > 1 ? "s" : ""}.`);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not copy");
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
      <div className="toolbar browser-toolbar">
        <div className="crumbs">
          <button
            className={`crumb${!path ? " current" : ""}${dragOver === "\u0000root" ? " drop-target" : ""}`}
            onClick={() => onNavigate("")}
            onDragOver={(ev) => crumbDragOver(ev, "", "\u0000root")}
            onDragLeave={() => setDragOver(null)}
            onDrop={(ev) => crumbDrop(ev, "")}
          >
            {space?.name ?? "Files"}
          </button>
          {space?.readOnly && (
            <span className="badge" title={readOnlyReason(space)} style={{ marginLeft: 6 }}>
              <Icon name="lock" size={13} /> read-only
            </span>
          )}
          {crumbs.map((c, i) => (
            <span key={i} style={{ display: "contents" }}>
              <span className="crumb-sep">/</span>
              <button
                className={`crumb${i === crumbs.length - 1 ? " current" : ""}${
                  dragOver === "\u0000" + crumbs.slice(0, i + 1).join("/") ? " drop-target" : ""
                }`}
                onClick={() => onNavigate(crumbs.slice(0, i + 1).join("/"))}
                onDragOver={(ev) =>
                  crumbDragOver(ev, crumbs.slice(0, i + 1).join("/"),
                    "\u0000" + crumbs.slice(0, i + 1).join("/"))
                }
                onDragLeave={() => setDragOver(null)}
                onDrop={(ev) => crumbDrop(ev, crumbs.slice(0, i + 1).join("/"))}
              >
                {c}
              </button>
            </span>
          ))}
        </div>

        <div className="browser-actions" aria-label="Folder actions">
          {total > entries.length && (
            <span className="hint">showing {entries.length} of {total.toLocaleString()}</span>
          )}
          {selected.size > 0 && (
            <>
              <span className="badge">{selected.size} selected</span>
              {canWrite && (
                <>
                  <button className="btn sm" onClick={copySelected}>Copy</button>
                  <button className="btn sm danger" onClick={deleteSelected}><Icon name="trash" size={16} /> Move to trash</button>
                </>
              )}
            </>
          )}
          <button className="btn sm" onClick={downloadSelected}><Icon name="download" size={16} /> Download</button>
          {space?.snapshots && onOpenSnapshots && (
            <button className="btn sm" title="See this folder as it was in a ZFS snapshot"
              onClick={() => onOpenSnapshots(path)}>
              <Icon name="versions" size={16} /> Earlier versions
            </button>
          )}
          <button className="btn sm ghost" title="Rescan this folder from disk" aria-label="Rescan this folder from disk" onClick={async () => {
            try {
              const r = await api.scanSpace(spaceId);
              setNotice(`Rescanned: ${r.added} added, ${r.updated} updated, ${r.removed} removed.`);
              await load();
            } catch (err: any) {
              setError(err.message || "Rescan failed");
            }
          }}>
            <Icon name="refresh" size={18} />
          </button>
          <select
            className="input sort-select"
            aria-label="Sort by"
            title="Sort by"
            value={`${sort.by}:${sort.dir}`}
            onChange={(ev) => {
              const [by, dir] = ev.target.value.split(":");
              setSort({ by: by as SortKey, dir: Number(dir) as 1 | -1 });
            }}
          >
            <option value="name:1">Name A–Z</option>
            <option value="name:-1">Name Z–A</option>
            <option value="modTime:-1">Newest first</option>
            <option value="modTime:1">Oldest first</option>
            <option value="size:-1">Largest first</option>
            <option value="size:1">Smallest first</option>
          </select>
          <div className="view-toggle" role="group" aria-label="Layout">
            <button
              className={layout === "list" ? "active" : ""}
              title="List view" aria-label="List view" aria-pressed={layout === "list"}
              onClick={() => setLayout("list")}
            >
              <Icon name="list" size={16} />
            </button>
            <button
              className={layout === "grid" ? "active" : ""}
              title="Grid view" aria-label="Grid view" aria-pressed={layout === "grid"}
              onClick={() => setLayout("grid")}
            >
              <Icon name="grid" size={16} />
            </button>
          </div>
          {canWrite && (
            <>
              <button className="btn sm" onClick={() => setNewFolderOpen(true)}><Icon name="plus" size={16} /> New folder</button>
              <button className="btn sm" onClick={() => setNewNoteOpen(true)}><Icon name="plus" size={16} /> New file</button>
              <div className="dropdown upload-dropdown" data-upload-menu>
                <button className="btn sm primary" onClick={(ev) => {
                  const r = ev.currentTarget.getBoundingClientRect();
                  setUploadMenuPos({ top: r.bottom + 6, right: Math.max(8, window.innerWidth - r.right) });
                  setUploadMenuOpen((v) => !v);
                }}
                  aria-haspopup="menu" aria-expanded={uploadMenuOpen}>
                  <Icon name="upload" size={16} /> Upload ▾
                </button>
                {uploadMenuOpen && (
                  <div className="dropdown-menu" role="menu"
                    style={uploadMenuPos ? { position: "fixed", top: uploadMenuPos.top, right: uploadMenuPos.right } : undefined}>
                    <button role="menuitem" onClick={() => { setUploadMenuOpen(false); fileInput.current?.click(); }}>
                      <Icon name="upload" size={16} /> Upload files
                    </button>
                    <button role="menuitem" onClick={() => { setUploadMenuOpen(false); folderInput.current?.click(); }}>
                      <Icon name="upload" size={16} /> Upload folder
                    </button>
                  </div>
                )}
              </div>
            </>
          )}
        </div>
      </div>

      <input ref={fileInput} type="file" multiple hidden
        onChange={(e) => { onPickFiles(e.target.files); e.target.value = ""; }} />
      <input ref={folderInput} type="file" hidden
        // @ts-expect-error non-standard but supported in every target browser
        webkitdirectory="" directory=""
        onChange={(e) => { onPickFolder(e.target.files); e.target.value = ""; }} />

      <div className="content">
        {error && <div className="banner error" role="alert">{error}</div>}
        {notice && <div className="banner info" role="status">{notice}</div>}

        {loading ? (
          <div className="empty"><span className="spin" /></div>
        ) : sorted.length === 0 ? (
          <div className="empty">
            <div className="big"><Icon name="folder" size={44} /></div>
            <p><strong>This folder is empty</strong></p>
            {canWrite && <p className="hint">Upload files or drop them here.</p>}
          </div>
        ) : layout === "grid" ? (
          <div className="grid">
            {sorted.map((e) => (
              <div
                key={e.path}
                className={`tile${selected.has(e.path) ? " selected" : ""}`}
                onClick={(ev) => onRowClick(e, ev)}
              >
                <div className="tile-media">
                  {!e.isDir && e.thumb ? (
                    <img src={api.thumbURL(spaceId, e.path)} alt="" loading="lazy" />
                  ) : e.isDir ? (
                    <Icon name="folder" size={36} />
                  ) : (
                    <FileBadge name={e.name} />
                  )}
                </div>
                <div className="tile-foot">
                  <div className="tile-name" title={e.name}>{e.name}</div>
                  {/* The menu is a React child of the tile, so its clicks would
                      otherwise bubble into onRowClick and open the file. */}
                  <span onClick={(ev) => ev.stopPropagation()}>{renderActions(e, true)}</span>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <table className="files">
            <thead>
              <tr>
                <th className="col-check">
                  <input
                    type="checkbox"
                    aria-label="Select all"
                    checked={sorted.length > 0 && selected.size === sorted.length}
                    ref={(el) => {
                      if (el) el.indeterminate = selected.size > 0 && selected.size < sorted.length;
                    }}
                    onChange={(ev) =>
                      setSelected(ev.target.checked ? new Set(sorted.map((x) => x.path)) : new Set())
                    }
                  />
                </th>
                <th className="col-icon"></th>
                <th onClick={() => toggleSort("name")}>Name {sort.by === "name" ? (sort.dir === 1 ? "↑" : "↓") : ""}</th>
                <th className="col-size" onClick={() => toggleSort("size")}>Size {sort.by === "size" ? (sort.dir === 1 ? "↑" : "↓") : ""}</th>
                <th className="col-date" onClick={() => toggleSort("modTime")}>Modified {sort.by === "modTime" ? (sort.dir === 1 ? "↑" : "↓") : ""}</th>
                <th className="col-actions"></th>
              </tr>
            </thead>
            <tbody>
              {sorted.map((e, i) => (
                <tr
                  key={e.path}
                  data-row={i}
                  className={
                    (selected.has(e.path) ? "selected" : "") +
                    (focusIdx === i ? " focused" : "") +
                    (dragOver === e.path ? " drop-target" : "")
                  }
                  draggable={canWrite}
                  onDragStart={(ev) => {
                    // Drag the whole selection when the dragged row is part of
                    // it; otherwise drag just this row.
                    const paths = selected.has(e.path) ? Array.from(selected) : [e.path];
                    ev.dataTransfer.setData("application/x-fileyard-paths", JSON.stringify(paths));
                    ev.dataTransfer.effectAllowed = "move";
                  }}
                  onDragOver={(ev) => {
                    if (!canWrite || !e.isDir) return;
                    if (!ev.dataTransfer.types.includes("application/x-fileyard-paths")) return;
                    ev.preventDefault();
                    ev.stopPropagation();
                    setDragOver(e.path);
                  }}
                  onDragLeave={() => setDragOver((d) => (d === e.path ? null : d))}
                  onDrop={(ev) => {
                    const raw = ev.dataTransfer.getData("application/x-fileyard-paths");
                    if (!raw || !e.isDir) return;
                    ev.preventDefault();
                    ev.stopPropagation();
                    setDragOver(null);
                    setDragging(false);
                    const paths: string[] = JSON.parse(raw);
                    // Dropping a folder into itself would move it inside itself.
                    void moveInto(e.path, paths.filter((p) => p !== e.path));
                  }}
                >
                  <td className="col-check" onClick={(ev) => ev.stopPropagation()}>
                    <input
                      type="checkbox"
                      aria-label={`Select ${e.name}`}
                      checked={selected.has(e.path)}
                      onChange={() => toggleSelect(e.path, true)}
                    />
                  </td>
                  <td className="col-icon">
                    {!e.isDir && e.thumb ? (
                      <img className="thumb" src={api.thumbURL(spaceId, e.path)} alt="" loading="lazy" />
                    ) : e.isDir ? (
                      <span className="icon"><Icon name="folder" size={22} /></span>
                    ) : (
                      <FileBadge name={e.name} />
                    )}
                  </td>
                  <td>
                    <div
                      className="name-cell"
                      onClick={(ev) => { setFocusIdx(i); onRowClick(e, ev); }}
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
                      <button className="btn sm ghost row-action-direct" aria-label={`Share ${e.name}`} title="Share"
                        onClick={() => setSharing(e)}><Icon name="share" size={17} /></button>
                    )}
                    {/* Delete lived only in the selection toolbar, which needed
                        a ctrl-click to reveal -- so on a fresh listing there was
                        no visible way to delete anything at all. */}
                    {canWrite && (
                      <button className="btn sm ghost danger row-action-direct" title="Move to trash"
                        aria-label={`Move ${e.name} to trash`}
                        onClick={() => void deleteEntries([e.path])}>
                        <Icon name="trash" size={17} />
                      </button>
                    )}
                    {renderActions(e)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        {(cursor || total > PAGE_SIZES[0]) && !loading && (
          <div style={{
            display: "flex", alignItems: "center", justifyContent: "center",
            gap: 10, padding: 16, flexWrap: "wrap",
          }}>
            {cursor ? (
              <>
                <button className="btn" onClick={loadMore} disabled={loadingMore}>
                  {loadingMore ? <span className="spin" /> : `Load ${Math.min(pageSize, total - entries.length).toLocaleString()} more`}
                </button>
                <button className="btn ghost" onClick={loadAll} disabled={loadingMore}>
                  Show all {total.toLocaleString()}
                </button>
              </>
            ) : (
              <span className="hint">All {total.toLocaleString()} items loaded.</span>
            )}

            <span className="hint">
              Showing {entries.length.toLocaleString()} of {total.toLocaleString()}
            </span>

            <label className="hint" style={{ display: "flex", alignItems: "center", gap: 6 }}>
              Per page
              <select
                className="input"
                style={{ width: "auto", padding: "3px 6px" }}
                value={pageSize}
                onChange={(e) => changePageSize(Number(e.target.value))}
              >
                {PAGE_SIZES.map((n) => (
                  <option key={n} value={n}>{n}</option>
                ))}
              </select>
            </label>
          </div>
        )}

        {cursor && !loading && (
          // Sorting and select-all act on what is loaded, not on the folder.
          // Saying so is better than a user sorting by size, seeing the largest
          // of the first 100, and believing it is the largest of 40,000.
          <div className="hint" style={{ textAlign: "center", padding: "0 16px 16px" }}>
            Sorting and “select all” apply to the {entries.length.toLocaleString()} loaded
            items only &mdash; load the rest to cover the whole folder.
          </div>
        )}
      </div>

      {dragging && <div className="dropzone">Drop to upload into {path || space?.name || "this space"}</div>}

      {uploads.length > 0 && (
        <div className="uploads" aria-label="Transfers" aria-live="polite">
          <div className="uploads-head">
            <span style={{ flex: 1 }}>
              Transfers
            </span>
            <button className="btn sm ghost" onClick={() => setUploads((u) => u.filter((t) => t.state === "active" || t.state === "queued"))}>
              Clear finished
            </button>
          </div>
          {uploads.map((t) => (
            <div key={t.id} className={`upload-row ${t.state}`}>
              <div className="upload-name">
                <span title={t.name}>{t.name}</span>
                <span>{t.error || (t.state === "complete" ? "Complete" : `${Math.round((t.sent / Math.max(t.total, 1)) * 100)}%`)}</span>
              </div>
              <div className="upload-actions">
                {t.state === "active" && <button className="btn sm ghost" onClick={() => uploadControllers.current.get(t.id)?.abort()}>Cancel</button>}
                {(t.state === "failed" || t.state === "cancelled") && <button className="btn sm" onClick={() => void runUpload(t.file, t.targetPath, t.id)}>Retry</button>}
              </div>
              <div className="bar" role="progressbar" aria-label={`Upload ${t.name}`}
                aria-valuemin={0} aria-valuemax={t.total} aria-valuenow={t.sent}>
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
          onClose={() => { setViewing(null); if (opensInEditor(viewing)) load(); }}
          onNavigate={setViewing}
          canEdit={canWrite}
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

      {newNoteOpen && (
        <Modal title="New file" subtitle={`Created in /${path}${path ? "/" : ""}`}
          onClose={() => setNewNoteOpen(false)} onConfirm={createNote} confirmLabel="Create">
          <div className="field">
            <label htmlFor="notename">Name</label>
            <input id="notename" className="input" autoFocus value={newNoteName} placeholder={`Untitled.${newNoteKind}`}
              onChange={(e) => setNewNoteName(e.target.value)} />
          </div>
          <fieldset className="note-dest">
            <legend>Type</legend>
            <label>
              <input type="radio" name="kind" checked={newNoteKind === "md"} onChange={() => setNewNoteKind("md")} />
              <span>Markdown note <code>.md</code> — headings, links, checklists and images</span>
            </label>
            <label>
              <input type="radio" name="kind" checked={newNoteKind === "txt"} onChange={() => setNewNoteKind("txt")} />
              <span>Plain text <code>.txt</code></span>
            </label>
          </fieldset>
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

      {history && (
        <VersionHistory
          spaceId={spaceId}
          entry={history}
          canEdit={canWrite}
          onClose={() => setHistory(null)}
          onRestored={() => void load()}
        />
      )}

      {details && (
        <aside className="details-panel" role="dialog" aria-modal="false" aria-label={`Details for ${details.name}`}>
          <div className="details-head"><h2>{details.name}</h2><button ref={detailsClose} className="btn ghost" onClick={closeDetails} aria-label="Close details">×</button></div>
          <dl>
            <dt>Type</dt><dd>{details.isDir ? "Folder" : details.mimeType || details.ext || "File"}</dd>
            <dt>Location</dt><dd>{details.path}</dd>
            {!details.isDir && <><dt>Size</dt><dd>{formatBytes(details.size)}</dd></>}
            <dt>Modified</dt><dd>{formatDate(details.modTime)}</dd>
            <dt>ETag</dt><dd><code>{details.etag}</code></dd>
          </dl>
          <div className="details-actions">
            {canManage && <button className="btn" onClick={() => { setSharing(details); setDetails(null); }}>Sharing</button>}
            {!details.isDir && <button className="btn" onClick={() => { setHistory(details); setDetails(null); }}>Versions</button>}
          </div>
        </aside>
      )}
    </div>
  );
}
