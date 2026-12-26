// @vitest-environment happy-dom
import { expect, test, vi } from "vitest";
import { att, ev, NOW, iso } from "../fleet/model.fixtures";
import { createBoard } from "./index";

test("Catch up retains intermediate requests and errors even while away and keeps same-id sources separate", () => {
  const board = createBoard(vi.fn());
  const a = att({ id: "same", source: "codex", title: "Mixer" });
  const b = att({ id: "same", title: "Video" });
  const update = (s = a) =>
    board.update({ sessions: [s, b], warnings: [] }, NOW, true);
  board.activate();
  update();
  board.deactivate();
  update(att({ ...a, waitMs: 2000 }));
  const error = ev({
    id: "err",
    session_id: "same",
    source: "codex",
    category: "error",
    summary: "Audio timeout",
    time: iso(NOW + 1),
  });
  board.observe(error);
  board.observe(error);
  board.observe({
    ...error,
    id: "past",
    time: iso(NOW - 1),
    summary: "old error",
  });
  board.observe({
    ...error,
    id: "resume",
    category: "tool",
    time: iso(NOW + 2),
    summary: "Retry audio",
  });
  update();
  board.activate();
  board.root.querySelector<HTMLButtonElement>('[data-key="Catch up"]')!.click();
  const text = board.root.textContent!;
  expect(text).toContain("1 changed");
  expect(text).toContain("1 unchanged");
  expect(text).toContain("working → needs you → working");
  expect(text).toContain("1 error");
  expect(text).toContain("Audio timeout");
  expect(text).not.toContain("old error");
  expect(
    board.root.querySelectorAll(".catchup-event[data-event=err]"),
  ).toHaveLength(1);
  board.root.querySelector<HTMLButtonElement>('[data-key="Mark now"]')!.click();
  expect(board.root.textContent).not.toContain("Audio timeout");
  expect(board.root.textContent).toContain("0 changed");
});

test("a reported finish shows the captured reply, a missing session is never counted as finished", () => {
  const board = createBoard(vi.fn());
  const a = att({ id: "s", source: "codex" });
  board.activate();
  board.update({ sessions: [a, att({ id: "lost" })], warnings: [] }, NOW, true);
  board.observe(
    ev({
      id: "reply",
      session_id: "s",
      source: "codex",
      category: "session",
      name: "task_complete",
      time: iso(NOW + 1),
      payload: { output: "Mixer updated" },
    }),
  );
  board.update(
    { sessions: [{ ...a, state: "done" }], warnings: [] },
    NOW + 2,
    true,
  );
  board.root.querySelector<HTMLButtonElement>('[data-key="Catch up"]')!.click();
  expect(board.root.textContent).toContain("1 finished");
  expect(board.root.textContent).toContain("Mixer updated");
  expect(board.root.textContent).toContain("1 no longer visible");
});

test("quiet periods, lost coverage and duplicate event IDs across sources do not manufacture a recovery", () => {
  const board = createBoard(vi.fn());
  const sessions = [
    att({ id: "one", source: "codex" }),
    att({ id: "one", source: "claude-code" }),
  ];
  board.activate();
  board.update({ sessions, warnings: [] }, NOW, true);
  board.update({ sessions, warnings: [] }, NOW + 1, false);
  for (const { source } of sessions)
    board.observe(
      ev({
        id: "shared",
        source,
        session_id: "one",
        category: "error",
        time: iso(NOW + 2),
      }),
    );
  board.update({ sessions, warnings: [] }, NOW + 3, true);
  board.root.querySelector<HTMLButtonElement>('[data-key="Catch up"]')!.click();
  expect(board.root.textContent).toContain("2 with errors");
  expect(board.root.textContent).toContain("Some activity may be missing");
  expect(board.root.textContent).not.toContain("recovered");
});

test("catch up explains an error followed by activity even after a burst of tool calls", () => {
  const board = createBoard(vi.fn());
  const sessions = [att({ id: "burst" })];
  board.activate();
  board.update({ sessions, warnings: [] }, NOW, true);
  board.observe(
    ev({
      id: "error",
      session_id: "burst",
      time: iso(NOW + 1),
      category: "error",
      summary: "Mixer failed",
    }),
  );
  for (let i = 0; i < 40; i++)
    board.observe(
      ev({
        id: "t" + i,
        session_id: "burst",
        time: iso(NOW + 2 + i),
        summary: "Step " + i,
      }),
    );
  board.root.querySelector<HTMLButtonElement>('[data-key="Catch up"]')!.click();
  expect(board.root.textContent).toContain("Mixer failed");
  expect(board.root.textContent).toContain("Activity resumed");
  expect(board.root.textContent).toContain("Step 39");
  expect(
    board.root.querySelectorAll(".catchup-event").length,
  ).toBeLessThanOrEqual(12);
});

test("a missing selection falls to its former position with an explanation", () => {
  const board = createBoard(vi.fn());
  board.activate();
  const sessions = ["A", "B", "C"].map((id, i) =>
    att({ id, title: id, lastAgoMs: i + 1 }),
  );
  board.update({ sessions, warnings: [] }, NOW, true);
  board.root.querySelectorAll<HTMLButtonElement>(".entry")[1].click();
  const saved = board.position();
  board.update(
    { sessions: [sessions[0], sessions[2]], warnings: [] },
    NOW + 1,
    true,
  );
  board.restorePosition(saved);
  expect(board.root.querySelector("aside h2")?.textContent).toBe("C");
  expect(board.root.textContent).toContain("no longer in this view");
});

test("a live burst refreshes the visible catch-up once and keeps open evidence readable", async () => {
  vi.useFakeTimers();
  vi.stubGlobal(
    "fetch",
    vi.fn(async () =>
      Response.json({ id: "issue", session_id: "s", source: "claude-code" }),
    ),
  );
  const board = createBoard(vi.fn());
  try {
    board.activate();
    board.update({ sessions: [att({ id: "s" })], warnings: [] }, NOW, true);
    board.root
      .querySelector<HTMLButtonElement>('[data-key="Catch up"]')!
      .click();
    board.observe(
      ev({
        id: "issue",
        session_id: "s",
        time: iso(NOW + 1),
        category: "error",
        summary: "Timeout",
      }),
    );
    await vi.advanceTimersByTimeAsync(500);
    const receipt =
      board.root.querySelector<HTMLDetailsElement>(".catchup-event")!;
    expect(receipt?.textContent).toContain("Timeout");
    receipt.open = true;
    board.observe(
      ev({ id: "next", session_id: "s", time: iso(NOW + 2), summary: "Retry" }),
    );
    await vi.advanceTimersByTimeAsync(500);
    expect(board.root.querySelector(".catchup-event[open]")).toBe(receipt);
  } finally {
    board.deactivate();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
});

test("one selected session across worktrees, catch up, and a return from Session", () => {
  const open = vi.fn();
  const board = createBoard(open);
  const a = att({
    id: "same",
    title: "Fix audio",
    worktree_id: "audio",
    waitMs: 500,
  });
  const b = att({
    id: "same",
    title: "Test audio",
    worktree_id: "audio",
    source: "codex",
  });
  const old = att({ id: "old", title: "Yesterday", lastAgoMs: 90_000_000 });
  const click = (name: string) => {
    const btn = [...board.root.querySelectorAll("button")].find((el) =>
      el.textContent?.startsWith(name),
    );
    expect(btn, name).toBeDefined();
    btn!.click();
  };
  const update = () =>
    board.update({ sessions: [a, b, old], warnings: [] }, NOW, true);
  update();
  board.activate();
  expect(board.root.textContent).not.toContain("Yesterday");
  expect(board.root.querySelector("aside")?.textContent).toContain(
    "Test audio",
  );
  const original = board.position();
  click("Test audio");
  click("Worktrees");
  b.last.event_id = "new";
  update();
  click("Catch up");
  expect(board.root.textContent).toContain("1 changed");
  click("Open session");
  expect(open).toHaveBeenCalledWith("same", "codex");
  board.deactivate();
  board.activate();
  board.restorePosition(original);
  expect(board.root.querySelector("aside h2")?.textContent).toBe("Fix audio");
  click("Mark now");
  expect(board.root.textContent).toContain("0 changed");
  expect(board.root.textContent).toContain("1 pending");
});

test("urgency and Next use request time, search keeps the correct source and catch up describes the result", () => {
  const old = att({
    id: "older",
    title: "Audio",
    waitMs: 480000,
    lastAgoMs: 9000,
  });
  const recent = att({
    id: "newer",
    title: "Retry",
    waitMs: 120000,
    lastAgoMs: 1000,
    cwd: "/shop/payments",
  });
  const board = createBoard(vi.fn());
  board.activate();
  board.update({ sessions: [recent, old], warnings: [] }, NOW, true);
  expect(board.root.querySelector("aside h2")?.textContent).toBe("Audio");
  expect(board.root.querySelector("aside")?.textContent).toContain("8m");
  board.root
    .querySelector<HTMLButtonElement>('[data-key="Next request"]')!
    .click();
  expect(board.root.querySelector("aside h2")?.textContent).toBe("Retry");
  const search =
    board.root.querySelector<HTMLInputElement>("input[type=search]")!;
  search.value = "payments";
  search.dispatchEvent(new Event("input"));
  expect(board.root.querySelectorAll(".entry")).toHaveLength(1);
  board.update(
    {
      sessions: [{ ...recent, pending: undefined, state: "done" }, old],
      warnings: [],
    },
    NOW + 2000,
    true,
  );
  board.root.querySelector<HTMLButtonElement>('[data-key="Catch up"]')!.click();
  expect(board.root.querySelector(".entry")?.textContent).toContain(
    "needs you → done",
  );
});

test("only an explicit click copies the selected agent's resume command", () => {
  const run = vi.fn();
  const board = createBoard(vi.fn(), { run });
  board.activate();
  board.update(
    { sessions: [att({ id: "task-2", source: "codex" })], warnings: [] },
    NOW,
    true,
  );
  expect(run).not.toHaveBeenCalled();
  board.root
    .querySelector<HTMLButtonElement>('[data-key="copy-resume"]')!
    .click();
  expect(run).toHaveBeenCalledWith(
    { type: "copy", text: "codex resume task-2" },
    "Copy resume command",
  );
});

test("snoozing a failure is not a captured transition and resolving it keeps its original state", () => {
  const failed = att({ id: "f", state: "failed", waitMs: 500 });
  const board = createBoard(vi.fn(), { snoozed: () => true });
  board.activate();
  board.update({ sessions: [failed], warnings: [] }, NOW, true);
  board.update(
    {
      sessions: [{ ...failed, pending: undefined, state: "done" }],
      warnings: [],
    },
    NOW + 1000,
    true,
  );
  expect(board.root.textContent).toContain("failed → done");
});

test("a cold start waits for a valid baseline and unrelated sessions stay separate", () => {
  const board = createBoard(vi.fn());
  board.activate();
  board.update({ sessions: [], warnings: [] }, NOW, false);
  const sessions = [att({ id: "a" }), att({ id: "b" })];
  board.update({ sessions, warnings: [] }, NOW, true);
  expect(board.root.textContent).toContain("0 changed");
  expect(board.root.querySelector(".peer")).toBeNull();
  board.deactivate();
  board.update(
    { sessions: [...sessions, att({ id: "c" })], warnings: [] },
    NOW + 1000,
    true,
  );
  board.activate();
  expect(board.root.textContent).toContain("1 changed");
});

test("snoozed requests stay out of the count and offline data is labeled", () => {
  const board = createBoard(vi.fn(), { snoozed: () => true });
  board.activate();
  board.update(
    { sessions: [att({ id: "a", waitMs: 500 })], warnings: [] },
    NOW,
    false,
  );
  expect(board.root.textContent).toContain("Offline");
  expect(board.root.textContent).toContain("0 pending");
  expect(board.root.textContent).toContain("snoozed");
});
