import { api, ApiError, joinPath, uploadFile, type Entry } from "../api";

async function namesIn(spaceId: string, dir: string): Promise<Set<string>> {
  const names = new Set<string>();
  let cursor: string | undefined;
  for (let i = 0; i < 50; i++) {
    let page;
    try {
      page = await api.list(spaceId, dir, cursor, 1000);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) return names;
      throw err;
    }
    page.entries.forEach((e) => names.add(e.name.toLowerCase()));
    if (!page.nextCursor) break;
    cursor = page.nextCursor;
  }
  return names;
}

function candidate(name: string, n: number): string {
  if (n === 0) return name;
  const dot = name.lastIndexOf(".");
  return dot > 0 ? `${name.slice(0, dot)} (${n})${name.slice(dot)}` : `${name} (${n})`;
}

// Pasted screenshots arrive as "image.png" every time; give them a dated name
// so the folder stays readable.
export function nameForUpload(file: File): string {
  if (file.name && file.name !== "image.png") return file.name;
  const ext = (file.type.split("/")[1] || "png").replace("jpeg", "jpg").replace(/\+.*$/, "");
  const d = new Date();
  const pad = (x: number) => String(x).padStart(2, "0");
  return `Pasted image ${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}.${ext}`;
}

// Uploads into dir under a name nothing else holds. Existing files are never
// replaced: small files go create-only and move to the next free name if one
// appeared meanwhile; a large file uses the resumable path after the same
// listing check.
export async function uploadImage(
  spaceId: string, dir: string, file: File, onProgress?: (sent: number, total: number) => void,
): Promise<Entry> {
  if (dir) {
    try {
      await api.mkdir(spaceId, dir);
    } catch (err) {
      if (!(err instanceof ApiError && err.status === 409)) throw err;
    }
  }
  const taken = await namesIn(spaceId, dir);
  const base = nameForUpload(file);
  let n = 0;
  while (taken.has(candidate(base, n).toLowerCase())) n++;

  if (file.size > 8 * 1024 * 1024) {
    return uploadFile(spaceId, joinPath(dir, candidate(base, n)), file, onProgress);
  }
  for (let tries = 0; tries < 20; tries++, n++) {
    try {
      const entry = await api.writeNew(spaceId, joinPath(dir, candidate(base, n)), file);
      onProgress?.(file.size, file.size);
      return entry;
    } catch (err) {
      if (!(err instanceof ApiError && err.status === 409)) throw err;
    }
  }
  throw new Error("Could not find a free file name for this image.");
}
