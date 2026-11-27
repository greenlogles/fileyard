import { api, parentPath, type Entry } from "../api";

export type LinkTarget =
  | { kind: "external"; url: string }
  | { kind: "file"; path: string; heading: string }
  | { kind: "anchor"; heading: string }
  | { kind: "broken"; reason: string };

const SAFE_SCHEMES = /^(https?:|mailto:)/i;
const HAS_SCHEME = /^[a-z][a-z0-9+.-]*:/i;
const IMAGE_EXT = /\.(png|jpe?g|gif|webp|svg|avif|bmp)$/i;

export const isImagePath = (p: string) => IMAGE_EXT.test(p);

// Collapses "." and ".." segments. Returns null when the path climbs above the
// space root, which is a broken link rather than something to clamp silently.
export function normalizePath(p: string): string | null {
  const out: string[] = [];
  for (const seg of p.split("/")) {
    if (seg === "" || seg === ".") continue;
    if (seg === "..") {
      if (!out.length) return null;
      out.pop();
    } else out.push(seg);
  }
  return out.join("/");
}

export function relativePath(fromDir: string, to: string): string {
  const a = fromDir ? fromDir.split("/") : [];
  const b = to.split("/");
  let i = 0;
  while (i < a.length && i < b.length - 1 && a[i] === b[i]) i++;
  return [...a.slice(i).map(() => ".."), ...b.slice(i)].join("/");
}

// Link destinations are written percent-encoded only where Markdown needs it,
// which is what Obsidian does too: spaces and parentheses break a destination,
// "%" must round-trip, everything else stays readable.
export function encodeDest(p: string): string {
  return p.replace(/[% ()<>]/g, (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase().padStart(2, "0"));
}

function decode(s: string): string {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
}

// A standard Markdown destination, relative to the note's folder; a leading
// "/" means the space root, as in Obsidian.
export function resolveHref(noteDir: string, rawHref: string): LinkTarget {
  const href = rawHref.trim().replace(/^<|>$/g, "");
  if (!href) return { kind: "broken", reason: "empty link" };
  if (HAS_SCHEME.test(href)) {
    return SAFE_SCHEMES.test(href)
      ? { kind: "external", url: href }
      : { kind: "broken", reason: "unsupported link type" };
  }
  if (href.startsWith("#")) return { kind: "anchor", heading: decode(href.slice(1)) };
  const hashAt = href.indexOf("#");
  const pathPart = (hashAt >= 0 ? href.slice(0, hashAt) : href).replace(/\?.*$/, "");
  const heading = hashAt >= 0 ? decode(href.slice(hashAt + 1)) : "";
  const decoded = decode(pathPart);
  const joined = decoded.startsWith("/") ? decoded : (noteDir ? `${noteDir}/${decoded}` : decoded);
  const path = normalizePath(joined);
  if (path === null || path === "") return { kind: "broken", reason: "outside this space" };
  return { kind: "file", path, heading };
}

// Resolves Obsidian wikilink targets. "[[Note]]" names a file anywhere in the
// space; the same folder wins, then the shortest path -- Obsidian's rule for
// ambiguous names. Results are cached for the life of one open note.
export class WikiResolver {
  private cache = new Map<string, Promise<string | null>>();

  constructor(private spaceId: string, private noteDir: string) {}

  resolve(target: string): Promise<string | null> {
    if (!target) return Promise.resolve(null);
    let p = this.cache.get(target);
    if (!p) {
      p = this.lookup(target).catch(() => null);
      this.cache.set(target, p);
    }
    return p;
  }

  private async lookup(target: string): Promise<string | null> {
    const name0 = target.split("/").pop() ?? target;
    const wanted = /\.[a-z0-9]{1,5}$/i.test(name0) ? target : `${target}.md`;
    const name = (wanted.split("/").pop() ?? wanted).toLowerCase();

    // The folder of the note first: one listing, and the common case.
    const local = normalizePath(this.noteDir ? `${this.noteDir}/${wanted}` : wanted);
    if (local !== null && await exists(this.spaceId, local)) return local;

    const res = await api.search(name.replace(/\.md$/, ""));
    const hits = (res.hits ?? []).filter((h) =>
      h.spaceId === this.spaceId && !h.isDir &&
      (h.path.toLowerCase() === wanted.toLowerCase() ||
        h.path.toLowerCase().endsWith("/" + wanted.toLowerCase()) ||
        h.name.toLowerCase() === name),
    );
    if (!hits.length) return null;
    hits.sort((a, b) => {
      const sa = parentPath(a.path) === this.noteDir ? 0 : 1;
      const sb = parentPath(b.path) === this.noteDir ? 0 : 1;
      return sa - sb || a.path.length - b.path.length || a.path.localeCompare(b.path);
    });
    return hits[0].path;
  }
}

async function exists(spaceId: string, p: string): Promise<boolean> {
  const dir = parentPath(p);
  const name = p.slice(dir ? dir.length + 1 : 0);
  try {
    return !!(await findEntry(spaceId, dir, name));
  } catch {
    return false;
  }
}

// Finds one entry in a folder. Paged through, because a folder can be larger
// than one listing.
export async function findEntry(spaceId: string, dir: string, name: string): Promise<Entry | null> {
  let cursor: string | undefined;
  for (let i = 0; i < 50; i++) {
    const page = await api.list(spaceId, dir, cursor, 1000);
    const hit = page.entries.find((e) => e.name === name);
    if (hit) return hit;
    if (!page.nextCursor) return null;
    cursor = page.nextCursor;
  }
  return null;
}

export function headingSlug(text: string): string {
  return text.trim().toLowerCase().replace(/[^\p{L}\p{N}\s-]/gu, "").replace(/\s+/g, "-");
}
