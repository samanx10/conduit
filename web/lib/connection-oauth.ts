import "server-only";

import { createHash, randomBytes } from "node:crypto";
import { cookies } from "next/headers";
import { redirect } from "next/navigation";

import { apiPost } from "@/lib/api";

type Flow = "slack" | "upstream";

function cookieScope(flow: Flow, state: string) {
  const digest = createHash("sha256").update(state).digest("hex");
  return {
    name: `conduit_${flow}_${digest}`,
    path: `/oauth/${flow}/callback`,
  };
}

function validState(state: string | null): state is string {
  return state !== null && /^[\w-]{20,128}$/.test(state);
}

function authorizationURL(raw: string, flow: Flow): URL | null {
  try {
    const url = new URL(raw);
    const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
    if (url.username || url.password || url.hash) return null;
    if (flow === "slack") {
      return url.origin === "https://slack.com" && url.pathname === "/oauth/v2/authorize" ? url : null;
    }
    return url.protocol === "https:" || (loopback && url.protocol === "http:") ? url : null;
  } catch {
    return null;
  }
}

export async function beginConnection(
  flow: Flow,
  endpoint: string,
  fields: { client_id?: string; client_secret?: string } = {},
): Promise<{ error: string }> {
  const browser = randomBytes(32).toString("base64url");
  const result = await apiPost<{ url: string }>(endpoint, { ...fields, browser });
  if (!result.ok) {
    if (result.status === 401) return { error: "Your session expired. Sign in and try again." };
    if (result.status === null) return { error: "The gateway did not answer. Try again." };
    return { error: result.error };
  }
  const url = authorizationURL(result.data.url, flow);
  const state = url?.searchParams.get("state") ?? null;
  if (!url || !validState(state)) return { error: "The gateway returned an invalid sign-in link." };

  const { name, path } = cookieScope(flow, state);
  const cookieStore = await cookies();
  cookieStore.set(name, browser, {
    path,
    httpOnly: true,
    sameSite: "lax",
    secure: (process.env.BETTER_AUTH_URL ?? (process.env.VERCEL_URL ? "https://" : "")).startsWith("https://"),
    maxAge: 10 * 60,
  });
  redirect(url.href);
}

export async function readConnectionReturn(flow: Flow, request: Request) {
  const params = new URL(request.url).searchParams;
  const state = params.get("state");
  const code = params.get("code");
  if (!validState(state)) return { status: "expired" } as const;

  const { name, path } = cookieScope(flow, state);
  const cookieStore = await cookies();
  const browser = cookieStore.get(name)?.value;
  if (!browser) return { status: "expired" } as const;

  cookieStore.set(name, "", { path, maxAge: 0 });
  if (params.has("error")) {
    const status = params.get("error") === "access_denied" ? "cancelled" : "failed";
    return { status } as const;
  }
  const issuer = params.get("iss") ?? "";
  if (!code || code.length > 8192 || issuer.length > 2048) return { status: "failed" } as const;

  return { status: "ready", browser, state, code, issuer } as const;
}

export function connectionRedirect(location: string): Response {
  return new Response(null, {
    status: 303,
    headers: { Location: location, "Cache-Control": "no-store", "Referrer-Policy": "no-referrer" },
  });
}
