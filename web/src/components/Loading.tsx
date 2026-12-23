/** Says what is being waited for. The text matters: with reduced motion the spinner stands still. */
export function Loading({ children }: { children: string }) {
  return (
    <div className="loading" role="status">
      <span className="spin" aria-hidden="true" />
      <span>{children}</span>
    </div>
  );
}
