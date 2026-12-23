"use client";

import { RotateCw } from "lucide-react";
import { useRouter } from "next/navigation";
import { useTransition } from "react";

import { Button } from "@/components/ui/button";

/** Re-renders the current page's server components without a full reload. */
export function RetryButton({ label = "Try again" }: { label?: string }) {
  const router = useRouter();
  const [pending, start] = useTransition();
  return (
    <Button type="button" size="sm" disabled={pending} onClick={() => start(() => router.refresh())}>
      <RotateCw aria-hidden="true" className={pending ? "animate-spin" : undefined} />
      {pending ? "Retrying…" : label}
    </Button>
  );
}
