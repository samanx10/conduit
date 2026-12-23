import { PageSkeleton } from "@/components/app/WorkspaceGate";

/** Shown inside the shell while a page's server components load. */
export default function AppLoading() {
  return (
    <div role="status" aria-live="polite">
      <span className="sr-only">Loading…</span>
      <PageSkeleton />
    </div>
  );
}
