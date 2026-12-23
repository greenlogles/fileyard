import { useCallback, useEffect, useState, type ReactNode } from "react";
import {
  api, formatBytes, formatDate,
  type BackupActivity, type BackupDestination, type BackupOverview, type BackupProfile,
  type AdminUser, type BackupRun, type BackupSettings, type BackupSnapshot, type BackupSpace, type BackupStatus, type RestoreActivity,
} from "../api";
import { usePoll } from "../poll";
import { Loading } from "./Loading";
import { Modal } from "./Modal";

const defaults: BackupSettings = {
  name: "", enabled: true, includeNew: true, includeServer: true, everyHours: 24, atMinute: 120,
  purge: true, keepDaily: 7, keepWeekly: 4, keepMonthly: 12, checkPercent: 2, limitKiB: 0, emailAlerts: true,
};

const statusText: Record<BackupStatus, string> = {
  "": "not run yet", running: "running", ok: "complete", partial: "incomplete",
  failed: "failed", skipped: "skipped",
};

type Dialog =
  | { kind: "create" }
  | { kind: "spaces" | "settings" | "credentials" | "snapshots" | "history" | "delete" | "confirm"; profile: BackupProfile };

export function Backups() {
  const [data, setData] = useState<BackupOverview | null>(null);
  const [activity, setActivity] = useState<BackupActivity | null>(null);
  const [restore, setRestore] = useState<RestoreActivity | null>(null);
  const [loadError, setLoadError] = useState("");
  // Kept apart, so a refresh does not wipe what an action just reported.
  const [error, setError] = useState("");
  const [dialog, setDialog] = useState<Dialog | null>(null);

  const load = useCallback(async () => {
    try {
      const d = await api.backupOverview();
      setData(d);
      setActivity(d.activity);
      setRestore(d.restore);
      setLoadError("");
    } catch (e: any) {
      setLoadError(e.message || "Could not load backups");
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  // The progress alone while something runs, and everything whenever it moves
  // to the next step or ends. Otherwise everything, now and then, so a backup
  // that starts on schedule and its results appear by themselves.
  const running = activity !== null || restore !== null;
  usePoll(async () => {
    if (!running) return load();
    let now;
    try { now = await api.backupActivity(); } catch (e: any) {
      return setLoadError(e.message || "the server does not answer");
    }
    const { activity: a, restore: r } = now;
    setLoadError("");
    setActivity(a);
    setRestore(r);
    if ((!a && !r) || a?.step !== activity?.step || a?.spaceName !== activity?.spaceName) await load();
  }, running ? 1500 : 10_000);

  async function act(fn: () => Promise<unknown>) {
    try {
      await fn();
      setError("");
      await load();
    } catch (e: any) {
      setError(e.message || "That did not work");
    }
  }

  function close() { setDialog(null); void load(); }

  if (!data) {
    return (
      <>
        <h2 id="backups">Backups</h2>
        {loadError ? <div className="banner error">{loadError}</div> : <Loading>Loading backups…</Loading>}
      </>
    );
  }
  const covered = new Set(data.profiles.filter((p) => p.confirmed && p.enabled).flatMap((p) => p.spaces.map((s) => s.spaceId)));
  const uncovered = data.spaces.filter((s) => !covered.has(s.id) && !s.excluded);

  return (
    <>
      <h2 id="backups">Backups</h2>
      <p className="hint" style={{ marginBottom: 10 }}>
        Encrypted copies of your spaces on another machine or in cloud storage, made with restic.
        Trash and earlier file versions are not included.
      </p>
      {error && <div className="banner error" style={{ marginBottom: 10 }}>{error}</div>}
      {loadError && <div className="banner warn" style={{ marginBottom: 10 }}>This may be out of date: {loadError}</div>}
      {data.unavailable && (
        <div className="banner warn" style={{ marginBottom: 10 }}>
          Backups cannot run: {data.unavailable}. The Docker image includes restic; otherwise install
          it on the server, or set FILEYARD_RESTIC to its path.
        </div>
      )}
      {data.profiles.length > 0 && uncovered.length > 0 && (
        <div className="banner info" style={{ marginBottom: 10 }}>
          Not in any backup: {uncovered.slice(0, 5).map((s) => s.name).join(", ")}
          {uncovered.length > 5 && ` and ${uncovered.length - 5} more`}.
        </div>
      )}

      {restore && (
        <div className="banner info" style={{ marginBottom: 10 }} role="status">
          Restoring files into {restore.spaceName}: {Math.round(restore.percent * 100)}%
        </div>
      )}

      {data.profiles.map((p) => (
        <ProfileCard key={p.id} p={p} spaces={data.spaces}
          activity={activity?.profileId === p.id ? activity : null} busy={activity !== null}
          unavailable={!!data.unavailable} act={act} open={setDialog} />
      ))}
      <button className="btn primary" disabled={!!data.unavailable} onClick={() => setDialog({ kind: "create" })}>
        Set up a backup
      </button>

      {dialog?.kind === "create" && <CreateDialog spaces={data.spaces} mailEnabled={data.mailEnabled} onClose={close} />}
      {dialog?.kind === "spaces" && <SpacesDialog profile={dialog.profile} spaces={data.spaces} onClose={close} />}
      {dialog?.kind === "settings" && <SettingsDialog profile={dialog.profile} spaces={data.spaces} mailEnabled={data.mailEnabled} onClose={close} />}
      {dialog?.kind === "credentials" && <CredentialsDialog profile={dialog.profile} onClose={close} />}
      {dialog?.kind === "snapshots" && <SnapshotsDialog profile={dialog.profile} spaces={data.spaces} onClose={close} />}
      {dialog?.kind === "history" && <HistoryDialog profile={dialog.profile} onClose={close} />}
      {dialog?.kind === "confirm" && (
        <Modal title="Confirm the backup key" onClose={close}>
          <KeyConfirm id={dialog.profile.id} onDone={close} />
        </Modal>
      )}
      {dialog?.kind === "delete" && (
        <Modal title={`Remove “${dialog.profile.name}”?`} danger confirmLabel="Remove backup" onClose={close}
          onConfirm={() => void act(() => api.backupDelete(dialog.profile.id)).then(() => setDialog(null))}>
          <p>
            Backups stop and FileYard forgets the destination and its key. Snapshots already stored
            there are <strong>not deleted</strong>, but without your saved recovery kit nobody can
            read them.
          </p>
        </Modal>
      )}
    </>
  );
}

export function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <div className="hint">{label}</div>
      <div style={{ fontWeight: 600 }}>{value}</div>
    </div>
  );
}

function StatusBadge({ s }: { s: BackupStatus }) {
  return <span className={`badge${s === "failed" || s === "partial" ? " warn" : ""}`}>{statusText[s] ?? s}</span>;
}

function where(d: BackupDestination): string {
  return d.kind !== "s3" ? d.endpoint : [d.endpoint, d.bucket, d.prefix].filter(Boolean).join("/");
}

function ProfileCard({ p, spaces, activity, busy, unavailable, act, open }: {
  p: BackupProfile; spaces: BackupSpace[]; activity: BackupActivity | null; busy: boolean; unavailable: boolean;
  act: (fn: () => Promise<unknown>) => Promise<void>; open: (d: Dialog) => void;
}) {
  const name = (id: string) => spaces.find((s) => s.id === id)?.name ?? "A space whose folder is missing";
  const trouble = p.spaces.filter((s) => s.hold || (s.lastStatus !== "ok" && s.lastStatus !== ""));
  return (
    <div className="card" style={{ marginBottom: 14 }}>
      <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
        <h3 style={{ margin: 0 }}>{p.name}</h3>
        {!p.confirmed ? <span className="badge warn">key not confirmed</span>
          : !p.enabled ? <span className="badge warn">paused</span>
          : <StatusBadge s={activity ? "running" : p.lastStatus} />}
      </div>
      <p className="hint" style={{ margin: "4px 0 10px", overflowWrap: "anywhere" }}>{where(p.destination)}</p>

      {!p.confirmed ? (
        <>
          <p>Nothing is backed up until you confirm that the backup key is saved.</p>
          <button className="btn primary" onClick={() => open({ kind: "confirm", profile: p })}>Confirm key</button>{" "}
          <button className="btn danger" onClick={() => open({ kind: "delete", profile: p })}>Remove</button>
          <p className="hint" style={{ marginTop: 8 }}>
            If you did not save the key, remove this backup and set it up again. Nothing has been stored yet.
          </p>
        </>
      ) : (
        <>
          <div style={{ display: "flex", gap: 24, flexWrap: "wrap", marginBottom: 10 }}>
            <Stat label="Stored remotely" value={formatBytes(p.remoteBytes)} />
            <Stat label="Snapshots" value={String(p.snapshots)} />
            <Stat label="Spaces" value={String(p.spaces.length)} />
            <Stat label="Last complete backup" value={p.lastOkAt ? formatDate(p.lastOkAt) : "never"} />
            <Stat label="Next backup" value={!p.enabled || !p.nextRunAt ? "paused"
              : new Date(p.nextRunAt) <= new Date() ? "within minutes" : formatDate(p.nextRunAt)} />
            <Stat label="Data last checked" value={p.lastCheckAt ? formatDate(p.lastCheckAt) : "never"} />
            <Stat label="Last purge" value={!p.purge ? "off" : p.lastPurgeAt ? formatDate(p.lastPurgeAt) : "never"} />
          </div>

          {activity && (
            <div style={{ marginBottom: 10 }}>
              <div role="status">{activity.step}{activity.spaceName ? `: ${activity.spaceName}` : ""}</div>
              {activity.step === "backing up" && (
                <progress max={1} value={activity.percent} style={{ width: "100%" }}
                  aria-label={`Backing up ${activity.spaceName ?? ""}`} />
              )}
              {activity.sentBytes > 0 && (
                <div className="hint">
                  {activity.step === "backing up" && activity.percent >= 1 && "All files are read, the rest is being sent. "}
                  {activity.speed > 0 ? `Uploading at ${formatBytes(activity.speed)}/s` : "Nothing to upload at the moment"}
                  {" \u00b7 "}{formatBytes(activity.sentBytes)} sent in this run
                </div>
              )}
            </div>
          )}
          {!activity && p.lastError && (
            <div className={`banner ${p.lastStatus === "failed" ? "error" : "warn"}`} style={{ marginBottom: 10, overflowWrap: "anywhere" }}>
              {p.lastError}
            </div>
          )}
          {p.spaces.length === 0 && !p.includeServer && (
            <div className="banner warn" style={{ marginBottom: 10 }}>No spaces are chosen, so nothing is backed up.</div>
          )}
          {trouble.length > 0 && (
            <ul style={{ margin: "0 0 10px", paddingLeft: 18 }}>
              {trouble.map((s) => (
                <li key={s.spaceId}>
                  <strong>{name(s.spaceId)}</strong>{" "}
                  {s.lastStatus !== "ok" && s.lastStatus !== "" && <>{statusText[s.lastStatus]}{s.lastError && `: ${s.lastError}`}. </>}
                  {s.hold && (
                    <>
                      Purging is paused because {s.hold}. If that was intended,{" "}
                      <button className="btn sm" onClick={() => void act(() => api.backupReleaseHold(p.id, s.spaceId))}>
                        resume purging
                      </button>
                    </>
                  )}
                </li>
              ))}
            </ul>
          )}

          <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
            {activity
              ? <button className="btn" onClick={() => void act(() => api.backupStop())}>Stop</button>
              : <button className="btn primary" disabled={busy || unavailable}
                  onClick={() => void act(() => api.backupRun(p.id))}>Back up now</button>}
            <button className="btn" disabled={busy || unavailable} onClick={() => void act(() => api.backupCheck(p.id))}>Check data</button>
            <button className="btn" onClick={() => open({ kind: "spaces", profile: p })}>Choose spaces</button>
            <button className="btn" onClick={() => open({ kind: "settings", profile: p })}>Settings</button>
            <button className="btn" onClick={() => open({ kind: "snapshots", profile: p })}>Snapshots</button>
            <button className="btn" onClick={() => open({ kind: "history", profile: p })}>History</button>
            <button className="btn" onClick={() => open({ kind: "credentials", profile: p })}>Sign-in details</button>
            <button className="btn danger" disabled={!!activity} onClick={() => open({ kind: "delete", profile: p })}>Remove</button>
          </div>
        </>
      )}
    </div>
  );
}

// ------------------------------------------------------------------- set up

function CreateDialog({ spaces, mailEnabled, onClose }: { spaces: BackupSpace[]; mailEnabled: boolean; onClose: () => void }) {
  const [step, setStep] = useState<1 | 2 | 3>(1);
  const [dest, setDest] = useState<BackupDestination>({ kind: "fileyard", endpoint: "" });
  const [existingKey, setExistingKey] = useState("");
  const [set, setSet] = useState<BackupSettings>(defaults);
  const [chosen, setChosen] = useState(() => new Set(spaces.filter((s) => !s.excluded && !s.unsupported).map((s) => s.id)));
  const [test, setTest] = useState<{ ok: boolean; message: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [made, setMade] = useState<{ id: string; key: string; kit: string } | null>(null);

  const change = (d: Partial<BackupDestination>) => { setDest({ ...dest, ...d }); setTest(null); };

  async function runTest() {
    setBusy(true); setTest(null);
    try { setTest(await api.backupTest(dest)); }
    catch (e: any) { setTest({ ok: false, message: e.message || "Could not reach the destination" }); }
    finally { setBusy(false); }
  }

  async function create() {
    if (busy) return;
    setBusy(true); setError("");
    let id = "";
    try {
      const res = await api.backupCreate(set, dest, existingKey);
      id = res.profile.id;
      await api.backupSetSpaces(id, [...chosen]);
      if (res.key && res.kit) { setMade({ id, key: res.key, kit: res.kit }); setStep(3); }
      else onClose();
    } catch (e: any) {
      // The key was never shown, so a half-made profile is of no use.
      if (id) await api.backupDelete(id).catch(() => undefined);
      setError(e.message || "Could not set up the backup");
    } finally { setBusy(false); }
  }

  if (step === 3 && made) {
    return (
      <Modal title="Save your backup key" subtitle="Step 3 of 3" onClose={onClose}>
        <div className="banner warn" style={{ margin: "0 0 12px" }}>
          This key is the only way to read the backup if this server is lost. It is shown once, and
          nobody can reset it. Keep it somewhere other than this server.
        </div>
        <p style={{ fontFamily: "ui-monospace, monospace", overflowWrap: "anywhere", userSelect: "all" }}>{made.key}</p>
        <div style={{ display: "flex", gap: 6, marginBottom: 14, flexWrap: "wrap" }}>
          <button className="btn primary" onClick={() => {
            const a = document.createElement("a");
            a.href = URL.createObjectURL(new Blob([made.kit], { type: "text/plain" }));
            a.download = `fileyard-backup-key-${set.name.replace(/[^A-Za-z0-9]+/g, "-").toLowerCase()}.txt`;
            a.click();
            URL.revokeObjectURL(a.href);
          }}>Download recovery kit</button>
          <button className="btn" onClick={() => void navigator.clipboard?.writeText(made.key)}>Copy key</button>
        </div>
        <KeyConfirm id={made.id} onDone={onClose} />
      </Modal>
    );
  }

  if (step === 2) {
    return (
      <Modal title="What and when" subtitle="Step 2 of 3" onClose={onClose}
        confirmLabel={busy ? "Setting up…" : existingKey ? "Connect" : "Create backup key"}
        onConfirm={() => void create()}>
        <SettingsForm value={set} mailEnabled={mailEnabled} onChange={setSet} />
        <h3>Spaces</h3>
        <SpacePicker spaces={spaces} chosen={chosen} onChange={setChosen} />
        {error && <div className="banner error" style={{ marginTop: 10 }}>{error}</div>}
        <button className="btn sm" style={{ marginTop: 10 }} onClick={() => setStep(1)}>Back</button>
      </Modal>
    );
  }

  const s3 = dest.kind === "s3";
  const paired = dest.kind === "fileyard";
  return (
    <Modal title="Where to back up" subtitle="Step 1 of 3" onClose={onClose} confirmLabel="Next"
      onConfirm={test?.ok ? () => setStep(2) : undefined}>
      <Field label="Destination" id="bk-kind">
        <select id="bk-kind" className="input" value={dest.kind}
          onChange={(e) => { setDest({ kind: e.target.value as BackupDestination["kind"], endpoint: "" }); setTest(null); }}>
          <option value="fileyard">Another FileYard</option>
          <option value="rest">Another machine running restic rest-server</option>
          <option value="s3">Backblaze B2 or other S3 storage</option>
        </select>
      </Field>
      {paired && (
        <Field label="Pairing code" id="bk-code"
          hint="The other server’s administrator creates it under Administration, Backups stored here. They cannot read what you store.">
          <textarea id="bk-code" className="input" rows={4} spellCheck={false} autoComplete="off"
            value={dest.code ?? ""} onChange={(e) => change({ code: e.target.value })} />
        </Field>
      )}
      {!paired && <Field label={s3 ? "Endpoint" : "Address"} id="bk-endpoint"
        hint={s3 ? "Leave empty for Amazon S3." : "A friend’s server works too, for example over Tailscale. They cannot read what you store."}>
        <input id="bk-endpoint" className="input" value={dest.endpoint}
          placeholder={s3 ? "s3.us-west-004.backblazeb2.com" : "http://buddy.tailnet.ts.net:8000/my-server"}
          onChange={(e) => change({ endpoint: e.target.value })} />
      </Field>}
      {s3 && (
        <>
          <Field label="Bucket" id="bk-bucket">
            <input id="bk-bucket" className="input" value={dest.bucket ?? ""} onChange={(e) => change({ bucket: e.target.value })} />
          </Field>
          <Field label="Folder in the bucket (optional)" id="bk-prefix">
            <input id="bk-prefix" className="input" value={dest.prefix ?? ""} onChange={(e) => change({ prefix: e.target.value })} />
          </Field>
          <Field label="Region (optional)" id="bk-region">
            <input id="bk-region" className="input" value={dest.region ?? ""} onChange={(e) => change({ region: e.target.value })} />
          </Field>
        </>
      )}
      {!paired && <Field label={s3 ? "Access key" : "User name (optional)"} id="bk-user">
        <input id="bk-user" className="input" autoComplete="off" value={dest.username ?? ""} onChange={(e) => change({ username: e.target.value })} />
      </Field>}
      {!paired && <Field label={s3 ? "Secret key" : "Password (optional)"} id="bk-secret">
        <input id="bk-secret" className="input" type="password" autoComplete="new-password" value={dest.secret ?? ""}
          onChange={(e) => change({ secret: e.target.value })} />
      </Field>}
      {s3 && (
        <Check checked={dest.pathStyle ?? false} onChange={(v) => change({ pathStyle: v })}>
          Path-style addressing (MinIO, Garage, Ceph)
        </Check>
      )}
      <details style={{ margin: "10px 0" }}>
        <summary>Continue a backup that already exists there</summary>
        <Field label="Its backup key" id="bk-existing">
          <input id="bk-existing" className="input" autoComplete="off" value={existingKey} onChange={(e) => setExistingKey(e.target.value)} />
        </Field>
      </details>
      <button className="btn" disabled={busy} onClick={() => void runTest()}>{busy ? "Testing…" : "Test connection"}</button>
      {!test && <p className="hint" style={{ marginTop: 6 }}>Test the connection to continue.</p>}
      {test && <div className={`banner ${test.ok ? "ok" : "error"}`} style={{ marginTop: 8, overflowWrap: "anywhere" }} role="status">{test.message}</div>}
    </Modal>
  );
}

function KeyConfirm({ id, onDone }: { id: string; onDone: () => void }) {
  const [check, setCheck] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function confirm() {
    setBusy(true); setError("");
    try { await api.backupConfirm(id, check); onDone(); }
    catch (e: any) { setError(e.message || "Could not confirm the key"); }
    finally { setBusy(false); }
  }
  return (
    <form onSubmit={(e) => { e.preventDefault(); void confirm(); }}>
      <Field label="Type the last 8 characters of the key from your saved copy" id="bk-check">
        <input id="bk-check" className="input" autoComplete="off" spellCheck={false} value={check} onChange={(e) => setCheck(e.target.value)} />
      </Field>
      {error && <div className="banner error" style={{ marginBottom: 8 }}>{error}</div>}
      <button className="btn primary" disabled={busy || !check.trim()}>{busy ? "Creating the backup…" : "I saved it, start backing up"}</button>
    </form>
  );
}

// ------------------------------------------------------------------ dialogs

function SpacesDialog({ profile, spaces, onClose }: { profile: BackupProfile; spaces: BackupSpace[]; onClose: () => void }) {
  const before = new Set(profile.spaces.map((s) => s.spaceId));
  const [chosen, setChosen] = useState(before);
  const [error, setError] = useState("");
  const added = [...chosen].filter((id) => !before.has(id)).length;
  const removed = [...before].filter((id) => !chosen.has(id)).length;
  return (
    <Modal title={`Spaces in “${profile.name}”`} onClose={onClose} confirmLabel="Save"
      onConfirm={() => void api.backupSetSpaces(profile.id, [...chosen]).then(onClose, (e: any) => setError(e.message || "Could not save"))}>
      <SpacePicker spaces={spaces} chosen={chosen} onChange={setChosen} covered={profile.spaces} />
      <p className="hint" role="status" style={{ marginTop: 8 }}>
        {added === 0 && removed === 0 ? "No changes." : `${added} added, ${removed} removed.`}
        {removed > 0 && " Snapshots of removed spaces stay at the destination."}
      </p>
      {error && <div className="banner error">{error}</div>}
    </Modal>
  );
}

function SpacePicker({ spaces, chosen, onChange, covered }: {
  spaces: BackupSpace[]; chosen: Set<string>; onChange: (s: Set<string>) => void;
  // The spaces of an existing backup, to show how each one is doing.
  covered?: BackupProfile["spaces"];
}) {
  const [excluded, setExcluded] = useState(() => new Set(spaces.filter((s) => s.excluded).map((s) => s.id)));
  const [error, setError] = useState("");
  const usable = spaces.filter((s) => !s.unsupported && !excluded.has(s.id));

  function toggle(id: string, on: boolean) {
    const next = new Set(chosen);
    if (on) next.add(id); else next.delete(id);
    onChange(next);
  }
  // Applies at once and to every backup, unlike the check boxes.
  async function exclude(id: string, on: boolean) {
    try {
      await api.backupExclude(id, on);
      const next = new Set(excluded);
      if (on) { next.add(id); toggle(id, false); } else next.delete(id);
      setExcluded(next);
      setError("");
    } catch (e: any) { setError(e.message || "Could not change that"); }
  }

  function status(id: string): string {
    const c = covered?.find((x) => x.spaceId === id);
    if (!c) return "";
    const last = c.lastOkAt ? `backed up ${formatDate(c.lastOkAt)}` : "not backed up yet";
    return c.lastStatus === "" || c.lastStatus === "ok" ? last : `${statusText[c.lastStatus]}, ${last}`;
  }

  return (
    <>
      <div style={{ display: "flex", gap: 6, marginBottom: 8, alignItems: "center", flexWrap: "wrap" }}>
        <button type="button" className="btn sm" onClick={() => onChange(new Set([...chosen, ...usable.map((s) => s.id)]))}>All</button>
        <button type="button" className="btn sm" onClick={() => onChange(new Set())}>None</button>
        <span className="hint">{chosen.size} of {spaces.length} chosen</span>
      </div>
      <div style={{ maxHeight: 260, overflowY: "auto" }}>
        {spaces.map((s) => (
          <div key={s.id} style={{ display: "flex", justifyContent: "space-between", gap: 8, alignItems: "center", padding: "3px 0" }}>
            <Check checked={chosen.has(s.id)} disabled={!!s.unsupported || excluded.has(s.id)} onChange={(v) => toggle(s.id, v)}>
              {s.name} <span className="hint">
                {s.unsupported ? "on object storage, not supported yet" : excluded.has(s.id) ? "excluded from all backups" : s.slug}
                {status(s.id) && <><br />{status(s.id)}</>}
              </span>
            </Check>
            {covered && !s.unsupported && !chosen.has(s.id) && (
              <button type="button" className="btn sm" onClick={() => void exclude(s.id, !excluded.has(s.id))}
                aria-label={`${excluded.has(s.id) ? "Allow backups of" : "Exclude from all backups:"} ${s.name}`}>
                {excluded.has(s.id) ? "Allow" : "Exclude"}
              </button>
            )}
          </div>
        ))}
      </div>
      {covered && (
        <p className="hint" style={{ marginTop: 8 }}>
          Exclude keeps a space out of every backup, also when new spaces are added automatically. It applies at once.
        </p>
      )}
      {error && <div className="banner error">{error}</div>}
    </>
  );
}

function SettingsForm({ value: v, mailEnabled, onChange }: { value: BackupSettings; mailEnabled: boolean; onChange: (s: BackupSettings) => void }) {
  const set = (d: Partial<BackupSettings>) => onChange({ ...v, ...d });
  const num = (s: string) => Math.max(0, Math.floor(Number(s) || 0));
  const time = `${String(Math.floor(v.atMinute / 60)).padStart(2, "0")}:${String(v.atMinute % 60).padStart(2, "0")}`;
  return (
    <>
      <Field label="Name" id="bk-name">
        <input id="bk-name" className="input" value={v.name} placeholder="Offsite" onChange={(e) => set({ name: e.target.value })} />
      </Field>
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
        <Field label="How often" id="bk-every">
          <select id="bk-every" className="input" value={v.everyHours} onChange={(e) => set({ everyHours: Number(e.target.value) })}>
            <option value={6}>Every 6 hours</option>
            <option value={12}>Every 12 hours</option>
            <option value={24}>Daily</option>
            <option value={168}>Weekly, on Sunday</option>
          </select>
        </Field>
        <Field label="At (server time)" id="bk-at">
          <input id="bk-at" className="input" type="time" value={time} onChange={(e) => {
            const [h, m] = e.target.value.split(":").map(Number);
            if (!Number.isNaN(h) && !Number.isNaN(m)) set({ atMinute: h * 60 + m });
          }} />
        </Field>
        <Field label="Upload limit, KiB/s (0 = none)" id="bk-limit">
          <input id="bk-limit" className="input" type="number" min={0} value={v.limitKiB} onChange={(e) => set({ limitKiB: num(e.target.value) })} />
        </Field>
      </div>
      <Check checked={v.purge} onChange={(on) => set({ purge: on })}>Delete old snapshots</Check>
      {v.purge ? (
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap", marginTop: 6 }}>
          {([["Days", "keepDaily"], ["Weeks", "keepWeekly"], ["Months", "keepMonthly"]] as const).map(([label, k]) => (
            <Field key={k} label={`${label} to keep`} id={`bk-${k}`}>
              <input id={`bk-${k}`} className="input" type="number" min={0} style={{ width: 90 }} value={v[k]}
                onChange={(e) => set({ [k]: num(e.target.value) })} />
            </Field>
          ))}
        </div>
      ) : (
        <p className="hint">Every snapshot is kept. Choose this when the destination is append-only.</p>
      )}
      <Field label="Stored data to read back in each weekly check, %" id="bk-check-pc"
        hint="Reading back downloads that much data, which cloud storage may charge for.">
        <input id="bk-check-pc" className="input" type="number" min={0} max={100} style={{ width: 90 }} value={v.checkPercent}
          onChange={(e) => set({ checkPercent: num(e.target.value) })} />
      </Field>
      <Check checked={v.includeNew} onChange={(on) => set({ includeNew: on })}>Add new spaces automatically</Check>
      <Check checked={v.includeServer} onChange={(on) => set({ includeServer: on })}>
        Include accounts, sharing and settings <span className="hint">(needed to rebuild this server)</span>
      </Check>
      <Check checked={v.emailAlerts} onChange={(on) => set({ emailAlerts: on })}>
        Email administrators when a scheduled backup fails
      </Check>
      <p className="hint">
        {mailEnabled ? "They are always notified in FileYard."
          : "Email is not set up on this server, so for now they are only notified in FileYard."}
        {" "}While it keeps failing, they are told again once a week.
      </p>
    </>
  );
}

function SettingsDialog({ profile, spaces, mailEnabled, onClose }: { profile: BackupProfile; spaces: BackupSpace[]; mailEnabled: boolean; onClose: () => void }) {
  const [v, setV] = useState<BackupSettings>(() => Object.fromEntries(
    Object.keys(defaults).map((k) => [k, profile[k as keyof BackupSettings]])) as unknown as BackupSettings);
  const [error, setError] = useState("");
  const [preview, setPreview] = useState<Awaited<ReturnType<typeof api.backupPurgePreview>>["spaces"] | null>(null);
  const [busy, setBusy] = useState(false);
  return (
    <Modal title={`Settings for “${profile.name}”`} onClose={onClose} confirmLabel="Save"
      onConfirm={() => void api.backupUpdate(profile.id, v).then(onClose, (e: any) => setError(e.message || "Could not save"))}>
      <Check checked={v.enabled} onChange={(on) => setV({ ...v, enabled: on })}>Run on schedule</Check>
      <SettingsForm value={v} mailEnabled={mailEnabled} onChange={(n) => { setV(n); setPreview(null); }} />
      {v.purge && (
        <div style={{ marginTop: 8 }}>
          <button type="button" className="btn sm" disabled={busy} onClick={async () => {
            setBusy(true); setError("");
            try { setPreview((await api.backupPurgePreview(profile.id, v)).spaces); }
            catch (e: any) { setError(e.message || "Could not preview"); }
            finally { setBusy(false); }
          }}>{busy ? "Asking the destination…" : "Preview what would be deleted"}</button>
          {preview && (
            <ul style={{ paddingLeft: 18 }}>
              {preview.map((x) => (
                <li key={x.spaceId}>
                  {spaces.find((s) => s.id === x.spaceId)?.name ?? "A missing space"}: {x.remove} deleted, {x.keep} kept
                  {x.paused && ` (paused for now: ${x.paused})`}
                </li>
              ))}
              {preview.length === 0 && <li>No spaces in this backup.</li>}
            </ul>
          )}
        </div>
      )}
      {error && <div className="banner error" style={{ marginTop: 8 }}>{error}</div>}
    </Modal>
  );
}

function CredentialsDialog({ profile, onClose }: { profile: BackupProfile; onClose: () => void }) {
  const [user, setUser] = useState(profile.destination.username ?? "");
  const [secret, setSecret] = useState("");
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const s3 = profile.destination.kind === "s3";
  const paired = profile.destination.kind === "fileyard";
  return (
    <Modal title="Sign-in details" subtitle="Tested before they are saved. The backup key does not change." onClose={onClose}
      confirmLabel="Test and save"
      onConfirm={() => void api.backupCredentials(profile.id, { username: user, secret, code }).then(onClose, (e: any) => setError(e.message || "Could not save"))}>
      {paired ? (
        <Field label="New pairing code" id="bk-cc" hint="For the same slot on the other FileYard.">
          <textarea id="bk-cc" className="input" rows={4} spellCheck={false} value={code} onChange={(e) => setCode(e.target.value)} />
        </Field>
      ) : <>
      <Field label={s3 ? "Access key" : "User name"} id="bk-cu">
        <input id="bk-cu" className="input" autoComplete="off" value={user} onChange={(e) => setUser(e.target.value)} />
      </Field>
      <Field label={s3 ? "Secret key" : "Password"} id="bk-cs">
        <input id="bk-cs" className="input" type="password" autoComplete="new-password" value={secret} onChange={(e) => setSecret(e.target.value)} />
      </Field>
      </>}
      {error && <div className="banner error">{error}</div>}
    </Modal>
  );
}

function SnapshotsDialog({ profile, spaces, onClose }: { profile: BackupProfile; spaces: BackupSpace[]; onClose: () => void }) {
  const [items, setItems] = useState<BackupSnapshot[] | null>(null);
  const [chosen, setChosen] = useState<BackupSnapshot | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    api.backupSnapshots(profile.id).then((r) => setItems(r.snapshots), (e: any) => setError(e.message || "Could not read the destination"));
  }, [profile.id]);
  if (chosen) return <AsSpaceDialog profile={profile} snapshot={chosen} onClose={onClose} />;
  return (
    <Modal title={`Snapshots in “${profile.name}”`} onClose={onClose} wide
      subtitle="To get files back into an existing space, its managers use Restore files in the space’s settings.">
      {error && <div className="banner error">{error}</div>}
      {!items && !error && <p className="hint">Asking the destination…</p>}
      {items?.length === 0 && <p>No snapshots yet.</p>}
      {items && items.length > 0 && (
        <Scroll>
          <table className="table stack">
            <thead><tr><th>When</th><th>What</th><th>Files</th><th>Size</th><th>ID</th><th></th></tr></thead>
            <tbody>
              {items.map((s) => (
                <tr key={s.id}>
                  <td>{formatDate(s.time)}</td>
                  <td>{s.server ? "Server settings" : spaces.find((x) => x.id === s.spaceId)?.name ?? `${s.slug ?? "unknown"} (deleted)`}
                    {s.partial && <span className="badge warn" style={{ marginLeft: 6 }}>incomplete</span>}</td>
                  <td>{s.files}<span className="stack-label"> files</span></td><td>{formatBytes(s.bytes)}</td><td><code>{s.id.slice(0, 8)}</code></td>
                  <td>{!s.server && <button className="btn sm" onClick={() => setChosen(s)}
                    aria-label={`Restore ${s.slug ?? "this snapshot"} from ${formatDate(s.time)} as a new space`}>As a new space</button>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Scroll>
      )}
    </Modal>
  );
}

// For a deleted space. The owner chosen here is who can read the files.
function AsSpaceDialog({ profile, snapshot, onClose }: { profile: BackupProfile; snapshot: BackupSnapshot; onClose: () => void }) {
  const [users, setUsers] = useState<AdminUser[]>([]);
  const [name, setName] = useState(`${snapshot.slug ?? "Space"} restored`);
  const [owner, setOwner] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    api.adminUsers().then((r) => setUsers((r.users ?? []).filter((u) => !u.disabled)), (e: any) => setError(e.message || "Could not load users"));
  }, []);
  async function start() {
    if (busy || !owner) return;
    setBusy(true); setError("");
    try { await api.backupRestoreAsSpace(profile.id, snapshot.id, name, owner); onClose(); }
    catch (e: any) { setError(e.message || "Could not start the restore"); }
    finally { setBusy(false); }
  }
  return (
    <Modal title="Restore as a new space" onClose={onClose} confirmLabel={busy ? "Checking the size…" : "Restore"}
      subtitle={`${snapshot.files} files, ${formatBytes(snapshot.bytes)}, from ${formatDate(snapshot.time)}`}
      onConfirm={owner ? () => void start() : undefined}>
      <Field label="Name of the new space" id="bk-as-name">
        <input id="bk-as-name" className="input" value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Owner" id="bk-as-owner" hint="The owner can read every file in it. The files count towards their storage.">
        <select id="bk-as-owner" className="input" value={owner} onChange={(e) => setOwner(e.target.value)}>
          <option value="">Choose who owns it</option>
          {users.map((u) => <option key={u.id} value={u.id}>{u.email}</option>)}
        </select>
      </Field>
      {error && <div className="banner error">{error}</div>}
    </Modal>
  );
}

function HistoryDialog({ profile, onClose }: { profile: BackupProfile; onClose: () => void }) {
  const [items, setItems] = useState<BackupRun[] | null>(null);
  const [error, setError] = useState("");
  const load = useCallback(() => api.backupRuns(profile.id).then(
    (r) => { setItems(r.runs); setError(""); },
    (e: any) => setError(e.message || "Could not load the history")), [profile.id]);
  useEffect(() => { void load(); }, [load]);
  usePoll(load, 5000);
  const what = (r: BackupRun) => r.kind === "backup" ? r.spaceName : r.kind === "purge" ? "Purge" : r.kind === "restore" ? `Restore into ${r.spaceName}` : "Data check";
  return (
    <Modal title={`History of “${profile.name}”`} onClose={onClose} wide>
      {error && <div className="banner error">{error}</div>}
      {items?.length === 0 && <p>Nothing has run yet.</p>}
      {items && items.length > 0 && (
        <Scroll>
          <table className="table">
            <thead><tr><th>When</th><th>What</th><th>Result</th></tr></thead>
            <tbody>
              {items.map((r) => (
                <tr key={r.id}>
                  <td>{formatDate(r.startedAt)}</td>
                  <td>{what(r)}</td>
                  <td style={{ overflowWrap: "anywhere" }}>
                    <StatusBadge s={r.status} />{" "}
                    {r.error || (r.status !== "ok" ? "" : r.kind === "backup"
                      ? r.files === 0 ? "nothing in it to back up" : `${r.files} files, ${r.changed} new or changed, ${formatBytes(r.addedBytes)} uploaded`
                      : r.kind === "purge" ? `${r.changed} snapshots deleted`
                      : r.kind === "restore" ? `${r.files} files` : "no errors found")}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Scroll>
      )}
    </Modal>
  );
}

// ------------------------------------------------------------------- pieces

function Scroll({ children }: { children: ReactNode }) {
  return <div style={{ maxHeight: 360, overflow: "auto" }}>{children}</div>;
}

export function Field({ label, id, hint, children }: { label: string; id: string; hint?: string; children: ReactNode }) {
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {children}
      {hint && <span className="hint">{hint}</span>}
    </div>
  );
}

export function Check({ checked, disabled, onChange, children }: {
  checked: boolean; disabled?: boolean; onChange: (v: boolean) => void; children: ReactNode;
}) {
  return (
    <label style={{ display: "flex", gap: 6, alignItems: "center", margin: "4px 0" }}>
      <input type="checkbox" checked={checked} disabled={disabled} onChange={(e) => onChange(e.target.checked)} />
      <span>{children}</span>
    </label>
  );
}
