Retrieval eval, 2026-12-23. Corpus: acme (22 answerable + 5 ACL + 3 unanswerable questions). Embeddings: hashing-v1 (lexical): a floor, not a semantic benchmark.

| Channel | recall@5 | MRR |
| --- | --- | --- |
| vector | 0.773 | 0.686 |
| keyword | 0.955 | 0.833 |
| hybrid | 0.955 | 0.777 |

ACL: 5/5 pass (no leak to a caller outside the group in any mode, the debugger or answer citations; found by a group member).
Unanswerable: 3/3 refused by /v1/answer. False refusals on answerable questions: 9/22.
