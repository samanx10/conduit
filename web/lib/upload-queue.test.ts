import assert from "node:assert/strict";
import { test } from "node:test";

import {
  nextToStart,
  percent,
  precheck,
  queueReducer,
  replyAction,
  summarise,
  type UploadItem,
} from "./upload-queue.ts";

const add = (items: UploadItem[], ...names: string[]) =>
  queueReducer(items, {
    type: "add",
    items: names.map((name, i) => ({ id: name, name, size: 100 + i, groups: [] })),
  });

test("files wait, start two at a time, report progress and finish", () => {
  let q = add([], "a.md", "b.md", "c.md");
  assert.deepEqual(nextToStart(q), ["a.md", "b.md"]);
  q = queueReducer(q, { type: "start", id: "a.md" });
  q = queueReducer(q, { type: "start", id: "b.md" });
  assert.deepEqual(nextToStart(q), [], "two in flight: the third waits");
  q = queueReducer(q, { type: "progress", id: "a.md", loaded: 50, total: 100 });
  assert.equal(percent(q[0].state), 50);
  q = queueReducer(q, { type: "progress", id: "a.md", loaded: 500, total: 100 });
  assert.equal(percent(q[0].state), 100, "progress never passes the total");
  q = queueReducer(q, { type: "queued", id: "a.md", documentId: "d1", title: "A" });
  assert.deepEqual(nextToStart(q), ["c.md"]);
  assert.deepEqual(summarise(q), { total: 3, active: 2, queued: 1, duplicates: 0, failed: 0 });
});

test("a start or progress for a finished item changes nothing", () => {
  let q = add([], "a.md");
  q = queueReducer(q, { type: "start", id: "a.md" });
  q = queueReducer(q, { type: "queued", id: "a.md", documentId: "d1", title: "A" });
  const done = q[0].state;
  q = queueReducer(q, { type: "start", id: "a.md" });
  q = queueReducer(q, { type: "progress", id: "a.md", loaded: 1, total: 2 });
  assert.deepEqual(q[0].state, done);
});

test("only retryable failures go back to waiting", () => {
  let q = add([], "a.md", "b.md");
  q = queueReducer(q, { type: "failed", id: "a.md", message: "Too many uploads", retryable: true, retryAfter: 60 });
  q = queueReducer(q, { type: "failed", id: "b.md", message: "Workspace full", retryable: false });
  q = queueReducer(q, { type: "retry", id: "a.md" });
  q = queueReducer(q, { type: "retry", id: "b.md" });
  assert.equal(q[0].state.kind, "waiting");
  assert.equal(q[1].state.kind, "failed");
});

test("files refused before upload are added as failed, not sent", () => {
  const q = queueReducer([], {
    type: "add",
    items: [
      { id: "x", name: "deck.pptx", size: 10, groups: [], error: "Only PDF, Markdown and text files can be uploaded." },
      { id: "y", name: "ok.md", size: 10, groups: ["hr"] },
    ],
  });
  assert.equal(q[0].state.kind, "failed");
  assert.deepEqual(nextToStart(q), ["y"]);
  assert.deepEqual(q[1].groups, ["hr"]);
});

test("dismiss keeps an upload in flight; clearFinished keeps only open work", () => {
  let q = add([], "a.md", "b.md", "c.md");
  q = queueReducer(q, { type: "start", id: "a.md" });
  q = queueReducer(q, { type: "queued", id: "b.md", documentId: "d", title: "B" });
  q = queueReducer(q, { type: "dismiss", id: "a.md" });
  assert.equal(q.length, 3, "an upload in flight can't be dismissed");
  q = queueReducer(q, { type: "clearFinished" });
  assert.deepEqual(
    q.map((it) => it.id),
    ["a.md", "c.md"],
  );
});

test("precheck refuses wrong types, empty and oversized files", () => {
  assert.equal(precheck({ name: "Notes.MD", size: 10 }), null);
  assert.equal(precheck({ name: "scan.pdf", size: 10 }), null);
  assert.match(precheck({ name: "deck.pptx", size: 10 }) ?? "", /Only PDF/);
  assert.match(precheck({ name: "README", size: 10 }) ?? "", /Only PDF/);
  assert.match(precheck({ name: "a.txt", size: 0 }) ?? "", /empty/);
  assert.match(precheck({ name: "a.txt", size: 21 * 1024 * 1024 }) ?? "", /20 MB/);
  assert.match(precheck({ name: "a.txt", size: 2048 }, 1024) ?? "", /limit/);
});

test("replyAction reads each gateway answer", () => {
  assert.deepEqual(replyAction("a", { status: 202, body: { document_id: "d1", title: "Expense policy" }, retryAfter: null }), {
    type: "queued",
    id: "a",
    documentId: "d1",
    title: "Expense policy",
  });
  const dup = replyAction("a", {
    status: 200,
    body: { duplicate: true, duplicate_of: { id: "d0", title: "Travel policy" } },
    retryAfter: null,
  });
  assert.deepEqual(dup, { type: "duplicate", id: "a", documentId: "d0", title: "Travel policy", message: "Already uploaded as Travel policy." });
  const hidden = replyAction("a", {
    status: 200,
    body: { duplicate: true, duplicate_of: null, detail: "This file is already in the workspace, in a document you can't open." },
    retryAfter: null,
  });
  assert.equal(hidden.type === "duplicate" && hidden.documentId, null);
  assert.match(hidden.type === "duplicate" ? hidden.message : "", /can't open/);

  const full = replyAction("a", { status: 409, body: { detail: "This workspace has reached its limit of 500 documents." }, retryAfter: null });
  assert.equal(full.type === "failed" && full.retryable, false);
  assert.match(full.type === "failed" ? full.message : "", /limit of 500/);
  const limited = replyAction("a", { status: 429, body: { detail: "You've used this hour's 30 uploads. Try again in 2 minutes." }, retryAfter: 120 });
  assert.deepEqual(limited, {
    type: "failed",
    id: "a",
    message: "You've used this hour's 30 uploads. Try again in 2 minutes.",
    retryable: true,
    retryAfter: 120,
  });
  assert.equal(replyAction("a", { status: 415, body: { detail: "the file is not a PDF" }, retryAfter: null }).type, "failed");
  const offline = replyAction("a", { status: 0, body: null, retryAfter: null });
  assert.equal(offline.type === "failed" && offline.retryable, true);
  const broken = replyAction("a", { status: 502, body: null, retryAfter: null });
  assert.equal(broken.type === "failed" && broken.retryable, true);
});
