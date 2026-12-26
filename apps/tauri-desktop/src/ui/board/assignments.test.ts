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
  const prompt = (id: string, message: string) =>
    board.observe({
      source: s.source,
      session_id: s.id,
      id,
      category: "prompt",
      time: new Date(NOW - 60000).toISOString(),
      payload: { message },
    });
  const click = (text: string) =>
    [...board.root.querySelectorAll("button")]
      .find((b) => b.textContent === text)!
      .click();
  return { board, update, prompt, click, root: board.root, openRequest };
}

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
