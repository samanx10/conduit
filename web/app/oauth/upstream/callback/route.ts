import { apiPost } from "@/lib/api";
import { connectionRedirect, readConnectionReturn } from "@/lib/connection-oauth";

export async function GET(request: Request) {
  const result = await readConnectionReturn("upstream", request);
  const destination = (status: string) => connectionRedirect(`/app/tools?oauth=${status}`);
  if (result.status !== "ready") return destination(result.status);

  const { browser, state, code, issuer } = result;
  const completed = await apiPost<{ id: string }>("/v1/upstreams/oauth/complete", { browser, state, code, issuer });
  if (!completed.ok) return destination(completed.status === 401 ? "expired" : "failed");

  const { id } = completed.data;
  if (!/^[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$/i.test(id)) return destination("failed");
  return connectionRedirect(`/app/tools/${id}?oauth=connected`);
}
