import { apiUpload } from "@/lib/api";
import { isTeamSlug } from "@/lib/document-format";
import { getCurrentUser } from "@/lib/session";

// Upload proxy: the browser posts the file here, this route forwards it to the
// gateway with a token minted from the session. A route handler rather than a
// server action, because server actions cap request bodies at 1 MB.

const MAX_BYTES = 20 * 1024 * 1024;

export async function POST(request: Request) {
  // Who is asking comes first: nothing is read from the body until then.
  const user = await getCurrentUser();
  if (!user) return Response.json({ detail: "Sign in to upload" }, { status: 401 });
  if (user.isDemo) {
    return Response.json({ detail: "The demo workspace is read-only. Sign up to upload your own files." }, { status: 403 });
  }
  // formData() buffers the whole body, so the size must be known before it runs:
  // a chunked request has no Content-Length and is refused rather than read.
  const header = request.headers.get("content-length");
  if (header === null) {
    return Response.json({ detail: "Uploads need a Content-Length" }, { status: 411 });
  }
  const length = Number(header);
  if (!Number.isFinite(length) || length > MAX_BYTES + 64 * 1024) {
    return Response.json({ detail: "Files are limited to 20 MB" }, { status: 413 });
  }
  let form: FormData;
  try {
    form = await request.formData();
  } catch {
    return Response.json({ detail: "Expected a file upload" }, { status: 400 });
  }
  const file = form.get("file");
  if (!(file instanceof File) || file.size === 0) {
    return Response.json({ detail: "Choose a file to upload" }, { status: 400 });
  }
  if (file.size > MAX_BYTES) {
    return Response.json({ detail: "Files are limited to 20 MB" }, { status: 413 });
  }
  // "Visible to": team slugs, checked again by the gateway (which also
  // refuses a list the uploader isn't in). Sent before the file.
  const groups = form
    .getAll("groups")
    .filter((g): g is string => typeof g === "string")
    .flatMap((g) => g.split(","))
    .map((g) => g.trim())
    .filter(Boolean);
  if (groups.length > MAX_GROUPS || groups.some((g) => !isTeamSlug(g))) {
    return Response.json({ detail: `Choose at most ${MAX_GROUPS} teams.` }, { status: 400 });
  }
  const forward = new FormData();
  for (const g of new Set(groups)) forward.append("groups", g);
  forward.set("file", file, file.name);
  const res = await apiUpload<{ duplicate?: boolean }>("/v1/documents", forward);
  if (!res.ok) {
    // 429 carries the wait in its message; the header lets the queue show when to retry.
    const wait = res.status === 429 ? retryAfterFrom(res.error) : null;
    return Response.json(
      { detail: res.error },
      { status: res.status ?? 502, headers: wait ? { "Retry-After": String(wait) } : undefined },
    );
  }
  // 200 is "already uploaded as …" (nothing new stored), 202 a queued document.
  return Response.json(res.data, { status: res.data.duplicate ? 200 : 202 });
}

const MAX_GROUPS = 20;

/** Seconds from the gateway's "Try again in 40 seconds / 3 minutes / a minute". */
function retryAfterFrom(detail: string): number | null {
  const m = /in (\d+|a) (second|minute)s?/.exec(detail);
  if (!m) return null;
  const n = m[1] === "a" ? 1 : Number(m[1]);
  return m[2] === "minute" ? n * 60 : n;
}
