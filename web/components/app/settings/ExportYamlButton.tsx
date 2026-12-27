"use client";

import { Download } from "lucide-react";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { exportErrorMessage } from "@/lib/config-as-code";

/**
 * Settings → Config as code → "Export as YAML". Fetched here rather than
 * through a download link, so a gateway that refuses or can't be reached
 * says why in the page instead of leaving a failed download.
 */
export function ExportYamlButton() {
  const [error, setError] = useState<string | null>(null);
  const [pending, setPending] = useState(false);

  async function download() {
    setPending(true);
    setError(null);
    try {
      const res = await fetch("/api/config/export", { cache: "no-store" });
      if (!res.ok) {
        const body = (await res.json().catch(() => null)) as { detail?: string } | null;
        setError(exportErrorMessage(res.status, body?.detail));
        return;
      }
      const url = URL.createObjectURL(await res.blob());
      const a = document.createElement("a");
      a.href = url;
      a.download = "conduit.yaml";
      // In the document and revoked a tick later: Firefox ignores a detached
      // link, and Safari can drop a download whose URL is revoked at once.
      document.body.append(a);
      a.click();
      a.remove();
      setTimeout(() => {
        URL.revokeObjectURL(url);
      }, 0);
    } catch {
      setError("Could not reach the dashboard's server. Try again.");
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex flex-col items-start gap-1.5">
      <Button type="button" variant="secondary" size="sm" onClick={download} disabled={pending}>
        <Download aria-hidden="true" />
        {pending ? "Exporting…" : "Export as YAML"}
      </Button>
      <p role="alert" className="text-xs text-danger empty:hidden">
        {error}
      </p>
    </div>
  );
}
