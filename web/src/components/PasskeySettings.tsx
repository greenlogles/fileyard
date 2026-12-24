import { useCallback, useEffect, useState, type FormEvent } from "react";
import { api, formatDate, type Passkey, type PasskeySupport, type User } from "../api";
import { createPasskey, deviceName, forgetPasskey, passkeyProblem } from "../passkey";

export function PasskeySettings({ user }: { user: User }) {
  const [list, setList] = useState<Passkey[] | null>(null);
  const [support, setSupport] = useState<PasskeySupport>();
  const [name, setName] = useState(deviceName);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      const res = await api.listPasskeys();
      setList(res.passkeys);
      setSupport(res.support);
    } catch (err: any) {
      setError(err.message || "Could not read your passkeys");
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  async function run(fn: () => Promise<unknown>, failed: string) {
    setBusy(true);
    setError("");
    try {
      await fn();
      await load();
    } catch (err: any) {
      setError(err.message || failed);
    } finally {
      setBusy(false);
    }
  }

  function add(e: FormEvent) {
    e.preventDefault();
    void run(() => createPasskey(user, name), "No passkey was created.");
  }

  const problem = support ? passkeyProblem(support) : "";
  return (
    <>
      <h2>Passkeys</h2>
      <p className="hint" style={{ marginBottom: 10 }}>
        Sign in with your fingerprint, face or screen lock. A passkey replaces the password and any
        verification code, so create one only on a device that is yours. Your password keeps working.
      </p>
      {error && <div className="banner error" role="alert" style={{ margin: "0 0 10px" }}>{error}</div>}
      {!!list?.length && (
        <table className="table stack" style={{ marginBottom: 10 }}>
          <tbody>
            {list.map((p) => (
              <tr key={p.id}>
                <td style={{ overflowWrap: "anywhere" }}>
                  {p.name}
                  <span className="hint" style={{ display: "block" }}>
                    Added {formatDate(p.createdAt)}. {p.lastUsedAt ? `Last used ${formatDate(p.lastUsedAt)}.` : "Not used yet."}
                  </span>
                  {support?.rpId && p.rpId !== support.rpId && (
                    <span className="hint" style={{ display: "block" }}>Works only at {p.rpId}</span>
                  )}
                </td>
                <td style={{ textAlign: "right" }}>
                  <button className="btn sm danger" disabled={busy} aria-label={`Remove ${p.name}`}
                    onClick={() => void run(async () => {
                      await api.passkeyRemove(p.id);
                      await forgetPasskey(p.rpId, p.credentialId);
                    }, "Could not remove the passkey")}>
                    Remove
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {support && (problem
        ? <p className="hint">{problem}</p>
        : (
          <form onSubmit={add} style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
            <input className="input" style={{ maxWidth: 240 }} aria-label="Name for the new passkey" required maxLength={80}
              value={name} onChange={(e) => setName(e.target.value)} />
            <button className="btn primary" type="submit" disabled={busy}>
              {busy ? <span className="spin" /> : "Add a passkey"}
            </button>
          </form>
        ))}
    </>
  );
}
