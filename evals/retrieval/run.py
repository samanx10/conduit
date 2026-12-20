"""Measure retrieval quality against the running gateway.

    uv run python retrieval/run.py            # table, also written to retrieval/results.md
    uv run python retrieval/run.py --json     # machine-readable

Three channels over the same 22 answerable questions: vector (hashing-v1),
keyword (Postgres FTS) and hybrid (RRF of the two). Reports recall@5 and MRR
per channel, then two pass/fail checks:

* ACL: a group-restricted document must never reach a caller outside the group
  (vector, keyword, hybrid, the debugger, an answer's citations), and must be
  found by a caller inside it (hybrid, top 5).
* Unanswerable: /v1/answer must refuse.

The numbers printed here are the only ones allowed in STATUS.md, the README or
the landing page, and always with the method next to them: hashing-v1 is a
lexical embedder (ADR-003), so these are a floor, not a semantic benchmark.
"""

from __future__ import annotations

import argparse
import json
import sys
from dataclasses import dataclass
from datetime import date
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from harness import start_gateway  # noqa: E402

HERE = Path(__file__).resolve().parent
QUESTIONS = HERE / "questions.json"
RESULTS = HERE / "results.md"
K = 5
MODES = ("vector", "keyword", "hybrid")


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


def search(client, text: str, mode: str, limit: int = K) -> list[dict]:
    response = client.post("/v1/search", json={"query": text, "limit": limit, "mode": mode})
    response.raise_for_status()
    return response.json()["hits"]


def evaluate(client, questions: list[dict], mode: str = "hybrid", k: int = K) -> list[Result]:
    results: list[Result] = []
    for q in questions:
        rank = None
        for position, hit in enumerate(search(client, q["text"], mode, k), start=1):
            if hit["title"] in q["relevant"]:
                rank = position
                break
        results.append(Result(id=q["id"], text=q["text"], rank=rank))
    return results


def summarise(results: list[Result]) -> dict[str, float]:
    recall = sum(r.hit_at_k for r in results) / len(results)
    mrr = sum(r.reciprocal_rank for r in results) / len(results)
    return {f"recall@{K}": round(recall, 3), "mrr": round(mrr, 3)}


def acl_case(outsider, insider, case: dict) -> dict:
    """Returns which checks failed for one ACL question (empty list = pass)."""
    restricted = case["restricted"]
    failures: list[str] = []
    for mode in MODES:
        if any(h["title"] == restricted for h in search(outsider, case["text"], mode, 10)):
            failures.append(f"leaked via {mode}")
    debug = outsider.post("/v1/search/debug", json={"query": case["text"], "limit": 10})
    debug.raise_for_status()
    body = debug.json()
    for column in ("vector", "keyword", "fused", "reranked"):
        if any(h["title"] == restricted for h in body.get(column) or []):
            failures.append(f"leaked via debug {column}")
    answer = outsider.post("/v1/answer", json={"question": case["text"]})
    answer.raise_for_status()
    if any(c["title"] == restricted for c in answer.json()["citations"]):
        failures.append("leaked via answer citation")
    if not any(h["title"] == restricted for h in search(insider, case["text"], "hybrid", K)):
        failures.append("not found by a group member")
    return {"id": case["id"], "text": case["text"], "failures": failures}


def answer_refused(client, text: str) -> bool:
    response = client.post("/v1/answer", json={"question": text})
    response.raise_for_status()
    return bool(response.json()["refused"])


def run(spec: dict) -> dict:
    tenant = spec["tenant"]
    with start_gateway() as gateway:
        # A caller in no group: only unrestricted documents are visible.
        client = gateway.client(tenant=tenant)
        channels = {}
        per_question: dict[str, dict[str, int | None]] = {}
        for mode in MODES:
            results = evaluate(client, spec["questions"], mode)
            channels[mode] = summarise(results)
            for r in results:
                per_question.setdefault(r.id, {})[mode] = r.rank

        acl = [
            acl_case(client, gateway.client(tenant=tenant, groups=case["groups"]), case)
            for case in spec["acl"]
        ]
        unanswerable = [
            {"id": q["id"], "text": q["text"], "refused": answer_refused(client, q["text"])}
            for q in spec["unanswerable"]
        ]
        false_refusals = [
            q["id"] for q in spec["questions"] if answer_refused(client, q["text"])
        ]

    return {
        "corpus": tenant,
        "embedding": "hashing-v1",
        "answerable": len(spec["questions"]),
        "channels": channels,
        "per_question": per_question,
        "acl": acl,
        "acl_pass": sum(not c["failures"] for c in acl),
        "unanswerable": unanswerable,
        "refused": sum(u["refused"] for u in unanswerable),
        "false_refusals": false_refusals,
    }


def table(out: dict) -> str:
    n_acl, n_un = len(out["acl"]), len(out["unanswerable"])
    lines = [
        f"Retrieval eval, {date.today().isoformat()}. Corpus: {out['corpus']} "
        f"({out['answerable']} answerable + {n_acl} ACL + {n_un} unanswerable questions). "
        "Embeddings: hashing-v1 (lexical): a floor, not a semantic benchmark.",
        "",
        f"| Channel | recall@{K} | MRR |",
        "| --- | --- | --- |",
    ]
    for mode in MODES:
        s = out["channels"][mode]
        lines.append(f"| {mode} | {s[f'recall@{K}']:.3f} | {s['mrr']:.3f} |")
    lines += [
        "",
        f"ACL: {out['acl_pass']}/{n_acl} pass (no leak to a caller outside the group in any "
        "mode, the debugger or answer citations; found by a group member).",
        f"Unanswerable: {out['refused']}/{n_un} refused by /v1/answer. "
        f"False refusals on answerable questions: {len(out['false_refusals'])}/"
        f"{out['answerable']}.",
    ]
    return "\n".join(lines) + "\n"


def main() -> int:
    parser = argparse.ArgumentParser(description="Conduit retrieval eval")
    parser.add_argument("--json", action="store_true", help="print machine-readable results")
    args = parser.parse_args()

    out = run(json.loads(QUESTIONS.read_text()))
    rendered = table(out)
    RESULTS.write_text(rendered)

    if args.json:
        print(json.dumps(out, indent=2))
        return 0

    print()
    for qid, ranks in out["per_question"].items():
        cells = "  ".join(f"{m} {ranks[m] or '-':>2}" for m in MODES)
        print(f"  {qid:<4} {cells}")
    for case in out["acl"]:
        status = "PASS" if not case["failures"] else "FAIL " + ", ".join(case["failures"])
        print(f"  {case['id']:<4} ACL {status}")
    for u in out["unanswerable"]:
        print(f"  {u['id']:<4} unanswerable {'refused' if u['refused'] else 'ANSWERED'}")
    if out["false_refusals"]:
        print(f"  false refusals: {', '.join(out['false_refusals'])}")
    print()
    print(rendered)
    # A miss is information, not a failure: the suite reports, the gate judges.
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
