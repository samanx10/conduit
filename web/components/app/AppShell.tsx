import Link from "next/link";
import { type ReactNode, Suspense } from "react";

import { signOut } from "@/app/app/actions";
import { ShellBreadcrumb } from "@/components/app/ShellHeader";
import { PendingBadge } from "@/components/app/oversight/PendingBadge";
import { NavLink, UserMenu } from "@/components/app/SidebarNav";
import { WorkspaceSwitcher } from "@/components/app/WorkspaceSwitcher";
import { LogoMark } from "@/components/ui/Logo";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuItem,
  SidebarMenuSkeleton,
  SidebarProvider,
  SidebarTrigger,
} from "@/components/ui/sidebar";
import { Toaster } from "@/components/ui/sonner";
import { appNav } from "@/lib/app-shell";
import { getCurrentUser } from "@/lib/session";
import { pendingInvitesFor } from "@/lib/workspace-db";
import { cn } from "@/lib/utils";

/**
 * Conduit's /app frame (kit contract): an inset shell. The sidebar sits on the
 * canvas; each page is a white panel ruled with hairlines. Links come from
 * lib/app-shell.ts. Anything that reads the session streams in behind Suspense,
 * so the frame itself renders immediately.
 *
 * The header names the page (breadcrumb) and shows the persistent demo banner;
 * the Approvals link carries the live pending count; the footer switches
 * workspaces. app/app/error.tsx
 * and loading.tsx render inside this frame, so a failing page keeps the shell.
 */
export function AppShell({ children }: { children: ReactNode }) {
  return (
    <SidebarProvider className="app">
      <Sidebar variant="inset" role="navigation" aria-label="Workspace">
        <SidebarHeader className="px-3 pt-4">
          <Link href="/app" className="flex items-center gap-2.5 rounded-md px-1 py-1">
            <span className="grid size-7 place-items-center rounded-md border border-line bg-surface text-fg">
              <LogoMark size={16} />
            </span>
            <span className="grid leading-tight">
              <span className="text-sm font-medium tracking-[-0.02em] text-fg">Conduit</span>
              <Suspense fallback={<span className="h-4 w-24 rounded-xs bg-raised" />}>
                <WorkspaceName />
              </Suspense>
            </span>
          </Link>
        </SidebarHeader>

        <SidebarContent className="px-1">
          {appNav.map((group) => (
            <SidebarGroup key={group.title} className={cn(group.bottom && "mt-auto")}>
              <SidebarGroupLabel className="text-2xs tracking-wider text-dim uppercase">{group.title}</SidebarGroupLabel>
              <SidebarGroupContent>
                <SidebarMenu>
                  {group.items.map(({ href, label, icon: Icon, exact, external }) => (
                    <NavLink
                      key={href}
                      href={href}
                      label={label}
                      icon={<Icon />}
                      exact={exact}
                      external={external}
                      trailing={href === "/app/approvals" ? <PendingBadge /> : undefined}
                    />
                  ))}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          ))}
        </SidebarContent>

        <SidebarFooter className="p-3">
          <SidebarMenu>
            <SidebarMenuItem>
              <Suspense fallback={<SidebarMenuSkeleton showIcon />}>
                <Switcher />
              </Suspense>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <Suspense fallback={<SidebarMenuSkeleton showIcon />}>
                <AccountMenu />
              </Suspense>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarFooter>
      </Sidebar>

      <SidebarInset className="bg-surface md:border md:border-line">
        <header className="flex h-12 shrink-0 items-center gap-3 border-b border-line px-4">
          <SidebarTrigger className="-ml-1 text-muted" />
          <Suspense fallback={null}>
            <ShellBreadcrumb />
          </Suspense>
        </header>
        <Suspense fallback={null}>
          <DemoBanner />
        </Suspense>
        <main id="main" className="mx-auto w-full max-w-6xl flex-1 px-5 py-8 md:px-10 md:py-10">
          {children}
        </main>
      </SidebarInset>
      <Toaster />
    </SidebarProvider>
  );
}

async function WorkspaceName() {
  const user = await getCurrentUser();
  return (
    <span className="truncate text-xs text-muted">{user?.isDemo ? "Demo workspace" : (user?.workspaceName ?? "")}</span>
  );
}

/**
 * Every demo page says, in the same place, that nothing here can be changed
 * and where to get a workspace that can (audit CUX-07). Write controls on
 * the page are disabled by DemoLock; the gateway refuses them anyway.
 */
async function DemoBanner() {
  const user = await getCurrentUser();
  if (!user?.isDemo) return null;
  return (
    <div role="status" className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-accent-line bg-accent-soft px-4 py-2 text-sm">
      <span className="text-fg">You&apos;re in the read-only demo. Everything is sample data, and changes are turned off.</span>
      <Link href="/signup" className="font-medium text-accent underline-offset-4 hover:underline">
        Create your workspace
      </Link>
    </div>
  );
}

async function Switcher() {
  const user = await getCurrentUser();
  if (!user) return null;
  const invites = user.isDemo ? [] : await pendingInvitesFor(user.email, user.emailVerified);
  return (
    <WorkspaceSwitcher
      isDemo={user.isDemo}
      current={user.workspaceId ? { id: user.workspaceId, name: user.workspaceName ?? user.workspaceId, role: user.workspaceRole } : null}
      workspaces={user.memberships.map((m) => ({ id: m.organizationId, name: m.organizationName, role: m.role }))}
      invites={invites.map((i) => ({ id: i.id, name: i.organizationName }))}
    />
  );
}

async function AccountMenu() {
  const user = await getCurrentUser();
  if (!user) return null;
  return (
    <UserMenu
      name={user.isDemo ? "Demo session" : user.name}
      detail={user.isDemo ? "Sample data only" : (user.email ?? "")}
      image={user.image}
      signOut={signOut}
    />
  );
}
