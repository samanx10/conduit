import { CopyButton } from "@/components/app/governance/CopyButton";

export function CodeBlock({ label, code }: { label: string; code: string }) {
  return (
    <figure className="min-w-0">
      <figcaption className="mb-1.5 flex items-center justify-between gap-2 text-xs text-muted">
        <span className="font-mono">{label}</span>
        <CopyButton value={code} label={`Copy`} />
      </figcaption>
      <pre className="overflow-x-auto rounded-sm bg-sunken p-3 font-mono text-xs text-fg">{code}</pre>
    </figure>
  );
}
