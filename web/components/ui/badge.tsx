import * as React from "react";
import { Slot } from "radix-ui";

import { cn } from "@/lib/utils";

/**
 * Tag: a neutral fact such as `seeded`, `pdf` or a tool name. 20px, radius 4,
 * hairline border, 12px muted, sentence case. Status uses StatusDot; decisions use DecisionBadge.
 */
function Badge({ className, asChild = false, ...props }: React.ComponentProps<"span"> & { asChild?: boolean }) {
  const Comp = asChild ? Slot.Root : "span";
  return (
    <Comp
      data-slot="badge"
      className={cn(
        "inline-flex h-5 w-fit shrink-0 items-center gap-1 rounded-xs border border-line-strong px-1.5 text-xs whitespace-nowrap text-muted [&>svg]:size-3",
        className,
      )}
      {...props}
    />
  );
}

export { Badge };
