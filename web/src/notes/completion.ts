import type { CompletionContext, CompletionResult } from "@codemirror/autocomplete";
import { api, type Entry } from "../api";
import { encodeDest, isImagePath, relativePath } from "./links";

// Typing "[[" offers files in the space, as in Obsidian. The accepted item is
// written as a standard Markdown link -- [Title](relative/path.md) -- because
// that is what every other Markdown tool reads; existing [[wikilinks]] still
// render and resolve. Obsidian does the same with "Use [[Wikilinks]]" off.
export function linkCompletion(spaceId: string, noteDir: string, notePath: string) {
  return async (cx: CompletionContext): Promise<CompletionResult | null> => {
    const m = cx.matchBefore(/!?\[\[[^\]\n]*$/);
    if (!m) return null;
    const embed = m.text.startsWith("!");
    const q = m.text.replace(/^!?\[\[/, "");

    let files: Entry[];
    if (q.trim()) {
      const res = await api.search(q.trim());
      files = (res.hits ?? []).filter((h) => h.spaceId === spaceId && !h.isDir);
    } else {
      const res = await api.list(spaceId, noteDir, undefined, 200);
      files = res.entries.filter((e) => !e.isDir);
    }
    if (cx.aborted) return null;
    files = files.filter((f) => f.path !== notePath).slice(0, 50);

    // Swallow a "]]" right after the cursor, left by an earlier attempt.
    const after = cx.state.sliceDoc(cx.pos, cx.pos + 2);
    const to = after === "]]" ? cx.pos + 2 : cx.pos;

    return {
      from: m.from,
      to,
      filter: false,
      options: files.map((f) => {
        const title = f.name.replace(/\.md$/i, "");
        const dest = encodeDest(relativePath(noteDir, f.path));
        const image = isImagePath(f.path);
        return {
          label: f.name,
          detail: f.path.includes("/") ? f.path.slice(0, f.path.lastIndexOf("/")) : "",
          type: image ? "image" : f.name.toLowerCase().endsWith(".md") ? "note" : "file",
          apply: embed || image ? `![${title}](${dest})` : `[${title}](${dest})`,
        };
      }),
    };
  };
}
