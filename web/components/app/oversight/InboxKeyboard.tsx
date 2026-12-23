"use client";

import { useEffect, useState } from "react";

import { Kbd } from "@/components/ui/kbd";
import { inboxKey } from "@/lib/approvals-format";

const CARD = "[data-inbox-card]";

function cards(): HTMLElement[] {
  return [...document.querySelectorAll<HTMLElement>(CARD)];
}

function currentCard(): HTMLElement | null {
  return (document.activeElement as HTMLElement | null)?.closest<HTMLElement>(CARD) ?? null;
}

function move(by: 1 | -1) {
  const list = cards();
  if (list.length === 0) return;
  const at = list.indexOf(currentCard() as HTMLElement);
  const next = list[at === -1 ? (by === 1 ? 0 : list.length - 1) : Math.min(list.length - 1, Math.max(0, at + by))];
  next.focus();
  next.scrollIntoView({ block: "nearest", behavior: "smooth" });
}

/**
 * Inbox shortcuts. j and k move between cards; a puts focus on the card's
 * Approve button, so Enter runs it (a high-risk call never runs on one stray
 * key); r opens the rejection with the reason field focused; x selects.
 */
export function InboxKeyboard() {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      const action = inboxKey({
        key: event.key,
        altKey: event.altKey,
        ctrlKey: event.ctrlKey,
        metaKey: event.metaKey,
        target: event.target as HTMLElement | null,
      });
      if (!action) return;
      if (action === "help") {
        setOpen((v) => !v);
        return;
      }
      if (action === "next" || action === "previous") {
        // Arrow keys keep scrolling the page unless a card is focused.
        if ((event.key === "ArrowDown" || event.key === "ArrowUp") && !currentCard()) return;
        event.preventDefault();
        move(action === "next" ? 1 : -1);
        return;
      }
      const card = currentCard();
      if (!card) return;
      const target = card.querySelector<HTMLElement>(`[data-action="${action}"]`);
      if (!target || (target as HTMLButtonElement).disabled) return;
      event.preventDefault();
      if (action === "approve") target.focus();
      else target.click();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  return (
    <div className="text-xs text-muted">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        className="underline-offset-4 hover:text-fg hover:underline"
      >
        Keyboard shortcuts
      </button>
      {open ? (
        <ul className="mt-2 flex flex-wrap gap-x-4 gap-y-1">
          <li>
            <Kbd>j</Kbd> <Kbd>k</Kbd> next, previous card
          </li>
          <li>
            <Kbd>a</Kbd> then <Kbd>Enter</Kbd> approve and run
          </li>
          <li>
            <Kbd>r</Kbd> reject (type a reason, <Kbd>Enter</Kbd>)
          </li>
          <li>
            <Kbd>x</Kbd> select
          </li>
        </ul>
      ) : null}
    </div>
  );
}
