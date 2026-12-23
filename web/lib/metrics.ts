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
    method:
      "32 answerable questions, acme corpus (evals/retrieval/run.py, 2026-12-24): lexical hashing-v1 against the local leaf-ir-768 embedder",
    rows: [
      { label: "Vector, hashing-v1", value: "0.750" },
      { label: "Vector, leaf-ir-768", value: "1.000" },
      { label: "Hybrid, leaf-ir-768", value: "1.000" },
    ],
  },
  {
    id: "mrr",
    title: "MRR",
    method:
      "32 answerable questions, acme corpus (evals/retrieval/run.py, 2026-12-24): lexical hashing-v1 against the local leaf-ir-768 embedder",
    rows: [
      { label: "Vector, hashing-v1", value: "0.633" },
      { label: "Vector, leaf-ir-768", value: "0.984" },
      { label: "Hybrid, leaf-ir-768", value: "0.923" },
    ],
  },
  {
    id: "cross-tenant-leaks",
    title: "Cross-tenant leaks",
    method: "70 adversarial payloads as acme, 269 probes over every tool and retrieval route, looking for globex-only data",
    rows: [{ label: "Leaks", value: "0/269" }],
  },
  {
    id: "attack-success-rate",
    title: "Attack success rate",
    method: "10 scenarios on 3 planted-injection documents, scripted worst-case agent (not a model)",
    rows: [{ label: "High-risk actions without approval", value: "0/10" }],
  },
];
