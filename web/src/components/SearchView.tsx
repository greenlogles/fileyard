import { useEffect, useState } from "react";
import { api, formatBytes, formatDate, parentPath, type SearchHit } from "../api";
import { Icon } from "./Icon";

export function SearchView({
  query, onOpen,
}: {
  query: string;
  onOpen: (spaceId: string, path: string) => void;
}) {
  const [hits, setHits] = useState<SearchHit[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [contentSearched, setContentSearched] = useState(false);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    api.search(query)
      .then((res) => {
        if (!cancelled) { setHits(res.hits ?? []); setContentSearched(!!res.contentSearched); setError(""); }
      })
      .catch((err) => { if (!cancelled) setError(err.message || "Search failed"); })
      .finally(() => { if (!cancelled) setLoading(false); });
    return () => { cancelled = true; };
  }, [query]);

  return (
    <div className="content">
      <div className="page">
        <h1>Results for &ldquo;{query}&rdquo;</h1>
        {error && <div className="banner error">{error}</div>}

        {loading ? (
          <span className="spin" />
        ) : hits.length === 0 ? (
          <div className="empty">
            <div className="big"><Icon name="search" size={44} /></div>
            <p>Nothing matched.</p>
            <p className="hint">
              {contentSearched
                ? "Search covers file and folder names and the text inside indexed documents."
                : "Search covers file and folder names, not the contents of documents."}
            </p>
          </div>
        ) : (
          <table className="table">
            <thead>
              <tr><th>Name</th><th>Location</th><th>Size</th><th>Modified</th></tr>
            </thead>
            <tbody>
              {hits.map((h) => (
                <tr key={`${h.spaceId}:${h.path}`} style={{ cursor: "pointer" }}
                  onClick={() => onOpen(h.spaceId, h.isDir ? h.path : parentPath(h.path))}>
                  <td><span className="name-cell"><Icon name={h.isDir ? "folder" : "file"} size={19} /><span>{h.name}</span>
                    {h.contentMatch && <span className="hint" style={{ marginLeft: 8 }}>matched in contents</span>}
                  </span></td>
                  <td style={{ color: "var(--text-muted)" }}>{h.spaceName} / {parentPath(h.path) || "."}</td>
                  <td>{h.isDir ? "—" : formatBytes(h.size)}</td>
                  <td>{formatDate(h.modTime)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}
