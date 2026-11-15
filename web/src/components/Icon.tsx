import type { SVGProps } from "react";

export type IconName =
  | "account" | "admin" | "back" | "bell" | "download" | "edit" | "file" | "folder"
  | "grid" | "home" | "list" | "lock" | "menu" | "more" | "people" | "plus"
  | "refresh" | "search" | "settings" | "share" | "signout" | "trash"
  | "upload" | "versions";

const paths: Record<IconName, string> = {
  account: "M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8Zm0 2c-4.42 0-8 2.24-8 5v1h16v-1c0-2.76-3.58-5-8-5Z",
  admin: "M19.14 12.94c.04-.31.06-.63.06-.94s-.02-.63-.07-.94l2.03-1.58-2-3.46-2.39.96a7.2 7.2 0 0 0-1.62-.94L14.8 3.5h-4l-.36 2.54c-.58.24-1.12.55-1.62.94l-2.39-.96-2 3.46 2.03 1.58c-.04.31-.07.64-.07.94s.03.63.07.94l-2.03 1.58 2 3.46 2.39-.96c.5.39 1.04.7 1.62.94l.36 2.54h4l.35-2.54c.58-.24 1.13-.55 1.62-.94l2.39.96 2-3.46-2.02-1.58ZM12.8 15.5a3.5 3.5 0 1 1 0-7 3.5 3.5 0 0 1 0 7Z",
  back: "m15.5 5-7 7 7 7-1.5 1.5L5.5 12 14 3.5 15.5 5Z",
  bell: "M18 16v-5a6 6 0 0 0-5-5.91V4a1 1 0 0 0-2 0v1.09A6 6 0 0 0 6 11v5l-2 2h16l-2-2Zm-8 3a2 2 0 0 0 4 0h-4Z",
  download: "M11 3h2v10.17l3.59-3.58L18 11l-6 6-6-6 1.41-1.41L11 13.17V3Zm-6 16h14v2H5v-2Z",
  edit: "m4 17.25-.75 3.5 3.5-.75L17.81 8.94l-2.75-2.75L4 17.25ZM20.71 6.04a1 1 0 0 0 0-1.41l-1.34-1.34a1 1 0 0 0-1.41 0l-1.83 1.83 2.75 2.75 1.83-1.83Z",
  file: "M6 2h8l5 5v15H6V2Zm8 2.5V8h3.5L14 4.5Z",
  folder: "M3 5h7l2 2h9v12H3V5Z",
  grid: "M4 4h7v7H4V4Zm9 0h7v7h-7V4ZM4 13h7v7H4v-7Zm9 0h7v7h-7v-7Z",
  home: "m3 11 9-8 9 8v10h-6v-6H9v6H3V11Z",
  list: "M4 5h3v3H4V5Zm5 0h11v3H9V5Zm-5 6h3v3H4v-3Zm5 0h11v3H9v-3Zm-5 6h3v3H4v-3Zm5 0h11v3H9v-3Z",
  lock: "M17 9V7A5 5 0 0 0 7 7v2H5v12h14V9h-2ZM9 7a3 3 0 0 1 6 0v2H9V7Zm3 6.5a1.5 1.5 0 0 1 1 2.62V18h-2v-1.88a1.5 1.5 0 0 1 1-2.62Z",
  menu: "M3 6h18v2H3V6Zm0 5h18v2H3v-2Zm0 5h18v2H3v-2Z",
  more: "M6 10a2 2 0 1 0 0 4 2 2 0 0 0 0-4Zm6 0a2 2 0 1 0 0 4 2 2 0 0 0 0-4Zm6 0a2 2 0 1 0 0 4 2 2 0 0 0 0-4Z",
  people: "M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8Zm6-1a3 3 0 1 0 0-6 3 3 0 0 0 0 6ZM9 13c-4.42 0-8 2.24-8 5v2h12v-2c0-1.28.52-2.44 1.43-3.37C13 13.61 11.08 13 9 13Zm6 0c-.48 0-.95.05-1.4.14A6.02 6.02 0 0 1 15 17v3h8v-2c0-2.76-3.58-5-8-5Z",
  plus: "M11 5h2v6h6v2h-6v6h-2v-6H5v-2h6V5Z",
  refresh: "M17.65 6.35A8 8 0 1 0 20 12h-2a6 6 0 1 1-1.76-4.24L13 11h8V3l-3.35 3.35Z",
  search: "M10.5 3a7.5 7.5 0 1 0 4.73 13.32L20.9 22 22 20.9l-5.68-5.67A7.5 7.5 0 0 0 10.5 3Zm0 2a5.5 5.5 0 1 1 0 11 5.5 5.5 0 0 1 0-11Z",
  settings: "M19.14 12.94c.04-.31.06-.63.06-.94s-.02-.63-.07-.94l2.03-1.58-2-3.46-2.39.96a7.2 7.2 0 0 0-1.62-.94L14.8 3.5h-4l-.36 2.54c-.58.24-1.12.55-1.62.94l-2.39-.96-2 3.46 2.03 1.58c-.04.31-.07.64-.07.94s.03.63.07.94l-2.03 1.58 2 3.46 2.39-.96c.5.39 1.04.7 1.62.94l.36 2.54h4l.35-2.54c.58-.24 1.13-.55 1.62-.94l2.39.96 2-3.46-2.02-1.58ZM12.8 15.5a3.5 3.5 0 1 1 0-7 3.5 3.5 0 0 1 0 7Z",
  share: "M18 16a3 3 0 0 0-2.24 1.01l-6.9-4.03a3.3 3.3 0 0 0 0-1.96l6.9-4.03A3 3 0 1 0 15 5c0 .17.01.33.04.49l-6.9 4.03A3 3 0 1 0 8.14 14l6.9 4.03A3 3 0 1 0 18 16Z",
  signout: "M10 4H4v16h6v-2H6V6h4V4Zm5.5 3-1.4 1.4 2.6 2.6H9v2h7.7l-2.6 2.6 1.4 1.4 5-5-5-5Z",
  trash: "M7 21h10l1-14H6l1 14Zm2-11h2v8H9v-8Zm4 0h2v8h-2v-8Zm3.5-6-1-2h-7l-1 2H4v2h16V4h-3.5Z",
  upload: "M11 17h2V6.83l3.59 3.58L18 9l-6-6-6 6 1.41 1.41L11 6.83V17Zm-6 2h14v2H5v-2Z",
  versions: "M13 3a9 9 0 1 0 8.94 10H20a7 7 0 1 1-2.05-5L15 11h7V4l-2.62 2.62A8.96 8.96 0 0 0 13 3Zm-1 5v5l4 2.4 1-1.64-3-1.76V8h-2Z",
};

export function Icon({ name, size = 20, ...props }: { name: IconName; size?: number } & SVGProps<SVGSVGElement>) {
  return (
    <svg className="ui-icon" width={size} height={size} viewBox="0 0 24 24" aria-hidden="true" focusable="false" {...props}>
      <path d={paths[name]} />
    </svg>
  );
}

const FILE_TYPE_COLORS: Record<string, string> = {
  pdf: "oklch(56% 0.2 25)",
  doc: "oklch(52% 0.15 255)", docx: "oklch(52% 0.15 255)",
  xls: "oklch(58% 0.14 145)", xlsx: "oklch(58% 0.14 145)", csv: "oklch(58% 0.14 145)",
  img: "oklch(55% 0.16 305)", jpg: "oklch(55% 0.16 305)", jpeg: "oklch(55% 0.16 305)",
  png: "oklch(55% 0.16 305)", gif: "oklch(55% 0.16 305)", heic: "oklch(55% 0.16 305)",
  webp: "oklch(55% 0.16 305)", raw: "oklch(55% 0.16 305)",
  vid: "oklch(58% 0.19 350)", mp4: "oklch(58% 0.19 350)", mkv: "oklch(58% 0.19 350)", mov: "oklch(58% 0.19 350)",
  zip: "oklch(65% 0.14 75)", gz: "oklch(65% 0.14 75)", tar: "oklch(65% 0.14 75)", "7z": "oklch(65% 0.14 75)",
  md: "oklch(55% 0.02 260)", txt: "oklch(55% 0.02 260)",
};
const FILE_TYPE_FALLBACK = "oklch(58% 0.03 260)";

/** Colour-coded 3-letter badge for a filename's extension, in place of a generic file glyph. */
export function fileTypeBadge(name: string): { label: string; color: string } {
  const ext = (name.split(".").pop() || "").toLowerCase();
  const color = FILE_TYPE_COLORS[ext] || FILE_TYPE_FALLBACK;
  return { label: ext.slice(0, 3).toUpperCase() || "FILE", color };
}

export function FileBadge({ name, className }: { name: string; className?: string }) {
  const { label, color } = fileTypeBadge(name);
  return (
    <span className={className ? `file-badge ${className}` : "file-badge"} style={{ background: color }}>
      {label}
    </span>
  );
}

// Evenly spaced hues around the wheel, so a handful of spaces never land on
// near-identical colours the way a random hash-to-hue mapping can.
const SPACE_DOT_HUES = [30, 200, 260, 90, 330, 160, 15, 250];

/** A stable colour for a space's sidebar dot, keyed off its id -- no colour column to store or edit. */
export function colorForSpace(id: string): string {
  let hash = 0;
  for (let i = 0; i < id.length; i++) hash = (hash * 31 + id.charCodeAt(i)) | 0;
  const hue = SPACE_DOT_HUES[Math.abs(hash) % SPACE_DOT_HUES.length];
  return `oklch(62% 0.14 ${hue})`;
}
