import "server-only";

import { randomUUID } from "node:crypto";

import { headers } from "next/headers";

import { auth } from "@/lib/auth";

/**
 * JWT bridge to the product API. The browser never holds the API token:
 * the server mints a short-lived JWT from the session and calls the API itself.
 */

const API_URL = process.env.API_URL ?? "http://localhost:8000";

/**
 * A failed call keeps the gateway's `code` (FORBIDDEN_ROLE, WORKSPACE_CLOSED, ...)
 * and its X-Request-Id, so the UI can say what went wrong and quote a
 * reference that matches the gateway's log line.
 */
export type ApiResult<T> =
  | { ok: true; data: T }
  | { ok: false; status: number | null; error: string; code?: string | null; requestId?: string | null };

export function apiGet<T>(path: string): Promise<ApiResult<T>> {
  return request<T>("GET", path);
}

export function apiPost<T>(path: string, body?: unknown): Promise<ApiResult<T>> {
  return request<T>("POST", path, body);
}

export function apiPut<T>(path: string, body?: unknown): Promise<ApiResult<T>> {
  return request<T>("PUT", path, body);
}

export function apiPatch<T>(path: string, body?: unknown): Promise<ApiResult<T>> {
  return request<T>("PATCH", path, body);
}

export function apiDelete<T = null>(path: string, body?: unknown): Promise<ApiResult<T>> {
  return request<T>("DELETE", path, body);
}

/** Forwards a multipart form (file upload) as-is; fetch sets the boundary. */
export function apiUpload<T>(path: string, form: FormData): Promise<ApiResult<T>> {
  return request<T>("POST", path, form);
}

async function request<T>(
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  body?: unknown,
): Promise<ApiResult<T>> {
  let token: string;
  try {
    ({ token } = await auth.api.getToken({ headers: await headers() }));
  } catch {
    return { ok: false, status: 401, error: "No session" };
  }

  // The gateway echoes this id and logs it (gateway/internal/obs), so an
  // error shown here can be found in the gateway's log.
  const requestId = randomUUID();
  try {
    const res = await fetch(`${API_URL}${path}`, {
      method,
      headers: {
        Authorization: `Bearer ${token}`,
        "X-Request-Id": requestId,
        ...(body === undefined || body instanceof FormData ? {} : { "Content-Type": "application/json" }),
      },
      body: body === undefined ? undefined : body instanceof FormData ? body : JSON.stringify(body),
      cache: "no-store",
      signal: AbortSignal.timeout(timeoutMs(method, path, body)),
    });
    if (!res.ok) {
      const { detail, code } = await errorDetail(res);
      return { ok: false, status: res.status, error: detail, code, requestId: res.headers.get("x-request-id") ?? requestId };
    }
    if (res.status === 204) return { ok: true, data: null as T };
    return { ok: true, data: (await res.json()) as T };
  } catch (err) {
    const reason = err instanceof Error && err.name === "TimeoutError" ? "timed out" : "unreachable";
    return { ok: false, status: null, error: `API ${reason}`, requestId };
  }
}

/** Uploads and BYOK answers take long; adding or syncing an MCP server waits on that server. */
function timeoutMs(method: string, path: string, body: unknown): number {
  if (body instanceof FormData || path === "/v1/answer") return 90_000;
  if (method !== "GET" && path.startsWith("/v1/upstreams")) return 45_000;
  return 10_000;
}

/** The gateway puts a human-readable reason in `detail` and a machine one in `code`. */
async function errorDetail(res: Response): Promise<{ detail: string; code: string | null }> {
  try {
    const data = (await res.json()) as { detail?: unknown; code?: unknown };
    if (typeof data.detail === "string") return { detail: data.detail, code: typeof data.code === "string" ? data.code : null };
  } catch {
    // Not JSON.
  }
  return { detail: res.statusText || "Request failed", code: null };
}
