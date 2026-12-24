import { useState } from "react";
import { api, type User } from "../api";
import { createPasskey, deviceName } from "../passkey";

// Shown once, straight after signing in with a password, to an account with no
// passkey. The sign-in is fresh, so no second confirmation is needed here.
export function PasskeyOffer({ user, onDone }: { user: User; onDone: () => void }) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function create() {
    setBusy(true);
    setError("");
    try {
      await createPasskey(user, deviceName());
      onDone();
    } catch (err: any) {
      setError(err.message || "No passkey was created.");
      setBusy(false);
    }
  }

  async function decline() {
    setBusy(true);
    // Failing to record the answer only means being asked again next time.
    await api.passkeyDecline().catch(() => {});
    onDone();
  }

  return (
    <div className="auth-page">
      <div className="auth-card">
        <h1>Sign in without a password?</h1>
        <p className="sub">
          Create a passkey, and next time your fingerprint, face or screen lock signs you in
          to {user.email}. It replaces the password and any verification code.
        </p>
        {error && <div className="banner error" role="alert" style={{ margin: "0 0 14px" }}>{error}</div>}
        <button className="btn primary" disabled={busy} autoFocus onClick={() => void create()}
          style={{ width: "100%", justifyContent: "center" }}>
          {busy ? <span className="spin" /> : "Create a passkey"}
        </button>
        <button className="btn ghost" disabled={busy} onClick={() => void decline()}
          style={{ width: "100%", justifyContent: "center", marginTop: 8 }}>
          Not now
        </button>
        <p className="hint" style={{ marginTop: 14 }}>
          Only on a device that is yours: anyone who can unlock it can sign in. Your password
          keeps working, and you can add or remove passkeys later in Settings.
        </p>
      </div>
    </div>
  );
}
