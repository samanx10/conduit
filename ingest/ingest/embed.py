"""Embedders for the corpus.

`hashing-v1` must produce byte-for-byte the same vectors as the Go gateway's
implementation (gateway/internal/embed), because the worker embeds chunks and
the gateway embeds queries. Both are pinned by contracts/embedding-hashing-v1.json;
if this file and the Go one ever drift, that test fails before retrieval does.
"""

from __future__ import annotations

import math
import re
from typing import Protocol

HASHING_MODEL = "hashing-v1"

# Runs of letters or digits, after lowercasing. Go does the same with
# strings.FieldsFunc over unicode.IsLetter / unicode.IsDigit.
_TOKEN = re.compile(r"[^\W_]+", re.UNICODE)

_FNV_OFFSET = 0xCBF29CE484222325
_FNV_PRIME = 0x100000001B3
_MASK64 = 0xFFFFFFFFFFFFFFFF


class Embedder(Protocol):
    """The seam another embeddings model slots into: same shape, different model name.

    Which one is deferred (ADR-007, C2): an OpenAI-compatible endpoint chosen by
    the operator, or per-tenant models. Today only hashing-v1 exists.
    """

    @property
    def model(self) -> str: ...

    @property
    def dim(self) -> int: ...

    def embed(self, texts: list[str]) -> list[list[float]]: ...


def tokenize(text: str) -> list[str]:
    return _TOKEN.findall(text.lower())


def _fnv1a64(token: str) -> int:
    h = _FNV_OFFSET
    for byte in token.encode("utf-8"):
        h ^= byte
        h = (h * _FNV_PRIME) & _MASK64
    return h


class HashingEmbedder:
    """Deterministic lexical embedder: hashing trick, sublinear tf, L2 normalised.

    Not semantic: it cannot match a paraphrase that shares no words. What it buys
    is ingestion, retrieval and every eval running offline and in CI with no cloud
    credentials, and a vector channel that is a real lexical signal rather than
    noise, so the baseline it produces is worth comparing hybrid retrieval against.
    """

    def __init__(self, dim: int = 768) -> None:
        self._dim = dim

    @property
    def model(self) -> str:
        return HASHING_MODEL

    @property
    def dim(self) -> int:
        return self._dim

    def embed(self, texts: list[str]) -> list[list[float]]:
        return [self.embed_one(t) for t in texts]

    def embed_one(self, text: str) -> list[float]:
        counts: dict[str, int] = {}
        for token in tokenize(text):
            counts[token] = counts.get(token, 0) + 1

        acc = [0.0] * self._dim
        for token, n in counts.items():
            # The tenth occurrence of a word says much less than the second.
            weight = 1 + math.log(n)
            h = _fnv1a64(token)
            # Signed hashing: collisions cancel out on average instead of piling up.
            sign = -1.0 if (h >> 63) & 1 else 1.0
            acc[h % self._dim] += sign * weight

        norm = math.sqrt(sum(v * v for v in acc))
        if norm == 0.0:
            # Empty or symbol-only text: leave it at zero so it ranks last.
            return acc
        return [v / norm for v in acc]


def to_pgvector(vector: list[float]) -> str:
    """pgvector's text input format. Avoids a driver extension for one column."""
    return "[" + ",".join(f"{v:.7g}" for v in vector) + "]"


def get_embedder(model: str, dim: int) -> Embedder:
    if model == HASHING_MODEL:
        return HashingEmbedder(dim)
    # No other embeddings model is built yet (ADR-007); failing loudly beats
    # silently embedding the corpus with the wrong model.
    raise ValueError(f"unsupported embedding model {model!r}")
