"use client";

import { KeyRound, TriangleAlert } from "lucide-react";
import { useActionState, useId, useRef, useState } from "react";
import { toast } from "sonner";

import { changeEmbeddings, removeEmbeddingsKey } from "@/app/app/settings/embeddings-actions";
import { ConfirmButton } from "@/components/app/settings/MemberControls";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Spinner } from "@/components/ui/spinner";
import type { ActionState } from "@/lib/action-state";
import {
  type EmbeddingKey,
  type EmbeddingsStatus,
  keyProviderFor,
  needsKeyInput,
  spaceHint,
  spaceLabel,
  switchSummary,
} from "@/lib/embeddings-format";
import { cn } from "@/lib/utils";
import { submitKeepingValues } from "@/lib/form-submit";

const INITIAL: ActionState = { error: null };

const PROVIDER_NAME = { openai: "the OpenAI-compatible provider", gemini: "Google (Gemini)" } as const;

/** Pick a space, give a key and consent when it needs them, and start the re-embed. */
export function EmbeddingsForm({ status }: { status: EmbeddingsStatus }) {
  const initial = status.next?.name ?? status.active.name;
  const [choice, setChoice] = useState(initial);
  const formRef = useRef<HTMLFormElement>(null);
  const [state, formAction, pending] = useActionState(async (prev: ActionState, form: FormData) => {
    const next = await changeEmbeddings(prev, form);
    if (!next.error) {
      toast.success("Embeddings updated");
      // The key is stored sealed; never leave it sitting in the field.
      const keyField = formRef.current?.elements.namedItem("api_key");
      if (keyField instanceof HTMLInputElement) keyField.value = "";
    }
    return next;
  }, INITIAL);
  const id = useId();
  const chosen = status.spaces.find((s) => s.name === choice) ?? status.active;
  const provider = keyProviderFor(chosen);
  const askKey = provider !== null;
  const keyRequired = needsKeyInput(chosen, status.key);
  const unchanged = choice === status.active.name && !status.next;

  return (
    <form ref={formRef} onSubmit={submitKeepingValues(formAction)} className="flex max-w-xl flex-col gap-4">
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-2 text-13 text-muted">Embeddings for this workspace</legend>
        {status.spaces.map((s) => {
          const reasonId = `${id}-${s.name}-reason`;
          return (
            <label
              key={s.name}
              className={cn(
                "flex items-start gap-3 rounded-md border bg-surface p-3",
                s.available ? "cursor-pointer" : "cursor-not-allowed opacity-60",
                choice === s.name ? "border-accent-line" : "border-line hover:border-line-strong",
              )}
            >
              <input
                type="radio"
                name="space"
                value={s.name}
                checked={choice === s.name}
                disabled={!s.available && s.name !== status.active.name}
                onChange={() => setChoice(s.name)}
                aria-describedby={s.reason ? reasonId : undefined}
                className="mt-0.5 accent-[var(--color-accent)]"
              />
              <span className="flex flex-col gap-0.5">
                <span className="text-sm text-fg">
                  {spaceLabel(s.name)}
                  {s.name === status.active.name ? <span className="ml-2 text-xs text-muted">in use</span> : null}
                  {s.name === status.next?.name ? <span className="ml-2 text-xs text-muted">moving here</span> : null}
                </span>
                <span className="text-xs text-muted">{spaceHint(s)}</span>
                {s.reason ? (
                  <span id={reasonId} className="text-xs text-muted">
                    Not available: {s.reason}
                  </span>
                ) : null}
              </span>
            </label>
          );
        })}
      </fieldset>

      {askKey && provider ? (
        <div className="flex flex-col gap-4 rounded-md border border-line p-4">
          <p className="flex items-start gap-2 text-sm text-fg">
            <TriangleAlert className="mt-0.5 size-4 shrink-0 text-dim" aria-hidden="true" />
            <span>
              With this option, the text of every document in this workspace and every search query is sent to{" "}
              {PROVIDER_NAME[provider]}, using this workspace&apos;s key. Their terms and data retention apply.
            </span>
          </p>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-key`}>
              API key{" "}
              {keyRequired ? null : <span className="text-dim">(optional: leave empty to keep the stored key)</span>}
            </Label>
            <Input
              id={`${id}-key`}
              name="api_key"
              type="password"
              autoComplete="off"
              spellCheck={false}
              required={keyRequired}
              minLength={8}
              className="font-mono"
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-model`}>
              Model <span className="text-dim">(optional)</span>
            </Label>
            <Input
              id={`${id}-model`}
              name="model"
              placeholder={provider === "gemini" ? "gemini-embedding-001" : "text-embedding-3-small"}
              className="font-mono"
              autoComplete="off"
            />
          </div>
          {provider === "openai" ? (
            <div className="flex flex-col gap-1.5">
              <Label htmlFor={`${id}-base`}>
                Base URL <span className="text-dim">(optional)</span>
              </Label>
              <Input id={`${id}-base`} name="base_url" type="url" placeholder="https://api.openai.com/v1" className="font-mono" />
            </div>
          ) : null}
          <div className="flex items-start gap-2">
            <input
              id={`${id}-consent`}
              type="checkbox"
              name="confirm_external"
              required
              className="mt-0.5 size-4 accent-[var(--color-accent)]"
            />
            <label htmlFor={`${id}-consent`} className="text-sm text-fg">
              I understand document text and queries will leave this deployment
            </label>
          </div>
        </div>
      ) : null}

      <div className="flex flex-col gap-2">
        <p className="text-xs text-muted">{switchSummary(status, choice)}</p>
        <div className="flex flex-wrap items-center gap-3">
          <Button type="submit" variant="primary" disabled={pending || unchanged}>
            {pending ? <Spinner /> : null}
            {choice === status.active.name && status.next ? "Stop the switch" : "Save"}
          </Button>
          <p role="alert" className="text-xs text-danger empty:hidden">
            {state.error}
          </p>
        </div>
      </div>
    </form>
  );
}

/** Cancel a running switch (back to the active space) or retry its failed documents. */
export function ReembedActions({ active, next, failed }: { active: string; next: string; failed: boolean }) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      {failed ? (
        <ConfirmButton
          action={changeEmbeddings}
          fields={{ space: next, confirm_external: "on" }}
          label="Retry failed"
          confirmLabel="Retry"
          question="Re-embed the documents that failed?"
          success="Retrying failed documents"
          pendingLabel="Retrying…"
        />
      ) : null}
      <ConfirmButton
        action={changeEmbeddings}
        fields={{ space: active, confirm_external: "on" }}
        label="Cancel switch"
        confirmLabel="Cancel switch"
        question={`Stop moving to ${spaceLabel(next)}? What's done so far is discarded.`}
        success="Switch cancelled"
        pendingLabel="Cancelling…"
      />
    </div>
  );
}

/** The stored provider key: provider, model, last four characters, and Remove. */
export function EmbeddingsKeyLine({ embeddingsKey, canEdit }: { embeddingsKey: EmbeddingKey; canEdit: boolean }) {
  const k = embeddingsKey;
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-line bg-surface p-3">
      <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
        <KeyRound className="size-4 text-dim" aria-hidden="true" />
        <span className="text-fg">{k.provider === "gemini" ? "Gemini" : "OpenAI-compatible"} key</span>
        <span className="font-mono text-xs text-muted">{k.model}</span>
        <span className="font-mono text-xs text-fg" aria-label={`Key ending in ${k.last4}`}>
          ••••{k.last4}
        </span>
        {k.base_url ? <span className="font-mono text-xs text-muted">{k.base_url}</span> : null}
      </p>
      {canEdit ? (
        <ConfirmButton
          action={async () => removeEmbeddingsKey()}
          fields={{}}
          label="Remove key"
          confirmLabel="Remove"
          question="Remove the stored key? Only possible while no option uses it."
          success="Key removed"
          pendingLabel="Removing…"
        />
      ) : null}
    </div>
  );
}
