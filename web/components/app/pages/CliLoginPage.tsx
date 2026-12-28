import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { CliDecision } from "@/components/app/CliDecision";
import { PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { apiGet } from "@/lib/api";

/** `GET /v1/cli/logins/{code}` (gateway/internal/server/routes_cli.go). */
type CliLogin = { client_name: string };

export async function CliLoginPage({ user, code }: { user: WorkspaceUser; code: string }) {
  const header = (
    <PageHeader
      eyebrow={user.workspaceName}
      title="Sign in the Conduit CLI"
      description="Approve this only if you just ran conduit init yourself, and the code matches your terminal."
    />
  );
  const result = code ? await apiGet<CliLogin>(`/v1/cli/logins/${encodeURIComponent(code)}`) : null;
  if (result?.ok) {
    return (
      <>
        {header}
        <CliDecision code={code} clientName={result.data.client_name} workspace={user.workspaceName ?? "this workspace"} />
      </>
    );
  }
  return (
    <>
      {header}
      {result && result.status !== 404 && result.status !== 403 ? (
        <ApiProblem status={result.status} error={result.error} next={`/app/cli?code=${encodeURIComponent(code)}`} />
      ) : (
        <form action="/app/cli" className="flex max-w-sm flex-col gap-3 border-t border-line pt-6">
          {result ? (
            <p role="alert" className="text-13 text-fail">
              {result.status === 403
                ? "Approving a sign-in needs the admin role. Ask a workspace admin."
                : "Nothing is waiting under that code. It may have expired or been used."}
            </p>
          ) : null}
          <label htmlFor="cli-code" className="text-xs font-medium text-muted">
            Code from your terminal
          </label>
          <Input
            id="cli-code"
            name="code"
            required
            autoComplete="off"
            spellCheck={false}
            placeholder="ABCD-EFGH"
            maxLength={9}
            className="font-mono text-base uppercase sm:text-sm"
          />
          <Button type="submit" className="self-start">
            Continue
          </Button>
        </form>
      )}
    </>
  );
}
