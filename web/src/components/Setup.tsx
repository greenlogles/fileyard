import { useState, type FormEvent } from "react";
import { api, type User } from "../api";

// First-run screen. The server only accepts this while the user table is empty,
// so it cannot be used to mint an extra admin later.
export function Setup({ onReady }: { onReady: (u: User, csrf: string) => void }) {
  const [email, setEmail] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState("");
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
      const res = await api.setup(email, password, displayName);
      onReady(res.user, res.csrfToken);
    } catch (err: any) {
      setError(err.message || "Setup failed");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="auth-page">
      <form className="auth-card" onSubmit={submit}>
        <h1>Welcome to Dormer</h1>
        <p className="sub">Create the administrator account for this server.</p>

        {error && <div className="banner error" style={{ margin: "0 0 14px" }}>{error}</div>}

        <div className="field">
          <label htmlFor="email">Email</label>
          <input id="email" className="input" type="email" required autoFocus
            value={email} onChange={(e) => setEmail(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor="name">Display name</label>
          <input id="name" className="input" value={displayName}
            onChange={(e) => setDisplayName(e.target.value)} placeholder="Optional" />
        </div>
        <div className="field">
          <label htmlFor="pw">Password</label>
          <input id="pw" className="input" type="password" required minLength={8}
            value={password} onChange={(e) => setPassword(e.target.value)} />
          <span className="hint">At least 8 characters.</span>
        </div>
        <div className="field">
          <label htmlFor="pw2">Confirm password</label>
          <input id="pw2" className="input" type="password" required
            value={confirm} onChange={(e) => setConfirm(e.target.value)} />
        </div>

        <button className="btn primary" type="submit" disabled={busy} style={{ width: "100%", justifyContent: "center" }}>
          {busy ? <span className="spin" /> : "Create account"}
        </button>
      </form>
    </div>
  );
}
