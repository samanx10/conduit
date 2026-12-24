/**
 * Better Auth logs a failed sign-up or sign-in email and still answers as if it was
 * sent, so the forms would promise a link that never comes. This notes the failure
 * for the request in progress and marks the response with AUTH_EMAIL_HEADER.
 *
 * Sign-up marks a new and an already registered address alike (both get an email),
 * so the header doesn't reveal who has an account. Password reset is left out: only
 * registered addresses get an email there, so a mark would reveal them.
 *
 * Relative imports only, so the node test runner can load this file as is.
 */

import { AsyncLocalStorage } from "node:async_hooks";

import { AUTH_EMAIL_HEADER } from "./auth-policy.ts";

const outcome = new AsyncLocalStorage<{ failed: boolean }>();

/** Wrap an auth email's send; the error still reaches Better Auth, which logs it. */
export async function trackAuthEmail(send: Promise<void>): Promise<void> {
  const current = outcome.getStore();
  try {
    await send;
  } catch (error) {
    if (current) current.failed = true;
    throw error;
  }
}

/** Wrap the auth route handler. */
export function markFailedAuthEmail(handler: (request: Request) => Promise<Response>) {
  return async (request: Request): Promise<Response> => {
    const current = { failed: false };
    const response = await outcome.run(current, () => handler(request));
    if (!current.failed) return response;
    const headers = new Headers(response.headers);
    headers.set(AUTH_EMAIL_HEADER, "failed");
    return new Response(response.body, { status: response.status, statusText: response.statusText, headers });
  };
}
