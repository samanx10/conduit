import assert from "node:assert/strict";
import { test } from "node:test";

import { submitKeepingValues } from "./form-submit.ts";

test("submits the form's data in a transition and stops the browser's own submit", () => {
  const calls: string[] = [];
  const form = {} as HTMLFormElement;
  const submitter = {} as HTMLElement;
  const data = new FormData();
  data.set("email", "priya@example.com");
  let prevented = false;
  let readWith: [HTMLFormElement, HTMLElement | null] | null = null;
  let dispatched: FormData | null = null;

  const onSubmit = submitKeepingValues(
    (d) => {
      calls.push("dispatch");
      dispatched = d;
    },
    (f, s) => {
      calls.push("read");
      readWith = [f, s];
      return data;
    },
    (fn) => {
      calls.push("transition");
      fn();
    },
  );
  onSubmit({
    preventDefault: () => {
      prevented = true;
    },
    currentTarget: form,
    nativeEvent: { submitter } as unknown as Event,
  });

  assert.ok(prevented, "the browser must not submit (and React must not reset) the form");
  assert.deepEqual(calls, ["read", "transition", "dispatch"]);
  assert.equal(dispatched, data);
  assert.deepEqual(readWith, [form, submitter]);
});

test("a submit without a submitter button (requestSubmit, Enter) still reads the form", () => {
  let readWith: HTMLElement | null | undefined;
  const onSubmit = submitKeepingValues(
    () => {},
    (_f, s) => {
      readWith = s;
      return new FormData();
    },
    (fn) => fn(),
  );
  onSubmit({ preventDefault: () => {}, currentTarget: {} as HTMLFormElement, nativeEvent: {} as Event });
  assert.equal(readWith, null);
});
