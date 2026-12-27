import assert from "node:assert/strict";
import { test } from "node:test";

import { parse } from "yaml";

import {
  cliQuickStart,
  CONDUIT_SCHEMA_URL,
  type ConfigManifest,
  driftFieldLabel,
  driftNotice,
  hasDrift,
  type Managed,
  managedBadgeLabel,
  exportErrorMessage,
  managedSummary,
  manifestToYaml,
  shortCommit,
  sourceLabel,
} from "./config-as-code.ts";

test("drift is said in plain words, with what the next apply does", () => {
  assert.equal(
    driftNotice(["grants", "groups"]),
    "Changed here since the last apply: grants, document groups. The next apply puts back the file's values.",
  );
  assert.equal(
    driftNotice(["mode", "ttl_seconds", "require_distinct_from_creator"]),
    "Changed here since the last apply: rule, wait time, second approver. The next apply puts back the file's values.",
  );
});

test("no drift is no notice", () => {
  assert.equal(driftNotice([]), null);
  assert.equal(driftNotice(null), null);
  assert.equal(driftNotice(undefined), null);
  assert.equal(hasDrift(null), false);
  assert.equal(hasDrift({ key: "triage", source: null, applied_at: "2026-12-27T10:00:00Z", drift: [] }), false);
  assert.equal(hasDrift({ key: "triage", source: null, applied_at: "2026-12-27T10:00:00Z", drift: ["name"] }), true);
});

test("a field the dashboard doesn't know yet is still readable", () => {
  assert.equal(driftFieldLabel("description"), "description");
  assert.equal(driftFieldLabel("rate_limit"), "rate limit");
});

test("the source reads as repo and path, and the commit as people quote it", () => {
  assert.equal(sourceLabel({ repo: "github.com/acme/agents", path: "conduit.yaml" }), "github.com/acme/agents · conduit.yaml");
  assert.equal(sourceLabel({ path: "ops/conduit.yaml" }), "ops/conduit.yaml");
  assert.equal(sourceLabel({}), null);
  assert.equal(sourceLabel(null), null);
  assert.equal(shortCommit("4f2c1ab9e0d3c6b7a8f9e0d1c2b3a4f5e6d7c8b9"), "4f2c1ab");
  assert.equal(shortCommit(undefined), null);
});

const exported: ConfigManifest = {
  version: 1,
  agents: {
    "triage-bot": {
      name: "Triage bot",
      grants: ["get_passage", "lookup_user", "search_documents"],
      groups: ["it"],
    },
    "docs-reader": { grants: ["search_documents"] },
    "on-call": { name: "On-call: nights", description: "Pages the on-call engineer. Use it sparingly.", grants: [] },
  },
  policies: [
    { tool: "lookup_user", agent: "triage-bot", mode: "allow" },
    { tool: "reset_password", mode: "hold", ttl_seconds: 900, require_distinct_from_creator: true },
  ],
};

test("the export becomes the flat file the CLI writes", () => {
  assert.equal(
    manifestToYaml(exported, new Date("2026-12-27T18:30:00Z")),
    `# yaml-language-server: $schema=${CONDUIT_SCHEMA_URL}
# Exported from the dashboard on 2026-12-27.
# Review it, then run conduit plan: it shows adopt for what the dashboard made or changed, and no other change.
version: 1

agents:
  docs-reader:
    grants: [search_documents]

  on-call:
    name: "On-call: nights"
    description: Pages the on-call engineer. Use it sparingly.
    grants: []

  triage-bot:
    name: Triage bot
    grants: [get_passage, lookup_user, search_documents]
    groups: [it]

policies:
  - tool: lookup_user
    agent: triage-bot
    mode: allow
  - tool: reset_password
    mode: hold
    ttl_seconds: 900
    require_distinct_from_creator: true
`,
  );
});

test("agents that share a name keep the id the gateway names them by, as the CLI writes it", () => {
  const twins: ConfigManifest = {
    version: 1,
    agents: {
      "dup-2": { adopt: "7c9d0e1f-2a3b-4c5d-8e6f-7a8b9c0d1e2f", name: "Dup", grants: ["search_documents"] },
      dup: { adopt: "0b5f2c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f", name: "Dup", grants: [] },
      solo: { grants: [] },
    },
    policies: [],
  };
  const text = manifestToYaml(twins, new Date("2026-12-27T18:30:00Z"));
  assert.equal(
    text,
    `# yaml-language-server: $schema=${CONDUIT_SCHEMA_URL}
# Exported from the dashboard on 2026-12-27.
# Review it, then run conduit plan: it shows adopt for what the dashboard made or changed, and no other change.
version: 1

agents:
  dup:
    adopt: 0b5f2c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f
    name: Dup
    grants: []

  dup-2:
    adopt: 7c9d0e1f-2a3b-4c5d-8e6f-7a8b9c0d1e2f
    name: Dup
    grants: [search_documents]

  solo:
    grants: []

policies: []
`,
  );
  assert.deepEqual((parse(text) as ConfigManifest).agents, {
    dup: twins.agents.dup,
    "dup-2": twins.agents["dup-2"],
    solo: twins.agents.solo,
  });
});

test("the file reads back as the same manifest, without the source", () => {
  const withSource: ConfigManifest = { ...exported, source: { repo: "github.com/acme/agents", commit: "4f2c1ab" } };
  const back = parse(manifestToYaml(withSource)) as ConfigManifest;
  assert.equal(back.source, undefined);
  assert.deepEqual(back.agents, exported.agents);
  assert.deepEqual(back.policies, exported.policies);
});

test("an empty workspace is a valid file, as the CLI writes it", () => {
  const text = manifestToYaml({ version: 1, agents: {}, policies: [] });
  assert.equal(text, `# yaml-language-server: $schema=${CONDUIT_SCHEMA_URL}\nversion: 1\n\nagents: {}\n\npolicies: []\n`);
});

test("the quick start points the CLI at this gateway", () => {
  const text = cliQuickStart("https://gateway.example.com/");
  assert.match(text, /^export CONDUIT_API_URL=https:\/\/gateway\.example\.com$/m);
  assert.match(text, /conduit export -o conduit\.yaml/);
  assert.match(text, /cmd\/conduit@main$/m);
  assert.doesNotMatch(text, /example\.com\/\s/);
});

const inSync: Managed = { key: "triage-bot", source: null, applied_at: "2026-12-27T10:00:00Z", drift: [] };

test("the settings line counts what files manage and what drifted", () => {
  assert.equal(managedSummary([{ managed: null }], []), "Nothing in this workspace is managed in code yet.");
  assert.equal(
    managedSummary([{ managed: inSync }, { managed: null }], [{ managed: null }]),
    "Managed in code: 1 of 2 agents, 0 of 1 approval rule.",
  );
  assert.equal(
    managedSummary([{ managed: { ...inSync, drift: ["grants"] } }], [{ managed: { ...inSync, key: "reset_password", drift: ["mode"] } }]),
    "Managed in code: 1 of 1 agent, 1 of 1 approval rule. 2 changed here since the last apply.",
  );
});

test("the badge's name is a sentence that says when it drifted", () => {
  assert.equal(managedBadgeLabel("Triage bot", false), "Triage bot is managed in code. Details");
  assert.equal(
    managedBadgeLabel("the reset_password rule", true),
    "The reset_password rule is managed in code and was changed here since the last apply. Details",
  );
});

test("a refused export says the gateway's sentence, or the status and what to do", () => {
  assert.equal(exportErrorMessage(502, "The gateway is not reachable"), "The gateway is not reachable.");
  assert.equal(exportErrorMessage(403, "Sign in again."), "Sign in again.");
  assert.equal(exportErrorMessage(500, "  "), "Could not export (500). Try again.");
  assert.equal(exportErrorMessage(500, null), "Could not export (500). Try again.");
});
