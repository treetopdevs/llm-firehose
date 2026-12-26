// @vitest-environment happy-dom
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { att, NOW } from "../fleet/model.fixtures";
import { createBoard } from "./index";
import { createRoomMode } from "./room";

const oldest = att({
  id: "secret-id",
  agent: "private-agent",
  source: "codex",
  cwd: "/sensitive/path",
  title: "confidential work",
  waitMs: 480000,
  lastAgoMs: 1000,
});
const newer = att({ id: "second", waitMs: 20000, state: "failed" });
const working = att({ id: "other" });
function setup() {
  const snoozed = new Set<string>();
  const board = createBoard(vi.fn(), { snoozed: (s) => snoozed.has(s.id) });
  const update = (sessions = [oldest, newer, working], fresh = true) =>
    board.update({ sessions, warnings: [] }, Date.now(), fresh);
  board.activate();
  const host = document.createElement("div");
  document.body.append(host);
  const room = createRoomMode(host, board.roomStatus);
  const click = (name: string) =>
    [...host.querySelectorAll("button")]
      .find((b) => b.textContent === name)!
      .click();
  const exit = () => {
    click("Exit room mode");
    click("Show full app");
  };
  return { board, room, host, click, update, snoozed, exit };
}
beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(NOW);
});
afterEach(() => {
  document.body.replaceChildren();
  window.sessionStorage.clear();
  vi.useRealTimers();
});

test("room ignores the Board search, hides private strings including attributes, and honors snoozes", () => {
  const { board, room, host, click, update, snoozed, exit } = setup();
  update();
  const input = board.root.querySelector("input")!;
  input.value = "missing";
  input.dispatchEvent(new Event("input"));
  room.open();
  expect(host.textContent).toContain("2 waiting");
  expect(host.textContent).toContain("8m");
  for (const text of [
    oldest.id,
    oldest.cwd!,
    oldest.agent!,
    oldest.title!,
    oldest.pending!.summary,
    oldest.last.summary,
    "codex",
  ])
    expect(host.innerHTML).not.toContain(text);
  click("Show request for 15s");
  expect(host.textContent).toContain(oldest.pending!.summary);
  expect(host.textContent).not.toContain(oldest.title);
  snoozed.add(oldest.id);
  update();
  room.refresh();
  expect(host.textContent).not.toContain(oldest.pending!.summary);
  expect(host.textContent).toContain("1 waiting");
  expect(host.textContent).toContain("1 snoozed");
  expect(host.textContent).toContain("Oldest failure");
  exit();
  expect(input.value).toBe("missing");
  expect(vi.getTimerCount()).toBe(0);
});

test("automatically hides the revealed question on timeout, blur, Escape, or replacement, including the same episode", () => {
  const { room, host, click, update, exit } = setup();
  update();
  room.open();
  for (const hide of [
    () => vi.advanceTimersByTime(15000),
    () => window.dispatchEvent(new Event("blur")),
    () =>
      document.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      ),
    () => {
      update([
        {
          ...oldest,
          pending: { ...oldest.pending!, summary: "replacement secret" },
        },
      ]);
      room.refresh();
    },
  ]) {
    click("Show request for 15s");
    expect(host.textContent).toContain(oldest.pending!.summary);
    hide();
    expect(host.textContent).not.toContain(oldest.pending!.summary);
    expect(host.textContent).not.toContain("replacement secret");
    expect(host.querySelector("dialog[open]")).not.toBeNull();
  }
  exit();
});

test("room reload restores the mask only, and Escape cancels exit", () => {
  const { room, host, update, click, exit } = setup();
  update();
  room.open();
  click("Show request for 15s");
  const saved = Object.entries(window.sessionStorage);
  expect(JSON.stringify(saved)).not.toContain(oldest.pending!.summary);
  click("Exit room mode");
  document.dispatchEvent(
    new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
  );
  expect(host.querySelector(".room-confirm")?.hasAttribute("hidden")).toBe(
    true,
  );
  exit();
  for (const [key, value] of saved) window.sessionStorage.setItem(key, value);
  room.resume();
  expect(host.textContent).toContain("2 waiting");
  expect(host.innerHTML).not.toContain(oldest.pending!.summary);
  exit();
  room.resume();
  expect(host.querySelector("dialog")).toBeNull();
});

test("distinguishes unavailable data from quiet and shares the catch-up mark", () => {
  const { room, host, update, exit } = setup();
  room.open();
  expect(host.textContent).toContain("Waiting for data");
  update([working]);
  room.refresh();
  expect(host.textContent).toContain("No requests");
  update([{ ...working, state: "done" }]);
  room.refresh();
  expect(host.querySelector(".room-finished")?.textContent).toContain("1");
  vi.advanceTimersByTime(61000);
  expect(host.textContent).toContain("Updates delayed");
  expect(host.textContent).not.toContain("No requests");
  update([], false);
  room.refresh();
  expect(host.textContent).toContain("Offline");
  exit();
});
