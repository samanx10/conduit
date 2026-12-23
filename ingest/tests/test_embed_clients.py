"""The HTTP embedders against a local fake: request shape, normalisation, errors.

No network and no key (assumption A15). Which failures retry and which fail
the document is what keeps an outage from failing a backlog, so it is pinned.
"""

from __future__ import annotations

import base64
import json
import math
from pathlib import Path

import pytest

from ingest.embed import (
    EmbedderUnavailable,
    EmbeddingRejected,
    GeminiEmbedder,
    OpenAICompatEmbedder,
    check_public_host,
    embeddings_url,
)
from ingest.storage import StorageUnavailable
from ingest.vectors import CANARY, open_sealed
from tests.fake_embedder import fake_vector, serve


def norm(v: list[float]) -> float:
    return math.sqrt(sum(x * x for x in v))


def test_embeddings_url_matches_the_gateways_rule():
    assert embeddings_url("http://embedder:8090") == "http://embedder:8090/v1/embeddings"
    assert embeddings_url("http://embedder:8090/") == "http://embedder:8090/v1/embeddings"
    assert embeddings_url("https://api.openai.com/v1") == "https://api.openai.com/v1/embeddings"


def test_openai_compat_request_prefix_batches_and_units():
    with serve() as fake:
        fake.scale = 3.0
        e = OpenAICompatEmbedder(
            fake.url + "/v1", "text-embedding-3-small", api_key="sk-test", dimensions=768,
            prefix="passage: ", max_batch=2,
        )
        vecs = e.embed(["refund policy", "vpn reset", "laptop"])
    assert len(vecs) == 3 and all(abs(norm(v) - 1) < 1e-9 for v in vecs)
    assert vecs[0] == pytest.approx(fake_vector("passage: refund policy"))
    assert [r["input"] for r in fake.requests] == [
        ["passage: refund policy", "passage: vpn reset"],
        ["passage: laptop"],
    ]
    assert fake.requests[0]["dimensions"] == 768
    assert fake.requests[0]["model"] == "text-embedding-3-small"
    assert fake.headers[0]["authorization"] == "Bearer sk-test"


def test_the_sidecar_gets_no_key_and_no_dimensions():
    with serve() as fake:
        OpenAICompatEmbedder(fake.url, "leaf-ir").embed(["x"])
    assert "dimensions" not in fake.requests[0]
    assert "authorization" not in fake.headers[0]


@pytest.mark.parametrize(
    ("status", "kind"),
    [
        (401, EmbeddingRejected),
        (403, EmbeddingRejected),
        (400, EmbeddingRejected),
        (429, EmbedderUnavailable),
        (503, EmbedderUnavailable),
    ],
)
def test_errors_split_into_retry_and_fail(status: int, kind: type[Exception]):
    with serve() as fake:
        fake.status = status
        with pytest.raises(kind) as exc:
            OpenAICompatEmbedder(fake.url, "m", api_key="sk-secret").embed(["document text"])
    assert "secret" not in str(exc.value) and "document" not in str(exc.value)


def test_unavailable_takes_the_storage_backoff_path():
    # worker.run_once requeues StorageUnavailable without using up an attempt.
    assert issubclass(EmbedderUnavailable, StorageUnavailable)
    with pytest.raises(EmbedderUnavailable):
        OpenAICompatEmbedder("http://127.0.0.1:9", "m", timeout=1).embed(["x"])


def test_wrong_width_is_rejected(monkeypatch: pytest.MonkeyPatch):
    # A provider that ignored `dimensions` and answered in its native width.
    import ingest.embed as mod

    reply = {"data": [{"index": 0, "embedding": [1.0, 0.0]}]}
    monkeypatch.setattr(mod, "_post", lambda *a, **k: reply)
    with pytest.raises(EmbeddingRejected, match="768"):
        OpenAICompatEmbedder("http://unused", "m").embed(["x"])


def test_gemini_request_task_type_and_normalisation():
    with serve() as fake:
        fake.scale = 0.2
        g = GeminiEmbedder("AIza-test", base_url=fake.url, prefix="")
        vecs = g.embed(["t"] * 150)
    assert len(vecs) == 150 and abs(norm(vecs[0]) - 1) < 1e-9
    assert len(fake.requests) == 2
    first = fake.requests[0]["requests"][0]
    assert first["taskType"] == "RETRIEVAL_DOCUMENT" and first["outputDimensionality"] == 768
    assert first["model"] == "models/gemini-embedding-001"
    assert fake.headers[0]["x-goog-api-key"] == "AIza-test"
    with pytest.raises(EmbeddingRejected):
        GeminiEmbedder("k", model="../etc")


def test_byok_hosts_on_internal_networks_are_refused():
    with pytest.raises(EmbeddingRejected, match="internal network"):
        check_public_host("http://127.0.0.1:8090/v1/embeddings")
    with pytest.raises(EmbeddingRejected, match="internal network"):
        check_public_host("http://10.1.2.3/v1/embeddings")
    with serve() as fake, pytest.raises(EmbeddingRejected):
        OpenAICompatEmbedder(fake.url, "m", api_key="k", public_only=True).embed(["x"])


def test_byok_connects_to_the_address_it_checked(monkeypatch: pytest.MonkeyPatch):
    """DNS rebinding: the name answers a public address to the check and
    127.0.0.1 to any later lookup. The request must go to the checked address
    (with the URL's name as Host), never look the name up again, and ignore
    proxies from the environment."""
    import socket as real_socket

    import ingest.embed as mod

    lookups: list[str] = []
    dialled: list[tuple[str, int]] = []
    real_getaddrinfo = real_socket.getaddrinfo
    real_connect = real_socket.create_connection

    def getaddrinfo(host, port, *args, **kwargs):  # noqa: ANN001, ANN002, ANN003
        if host != "provider.example":
            return real_getaddrinfo(host, port, *args, **kwargs)
        lookups.append(host)
        addr = "8.8.8.8" if len(lookups) == 1 else "127.0.0.1"
        return [(real_socket.AF_INET, real_socket.SOCK_STREAM, 6, "", (addr, port))]

    with serve() as fake:
        fake_port = int(fake.url.rsplit(":", 1)[1])

        def create_connection(address, *args, **kwargs):  # noqa: ANN001, ANN002, ANN003
            dialled.append(address)
            # Stand in for the public provider: the checked address reaches the fake.
            if address[0] == "8.8.8.8":
                return real_connect(("127.0.0.1", fake_port), *args, **kwargs)
            return real_connect(address, *args, **kwargs)

        monkeypatch.setattr(mod.socket, "getaddrinfo", getaddrinfo)
        monkeypatch.setattr(mod.socket, "create_connection", create_connection)
        monkeypatch.setenv("HTTP_PROXY", "http://127.0.0.1:9")
        monkeypatch.setenv("http_proxy", "http://127.0.0.1:9")
        e = OpenAICompatEmbedder(
            f"http://provider.example:{fake_port}/v1", "m", api_key="k", public_only=True
        )
        vecs = e.embed(["x"])
    assert len(vecs) == 1
    assert lookups == ["provider.example"], "the name was looked up again after the check"
    assert dialled == [("8.8.8.8", fake_port)]
    assert fake.headers[0]["host"] == f"provider.example:{fake_port}"


def test_ipv4_mapped_internal_addresses_are_refused(monkeypatch: pytest.MonkeyPatch):
    import socket as real_socket

    import ingest.embed as mod

    def getaddrinfo(host, port, *args, **kwargs):  # noqa: ANN001, ANN002, ANN003
        mapped = ("::ffff:169.254.169.254", port, 0, 0)
        return [(real_socket.AF_INET6, real_socket.SOCK_STREAM, 6, "", mapped)]

    monkeypatch.setattr(mod.socket, "getaddrinfo", getaddrinfo)
    with pytest.raises(EmbeddingRejected, match="internal network"):
        check_public_host("https://metadata.example/v1/embeddings")


def test_keys_sealed_by_the_gateway_open_here():
    # gateway/internal/secrets.Box.Seal("sk-test-12345678", aad "embedding:acme")
    # under a key of 32 bytes of 7: written by the Go code, so this is the
    # cross-language contract for BYOK keys.
    sealed = base64.b64decode("Lctxl1yUnv6OG1oVH9HWXjhpTLZLrzCt12cEkfqXy/QXbovTRCiYIk694ZY=")
    key = bytes([7]) * 32
    assert open_sealed(sealed, b"embedding:acme", key) == "sk-test-12345678"
    with pytest.raises(EmbeddingRejected):
        open_sealed(sealed, b"acme", key)  # an answer key's binding: must not open
    with pytest.raises(EmbeddingRejected):
        open_sealed(sealed, b"embedding:globex", key)


def test_the_canary_is_the_contracts():
    contract = Path(__file__).resolve().parents[2] / "contracts" / "embedding-leaf-ir.json"
    assert json.loads(contract.read_text(encoding="utf-8"))["canary"] == CANARY
