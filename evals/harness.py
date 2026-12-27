"""Run the real gateway and talk to it over HTTP.

The suites in this directory are black-box on purpose: they score the service an
agent actually calls, not a function imported from it. That means they need a
human token, and minting one normally involves the web app.

Instead the harness plays the part of the web app: it generates an Ed25519 key,
serves a JWKS on localhost, starts the gateway pointed at it, and signs its own
tokens. The gateway's verification path is exercised exactly as in production
(fetch JWKS, check alg, issuer, audience, expiry), with no Next.js process and
no browser. The isolation and injection suites reuse this to speak as different
tenants.

The gateway connects as its runtime login (conduit_gateway_login, migration
00100), never as the owner of the tables, so every suite also proves those
grants are enough for everything an agent or the admin UI does. DATABASE_URL
stays the owner: the suites use it to set up fixtures and to read the audit log.
"""

from __future__ import annotations

import json
import os
import socket
import subprocess
import tempfile
import threading
import time
import uuid
from contextlib import closing
from dataclasses import dataclass, field
from functools import cache
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.parse import quote, urlsplit, urlunsplit

import httpx
import jwt
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from jwt.algorithms import OKPAlgorithm

REPO_ROOT = Path(__file__).resolve().parent.parent
GATEWAY_DIR = REPO_ROOT / "gateway"
AUDIENCE = "conduit-api"
DEFAULT_DATABASE_URL = "postgres://conduit:conduit@127.0.0.1:15433/conduit"
DEFAULT_REDIS_URL = "redis://127.0.0.1:16379/0"
GATEWAY_LOGIN = "conduit_gateway_login"
# The same development password docker-compose.yml uses; GATEWAY_DB_PASSWORD overrides it.
DEV_GATEWAY_PASSWORD = "conduit-gateway-dev"
KEY_ID = "eval-harness"


def free_port() -> int:
    with closing(socket.socket()) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class _JWKSHandler(BaseHTTPRequestHandler):
    jwks: bytes = b"{}"

    def do_GET(self) -> None:  # noqa: N802 - BaseHTTPRequestHandler's API
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(self.jwks)))
        self.end_headers()
        self.wfile.write(self.jwks)

    def log_message(self, *_args: object) -> None:
        pass  # Keep the eval output readable.


@dataclass
class Gateway:
    """A running gateway process plus the key its tokens are signed with."""

    base_url: str
    issuer: str
    _key: Ed25519PrivateKey
    _process: subprocess.Popen
    _jwks_server: HTTPServer
    _clients: list[httpx.Client] = field(default_factory=list)

    def token(
        self,
        *,
        tenant: str | None,
        sub: str = "user_eval",
        role: str = "admin",
        groups: list[str] | None = None,
    ) -> str:
        now = int(time.time())
        claims: dict[str, object] = {
            "sub": sub,
            "iss": self.issuer,
            "aud": AUDIENCE,
            "iat": now,
            "exp": now + 900,
            "role": role,
            "tenant": tenant,
        }
        if groups is not None:
            # ACL groups inside the tenant; the gateway's ACL filter reads them.
            claims["groups"] = groups
        return jwt.encode(claims, self._key, algorithm="EdDSA", headers={"kid": KEY_ID})

    def client(
        self, *, tenant: str | None, role: str = "admin", groups: list[str] | None = None
    ) -> httpx.Client:
        token = self.token(tenant=tenant, role=role, groups=groups)
        client = httpx.Client(
            base_url=self.base_url,
            headers={"Authorization": f"Bearer {token}"},
            timeout=10.0,
        )
        self._clients.append(client)
        return client

    def close(self) -> None:
        for client in self._clients:
            client.close()
        self._process.terminate()
        try:
            self._process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            self._process.kill()
        self._jwks_server.shutdown()

    def __enter__(self) -> Gateway:
        return self

    def __exit__(self, *_exc: object) -> None:
        self.close()


def build_gateway() -> Path:
    """Compile the gateway once and return the binary.

    Not `go run`: it starts the compiler as the parent and the gateway as a
    child, so terminating it leaves the server holding the port.
    """
    binary = Path(tempfile.gettempdir()) / "conduit-gateway-eval"
    subprocess.run(
        ["go", "build", "-o", str(binary), "./cmd/gateway"],
        cwd=GATEWAY_DIR,
        check=True,
    )
    return binary


@cache
def gateway_database_url(owner_url: str) -> str:
    """The gateway's runtime login on the database owner_url points at.

    GATEWAY_DATABASE_URL wins when set. Otherwise the login is created (or its
    password reset) by the migrate binary's `logins` command, connected as the
    owner, exactly as compose and a deployment make it.
    """
    if explicit := os.environ.get("GATEWAY_DATABASE_URL"):
        return explicit
    password = os.environ.get("GATEWAY_DB_PASSWORD", DEV_GATEWAY_PASSWORD)
    binary = Path(tempfile.gettempdir()) / "conduit-migrate-eval"
    subprocess.run(["go", "build", "-o", str(binary), "./cmd/migrate"], cwd=GATEWAY_DIR, check=True)
    # Only the gateway's login: the other *_DB_PASSWORD variables are not ours to apply.
    env = {
        k: v for k, v in os.environ.items() if k not in ("INGEST_DB_PASSWORD", "WEB_DB_PASSWORD")
    }
    env |= {"MIGRATE_DATABASE_URL": owner_url, "GATEWAY_DB_PASSWORD": password}
    subprocess.run([str(binary), "logins"], cwd=GATEWAY_DIR, env=env, check=True)

    parts = urlsplit(owner_url)
    host = parts.hostname or "127.0.0.1"
    if ":" in host:
        host = f"[{host}]"
    netloc = f"{GATEWAY_LOGIN}:{quote(password, safe='')}@{host}"
    if parts.port:
        netloc += f":{parts.port}"
    return urlunsplit(parts._replace(netloc=netloc))


def agent_signing_key() -> str:
    """A fresh base64 Ed25519 seed for the gateway's agent tokens (machine auth)."""
    import base64

    from cryptography.hazmat.primitives import serialization

    seed = Ed25519PrivateKey.generate().private_bytes(
        serialization.Encoding.Raw, serialization.PrivateFormat.Raw, serialization.NoEncryption()
    )
    return base64.b64encode(seed).decode()


def start_gateway(
    database_url: str | None = None, extra_env: dict[str, str] | None = None
) -> Gateway:
    key = Ed25519PrivateKey.generate()
    jwk = json.loads(OKPAlgorithm.to_jwk(key.public_key()))
    jwk.update({"kid": KEY_ID, "alg": "EdDSA", "use": "sig"})
    # One handler class per gateway: a shared class attribute let each new
    # gateway replace the key that earlier gateways (still running) served.
    handler = type("_JWKS", (_JWKSHandler,), {"jwks": json.dumps({"keys": [jwk]}).encode()})

    jwks_port = free_port()
    jwks_server = HTTPServer(("127.0.0.1", jwks_port), handler)
    threading.Thread(target=jwks_server.serve_forever, daemon=True).start()
    issuer = f"http://127.0.0.1:{jwks_port}"

    gateway_port = free_port()
    env = os.environ | {
        "ADDR": f"127.0.0.1:{gateway_port}",
        "AUTH_JWKS_URL": f"{issuer}/jwks",
        "AUTH_ISSUER": issuer,
        "AUTH_AUDIENCE": AUDIENCE,
    }
    owner_url = database_url or os.environ.get("DATABASE_URL", DEFAULT_DATABASE_URL)
    env["DATABASE_URL"] = gateway_database_url(owner_url)
    # Machine auth (/oauth/token, /mcp) needs a signing key; give every run its own.
    env.setdefault("CONDUIT_AGENT_SIGNING_KEY", agent_signing_key())
    # The suites mint hundreds of agent tokens from one address; the per-IP
    # token limit (10/min in production) is tested in the gateway's own tests.
    env.setdefault("OAUTH_RATE_PER_MINUTE", "100000")
    env.setdefault("OAUTH_RATE_BURST", "100000")
    # The same for the per-agent limit over every tool (AGENT_RATE_*, 300 a minute
    # in production): suites that need it set it, like test_governance.
    env.setdefault("AGENT_RATE_PER_MINUTE", "100000")
    env.setdefault("AGENT_RATE_BURST", "100000")
    # Without CONDUIT_DEV=1 the gateway wants REDIS_URL set explicitly (it
    # refuses to fall back to a laptop default); the suites use the dev Redis.
    env.setdefault("REDIS_URL", DEFAULT_REDIS_URL)
    # Failed token requests per IP (OAUTH_IP_RATE_*, 300 a minute in production)
    # and active agents per workspace (TENANT_MAX_AGENTS, 100): the suites
    # create agents in acme on every run, and probe bad secrets on purpose.
    env.setdefault("OAUTH_IP_RATE_PER_MINUTE", "100000")
    env.setdefault("OAUTH_IP_RATE_BURST", "100000")
    env.setdefault("TENANT_MAX_AGENTS", "0")
    # Connect snippets and discovery documents name this gateway.
    env.setdefault("GATEWAY_PUBLIC_URL", f"http://127.0.0.1:{gateway_port}")
    env |= extra_env or {}

    process = subprocess.Popen(
        [str(build_gateway())],
        cwd=GATEWAY_DIR,
        env=env,
        stdout=subprocess.DEVNULL,
        stderr=None,
    )

    base_url = f"http://127.0.0.1:{gateway_port}"
    _wait_until_healthy(base_url, process)
    return Gateway(
        base_url=base_url, issuer=issuer, _key=key, _process=process, _jwks_server=jwks_server
    )


def _wait_until_healthy(base_url: str, process: subprocess.Popen, timeout: float = 30.0) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if process.poll() is not None:
            raise RuntimeError(f"gateway exited with code {process.returncode}")
        try:
            # Ready, and the JWKS served above loaded: the gateway starts
            # without the web app's keys and loads them in the background, so
            # a 200 alone could still answer a suite's first human request 503.
            resp = httpx.get(f"{base_url}/healthz", timeout=2.0)
            if resp.status_code == 200 and resp.json()["checks"].get("signing_keys") == "ok":
                return
        except (httpx.HTTPError, ValueError, KeyError):
            pass
        time.sleep(0.3)
    process.kill()
    raise TimeoutError(f"gateway did not become healthy within {timeout:.0f}s")


def unique_tenant(prefix: str = "eval") -> str:
    return f"{prefix}_{uuid.uuid4().hex[:8]}"
