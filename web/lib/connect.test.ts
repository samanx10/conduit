import assert from "node:assert/strict";
import { test } from "node:test";

import {
  buildSnippets,
  connectUrls,
  decodeConnectionString,
  encodeConnectionString,
  envFile,
  envFileName,
  looksInternal,
  needsAllowHttp,
  tracebaseDeepLink,
} from "./connect.ts";

const urls = connectUrls("https://gw.example.com/", "https://app.example.com/");

test("every address comes from the public URL", () => {
  assert.deepEqual(urls, {
    gateway_url: "https://gw.example.com",
    mcp_url: "https://gw.example.com/mcp",
    mcp_key_url: "https://gw.example.com/mcp/key",
    token_url: "https://gw.example.com/oauth/token",
    web_url: "https://app.example.com",
  });
});

test("Claude Code adds an HTTP server on /mcp/key with the key in a header", () => {
  const s = buildSnippets(urls, { mcpKey: "cak_k" });
  assert.equal(
    s.claude_code,
    [
      "export CONDUIT_MCP_KEY='cak_k'",
      "claude mcp add --transport http conduit https://gw.example.com/mcp/key \\",
      '  --header "Authorization: Bearer $CONDUIT_MCP_KEY"',
    ].join("\n"),
  );
  assert.ok(!buildSnippets(urls).claude_code.includes("export"), "no key, no export line");
});

test("Cursor reads the key from the environment", () => {
  const cursor = JSON.parse(buildSnippets(urls, { mcpKey: "cak_k" }).cursor);
  assert.deepEqual(cursor, {
    mcpServers: {
      conduit: { url: "https://gw.example.com/mcp/key", headers: { Authorization: "Bearer ${env:CONDUIT_MCP_KEY}" } },
    },
  });
});

test("Claude Desktop runs mcp-remote with no spaces in any argument", () => {
  const desktop = JSON.parse(buildSnippets(urls, { mcpKey: "cak_k" }).claude_desktop).mcpServers.conduit;
  assert.equal(desktop.command, "npx");
  assert.deepEqual(desktop.args, [
    "-y",
    "mcp-remote",
    "https://gw.example.com/mcp/key",
    "--header",
    "Authorization:${CONDUIT_AUTH_HEADER}",
    "--transport",
    "http-only",
    "--no-oauth",
  ]);
  assert.deepEqual(desktop.env, { CONDUIT_AUTH_HEADER: "Bearer cak_k" });
  for (const arg of desktop.args) assert.ok(!arg.includes(" "), arg);
  const placeholder = JSON.parse(buildSnippets(urls).claude_desktop).mcpServers.conduit;
  assert.equal(placeholder.env.CONDUIT_AUTH_HEADER, "Bearer <your MCP key>");
});

test("--allow-http only off loopback", () => {
  assert.equal(needsAllowHttp("http://localhost:8001/mcp/key"), false);
  assert.equal(needsAllowHttp("http://127.0.0.1:8001/mcp/key"), false);
  assert.equal(needsAllowHttp("http://[::1]:8001/mcp/key"), false);
  assert.equal(needsAllowHttp("https://gw.example.com/mcp/key"), false);
  assert.equal(needsAllowHttp("http://192.168.1.10:8001/mcp/key"), true);
  assert.equal(needsAllowHttp("not a url"), false);
  const lan = JSON.parse(buildSnippets(connectUrls("http://gw.lan:8001", "http://web")).claude_desktop).mcpServers.conduit;
  assert.equal(lan.args.at(-1), "--allow-http");
});

test("curl in bash does the exchange without jq", () => {
  const bash = buildSnippets(urls, { clientId: "agt_1", clientSecret: "cs_s" }).curl_bash;
  assert.ok(bash.startsWith("export CONDUIT_CLIENT_SECRET='cs_s'"));
  assert.ok(bash.includes("curl -s https://gw.example.com/oauth/token \\"));
  assert.ok(bash.includes("-d client_id=agt_1"));
  assert.ok(bash.includes(`sed -n 's/.*"access_token":"\\([^"]*\\)".*/\\1/p'`));
  assert.ok(bash.includes(`-d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'`));
  assert.ok(!bash.includes("jq"));
  assert.ok(buildSnippets(urls).curl_bash.includes("client_id=<client_id>"));
});

test("PowerShell uses Invoke-RestMethod and $env", () => {
  const pwsh = buildSnippets(urls, { clientId: "agt_1", clientSecret: "cs_s" }).curl_pwsh;
  assert.ok(pwsh.startsWith("$env:CONDUIT_CLIENT_SECRET = 'cs_s'"));
  assert.ok(pwsh.includes("Invoke-RestMethod -Method Post -Uri 'https://gw.example.com/oauth/token' -Body @{"));
  assert.ok(pwsh.includes("client_id = 'agt_1'; client_secret = $env:CONDUIT_CLIENT_SECRET"));
  assert.ok(pwsh.includes("Invoke-RestMethod -Method Post -Uri 'https://gw.example.com/mcp' -ContentType 'application/json' `"));
  assert.ok(pwsh.includes('Authorization = "Bearer $token"'));
  assert.ok(!pwsh.includes("curl "), "PowerShell's curl alias is not curl");
});

test("the connection string matches the gateway's byte for byte", () => {
  const s = encodeConnectionString(urls, "agt_1", "cs_secret");
  const json = '{"gateway_url":"https://gw.example.com","web_url":"https://app.example.com","client_id":"agt_1","client_secret":"cs_secret"}';
  assert.equal(s, "conduit-connect:v1:" + Buffer.from(json).toString("base64url"));
  assert.ok(!/[+/=]/.test(s.slice("conduit-connect:v1:".length)));
  assert.deepEqual(decodeConnectionString(s), {
    gateway_url: "https://gw.example.com",
    web_url: "https://app.example.com",
    client_id: "agt_1",
    client_secret: "cs_secret",
  });
  assert.ok(decodeConnectionString("conduit-connect:v1:" + Buffer.from(json).toString("base64")), "padded base64 decodes");
  assert.equal(decodeConnectionString("conduit-connect:v2:abc"), null);
  assert.equal(decodeConnectionString("conduit-connect:v1:!!!"), null);
  assert.equal(decodeConnectionString("conduit-connect:v1:" + Buffer.from('{"gateway_url":"x"}').toString("base64url")), null);
});

test("the Tracebase link keeps the connection string in the fragment", () => {
  const s = encodeConnectionString(urls, "agt_1", "cs_secret");
  const link = tracebaseDeepLink("http://localhost:3002/", s);
  const parsed = new URL(link);
  assert.equal(parsed.pathname, "/app/settings");
  assert.equal(parsed.search, "");
  assert.equal(parsed.hash, `#conduit=${s}`);
});

test("the .env file names every value and nothing else", () => {
  const env = envFile(urls, 'Bot\n"x"', { clientId: "agt_1", clientSecret: "cs_s", mcpKey: "cak_k" });
  assert.ok(env.startsWith('# Conduit agent "Bot "x"". Keep this file out of version control.\n'));
  for (const line of [
    "CONDUIT_GATEWAY_URL=https://gw.example.com",
    "CONDUIT_TOKEN_URL=https://gw.example.com/oauth/token",
    "CONDUIT_CLIENT_ID=agt_1",
    "CONDUIT_CLIENT_SECRET=cs_s",
    "CONDUIT_MCP_KEY_URL=https://gw.example.com/mcp/key",
    "CONDUIT_MCP_KEY=cak_k",
  ]) {
    assert.ok(env.includes(line + "\n"), line);
  }
  assert.ok(!envFile(urls, "a", { clientId: "agt_1" }).includes("SECRET"));
  assert.equal(envFileName("Support Triage #2"), "conduit-support-triage-2.env");
  assert.equal(envFileName("!!!"), "conduit-agent.env");
});

test("a compose service name is flagged as internal", () => {
  assert.equal(looksInternal("http://gateway:8080"), true);
  assert.equal(looksInternal("http://localhost:8001"), false);
  assert.equal(looksInternal("https://gw.example.com"), false);
});
