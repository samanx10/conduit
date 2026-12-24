"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { type FormEvent, useState } from "react";

import { FormError, Notice, OrDivider, PasswordField, Spinner, SubmitButton, TextField } from "@/components/auth/fields";
import { type Provider, SocialButtons, useLastUsedMethod } from "@/components/auth/SocialButtons";
import { authClient } from "@/lib/auth-client";
import { formErrorMessage } from "@/lib/auth-errors";
import { AUTH_EMAIL_HEADER, VERIFY_EMAIL_CALLBACK } from "@/lib/auth-policy";

type Props = {
  providers: Provider[];
  /** Already validated against the redirect allow-list on the server. */
  next: string;
  /** Shown above the form, e.g. after a password reset. */
  notice?: string;
};

export function LoginForm({ providers, next, notice }: Props) {
  return (
    <div className="flex flex-col gap-6">
      {notice ? <Notice>{notice}</Notice> : null}
      <SocialButtons providers={providers} next={next} />
      {providers.length > 0 ? <OrDivider /> : null}
      <EmailSignIn next={next} />
      <p className="text-center text-sm text-muted">
        New here?{" "}
        <Link
          href={next === "/app" ? "/signup" : `/signup?next=${encodeURIComponent(next)}`}
          className="text-fg underline underline-offset-4"
        >
          Create an account
        </Link>
      </p>
      <DemoButton next={next} />
    </div>
  );
}

function EmailSignIn({ next }: { next: string }) {
  const router = useRouter();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [unverified, setUnverified] = useState<{ email: string; sent: boolean } | null>(null);
  const lastUsed = useLastUsedMethod();

  async function onSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const email = String(form.get("email") ?? "").trim();
    const password = String(form.get("password") ?? "");

    setPending(true);
    setError(null);
    setUnverified(null);
    // callbackURL is where the fresh confirmation link lands if the email isn't verified yet.
    let sent = true;
    const { error } = await authClient.signIn.email(
      { email, password, callbackURL: VERIFY_EMAIL_CALLBACK },
      {
        onResponse: ({ response }) => {
          sent = response.headers.get(AUTH_EMAIL_HEADER) !== "failed";
        },
      },
    );
    if (error) {
      setPending(false);
      if (error.code === "EMAIL_NOT_VERIFIED") {
        setUnverified({ email, sent });
        return;
      }
      setError(formErrorMessage(error, "Couldn't sign you in. Try again."));
      return;
    }
    // Pending stays set while the next page loads. /app sends someone with no
    // workspace yet to their open invitation or to onboarding.
    router.replace(next);
  }

  return (
    <form onSubmit={onSubmit} className="flex flex-col gap-4">
      <TextField label="Email" name="email" type="email" autoComplete="email" inputMode="email" required />
      <PasswordField
        label="Password"
        name="password"
        autoComplete="current-password"
        required
        labelAside={
          <Link href="/forgot-password" className="text-xs text-muted underline-offset-4 hover:text-fg hover:underline">
            Forgot password?
          </Link>
        }
      />
      {unverified?.sent ? (
        <Notice>
          Confirm your email first. We sent a new link to <strong className="font-medium">{unverified.email}</strong>.
        </Notice>
      ) : null}
      {unverified && !unverified.sent ? (
        <FormError>
          Confirm your email first. We couldn&apos;t send a new link to {unverified.email} just now. Wait a minute, then
          sign in again.
        </FormError>
      ) : null}
      <SubmitButton pending={pending} pendingLabel="Signing in…" hint={lastUsed === "email" ? "Last used" : null}>
        Sign in
      </SubmitButton>
      <FormError>{error}</FormError>
    </form>
  );
}

function DemoButton({ next }: { next: string }) {
  const router = useRouter();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function continueAsDemo() {
    setPending(true);
    setError(null);
    const { error } = await authClient.signIn.anonymous();
    // Already in a demo session (e.g. came back to /login): just continue with it.
    if (error?.code === "ANONYMOUS_USERS_CANNOT_SIGN_IN_AGAIN_ANONYMOUSLY") {
      router.replace(next);
      return;
    }
    if (error) {
      setPending(false);
      setError(formErrorMessage(error, "Couldn't start a demo session. Try again."));
      return;
    }
    router.replace(next);
  }

  return (
    <div className="flex flex-col items-center border-t border-line pt-4">
      <button
        type="button"
        onClick={continueAsDemo}
        disabled={pending}
        aria-busy={pending}
        className="inline-flex min-h-11 items-center justify-center gap-2 rounded-sm px-3 text-sm text-muted underline-offset-4 transition-colors duration-150 hover:text-fg hover:underline disabled:cursor-not-allowed disabled:opacity-60"
      >
        {pending ? <Spinner /> : null}
        {pending ? "Starting demo…" : "Or try the demo without an account"}
      </button>
      {error ? (
        <p role="alert" className="text-sm text-danger">
          {error}
        </p>
      ) : null}
    </div>
  );
}
