import { Loader2 } from "lucide-react";

import { cn } from "@/lib/utils";

/** Goes where a button's leading icon was while it works; the label stays. */
export function Spinner({ className }: { className?: string }) {
  return <Loader2 aria-hidden="true" className={cn("animate-spin", className)} />;
}
