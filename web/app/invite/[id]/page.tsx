import type { Metadata } from "next";
import Link from "next/link";
import { Suspense } from "react";

import { ActionButton } from "@/components/app/ActionButton";
import { AuthShell } from "@/components/auth/AuthShell";
import { ROLE_HINTS } from "@/lib/members";
import { product } from "@/lib/product";
import { requireUser } from "@/lib/session";
import { getInvitation } from "@/lib/workspace-db";

import { acceptInvite, declineInvite } from "./actions";

export const metadata: Metadata = {
  title: "Invitation",
  robots: { index: false },
};

/**
 * Where an invitation email lands. Signed out, it goes to sign in (or create
 * an account) and comes back. The invitation is shown only to the person it
 * was sent to.
 */
export default function InvitePage({ params }: PageProps<"/invite/[id]">) {
  return (
    <AuthShell>
      <Suspense fallback={<p className="text-sm text-muted">Loading…</p>}>
        <Invite params={params} />
      </Suspense>
    </AuthShell>
  );
}

async function Invite({ params }: Pick<PageProps<"/invite/[id]">, "params">) {
  const { id } = await params;
  const user = await requireUser(`/invite/${encodeURIComponent(id)}`);
  const invitation = await getInvitation(id);

  const forThem = invitation && user.email && invitation.email.toLowerCase() === user.email.toLowerCase();
  if (!invitation || !forThem) {
    return (
      <Notice title="This invitation isn't for this account">
        {user.isDemo ? (
          <>The demo sign-in can&apos;t join a workspace. Sign out and sign in with the invited email address.</>
        ) : (
          <>
            You&apos;re signed in as <span className="text-fg">{user.email}</span>. Sign in with the address the invitation
            was sent to, or ask whoever invited you to send it to this one.
          </>
        )}
      </Notice>
    );
  }
  if (invitation.status !== "pending" || invitation.expiresAt < new Date()) {
    const why = invitation.status === "accepted" ? "It has already been accepted." : invitation.status === "canceled" ? "It was withdrawn." : "It has expired.";
    return <Notice title={`This invitation to ${invitation.organizationName} is closed`}>{why} Ask an admin of the workspace for a new one.</Notice>;
  }
  if (!user.emailVerified) {
    return <Notice title="Confirm your email first">Open the confirmation link we sent to {user.email}, then come back to this page.</Notice>;
  }

  return (
    <>
      <p className="text-sm text-muted">Invitation</p>
      <h1 className="mt-2 text-xl font-semibold tracking-tight text-fg">Join {invitation.organizationName}</h1>
      <p className="mt-2 text-sm text-muted">
        {invitation.inviterName ?? "An admin"} invited you to this {product.name} {product.workspaceNoun} as{" "}
        {invitation.role === "admin" ? "an admin" : "a member"}. {ROLE_HINTS[invitation.role === "admin" ? "admin" : "member"]}
      </p>
      <div className="mt-8 flex flex-wrap items-center justify-start gap-3">
        <ActionButton action={acceptInvite} fields={{ invitation: invitation.id }} label="Accept and join" pendingLabel="Joining…" variant="primary" size="md" />
        <ActionButton action={declineInvite} fields={{ invitation: invitation.id }} label="Decline" pendingLabel="Declining…" variant="ghost" size="md" />
      </div>
    </>
  );
}

function Notice({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <>
      <h1 className="text-xl font-semibold tracking-tight text-fg">{title}</h1>
      <p className="mt-2 text-sm text-muted">{children}</p>
      <Link
        href="/app"
        className="mt-8 inline-flex h-11 items-center rounded-sm bg-accent px-4 text-sm font-medium text-on-accent transition-colors duration-150 hover:bg-fg"
      >
        Go to {product.name}
      </Link>
    </>
  );
}
