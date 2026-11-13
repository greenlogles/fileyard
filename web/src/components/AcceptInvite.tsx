import { useEffect, useState, type FormEvent } from "react";
import { api, type User } from "../api";

export function AcceptInvite({ token, onAccepted }: { token: string; onAccepted: (u: User, csrf: string) => void }) {
  const [invite, setInvite] = useState<{ email: string; isAdmin: boolean } | null>(null);
  const [invalid, setInvalid] = useState(false);
  const [email, setEmail] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [pending, setPending] = useState<{ email: string; emailed: boolean } | null>(null);

  useEffect(() => {
    api.lookupInvite(token)
      .then((inv) => { setInvite(inv); setEmail(inv.email); })
      .catch(() => setInvalid(true));
  }, [token]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      const res = await api.acceptInvite(token, email, password, displayName);
      if ("verificationRequired" in res) {
        setPending({ email: res.email, emailed: res.emailed });
        return;
      }
      onAccepted(res.user, res.csrfToken);
    } catch (err: any) {
      setError(err.message || "Could not accept this invite");
    } finally {
      setBusy(false);
    }
  }

  if (pending) {
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h1>Check your email</h1>
          <p className="sub">
            {pending.emailed
              ? <>We sent a confirmation link to <strong>{pending.email}</strong>. Open it to finish creating your account.</>
              : <>Your account was created, but the confirmation email to <strong>{pending.email}</strong> could not be sent. Sign in later to get a new link.</>}
          </p>
          <p className="sub">The link expires in 24 hours. Until then the account cannot sign in.</p>
          <a className="btn" href="/">Go to sign in</a>
        </div>
      </div>
    );
  }

  if (invalid) {
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h1>Invite unavailable</h1>
          <p className="sub">
            This invite link is invalid, has expired, or has already been used.
            Ask the person who invited you for a new one.
          </p>
          <a className="btn" href="/">Go to sign in</a>
        </div>
      </div>
    );
  }

  if (!invite) {
    return <div className="auth-page"><span className="spin" /></div>;
  }

  return (
    <div className="auth-page">
      <form className="auth-card" onSubmit={submit}>
        <h1>Create your account</h1>
        <p className="sub">
          You have been invited to this FileYard server
          {invite.isAdmin ? " as an administrator." : "."}
        </p>

        {error && <div className="banner error" style={{ margin: "0 0 14px" }}>{error}</div>}

        <div className="field">
          <label htmlFor="email">Email</label>
          <input id="email" className="input" type="email" required value={email}
            onChange={(e) => setEmail(e.target.value)}
            readOnly={!!invite.email} />
          {invite.email && <span className="hint">Set by the person who invited you.</span>}
        </div>
        <div className="field">
          <label htmlFor="name">Display name</label>
          <input id="name" className="input" value={displayName}
            onChange={(e) => setDisplayName(e.target.value)} placeholder="Optional" />
        </div>
        <div className="field">
          <label htmlFor="pw">Password</label>
          <input id="pw" className="input" type="password" required minLength={8} value={password}
            onChange={(e) => setPassword(e.target.value)} />
          <span className="hint">At least 8 characters.</span>
        </div>

        <button className="btn primary" type="submit" disabled={busy} style={{ width: "100%", justifyContent: "center" }}>
          {busy ? <span className="spin" /> : "Create account"}
        </button>
      </form>
    </div>
  );
}
