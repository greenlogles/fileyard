import { useCallback, useEffect, useRef, useState } from "react";
import QRCode from "qrcode";
import { api } from "../api";

type Status = Awaited<ReturnType<typeof api.twoFAStatus>>;
type Enrollment = Awaited<ReturnType<typeof api.twoFABegin>>;

// Two-factor setup, in the order the user actually experiences it:
//
//   off -> choose a method and re-enter the password -> scan or copy the secret
//       -> prove a code works -> save the recovery codes -> on
//
// The factor is not enabled until the code is proven, which is what stops
// someone locking themselves out of their own account by mistyping a secret.
export function TwoFactorSettings() {
  const [status, setStatus] = useState<Status | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const [method, setMethod] = useState<"totp" | "email">("totp");
  const [password, setPassword] = useState("");
  const [enrollment, setEnrollment] = useState<Enrollment | null>(null);
  const [code, setCode] = useState("");
  const [recovery, setRecovery] = useState<string[] | null>(null);
  const [disabling, setDisabling] = useState(false);
  const [confirmation, setConfirmation] = useState<{ challenge: string; method: string; sentTo?: string } | null>(null);

  const load = useCallback(async () => {
    try {
      setStatus(await api.twoFAStatus());
    } catch (err: any) {
      setError(err.message || "Could not read your two-factor status");
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  async function begin() {
    setBusy(true);
    setError("");
    try {
      setEnrollment(await api.twoFABegin(method, password));
      setPassword("");
    } catch (err: any) {
      setError(err.message || "Could not start setup");
    } finally {
      setBusy(false);
    }
  }

  async function confirm() {
    setBusy(true);
    setError("");
    try {
      const res = await api.twoFAConfirm(code.trim());
      setRecovery(res.recoveryCodes);
      setEnrollment(null);
      setCode("");
      await load();
    } catch (err: any) {
      setError(err.message || "That code was not accepted");
    } finally {
      setBusy(false);
    }
  }

  // Asked for when the panel opens rather than per action, so an emailed code
  // is sent once and the person has it in hand before choosing what to do.
  async function startManaging() {
    setBusy(true);
    setError("");
    try {
      setConfirmation(await api.twoFAConfirmation());
      setCode("");
      setDisabling(true);
    } catch (err: any) {
      setError(err.message || "Could not start the check");
    } finally {
      setBusy(false);
    }
  }

  function stopManaging() {
    setDisabling(false);
    setConfirmation(null);
    setPassword("");
    setCode("");
  }

  function proof() {
    return { password, challenge: confirmation?.challenge, code: code.trim() };
  }

  async function disable() {
    setBusy(true);
    setError("");
    try {
      await api.twoFADisable(proof());
      stopManaging();
      setRecovery(null);
      await load();
    } catch (err: any) {
      setError(err.message || "Could not turn it off");
    } finally {
      setBusy(false);
    }
  }

  async function regenerate() {
    setBusy(true);
    setError("");
    try {
      const res = await api.twoFARegenerateRecovery(proof());
      setRecovery(res.recoveryCodes);
      stopManaging();
      await load();
    } catch (err: any) {
      setError(err.message || "Could not create new codes");
    } finally {
      setBusy(false);
    }
  }

  if (!status) return null;

  return (
    <>
      <h2>Two-factor authentication</h2>
      {error && <div className="banner error" style={{ margin: "0 0 10px" }}>{error}</div>}

      {recovery && <RecoveryCodes codes={recovery} onDone={() => setRecovery(null)} />}

      {status.enabled ? (
        <>
          <p className="hint" style={{ marginBottom: 10 }}>
            On, using {status.method === "email" ? "emailed codes" : "an authenticator app"}.
            {" "}
            {status.recoveryRemaining} recovery{" "}
            {status.recoveryRemaining === 1 ? "code" : "codes"} left.
            {status.recoveryRemaining <= 2 && (
              <strong> Generate new ones before you run out.</strong>
            )}
          </p>

          {disabling && confirmation ? (
            <>
              <p className="hint" style={{ marginBottom: 8 }}>
                {confirmation.method === "email"
                  ? <>A confirmation code was sent to {confirmation.sentTo}.</>
                  : <>Enter the code your authenticator app shows.</>}
                {" "}A recovery code works too.
              </p>
              <div style={{ display: "flex", gap: 6, flexWrap: "wrap", alignItems: "center" }}>
                <input
                  className="input" type="password" autoComplete="current-password"
                  placeholder="Your password" style={{ maxWidth: 220 }}
                  value={password} onChange={(e) => setPassword(e.target.value)}
                />
                <input
                  className="input" style={{ maxWidth: 160 }} inputMode="numeric"
                  autoComplete="one-time-code" placeholder="Code"
                  value={code} onChange={(e) => setCode(e.target.value)}
                />
                <button className="btn" onClick={() => void regenerate()} disabled={busy || !password || !code.trim()}>
                  New recovery codes
                </button>
                <button className="btn danger" onClick={() => void disable()} disabled={busy || !password || !code.trim()}>
                  Turn off
                </button>
                <button className="btn ghost" onClick={stopManaging} disabled={busy}>Cancel</button>
              </div>
              {error && (
                <button className="btn sm ghost" style={{ marginTop: 6 }} onClick={() => void startManaging()} disabled={busy}>
                  {confirmation.method === "email" ? "Send a new code" : "Start again"}
                </button>
              )}
            </>
          ) : (
            <button className="btn" onClick={() => void startManaging()} disabled={busy}>Manage</button>
          )}
          <p className="hint" style={{ marginTop: 8 }}>
            Your password and a current code are asked for because a borrowed unlocked
            laptop, or a stolen password, must not be enough to remove the second factor.
          </p>
        </>
      ) : enrollment ? (
        <EnrollmentStep
          enrollment={enrollment}
          code={code}
          setCode={setCode}
          busy={busy}
          onConfirm={confirm}
          onCancel={() => { setEnrollment(null); setCode(""); }}
        />
      ) : (
        <>
          <p className="hint" style={{ marginBottom: 10 }}>
            Off. A second factor means a stolen password alone is not enough to reach
            your files.
          </p>
          <div style={{ display: "flex", gap: 6, flexWrap: "wrap", alignItems: "center" }}>
            <select
              className="input" style={{ width: "auto" }}
              value={method} onChange={(e) => setMethod(e.target.value as "totp" | "email")}
            >
              <option value="totp">Authenticator app</option>
              <option value="email" disabled={!status.emailAvailable}>
                Emailed codes{status.emailAvailable ? "" : " (needs SMTP configured)"}
              </option>
            </select>
            <input
              className="input" type="password" autoComplete="current-password"
              placeholder="Your password" style={{ maxWidth: 240 }}
              value={password} onChange={(e) => setPassword(e.target.value)}
            />
            <button className="btn primary" onClick={() => void begin()} disabled={busy || !password}>
              {busy ? <span className="spin" /> : "Set up"}
            </button>
          </div>
          <p className="hint" style={{ marginTop: 8 }}>
            An authenticator app works offline and does not depend on mail being
            delivered, so it is the stronger of the two.
          </p>
        </>
      )}
    </>
  );
}

function EnrollmentStep({
  enrollment, code, setCode, busy, onConfirm, onCancel,
}: {
  enrollment: Enrollment;
  code: string;
  setCode: (v: string) => void;
  busy: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const canvas = useRef<HTMLCanvasElement>(null);

  // Drawn in the browser from the otpauth:// URI, so the shared secret is never
  // turned into an image on the server or cached along the way.
  useEffect(() => {
    if (enrollment.uri && canvas.current) {
      void QRCode.toCanvas(canvas.current, enrollment.uri, { width: 190, margin: 1 });
    }
  }, [enrollment.uri]);

  return (
    <div>
      {enrollment.method === "totp" ? (
        <>
          <p className="hint" style={{ marginBottom: 10 }}>
            Scan this with your authenticator app, then enter the code it shows.
          </p>
          <div style={{ display: "flex", gap: 18, flexWrap: "wrap", alignItems: "flex-start" }}>
            <canvas ref={canvas} style={{ background: "#fff", borderRadius: 6, padding: 6 }} />
            <div style={{ minWidth: 220 }}>
              <div className="hint" style={{ marginBottom: 4 }}>Or type it in by hand:</div>
              <div className="copy-row">
                <input className="input" readOnly value={enrollment.secretFormatted || ""}
                  onFocus={(e) => e.target.select()} />
                <button className="btn"
                  onClick={() => navigator.clipboard?.writeText(enrollment.secret || "")}>
                  Copy
                </button>
              </div>
            </div>
          </div>
        </>
      ) : (
        <p className="hint" style={{ marginBottom: 10 }}>
          A code was sent to {enrollment.sentTo}. Enter it below.
        </p>
      )}

      <div style={{ display: "flex", gap: 6, marginTop: 12, flexWrap: "wrap" }}>
        <input
          className="input" style={{ maxWidth: 180 }} inputMode="numeric"
          autoComplete="one-time-code" placeholder="6-digit code"
          value={code} onChange={(e) => setCode(e.target.value)}
        />
        <button className="btn primary" onClick={onConfirm} disabled={busy || code.trim().length < 6}>
          {busy ? <span className="spin" /> : "Turn on"}
        </button>
        <button className="btn ghost" onClick={onCancel} disabled={busy}>Cancel</button>
      </div>
      <p className="hint" style={{ marginTop: 8 }}>
        Nothing changes until this code is accepted, so a mistyped secret cannot lock
        you out. If it says the code was already used, wait for your app to show the
        next one.
      </p>
    </div>
  );
}

function RecoveryCodes({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  return (
    <div className="banner warn" style={{ margin: "0 0 12px", display: "block" }}>
      <strong>Save these recovery codes now.</strong> They are stored hashed and cannot
      be shown again. Each works once, and they are the only way in if you lose your
      device.
      <div style={{
        display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(130px, 1fr))",
        gap: 4, margin: "10px 0", fontFamily: "ui-monospace, monospace", fontSize: 13,
      }}>
        {codes.map((c) => <div key={c}>{c}</div>)}
      </div>
      <button className="btn sm" onClick={() => navigator.clipboard?.writeText(codes.join("\n"))}>
        Copy all
      </button>{" "}
      <button className="btn sm ghost" onClick={onDone}>I have saved them</button>
    </div>
  );
}
