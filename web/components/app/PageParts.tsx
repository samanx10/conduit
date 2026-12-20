import type { ReactNode } from "react";

import { cn } from "@/lib/utils";

/**
 * Page building blocks shared by every /app screen:
 * a two-tone header, two-column sections split by hairlines, and stat strips.
 */

export function PageHeader({
  eyebrow,
  title,
  tone,
  description,
  actions,
}: {
  eyebrow?: ReactNode;
  title: ReactNode;
  /** Second line of the title, in the dim tone. */
  tone?: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
}) {
  return (
    <header className="flex flex-col gap-6 pb-8 md:flex-row md:items-end md:justify-between">
      <div className="min-w-0">
        {eyebrow ? <div className="mb-4 flex flex-wrap items-center gap-2 text-xs text-muted">{eyebrow}</div> : null}
        <h1 className="text-xl leading-[1.15] font-normal tracking-[-0.035em] text-balance text-fg">
          {title}
          {tone ? <span className="block text-dim">{tone}</span> : null}
        </h1>
        {description ? <p className="mt-3 max-w-2xl text-sm text-muted">{description}</p> : null}
      </div>
      {actions ? <div className="flex shrink-0 flex-wrap items-center gap-2">{actions}</div> : null}
    </header>
  );
}

/** A row of the page: title and blurb on the left, content on the right. */
export function Section({
  title,
  description,
  aside,
  children,
  className,
}: {
  title: ReactNode;
  description?: ReactNode;
  aside?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return (
    <section
      className={cn(
        "grid gap-5 border-t border-line py-8 lg:grid-cols-[15rem_minmax(0,1fr)] lg:gap-10",
        className,
      )}
    >
      <div>
        <h2 className="text-sm font-medium text-fg">{title}</h2>
        {description ? <p className="mt-1.5 text-sm text-muted">{description}</p> : null}
        {aside ? <div className="mt-4">{aside}</div> : null}
      </div>
      <div className="min-w-0">{children}</div>
    </section>
  );
}

export type Stat = { label: string; value: ReactNode; hint?: ReactNode };

/** Big numbers with small labels, split by vertical rules. No boxes. */
export function StatStrip({ stats, className }: { stats: Stat[]; className?: string }) {
  return (
    <div className="@container">
      <dl className={cn("grid grid-cols-2 gap-y-6 wrap-anywhere @xl:grid-cols-4", className)}>
        {stats.map((stat, i) => (
          <div key={stat.label} className={cn("flex flex-col-reverse gap-1 pr-4", i > 0 && "@xl:border-l @xl:border-line @xl:pl-6")}>
            <dt className="text-xs text-muted">
              {stat.label}
              {stat.hint ? <span className="text-dim"> · {stat.hint}</span> : null}
            </dt>
            <dd className="font-mono text-lg tracking-tight text-fg">{stat.value}</dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

/** An empty state: what's missing, and the one action that fixes it. */
export function EmptyState({
  icon,
  title,
  description,
  action,
}: {
  icon: ReactNode;
  title: string;
  description: ReactNode;
  action?: ReactNode;
}) {
  return (
    <div className="flex flex-col items-center rounded-lg border border-dashed border-line-strong px-6 py-14 text-center">
      <div className="mb-4 text-dim [&_svg]:size-5">{icon}</div>
      <h3 className="text-base font-medium text-fg">{title}</h3>
      <p className="mt-1.5 max-w-sm text-sm text-muted">{description}</p>
      {action ? <div className="mt-6">{action}</div> : null}
    </div>
  );
}
