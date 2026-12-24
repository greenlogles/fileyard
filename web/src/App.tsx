import { useCallback, useEffect, useState } from "react";
import { api, isOAuthReturn, setCSRF, type PasskeySupport, type SignedIn, type User } from "./api";
import { passkeyProblem } from "./passkey";
import { Login } from "./components/Login";
import { Setup } from "./components/Setup";
import { AcceptInvite } from "./components/AcceptInvite";
import { ForgotPassword } from "./components/ForgotPassword";
import { ResetPassword } from "./components/ResetPassword";
import { VerifyEmail } from "./components/VerifyEmail";
import { ChangePasswordRequired } from "./components/ChangePasswordRequired";
import { PasskeyOffer } from "./components/PasskeyOffer";
import { PublicShare } from "./components/PublicShare";
import { Workspace } from "./components/Workspace";
import { ReauthPrompt } from "./components/ReauthPrompt";

type Route =
  | { kind: "app" }
  | { kind: "invite"; token: string }
  | { kind: "reset"; token: string }
  | { kind: "verify"; token: string }
  | { kind: "share"; token: string };

// Routing is deliberately hand-rolled. The app has three entry shapes and a
// router dependency would be more code than this.
function currentRoute(): Route {
  const p = window.location.pathname;
  if (p.startsWith("/invite/")) return { kind: "invite", token: p.slice("/invite/".length) };
  if (p.startsWith("/reset-password/")) return { kind: "reset", token: p.slice("/reset-password/".length) };
  if (p.startsWith("/verify-email/")) return { kind: "verify", token: p.slice("/verify-email/".length) };
  if (p.startsWith("/s/")) return { kind: "share", token: p.slice("/s/".length) };
  return { kind: "app" };
}

// Warns when the browser reached this server on a different address than the
// one it is configured with, because invite and share links are built from the
// configured address and will point somewhere else.
//
// Dismissal is keyed by the message, so a genuinely new mismatch warns again
// rather than staying hidden behind an old dismissal.
function OriginBanner({ hint }: { hint: string }) {
  const key = "fileyard.dismissedOriginHint";
  const [dismissed, setDismissed] = useState(() => localStorage.getItem(key) || "");

  if (!hint || dismissed === hint) return null;

  return (
    <div className="banner warn" style={{
      margin: 0, borderRadius: 0, display: "flex", gap: 10,
      alignItems: "center", justifyContent: "space-between",
    }}>
      <span>{hint}</span>
      <button
        className="btn sm ghost"
        onClick={() => { localStorage.setItem(key, hint); setDismissed(hint); }}
      >
        Dismiss
      </button>
    </div>
  );
}

export function App() {
  const [route, setRoute] = useState<Route>(currentRoute);
  const [user, setUser] = useState<User | null>(null);
  const [needsSetup, setNeedsSetup] = useState(false);
  const [setupEnabled, setSetupEnabled] = useState(false);
  const [originHint, setOriginHint] = useState("");
  const [sso, setSso] = useState<{ enabled: boolean; name?: string } | undefined>(undefined);
  const [passkeys, setPasskeys] = useState<PasskeySupport>();
  const [offerPasskey, setOfferPasskey] = useState(false);
  const [mailEnabled, setMailEnabled] = useState(false);
  const [forgot, setForgot] = useState(false);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    const onPop = () => setRoute(currentRoute());
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  const bootstrap = useCallback(async () => {
    // A public share page must render for someone with no account at all, so it
    // never waits on the session probe.
    if (route.kind === "share") {
      setLoading(false);
      return;
    }
    // Unauthenticated and cheap. Fetched even when signed in, because the
    // address mismatch it reports matters most to an admin creating invite
    // links -- which is a signed-in action.
    api.setupStatus()
      .then((st) => { setOriginHint(st.originHint || ""); setSso(st.sso); setPasskeys(st.passkeys); setMailEnabled(!!st.mailEnabled); })
      .catch(() => setOriginHint(""));

    try {
      const me = await api.me();
      setCSRF(me.csrfToken);
      setUser(me.user);
      const oauthReturn = new URLSearchParams(window.location.search).get("oauth_return");
      // The authorize pages send a must-change account back here, so
      // following the return now would loop until the password is changed.
      if (!me.user.mustChangePassword && isOAuthReturn(oauthReturn)) {
        window.location.replace(oauthReturn);
        return;
      }
    } catch {
      // Not signed in. Find out whether this is a fresh install, so a first-run
      // user sees a setup form rather than a login form they cannot satisfy.
      try {
        const status = await api.setupStatus();
        setNeedsSetup(status.needsSetup);
        setSetupEnabled(status.setupEnabled);
      } catch {
        setNeedsSetup(false);
      }
      setUser(null);
    } finally {
      setLoading(false);
    }
  }, [route.kind]);

  useEffect(() => {
    void bootstrap();
  }, [bootstrap]);

  // Where a completed sign-in goes on to.
  const proceed = useCallback((u: User) => {
    setOfferPasskey(false);
    const oauthReturn = new URLSearchParams(window.location.search).get("oauth_return");
    if (!u.mustChangePassword && isOAuthReturn(oauthReturn)) {
      window.location.replace(oauthReturn);
      return;
    }
    // Preserve an internal workspace URL entered before authentication so a
    // refresh or shared bookmark returns to the same space/folder. Invite
    // and email confirmation are the exception: those one-time routes should
    // not linger.
    if (window.location.pathname.startsWith("/invite/") ||
        window.location.pathname.startsWith("/verify-email/")) {
      window.history.replaceState(null, "", "/");
      setRoute({ kind: "app" });
    }
  }, []);

  const onAuthenticated = useCallback((s: SignedIn) => {
    setCSRF(s.csrfToken);
    setUser(s.user);
    setNeedsSetup(false);
    if (!passkeyProblem(s.offerPasskey)) setOfferPasskey(true);
    else proceed(s.user);
  }, [proceed]);

  const onSignOut = useCallback(async () => {
    try {
      await api.logout();
    } finally {
      setUser(null);
      setCSRF("");
    }
  }, []);

  if (route.kind === "share") return <PublicShare token={route.token} />;

  if (loading) {
    return (
      <div className="auth-page">
        <span className="spin" />
      </div>
    );
  }

  if (user && offerPasskey) {
    return (
      <>
        <PasskeyOffer user={user} onDone={() => proceed(user)} />
        <ReauthPrompt sso={sso} />
      </>
    );
  }

  if (route.kind === "reset") {
    return (
      <ResetPassword token={route.token} onDone={() => {
        window.history.replaceState(null, "", "/");
        setRoute({ kind: "app" });
      }} />
    );
  }

  if (route.kind === "verify") {
    return <VerifyEmail token={route.token} onVerified={onAuthenticated} />;
  }

  if (route.kind === "invite" && !user) {
    return <AcceptInvite token={route.token} onAccepted={onAuthenticated} />;
  }

  if (!user) {
    return (
      <div className="app-shell">
        <OriginBanner hint={originHint} />
        {needsSetup
          ? <Setup onReady={onAuthenticated} enabled={setupEnabled} />
          : forgot
            ? <ForgotPassword mailEnabled={mailEnabled} onBack={() => setForgot(false)} />
            : <Login onSignedIn={onAuthenticated} sso={sso} passkeys={passkeys} onForgot={() => setForgot(true)} />}
      </div>
    );
  }

  if (user.mustChangePassword) {
    return <ChangePasswordRequired email={user.email} onSignedOut={onSignOut} />;
  }

  return (
    <div className="app-shell">
      <OriginBanner hint={originHint} />
      <Workspace user={user} onSignOut={onSignOut} />
      <ReauthPrompt sso={sso} />
    </div>
  );
}
