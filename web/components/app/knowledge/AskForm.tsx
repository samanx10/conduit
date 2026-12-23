"use client";

import { MessageSquareQuote } from "lucide-react";
import Link from "next/link";
import { useState, useTransition } from "react";

import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { askQuestion } from "@/lib/knowledge-actions";
import { type Answer, splitCitations } from "@/lib/knowledge";
import { PROVIDER_LABEL } from "@/lib/providers";
import { cn } from "@/lib/utils";

// The answer's `model` is "fake" or a provider name.
const MODEL_LABEL: Record<string, string> = PROVIDER_LABEL;

/**
 * Ask a question; get an answer whose every claim points at a chunk. Clicking a
 * marker highlights the passage it cites. One question is one retrieval and at
 * most one model call.
 */
export function AskForm({
  model,
  initialQuestion = "",
  starters = [],
}: {
  model: string;
  /** From `?q=`: filled in, not sent, since an answer can cost a model call. */
  initialQuestion?: string;
  /** Questions the loaded sample answers, offered while nothing has been asked. */
  starters?: readonly string[];
}) {
  const [question, setQuestion] = useState(initialQuestion);
  const [answer, setAnswer] = useState<Answer | null>(null);
  const [asked, setAsked] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [active, setActive] = useState<number | null>(null);
  const [pending, startTransition] = useTransition();

  function ask(q = question) {
    setQuestion(q);
    startTransition(async () => {
      const res = await askQuestion(q);
      if (!res.ok) {
        setError(res.error);
        return;
      }
      setError(null);
      setAsked(q.trim());
      setAnswer(res.data);
      setActive(res.data.citations[0]?.n ?? null);
    });
  }

  function focus(n: number) {
    setActive(n);
    document.getElementById(`citation-${n}`)?.scrollIntoView({ block: "nearest", behavior: "smooth" });
  }

  const shownModel = answer?.model ?? model;

  return (
    <div className="flex flex-col gap-6">
      <form
        className="flex flex-col gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          ask();
        }}
      >
        <label htmlFor="ask-question" className="text-13 text-muted">
          Question
        </label>
        <Textarea
          id="ask-question"
          value={question}
          maxLength={2000}
          rows={3}
          placeholder="How long does a customer have to ask for a refund?"
          onChange={(e) => setQuestion(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && (e.metaKey || e.ctrlKey) && question.trim()) {
              e.preventDefault();
              ask();
            }
          }}
        />
        <div className="flex flex-wrap items-center justify-between gap-3">
          <ModelLabel model={shownModel} />
          <Button type="submit" variant="primary" disabled={pending || !question.trim()}>
            {pending ? <Spinner /> : <MessageSquareQuote />}
            Ask
          </Button>
        </div>
      </form>
      <p role="alert" className="text-sm text-danger empty:hidden">
        {error}
      </p>

      {!answer && starters.length > 0 ? <Starters questions={starters} disabled={pending} onPick={ask} /> : null}

      {answer ? (
        <section aria-live="polite" className="flex flex-col gap-4">
          {answer.refused ? (
            <div className="rounded-lg border border-line bg-surface p-4">
              <p className="text-sm text-fg">{answer.answer}</p>
              <p className="mt-2 text-xs text-muted">
                {answer.refused_by === "model"
                  ? answer.reason === "no_valid_citation"
                    ? "The closest passages were sent to the model, but its reply cited none of them, so it isn't shown. "
                    : "The closest passages were sent to the model, and it found no answer in them. "
                  : "No chunk you can read was close enough to the question, so nothing was sent to a model. "}
                Check the question in{" "}
                <Link
                  href={`/app/retrieval?q=${encodeURIComponent(asked)}`}
                  className="text-accent underline underline-offset-4"
                >
                  Retrieval
                </Link>{" "}
                to see what each channel found.
              </p>
            </div>
          ) : (
            <p className="rounded-lg border border-line bg-surface p-4 text-sm leading-6 text-fg">
              {splitCitations(answer.answer).map((part, i) =>
                typeof part === "string" ? (
                  <span key={i}>{part}</span>
                ) : (
                  <button
                    key={i}
                    type="button"
                    onClick={() => focus(part)}
                    aria-label={`Show source ${part}`}
                    className={cn(
                      "mx-0.5 inline-flex h-5 min-w-5 items-center justify-center rounded-xs px-1 align-baseline font-mono text-2xs transition-colors duration-100",
                      active === part ? "bg-accent text-on-accent" : "bg-accent-soft text-accent hover:bg-accent-line",
                    )}
                  >
                    {part}
                  </button>
                ),
              )}
            </p>
          )}

          {answer.citations.length > 0 ? (
            <ol className="flex flex-col gap-2" aria-label="Sources">
              {answer.citations.map((c) => (
                <li key={c.n} id={`citation-${c.n}`}>
                  <button
                    type="button"
                    onClick={() => setActive(c.n)}
                    aria-expanded={active === c.n}
                    className={cn(
                      "w-full rounded-lg border bg-surface p-3 text-left transition-colors duration-100",
                      active === c.n ? "border-accent-line" : "border-line hover:border-line-strong",
                    )}
                  >
                    <span className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-xs text-muted">
                      <span className="font-mono text-accent">[{c.n}]</span>
                      <span className="text-fg">{c.title}</span>
                      {c.section ? <span>{c.section}</span> : null}
                      {c.page ? <span>p. {c.page}</span> : null}
                      <span className="ml-auto font-mono text-dim">{c.chunk_id}</span>
                    </span>
                    {active === c.n ? (
                      <span className="mt-2 block text-sm whitespace-pre-line text-fg">{c.text}</span>
                    ) : null}
                  </button>
                </li>
              ))}
            </ol>
          ) : null}
        </section>
      ) : null}
    </div>
  );
}

/** Starter questions: one click asks it. */
export function Starters({
  questions,
  onPick,
  disabled,
}: {
  questions: readonly string[];
  onPick: (q: string) => void;
  disabled?: boolean;
}) {
  return (
    <div className="flex flex-col gap-2">
      <p className="text-xs text-muted">Try one about the sample documents:</p>
      <ul className="flex flex-wrap gap-2">
        {questions.map((q) => (
          <li key={q}>
            <Button type="button" size="sm" disabled={disabled} onClick={() => onPick(q)} className="h-auto py-1 text-left whitespace-normal">
              {q}
            </Button>
          </li>
        ))}
      </ul>
    </div>
  );
}

function ModelLabel({ model }: { model: string }) {
  if (model === "fake") {
    return (
      <p className="text-xs text-muted">
        <span className="mr-2 inline-flex h-5 items-center rounded-xs border border-line-strong px-1.5 font-mono text-2xs uppercase">
          Offline fake model
        </span>
        Quotes the best-matching sentences; no model is called.{" "}
        <Link href="/app/settings" className="text-accent underline underline-offset-4">
          Add a provider key
        </Link>
      </p>
    );
  }
  return (
    <p className="text-xs text-muted">
      Answered by your <span className="text-fg">{MODEL_LABEL[model] ?? model}</span> key, one call per question.
    </p>
  );
}
