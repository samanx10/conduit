import { headers } from "next/headers";

import { auth } from "@/lib/auth";
import { gatewayAuditQuery, parseAuditFilters } from "@/lib/audit-format";
import { getCurrentUser } from "@/lib/session";

// Audit export (CSV or NDJSON), streamed from the gateway to the browser
// without buffering: an export can be up to 100,000 rows. The gateway sets
// X-Conduit-Export-Truncated when the cap cut it short; it is passed on.

const API_URL = process.env.API_URL ?? "http://localhost:8000";
const PASS_HEADERS = ["content-type", "content-disposition", "x-conduit-export-rows", "x-conduit-export-truncated"];

export async function GET(request: Request) {
  const user = await getCurrentUser();
  if (!user) return Response.json({ detail: "Sign in" }, { status: 401 });
  if (user.isDemo) {
    return Response.json({ detail: "The demo workspace can't export. Sign up to export your own audit log." }, { status: 403 });
  }
  const url = new URL(request.url);
  const format = url.searchParams.get("format") === "ndjson" ? "ndjson" : "csv";
  const filters = parseAuditFilters(Object.fromEntries(url.searchParams));

  let token: string;
  try {
    ({ token } = await auth.api.getToken({ headers: await headers() }));
  } catch {
    return Response.json({ detail: "Sign in" }, { status: 401 });
  }
  let upstream: Response;
  try {
    upstream = await fetch(`${API_URL}/v1/audit/export${gatewayAuditQuery({ ...filters, cursor: undefined }, { format })}`, {
      headers: { Authorization: `Bearer ${token}` },
      cache: "no-store",
      signal: request.signal,
    });
  } catch {
    return Response.json({ detail: "The gateway is not reachable" }, { status: 502 });
  }
  if (!upstream.ok || !upstream.body) {
    let detail = upstream.statusText || "Export failed";
    try {
      const data = (await upstream.json()) as { detail?: unknown };
      if (typeof data.detail === "string") detail = data.detail;
    } catch {
      // Not JSON.
    }
    return Response.json({ detail }, { status: upstream.status || 502 });
  }
  const out = new Headers({ "Cache-Control": "no-store" });
  for (const name of PASS_HEADERS) {
    const value = upstream.headers.get(name);
    if (value) out.set(name, value);
  }
  if (!out.has("content-disposition")) {
    out.set("content-disposition", `attachment; filename="conduit-audit.${format === "csv" ? "csv" : "ndjson"}"`);
  }
  return new Response(upstream.body, { status: 200, headers: out });
}
