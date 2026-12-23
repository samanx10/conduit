"""Agent onboarding from outside the process (Phase 8 W2).

The acceptance path with the real gateway binary and the Python MCP client: a
preset agent is created in one request, its Claude Code connection (an MCP
key on /mcp/key, sent as a static header) lists exactly the preset's tools,
and it keeps working after the agent token's lifetime has passed. Rotation
keeps the agent and refuses the old secret once the overlap is over.
"""

from __future__ import annotations

import sys
import time
from pathlib import Path

import httpx
import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from governance.agents import Agent, agent_token, call_tool, list_tools  # noqa: E402
from harness import start_gateway, unique_tenant  # noqa: E402

# Every agent also has the system tools get_call_status and withdraw_call.
READER_TOOLS = ["get_call_status", "get_passage", "search_documents", "withdraw_call"]


@pytest.fixture(scope="module")
def gateway():
    # The shortest token lifetime the gateway allows, so the test can outlive it.
    with start_gateway(extra_env={"AGENT_TOKEN_TTL": "1m"}) as gw:
        yield gw


def test_preset_agent_connects_with_a_static_key_past_the_token_ttl(gateway):
    tenant = unique_tenant("onb")
    admin = gateway.client(tenant=tenant)
    response = admin.post("/v1/agents", json={"preset": "knowledge-reader", "mcp_key": True})
    assert response.status_code == 201, response.text
    body = response.json()
    assert body["agent"]["name"] == "knowledge-reader"
    assert sorted(body["grants"]) == ["get_passage", "search_documents"]
    key = body["mcp_key"]["key"]
    connect = body["connect"]
    assert connect["mcp_key_url"] == f"{gateway.base_url}/mcp/key"
    claude_code = connect["snippets"]["claude_code"]
    assert f"claude mcp add --transport http conduit {gateway.base_url}/mcp/key" in claude_code
    assert key in claude_code

    agent = Agent(
        id=body["agent"]["id"],
        client_id=body["agent"]["client_id"],
        client_secret=body["client_secret"],
        tenant=tenant,
    )
    token = agent_token(gateway, agent)
    assert list_tools(gateway, key, path="/mcp/key") == READER_TOOLS
    assert list_tools(gateway, token) == READER_TOOLS

    # Past the token's minute (plus the verifier's 10 s skew): the token is
    # refused, the key still works.
    time.sleep(72)
    with pytest.raises(Exception):  # noqa: B017 - the client raises on 401
        list_tools(gateway, token)
    assert list_tools(gateway, key, path="/mcp/key") == READER_TOOLS
    result = call_tool(gateway, key, "search_documents", {"query": "hello"}, path="/mcp/key")
    assert result.code == "ALLOWED"

    # Revoking the agent stops the key on its next request.
    admin.post(f"/v1/agents/{agent.id}/revoke").raise_for_status()
    with pytest.raises(Exception):  # noqa: B017
        list_tools(gateway, key, path="/mcp/key")


def test_rotation_keeps_the_agent_and_ends_the_old_secret(gateway):
    tenant = unique_tenant("onb")
    admin = gateway.client(tenant=tenant)
    created = admin.post("/v1/agents", json={"preset": "support-triage", "sample_people": False})
    created.raise_for_status()
    body = created.json()
    old = Agent(body["agent"]["id"], body["agent"]["client_id"], body["client_secret"], tenant)

    rotated = admin.post(f"/v1/agents/{old.id}/rotate-secret", json={"keep_old_seconds": 1})
    rotated.raise_for_status()
    new_body = rotated.json()
    assert new_body["agent"]["id"] == old.id
    assert sorted(new_body["agent"]["grants"]) == ["get_passage", "lookup_user", "search_documents"]
    new = Agent(old.id, old.client_id, new_body["client_secret"], tenant)
    assert agent_token(gateway, old)  # inside the overlap
    time.sleep(1.5)
    refused = httpx.post(
        f"{gateway.base_url}/oauth/token",
        data={
            "grant_type": "client_credentials",
            "client_id": old.client_id,
            "client_secret": old.client_secret,
        },
    )
    assert refused.status_code == 401
    assert list_tools(gateway, agent_token(gateway, new)) == [
        "get_call_status",
        "get_passage",
        "lookup_user",
        "search_documents",
        "withdraw_call",
    ]


def test_discovery_documents(gateway):
    conduit = httpx.get(f"{gateway.base_url}/.well-known/conduit").json()
    assert conduit["mcp_url"] == f"{gateway.base_url}/mcp"
    resource = httpx.get(f"{gateway.base_url}/.well-known/oauth-protected-resource/mcp").json()
    assert resource["authorization_servers"] == [f"{gateway.base_url}/oauth"]
    server = httpx.get(f"{gateway.base_url}/.well-known/oauth-authorization-server/oauth").json()
    assert server["grant_types_supported"] == ["client_credentials"]
    assert server["token_endpoint"] == f"{gateway.base_url}/oauth/token"
    unauthorized = httpx.post(
        f"{gateway.base_url}/mcp", json={}, headers={"Authorization": "Bearer x"}
    )
    assert unauthorized.status_code == 401
    assert "resource_metadata=" in unauthorized.headers["www-authenticate"]
