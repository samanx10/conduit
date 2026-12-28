"use client";

import { useId, useState, useTransition } from "react";

import { reviewTools } from "@/app/app/upstream-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { Tag } from "@/components/app/StatusBadge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Spinner } from "@/components/ui/spinner";
import { plural } from "@/lib/format";
import { groupTools, stableJson, type ToolSpec, type UpstreamTool } from "@/lib/upstreams";

/**
 * Deciding which of a server's tools run without approval. Nothing starts
 * selected: the server's own "read only" label is its claim, not a finding.
 * A selection remembers the definition it was made on, so a tool that changes
 * under it drops out and is never accepted unseen.
 */
export function ToolReview({ serverId, syncedAt, tools }: { serverId: string; syncedAt: string | null; tools: UpstreamTool[] }) {
  const [picked, setPicked] = useState<ReadonlyMap<string, string>>(new Map());
  const [error, setError] = useState<string | null>(null);
  // The confirmation belongs to the sync it was made on: after another one it could be untrue.
  const [done, setDone] = useState<{ text: string; syncedAt: string | null } | null>(null);
  const [saving, setSaving] = useState<"low" | "high" | null>(null);
  const [pending, start] = useTransition();

  const groups = groupTools(tools);
  const selected = tools.filter((t) => t.review_state !== "removed" && picked.get(t.name) === t.spec_hash);
  const isPicked = (t: UpstreamTool) => picked.get(t.name) === t.spec_hash;

  function pick(rows: UpstreamTool[], on: boolean) {
    setDone(null);
    setPicked((current) => {
      const next = new Map(current);
      for (const t of rows) {
        if (on) next.set(t.name, t.spec_hash);
        else next.delete(t.name);
      }
      return next;
    });
  }

  function review(risk: "low" | "high") {
    const count = selected.length;
    setSaving(risk);
    start(async () => {
      setError(null);
      setDone(null);
      const res = await reviewTools(
        serverId,
        selected.map((t) => ({ name: t.name, spec_hash: t.spec_hash, risk })),
      );
      if (res.ok) {
        setPicked(new Map());
        const one = count === 1;
        const effect = risk === "low" ? `${one ? "runs" : "run"} without approval` : `${one ? "needs" : "need"} approval`;
        setDone({ text: `${plural(count, "tool")} now ${effect}.`, syncedAt });
      } else {
        setError(
          res.code === "TOOL_CHANGED"
            ? "A tool changed while you were looking, so nothing was saved. Read its new definition here and select again."
            : res.error,
        );
      }
      setSaving(null);
    });
  }

  const shared = { isPicked, pick, disabled: pending };

  return (
    <div className="flex flex-col gap-8">
      <DemoLock min="admin" className="w-full items-stretch">
        {/* Sticks to the bottom so the actions stay in reach in a long list. */}
        <div className="sticky bottom-0 z-10 order-last flex w-full flex-col gap-2 border-t border-line bg-bg py-3">
          <div className="flex flex-wrap items-center gap-2">
            <p aria-live="polite" className="mr-auto text-13 text-muted">
              {selected.length ? `${plural(selected.length, "tool")} selected` : (done?.syncedAt === syncedAt ? done.text : "Select tools to decide how they run.")}
            </p>
            <Button onClick={() => review("high")} disabled={pending || selected.length === 0}>
              {saving === "high" ? <Spinner aria-hidden="true" /> : null}
              Require approval
            </Button>
            <Button variant="primary" onClick={() => review("low")} disabled={pending || selected.length === 0}>
              {saving === "low" ? <Spinner aria-hidden="true" /> : null}
              Run without approval
            </Button>
          </div>
          <p role="alert" className="text-13 text-fail empty:hidden">
            {error}
          </p>
        </div>
        <div className="flex w-full flex-col gap-8">
          <Group
            title="Changed since you reviewed them"
            note="Each waits for approval until you accept its new definition."
            rows={groups.changed}
            {...shared}
          />
          <Group
            title="The server says these only read"
            note="That is the server's claim. Read each description and its arguments before letting it run without approval."
            rows={groups.claimsReadOnly}
            {...shared}
          />
          <Group title="New tools" note="Each call waits for approval until you decide." rows={groups.other} {...shared} />
          <Group title="Reviewed" rows={groups.reviewed} {...shared} />
        </div>
      </DemoLock>
      {groups.removed.length ? (
        <section aria-label="Removed by the server">
          <h3 className="text-sm font-medium text-fg">Removed by the server</h3>
          <p className="mt-1 text-13 text-muted">Agents can&apos;t call these. They return if the server offers them again.</p>
          <ul className="mt-3 flex flex-col gap-1">
            {groups.removed.map((t) => (
              <li key={t.name} className="font-mono text-13 break-all text-muted">
                {t.upstream_name}
              </li>
            ))}
          </ul>
        </section>
      ) : null}
    </div>
  );
}

function Group({
  title,
  note,
  rows,
  isPicked,
  pick,
  disabled,
}: {
  title: string;
  note?: string;
  rows: UpstreamTool[];
  isPicked: (t: UpstreamTool) => boolean;
  pick: (rows: UpstreamTool[], on: boolean) => void;
  disabled: boolean;
}) {
  const allId = useId();
  if (rows.length === 0) return null;
  const count = rows.filter(isPicked).length;
  return (
    <section aria-label={title}>
      <h3 className="text-sm font-medium text-fg">
        {title} <span className="font-normal text-muted tabular-nums">({rows.length})</span>
      </h3>
      {note ? <p className="mt-1 text-13 text-muted">{note}</p> : null}
      {rows.length > 1 ? (
        <div className="mt-3 flex items-center gap-2.5">
          <Checkbox
            id={allId}
            checked={count === rows.length ? true : count ? "indeterminate" : false}
            onCheckedChange={(v) => pick(rows, v === true)}
            disabled={disabled}
          />
          <label htmlFor={allId} className="cursor-pointer text-13 text-muted">
            Select all {rows.length}
          </label>
        </div>
      ) : null}
      <ul className="mt-3 divide-y divide-line border-y border-line">
        {rows.map((t) => (
          <Row key={t.name} tool={t} checked={isPicked(t)} onCheck={(on) => pick([t], on)} disabled={disabled} />
        ))}
      </ul>
    </section>
  );
}

function Row({
  tool,
  checked,
  onCheck,
  disabled,
}: {
  tool: UpstreamTool;
  checked: boolean;
  onCheck: (on: boolean) => void;
  disabled: boolean;
}) {
  const id = useId();
  return (
    <li className="flex items-start gap-2.5 py-3">
      <Checkbox id={id} checked={checked} onCheckedChange={(v) => onCheck(v === true)} disabled={disabled} className="mt-0.5" />
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <label htmlFor={id} className="cursor-pointer font-mono text-13 break-all text-fg">
            {tool.upstream_name}
          </label>
          {tool.review_state === "ok" ? (
            tool.risk === "high" ? (
              <Tag className="border-accent-line text-accent">needs approval</Tag>
            ) : (
              <Tag>runs without approval</Tag>
            )
          ) : null}
        </div>
        {tool.pending ? (
          <>
            <Change before={tool} after={tool.pending} />
            {stableJson(tool.input_schema) === stableJson(tool.pending.input_schema) ? (
              <details className="mt-1 text-13">
                <summary className="w-fit cursor-pointer rounded-xs text-muted hover:text-fg focus-visible:outline-2 focus-visible:outline-accent">
                  Arguments, unchanged
                </summary>
                <div className="mt-2">
                  <Schema label={`Arguments of ${tool.upstream_name}`} value={tool.input_schema} />
                </div>
              </details>
            ) : null}
          </>
        ) : (
          <>
            {/* Not clamped until reviewed: an instruction could hide past the cut. */}
            <p className={`mt-1 text-13 wrap-anywhere text-muted ${tool.review_state === "ok" ? "line-clamp-2" : "whitespace-pre-wrap"}`}>
              {tool.description || "No description."}
            </p>
            <details className="mt-1 text-13">
              <summary className="w-fit cursor-pointer rounded-xs text-muted hover:text-fg focus-visible:outline-2 focus-visible:outline-accent">
                {tool.review_state === "ok" ? "Full description and arguments" : "Arguments"}
              </summary>
              <div className="mt-2 grid gap-2">
                {tool.review_state === "ok" ? (
                  <p className="wrap-anywhere whitespace-pre-wrap text-fg">{tool.description || "No description."}</p>
                ) : null}
                <Schema label={`Arguments of ${tool.upstream_name}`} value={tool.input_schema} />
              </div>
            </details>
          </>
        )}
      </div>
    </li>
  );
}

/** What the server changed, old above new, only for the parts that differ. */
function Change({ before, after }: { before: ToolSpec; after: ToolSpec }) {
  const text = (s: ToolSpec) => ({
    Title: s.title || "None",
    Description: s.description || "None",
    "Server says it only reads": s.read_only_hint ? "Yes" : "No",
    Arguments: stableJson(s.input_schema),
  });
  const was = text(before);
  const now = text(after);
  const parts = (Object.keys(was) as (keyof typeof was)[]).filter((k) => was[k] !== now[k]);
  if (parts.length === 0) {
    return <p className="mt-1 text-13 text-muted">The server changed details Conduit doesn&apos;t show, such as hidden characters.</p>;
  }
  return (
    <dl className="mt-2 grid gap-3">
      {parts.map((part) => (
        <div key={part}>
          <dt className="text-xs font-medium text-muted">{part}</dt>
          <dd className="mt-1 grid gap-2 md:grid-cols-2">
            {(
              [
                ["Before", was[part]],
                ["Now", now[part]],
              ] as const
            ).map(([when, value]) => (
              <div key={when} className="min-w-0 rounded-sm border border-line">
                <p className="border-b border-line px-2 py-1 text-xs text-muted">{when}</p>
                <pre
                  tabIndex={0}
                  aria-label={`${part}, ${when.toLowerCase()}`}
                  className={`max-h-60 overflow-auto p-2 text-xs wrap-anywhere whitespace-pre-wrap text-fg ${part === "Arguments" ? "font-mono" : "font-sans"}`}
                >
                  {value}
                </pre>
              </div>
            ))}
          </dd>
        </div>
      ))}
    </dl>
  );
}

function Schema({ label, value }: { label: string; value: unknown }) {
  return (
    <pre tabIndex={0} aria-label={label} className="max-h-60 overflow-auto rounded-sm border border-line p-2 font-mono text-xs wrap-anywhere whitespace-pre-wrap text-muted">
      {stableJson(value)}
    </pre>
  );
}
