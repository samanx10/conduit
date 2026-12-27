"use client";

import { Info } from "lucide-react";
import { useActionState, useRef, useState } from "react";
import { toast } from "sonner";

import { savePolicy } from "@/app/app/approval-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { fieldStyles, Input } from "@/components/ui/input";
import type { ActionState } from "@/lib/action-state";
import { POLICY_MODES, type PolicyMode } from "@/lib/approvals-format";
import { NEXT_APPLY } from "@/lib/config-as-code";
import { cn } from "@/lib/utils";

type Option = { id: string; name: string };

/** A rule a config file manages: its tool, its agent (null for every agent) and the file. */
export type ManagedRuleRef = { tool: string; agentId: string | null; source: string | null };

/**
 * Add or change one approval rule: for a tool (and optionally one agent),
 * hold calls for a person, let them run, or refuse them. A held rule can set
 * how long calls wait and require someone other than the agent's creator to
 * approve. Saving a rule for the same tool and agent replaces it; when a
 * config file manages that rule, one line says the next apply puts it back.
 */
export function PolicyForm({
  tools,
  agents,
  managed = [],
}: {
  tools: { name: string; risk: string }[];
  agents: Option[];
  managed?: ManagedRuleRef[];
}) {
  const [mode, setMode] = useState<PolicyMode>("hold");
  const [tool, setTool] = useState("");
  const [agentId, setAgentId] = useState("");
  const form = useRef<HTMLFormElement>(null);
  const [state, action, pending] = useActionState(async (prev: ActionState, data: FormData) => {
    const next = await savePolicy(prev, data);
    if (!next.error) {
      toast.success("Rule saved. New calls follow it within a few seconds.");
      form.current?.reset();
      setMode("hold");
      setTool("");
      setAgentId("");
    }
    return next;
  }, { error: null });
  const replacing = managed.find((m) => m.tool === tool && (m.agentId ?? "") === agentId);

  const select = cn(fieldStyles, "h-8 pr-6");
  return (
    <DemoLock min="admin">
      <form
        ref={form}
        action={action}
        className="flex flex-col gap-4 rounded-md border border-line p-4"
        aria-label="Add or change a rule"
      >
        <div className="flex flex-wrap gap-3">
          <label className="flex flex-col gap-1 text-xs text-muted">
            Tool
            <select name="tool" required value={tool} onChange={(e) => setTool(e.target.value)} className={cn(select, "w-52 font-mono")}>
              <option value="" disabled>
                Pick a tool
              </option>
              {tools.map((t) => (
                <option key={t.name} value={t.name}>
                  {t.name}
                  {t.risk === "high" ? " (high risk)" : ""}
                </option>
              ))}
            </select>
          </label>
          <label className="flex flex-col gap-1 text-xs text-muted">
            Agent
            <select name="agent_id" value={agentId} onChange={(e) => setAgentId(e.target.value)} className={cn(select, "w-52")}>
              <option value="">Every agent</option>
              {agents.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </select>
          </label>
        </div>
        {replacing ? (
          <p className="flex items-start gap-1.5 text-xs text-muted">
            <Info aria-hidden="true" className="mt-0.5 size-3 shrink-0" />
            <span>
              This rule is managed in code{replacing.source ? <> by <span className="font-mono">{replacing.source}</span></> : null}. You
              can still save it here. {NEXT_APPLY}
            </span>
          </p>
        ) : null}
        <fieldset className="flex flex-col gap-2">
          <legend className="mb-1 text-xs text-muted">What happens to the call</legend>
          {POLICY_MODES.map((m) => (
            <label key={m.mode} className="flex items-start gap-2 text-sm text-fg">
              <input
                type="radio"
                name="mode"
                value={m.mode}
                checked={mode === m.mode}
                onChange={() => setMode(m.mode)}
                className="mt-1 accent-[var(--color-fg)]"
              />
              <span>
                {m.label}
                <span className="block text-xs text-muted">{m.help}</span>
              </span>
            </label>
          ))}
        </fieldset>
        {mode === "hold" ? (
          <div className="flex flex-wrap items-end gap-4">
            <label className="flex flex-col gap-1 text-xs text-muted">
              Wait for a decision (minutes)
              <Input name="ttl_minutes" type="number" min={1} max={43_200} placeholder="Default" className="w-40" />
            </label>
            <label className="flex items-center gap-2 pb-1.5 text-sm text-fg">
              <Checkbox name="require_distinct" />
              Someone other than the agent&apos;s creator must approve
            </label>
          </div>
        ) : null}
        {mode === "allow" ? (
          <p className="text-xs text-muted">
            Allowed calls run at once, with no person in the loop. Every call is still audited.
          </p>
        ) : null}
        <div className="flex flex-wrap items-center gap-3">
          <Button type="submit" variant="primary" disabled={pending}>
            {pending ? "Saving…" : "Save rule"}
          </Button>
          {state.error ? (
            <p role="alert" className="text-sm text-danger">
              {state.error}
            </p>
          ) : null}
        </div>
      </form>
    </DemoLock>
  );
}
