import { useCallback, useEffect, useState } from "react";
import { api, formatBytes, formatDate, type BackupPairing, type BackupSlot } from "../api";
import { usePoll } from "../poll";
import { Check, Field, Stat } from "./Backups";
import { Loading } from "./Loading";
import { Modal } from "./Modal";

type Dialog =
  | { kind: "create" }
  | { kind: "edit" | "code" | "undelete" | "delete"; slot: BackupSlot }
  | { kind: "pairing"; pairing: BackupPairing };

// The same units formatBytes shows, so a limit reads back as it was typed.
const GB = 2 ** 30;

// The other half of a buddy backup: room here for someone else's.
export function ReceivedBackups() {
  const [slots, setSlots] = useState<BackupSlot[] | null>(null);
  const [address, setAddress] = useState("");
  const [loadError, setLoadError] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [dialog, setDialog] = useState<Dialog | null>(null);

  const load = useCallback(async () => {
    try {
      const r = await api.backupSlots();
      setSlots(r.slots);
      setAddress(r.address);
      setLoadError("");
    } catch (e: any) { setLoadError(e.message || "Could not load received backups"); }
  }, []);
  useEffect(() => { void load(); }, [load]);
  usePoll(load, slots?.some((s) => s.receiving) ? 1500 : 10_000);

  async function act(fn: () => Promise<string>) {
    try { const msg = await fn(); await load(); setError(""); setNotice(msg); }
    catch (e: any) { setNotice(""); setError(e.message || "That did not work"); }
    setDialog(null);
  }

  return (
    <>
      <h2 id="received-backups">Backups stored here</h2>
      <p className="hint" style={{ marginBottom: 10 }}>
        Give a friend room for their backup, and ask for room on their server in return. What they
        store is encrypted: you see its size, never its contents.
      </p>
      {error && <div className="banner error" style={{ marginBottom: 10 }}>{error}</div>}
      {loadError && <div className="banner warn" style={{ marginBottom: 10 }}>{slots ? "This may be out of date: " : ""}{loadError}</div>}
      {notice && <div className="banner info" style={{ marginBottom: 10 }}>{notice}</div>}

      {!slots && !loadError && <Loading>Loading backups stored here…</Loading>}
      {slots?.map((s) => {
        const used = s.storedBytes + s.heldBytes;
        const share = used / s.limitBytes;
        return (
          <div key={s.id} className="card" style={{ marginBottom: 14 }}>
            <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
              <h3 style={{ margin: 0 }}>{s.name}</h3>
              {s.receiving && <span className="badge">receiving</span>}
              {s.silent && <span className="badge warn">quiet</span>}
              {!s.enabled && <span className="badge warn">paused</span>}
              {share >= 0.9 && <span className="badge warn">{share >= 1 ? "full" : "nearly full"}</span>}
            </div>
            <div style={{ display: "flex", gap: 24, flexWrap: "wrap", margin: "10px 0" }}>
              <Stat label="Used" value={`${formatBytes(used)} of ${formatBytes(s.limitBytes)}`} />
              {s.heldBytes > 0 && <Stat label={`Deleted, kept for ${s.holdDays} days`} value={formatBytes(s.heldBytes)} />}
              <Stat label="Snapshots" value={String(s.snapshots)} />
              <Stat label="Latest snapshot" value={s.lastSnapshotAt ? formatDate(s.lastSnapshotAt) : "none yet"} />
              <Stat label="Last data received" value={s.receiving ? "now" : s.lastReceivedAt ? formatDate(s.lastReceivedAt) : "nothing yet"} />
            </div>
            {s.receiving && (
              <p className="hint" style={{ margin: "0 0 10px" }}>
                Receiving {s.receiving.speed > 0 && `at ${formatBytes(s.receiving.speed)}/s `}
                {"\u00b7 "}{formatBytes(s.receiving.bytes)} since {formatDate(s.receiving.startedAt)}. How much is left, only their server knows.
              </p>
            )}
            {s.silent && (
              <div className="banner warn" style={{ margin: "0 0 10px" }}>
                {s.lastReceivedAt ? `Nothing has arrived since ${formatDate(s.lastReceivedAt)}.` : "Nothing has arrived yet."}{" "}
                Their server may be off or unable to reach this one. Let them know.
              </div>
            )}
            <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
              <button className="btn" onClick={() => setDialog({ kind: "edit", slot: s })}>Settings</button>
              <button className="btn" onClick={() => setDialog({ kind: "code", slot: s })}>New pairing code</button>
              {s.heldBytes > 0 && (
                <button className="btn" onClick={() => setDialog({ kind: "undelete", slot: s })}>Bring back deleted data</button>
              )}
              <button className="btn danger" onClick={() => setDialog({ kind: "delete", slot: s })}>Delete</button>
            </div>
          </div>
        );
      })}
      <button className="btn" onClick={() => setDialog({ kind: "create" })}>Make room for a friend</button>

      {(dialog?.kind === "create" || dialog?.kind === "edit") && (
        <SlotDialog slot={dialog.kind === "edit" ? dialog.slot : null} address={address}
          onClose={() => setDialog(null)}
          onSaved={(pairing) => { void load(); setDialog(pairing ? { kind: "pairing", pairing } : null); }} />
      )}
      {dialog?.kind === "code" && (
        <CodeDialog slot={dialog.slot} address={address} onClose={() => setDialog(null)}
          onMade={(pairing) => setDialog({ kind: "pairing", pairing })} />
      )}
      {dialog?.kind === "pairing" && <PairingDialog p={dialog.pairing} onClose={() => setDialog(null)} />}
      {dialog?.kind === "undelete" && (
        <Modal title={`Bring back what “${dialog.slot.name}” deleted?`} onClose={() => setDialog(null)}
          confirmLabel="Bring back"
          onConfirm={() => void act(async () => {
            const { restored } = await api.backupSlotUndelete(dialog.slot.id);
            return `${restored} deleted files are back in the backup.`;
          })}>
          <p>
            Use this if their server was taken over or purged its backup by mistake. Everything
            deleted in the last {dialog.slot.holdDays} days returns, ordinary clean-up included.
          </p>
          <p>
            Pause the slot or make a new pairing code first if someone else may have the old one.
            Otherwise the same deletion can simply happen again.
          </p>
        </Modal>
      )}
      {dialog?.kind === "delete" && (
        <Modal title={`Delete the backup of “${dialog.slot.name}”?`} danger confirmLabel="Delete permanently"
          onClose={() => setDialog(null)}
          onConfirm={() => void act(async () => { await api.backupSlotDelete(dialog.slot.id); return "The backup was deleted."; })}>
          <p>
            This erases {formatBytes(dialog.slot.storedBytes + dialog.slot.heldBytes)} and{" "}
            {dialog.slot.snapshots} snapshots for good. It may be their only backup, so tell them
            first. To stop new uploads and keep the data, pause it in Settings instead.
          </p>
        </Modal>
      )}
    </>
  );
}

function AddressField({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  return (
    <Field label="Address they reach this server at" id="slot-address"
      hint="It goes into the pairing code. With Tailscale, use this server’s tailnet name. Over plain http, use only a VPN: the password would be readable on the way.">
      <input id="slot-address" className="input" value={value} onChange={(e) => onChange(e.target.value)} />
    </Field>
  );
}

function SlotDialog({ slot, address, onClose, onSaved }: {
  slot: BackupSlot | null; address: string; onClose: () => void; onSaved: (p?: BackupPairing) => void;
}) {
  const [name, setName] = useState(slot?.name ?? "");
  const [gb, setGb] = useState(String(slot ? slot.limitBytes / GB : 500));
  const [hold, setHold] = useState(String(slot?.holdDays ?? 30));
  const [warn, setWarn] = useState(String(slot?.warnDays ?? 7));
  const [enabled, setEnabled] = useState(slot?.enabled ?? true);
  const [addr, setAddr] = useState(address);
  const [error, setError] = useState("");
  async function save() {
    const base = { name, limitBytes: Math.round((Number(gb) || 0) * GB), holdDays: Math.floor(Number(hold) || 0), warnDays: Math.floor(Number(warn) || 0) };
    try {
      if (slot) { await api.backupSlotUpdate(slot.id, { ...base, enabled }); onSaved(); }
      else onSaved((await api.backupSlotCreate({ ...base, address: addr })).pairing);
    } catch (e: any) { setError(e.message || "Could not save"); }
  }
  return (
    <Modal title={slot ? `Settings for “${slot.name}”` : "Make room for a friend’s backup"} onClose={onClose}
      confirmLabel={slot ? "Save" : "Create pairing code"} onConfirm={() => void save()}>
      <Field label="Whose backup is it?" id="slot-name">
        <input id="slot-name" className="input" value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Most space it may use, GB" id="slot-limit">
        <input id="slot-limit" className="input" type="number" min={1} value={gb} onChange={(e) => setGb(e.target.value)} />
      </Field>
      <Field label="Days to keep what they delete" id="slot-hold"
        hint="Time to notice if someone breaks into their server and deletes the backup. Kept data counts towards the space above.">
        <input id="slot-hold" className="input" type="number" min={0} max={365} value={hold} onChange={(e) => setHold(e.target.value)} />
      </Field>
      <Field label="Warn after this many days without data" id="slot-warn"
        hint="Administrators here are notified, because a server that has died cannot tell its owner. 0 turns this off.">
        <input id="slot-warn" className="input" type="number" min={0} max={365} value={warn} onChange={(e) => setWarn(e.target.value)} />
      </Field>
      {slot ? <Check checked={enabled} onChange={setEnabled}>Accept backups</Check>
        : <AddressField value={addr} onChange={setAddr} />}
      {error && <div className="banner error" style={{ marginTop: 8 }}>{error}</div>}
    </Modal>
  );
}

function CodeDialog({ slot, address, onClose, onMade }: {
  slot: BackupSlot; address: string; onClose: () => void; onMade: (p: BackupPairing) => void;
}) {
  const [addr, setAddr] = useState(address);
  const [error, setError] = useState("");
  return (
    <Modal title={`New pairing code for “${slot.name}”`} onClose={onClose} confirmLabel="Replace the code"
      onConfirm={() => void api.backupSlotCode(slot.id, addr).then((r) => onMade(r.pairing), (e: any) => setError(e.message || "Could not make a code"))}>
      <p>The old code stops working at once. Their backups fail until they enter the new one. Nothing stored is lost.</p>
      <AddressField value={addr} onChange={setAddr} />
      {error && <div className="banner error">{error}</div>}
    </Modal>
  );
}

function PairingDialog({ p, onClose }: { p: BackupPairing; onClose: () => void }) {
  const [copied, setCopied] = useState(false);
  return (
    <Modal title="Send this pairing code" onClose={onClose}>
      <div className="banner warn" style={{ margin: "0 0 12px" }}>
        It is shown once. Send it privately: whoever has it can write to and delete from this backup,
        but not read it.
      </div>
      <Field label="Pairing code" id="slot-code">
        <textarea id="slot-code" className="input" readOnly rows={5} value={p.code} onFocus={(e) => e.target.select()} />
      </Field>
      <button className="btn primary" onClick={() => void navigator.clipboard?.writeText(p.code).then(() => setCopied(true))}>
        {copied ? "Copied" : "Copy code"}
      </button>
      <p style={{ marginTop: 12 }}>
        They enter it under Administration, Backups, Set up a backup, Another FileYard.
      </p>
      <details>
        <summary>They use restic without FileYard</summary>
        <pre style={{ overflow: "auto", fontSize: 12.5 }}>
          {`export RESTIC_REPOSITORY='${p.repository}'\nexport RESTIC_REST_USERNAME='${p.username}'\nexport RESTIC_REST_PASSWORD='${p.password}'\nrestic init`}
        </pre>
      </details>
    </Modal>
  );
}
