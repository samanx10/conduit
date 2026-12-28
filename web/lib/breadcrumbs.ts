/**
 * The /app header's page title and breadcrumb, from the path and the sidebar's
 * links (lib/app-shell.ts), so every page has its name above the fold on a
 * phone without each page repeating it (audit CUX-25).
 *
 * Pure: no imports, so the node test runner loads it as is.
 */

export type Crumb = { label: string; href: string | null };
export type NavEntry = { href: string; label: string; exact?: boolean; external?: boolean };

/** Segments after a known page that are ids or sub-pages get a plain label. */
const SUB_PAGE_LABELS: Record<string, string> = { new: "New", edit: "Edit" };

/** Pages reached by a link from outside the app, so not in the sidebar. */
const UNLISTED_LABELS: Record<string, string> = { "/app/cli": "CLI sign-in", "/app/slack/link": "Link Slack account" };

export function breadcrumbsFor(pathname: string, nav: readonly NavEntry[]): Crumb[] {
  const path = pathname.replace(/\/+$/, "") || "/";
  const pages = nav.filter((n) => !n.external && n.href.startsWith("/app"));
  // Longest matching link wins: /app/documents beats /app.
  const match = pages
    .filter((n) => (n.exact ? path === n.href : path === n.href || path.startsWith(`${n.href}/`)))
    .sort((a, b) => b.href.length - a.href.length)[0];
  if (UNLISTED_LABELS[path]) return [{ label: UNLISTED_LABELS[path], href: null }];
  if (!match) return [{ label: "Overview", href: null }];
  if (path === match.href) return [{ label: match.label, href: null }];
  const rest = path.slice(match.href.length + 1).split("/").filter(Boolean);
  const last = rest[rest.length - 1] ?? "";
  return [
    { label: match.label, href: match.href },
    { label: SUB_PAGE_LABELS[last] ?? "Details", href: null },
  ];
}
