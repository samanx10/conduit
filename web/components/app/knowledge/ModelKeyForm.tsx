"use client";

import { KeyRound, PlugZap } from "lucide-react";
import { useActionState, useRef, useState, useTransition } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import type { KeyTest } from "@/lib/document-format";
import { formatDuration } from "@/lib/format";
import { submitKeepingValues } from "@/lib/form-submit";
import { clearModelKey, type KeyFormState, saveModelKey, testModelKey } from "@/lib/knowledge-actions";
import type { ModelKey } from "@/lib/knowledge";
import { DEFAULT_MODEL, type Provider, PROVIDER_LABEL, takesBaseURL } from "@/lib/providers";
import { cn } from "@/lib/utils";

const PROVIDERS: { value: Provider; label: string; hint: string }[] = [
  { value: "anthropic", label: PROVIDER_LABEL.anthropic, hint: `Messages API. Default model ${DEFAULT_MODEL.anthropic}.` },
  {
    value: "openai",
    label: PROVIDER_LABEL.openai,
    hint: "Chat completions at a base URL you choose (https): OpenAI, OpenRouter, Groq, a local server.",
  },
  {
    value: "gemini",
    label: PROVIDER_LABEL.gemini,
    hint: `Gemini API with a Google AI Studio key. Default model ${DEFAULT_MODEL.gemini}.`,
  },
];

/**
 * Bring your own provider key. The key goes to the gateway once, is sealed with the
 * gateway's key (AES-GCM) and is never sent back: this form only ever shows its
 * last four characters.
 */
export function ModelKeyForm({ current }: { current: ModelKey }) {
  const [provider, setProvider] = useState<Provider>(current.provider ?? "anthropic");
  // A key that saved is tested straight away, so a typo shows now, not on the next question.
  const formRef = useRef<HTMLFormElement>(null);
  // A refused key stays in the field to fix; a saved one is cleared (the form never shows it again).
  const [state, action, saving] = useActionState<SaveState, FormData>(
    async (prev, form) => {
      const saved = await saveModelKey(prev, form);
      if (!saved.saved) return { ...saved, test: null, testError: null };
      const keyField = formRef.current?.elements.namedItem("api_key");
      if (keyField instanceof HTMLInputElement) keyField.value = "";
      const t = await testModelKey();
      return { ...saved, test: t.ok ? t.data : null, testError: t.ok ? null : t.error };
    },
    { error: null, saved: false, test: null, testError: null },
  );
  const [clearError, setClearError] = useState<string | null>(null);
  const [clearing, startClear] = useTransition();
  const [confirmingClear, setConfirmingClear] = useState(false);
  const [test, setTest] = useState<KeyTest | null>(null);
  const [testError, setTestError] = useState<string | null>(null);
  const [testing, startTest] = useTransition();

  function runTest() {
    startTest(async () => {
      const res = await testModelKey();
      if (res.ok) {
        setTest(res.data);
        setTestError(null);
      } else {
        setTest(null);
        setTestError(res.error);
      }
    });
  }


  if (!current.enabled) {
    return (
      <p className="rounded-md border border-line p-4 text-sm text-muted">
        This gateway has no secrets key, so it can&apos;t store provider keys and answers use the offline fake
        model. Set <code className="font-mono text-xs text-fg">CONDUIT_SECRETS_KEY</code> (32 random bytes, base64)
        on the gateway to turn this on.
      </p>
    );
  }

  return (
    <div className="flex flex-col gap-6">
      {current.configured ? (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-line bg-surface p-3">
          <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
            <KeyRound className="size-4 text-dim" aria-hidden="true" />
            <span className="text-fg">{PROVIDERS.find((p) => p.value === current.provider)?.label}</span>
            <span className="font-mono text-xs text-muted">{current.model}</span>
            <span className="font-mono text-xs text-fg" aria-label={`Key ending in ${current.last4}`}>
              ••••{current.last4}
            </span>
            {current.base_url ? <span className="font-mono text-xs text-muted">{current.base_url}</span> : null}
          </p>
          <div className="flex flex-wrap items-center gap-2">
            <p role="alert" className="text-xs text-danger empty:hidden">
              {clearError}
            </p>
            {confirmingClear ? (
              <>
                <span className="text-xs text-fg">Answers go back to the offline fake model.</span>
                <Button
                  variant="danger"
                  size="sm"
                  disabled={clearing}
                  onClick={() =>
                    startClear(async () => {
                      const res = await clearModelKey();
                      setClearError(res.error);
                      if (!res.error) {
                        setConfirmingClear(false);
                        setTest(null);
                      }
                    })
                  }
                >
                  {clearing ? <Spinner /> : null}
                  Clear key
                </Button>
                <Button variant="ghost" size="sm" disabled={clearing} onClick={() => setConfirmingClear(false)}>
                  Cancel
                </Button>
              </>
            ) : (
              <>
                <Button size="sm" disabled={testing} onClick={runTest}>
                  {testing ? <Spinner /> : <PlugZap />}
                  Test
                </Button>
                <Button variant="danger" size="sm" onClick={() => setConfirmingClear(true)}>
                  Clear key
                </Button>
              </>
            )}
          </div>
          <TestResult test={test} error={testError} testing={testing} />
        </div>
      ) : (
        <p className="text-sm text-muted">No key stored. Answers come from the offline fake model.</p>
      )}

      <form ref={formRef} onSubmit={submitKeepingValues(action)} className="flex max-w-lg flex-col gap-4">
        <fieldset className="flex flex-col gap-2">
          <legend className="mb-2 text-13 text-muted">Provider</legend>
          {PROVIDERS.map((p) => (
            <label
              key={p.value}
              className={cn(
                "flex cursor-pointer items-start gap-3 rounded-md border bg-surface p-3",
                provider === p.value ? "border-accent-line" : "border-line hover:border-line-strong",
              )}
            >
              <input
                type="radio"
                name="provider"
                value={p.value}
                checked={provider === p.value}
                onChange={() => setProvider(p.value)}
                className="mt-0.5 accent-[var(--color-accent)]"
              />
              <span>
                <span className="block text-sm text-fg">{p.label}</span>
                <span className="block text-xs text-muted">{p.hint}</span>
              </span>
            </label>
          ))}
        </fieldset>

        <div className="flex flex-col gap-1.5">
          <label htmlFor="api_key" className="text-13 text-muted">
            API key {current.configured ? "(replaces the stored key)" : null}
          </label>
          <Input id="api_key" name="api_key" type="password" autoComplete="off" spellCheck={false} required minLength={8} className="font-mono" />
        </div>
        <div className="flex flex-col gap-1.5">
          <label htmlFor="model" className="text-13 text-muted">
            Model <span className="text-dim">(optional)</span>
          </label>
          <Input
            id="model"
            name="model"
            placeholder={DEFAULT_MODEL[provider]}
            className="font-mono"
          />
        </div>
        {takesBaseURL(provider) ? (
          <div className="flex flex-col gap-1.5">
            <label htmlFor="base_url" className="text-13 text-muted">
              Base URL <span className="text-dim">(optional)</span>
            </label>
            <Input id="base_url" name="base_url" type="url" placeholder="https://api.openai.com/v1" className="font-mono" />
          </div>
        ) : null}

        <div className="flex flex-wrap items-center gap-3">
          <Button type="submit" variant="primary" disabled={saving}>
            {saving ? <Spinner /> : null}
            {saving ? "Saving and testing" : "Save key"}
          </Button>
          <p role={state.error ? "alert" : "status"} className={cn("text-xs empty:hidden", state.error ? "text-danger" : "text-muted")}>
            {state.error ??
              (state.saved && current.configured ? "Saved. Only the last four characters are kept visible." : "")}
          </p>
          {/* Once the key is cleared, the test of it no longer says anything. */}
          {state.saved && current.configured ? (
            <TestResult test={state.test} error={state.testError} testing={false} />
          ) : null}
        </div>
      </form>
    </div>
  );
}

type SaveState = KeyFormState & { test: KeyTest | null; testError: string | null };

/** The last key test: ok and how long one tiny call took, or the provider's error. */
function TestResult({ test, error, testing }: { test: KeyTest | null; error: string | null; testing: boolean }) {
  const failed = error !== null || (test !== null && !test.ok);
  return (
    <p
      role={failed ? "alert" : "status"}
      className={cn("w-full text-xs empty:hidden", failed ? "text-danger" : "text-muted")}
    >
      {testing
        ? "Testing the key with one short call…"
        : error
          ? `The test could not run: ${error}`
          : test
            ? test.ok
              ? `Works: ${test.model} answered in ${formatDuration(test.latency_ms)}.`
              : `The provider refused the key${test.error ? `: ${test.error}` : "."}`
            : ""}
    </p>
  );
}
