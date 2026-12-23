import { type AuditPage, listAuditEvents } from "@/lib/audit";
import { parseAuditFilters } from "@/lib/audit-format";
import { getCurrentUser } from "@/lib/session";

// The audit page's live tail: rows newer than `after`, with the page's own
// filters. The page polls it while "Live" is on and refreshes when it returns
// anything.

export async function GET(request: Request) {
  const user = await getCurrentUser();
  if (!user) return Response.json({ detail: "Sign in" }, { status: 401 });
  const url = new URL(request.url);
  const after = url.searchParams.get("after") ?? "";
  if (!/^[0-9]{1,18}$/.test(after)) return Response.json({ detail: "after must be a row id" }, { status: 400 });
  const filters = parseAuditFilters(Object.fromEntries(url.searchParams));
  const result = await listAuditEvents({ ...filters, cursor: undefined }, { after });
  if (!result.ok) return Response.json({ detail: result.error }, { status: result.status ?? 502 });
  const body: AuditPage = result.data;
  return Response.json(body, { headers: { "Cache-Control": "no-store" } });
}
