import { useState, type FormEvent } from "react";
import { api } from "../api";

export function ForgotPassword({ mailEnabled, onBack }: { mailEnabled: boolean; onBack: () => void }) {
  const [email, setEmail] = useState("");
  const [sent, setSent] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      await api.forgotPassword(email.trim());
      setSent(true);
    } catch (err: any) {
      setError(err.message || "Could not send the reset email");
    } finally {
      setBusy(false);
    }
  }

  if (!mailEnabled) {
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h1>Reset password</h1>
          <div className="banner warn" style={{ margin: "0 0 14px" }}>
            Resetting a password by email is not available: this server has no
            email configured. Ask an administrator to set a temporary password
            for you &mdash; you will choose your own when you sign in.
          </div>
          <button className="btn" onClick={onBack}>Back to sign in</button>
        </div>
      </div>
    );
  }

  if (sent) {
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h1>Check your email</h1>
          <p className="sub">
            If an account exists for {email.trim()}, a link to choose a new
            password is on its way. It works once and expires in an hour.
          </p>
          <button className="btn" onClick={onBack}>Back to sign in</button>
        </div>
      </div>
    );
  }

  return (
    <div className="auth-page">
      <form className="auth-card" onSubmit={submit}>
        <h1>Reset password</h1>
        <p className="sub">Enter your account email and we will send you a reset link.</p>
        {error && <div className="banner error" style={{ margin: "0 0 14px" }}>{error}</div>}
        <div className="field">
          <label htmlFor="fp-email">Email</label>
          <input id="fp-email" className="input" type="email" required autoFocus autoComplete="username"
            value={email} onChange={(e) => setEmail(e.target.value)} />
        </div>
        <button className="btn primary" type="submit" disabled={busy}
          style={{ width: "100%", justifyContent: "center" }}>
          {busy ? <span className="spin" /> : "Send reset link"}
        </button>
        <button type="button" className="btn ghost" onClick={onBack}
          style={{ width: "100%", justifyContent: "center", marginTop: 8 }}>
          Back to sign in
        </button>
      </form>
    </div>
  );
}
