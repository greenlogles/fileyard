import { useCallback, useEffect, useState, type FormEvent } from "react";
import { api, formatBytes, formatDate, type AppToken, type Grant, type MCPConnection, type SessionInfo, type ShareLink, type User } from "../api";
import { PasskeySettings } from "./PasskeySettings";
import { TwoFactorSettings } from "./TwoFactorSettings";

// Account-level settings, including the one place that answers "what have I
// shared, and with whom?" — folder grants and public links across every space,
// so revoking does not mean hunting through each space in turn.
export function SettingsView({ user, onSignOut }: { user: User; onSignOut: () => void }) {
  const [grants, setGrants] = useState<Grant[]>([]);
  const [links, setLinks] = useState<ShareLink[]>([]);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  const [sessions, setSessions] = useState<SessionInfo[]>([]);
  const [myIP, setMyIP] = useState("");
  const [tokens, setTokens] = useState<AppToken[]>([]);
  const [tokenName, setTokenName] = useState("");
  const [tokenDays, setTokenDays] = useState("");
  const [tokenScopes, setTokenScopes] = useState(["files:read", "files:write"]);
  const [fresh, setFresh] = useState<{ token: string; username: string; davURL: string } | null>(null);
  const [mcpConnections, setMCPConnections] = useState<MCPConnection[]>([]);
  const [mcpAvailable, setMCPAvailable] = useState(false);
  const [mcpEnabled, setMCPEnabled] = useState(false);

  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);

  const [quota, setQuota] = useState<{ quotaBytes: number; usageBytes: number } | null>(null);
  const [sso, setSso] = useState<{ enabled: boolean; name?: string } | undefined>(undefined);

  // The single sign-on connect flow comes back here with its outcome.
  useEffect(() => {
    const q = new URLSearchParams(window.location.search);
    if (q.get("ssoLinked")) setNotice("Single sign-on is connected. You can now sign in with it.");
    const err = q.get("ssoError");
    if (err) setError(err);
    if (q.has("ssoLinked") || q.has("ssoError")) window.history.replaceState(null, "", "/settings");
    api.setupStatus().then((st) => setSso(st.sso)).catch(() => setSso(undefined));
  }, []);

  const load = useCallback(async () => {
    try {
      const [g, l, t, ss] = await Promise.all([
        api.mySharedGrants(), api.mySharedLinks(), api.listAppTokens(), api.listSessions(),
      ]);
      setSessions(ss.sessions ?? []);
      setMyIP(ss.current_ip);
      setGrants(g.grants ?? []);
      setLinks((l.links ?? []).filter((x) => !x.revokedAt));
      setTokens(t.tokens ?? []);
      setError("");
    } catch (err: any) {
      setError(err.message || "Could not load your shares");
    }
    // Its own try/catch: an admin who has not set up quotas gets a 404 here,
    // and that must not blank the rest of the page or the error above.
    try {
      setQuota(await api.meQuota());
    } catch {
      setQuota(null);
    }
    try {
      const result = await api.listMCPConnections();
      const connections = result.connections ?? [];
      setMCPConnections(connections);
      setMCPEnabled(result.enabled);
      setMCPAvailable(result.enabled || connections.length > 0);
    } catch {
      setMCPConnections([]);
      setMCPEnabled(false);
      setMCPAvailable(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  async function revokeSession(id: string) {
    try {
      await api.revokeSession(id);
      setNotice("That browser is signed out.");
      setError("");
      await load();
    } catch (err: any) {
      setError(err.message || "Could not sign that browser out");
    }
  }

  async function revokeOtherSessions() {
    try {
      const { revoked } = await api.revokeOtherSessions();
      setNotice(revoked === 1 ? "Signed out 1 other browser." : `Signed out ${revoked} other browsers.`);
      setError("");
      await load();
    } catch (err: any) {
      setError(err.message || "Could not sign the other browsers out");
    }
  }

  async function changePassword(e: FormEvent) {
    e.preventDefault();
    if (next !== confirm) {
      setError("The two new passwords do not match.");
      return;
    }
    setBusy(true);
    try {
      await api.changePassword(current, next);
      // The server drops every session for this user, including this one, so
      // there is nothing to do here but send them back to sign in.
      setNotice("Password changed. Signing you out of all devices...");
      setError("");
      setTimeout(onSignOut, 1200);
    } catch (err: any) {
      setError(err.message || "Could not change your password");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="content">
      <div className="page">
        <h1>Settings</h1>
        {error && <div className="banner error">{error}</div>}
        {notice && <div className="banner info">{notice}</div>}

        <h2>Account</h2>
        <table className="table" style={{ marginBottom: 8 }}>
          <tbody>
            <tr><td style={{ width: 160, color: "var(--text-muted)" }}>Email</td><td>{user.email}</td></tr>
            <tr><td style={{ color: "var(--text-muted)" }}>Name</td><td>{user.displayName || "—"}</td></tr>
            <tr>
              <td style={{ color: "var(--text-muted)" }}>Role</td>
              <td>{user.isAdmin ? <span className="badge">administrator</span> : "user"}</td>
            </tr>
            {quota && (
              <tr>
                <td style={{ color: "var(--text-muted)" }}>Storage</td>
                <td>
                  {formatBytes(quota.usageBytes)}
                  {quota.quotaBytes > 0 ? ` of ${formatBytes(quota.quotaBytes)}` : " used, no limit set"}
                </td>
              </tr>
            )}
          </tbody>
        </table>

        <h2>Signed-in browsers</h2>
        <p className="hint" style={{ marginBottom: 10 }}>
          Your address right now: <strong>{myIP || "unknown"}</strong>. If a session was last used from an
          address you do not recognise, sign it out and change your password &mdash; the password change
          also removes every passkey, device token and AI connection.
        </p>
        <table className="table">
          <thead>
            <tr><th>Browser</th><th>Signed in from</th><th>Last used from</th><th>Last active</th><th /></tr>
          </thead>
          <tbody>
            {sessions.map((x) => (
              <tr key={x.id}>
                <td>{x.userAgent || <span className="hint">unknown</span>}{x.current && <> <span className="hint">(this one)</span></>}</td>
                <td>{x.ip || <span className="hint">unknown</span>}</td>
                <td>{x.lastIp || <span className="hint">unknown</span>}</td>
                <td>{formatDate(x.lastSeenAt)}</td>
                <td style={{ textAlign: "right" }}>
                  {!x.current && (
                    <button className="btn sm danger" onClick={() => void revokeSession(x.id)}>Sign out</button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {sessions.some((x) => !x.current) && (
          <button className="btn" style={{ marginTop: 8 }} onClick={() => void revokeOtherSessions()}>
            Sign out all other browsers
          </button>
        )}

        <h2>Change password</h2>
        <form onSubmit={changePassword} style={{ maxWidth: 380 }}>
          <div className="field">
            <label htmlFor="cur">Current password</label>
            <input id="cur" className="input" type="password" required autoComplete="current-password"
              value={current} onChange={(e) => setCurrent(e.target.value)} />
          </div>
          <div className="field">
            <label htmlFor="new">New password</label>
            <input id="new" className="input" type="password" required minLength={8} autoComplete="new-password"
              value={next} onChange={(e) => setNext(e.target.value)} />
            <span className="hint">At least 8 characters.</span>
          </div>
          <div className="field">
            <label htmlFor="new2">Confirm new password</label>
            <input id="new2" className="input" type="password" required autoComplete="new-password"
              value={confirm} onChange={(e) => setConfirm(e.target.value)} />
          </div>
          <button className="btn primary" type="submit" disabled={busy}>
            {busy ? <span className="spin" /> : "Change password"}
          </button>
          <p className="hint" style={{ marginTop: 8 }}>
            This signs you out everywhere and removes every passkey, device token and AI
            connection, which is the point of changing it after a suspected compromise.
          </p>
        </form>

        <PasskeySettings user={user} />

        <TwoFactorSettings />

        {sso?.enabled && (
          <>
            <h2>Single sign-on</h2>
            <p className="hint" style={{ marginBottom: 10 }}>
              Connect your {sso.name || "single sign-on"} account to sign in with it. Administrators
              and accounts with two-factor authentication are only connected from here, never
              automatically by email, because signing in through single sign-on skips this
              server&rsquo;s own second factor.
            </p>
            <a className="btn" href="/api/auth/oidc/start?link=1">
              Connect {sso.name || "single sign-on"}
            </a>
          </>
        )}

        <h2>Connect a device</h2>
        <p className="hint" style={{ marginBottom: 10 }}>
          Mount your files in Finder, Windows Explorer or rclone over WebDAV
          (an iPhone needs an app that supports WebDAV), or call the API directly with{" "}
          <code>Authorization: Bearer &lt;token&gt;</code>. Generate a token per
          device rather than using your account password: the password never
          reaches the client, and you can revoke one device without disturbing
          the others.
        </p>
        <p className="hint" style={{ marginBottom: 10 }}>
          Choose only what this device needs. No app token can change your
          password, two-factor settings, tokens, members, or server settings.
        </p>

        <div style={{ display: "flex", gap: 14, marginBottom: 10, flexWrap: "wrap" }}>
          {[['files:read', 'Read files'], ['files:write', 'Write and delete files'], ['shares:write', 'Create and revoke links']].map(([scope, label]) => (
            <label key={scope}><input type="checkbox" checked={tokenScopes.includes(scope)} onChange={(e) =>
              setTokenScopes((old) => e.target.checked ? [...old, scope] : old.filter((x) => x !== scope))} /> {label}</label>
          ))}
        </div>

        <div style={{ display: "flex", gap: 6, marginBottom: 10, flexWrap: "wrap" }}>
          <input className="input" style={{ flex: 1, minWidth: 180 }}
            placeholder="Device name, e.g. MacBook Finder"
            value={tokenName} onChange={(e) => setTokenName(e.target.value)} />
          <input className="input" style={{ width: 130 }} type="number" min={1}
            placeholder="Never expires"
            value={tokenDays} onChange={(e) => setTokenDays(e.target.value)} />
          <button className="btn primary" disabled={tokenScopes.length === 0} onClick={async () => {
            try {
              const res = await api.createAppToken(tokenName.trim(), Number(tokenDays) || 0, tokenScopes);
              setFresh({ token: res.token.token!, username: res.username, davURL: res.davURL });
              setTokenName("");
              setTokenDays("");
              setError("");
              await load();
            } catch (err: any) {
              setError(err.message || "Could not create a token");
            }
          }}>
            Generate token
          </button>
        </div>

        {fresh && (
          <div style={{ marginBottom: 14 }}>
            <div className="banner warn" style={{ margin: "0 0 8px" }}>
              Copy this now &mdash; the token is stored hashed and cannot be shown again.
            </div>
            <table className="table">
              <tbody>
                <tr>
                  <td style={{ width: 110, color: "var(--text-muted)" }}>Server URL</td>
                  <td><div className="copy-row">
                    <input className="input" readOnly value={fresh.davURL} onFocus={(e) => e.target.select()} />
                    <button className="btn" onClick={() => navigator.clipboard?.writeText(fresh.davURL)}>Copy</button>
                  </div></td>
                </tr>
                <tr>
                  <td style={{ color: "var(--text-muted)" }}>Username</td>
                  <td><div className="copy-row">
                    <input className="input" readOnly value={fresh.username} onFocus={(e) => e.target.select()} />
                    <button className="btn" onClick={() => navigator.clipboard?.writeText(fresh.username)}>Copy</button>
                  </div></td>
                </tr>
                <tr>
                  <td style={{ color: "var(--text-muted)" }}>Password</td>
                  <td><div className="copy-row">
                    <input className="input" readOnly value={fresh.token} onFocus={(e) => e.target.select()} />
                    <button className="btn" onClick={() => navigator.clipboard?.writeText(fresh.token)}>Copy</button>
                  </div></td>
                </tr>
              </tbody>
            </table>
          </div>
        )}

        {tokens.length > 0 && (
          <table className="table">
            <thead>
              <tr><th>Device</th><th>Access</th><th>Created</th><th>Last used</th><th>Expires</th><th></th></tr>
            </thead>
            <tbody>
              {tokens.map((t) => (
                <tr key={t.id}>
                  <td>{t.name}</td>
                  <td>{t.scopes.join(", ")}</td>
                  <td>{formatDate(t.createdAt)}</td>
                  <td>{t.lastUsedAt ? formatDate(t.lastUsedAt) : <span className="hint">never</span>}</td>
                  <td>{t.expiresAt ? formatDate(t.expiresAt) : <span className="hint">never</span>}</td>
                  <td style={{ textAlign: "right" }}>
                    <button className="btn sm danger" onClick={async () => {
                      try {
                        await api.revokeAppToken(t.id);
                        setNotice(`"${t.name}" can no longer connect.`);
                        await load();
                      } catch (err: any) {
                        setError(err.message || "Could not revoke");
                      }
                    }}>Revoke</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        {mcpAvailable && (
          <>
            <h2>AI connections</h2>
            <p className="hint" style={{ marginBottom: 10 }}>
              Claude, ChatGPT, and other MCP clients connect through OAuth. Each connection can reach only
              the spaces and access level you approved, and current folder permissions are checked again on every call.
            </p>
            {!mcpEnabled && (
              <p className="hint">Remote MCP is currently disabled. Saved connections are inactive and can still be revoked here.</p>
            )}
            {mcpConnections.length === 0 ? (
              <p className="hint">No AI clients are connected.</p>
            ) : (
              <table className="table">
                <thead><tr><th>Client</th><th>Access</th><th>Connected</th><th>Last used</th><th></th></tr></thead>
                <tbody>{mcpConnections.map((connection) => (
                  <tr key={connection.id}>
                    <td>{connection.name}<div className="hint">{connection.clientId}</div></td>
                    <td>{connection.grants.map((grant) => (
                      <div key={`${grant.spaceId}:${grant.path}`}>
                        {grant.spaceName}{grant.path ? ` / ${grant.path}` : ""} <span className="badge">{grant.access}</span>
                      </div>
                    ))}</td>
                    <td>{formatDate(connection.createdAt)}</td>
                    <td>{connection.lastUsedAt ? formatDate(connection.lastUsedAt) : <span className="hint">never</span>}</td>
                    <td style={{ textAlign: "right" }}><button className="btn sm danger" onClick={async () => {
                      try {
                        await api.revokeMCPConnection(connection.id);
                        setNotice(`"${connection.name}" can no longer access your files.`);
                        await load();
                      } catch (err: any) {
                        setError(err.message || "Could not revoke AI connection");
                      }
                    }}>Revoke</button></td>
                  </tr>
                ))}</tbody>
              </table>
            )}
          </>
        )}

        <h2>Folders you have shared</h2>
        {grants.length === 0 ? (
          <p className="hint">You have not shared any folders with anyone.</p>
        ) : (
          <table className="table">
            <thead>
              <tr><th>Folder</th><th>Shared with</th><th>Access</th><th>Since</th><th></th></tr>
            </thead>
            <tbody>
              {grants.map((g) => (
                <tr key={g.id}>
                  <td>
                    {g.path || <span className="hint">whole space</span>}
                    <div className="hint">{g.spaceName}</div>
                  </td>
                  <td>
                    {g.userName || g.userEmail}
                    {g.userName && <div className="hint">{g.userEmail}</div>}
                  </td>
                  <td><span className="badge">{g.role}</span></td>
                  <td>{formatDate(g.createdAt)}</td>
                  <td style={{ textAlign: "right" }}>
                    <button className="btn sm danger" onClick={async () => {
                      try {
                        await api.removeGrant(g.id);
                        setNotice(`Access to ${g.path || g.spaceName} revoked.`);
                        await load();
                      } catch (err: any) {
                        setError(err.message || "Could not revoke");
                      }
                    }}>
                      Revoke
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        <h2>Public links you have created</h2>
        {links.length === 0 ? (
          <p className="hint">You have no active public links.</p>
        ) : (
          <>
            <p className="hint" style={{ marginBottom: 10 }}>
              Anyone holding one of these URLs can open it. The URLs themselves are
              stored hashed and cannot be shown again — revoke and recreate if you
              have lost one.
            </p>
            <table className="table">
              <thead>
                <tr><th>Path</th><th>Type</th><th>Limits</th><th>Downloads</th><th>Created</th><th></th></tr>
              </thead>
              <tbody>
                {links.map((l) => (
                  <tr key={l.id}>
                    <td>{l.path || <span className="hint">whole space</span>}</td>
                    <td>
                      <span className="badge">{l.mode}</span>
                      {l.hasPassword && <span className="badge" style={{ marginLeft: 4 }}>password</span>}
                    </td>
                    <td className="hint">
                      {l.expiresAt ? `until ${formatDate(l.expiresAt)}` : "no expiry"}
                      {l.maxDownloads ? `, max ${l.maxDownloads}` : ""}
                    </td>
                    <td>{l.downloadCount}</td>
                    <td>{formatDate(l.createdAt)}</td>
                    <td style={{ textAlign: "right" }}>
                      <button className="btn sm danger" onClick={async () => {
                        try {
                          await api.deleteLink(l.id);
                          setNotice("Link revoked.");
                          await load();
                        } catch (err: any) {
                          setError(err.message || "Could not revoke");
                        }
                      }}>
                        Revoke
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </>
        )}
      </div>
    </div>
  );
}
