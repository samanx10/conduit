import { Suspense } from "react";

import { OverviewPage } from "@/components/app/pages/OverviewPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

/** Kit route for /app. The body is product-specific: components/app/pages/OverviewPage. */
export default function AppHome({ searchParams }: PageProps<"/app">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <Home searchParams={searchParams} />
    </Suspense>
  );
}

async function Home({ searchParams }: Pick<PageProps<"/app">, "searchParams">) {
  const { sample } = await searchParams;
  return (
    <RequireWorkspace next="/app">
      {(user) => <OverviewPage user={user} sampleRequested={sample === "requested"} />}
    </RequireWorkspace>
  );
}
