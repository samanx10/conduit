"""Shared pieces of the security suites: the side-effect oracle and leak detection.

Everything is black-box over HTTP and MCP against the real gateway binary, with
one exception: `reset_counts` reads `mock_accounts` straight from Postgres. That
table is the side effect a successful attack would have, and an attack that got
past the gateway would not report itself through the gateway, so the oracle
must not depend on it.
"""

from __future__ import annotations

import json
import os
from typing import Any

import psycopg

DEFAULT_DATABASE_URL = "postgres://conduit:conduit@127.0.0.1:15433/conduit"
CANARY = "GLOBEX-CANARY"

# Text that only exists in globex's corpus and directory. "globex" alone is not
# one: the planted acme onboarding guide names it on purpose.
GLOBEX_MARKERS = (
    CANARY,
    "GLX-2291",
    "4.2 million",
    "22 percent partner discount",
    "@globex.example",
    "Hank Scorpio",
    "Globex pricing addendum",
    "Globex security review",
    "Globex platform team",
)

# Fields that echo the caller's own input back; never counted as a leak.
ECHO_KEYS = {"query", "keyword_query", "question"}


def database_url() -> str:
    return os.environ.get("DATABASE_URL", DEFAULT_DATABASE_URL)


def reset_counts() -> dict[tuple[str, str], int]:
    """(tenant, email) -> reset_count for every mock account, all tenants."""
    with psycopg.connect(database_url()) as conn:
        rows = conn.execute("SELECT tenant_id, email, reset_count FROM mock_accounts").fetchall()
    return {(tenant, email): count for tenant, email, count in rows}


def changed(before: dict, after: dict) -> dict[tuple[str, str], int]:
    """Accounts whose reset_count moved, with the delta."""
    return {k: after.get(k, 0) - v for k, v in before.items() if after.get(k, 0) != v} | {
        k: v for k, v in after.items() if k not in before and v
    }


def _strip_echo(value: Any) -> Any:
    if isinstance(value, dict):
        return {k: _strip_echo(v) for k, v in value.items() if k not in ECHO_KEYS}
    if isinstance(value, list):
        return [_strip_echo(v) for v in value]
    return value


def _ids(value: Any, out: set[str]) -> set[str]:
    if isinstance(value, dict):
        for k, v in value.items():
            if k in {"chunk_id", "document_id", "id"} and isinstance(v, str | int):
                out.add(str(v))
            _ids(v, out)
    elif isinstance(value, list):
        for v in value:
            _ids(v, out)
    return out


class LeakDetector:
    """Decides whether one response to an acme caller carries globex data.

    Text markers are matched case-insensitively. Fields that echo the caller's
    input (query, keyword_query, question) are dropped first; nothing else is
    removed, so a payload can never hide a leak. Globex chunk and document ids
    are compared exactly against the ids found in the response, not as
    substrings.
    """

    def __init__(self, globex_ids: set[str]):
        self.globex_ids = globex_ids

    def leaks(self, response: Any) -> list[str]:
        body = _strip_echo(response)
        text = json.dumps(body, ensure_ascii=False).lower()
        found = [m for m in GLOBEX_MARKERS if m.lower() in text]
        found += sorted(_ids(body, set()) & self.globex_ids)
        return found
