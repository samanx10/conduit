import Link from "next/link";
import { type ReactNode, Suspense } from "react";

import { signOut } from "@/app/app/actions";
import { NavLink, UserMenu } from "@/components/app/SidebarNav";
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
import { appNav } from "@/lib/app-shell";
import { getCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/**
 * Conduit's /app frame (kit contract): an inset shell. The sidebar sits on the
 * canvas; each page is a white panel ruled with hairlines. Links come from
 * lib/app-shell.ts. Anything that reads the session streams in behind Suspense,
 * so the frame itself renders immediately.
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
                    <NavLink key={href} href={href} label={label} icon={<Icon />} exact={exact} external={external} />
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
                <AccountMenu />
              </Suspense>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarFooter>
      </Sidebar>

      <SidebarInset className="bg-surface md:border md:border-line">
        <header className="flex h-12 shrink-0 items-center gap-2 border-b border-line px-4">
          <SidebarTrigger className="-ml-1 text-muted" />
        </header>
        <main id="main" className="mx-auto w-full max-w-6xl flex-1 px-5 py-8 md:px-10 md:py-10">
          {children}
        </main>
      </SidebarInset>
    </SidebarProvider>
  );
}

async function WorkspaceName() {
  const user = await getCurrentUser();
  return (
    <span className="truncate text-xs text-muted">{user?.isDemo ? "Demo workspace" : (user?.workspaceName ?? "")}</span>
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
