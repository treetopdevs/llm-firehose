// @vitest-environment happy-dom
import { afterEach, expect, test, vi } from "vitest";
import { att, NOW } from "../fleet/model.fixtures";
import { createBoard } from "./index";
import { createAssignments } from "./assignments";

const a = att({
  id: "one",
  source: "codex",
  title: "Private mixer",
  cwd: "/private/path",
  waitMs: 30000,
});
const b = att({ id: "one", source: "claude-code", title: "Other work" });
function mount(assignments = createAssignments(), queue = false) {
  const board = createBoard(vi.fn(), {
    assignments,
    requests: queue
      ? { inspect: vi.fn(), location: () => "Work", empty: () => "Quiet" }
      : undefined,
  });
  const root = board.root;
  document.body.append(root);
  board.activate();
  const update = (sessions = [a, b], fresh = true) =>
    board.update({ sessions, warnings: [] }, NOW, fresh);
  const click = (key: string) => {
    const button = [...root.querySelectorAll("button")].find(
      (x) => x.dataset.key === key,
    );
    expect(button, key).toBeTruthy();
    button!.click();
  };
  const prompt = (id: string, message: string, offset = 0) =>
    board.observe({
      source: a.source,
      session_id: a.id,
      id,
      category: "prompt",
      time: new Date(NOW - 60000 + offset).toISOString(),
      payload: { message },
    });
  const rows = () =>
    [...root.querySelectorAll(".entry")].map((r) => r.textContent!);
  const detail = () => root.querySelector("aside")?.textContent;
  update();
  return { board, root, click, rows, detail, update, prompt };
}
afterEach(() => {
  document.body.replaceChildren();
  vi.unstubAllGlobals();
  localStorage.clear();
  vi.restoreAllMocks();
});

test("reviewing is explicit, local and independent of pending requests and the global mark", () => {
  const x = mount();
  x.click("review-reviewed");
  expect(x.rows()).toHaveLength(0);
  x.click("review-all");
  x.click("mark-reviewed");
  expect(x.board.roomStatus(NOW).waiting).toBe(1);
  expect(x.detail()).toContain("Reviewed");
  x.click("Mark now");
  x.click("review-reviewed");
  expect(x.rows()).toHaveLength(1);
  for (const secret of [a.title!, a.cwd!, a.last.summary, a.pending!.summary])
    expect(JSON.stringify(localStorage)).not.toContain(secret);
  const y = mount();
  y.click("review-todo");
  expect(y.rows()).toHaveLength(1);
  expect(y.rows()[0]).toContain("Other work");
  y.click("review-all");
  y.update([
    {
      ...a,
      events: a.events + 3,
      last: { ...a.last, event_id: "next", summary: "Updated volume" },
    },
    b,
  ]);
  y.click("Catch up");
  y.click("review-updated");
  expect(y.rows()).toHaveLength(1);
  expect(y.detail()).toContain("3 new events");
  expect(y.detail()).toContain("Updated volume");
  y.click("mark-reviewed");
  expect(y.rows()).toHaveLength(0);
  y.click("review-reviewed");
  y.click("reopen");
  expect(y.rows()).toHaveLength(0);
});

test("watch and later follow a specific assignment through follow-ups, search and Back", () => {
  const x = mount();
  x.prompt("first", "Fix the mixer");
  x.update();
  x.click("watch");
  x.click("later");
  x.click("review-watching");
  const saved = x.board.position();
  x.click("review-all");
  x.prompt("follow", "Try again", 1);
  x.update();
  x.board.restorePosition(saved);
  expect(x.rows()).toHaveLength(1);
  expect(x.detail()).toContain("Try again");
  x.prompt("new", "Publish the release", 2);
  x.update();
  expect(x.rows()).toHaveLength(1);
  expect(x.rows()[0]).toContain("Fix the mixer");
  x.click("review-later");
  expect(x.rows()).toHaveLength(1);
  x.click("mark-reviewed");
  expect(x.rows()).toHaveLength(0);
  x.click("review-watching");
  expect(x.rows()).toHaveLength(1);
  x.click("watch");
  expect(x.rows()).toHaveLength(0);
  x.click("review-todo");
  expect(x.rows().some((s) => s.includes("Publish the release"))).toBe(true);
  expect(x.board.roomStatus(NOW).waiting).toBe(1);
  x.board.deactivate();
});

test("saved work remains retrievable beyond 24 hours without changing Room mode totals", () => {
  const x = mount();
  x.click("watch");
  x.click("later");
  const y = mount();
  y.update([
    att({ id: a.id, source: a.source, title: a.title, lastAgoMs: 90000000 }),
    b,
  ]);
  expect(y.rows()).toHaveLength(1);
  y.click("review-watching");
  expect(y.rows()[0]).toContain("Private mixer");
  y.click("review-later");
  expect(y.rows()).toHaveLength(1);
  expect(y.board.roomStatus(NOW).working).toBe(1);
  y.click("review-all");
  expect(y.rows()).toHaveLength(1);
});

test("Needs you shares assignment reviews, keeps the interruption and never inherits review filters", () => {
  const shared = createAssignments();
  const x = mount(shared);
  x.prompt("first", "Fix the mixer");
  x.update();
  x.click("later");
  const queue = mount(shared, true);
  queue.update([a]);
  expect(queue.detail()).toContain("Saved for later");
  queue.click("mark-reviewed");
  expect(queue.rows()).toHaveLength(1);
  expect(queue.root.querySelector(".decision")).not.toBeNull();
  x.click("Catch up");
  x.click("review-reviewed");
  expect(x.rows()).toHaveLength(1);
  x.board.deactivate();
});

test("loading the request behind a session preserves its review and watch without marking later work", () => {
  const x = mount();
  x.click("watch");
  x.click("mark-reviewed");
  x.prompt("anchor", "Fix mixer");
  x.update();
  x.click("review-reviewed");
  expect(x.rows()).toHaveLength(1);
  expect(x.rows()[0]).toContain("Fix mixer");
  x.prompt("later", "Publish release", 100000);
  x.update();
  x.click("review-watching");
  expect(x.rows()).toHaveLength(1);
  expect(x.rows()[0]).toContain("Fix mixer");
  x.board.deactivate();
});

test("a new request and a follow-up resurface a reviewed assignment", () => {
  const x = mount();
  x.prompt("anchor", "Fix mixer");
  x.update();
  x.click("mark-reviewed");
  x.click("review-updated");
  expect(x.rows()).toHaveLength(0);
  x.prompt("follow", "Try again", 1000);
  x.update();
  expect(x.detail()).toContain("Follow-ups changed");
  x.click("mark-reviewed");
  x.update([{ ...a, pending: { ...a.pending!, event_id: "next" } }, b]);
  expect(x.detail()).toContain("New request");
  x.board.deactivate();
});

test("changing a local label or snoozing does not count as new captured activity", () => {
  let snoozed = false;
  const board = createBoard(vi.fn(), { snoozed: () => snoozed });
  board.activate();
  const update = (s: typeof a) =>
    board.update({ sessions: [s], warnings: [] }, NOW, true);
  update(a);
  board.root
    .querySelector<HTMLButtonElement>('[data-key="mark-reviewed"]')!
    .click();
  snoozed = true;
  update({ ...a, title: "Renamed session" });
  expect(board.root.querySelector(".review-delta")).toBeNull();
  expect(board.root.querySelector('[data-key="reopen"]')).not.toBeNull();
  expect(board.roomStatus(NOW).snoozed).toBe(1);
});

test("the review filters keep search and show archived watches only when requested", () => {
  const x = mount();
  x.prompt("first", "Inspect microphone");
  x.update([{ ...a, pending: undefined, state: "done" }, b]);
  const search = x.root.querySelector("input")!;
  search.value = "microphone";
  search.dispatchEvent(new Event("input"));
  x.click("watch");
  x.click("archive");
  x.click("review-watching");
  expect(x.rows()).toHaveLength(0);
  x.click("Show archived");
  expect(x.rows()).toHaveLength(1);
  expect(search.value).toBe("microphone");
  x.board.deactivate();
});

test("a failed write never claims that an assignment was reviewed", () => {
  const x = mount();
  vi.stubGlobal("localStorage", {
    getItem: () => null,
    setItem: () => {
      throw Error("full");
    },
  });
  x.click("mark-reviewed");
  expect(x.root.textContent).toContain("Could not save");
  expect(x.root.querySelector('[data-key="mark-reviewed"]')).toBeTruthy();
});
