import "server-only";

import { SAMPLE_QUESTIONS } from "@/lib/document-format";
import { getSampleStatus, listDocuments } from "@/lib/documents";

export type CorpusState = {
  /** The gateway answered; when false, the pages stay usable and say nothing about the corpus. */
  known: boolean;
  /** Ready documents the caller can read. */
  ready: number;
  /** Documents of any status. */
  total: number;
  /** Starter questions, when the sample corpus is in this workspace. */
  starters: readonly string[];
};

/**
 * What Ask and Retrieval need to know before the first question: whether
 * there is anything to search, and whether the sample (which the starter
 * questions are about) is loaded. The demo workspace is seeded with it.
 */
export async function corpusState(isDemo: boolean): Promise<CorpusState> {
  const [docs, sample] = await Promise.all([listDocuments({ limit: 1 }), isDemo ? null : getSampleStatus()]);
  if (!docs.ok) return { known: false, ready: 0, total: 0, starters: [] };
  const sampleLoaded = isDemo || (sample?.ok === true && sample.data.status === "done" && (sample.data.documents.ready ?? 0) > 0);
  return {
    known: true,
    ready: docs.data.counts.ready ?? 0,
    total: docs.data.total,
    starters: sampleLoaded ? SAMPLE_QUESTIONS : [],
  };
}
