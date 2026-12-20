import * as React from "react";

import { cn } from "@/lib/utils";

/** 32px, surface fill, line-strong border; accent border + soft halo on focus. */
export const fieldStyles =
  "w-full min-w-0 rounded-sm border border-line-strong bg-surface px-2.5 text-sm text-fg transition-[border-color,box-shadow] duration-100 ease-out outline-none placeholder:text-dim hover:border-line-hover focus-visible:border-accent focus-visible:shadow-[0_0_0_3px_var(--color-accent-line)] disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:border-fail";

function Input({ className, type, ...props }: React.ComponentProps<"input">) {
  return <input type={type} data-slot="input" className={cn(fieldStyles, "h-8", className)} {...props} />;
}

export { Input };
