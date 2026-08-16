import { useCallback, useEffect, useState } from "react";
import { api, type Grant, type Space, type StorageConfig, type User } from "../api";
import { Browser } from "./Browser";
import { StoragePicker } from "./StoragePicker";
import { TrashView } from "./TrashView";
import { SearchView } from "./SearchView";
import { AdminView } from "./AdminView";
import { SettingsView } from "./SettingsView";
import { SpaceSettings } from "./SpaceSettings";
import { Modal } from "./Modal";
import { Notifications } from "./Notifications";

type View =
  | { kind: "files"; spaceId: string; path: string }
  | { kind: "trash"; spaceId: string }
  | { kind: "search"; query: string }
  | { kind: "settings" }
  | { kind: "admin" };

export function Workspace({ user, onSignOut }: { user: User; onSignOut: () => void }) {
  const [spaces, setSpaces] = useState<Space[]>([]);
  const [grants, setGrants] = useState<Grant[]>([]);
  const [view, setView] = useState<View | null>(null);
  const [error, setError] = useState("");
  const [newSpaceOpen, setNewSpaceOpen] = useState(false);
  const [newSpaceName, setNewSpaceName] = useState("");
  const [newSpaceStorage, setNewSpaceStorage] = useState<StorageConfig | null>(null);
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [spaceSettingsFor, setSpaceSettingsFor] = useState<Space | null>(null);

  const loadSpaces = useCallback(async () => {
    try {
      const [s, g] = await Promise.all([api.listSpaces(), api.sharedWithMe()]);
      const list = s.spaces ?? [];
      setSpaces(list);
      setGrants(g.grants ?? []);
      setView((current) => {
        if (current) return current;
        return list.length ? { kind: "files", spaceId: list[0].id, path: "" } : null;
      });
    } catch (err: any) {
      setError(err.message || "Could not load your spaces");
    }
  }, []);

  useEffect(() => {
    void loadSpaces();
  }, [loadSpaces]);

  async function createSpace() {
    const name = newSpaceName.trim();
    if (!name) return;
    try {
      const sp = await api.createSpace(name, newSpaceStorage ?? undefined);
      setNewSpaceOpen(false);
      setNewSpaceName("");
      setNewSpaceStorage(null);
      await loadSpaces();
      setView({ kind: "files", spaceId: sp.id, path: "" });
    } catch (err: any) {
      setError(err.message || "Could not create the space");
    }
  }

  function go(v: View) {
    setView(v);
    setSidebarOpen(false);
  }

  const activeSpaceId = view && "spaceId" in view ? view.spaceId : "";

  return (
    <div className="app">
      <aside className={`sidebar${sidebarOpen ? " open" : ""}`}>
        <div className="sidebar-header">
          <span>&#127968;</span>
          <span className="grow">Dormer</span>
        </div>

        <div className="sidebar-section">
          <div className="sidebar-label">Spaces</div>
          {spaces.map((sp) => (
            <div key={sp.id} className="nav-row">
              <button
                className={`nav-item${view?.kind === "files" && activeSpaceId === sp.id ? " active" : ""}`}
                onClick={() => go({ kind: "files", spaceId: sp.id, path: "" })}
              >
                <span>{sp.isPersonal ? "\u{1F4C1}" : "\u{1F465}"}</span>
                <span className="grow">{sp.name}</span>
              </button>
              <button
                className="nav-gear"
                title={`Members and settings for ${sp.name}`}
                aria-label={`Settings for ${sp.name}`}
                onClick={(e) => { e.stopPropagation(); setSpaceSettingsFor(sp); }}
              >
                &#9881;
              </button>
            </div>
          ))}
          <button className="nav-item" onClick={() => setNewSpaceOpen(true)}>
            <span>+</span>
            <span className="grow">New space</span>
          </button>
        </div>

        {grants.length > 0 && (
          <div className="sidebar-section">
            <div className="sidebar-label">Shared with me</div>
            {grants.map((g) => (
              <button
                key={g.id}
                className="nav-item"
                onClick={() => go({ kind: "files", spaceId: g.spaceId, path: g.path })}
                title={`${g.path || g.spaceName} — shared by ${g.userName || g.createdByEmail} (${g.role})`}
              >
                <span>&#128194;</span>
                <span className="grow">{g.path.split("/").pop() || g.spaceName}</span>
              </button>
            ))}
          </div>
        )}

        <div className="sidebar-section">
          <div className="sidebar-label">More</div>
          {activeSpaceId && (
            <button
              className={`nav-item${view?.kind === "trash" ? " active" : ""}`}
              onClick={() => go({ kind: "trash", spaceId: activeSpaceId })}
            >
              <span>&#128465;</span>
              <span className="grow">Trash</span>
            </button>
          )}
          <button
            className={`nav-item${view?.kind === "settings" ? " active" : ""}`}
            onClick={() => go({ kind: "settings" })}
          >
            <span>&#128100;</span>
            <span className="grow">Settings &amp; sharing</span>
          </button>
          {user.isAdmin && (
            <button
              className={`nav-item${view?.kind === "admin" ? " active" : ""}`}
              onClick={() => go({ kind: "admin" })}
            >
              <span>&#9881;</span>
              <span className="grow">Administration</span>
            </button>
          )}
        </div>

        <div className="spacer" />
        <div className="sidebar-section">
          <div className="nav-item" style={{ cursor: "default" }}>
            <span>&#128100;</span>
            <span className="grow" title={user.email}>{user.displayName || user.email}</span>
          </div>
          <button className="nav-item" onClick={onSignOut}>
            <span>&#8617;</span>
            <span className="grow">Sign out</span>
          </button>
        </div>
      </aside>

      <main className="main">
        <div className="toolbar">
          <button className="btn ghost sm menu-btn" onClick={() => setSidebarOpen((v) => !v)}
            aria-label="Menu">&#9776;</button>
          <input
            className="input"
            style={{ flex: 1, maxWidth: 380 }}
            placeholder="Search files by name..."
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && search.trim()) go({ kind: "search", query: search.trim() });
              if (e.key === "Escape") setSearch("");
            }}
          />
          <div className="spacer" />
          <Notifications
            onOpenTarget={(spaceId, path) => go({ kind: "files", spaceId, path })}
          />
        </div>

        {error && <div className="banner error">{error}</div>}

        {!view && (
          <div className="empty">
            <div className="big">&#128193;</div>
            <p>Create a space to get started.</p>
          </div>
        )}

        {view?.kind === "files" && (
          <Browser
            key={view.spaceId}
            space={spaces.find((s) => s.id === view.spaceId) ?? null}
            spaceId={view.spaceId}
            path={view.path}
            onNavigate={(p) => setView({ kind: "files", spaceId: view.spaceId, path: p })}
          />
        )}
        {view?.kind === "trash" && (
          <TrashView spaceId={view.spaceId} onRestored={() => go({ kind: "files", spaceId: view.spaceId, path: "" })} />
        )}
        {view?.kind === "search" && (
          <SearchView
            query={view.query}
            onOpen={(spaceId, path) => setView({ kind: "files", spaceId, path })}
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
