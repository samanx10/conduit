import { FileText } from "lucide-react";
import Link from "next/link";

import { DemoLock } from "@/components/app/DemoLock";
import { LoadSampleButton } from "@/components/app/knowledge/LoadSampleButton";
import { EmptyState } from "@/components/app/PageParts";
import { buttonVariants } from "@/components/ui/button";
import { getSampleStatus } from "@/lib/documents";

/** Ask and Retrieval before any document is ready: say why, and offer the two ways to fix it. */
export async function NothingToSearch({ total }: { total: number }) {
  if (total > 0) {
    return (
      <EmptyState
        icon={<FileText />}
        title="Nothing is ready to search yet"
        description="Your documents are still being ingested, or none could be read. Their status is on the Documents page."
        action={
          <Link href="/app/documents" className={buttonVariants({ variant: "secondary" })}>
            Open documents
          </Link>
        }
      />
    );
  }
  const sample = await getSampleStatus();
  return (
    <EmptyState
      icon={<FileText />}
      title="No documents to search"
      description="Questions are answered only from this workspace's documents. Upload your own, or load twelve sample documents to try it."
      action={
        <div className="flex flex-col items-center gap-3">
          <DemoLock min="member">
            <LoadSampleButton initial={sample.ok ? sample.data : null} />
          </DemoLock>
          <Link href="/app/documents" className="text-sm text-accent underline-offset-4 hover:underline">
            Upload documents
          </Link>
        </div>
      }
    />
  );
}
