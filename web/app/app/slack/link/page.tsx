import type { Metadata } from "next";
import { Suspense } from "react";

import { SlackLinkPage } from "@/components/app/pages/SlackLinkPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Link Slack account", referrer: "no-referrer" };

export default function Page({ searchParams }: PageProps<"/app/slack/link">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      {searchParams.then(({ code }) => {
        const value = typeof code === "string" && /^[\w-]{43}$/.test(code) ? code : "";
        return (
          <RequireWorkspace next={value ? `/app/slack/link?code=${value}` : "/app/slack/link"}>
            {(user) => <SlackLinkPage user={user} code={value} />}
          </RequireWorkspace>
        );
      })}
    </Suspense>
  );
}
