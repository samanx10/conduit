"""Seed the demo corpus.

    uv run python -m ingest.seed              # acme + the globex canary tenant
    uv run python -m ingest.seed --tenant acme

Two tenants on purpose. `acme` is what the demo user lands in; `globex` exists
only so the isolation suite can prove an acme caller never sees its canary.

Seeding writes documents and queues jobs directly. In the product, the gateway
owns the enqueue path (upload endpoint); this is a fixture loader, not that path.
"""

from __future__ import annotations

import argparse
import json
import logging
from pathlib import Path

import psycopg

from ingest.db import connect
from ingest.extract import TEXT_SUFFIXES, mime_for

log = logging.getLogger("ingest.seed")

CORPUS_ROOT = Path(__file__).resolve().parent.parent / "corpus"
TENANT_NAMES = {"acme": "Acme", "globex": "Globex (canary tenant)"}


def title_for(path: Path) -> str:
    return path.stem.replace("-", " ").replace("_", " ").capitalize()


def acl_map(directory: Path) -> dict[str, list[str]]:
    """Per-file group allow-lists from <tenant>/acl.json. Unlisted means everyone."""
    path = directory / "acl.json"
    if not path.is_file():
        return {}
    acl = json.loads(path.read_text(encoding="utf-8")).get("acl", {})
    return {name: [str(g) for g in groups] for name, groups in acl.items()}


def seed_tenant(conn: psycopg.Connection, tenant: str) -> int:
    directory = CORPUS_ROOT / tenant
    if not directory.is_dir():
        raise SystemExit(f"no corpus directory for tenant {tenant!r}: {directory}")
    acls = acl_map(directory)

    with conn.cursor() as cur:
        cur.execute(
            "INSERT INTO tenants (id, name) VALUES (%s, %s) ON CONFLICT (id) DO NOTHING",
            (tenant, TENANT_NAMES.get(tenant, tenant)),
        )

        queued = 0
        for path in sorted(directory.iterdir()):
            if path.suffix.lower() not in TEXT_SUFFIXES | {".pdf"}:
                continue
            source_uri = str(path.resolve())

            # Re-seeding is idempotent: the same file keeps its document row and
            # is simply queued for ingestion again.
            cur.execute(
                """
                INSERT INTO documents (tenant_id, title, source_uri, mime, acl, status, size_bytes)
                VALUES (%s, %s, %s, %s, %s, 'pending', %s)
                ON CONFLICT (tenant_id, source_uri)
                DO UPDATE SET status = 'pending', error = NULL, acl = EXCLUDED.acl,
                              size_bytes = EXCLUDED.size_bytes, updated_at = now()
                RETURNING id
                """,
                (
                    tenant,
                    title_for(path),
                    source_uri,
                    mime_for(path),
                    acls.get(path.name, []),
                    path.stat().st_size,
                ),
            )
            row = cur.fetchone()
            assert row is not None
            document_id = row[0]
            # Chunks carry their own copy of the ACL for retrieval. If a job is
            # already queued the insert below does nothing, so without this the
            # existing chunks would keep a looser ACL than the document.
            cur.execute(
                "UPDATE chunks SET acl = %s WHERE document_id = %s",
                (acls.get(path.name, []), document_id),
            )

            # The partial unique index allows one open job per document, so a
            # second seed while a job is still queued does nothing.
            cur.execute(
                """
                INSERT INTO ingest_jobs (document_id)
                VALUES (%s)
                ON CONFLICT (document_id) WHERE status IN ('queued', 'running')
                DO NOTHING
                """,
                (document_id,),
            )
            queued += 1
    conn.commit()
    return queued


def main() -> None:
    parser = argparse.ArgumentParser(description="Seed Conduit's demo corpus")
    parser.add_argument(
        "--tenant", action="append", help="tenant to seed (default: acme and globex)"
    )
    args = parser.parse_args()
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")

    tenants = args.tenant or ["acme", "globex"]
    with connect() as conn:
        for tenant in tenants:
            count = seed_tenant(conn, tenant)
            log.info("tenant %s: %d document(s) queued", tenant, count)
    log.info("now run: uv run python -m ingest.worker --drain")


if __name__ == "__main__":
    main()
