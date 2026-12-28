import assert from "node:assert/strict";
import { test } from "node:test";

import { manifestToYaml } from "./config-as-code.ts";
import { groupByServer, groupTools, serverStatus, SLUG_PATTERN, stableJson, statusFix, suggestSlug, syncSummary, type UpstreamTool } from "./upstreams.ts";

const tool = (name: string, review_state: UpstreamTool["review_state"], read_only_hint = false): UpstreamTool => ({
  name,
  upstream_name: name,
  description: "",
  input_schema: {},
  risk: "high",
  effective_risk: "high",
  review_state,
  read_only_hint,
  spec_hash: "h",
  pending: null,
});

test("a new tool claiming to be read-only is grouped apart, a changed one is not", () => {
  const g = groupTools([tool("a", "new", true), tool("b", "new"), tool("c", "changed", true), tool("d", "ok", true), tool("e", "removed")]);
  assert.deepEqual(
    Object.fromEntries(Object.entries(g).map(([k, v]) => [k, v.map((t) => t.name)])),
    { changed: ["c"], claimsReadOnly: ["a"], other: ["b"], reviewed: ["d"], removed: ["e"] },
  );
});

test("suggested short names are valid or empty", () => {
  assert.equal(suggestSlug("", "https://mcp.deepwiki.com/mcp"), "deepwiki");
  assert.equal(suggestSlug("GitHub (prod)", ""), "githubprod");
  assert.equal(suggestSlug("123 Internal Billing Service", ""), "internalbillings");
  assert.equal(suggestSlug("", "not a url"), "");
  assert.match(suggestSlug("", "http://localhost:9000/mcp"), SLUG_PATTERN);
});

test("sync summary and stable JSON", () => {
  assert.equal(syncSummary({ added: 0, changed: 0, removed: 0, skipped: null }), "Synced. No changes.");
  assert.equal(syncSummary({ added: 2, changed: 1, removed: 0, skipped: [] }), "Synced: 2 new, 1 changed.");
  assert.equal(stableJson({ b: 1, a: { d: 2, c: 3 } }), stableJson({ a: { c: 3, d: 2 }, b: 1 }));
});

test("tools group by server with built-ins first", () => {
  const rows = [{ server: "b", n: 1 }, { server: null, n: 2 }, { server: "b", n: 3 }];
  assert.deepEqual(groupByServer(rows), [[null, [rows[1]]], ["b", [rows[0], rows[2]]]]);
});

test("the dashboard export keeps servers, in the CLI's shape", () => {
  const yaml = manifestToYaml({
    version: 1,
    servers: {
      wiki: { url: "https://mcp.deepwiki.com/mcp", read_only: ["read_wiki_contents"] },
      billing: { name: "Billing", url: "https://b.example.com/mcp", auth: { kind: "header", header: "Authorization" } },
    },
    agents: {},
    policies: [],
  });
  assert.equal(
    yaml.slice(yaml.indexOf("version:")),
    `version: 1

servers:
  billing:
    name: Billing
    url: https://b.example.com/mcp
    auth: {kind: header, header: Authorization}

  wiki:
    url: https://mcp.deepwiki.com/mcp
    read_only: [read_wiki_contents]

agents: {}

policies: []
`,
  );
});

test("OAuth and runner status show what the operator can do", () => {
  assert.equal(serverStatus({ auth_kind: "oauth", status: "pending", enabled: true, has_credential: false }).label, "Waiting for sign-in");
  assert.equal(serverStatus({ auth_kind: "oauth", status: "pending", enabled: true, has_credential: true }).label, "Not read yet");
  assert.equal(serverStatus({ transport: "runner", runner_online: false, status: "ok", enabled: true }).label, "Runner offline");
  assert.equal(serverStatus({ transport: "runner", runner_online: false, status: "ok", enabled: false }).label, "Switched off");
  assert.match(statusFix({ auth_kind: "oauth", has_credential: true, status: "auth_failed" }) ?? "", /Reconnect/);
  assert.match(statusFix({ transport: "runner", runner_online: false, auth_kind: "none", has_credential: false, status: "ok" }) ?? "", /MCP client/);
});
