import { apiDelete } from "@/lib/api";
import { getCurrentUser } from "@/lib/session";

// Delete proxy: the browser asks here, this route forwards the delete to the
// gateway with a token minted from the session. The gateway decides what the
// caller may delete (its own workspace only; another workspace's id is a 404).

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export async function DELETE(_request: Request, { params }: { params: Promise<{ id: string }> }) {
  const user = await getCurrentUser();
  if (!user) return Response.json({ detail: "Sign in to delete documents" }, { status: 401 });
  if (user.isDemo) {
    return Response.json({ detail: "The demo workspace is read-only. Sign up to manage your own files." }, { status: 403 });
  }
  const { id } = await params;
  if (!UUID.test(id)) return Response.json({ detail: "Document not found" }, { status: 404 });
  const res = await apiDelete(`/v1/documents/${encodeURIComponent(id)}`);
  if (!res.ok) return Response.json({ detail: res.error }, { status: res.status ?? 502 });
  return new Response(null, { status: 204 });
}
