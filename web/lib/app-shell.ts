import {
  BookOpen,
  Bot,
  FileText,
  KeyRound,
  LayoutDashboard,
  MessageSquareQuote,
  ScrollText,
  Search,
  Settings,
  ShieldCheck,
  Wrench,
} from "lucide-react";
import type { LucideIcon } from "lucide-react";

import { site } from "@/lib/site";

/**
 * The /app sidebar. The single source for its links: AppShell renders exactly this.
 * To add a page, add an item here and a route under app/app/<segment>/page.tsx.
 */
export type AppNavItem = {
  href: string;
  label: string;
  icon: LucideIcon;
  /** Match the path exactly (section roots like /app) instead of by prefix. */
  exact?: boolean;
  external?: boolean;
};

export type AppNavGroup = { title: string; items: AppNavItem[]; bottom?: boolean };

export const appNav: AppNavGroup[] = [
  {
    title: "Workspace",
    items: [{ href: "/app", label: "Overview", icon: LayoutDashboard, exact: true }],
  },
  {
    title: "Knowledge",
    items: [
      { href: "/app/documents", label: "Documents", icon: FileText },
      { href: "/app/retrieval", label: "Retrieval", icon: Search },
      { href: "/app/ask", label: "Ask", icon: MessageSquareQuote },
    ],
  },
  {
    title: "Governance",
    items: [
      { href: "/app/agents", label: "Agents", icon: Bot },
      { href: "/app/tools", label: "Tools", icon: Wrench },
      { href: "/app/grants", label: "Grants", icon: KeyRound },
      { href: "/app/approvals", label: "Approvals", icon: ShieldCheck },
      { href: "/app/audit", label: "Audit", icon: ScrollText },
    ],
  },
  {
    title: "Settings",
    bottom: true,
    items: [
      { href: "/app/settings", label: "Settings", icon: Settings },
      { href: site.links.github, label: "Source and docs", icon: BookOpen, external: true },
    ],
  },
];
