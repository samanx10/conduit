import { ArrowRight } from "lucide-react";
import Link from "next/link";
import { Suspense } from "react";

import { PageHeader, Section, StatStrip } from "@/components/app/PageParts";
import { GatewayUnreachable, NoDocuments } from "@/components/app/pages/DocumentsPage";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { pendingApprovals } from "@/lib/approvals";
import { listDocuments } from "@/lib/documents";
import { formatCount } from "@/lib/format";
import { product } from "@/lib/product";

/** /app: the workspace at a glance. Every number here is counted from the gateway, not stored. */
export function OverviewPage({ user, sampleRequested }: { user: WorkspaceUser; sampleRequested: boolean }) {
  return (
    <>
      <PageHeader
        eyebrow={user.isDemo ? "Demo workspace. Resets every night." : capitalize(product.workspaceNoun)}
        title={user.workspaceName ?? user.workspaceId}
        description={<span className="font-mono text-xs">tenant {user.workspaceId}</span>}
      />
      <Section title="Corpus" description="Documents the ingest worker has processed for this tenant.">
        <Suspense fallback={<Skeleton className="h-16 w-full" />}>
          <Corpus sampleRequested={sampleRequested} />
        </Suspense>
      </Section>
      <Section title="Approvals" description="High-risk tool calls held at the risk gate until a person decides.">
        <Suspense fallback={<Skeleton className="h-16 w-full" />}>
          <PendingApprovals />
        </Suspense>
      </Section>
    </>
  );
}

async function PendingApprovals() {
  const result = await pendingApprovals();
  if (!result.ok) {
    return <p className="text-sm text-muted">Couldn&apos;t read the approvals inbox ({result.error}).</p>;
  }
  return (
    <div className="flex flex-col gap-6">
      <StatStrip stats={[{ label: "Waiting for a decision", value: formatCount(result.data) }]} />
      <div>
        <Button asChild size="sm">
          <Link href="/app/approvals">
            {result.data > 0 ? "Review held calls" : "Open approvals"}
            <ArrowRight />
          </Link>
        </Button>
      </div>
    </div>
  );
}

async function Corpus({ sampleRequested }: { sampleRequested: boolean }) {
  const result = await listDocuments();
  if (!result.ok) return <GatewayUnreachable error={result.error} status={result.status} />;
  const documents = result.data.documents;
  if (documents.length === 0) return <NoDocuments sampleRequested={sampleRequested} />;

  const ready = documents.filter((d) => d.status === "ready").length;
  const failed = documents.filter((d) => d.status === "failed").length;
  const chunks = documents.reduce((sum, d) => sum + d.chunks, 0);
  return (
    <div className="flex flex-col gap-6">
      <StatStrip
        stats={[
          { label: "Documents", value: formatCount(documents.length) },
          { label: "Ready", value: formatCount(ready) },
          { label: "Failed", value: formatCount(failed) },
          { label: "Chunks", value: formatCount(chunks) },
        ]}
      />
      <div>
        <Button asChild size="sm">
          <Link href="/app/documents">
            View documents
            <ArrowRight />
          </Link>
        </Button>
      </div>
    </div>
  );
}

function capitalize(value: string) {
  return value.charAt(0).toUpperCase() + value.slice(1);
}
