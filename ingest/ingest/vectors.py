"""Which embedding spaces a chunk is written to, and writing it there (ADR-009).

A tenant searches one space (tenants.embedding_space, else
settings.default_space). While it moves to another (embedding_space_next, a
re-embed in progress) every new chunk is written to both, so the switch can't
miss a document uploaded halfway through.

`spaces_for_write` reads that inside the transaction that writes the chunks,
holding the tenant row FOR SHARE until it commits. The gateway takes the same
row FOR UPDATE to start or cancel a switch, and the re-embed takes it to flip,
so a document is either written before the switch starts (it is then ready,
and gets a re-embed job) or after (and is written to both): never neither.
The embedding calls happen before that transaction, not inside it: the
gateway's uploads take the tenant row too (under a 2 s lock timeout), so it
must never wait on a network call.

Vectors go to chunk_embeddings only; chunks.embedding is legacy (00200) and
left NULL. The first time this process writes a local space it compares the
sidecar's canary vector with the space's stored fingerprint (refusing to
write on a mismatch: another model is behind EMBEDDER_URL) or stores it.
"""

from __future__ import annotations

import base64
import hashlib
import math
import os
import threading
from collections.abc import Sequence
from dataclasses import dataclass

import psycopg

from ingest.embed import (
    WIDTH,
    Embedder,
    EmbedderUnavailable,
    EmbeddingRejected,
    GeminiEmbedder,
    HashingEmbedder,
    OpenAICompatEmbedder,
    env_timeout,
    to_pgvector,
)

# Must equal "canary" in contracts/embedding-leaf-ir.json and
# gateway/internal/embed.Canary (tests check both).
CANARY = "Conduit embedding canary: refunds are issued within 30 days of the invoice date."

HASHING, LOCAL, OPENAI, GEMINI = "hashing", "local", "openai", "gemini"


@dataclass(frozen=True)
class Space:
    id: int
    name: str
    provider: str
    model: str
    doc_model: str | None
    query_prefix: str
    doc_prefix: str
    fingerprint: tuple[float, ...] | None

    @property
    def document_model(self) -> str:
        return self.doc_model or self.model


def _parse_halfvec(text: str | None) -> tuple[float, ...] | None:
    if not text:
        return None
    return tuple(float(x) for x in text.strip("[]").split(","))


def load_spaces(cur: psycopg.Cursor) -> dict[int, Space]:
    cur.execute(
        "SELECT id, name, provider, model, doc_model, query_prefix, doc_prefix, "
        "fingerprint::text FROM embedding_spaces"
    )
    return {
        row[0]: Space(
            id=row[0],
            name=row[1],
            provider=row[2],
            model=row[3],
            doc_model=row[4],
            query_prefix=row[5],
            doc_prefix=row[6],
            fingerprint=_parse_halfvec(row[7]),
        )
        for row in cur.fetchall()
    }


def space_by_name(cur: psycopg.Cursor, name: str) -> Space:
    for space in load_spaces(cur).values():
        if space.name == name:
            return space
    raise ValueError(f"unknown embedding space {name!r}")


def tenant_spaces(cur: psycopg.Cursor, tenant: str, lock: bool = True) -> tuple[int, int | None]:
    """(active, next) for a tenant. lock=True holds the row FOR SHARE (see above)."""
    if lock:
        cur.execute("SELECT 1 FROM tenants WHERE id = %s FOR SHARE", (tenant,))
    cur.execute(
        "SELECT coalesce(t.embedding_space, s.default_space), t.embedding_space_next "
        "FROM settings s LEFT JOIN tenants t ON t.id = %s",
        (tenant,),
    )
    row = cur.fetchone()
    assert row is not None, "settings row is missing"
    return row[0], row[1]


@dataclass(frozen=True)
class Target:
    """One space to write, with the embedder for this tenant in it."""

    space: Space
    embedder: Embedder


def spaces_for_write(cur: psycopg.Cursor, tenant: str, lock: bool = True) -> list[Target]:
    """The tenant's active space and, during a re-embed, its next one.

    lock=False reads them without holding the tenant row: the worker embeds
    with that answer, then reads again with lock=True in the short transaction
    that writes, and embeds any space added in between (worker.process).
    """
    active, nxt = tenant_spaces(cur, tenant, lock=lock)
    spaces = load_spaces(cur)
    ids = [active] + ([nxt] if nxt is not None and nxt != active else [])
    return [Target(spaces[i], embedder_for(cur, tenant, spaces[i])) for i in ids]


# --- embedders -------------------------------------------------------------

_hashing = HashingEmbedder(WIDTH)
_checked: set[int] = set()
_checked_lock = threading.Lock()


def _dev() -> bool:
    return os.environ.get("CONDUIT_DEV", "") == "1"


def embedder_for(cur: psycopg.Cursor, tenant: str, space: Space) -> Embedder:
    """The document embedder for a tenant in a space."""
    if space.provider == HASHING:
        return _hashing
    if space.provider == LOCAL:
        url = os.environ.get("EMBEDDER_URL", "").strip()
        if not url:
            # Not the document's fault and not a passing outage either; the
            # job waits (with backoff) until the operator sets it.
            raise EmbedderUnavailable(f"EMBEDDER_URL is not set (space {space.name})")
        return OpenAICompatEmbedder(
            url,
            space.document_model,
            prefix=space.doc_prefix,
            timeout=env_timeout("EMBED_DOC_TIMEOUT", 120.0),
            max_batch=int(os.environ.get("EMBED_LOCAL_BATCH", "64")),
        )
    if space.provider in (OPENAI, GEMINI):
        if os.environ.get("ALLOW_BYOK_EMBEDDINGS", "true").strip().lower() in ("0", "false"):
            raise EmbeddingRejected(
                "workspace embedding providers are turned off on this deployment"
            )
        return _byok(cur, tenant, space)
    raise EmbeddingRejected(f"unknown embedding provider {space.provider!r}")


def _secrets_key() -> bytes:
    raw = os.environ.get("CONDUIT_SECRETS_KEY", "").strip()
    if raw:
        key = base64.b64decode(raw)
        if len(key) != 32:
            raise EmbeddingRejected("CONDUIT_SECRETS_KEY must be 32 bytes")
        return key
    if _dev():
        # The gateway's development key (internal/secrets): public, laptop only.
        return hashlib.sha256(
            b"conduit-insecure-development-key-do-not-use-in-production"
        ).digest()
    raise EmbedderUnavailable(
        "CONDUIT_SECRETS_KEY is not set, so the workspace's key can't be read"
    )


def open_sealed(sealed: bytes, aad: bytes, key: bytes | None = None) -> str:
    """AES-256-GCM nonce||ciphertext, as gateway/internal/secrets seals it."""
    from cryptography.exceptions import InvalidTag
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM

    try:
        return AESGCM(key or _secrets_key()).decrypt(sealed[:12], sealed[12:], aad).decode()
    except (InvalidTag, ValueError):
        raise EmbeddingRejected("the workspace's embeddings key could not be decrypted") from None


def _byok(cur: psycopg.Cursor, tenant: str, space: Space) -> Embedder:
    cur.execute(
        "SELECT provider, model, base_url, send_dimensions, key_sealed "
        "FROM tenant_embedding_keys WHERE tenant_id = %s",
        (tenant,),
    )
    row = cur.fetchone()
    if row is None or row[0] != space.provider:
        raise EmbeddingRejected(f"the workspace has no {space.provider} embeddings key")
    provider, model, base_url, send_dims, sealed = row
    key = open_sealed(bytes(sealed), b"embedding:" + tenant.encode())
    timeout = env_timeout("EMBED_BYOK_TIMEOUT", 60.0)
    if provider == OPENAI:
        return OpenAICompatEmbedder(
            base_url or "https://api.openai.com/v1",
            model,
            api_key=key,
            dimensions=WIDTH if send_dims else None,
            prefix=space.doc_prefix,
            timeout=timeout,
            max_batch=int(os.environ.get("EMBED_BYOK_BATCH", "128")),
            public_only=not _dev(),
        )
    return GeminiEmbedder(
        key,
        model,
        base_url=os.environ.get("GEMINI_BASE_URL", "").strip() or "https://generativelanguage.googleapis.com",
        prefix=space.doc_prefix,
        timeout=timeout,
        public_only=not _dev(),
    )


# --- embedding and writing --------------------------------------------------


@dataclass(frozen=True)
class Embedded:
    """One batch of texts embedded in every target space."""

    targets: Sequence[Target]
    vectors: Sequence[Sequence[list[float]]]  # [target][text] -> vector


def _cosine(a: Sequence[float], b: Sequence[float]) -> float:
    dot = sum(x * y for x, y in zip(a, b, strict=True))
    na = math.sqrt(sum(x * x for x in a))
    nb = math.sqrt(sum(y * y for y in b))
    return 0.0 if na == 0 or nb == 0 else dot / (na * nb)


def _check_fingerprint(cur: psycopg.Cursor, target: Target) -> None:
    """Once per process per local space: same model as the stored fingerprint, or store it."""
    space = target.space
    if space.provider != LOCAL:
        return
    with _checked_lock:
        if space.id in _checked:
            return
    got = target.embedder.embed([CANARY])[0]
    if space.fingerprint is not None:
        cos = _cosine(got, space.fingerprint)
        if cos < 0.999:
            raise EmbedderUnavailable(
                f"the embedder at EMBEDDER_URL returns different vectors for {space.name} than "
                f"the stored fingerprint (cosine {cos:.4f}): another model or revision is serving"
            )
    else:
        cur.execute(
            "UPDATE embedding_spaces SET fingerprint = %s::halfvec "
            "WHERE id = %s AND fingerprint IS NULL",
            (to_pgvector(got), space.id),
        )
    with _checked_lock:
        _checked.add(space.id)


def embed(cur: psycopg.Cursor, targets: Sequence[Target], texts: list[str]) -> Embedded:
    """Embed texts in every target space (the doc prefix is the embedder's)."""
    vectors = []
    for t in targets:
        _check_fingerprint(cur, t)
        vecs = t.embedder.embed(texts)
        if len(vecs) != len(texts) or any(len(v) != WIDTH for v in vecs):
            raise EmbeddingRejected(f"{t.space.name}: wrong vector shape")
        vectors.append(vecs)
    return Embedded(targets=targets, vectors=vectors)


def write(cur: psycopg.Cursor, tenant: str, chunk_ids: Sequence[int], batch: Embedded) -> None:
    """Upsert the batch's vectors for chunk_ids (same order as the texts)."""
    for target, vecs in zip(batch.targets, batch.vectors, strict=True):
        if len(vecs) != len(chunk_ids):
            raise ValueError("one vector per chunk")
        cur.executemany(
            "INSERT INTO chunk_embeddings (chunk_id, space, tenant_id, embedding) "
            "VALUES (%s, %s, %s, %s::halfvec) "
            "ON CONFLICT (chunk_id, space) DO UPDATE SET embedding = EXCLUDED.embedding",
            [
                (cid, target.space.id, tenant, to_pgvector(v))
                for cid, v in zip(chunk_ids, vecs, strict=True)
            ],
        )


def reset_checks() -> None:
    """Forget which spaces were fingerprint-checked (tests)."""
    with _checked_lock:
        _checked.clear()
