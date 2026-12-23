"use client";

import { Search, X } from "lucide-react";
import Link from "next/link";
import { useEffect, useRef, useState, useTransition } from "react";

import { SpaceBadge } from "@/components/app/knowledge/SpaceBadge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { debugSearch } from "@/lib/knowledge-actions";
import { type RankedHit, ranksOf, type SearchDebug } from "@/lib/knowledge";
import { cn } from "@/lib/utils";

type Column = { key: "vector" | "keyword" | "fused" | "reranked"; label: string; note: string };

const COLUMNS: Column[] = [
  { key: "vector", label: "Vector", note: "pgvector · cosine" },
  { key: "keyword", label: "Keyword", note: "Postgres FTS" },
  { key: "fused", label: "Fused", note: "RRF" },
  { key: "reranked", label: "Reranked", note: "second stage" },
];

/**
 * One query, ranked four ways. Selecting a chunk lights it up in every column, and
 * each row says where the chunk sits in the other lists, so you can see which
 * channel found it and which one buried it.
 */
export function RetrievalDebugger({
  initialQuery = "",
  starters = [],
  only = null,
}: {
  /** From `?q=`: filled in and ranked as the page opens. */
  initialQuery?: string;
  /** Queries the loaded sample answers, offered before the first run. */
  starters?: readonly string[];
  /** From "Search within" on a document: show only its passages, ranks unchanged. */
  only?: { id: string; title: string } | null;
}) {
  const [query, setQuery] = useState(initialQuery);
  const [result, setResult] = useState<SearchDebug | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const [pending, startTransition] = useTransition();
  const ran = useRef(false);

  // A link with ?q= (from Ask, or a shared URL) ranks straight away, once.
  useEffect(() => {
    if (ran.current || !initialQuery.trim()) return;
    ran.current = true;
    run(initialQuery);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once, on open
  }, []);

  function run(q: string) {
    setQuery(q);
    // Keep the URL shareable: it reruns this query when opened.
    const url = new URL(window.location.href);
    url.searchParams.set("q", q.trim());
    window.history.replaceState(null, "", url);
    startTransition(async () => {
      const res = await debugSearch(q);
      if (!res.ok) {
        setError(res.error);
        return;
      }
      setError(null);
      setResult(res.data);
      const first = only ? res.data.fused.find((h) => h.document_id === only.id) : res.data.fused[0];
      setSelected(first?.chunk_id ?? null);
    });
  }

  return (
    <div className="flex flex-col gap-6">
      <form
        className="flex flex-col gap-2 sm:flex-row"
        onSubmit={(e) => {
          e.preventDefault();
          run(query);
        }}
      >
        <label htmlFor="retrieval-query" className="sr-only">
          Query
        </label>
        <Input
          id="retrieval-query"
          value={query}
          maxLength={2000}
          placeholder="Ask what an agent would ask"
          onChange={(e) => setQuery(e.target.value)}
          className="h-9 font-mono text-13"
        />
        <Button type="submit" variant="primary" size="lg" disabled={pending || !query.trim()}>
          {pending ? <Spinner /> : <Search />}
          Rank
        </Button>
      </form>
      <p role="alert" className="text-sm text-danger empty:hidden">
        {error}
      </p>

      {only ? (
        <p className="flex flex-wrap items-center gap-2 text-xs text-muted">
          <span>
            Only passages from <span className="text-fg">{only.title}</span>. Ranks are still across every document
            you can read.
          </span>
          <Link
            href={query.trim() ? `/app/retrieval?q=${encodeURIComponent(query.trim())}` : "/app/retrieval"}
            className="inline-flex items-center gap-1 text-accent underline-offset-4 hover:underline"
          >
            <X className="size-3" aria-hidden="true" />
            Show all documents
          </Link>
        </p>
      ) : null}

      {result ? (
        <Results result={only ? keepDocument(result, only.id) : result} selected={selected} onSelect={setSelected} />
      ) : starters.length > 0 ? (
        <div className="rounded-lg border border-dashed border-line-strong px-6 py-10 text-sm text-muted">
          <p>Try one of these against the sample documents:</p>
          <ul className="mt-3 flex flex-col gap-1.5">
            {starters.map((q) => (
              <li key={q}>
                <button
                  type="button"
                  onClick={() => run(q)}
                  className="font-mono text-13 text-fg underline decoration-line-strong underline-offset-4 hover:decoration-accent"
                >
                  {q}
                </button>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </div>
  );
}

/** The debug result with only one document's passages; ranks stay as the gateway gave them. */
function keepDocument(result: SearchDebug, documentId: string): SearchDebug {
  const keep = (list: RankedHit[]) => list.filter((h) => h.document_id === documentId);
  return {
    ...result,
    vector: keep(result.vector),
    keyword: keep(result.keyword),
    fused: keep(result.fused),
    reranked: result.reranked ? keep(result.reranked) : null,
  };
}

function Results({
  result,
  selected,
  onSelect,
}: {
  result: SearchDebug;
  selected: string | null;
  onSelect: (id: string) => void;
}) {
  const chosen =
    selected &&
    [...result.vector, ...result.keyword, ...result.fused, ...(result.reranked ?? [])].find(
      (h) => h.chunk_id === selected,
    );
  const ranks = selected ? ranksOf(result, selected) : null;

  return (
    <div className="flex flex-col gap-4">
      <SpaceBadge space={result.space} degraded={result.degraded} />
      <p className="text-xs text-muted">
        Keyword query <code className="rounded-xs bg-sunken px-1.5 py-0.5 font-mono text-fg">{result.keyword_query || "(no indexable words)"}</code>
        <span className="text-dim"> · </span>RRF k = <span className="font-mono text-fg">{result.rrf_k}</span>
        <span className="text-dim"> · </span>scores compare within a column only
      </p>

      <div className="grid overflow-hidden rounded-lg border border-line bg-surface sm:grid-cols-2 xl:grid-cols-4">
        {COLUMNS.map((col, i) => {
          const list = result[col.key];
          return (
            <section
              key={col.key}
              aria-label={`${col.label} ranking`}
              className={cn(
                "flex min-w-0 flex-col border-line",
                i > 0 && "max-sm:border-t",
                i % 2 === 1 && "sm:border-l",
                i >= 2 && "sm:max-xl:border-t",
                i === 2 && "xl:border-l",
              )}
            >
              <header className="flex items-baseline justify-between gap-2 border-b border-line px-3 py-2.5">
                <h2 className="text-13 font-medium text-fg">{col.label}</h2>
                <span className="font-mono text-2xs text-dim">{col.note}</span>
              </header>
              {list === null ? (
                <p className="px-3 py-4 text-xs text-muted">
                  Off. No reranker is configured on this gateway, so nothing leaves the machine. Set{" "}
                  <code className="font-mono text-fg">RERANKER=overlap</code> for the offline term-overlap reranker.
                </p>
              ) : list.length === 0 ? (
                <p className="px-3 py-4 text-xs text-muted">
                  {col.key === "keyword" ? "No chunk contains these words." : "Nothing visible to you matched."}
                </p>
              ) : (
                <ol className="flex flex-col gap-0.5 p-1.5">
                  {list.map((hit) => (
                    <Row
                      key={hit.chunk_id}
                      hit={hit}
                      column={col.key}
                      result={result}
                      active={hit.chunk_id === selected}
                      onSelect={onSelect}
                    />
                  ))}
                </ol>
              )}
            </section>
          );
        })}
      </div>

      {chosen && ranks ? (
        <article className="rounded-lg border border-accent-line bg-surface p-4">
          <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-xs text-muted">
            <span className="font-mono text-accent">{chosen.chunk_id}</span>
            <span className="text-fg">{chosen.title}</span>
            {chosen.section ? <span>{chosen.section}</span> : null}
            <span className="font-mono">
              vector {ranks.vector ?? "–"} · keyword {ranks.keyword ?? "–"} · fused {ranks.fused ?? "–"}
              {result.reranked ? ` · reranked ${ranks.reranked ?? "–"}` : ""}
            </span>
          </p>
          <p className="mt-3 text-sm whitespace-pre-line text-fg">{chosen.text}</p>
        </article>
      ) : null}
    </div>
  );
}

function Row({
  hit,
  column,
  result,
  active,
  onSelect,
}: {
  hit: RankedHit;
  column: Column["key"];
  result: SearchDebug;
  active: boolean;
  onSelect: (id: string) => void;
}) {
  const ranks = ranksOf(result, hit.chunk_id);
  // Where this chunk went next: a channel row shows its fused rank, a fused or
  // reranked row shows the channel ranks it came from.
  const trail =
    column === "vector" || column === "keyword"
      ? `→ fused ${ranks.fused ?? "–"}`
      : `v ${ranks.vector ?? "–"} · k ${ranks.keyword ?? "–"}`;

  return (
    <li>
      <button
        type="button"
        aria-pressed={active}
        onClick={() => onSelect(hit.chunk_id)}
        className={cn(
          "grid w-full grid-cols-[1.25rem_minmax(0,1fr)] gap-x-2 rounded-sm px-2 py-1.5 text-left transition-colors duration-100",
          active ? "bg-accent-soft outline-1 outline-accent-line" : "hover:bg-raised",
        )}
      >
        <span className={cn("font-mono text-xs", active ? "text-accent" : "text-dim")}>{hit.rank}</span>
        <span className="min-w-0">
          <span className="block truncate text-13 text-fg">{hit.title}</span>
          <span className="block truncate text-2xs text-muted">{hit.section ?? hit.chunk_id}</span>
          {/* Muted, not dim, on the selected row: dim is 4.4:1 on accent-soft. */}
          <span className={cn("mt-0.5 flex justify-between gap-2 font-mono text-2xs", active ? "text-muted" : "text-dim")}>
            <span>{trail}</span>
            <span>{hit.score.toFixed(column === "fused" ? 4 : 3)}</span>
          </span>
        </span>
      </button>
    </li>
  );
}
