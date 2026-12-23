import { useEffect, useRef } from "react";

// Calls fn every ms while the page is visible, and at once when it becomes
// visible again, so a tab left in the background asks for nothing and is
// current the moment it is looked at. A slow answer is waited for, never
// overtaken by the next request.
export function usePoll(fn: () => Promise<unknown>, ms: number) {
  const latest = useRef(fn);
  latest.current = fn;
  useEffect(() => {
    let busy = false;
    const tick = async () => {
      if (busy || document.hidden) return;
      busy = true;
      try { await latest.current(); } catch { /* the next tick retries */ } finally { busy = false; }
    };
    const t = setInterval(() => void tick(), ms);
    const onVisible = () => void tick();
    document.addEventListener("visibilitychange", onVisible);
    return () => { clearInterval(t); document.removeEventListener("visibilitychange", onVisible); };
  }, [ms]);
}
