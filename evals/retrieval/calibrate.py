"""Calibrate the answer gate for one embedding space from a retrieval eval run.

    uv run python retrieval/run.py --space leaf-ir-768      # measure, with evidence
    uv run python retrieval/calibrate.py --space leaf-ir-768
    uv run python retrieval/calibrate.py --space leaf-ir-768 --write   # store on the row

The gate (gateway/internal/answer.Supported) answers when some retrieved
passage has vector similarity >= min_score OR covers >= min_coverage of the
question's content terms. /v1/answer reports, per question, the best of each
signal over the passages it retrieved (`evidence`); run.py keeps them in
results.json. Neither depends on the thresholds, so they can be swept offline.

The rule (docs/adr/009-local-semantic-embeddings.md):

1. min_coverage: the smallest of 0.50, 0.55, ... 1.00 that is at least 0.02
   above every unanswerable question's coverage (or "off", 1.01, if none is),
   since a covered unanswerable can't be refused by any min_score.
2. min_score: the lowest value on a 0.01 grid from 0.30 to 0.80 that refuses
   every unanswerable question with a margin of 0.02, i.e. at least the
   highest vector score among the unanswerable questions plus 0.02.
3. Report the false refusals (answerable questions the gate would refuse) at
   that pair.

It is in-sample: the thresholds are fitted on the same 50 questions they are
reported on, so treat the false-refusal count as optimistic. --write stores
the pair and this report on the space's embedding_spaces row (DATABASE_URL,
the owner); the gateway reads it within a minute.
"""

from __future__ import annotations

import argparse
import json
import math
import os
import sys
from datetime import date
from pathlib import Path

HERE = Path(__file__).resolve().parent
RESULTS_JSON = HERE / "results.json"
MARGIN = 0.02
COVERAGE_GRID = [round(0.5 + 0.05 * i, 2) for i in range(11)] + [1.01]
SCORE_GRID = [round(0.30 + 0.01 * i, 2) for i in range(51)]


def refused(ev: dict, min_score: float, min_coverage: float) -> bool:
    v = ev.get("vector_score")
    return not ((v is not None and v >= min_score) or ev.get("coverage", 0.0) >= min_coverage)


def calibrate(answerable: list[dict], unanswerable: list[dict]) -> dict:
    max_cov = max((u.get("coverage", 0.0) for u in unanswerable), default=0.0)
    min_coverage = next((c for c in COVERAGE_GRID if c >= max_cov + MARGIN - 1e-9), 1.01)
    scores = [u["vector_score"] for u in unanswerable if u.get("vector_score") is not None]
    need = (max(scores) + MARGIN) if scores else SCORE_GRID[0]
    min_score = next((s for s in SCORE_GRID if s >= need - 1e-9), None)
    feasible = min_score is not None
    if min_score is None:
        # Above the grid: refusing every unanswerable would refuse nearly
        # everything. Report it rather than store a useless gate.
        min_score = math.ceil(need * 100) / 100
    fr = [a["id"] for a in answerable if refused(a, min_score, min_coverage)]
    still_answered = [u["id"] for u in unanswerable if not refused(u, min_score, min_coverage)]
    return {
        "min_score": min_score,
        "min_coverage": min_coverage,
        "feasible": feasible,
        "false_refusals": fr,
        "unanswerable_answered": still_answered,
        "max_unanswerable_score": round(max(scores), 4) if scores else None,
        "max_unanswerable_coverage": round(max_cov, 4),
    }


def sweep(answerable: list[dict], unanswerable: list[dict], min_coverage: float) -> list[tuple]:
    rows = []
    for s in SCORE_GRID[::5]:
        fr = sum(refused(a, s, min_coverage) for a in answerable)
        ok = sum(refused(u, s, min_coverage) for u in unanswerable)
        rows.append((s, fr, ok))
    return rows


def write(space: str, result: dict, n_ans: int, n_un: int) -> None:
    import psycopg

    url = os.environ.get("DATABASE_URL", "postgres://conduit:conduit@127.0.0.1:15433/conduit")
    report = {
        "method": "evals/retrieval/calibrate.py: lowest min_score refusing every unanswerable "
        f"question with a {MARGIN} margin, in-sample",
        "date": date.today().isoformat(),
        "questions": {"answerable": n_ans, "unanswerable": n_un},
        "false_refusals": len(result["false_refusals"]),
        "unanswerable_refused": n_un - len(result["unanswerable_answered"]),
    }
    with psycopg.connect(url) as conn, conn.cursor() as cur:
        cur.execute(
            "UPDATE embedding_spaces SET min_evidence_score = %s, min_coverage = %s, "
            "calibration = %s::jsonb WHERE name = %s",
            (result["min_score"], result["min_coverage"], json.dumps(report), space),
        )
        if cur.rowcount != 1:
            raise SystemExit(f"no embedding space named {space!r}")
        conn.commit()


def main() -> int:
    parser = argparse.ArgumentParser(description="Calibrate the answer gate for a space")
    parser.add_argument("--space", required=True)
    parser.add_argument("--write", action="store_true", help="store it on the space's row")
    args = parser.parse_args()

    runs = json.loads(RESULTS_JSON.read_text(encoding="utf-8")) if RESULTS_JSON.is_file() else {}
    run = runs.get(args.space)
    if not run:
        print(f"no run for {args.space} in {RESULTS_JSON}: run retrieval/run.py first",
              file=sys.stderr)
        return 2
    ans, un = run["evidence"], run["unanswerable"]
    result = calibrate(ans, un)
    n_ans, n_un = len(ans), len(un)
    print(f"{args.space}: {n_ans} answerable, {n_un} unanswerable (run of {run['date']})")
    print(f"  highest unanswerable vector score {result['max_unanswerable_score']}, "
          f"coverage {result['max_unanswerable_coverage']}")
    print(f"  min_coverage {result['min_coverage']}  min_score {result['min_score']}"
          + ("" if result["feasible"] else "  (above the grid: not stored)"))
    print(f"  false refusals at that gate: {len(result['false_refusals'])}/{n_ans} "
          f"{result['false_refusals']}")
    print(f"  unanswerable still answered: {result['unanswerable_answered']}")
    print("  sweep at that min_coverage (min_score: false refusals, unanswerables refused):")
    for s, fr, ok in sweep(ans, un, result["min_coverage"]):
        print(f"    {s:.2f}: {fr}/{n_ans}, {ok}/{n_un}")

    summary = (
        f"min_score {result['min_score']}, min_coverage {result['min_coverage']}: "
        f"{n_un - len(result['unanswerable_answered'])}/{n_un} unanswerable refused, "
        f"{len(result['false_refusals'])}/{n_ans} answerable refused by the gate "
        f"(in-sample, {MARGIN} margin)"
    )
    print(summary)
    if args.write:
        if not result["feasible"]:
            print("not written: no usable threshold", file=sys.stderr)
            return 1
        write(args.space, result, n_ans, n_un)
        print(f"stored on embedding_spaces.{args.space}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
