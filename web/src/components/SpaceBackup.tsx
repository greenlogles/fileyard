import { useCallback, useEffect, useRef, useState } from "react";
import {
  api, formatBytes, formatDate, type SnapshotEntry, type Space, type SpaceBackupState, type SpaceSnapshot,
} from "../api";
import { Check, Field } from "./Backups";
import { Modal } from "./Modal";

// What a manager needs to know: would this space survive the server, and how
// to get files back. Where backups go is decided by administrators.
export function SpaceBackup({ space, onRestored }: { space: Space; onRestored: () => void }) {
  const [state, setState] = useState<SpaceBackupState | null>(null);
  const [err, setErr] = useState("");
  const [open, setOpen] = useState(false);
  // Only a restore seen running is reported when it ends; an old result would
  // read as news.
  const [watched, setWatched] = useState(false);
  const wasRunning = useRef(false);
  const restored = useRef(onRestored);
  restored.current = onRestored;

  const load = useCallback(async () => {
    try {
      const s = await api.spaceBackup(space.id);
      setState(s);
      setErr("");
      if (s.restore) setWatched(true);
      if (wasRunning.current && !s.restore) restored.current();
      wasRunning.current = s.restore !== null;
    } catch (e: any) { setErr(e.message || "Could not read the backup status"); }
  }, [space.id]);
  useEffect(() => { void load(); }, [load]);

  const running = !!state?.restore;
  useEffect(() => {
    if (!running) return;
    const t = setInterval(() => void load(), 1500);
    return () => clearInterval(t);
  }, [running, load]);

  if (!state && !err) return null;
  const last = state?.lastRestore;
  return (
    <div style={{ marginBottom: 16 }}>
      <h3 style={{ fontSize: 13.5, margin: "0 0 8px" }}>Backup</h3>
      {err && <div className="banner error" style={{ margin: "0 0 8px" }}>{err}</div>}
      {state?.backups.length === 0 && (
        <p className="hint" style={{ margin: "0 0 4px" }}>Not backed up by FileYard. An administrator can add this space to a backup.</p>
      )}
      {state?.backups.map((b) => (
        <p key={b.profile} className="hint" style={{ margin: "0 0 4px" }}>
          <strong>{b.profile}</strong>:{" "}
          {b.lastOkAt ? `last complete backup ${formatDate(b.lastOkAt)}` : "no complete backup yet"}
          {b.lastStatus !== "ok" && b.lastStatus !== "" && " \u2014 the latest attempt was not complete"}
          {b.paused && " \u2014 paused by an administrator"}
        </p>
      ))}
      {state?.restore ? (
        <div role="status">
          <progress max={1} value={state.restore.percent} style={{ width: "100%" }} aria-label="Restoring files" />
          Restoring files: {Math.round(state.restore.percent * 100)}%. You can close this window.{" "}
          <button className="btn sm" onClick={() => void api.spaceRestoreStop(space.id).then(load)}>Stop</button>
        </div>
      ) : (
        <>
          {watched && last && (
            <div className={`banner ${last.status === "ok" ? "ok" : "warn"}`} style={{ margin: "6px 0" }} role="status">
              {last.status === "ok"
                ? <>{last.files === 1 ? "1 file is" : `${last.files} files are`} in the folder &ldquo;{last.detail}&rdquo;.</>
                : last.status === "skipped" ? "The restore was stopped. Nothing was changed."
                : "The restore failed. Nothing was changed."}
            </div>
          )}
          {!space.readOnly && <button className="btn sm" onClick={() => setOpen(true)}>Restore files</button>}
        </>
      )}
      {open && <RestoreDialog space={space} onClose={() => setOpen(false)}
        onStarted={() => { setOpen(false); setWatched(true); wasRunning.current = true; void load(); }} />}
    </div>
  );
}

function RestoreDialog({ space, onClose, onStarted }: { space: Space; onClose: () => void; onStarted: () => void }) {
  const [snaps, setSnaps] = useState<SpaceSnapshot[] | null>(null);
  const [unreachable, setUnreachable] = useState<string[]>([]);
  const [at, setAt] = useState(0);
  const [path, setPath] = useState("");
  const [entries, setEntries] = useState<SnapshotEntry[] | null>(null);
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    api.spaceSnapshots(space.id).then((r) => { setSnaps(r.snapshots); setUnreachable(r.unreachable); },
      (e: any) => setError(e.message || "Could not list the snapshots"));
  }, [space.id]);

  const snap = snaps?.[at];
  useEffect(() => {
    if (!snap) return;
    let gone = false;
    setEntries(null);
    setError("");
    api.spaceSnapshotFiles(space.id, snap, path).then((r) => { if (!gone) setEntries(r.entries); },
      (e: any) => { if (!gone) { setEntries([]); setError(e.message || "Could not open that folder"); } });
    return () => { gone = true; };
  }, [space.id, snap, path]);

  // A chosen folder already contains what is inside it.
  const inside = (p: string) => [...chosen].some((c) => p.startsWith(c + "/"));
  function toggle(p: string, on: boolean) {
    const next = new Set([...chosen].filter((c) => !c.startsWith(p + "/")));
    if (on) next.add(p); else next.delete(p);
    setChosen(next);
  }
  async function start() {
    if (!snap || busy) return;
    setBusy(true); setError("");
    try { await api.spaceRestore(space.id, snap, [...chosen]); onStarted(); }
    catch (e: any) { setError(e.message || "Could not start the restore"); }
    finally { setBusy(false); }
  }

  const crumbs = path ? path.split("/") : [];
  return (
    <Modal title="Restore files" onClose={onClose}
      subtitle="They go into a new folder at the top of this space. Nothing that is there now is changed."
      confirmLabel={busy ? "Checking the size…" : chosen.size ? `Restore ${chosen.size} selected` : "Restore everything"}
      onConfirm={snap ? () => void start() : undefined}>
      {!snaps && !error && <p className="hint">Asking the backup…</p>}
      {unreachable.length > 0 && (
        <div className="banner warn" style={{ margin: "0 0 10px" }}>
          Did not answer: {unreachable.join(", ")}. Snapshots stored there are not listed.
        </div>
      )}
      {snaps?.length === 0 && unreachable.length === 0 && <p>There are no snapshots of this space yet.</p>}
      {snap && snaps && (
        <>
          <Field label="State from" id="rs-snap">
            <select id="rs-snap" className="input" value={at}
              onChange={(e) => { setAt(Number(e.target.value)); setPath(""); setChosen(new Set()); }}>
              {snaps.map((s, i) => (
                <option key={s.profileId + s.id} value={i}>
                  {formatDate(s.time)}, {s.files} files, {s.profile}{s.partial ? " (incomplete)" : ""}
                </option>
              ))}
            </select>
          </Field>
          <nav aria-label="Folder in the snapshot" style={{ display: "flex", gap: 4, flexWrap: "wrap", alignItems: "center", marginBottom: 6 }}>
            <button type="button" className="btn ghost sm" onClick={() => setPath("")}>{space.name}</button>
            {crumbs.map((c, i) => (
              <span key={i}>/ <button type="button" className="btn ghost sm"
                onClick={() => setPath(crumbs.slice(0, i + 1).join("/"))}>{c}</button></span>
            ))}
          </nav>
          <div style={{ maxHeight: 280, overflowY: "auto" }}>
            {!entries && <p className="hint">Loading…</p>}
            {entries?.length === 0 && !error && <p className="hint">This folder is empty.</p>}
            {entries?.map((e) => (
              <div key={e.path} style={{ display: "flex", justifyContent: "space-between", gap: 8, alignItems: "center" }}>
                <Check checked={chosen.has(e.path) || inside(e.path)} disabled={inside(e.path)} onChange={(v) => toggle(e.path, v)}>
                  <span style={{ overflowWrap: "anywhere" }}>{e.name}</span>{" "}
                  {!e.isDir && <span className="hint">{formatBytes(e.size)}, {formatDate(e.modTime)}</span>}
                </Check>
                {e.isDir && (
                  <button type="button" className="btn sm" onClick={() => setPath(e.path)} aria-label={`Open ${e.name}`}>Open</button>
                )}
              </div>
            ))}
          </div>
        </>
      )}
      {error && <div className="banner error" style={{ marginTop: 8 }}>{error}</div>}
    </Modal>
  );
}
