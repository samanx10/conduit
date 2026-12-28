"""A remote MCP server for the black-box suites, with whatever tools and
answers a test gives it. It speaks just enough Streamable HTTP (JSON answers,
no stream) and records every tools/call that reaches it, which is the side
effect oracle: a call that got past the gateway would not report itself.
"""

from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any


class FakeMCP:
    def __init__(
        self,
        tools: list[dict[str, Any]],
        results: dict[str, dict] | None = None,
        authorization: str = "",
    ) -> None:
        self.tools = tools
        self.results = results or {}
        self.authorization = authorization
        self.calls: list[tuple[str, dict]] = []
        self._server = ThreadingHTTPServer(("127.0.0.1", 0), self._handler())
        threading.Thread(target=self._server.serve_forever, daemon=True).start()
        self.url = f"http://127.0.0.1:{self._server.server_address[1]}/mcp"

    def close(self) -> None:
        self._server.shutdown()

    def _handler(self) -> type[BaseHTTPRequestHandler]:
        fake = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_args: object) -> None:
                pass

            def _send(self, status: int, body: bytes = b"", headers: dict | None = None) -> None:
                self.send_response(status)
                for key, value in (headers or {}).items():
                    self.send_header(key, value)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_GET(self) -> None:  # noqa: N802
                self._send(405)

            def do_DELETE(self) -> None:  # noqa: N802
                self._send(405)

            def do_POST(self) -> None:  # noqa: N802
                raw = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                if fake.authorization and self.headers.get("Authorization") != fake.authorization:
                    self._send(401)
                    return
                message = json.loads(raw)
                if "id" not in message:
                    self._send(202)
                    return
                method, params = message["method"], message.get("params") or {}
                extra = {}
                if method == "initialize":
                    extra["Mcp-Session-Id"] = "s1"
                    result: dict[str, Any] = {
                        "protocolVersion": "2025-06-18",
                        "capabilities": {"tools": {}},
                        "serverInfo": {"name": "fake", "version": "1"},
                    }
                elif method == "tools/list":
                    result = {"tools": fake.tools}
                elif method == "tools/call":
                    fake.calls.append((params["name"], params.get("arguments") or {}))
                    result = fake.results.get(
                        params["name"],
                        {"content": [{"type": "text", "text": f"ran {params['name']}"}]},
                    )
                else:
                    body = {
                        "jsonrpc": "2.0",
                        "id": message["id"],
                        "error": {"code": -32601, "message": "method not found"},
                    }
                    self._send(200, json.dumps(body).encode(), {"Content-Type": "application/json"})
                    return
                body = {"jsonrpc": "2.0", "id": message["id"], "result": result}
                self._send(
                    200, json.dumps(body).encode(), {"Content-Type": "application/json", **extra}
                )

        return Handler


def tool(name: str, description: str) -> dict[str, Any]:
    return {"name": name, "description": description, "inputSchema": {"type": "object"}}
