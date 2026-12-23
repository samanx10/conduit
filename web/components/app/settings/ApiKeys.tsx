import { DemoLock } from "@/components/app/DemoLock";
import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { Section } from "@/components/app/PageParts";
import { CreateApiKeyForm, RevokeApiKeyButton } from "@/components/app/settings/WorkspaceControls";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Badge } from "@/components/ui/badge";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getConnectUrls } from "@/lib/governance";
import { listApiKeys } from "@/lib/workspace";
import { roleAtLeast } from "@/lib/workspace-role";

/**
 * Settings → API keys (Phase 8 W1 item 7): workspace keys for scripts and CI
 * against the /v1 API. Admins only; a key is shown once.
 */
export async function ApiKeysSection({ user }: { user: WorkspaceUser }) {
  if (user.isDemo || !roleAtLeast(user.workspaceRole, "admin")) return null;
  const [keys, urls] = await Promise.all([listApiKeys(), getConnectUrls()]);
  return (
    <Section
      title="API keys"
      description="For scripts and CI that call the Conduit API. Agents don't use these: they connect with their own credentials."
    >
      <div className="flex flex-col gap-6">
        <DemoLock min="admin" className="w-full">
          <CreateApiKeyForm gatewayUrl={urls.gateway_url} />
        </DemoLock>
        {!keys.ok ? (
          <ApiProblem status={keys.status} error={keys.error} code={keys.code} requestId={keys.requestId} next="/app/settings" />
        ) : keys.data.api_keys.length === 0 ? (
          <p className="text-sm text-muted">No keys yet.</p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead>Name</TableHead>
                <TableHead>Scope</TableHead>
                <TableHead>Key</TableHead>
                <TableHead>Last used</TableHead>
                <TableHead>Expires</TableHead>
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {keys.data.api_keys.map((k) => (
                <TableRow key={k.id} className={k.revoked_at ? "text-muted" : undefined}>
                  <TableCell className={k.revoked_at ? "line-through" : "text-fg"}>{k.name}</TableCell>
                  <TableCell>
                    <Badge>{k.scope}</Badge>
                  </TableCell>
                  <TableCell className="font-mono text-xs" aria-label={`Key ending in ${k.last4}`}>
                    cdk_…{k.last4}
                  </TableCell>
                  <TableCell className="font-mono text-xs text-muted">{k.last_used_at ? k.last_used_at.slice(0, 16).replace("T", " ") : "Never"}</TableCell>
                  <TableCell className="font-mono text-xs text-muted">{k.expires_at ? k.expires_at.slice(0, 10) : "Never"}</TableCell>
                  <TableCell>
                    {k.revoked_at ? (
                      <span className="text-xs text-muted">Revoked {k.revoked_at.slice(0, 10)}</span>
                    ) : (
                      <RevokeApiKeyButton id={k.id} name={k.name} />
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </div>
    </Section>
  );
}
