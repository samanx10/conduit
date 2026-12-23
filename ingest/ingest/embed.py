"""Embedders for the corpus.

`hashing-v1` must produce byte-for-byte the same vectors as the Go gateway's
implementation (gateway/internal/embed), because the worker embeds chunks and
the gateway embeds queries. Both are pinned by contracts/embedding-hashing-v1.json;
if this file and the Go one ever drift, that test fails before retrieval does.

The other embedders are HTTP clients (ADR-009): `OpenAICompatEmbedder` for the
local sidecar (embedder/) and any OpenAI-compatible provider, `GeminiEmbedder`
for Gemini. Standard library only, like storage.py. Their failures come in two
kinds the worker treats differently:

* EmbedderUnavailable (a StorageUnavailable): down, slow, 429, 5xx. The job is
  put back with the storage backoff and its attempt handed back, so an outage
  never fails the backlog.
* EmbeddingRejected (an ExtractionError): the provider refused the key (401,
  403) or answers with the wrong shape. Retrying can't help; the document
  fails with that reason.

Error messages carry a status, never a response body: a provider's error can
echo document text, and the key must never reach a log.
"""

from __future__ import annotations

import functools
import http.client
import ipaddress
import json
import math
import os
import re
import socket
import ssl
import urllib.error
import urllib.parse
import urllib.request
from typing import Protocol

from ingest.extract import ExtractionError
from ingest.storage import StorageUnavailable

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


WIDTH = 768


class EmbedderUnavailable(StorageUnavailable):
    """The embedder or provider is down, slow or busy: retry later."""


class EmbeddingRejected(ExtractionError):
    """The provider refused the request in a way a retry won't fix."""


def embeddings_url(base: str) -> str:
    """The endpoint for an OpenAI-compatible base URL (same rule as the gateway's)."""
    base = base.rstrip("/")
    return base + "/embeddings" if base.endswith("/v1") else base + "/v1/embeddings"


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):  # noqa: ANN001
        # A 30x from a provider could send the key somewhere else.
        raise urllib.error.HTTPError(req.full_url, code, "redirect refused", headers, fp)


_OPENER = urllib.request.build_opener(_NoRedirect)


def _internal(ip: ipaddress.IPv4Address | ipaddress.IPv6Address) -> bool:
    if isinstance(ip, ipaddress.IPv6Address) and ip.ipv4_mapped is not None:
        ip = ip.ipv4_mapped
    return (
        ip.is_loopback
        or ip.is_private
        or ip.is_link_local
        or ip.is_multicast
        or ip.is_unspecified
        or ip.is_reserved
        or ip in ipaddress.ip_network("100.64.0.0/10")
    )


def resolve_public_host(url: str) -> str:
    """The address to connect to for url, refusing an internal one.

    For a workspace's own base URL (BYOK), so it can't aim the worker at the
    metadata service or another container: every address the host resolves to
    must be public (not loopback, private, link-local, CGNAT and so on), and
    the request then goes to the first of them (_post with public_only), not
    to whatever a second lookup answers. A name with a zero TTL can't pass the
    check with a public address and then connect to 127.0.0.1 (DNS
    rebinding). The gateway's dialer checks the address it dials the same way
    (internal/embed/netguard.go). CONDUIT_DEV=1 skips it.
    """
    parts = urllib.parse.urlsplit(url)
    host = parts.hostname or ""
    port = parts.port or (443 if parts.scheme == "https" else 80)
    try:
        infos = socket.getaddrinfo(host, port, type=socket.SOCK_STREAM)
    except OSError as exc:
        raise EmbedderUnavailable("provider host does not resolve") from exc
    addrs = [str(info[4][0]) for info in infos]
    if not addrs:
        raise EmbedderUnavailable("provider host does not resolve")
    for addr in addrs:
        if _internal(ipaddress.ip_address(addr.split("%", 1)[0])):
            raise EmbeddingRejected("provider address is on an internal network")
    return addrs[0]


def check_public_host(url: str) -> None:
    """Refuse a URL whose host resolves to an internal address (resolve_public_host)."""
    resolve_public_host(url)


class _PinnedHTTPConnection(http.client.HTTPConnection):
    """Connects to an address checked beforehand; Host stays the URL's name."""

    def __init__(self, host: str, *, pinned: str, **kw) -> None:  # noqa: ANN003
        super().__init__(host, **kw)
        self._pinned = pinned

    def connect(self) -> None:
        self.sock = socket.create_connection((self._pinned, self.port), self.timeout)


class _PinnedHTTPSConnection(http.client.HTTPSConnection):
    """As _PinnedHTTPConnection, with TLS verified for the URL's name (SNI too)."""

    def __init__(self, host: str, *, pinned: str, tls: ssl.SSLContext, **kw) -> None:  # noqa: ANN003
        super().__init__(host, context=tls, **kw)
        self._pinned = pinned
        self._tls = tls

    def connect(self) -> None:
        sock = socket.create_connection((self._pinned, self.port), self.timeout)
        self.sock = self._tls.wrap_socket(sock, server_hostname=self.host)


class _PinnedHTTPHandler(urllib.request.HTTPHandler):
    def __init__(self, pinned: str) -> None:
        super().__init__()
        self._pinned = pinned

    def http_open(self, req: urllib.request.Request) -> http.client.HTTPResponse:
        return self.do_open(functools.partial(_PinnedHTTPConnection, pinned=self._pinned), req)


class _PinnedHTTPSHandler(urllib.request.HTTPSHandler):
    def __init__(self, pinned: str) -> None:
        self._tls = ssl.create_default_context()
        super().__init__(context=self._tls)
        self._pinned = pinned

    def https_open(self, req: urllib.request.Request) -> http.client.HTTPResponse:
        conn = functools.partial(_PinnedHTTPSConnection, pinned=self._pinned, tls=self._tls)
        return self.do_open(conn, req)


def _pinned_opener(url: str) -> urllib.request.OpenerDirector:
    """An opener for a BYOK provider: the checked address, no redirects, and no
    proxy from the environment (a proxy would resolve the name itself)."""
    pinned = resolve_public_host(url)
    return urllib.request.build_opener(
        urllib.request.ProxyHandler({}),
        _NoRedirect,
        _PinnedHTTPHandler(pinned),
        _PinnedHTTPSHandler(pinned),
    )


def _post(
    url: str, body: dict, headers: dict[str, str], timeout: float, public_only: bool = False
) -> dict:
    data = json.dumps(body).encode()
    req = urllib.request.Request(
        url, data=data, headers={"Content-Type": "application/json", **headers}, method="POST"
    )
    # Resolved and checked for every request, so a provider's address can
    # change between batches, but each request connects where it was checked.
    opener = _pinned_opener(url) if public_only else _OPENER
    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = resp.read(64 << 20)
    except urllib.error.HTTPError as exc:
        if exc.code in (401, 403):
            raise EmbeddingRejected("embedding provider rejected the key") from None
        if exc.code == 429 or exc.code >= 500:
            raise EmbedderUnavailable(f"embedding provider returned {exc.code}") from None
        raise EmbeddingRejected(f"embedding provider returned {exc.code}") from None
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise EmbedderUnavailable("embedding provider unreachable") from exc
    try:
        out = json.loads(raw)
    except ValueError:
        raise EmbeddingRejected("embedding provider returned an invalid response") from None
    if not isinstance(out, dict):
        raise EmbeddingRejected("embedding provider returned an invalid response")
    return out


def _unit(v: list[float]) -> list[float]:
    n = math.sqrt(sum(x * x for x in v))
    return v if n == 0 else [x / n for x in v]


class OpenAICompatEmbedder:
    """POST {base}/v1/embeddings: the local sidecar, OpenAI, TEI, vLLM, Ollama.

    Prefixes are applied here from the space row (doc_prefix), never by the
    server, so one client works against all of them.
    """

    def __init__(
        self,
        base_url: str,
        model: str,
        api_key: str = "",
        dimensions: int | None = None,
        prefix: str = "",
        timeout: float = 60.0,
        max_batch: int = 256,
        public_only: bool = False,
    ) -> None:
        self.url = embeddings_url(base_url)
        self._model = model
        self.api_key = api_key
        self.dimensions = dimensions
        self.prefix = prefix
        self.timeout = timeout
        self.max_batch = max_batch
        self.public_only = public_only

    @property
    def model(self) -> str:
        return self._model

    @property
    def dim(self) -> int:
        return WIDTH

    def embed(self, texts: list[str]) -> list[list[float]]:
        out: list[list[float]] = []
        for start in range(0, len(texts), self.max_batch):
            batch = [self.prefix + t for t in texts[start : start + self.max_batch]]
            body: dict = {"model": self._model, "input": batch, "encoding_format": "float"}
            if self.dimensions:
                body["dimensions"] = self.dimensions
            headers = {"Authorization": f"Bearer {self.api_key}"} if self.api_key else {}
            resp = _post(self.url, body, headers, self.timeout, self.public_only)
            data = resp.get("data")
            if not isinstance(data, list) or len(data) != len(batch):
                raise EmbeddingRejected("embedding provider returned the wrong number of vectors")
            vecs: list[list[float] | None] = [None] * len(batch)
            for item in data:
                idx, emb = item.get("index"), item.get("embedding")
                if not isinstance(idx, int) or not 0 <= idx < len(batch) or vecs[idx] is not None:
                    raise EmbeddingRejected("embedding provider returned an invalid response")
                if not isinstance(emb, list) or len(emb) != WIDTH:
                    raise EmbeddingRejected(
                        f"embedding provider returned {len(emb) if isinstance(emb, list) else 0} "
                        f"dimensions, the space needs {WIDTH}"
                    )
                vecs[idx] = _unit([float(x) for x in emb])
            out.extend(v for v in vecs if v is not None)
        return out


GEMINI_BASE_URL = "https://generativelanguage.googleapis.com"
_GEMINI_MODEL = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")


class GeminiEmbedder:
    """models/{model}:batchEmbedContents, taskType RETRIEVAL_DOCUMENT, 768 dims.

    At most 100 texts per call; below 3072 dimensions Gemini's vectors are not
    unit length, so each is normalised.
    """

    def __init__(
        self,
        api_key: str,
        model: str = "gemini-embedding-001",
        base_url: str = GEMINI_BASE_URL,
        task_type: str = "RETRIEVAL_DOCUMENT",
        prefix: str = "",
        timeout: float = 60.0,
        public_only: bool = False,
    ) -> None:
        if not _GEMINI_MODEL.match(model):
            raise EmbeddingRejected("invalid gemini model name")
        self.api_key = api_key
        self._model = model
        self.url = f"{base_url.rstrip('/')}/v1beta/models/{model}:batchEmbedContents"
        self.task_type = task_type
        self.prefix = prefix
        self.timeout = timeout
        self.public_only = public_only

    @property
    def model(self) -> str:
        return self._model

    @property
    def dim(self) -> int:
        return WIDTH

    def embed(self, texts: list[str]) -> list[list[float]]:
        out: list[list[float]] = []
        for start in range(0, len(texts), 100):
            batch = texts[start : start + 100]
            body = {
                "requests": [
                    {
                        "model": f"models/{self._model}",
                        "content": {"parts": [{"text": self.prefix + t}]},
                        "taskType": self.task_type,
                        "outputDimensionality": WIDTH,
                    }
                    for t in batch
                ]
            }
            resp = _post(
                self.url, body, {"x-goog-api-key": self.api_key}, self.timeout, self.public_only
            )
            embs = resp.get("embeddings")
            if not isinstance(embs, list) or len(embs) != len(batch):
                raise EmbeddingRejected("embedding provider returned the wrong number of vectors")
            for e in embs:
                values = e.get("values") if isinstance(e, dict) else None
                if not isinstance(values, list) or len(values) != WIDTH:
                    raise EmbeddingRejected(
                        f"embedding provider returned the wrong width, the space needs {WIDTH}"
                    )
                out.append(_unit([float(x) for x in values]))
        return out


def env_timeout(name: str, default: float) -> float:
    raw = os.environ.get(name, "").strip()
    return float(raw) if raw else default


def to_pgvector(vector: list[float]) -> str:
    """pgvector's text input format. Avoids a driver extension for one column."""
    return "[" + ",".join(f"{v:.7g}" for v in vector) + "]"


def get_embedder(model: str, dim: int) -> Embedder:
    if model == HASHING_MODEL:
        return HashingEmbedder(dim)
    # No other embeddings model is built yet (ADR-007); failing loudly beats
    # silently embedding the corpus with the wrong model.
    raise ValueError(f"unsupported embedding model {model!r}")
