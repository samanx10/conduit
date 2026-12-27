import { ExternalLink } from "lucide-react";

import { CodeBlock } from "@/components/app/governance/CodeBlock";
import { Section } from "@/components/app/PageParts";
import { ExportYamlButton } from "@/components/app/settings/ExportYamlButton";
import { listPolicies } from "@/lib/approvals";
import { cliQuickStart, managedSummary } from "@/lib/config-as-code";
import { getConnectUrls, listAgents } from "@/lib/governance";
import { site } from "@/lib/site";

/**
 * Settings → Config as code (ADR-011): what it is, the workspace as a
 * conduit.yaml to start from, and the CLI pointed at this gateway. Exporting
 * only reads, so every role sees it; applying a file needs an admin API key.
 */
export async function ConfigAsCodeSection() {
  const [agents, policies, urls] = await Promise.all([listAgents(), listPolicies(), getConnectUrls()]);
  const active = agents.ok ? agents.data.agents.filter((a) => a.revoked_at === null) : [];
  const summary = agents.ok && policies.ok ? managedSummary(active, policies.data.policies) : null;
  return (
    <Section
      title="Config as code"
      description="Keep this workspace's agents and approval rules in a conduit.yaml in your own repo, reviewed like code. The conduit CLI plans and applies the file; anything it manages is marked here, and edits made here show as drift until the next apply."
    >
      <div className="flex flex-col gap-6">
        <div className="flex flex-col items-start gap-3">
          <p className="text-sm text-muted">{summary ?? "Could not read which agents and rules a file manages."}</p>
          <ExportYamlButton />
        </div>
        <CodeBlock label="Quick start" code={cliQuickStart(urls.gateway_url)} />
        <p className="text-xs text-muted">
          Documents, notification channels, retention, model keys and members are not managed in code yet.{" "}
          <a
            href={site.links.configAsCode}
            target="_blank"
            rel="noreferrer"
            className="inline-flex items-center gap-1 text-accent underline-offset-4 hover:underline"
          >
            Read the guide
            <ExternalLink aria-hidden="true" className="size-3" />
          </a>
        </p>
      </div>
    </Section>
  );
}
