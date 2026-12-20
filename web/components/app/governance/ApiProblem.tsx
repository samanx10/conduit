import Link from "next/link";

import { GatewayUnreachable } from "@/components/app/pages/DocumentsPage";

/**
 * The two ways a governance read fails: the session's API token was refused
 * (expired: sign in again) or the gateway is down. Signed-out users never get
 * here; RequireWorkspace sends them to /login first.
 */
export function ApiProblem({ status, error, next }: { status: number | null; error: string; next: string }) {
  if (status === 401) {
    return (
      <p role="alert" className="rounded-md border border-line p-4 text-sm text-muted">
        Your session expired.{" "}
        <Link href={`/login?next=${encodeURIComponent(next)}`} className="text-accent underline-offset-4 hover:underline">
          Sign in again
        </Link>{" "}
        to keep managing this workspace.
      </p>
    );
  }
  return <GatewayUnreachable error={error} status={status} />;
}
