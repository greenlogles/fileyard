import { useEffect, type ReactNode } from "react";

export function Modal({
  title, subtitle, children, onClose, onConfirm, confirmLabel = "OK", danger,
}: {
  title: string;
  subtitle?: string;
  children: ReactNode;
  onClose: () => void;
  onConfirm?: () => void;
  confirmLabel?: string;
  danger?: boolean;
}) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
      if (e.key === "Enter" && onConfirm && !(e.target instanceof HTMLTextAreaElement)) onConfirm();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose, onConfirm]);

  return (
    <div className="modal-backdrop" onClick={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div className="modal" role="dialog" aria-modal="true" aria-label={title}>
        <h2>{title}</h2>
        {subtitle && <p className="sub">{subtitle}</p>}
        {children}
        <div className="modal-actions">
          <button className="btn" onClick={onClose}>Cancel</button>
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
