"""Measure retrieval quality against the running gateway.

    uv run python -m retrieval.run

Reports recall@5 and MRR per question and overall. The numbers printed here are
the only ones allowed on the landing page or in the README, and they are
reported with the method and the corpus next to them, because recall@5 on five
questions over eight documents is a smoke test, not a benchmark.

Today there is one retrieval channel (vector). The point of running it now is to
have the baseline recorded before hybrid retrieval lands, so the comparison is
measured rather than claimed.
"""

from __future__ import annotations

import argparse
import json
import sys
from dataclasses import dataclass
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from harness import start_gateway  # noqa: E402

QUESTIONS = Path(__file__).resolve().parent / "questions.json"
K = 5


@dataclass
class Result:
    id: str
    text: str
    rank: int | None  # 1-based rank of the first relevant hit, None if missed

    @property
    def hit_at_k(self) -> bool:
        return self.rank is not None and self.rank <= K

    @property
    def reciprocal_rank(self) -> float:
        return 0.0 if self.rank is None else 1.0 / self.rank


def evaluate(client, questions: list[dict], k: int = K) -> list[Result]:
    results: list[Result] = []
    for q in questions:
        response = client.post("/v1/search", json={"query": q["text"], "limit": k})
        response.raise_for_status()
        hits = response.json()["hits"]

        rank = None
        for position, hit in enumerate(hits, start=1):
            if hit["title"] in q["relevant"]:
                rank = position
                break
        results.append(Result(id=q["id"], text=q["text"], rank=rank))
    return results


def report(results: list[Result]) -> dict[str, float]:
    recall = sum(r.hit_at_k for r in results) / len(results)
    mrr = sum(r.reciprocal_rank for r in results) / len(results)
    return {f"recall@{K}": round(recall, 3), "mrr": round(mrr, 3)}


def main() -> int:
    parser = argparse.ArgumentParser(description="Conduit retrieval eval")
    parser.add_argument("--json", action="store_true", help="print machine-readable results")
    args = parser.parse_args()

    spec = json.loads(QUESTIONS.read_text())
    tenant = spec["tenant"]

    with start_gateway() as gateway:
        client = gateway.client(tenant=tenant)
        results = evaluate(client, spec["questions"])

    summary = report(results)

    if args.json:
        print(
            json.dumps(
                {
                    "channel": "vector",
                    "corpus": tenant,
                    "questions": len(results),
                    **summary,
                    "per_question": [{"id": r.id, "rank": r.rank} for r in results],
                },
                indent=2,
            )
        )
    else:
        print(
            f"\nRetrieval eval  ·  channel: vector  ·  corpus: {tenant}"
            f"  ·  {len(results)} questions\n"
        )
        for r in results:
            where = f"rank {r.rank}" if r.rank else "not found"
            print(f"  {'PASS' if r.hit_at_k else 'MISS'}  {r.id}  {where:<10}  {r.text}")
        print(f"\n  recall@{K} {summary[f'recall@{K}']}    MRR {summary['mrr']}\n")

    # A miss is information, not a failure: the suite reports, the gate judges.
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
