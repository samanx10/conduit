import * as React from "react";

import { fieldStyles } from "@/components/ui/input";
import { cn } from "@/lib/utils";

function Textarea({ className, ...props }: React.ComponentProps<"textarea">) {
  return <textarea data-slot="textarea" className={cn(fieldStyles, "min-h-20 py-2 leading-5", className)} {...props} />;
}

export { Textarea };
