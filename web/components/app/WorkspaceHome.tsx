import { Suspense } from "react";

import { apiGet } from "@/lib/api";
import { product } from "@/lib/product";
import type { CurrentUser } from "@/lib/session";

/**
 * Conduit's /app page (kit contract). It shows what the gateway actually holds
 * for this tenant: the documents it ingested, with the quality report the
 * worker wrote. Loading the corpus is still a command, not a button, so the
 * empty state says so rather than offering an action that does nothing.
 */
export function WorkspaceHome({ user, sampleRequested }: { user: CurrentUser; sampleRequested: boolean }) {
  return (
    <div className="flex flex-col gap-10">
      <div>
        <p className="text-sm text-muted">
          {user.isDemo ? "Demo workspace. Resets every night." : capitalize(product.workspaceNoun)}
        </p>
        <h1 className="mt-1 text-xl font-semibold tracking-tight text-fg">{user.workspaceName}</h1>
        <p className="mt-1 font-mono text-xs text-muted">tenant {user.workspaceId}</p>
      </div>

      <Suspense fallback={<Panel title="Documents">Loading…</Panel>}>
        <Documents sampleRequested={sampleRequested} />
      </Suspense>
    </div>
  );
}

export function WorkspaceHomeSkeleton() {
  return (
    <div aria-hidden="true" className="flex flex-col gap-10">
      <div className="h-12 w-48 rounded-sm bg-sunken" />
      <div className="h-56 rounded-md border border-line" />
    </div>
  );
}

type DocumentRow = {
  id: string;
  title: string;
  status: "pending" | "ingesting" | "ready" | "failed";
  page_count: number | null;
  chunks: number;
  quality: { warnings?: string[] } | null;
  error: string | null;
};

async function Documents({ sampleRequested }: { sampleRequested: boolean }) {
  const result = await apiGet<{ documents: DocumentRow[] }>("/v1/documents");

  if (!result.ok) {
    return (
      <Panel title="Documents">
        <p className="text-sm text-muted">
          Gateway not reachable ({result.error}
          {result.status ? `, ${result.status}` : ""}). Start it with{" "}
          <code className="font-mono text-xs text-fg">go run ./cmd/gateway</code> in{" "}
          <code className="font-mono text-xs text-fg">gateway/</code>.
        </p>
      </Panel>
    );
  }

  const documents = result.data.documents;
  if (documents.length === 0) {
    return (
      <Panel title="Documents">
        <p className="text-sm text-muted">
          {sampleRequested ? "Noted. " : null}
          {product.emptyState.description}
        </p>
        <pre className="mt-4 overflow-x-auto rounded-sm bg-sunken p-3 font-mono text-xs text-fg">
          {`cd ingest\nuv run python -m ingest.seed\nuv run python -m ingest.worker --drain`}
        </pre>
        <p className="mt-3 text-xs text-muted">
          Upload from the browser lands with the gateway&apos;s ingest endpoint. Nothing here is faked.
        </p>
      </Panel>
    );
  }

  return (
    <Panel title={`Documents (${documents.length})`}>
      <table className="w-full text-left text-sm">
        <thead className="text-xs text-muted">
          <tr>
            <th className="pb-2 font-medium">Title</th>
            <th className="pb-2 font-medium">Status</th>
            <th className="pb-2 text-right font-medium">Pages</th>
            <th className="pb-2 text-right font-medium">Chunks</th>
            <th className="pb-2 font-medium">Quality</th>
          </tr>
        </thead>
        <tbody>
          {documents.map((doc) => (
            <tr key={doc.id} className="border-t border-line align-top">
              <td className="py-2 pr-4 text-fg">{doc.title}</td>
              <td className="py-2 pr-4">
                <StatusChip status={doc.status} />
              </td>
              <td className="py-2 pr-4 text-right font-mono text-xs text-muted">{doc.page_count ?? "—"}</td>
              <td className="py-2 pr-4 text-right font-mono text-xs text-muted">{doc.chunks}</td>
              <td className="py-2 text-xs text-muted">
                {doc.error ?? doc.quality?.warnings?.join("; ") ?? "clean"}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </Panel>
  );
}

function StatusChip({ status }: { status: DocumentRow["status"] }) {
  const tone =
    status === "ready"
      ? "bg-ok-soft text-ok"
      : status === "failed"
        ? "bg-danger-soft text-danger"
        : "bg-sunken text-muted";
  return (
    <span className={`inline-flex items-center rounded-full px-2 py-0.5 font-mono text-2xs ${tone}`}>
      {status}
    </span>
  );
}

function Panel({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section aria-label={title} className="rounded-md border border-line p-4">
      <h2 className="mb-3 text-sm font-medium text-fg">{title}</h2>
      {children}
    </section>
  );
}

function capitalize(value: string) {
  return value.charAt(0).toUpperCase() + value.slice(1);
}
