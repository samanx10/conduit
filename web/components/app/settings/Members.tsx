import { Section } from "@/components/app/PageParts";
import { DemoLock } from "@/components/app/DemoLock";
import {
  InvitationActions,
  InviteForm,
  RemoveMemberButton,
  RoleSelect,
  TransferOwnershipButton,
} from "@/components/app/settings/MemberControls";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Badge } from "@/components/ui/badge";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { expiresIn, removalRefusal, ROLE_HINTS, ROLE_LABELS, roleChangeRefusal, transferRefusal } from "@/lib/members";
import { listInvitations, listMembers } from "@/lib/workspace-db";
import { roleAtLeast } from "@/lib/workspace-role";

/**
 * Settings → People (Phase 8 W1 item 3): who is in the workspace, with what
 * role, and who has been invited. Admins invite, change roles and remove;
 * the owner also hands ownership on. Everyone can leave, except the owner.
 */
export async function MembersSection({ user }: { user: WorkspaceUser }) {
  if (user.isDemo) {
    return (
      <Section title="People" description="Who can sign in to this workspace and what they can do.">
        <p className="text-sm text-muted">The demo workspace is shared by every visitor, so it has no member list.</p>
      </Section>
    );
  }
  const [members, invitations] = await Promise.all([listMembers(user.workspaceId), listInvitations(user.workspaceId)]);
  const me = { userId: user.id, role: user.workspaceRole };
  const isAdmin = roleAtLeast(user.workspaceRole, "admin");

  return (
    <Section
      title="People"
      description="Members read everything, upload and ask. Admins also manage agents, grants, keys and people, and approve held calls."
      aside={
        <dl className="grid gap-2 text-xs text-muted">
          {(["owner", "admin", "member"] as const).map((r) => (
            <div key={r}>
              <dt className="inline text-fg">{ROLE_LABELS[r]}. </dt>
              <dd className="inline">{ROLE_HINTS[r]}</dd>
            </div>
          ))}
        </dl>
      }
    >
      <div className="flex flex-col gap-8">
        <DemoLock min="admin" className="w-full">
          <InviteForm />
        </DemoLock>

        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>Person</TableHead>
              <TableHead>Role</TableHead>
              <TableHead>Joined</TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {members.map((m) => {
              const self = m.userId === user.id;
              const label = m.name || m.email;
              const canChangeRole = m.role !== "owner" && !roleChangeRefusal(me, m, m.role === "admin" ? "member" : "admin");
              const canRemove = !removalRefusal(me, m);
              const canTransfer = !transferRefusal(me, m);
              return (
                <TableRow key={m.memberId} className="align-top">
                  <TableCell>
                    <span className="block text-fg">
                      {label}
                      {self ? <span className="text-muted"> (you)</span> : null}
                    </span>
                    {m.name ? <span className="block text-xs text-muted">{m.email}</span> : null}
                  </TableCell>
                  <TableCell>
                    {canChangeRole ? (
                      <RoleSelect memberId={m.memberId} role={m.role === "admin" ? "admin" : "member"} name={label} />
                    ) : (
                      <Badge>{ROLE_LABELS[m.role]}</Badge>
                    )}
                  </TableCell>
                  <TableCell className="font-mono text-xs text-muted">{m.joinedAt.toISOString().slice(0, 10)}</TableCell>
                  <TableCell>
                    <div className="flex flex-wrap items-start justify-end gap-1">
                      {canTransfer ? <TransferOwnershipButton memberId={m.memberId} name={label} email={m.email} /> : null}
                      {canRemove ? <RemoveMemberButton memberId={m.memberId} name={label} self={self} /> : null}
                    </div>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>

        {invitations.length > 0 ? (
          <div>
            <h3 className="text-sm font-medium text-fg">Invited</h3>
            <p className="mt-1 text-sm text-muted">They join when they accept the email. Links work for 7 days.</p>
            <Table className="mt-3">
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>Email</TableHead>
                  <TableHead>Role</TableHead>
                  <TableHead>Invited by</TableHead>
                  <TableHead>Expires</TableHead>
                  {isAdmin ? (
                    <TableHead>
                      <span className="sr-only">Actions</span>
                    </TableHead>
                  ) : null}
                </TableRow>
              </TableHeader>
              <TableBody>
                {invitations.map((i) => (
                  <TableRow key={i.id}>
                    <TableCell className="text-fg">{i.email}</TableCell>
                    <TableCell>
                      <Badge>{ROLE_LABELS[i.role]}</Badge>
                    </TableCell>
                    <TableCell className="text-muted">{i.inviterName ?? "—"}</TableCell>
                    <TableCell className="text-muted">{expiresIn(i.expiresAt)}</TableCell>
                    {isAdmin ? (
                      <TableCell>
                        <InvitationActions id={i.id} email={i.email} />
                      </TableCell>
                    ) : null}
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        ) : null}
      </div>
    </Section>
  );
}
