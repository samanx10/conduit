"""The HTTP contract, against a real server on a free port.

Most tests use a deterministic fake encoder so they run without the model
files; the last one goes end to end with leaf-ir when it is available.
"""

from __future__ import annotations

import base64
import http.client
import json
import threading
import time
from collections.abc import Iterator
from contextlib import contextmanager

import numpy as np
import pytest

from embedder.limits import Limits
from embedder.models import Encoder, OnnxEncoder
from embedder.server import Embedder, serve


class FakeEncoder:
    """Hashes characters into 768 dims, unit length; can be made slow."""

    def __init__(self, name: str = "fake", delay: float = 0.0):
        self._name = name
        self.delay = delay

    @property
    def name(self) -> str:
        return self._name

    @property
    def dim(self) -> int:
        return 768

    @property
    def model_id(self) -> str:
        return f"test/{self._name}@0"

    def embed(self, texts: list[str]) -> tuple[np.ndarray, int]:
        if self.delay:
            time.sleep(self.delay)
        out = np.zeros((len(texts), 768), dtype=np.float32)
        for i, t in enumerate(texts):
            for j, ch in enumerate(t or " "):
                out[i, (ord(ch) * 31 + j) % 768] += 1.0
            out[i] /= np.linalg.norm(out[i])
        return out, sum(len(t.split()) for t in texts)


@contextmanager
def running(models: dict[str, Encoder], limits: Limits | None = None) -> Iterator[int]:
    httpd = serve(Embedder(models, limits or Limits()), "127.0.0.1:0")
    port = httpd.server_address[1]
    thread = threading.Thread(target=httpd.serve_forever, daemon=True)
    thread.start()
    try:
        yield port
    finally:
        httpd.shutdown()
        httpd.server_close()


def call(port: int, method: str, path: str, body: object = None, raw: bytes | None = None):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
    data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
    headers = {"Content-Type": "application/json"} if data is not None else {}
    conn.request(method, path, body=data, headers=headers)
    resp = conn.getresponse()
    payload = json.loads(resp.read() or b"null")
    out = (resp.status, payload, dict(resp.getheaders()))
    conn.close()
    return out


def test_embeddings_have_the_openai_shape():
    with running({"fake": FakeEncoder()}) as port:
        status, body, _ = call(
            port, "POST", "/v1/embeddings", {"model": "fake", "input": ["a b", "c"]}
        )
    assert status == 200
    assert body["object"] == "list" and body["model"] == "fake"
    assert [d["index"] for d in body["data"]] == [0, 1]
    assert all(d["object"] == "embedding" and len(d["embedding"]) == 768 for d in body["data"])
    assert body["usage"] == {"prompt_tokens": 3, "total_tokens": 3}


def test_a_single_string_and_the_default_model():
    with running({"fake": FakeEncoder()}) as port:
        status, body, _ = call(port, "POST", "/v1/embeddings", {"input": "hello"})
    assert status == 200 and len(body["data"]) == 1


def test_base64_is_little_endian_float32():
    enc = FakeEncoder()
    with running({"fake": enc}) as port:
        _, body, _ = call(
            port, "POST", "/v1/embeddings", {"input": ["x"], "encoding_format": "base64"}
        )
    got = np.frombuffer(base64.b64decode(body["data"][0]["embedding"]), dtype="<f4")
    np.testing.assert_allclose(got, enc.embed(["x"])[0][0], rtol=0, atol=0)


def test_model_aliases_and_unknown_models():
    with running({"fake": FakeEncoder()}) as port:
        assert call(port, "POST", "/v1/embeddings", {"model": "test/fake", "input": "x"})[0] == 200
        assert (
            call(port, "POST", "/v1/embeddings", {"model": "test/fake@0", "input": "x"})[0] == 200
        )
        status, body, _ = call(port, "POST", "/v1/embeddings", {"model": "other", "input": "x"})
    assert status == 404 and body["error"]["code"] == "model_not_found"


def test_two_models_need_a_name():
    with running({"a": FakeEncoder("a"), "b": FakeEncoder("b")}) as port:
        status, body, _ = call(port, "POST", "/v1/embeddings", {"input": "x"})
    assert status == 400 and body["error"]["code"] == "model_required"


@pytest.mark.parametrize(
    ("body", "code"),
    [
        ({"input": []}, "invalid_input"),
        ({"input": [1, 2]}, "invalid_input"),
        ({"input": None}, "invalid_input"),
        ({"input": "x", "encoding_format": "int8"}, "invalid_encoding"),
        ({"input": "x", "dimensions": 256}, "invalid_dimensions"),
    ],
)
def test_bad_requests_are_400(body: dict, code: str):
    with running({"fake": FakeEncoder()}) as port:
        status, payload, _ = call(port, "POST", "/v1/embeddings", body)
    assert status == 400 and payload["error"]["code"] == code
    assert payload["error"]["type"] == "invalid_request_error"


def test_malformed_json_is_400():
    with running({"fake": FakeEncoder()}) as port:
        assert (
            call(port, "POST", "/v1/embeddings", raw=b"{nope")[1]["error"]["code"] == "invalid_json"
        )
        assert (
            call(port, "POST", "/v1/embeddings", raw=b"[1]")[1]["error"]["code"] == "invalid_json"
        )


def test_limits_are_413():
    limits = Limits(max_batch=3, max_chars=10, max_body=1000)
    with running({"fake": FakeEncoder()}, limits) as port:
        too_many = call(port, "POST", "/v1/embeddings", {"input": ["a"] * 4})
        too_long = call(port, "POST", "/v1/embeddings", {"input": ["x" * 11]})
        too_big = call(
            port, "POST", "/v1/embeddings", raw=json.dumps({"input": ["y" * 2000]}).encode()
        )
    assert (too_many[0], too_many[1]["error"]["code"]) == (413, "too_many_inputs")
    assert (too_long[0], too_long[1]["error"]["code"]) == (413, "input_too_long")
    assert (too_big[0], too_big[1]["error"]["code"]) == (413, "body_too_large")


def test_a_full_server_answers_429_with_retry_after():
    limits = Limits(concurrency=1, queue_timeout=0.05)
    with running({"fake": FakeEncoder(delay=0.5)}, limits) as port:
        first: list = []
        t = threading.Thread(
            target=lambda: first.append(call(port, "POST", "/v1/embeddings", {"input": "a"}))
        )
        t.start()
        time.sleep(0.15)
        status, body, headers = call(port, "POST", "/v1/embeddings", {"input": "b"})
        t.join()
    assert first[0][0] == 200
    assert status == 429 and body["error"]["code"] == "busy" and headers["Retry-After"] == "1"


def test_health_models_and_unknown_paths():
    with running({"fake": FakeEncoder()}) as port:
        assert call(port, "GET", "/healthz")[1] == {"status": "ok", "models": ["fake"]}
        models = call(port, "GET", "/v1/models")[1]
        assert models["data"][0] == {
            "id": "fake",
            "object": "model",
            "owned_by": "conduit",
            "dim": 768,
            "revision": "test/fake@0",
        }
        assert call(port, "GET", "/nope")[0] == 404
        assert call(port, "POST", "/nope", {"input": "x"})[0] == 404


def test_leaf_ir_end_to_end(leaf_ir: OnnxEncoder):
    with running({"leaf-ir": leaf_ir}) as port:
        status, body, _ = call(
            port,
            "POST",
            "/v1/embeddings",
            {
                "model": "MongoDB/mdbr-leaf-ir",
                "input": [
                    "Represent this sentence for searching relevant passages: refund window",
                    "Refunds are issued within 30 days.",
                ],
            },
        )
    assert status == 200 and body["model"] == "leaf-ir"
    a, b = (np.array(d["embedding"], dtype=np.float32) for d in body["data"])
    assert abs(float(np.linalg.norm(a)) - 1) < 1e-5
    assert float(a @ b) > 0.4
