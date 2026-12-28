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

1. It reads `.mcp.json` and `~/.claude.json`, `.cursor/mcp.json` and
   `~/.cursor/mcp.json`, and Claude Desktop's config.
2. It says which servers can move. It asks before moving them.
3. It opens your browser to approve the sign-in. Check that the code matches.
4. It connects each server to your workspace, makes an agent and grants it the tools. For stdio entries it launches the configured program locally to list its tools.
5. It checks that the agent can list the tools, then rewrites the client configs.

| State | Meaning |
| --- | --- |
| ready | Moves: Streamable HTTP with one static header or none |
| needs sign-in | Opens Tools to connect the OAuth account |
| runs on this machine | Moves a supported local stdio server through the bridge |
| loopback HTTP server stays on this machine | The remote gateway cannot reach this URL. The entry stays |
| not supported yet | SSE, more than one header, or a user or query in the URL. Stays |

Static HTTP credentials are expanded the way the original client does it and stored encrypted in Conduit. Rotate the old token afterward, because it still works directly. Local server environment values stay on your machine.

**Approval is the default.** Every tool waits for a person unless you let the ones the
server labels read-only run (the prompt, or `--trust-read-only-hints`). That label is the
server's own claim.

**Shared project files** (`.mcp.json`, `.cursor/mcp.json`) are only edited if you say
yes when asked. `--yes` leaves them alone.

Other flags: `--client claude-code|cursor|claude-desktop`, `--server NAME`,
`--profile NAME`.

Running it again reuses remote servers by URL, local servers by their client entry, and the agent by its name (`cli-<user>-<host>`). An empty plan writes nothing.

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


## Local stdio servers

`conduit init` can move supported stdio entries, including commands such as `npx` and `docker`. It reads the tool list locally before rewriting the client config. It leaves unreadable entries and stdio options it cannot preserve in place. Command, arguments, working directory and explicit environment values stay in the private `servers.json` file alongside the Conduit profile. Keep that file out of source control.

Open the MCP client on the machine that hosts the local server. The bridge reports tools as it starts and when the list changes. The gateway applies the usual review, grant and approval rules before dispatching anything back to the bridge. Programs on that machine can still reach the local server directly. This setup provides governance for calls that go through Conduit.

If the machine stops polling, pending calls stay pending until the machine reconnects or the calls expire. A call whose execution was already claimed can settle as `execution_unknown`. Check the local system before asking for that action again. `conduit init --undo` restores the client configuration. The workspace's registered servers, grants and profile remain available for the next setup.

When a remote server requires OAuth, `init` opens its Tools page for your sign-in and waits up to two minutes for the tool list. If sign-in is incomplete, the original client entry stays in place. Finish connecting in Tools, then rerun `conduit init`.
