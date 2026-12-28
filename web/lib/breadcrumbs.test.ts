import assert from "node:assert/strict";
import { test } from "node:test";

import { breadcrumbsFor } from "./breadcrumbs.ts";

const nav = [
  { href: "/app", label: "Overview", exact: true },
  { href: "/app/documents", label: "Documents" },
  { href: "/app/settings", label: "Settings" },
  { href: "https://github.com/x", label: "Source", external: true },
];

test("a top-level page is its own title", () => {
  assert.deepEqual(breadcrumbsFor("/app", nav), [{ label: "Overview", href: null }]);
  assert.deepEqual(breadcrumbsFor("/app/documents/", nav), [{ label: "Documents", href: null }]);
});

test("a page under a section links back to it", () => {
  assert.deepEqual(breadcrumbsFor("/app/documents/0b7c", nav), [
    { label: "Documents", href: "/app/documents" },
    { label: "Details", href: null },
  ]);
  assert.equal(breadcrumbsFor("/app/documents/new", nav)[1].label, "New");
});

test("exact links don't swallow their children, and unknown paths fall back", () => {
  assert.equal(breadcrumbsFor("/app/unknown", nav)[0].label, "Overview");
  assert.equal(breadcrumbsFor("/elsewhere", nav)[0].label, "Overview");
});

test("a page outside the sidebar still has its own name", () => {
  assert.equal(breadcrumbsFor("/app/cli", nav)[0].label, "CLI sign-in");
  assert.equal(breadcrumbsFor("/app/slack/link", nav)[0].label, "Link Slack account");
});
