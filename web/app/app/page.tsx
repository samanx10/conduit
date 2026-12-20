import { redirect } from "next/navigation";
import { Suspense } from "react";

import { WorkspaceHome, WorkspaceHomeSkeleton } from "@/components/app/WorkspaceHome";
import { requireUser } from "@/lib/session";

/** Kit route for /app. Header and body are product-specific: components/app/WorkspaceHome. */
export default function AppHome({ searchParams }: PageProps<"/app">) {
  return (
    <Suspense fallback={<WorkspaceHomeSkeleton />}>
      <Home searchParams={searchParams} />
    </Suspense>
  );
}

async function Home({ searchParams }: Pick<PageProps<"/app">, "searchParams">) {
  const user = await requireUser("/app");
  if (!user.workspaceId) redirect("/onboarding");
  const { sample } = await searchParams;
  return <WorkspaceHome user={user} sampleRequested={sample === "requested"} />;
}
