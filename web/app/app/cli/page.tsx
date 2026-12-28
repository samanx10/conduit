import type { Metadata } from "next";
import { Suspense } from "react";

import { CliLoginPage } from "@/components/app/pages/CliLoginPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "CLI sign-in" };

export default function Page({ searchParams }: PageProps<"/app/cli">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      {searchParams.then(({ code }) => {
        const value = typeof code === "string" ? code.trim().toUpperCase() : "";
        return (
          <RequireWorkspace next={value ? `/app/cli?code=${encodeURIComponent(value)}` : "/app/cli"}>
            {(user) => <CliLoginPage user={user} code={value} />}
          </RequireWorkspace>
        );
      })}
    </Suspense>
  );
}
