import { Suspense } from "react";

import { AskForm } from "@/components/app/knowledge/AskForm";
import { corpusState } from "@/components/app/knowledge/corpus-state";
import { NothingToSearch } from "@/components/app/knowledge/NothingToSearch";
import { PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import { getModelKey } from "@/lib/knowledge-actions";

export type AskSearch = { q?: string | string[] };

export function AskPage({ user, searchParams }: { user: WorkspaceUser; searchParams: Promise<AskSearch> }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Ask"
        description="Questions answered from this workspace's documents, every claim cited to a chunk. When the documents don't cover it, the answer says so."
      />
      <Suspense fallback={<Skeleton className="h-28 w-full" />}>
        <Ask isDemo={user.isDemo} searchParams={searchParams} />
      </Suspense>
    </>
  );
}

async function Ask({ isDemo, searchParams }: { isDemo: boolean; searchParams: Promise<AskSearch> }) {
  const [params, key, corpus] = await Promise.all([searchParams, getModelKey(), corpusState(isDemo)]);
  if (corpus.known && corpus.ready === 0) return <NothingToSearch total={corpus.total} />;
  const model = key.ok && key.data.configured && key.data.provider ? key.data.provider : "fake";
  const q = (Array.isArray(params.q) ? params.q[0] : params.q) ?? "";
  return <AskForm key={q} model={model} initialQuestion={q.slice(0, 2000)} starters={corpus.starters} />;
}
