"""A local stand-in for the embedder sidecar and for BYOK providers.

Speaks OpenAI's /v1/embeddings and Gemini's :batchEmbedContents with
deterministic vectors (a hash of each word into 768 slots), so tests can tell
which text a vector came from and nothing touches the network.
"""

from __future__ import annotations

import hashlib
import json
import math
import threading
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

WIDTH = 768


def fake_vector(text: str, salt: str = "") -> list[float]:
    v = [0.0] * WIDTH
    for word in (text or " ").lower().split():
        h = int.from_bytes(hashlib.sha256((salt + word).encode()).digest()[:4], "big")
        v[h % WIDTH] += 1.0
    n = math.sqrt(sum(x * x for x in v)) or 1.0
    return [x / n for x in v]


@dataclass
class Fake:
    url: str
    requests: list[dict] = field(default_factory=list)
    headers: list[dict] = field(default_factory=list)  # names lowercased
    # Set to answer every request with this status instead.
    status: int = 200
    # Salt changes the "model": same text, different vectors.
    salt: str = ""
    # Not unit length on purpose, like Gemini below 3072 dimensions.
    scale: float = 1.0
    # Called with each request body before it is answered (tests that act
    # while the worker is waiting on the embedder).
    on_request: Callable[[dict], None] | None = None


@contextmanager
def serve() -> Iterator[Fake]:
    fake = Fake(url="")

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self) -> None:  # noqa: N802
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            fake.requests.append(body)
            fake.headers.append({k.lower(): v for k, v in self.headers.items()})
            if fake.on_request is not None:
                fake.on_request(body)
            if fake.status != 200:
                self.send_response(fake.status)
                self.send_header("Content-Length", "2")
                self.end_headers()
                self.wfile.write(b"{}")
                return
            def vec(text: str) -> list[float]:
                return [x * fake.scale for x in fake_vector(text, fake.salt)]

            if self.path.endswith(":batchEmbedContents"):
                texts = [r["content"]["parts"][0]["text"] for r in body["requests"]]
                out: dict = {"embeddings": [{"values": vec(t)} for t in texts]}
            else:
                texts = body["input"] if isinstance(body["input"], list) else [body["input"]]
                out = {"data": [{"index": i, "embedding": vec(t)} for i, t in enumerate(texts)]}
            raw = json.dumps(out).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def log_message(self, format: str, *args: object) -> None:  # noqa: A002
            pass

    httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    fake.url = f"http://127.0.0.1:{httpd.server_address[1]}"
    t = threading.Thread(target=httpd.serve_forever, daemon=True)
    t.start()
    try:
        yield fake
    finally:
        httpd.shutdown()
        httpd.server_close()
