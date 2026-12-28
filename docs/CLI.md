# Connect your MCP clients

`conduit init` takes the MCP servers already set up in Claude Code, Cursor and Claude
Desktop, puts them behind your Conduit workspace and points the clients at one entry.
Every call then goes through the gateway: grants, limits, approval for risky tools, and
the audit log.

For keeping a workspace in a file, see [CONFIG-AS-CODE.md](CONFIG-AS-CODE.md).

## Install

```bash
sh scripts/install.sh          # a release binary, checked against SHA256SUMS
# or, from a clone
cd gateway && go build -o conduit ./cmd/conduit
```

No release is published yet, so build from a clone for now. `init` writes the absolute
path of the binary it runs as into each client, so move it into place first.

## Set up

```bash
cd my-project                  # project and local servers are found from here
conduit init --url https://api.conduit.example --dry-run
conduit init --url https://api.conduit.example
```

1. It reads (never runs) `.mcp.json` and `~/.claude.json`, `.cursor/mcp.json` and
   `~/.cursor/mcp.json`, and Claude Desktop's config.
2. It says which servers can move. It asks before moving them.
3. It opens your browser to approve the sign-in. Check that the code matches.
4. It connects each server to your workspace, makes an agent and grants it the tools.
5. It checks that the agent can list the tools, then rewrites the client configs.

| State | Meaning |
| --- | --- |
| ready | Moves: Streamable HTTP with one static header or none |
| needs sign-in | OAuth server. Stays where it is |
| runs on this machine | Local (stdio) server, or a loopback address while the gateway is remote. Stays |
| not supported yet | SSE, more than one header, or a user or query in the URL. Stays |

**Credentials** move with the server: `${VAR}` is expanded the way that client does it
(you are asked for unset ones) and the value is stored encrypted in Conduit. Rotate the
old token afterwards, because it still works directly.

**Approval is the default.** Every tool waits for a person unless you let the ones the
server labels read-only run (the prompt, or `--trust-read-only-hints`). That label is the
server's own claim.

**Shared project files** (`.mcp.json`, `.cursor/mcp.json`) are only edited if you say
yes when asked. `--yes` leaves them alone.

Other flags: `--client claude-code|cursor|claude-desktop`, `--server NAME`,
`--profile NAME`.

Running it again is safe: servers are matched by URL, the agent by its name
(`cli-<user>-<host>`), and nothing is written when nothing is left to move.

## Undo

```bash
conduit init --undo
```

Restores the configs from the last run's backup, but only files that are still as `init`
left them. The servers, agent and grants stay in Conduit; remove them in the web app.
Backups hold your old config, credentials included, readable only by you
(`~/.config/conduit/backups`).

## Held calls

Clients start `conduit mcp`, a stdio server that forwards to the gateway. When a call
needs approval it waits up to 45 seconds (`--wait`, `0` turns it off). Approve in that
time and the client gets the real result. Otherwise the model gets the approval link and
can ask again later with `get_call_status`. Cancelling in the client doesn't withdraw
the call.

```bash
conduit status                 # is this machine's setup working?
conduit open CALL_ID           # open a held call in the browser
```

`status` also lists servers and waiting calls if `CONDUIT_API_KEY` holds a read key.

In a workspace with two or more admins, you can't approve calls of an agent you made:
another admin does, unless the workspace allows self-approval.

## What is stored on your machine

`~/.config/conduit/profiles.json` (or `$CONDUIT_CONFIG_DIR`), mode 0600: the gateway
URL and the agent's MCP key with its expiry. That key can call what the agent was
granted and can't approve anything. When it expires, run `conduit init` again.

The key `init` signs in with lasts 15 minutes and is never written to disk. It can
connect servers and make agents. It can't approve calls or change policies, settings,
members or API keys.
