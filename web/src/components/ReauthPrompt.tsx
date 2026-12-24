import { useEffect, useRef, useState } from "react";
import { api, setReauthHandler, type PasskeySupport } from "../api";
import { confirmWithPasskey, passkeyProblem } from "../passkey";
import { Modal } from "./Modal";

type Confirmation = Awaited<ReturnType<typeof api.twoFAConfirmation>>;

// Asks for the password, and a second-factor code when one is enrolled, when
// the admin section or a passkey change says the session's last proof of credentials is too old.
// Mounted once for a signed-in user; api.ts routes every reauthRequired answer
// here and retries the request once this resolves true.
export function ReauthPrompt({ sso }: { sso?: { enabled: boolean; name?: string } }) {
  const [open, setOpen] = useState(false);
  const [passkeys, setPasskeys] = useState<PasskeySupport>();
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [confirmation, setConfirmation] = useState<Confirmation | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const resolver = useRef<((ok: boolean) => void) | null>(null);

  useEffect(() => {
    setReauthHandler(() => new Promise<boolean>((resolve) => {
      resolver.current = resolve;
      setPassword("");
      setCode("");
      setConfirmation(null);
      setPasskeys(undefined);
      // Without one, the passkey button is just not shown.
      api.listPasskeys().then((res) => {
        if (res.passkeys.some((p) => p.rpId === res.support.rpId)) setPasskeys(res.support);
      }).catch(() => {});
      // A failed single sign-on confirmation comes back to /admin with its reason.
      const q = new URLSearchParams(window.location.search);
      setError(q.get("ssoError") || "");
      if (q.has("ssoError")) window.history.replaceState(null, "", window.location.pathname);
      setOpen(true);
      void (async () => {
        try {
          const st = await api.twoFAStatus();
          if (st.enabled) setConfirmation(await api.twoFAConfirmation());
        } catch (err: any) {
          setError(err.message || "Could not start the second-factor check");
        }
      })();
    }));
    return () => setReauthHandler(null);
  }, []);

  function finish(ok: boolean) {
    setOpen(false);
    resolver.current?.(ok);
    resolver.current = null;
  }

  async function submit() {
    if (busy || !password) return;
    setBusy(true);
    setError("");
    try {
      await api.reauth({ password, challenge: confirmation?.challenge, code: code.trim() });
      finish(true);
    } catch (err: any) {
      setError(err.message || "That was not accepted");
    } finally {
      setBusy(false);
    }
  }

  async function usePasskey() {
    setBusy(true);
    setError("");
    try {
      await confirmWithPasskey();
      finish(true);
    } catch (err: any) {
      setError(err.message || "That was not accepted");
    } finally {
      setBusy(false);
    }
  }

  if (!open) return null;
  return (
    <Modal
      title="Confirm it is you"
      subtitle="Administration and passkey changes ask for your credentials again after 15 minutes."
      onClose={() => finish(false)}
      onConfirm={() => void submit()}
      confirmLabel={busy ? "Checking..." : "Continue"}
    >
      {error && <div className="banner error" style={{ margin: "0 0 10px" }}>{error}</div>}
      {!passkeyProblem(passkeys) && (
        <button className="btn" disabled={busy} style={{ marginBottom: 14 }} onClick={() => void usePasskey()}>
          Use a passkey
        </button>
      )}
      <div className="field">
        <label htmlFor="reauth-password">Password</label>
        <input id="reauth-password" className="input" type="password" autoComplete="current-password"
          value={password} onChange={(e) => setPassword(e.target.value)} />
      </div>
      {confirmation && (
        <div className="field">
          <label htmlFor="reauth-code">
            {confirmation.method === "email" ? `Code sent to ${confirmation.sentTo}` : "Code from your authenticator app"}
          </label>
          <input id="reauth-code" className="input" inputMode="numeric" autoComplete="one-time-code"
            placeholder="Code or recovery code" value={code} onChange={(e) => setCode(e.target.value)} />
        </div>
      )}
      {sso?.enabled && (
        <p className="hint">
          Signed in with {sso.name || "single sign-on"} and no password?{" "}
          <a href={`/api/auth/oidc/start?reauth=1${window.location.pathname.startsWith("/settings") ? "&to=settings" : ""}`}>Confirm with {sso.name || "single sign-on"}</a>
        </p>
      )}
    </Modal>
  );
}
