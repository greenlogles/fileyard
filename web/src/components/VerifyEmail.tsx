import { useEffect, useRef, useState } from "react";
import { api, type SignedIn } from "../api";

// Confirms on load rather than behind a button: the person already chose to
// follow the link, and mail scanners that prefetch it do not run scripts.
export function VerifyEmail({ token, onVerified }: { token: string; onVerified: (s: SignedIn) => void }) {
  const [error, setError] = useState("");
  const started = useRef(false);

  useEffect(() => {
    // StrictMode mounts twice in development; the link works only once.
    if (started.current) return;
    started.current = true;
    api.verifyEmail(token)
      .then(onVerified)
      .catch((err: any) => setError(err.message || "Could not confirm this address"));
  }, [token, onVerified]);

  if (!error) {
    return <div className="auth-page"><span className="spin" /></div>;
  }
  return (
    <div className="auth-page">
      <div className="auth-card">
        <h1>Link unavailable</h1>
        <p className="sub">
          {error}. If your account is still waiting, sign in with your email and password
          and a new link will be sent.
        </p>
        <a className="btn" href="/">Go to sign in</a>
      </div>
    </div>
  );
}
