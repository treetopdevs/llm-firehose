// @vitest-environment happy-dom
import { test, expect, vi, afterEach } from "vitest";
import { att, NOW } from "../fleet/model.fixtures";
import { createBoard } from "./index";
const id = "22222222-2222-4222-8222-222222222222";
const source = "codex";
const url = "t3code://threads/" + id + "/" + id;
const first = att({
  id,
  source,
  title: "Mixer",
  cwd: "/work/audio",
  waitMs: 120000,
});
const second = att({
  id: "second",
  source: "claude-code",
  waitMs: 30000,
  state: "failed",
});
afterEach(() => {
  document.body.replaceChildren();
  localStorage.clear();
});
function setup(lookup = vi.fn(async () => url)) {
  const run = vi.fn(),
    launch = vi.fn(async () => {});
  const board = createBoard(vi.fn(), {
    run,
    returnToAgent: { lookup, launch, desktop: true },
    requests: {
      location: () => "Audio",
      inspect: vi.fn(),
      empty: () => "Quiet",
    },
  });
  document.body.append(board.root);
  board.activate();
  const update = (sessions = [second, first]) =>
    board.update({ sessions, warnings: [] }, NOW, true);
  update();
  const click = (key: string) =>
    board.root
      .querySelector<HTMLButtonElement>('[data-key="' + key + '"]')!
      .click();
  return { board, root: board.root, update, lookup, launch, run, click };
}
test("an earlier assignment can reopen its agent without inheriting the current decision", () => {
  const board = createBoard(vi.fn(), { run: vi.fn() });
  board.activate();
  for (const [i, message] of ["Review the mix", "Deploy the mix"].entries()) {
    board.observe({
      source,
      session_id: id,
      id: String(i),
      category: "prompt",
      time: new Date(NOW - 150000 + i).toISOString(),
      payload: { message },
    });
  }
  board.update({ sessions: [first], warnings: [] }, NOW, true);
  const earlier = [
    ...board.root.querySelectorAll<HTMLButtonElement>(".entry"),
  ].find((b) => b.textContent?.includes("Review the mix"))!;
  earlier.click();
  expect(board.root.querySelector("aside .decision")).toBeNull();
  expect(
    board.root.querySelector('aside [data-key="go-agent"]'),
  ).not.toBeNull();
  board.deactivate();
});

test("reviewing context only shows matching events before this interruption", async () => {
  const fetcher = vi.fn(async () =>
    Response.json([
      {
        source,
        session_id: id,
        id: "past",
        time: new Date(NOW - 180000).toISOString(),
        summary: "Opened audio settings",
      },
      {
        source: "claude-code",
        session_id: id,
        id: "other",
        summary: "Wrong agent",
      },
      {
        source,
        session_id: id,
        id: first.pending!.event_id,
        summary: "Question",
      },
      { source, session_id: id, id: "later", summary: "Later activity" },
    ]),
  );
  vi.stubGlobal("fetch", fetcher);
  try {
    const { click, root } = setup();
    expect(fetcher).not.toHaveBeenCalled();
    click("review-context");
    await vi.waitFor(() =>
      expect(root.textContent).toContain("Opened audio settings"),
    );
    expect(root.textContent).not.toContain("Wrong agent");
    expect(root.textContent).not.toContain("Later activity");
    expect(fetcher).toHaveBeenCalledWith(
      expect.stringContaining("/sessions/" + id + "?view=timeline"),
      expect.anything(),
    );
  } finally {
    vi.unstubAllGlobals();
  }
});

test("decision queue describes the oldest permission, opens only its agent and keeps the selection", async () => {
  const { board, root, lookup, launch, run, click } = setup();
  expect(root.querySelector("aside")?.textContent).toContain(
    "Permission requested",
  );
  expect(root.querySelector("aside")?.textContent).toContain(
    first.last.summary,
  );
  expect(lookup).not.toHaveBeenCalled();
  const before = board.position();
  click("go-agent");
  await vi.waitFor(() => expect(launch).toHaveBeenCalledWith(url));
  expect(lookup).toHaveBeenCalledWith(source, id);
  expect(board.position().key).toBe(before.key);
  expect(run).not.toHaveBeenCalled();
  click("Next request");
  expect(root.querySelector("aside")?.textContent).toContain(
    "Failure reported",
  );
});
test("unmatched agent keeps the resume command and explicit folder actions", async () => {
  const { root, click, launch, run } = setup(vi.fn(async () => ""));
  click("go-agent");
  await vi.waitFor(() =>
    expect(root.textContent).toContain("No unique T3 thread"),
  );
  expect(launch).not.toHaveBeenCalled();
  click("copy-resume");
  expect(run).toHaveBeenCalledWith(
    { type: "copy", text: "codex resume " + id },
    "Copy resume command",
  );
  click("agent-editor");
  expect(run).toHaveBeenCalledWith(
    { type: "open", kind: "editor", path: "/work/audio" },
    expect.any(String),
  );
});
test("a lookup cannot redirect a new selection or open an arbitrary URL", async () => {
  let finish!: (s: string) => void;
  const { click, launch, update } = setup(
    vi.fn(() => new Promise<string>((r) => (finish = r))),
  );
  click("go-agent");
  update([second]);
  finish(url);
  await Promise.resolve();
  expect(launch).not.toHaveBeenCalled();
  update([first]);
  click("go-agent");
  finish(url + "?prompt=bad");
  await Promise.resolve();
  expect(launch).not.toHaveBeenCalled();
});
