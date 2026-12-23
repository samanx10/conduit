import { TriangleAlert } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { spaceLabel } from "@/lib/embeddings-format";
import { cn } from "@/lib/utils";

/**
 * Which embedding space a search ran in (the `space` of /v1/search and
 * /v1/answer, ADR-009), and whether it ran keyword-only because the query
 * couldn't be embedded (`degraded`). The retrieval debugger and the embeddings
 * settings show it; it renders nothing for a response from before spaces.
 */
export function SpaceBadge({ space, degraded = false, className }: { space?: string | null; degraded?: boolean; className?: string }) {
  if (!space) return null;
  return (
    <span className={cn("inline-flex flex-wrap items-center gap-1.5", className)}>
      <Badge title={space}>
        <span className="sr-only">Embeddings: </span>
        {spaceLabel(space)}
      </Badge>
      {degraded ? (
        <Badge className="text-fg" title="The embedder didn't answer, so this search used keywords only.">
          <TriangleAlert aria-hidden="true" />
          Keyword only
        </Badge>
      ) : null}
    </span>
  );
}
