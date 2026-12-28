"use client";

import { useId } from "react";

import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import type { AuthKind } from "@/lib/upstreams";

/** Text inputs are 16px on small screens so iOS does not zoom on focus. */
export const INPUT = "text-base sm:text-sm";

export function Field({
  label,
  hint,
  ...input
}: { label: string; hint?: string } & React.ComponentProps<"input">) {
  const id = useId();
  const hintId = useId();
  return (
    <div className="grid gap-1.5">
      <Label htmlFor={id}>{label}</Label>
      <Input id={id} aria-describedby={hint ? hintId : undefined} className={INPUT} autoComplete="off" spellCheck={false} {...input} />
      {hint ? (
        <p id={hintId} className="text-xs text-muted">
          {hint}
        </p>
      ) : null}
    </div>
  );
}

const AUTH_LABELS: Record<AuthKind, string> = {
  none: "None",
  header: "A header with a key or token",
  oauth: "OAuth sign-in",
};

export function AuthChoice({
  value,
  onChange,
  options,
}: {
  value: AuthKind;
  onChange: (next: AuthKind) => void;
  options: readonly AuthKind[];
}) {
  const name = useId();
  return (
    <fieldset>
      <legend className="mb-2 text-xs font-medium text-muted">Sign-in</legend>
      <div className="flex flex-wrap gap-x-5 gap-y-2">
        {options.map((kind) => (
          <label key={kind} className="flex cursor-pointer items-center gap-2 text-13 text-fg">
            <input type="radio" name={name} checked={value === kind} onChange={() => onChange(kind)} className="size-3.5 accent-fg" />
            {AUTH_LABELS[kind]}
          </label>
        ))}
      </div>
    </fieldset>
  );
}
