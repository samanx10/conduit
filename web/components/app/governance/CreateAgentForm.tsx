"use client";

import { useId, useState, useTransition } from "react";

import { createAgent } from "@/app/app/governance-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { GroupChoices } from "@/components/app/governance/GroupChoices";
import { type Revealed, SecretDialog } from "@/components/app/governance/SecretDialog";
import { Tag } from "@/components/app/StatusBadge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Spinner } from "@/components/ui/spinner";
import { parseGroups, SAMPLE_TOOLS } from "@/lib/governance-format";
import type { PresetRow, ToolRow } from "@/lib/governance";
import { groupByServer } from "@/lib/upstreams";
import { cn } from "@/lib/utils";

/**
 * Create an agent in one step (audit CUX-03, CPR-05): pick a preset (or tick
 * tools for a custom one), optionally name it, and get its grants, its
 * secret, an MCP key and every client's config in the same request. The name
 * defaults to the preset's slug.
 */
export function CreateAgentForm({
  presets,
  tools,
  tracebaseUrl,
  workspaceGroups = [],
}: {
  presets: PresetRow[];
  tools: ToolRow[];
  tracebaseUrl: string;
  /** Slugs of the workspace's groups (Settings → Groups). */
  workspaceGroups?: readonly string[];
}) {
  const [slug, setSlug] = useState(presets[0]?.slug ?? "custom");
  const preset = presets.find((p) => p.slug === slug) ?? presets[0];
  const [custom, setCustom] = useState<string[]>([]);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [groups, setGroups] = useState("");
  const [samplePeople, setSamplePeople] = useState<boolean | null>(null);
  const [mcpKey, setMcpKey] = useState<boolean | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [revealed, setRevealed] = useState<Revealed | null>(null);
  const [pending, start] = useTransition();
  const ids = { name: useId(), description: useId(), groups: useId(), sample: useId(), key: useId() };

  const isCustom = preset?.slug === "custom";
  const usable = tools.filter((t) => t.available && t.enabled);
  const selected = isCustom ? custom : (preset?.tools.map((t) => t.name) ?? []);
  const offersSample = isCustom ? selected.some((t) => SAMPLE_TOOLS.includes(t)) : Boolean(preset?.sample_people);
  const wantSample = samplePeople ?? offersSample;
  // Tracebase connects with the client secret (a connection string); the
  // desktop clients need the key.
  const wantKey = mcpKey ?? !preset?.tracebase;

  function choose(next: string) {
    setSlug(next);
    setSamplePeople(null);
    setMcpKey(null);
    setError(null);
  }

  function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!preset) return;
    if (isCustom && custom.length === 0) {
      setError("Pick at least one tool, or start from a preset.");
      return;
    }
    start(async () => {
      setError(null);
      const res = await createAgent({
        preset: preset.slug,
        name: name.trim() || undefined,
        description,
        grants: isCustom ? custom : undefined,
        groups: parseGroups(groups),
        samplePeople: offersSample ? wantSample : false,
        mcpKey: wantKey,
      });
      if (!res.ok) {
        setError(res.error);
        return;
      }
      const { agent, clientSecret, mcpKey: key, mcpKeyError, connect } = res.data;
      setRevealed({
        kind: "created",
        agentId: agent.id,
        agentName: agent.name,
        clientId: agent.client_id,
        clientSecret,
        mcpKey: key ?? undefined,
        mcpKeyError,
        connect,
        grants: agent.grants,
        tracebase: preset.tracebase,
      });
      setName("");
      setDescription("");
      setGroups("");
    });
  }

  return (
    <>
      <DemoLock min="admin" className="w-full">
        <form onSubmit={submit} className="flex flex-col gap-6" aria-describedby={error ? "create-agent-error" : undefined}>
          <fieldset className="grid gap-2">
            <legend className="mb-2 text-xs font-medium text-muted">Start from</legend>
            <div className="grid gap-2 sm:grid-cols-2">
              {presets.map((p) => (
                <label
                  key={p.slug}
                  className={cn(
                    "flex cursor-pointer flex-col gap-1.5 rounded-md border p-3 transition-colors duration-100 has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-accent",
                    p.slug === slug ? "border-fg bg-surface" : "border-line hover:border-line-strong",
                  )}
                >
                  <span className="flex items-center gap-2">
                    <input
                      type="radio"
                      name="preset"
                      aria-label={p.title}
                      aria-describedby={`preset-${p.slug}-description`}
                      value={p.slug}
                      checked={p.slug === slug}
                      onChange={() => choose(p.slug)}
                      className="size-3.5 accent-fg"
                    />
                    <span className="text-sm font-medium text-fg">{p.title}</span>
                  </span>
                  <span id={`preset-${p.slug}-description`} className="text-13 text-muted">
                    {p.description}
                  </span>
                  {p.tools.length ? (
                    <span className="flex flex-wrap gap-1">
                      {p.tools.map((t) => (
                        <ToolTag key={t.name} name={t.name} risk={t.risk} />
                      ))}
                    </span>
                  ) : null}
                </label>
              ))}
            </div>
          </fieldset>

          {isCustom ? (
            <fieldset className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-2">
              <legend className="mb-2 text-xs font-medium text-muted">Tools</legend>
              {usable.length === 0 ? <p className="text-13 text-muted">No tools are available on this gateway.</p> : null}
              {groupByServer(usable).map(([server, rows]) => (
                <div key={server ?? ""} className="grid grid-cols-[minmax(0,1fr)] gap-2">
                  {server ? <p className="mt-2 font-mono text-xs text-muted">{server}</p> : null}
                {rows.map((t) => {
                  const id = `custom-${t.name}`;
                  const on = custom.includes(t.name);
                  return (
                    <div key={t.name} className="flex items-start gap-2.5">
                      <Checkbox
                        id={id}
                        checked={on}
                        onCheckedChange={(v) => setCustom((cur) => (v === true ? [...cur, t.name] : cur.filter((x) => x !== t.name)))}
                        className="mt-0.5"
                      />
                      <label htmlFor={id} className="grid min-w-0 cursor-pointer gap-0.5">
                        <span className="flex flex-wrap items-center gap-1.5">
                          <span className="font-mono text-13 break-all text-fg">{t.name}</span>
                          <RiskTag risk={t.effective_risk} />
                          {SAMPLE_TOOLS.includes(t.name) ? <Tag>mock data</Tag> : null}
                        </span>
                        <span className="text-13 wrap-anywhere text-muted">{t.description}</span>
                      </label>
                    </div>
                  );
                })}
                </div>
              ))}
            </fieldset>
          ) : null}

          <div className="grid gap-4 sm:grid-cols-2">
            <div className="grid gap-1.5">
              <Label htmlFor={ids.name}>Name</Label>
              <Input
                id={ids.name}
                value={name}
                onChange={(e) => setName(e.target.value)}
                maxLength={80}
                placeholder={preset ? `${preset.slug} (default)` : "agent"}
                autoComplete="off"
              />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor={ids.description}>Description (optional)</Label>
              <Input
                id={ids.description}
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                maxLength={500}
                placeholder="What it's for"
                autoComplete="off"
              />
            </div>
            <div className="grid gap-1.5 sm:col-span-2">
              <Label htmlFor={ids.groups}>Document groups (optional)</Label>
              <Input
                id={ids.groups}
                value={groups}
                onChange={(e) => setGroups(e.target.value)}
                placeholder="hr, finance"
                autoComplete="off"
                aria-describedby={`${ids.groups}-hint`}
              />
              <p id={`${ids.groups}-hint`} className="text-xs text-muted">
                Comma separated. The agent can read documents restricted to these groups. Without groups it reads only documents open to
                everyone in the workspace.
              </p>
              <GroupChoices value={groups} onChange={setGroups} known={workspaceGroups} describedBy={`${ids.groups}-hint`} />
            </div>
          </div>

          <div className="grid gap-2.5">
            {offersSample ? (
              <div className="flex items-start gap-2.5">
                <Checkbox id={ids.sample} checked={wantSample} onCheckedChange={(v) => setSamplePeople(v === true)} className="mt-0.5" />
                <Label htmlFor={ids.sample} className="grid gap-0.5 text-13 font-normal text-fg">
                  Add sample people
                  <span className="text-muted">
                    lookup_user and reset_password read a directory. This adds a fictional company&apos;s people to try them; remove them
                    in Settings.
                  </span>
                </Label>
              </div>
            ) : null}
            <div className="flex items-start gap-2.5">
              <Checkbox id={ids.key} checked={wantKey} onCheckedChange={(v) => setMcpKey(v === true)} className="mt-0.5" />
              <Label htmlFor={ids.key} className="grid gap-0.5 text-13 font-normal text-fg">
                Create an MCP key for Claude Code, Cursor and Claude Desktop
                <span className="text-muted">They send a fixed header and can&apos;t refresh a token. The key lasts 90 days and can be revoked.</span>
              </Label>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-3">
            <Button type="submit" variant="primary" disabled={pending || !preset}>
              {pending ? <Spinner /> : null}
              {pending ? "Creating…" : "Create agent"}
            </Button>
            <p id="create-agent-error" role="alert" className="text-sm text-danger empty:hidden">
              {error}
            </p>
          </div>
        </form>
      </DemoLock>
      <SecretDialog revealed={revealed} tracebaseUrl={tracebaseUrl} onDone={() => setRevealed(null)} />
    </>
  );
}

export function RiskTag({ risk }: { risk: string }) {
  if (risk === "high") return <Tag className="border-accent-line text-accent">needs approval</Tag>;
  return <Tag>low risk</Tag>;
}

function ToolTag({ name, risk }: { name: string; risk: string }) {
  return (
    <Tag className={cn("font-mono", risk === "high" && "border-accent-line text-accent")}>
      {name}
      {risk === "high" ? <span className="sr-only"> (needs approval)</span> : null}
    </Tag>
  );
}
