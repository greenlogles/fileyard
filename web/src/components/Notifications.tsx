import { useCallback, useEffect, useRef, useState } from "react";
import { api, formatDate, type Notification } from "../api";
import { Icon } from "./Icon";

// Unread count is polled rather than pushed. SSE would be instant and cheaper,
// but long-lived connections are exactly what homelab reverse-proxy defaults
// buffer and break; at these user counts a 60s poll costs nothing.
const POLL_MS = 60_000;

function describe(n: Notification): string {
  const who = n.actorName || "Someone";
  const where = n.path || n.spaceName || "a folder";
  switch (n.kind) {
    case "share_grant":
      return `${who} shared "${where}" with you`;
    case "share_space":
      return `${who} gave you ${n.detail} access to "${n.spaceName}"`;
    case "drop_upload":
      return `Someone uploaded "${n.detail}" to "${where}"`;
    case "space_owner":
      return `${who} made you the owner of "${n.spaceName}"`;
    case "backup_failed":
      return n.detail || "A backup did not complete";
    case "backup_silent":
      return n.detail || "A backup stored here has gone quiet";
    case "update_available":
      return n.detail || "A new FileYard version is out";
    case "disk_low":
      return n.detail || "The server is running out of disk space";
    case "restore_done":
      return n.detail || "A restore has ended";
    case "invite_accepted":
      return `${who} accepted your invitation`;
    default:
      return n.detail || "Something happened";
  }
}

export function Notifications({
  onOpenTarget,
}: {
  onOpenTarget: (spaceId: string, path: string) => void;
}) {
  const [items, setItems] = useState<Notification[]>([]);
  const [unread, setUnread] = useState(0);
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);

  const poll = useCallback(async () => {
    try {
      const res = await api.unreadCount();
      setUnread(res.unread);
    } catch {
      // A failed poll is not worth surfacing; the next one will retry.
    }
  }, []);

  useEffect(() => {
    void poll();
    const t = setInterval(poll, POLL_MS);
    // Check immediately when the tab regains focus, so returning to a
    // backgrounded tab does not show a stale count for up to a minute.
    const onFocus = () => void poll();
    window.addEventListener("focus", onFocus);
    return () => {
      clearInterval(t);
      window.removeEventListener("focus", onFocus);
    };
  }, [poll]);

  useEffect(() => {
    if (!open) return;
    const onClick = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setOpen(false); };
    document.addEventListener("mousedown", onClick);
    window.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onClick);
      window.removeEventListener("keydown", onKey);
    };
  }, [open]);

  async function toggle() {
    const next = !open;
    setOpen(next);
    if (!next) return;
    try {
      const res = await api.listNotifications();
      setItems(res.notifications ?? []);
      setUnread(res.unread);
    } catch {
      setItems([]);
    }
  }

  async function markAll() {
    try {
      await api.markNotificationsRead();
      setUnread(0);
      setItems((prev) => prev.map((n) => ({ ...n, readAt: n.readAt ?? new Date().toISOString() })));
    } catch {
      /* ignore */
    }
  }

  async function openItem(n: Notification) {
    if (!n.readAt) {
      try {
        await api.markNotificationsRead(n.id);
        setUnread((u) => Math.max(0, u - 1));
      } catch { /* ignore */ }
    }
    if (n.spaceId) {
      onOpenTarget(n.spaceId, n.path || "");
      setOpen(false);
    }
  }

  return (
    <div className="notif" ref={ref}>
      <button className="btn ghost sm notif-bell" onClick={toggle}
        aria-label={unread ? `${unread} unread notifications` : "Notifications"}>
        <Icon name="bell" size={19} />
        {unread > 0 && <span className="notif-badge">{unread > 99 ? "99+" : unread}</span>}
      </button>

      {open && (
        <div className="notif-panel">
          <div className="notif-head">
            <span style={{ flex: 1, fontWeight: 600 }}>Notifications</span>
            {unread > 0 && (
              <button className="btn sm ghost" onClick={markAll}>Mark all read</button>
            )}
          </div>

          {items.length === 0 ? (
            <div className="notif-empty">Nothing yet.</div>
          ) : (
            items.map((n) => (
              <button
                key={n.id}
                className={`notif-item${n.readAt ? "" : " unread"}`}
                onClick={() => openItem(n)}
              >
                <div>{describe(n)}</div>
                <div className="hint">{formatDate(n.createdAt)}</div>
              </button>
            ))
          )}
        </div>
      )}
    </div>
  );
}
