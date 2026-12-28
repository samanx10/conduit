# Phase 11 leftovers

## C3. `conduit init` and `conduit mcp`

| Item | Why it is open |
| --- | --- |
| Manual pass with real Claude Code and Cursor | Not run. The clients are covered by their documented config shapes and by the MCP Python client over stdio. Record client, version and date here when done |
| Homebrew tap | Needs a second repository and a published release |
| macOS signing and notarisation | Needs a Developer ID. A release blocker if Gatekeeper refuses the binary. `curl` downloads (install.sh) carry no quarantine flag; browser downloads do |
| First published release | No `v*` tag yet, so `install.sh` has only run against a local archive |
| Windows | Paths and permissions are handled in code, nothing was run on Windows |
| Cursor docs check | `${env:NAME}` and `${userHome}` come from a search of cursor.com/docs/mcp, not a direct read of the page |


## C4 through C6

| Item | Verification |
| --- | --- |
| Real Slack installation and interactive buttons | The OAuth install, signed actions, confirm and reject payloads, identity linking and decision race use local Slack fixtures. A live workspace pass remains open. |
| OAuth issuer coverage | Local issuer fixtures exercise authorization, client registration, state replay, cross-user and cross-browser refusal, issuer validation, refresh serialization and revocation. A live provider pass remains open. Client ID Metadata Documents are a separate registration option and were not added here. |
| Local process lifetime | The end-to-end fixture verifies process cleanup on the development host. Windows and Linux release binaries are cross-built. A native Windows job-object run remains open. |
