import { Mark } from "./Mark";
import { useCallback, useEffect, useState } from "react";
import { api, formatBytes, readOnlyReason, type Grant, type Space, type StorageConfig, type User } from "../api";
import { Browser } from "./Browser";
import { StoragePicker } from "./StoragePicker";
import { TrashView } from "./TrashView";
import { SnapshotView } from "./SnapshotView";
import { SnapshotSpaces } from "./SnapshotSpaces";
import { SearchView } from "./SearchView";
import { AdminView } from "./AdminView";
import { SettingsView } from "./SettingsView";
import { SpaceSettings } from "./SpaceSettings";
import { Modal } from "./Modal";
import { Notifications } from "./Notifications";
import { colorForSpace, Icon } from "./Icon";

type View =
  | { kind: "files"; spaceId: string; path: string }
  | { kind: "trash"; spaceId: string }
  | { kind: "snapshots"; spaceId: string; snapshot: string; path: string }
  | { kind: "snapshot-spaces" }
  | { kind: "search"; query: string }
  | { kind: "settings" }
  | { kind: "admin" };

type StorageSummary = Awaited<ReturnType<typeof api.meQuota>>;

function viewFromLocation(): View | null {
  const parts = window.location.pathname.split("/").filter(Boolean);
  if (parts[0] === "spaces" && parts[1]) {
    const spaceId = decodeURIComponent(parts[1]);
    if (parts[2] === "trash") return { kind: "trash", spaceId };
    if (parts[2] === "snapshots") {
      const q = new URLSearchParams(window.location.search);
      return { kind: "snapshots", spaceId, snapshot: q.get("snapshot") || "", path: q.get("path") || "" };
    }
    return { kind: "files", spaceId, path: new URLSearchParams(window.location.search).get("path") || "" };
  }
  if (parts[0] === "snapshots") return { kind: "snapshot-spaces" };
  if (parts[0] === "search") return { kind: "search", query: new URLSearchParams(window.location.search).get("q") || "" };
  if (parts[0] === "settings") return { kind: "settings" };
  if (parts[0] === "admin") return { kind: "admin" };
  return null;
}

function viewURL(view: View): string {
  if (view.kind === "files") {
    const query = view.path ? `?path=${encodeURIComponent(view.path)}` : "";
    return `/spaces/${encodeURIComponent(view.spaceId)}/files${query}`;
  }
  if (view.kind === "trash") return `/spaces/${encodeURIComponent(view.spaceId)}/trash`;
  if (view.kind === "snapshots") {
    const q = new URLSearchParams();
    if (view.snapshot) q.set("snapshot", view.snapshot);
    if (view.path) q.set("path", view.path);
    const query = q.toString();
    return `/spaces/${encodeURIComponent(view.spaceId)}/snapshots${query ? `?${query}` : ""}`;
  }
  if (view.kind === "snapshot-spaces") return "/snapshots";
  if (view.kind === "search") return `/search?q=${encodeURIComponent(view.query)}`;
  return view.kind === "settings" ? "/settings" : "/admin";
}

export function Workspace({ user, onSignOut }: { user: User; onSignOut: () => void }) {
  const [spaces, setSpaces] = useState<Space[]>([]);
  const [grants, setGrants] = useState<Grant[]>([]);
  const [view, setView] = useState<View | null>(viewFromLocation);
  const [error, setError] = useState("");
  const [newSpaceOpen, setNewSpaceOpen] = useState(false);
  const [newSpaceName, setNewSpaceName] = useState("");
  const [newSpaceSlug, setNewSpaceSlug] = useState("");
  const [newSpaceStorage, setNewSpaceStorage] = useState<StorageConfig | null>(null);
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [spaceSettingsFor, setSpaceSettingsFor] = useState<Space | null>(null);
  const [storage, setStorage] = useState<StorageSummary | null>(null);
  const [sharedExpanded, setSharedExpanded] = useState(true);
  const [accountMenuOpen, setAccountMenuOpen] = useState(false);

  const loadStorage = useCallback(() => {
    api.meQuota().then(setStorage).catch(() => setStorage(null));
  }, []);

  const loadSpaces = useCallback(async () => {
    try {
      const [s, g] = await Promise.all([api.listSpaces(), api.sharedWithMe()]);
      const list = s.spaces ?? [];
      setSpaces(list);
      setGrants(g.grants ?? []);
      setView((current) => {
        if (current) return current;
        const initial: View | null = list.length ? { kind: "files", spaceId: list[0].id, path: "" } : null;
        if (initial) window.history.replaceState(null, "", viewURL(initial));
        return initial;
      });
    } catch (err: any) {
      setError(err.message || "Could not load your spaces");
    }
  }, []);

  useEffect(() => {
    void loadSpaces();
    loadStorage();
    const timer = window.setInterval(loadStorage, 60_000);
    return () => window.clearInterval(timer);
  }, [loadSpaces, loadStorage]);

  useEffect(() => {
    const restore = () => setView(viewFromLocation());
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, []);

  useEffect(() => {
    if (!sidebarOpen) return;
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape") setSidebarOpen(false);
    };
    window.addEventListener("keydown", closeOnEscape);
    return () => window.removeEventListener("keydown", closeOnEscape);
  }, [sidebarOpen]);

  useEffect(() => {
    if (!accountMenuOpen) return;
    const closeOnOutside = (ev: MouseEvent) => {
      if (!(ev.target as Element).closest("[data-account-menu]")) setAccountMenuOpen(false);
    };
    const closeOnEscape = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") setAccountMenuOpen(false);
    };
    document.addEventListener("mousedown", closeOnOutside);
    window.addEventListener("keydown", closeOnEscape);
    return () => {
      document.removeEventListener("mousedown", closeOnOutside);
      window.removeEventListener("keydown", closeOnEscape);
    };
  }, [accountMenuOpen]);

  async function createSpace() {
    const name = newSpaceName.trim();
    if (!name) return;
    try {
      const sp = await api.createSpace(name, newSpaceStorage ?? undefined, newSpaceSlug.trim());
      setNewSpaceOpen(false);
      setNewSpaceName("");
      setNewSpaceSlug("");
      setNewSpaceStorage(null);
      await loadSpaces();
      go({ kind: "files", spaceId: sp.id, path: "" });
    } catch (err: any) {
      setError(err.message || "Could not create the space");
    }
  }

  // replace is for a redirect the user did not ask for, so that Back does not
  // land on a page that immediately sends them forward again.
  function go(v: View, replace = false) {
    if (replace) window.history.replaceState(null, "", viewURL(v));
    else window.history.pushState(null, "", viewURL(v));
    setView(v);
    setSidebarOpen(false);
  }

  const activeSpaceId = view && "spaceId" in view ? view.spaceId : "";

  return (
    <div className="app">
      <aside id="primary-navigation" className={`sidebar${sidebarOpen ? " open" : ""}`}>
        <div className="sidebar-header">
          <span className="brand-mark"><Mark size={26} /></span>
          <span className="grow">FileYard</span>
        </div>

        <div className="sidebar-section">
          <div className="sidebar-label">Files</div>
          <button className={`nav-item${view?.kind === "search" ? " active" : ""}`}
            onClick={() => document.querySelector<HTMLInputElement>(".global-search")?.focus()}>
            <Icon name="search" />
            <span className="grow">Search</span>
          </button>
        </div>

        <div className="sidebar-section">
          <div className="sidebar-label">Spaces</div>
          {spaces.map((sp) => (
            <div key={sp.id} className="nav-row">
              <button
                className={`nav-item${view?.kind === "files" && activeSpaceId === sp.id ? " active" : ""}`}
                onClick={() => go({ kind: "files", spaceId: sp.id, path: "" })}
              >
                <span className="space-dot" aria-hidden="true" style={{ background: colorForSpace(sp.id) }} />
                <span className="grow">{sp.name}</span>
                {sp.readOnly && (
                  <span title={readOnlyReason(sp)} aria-label="read-only" style={{ display: "inline-flex", opacity: 0.6 }}>
                    <Icon name="lock" size={14} />
                  </span>
                )}
              </button>
              <button
                className="nav-gear"
                title={`Members and settings for ${sp.name}`}
                aria-label={`Settings for ${sp.name}`}
                onClick={(e) => { e.stopPropagation(); setSpaceSettingsFor(sp); }}
              >
                <Icon name="settings" size={17} />
              </button>
            </div>
          ))}
          <button className="nav-item" onClick={() => setNewSpaceOpen(true)}>
            <Icon name="plus" />
            <span className="grow">New space</span>
          </button>
        </div>

        {grants.length > 0 && (
          <div className="sidebar-section">
            <button
              className="sidebar-label toggle"
              aria-expanded={sharedExpanded}
              onClick={() => setSharedExpanded((v) => !v)}
            >
              <span className="grow">Shared with me</span>
              <span className="chev" aria-hidden="true">▸</span>
              <span className="hint">{grants.length}</span>
            </button>
            {sharedExpanded && grants.map((g) => (
              <button
                key={g.id}
                className="nav-item"
                onClick={() => go({ kind: "files", spaceId: g.spaceId, path: g.path })}
                title={`${g.path || g.spaceName} — shared by ${g.userName || g.createdByEmail} (${g.role})`}
              >
                <Icon name="folder" />
                <span className="grow">{g.path.split("/").pop() || g.spaceName}</span>
              </button>
            ))}
          </div>
        )}

        {(activeSpaceId || spaces.some((s) => s.snapshots)) && (
          <div className="sidebar-section">
            <div className="sidebar-label">More</div>
            {spaces.some((s) => s.snapshots) && (
              <button
                className={`nav-item${view?.kind === "snapshots" || view?.kind === "snapshot-spaces" ? " active" : ""}`}
                onClick={() => go({ kind: "snapshot-spaces" })}
              >
                <Icon name="versions" />
                <span className="grow">Snapshots</span>
              </button>
            )}
            {activeSpaceId && (
              <button
                className={`nav-item${view?.kind === "trash" ? " active" : ""}`}
                onClick={() => go({ kind: "trash", spaceId: activeSpaceId })}
              >
                <Icon name="trash" />
                <span className="grow">Trash</span>
              </button>
            )}
          </div>
        )}

        <div className="spacer" />
        {storage && (storage.quotaBytes > 0 || storage.freeBytes > 0 || storage.usageBytes > 0) && (
          <StorageUsage storage={storage} />
        )}
        <div className="sidebar-section">
          <div className="dropdown account-menu-wrap" data-account-menu>
            <button className="account-summary"
              onClick={() => setAccountMenuOpen((v) => !v)}
              aria-haspopup="menu" aria-expanded={accountMenuOpen}
            >
              <span className="avatar" aria-hidden="true">{(user.displayName || user.email).slice(0, 1).toUpperCase()}</span>
              <span className="grow" title={user.email}>{user.displayName || user.email}</span>
              <Icon name="more" size={16} />
            </button>
            {accountMenuOpen && (
              <div className="dropdown-menu" role="menu">
                <button role="menuitem" onClick={() => { setAccountMenuOpen(false); go({ kind: "settings" }); }}>
                  <Icon name="account" size={17} /> Settings &amp; sharing
                </button>
                {user.isAdmin && (
                  <button role="menuitem" onClick={() => { setAccountMenuOpen(false); go({ kind: "admin" }); }}>
                    <Icon name="admin" size={17} /> Administration
                  </button>
                )}
                <hr />
                <button role="menuitem" className="danger" onClick={onSignOut}>
                  <Icon name="signout" size={17} /> Sign out
                </button>
              </div>
            )}
          </div>
        </div>
      </aside>
      {sidebarOpen && (
        <button className="sidebar-backdrop" aria-label="Close navigation"
          onClick={() => setSidebarOpen(false)} />
      )}

      <main className="main">
        <div className="toolbar">
          <button className="icon-btn menu-btn" onClick={() => setSidebarOpen((v) => !v)}
            aria-label={sidebarOpen ? "Close navigation" : "Open navigation"}
            aria-controls="primary-navigation" aria-expanded={sidebarOpen}><Icon name="menu" /></button>
          <div className="search-shell">
            <Icon name="search" size={19} />
            <input
            className="global-search"
            placeholder="Search files and folders"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && search.trim()) go({ kind: "search", query: search.trim() });
              if (e.key === "Escape") setSearch("");
            }}
            />
          </div>
          <div className="spacer" />
          <Notifications
            onOpenTarget={(spaceId, path) => go({ kind: "files", spaceId, path })}
          />
        </div>

        {error && <div className="banner error">{error}</div>}

        {!view && (
          <div className="empty">
            <div className="big"><Icon name="folder" size={44} /></div>
            <p>Create a space to get started.</p>
          </div>
        )}

        {view?.kind === "files" && (
          <Browser
            key={view.spaceId}
            space={spaces.find((s) => s.id === view.spaceId) ?? null}
            spaceId={view.spaceId}
            path={view.path}
            onNavigate={(p) => go({ kind: "files", spaceId: view.spaceId, path: p })}
            onOpenSnapshots={(p) => go({ kind: "snapshots", spaceId: view.spaceId, snapshot: "", path: p })}
          />
        )}
        {view?.kind === "snapshots" && (
          <SnapshotView
            key={view.spaceId}
            space={spaces.find((s) => s.id === view.spaceId) ?? null}
            spaceId={view.spaceId}
            snapshot={view.snapshot}
            path={view.path}
            onNavigate={(snap, p, replace) => go({ kind: "snapshots", spaceId: view.spaceId, snapshot: snap, path: p }, replace)}
            onOpenLive={(p) => go({ kind: "files", spaceId: view.spaceId, path: p })}
            onBack={() => go({ kind: "snapshot-spaces" })}
          />
        )}
        {view?.kind === "snapshot-spaces" && (
          <SnapshotSpaces
            spaces={spaces}
            onOpen={(spaceId) => go({ kind: "snapshots", spaceId, snapshot: "", path: "" })}
          />
        )}
        {view?.kind === "trash" && (
          <TrashView spaceId={view.spaceId} onRestored={() => go({ kind: "files", spaceId: view.spaceId, path: "" })} />
        )}
        {view?.kind === "search" && (
          <SearchView
            query={view.query}
            onOpen={(spaceId, path) => go({ kind: "files", spaceId, path })}
          />
        )}
        {view?.kind === "settings" && <SettingsView user={user} onSignOut={onSignOut} />}
        {view?.kind === "admin" && <AdminView />}
      </main>

      {spaceSettingsFor && (
        <SpaceSettings
          space={spaceSettingsFor}
          currentUserId={user.id}
          onClose={() => setSpaceSettingsFor(null)}
          onChanged={loadSpaces}
          onDeleted={() => {
            setSpaceSettingsFor(null);
            setView(null);
            void loadSpaces();
          }}
        />
      )}

      {newSpaceOpen && (
        <Modal
          title="New space"
          subtitle="A space is a separate folder tree you can share with other people."
          onClose={() => setNewSpaceOpen(false)}
          onConfirm={createSpace}
          confirmLabel="Create"
        >
          <div className="field">
            <label htmlFor="spacename">Name</label>
            <input
              id="spacename"
              className="input"
              autoFocus
              value={newSpaceName}
              onChange={(e) => setNewSpaceName(e.target.value)}
              placeholder="Family Photos"
            />
            <span className="hint">
              The folder on disk is named after this, so keep it recognisable when browsing /data.
            </span>
          </div>

          <details>
            <summary style={{ cursor: "pointer", fontSize: 13 }}>Advanced</summary>
            <div className="field" style={{ marginTop: 10 }}>
              <label htmlFor="spaceslug">Folder name on disk</label>
              <input
                id="spaceslug"
                className="input"
                value={newSpaceSlug}
                onChange={(e) => setNewSpaceSlug(e.target.value)}
                placeholder="family-photos"
                autoCapitalize="none"
                spellCheck={false}
              />
              <span className="hint">
                Optional. Lowercase letters, digits and hyphens. Left empty it is made from the name.
                It cannot be changed later, and a folder already at this name is adopted with its files.
              </span>
            </div>
          </details>

          {/* Only an admin sees this: it takes credentials the server will
              store and use, which is not an ordinary member's decision. The
              server enforces the same rule. */}
          {user.isAdmin && (
            <StoragePicker value={newSpaceStorage} onChange={setNewSpaceStorage} />
          )}
        </Modal>
      )}
    </div>
  );
}

function StorageUsage({ storage }: { storage: StorageSummary }) {
  const quota = storage.quotaBytes > 0;
  const used = storage.usageBytes;
  const total = quota ? storage.quotaBytes : storage.usageBytes + storage.freeBytes;
  const percent = total > 0 ? Math.min(100, Math.max(0, used / total * 100)) : 0;
  return (
    <div className="storage-summary" title={quota ? "Your account quota" : "FileYard usage and writable capacity"}>
      <div className="storage-summary-row">
        <span>Your storage</span>
        <span>{Math.round(percent)}%</span>
      </div>
      <div className="storage-meter" role="progressbar" aria-label="Storage used"
        aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(percent)}>
        <span style={{ width: `${percent}%` }} />
      </div>
      <div className="storage-summary-detail">
        {formatBytes(used)} of {formatBytes(total)} used
      </div>
      <div className="storage-summary-detail">
        {formatBytes(storage.liveBytes)} files · {formatBytes(storage.trashBytes)} trash · {formatBytes(storage.versionBytes)} versions
      </div>
      {!quota && <div className="storage-summary-detail">{formatBytes(storage.freeBytes)} can still be stored here</div>}
    </div>
  );
}
