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


def database_url() -> str:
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
