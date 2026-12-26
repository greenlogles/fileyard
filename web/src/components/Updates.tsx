import { useCallback, useEffect, useState } from "react";
import { api, formatDate, type UpdateStatus } from "../api";

type Setting = Awaited<ReturnType<typeof api.adminSettings>>["settings"][number];

const UPDATE_GUIDE = "https://github.com/greenlogles/fileyard/blob/main/docs/install.md#updating";

export function Updates({ setting, onSaved }: { setting?: Setting; onSaved: () => Promise<void> | void }) {
  const [status, setStatus] = useState<UpdateStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    try {
      setStatus(await api.adminUpdates());
    } catch (err: any) {
      setError(err.message || "Could not load the update status");
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  async function toggle(on: boolean) {
    setBusy(true);
    setError("");
    try {
      await api.adminUpdateSetting("update-check", String(on));
      await onSaved();
      // Turning it on starts a check; give it a moment to answer.
      if (on) await new Promise((r) => setTimeout(r, 1500));
      await load();
    } catch (err: any) {
      setError(err.message || "Could not save");
    } finally {
      setBusy(false);
    }
  }

  if (!status) return error ? <div className="banner error">{error}</div> : null;
  const { current, release, enabled, available, url, checkedAt, failed } = status;
  return (
    <>
      <h2>Updates</h2>
      {available && (
        <div className="banner info">
          FileYard {available} is out. This server runs {current}.{" "}
          <a href={url} target="_blank" rel="noreferrer">What is new</a>{" · "}
          <a href={UPDATE_GUIDE} target="_blank" rel="noreferrer">How to update</a>
        </div>
      )}
      <p className="hint" style={{ marginBottom: 10 }}>
        {release ? <>This server runs FileYard {current}. </>
          : <>This server runs a development build ({current}), which is not compared with releases. </>}
        {release && enabled && !available && (
          failed ? "The last check could not reach GitHub. It is tried again in a few hours."
            : checkedAt ? `It is the newest version, as of ${formatDate(checkedAt)}.`
            : "Not checked yet.")}
      </p>
      {setting && (
        <label style={{ display: "flex", gap: 8, alignItems: "baseline" }}>
          <input type="checkbox" checked={setting.value === "true"} disabled={!setting.editable || busy}
            onChange={(e) => void toggle(e.target.checked)} />
          <span>
            Tell administrators when a new version is out
            <span className="hint" style={{ display: "block" }}>
              Asks GitHub once a day. Nothing about this server is sent, but GitHub sees its IP
              address. Nothing is installed.
              {setting.pinnedBy && <> Set by <code>{setting.pinnedBy}</code>, change it there.</>}
            </span>
          </span>
        </label>
      )}
      {error && <div className="banner error" role="alert">{error}</div>}
    </>
  );
}
