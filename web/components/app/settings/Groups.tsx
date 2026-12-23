import { DemoLock } from "@/components/app/DemoLock";
import { Section } from "@/components/app/PageParts";
import { AddToGroupForm, CreateGroupForm, DeleteGroupButton, GroupMemberChip } from "@/components/app/settings/MemberControls";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { listGroups, listMembers } from "@/lib/workspace-db";
import { roleAtLeast } from "@/lib/workspace-role";

/**
 * Settings → Groups (Phase 8 W1 item 3, assumption A5). A group is a Better
 * Auth team; its slug goes into the token's `groups` claim, and a document
 * restricted to that slug is visible only to people (and agents) in it.
 */
export async function GroupsSection({ user }: { user: WorkspaceUser }) {
  if (user.isDemo) return null;
  const [groups, members] = await Promise.all([listGroups(user.workspaceId), listMembers(user.workspaceId)]);
  const byUser = new Map(members.map((m) => [m.userId, m]));
  const isAdmin = roleAtLeast(user.workspaceRole, "admin");

  return (
    <Section
      title="Groups"
      description="Limit who can see a document: upload it as visible to a group, and only that group's people and agents find it."
    >
      <div className="flex flex-col gap-6">
        <DemoLock min="admin" className="w-full">
          <CreateGroupForm />
        </DemoLock>
        {groups.length === 0 ? (
          <p className="text-sm text-muted">No groups yet. Without groups, every document is visible to everyone in the workspace.</p>
        ) : (
          <ul className="flex flex-col divide-y divide-line border-y border-line">
            {groups.map((g) => {
              const inGroup = g.memberIds.map((id) => byUser.get(id)).filter((m) => m !== undefined);
              const candidates = members
                .filter((m) => !g.memberIds.includes(m.userId))
                .map((m) => ({ memberId: m.memberId, label: m.name ? `${m.name} (${m.email})` : m.email }));
              return (
                <li key={g.id} className="flex flex-col gap-3 py-4">
                  <div className="flex flex-wrap items-start justify-between gap-2">
                    <div>
                      <h3 className="text-sm font-medium text-fg">{g.name}</h3>
                      <p className="text-xs text-muted">
                        Slug <span className="font-mono">{g.slug}</span> · {inGroup.length} {inGroup.length === 1 ? "person" : "people"}
                      </p>
                    </div>
                    {isAdmin ? <DeleteGroupButton groupId={g.id} name={g.name} /> : null}
                  </div>
                  {inGroup.length > 0 ? (
                    <div className="flex flex-wrap gap-1.5" aria-label={`People in ${g.name}`}>
                      {inGroup.map((m) =>
                        isAdmin ? (
                          <GroupMemberChip key={m.userId} groupId={g.id} groupName={g.name} memberId={m.memberId} label={m.name || m.email} />
                        ) : (
                          <span key={m.userId} className="inline-flex h-6 items-center rounded-xs border border-line-strong px-2 text-xs text-fg">
                            {m.name || m.email}
                          </span>
                        ),
                      )}
                    </div>
                  ) : (
                    <p className="text-xs text-muted">Nobody yet.</p>
                  )}
                  {isAdmin ? <AddToGroupForm groupId={g.id} groupName={g.name} candidates={candidates} /> : null}
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </Section>
  );
}
