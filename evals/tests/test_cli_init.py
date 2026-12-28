"""`conduit init` and `conduit mcp` from outside the process (Phase 11, C3).

A developer's client configs in a throwaway HOME, the real CLI, the real
gateway and a fake MCP server. The sign-in is approved over the API, as the web
page does it. The browser opener is replaced on PATH, so nothing opens.
"""

from __future__ import annotations

import base64
import json
import os
import re
import secrets
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import anyio
import pytest
from mcp import Client, StdioServerParameters
from mcp.client.stdio import stdio_client

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from fake_mcp import FakeMCP, tool  # noqa: E402
from harness import GATEWAY_DIR, start_gateway, unique_tenant  # noqa: E402

KEY = "upstream-s3cret"


@pytest.fixture(scope="module")
def gateway():
    env = {
        "UPSTREAM_ALLOW_PRIVATE_CIDRS": "127.0.0.0/8",
        "CONDUIT_SECRETS_KEY": base64.b64encode(secrets.token_bytes(32)).decode(),
    }
    with start_gateway(extra_env=env) as gw:
        yield gw


@pytest.fixture(scope="module")
def cli() -> Path:
    binary = Path(tempfile.gettempdir()) / "conduit-cli-eval"
    subprocess.run(["go", "build", "-o", str(binary), "./cmd/conduit"], cwd=GATEWAY_DIR, check=True)
    return binary


@pytest.fixture
def server():
    read = tool("read", "Reads a note.") | {"annotations": {"readOnlyHint": True}}
    fake = FakeMCP([read, tool("send", "Sends a note.")], authorization=f"Bearer {KEY}")
    yield fake
    fake.close()


class Machine:
    """A developer's home directory with two clients pointing at one server."""

    def __init__(self, root: Path, cli: Path, gateway, tenant: str, url: str) -> None:
        self.home, self.cli, self.gateway, self.tenant = root / "home", cli, gateway, tenant
        self.project = root / "project"
        self.project.mkdir()
        bin_dir = root / "bin"
        bin_dir.mkdir()
        for name in ("open", "xdg-open"):
            (bin_dir / name).write_text("#!/bin/sh\nexit 0\n")
            (bin_dir / name).chmod(0o755)
        self.env = {
            "HOME": str(self.home),
            "PWD": str(self.project),
            "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
            "NO_COLOR": "1",
            "UPSTREAM_TOKEN": KEY,
        }
        self.claude = self.home / ".claude.json"
        self.cursor = self.home / ".cursor" / "mcp.json"
        self.cursor.parent.mkdir(parents=True)
        self.claude.write_text(
            json.dumps(
                {
                    "theme": "dark",
                    "mcpServers": {
                        "notes": {
                            "type": "http",
                            "url": url,
                            "headers": {"Authorization": "Bearer ${UPSTREAM_TOKEN}"},
                        },
                        "pg": {"command": "postgres-mcp", "extra": True},
                    },
                },
                indent=2,
            )
        )
        self.cursor.write_text(
            json.dumps(
                {
                    "mcpServers": {
                        "notes": {
                            "url": url,
                            "headers": {"Authorization": "Bearer ${env:UPSTREAM_TOKEN}"},
                        }
                    }
                }
            )
        )

    def run(self, *args: str) -> subprocess.CompletedProcess:
        return subprocess.run(
            [str(self.cli), *args],
            cwd=self.project,
            env=self.env,
            capture_output=True,
            text=True,
            timeout=90,
        )

    def init(self, *args: str) -> str:
        """Run init, approve its sign-in as a person would, return everything it said."""
        with tempfile.TemporaryFile("w+") as out:
            process = subprocess.Popen(
                [str(self.cli), "init", "--url", self.gateway.base_url, "--yes", *args],
                cwd=self.project,
                env=self.env,
                stdin=subprocess.DEVNULL,
                stdout=out,
                stderr=subprocess.STDOUT,
            )
            try:
                code = None
                deadline = time.time() + 30
                while code is None and time.time() < deadline and process.poll() is None:
                    time.sleep(0.2)
                    out.seek(0)
                    code = re.search(r"code there is (\S{4}-\S{4})", out.read())
                if code:
                    person = self.gateway.client(tenant=self.tenant)
                    approved = person.post(f"/v1/cli/logins/{code[1]}/approve")
                    assert approved.status_code == 204, approved.text
                process.wait(timeout=60)
            finally:
                process.kill()
            out.seek(0)
            said = out.read()
        assert process.returncode == 0, said
        assert KEY not in said
        return said


def through_bridge(machine: Machine, person) -> tuple[str, str]:
    """Call both tools the way a client does; a person approves the held one."""

    async def run() -> tuple[str, str]:
        params = StdioServerParameters(
            command=str(machine.cli), args=["mcp", "--wait", "30s"], env=machine.env
        )
        async with Client(stdio_client(params), cache=None, mode="legacy") as client:
            read = await client.call_tool("notes__read", {})
            sent: list = []

            async def send() -> None:
                sent.append(await client.call_tool("notes__send", {}))

            async def approve() -> None:
                with anyio.fail_after(20):
                    while True:
                        held = await anyio.to_thread.run_sync(
                            lambda: person.get("/v1/approvals", params={"status": "pending"}).json()
                        )
                        if held["approvals"]:
                            break
                        await anyio.sleep(0.3)
                call_id = held["approvals"][0]["call_id"]
                done = await anyio.to_thread.run_sync(
                    lambda: person.post(f"/v1/approvals/{call_id}/approve", json={})
                )
                assert done.status_code == 200, done.text

            async with anyio.create_task_group() as tasks:
                tasks.start_soon(send)
                tasks.start_soon(approve)
            assert not read.is_error and not sent[0].is_error, (read, sent[0])
            return read.content[0].text, sent[0].content[0].text

    return anyio.run(run)


def test_init_moves_a_setup_behind_the_gateway(gateway, cli, server, tmp_path):
    tenant = unique_tenant("cli")
    machine = Machine(tmp_path, cli, gateway, tenant, server.url)
    person = gateway.client(tenant=tenant)
    before = (machine.claude.read_bytes(), machine.cursor.read_bytes())

    dry = machine.run("init", "--url", gateway.base_url, "--dry-run")
    assert dry.returncode == 0, dry.stderr
    assert "Would move notes" in dry.stdout and KEY not in dry.stdout + dry.stderr
    assert (machine.claude.read_bytes(), machine.cursor.read_bytes()) == before

    said = machine.init("--trust-read-only-hints")
    assert "Checked: 2 tools listed, a call to notes__read succeeded." in said, said

    claude = json.loads(machine.claude.read_text())
    assert claude["theme"] == "dark"
    assert list(claude["mcpServers"]) == ["pg", "conduit"]
    assert claude["mcpServers"]["pg"] == {"command": "postgres-mcp", "extra": True}
    entry = json.loads(machine.cursor.read_text())["mcpServers"]["conduit"]
    assert entry["args"] == ["mcp", "--profile", "default"]
    for path in (machine.claude, machine.cursor):
        assert KEY not in path.read_text()

    server.calls.clear()
    assert through_bridge(machine, person) == ("ran read", "ran send")
    assert [name for name, _ in server.calls] == ["read", "send"]

    # A second run finds nothing to move and writes nothing.
    after = (machine.claude.read_bytes(), machine.cursor.read_bytes())
    again = machine.run("init", "--url", gateway.base_url, "--yes")
    assert again.returncode == 0, again.stderr
    assert (machine.claude.read_bytes(), machine.cursor.read_bytes()) == after

    # Undo, then init again: the same server and agent are reused.
    undone = machine.run("init", "--undo")
    assert undone.returncode == 0, undone.stderr
    assert (machine.claude.read_bytes(), machine.cursor.read_bytes()) == before
    machine.init()
    assert len(person.get("/v1/upstreams").json()["upstreams"]) == 1
    assert len(person.get("/v1/agents").json()["agents"]) == 1

    status = machine.run("status")
    assert status.returncode == 0, status.stderr
    assert "Tools    " in status.stdout


def test_a_server_that_cannot_be_read_stays_in_the_config(gateway, cli, server, tmp_path):
    machine = Machine(tmp_path, cli, gateway, unique_tenant("cli"), server.url)
    machine.env["UPSTREAM_TOKEN"] = "wrong"
    before = machine.claude.read_bytes()
    with pytest.raises(AssertionError, match="no client config was changed"):
        machine.init()
    assert machine.claude.read_bytes() == before
