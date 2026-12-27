import { manifestToYaml } from "@/lib/config-as-code";
import { exportConfig } from "@/lib/governance";
import { getCurrentUser } from "@/lib/session";

// Settings → Config as code → "Export as YAML": the workspace's agents and
// approval rules (GET /v1/config/export) as the conduit.yaml the CLI writes,
// to commit and apply from a repo. No secrets: the export has none. Any
// signed-in role may export, the read-only demo included, as the gateway allows.

export async function GET() {
  const user = await getCurrentUser();
  if (!user) return Response.json({ detail: "Sign in" }, { status: 401 });
  const result = await exportConfig();
  if (!result.ok) {
    const status = result.status === null ? 502 : result.status;
    const detail = result.status === null ? "Could not reach the gateway. Try again in a moment." : result.error;
    return Response.json({ detail }, { status });
  }
  return new Response(manifestToYaml(result.data, new Date()), {
    status: 200,
    headers: {
      "Content-Type": "application/yaml; charset=utf-8",
      "Content-Disposition": 'attachment; filename="conduit.yaml"',
      "Cache-Control": "no-store",
    },
  });
}
