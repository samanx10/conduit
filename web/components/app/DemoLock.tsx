"use client";

import Link from "next/link";
import { type ReactNode, useId } from "react";

import { useWorkspace } from "@/components/app/WorkspaceProvider";
import { lockReason, type WorkspaceRole } from "@/lib/workspace-role";
import { cn } from "@/lib/utils";

/**
 * Wraps write controls that need `min` (default member). For a demo sign-in,
 * or a role below `min`, every form control inside is disabled (a disabled
 * <fieldset>, so buttons, inputs and selects all follow) and a short line says
 * why: the demo gets a link to sign up, a member is told which role it needs.
 * The gateway refuses the call either way; this only stops a click that
 * would fail (audit CUX-07).
 *
 *   <DemoLock min="admin"><Button>Create agent</Button></DemoLock>
 *
 * `children` can also be a function of `locked`, for controls that are not
 * form elements (links styled as buttons, menu items).
 * `hint={false}` hides the line when the page already explains it.
 */
export function DemoLock({
  min = "member",
  hint = true,
  className,
  children,
}: {
  min?: WorkspaceRole;
  hint?: boolean;
  className?: string;
  children: ReactNode | ((locked: boolean) => ReactNode);
}) {
  const workspace = useWorkspace();
  const reason = lockReason(workspace, min);
  const hintId = useId();
  const locked = reason !== null;
  const content = typeof children === "function" ? children(locked) : children;
  if (!locked) return <>{content}</>;
  return (
    <div className={cn("inline-flex flex-col items-start gap-1", className)}>
      <fieldset disabled aria-describedby={hint ? hintId : undefined} className="contents">
        {content}
      </fieldset>
      {hint ? (
        <p id={hintId} className="text-xs text-muted">
          {reason.message}
          {reason.kind === "demo" ? (
            <>
              {" "}
              <Link href="/signup" className="text-accent underline-offset-4 hover:underline">
                Create a free workspace
              </Link>
            </>
          ) : null}
        </p>
      ) : (
        <span id={hintId} className="sr-only">
          {reason.message}
        </span>
      )}
    </div>
  );
}
