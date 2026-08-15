import { useCallback, useEffect, useState } from "react";
import { api, setCSRF, type User } from "./api";
import { Login } from "./components/Login";
import { Setup } from "./components/Setup";
import { AcceptInvite } from "./components/AcceptInvite";
import { PublicShare } from "./components/PublicShare";
import { Workspace } from "./components/Workspace";

type Route =
  | { kind: "app" }
  | { kind: "invite"; token: string }
  | { kind: "share"; token: string };

// Routing is deliberately hand-rolled. The app has three entry shapes and a
// router dependency would be more code than this.
function currentRoute(): Route {
  const p = window.location.pathname;
  if (p.startsWith("/invite/")) return { kind: "invite", token: p.slice("/invite/".length) };
  if (p.startsWith("/s/")) return { kind: "share", token: p.slice("/s/".length) };
  return { kind: "app" };
}

export function App() {
  const [route, setRoute] = useState<Route>(currentRoute);
  const [user, setUser] = useState<User | null>(null);
  const [needsSetup, setNeedsSetup] = useState(false);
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
    try {
      const me = await api.me();
      setCSRF(me.csrfToken);
      setUser(me.user);
    } catch {
      // Not signed in. Find out whether this is a fresh install, so a first-run
      // user sees a setup form rather than a login form they cannot satisfy.
      try {
        const status = await api.setupStatus();
        setNeedsSetup(status.needsSetup);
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

  const onAuthenticated = useCallback((u: User, csrf: string) => {
    setCSRF(csrf);
    setUser(u);
    setNeedsSetup(false);
    if (window.location.pathname !== "/") {
      window.history.replaceState(null, "", "/");
      setRoute({ kind: "app" });
    }
  }, []);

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

  if (route.kind === "invite" && !user) {
    return <AcceptInvite token={route.token} onAccepted={onAuthenticated} />;
  }

  if (!user) {
    return needsSetup ? (
      <Setup onReady={onAuthenticated} />
    ) : (
      <Login onSignedIn={onAuthenticated} />
    );
  }

  return <Workspace user={user} onSignOut={onSignOut} />;
}
