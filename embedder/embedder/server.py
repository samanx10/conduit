"""Conduit's embeddings sidecar: an OpenAI-compatible HTTP API over local ONNX models.

    POST /v1/embeddings   {"model": "leaf-ir", "input": "text" | ["text", ...],
                           "encoding_format"?: "float" | "base64", "dimensions"?: 768}
                       -> {"object": "list", "data": [{"object": "embedding", "index": 0,
                           "embedding": [...]}], "model": "leaf-ir", "usage": {...}}
    GET  /v1/models       the loaded models, with their pinned revision and dimension
    GET  /healthz         200 once every model is loaded

The same request shape as OpenAI, TEI, vLLM and Ollama, so the gateway and the
worker use one client for this and for a workspace's own provider. Errors use
OpenAI's `{"error": {"message", "type", "code"}}` body. Request text is never
logged. Standard library HTTP: one small internal API does not need a framework,
and ONNX Runtime releases the GIL while it computes, so threads are enough.

    uv run python -m embedder.server      # EMBEDDER_ADDR (default 127.0.0.1:8090)
"""

from __future__ import annotations

import base64
import json
import logging
import os
import threading
import time
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import numpy as np

from embedder.fetch import DEFAULT_DIR
from embedder.limits import Limits
from embedder.manifest import load_manifest
from embedder.models import Encoder, load

log = logging.getLogger("embedder")


class ApiError(Exception):
    def __init__(
        self, status: HTTPStatus, message: str, code: str, kind: str = "invalid_request_error"
    ):
        super().__init__(message)
        self.status = status
        self.message = message
        self.code = code
        self.kind = kind


class Embedder:
    """The loaded models plus the limits; the HTTP layer only translates."""

    def __init__(self, models: dict[str, Encoder], limits: Limits):
        if not models:
            raise ValueError("no models loaded")
        self.models = models
        self.limits = limits
        self._slots = threading.BoundedSemaphore(limits.concurrency)
        # Accept the short name and the repo id ("MongoDB/mdbr-leaf-ir").
        self._aliases: dict[str, str] = {}
        for name, m in models.items():
            self._aliases[name] = name
            self._aliases[m.model_id] = name
            self._aliases[m.model_id.split("@", 1)[0]] = name

    def resolve(self, requested: object) -> Encoder:
        if requested is None or requested == "":
            if len(self.models) == 1:
                return next(iter(self.models.values()))
            raise ApiError(HTTPStatus.BAD_REQUEST, "model is required", "model_required")
        if not isinstance(requested, str) or requested not in self._aliases:
            raise ApiError(
                HTTPStatus.NOT_FOUND,
                f"model {requested!r} is not loaded (have: {', '.join(self.models)})",
                "model_not_found",
            )
        return self.models[self._aliases[requested]]

    def handle(self, body: dict) -> dict:
        model = self.resolve(body.get("model"))
        raw = body.get("input")
        texts = [raw] if isinstance(raw, str) else raw
        if not isinstance(texts, list) or not texts or not all(isinstance(t, str) for t in texts):
            raise ApiError(
                HTTPStatus.BAD_REQUEST,
                "input must be a string or a non-empty list of strings",
                "invalid_input",
            )
        if len(texts) > self.limits.max_batch:
            raise ApiError(
                HTTPStatus.REQUEST_ENTITY_TOO_LARGE,
                f"at most {self.limits.max_batch} inputs per request, got {len(texts)}",
                "too_many_inputs",
            )
        for i, t in enumerate(texts):
            if len(t) > self.limits.max_chars:
                raise ApiError(
                    HTTPStatus.REQUEST_ENTITY_TOO_LARGE,
                    f"input {i} has {len(t)} characters, the limit is {self.limits.max_chars}",
                    "input_too_long",
                )
        fmt = body.get("encoding_format") or "float"
        if fmt not in ("float", "base64"):
            raise ApiError(
                HTTPStatus.BAD_REQUEST,
                "encoding_format must be float or base64",
                "invalid_encoding",
            )
        dims = body.get("dimensions")
        if dims is not None and dims != model.dim:
            # Truncating (Matryoshka) would change the space the vectors live in;
            # the schema stores 768 only (ADR-009).
            raise ApiError(
                HTTPStatus.BAD_REQUEST,
                f"{model.name} returns {model.dim} dimensions only",
                "invalid_dimensions",
            )

        if not self._slots.acquire(timeout=self.limits.queue_timeout):
            raise ApiError(
                HTTPStatus.TOO_MANY_REQUESTS, "embedder busy, retry", "busy", "rate_limit_error"
            )
        try:
            vectors, tokens = model.embed(texts)
        finally:
            self._slots.release()

        data = []
        for i, v in enumerate(vectors):
            if fmt == "base64":
                emb: object = base64.b64encode(np.asarray(v, dtype="<f4").tobytes()).decode()
            else:
                emb = [float(x) for x in v]
            data.append({"object": "embedding", "index": i, "embedding": emb})
        return {
            "object": "list",
            "data": data,
            "model": model.name,
            "usage": {"prompt_tokens": tokens, "total_tokens": tokens},
        }

    def model_list(self) -> dict:
        return {
            "object": "list",
            "data": [
                {
                    "id": m.name,
                    "object": "model",
                    "owned_by": "conduit",
                    "dim": m.dim,
                    "revision": m.model_id,
                }
                for m in self.models.values()
            ],
        }


def make_handler(app: Embedder) -> type[BaseHTTPRequestHandler]:
    class Handler(BaseHTTPRequestHandler):
        server_version = "conduit-embedder"
        sys_version = ""
        protocol_version = "HTTP/1.1"

        def _send(self, status: int, payload: dict, extra: dict[str, str] | None = None) -> None:
            body = json.dumps(payload, separators=(",", ":")).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            for k, v in (extra or {}).items():
                self.send_header(k, v)
            self.end_headers()
            self.wfile.write(body)

        def _error(self, err: ApiError) -> None:
            extra = {"Retry-After": "1"} if err.status == HTTPStatus.TOO_MANY_REQUESTS else None
            self._send(
                err.status,
                {"error": {"message": err.message, "type": err.kind, "code": err.code}},
                extra,
            )

        def do_GET(self) -> None:  # noqa: N802 - BaseHTTPRequestHandler's API
            if self.path == "/healthz":
                self._send(200, {"status": "ok", "models": list(app.models)})
            elif self.path == "/v1/models":
                self._send(200, app.model_list())
            else:
                self._error(ApiError(HTTPStatus.NOT_FOUND, "not found", "not_found"))

        def do_POST(self) -> None:  # noqa: N802
            start = time.perf_counter()
            if self.path not in ("/v1/embeddings", "/embeddings"):
                self._drain()
                self._error(ApiError(HTTPStatus.NOT_FOUND, "not found", "not_found"))
                return
            try:
                length = int(self.headers.get("Content-Length") or "-1")
            except ValueError:
                length = -1
            if length < 0:
                self.close_connection = True
                self._error(
                    ApiError(
                        HTTPStatus.LENGTH_REQUIRED, "Content-Length is required", "length_required"
                    )
                )
                return
            if length > app.limits.max_body:
                # Don't read it; drop the connection after answering.
                self.close_connection = True
                self._error(
                    ApiError(
                        HTTPStatus.REQUEST_ENTITY_TOO_LARGE,
                        f"body over {app.limits.max_body} bytes",
                        "body_too_large",
                    )
                )
                return
            try:
                body = json.loads(self.rfile.read(length) or b"null")
                if not isinstance(body, dict):
                    raise ApiError(
                        HTTPStatus.BAD_REQUEST, "body must be a JSON object", "invalid_json"
                    )
                result = app.handle(body)
            except ApiError as err:
                self._error(err)
                return
            except (json.JSONDecodeError, UnicodeDecodeError):
                self._error(ApiError(HTTPStatus.BAD_REQUEST, "body must be JSON", "invalid_json"))
                return
            except Exception:  # noqa: BLE001 - one bad request must not kill the server
                log.exception("embed failed")
                self._error(
                    ApiError(
                        HTTPStatus.INTERNAL_SERVER_ERROR,
                        "embedding failed",
                        "internal",
                        "server_error",
                    )
                )
                return
            self._send(200, result)
            log.info(
                "embed model=%s inputs=%d tokens=%d ms=%.1f",
                result["model"],
                len(result["data"]),
                result["usage"]["total_tokens"],
                (time.perf_counter() - start) * 1000,
            )

        def _drain(self) -> None:
            try:
                length = int(self.headers.get("Content-Length") or "0")
            except ValueError:
                length = 0
            if 0 < length <= app.limits.max_body:
                self.rfile.read(length)
            elif length:
                self.close_connection = True

        def log_message(self, format: str, *args: object) -> None:  # noqa: A002
            pass  # one structured line per embed instead (no request text)

    return Handler


def load_from_env() -> Embedder:
    manifest = load_manifest()
    names = [
        n.strip() for n in os.environ.get("EMBEDDER_MODELS", "leaf-ir").split(",") if n.strip()
    ]
    root = Path(os.environ.get("EMBEDDER_MODEL_DIR", str(DEFAULT_DIR)))
    threads = int(os.environ["EMBEDDER_THREADS"]) if os.environ.get("EMBEDDER_THREADS") else None
    check = os.environ.get("EMBEDDER_VERIFY", "1") != "0"
    models: dict[str, Encoder] = {}
    for name in names:
        if name not in manifest:
            raise SystemExit(
                f"EMBEDDER_MODELS: unknown model {name!r} (models.json has {', '.join(manifest)})"
            )
        spec = manifest[name]
        t0 = time.perf_counter()
        models[name] = load(spec, root / name, threads=threads, check=check)
        log.info("loaded %s (%s) in %.2fs", name, spec.id, time.perf_counter() - t0)
    return Embedder(models, Limits.from_env())


def serve(app: Embedder, addr: str) -> ThreadingHTTPServer:
    host, _, port = addr.rpartition(":")
    httpd = ThreadingHTTPServer((host or "0.0.0.0", int(port)), make_handler(app))
    httpd.daemon_threads = True
    return httpd


def main() -> None:
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(name)s %(message)s")
    app = load_from_env()
    addr = os.environ.get("EMBEDDER_ADDR", "127.0.0.1:8090")
    httpd = serve(app, addr)
    log.info("listening on %s, models=%s limits=%s", addr, ",".join(app.models), app.limits)
    try:
        httpd.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        httpd.server_close()


if __name__ == "__main__":
    main()
