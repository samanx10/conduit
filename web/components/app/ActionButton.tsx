"use client";

import { type ReactNode, useActionState } from "react";

import { Button } from "@/components/ui/button";
import type { FormAction } from "@/lib/action-state";

type Props = {
  action: FormAction;
  fields: Record<string, string>;
  label: string;
  pendingLabel: string;
  icon?: ReactNode;
  variant?: "primary" | "secondary" | "ghost" | "danger";
  size?: "sm" | "md";
};

/** A one-click server action (revoke a credential, remove a grant) with its pending and error states. */
export function ActionButton({ action, fields, label, pendingLabel, icon, variant = "secondary", size = "sm" }: Props) {
  const [state, formAction, pending] = useActionState(action, { error: null });
  return (
    <form action={formAction} className="flex flex-wrap items-center justify-end gap-3">
      {Object.entries(fields).map(([name, value]) => (
        <input key={name} type="hidden" name={name} value={value} />
      ))}
      <p role="alert" className="text-xs text-danger empty:hidden">
        {state.error}
      </p>
      <Button type="submit" variant={variant} size={size} disabled={pending}>
        {pending ? pendingLabel : label}
        {icon}
      </Button>
    </form>
  );
}
