import { useState } from "react";
import { api, type S3Settings, type StorageConfig } from "../api";

const emptyS3: S3Settings = {
  endpoint: "",
  region: "",
  bucket: "",
  prefix: "",
  accessKey: "",
  secretKey: "",
  pathStyle: true,
};

// Chooses where a new space keeps its bytes.
//
// Local is the default and stays the recommendation, because it is the only
// option that keeps the promise the rest of the product is built on: the files
// are real files, browsable with ls and backed up by anything. The panel says
// what is given up rather than presenting the two as equivalent.
export function StoragePicker({
  value, onChange,
}: {
  value: StorageConfig | null;
  onChange: (v: StorageConfig | null) => void;
}) {
  const [s3, setS3] = useState<S3Settings>(emptyS3);
  const [testing, setTesting] = useState(false);
  const [result, setResult] = useState<{ ok: boolean; message: string } | null>(null);

  const isS3 = value?.kind === "s3";

  function choose(kind: "local" | "s3") {
    setResult(null);
    onChange(kind === "local" ? null : { kind: "s3", s3 });
  }

  function set<K extends keyof S3Settings>(key: K, v: S3Settings[K]) {
    const next = { ...s3, [key]: v };
    setS3(next);
    setResult(null);
    if (isS3) onChange({ kind: "s3", s3: next });
  }

  async function test() {
    setTesting(true);
    setResult(null);
    try {
      setResult(await api.testStorage(s3));
    } catch (e: any) {
      setResult({ ok: false, message: e.message || "Could not reach that bucket" });
    } finally {
      setTesting(false);
    }
  }

  return (
    <div className="field" style={{ marginTop: 14 }}>
      <label>Storage</label>
      <select
        className="input"
        value={isS3 ? "s3" : "local"}
        onChange={(e) => choose(e.target.value as "local" | "s3")}
      >
        <option value="local">This server&rsquo;s disk (recommended)</option>
        <option value="s3">S3-compatible object storage</option>
      </select>

      {!isS3 && (
        <span className="hint">
          Files are stored as ordinary files under <code>/data/spaces</code>, so
          they stay readable with <code>ls</code>, rsync, and any backup tool.
        </span>
      )}

      {isS3 && (
        <>
          <div className="banner warn" style={{ display: "block", margin: "10px 0" }}>
            <strong>What changes on object storage.</strong>
            <ul style={{ margin: "6px 0 0", paddingLeft: 18 }}>
              <li>File history is not kept &mdash; enable versioning on the bucket instead.</li>
              <li>WebDAV cannot reach this space; the web UI can.</li>
              <li>Renaming a big folder copies every object and is not instant.</li>
              <li>Changes made straight to the bucket appear at the next scan, not immediately.</li>
            </ul>
          </div>

          <div className="field">
            <label htmlFor="s3endpoint">Endpoint</label>
            <input id="s3endpoint" className="input" value={s3.endpoint}
              placeholder="http://minio.lan:9000 — leave empty for AWS"
              onChange={(e) => set("endpoint", e.target.value)} />
          </div>

          <div style={{ display: "flex", gap: 8 }}>
            <div className="field" style={{ flex: 2 }}>
              <label htmlFor="s3bucket">Bucket</label>
              <input id="s3bucket" className="input" value={s3.bucket}
                onChange={(e) => set("bucket", e.target.value)} />
            </div>
            <div className="field" style={{ flex: 1 }}>
              <label htmlFor="s3region">Region</label>
              <input id="s3region" className="input" value={s3.region}
                placeholder="us-east-1"
                onChange={(e) => set("region", e.target.value)} />
            </div>
          </div>

          <div className="field">
            <label htmlFor="s3prefix">Prefix (optional)</label>
            <input id="s3prefix" className="input" value={s3.prefix}
              placeholder="photos/"
              onChange={(e) => set("prefix", e.target.value)} />
            <span className="hint">
              Lets several spaces share one bucket without colliding.
            </span>
          </div>

          <div style={{ display: "flex", gap: 8 }}>
            <div className="field" style={{ flex: 1 }}>
              <label htmlFor="s3key">Access key</label>
              <input id="s3key" className="input" value={s3.accessKey}
                autoComplete="off"
                onChange={(e) => set("accessKey", e.target.value)} />
            </div>
            <div className="field" style={{ flex: 1 }}>
              <label htmlFor="s3secret">Secret key</label>
              <input id="s3secret" className="input" type="password" value={s3.secretKey ?? ""}
                autoComplete="new-password"
                onChange={(e) => set("secretKey", e.target.value)} />
            </div>
          </div>
          <span className="hint">
            The secret key is encrypted before it is stored and is never shown again.
          </span>

          <label style={{ display: "flex", gap: 6, alignItems: "center", marginTop: 8 }}>
            <input type="checkbox" checked={s3.pathStyle}
              onChange={(e) => set("pathStyle", e.target.checked)} />
            <span>
              Path-style addressing
              <span className="hint"> &mdash; required by MinIO, Garage, and Ceph</span>
            </span>
          </label>

          <div style={{ marginTop: 10 }}>
            <button className="btn" type="button" onClick={() => void test()} disabled={testing}>
              {testing ? <span className="spin" /> : "Test connection"}
            </button>{" "}
            <span className="hint">
              Checks the bucket answers and this key can write, before the space exists.
            </span>
          </div>

          {result && (
            <div className={`banner ${result.ok ? "ok" : "error"}`} style={{ marginTop: 8 }}>
              {result.message}
            </div>
          )}
        </>
      )}
    </div>
  );
}
