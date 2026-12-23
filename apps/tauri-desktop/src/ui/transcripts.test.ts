// @vitest-environment happy-dom
import { afterEach, expect, test, vi } from "vitest";
import { sessions, sessionTranscript, type TranscriptLine } from "../api";
import { createScope } from "../scope";
import { createTranscripts } from "./transcripts";

vi.mock("../api", () => ({ sessions: vi.fn(), sessionTranscript: vi.fn() }));

const when = "2026-12-22T11:00:00Z";
const thread = (id: string, source = "codex") => ({
  id, source, title: id, first_time: when, last_time: when, events: 10,
});
const lines = [
  { id: "a", role: "user", text: "Hello" },
  { id: "b", role: "assistant", text: "Good morning" },
] as const;

afterEach(() => {
  vi.useRealTimers();
  vi.resetAllMocks();
});

test("opens the scoped thread across pages and ignores a superseded response", async () => {
  const store = createScope();
  store.narrow({ session: { id: "older", source: "claude-code" } });
  vi.mocked(sessions).mockResolvedValue([...Array.from({length: 100}, (_, n) => thread(String(n))), thread("older", "claude-code")]);
  let finish!: (value: TranscriptLine[]) => void;
  vi.mocked(sessionTranscript).mockReturnValueOnce(new Promise(resolve => { finish = resolve; })).mockResolvedValue([...lines]);
  const open = vi.fn();
  const panel = createTranscripts(store, open);
  await panel.refresh();
  expect(sessionTranscript).toHaveBeenCalledWith("older", "claude-code", expect.any(AbortSignal));
  expect(panel.root.querySelector(".thread-row[aria-current]")?.textContent).toContain("older");
  expect(panel.root.querySelectorAll(".thread-row").length).toBeLessThan(100);
  panel.root.querySelector<HTMLButtonElement>(".thread-row:not([aria-current])")!.click();
  expect(vi.mocked(sessionTranscript).mock.calls[0][2].aborted).toBe(true);
  finish([{ id: "stale", role: "user", text: "Obsolete thread" }]);
  await Promise.resolve();
  expect(panel.root.textContent).not.toContain("Obsolete thread");
  expect(panel.root.querySelector(".thread-row[aria-current]")?.textContent).toContain("0");
  expect(panel.root.querySelector<HTMLElement>(".thread-controls")!.hidden).toBe(false);
  expect(panel.root.querySelector(".thread-messages")?.textContent).toContain("Good morning");
  panel.root.querySelector<HTMLButtonElement>(".thread-head strong + button")!.click();
  expect(open).toHaveBeenCalledWith("0", "codex");
  panel.deactivate();
});

test("the thread reader identifies messages omitted at capture", async () => {
  vi.mocked(sessions).mockResolvedValue([thread("a")]);
  vi.mocked(sessionTranscript).mockResolvedValue([{ id: "a", role: "user", text: "", omitted: "size_limit" }]);
  const panel = createTranscripts(createScope(), vi.fn());
  await panel.refresh();
  expect(panel.root.querySelector(".thread-messages li")?.textContent).toContain("8 MiB");
  expect(panel.root.textContent).not.toContain("1 captured message");
});

test("play advances by message, stops at the last, and leaving clears the timer and chat", async () => {
  vi.useFakeTimers();
  vi.mocked(sessions).mockResolvedValue([thread("a")]);
  vi.mocked(sessionTranscript).mockResolvedValue([...lines]);
  const panel = createTranscripts(createScope(), vi.fn());
  await panel.refresh();
  const play = [...panel.root.querySelectorAll("button")].find(b => b.textContent === "Play")!;
  const current = () => panel.root.querySelector("li[aria-current]")?.textContent;
  play.click();
  expect(current()).toContain("Hello");
  vi.advanceTimersByTime(3000);
  expect(current()).toContain("Good morning");
  expect(play.textContent).toBe("Play");
  play.click();
  expect(current()).toContain("Hello");
  panel.deactivate();
  expect(vi.getTimerCount()).toBe(0);
  expect(panel.root.textContent).not.toContain("Good morning");
});
