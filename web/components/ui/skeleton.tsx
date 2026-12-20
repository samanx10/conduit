import { cn } from "@/lib/utils";

/** Text placeholder: raised fill, radius 4, a slow opacity pulse. No shimmer. */
function Skeleton({ className, ...props }: React.ComponentProps<"div">) {
  return <div data-slot="skeleton" className={cn("animate-[pulse_1.4s_ease-in-out_infinite] rounded-xs bg-raised", className)} {...props} />;
}

export { Skeleton };
