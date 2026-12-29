import { useCallback, useEffect, useRef, useState } from "react";
import { api, formatBytes, formatDate, type Entry } from "../api";
import { Viewer } from "./Viewer";
import { Icon } from "./Icon";

// The page behind an unlisted /s/<token> URL. It must work for someone with no
// account, so it never touches the session API.
export function PublicShare({ token }: { token: string }) {
  const [password, setPassword] = useState("");
  const [needPassword, setNeedPassword] = useState(false);
  const [passwordError, setPasswordError] = useState("");
  const [info, setInfo] = useState<any>(null);
  const [gone, setGone] = useState("");
  const [loading, setLoading] = useState(true);

  const [path, setPath] = useState("");
  const [entries, setEntries] = useState<Entry[]>([]);
  const [viewing, setViewing] = useState<Entry | null>(null);

  const [dropStatus, setDropStatus] = useState("");
  const dropInput = useRef<HTMLInputElement>(null);

  const attempt = useCallback(async (pw: string) => {
    setLoading(true);
    try {
      const res = await api.publicInfo(token, pw);
      setInfo(res);
      setNeedPassword(false);
      setPasswordError("");
      if (res.mode === "read" && res.entry?.isDir) {
        const listed = await api.publicList(token, "", pw);
        setEntries(listed.entries ?? []);
      }
    } catch (err: any) {
      if (err.status === 401) {
        setNeedPassword(true);
        if (pw) setPasswordError("That password is not correct.");
      } else if (err.status === 410) {
        setGone(err.message);
      } else {
        setGone("This link is not available.");
      }
    } finally {
      setLoading(false);
    }
  }, [token]);

  useEffect(() => { void attempt(""); }, [attempt]);

  async function navigate(next: string) {
    try {
      const listed = await api.publicList(token, next, password);
      setEntries(listed.entries ?? []);
      setPath(next);
    } catch (err: any) {
      setGone(err.message || "Could not open that folder");
    }
  }

  async function uploadToDrop(files: FileList | null) {
    if (!files?.length) return;
    setDropStatus(`Uploading ${files.length} file${files.length > 1 ? "s" : ""}...`);
    try {
      for (const file of Array.from(files)) {
        const url = `/api/public/${token}/upload?name=${encodeURIComponent(file.name)}`;
        const res = await fetch(url, { method: "POST", credentials: "same-origin", body: file });
        if (!res.ok) {
          const body = await res.json().catch(() => ({}));
          throw new Error(body.error || "upload failed");
        }
      }
      setDropStatus("Thank you — your files were uploaded.");
    } catch (err: any) {
      setDropStatus(err.message || "Upload failed.");
    }
  }

  if (loading) return <div className="auth-page"><span className="spin" /></div>;

  if (gone) {
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h1>Link unavailable</h1>
          <p className="sub">{gone}</p>
        </div>
      </div>
    );
  }

  if (needPassword) {
    return (
      <div className="auth-page">
        <form className="auth-card" onSubmit={(e) => { e.preventDefault(); void attempt(password); }}>
          <h1>Password required</h1>
          <p className="sub">This shared link is protected.</p>
          {passwordError && <div className="banner error" style={{ margin: "0 0 14px" }}>{passwordError}</div>}
          <div className="field">
            <label htmlFor="pw">Password</label>
            <input id="pw" className="input" type="password" autoFocus value={password}
              onChange={(e) => setPassword(e.target.value)} />
          </div>
          <button className="btn primary" type="submit" style={{ width: "100%", justifyContent: "center" }}>
            Open
          </button>
        </form>
      </div>
    );
  }

  // File drop: no listing at all, so a contributor cannot see what others sent.
  if (info?.mode === "drop") {
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h1>Upload files</h1>
          <p className="sub">
            You can add files to &ldquo;{info.name}&rdquo;. You will not be able to see
            what else is in this folder.
          </p>
          {dropStatus && <div className="banner info" style={{ margin: "0 0 14px" }}>{dropStatus}</div>}
          <input ref={dropInput} type="file" multiple hidden
            onChange={(e) => { void uploadToDrop(e.target.files); e.target.value = ""; }} />
          <button className="btn primary" style={{ width: "100%", justifyContent: "center" }}
            onClick={() => dropInput.current?.click()}>
            Choose files
          </button>
        </div>
      </div>
    );
  }

  const entry: Entry = info.entry;
  const previewable = entries.filter((e) => !e.isDir && e.preview);

  // A single shared file.
  if (!entry.isDir) {
    return (
      <div className="auth-page">
        <div className="auth-card" style={{ maxWidth: 440 }}>
          <h1>{entry.name}</h1>
          <p className="sub">
            {formatBytes(entry.size)} &middot; shared from {info.spaceName}
            {info.expiresAt ? ` · expires ${formatDate(info.expiresAt)}` : ""}
          </p>
          <div style={{ display: "flex", gap: 8 }}>
            <a className="btn primary" href={api.publicDownloadURL(token, "")}>Download</a>
            {/* The server resolves paths below the link's root, which here is
              the file itself; entry.path would name it a second time. */}
            {entry.preview && (
              <button className="btn" onClick={() => setViewing({ ...entry, path: "" })}>Preview</button>
            )}
          </div>
        </div>
        {viewing && (
          <Viewer spaceId="" entry={viewing} siblings={[viewing]} publicToken={token}
            onClose={() => setViewing(null)} onNavigate={setViewing} />
        )}
      </div>
    );
  }

  // A shared folder.
  const crumbs = path ? path.split("/") : [];
  return (
    <div className="app" style={{ flexDirection: "column" }}>
      <div className="toolbar">
        <div className="crumbs">
          <button className={`crumb${!path ? " current" : ""}`} onClick={() => void navigate("")}>
            {entry.name || info.spaceName}
          </button>
          {crumbs.map((c, i) => (
            <span key={i} style={{ display: "contents" }}>
              <span className="crumb-sep">/</span>
              <button className={`crumb${i === crumbs.length - 1 ? " current" : ""}`}
                onClick={() => void navigate(crumbs.slice(0, i + 1).join("/"))}>
                {c}
              </button>
            </span>
          ))}
        </div>
        <div className="spacer" />
        <a className="btn sm" href={api.publicZipURL(token, path)}>Download all</a>
      </div>

      <div className="content">
        {entries.length === 0 ? (
          <div className="empty"><div className="big"><Icon name="folder" size={44} /></div><p>This folder is empty.</p></div>
        ) : (
          <table className="files">
            <thead>
              <tr>
                <th className="col-icon"></th><th>Name</th>
                <th className="col-size">Size</th><th className="col-date">Modified</th>
                <th className="col-actions"></th>
              </tr>
            </thead>
            <tbody>
              {entries.map((e) => (
                <tr key={e.path}>
                  <td className="col-icon"><span className="icon">{e.isDir ? "\u{1F4C1}" : "\u{1F4E6}"}</span></td>
                  <td>
                    <div className="name-cell" onClick={() => {
                      if (e.isDir) void navigate(path ? `${path}/${e.name}` : e.name);
                      else if (e.preview) setViewing(e);
                      else window.location.href = api.publicDownloadURL(token, path ? `${path}/${e.name}` : e.name);
                    }}>
                      <span className="label">{e.name}</span>
                    </div>
                  </td>
                  <td className="col-size">{e.isDir ? "—" : formatBytes(e.size)}</td>
                  <td className="col-date">{formatDate(e.modTime)}</td>
                  <td className="col-actions">
                    {!e.isDir && (
                      <a className="btn sm ghost"
                        href={api.publicDownloadURL(token, path ? `${path}/${e.name}` : e.name)}>
                        <Icon name="download" size={17} />
                      </a>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {viewing && (
        <Viewer
          spaceId=""
          entry={{ ...viewing, path: path ? `${path}/${viewing.name}` : viewing.name }}
          siblings={previewable.map((e) => ({ ...e, path: path ? `${path}/${e.name}` : e.name }))}
          publicToken={token}
          onClose={() => setViewing(null)}
          onNavigate={setViewing}
        />
      )}
    </div>
  );
}
