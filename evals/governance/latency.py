"""Gateway overhead on the MCP hot path, measured.

    uv run python governance/latency.py            # 100 calls, after 10 warm-up calls

Boots the real gateway binary (harness.py), creates an agent granted
search_documents, and makes N sequential calls through /mcp with a real MCP
client. Reports:

* end to end: wall time per tools/call as the client sees it (HTTP, MCP
  framing, every stage, the tool itself and the audit write);
* gateway total: the audit row's total_us, from token verification to the end
  of execute (it cannot include the audit insert that stores it);
* pipeline overhead: the sum of every stage except execute, from the audit
  row's per-stage timings (authenticate incl. token verify and the revocation
  lookup, tenant, the per-agent and per-tool rate limits in Redis, grant,
  validate, risk). The audit write is not in it; it is the bulk of the gap
  between gateway total and end to end, together with HTTP and MCP framing;
* execute: the tool alone (query embedding + one pgvector query).

Local numbers on one machine, single process, hashing-v1. Not a load test.
"""

from __future__ import annotations

import argparse
import statistics
import sys
import time
from pathlib import Path

import anyio

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from governance.agents import _client, agent_token, create_agent  # noqa: E402
from harness import start_gateway  # noqa: E402

QUERIES = ["refund policy", "security review", "vacation days", "expense limit", "onboarding"]


def pct(values: list[float], p: float) -> float:
    ordered = sorted(values)
    k = max(0, min(len(ordered) - 1, round(p / 100 * len(ordered) + 0.5) - 1))
    return ordered[k]


async def measure(gw, token: str, n: int, warmup: int) -> tuple[list[float], list[int]]:
    wall, audit_ids = [], []
    async with _client(gw, token) as client:
        for i in range(warmup + n):
            query = QUERIES[i % len(QUERIES)]
            start = time.perf_counter()
            result = await client.call_tool("search_documents", {"query": query, "limit": 5})
            elapsed = (time.perf_counter() - start) * 1000
            if result.is_error:
                raise SystemExit(f"call {i} failed: {result.content}")
            if i >= warmup:
                wall.append(elapsed)
                audit_ids.append((result.meta or {})["conduit/audit_id"])
    return wall, audit_ids


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("-n", type=int, default=100)
    parser.add_argument("--warmup", type=int, default=10)
    # A regression budget, not a target: measured p95 is under 1 ms locally,
    # and shared CI runners are several times slower.
    parser.add_argument("--max-overhead-p95-ms", type=float, default=10.0)
    args = parser.parse_args()

    env = {
        "RATE_LIMIT_PER_MINUTE": "1000000",
        "RATE_LIMIT_BURST": "100000",
        "AGENT_RATE_PER_MINUTE": "1000000",
        "AGENT_RATE_BURST": "100000",
    }
    with start_gateway(extra_env=env) as gw:
        agent = create_agent(gw, "acme", "search_documents", name="latency-probe")
        token = agent_token(gw, agent)
        wall, ids = anyio.run(measure, gw, token, args.n, args.warmup)

        admin = gw.client(tenant="acme")
        rows: dict[int, dict] = {}
        cursor = None
        while len(rows) < len(ids):
            params = {"agent_id": agent.id, "limit": 200} | ({"cursor": cursor} if cursor else {})
            body = admin.get("/v1/audit", params=params).json()
            rows |= {e["id"]: e for e in body["events"]}
            cursor = body["next_cursor"]
            if not cursor:
                break

    overhead, execute, server_total = [], [], []
    for audit_id in ids:
        stages = rows[audit_id]["stage_us"]
        execute.append(stages["execute"] / 1000)
        overhead.append(sum(v for k, v in stages.items() if k != "execute") / 1000)
        server_total.append(rows[audit_id]["total_us"] / 1000)

    print(f"{len(wall)} search_documents calls through /mcp (after {args.warmup} warm-up), ms")
    print(f"{'':28}{'p50':>8}{'p95':>8}{'max':>8}")
    for label, values in [
        ("end to end (client)", wall),
        ("gateway total (server)", server_total),
        ("pipeline excl. execute", overhead),  # stages 1-6
        ("execute (tool only)", execute),
    ]:
        print(f"{label:28}{pct(values, 50):8.2f}{pct(values, 95):8.2f}{max(values):8.2f}")
    print(f"mean pipeline excl. execute: {statistics.mean(overhead):.2f} ms")
    if pct(overhead, 95) > args.max_overhead_p95_ms:
        raise SystemExit(
            f"pipeline overhead p95 {pct(overhead, 95):.2f} ms is over the"
            f" {args.max_overhead_p95_ms:g} ms budget"
        )


if __name__ == "__main__":
    main()
