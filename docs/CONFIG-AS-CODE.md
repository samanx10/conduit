# Config as code

Keep a workspace's agents and approval policies in a file in your own repository,
review changes to them in pull requests, and apply them from CI. The dashboard keeps
working: what a file manages says so, and an edit made in the dashboard shows as drift
until the next apply puts the file's values back. Design and trade-offs:
[ADR-011](adr/011-config-as-code.md).

```
 conduit.yaml (your repo)                                  Conduit gateway
 ┌──────────────────────┐   conduit plan    ┌─────────────────────────────────────────┐
 │ version: 1           │ ───── JSON ─────> │ POST /v1/config/plan                    │
 │ agents:              │    manifest       │   same checks as the dashboard          │
 │   triage-bot: ...    │                   │   -> what would change, and a plan_id   │
 │ policies:            │   conduit apply   │ POST /v1/config/apply  (If-Match)       │
 │   - tool: ...        │ ───────────────>  │   one transaction, admin log, secrets   │
 └──────────────────────┘                   │   shown once                            │
            ^               conduit export  │ GET /v1/config/export                   │
            └────────────── YAML <───────── │   the workspace as a file, no secrets   │
                                            └─────────────────────────────────────────┘
```

The CLI reads YAML (or JSON), resolves file references and sends one JSON manifest. The
gateway never parses YAML and decides everything: what is valid, what changes, and how.
The CLI prints the gateway's plan and applies exactly that plan.

## Install the CLI

Build it with Go 1.27 or later, at the commit your gateway runs (on a VPS, the sha in
its `IMAGE_TAG=sha-<sha>`), so the CLI and the gateway read files the same way:

```bash
go install github.com/samanx10/conduit/gateway/cmd/conduit@<full commit sha>
conduit version                      # the module version and commit it was built from
# or, from a clone:
cd gateway && go build -o conduit ./cmd/conduit
```

`@main` works too for a quick try on a laptop. `go install` checks what it downloads
against the Go checksum database. In CI, pin a full commit sha (see [In CI](#in-ci)).

To connect Claude Code, Cursor or Claude Desktop with the same binary, see [CLI.md](CLI.md).

Release binaries come later: once a `v*` tag is pushed, `release.yml` attaches
`conduit_<os>_<arch>.tar.gz` (Linux and macOS, amd64 and arm64),
`conduit_windows_<arch>.zip` and a `SHA256SUMS` file to that GitHub release. No release
is published yet; after the first one:

```bash
curl -fsSL https://github.com/samanx10/conduit/releases/latest/download/conduit_linux_amd64.tar.gz | tar -xz conduit
sudo mv conduit /usr/local/bin/
```

## Connect it to a workspace

The CLI talks to the gateway (not the web app) with a workspace API key, made in
**Settings → API keys**:

| Variable | What |
| --- | --- |
| `CONDUIT_API_URL` | The gateway, for example `https://api.conduit.example` or `http://localhost:8001` |
| `CONDUIT_API_KEY` | An API key. `read` is enough for `plan` and `export`; `apply` needs `admin` |

`--url` and `--key` override them. Prefer the variables: a key on the command line ends
up in shell history and process lists. A key never does more than the person who made it
can do now, so an admin key made by someone who is later demoted stops being able to
apply. The demo workspace is read-only: plan and export work, apply is refused.

## The file

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/samanx10/conduit/main/schemas/conduit.schema.json
version: 1

agents:
  docs-reader:
    name: Docs reader
    description: Answers questions from the handbook and quotes the passages it used.
    preset: knowledge-reader
    mcp_key: {days: 90, name: Claude Code}

  triage-bot:
    name: Triage bot
    description_file: ./descriptions/triage-bot.md
    grants: [search_documents, get_passage, lookup_user]
    groups: [it]
    sample_people: true

policies:
  - tool: reset_password
    mode: hold
    ttl_seconds: 900
    require_distinct_from_creator: true
  - tool: lookup_user
    agent: triage-bot
    mode: allow
```

A complete example is [examples/config/conduit.yaml](../examples/config/conduit.yaml).
The first line points editors with the YAML language server (VS Code's YAML extension,
JetBrains IDEs, Neovim) at [schemas/conduit.schema.json](../schemas/conduit.schema.json),
so they complete field names and show what each one means as you type.

**Agents** are a mapping by key. The key (`triage-bot`: lowercase letters, digits and
dashes, up to 63) is how the next apply finds the agent again, so renaming a key makes a
new agent; rename with `name` instead.

| Field | | What it does |
| --- | --- | --- |
| `name` | optional | Shown in the dashboard and the audit log. Defaults to the key. 1 to 80 characters, one line |
| `description` | optional | At most 500 characters |
| `description_file` | optional | Read the description from a file, relative to this file and inside its directory. Not with `description` |
| `grants` | required unless `preset` | The exact set of tools the agent may call. A tool left out is taken away on apply; `[]` grants nothing |
| `preset` | optional | Fills `grants` when `grants` is not set: `knowledge-reader`, `support-triage`, `helpdesk-with-approval`, `tracebase`, `custom` (`GET /v1/presets`) |
| `groups` | optional | Groups the agent belongs to, for documents restricted to teams. At most 20. Defaults to none |
| `sample_people` | create only | Also add the sample company's people if the workspace has none |
| `mcp_key` | create only | Also make an MCP key: `{days: 1-365, name: ...}`, or `{}` for the defaults (the gateway's `MCP_KEY_TTL`, 90 days unless set) |
| `adopt` | optional | The id of the dashboard agent this key takes over, for agents that share a name (below). Export writes it for those |

`sample_people` and `mcp_key` only act when the agent is created. When a file adopts an
agent the dashboard made, the plan says they are ignored; rotate secrets and make MCP
keys of existing agents in the dashboard.

**Policies** are a list. Each is for one tool, for every agent or for one (`agent`: a key in
this file, or an agent already managed in code). A tool and agent pair appears once.

| Field | | What it does |
| --- | --- | --- |
| `tool` | required | The tool, like `reset_password`. System tools (`get_call_status`, `withdraw_call`) can't have one |
| `agent` | optional | An agent key. Leave it out for every agent |
| `mode` | required | `allow` runs without asking, `hold` waits in Approvals, `deny` refuses |
| `ttl_seconds` | `hold` only | How long a held call waits for a decision: 60 to 2592000 (30 days) |
| `require_distinct_from_creator` | `hold` only | The approver can't be the person who created the agent |

Limits match the gateway's: 1 MiB, 100 agents, 500 policies. An unknown field anywhere is
an error with its line and the nearest known name (`grnats`: "Did you mean grants?"), so a
typo can't silently do nothing. JSON files work too (`-f conduit.json`), with the same
checks and line numbers.

Leaving `policies` out of the file means "no policies", the same as `policies: []`: with
`--prune`, the policies the file used to manage are removed.

## Commands

```bash
conduit validate                     # check the file; no network
conduit plan                         # what apply would change
conduit apply                        # show the plan, ask, apply it
conduit export -o conduit.yaml       # the workspace as a file
conduit server set-credential NAME   # give an MCP server its credential (below)
conduit version
```

| Flag | Commands | What it does |
| --- | --- | --- |
| `-f`, `--file FILE` | validate, plan, apply | The file. Default `conduit.yaml` in the current directory |
| `--prune` | plan, apply | Also remove what the file manages but no longer lists (agents are revoked, policies deleted) |
| `--yes` | apply | Apply without asking. Required when stdin is not a terminal |
| `--credentials-out FILE` | apply | Write new agents' credentials to `FILE` (JSON, mode 0600) instead of printing them |
| `--detailed-exitcode` | plan | Exit 3 when there are changes, 0 when there are none |
| `--json` | validate, plan, apply, export | Print JSON: the manifest (validate), the gateway's response (plan, apply, export) |
| `-o`, `--output FILE` | export | Where to write. Default `conduit.yaml`; `-` for stdout |
| `--force` | export | Overwrite `FILE` if it exists |
| `--url`, `--key` | plan, apply, export | Override `CONDUIT_API_URL`, `CONDUIT_API_KEY` |
| `--source-repo`, `--source-commit`, `--no-source` | validate, plan, apply | Override or leave out the recorded source (below) |

| Exit code | Meaning |
| --- | --- |
| 0 | Done, or nothing to change |
| 1 | An error: the gateway refused (key, role, a stale plan, an ambiguous adopt), could not be reached, or apply was cancelled |
| 2 | Bad usage or an invalid file, found by the CLI or by the gateway, or an apply refused before it changed anything because new agents' secrets would be lost or land in a log (below) |
| 3 | `plan --detailed-exitcode` found changes |

Output is plain text, colored only on a terminal (and never with `NO_COLOR` set or
`TERM=dumb`). Problems go to stderr as `conduit.yaml:12:7: agents.triage-bot.grants[2]:
No tool named "serch_documents".`, which editors and CI annotators link to the line.

**Source.** Every apply records where the file came from on what it manages: repository
(`github.com/acme/agents`, from `remote.origin.url` with any user, password or token
removed), the file's path in it, the commit and whether the file's directory had
uncommitted changes. In GitHub Actions it comes from `GITHUB_REPOSITORY` and `GITHUB_SHA`.
The dashboard shows it on the "Managed in code" badge. A new commit with the same content
plans as no changes. The repository and path also say which file a resource belongs to,
for `--prune` (below).

### Reading a plan

```
Conduit will make these changes (+ create, ~ update, < adopt, - delete):

  + agent   triage-bot
            name    "Triage bot"
            grants  [get_passage, lookup_user, search_documents]
            groups  [it]
            # Creates the agent with a new client secret. The apply output shows it once.

  ~ agent   helpdesk
            grants  [get_passage, search_documents] -> [get_passage, reset_password, search_documents]  (+reset_password)
            # Changed in the dashboard since the last apply: grants. This apply puts back the file's values.

  < agent   billing-bot  (from the dashboard)
            # Adopts "Billing Bot", made in the dashboard. From now on this file manages it.

  - policy  lookup_user@old-bot
            # Not in the file, so prune removes it: the tool's risk decides again.

Plan: 1 to create, 1 to update, 1 to adopt, 1 to delete. 4 unchanged.
```

Only fields that change are listed; unchanged resources are only counted. The `#` lines
are the gateway's notes.

### Applying

`conduit apply` asks for the plan, prints it and, on a terminal, asks
`Apply 3 changes to workspace acme? [y/N]`. Anything but `y` or `yes` cancels. Off a
terminal (CI, a pipe, `< /dev/null`) it refuses unless `--yes` is given. Before it asks,
it stops if the key can't apply (a read key sees the plan, then `this API key's role is
demo, so it can plan but not apply`), or if the apply creates agents and their secrets
would be lost or leak (see [Credentials](#credentials)).

The apply is pinned to the plan you saw: it sends `If-Match: <plan_id>`, and if anything
in the workspace moved in between (someone edited an agent in the dashboard, another
apply ran), nothing is applied, the new plan is printed and the command exits 1. Run it
again after reading the new plan.

Everything in one apply happens in one database transaction: it all applies or none of
it does. The admin log gets the same per-agent and per-policy events a dashboard edit
writes, plus one `config.apply` event with the counts, each changed resource (kind, key,
id and action, so you can tell when a file adopted an agent), the source and the plan
id. An apply with nothing to change does not call the gateway's apply at all (a read key
is enough) and writes nothing. While an apply runs, only the agents and policies it
changes are locked; every other agent keeps serving tokens and calls.

## MCP servers

A file can also connect the workspace's [MCP servers](MCP-SERVERS.md) and grant their
tools ([full example](../examples/config/mcp-servers.yaml)):

```yaml
version: 1
servers:
  github:
    url: https://api.githubcopilot.com/mcp/
    auth: {kind: header, header: Authorization}
    read_only: [search_code, get_issue] # the server's own names; the rest wait for approval
agents:
  coder:
    grants: [search_documents, github__search_code, github__create_issue]
```

The file never holds a credential. The first `conduit apply` connects the server and
stops; give it its value, then apply again:

```bash
conduit apply
conduit server set-credential github                       # asks, without echoing
conduit server set-credential github --from-env GH_HEADER  # CI
conduit apply
```

The value is the header's whole value, usually `Bearer <token>`. A server that needs no
credential takes one `apply`, which connects it, reads its tools and applies the rest.

- `plan` accepts tool names of a server whose tools haven't been read yet, and lists it
  under `pending_servers`. `apply` refuses grants or policies on them (409 `sync_first`).
- `read_only` reviews a tool nobody has looked at yet. A tool whose definition **changed**
  stays held, whatever the file says, until someone looks at it in the dashboard:
  otherwise every apply on merge would approve it unseen. Leave `read_only` out to manage
  reviews only in the dashboard.
- Moving a server to another origin removes its stored credential.
- `--prune` removes a server the file managed and no longer lists, with its tools, their
  grants and their policies.

## Start from the workspace you have

You don't need to rewrite what people made in the dashboard:

```bash
conduit export -o conduit.yaml        # or Settings → Config as code → Export as YAML
conduit plan                          # only "adopt" (and no change), never create or update
conduit apply                         # the file now manages them
git add conduit.yaml && git commit -m "chore: manage Conduit agents in code"
```

Export writes every agent that is not revoked and every policy, with keys made from
agent names (`Triage bot` is `triage-bot`; a second one is `triage-bot-2`). It never
contains secrets. It refuses to overwrite a file unless you pass `--force`. Agents made
in the dashboard plan as adopt; a managed agent or policy someone changed in the dashboard
since the last apply also plans as adopt ("Takes the changes made here (description)
into the file. Nothing on the agent changes."), so the export keeps the dashboard's
values. Dashboard agents that share a name can't be told apart by name, so the export
writes `adopt: <id>` on each of them, and each key adopts the agent it was exported
from:

```yaml
agents:
  triage-bot:
    adopt: 3f2b8c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f
    name: Triage bot
    grants: [search_documents]

  triage-bot-2:
    adopt: 7c9d0e1f-2a3b-4c5d-8e6f-7a8b9c0d1e2f
    name: Triage bot
    grants: []
```

## Adopt and prune

A file agent is matched to the agent the file already manages with that key. If there is
none, a dashboard agent (not managed, not revoked) whose name equals the file's `name`
(or the key, without one) is **adopted**: it becomes managed, keeps its id, secret, MCP
keys and history, and only fields that differ change. If two dashboard agents have that
name, the plan refuses (409 `ambiguous_adopt`, naming their ids) rather than guess: add
`adopt: <id>` to the file's agent with the one it takes over, or rename all but one in
the dashboard. Otherwise the agent is created. Policies match on tool and agent, and a
dashboard policy there is adopted the same way.

`adopt: <id>` names the dashboard agent a key takes over, whatever its name; the file's
`name` is then applied to it like any other field. The agent must be in this workspace,
not revoked and not managed in code yet (the plan refuses anything else as 400
`invalid_manifest` with an `invalid_adopt` problem at `agents.<key>.adopt`), and the key
must not manage another agent already. An agent that `adopt` names is never adopted by
name by another key. Once the key manages that agent, `adopt` changes nothing (the
plan's change notes it) and you can remove it or leave it. It is not part of the
agent's settings, so it never shows as drift. That holds after the agent is revoked too:
if someone revokes an agent its key adopted, the key is like any revoked key the file
still lists (below), and the plan notes that `adopt` names the revoked agent.

Nothing is removed unless you ask. Without `--prune`, an agent or policy this file
manages but no longer lists stays as it is, and the plan warns. With `--prune`, those
agents are **revoked** (their secret, tokens and MCP keys stop working at once) and those
policies are deleted.

Prune only touches what **this file** manages: resources last applied from the same
repository and path (the [source](#commands); the commit doesn't matter). So several
files can manage one workspace, say one per team, and one team's `--prune` never revokes
another team's agents: the plan lists those as "Managed by another file, so prune leaves
them alone". A resource applied with `--no-source` belongs to other applies without one.
Prune never touches what the dashboard made and no file manages. Two files that list the
same key both apply to it; whichever last changes it owns it from then on, and the plan
says so ("Applied from github.com/acme/team-a conduit.yaml until now").

A revoked agent is gone for config as code. If someone revokes a managed agent in the
dashboard and the file still lists it, the next plan says "An agent with this key was
revoked here on 2026-12-20. This creates a new one", warns, and apply creates it with new
credentials. To keep it revoked, remove it from the file too; the dashboard's Revoke
dialog says the same for agents a file manages. This is the same when the file's agent
has `adopt` naming the revoked agent: the key gets a new agent, never another dashboard
agent with the same name.

## Dashboard edits and drift

Dashboard edits to a managed agent or policy stay allowed. The resource carries a
"Managed in code" badge with its key, repository, path and commit; after an edit it also
says "Changed here since the last apply: grants, groups. The next apply puts back the
file's values." The API shows the same on agents and policies:

```json
"managed": {"key": "triage-bot", "source": {"repo": "github.com/acme/agents", "path": "conduit.yaml", "commit": "4f2c1ab"}, "applied_at": "2026-12-27T10:00:00Z", "drift": ["grants"]}
```

A file may name groups the workspace hasn't created in Settings → Groups. The dashboard's
edit dialog keeps an agent's current groups as they are and only checks the groups you
add, so such an agent can still be renamed there.

`plan` shows drift as an update with a note, and `plan --detailed-exitcode` exits 3, so a
scheduled CI job can catch it. To keep a dashboard change, copy it into the file. To hand
a resource back to the dashboard for good, an admin uses **Stop managing in code** (or
`DELETE /v1/agents/{id}/managed`, `DELETE /v1/policies/{id}/managed`); remove it from the
file too, or the next apply adopts it again.

## Credentials

An agent's client secret and MCP key exist in exactly one place: the response of the
apply that created it. They are never in a plan, an export, the gateway's logs or the
admin log.

- On a terminal, `conduit apply` prints them once, to stderr, in a block (`--json`: in
  the response on stdout).
- `--credentials-out FILE` writes them to `FILE` instead (JSON by agent key: `agent_id`,
  `client_id`, `client_secret`, `mcp_key`, and the ready connect snippets), readable by you
  only, and prints nothing secret. Before applying, the CLI writes and removes a file in
  that directory to check it can, and refuses a `FILE` that already exists when the apply
  creates agents: it may hold an earlier apply's secrets, which are never shown again. If
  writing still fails after the apply, the credentials are printed on a terminal; off
  one, they are not, and you rotate the secrets instead.
- Off a terminal (any CI, a pipe, a redirect) and without `--credentials-out`, an apply
  that creates agents is refused before it changes anything (exit 2): the secrets would
  end up in a log that outlives the job. Applies that create no agent are not affected.

For Tracebase, the snippets include `connection_string`, the one value Tracebase's
Settings → Conduit takes: paste the `tracebase` agent's there, then delete the file.
Tracebase's own file can then use the tools that agent is granted
(`conduit__search_documents`); see Tracebase's guide, "With Conduit".

Lost a secret? **Rotate secret** in the agent's menu on the Agents page makes a new one and keeps the agent, its id and its grants.

## In CI

[examples/config/github-actions.yml](../examples/config/github-actions.yml) is a complete
workflow: on a pull request it runs `conduit plan` and posts the plan as the job summary;
on a push to `main` it runs `conduit apply --yes` in a protected environment, writes new
agents' credentials to a file under `$RUNNER_TEMP`, stores them as Actions secrets when a
token for that is configured (masked first), and deletes the file. A failed plan or apply
fails the job and says why in the summary. Give the plan job a read key and only the
apply job an admin key.

It needs no release: it builds the CLI with `go install` at `CONDUIT_CLI_COMMIT`, which
you set to the full commit sha of the gateway you apply to (the job stops with an error
until you do). `actions/setup-go` takes the Go version from that commit's
`gateway/go.mod`. The apply job runs the CLI with your admin key, so change the pin in a
reviewed change, never by following a branch. Once releases are published, the comment
at the top of the file shows how to install a release binary instead, checked against
the release's `SHA256SUMS`.

The apply on merge is pinned to the plan it computes itself, not to the one a reviewer
read on the pull request: a dashboard edit made between the two is put back by the
apply. The plan job's summary and the apply's summary both show what happened.

A drift check on a schedule is one line: `conduit plan --detailed-exitcode` (exit 3 means
the workspace no longer matches the file).

## What is not managed in code yet

MCP servers (without their credentials), agents (name, description, grants, groups) and
approval policies. Not yet: documents and
their access groups, notification channels, audit retention, model keys, embedding
spaces, members and groups, API keys, agent secret rotation and MCP keys of agents that
already exist. Manage those in the dashboard; a file never touches them.

## The API

The CLI is a thin client; anything that can send JSON can do the same.

| Route | Role | What |
| --- | --- | --- |
| `POST /v1/config/plan[?prune=true]` | any member, the demo, read keys | Manifest in, plan out |
| `POST /v1/config/apply[?prune=true]` | admin | Manifest in, plan with `"applied": true`, ids and `credentials` out. `If-Match: <plan_id>` refuses a stale plan (409 `plan_stale`, with the fresh plan) |
| `GET /v1/config/export` | any member, the demo, read keys | The workspace as a manifest. Members and the demo get it without `servers`, whose URLs can hold a key |
| `DELETE /v1/agents/{id}/managed`, `DELETE /v1/policies/{id}/managed`, `DELETE /v1/upstreams/{id}/managed` | admin | Stop managing in code |

The manifest is the file's shape with `description_file` resolved, plus `source`. Errors
are `{"code", "detail", "path"}`; an invalid manifest is 400 `invalid_manifest` with its
problems under `errors`: the first 50, then one `too_many_problems` item that counts the
rest. A key that appears twice in one JSON object is `duplicate_field` (JSON readers keep
the last one silently, so a reviewer could read the other).

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `set CONDUIT_API_URL` / `set CONDUIT_API_KEY` (exit 2) | Not configured | Export both, or pass `--url` and `--key` |
| `the gateway refused the API key (401)` | A wrong, expired or revoked key | Make a new key in Settings → API keys |
| `Applying needs an admin API key` (exit 1) | A read or write key, or the key's creator is no longer an admin | Use an admin key for apply; read keys are for plan and export |
| `this gateway has no config-as-code routes (404)` | The URL is the web app, or an older gateway | Point `CONDUIT_API_URL` at the gateway (it serves `/readyz`), Phase 10 or later |
| `stdin is not a terminal, so apply can't ask` (exit 2) | Apply in a script or CI | Review with `conduit plan`, then `conduit apply --yes` |
| `this apply creates 2 agents, whose secrets are shown only once, and stderr is not a terminal` (exit 2) | Apply off a terminal without `--credentials-out` | Pass `--credentials-out FILE` (CI: a path under `$RUNNER_TEMP`) |
| `--credentials-out FILE already exists` (exit 2) | An earlier apply's credentials are still there | Move them to a secret store and delete the file, or use another name |
| `Managed by another file, so prune leaves them alone` | Another repository or path applied those last | Prune them from that file, or list them in this one |
| A plan creates an agent the file has had all along | Someone revoked it in the dashboard | Remove it from the file to keep it revoked, or apply to make a new one |
| `the workspace changed since this plan was made` (exit 1) | Someone edited a managed resource, or another apply ran, between plan and apply | Read the new plan it printed and run apply again |
| `ambiguous_adopt` (exit 1) | Two dashboard agents have the file agent's name | Add `adopt: <id>` (one of the ids it names) to the file's agent, or rename all but one in the dashboard |
| `invalid_adopt` (exit 2) | `adopt` names an agent that is revoked (and this key didn't manage it), already managed in code or not in this workspace, or the key already manages another agent | Remove `adopt` (the agent is created or matched by name), or fix the id |
| `No tool named "..."` (exit 2) | A typo, or a tool this gateway doesn't have | Fix the name; `GET /v1/tools` lists them |
| `Agent x is not in the file, so prune revokes it` (exit 2) | A policy names an agent that `--prune` would revoke | Remove the policy too, or put the agent back |
| `points outside this file's directory` (exit 2) | `description_file` uses `..`, an absolute path or a symlink out of the directory | Keep referenced files next to the config file or below it |
| `exported something this CLI doesn't know` | The gateway is newer than the CLI | Update the CLI, so export doesn't drop fields |
| A plan shows `update` right after an apply | Someone changed the resource in the dashboard (drift) | Apply to put the file's values back, or copy the change into the file |
