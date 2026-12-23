"""Measure retrieval quality against the running gateway, per embedding space.

    uv run python retrieval/run.py                        # the corpus tenant's current space
    uv run python retrieval/run.py --space leaf-ir-768    # move the tenant there first
    uv run python retrieval/run.py --space hashing-v1 --json

--space moves the corpus tenant (acme) to that space with the real re-embed
path (python -m ingest.reembed --drain, the worker's code) before measuring, so
leaf-ir-768 needs the embedder sidecar at EMBEDDER_URL for both the re-embed
and the gateway. Without --space the tenant is measured where it is.

Three channels over the answerable questions: vector (the space's embeddings),
keyword (Postgres FTS) and hybrid (RRF of the two). Reports recall@5 and MRR
per channel, then:

* ACL: a group-restricted document must never reach a caller outside the group
  (vector, keyword, hybrid, the debugger, an answer's citations), and must be
  found by a caller inside it (hybrid, top 5).
* Unanswerable: /v1/answer must refuse.
* False refusals: answerable questions /v1/answer refused, split into the gate
  (no model called; this is what calibrate.py tunes) and the model (the
  offline fake declines when no question word is in a passage).

Each run's numbers go to results.json under the space's name; results.md is
rendered from every space measured there. These are the only retrieval numbers
allowed in STATUS.md, the README or the landing page, always with the method.
"""

from __future__ import annotations

import argparse
import json
import os
import platform
import subprocess
import sys
from dataclasses import dataclass
from datetime import date
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from harness import REPO_ROOT, start_gateway  # noqa: E402

HERE = Path(__file__).resolve().parent
QUESTIONS = HERE / "questions.json"
RESULTS = HERE / "results.md"
RESULTS_JSON = HERE / "results.json"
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


def search(client, text: str, mode: str, limit: int = K) -> dict:
    response = client.post("/v1/search", json={"query": text, "limit": limit, "mode": mode})
    response.raise_for_status()
    return response.json()


def evaluate(client, questions: list[dict], mode: str = "hybrid", k: int = K) -> list[Result]:
    results: list[Result] = []
    for q in questions:
        rank = None
        for position, hit in enumerate(search(client, q["text"], mode, k)["hits"], start=1):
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
        if any(h["title"] == restricted for h in search(outsider, case["text"], mode, 10)["hits"]):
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
    if not any(
        h["title"] == restricted for h in search(insider, case["text"], "hybrid", K)["hits"]
    ):
        failures.append("not found by a group member")
    return {"id": case["id"], "text": case["text"], "failures": failures}


def ask(client, text: str) -> dict:
    """/v1/answer's verdict and the gate's evidence for one question."""
    response = client.post("/v1/answer", json={"question": text})
    response.raise_for_status()
    body = response.json()
    ev = body.get("evidence") or {}
    return {
        "refused": bool(body["refused"]),
        "refused_by": body.get("refused_by"),
        "vector_score": ev.get("vector_score"),
        "coverage": ev.get("coverage", 0.0),
        "min_score": ev.get("min_score"),
        "min_coverage": ev.get("min_coverage"),
        "space": body.get("space"),
        "degraded": bool(body.get("degraded")),
    }


def move_tenant(tenant: str, space: str) -> None:
    """Put the corpus tenant on `space` through the real re-embed path."""
    env = os.environ.copy()
    subprocess.run(
        ["uv", "run", "python", "-m", "ingest.reembed", "--tenant", tenant, "--space", space,
         "--drain"],
        cwd=REPO_ROOT / "ingest",
        env=env,
        check=True,
    )


def run(spec: dict, space: str | None = None) -> dict:
    tenant = spec["tenant"]
    if space:
        move_tenant(tenant, space)
    with start_gateway() as gateway:
        # A caller in no group: only unrestricted documents are visible.
        client = gateway.client(tenant=tenant)
        probe = search(client, "refund", "hybrid", 1)
        if probe.get("degraded"):
            raise SystemExit(
                f"the gateway can't embed queries in {probe.get('space')}: is EMBEDDER_URL set "
                "and the embedder running?"
            )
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
        unanswerable = [{"id": q["id"], "text": q["text"], **ask(client, q["text"])}
                        for q in spec["unanswerable"]]
        answerable = [{"id": q["id"], "text": q["text"], **ask(client, q["text"])}
                      for q in spec["questions"]]

    gate = answerable[0]
    false_refusals = [a["id"] for a in answerable if a["refused"]]
    calibration = stored_calibration(probe.get("space"))
    return {
        "corpus": tenant,
        "space": probe.get("space"),
        "date": date.today().isoformat(),
        "machine": f"{platform.system()} {platform.machine()}",
        "answerable": len(spec["questions"]),
        "channels": channels,
        "per_question": per_question,
        "acl": acl,
        "acl_pass": sum(not c["failures"] for c in acl),
        "unanswerable": unanswerable,
        "refused": sum(u["refused"] for u in unanswerable),
        "gate": {"min_score": gate["min_score"], "min_coverage": gate["min_coverage"]},
        "evidence": answerable,
        "false_refusals": false_refusals,
        "false_refusals_gate": [a["id"] for a in answerable if a["refused_by"] == "gate"],
        "false_refusals_model": [a["id"] for a in answerable if a["refused_by"] == "model"],
        "calibration": calibration,
    }


def stored_calibration(space: str | None) -> str | None:
    """How the space's gate was set (embedding_spaces.calibration), for the table."""
    import psycopg

    url = os.environ.get("DATABASE_URL", "postgres://conduit:conduit@127.0.0.1:15433/conduit")
    with psycopg.connect(url) as conn, conn.cursor() as cur:
        cur.execute("SELECT calibration FROM embedding_spaces WHERE name = %s", (space,))
        row = cur.fetchone()
    if not row or not row[0]:
        return None
    c = row[0]
    parts = [c.get("method", "")]
    if "phase8_rule" in c:
        r = c["phase8_rule"]
        parts.append(
            f"not recalibrated, to keep EMBEDDER=none as it was: the phase 8 rule would set "
            f"{r['min_score']} / {r['min_coverage']} and refuse {r['false_refusals']}/"
            f"{r['questions']['answerable']} answerable questions"
        )
    if "false_refusals" in c:
        q = c.get("questions", {})
        parts.append(
            f"{c.get('unanswerable_refused')}/{q.get('unanswerable')} unanswerable refused and "
            f"{c['false_refusals']}/{q.get('answerable')} answerable refused when fitted, "
            f"{c.get('date')}"
        )
    return "; ".join(p for p in parts if p)


SPACE_NOTES = {
    "hashing-v1": "hashing-v1 (lexical hashing, ADR-003): a floor, not a semantic benchmark",
    "leaf-ir-768": "leaf-ir-768 (MongoDB/mdbr-leaf-ir, fp32 ONNX in the local embedder, ADR-009)",
}


def table(all_runs: dict) -> str:
    lines = [
        "# Retrieval eval",
        "",
        "Generated by `evals/retrieval/run.py` (method in its docstring and in "
        "docs/adr/009-local-semantic-embeddings.md). One section per embedding space; each "
        "space's gate is the one stored on its embedding_spaces row when the run happened "
        "(calibrated by `retrieval/calibrate.py`, in-sample on these same questions).",
    ]
    for name in sorted(all_runs):
        out = all_runs[name]
        n_acl, n_un = len(out["acl"]), len(out["unanswerable"])
        lines += [
            "",
            f"## {name}",
            "",
            f"{out['date']}, {out['machine']}. Corpus: {out['corpus']} ({out['answerable']} "
            f"answerable + {n_acl} ACL + {n_un} unanswerable questions). Embeddings: "
            f"{SPACE_NOTES.get(name, name)}.",
            "",
            f"| Channel | recall@{K} | MRR |",
            "| --- | --- | --- |",
        ]
        for mode in MODES:
            s = out["channels"][mode]
            lines.append(f"| {mode} | {s[f'recall@{K}']:.3f} | {s['mrr']:.3f} |")
        g = out["gate"]
        lines += [
            "",
            f"ACL: {out['acl_pass']}/{n_acl} pass (no leak to a caller outside the group in any "
            "mode, the debugger or answer citations; found by a group member).",
            f"Gate: vector score >= {g['min_score']} or coverage >= {g['min_coverage']}. "
            f"Unanswerable: {out['refused']}/{n_un} refused by /v1/answer. "
            f"False refusals on answerable questions: {len(out['false_refusals'])}/"
            f"{out['answerable']} ({len(out['false_refusals_gate'])} by the gate, "
            f"{len(out['false_refusals_model'])} by the offline fake model).",
        ]
        if out.get("calibration"):
            lines += ["", f"Calibration: {out['calibration']}"]
    return "\n".join(lines) + "\n"


def load_runs() -> dict:
    if RESULTS_JSON.is_file():
        return json.loads(RESULTS_JSON.read_text(encoding="utf-8"))
    return {}


def save_run(out: dict) -> dict:
    runs = load_runs()
    runs[out["space"]] = out
    RESULTS_JSON.write_text(json.dumps(runs, indent=1, ensure_ascii=False) + "\n", encoding="utf-8")
    RESULTS.write_text(table(runs), encoding="utf-8")
    return runs


def main() -> int:
    parser = argparse.ArgumentParser(description="Conduit retrieval eval")
    parser.add_argument("--space", help="move the corpus tenant to this embedding space first")
    parser.add_argument("--json", action="store_true", help="print machine-readable results")
    parser.add_argument("--min-recall", type=float, default=None,
                        help="exit 1 if hybrid recall@5 is below this (CI gate)")
    parser.add_argument("--max-false-refusals", type=int, default=None,
                        help="exit 1 if the gate refuses more answerable questions than this")
    args = parser.parse_args()

    out = run(json.loads(QUESTIONS.read_text(encoding="utf-8")), args.space)
    runs = save_run(out)

    if args.json:
        print(json.dumps(out, indent=2))
    else:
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
        print(table({out["space"]: runs[out["space"]]}))

    failed = False
    if out["acl_pass"] != len(out["acl"]):
        print("FAIL: an ACL case leaked or was not found", file=sys.stderr)
        failed = True
    recall = out["channels"]["hybrid"][f"recall@{K}"]
    if args.min_recall is not None and recall < args.min_recall:
        print(f"FAIL: hybrid recall@{K} {recall} < {args.min_recall}", file=sys.stderr)
        failed = True
    gate_fr = len(out["false_refusals_gate"])
    if args.max_false_refusals is not None and gate_fr > args.max_false_refusals:
        print(f"FAIL: {gate_fr} gate false refusals > {args.max_false_refusals}", file=sys.stderr)
        failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main())
