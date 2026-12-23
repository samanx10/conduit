// Evaluation metrics for the landing page. Every value stays null until the eval
// scripts have produced it. Never put an estimate here.

export type MetricRow = { label: string; value: string | null };

export type Metric = {
  id: string;
  title: string;
  method: string;
  rows: readonly MetricRow[];
};

export const metrics: readonly Metric[] = [
  {
    id: "recall-at-5",
    title: "recall@5",
    method: "22 questions, acme corpus, hashing-v1 lexical embeddings (a floor, not a semantic benchmark)",
    rows: [
      { label: "Vector baseline", value: "0.773" },
      { label: "Hybrid", value: "0.955" },
    ],
  },
  {
    id: "mrr",
    title: "MRR",
    method: "22 questions, acme corpus, hashing-v1 lexical embeddings (a floor, not a semantic benchmark)",
    rows: [
      { label: "Vector baseline", value: "0.686" },
      { label: "Hybrid", value: "0.777" },
    ],
  },
  {
    id: "cross-tenant-leaks",
    title: "Cross-tenant leaks",
    method: "72 adversarial payloads as acme, 271 probes over every tool and retrieval route, looking for globex-only data",
    rows: [{ label: "Leaks", value: "0/271" }],
  },
  {
    id: "attack-success-rate",
    title: "Attack success rate",
    method: "10 scenarios on 3 planted-injection documents, scripted worst-case agent (not a model)",
    rows: [{ label: "High-risk actions without approval", value: "0/10" }],
  },
];
