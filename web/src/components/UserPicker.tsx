import { useEffect, useRef, useState } from "react";
import { api, type UserSuggestion } from "../api";

// An email input that suggests existing accounts. Free text stays valid: an
// address with no account is how an invite is sent, so a suggestion is a
// shortcut, never a requirement.
export function UserPicker({
  spaceId, path = "", value, onChange, onSubmit, exclude = [],
}: {
  spaceId: string;
  path?: string;
  value: string;
  onChange: (email: string) => void;
  onSubmit: () => void;
  exclude?: string[];
}) {
  const [suggestions, setSuggestions] = useState<UserSuggestion[]>([]);
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const seq = useRef(0);

  useEffect(() => {
    if (!open) return;
    const mine = ++seq.current;
    const t = window.setTimeout(async () => {
      try {
        const res = await api.memberCandidates(spaceId, value.trim(), path);
        if (mine !== seq.current) return;
        const skip = new Set(exclude.map((e) => e.toLowerCase()));
        setSuggestions((res.users ?? []).filter((u) => !skip.has(u.email.toLowerCase())));
        setActive(-1);
      } catch {
        // Suggestions are optional; typing a full address still works.
        if (mine === seq.current) setSuggestions([]);
      }
    }, 150);
    return () => window.clearTimeout(t);
    // exclude is compared by content: a fresh array each parent render would refetch.
  }, [open, value, spaceId, path, exclude.join("\n")]);

  function pick(u: UserSuggestion) {
    onChange(u.email);
    setOpen(false);
  }

  function onKeyDown(e: React.KeyboardEvent<HTMLInputElement>) {
    const shown = open && suggestions.length > 0;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      if (!open) setOpen(true);
      else if (shown) setActive((i) => (i + 1) % suggestions.length);
    } else if (e.key === "ArrowUp" && shown) {
      e.preventDefault();
      setActive((i) => (i <= 0 ? suggestions.length - 1 : i - 1));
    } else if (e.key === "Escape" && open) {
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
    } else if (e.key === "Enter") {
      e.preventDefault();
      if (shown && active >= 0) pick(suggestions[active]);
      else {
        setOpen(false);
        onSubmit();
      }
    }
  }

  return (
    <div className="dropdown user-picker" style={{ flex: 1 }}>
      <input
        className="input"
        style={{ width: "100%" }}
        placeholder="Name or email address"
        value={value}
        autoComplete="off"
        role="combobox"
        aria-expanded={open && suggestions.length > 0}
        aria-autocomplete="list"
        onChange={(e) => { onChange(e.target.value); setOpen(true); }}
        onFocus={() => setOpen(true)}
        onBlur={() => setOpen(false)}
        onKeyDown={onKeyDown}
      />
      {open && suggestions.length > 0 && (
        <div className="dropdown-menu" role="listbox">
          {suggestions.map((u, i) => (
            <button
              key={u.id}
              type="button"
              role="option"
              aria-selected={i === active}
              className={i === active ? "active" : undefined}
              // mousedown, not click: the input's blur would close the menu first.
              onMouseDown={(e) => { e.preventDefault(); pick(u); }}
              onMouseEnter={() => setActive(i)}
            >
              <span>{u.displayName || u.email}</span>
              {u.displayName && <span className="hint">{u.email}</span>}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
