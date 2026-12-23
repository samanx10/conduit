"use client";

import { type ReactNode, useState } from "react";

import { Button } from "@/components/ui/button";

type Row = { id: string; groups: string[]; content: ReactNode };
export type Filter = { value: string; label: string };

const ALL = "";

/**
 * A bordered list with a row of filter chips above it.
 *
 * Two ways to use it:
 * - Client-side: pass `rows`; each row's `groups` says which chips it belongs
 *   to, and the counts are counted from the rows.
 * - Server-side: pass `active`, `onActiveChange` and `counts`, and render the
 *   already-filtered body as `children`. Use this when the list is paged on
 *   the server, so counts cover every page, not the loaded one (Documents).
 */
export function FilteredList({
  label,
  filters,
  rows = [],
  header,
  active: controlled,
  onActiveChange,
  counts,
  total,
  children,
  toolbar,
}: {
  label: string;
  filters: Filter[];
  rows?: Row[];
  header?: ReactNode;
  active?: string;
  onActiveChange?: (value: string) => void;
  /** Per-filter counts, for the server-side mode. */
  counts?: Record<string, number>;
  /** The "All" count, for the server-side mode. */
  total?: number;
  /** The filtered body, for the server-side mode. */
  children?: ReactNode;
  /** Controls on the chip row's right (a search box). */
  toolbar?: ReactNode;
}) {
  const [own, setOwn] = useState(ALL);
  const active = controlled ?? own;
  const choose = (value: string) => (onActiveChange ? onActiveChange(value) : setOwn(value));
  const serverSide = children !== undefined;
  const countOf = (value: string) =>
    value === ALL
      ? (total ?? rows.length)
      : (counts?.[value] ?? rows.filter((r) => r.groups.includes(value)).length);
  const visible = active === ALL ? rows : rows.filter((row) => row.groups.includes(active));
  const shown = serverSide ? countOf(active) : visible.length;
  const activeLabel = filters.find((f) => f.value === active)?.label;

  return (
    <div className="@container overflow-hidden rounded-md border border-line bg-surface">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line p-2">
        <div role="group" aria-label={`Filter ${label}`} className="flex flex-wrap gap-1">
          {[{ value: ALL, label: "All" }, ...filters].map((f) => (
            <Button
              key={f.value || "all"}
              size="sm"
              variant="ghost"
              aria-pressed={active === f.value}
              className="aria-pressed:bg-raised aria-pressed:text-accent"
              onClick={() => choose(f.value)}
            >
              {f.label}
              <span className="font-mono text-xs">{countOf(f.value)}</span>
            </Button>
          ))}
        </div>
        {toolbar}
      </div>
      <p className="sr-only" role="status">
        {shown} of {countOf(ALL)} {label} {activeLabel ? `(${activeLabel.toLowerCase()})` : ""} shown
      </p>
      {serverSide ? (
        children
      ) : visible.length ? (
        <>
          {header}
          <ol className="divide-y divide-line">
            {visible.map((row) => (
              <li key={row.id}>{row.content}</li>
            ))}
          </ol>
        </>
      ) : (
        <p className="flex flex-wrap items-center gap-3 p-4 text-sm text-muted">
          No matching {label}.
          <Button variant="link" onClick={() => choose(ALL)}>
            Show all {label}
          </Button>
        </p>
      )}
    </div>
  );
}
