import { renderNote, type RenderContext } from "./render";

// Exports through the browser's own print pipeline ("Save as PDF"). A PDF
// library would add hundreds of kilobytes to a binary that has to stay small
// and would still lay text out worse than the browser does.
export async function exportPdf(text: string, title: string, ctx: Omit<RenderContext, "onLink">) {
  const frame = document.createElement("iframe");
  frame.setAttribute("aria-hidden", "true");
  frame.style.cssText = "position:fixed;right:0;bottom:0;width:0;height:0;border:0;visibility:hidden";
  document.body.appendChild(frame);
  const doc = frame.contentDocument!;
  doc.open();
  doc.write("<!doctype html><html><head><meta charset='utf-8'></head><body></body></html>");
  doc.close();
  doc.title = title;
  const style = doc.createElement("style");
  style.textContent = PRINT_CSS;
  doc.head.appendChild(style);

  const { root, ready } = renderNote(text, doc, ctx);
  doc.body.appendChild(root);
  // Images are part of the document; printing before they arrive leaves holes.
  await Promise.race([ready, new Promise((r) => setTimeout(r, 15000))]);

  // Chrome names the PDF after the top-level title, not the frame's.
  const before = document.title;
  document.title = title;
  const cleanup = () => {
    document.title = before;
    frame.remove();
  };
  frame.contentWindow!.addEventListener("afterprint", () => setTimeout(cleanup, 0), { once: true });
  frame.contentWindow!.focus();
  frame.contentWindow!.print();
  // Some browsers never fire afterprint for a frame.
  setTimeout(() => { if (frame.isConnected) cleanup(); }, 60000);
}

// The same document as a standalone HTML string, for a host that prints it
// itself. Built through the DOM and serialized, so note text is escaped.
export async function printableHtml(text: string, title: string, ctx: Omit<RenderContext, "onLink">): Promise<string> {
  const doc = document.implementation.createHTMLDocument(title);
  const meta = doc.createElement("meta");
  meta.setAttribute("charset", "utf-8");
  doc.head.prepend(meta);
  const style = doc.createElement("style");
  style.textContent = PRINT_CSS;
  doc.head.appendChild(style);
  const { root, ready } = renderNote(text, doc, ctx);
  doc.body.appendChild(root);
  await Promise.race([ready, new Promise((r) => setTimeout(r, 15000))]);
  return "<!doctype html>\n" + doc.documentElement.outerHTML;
}

const PRINT_CSS = `
@page { margin: 18mm 16mm; }
html { font: 11pt/1.55 "IBM Plex Sans", system-ui, -apple-system, "Segoe UI", Roboto, sans-serif; color: #111; }
body { margin: 0; }
.note-rendered { max-width: 100%; }
h1, h2, h3, h4, h5, h6 { line-height: 1.25; margin: 1.3em 0 0.5em; break-after: avoid; }
h1 { font-size: 1.9em; } h2 { font-size: 1.5em; } h3 { font-size: 1.25em; } h4 { font-size: 1.1em; }
p, ul, ol, blockquote, pre, table { margin: 0 0 0.8em; }
img { max-width: 100%; break-inside: avoid; }
a { color: #0e625e; text-decoration: underline; }
a.broken { color: #a33; text-decoration: line-through; }
code { font-family: "IBM Plex Mono", ui-monospace, Menlo, monospace; font-size: 0.92em; background: #f1f3f2; padding: 0.1em 0.3em; border-radius: 3px; }
pre { background: #f1f3f2; padding: 0.7em 0.9em; border-radius: 4px; white-space: pre-wrap; break-inside: avoid; }
pre code { background: none; padding: 0; }
blockquote { border-left: 3px solid #b9c9c3; margin-left: 0; padding-left: 0.9em; color: #444; }
table { border-collapse: collapse; }
th, td { border: 1px solid #ccc; padding: 0.3em 0.6em; }
th { background: #f1f3f2; }
hr { border: 0; border-top: 1px solid #ccc; margin: 1.4em 0; }
li.task-item { list-style: none; margin-left: -1.3em; }
.task input { margin: 0 0.45em 0 0; }
`;
