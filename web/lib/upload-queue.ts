// The upload queue behind the Documents page's drop zone (audit CUX-17).
// Pure state, so the order of events (add, start, progress, finish, retry)
// is tested without a browser; UploadQueue.tsx owns the XHRs.

export const ACCEPTED_EXTENSIONS = [".pdf", ".md", ".markdown", ".txt"] as const;
export const DEFAULT_MAX_BYTES = 20 * 1024 * 1024;
/** Files sent at once; the rest wait their turn. */
export const PARALLEL_UPLOADS = 2;

export type UploadState =
  | { kind: "waiting" }
  | { kind: "uploading"; loaded: number; total: number }
  | { kind: "queued"; documentId: string; title: string }
  | { kind: "duplicate"; documentId: string | null; title: string | null; message: string }
  | { kind: "failed"; message: string; retryable: boolean; retryAfter: number | null };

export type UploadItem = {
  id: string;
  name: string;
  size: number;
  /** Teams the document will be visible to; empty means everyone. */
  groups: string[];
  state: UploadState;
};

export type QueueAction =
  | { type: "add"; items: Array<Pick<UploadItem, "id" | "name" | "size" | "groups"> & { error?: string }> }
  | { type: "start"; id: string }
  | { type: "progress"; id: string; loaded: number; total: number }
  | { type: "queued"; id: string; documentId: string; title: string }
  | { type: "duplicate"; id: string; documentId: string | null; title: string | null; message: string }
  | { type: "failed"; id: string; message: string; retryable: boolean; retryAfter?: number | null }
  | { type: "retry"; id: string }
  | { type: "dismiss"; id: string }
  | { type: "clearFinished" };

export function queueReducer(items: UploadItem[], action: QueueAction): UploadItem[] {
  switch (action.type) {
    case "add":
      return [
        ...items,
        ...action.items.map(
          (it): UploadItem => ({
            id: it.id,
            name: it.name,
            size: it.size,
            groups: it.groups,
            state: it.error
              ? { kind: "failed", message: it.error, retryable: false, retryAfter: null }
              : { kind: "waiting" },
          }),
        ),
      ];
    case "start":
      return update(items, action.id, (it) =>
        it.state.kind === "waiting" ? { kind: "uploading", loaded: 0, total: it.size } : it.state,
      );
    case "progress":
      return update(items, action.id, (it) =>
        it.state.kind === "uploading"
          ? { kind: "uploading", loaded: Math.min(action.loaded, action.total), total: action.total }
          : it.state,
      );
    case "queued":
      return update(items, action.id, () => ({ kind: "queued", documentId: action.documentId, title: action.title }));
    case "duplicate":
      return update(items, action.id, () => ({
        kind: "duplicate",
        documentId: action.documentId,
        title: action.title,
        message: action.message,
      }));
    case "failed":
      return update(items, action.id, () => ({
        kind: "failed",
        message: action.message,
        retryable: action.retryable,
        retryAfter: action.retryAfter ?? null,
      }));
    case "retry":
      return update(items, action.id, (it) =>
        it.state.kind === "failed" && it.state.retryable ? { kind: "waiting" } : it.state,
      );
    case "dismiss":
      return items.filter((it) => it.id !== action.id || it.state.kind === "uploading");
    case "clearFinished":
      return items.filter((it) => it.state.kind === "waiting" || it.state.kind === "uploading");
  }
}

function update(items: UploadItem[], id: string, next: (it: UploadItem) => UploadState): UploadItem[] {
  return items.map((it) => (it.id === id ? { ...it, state: next(it) } : it));
}

/** The next files to send, keeping at most PARALLEL_UPLOADS in flight. */
export function nextToStart(items: readonly UploadItem[], parallel = PARALLEL_UPLOADS): string[] {
  const inFlight = items.filter((it) => it.state.kind === "uploading").length;
  return items
    .filter((it) => it.state.kind === "waiting")
    .slice(0, Math.max(0, parallel - inFlight))
    .map((it) => it.id);
}

/** Checked before a byte is sent; the gateway checks again. */
export function precheck(file: { name: string; size: number }, maxBytes = DEFAULT_MAX_BYTES): string | null {
  const dot = file.name.lastIndexOf(".");
  const ext = dot >= 0 ? file.name.slice(dot).toLowerCase() : "";
  if (!(ACCEPTED_EXTENSIONS as readonly string[]).includes(ext)) {
    return "Only PDF, Markdown and text files can be uploaded.";
  }
  if (file.size === 0) return "The file is empty.";
  if (file.size > maxBytes) return `Larger than the ${Math.round(maxBytes / (1024 * 1024))} MB limit.`;
  return null;
}

export type UploadReply = {
  status: number;
  body: { detail?: unknown; duplicate?: unknown; duplicate_of?: unknown; document_id?: unknown; title?: unknown } | null;
  retryAfter: number | null;
};

/** Turns the upload proxy's reply into the queue action that records it. */
export function replyAction(id: string, reply: UploadReply): QueueAction {
  const { status, body } = reply;
  const detail = typeof body?.detail === "string" ? body.detail : null;
  if (status === 200 && body?.duplicate === true) {
    const of = body.duplicate_of as { id?: unknown; title?: unknown } | null | undefined;
    const title = typeof of?.title === "string" ? of.title : null;
    return {
      type: "duplicate",
      id,
      documentId: typeof of?.id === "string" ? of.id : null,
      title,
      message: title ? `Already uploaded as ${title}.` : (detail ?? "This file is already in the workspace."),
    };
  }
  if (status === 202 && typeof body?.document_id === "string") {
    return {
      type: "queued",
      id,
      documentId: body.document_id,
      title: typeof body.title === "string" ? body.title : "",
    };
  }
  switch (status) {
    case 409:
      // The workspace is full: retrying won't help until something is deleted.
      return { type: "failed", id, message: detail ?? "This workspace is full. Delete documents to upload more.", retryable: false };
    case 429:
      return {
        type: "failed",
        id,
        message: detail ?? "Too many uploads this hour. Try again later.",
        retryable: true,
        retryAfter: reply.retryAfter,
      };
    case 413:
    case 415:
    case 400:
    case 403:
      return { type: "failed", id, message: detail ?? `Upload refused (${status}).`, retryable: false };
    case 0:
      return { type: "failed", id, message: "The app could not be reached. Check your connection.", retryable: true };
    default:
      return { type: "failed", id, message: detail ?? `Upload failed (${status}).`, retryable: status >= 500 };
  }
}

export type QueueSummary = { total: number; active: number; queued: number; duplicates: number; failed: number };

export function summarise(items: readonly UploadItem[]): QueueSummary {
  const count = (k: UploadState["kind"]) => items.filter((it) => it.state.kind === k).length;
  return {
    total: items.length,
    active: count("waiting") + count("uploading"),
    queued: count("queued"),
    duplicates: count("duplicate"),
    failed: count("failed"),
  };
}

/** Percent sent, 0 to 100, for an uploading item. */
export function percent(state: UploadState): number | null {
  if (state.kind !== "uploading") return null;
  if (state.total <= 0) return 0;
  return Math.round((state.loaded / state.total) * 100);
}
