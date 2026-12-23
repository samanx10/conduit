"use client";

import { parseGroups, toggleGroup } from "@/lib/governance-format";
import { cn } from "@/lib/utils";

/**
 * The workspace's groups (Settings → Groups) as toggles under an agent's
 * "Document groups" field: pressing one adds its slug to the comma list or
 * takes it out. The field stays editable; the server action refuses a slug
 * the workspace has no group for.
 */
export function GroupChoices({
  value,
  onChange,
  known,
  describedBy,
}: {
  value: string;
  onChange: (next: string) => void;
  known: readonly string[];
  describedBy?: string;
}) {
  if (known.length === 0) {
    return (
      <p className="text-xs text-muted">
        This workspace has no groups yet. Create them in Settings → Groups, then restrict documents and agents to them.
      </p>
    );
  }
  const chosen = parseGroups(value);
  return (
    <div role="group" aria-label="Groups in this workspace" aria-describedby={describedBy} className="flex flex-wrap gap-1.5">
      {known.map((slug) => {
        const on = chosen.includes(slug);
        return (
          <button
            key={slug}
            type="button"
            aria-pressed={on}
            onClick={() => onChange(toggleGroup(value, slug))}
            className={cn(
              "rounded-xs border px-2 py-0.5 font-mono text-xs transition-colors focus-visible:outline-none focus-visible:shadow-[0_0_0_3px_var(--color-accent-line)]",
              on ? "border-accent-line bg-accent-soft text-accent" : "border-line text-muted hover:border-line-hover hover:text-fg",
            )}
          >
            {slug}
          </button>
        );
      })}
    </div>
  );
}
