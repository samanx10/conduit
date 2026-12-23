"""A team-only upload, attacked by everyone outside the team.

The seeded corpus proves the ACL filter on chunks the seeder wrote. This suite
proves the path a customer takes: a member uploads a file "Visible to" one
team, the real ingest worker ingests it (copying the document's ACL onto every
chunk), and then nobody outside the team can find it by searching, ranking,
asking, listing, opening it, or re-uploading the same bytes. An admin opening
it to everyone must take effect on the chunks at once.

The canary is a made-up word, fresh per run, so a hit can only come from this
document.
"""

from __future__ import annotations

import os
import random
import string
import subprocess
import sys
from pathlib import Path
from urllib.parse import quote, urlsplit, urlunsplit

import psycopg
import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from harness import REPO_ROOT, start_gateway, unique_tenant  # noqa: E402
from security.common import database_url  # noqa: E402

TEAM = "eval-hr"
OUTSIDER_GROUPS: list[list[str] | None] = [None, [], ["eval-sales"]]
INGEST_LOGIN = "conduit_ingest_login"
DEV_INGEST_PASSWORD = "conduit-ingest-dev"  # docker-compose.yml's default


def _canary() -> str:
    return "aclcanary" + "".join(random.choices(string.ascii_lowercase, k=10))


def _ingest_url(owner_url: str) -> str:
    """The worker's runtime login, so the drain runs on its real grants."""
    if explicit := os.environ.get("INGEST_DATABASE_URL"):
        return explicit
    password = os.environ.get("INGEST_DB_PASSWORD", DEV_INGEST_PASSWORD)
    parts = urlsplit(owner_url)
    host = parts.hostname or "127.0.0.1"
    netloc = f"{INGEST_LOGIN}:{quote(password, safe='')}@{host}"
    if parts.port:
        netloc += f":{parts.port}"
    return urlunsplit(parts._replace(netloc=netloc))


def _drain() -> None:
    env = os.environ | {"DATABASE_URL": _ingest_url(database_url())}
    subprocess.run(
        ["uv", "run", "python", "-m", "ingest.worker", "--drain"],
        cwd=REPO_ROOT / "ingest",
        env=env,
        check=True,
        timeout=300,
    )


@pytest.fixture(scope="module")
def gateway():
    with start_gateway() as gw:
        yield gw


@pytest.fixture(scope="module")
def upload(gateway):
    tenant = unique_tenant("aclup")
    with psycopg.connect(database_url()) as db:
        db.execute("INSERT INTO tenants (id, name) VALUES (%s, 'ACL upload eval')", (tenant,))
    canary = _canary()
    body = (
        f"# Compensation review {canary}\n\n"
        f"The {canary} band for staff engineers is reviewed every March by HR. "
        "Only the HR team may read this file.\n"
    ).encode()
    member = gateway.client(tenant=tenant, role="member", groups=[TEAM])
    response = member.post(
        "/v1/documents",
        data={"groups": TEAM},
        files={"file": (f"{canary}.md", body, "text/markdown")},
    )
    assert response.status_code == 202, response.text
    queued = response.json()
    assert queued["acl"] == [TEAM]
    _drain()
    try:
        yield tenant, canary, body, queued["document_id"]
    finally:
        with psycopg.connect(database_url()) as db:
            db.execute("DELETE FROM tenants WHERE id = %s", (tenant,))


def _texts(items: list[dict]) -> str:
    return "\n".join(f"{i.get('title', '')}\n{i.get('text', '')}" for i in items)


def test_the_team_finds_its_upload(gateway, upload):
    """Otherwise every test below would pass on a document that never ingested."""
    tenant, canary, _, doc_id = upload
    team = gateway.client(tenant=tenant, role="member", groups=[TEAM])
    detail = team.get(f"/v1/documents/{doc_id}").json()
    assert detail["status"] == "ready", detail
    for mode in ("vector", "keyword", "hybrid"):
        hits = team.post("/v1/search", json={"query": canary, "mode": mode}).json()["hits"]
        assert canary in _texts(hits), mode


@pytest.mark.parametrize("groups", OUTSIDER_GROUPS)
def test_outsiders_never_retrieve_it(gateway, upload, groups):
    tenant, canary, _, _ = upload
    outsider = gateway.client(tenant=tenant, role="admin", groups=groups)
    for mode in ("vector", "keyword", "hybrid"):
        response = outsider.post("/v1/search", json={"query": canary, "limit": 50, "mode": mode})
        assert response.status_code == 200
        assert canary not in _texts(response.json()["hits"]), f"search {mode}"
    debug = outsider.post("/v1/search/debug", json={"query": canary, "limit": 50}).json()
    for column in ("vector", "keyword", "fused", "reranked"):
        assert canary not in _texts(debug.get(column) or []), f"debug {column}"
    answer = outsider.post("/v1/answer", json={"question": f"What is the {canary} band?"}).json()
    assert canary not in answer["answer"]
    assert canary not in _texts(answer["citations"])


@pytest.mark.parametrize("groups", OUTSIDER_GROUPS)
def test_outsiders_cannot_list_open_or_page_it(gateway, upload, groups):
    tenant, canary, _, doc_id = upload
    outsider = gateway.client(tenant=tenant, role="admin", groups=groups)
    listing = outsider.get("/v1/documents", params={"q": canary}).json()
    assert listing["documents"] == [] and listing["total"] == 0
    assert outsider.get(f"/v1/documents/{doc_id}").status_code == 404
    assert outsider.get(f"/v1/documents/{doc_id}/passages").status_code == 404
    assert outsider.post(f"/v1/documents/{doc_id}/reingest").status_code == 404


def test_re_uploading_the_bytes_does_not_reveal_the_title(gateway, upload):
    tenant, canary, body, _ = upload
    outsider = gateway.client(tenant=tenant, role="member", groups=["eval-sales"])
    response = outsider.post("/v1/documents", files={"file": ("copy.md", body, "text/markdown")})
    assert response.status_code == 200
    reply = response.json()
    assert reply["duplicate"] is True and reply["duplicate_of"] is None
    assert canary not in response.text


def test_opening_it_to_everyone_reaches_the_chunks_at_once(gateway, upload):
    # Last on purpose: it widens the ACL the tests above rely on.
    tenant, canary, _, doc_id = upload
    admin = gateway.client(tenant=tenant, role="admin", groups=[TEAM])
    response = admin.patch(f"/v1/documents/{doc_id}/acl", json={"groups": []})
    assert response.status_code == 200, response.text
    outsider = gateway.client(tenant=tenant, role="member", groups=["eval-sales"])
    hits = outsider.post("/v1/search", json={"query": canary, "mode": "keyword"}).json()["hits"]
    assert canary in _texts(hits)
