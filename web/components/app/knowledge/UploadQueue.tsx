"use client";

import { RotateCw, Upload, X } from "lucide-react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useId, useRef, useState } from "react";

import { useCan } from "@/components/app/WorkspaceProvider";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { formatBytes } from "@/lib/document-format";
import {
  ACCEPTED_EXTENSIONS,
  DEFAULT_MAX_BYTES,
  nextToStart,
  percent,
  precheck,
  type QueueAction,
  queueReducer,
  replyAction,
  summarise,
  type UploadItem,
} from "@/lib/upload-queue";
import { cn } from "@/lib/utils";

/**
 * Upload many documents at once (audit CUX-17): drop files or pick several,
 * and each one gets its own row with its progress, then "queued", "already
 * uploaded as …" or the gateway's reason it was refused, with Retry where a
 * retry can help. Two files go up at a time. Each goes to /api/documents,
 * which forwards it to the gateway with the session's token.
 *
 * With `teams` (the caller's teams), "Visible to" limits the next files to
 * some of them; the gateway refuses a list the uploader isn't in.
 */
export function UploadQueue({ teams, maxBytes = DEFAULT_MAX_BYTES }: { teams: string[]; maxBytes?: number }) {
  const router = useRouter();
  const allowed = useCan("member");
  const [items, setItems] = useState<UploadItem[]>([]);
  const [visibleTo, setVisibleTo] = useState<string[]>([]);
  const [dragging, setDragging] = useState(false);
  // The queue's latest state, for decisions made in event handlers (which
  // file goes next) before React has re-rendered.
  const queue = useRef<UploadItem[]>([]);
  const files = useRef(new Map<string, File>());
  const input = useRef<HTMLInputElement>(null);
  const counter = useRef(0);
  const hintId = useId();

  function dispatch(action: QueueAction) {
    queue.current = queueReducer(queue.current, action);
    setItems(queue.current);
  }

  /** Start waiting files while fewer than two are in flight. */
  function pump() {
    for (const id of nextToStart(queue.current)) {
      const file = files.current.get(id);
      const item = queue.current.find((it) => it.id === id);
      if (!file || !item) continue;
      dispatch({ type: "start", id });
      send(item, file);
    }
  }

  function send(item: UploadItem, file: File) {
    const xhr = new XMLHttpRequest();
    xhr.open("POST", "/api/documents");
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) dispatch({ type: "progress", id: item.id, loaded: e.loaded, total: e.total });
    };
    xhr.onload = () => {
      let body = null;
      try {
        body = JSON.parse(xhr.responseText);
      } catch {
        // Not JSON: the status alone says enough.
      }
      const retryAfter = Number(xhr.getResponseHeader("Retry-After"));
      dispatch(
        replyAction(item.id, {
          status: xhr.status,
          body,
          retryAfter: Number.isFinite(retryAfter) && retryAfter > 0 ? retryAfter : null,
        }),
      );
      pump();
      // The table, the usage line and this hour's allowance all changed.
      router.refresh();
    };
    xhr.onerror = () => {
      dispatch(replyAction(item.id, { status: 0, body: null, retryAfter: null }));
      pump();
    };
    const form = new FormData();
    for (const g of item.groups) form.append("groups", g);
    form.append("file", file, file.name);
    xhr.send(form);
  }

  function add(list: FileList | File[]) {
    if (!allowed) return;
    const added = Array.from(list).map((file) => {
      counter.current += 1;
      const id = `${counter.current}-${file.name}`;
      files.current.set(id, file);
      return { id, name: file.name, size: file.size, groups: visibleTo, error: precheck(file, maxBytes) ?? undefined };
    });
    if (!added.length) return;
    dispatch({ type: "add", items: added });
    pump();
  }

  function forget(id: string) {
    files.current.delete(id);
    dispatch({ type: "dismiss", id });
  }

  const summary = summarise(items);

  return (
    <div className="flex flex-col gap-3">
      <div
        onDragEnter={(e) => {
          e.preventDefault();
          if (allowed) setDragging(true);
        }}
        onDragOver={(e) => {
          e.preventDefault();
          e.dataTransfer.dropEffect = allowed ? "copy" : "none";
        }}
        onDragLeave={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setDragging(false);
        }}
        onDrop={(e) => {
          e.preventDefault();
          setDragging(false);
          add(e.dataTransfer.files);
        }}
        className={cn(
          "flex flex-col items-center gap-3 rounded-md border border-dashed px-4 py-6 text-center transition-colors duration-100",
          dragging ? "border-accent bg-accent-soft" : "border-line-strong bg-surface",
        )}
      >
        <input
          ref={input}
          type="file"
          multiple
          accept={ACCEPTED_EXTENSIONS.join(",")}
          className="sr-only"
          id="document-upload"
          tabIndex={-1}
          aria-hidden="true"
          onChange={(e) => {
            if (e.target.files) add(e.target.files);
            e.target.value = "";
          }}
        />
        <Button variant="primary" onClick={() => input.current?.click()} aria-describedby={hintId} disabled={!allowed}>
          <Upload />
          Upload documents
        </Button>
        <p id={hintId} className="text-xs text-muted">
          Or drop files here. PDF, Markdown or text, up to {formatBytes(maxBytes)} each.
        </p>
        {teams.length > 0 ? (
          <fieldset className="flex flex-wrap items-center justify-center gap-x-4 gap-y-2 text-13">
            <legend className="sr-only">Visible to</legend>
            <span className="text-muted" aria-hidden="true">
              Visible to
            </span>
            {teams.map((team) => {
              const id = `visible-${team}`;
              return (
                <label key={team} htmlFor={id} className="inline-flex items-center gap-1.5 text-fg">
                  <Checkbox
                    id={id}
                    checked={visibleTo.includes(team)}
                    onCheckedChange={(on) =>
                      setVisibleTo((prev) => (on ? [...prev, team].sort() : prev.filter((t) => t !== team)))
                    }
                  />
                  {team}
                </label>
              );
            })}
            <span className="text-xs text-dim">{visibleTo.length ? "only these teams" : "everyone in the workspace"}</span>
          </fieldset>
        ) : null}
      </div>

      {items.length > 0 ? (
        <section aria-label="Uploads" className="rounded-md border border-line bg-surface">
          <header className="flex flex-wrap items-center justify-between gap-2 border-b border-line px-3 py-2">
            <p className="text-13 text-muted" role="status">
              {summary.active > 0 ? `Uploading ${summary.active} of ${summary.total}` : `${summary.total} done`}
              {summary.queued ? ` · ${summary.queued} queued` : ""}
              {summary.duplicates ? ` · ${summary.duplicates} already uploaded` : ""}
              {summary.failed ? ` · ${summary.failed} failed` : ""}
            </p>
            {summary.active === 0 ? (
              <Button size="sm" variant="ghost" onClick={() => dispatch({ type: "clearFinished" })}>
                Clear
              </Button>
            ) : null}
          </header>
          <ol className="divide-y divide-line">
            {items.map((item) => (
              <QueueRow key={item.id} item={item} onRetry={() => {
                  dispatch({ type: "retry", id: item.id });
                  pump();
                }} onDismiss={() => forget(item.id)} />
            ))}
          </ol>
        </section>
      ) : null}
    </div>
  );
}

function QueueRow({ item, onRetry, onDismiss }: { item: UploadItem; onRetry: () => void; onDismiss: () => void }) {
  const { state } = item;
  const pct = percent(state);
  return (
    <li className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-3 py-2 text-13">
      <span className="min-w-0">
        <span className="block truncate text-fg">{item.name}</span>
        <span className="block text-xs text-muted">
          {formatBytes(item.size)}
          {item.groups.length ? ` · visible to ${item.groups.join(", ")}` : ""}
        </span>
      </span>
      <span className="flex items-center gap-2">
        {state.kind === "uploading" && pct !== null ? (
          <>
            <progress
              max={100}
              value={pct}
              aria-label={`Uploading ${item.name}`}
              className="h-1 w-24 overflow-hidden rounded-full bg-sunken [&::-moz-progress-bar]:bg-accent [&::-webkit-progress-bar]:bg-sunken [&::-webkit-progress-value]:bg-accent"
            />
            <span className="w-9 text-right font-mono text-xs text-muted">{pct}%</span>
          </>
        ) : null}
        {state.kind === "failed" && state.retryable ? (
          <Button size="sm" variant="ghost" onClick={onRetry} aria-label={`Retry ${item.name}`}>
            <RotateCw />
            Retry
          </Button>
        ) : null}
        {state.kind !== "uploading" && state.kind !== "waiting" ? (
          <Button size="icon-sm" variant="ghost" onClick={onDismiss} aria-label={`Dismiss ${item.name}`}>
            <X />
          </Button>
        ) : null}
      </span>
      <span
        className={cn(
          "col-span-2 text-xs",
          state.kind === "failed" ? "text-danger" : state.kind === "duplicate" ? "text-fg" : "text-muted",
        )}
      >
        {state.kind === "waiting" ? "Waiting" : null}
        {state.kind === "uploading" ? "Uploading" : null}
        {state.kind === "queued" ? (
          <>
            Queued for ingestion.{" "}
            <Link href={`/app/documents/${state.documentId}`} className="text-accent underline-offset-4 hover:underline">
              Open
            </Link>
          </>
        ) : null}
        {state.kind === "duplicate" ? (
          state.documentId ? (
            <>
              Already uploaded as{" "}
              <Link href={`/app/documents/${state.documentId}`} className="text-accent underline-offset-4 hover:underline">
                {state.title}
              </Link>
              . Nothing new was stored.
            </>
          ) : (
            state.message
          )
        ) : null}
        {state.kind === "failed" ? state.message : null}
      </span>
    </li>
  );
}
