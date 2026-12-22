// Number and time formatting. Deterministic and locale-free,
// so server-rendered and prerendered HTML is identical everywhere. Relative time takes `now`
// as an argument; only the client component <RelativeTime> passes the real clock.

/** `220 ms`, `1.42 s`, `1m 04s`. */
export function formatDuration(ms: number): string {
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)} s`;
  const totalSeconds = Math.round(ms / 1000);
  const minutes = Math.floor(totalSeconds / 60);
  return `${minutes}m ${String(totalSeconds % 60).padStart(2, "0")}s`;
}

export function formatCount(n: number): string {
  return String(n).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
}

/** Tiles only: `12.4k` from 10,000 up (show the exact value in a tooltip). */
export function formatCompact(n: number): string {
  if (n < 10_000) return formatCount(n);
  if (n < 1_000_000) return `${(n / 1000).toFixed(1).replace(/\.0$/, "")}k`;
  return `${(n / 1_000_000).toFixed(1).replace(/\.0$/, "")}M`;
}

/** Under 20 samples a percentage overstates certainty: `2 of 2`. Otherwise `93%`, `99.4%`. */
export function formatRate(part: number, whole: number): string {
  if (whole === 0) return "—";
  if (whole < 20) return `${part} of ${whole}`;
  const pct = (part / whole) * 100;
  return pct >= 99 && pct < 100 ? `${pct.toFixed(1)}%` : `${Math.round(pct)}%`;
}

export function formatScore(score: number | null): string {
  return score === null ? "—" : score.toFixed(2);
}

/** `1 chunk`, `2 chunks`. Pass the plural for irregular words. */
export function plural(n: number, one: string, many = `${one}s`): string {
  return `${formatCount(n)} ${n === 1 ? one : many}`;
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

/** `now`, `42s ago`, `3m ago`, `5h ago`, then `Dec 1` (UTC). */
export function formatRelative(iso: string, now: number): string {
  const t = Date.parse(iso);
  const seconds = Math.max(0, Math.round((now - t) / 1000));
  if (seconds < 5) return "now";
  if (seconds < 60) return `${seconds}s ago`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
  if (seconds < 86_400) return `${Math.floor(seconds / 3600)}h ago`;
  const d = new Date(t);
  return `${MONTHS[d.getUTCMonth()]} ${d.getUTCDate()}`;
}

/**
 * `2026-12-01 16:47 UTC`: the absolute value behind every relative time. Converted to UTC
 * first, so an offset timestamp (`…T22:17:00+05:30`) isn't shown as its local wall time
 * labelled UTC. Not a timestamp: `—`.
 */
export function formatTimestamp(iso: string): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return "—";
  return `${new Date(t).toISOString().slice(0, 16).replace("T", " ")} UTC`;
}
