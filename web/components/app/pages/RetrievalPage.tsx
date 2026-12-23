import { Suspense } from "react";

import { corpusState } from "@/components/app/knowledge/corpus-state";
import { NothingToSearch } from "@/components/app/knowledge/NothingToSearch";
import { RetrievalDebugger } from "@/components/app/knowledge/RetrievalDebugger";
import { PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import { getDocument, isDocumentId } from "@/lib/documents";

export type RetrievalSearch = { q?: string | string[]; doc?: string | string[] };

const one = (v: string | string[] | undefined) => (Array.isArray(v) ? v[0] : v) ?? "";

export function RetrievalPage({ user, searchParams }: { user: WorkspaceUser; searchParams: Promise<RetrievalSearch> }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Retrieval"
        description="One query, ranked four ways: vector, keyword, fused and reranked, side by side. Only chunks your groups can read appear in any column."
      />
      <Suspense fallback={<Skeleton className="h-9 w-full" />}>
        <Debugger isDemo={user.isDemo} searchParams={searchParams} />
      </Suspense>
    </>
  );
}

async function Debugger({ isDemo, searchParams }: { isDemo: boolean; searchParams: Promise<RetrievalSearch> }) {
  const params = await searchParams;
  const q = one(params.q).slice(0, 2000);
  const docId = one(params.doc);
  const [corpus, doc] = await Promise.all([corpusState(isDemo), isDocumentId(docId) ? getDocument(docId) : null]);
  if (corpus.known && corpus.ready === 0) return <NothingToSearch total={corpus.total} />;
  const only = doc?.ok ? { id: doc.data.id, title: doc.data.title } : null;
  // A new ?q= or ?doc= is a new run, so the key remounts the debugger.
  return <RetrievalDebugger key={`${q}|${only?.id ?? ""}`} initialQuery={q} starters={corpus.starters} only={only} />;
}
