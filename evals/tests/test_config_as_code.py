"""Config as code from outside the process (Phase 10, ADR-011).

The real `conduit` CLI against the real gateway binary, which connects as its
runtime login, so this also proves conduit_gateway_login's grants cover plan,
apply, export and "Stop managing in code". A file creates two agents and two
approval rules; the minted MCP key lists exactly the file's tools; a second
apply changes nothing; a dashboard edit shows as drift and the next apply puts
the file back; an export plans as no change; prune revokes only what the file
dropped, never what another file applied; and a member can plan but not apply.
"""

from __future__ import annotations

import json
import os
import stat
import subprocess
import sys
import tempfile
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from governance.agents import list_tools  # noqa: E402
from harness import GATEWAY_DIR, start_gateway, unique_tenant  # noqa: E402

SYSTEM_TOOLS = ["get_call_status", "withdraw_call"]
COMMIT = "4f2c1ab"

CONFIG = """\
version: 1
agents:
  triage-bot:
    name: Triage bot
    description: Answers IT questions and looks people up.
    grants: [search_documents, get_passage, lookup_user]
  docs-reader:
    grants: [search_documents, get_passage]
    mcp_key: {days: 30, name: CI}
policies:
  - tool: reset_password
    mode: hold
    ttl_seconds: 900
    require_distinct_from_creator: true
  - tool: lookup_user
    agent: triage-bot
    mode: allow
"""


@pytest.fixture(scope="module")
def gateway():
    with start_gateway() as gw:
        yield gw


@pytest.fixture(scope="module")
def cli() -> Path:
    binary = Path(tempfile.gettempdir()) / "conduit-cli-eval"
    subprocess.run(["go", "build", "-o", str(binary), "./cmd/conduit"], cwd=GATEWAY_DIR, check=True)
    return binary


class Workspace:
    """One fresh tenant, its config directory and the CLI pointed at it."""

    def __init__(self, gateway, cli: Path, directory: Path) -> None:
        self.gateway = gateway
        self.cli = cli
        self.dir = directory
        self.tenant = unique_tenant("cfg")
        self.admin = gateway.client(tenant=self.tenant)
        self.file = directory / "conduit.yaml"
        self.file.write_text(CONFIG)

    def run(self, *args: str, role: str = "admin") -> subprocess.CompletedProcess[str]:
        # Nothing from the CI that runs the evals: no git repo, no GitHub
        # Actions source, no colors.
        env = {k: v for k, v in os.environ.items() if not k.startswith(("GITHUB_", "CONDUIT_"))}
        env |= {
            "CONDUIT_API_URL": self.gateway.base_url,
            "CONDUIT_API_KEY": self.gateway.token(tenant=self.tenant, role=role),
            "NO_COLOR": "1",
        }
        return subprocess.run(
            [str(self.cli), *args],
            cwd=self.dir,
            env=env,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=60,
        )

    def apply(self, *args: str) -> subprocess.CompletedProcess[str]:
        out = self.run(
            "apply",
            "--yes",
            "--source-repo",
            "github.com/acme/agents",
            "--source-commit",
            COMMIT,
            *args,
        )
        assert out.returncode == 0, out.stdout + out.stderr
        return out

    def plan_exit(self, *args: str) -> int:
        out = self.run(
            "plan",
            "--detailed-exitcode",
            "--source-repo",
            "github.com/acme/agents",
            "--source-commit",
            COMMIT,
            *args,
        )
        assert out.returncode in (0, 3), out.stdout + out.stderr
        return out.returncode

    def agents(self) -> dict[str, dict]:
        response = self.admin.get("/v1/agents")
        response.raise_for_status()
        return {
            a["managed"]["key"] if a["managed"] else a["name"]: a
            for a in response.json()["agents"]
            if not a["revoked_at"]
        }

    def admin_actions(self) -> list[str]:
        response = self.admin.get("/v1/audit/admin", params={"limit": "100"})
        response.raise_for_status()
        return [e["action"] for e in response.json()["events"]]


@pytest.fixture
def ws(gateway, cli, tmp_path) -> Workspace:
    return Workspace(gateway, cli, tmp_path)


def test_apply_creates_working_agents_and_a_second_apply_changes_nothing(ws):
    assert ws.run("validate").returncode == 0
    assert ws.plan_exit() == 3

    # Off a terminal the new agents' secrets would land in a log: refused,
    # before anything is created.
    refused = ws.run("apply", "--yes")
    assert refused.returncode == 2, refused.stdout + refused.stderr
    assert "--credentials-out" in refused.stderr
    assert "triage-bot" not in ws.agents()

    creds_file = ws.dir / "credentials.json"
    out = ws.apply("--credentials-out", str(creds_file))
    assert "client_secret" not in out.stdout + out.stderr
    assert stat.S_IMODE(creds_file.stat().st_mode) == 0o600
    creds = json.loads(creds_file.read_text())
    assert set(creds) == {"triage-bot", "docs-reader"}

    # The MCP key the file asked for works, and lists exactly the file's grants.
    key = creds["docs-reader"]["mcp_key"]
    assert key and creds["triage-bot"]["mcp_key"] is None
    assert list_tools(ws.gateway, key, path="/mcp/key") == sorted(
        ["get_passage", "search_documents", *SYSTEM_TOOLS]
    )

    agents = ws.agents()
    triage = agents["triage-bot"]
    assert triage["name"] == "Triage bot"
    source = triage["managed"]["source"]
    assert (source["repo"], source["commit"]) == ("github.com/acme/agents", COMMIT)
    assert triage["managed"]["drift"] == []
    assert agents["docs-reader"]["name"] == "docs-reader"

    policies = ws.admin.get("/v1/policies").json()["policies"]
    assert sorted(p["managed"]["key"] for p in policies) == [
        "lookup_user@triage-bot",
        "reset_password",
    ]

    actions = ws.admin_actions()
    assert actions.count("config.apply") == 1
    assert actions.count("agent.create") == 2

    # Idempotent: no changes planned, nothing written.
    assert ws.plan_exit() == 0
    again = ws.apply()
    assert "No changes" in again.stdout
    assert ws.admin_actions() == actions
    assert ws.agents()["triage-bot"]["managed"]["applied_at"] == triage["managed"]["applied_at"]


def test_a_dashboard_edit_is_drift_and_the_next_apply_puts_the_file_back(ws):
    ws.apply("--credentials-out", str(ws.dir / "credentials.json"))
    triage = ws.agents()["triage-bot"]

    # The dashboard's own grants editor: drop lookup_user.
    ws.admin.put(
        f"/v1/agents/{triage['id']}/grants", json={"tools": ["search_documents", "get_passage"]}
    ).raise_for_status()
    drifted = ws.admin.get(f"/v1/agents/{triage['id']}").json()["agent"]
    assert drifted["managed"]["drift"] == ["grants"]
    assert ws.plan_exit() == 3

    ws.apply()
    restored = ws.admin.get(f"/v1/agents/{triage['id']}").json()["agent"]
    assert sorted(restored["grants"]) == ["get_passage", "lookup_user", "search_documents"]
    assert restored["managed"]["drift"] == []


def test_export_plans_as_no_change_and_adopts_what_the_dashboard_made(ws):
    ws.apply("--credentials-out", str(ws.dir / "credentials.json"))
    # An agent made in the dashboard, not in the file.
    created = ws.admin.post(
        "/v1/agents",
        json={"name": "Helpdesk", "grants": ["search_documents"], "sample_people": False},
    )
    assert created.status_code == 201, created.text

    exported = ws.dir / "exported.yaml"
    out = ws.run("export", "-o", str(exported))
    assert out.returncode == 0, out.stdout + out.stderr
    text = exported.read_text()
    assert text.startswith("# yaml-language-server: $schema=")
    assert "helpdesk:" in text and "client_secret" not in text

    plan = ws.run("plan", "-f", str(exported), "--json")
    assert plan.returncode == 0, plan.stdout + plan.stderr
    actions = {(c["key"], c["action"]) for c in json.loads(plan.stdout)["changes"]}
    assert ("helpdesk", "adopt") in actions
    assert {a for _, a in actions} <= {"adopt", "noop"}

    ws.run("apply", "-f", str(exported), "--yes").check_returncode()
    assert ws.plan_exit("-f", str(exported)) == 0
    assert ws.agents()["helpdesk"]["managed"]["key"] == "helpdesk"


def test_prune_revokes_only_what_the_file_dropped(ws):
    creds_file = ws.dir / "credentials.json"
    ws.apply("--credentials-out", str(creds_file))
    key = json.loads(creds_file.read_text())["docs-reader"]["mcp_key"]
    created = ws.admin.post(
        "/v1/agents", json={"name": "Dashboard bot", "grants": ["search_documents"]}
    )
    assert created.status_code == 201, created.text

    dropped = "  docs-reader:\n    grants: [search_documents, get_passage]\n"
    dropped += "    mcp_key: {days: 30, name: CI}\n"
    assert dropped in CONFIG
    ws.file.write_text(CONFIG.replace(dropped, ""))
    # Without prune the dropped agent stays, and the plan says so.
    source = ("--source-repo", "github.com/acme/agents", "--source-commit", COMMIT)
    plan = ws.run("plan", "--detailed-exitcode", *source)
    assert plan.returncode == 0, plan.stdout + plan.stderr
    assert "docs-reader" in plan.stdout + plan.stderr
    # Another file's prune leaves what this one applied alone.
    other = ws.run("plan", "--prune", "--source-repo", "github.com/acme/other-team")
    assert other.returncode == 0, other.stdout + other.stderr
    assert "Managed by another file, so prune leaves it alone: agent docs-reader" in other.stdout
    assert "- agent" not in other.stdout
    ws.apply("--prune")

    agents = ws.agents()
    assert "docs-reader" not in agents
    assert "Dashboard bot" in agents  # never managed, never touched
    assert "agent.revoke" in ws.admin_actions()
    with pytest.raises(Exception):  # noqa: B017 - the client raises on 401
        list_tools(ws.gateway, key, path="/mcp/key")


def test_stop_managing_and_roles(ws):
    ws.apply("--credentials-out", str(ws.dir / "credentials.json"))
    triage = ws.agents()["triage-bot"]

    # A member reads the plan but can't apply; the demo sign-in likewise.
    for role in ("member", "demo"):
        assert ws.run("plan", role=role).returncode == 0
    ws.file.write_text(CONFIG.replace("Triage bot", "Triage"))
    refused = ws.run("apply", "--yes", role="member")
    assert refused.returncode == 1, refused.stdout + refused.stderr

    response = ws.admin.delete(f"/v1/agents/{triage['id']}/managed")
    assert response.status_code == 200, response.text
    assert response.json()["agent"]["managed"] is None
    assert ws.admin.delete(f"/v1/agents/{triage['id']}/managed").status_code == 409
    assert "agent.unmanage" in ws.admin_actions()

    policy = next(p for p in ws.admin.get("/v1/policies").json()["policies"] if p["managed"])
    response = ws.admin.delete(f"/v1/policies/{policy['id']}/managed")
    assert response.status_code == 200, response.text
    assert "policy.unmanage" in ws.admin_actions()
