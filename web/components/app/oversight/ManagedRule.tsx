"use client";

import { useRef, useState } from "react";

import { unmanagePolicy } from "@/app/app/approval-actions";
import { ManagedBadge, UnmanageDialog } from "@/components/app/governance/Managed";
import { useCan } from "@/components/app/WorkspaceProvider";
import { Button } from "@/components/ui/button";
import type { Managed } from "@/lib/config-as-code";

/**
 * The "Managed in code" badge of one approval rule, with "Stop managing in
 * code" for admins (never the demo, which can't be an admin).
 */
export function ManagedRule({ policyId, tool, managed }: { policyId: string; tool: string; managed: Managed }) {
  const canAdmin = useCan("admin");
  const [unmanaging, setUnmanaging] = useState(false);
  const badge = useRef<HTMLButtonElement>(null);
  const subject = `the ${tool} rule`;
  return (
    <>
      <ManagedBadge ref={badge} managed={managed} subject={subject}>
        {canAdmin ? (
          <Button type="button" variant="link" size="sm" onClick={() => setUnmanaging(true)}>
            Stop managing in code
          </Button>
        ) : null}
      </ManagedBadge>
      {canAdmin ? (
        <UnmanageDialog
          open={unmanaging}
          onClose={() => setUnmanaging(false)}
          subject={subject}
          action={unmanagePolicy}
          fields={{ policy_id: policyId }}
          returnFocus={badge}
        />
      ) : null}
    </>
  );
}
