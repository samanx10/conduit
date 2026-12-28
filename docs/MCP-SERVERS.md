# Your MCP servers

Put Conduit in front of an MCP server and its tools work like the built-in ones: you
grant them to agents, high-risk calls wait for a person, and every call is in the audit
log. The agent talks to Conduit; Conduit talks to the server with a credential the agent
never sees.

## What works

Conduit supports **Streamable HTTP** with no authentication, a static header such as
`Authorization: Bearer <token>`, or OAuth sign-in. Use [`conduit init`](CLI.md#local-stdio-servers)
to bring local stdio servers through the CLI bridge. Servers using the older HTTP+SSE transport need to switch to Streamable HTTP.

## Connect one

In the dashboard, **Tools → Add server**. In a file, see
[Config as code](CONFIG-AS-CODE.md#mcp-servers). Over the API:

```bash
curl -X POST "$CONDUIT_API_URL/v1/upstreams" -H "Authorization: Bearer $CONDUIT_API_KEY" \
  -d '{"slug": "github", "url": "https://api.githubcopilot.com/mcp/",
       "auth": {"kind": "header", "header": "Authorization", "value": "Bearer ..."}}'
```

The short name (`slug`) starts each tool's name (`github__create_issue`) and can't change.

## Review

A new tool is **high risk**: every call waits for approval until someone reviews it and
marks it as running without asking, or leaves it held. What the server says about a tool
("read-only") is shown to the reviewer and decides nothing.

Conduit reads each server's tools again every 15 minutes. When a definition changes,
agents keep seeing the reviewed text and **every** call waits, even under an `allow`
policy, until someone reviews the new one. A tool that disappears from a complete listing
is refused; a listing that fails or is cut short removes nothing.

## When a call fails

| Code | Meaning | Did it run? |
| --- | --- | --- |
| `UPSTREAM_UNAVAILABLE` | Couldn't connect, or the server keeps failing and is being left alone | No |
| `UPSTREAM_AUTH` | The server refused Conduit's credential | No |
| `UPSTREAM_TIMEOUT` | Sent, no answer in time | Unknown |
| `UPSTREAM_PROTOCOL` | The answer was invalid, too large or of a kind Conduit doesn't support | Unknown |

Conduit never sends a call twice. An approved call whose outcome is unknown is recorded as
`execution_unknown`: check the server before asking again.

A tool that runs and reports its own error is passed on as the server sent it, marked
`_meta["conduit/upstream"]: true`.

## Limits

| | |
| --- | --- |
| Servers per workspace | 20 |
| Tools imported per server | 200 |
| Input schema, description | 64 KiB, 8 KiB; a tool over either is skipped with a reason |
| One result | 1 MiB; an approved call's stored result keeps 64 KiB (images and audio dropped first) |
| One call | 25 s |

## What the server is told

The tool's name, the arguments and `traceparent`. Never the agent's token, name or
workspace.

## Operators

Credentials need `CONDUIT_SECRETS_KEY`. Public addresses only, unless
`UPSTREAM_ALLOW_PRIVATE_CIDRS` opens internal ranges. All settings:
[Deployment](DEPLOYMENT.md).


## OAuth accounts

Choose **OAuth sign-in** when adding a protected Streamable HTTP server. On the server page, select **Connect account**. If the issuer needs manual registration, register the following callback URL, then enter the client ID and any client secret in Conduit.

```
<WEB_PUBLIC_URL>/oauth/upstream/callback
```

The gateway needs `CONDUIT_SECRETS_KEY` to store the credentials. In production use HTTPS for the web app, the MCP server and the issuer. Conduit discovers the issuer through the server's protected resource metadata, then uses its OAuth or OpenID metadata. The issuer needs PKCE S256. Automatic registration uses Dynamic Client Registration when the issuer offers it. [MCP authorization specification](https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization)

The account's access is shared with the workspace. Use a service account whose permissions match the tools you intend to grant. After sign-in, review and grant the imported tools as usual. If the grant is revoked or refresh fails, the gateway stops using the credential, marks the server as needing sign-in and queues a reconnect notice through the workspace's enabled channels. Open the server page to reconnect. Deleting the server removes the stored credentials and requests revocation when the issuer supports it.

OAuth connections and local runners are enrolled interactively. The workspace YAML export includes declarative HTTP servers and excludes these connections.
