import "server-only";

import { headers } from "next/headers";

import { auth } from "@/lib/auth";

/**
 * JWT bridge to the product API. The browser never holds the API token:
 * the server mints a short-lived JWT from the session and calls the API itself.
 */

const API_URL = process.env.API_URL ?? "http://localhost:8000";

export type ApiResult<T> = { ok: true; data: T } | { ok: false; status: number | null; error: string };

export function apiGet<T>(path: string): Promise<ApiResult<T>> {
  return request<T>("GET", path);
}

export function apiPost<T>(path: string, body?: unknown): Promise<ApiResult<T>> {
  return request<T>("POST", path, body);
}

export function apiPut<T>(path: string, body?: unknown): Promise<ApiResult<T>> {
  return request<T>("PUT", path, body);
}

export function apiDelete<T = null>(path: string): Promise<ApiResult<T>> {
  return request<T>("DELETE", path);
}

/** Forwards a multipart form (file upload) as-is; fetch sets the boundary. */
export function apiUpload<T>(path: string, form: FormData): Promise<ApiResult<T>> {
  return request<T>("POST", path, form);
}

async function request<T>(
  method: "GET" | "POST" | "PUT" | "DELETE",
  path: string,
  body?: unknown,
): Promise<ApiResult<T>> {
  let token: string;
  try {
    ({ token } = await auth.api.getToken({ headers: await headers() }));
  } catch {
    return { ok: false, status: 401, error: "No session" };
  }

  try {
    const res = await fetch(`${API_URL}${path}`, {
      method,
      headers: {
        Authorization: `Bearer ${token}`,
        ...(body === undefined || body instanceof FormData ? {} : { "Content-Type": "application/json" }),
      },
      body: body === undefined ? undefined : body instanceof FormData ? body : JSON.stringify(body),
      cache: "no-store",
      // Uploads and BYOK answers can take longer than a list or a search.
      signal: AbortSignal.timeout(body instanceof FormData || path === "/v1/answer" ? 90_000 : 10_000),
    });
    if (!res.ok) {
      return { ok: false, status: res.status, error: await errorDetail(res) };
    }
    if (res.status === 204) return { ok: true, data: null as T };
    return { ok: true, data: (await res.json()) as T };
  } catch (err) {
    const reason = err instanceof Error && err.name === "TimeoutError" ? "timed out" : "unreachable";
    return { ok: false, status: null, error: `API ${reason}` };
  }
}

/** The gateway puts a human-readable reason in `detail`; fall back to the status text. */
async function errorDetail(res: Response): Promise<string> {
  try {
    const data = (await res.json()) as { detail?: unknown };
    if (typeof data.detail === "string") return data.detail;
  } catch {
    // Not JSON.
  }
  return res.statusText || "Request failed";
}
