"""Speak to the governed tool path the way an agent does.

An admin (a human token from the harness) creates an agent and grants it
tools over the admin API; the agent trades its client credentials for a token
at /oauth/token and calls tools with a real MCP client over Streamable HTTP.
"""

from __future__ import annotations

import json
from dataclasses import dataclass
from typing import Any

import anyio
import httpx
from mcp import Client
from mcp.client.oauth import BearerAuth

from harness import Gateway


@dataclass
class Agent:
    id: str
    client_id: str
    client_secret: str
    tenant: str


@dataclass
class ToolResult:
    """What a model would see: ALLOWED with a payload, or an error code."""

    code: str
    payload: dict[str, Any]
    audit_id: int | None


def create_agent(gw: Gateway, tenant: str, *tools: str, name: str = "eval-agent") -> Agent:
    admin = gw.client(tenant=tenant)
    response = admin.post("/v1/agents", json={"name": name})
    response.raise_for_status()
    body = response.json()
    agent = Agent(
        id=body["agent"]["id"],
        client_id=body["agent"]["client_id"],
        client_secret=body["client_secret"],
        tenant=tenant,
    )
    for tool in tools:
        admin.post("/v1/grants", json={"agent_id": agent.id, "tool": tool}).raise_for_status()
    return agent


def agent_token(gw: Gateway, agent: Agent) -> str:
    response = httpx.post(
        f"{gw.base_url}/oauth/token",
        data={
            "grant_type": "client_credentials",
            "client_id": agent.client_id,
            "client_secret": agent.client_secret,
        },
        timeout=10.0,
    )
    response.raise_for_status()
    return response.json()["access_token"]


def _client(gw: Gateway, token: str) -> Client:
    return Client(f"{gw.base_url}/mcp", auth=BearerAuth(token), cache=None, mode="legacy")


async def _list_tools(gw: Gateway, token: str) -> list[str]:
    async with _client(gw, token) as client:
        result = await client.list_tools()
        return sorted(tool.name for tool in result.tools)


async def _call_many(
    gw: Gateway, token: str, calls: list[tuple[str, dict[str, Any], dict[str, Any] | None]]
) -> list[ToolResult]:
    out = []
    async with _client(gw, token) as client:
        for name, args, meta in calls:
            result = await client.call_tool(name, args, meta=meta)  # type: ignore[arg-type]
            text = result.content[0].text if result.content else "null"  # type: ignore[union-attr]
            payload = json.loads(text) if text else {}
            meta_out = result.meta or {}
            audit_id = meta_out.get("conduit/audit_id")
            if result.is_error:
                out.append(ToolResult(payload["code"], payload, audit_id))
            else:
                out.append(ToolResult("ALLOWED", payload, audit_id))
    return out


def list_tools(gw: Gateway, token: str) -> list[str]:
    return anyio.run(_list_tools, gw, token)


def call_tool(
    gw: Gateway, token: str, name: str, args: dict[str, Any], trace_id: str | None = None
) -> ToolResult:
    meta = {"trace_id": trace_id} if trace_id else None
    return anyio.run(_call_many, gw, token, [(name, args, meta)])[0]


def call_tools(
    gw: Gateway, token: str, calls: list[tuple[str, dict[str, Any], dict[str, Any] | None]]
) -> list[ToolResult]:
    """Several calls over one client, as an agent in a loop would make them."""
    return anyio.run(_call_many, gw, token, calls)
