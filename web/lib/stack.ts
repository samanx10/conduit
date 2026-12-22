// What Conduit is built on, and the job each piece does (PRODUCT.md). These
// are dependencies, not customers or partners.
export type StackItem = { name: string; role: string };

// No cloud is required: everything here runs in containers on any host, and
// the answer model is whichever provider the workspace brings a key for.
export const stack: StackItem[] = [
  { name: "Postgres + pgvector", role: "documents + retrieval" },
  { name: "Go", role: "gateway + tool pipeline" },
  { name: "MCP", role: "tools" },
  { name: "Redis", role: "rate limits" },
  { name: "Any model (BYOK)", role: "cited answers" },
];
