/**
 * One-off: turn every pre-organizations workspace (workspaceId on the user
 * row) into a Better Auth organization with the same id, owned by that user
 * (Phase 8 W1 item 2). The gateway's tenant ids and every row under them stay
 * as they are. Safe to run again: each user is migrated once, in its own
 * transaction. Users who sign in first are migrated on the spot anyway.
 *
 *   DATABASE_URL=postgres://conduit_web_login:...@host/conduit pnpm workspaces:migrate
 *
 * Run `pnpm auth:migrate` (organization tables) and `migrate -logins up`
 * (their grants) first.
 */
import { db } from "../lib/db.ts";
import { legacyWorkspaceUsers, migrateLegacyWorkspace } from "../lib/workspace-db.ts";

const users = await legacyWorkspaceUsers();
let migrated = 0;
for (const id of users) {
  if ((await migrateLegacyWorkspace(id)) === "migrated") migrated++;
}
console.log(`workspaces: ${migrated} of ${users.length} users moved to organizations`);
await db.end();
