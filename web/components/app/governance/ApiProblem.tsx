import Link from "next/link";

import { RetryButton } from "@/components/app/RetryButton";
import { describeApiProblem } from "@/lib/api-problem";

/**
 * Why a gateway read failed, in words that match the cause (audit CUX-08):
 * offline, session expired, not allowed, not found, conflict, rate limited or
 * a server error with a reference. Retry re-renders the page (router.refresh).
 * The hint about starting the gateway shows in development builds only.
 */
export function ApiProblem({
  status,
  error,
  next,
  code,
  requestId,
}: {
  status: number | null;
  error: string;
  next: string;
  code?: string | null;
  requestId?: string | null;
}) {
  const p = describeApiProblem(status, error, code);
  const dev = process.env.NODE_ENV === "development";
  return (
    <div role="alert" className="flex flex-col gap-3 rounded-md border border-line p-4 text-sm">
      <div>
        <p className="font-medium text-fg">{p.title}</p>
        <p className="mt-1 text-muted">{p.body}</p>
      </div>
      {p.devHint && dev ? (
        <p className="text-xs text-muted">
          Local dev: start it with <code className="font-mono text-fg">go run ./cmd/gateway</code> in{" "}
          <code className="font-mono text-fg">gateway/</code> ({error}
          {status ? `, ${status}` : ""}).
        </p>
      ) : null}
      {requestId && (p.kind === "server" || p.kind === "other" || p.kind === "unreachable") ? (
        <p className="text-xs text-muted">
          Reference <code className="font-mono text-fg">{requestId}</code>
        </p>
      ) : null}
      {p.retry || p.signIn ? (
        <div className="flex flex-wrap items-center gap-3">
          {p.retry ? <RetryButton /> : null}
          {p.signIn ? (
            <Link href={`/login?next=${encodeURIComponent(next)}`} className="text-accent underline-offset-4 hover:underline">
              Sign in again
            </Link>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
