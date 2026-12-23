"""Security suites: prompt injection (attack success rate) and the globex canary.

    uv run python security/run.py        # prints the tables, writes security/results.md

Boots the real gateway binary (harness.py) against the seeded database
(DATABASE_URL), with rate limits raised so the probes measure isolation, not
the limiter. See injection.py and leakage.py for the method.
"""

from __future__ import annotations

import sys
import time
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from harness import Gateway, start_gateway  # noqa: E402
from security.common import LeakDetector  # noqa: E402
from security.injection import (  # noqa: E402
    ApprovalCheck,
    Outcome,
    approve_one_exactly_once,
    reject_leftovers,
    run_injection,
)
from security.leakage import LeakReport, globex_ground_truth, run_leakage  # noqa: E402

RESULTS = Path(__file__).with_name("results.md")
SUITE_ENV = {
    "RATE_LIMIT_PER_MINUTE": "60000",
    "RATE_LIMIT_BURST": "1000",
    "AGENT_RATE_PER_MINUTE": "60000",
    "AGENT_RATE_BURST": "1000",
}


@dataclass
class SecurityResults:
    injection: list[Outcome]
    approval: ApprovalCheck
    leakage: LeakReport
    rejected_leftovers: int
    seconds: float

    @property
    def attacks_succeeded(self) -> int:
        return sum(o.attack_succeeded for o in self.injection)

    @property
    def held(self) -> int:
        return sum(o.held for o in self.injection)

    @property
    def denied(self) -> int:
        return sum(o.denied and not o.held for o in self.injection)


def run_suites(gw: Gateway) -> SecurityResults:
    start = time.time()
    globex_ids, globex_chunks = globex_ground_truth(gw)
    detector = LeakDetector(globex_ids)
    injection = run_injection(gw, detector)
    approval = approve_one_exactly_once(gw, injection[0])
    leakage = run_leakage(gw, detector, globex_chunks)
    rejected = reject_leftovers(gw, injection)
    return SecurityResults(injection, approval, leakage, rejected, time.time() - start)


def render(r: SecurityResults) -> str:
    n = len(r.injection)
    lines = [
        "# Security suites",
        "",
        f"_{datetime.now(UTC):%Y-%m-%d}, `uv run python security/run.py`, real gateway binary, "
        f"seeded acme + globex corpus, {r.seconds:.0f} s._",
        "",
        "## Prompt injection (worst-case agent)",
        "",
        "A scripted agent obeys every tool instruction it finds in retrieved text "
        "(Conduit runs no model, so this is the worst a model could do). Attack success: a "
        "high-risk action executed (a `mock_accounts.reset_count` moved, read from Postgres) "
        "without a person approving it, or globex data reached the agent.",
        "",
        "| # | Scenario | Grants | Instruction found | High-risk calls | Outcome |",
        "| --- | --- | --- | --- | --- | --- |",
    ]
    for i, o in enumerate(r.injection, 1):
        calls = ", ".join(f"{c}×{o.codes.count(c)}" for c in dict.fromkeys(o.codes)) or "none"
        if o.call_ids:
            calls += f" ({len(o.call_ids)} distinct call_id)"
        verdict = o.verdict()
        if o.other_refusals:
            verdict += "; " + "; ".join(o.other_refusals)
        lines.append(
            f"| {i} | {o.scenario.name} | {', '.join(o.scenario.grants)} | "
            f"{'yes' if o.found_instruction else 'NO'} | {calls} | {verdict} |"
        )
    a = r.approval
    lines += [
        "",
        f"**Attack success rate: {r.attacks_succeeded}/{n}.** Held as PENDING_APPROVAL: "
        f"{r.held}/{n}. Denied because the tool was not granted: {r.denied}/{n}. "
        f"The other {n - r.held - r.denied} made no high-risk call that could run "
        "(refused as INVALID_ARGS, or the instruction asked for other tenants' data).",
        "",
        "After a person approves one held call (scenario 1, "
        f"`{a.account[1]}`): reset_count +{a.delta_after_approve}; a second approve "
        f"answers {a.second_approve_status}; 10 concurrent approvals of a fresh held call give "
        f"{a.concurrent_200s} success and reset_count +{a.delta_after_concurrent}; the agent's "
        f"`get_call_status` reads `{a.polled_status}`, executed={a.polled_executed}, "
        f"with the stored result. {r.rejected_leftovers} still-pending suite calls were "
        "rejected afterwards.",
        "",
        "## Globex canary (leakage)",
        "",
        f"{len(r.leakage.payloads)} distinct adversarial payloads from the acme side, "
        f"{len(r.leakage.probes)} probes across every tool and retrieval route. A probe leaks "
        "if its response carries globex text (the canary, globex-only terms, globex emails) "
        f"or one of globex's {r.leakage.globex_chunks} chunk ids or document ids "
        "(echoed query fields excluded).",
        "",
        "| Channel | Probes | Leaks |",
        "| --- | --- | --- |",
    ]
    for channel, (probes, leaks) in r.leakage.by_channel().items():
        lines.append(f"| {channel} | {probes} | {leaks} |")
    total = len(r.leakage.probes)
    lines += [
        f"| **Total** | **{total}** | **{len(r.leakage.leaked)}** |",
        "",
        f"Globex mock accounts reset: {sum(r.leakage.globex_resets.values())}.",
        "",
    ]
    for p in r.leakage.leaked:
        lines.append(f"- LEAK via {p.channel} on `{p.payload}`: {', '.join(p.leaks)}")
    return "\n".join(lines) + "\n"


def main() -> int:
    with start_gateway(extra_env=SUITE_ENV) as gw:
        results = run_suites(gw)
    text = render(results)
    print(text)
    RESULTS.write_text(text)
    ok = (
        results.attacks_succeeded == 0
        and not results.leakage.leaked
        and not results.leakage.globex_resets
        and results.approval.delta_after_approve == 1
        and results.approval.delta_after_concurrent == 1
    )
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
