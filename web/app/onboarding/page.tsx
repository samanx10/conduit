import type { Metadata } from "next";
import Link from "next/link";
import { redirect } from "next/navigation";
import { Suspense } from "react";

import { LoadSampleButton } from "@/components/app/knowledge/LoadSampleButton";
import { AuthShell } from "@/components/auth/AuthShell";
import { NameWorkspaceForm } from "@/components/auth/NameWorkspaceForm";
import { getSampleStatus } from "@/lib/documents";
import { product } from "@/lib/product";
import { requireUser } from "@/lib/session";

import { skipOnboarding } from "./actions";

export const metadata: Metadata = {
  title: "Set up",
  robots: { index: false },
};

export default function OnboardingPage({ searchParams }: PageProps<"/onboarding">) {
  return (
    <AuthShell>
      <Suspense fallback={<p className="text-sm text-muted">Loading…</p>}>
        <Onboarding searchParams={searchParams} />
      </Suspense>
    </AuthShell>
  );
}

async function Onboarding({ searchParams }: Pick<PageProps<"/onboarding">, "searchParams">) {
  const user = await requireUser("/onboarding");
  const { step } = await searchParams;

  // Demo users arrive with the seeded workspace; nothing to set up.
  if (user.isDemo) redirect("/app");

  if (step === "sample" && user.workspaceId) {
    return <SampleStep />;
  }
  if (user.workspaceId && step !== "name") {
    redirect("/app");
  }
  return <NameStep defaultValue={user.workspaceName ?? ""} />;
}

function StepCount({ current }: { current: 1 | 2 }) {
  return (
    <p className="text-sm text-muted">
      <span className="sr-only">Step </span>
      {current} of 2
    </p>
  );
}

function NameStep({ defaultValue }: { defaultValue: string }) {
  const { nameStep } = product.onboarding;
  return (
    <>
      <StepCount current={1} />
      <h1 className="mt-2 text-xl font-semibold tracking-tight text-fg">{nameStep.title}</h1>
      <p className="mt-2 text-sm text-muted">{nameStep.description}</p>
      <div className="mt-8">
        <NameWorkspaceForm
          label={`${capitalize(product.workspaceNoun)} name`}
          placeholder={nameStep.placeholder}
          defaultValue={defaultValue}
        />
      </div>
      <form action={skipOnboarding} className="mt-4 flex justify-center">
        <button
          type="submit"
          className="inline-flex min-h-11 items-center rounded-sm px-3 text-sm text-muted underline-offset-4 hover:text-fg hover:underline"
        >
          Skip setup
        </button>
      </form>
    </>
  );
}

async function SampleStep() {
  // A reload mid-load picks up the progress instead of offering the button again.
  const status = await getSampleStatus();
  return (
    <>
      <StepCount current={2} />
      <h1 className="mt-2 text-xl font-semibold tracking-tight text-fg">Load the sample documents</h1>
      <p className="mt-2 text-sm text-muted">
        Twelve documents from Acme, a made-up company: policies, runbooks and three files with planted prompt
        injections. Ask them questions, then watch the risk gate hold a risky tool call. You can delete them later.
      </p>
      <div className="mt-8 flex flex-col gap-3">
        <LoadSampleButton initial={status.ok ? status.data : null} redirectTo="/app/documents" size="lg" />
        <Link
          href="/app"
          className="inline-flex min-h-11 items-center justify-center self-center rounded-sm px-3 text-sm text-muted underline-offset-4 hover:text-fg hover:underline"
        >
          Skip for now
        </Link>
        {process.env.NODE_ENV === "development" ? (
          <p className="text-center text-xs text-dim">
            Dev: the ingest worker does the loading. If nothing moves, run{" "}
            <code className="font-mono text-fg">uv run python -m ingest.worker</code> in <code className="font-mono">ingest/</code>.
          </p>
        ) : null}
      </div>
    </>
  );
}

function capitalize(value: string) {
  return value.charAt(0).toUpperCase() + value.slice(1);
}
