import { useEffect, useState, type FormEvent } from "react";
import { api, type SSOStatus } from "../api";
import { Loading } from "./Loading";

// The provider people sign in through instead of a password here. When it is
// set in the environment the form is read-only and names the variable: an edit
// the next restart reverts would look like the app losing it.
export function SingleSignOn() {
  const [status, setStatus] = useState<SSOStatus | null>(null);
  const [form, setForm] = useState({ issuer: "", clientId: "", name: "", redirectUrl: "", allowSignup: false });
  const [secret, setSecret] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState(false);

  function show(st: SSOStatus) {
    setStatus(st);
    const { issuer, clientId, name, redirectUrl, allowSignup } = st.settings;
    setForm({
      issuer, clientId, name, allowSignup,
      redirectUrl: redirectUrl || window.location.origin + st.callbackPath,
    });
    setSecret("");
  }

  useEffect(() => {
    api.adminSSO().then(show).catch((e: any) => setError(e.message || "Could not load the single sign-on settings"));
  }, []);

  async function run(fn: () => Promise<SSOStatus>, isSave: boolean) {
    setBusy(true);
    setError("");
    setSaved(false);
    try {
      show(await fn());
      setSaved(isSave);
    } catch (e: any) {
      setError(e.message || "That did not work");
    } finally {
      setBusy(false);
    }
  }

  function save(e: FormEvent) {
    e.preventDefault();
    void run(() => api.adminSetSSO({ ...form, clientSecret: secret }), true);
  }

  function turnOff() {
    if (!confirm("Turn off single sign-on?\n\nThe saved provider and its client secret are removed. " +
      "People who never set a password here cannot sign in until they reset it or you set one for them.")) return;
    void run(api.adminDisableSSO, false);
  }

  const locked = !status?.editable || busy;
  const callbackHere = form.redirectUrl.startsWith(window.location.origin + "/");
  const providerName = form.name || "single sign-on";

  return (
    <>
      <h2>Single sign-on</h2>
      <p className="hint" style={{ marginBottom: 10 }}>
        Lets people sign in through your own identity provider, on the web and in the
        apps. Any provider that supports OpenID Connect works. Password sign-in keeps working.
      </p>
      {error && <div className="banner error">{error}</div>}
      {!status && !error && <Loading>Loading single sign-on…</Loading>}
      {status && (
        <form className="card" style={{ marginBottom: 20 }} onSubmit={save}>
          {!status.editable && (
            <p className="hint" style={{ marginTop: 0 }}>Set by {status.pinnedBy} — change it there, not here.</p>
          )}
          <div className="field">
            <label htmlFor="sso-callback">Callback address</label>
            <input id="sso-callback" className="input" value={form.redirectUrl} required
              readOnly={status.callbackFixed} disabled={locked && !status.callbackFixed}
              onChange={(e) => setForm({ ...form, redirectUrl: e.target.value })} />
            <p className="hint">
              Register exactly this address with the provider first.
              {!status.callbackFixed && " It must be an address everyone can open, because every single sign-on ends there."}
            </p>
          </div>
          <div className="field">
            <label htmlFor="sso-issuer">Provider address</label>
            <input id="sso-issuer" className="input" type="url" value={form.issuer} disabled={locked} required
              placeholder="https://auth.example.com"
              onChange={(e) => setForm({ ...form, issuer: e.target.value })} />
            <p className="hint">
              Must be https, with a certificate this server trusts.
            </p>
          </div>
          <div className="field">
            <label htmlFor="sso-client">Client ID</label>
            <input id="sso-client" className="input" value={form.clientId} disabled={locked} required
              autoComplete="off" onChange={(e) => setForm({ ...form, clientId: e.target.value })} />
          </div>
          {status.editable && (
            <div className="field">
              <label htmlFor="sso-secret">Client secret</label>
              <input id="sso-secret" className="input" type="password" value={secret} disabled={locked}
                autoComplete="new-password" required={!status.settings.hasSecret}
                placeholder={status.settings.hasSecret ? "Saved. Leave blank to keep it" : ""}
                onChange={(e) => setSecret(e.target.value)} />
            </div>
          )}
          <div className="field">
            <label htmlFor="sso-name">Name on the sign-in button</label>
            <input id="sso-name" className="input" value={form.name} disabled={locked} placeholder="My login"
              onChange={(e) => setForm({ ...form, name: e.target.value })} />
          </div>
          <label style={{ display: "flex", gap: 8, alignItems: "flex-start", marginBottom: 14 }}>
            <input type="checkbox" checked={form.allowSignup} disabled={locked}
              onChange={(e) => setForm({ ...form, allowSignup: e.target.checked })} />
            <span>
              Create an account for anyone the provider signs in
              <span className="hint" style={{ display: "block" }}>
                Off: only people who already have an account here, matched by their verified email address.
              </span>
            </span>
          </label>

          {saved && (
            <div className="banner info">
              Saved. The provider answered, but the client ID and secret are only checked by a real
              sign-in: connect your own account to test them.
            </div>
          )}
          <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
            {status.editable && (
              <button className="btn primary" type="submit" disabled={busy}>
                {busy ? <span className="spin" /> : status.enabled ? "Save" : "Turn on single sign-on"}
              </button>
            )}
            {status.enabled && callbackHere && (
              <a className="btn" href="/api/auth/oidc/start?link=1">Connect my account to {providerName}</a>
            )}
            {status.editable && status.settings.issuer && (
              <button className="btn danger" type="button" disabled={busy} onClick={turnOff}>Turn off</button>
            )}
          </div>
          {status.enabled && !callbackHere && (
            <p className="hint">
              To connect your own account, open FileYard at the callback address above, not at {window.location.origin}.
            </p>
          )}
          {status.enabled && (
            <p className="hint">
              Administrators and accounts with two-factor authentication are never matched by email. They
              sign in with their password once and connect from here or from Settings.
            </p>
          )}
        </form>
      )}
    </>
  );
}
