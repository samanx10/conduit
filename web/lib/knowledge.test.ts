import assert from "node:assert/strict";
import { test } from "node:test";

import { ranksOf, type SearchDebug, splitCitations } from "./knowledge.ts";

test("splitCitations separates markers from text", () => {
  assert.deepEqual(splitCitations("Within 30 days [1]. Grace period [2][3]."), [
    "Within 30 days ",
    1,
    ". Grace period ",
    2,
    3,
    ".",
  ]);
  assert.deepEqual(splitCitations("No markers."), ["No markers."]);
  assert.deepEqual(splitCitations("[1]"), [1]);
  assert.deepEqual(splitCitations("Array[index] stays text"), ["Array[index] stays text"]);
});

test("splitCitations expands lists and ranges like the gateway", () => {
  assert.deepEqual(splitCitations("A [1, 2]."), ["A ", 1, 2, "."]);
  assert.deepEqual(splitCitations("A [1-3]"), ["A ", 1, 2, 3]);
  assert.deepEqual(splitCitations("A [1\u20132]"), ["A ", 1, 2]);
  assert.deepEqual(splitCitations("A [1, 3-4]"), ["A ", 1, 3, 4]);
  assert.deepEqual(splitCitations("A [2-99]", 4), ["A ", 2, 3, 4]);
  assert.deepEqual(splitCitations("A [3-1]"), ["A "]);
});

test("ranksOf finds a chunk in every column", () => {
  const hit = (id: string, rank: number) => ({
    chunk_id: id, document_id: "d", title: "t", text: "", page: null, section: null, score: 0, rank,
  });
  const debug: SearchDebug = {
    query: "q", keyword_query: "q", rrf_k: 60,
    vector: [hit("c_1", 1), hit("c_2", 2)],
    keyword: [hit("c_2", 1)],
    fused: [hit("c_2", 1), hit("c_1", 2)],
    reranked: null,
    reranker: "off",
  };
  assert.deepEqual(ranksOf(debug, "c_2"), { vector: 2, keyword: 1, fused: 1, reranked: null });
  assert.deepEqual(ranksOf(debug, "c_9"), { vector: null, keyword: null, fused: null, reranked: null });
});
