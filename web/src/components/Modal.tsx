import { useEffect, useRef, type ReactNode } from "react";

export function Modal({
  title, subtitle, children, onClose, onConfirm, confirmLabel = "OK", danger, wide,
}: {
  title: string;
  subtitle?: string;
  children: ReactNode;
  onClose: () => void;
  onConfirm?: () => void;
  confirmLabel?: string;
  danger?: boolean;
  wide?: boolean;
}) {
  const dialog = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const before = document.activeElement as HTMLElement | null;
    dialog.current?.querySelector<HTMLElement>("input, button, select, textarea, [href], [tabindex]:not([tabindex='-1'])")?.focus();
    return () => { before?.focus(); };
  }, []);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      // Marked handled so a full-screen viewer underneath does not close too.
      if (e.key === "Escape") { e.preventDefault(); onClose(); }
      // Enter on a button presses that button: on Cancel it must not confirm.
      if (e.key === "Enter" && onConfirm && !(e.target instanceof HTMLTextAreaElement)
        && !(e.target instanceof Element && e.target.closest("button, summary"))) onConfirm();
      if (e.key === "Tab" && dialog.current) {
        const items = Array.from(dialog.current.querySelectorAll<HTMLElement>("input, button, select, textarea, [href], [tabindex]:not([tabindex='-1'])")).filter((x) => !x.hasAttribute("disabled"));
        if (!items.length) return;
        const first = items[0], last = items[items.length - 1];
        if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
        else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
      }
    };
    window.addEventListener("keydown", onKey);
    return () => { window.removeEventListener("keydown", onKey); };
  }, [onClose, onConfirm]);

  return (
    <div className="modal-backdrop" onClick={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div ref={dialog} className={`modal${wide ? " wide" : ""}`} role="dialog" aria-modal="true" aria-label={title}>
        <h2>{title}</h2>
        {subtitle && <p className="sub">{subtitle}</p>}
        {children}
        <div className="modal-actions">
          <button className="btn" onClick={onClose}>{onConfirm ? "Cancel" : "Close"}</button>
          {onConfirm && (
            <button className={`btn ${danger ? "danger" : "primary"}`} onClick={onConfirm}>
              {confirmLabel}
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
