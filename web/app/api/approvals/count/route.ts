import { apiGet } from "@/lib/api";
import type { PendingCount } from "@/lib/approvals-format";
import { getCurrentUser } from "@/lib/session";

// The pending count for the sidebar badge and the inbox's "new held calls"
// pill. The browser polls this every 15 s while the tab is visible; the token
// is minted here from the session, never handed to the browser.

export async function GET() {
  const user = await getCurrentUser();
  if (!user) return Response.json({ detail: "Sign in" }, { status: 401 });
  if (!user.workspaceId) return Response.json({ detail: "No workspace" }, { status: 404 });
  const result = await apiGet<PendingCount>("/v1/approvals/count");
  if (!result.ok) return Response.json({ detail: result.error }, { status: result.status ?? 502 });
  return Response.json(result.data, { headers: { "Cache-Control": "no-store" } });
}
