import { GFM, parser as baseParser, type MarkdownConfig } from "@lezer/markdown";

// Obsidian's two link forms on top of CommonMark + GFM: [[target#heading|alias]]
// and the embed ![[target]]. Both stay on one line, as in Obsidian, so an
// unclosed "[[" never swallows the rest of a paragraph.
export const wikiLinks: MarkdownConfig = {
  defineNodes: ["Wikilink", "WikiEmbed"],
  parseInline: [
    {
      name: "Wikilink",
      before: "Link",
      parse(cx, next, pos) {
        if (next !== 91 /* [ */ || cx.char(pos + 1) !== 91) return -1;
        return closeWiki(cx, pos, pos + 2, "Wikilink");
      },
    },
    {
      name: "WikiEmbed",
      before: "Image",
      parse(cx, next, pos) {
        if (next !== 33 /* ! */ || cx.char(pos + 1) !== 91 || cx.char(pos + 2) !== 91) return -1;
        return closeWiki(cx, pos, pos + 3, "WikiEmbed");
      },
    },
  ],
};

function closeWiki(
  cx: { end: number; char(p: number): number; addElement(e: any): number; elt(t: string, f: number, to: number): any },
  start: number, contentStart: number, type: string,
): number {
  for (let p = contentStart; p < cx.end - 1; p++) {
    const c = cx.char(p);
    if (c === 10 || c === 91) return -1;
    if (c === 93 /* ] */ && cx.char(p + 1) === 93) {
      if (p === contentStart) return -1;
      return cx.addElement(cx.elt(type, start, p + 2));
    }
  }
  return -1;
}

// YAML frontmatter. Without this a leading "---" block parses as a rule plus a
// setext heading, and the properties render as a large bold title. Recognized
// only on the first line and only when the next line looks like a key, so an
// ordinary horizontal rule at the top of a note is left alone.
export const frontmatter: MarkdownConfig = {
  defineNodes: [{ name: "Frontmatter", block: true }],
  parseBlock: [
    {
      name: "Frontmatter",
      before: "HorizontalRule",
      parse(cx, line) {
        if (cx.lineStart !== 0 || line.text.trimEnd() !== "---") return false;
        const peek = cx.peekLine();
        if (!/^([\w-]+\s*:|---\s*$)/.test(peek)) return false;
        const from = cx.lineStart;
        while (cx.nextLine()) {
          const t = line.text.trimEnd();
          if (t === "---" || t === "...") {
            cx.nextLine();
            break;
          }
        }
        cx.addElement(cx.elt("Frontmatter", from, cx.prevLineEnd()));
        return true;
      },
    },
  ],
};

export const noteExtensions = [GFM, wikiLinks, frontmatter];
export const noteParser = baseParser.configure(noteExtensions);

export interface WikiTarget {
  target: string;
  heading: string;
  alias: string;
}

// Splits the inside of [[...]]: "path/Note#Heading|Shown text".
export function parseWiki(inner: string): WikiTarget {
  const bar = inner.indexOf("|");
  const alias = bar >= 0 ? inner.slice(bar + 1).trim() : "";
  const ref = bar >= 0 ? inner.slice(0, bar) : inner;
  const hash = ref.indexOf("#");
  return {
    target: (hash >= 0 ? ref.slice(0, hash) : ref).trim(),
    heading: hash >= 0 ? ref.slice(hash + 1).trim() : "",
    alias,
  };
}

// The text between [[ / ![[ and ]] of a Wikilink or WikiEmbed node.
export function wikiInner(src: string): string {
  return src.replace(/^!?\[\[/, "").replace(/\]\]$/, "");
}
