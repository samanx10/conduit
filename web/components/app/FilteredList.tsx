"use client";

import { type ReactNode, useState } from "react";

import { Button } from "@/components/ui/button";

type Row = { id: string; groups: string[]; content: ReactNode };

export function FilteredList({ label, rows, filters, header }: {
  label: string;
  rows: Row[];
  filters: string[];
  header?: ReactNode;
}) {
  const [active, setActive] = useState("All");
  const visible = active === "All" ? rows : rows.filter((row) => row.groups.includes(active));
  return (
    <div className="@container overflow-hidden rounded-md border border-line bg-surface">
      <div role="group" aria-label={`Filter ${label}`} className="flex flex-wrap gap-1 border-b border-line p-2">
        {["All", ...filters].map((name) => (
          <Button
            key={name}
            size="sm"
            variant="ghost"
            aria-pressed={active === name}
            className="aria-pressed:bg-raised aria-pressed:text-accent"
            onClick={() => setActive(name)}
          >
            {name}
            <span className="font-mono text-xs">{name === "All" ? rows.length : rows.filter((r) => r.groups.includes(name)).length}</span>
          </Button>
        ))}
      </div>
      <p className="sr-only" role="status">{visible.length} of {rows.length} {label} shown</p>
      {visible.length ? (
        <>
          {header}
          <ol className="divide-y divide-line">
            {visible.map((row) => <li key={row.id}>{row.content}</li>)}
          </ol>
        </>
      ) : (
        <p className="flex flex-wrap items-center gap-3 p-4 text-sm text-muted">
          No matching {label}.
          <Button variant="link" onClick={() => setActive("All")}>Show all {label}</Button>
        </p>
      )}
    </div>
  );
}
