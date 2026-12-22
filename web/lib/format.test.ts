import assert from "node:assert/strict";
import { test } from "node:test";

import {
  formatCompact,
  formatDuration,
  formatRate,
  formatRelative,
  formatScore,
  formatTimestamp,
  plural,
} from "./format.ts";

test("durations: ms, seconds, then minutes", () => {
  assert.equal(formatDuration(220), "220 ms");
  assert.equal(formatDuration(1420), "1.42 s");
  assert.equal(formatDuration(64_000), "1m 04s");
});

test("rates: few samples read as counts, not percentages", () => {
  assert.equal(formatRate(2, 2), "2 of 2");
  assert.equal(formatRate(0, 0), "—");
  assert.equal(formatRate(93, 100), "93%");
  assert.equal(formatRate(994, 1000), "99.4%");
  assert.equal(formatRate(20, 20), "100%");
});

test("compact counts only from 10k", () => {
  assert.equal(formatCompact(1206), "1,206");
  assert.equal(formatCompact(12_400), "12.4k");
  assert.equal(formatCompact(2_000_000), "2M");
});

test("scores, plurals, timestamps", () => {
  assert.equal(formatScore(0.825), "0.82");
  assert.equal(formatScore(null), "—");
  assert.equal(plural(1, "chunk"), "1 chunk");
  assert.equal(plural(2, "chunk"), "2 chunks");
  assert.equal(formatTimestamp("2026-12-01T16:47:12.123Z"), "2026-12-01 16:47 UTC");
});

test("timestamps with an offset are converted to UTC, not relabelled", () => {
  // Postgres timestamptz through Go can arrive in the server's zone.
  assert.equal(formatTimestamp("2026-12-01T22:17:12.5+05:30"), "2026-12-01 16:47 UTC");
  assert.equal(formatTimestamp("2026-12-01T20:47:00-08:00"), "2026-12-02 04:47 UTC");
  assert.equal(formatTimestamp(""), "—");
  assert.equal(formatTimestamp("not a date"), "—");
});

test("relative time", () => {
  const now = Date.parse("2026-12-01T12:00:00Z");
  assert.equal(formatRelative("2026-12-01T11:59:58Z", now), "now");
  assert.equal(formatRelative("2026-12-01T11:59:18Z", now), "42s ago");
  assert.equal(formatRelative("2026-12-01T11:57:00Z", now), "3m ago");
  assert.equal(formatRelative("2026-12-01T07:00:00Z", now), "5h ago");
  assert.equal(formatRelative("2026-11-28T07:00:00Z", now), "Nov 28");
});
