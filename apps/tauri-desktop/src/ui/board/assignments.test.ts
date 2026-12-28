// @vitest-environment happy-dom
import { test, expect, vi, afterEach } from "vitest";
import { att, NOW } from "../fleet/model.fixtures";
import { createBoard } from "./index";

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
  document.body.replaceChildren();
});
function setup() {
  const openRequest = vi.fn();
  const board = createBoard(vi.fn(), { openRequest });
  document.body.append(board.root);
  const s = att({
    source: "codex",
    id: "same",
    title: "Backlog",
    waitMs: 30000,
  });
  const update = () =>
    board.update(
      {
        sessions: [
          s,
          att({ source: "claude-code", id: "same", title: "Unrelated" }),
        ],
        warnings: [],
      },
      NOW,
      true,
    );
  board.activate();
  update();
  const prompt = (id: string, message: string, offset = 0) =>
    board.observe({
      source: s.source,
      session_id: s.id,
      id,
      category: "prompt",
      time: new Date(NOW - 60000 + offset).toISOString(),
      payload: { message },
    });
  const click = (text: string) =>
    [...board.root.querySelectorAll("button")]
      .find((b) => b.textContent === text)!
      .click();
  return { board, update, prompt, click, root: board.root, openRequest };
}

test("explicit continuations stay with their anchor, ambiguous requests stay separate and corrections survive restart", () => {
  const b = setup();
  b.prompt("a", "Review audio");
  b.prompt("b", "Try again");
  b.prompt("c", "Yes, deploy now");
  b.update();
  expect(b.root.querySelectorAll(".entry")).toHaveLength(3);
  b.click("Join previous assignment");
  expect(b.root.querySelectorAll(".entry")).toHaveLength(2);
  expect(b.root.querySelector("aside")?.textContent).toContain("Try again");
  expect(b.root.querySelector("aside")?.textContent).toContain(
    "Yes, deploy now",
  );
  expect(b.root.textContent).toContain("1 pending");
  const restored = setup();
  expect(restored.root.querySelectorAll(".entry")).toHaveLength(2);
  restored.prompt("c", "Yes, deploy now");
  restored.prompt("a", "Review audio");
  restored.prompt("b", "Try again");
  restored.update();
  restored.click("Start new assignment here");
  expect(restored.root.querySelectorAll(".entry")).toHaveLength(3);
  expect(setup().root.querySelectorAll(".entry")).toHaveLength(3);
});

test("keeps references without retaining captured text and lets users link different agents", () => {
  const b = setup();
  b.prompt("a", "private request here");
  b.update();
  b.board.observe({
    source: "claude-code",
    session_id: "same",
    id: "a",
    category: "prompt",
    time: new Date(NOW).toISOString(),
    payload: { message: "second session" },
  });
  b.update();
  b.click("Continue an assignment");
  const select = b.root.querySelector<HTMLSelectElement>("aside select")!;
  select.selectedIndex = 1;
  b.click("Link assignment");
  expect(b.root.querySelector("aside")?.textContent).toContain(
    "second session",
  );
  for (let i = 0; i < localStorage.length; i++)
    expect(localStorage.getItem(localStorage.key(i)!)).not.toContain(
      "private request here",
    );
  const next = setup();
  expect(next.root.querySelector("aside")?.textContent).toContain(
    "Linked work",
  );
  next.click("Unlink");
  expect(setup().root.querySelector("aside")?.textContent).not.toContain(
    "Linked work",
  );
});

test("an indexed older session can be resumed without bringing its status onto Board", () => {
  const b = setup();
  b.board.observe({
    source: "claude-code",
    session_id: "same",
    id: "anchor",
    category: "prompt",
    time: new Date(NOW - 90000000).toISOString(),
    payload: { message: "Older job" },
  });
  b.prompt("a", "Resume yesterday’s work");
  b.board.update(
    {
      warnings: [],
      sessions: [
        att({ id: "same", source: "codex", title: "Current" }),
        att({
          id: "same",
          source: "claude-code",
          title: "Archived",
          lastAgoMs: 90000000,
        }),
      ],
    },
    NOW,
    true,
  );
  expect(b.root.querySelectorAll(".entry")).toHaveLength(1);
  b.click("Continue an assignment");
  const select = b.root.querySelector<HTMLSelectElement>("aside select")!;
  expect(select.textContent).toContain("Older job");
  select.selectedIndex = 1;
  b.click("Link assignment");
  b.root
    .querySelector<HTMLButtonElement>("aside .assignment-links button")!
    .click();
  expect(b.openRequest).toHaveBeenCalledWith("same", "claude-code", "anchor");
  expect(b.root.querySelectorAll(".entry")).toHaveLength(1);
});

test("a late prompt cannot redirect an explicit join or its next continuation", () => {
  const b = setup();
  b.prompt("a", "Review audio");
  b.prompt("b", "Deploy audio", 2);
  b.update();
  b.click("Join previous assignment");
  b.prompt("late", "Earlier work", 1);
  b.prompt("c", "Try again", 3);
  b.update();
  expect(b.root.querySelector("aside")?.textContent).toContain("Deploy audio");
  expect(b.root.querySelector("aside")?.textContent).toContain("Try again");
});

test("requests have stable identities and do not multiply waiting sessions", () => {
  const { root, board, prompt, click, update } = setup();
  prompt("a", "Review the next backlog slice");
  prompt("a", "Review the next backlog slice");
  prompt(
    "b",
    "Update on pull request #946 (https://example.org), which T3 Code is watching for you:",
  );
  prompt("c", "Deploy all three merged changes");
  prompt("d", "946 merged");
  update();
  expect(root.querySelectorAll(".entry")).toHaveLength(3);
  expect(root.textContent).not.toContain("pull request");
  expect(root.textContent).toContain("1 pending");
  expect(root.querySelector("aside h2")?.textContent).toBe(
    "Deploy all three merged changes",
  );
  const prev = [...root.querySelectorAll<HTMLButtonElement>(".entry")].find(
    (e) => e.textContent?.includes("Review the next"),
  )!;
  prev.click();
  const key = board.position().key;
  expect(root.querySelector("aside")?.textContent).not.toContain("Snooze");
  click("Objectives");
  expect(board.position().key).toBe(key);
  click("Agents");
  expect(board.position().key).toBe(key);
  expect(board.selectedRef()).toEqual({ id: "same", source: "codex" });
  expect(root.textContent).toContain("Unrelated");
});

test("outcome keeps a conflicting reply and failure separate from another request", async () => {
  const b = setup();
  b.prompt("a", "Check audio");
  b.prompt("b", "Deploy checkout", 1);
  b.update();
  const step = (
    event_id: string,
    exit_code: number,
    previous_event_id?: string,
  ) => ({
    event_id,
    category: "shell",
    summary: "ran shell tool",
    exit_code,
    previous_event_id,
    outcome: exit_code ? "failed" : "ended",
  });
  const turn = {
    index: 1,
    asked: [{ event_id: "a" }],
    state: "ended",
    reply: { event_id: "reply", text: "All tests passed.", status: "captured" },
    steps: [
      step("failed", 1),
      step("other", 0),
      {
        event_id: "file",
        category: "file",
        summary: "Read",
        paths: ["audio.ts"],
        outcome: "no_result",
      },
    ],
    tools: [{ failed: 1, no_result: 1 }],
  };
  const report = {
    session_id: "same",
    sources: ["codex"],
    turns: [
      turn,
      {
        index: 2,
        asked: [{ event_id: "b" }],
        reply: {
          event_id: "other-reply",
          text: "Deployed",
          status: "captured",
        },
        steps: [step("later", 0, "failed")],
      },
    ],
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => Response.json(report)),
  );
  [...b.root.querySelectorAll<HTMLButtonElement>(".entry")]
    .find((e) => e.textContent?.includes("Check audio"))!
    .click();
  b.click("Check outcome");
  const outcome = () => b.root.querySelector(".assignment-outcome")!;
  await vi.waitFor(() =>
    expect(outcome()?.textContent).toContain("Compare reply with failure"),
  );
  expect(outcome().textContent).toContain("All tests passed.");
  expect(outcome().textContent).not.toContain("Deployed");
  expect(outcome().textContent).toContain("audio.ts");
  expect(outcome().textContent).toContain("No result captured");
  expect(outcome().querySelector('[data-event="failed"]')).toBeTruthy();
  expect(outcome().querySelector('[data-event="reply"]')).toBeTruthy();
  turn.steps.push(step("retry", 0, "failed"));
  b.click("Refresh outcome");
  await vi.waitFor(() =>
    expect(outcome().textContent).toContain("Repeat exited 0"),
  );
  expect(outcome().textContent).not.toContain("Compare reply with failure");
  expect(outcome().querySelector('[data-event="failed"]')).toBeTruthy();
  expect(outcome().querySelector('[data-event="retry"]')).toBeTruthy();
  expect(
    localStorage.getItem("firehose.requests.v1.codex\u0000same"),
  ).not.toContain("All tests passed");
});

test("outcome excludes shared turns and reports capture limits without inferring success", async () => {
  const b = setup();
  b.prompt("a", "Review audio");
  b.update();
  const report = {
    session_id: "same",
    sources: ["codex"],
    turns: [
      {
        index: 1,
        asked: [{ event_id: "a" }, { event_id: "unrelated" }],
        reply: {
          event_id: "private",
          status: "captured",
          text: "Unrelated answer",
        },
      },
    ],
    unknowns: [{ detail: "Coverage gap", count: 1 }],
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => Response.json(report)),
  );
  b.click("Check outcome");
  await vi.waitFor(() =>
    expect(b.root.textContent).toContain("Shared or unassigned"),
  );
  expect(b.root.textContent).not.toContain("Unrelated answer");
  expect(b.root.textContent).toContain("Coverage gap");
  report.sources = ["claude-code"];
  b.click("Refresh outcome");
  await vi.waitFor(() => expect(b.root.textContent).toContain("Retry outcome"));
});

test("loading earlier requests opens the selected turn, not the newest one", async () => {
  const { root, click, openRequest } = setup();
  const turns = ["Review audio", "Deploy audio"].map((text, i) => ({
    index: i + 1,
    first_time: new Date(NOW - 10000 + i).toISOString(),
    asked: [{ event_id: String(i), text, status: "captured" }],
  }));
  vi.stubGlobal(
    "fetch",
    vi.fn(async () =>
      Response.json({ session_id: "same", sources: ["codex"], turns }),
    ),
  );
  const initial = root.querySelector("aside h2")?.textContent;
  const before = root
    .querySelector(".entry[aria-pressed=true]")
    ?.getAttribute("data-key");
  expect(initial).toBe("Backlog");
  expect(before).toBeTruthy();
  click("Find requests");
  await vi.waitFor(() =>
    expect(root.querySelectorAll(".entry")).toHaveLength(3),
  );
  const row = [...root.querySelectorAll<HTMLButtonElement>(".entry")].find(
    (e) => e.textContent?.includes("Review audio"),
  )!;
  row.click();
  expect(root.querySelector("aside")?.textContent).toContain("Turn 1");
  click("Open session");
  expect(openRequest).toHaveBeenCalledWith("same", "codex", "0");
});

test("Catch up counts sessions once and restores the earlier assignment after new work arrives", () => {
  const { root, board, prompt, click, update } = setup();
  prompt("a", "Review audio");
  prompt("b", "Deploy audio", 1);
  update();
  const earlier = [...root.querySelectorAll<HTMLButtonElement>(".entry")].find(
    (e) => e.textContent?.includes("Review audio"),
  )!;
  earlier.click();
  const key = board.position().key;
  click("Catch up");
  expect(root.querySelectorAll(".entry")).toHaveLength(2);
  expect(root.querySelector("aside h2")?.textContent).toBe("Deploy audio");
  const saved = board.position();
  prompt("c", "Check playback", 2);
  update();
  expect(root.querySelector("aside h2")?.textContent).toBe("Check playback");
  expect(board.roomStatus(NOW).waiting).toBe(1);
  click("Urgency");
  expect(board.position().key).toBe(key);
  board.restorePosition(saved);
  click("Agents");
  expect(board.position().key).toBe(key);
  board.deactivate();
});

test("Summary can still name a linked assignment after its session leaves Board", () => {
  const { board, prompt, update, click, root } = setup();
  prompt("a", "Review the audio");
  update();
  click("Edit assignment");
  root.querySelector<HTMLInputElement>("aside input")!.value = "Mixer work";
  click("Save");
  board.update(
    {
      sessions: [att({ source: "codex", id: "same", lastAgoMs: 90000000 })],
      warnings: [],
    },
    NOW,
    true,
  );
  const time = new Date(NOW - 90000000).toISOString();
  const report = {
    session_id: "same",
    sources: ["codex"],
    last_time: time,
    events: 1,
    files: [],
    errors: [],
    unknowns: [],
    end: { state: "ended", open_calls: 0 },
    turns: [
      {
        index: 1,
        state: "ended" as const,
        first_time: time,
        last_time: time,
        events: 1,
        tools: [],
        steps: [],
        asked: [
          {
            event_id: "a",
            status: "captured" as const,
            text: "Review the audio",
          },
        ],
      },
    ],
  };
  expect(board.rememberRequests(report)?.get("a")).toBe("Mixer work");
  expect(
    board.rememberRequests({ ...report, sources: ["claude-code"] })?.get("a"),
  ).not.toBe("Mixer work");
  expect(root.querySelectorAll(".entry")).toHaveLength(0);
});

test("local assignment edits survive reload and are scoped to the original request", () => {
  const { root, prompt, click, update } = setup();
  prompt("a", "Review the next backlog slice");
  update();
  click("Edit assignment");
  const fields = root.querySelectorAll<HTMLInputElement>("aside input");
  fields[0].value = "Review audio";
  fields[1].value = "Streaming";
  click("Save");
  expect(root.querySelector("aside h2")?.textContent).toBe("Review audio");
  expect(root.querySelector("aside")?.textContent).toContain(
    "Review the next backlog slice",
  );
  const next = setup();
  next.prompt("a", "Review the next backlog slice");
  next.update();
  next.click("Objectives");
  expect(next.root.textContent).toContain("Streaming");
  expect(next.root.textContent).toContain("Review audio");
  expect(next.root.textContent).toContain("Unrelated");
});

test("opening a waiting session hands over its pending request, with the assignment prompt when one is known", () => {
  const { root, click, openRequest, prompt, update } = setup();
  const waiting = () => expect.objectContaining({ event_id: "e-same-request-30000", kind: "request" });
  click("Open session");
  expect(openRequest).toHaveBeenLastCalledWith("same", "codex", undefined, waiting());
  prompt("anchor", "Fix the backlog");
  update();
  expect(root.querySelector("aside h2")?.textContent).toBe("Fix the backlog");
  click("Open session");
  expect(openRequest).toHaveBeenLastCalledWith("same", "codex", "anchor", waiting());
});
