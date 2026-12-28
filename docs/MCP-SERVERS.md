# Your MCP servers

Put Conduit in front of an MCP server and its tools work like the built-in ones: you
grant them to agents, high-risk calls wait for a person, and every call is in the audit
log. The agent talks to Conduit; Conduit talks to the server with a credential the agent
never sees.

## What works

Remote servers over **Streamable HTTP**, with no authentication or a static header such as
`Authorization: Bearer <token>`. Not yet: servers that need an OAuth sign-in, local
(stdio) servers such as `npx ...`, and the old HTTP+SSE transport.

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
