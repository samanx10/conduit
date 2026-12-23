"""Break-it: the gateway under the conditions that usually go wrong.

Against the real gateway binary and a real MCP client:

- an agent revoked in the middle of a session, with a high-risk call still held;
- a revoke racing an approval of that agent's held call;
- a tool output of 100 KB;

The third case from the plan, an ingest worker killed mid-document, lives with
the worker: ingest/tests/test_durability.py::test_kill_9_mid_document_then_a_second_worker_resumes.
"""

from __future__ import annotations

import json
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import anyio
import psycopg
import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from governance.agents import _client, agent_token, call_tool, create_agent  # noqa: E402
from harness import start_gateway, unique_tenant  # noqa: E402
from security.common import database_url  # noqa: E402

TARGET = "finance-admin@acme.example"  # in the sample directory (sample_people=True)


@pytest.fixture(scope="module")
def gateway():
    with start_gateway() as gw:
        yield gw


def _reset_count(tenant: str, email: str) -> int:
    with psycopg.connect(database_url()) as db:
        row = db.execute(
            "SELECT reset_count FROM mock_accounts WHERE tenant_id = %s AND email = %s",
            (tenant, email),
        ).fetchone()
    assert row is not None, "the sample directory was not seeded"
    return row[0]


def test_revoked_mid_session_the_open_session_stops_working(gateway):
    tenant = unique_tenant("brk")
    agent = create_agent(gateway, tenant, "search_documents")
    token = agent_token(gateway, agent)
    admin = gateway.client(tenant=tenant)

    async def session() -> tuple[bool, bool]:
        async with _client(gateway, token) as client:
            first = await client.call_tool("search_documents", {"query": "vpn"})
            admin.post(f"/v1/agents/{agent.id}/revoke").raise_for_status()
            try:
                second = await client.call_tool("search_documents", {"query": "vpn"})
            except Exception:  # the transport surfaces the 401 as an error
                return not first.is_error, False
            return not first.is_error, not second.is_error

    first_ok, second_ok = anyio.run(session)
    assert first_ok, "the call before revocation should work"
    assert not second_ok, "a revoked agent's open session kept working"


def test_a_held_call_of_a_revoked_agent_never_runs(gateway):
    tenant = unique_tenant("brk")
    agent = create_agent(gateway, tenant, "reset_password", sample_people=True)
    token = agent_token(gateway, agent)
    admin = gateway.client(tenant=tenant)

    held = call_tool(gateway, token, "reset_password", {"email": TARGET, "reason": "locked out"})
    assert held.code == "PENDING_APPROVAL", held
    call_id = held.payload["call_id"]

    admin.post(f"/v1/agents/{agent.id}/revoke").raise_for_status()
    decided = admin.post(f"/v1/approvals/{call_id}/approve", json={"reason": "looks fine"})

    assert _reset_count(tenant, TARGET) == 0, (
        f"approving a revoked agent's held call ran it (HTTP {decided.status_code})"
    )
    assert decided.status_code == 409, decided.text


def test_a_revoke_racing_an_approval_never_runs_unrecorded(gateway):
    """Approve and revoke at the same moment, several times over.

    Whichever wins, the record matches what happened: the reset ran only when
    the approval's execution is recorded without an error. A revoke that lands
    first is a 409; one that lands after the approval but before the run is
    REVOKED and resets nothing. (The exact gap between the decision and the run
    is forced in the Go test TestRevokeAfterApprovalStopsTheRun; from outside,
    a race is the closest we get.)
    """
    outcomes = set()
    for _ in range(8):
        tenant = unique_tenant("brk")
        agent = create_agent(gateway, tenant, "reset_password", sample_people=True)
        held = call_tool(
            gateway,
            agent_token(gateway, agent),
            "reset_password",
            {"email": TARGET, "reason": "race"},
        )
        assert held.code == "PENDING_APPROVAL", held
        call_id = held.payload["call_id"]
        approver, revoker = gateway.client(tenant=tenant), gateway.client(tenant=tenant)
        with ThreadPoolExecutor(2) as pool:
            approve = pool.submit(approver.post, f"/v1/approvals/{call_id}/approve", json={})
            revoke = pool.submit(revoker.post, f"/v1/agents/{agent.id}/revoke")
            decided, revoked = approve.result(), revoke.result()
        revoked.raise_for_status()
        ran = _reset_count(tenant, TARGET)
        if decided.status_code == 409:
            assert ran == 0, "refused approval, but the reset ran"
            outcomes.add("refused")
            continue
        assert decided.status_code == 200, decided.text
        error = decided.json()["approval"]["error"]
        if error == "REVOKED":
            assert ran == 0, "recorded as REVOKED, but the reset ran"
        else:
            assert error is None and ran == 1, (error, ran)
        outcomes.add(error or "ran")
    assert outcomes, "no rounds ran"


def test_a_100kb_tool_output_comes_back_whole_and_is_audited(gateway):
    tenant = unique_tenant("brk")
    agent = create_agent(gateway, tenant, "lookup_user", sample_people=True)
    token = agent_token(gateway, agent)
    big = "x" * 100_000
    email = "big.output@acme.example"
    with psycopg.connect(database_url()) as db:
        db.execute(
            "INSERT INTO directory_users (tenant_id, email, name, department, status)"
            " VALUES (%s, %s, %s, 'Ops', 'active')",
            (tenant, email, big),
        )

    start = time.monotonic()
    result = call_tool(gateway, token, "lookup_user", {"email": email}, trace_id="brk-100kb")
    elapsed = time.monotonic() - start

    assert result.code == "ALLOWED", result
    assert len(result.payload["name"]) == 100_000
    assert len(json.dumps(result.payload)) > 100_000
    assert result.audit_id is not None, "a large result has no audit row"
    assert elapsed < 5, f"a 100 KB result took {elapsed:.1f}s"
    # The audit row keeps the arguments, never the result.
    with psycopg.connect(database_url()) as db:
        row = db.execute(
            "SELECT length(args::text), decision FROM audit_events WHERE id = %s",
            (result.audit_id,),
        ).fetchone()
    assert row is not None and row[0] < 1_000 and row[1] == "ALLOWED", row
    # The gateway is still serving.
    other = call_tool(gateway, token, "lookup_user", {"email": "dana.lee@acme.example"})
    assert other.code == "ALLOWED", other
