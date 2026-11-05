import { useState, type FormEvent } from "react";
import { api } from "../api";

export function ResetPassword({ token, onDone }: { token: string; onDone: () => void }) {
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState("");
  const [done, setDone] = useState(false);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (password !== confirm) {
      setError("The two passwords do not match.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await api.resetPassword(token, password);
      setDone(true);
    } catch (err: any) {
      setError(err.message || "Could not reset your password");
    } finally {
      setBusy(false);
    }
  }

  if (done) {
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h1>Password changed</h1>
          <p className="sub">Every device was signed out. Sign in with your new password.</p>
          <button className="btn primary" onClick={onDone}>Go to sign in</button>
        </div>
      </div>
    );
  }

  return (
    <div className="auth-page">
      <form className="auth-card" onSubmit={submit}>
        <h1>Choose a new password</h1>
        {error && <div className="banner error" style={{ margin: "0 0 14px" }}>{error}</div>}
        <div className="field">
          <label htmlFor="rp-new">New password</label>
          <input id="rp-new" className="input" type="password" required minLength={8} autoFocus
            autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} />
          <span className="hint">At least 8 characters.</span>
        </div>
        <div className="field">
          <label htmlFor="rp-confirm">Repeat it</label>
          <input id="rp-confirm" className="input" type="password" required minLength={8}
            autoComplete="new-password" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
        </div>
        <button className="btn primary" type="submit" disabled={busy}
          style={{ width: "100%", justifyContent: "center" }}>
          {busy ? <span className="spin" /> : "Set password"}
        </button>
        <p className="hint" style={{ marginTop: 10 }}>
          A link that has expired or been used needs a new request from the sign-in page.
        </p>
      </form>
    </div>
  );
}
