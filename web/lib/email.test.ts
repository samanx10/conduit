import assert from "node:assert/strict";
import { test } from "node:test";

import { actionEmail, escapeHtml, sendEmail } from "./email.ts";

const message = { to: "ada@example.test", subject: "Confirm", text: "link: https://x.test/v?t=1", html: "<p>x</p>" };

test("dev without a provider prints the message instead of sending", async (t) => {
  const logged: string[] = [];
  t.mock.method(console, "info", (line: string) => logged.push(line));
  let fetched = false;
  await sendEmail(message, { NODE_ENV: "development" }, (async () => {
    fetched = true;
    return new Response();
  }) as typeof fetch);
  assert.equal(fetched, false);
  assert.match(logged.join("\n"), /ada@example\.test/);
  assert.match(logged.join("\n"), /https:\/\/x\.test\/v\?t=1/);
});

test("production without a provider throws instead of dropping the link", async () => {
  await assert.rejects(sendEmail(message, { NODE_ENV: "production" }), /not configured/);
  await assert.rejects(sendEmail(message, { NODE_ENV: "production", EMAIL_LOG_ONLY: "true" }), /not configured/);
});

test("production prints only with the explicit EMAIL_LOG_ONLY=1 opt-in", async (t) => {
  const info = t.mock.method(console, "info", () => {});
  await sendEmail(message, { NODE_ENV: "production", EMAIL_LOG_ONLY: "1" });
  assert.equal(info.mock.callCount(), 1);
  assert.match(String(info.mock.calls[0]?.arguments[0]), /\[email:dev\] to:/);
});

test("EMAIL_LOG_ONLY is refused on a public https origin, allowed on *.localhost", async (t) => {
  const env = { NODE_ENV: "production", EMAIL_LOG_ONLY: "1" };
  await assert.rejects(sendEmail(message, { ...env, BETTER_AUTH_URL: "https://conduit.example.com" }), /for local use/);
  await assert.rejects(sendEmail(message, { ...env, BETTER_AUTH_URL: "https://localhost.example.com" }), /for local use/);
  const info = t.mock.method(console, "info", () => {});
  await sendEmail(message, { ...env, BETTER_AUTH_URL: "https://localhost:3001" });
  await sendEmail(message, { ...env, BETTER_AUTH_URL: "https://conduit.localhost" });
  assert.equal(info.mock.callCount(), 2);
});

test("with a provider, posts to Resend with the key and the message", async () => {
  let request: { url: string; init: RequestInit } | undefined;
  const fakeFetch = (async (url: string, init: RequestInit) => {
    request = { url, init };
    return new Response(JSON.stringify({ id: "em_1" }), { status: 200 });
  }) as typeof fetch;

  await sendEmail(message, { RESEND_API_KEY: "re_test", EMAIL_FROM: "App <auth@example.test>" }, fakeFetch);

  assert.equal(request?.url, "https://api.resend.com/emails");
  assert.equal((request?.init.headers as Record<string, string>).Authorization, "Bearer re_test");
  const body = JSON.parse(String(request?.init.body));
  assert.deepEqual(body.to, ["ada@example.test"]);
  assert.equal(body.from, "App <auth@example.test>");
  assert.equal(body.subject, "Confirm");
});

test("a provider error surfaces as a thrown error", async () => {
  const failing = (async () => new Response("domain not verified", { status: 403 })) as typeof fetch;
  await assert.rejects(
    sendEmail(message, { RESEND_API_KEY: "re_test", EMAIL_FROM: "a@example.test" }, failing),
    /403.*domain not verified/,
  );
});

test("the template escapes everything it interpolates", () => {
  const email = actionEmail("ada@example.test", {
    appName: "App",
    subject: "s",
    intro: "<script>alert(1)</script>",
    action: "Go",
    url: 'https://x.test/?a=1&b="2"',
    outro: "o",
  });
  assert.doesNotMatch(email.html, /<script>/);
  assert.match(email.html, /href="https:\/\/x\.test\/\?a=1&amp;b=&quot;2&quot;"/);
  assert.match(email.text, /Go: https:\/\/x\.test\/\?a=1&b="2"/);
});

test("escapeHtml covers the five special characters", () => {
  assert.equal(escapeHtml(`&<>"'`), "&amp;&lt;&gt;&quot;&#39;");
});
