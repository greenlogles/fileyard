import { syntaxTree } from "@codemirror/language";
import type { EditorState, Range } from "@codemirror/state";
import {
  Decoration, EditorView, ViewPlugin, WidgetType,
  type DecorationSet, type ViewUpdate,
} from "@codemirror/view";
import type { SyntaxNode } from "@lezer/common";
import { api } from "../api";
import { isImagePath, resolveHref, type LinkTarget, type WikiResolver } from "./links";
import { parseWiki, wikiInner } from "./syntax";

// Obsidian-style live preview: the document stays plain Markdown and only the
// view changes. Syntax is hidden except where the cursor is, so what is saved
// is byte-for-byte what was typed -- no serializer ever rewrites the file.

export interface PreviewContext {
  spaceId: string;
  noteDir: string;
  resolver: WikiResolver;
  onLink: (target: LinkTarget) => void;
}

const hide = Decoration.replace({});

class ImageWidget extends WidgetType {
  constructor(readonly src: string | null, readonly alt: string, readonly wiki: string | null, readonly ctx: PreviewContext) { super(); }
  eq(o: ImageWidget) { return o.src === this.src && o.alt === this.alt && o.wiki === this.wiki; }
  toDOM() {
    const wrap = document.createElement("span");
    wrap.className = "cm-md-image";
    const img = document.createElement("img");
    img.alt = this.alt;
    img.loading = "lazy";
    if (this.src) img.src = this.src;
    else if (this.wiki) {
      this.ctx.resolver.resolve(this.wiki).then((p) => {
        if (p) img.src = api.downloadURL(this.ctx.spaceId, p, true);
        else wrap.textContent = `Missing image: ${this.wiki}`;
      });
    }
    img.addEventListener("error", () => { wrap.textContent = `Image not found: ${this.alt || this.src || this.wiki}`; });
    wrap.appendChild(img);
    return wrap;
  }
  ignoreEvent() { return false; }
}

class CheckboxWidget extends WidgetType {
  constructor(readonly checked: boolean, readonly pos: number) { super(); }
  eq(o: CheckboxWidget) { return o.checked === this.checked && o.pos === this.pos; }
  toDOM(view: EditorView) {
    const box = document.createElement("input");
    box.type = "checkbox";
    box.className = "cm-md-task";
    box.checked = this.checked;
    box.setAttribute("aria-label", this.checked ? "Completed task" : "Open task");
    box.disabled = view.state.readOnly;
    box.addEventListener("mousedown", (e) => {
      e.preventDefault();
      if (view.state.readOnly) return;
      view.dispatch({ changes: { from: this.pos + 1, to: this.pos + 2, insert: this.checked ? " " : "x" } });
    });
    return box;
  }
  ignoreEvent() { return true; }
}

class BulletWidget extends WidgetType {
  eq() { return true; }
  toDOM() {
    const s = document.createElement("span");
    s.className = "cm-md-bullet";
    s.textContent = "•";
    return s;
  }
}

function build(state: EditorState, ctx: PreviewContext, visible: readonly { from: number; to: number }[]): DecorationSet {
  const out: Range<Decoration>[] = [];
  const doc = state.doc;
  const sel = state.selection.ranges;
  const touches = (from: number, to: number) => sel.some((r) => r.from <= to && r.to >= from);
  const lineActive = (pos: number) => {
    const line = doc.lineAt(pos);
    return touches(line.from, line.to);
  };
  const text = (n: { from: number; to: number }) => doc.sliceString(n.from, n.to);
  const hideRange = (from: number, to: number) => {
    if (to > from && !doc.sliceString(from, to).includes("\n")) out.push(hide.range(from, to));
  };
  const lineClass = (from: number, to: number, cls: string) => {
    for (let l = doc.lineAt(from).number, end = doc.lineAt(to).number; l <= end; l++) {
      out.push(Decoration.line({ class: cls }).range(doc.line(l).from));
    }
  };
  const kids = (n: SyntaxNode, name: string) => {
    const r: SyntaxNode[] = [];
    for (let c = n.firstChild; c; c = c.nextSibling) if (c.name === name) r.push(c);
    return r;
  };

  for (const { from, to } of visible) {
    syntaxTree(state).iterate({
      from, to,
      enter: (ref) => {
        const n = ref.node;
        const name = n.name;
        const heading = /^ATXHeading(\d)$/.exec(name) ?? /^SetextHeading(\d)$/.exec(name);
        if (heading) {
          lineClass(n.from, n.to, `cm-md-h${heading[1]}`);
          if (name.startsWith("ATX") && !lineActive(n.from)) {
            const [open, ...close] = kids(n, "HeaderMark");
            // "## Title ##": the opening mark with its space, any closing run with
            // the space before it.
            if (open) hideRange(open.from, Math.min(open.to + 1, n.to));
            for (const m of close) hideRange(Math.max(open ? open.to : n.from, m.from - 1), m.to);
          }
          if (name.startsWith("Setext") && !touches(n.from, n.to)) {
            const m = kids(n, "HeaderMark").pop();
            if (m) out.push(Decoration.line({ class: "cm-md-setext-mark" }).range(doc.lineAt(m.from).from));
          }
          return;
        }
        switch (name) {
          case "Frontmatter":
            lineClass(n.from, Math.max(n.from, n.to - 1), "cm-md-frontmatter");
            return false;
          case "FencedCode":
          case "CodeBlock":
            lineClass(n.from, n.to, "cm-md-codeblock");
            return false;
          case "Table":
            lineClass(n.from, n.to, "cm-md-table");
            return false;
          case "HorizontalRule":
            if (!lineActive(n.from)) {
              out.push(Decoration.line({ class: "cm-md-hr" }).range(doc.lineAt(n.from).from));
              hideRange(n.from, n.to);
            }
            return;
          case "Blockquote":
            lineClass(n.from, n.to, "cm-md-quote");
            return;
          case "QuoteMark":
            if (!lineActive(n.from)) hideRange(n.from, text({ from: n.to, to: n.to + 1 }) === " " ? n.to + 1 : n.to);
            return;
          case "ListMark": {
            const item = n.parent;
            const task = item?.getChild("Task");
            if (lineActive(n.from)) return;
            if (task) hideRange(n.from, n.to + 1);
            else if (item?.parent?.name === "BulletList") out.push(Decoration.replace({ widget: new BulletWidget() }).range(n.from, n.to));
            return;
          }
          case "TaskMarker": {
            if (touches(n.from, n.to)) return;
            const checked = /x/i.test(text(n));
            out.push(Decoration.replace({ widget: new CheckboxWidget(checked, n.from) }).range(n.from, n.to));
            if (checked && n.parent) out.push(Decoration.mark({ class: "cm-md-done" }).range(n.to, n.parent.to));
            return;
          }
          case "Emphasis": case "StrongEmphasis": case "Strikethrough": {
            const cls = name === "Emphasis" ? "cm-md-em" : name === "StrongEmphasis" ? "cm-md-strong" : "cm-md-strike";
            out.push(Decoration.mark({ class: cls }).range(n.from, n.to));
            if (!touches(n.from, n.to)) {
              for (const m of [...kids(n, "EmphasisMark"), ...kids(n, "StrikethroughMark")]) hideRange(m.from, m.to);
            }
            return;
          }
          case "InlineCode": {
            out.push(Decoration.mark({ class: "cm-md-code" }).range(n.from, n.to));
            if (!touches(n.from, n.to)) for (const m of kids(n, "CodeMark")) hideRange(m.from, m.to);
            return false;
          }
          case "Link": {
            const marks = kids(n, "LinkMark");
            const url = n.getChild("URL");
            if (!url || marks.length < 2) return;
            const target = resolveHref(ctx.noteDir, text(url));
            if (touches(n.from, n.to)) {
              out.push(Decoration.mark({ class: "cm-md-url" }).range(marks[1].from, n.to));
              return false;
            }
            out.push(Decoration.mark({
              class: target.kind === "broken" ? "cm-md-link broken" : "cm-md-link",
              attributes: { "data-href": text(url), title: target.kind === "broken" ? target.reason : text(url) },
            }).range(marks[0].to, marks[1].from));
            hideRange(n.from, marks[0].to);
            hideRange(marks[1].from, n.to);
            return false;
          }
          case "Image": {
            const marks = kids(n, "LinkMark");
            const url = n.getChild("URL");
            if (!url || marks.length < 2) return false;
            const target = resolveHref(ctx.noteDir, text(url));
            const src = target.kind === "external" ? target.url : target.kind === "file" ? api.downloadURL(ctx.spaceId, target.path, true) : null;
            const alt = doc.sliceString(marks[0].to, marks[1].from);
            const widget = new ImageWidget(src, alt, null, ctx);
            if (touches(n.from, n.to) || doc.sliceString(n.from, n.to).includes("\n")) {
              out.push(Decoration.widget({ widget, side: 1 }).range(n.to));
            } else {
              out.push(Decoration.replace({ widget }).range(n.from, n.to));
            }
            return false;
          }
          case "Wikilink": {
            const w = parseWiki(wikiInner(text(n)));
            if (touches(n.from, n.to)) {
              out.push(Decoration.mark({ class: "cm-md-url" }).range(n.from, n.to));
              return false;
            }
            const inner = text(n).slice(2, -2);
            const bar = inner.indexOf("|");
            const shownFrom = n.from + 2 + (bar >= 0 ? bar + 1 : 0);
            out.push(Decoration.mark({
              class: "cm-md-link cm-md-wikilink",
              attributes: { "data-wiki": inner, title: w.target || w.heading },
            }).range(shownFrom, n.to - 2));
            hideRange(n.from, shownFrom);
            hideRange(n.to - 2, n.to);
            return false;
          }
          case "WikiEmbed": {
            const w = parseWiki(wikiInner(text(n)));
            if (!isImagePath(w.target)) return false;
            const widget = new ImageWidget(null, w.alias || w.target, w.target, ctx);
            if (touches(n.from, n.to)) out.push(Decoration.widget({ widget, side: 1 }).range(n.to));
            else out.push(Decoration.replace({ widget }).range(n.from, n.to));
            return false;
          }
        }
      },
    });
  }
  return Decoration.set(out, true);
}

export function livePreview(ctx: PreviewContext) {
  const plugin = ViewPlugin.fromClass(
    class {
      decorations: DecorationSet;
      constructor(view: EditorView) {
        this.decorations = build(view.state, ctx, view.visibleRanges);
      }
      update(u: ViewUpdate) {
        if (u.docChanged || u.selectionSet || u.viewportChanged || syntaxTree(u.startState) !== syntaxTree(u.state)) {
          this.decorations = build(u.state, ctx, u.view.visibleRanges);
        }
      }
    },
    { decorations: (v) => v.decorations },
  );

  // A plain click follows a rendered link, as in Obsidian's live preview. The
  // source is revealed by moving the cursor next to it with the keyboard, or
  // by clicking the link with Alt held.
  const clicks = EditorView.domEventHandlers({
    mousedown(e) {
      if (e.button !== 0 || e.altKey) return false;
      const el = (e.target as HTMLElement).closest<HTMLElement>(".cm-md-link");
      if (!el) return false;
      const href = el.dataset.href;
      const wiki = el.dataset.wiki;
      e.preventDefault();
      if (href !== undefined) {
        ctx.onLink(resolveHref(ctx.noteDir, href));
      } else if (wiki !== undefined) {
        const w = parseWiki(wiki);
        if (!w.target) { ctx.onLink({ kind: "anchor", heading: w.heading }); return true; }
        ctx.resolver.resolve(w.target).then((p) =>
          ctx.onLink(p ? { kind: "file", path: p, heading: w.heading } : { kind: "broken", reason: `No note named “${w.target}”` }));
      }
      return true;
    },
  });

  return [plugin, clicks];
}
