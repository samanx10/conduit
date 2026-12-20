import type { Metadata } from "next";

import { AppShell } from "@/components/app/AppShell";

export const metadata: Metadata = {
  title: "App",
  robots: { index: false },
};

/**
 * Protected shell. The frame (sidebar, header, account menu) is product-owned:
 * components/app/AppShell. Each page also checks the session itself (lib/session.ts).
 */
export default function AppLayout({ children }: LayoutProps<"/app">) {
  return <AppShell>{children}</AppShell>;
}
