"use client";

import { useRouter } from "next/navigation";
import { useState, useTransition } from "react";

import { useCan } from "@/components/app/WorkspaceProvider";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Spinner } from "@/components/ui/spinner";
import { aclLabel } from "@/lib/document-format";
import { setDocumentTeams } from "@/lib/knowledge-actions";

/**
 * Who can see a document (audit CPR-11): everyone in the workspace, or only
 * some teams. Admins change it; the document and every passage change in one
 * step, so search, answers and agents follow at once. Every team of the
 * workspace is offered; the list must include one of your own teams, so
 * nobody locks themselves out (the gateway refuses it otherwise).
 */
export function DocumentAclEditor({
  documentId,
  acl,
  teams,
  workspaceTeams = [],
}: {
  documentId: string;
  acl: string[];
  /** The caller's own teams. */
  teams: string[];
  /** Every team in the workspace (Settings → Groups). */
  workspaceTeams?: string[];
}) {
  const router = useRouter();
  const canEdit = useCan("admin");
  const [editing, setEditing] = useState(false);
  const [chosen, setChosen] = useState<string[]>(acl);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const [pending, startTransition] = useTransition();
  const options = [...new Set([...teams, ...workspaceTeams, ...acl])].sort();
  const lockedOut = chosen.length > 0 && !chosen.some((t) => teams.includes(t));

  if (!editing) {
    return (
      <div className="flex flex-wrap items-center gap-3">
        <p className="text-sm text-fg">{acl.length ? `Only ${aclLabel(acl)}` : "Everyone in the workspace"}</p>
        {canEdit && options.length > 0 ? (
          <Button
            size="sm"
            onClick={() => {
              setChosen(acl);
              setSaved(false);
              setEditing(true);
            }}
          >
            Change
          </Button>
        ) : null}
        {canEdit && options.length === 0 ? (
          <p className="text-xs text-muted">You are in no team yet, so there is no team to limit it to.</p>
        ) : null}
        <p role="status" className="text-xs text-muted empty:hidden">
          {saved ? "Saved. Search and agents follow the new list now." : ""}
        </p>
      </div>
    );
  }

  return (
    <form
      className="flex flex-col gap-3"
      onSubmit={(e) => {
        e.preventDefault();
        startTransition(async () => {
          const res = await setDocumentTeams(documentId, chosen);
          if (!res.ok) {
            setError(res.error);
            return;
          }
          setError(null);
          setSaved(true);
          setEditing(false);
          router.refresh();
        });
      }}
    >
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-1 text-13 text-muted">Visible to</legend>
        {options.map((team) => (
          <label key={team} htmlFor={`acl-${team}`} className="inline-flex items-center gap-2 text-sm text-fg">
            <Checkbox
              id={`acl-${team}`}
              checked={chosen.includes(team)}
              onCheckedChange={(on) => setChosen((prev) => (on ? [...prev, team] : prev.filter((t) => t !== team)))}
            />
            {team}
            {!teams.includes(team) ? <span className="text-xs text-dim">(not your team)</span> : null}
          </label>
        ))}
        <p className="text-xs text-muted">
          {chosen.length ? `Only ${aclLabel([...chosen].sort())} will see it.` : "None chosen: everyone in the workspace sees it."}
        </p>
        {lockedOut ? (
          <p className="text-xs text-danger">Include one of your own teams, or you would lose access to this document.</p>
        ) : null}
      </fieldset>
      <div className="flex flex-wrap items-center gap-2">
        <Button type="submit" variant="primary" size="sm" disabled={pending || lockedOut}>
          {pending ? <Spinner /> : null}
          Save
        </Button>
        <Button type="button" size="sm" variant="ghost" disabled={pending} onClick={() => setEditing(false)}>
          Cancel
        </Button>
        <p role="alert" className="text-xs text-danger empty:hidden">
          {error}
        </p>
      </div>
    </form>
  );
}
