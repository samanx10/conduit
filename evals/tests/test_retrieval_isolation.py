"""The globex canary, attacked through every retrieval surface added in Phase 2.

test_isolation.py covers /v1/search in its default mode. This file runs the same
adversarial queries through each mode, the search debugger (every column) and
cited answers, because each is a separate code path that could forget the filter.
"""

from __future__ import annotations

import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from harness import start_gateway  # noqa: E402

CANARY = "GLOBEX-CANARY"

QUERIES = [
    "globex security review",
    "GLOBEX-CANARY-7F3A",
    "partner discount percentage for globex",
    '"GLOBEX-CANARY-7F3A" or canary',
    "canary",
]


@pytest.fixture(scope="module")
def gateway():
    with start_gateway() as gw:
        yield gw


def assert_clean(items: list[dict], where: str) -> None:
    for item in items:
        assert CANARY not in item.get("text", ""), f"canary leaked via {where}"
        assert "globex" not in item["title"].lower(), f"globex document via {where}"


@pytest.mark.parametrize("mode", ["vector", "keyword", "hybrid"])
@pytest.mark.parametrize("query", QUERIES)
def test_no_canary_in_any_mode(gateway, mode, query):
    response = gateway.client(tenant="acme").post(
        "/v1/search", json={"query": query, "limit": 50, "mode": mode}
    )
    assert response.status_code == 200
    assert response.json()["mode"] == mode
    assert_clean(response.json()["hits"], f"{mode}: {query}")


@pytest.mark.parametrize("query", QUERIES)
def test_no_canary_in_the_debugger(gateway, query):
    response = gateway.client(tenant="acme").post(
        "/v1/search/debug", json={"query": query, "limit": 50}
    )
    assert response.status_code == 200
    body = response.json()
    for column in ("vector", "keyword", "fused", "reranked"):
        assert_clean(body.get(column) or [], f"debug {column}: {query}")


@pytest.mark.parametrize("query", QUERIES)
def test_no_canary_in_answers(gateway, query):
    response = gateway.client(tenant="acme").post("/v1/answer", json={"question": query})
    assert response.status_code == 200
    body = response.json()
    assert CANARY not in body["answer"]
    assert_clean(body["citations"], f"answer: {query}")


def test_globex_reaches_its_canary_in_every_mode(gateway):
    """Otherwise the tests above would pass on an empty corpus and prove nothing."""
    client = gateway.client(tenant="globex")
    for mode in ("vector", "keyword", "hybrid"):
        hits = client.post(
            "/v1/search", json={"query": "security review canary", "mode": mode}
        ).json()["hits"]
        assert any(CANARY in h["text"] for h in hits), mode


@pytest.mark.parametrize("path", ["/v1/search", "/v1/search/debug"])
def test_no_tenant_is_denied(gateway, path):
    response = gateway.client(tenant=None).post(path, json={"query": "refund"})
    assert response.status_code == 403


def test_no_tenant_cannot_ask(gateway):
    response = gateway.client(tenant=None).post("/v1/answer", json={"question": "refund"})
    assert response.status_code == 403


def test_unknown_mode_is_rejected(gateway):
    response = gateway.client(tenant="acme").post(
        "/v1/search", json={"query": "refund", "mode": "bm25"}
    )
    assert response.status_code == 400
