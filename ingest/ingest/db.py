"""Postgres access for the worker.

The worker has no HTTP surface: Postgres is the only thing it and the gateway
share (ADR-002). It reads jobs and writes chunks; it never creates or alters a
table, because db/migrations owns the schema.
"""

from __future__ import annotations

import os
from dataclasses import dataclass

import psycopg

DEFAULT_DATABASE_URL = "postgres://conduit:conduit@127.0.0.1:15433/conduit"


_configured_url: str | None = None


def configure(url: str) -> None:
    """Use this URL for every connection (the worker's checked config)."""
    global _configured_url
    _configured_url = url


def database_url() -> str:
    if _configured_url:
        return _configured_url
    return os.environ.get("DATABASE_URL", DEFAULT_DATABASE_URL)


def connect() -> psycopg.Connection:
    # autocommit off: claiming a job and updating a document happen in
    # transactions the worker controls explicitly.
    return psycopg.connect(database_url())


@dataclass(frozen=True)
class Settings:
    embedding_model: str
    embedding_dim: int
    text_search_config: str


def read_settings(conn: psycopg.Connection) -> Settings:
    with conn.cursor() as cur:
        cur.execute("SELECT embedding_model, embedding_dim, text_search_config FROM settings")
        row = cur.fetchone()
    if row is None:
        raise RuntimeError("settings row is missing: run the migrations")
    return Settings(embedding_model=row[0], embedding_dim=row[1], text_search_config=row[2])


# Why the connected role could switch off the database's own guards (the
# append-only triggers, the tool_calls status machine): a superuser, or a role
# that owns, or can become the owner of, tables in public. The same check as
# the gateway's store.Privileged; empty means a runtime role (migration 00100).
PRIVILEGED_SQL = """
SELECT r.rolname, r.rolsuper,
       COALESCE((SELECT array_agg(c.relname::text ORDER BY c.relname)
                 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
                 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
                   AND pg_has_role(r.oid, c.relowner, 'MEMBER')), '{}')
FROM pg_roles r WHERE r.rolname = current_user
"""


def privileged(conn: psycopg.Connection) -> str:
    with conn.cursor() as cur:
        cur.execute(PRIVILEGED_SQL)
        row = cur.fetchone()
    conn.rollback()
    if row is None:
        return ""
    role, superuser, owned = row
    if superuser:
        return f"{role} is a superuser"
    if owned:
        shown = ", ".join(owned[:5]) + (", ..." if len(owned) > 5 else "")
        return f"{role} owns {shown}"
    return ""
