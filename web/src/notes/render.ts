import type { SyntaxNode } from "@lezer/common";
import { api } from "../api";
import { headingSlug, isImagePath, resolveHref, type LinkTarget, type WikiResolver } from "./links";
import { noteParser, parseWiki, wikiInner } from "./syntax";

// Renders a note to DOM nodes built one by one -- never innerHTML. A note is
// user-supplied content, often from someone else's space or synced in from
// elsewhere, so raw HTML inside it is shown as text rather than interpreted.
// That is a deliberate difference from Obsidian.

export interface RenderContext {
  spaceId: string;
  noteDir: string;
  resolver: WikiResolver;
  // Called when a link is followed. Absent in the PDF export, where links stay
  // plain anchors.
  onLink?: (target: LinkTarget) => void;
}

export interface Rendered {
  root: HTMLElement;
  // Settles when every wikilink and embed has been resolved, so an export can
  // wait for the final document before printing.
  ready: Promise<void>;
}

export function renderNote(text: string, doc: Document, ctx: RenderContext): Rendered {
  const tree = noteParser.parse(text);
  const pending: Promise<unknown>[] = [];
  const root = doc.createElement("article");
  root.className = "note-rendered";
  const slugs = new Map<string, number>();

  const el = <K extends keyof HTMLElementTagNameMap>(tag: K, cls?: string) => {
    const e = doc.createElement(tag);
    if (cls) e.className = cls;
    return e;
  };
  const txt = (s: string) => doc.createTextNode(s);
  const slice = (n: SyntaxNode) => text.slice(n.from, n.to);
  const children = (n: SyntaxNode) => {
    const out: SyntaxNode[] = [];
    for (let c = n.firstChild; c; c = c.nextSibling) out.push(c);
    return out;
  };

  function imageSrc(path: string) {
    return api.downloadURL(ctx.spaceId, path, true);
  }

  function linkTo(a: HTMLAnchorElement, target: LinkTarget) {
    if (target.kind === "external") {
      a.href = target.url;
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      return;
    }
    if (target.kind === "broken") {
      a.classList.add("broken");
      a.title = target.reason;
      return;
    }
    if (target.kind === "anchor") a.href = `#${headingSlug(target.heading)}`;
    else a.href = api.downloadURL(ctx.spaceId, target.path, true);
    if (ctx.onLink) {
      a.addEventListener("click", (e) => {
        e.preventDefault();
        ctx.onLink!(target);
      });
    }
  }

  // Inline content of a node: text between child nodes, with marks dropped.
  function inline(parent: Node, n: SyntaxNode, from = n.from, to = n.to) {
    let pos = from;
    for (const c of children(n)) {
      if (c.to <= from || c.from >= to) continue;
      if (c.from > pos) parent.appendChild(txt(text.slice(pos, c.from)));
      renderInline(parent, c);
      pos = c.to;
    }
    if (pos < to) parent.appendChild(txt(text.slice(pos, to)));
  }

  function renderInline(parent: Node, n: SyntaxNode) {
    switch (n.name) {
      case "EmphasisMark": case "CodeMark": case "StrikethroughMark": case "LinkMark":
      case "QuoteMark": case "HeaderMark": case "Comment": case "ProcessingInstruction":
      case "TaskMarker": case "ListMark":
        return;
      case "Emphasis": { const e = el("em"); inline(e, n); parent.appendChild(e); return; }
      case "StrongEmphasis": { const e = el("strong"); inline(e, n); parent.appendChild(e); return; }
      case "Strikethrough": { const e = el("del"); inline(e, n); parent.appendChild(e); return; }
      case "InlineCode": {
        const marks = children(n).filter((c) => c.name === "CodeMark");
        const e = el("code");
        e.textContent = marks.length >= 2 ? text.slice(marks[0].to, marks[marks.length - 1].from) : slice(n);
        parent.appendChild(e);
        return;
      }
      case "Escape": parent.appendChild(txt(slice(n).slice(1))); return;
      case "Entity": parent.appendChild(txt(decodeEntity(slice(n)))); return;
      case "HardBreak": parent.appendChild(el("br")); return;
      case "URL": case "Autolink": {
        const raw = slice(n).replace(/^<|>$/g, "");
        const url = /^www\./i.test(raw) ? `https://${raw}` : /^[^:]+@[^:]+$/.test(raw) ? `mailto:${raw}` : raw;
        const a = el("a");
        a.textContent = raw;
        linkTo(a, resolveHref(ctx.noteDir, url));
        parent.appendChild(a);
        return;
      }
      case "Link": return renderLink(parent, n);
      case "Image": return renderImage(parent, n);
      case "Wikilink": return renderWiki(parent, n, false);
      case "WikiEmbed": return renderWiki(parent, n, true);
      default: inline(parent, n);
    }
  }

  function linkParts(n: SyntaxNode) {
    const marks = children(n).filter((c) => c.name === "LinkMark");
    const url = children(n).find((c) => c.name === "URL");
    const labelFrom = marks[0]?.to ?? n.from;
    const labelTo = marks[1]?.from ?? n.to;
    return { labelFrom, labelTo, url: url ? slice(url) : null };
  }

  function renderLink(parent: Node, n: SyntaxNode) {
    const { labelFrom, labelTo, url } = linkParts(n);
    if (url === null) { inline(parent, n); return; } // reference-style: shown as written
    const a = el("a");
    inline(a, n, labelFrom, labelTo);
    linkTo(a, resolveHref(ctx.noteDir, url));
    parent.appendChild(a);
  }

  function renderImage(parent: Node, n: SyntaxNode) {
    const { labelFrom, labelTo, url } = linkParts(n);
    const alt = text.slice(labelFrom, labelTo);
    const target = url === null ? null : resolveHref(ctx.noteDir, url);
    if (!target || target.kind === "broken" || target.kind === "anchor") {
      parent.appendChild(txt(`[image: ${alt || url || ""}]`));
      return;
    }
    const img = el("img");
    img.alt = alt;
    img.src = target.kind === "external" ? target.url : imageSrc(target.path);
    pending.push(imageLoaded(img));
    parent.appendChild(img);
  }

  function renderWiki(parent: Node, n: SyntaxNode, embed: boolean) {
    const w = parseWiki(wikiInner(slice(n)));
    if (embed && isImagePath(w.target)) {
      const img = el("img");
      img.alt = w.alias || w.target;
      pending.push(ctx.resolver.resolve(w.target).then((p) => {
        if (p) { img.src = imageSrc(p); return imageLoaded(img); }
        img.replaceWith(txt(`[missing image: ${w.target}]`));
      }));
      parent.appendChild(img);
      return;
    }
    const a = el("a", "wikilink");
    a.textContent = w.alias || (w.heading && !w.target ? w.heading : w.target) || w.heading;
    if (!w.target) {
      linkTo(a, { kind: "anchor", heading: w.heading });
    } else {
      pending.push(ctx.resolver.resolve(w.target).then((p) => {
        linkTo(a, p ? { kind: "file", path: p, heading: w.heading } : { kind: "broken", reason: "no such note" });
      }));
    }
    parent.appendChild(a);
  }

  function block(parent: Node, n: SyntaxNode) {
    const name = n.name;
    const h = /^(?:ATX|Setext)Heading(\d)$/.exec(name);
    if (h) {
      const e = el(`h${h[1]}` as "h1");
      const marks = children(n).filter((c) => c.name === "HeaderMark");
      const from = name.startsWith("ATX") && marks[0] && marks[0].from === n.from ? marks[0].to : n.from;
      const lastMark = marks[marks.length - 1];
      const to = lastMark && lastMark.to === n.to && marks.length > (name.startsWith("ATX") ? 1 : 0) ? lastMark.from : n.to;
      inline(e, n, from, to);
      trimEdges(e);
      let slug = headingSlug(e.textContent ?? "");
      const seen = slugs.get(slug) ?? 0;
      slugs.set(slug, seen + 1);
      if (seen) slug = `${slug}-${seen}`;
      e.id = slug;
      parent.appendChild(e);
      return;
    }
    switch (name) {
      case "Paragraph": { const p = el("p"); inline(p, n); trimEdges(p); parent.appendChild(p); return; }
      case "Blockquote": { const q = el("blockquote"); blocks(q, n); parent.appendChild(q); return; }
      case "BulletList": { const ul = el("ul"); blocks(ul, n); parent.appendChild(ul); return; }
      case "OrderedList": {
        const ol = el("ol");
        const first = n.firstChild?.firstChild;
        const start = first && first.name === "ListMark" ? parseInt(slice(first), 10) : 1;
        if (start !== 1 && !Number.isNaN(start)) ol.start = start;
        blocks(ol, n);
        parent.appendChild(ol);
        return;
      }
      case "ListItem": { const li = el("li"); blocks(li, n); parent.appendChild(li); return; }
      case "Task": {
        const marker = children(n).find((c) => c.name === "TaskMarker");
        const box = el("input");
        box.type = "checkbox";
        box.disabled = true;
        box.checked = !!marker && /x/i.test(slice(marker));
        if (box.checked) box.setAttribute("checked", "");
        const p = el("span", "task");
        p.appendChild(box);
        inline(p, n, marker ? marker.to : n.from, n.to);
        (parent as HTMLElement).classList?.add("task-item");
        parent.appendChild(p);
        return;
      }
      case "FencedCode": case "CodeBlock": {
        const pre = el("pre");
        const code = el("code");
        const info = children(n).find((c) => c.name === "CodeInfo");
        if (info) code.dataset.lang = slice(info);
        code.textContent = children(n).filter((c) => c.name === "CodeText").map(slice).join("")
          || (name === "CodeBlock" ? slice(n) : "");
        pre.appendChild(code);
        parent.appendChild(pre);
        return;
      }
      case "HorizontalRule": parent.appendChild(el("hr")); return;
      case "Table": return table(parent, n);
      case "HTMLBlock": { const pre = el("pre", "raw-html"); pre.textContent = slice(n); parent.appendChild(pre); return; }
      case "Frontmatter": case "LinkReference": case "CommentBlock": case "ProcessingInstructionBlock":
      case "ListMark": case "QuoteMark":
        return;
      default:
        if (n.firstChild) blocks(parent, n);
    }
  }

  function blocks(parent: Node, n: SyntaxNode) {
    for (const c of children(n)) block(parent, c);
  }

  function table(parent: Node, n: SyntaxNode) {
    const t = el("table");
    const delim = children(n).find((c) => c.name === "TableDelimiter" && /-/.test(slice(c)));
    const aligns = delim ? slice(delim).replace(/^\||\|$/g, "").split("|").map((s) => {
      const c = s.trim();
      return c.startsWith(":") && c.endsWith(":") ? "center" : c.endsWith(":") ? "right" : c.startsWith(":") ? "left" : "";
    }) : [];
    const body = el("tbody");
    for (const row of children(n)) {
      if (row.name !== "TableHeader" && row.name !== "TableRow") continue;
      const tr = el("tr");
      children(row).filter((c) => c.name === "TableCell").forEach((cell, i) => {
        const td = el(row.name === "TableHeader" ? "th" : "td");
        if (aligns[i]) td.style.textAlign = aligns[i];
        inline(td, cell);
        tr.appendChild(td);
      });
      if (row.name === "TableHeader") { const head = el("thead"); head.appendChild(tr); t.appendChild(head); }
      else body.appendChild(tr);
    }
    t.appendChild(body);
    parent.appendChild(t);
  }

  blocks(root, tree.topNode as unknown as SyntaxNode);
  return { root, ready: Promise.all(pending).then(() => undefined) };
}

function trimEdges(e: HTMLElement) {
  const first = e.firstChild, last = e.lastChild;
  if (first && first.nodeType === 3) first.textContent = first.textContent!.replace(/^\s+/, "");
  if (last && last.nodeType === 3) last.textContent = last.textContent!.replace(/\s+$/, "");
}

// DOMParser builds an inert document: nothing in it runs or loads.
function decodeEntity(s: string): string {
  return new DOMParser().parseFromString(s, "text/html").documentElement.textContent ?? s;
}

function imageLoaded(img: HTMLImageElement): Promise<void> {
  // A document with no window (createHTMLDocument) never loads images; the
  // host that eventually displays it does.
  if (!img.ownerDocument.defaultView || (img.complete && img.src)) return Promise.resolve();
  return new Promise((resolve) => {
    img.addEventListener("load", () => resolve(), { once: true });
    img.addEventListener("error", () => resolve(), { once: true });
  });
}
