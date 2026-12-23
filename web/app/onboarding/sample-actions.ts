"use server";

import { revalidatePath } from "next/cache";

import { apiGet, apiPost } from "@/lib/api";
import type { SampleLoad } from "@/lib/document-format";
import type { Result } from "@/lib/knowledge";
import { getCurrentUser } from "@/lib/session";
import { listGroups } from "@/lib/workspace-db";

// Loading the sample corpus (audit CUX-01): one sample_load job per workspace,
// which the ingest worker expands into ordinary documents. Asking twice is
// harmless: the gateway answers with the load already under way.

export async function requestSampleLoad(): Promise<Result<SampleLoad>> {
  const user = await getCurrentUser();
  if (!user?.workspaceId) return { ok: false, error: "Name your workspace first." };
  if (user.isDemo) return { ok: false, error: "The demo workspace already has the sample documents." };
  // The workspace's teams (Settings → Groups): a sample file the corpus keeps
  // to a team stays restricted only when the workspace has that team, and is
  // open to everyone otherwise.
  const teams = (await listGroups(user.workspaceId)).map((g) => g.slug);
  const res = await apiPost<SampleLoad>("/v1/workspace/sample", { teams });
  if (!res.ok) return { ok: false, error: res.error };
  revalidatePath("/app/documents");
  revalidatePath("/app");
  return res;
}

export async function sampleLoadStatus(): Promise<Result<SampleLoad>> {
  const res = await apiGet<SampleLoad>("/v1/workspace/sample");
  return res.ok ? res : { ok: false, error: res.error };
}
