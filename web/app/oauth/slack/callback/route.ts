import { apiPost } from "@/lib/api";
import { connectionRedirect, readConnectionReturn } from "@/lib/connection-oauth";

export async function GET(request: Request) {
  const result = await readConnectionReturn("slack", request);
  const destination = (status: string) => connectionRedirect(`/app/settings?slack=${status}#notifications`);
  if (result.status !== "ready") return destination(result.status);

  const { browser, state, code } = result;
  const completed = await apiPost("/v1/slack/install/complete", { browser, state, code });
  return destination(completed.ok ? "connected" : completed.status === 401 ? "expired" : "failed");
}
