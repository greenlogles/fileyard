import { useEffect, useState } from "react";
import { api, formatDate, type Snapshot, type Space } from "../api";
import { colorForSpace, Icon } from "./Icon";

type Row =
  | { state: "loading" }
  | { state: "ok"; snapshots: Snapshot[] }
  | { state: "error"; message: string };

// The way into snapshots: every space whose attach entry turned them on, with
// what was actually found for it. Each space is asked separately, so one
// dataset that cannot be read shows its own reason and the rest still list.
export function SnapshotSpaces({
  spaces, onOpen,
}: {
  spaces: Space[];
  onOpen: (spaceId: string) => void;
}) {
  const withSnapshots = spaces.filter((s) => s.snapshots);
  const [rows, setRows] = useState<Record<string, Row>>({});
  const ids = withSnapshots.map((s) => s.id).join(",");

  useEffect(() => {
    let live = true;
    setRows(Object.fromEntries(withSnapshots.map((s) => [s.id, { state: "loading" } as Row])));
    for (const sp of withSnapshots) {
      api.listSnapshots(sp.id, "")
        .then((res) => {
          if (live) setRows((r) => ({ ...r, [sp.id]: { state: "ok", snapshots: res.snapshots ?? [] } }));
        })
        .catch((err: any) => {
          if (live) setRows((r) => ({ ...r, [sp.id]: { state: "error", message: err.message || "Could not list snapshots" } }));
        });
    }
    return () => { live = false; };
    // Keyed on the ids, not the array, which is a new object on every render.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ids]);

  return (
    <div className="content">
      <div className="page">
        <h1>Snapshots</h1>
        {withSnapshots.length === 0 ? (
          <div className="empty">
            <div className="big"><Icon name="versions" size={44} /></div>
            <p>None of your spaces has ZFS snapshot history.</p>
          </div>
        ) : (
          <>
            <p className="hint" style={{ marginBottom: 12 }}>
              Spaces whose folder is a ZFS dataset with snapshot history turned on. Open one to see it
              as it was at any snapshot, read-only.
            </p>
            <table className="table">
              <thead>
                <tr><th>Space</th><th>Snapshots</th><th>Newest</th><th>Oldest</th></tr>
              </thead>
              <tbody>
                {withSnapshots.map((sp) => {
                  const row = rows[sp.id] ?? { state: "loading" };
                  const list = row.state === "ok" ? row.snapshots : [];
                  const openable = row.state === "ok" && list.length > 0;
                  return (
                    <tr key={sp.id}>
                      <td>
                        {openable ? (
                          <div className="name-cell" role="button" tabIndex={0}
                            onClick={() => onOpen(sp.id)}
                            onKeyDown={(ev) => { if (ev.key === "Enter") onOpen(sp.id); }}>
                            <span className="space-dot" aria-hidden="true" style={{ background: colorForSpace(sp.id) }} />
                            <span className="label">{sp.name}</span>
                          </div>
                        ) : (
                          <div className="name-cell" style={{ cursor: "default" }}>
                            <span className="space-dot" aria-hidden="true" style={{ background: colorForSpace(sp.id) }} />
                            <span className="label">{sp.name}</span>
                          </div>
                        )}
                      </td>
                      {row.state === "loading" && <td colSpan={3}><span className="spin" /></td>}
                      {row.state === "error" && <td colSpan={3} style={{ color: "var(--warn)" }}>{row.message}</td>}
                      {row.state === "ok" && list.length === 0 && (
                        <td colSpan={3} className="hint">No snapshots of this dataset yet.</td>
                      )}
                      {row.state === "ok" && list.length > 0 && (
                        <>
                          <td>{list.length}</td>
                          <td>{formatDate(list[0].createdAt)}</td>
                          <td>{formatDate(list[list.length - 1].createdAt)}</td>
                        </>
                      )}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </>
        )}
      </div>
    </div>
  );
}
