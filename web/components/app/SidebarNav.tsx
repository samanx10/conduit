"use client";

import { ChevronsUpDown, LogOut } from "lucide-react";
import Link from "next/link";
import { usePathname } from "next/navigation";
import { type ReactNode, Suspense } from "react";

import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { SidebarMenuButton, SidebarMenuItem } from "@/components/ui/sidebar";

type NavLinkProps = {
  href: string;
  icon: ReactNode;
  label: string;
  /** Match the path exactly (section roots like /app) instead of by prefix. */
  exact?: boolean;
  external?: boolean;
  trailing?: ReactNode;
};

/**
 * A sidebar link that knows when it's the current page. The pathname is runtime data,
 * so the active state streams in under Suspense; the prerendered shell shows plain links.
 */
export function NavLink(props: NavLinkProps) {
  return (
    <Suspense fallback={<NavLinkView {...props} active={false} />}>
      <ActiveNavLink {...props} />
    </Suspense>
  );
}

function ActiveNavLink(props: NavLinkProps) {
  const pathname = usePathname();
  const { href, exact = false, external = false } = props;
  const active = !external && (exact ? pathname === href : pathname === href || pathname.startsWith(`${href}/`));
  return <NavLinkView {...props} active={active} />;
}

function NavLinkView({ href, icon, label, external = false, trailing, active }: NavLinkProps & { active: boolean }) {
  return (
    <SidebarMenuItem>
      <SidebarMenuButton asChild isActive={active} tooltip={label}>
        {external ? (
          <a href={href} target="_blank" rel="noreferrer">
            {icon}
            <span>{label}</span>
            {trailing}
          </a>
        ) : (
          <Link href={href} aria-current={active ? "page" : undefined}>
            {icon}
            <span>{label}</span>
            {trailing}
          </Link>
        )}
      </SidebarMenuButton>
    </SidebarMenuItem>
  );
}

export function UserMenu({
  name,
  detail,
  image,
  signOut,
}: {
  name: string;
  detail: string;
  image: string | null;
  signOut: () => Promise<void>;
}) {
  const initials = name
    .split(/\s+/)
    .map((part) => part[0])
    .join("")
    .slice(0, 2)
    .toUpperCase();
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <SidebarMenuButton size="lg" className="data-[state=open]:bg-sidebar-accent">
          <Avatar className="size-8 rounded-lg">
            {image ? <AvatarImage src={image} alt="" /> : null}
            <AvatarFallback className="rounded-lg bg-raised font-mono text-2xs text-fg">{initials || "?"}</AvatarFallback>
          </Avatar>
          <span className="grid flex-1 text-left leading-tight">
            <span className="truncate text-sm text-fg">{name}</span>
            <span className="truncate text-xs text-muted">{detail}</span>
          </span>
          <ChevronsUpDown className="ml-auto size-4 text-muted" />
        </SidebarMenuButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent side="top" align="start" className="w-(--radix-dropdown-menu-trigger-width) min-w-56">
        <DropdownMenuLabel className="font-normal">
          <span className="block text-sm text-fg">{name}</span>
          <span className="block text-xs text-muted">{detail}</span>
        </DropdownMenuLabel>
        <DropdownMenuSeparator />
        <form action={signOut}>
          <DropdownMenuItem asChild>
            <button type="submit" className="w-full">
              <LogOut />
              Sign out
            </button>
          </DropdownMenuItem>
        </form>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
