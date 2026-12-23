import { deletePolicy } from "@/app/app/approval-actions";
import { ActionButton } from "@/components/app/ActionButton";
import { DemoLock } from "@/components/app/DemoLock";
import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { PolicyForm } from "@/components/app/oversight/PolicyForm";
import { Section } from "@/components/app/PageParts";
import { Tag } from "@/components/app/StatusBadge";
import { listPolicies } from "@/lib/approvals";
import { isSystemTool, POLICY_MODES, ttlLabel } from "@/lib/approvals-format";
import { formatTimestamp } from "@/lib/format";
import { listAgents, listTools } from "@/lib/governance";

/**
 * Approval rules (approval_policies): by default a high-risk tool holds and a
 * low-risk one runs. A rule changes that for one tool, for every agent or one.
 * The gateway applies them at the risk gate (stage 6); system tools have none.
 */
export async function PolicyEditor() {
  const [policies, tools, agents] = await Promise.all([listPolicies(), listTools(), listAgents()]);
  if (!policies.ok) return <ApiProblem status={policies.status} error={policies.error} next="/app/approvals?view=rules" />;
  const toolRows = tools.ok ? tools.data.tools.filter((t) => t.enabled && !isSystemTool(t.name)) : [];
  const agentRows = agents.ok ? agents.data.agents.filter((a) => !a.revoked_at).map((a) => ({ id: a.id, name: a.name })) : [];
  const rules = policies.data.policies;
  const modeLabel = new Map<string, string>(POLICY_MODES.map((m) => [m.mode, m.label]));

  return (
    <>
      <Section
        title="Rules"
        description="Without a rule, high-risk tools wait for approval and low-risk tools run. A rule for one agent wins over a rule for every agent."
        className="border-t-0 pt-2"
      >
        {rules.length === 0 ? (
          <p className="rounded-md border border-dashed border-line-strong p-4 text-sm text-muted">
            No rules yet. Every tool follows its risk level.
          </p>
        ) : (
          <div className="overflow-x-auto rounded-md border border-line">
            <table className="w-full text-sm">
              <caption className="sr-only">Approval rules</caption>
              <thead className="border-b border-line text-left text-xs text-muted">
                <tr>
                  <th scope="col" className="px-3 py-2 font-normal">Tool</th>
                  <th scope="col" className="px-3 py-2 font-normal">Agent</th>
                  <th scope="col" className="px-3 py-2 font-normal">Rule</th>
                  <th scope="col" className="px-3 py-2 font-normal">Waits</th>
                  <th scope="col" className="px-3 py-2 font-normal">Changed</th>
                  <th scope="col" className="px-3 py-2 font-normal"><span className="sr-only">Remove</span></th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {rules.map((rule) => (
                  <tr key={rule.id}>
                    <td className="px-3 py-2 font-mono text-xs text-fg">{rule.tool}</td>
                    <td className="px-3 py-2 text-fg">{rule.agent_name ?? (rule.agent_id ? rule.agent_id.slice(0, 8) : "Every agent")}</td>
                    <td className="px-3 py-2">
                      <span className="text-fg">{modeLabel.get(rule.mode) ?? rule.mode}</span>
                      {rule.require_distinct_from_creator ? (
                        <Tag className="ml-2">second approver</Tag>
                      ) : null}
                    </td>
                    <td className="px-3 py-2 text-muted">{rule.mode === "hold" ? ttlLabel(rule.ttl_seconds) : "—"}</td>
                    <td className="px-3 py-2 font-mono text-2xs text-muted">{formatTimestamp(rule.updated_at).replace(" UTC", "")}</td>
                    <td className="px-3 py-2 text-right">
                      <DemoLock min="admin" hint={false}>
                        <ActionButton
                          action={deletePolicy}
                          fields={{ policy_id: rule.id }}
                          label="Remove"
                          pendingLabel="Removing…"
                          variant="ghost"
                        />
                      </DemoLock>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Section>
      <Section title="Add or change a rule" description="Saving a rule for a tool and agent that already have one replaces it. Every change is in Audit, under Admin changes.">
        <PolicyForm tools={toolRows.map((t) => ({ name: t.name, risk: t.risk }))} agents={agentRows} />
      </Section>
    </>
  );
}
