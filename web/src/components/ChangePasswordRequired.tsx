import { useState, type FormEvent } from "react";
import { api } from "../api";

// Shown instead of the app while the account's password is one an administrator
// chose. The server refuses everything else for this session, so this screen
// is not the enforcement -- it is the only thing left that works.
export function ChangePasswordRequired({ email, onSignedOut }: { email: string; onSignedOut: () => void }) {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (next !== confirm) {
      setError("The two new passwords do not match.");
      return;
    }
    if (next === current) {
      setError("Choose a password different from the temporary one.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await api.changePassword(current, next);
      // The server ends every session, this one included.
      setDone(true);
      setTimeout(onSignedOut, 1500);
    } catch (err: any) {
      setError(err.message || "Could not change your password");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="auth-page">
      <form className="auth-card" onSubmit={submit}>
        <h1>Choose your password</h1>
        <p className="sub">
          {email} is using a temporary password. Choose your own to continue.
        </p>
        {error && <div className="banner error" style={{ margin: "0 0 14px" }}>{error}</div>}
        {done && <div className="banner info" style={{ margin: "0 0 14px" }}>
          Password changed. Sign in again with your new password.
        </div>}
        <div className="field">
          <label htmlFor="cp-cur">Temporary password</label>
          <input id="cp-cur" className="input" type="password" required autoFocus
            autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor="cp-new">New password</label>
          <input id="cp-new" className="input" type="password" required minLength={8}
            autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} />
          <span className="hint">At least 8 characters.</span>
        </div>
        <div className="field">
          <label htmlFor="cp-confirm">Repeat it</label>
          <input id="cp-confirm" className="input" type="password" required minLength={8}
            autoComplete="new-password" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
        </div>
        <button className="btn primary" type="submit" disabled={busy || done}
          style={{ width: "100%", justifyContent: "center" }}>
          {busy ? <span className="spin" /> : "Change password"}
        </button>
        <button type="button" className="btn ghost" onClick={onSignedOut}
          style={{ width: "100%", justifyContent: "center", marginTop: 8 }}>
          Sign out
        </button>
      </form>
    </div>
  );
}
