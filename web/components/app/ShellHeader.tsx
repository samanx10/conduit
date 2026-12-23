"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { Fragment } from "react";

import { appNav } from "@/lib/app-shell";
import { breadcrumbsFor } from "@/lib/breadcrumbs";

const NAV = appNav.flatMap((g) => g.items.map(({ href, label, exact, external }) => ({ href, label, exact, external })));

/** The header's page name and, below a section, a link back to it. */
export function ShellBreadcrumb() {
  const pathname = usePathname();
  const crumbs = breadcrumbsFor(pathname, NAV);
  return (
    <nav aria-label="Breadcrumb" className="min-w-0">
      <ol className="flex min-w-0 items-center gap-1.5 text-sm">
        {crumbs.map((c, i) => (
          <Fragment key={`${c.label}-${i}`}>
            {i > 0 ? (
              <li aria-hidden="true" className="text-dim">
                /
              </li>
            ) : null}
            <li className="min-w-0 truncate">
              {c.href ? (
                <Link href={c.href} className="text-muted hover:text-fg">
                  {c.label}
                </Link>
              ) : (
                <span aria-current="page" className="text-fg">
                  {c.label}
                </span>
              )}
            </li>
          </Fragment>
        ))}
      </ol>
    </nav>
  );
}
