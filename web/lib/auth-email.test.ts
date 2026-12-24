import assert from "node:assert/strict";
import { test } from "node:test";

import { markFailedAuthEmail, trackAuthEmail } from "./auth-email.ts";
import { AUTH_EMAIL_HEADER } from "./auth-policy.ts";

const request = () => new Request("http://localhost/api/auth/sign-up/email", { method: "POST" });

/** Better Auth's behaviour: swallow the send error and answer as usual. */
function authHandler(send: () => Promise<void>, status = 200) {
  return markFailedAuthEmail(async () => {
    await trackAuthEmail(send()).catch(() => {});
    return new Response(JSON.stringify({ token: null }), { status, headers: { "set-cookie": "a=1" } });
  });
}

const fails = async () => {
  throw new Error("Email is not configured.");
};

test("a sent email leaves the response unmarked", async () => {
  const response = await authHandler(async () => {})(request());
  assert.equal(response.headers.get(AUTH_EMAIL_HEADER), null);
});

test("a failed email marks the response and keeps its status, body and cookies", async () => {
  for (const status of [200, 403]) {
    const response = await authHandler(fails, status)(request());
    assert.equal(response.headers.get(AUTH_EMAIL_HEADER), "failed");
    assert.equal(response.status, status);
    assert.equal(response.headers.get("set-cookie"), "a=1");
    assert.deepEqual(await response.json(), { token: null });
  }
});

test("one request's failure doesn't mark another in flight", async () => {
  const slow = () => new Promise<void>((resolve) => setTimeout(resolve, 20));
  const [ok, bad] = await Promise.all([authHandler(slow)(request()), authHandler(fails)(request())]);
  assert.equal(ok.headers.get(AUTH_EMAIL_HEADER), null);
  assert.equal(bad.headers.get(AUTH_EMAIL_HEADER), "failed");
});

test("the send error still reaches the caller", async () => {
  await assert.rejects(trackAuthEmail(fails()), /not configured/);
});
