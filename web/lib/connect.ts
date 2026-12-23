// Connecting an agent: per-client snippets, the .env file, the Tracebase
// connection string and deep link (contract K4, assumptions A10 and A11).
// Pure and isomorphic, so it runs under `node --test`.
//
// The gateway builds the same snippets (gateway/internal/connect) and returns
// them with the secret filled in right after create or rotation; this module
// renders them for an existing agent, where the secret is gone and the
// snippets carry placeholders, and handles everything that stays in the
// browser (the .env download, the deep link fragment).
//
// Clients that send a static header (Claude Code, Cursor, Claude Desktop via
// mcp-remote) use /mcp/key with an MCP key: that path has no OAuth discovery,
// which some clients would otherwise try instead of sending the header.

export const SERVER_NAME = "conduit";
export const CONNECTION_STRING_PREFIX = "conduit-connect:v1:";

export type ConnectUrls = {
  gateway_url: string;
  mcp_url: string;
  mcp_key_url: string;
  token_url: string;
  web_url: string;
};

export type Snippets = {
  claude_code: string;
  cursor: string;
  claude_desktop: string;
  curl_bash: string;
  curl_pwsh: string;
};

export type Credentials = { clientId?: string; clientSecret?: string; mcpKey?: string };

export const CLIENTS = [
  { id: "claude_code", label: "Claude Code", lang: "bash" },
  { id: "cursor", label: "Cursor", lang: "json" },
  { id: "claude_desktop", label: "Claude Desktop", lang: "json" },
  { id: "curl_bash", label: "curl", lang: "bash" },
  { id: "curl_pwsh", label: "PowerShell", lang: "powershell" },
] as const satisfies readonly { id: keyof Snippets; label: string; lang: string }[];

/** Every address of one gateway, from its public URL. */
export function connectUrls(gatewayPublicUrl: string, webUrl: string): ConnectUrls {
  const g = gatewayPublicUrl.replace(/\/+$/, "");
  return {
    gateway_url: g,
    mcp_url: `${g}/mcp`,
    mcp_key_url: `${g}/mcp/key`,
    token_url: `${g}/oauth/token`,
    web_url: webUrl.replace(/\/+$/, ""),
  };
}

const LIST_TOOLS = '{"jsonrpc":"2.0","id":1,"method":"tools/list"}';

/** mcp-remote refuses plain http except on loopback. */
export function needsAllowHttp(url: string): boolean {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return false;
  }
  if (parsed.protocol !== "http:") return false;
  const host = parsed.hostname.replace(/^\[|\]$/g, "");
  return !(host === "localhost" || host === "::1" || /^127\./.test(host));
}

/**
 * A URL agents probably can't reach from outside: a compose service name or
 * another single-label host. Shown as a hint next to the snippets.
 */
export function looksInternal(url: string): boolean {
  try {
    const host = new URL(url).hostname;
    return host !== "localhost" && !host.includes(".") && !host.includes(":");
  } catch {
    return false;
  }
}

/** The snippets for one agent. Missing credentials become placeholders. */
export function buildSnippets(urls: ConnectUrls, creds: Credentials = {}): Snippets {
  const clientId = creds.clientId || "<client_id>";
  const claudeCode = [
    ...(creds.mcpKey ? [`export CONDUIT_MCP_KEY='${creds.mcpKey}'`] : []),
    `claude mcp add --transport http ${SERVER_NAME} ${urls.mcp_key_url} \\`,
    `  --header "Authorization: Bearer $CONDUIT_MCP_KEY"`,
  ].join("\n");

  const cursor = JSON.stringify(
    {
      mcpServers: {
        [SERVER_NAME]: { url: urls.mcp_key_url, headers: { Authorization: "Bearer ${env:CONDUIT_MCP_KEY}" } },
      },
    },
    null,
    2,
  );

  const args = ["-y", "mcp-remote", urls.mcp_key_url, "--header", "Authorization:${CONDUIT_AUTH_HEADER}", "--transport", "http-only", "--no-oauth"];
  if (needsAllowHttp(urls.mcp_key_url)) args.push("--allow-http");
  const claudeDesktop = JSON.stringify(
    {
      mcpServers: {
        [SERVER_NAME]: {
          command: "npx",
          args,
          env: { CONDUIT_AUTH_HEADER: `Bearer ${creds.mcpKey || "<your MCP key>"}` },
        },
      },
    },
    null,
    2,
  );

  const curlBash = [
    creds.clientSecret
      ? `export CONDUIT_CLIENT_SECRET='${creds.clientSecret}'`
      : "# CONDUIT_CLIENT_SECRET is the secret shown when the agent was created",
    "# 1. Trade the client credentials for a token (valid for minutes; repeat when it expires)",
    `CONDUIT_TOKEN=$(curl -s ${urls.token_url} \\`,
    "  -d grant_type=client_credentials \\",
    `  -d client_id=${clientId} \\`,
    '  --data-urlencode client_secret="$CONDUIT_CLIENT_SECRET" \\',
    `  | sed -n 's/.*"access_token":"\\([^"]*\\)".*/\\1/p')`,
    "# 2. List the tools this agent may call",
    `curl -s ${urls.mcp_url} \\`,
    '  -H "Authorization: Bearer $CONDUIT_TOKEN" \\',
    "  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \\",
    `  -d '${LIST_TOOLS}'`,
  ].join("\n");

  const curlPwsh = [
    creds.clientSecret
      ? `$env:CONDUIT_CLIENT_SECRET = '${creds.clientSecret}'`
      : "# $env:CONDUIT_CLIENT_SECRET is the secret shown when the agent was created",
    "# 1. Trade the client credentials for a token (valid for minutes; repeat when it expires)",
    `$token = (Invoke-RestMethod -Method Post -Uri '${urls.token_url}' -Body @{`,
    `  grant_type = 'client_credentials'; client_id = '${clientId}'; client_secret = $env:CONDUIT_CLIENT_SECRET`,
    "}).access_token",
    "# 2. List the tools this agent may call",
    `Invoke-RestMethod -Method Post -Uri '${urls.mcp_url}' -ContentType 'application/json' \``,
    "  -Headers @{ Authorization = \"Bearer $token\"; Accept = 'application/json, text/event-stream' } `",
    `  -Body '${LIST_TOOLS}'`,
  ].join("\n");

  return { claude_code: claudeCode, cursor, claude_desktop: claudeDesktop, curl_bash: curlBash, curl_pwsh: curlPwsh };
}

/** The .env file offered for download right after create or rotation. */
export function envFile(urls: ConnectUrls, agentName: string, creds: Credentials): string {
  const lines = [
    `# Conduit agent "${agentName.replace(/[\r\n]/g, " ")}". Keep this file out of version control.`,
    `CONDUIT_GATEWAY_URL=${urls.gateway_url}`,
    `CONDUIT_TOKEN_URL=${urls.token_url}`,
    `CONDUIT_MCP_URL=${urls.mcp_url}`,
  ];
  if (creds.clientId) lines.push(`CONDUIT_CLIENT_ID=${creds.clientId}`);
  if (creds.clientSecret) lines.push(`CONDUIT_CLIENT_SECRET=${creds.clientSecret}`);
  if (creds.mcpKey) lines.push(`CONDUIT_MCP_KEY_URL=${urls.mcp_key_url}`, `CONDUIT_MCP_KEY=${creds.mcpKey}`);
  return lines.join("\n") + "\n";
}

/** A file name for the .env download: the agent's name, safe on every OS. */
export function envFileName(agentName: string): string {
  const slug = agentName
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40);
  return `conduit-${slug || "agent"}.env`;
}

type Payload = { gateway_url: string; web_url: string; client_id: string; client_secret: string };

function toBase64Url(text: string): string {
  const bytes = new TextEncoder().encode(text);
  let bin = "";
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function fromBase64Url(text: string): string {
  const b64 = text.replace(/-/g, "+").replace(/_/g, "/").replace(/=+$/, "");
  const bin = atob(b64 + "=".repeat((4 - (b64.length % 4)) % 4));
  return new TextDecoder().decode(Uint8Array.from(bin, (c) => c.charCodeAt(0)));
}

/**
 * conduit-connect:v1:<base64url, no padding, of {gateway_url, web_url, client_id, client_secret}>,
 * the same as the gateway's (field order included). It carries the secret.
 */
export function encodeConnectionString(urls: ConnectUrls, clientId: string, clientSecret: string): string {
  const payload: Payload = { gateway_url: urls.gateway_url, web_url: urls.web_url, client_id: clientId, client_secret: clientSecret };
  return CONNECTION_STRING_PREFIX + toBase64Url(JSON.stringify(payload));
}

export function decodeConnectionString(value: string): Payload | null {
  const trimmed = value.trim();
  if (!trimmed.startsWith(CONNECTION_STRING_PREFIX)) return null;
  try {
    const parsed = JSON.parse(fromBase64Url(trimmed.slice(CONNECTION_STRING_PREFIX.length))) as Partial<Payload>;
    if (typeof parsed.gateway_url !== "string" || !parsed.gateway_url) return null;
    if (typeof parsed.client_id !== "string" || !parsed.client_id) return null;
    if (typeof parsed.client_secret !== "string" || !parsed.client_secret) return null;
    return {
      gateway_url: parsed.gateway_url,
      web_url: typeof parsed.web_url === "string" ? parsed.web_url : "",
      client_id: parsed.client_id,
      client_secret: parsed.client_secret,
    };
  } catch {
    return null;
  }
}

/**
 * Tracebase's settings page with the connection string in the fragment only:
 * browsers never send a fragment to a server, so the secret reaches
 * Tracebase's page and no log on the way (A11).
 */
export function tracebaseDeepLink(tracebaseWebUrl: string, connectionString: string): string {
  return `${tracebaseWebUrl.replace(/\/+$/, "")}/app/settings#conduit=${connectionString}`;
}
