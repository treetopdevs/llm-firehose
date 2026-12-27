// @vitest-environment happy-dom
import { test, expect, vi, afterEach } from "vitest";
import { att, NOW } from "../fleet/model.fixtures";
import { createBoard } from "./index";
import { linkedGroup } from "./review";
import { createAssignments } from "./assignments";
import { fromLocal } from "./model";

afterEach(() => {
  localStorage.clear();
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});
function setup(linked = false) {
  const board = createBoard(vi.fn());
  const { root } = board;
  document.body.append(root);
  const session = att({
    id: "shared",
    source: "codex",
    agent: "Codex",
    state: "done",
  });
  const peer = att({
    id: "shared",
    source: "claude-code",
    agent: "Claude",
    waitMs: 5000,
  });
  const update = (s = session) =>
    board.update(
      { sessions: linked ? [s, peer] : [s], warnings: [] },
      NOW,
      true,
    );
  board.activate();
  for (const s of linked ? [session, peer] : [session])
    board.observe({
      category: "prompt",
      id: "prompt",
      source: s.source,
      session_id: s.id,
      time: new Date(NOW - 90000).toISOString(),
      payload: { message: "Investigate " + s.agent },
    });
  update();
  function click(label: string) {
    const button = [...root.querySelectorAll("button")].find(
      (b) => b.textContent === label,
    );
    expect(button, label).toBeTruthy();
    button!.click();
  }
  return { board, root, click, update, session };
}
test("review and archive survive restart, reopen restores work and new requests resurface", () => {
  const b = setup();
  expect(b.root.textContent).toContain("Ready to review");
  b.click("Mark reviewed");
  const next = setup();
  expect(next.root.textContent).toContain("Reviewed");
  next.click("Archive");
  const restored = setup();
  expect(restored.root.querySelector(".entry")).toBeNull();
  restored.click("Show archived");
  restored.click("Reopen");
  expect(restored.root.querySelector(".entry")?.textContent).toContain(
    "Reopened",
  );
  restored.click("Archive");
  restored.update(att({ id: "shared", source: "codex", waitMs: 1000 }));
  expect(restored.root.textContent).toContain("Needs you");
  expect(restored.root.querySelector(".entry")?.textContent).not.toContain(
    "Archived",
  );
});
test("linked outcomes preserve source, question, independent failures and review state", async () => {
  const b = setup(true);
  b.click("Continue an assignment");
  b.root.querySelector<HTMLSelectElement>("aside select")!.selectedIndex = 1;
  b.click("Link assignment");
  const fetch = vi.fn(async (url: string) => {
    const source = String(url).includes("source=codex")
      ? "codex"
      : "claude-code";
    return Response.json({
      session_id: "shared",
      sources: [source],
      turns: [
        {
          index: 1,
          state: source === "claude-code" ? "no_end_captured" : "ended",
          asked: [{ event_id: "prompt" }],
          reply: {
            status: "captured",
            text: source + " reply",
            event_id: "reply",
          },
          steps:
            source === "codex"
              ? [
                  {
                    event_id: "failure",
                    category: "shell",
                    summary: "deploy",
                    outcome: "failed",
                  },
                ]
              : [],
        },
      ],
    });
  });
  vi.stubGlobal("fetch", fetch);
  b.click("Check linked outcomes");
  const group = () => b.root.querySelector(".linked-outcomes")!;
  await vi.waitFor(() =>
    expect(group()?.textContent).toContain("1 with failures"),
  );
  expect(fetch).toHaveBeenCalledTimes(2);
  expect(group().textContent).toContain("1 waiting");
  expect(group().textContent).toContain("1 incomplete");
  expect(group().textContent).toContain("codex reply");
  expect(group().textContent).toContain("claude-code reply");
  const reply = group().querySelectorAll<HTMLDetailsElement>(
    'details[data-event="reply"]',
  );
  reply[1].open = true;
  const parent = reply[1].parentElement!.closest("details")!;
  parent.open = true;
  const position = b.board.position();
  parent.open = false;
  reply[1].open = false;
  b.board.restorePosition(position);
  expect(parent.open).toBe(true);
  expect(reply[1].open).toBe(true);
  expect(reply[0].open).toBe(false);
  fetch.mockRejectedValueOnce(new Error("unavailable"));
  b.click("Check linked outcomes");
  await vi.waitFor(() =>
    expect(group().textContent).toContain("Unable to read session"),
  );
  expect(group().textContent).toContain("codex reply");
  expect(group().textContent).not.toContain("claude-code reply");
  expect(group().textContent).toContain("1 waiting");
  b.click("Unlink");
  expect(group()).toBeNull();
});

test("indirect and cyclic links count each assignment only once", () => {
  const members = createAssignments().project(
    ["a", "b", "c"].map((id) => fromLocal(att({ id }), NOW, false)),
  );
  const [a, b, c] = members;
  a.assignment!.links = [b.key];
  b.assignment!.links = [a.key, c.key, c.key];
  c.assignment!.links = [a.key, "missing"];
  expect(linkedGroup(a, members)).toEqual({ members, missing: 1 });
});
