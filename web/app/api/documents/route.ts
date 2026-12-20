import { apiUpload } from "@/lib/api";

// Upload proxy: the browser posts the file here, this route forwards it to the
// gateway with a token minted from the session. A route handler rather than a
// server action, because server actions cap request bodies at 1 MB.

const MAX_BYTES = 20 * 1024 * 1024;

export async function POST(request: Request) {
  const length = Number(request.headers.get("content-length") ?? "0");
  if (length > MAX_BYTES + 64 * 1024) {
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
  const forward = new FormData();
  forward.set("file", file, file.name);
  const res = await apiUpload<unknown>("/v1/documents", forward);
  if (!res.ok) return Response.json({ detail: res.error }, { status: res.status ?? 502 });
  return Response.json(res.data, { status: 202 });
}
