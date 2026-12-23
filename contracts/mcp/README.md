# MCP contract fixtures

What a client sees from the gateway's MCP endpoint, one exchange per file:
a client-credentials token, `tools/list`, an allowed call, a refused call, a
held call, `get_call_status` in each state, `withdraw_call` (twice, since it is
idempotent), an unknown call id and a bad token. `manifest.json` lists the
scenarios and the gateway features they assume.

`gateway/internal/server/contract_test.go` makes these by driving a real
gateway against Postgres, and fails when what the gateway sends no longer
matches them. Ids, times, tokens, the tenant and the server URL are replaced
by fixed placeholders so the files are stable.

Tracebase's stand-in gateway serves copies of these files
(`api/tests/contracts/conduit-mcp` in the Tracebase repo), so Tracebase's tests
run against what Conduit really sends.

After an intended change to the wire format:

```sh
cd gateway
CONDUIT_CONTRACTS_UPDATE=1 go test ./internal/server -run TestMCPContract
```

Commit the changed files here, then run `scripts/sync-conduit-contracts.sh`
in Tracebase and commit there too; Tracebase's CI fails until the copies match.

Every file must stay valid JSON (checked in CI by `scripts/docs-lint.sh`):

```sh
# ci-check
for f in contracts/mcp/*.json; do python3 -m json.tool "$f" > /dev/null; done
```
