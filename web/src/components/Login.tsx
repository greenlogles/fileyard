import { useState, type FormEvent } from "react";
import { api, isOAuthReturn, type PasskeySupport, type SignedIn } from "../api";
import { passkeyProblem, signInWithPasskey } from "../passkey";

type Challenge = { challenge: string; method: "totp" | "email"; sentTo?: string };

export function Login({
  onSignedIn, sso, passkeys, onForgot,
}: {
  onSignedIn: (s: SignedIn) => void;
  passkeys?: PasskeySupport;
  sso?: { enabled: boolean; name?: string };
  onForgot?: () => void;
}) {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  // Set when the password was accepted but a second factor is still owed. No
  // cookie exists at this point, so nothing is reachable until the code is
  // verified -- this state is a prompt, not a partial session.
  const [challenge, setChallenge] = useState<Challenge | null>(null);
  const [code, setCode] = useState("");
  // A failed single sign-on round trip comes back as a query parameter,
  // because the user is mid-navigation and there is no JSON response to read.
  const [ssoError] = useState(() => new URLSearchParams(location.search).get("ssoError") || "");
  const oauthReturn = new URLSearchParams(location.search).get("oauth_return");
  const ssoHref = isOAuthReturn(oauthReturn)
    ? `/api/auth/oidc/start?return=${encodeURIComponent(oauthReturn)}`
    : "/api/auth/oidc/start";

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      const res = await api.login(email, password);
      if ("twoFactorRequired" in res && res.twoFactorRequired) {
        setChallenge({ challenge: res.challenge, method: res.method, sentTo: res.sentTo });
        setPassword("");
        return;
      }
      onSignedIn(res);
    } catch (err: any) {
      setError(err.message || "Sign in failed");
    } finally {
      setBusy(false);
    }
  }

  async function submitPasskey() {
    setBusy(true);
    setError("");
    try {
      onSignedIn(await signInWithPasskey());
    } catch (err: any) {
      setError(err.message || "Sign in failed");
    } finally {
      setBusy(false);
    }
  }

  async function submitCode(e: FormEvent) {
    e.preventDefault();
    if (!challenge) return;
    setBusy(true);
    setError("");
    try {
      const res = await api.loginTwoFactor(challenge.challenge, code.trim());
      onSignedIn(res);
    } catch (err: any) {
      setError(err.message || "That code was not accepted");
      setCode("");
    } finally {
      setBusy(false);
    }
  }

  if (challenge) {
    return (
      <div className="auth-page">
        <form className="auth-card" onSubmit={submitCode}>
          <h1>FileYard</h1>
          <p className="sub">
            {challenge.method === "email"
              ? `Enter the code sent to ${challenge.sentTo || "your email"}.`
              : "Enter the code from your authenticator app."}
          </p>

          {error && <div className="banner error" style={{ margin: "0 0 14px" }}>{error}</div>}

          <div className="field">
            <label htmlFor="code">Verification code</label>
            <input
              id="code"
              className="input"
              // A recovery code is not six digits, so the field cannot be
              // numeric-only or it would reject the one thing a locked-out user
              // has left.
              inputMode="text"
              autoComplete="one-time-code"
              placeholder="123456 or a recovery code"
              required
              autoFocus
              value={code}
              onChange={(e) => setCode(e.target.value)}
            />
            <span className="hint">
              Lost your device? Use one of the recovery codes you saved. Each works once.
            </span>
          </div>

          <button className="btn primary" type="submit" disabled={busy}
            style={{ width: "100%", justifyContent: "center" }}>
            {busy ? <span className="spin" /> : "Verify"}
          </button>
          <button
            type="button"
            className="btn ghost"
            style={{ width: "100%", justifyContent: "center", marginTop: 8 }}
            onClick={() => { setChallenge(null); setCode(""); setError(""); }}
          >
            Start over
          </button>
        </form>
      </div>
    );
  }

  return (
    <div className="auth-page">
      <form className="auth-card" onSubmit={submit}>
        <h1>FileYard</h1>
        <p className="sub">Sign in to your files.</p>

        {(error || ssoError) && (
          <div className="banner error" style={{ margin: "0 0 14px" }}>{error || ssoError}</div>
        )}

        {sso?.enabled && (
          <>
            <a className="btn primary" href={ssoHref}
              style={{ width: "100%", justifyContent: "center", marginBottom: 14 }}>
              Sign in with {sso.name || "single sign-on"}
            </a>
            <div className="hint" style={{ textAlign: "center", marginBottom: 14 }}>
              or use your {"FileYard"} password
            </div>
          </>
        )}

        <div className="field">
          <label htmlFor="email">Email</label>
          <input id="email" className="input" type="email" autoComplete="username" required
            value={email} onChange={(e) => setEmail(e.target.value)} autoFocus />
        </div>
        <div className="field">
          <label htmlFor="password">Password</label>
          <input id="password" className="input" type="password" autoComplete="current-password" required
            value={password} onChange={(e) => setPassword(e.target.value)} />
        </div>

        <button className="btn primary" type="submit" disabled={busy} style={{ width: "100%", justifyContent: "center" }}>
          {busy ? <span className="spin" /> : "Sign in"}
        </button>
        {!passkeyProblem(passkeys) && (
          <button type="button" className="btn" disabled={busy} onClick={() => void submitPasskey()}
            style={{ width: "100%", justifyContent: "center", marginTop: 8 }}>
            Sign in with a passkey
          </button>
        )}
        {onForgot && (
          <button type="button" className="btn ghost" onClick={onForgot}
            style={{ width: "100%", justifyContent: "center", marginTop: 8 }}>
            Forgot password?
          </button>
        )}
      </form>
    </div>
  );
}
