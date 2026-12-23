import assert from "node:assert/strict";
import { test } from "node:test";

import { describeApiProblem } from "./api-problem.ts";

test("no answer is an outage, with retry and the dev hint", () => {
  const p = describeApiProblem(null, "API unreachable");
  assert.equal(p.kind, "unreachable");
  assert.ok(p.retry && p.devHint && !p.signIn);
  assert.match(describeApiProblem(null, "API timed out").body, /too long/);
});

test("401 asks to sign in, nothing else", () => {
  const p = describeApiProblem(401, "Invalid token");
  assert.equal(p.kind, "session");
  assert.ok(p.signIn && !p.retry && !p.devHint);
});

test("403 shows the gateway's reason and never reads as an outage", () => {
  const p = describeApiProblem(403, "You need the admin role to do this. Ask a workspace admin.", "FORBIDDEN_ROLE");
  assert.equal(p.kind, "forbidden");
  assert.match(p.body, /admin role/);
  assert.ok(!p.retry && !p.devHint);
  assert.match(describeApiProblem(403, "Forbidden").body, /role/);
  assert.equal(describeApiProblem(403, "closed", "WORKSPACE_CLOSED").title, "This workspace was deleted");
});

test("404, 409, 429 and 5xx each get their own copy", () => {
  assert.equal(describeApiProblem(404, "Not Found").kind, "not_found");
  assert.equal(describeApiProblem(409, "This call is already approved").body, "This call is already approved");
  assert.ok(describeApiProblem(429, "slow down").retry);
  const s = describeApiProblem(500, "Could not list agents");
  assert.equal(s.kind, "server");
  assert.ok(s.retry && !s.devHint);
  assert.ok(describeApiProblem(503, "Key set unavailable").devHint);
});

test("other statuses fall back to the detail", () => {
  const p = describeApiProblem(400, "Body must be JSON");
  assert.equal(p.kind, "other");
  assert.equal(p.body, "Body must be JSON");
});
