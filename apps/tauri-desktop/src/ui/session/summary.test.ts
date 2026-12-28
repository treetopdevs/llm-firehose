// @vitest-environment happy-dom
import { afterEach, expect, test, vi } from "vitest";
import { createSummary } from "./summary";

const ref = { source: "claude-code", id: "a/b ?" };
const time = "2026-12-25T14:01:02Z";
const turn = {
  index: 1,
  first_time: time,
  last_time: time,
  state: "ended",
  events: 3,
  asked: [{ event_id: "p1", text: "Fix the mixer", status: "captured" }],
  reply: { event_id: "r1", text: "Updated mixer.ts", status: "truncated" },
  steps: [
    {
      event_id: "call1",
      time,
      category: "file",
      summary: "Edit mixer.ts",
      outcome: "ended",
    },
  ],
  tools: [{ name: "Edit", calls: 1, failed: 0, no_result: 0 }],
};
const report = {
  session_id: ref.id,
  sources: [ref.source],
  first_time: time,
  last_time: time,
  events: 7,
  grouping: "turns",
  turns: [
    turn,
    {
      ...turn,
      index: 2,
      asked: [{ status: "digested", event_id: "p2" }],
      reply: undefined,
      state: "no_end_captured",
    },
  ],
  files: [{ path: "src/mixer.ts", calls: 1, failed: 0, turns: [1] }],
  errors: [
    {
      summary: "Audio timeout",
      count: 2,
      recurred: true,
      turns: [1, 2],
      event_ids: ["e1", "e2"],
    },
  ],
  end: {
    state: "no_end_captured",
    open_calls: 1,
    summary: "Waiting for input",
  },
  unknowns: [{ detail: "no session start record was captured", count: 0 }],
};
afterEach(() => {
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});

test("a saved assignment name never substitutes for unavailable request text", async () => {
  vi.stubGlobal("fetch",vi.fn(async()=>Response.json(report)));
  const panel=createSummary(undefined,()=>new Map([["p2","Private local name"]]));
  await panel.open(ref);
  expect(panel.root.textContent).toContain("stored as a digest");
  expect(panel.root.textContent).not.toContain("Private local name");
});

test("assignment links match by prompt event id",async()=>{
  vi.stubGlobal("fetch",vi.fn(async()=>Response.json(report)));
  const panel=createSummary();
  panel.focusRequest(ref,"p1");
  await panel.open(ref);
  expect(panel.root.querySelector(".summary-turn")?.textContent).toContain("Fix the mixer");
});

test("opens the latest turn, separates missing evidence from results and lets a reader inspect older turns", async () => {
  const fetcher = vi.fn(async (_url: string) => Response.json(report));
  vi.stubGlobal("fetch", fetcher);
  const panel = createSummary();
  document.body.append(panel.root);
  await panel.open(ref);
  expect(fetcher.mock.calls[0][0]).toContain(
    "/sessions/a%2Fb%20%3F/autopsy?source=claude-code",
  );
  const text = () => panel.root.textContent!;
  for (const part of [
    "digest",
    "No reply",
    "No ending",
    "1 call",
    "Audio timeout",
    "src/mixer.ts",
    report.unknowns[0].detail,
  ])
    expect(text()).toContain(part);
  expect(panel.root.querySelector(".summary-turn")?.textContent).not.toContain(
    "Updated mixer.ts",
  );
  panel.root
    .querySelector<HTMLButtonElement>('[aria-label="Previous turn"]')!
    .click();
  expect(text()).toContain("Fix the mixer");
  expect(text()).toContain("Updated mixer.ts");
  expect(text()).toContain("truncated");
  expect(text()).toContain("Edit mixer.ts");
  expect(fetcher).toHaveBeenCalledTimes(1);
});

test("only loads evidence on demand and rejects a record from another source", async () => {
  const fetcher = vi
    .fn()
    .mockResolvedValueOnce(Response.json(report))
    .mockResolvedValueOnce(
      Response.json({
        id: "call1",
        source: "codex",
        session_id: ref.id,
        summary: "wrong record",
      }),
    );
  vi.stubGlobal("fetch", fetcher);
  const panel = createSummary();
  await panel.open(ref);
  expect(fetcher).toHaveBeenCalledTimes(1);
  const detail = panel.root.querySelector("details")!;
  detail.open = true;
  detail.dispatchEvent(new Event("toggle"));
  await vi.waitFor(() =>
    expect(detail.textContent).toContain("Event unavailable"),
  );
  expect(detail.textContent).not.toContain("wrong record");
});

test.each([
  [400, "specific source"],
  [404, "No report"],
] as const)("explains a %s response and retries", async (status, reason) => {
  vi.stubGlobal(
    "fetch",
    vi
      .fn()
      .mockResolvedValueOnce(new Response("", { status }))
      .mockResolvedValueOnce(Response.json(report)),
  );
  const panel = createSummary();
  await panel.open(ref);
  expect(panel.root.textContent).toContain(reason);
  panel.root.querySelector("button")!.click();
  await vi.waitFor(() =>
    expect(panel.root.textContent).toContain("Audio timeout"),
  );
});

test("follow a file from a turn and restore that turn with its evidence expanded", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => Response.json(report)),
  );
  const file = vi.fn();
  const panel = createSummary(file);
  await panel.open(ref);
  panel.root
    .querySelector<HTMLButtonElement>('[aria-label="Previous turn"]')!
    .click();
  panel.root.querySelector("details")!.open = true;
  panel.root.querySelector<HTMLButtonElement>(".summary-file")!.click();
  expect(file).toHaveBeenCalledWith("src/mixer.ts");
  const saved = panel.position();
  panel.deactivate();
  panel.restore(saved);
  await panel.open(ref);
  expect(panel.root.querySelector("select")?.value).toBe("1");
  expect(panel.root.querySelector("details")?.open).toBe(true);
});

test("unassigned activity remains readable without inventing a turn", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () =>
      Response.json({
        ...report,
        turns: [],
        grouping: "none",
        unassigned: { ...turn, index: 0 },
      }),
    ),
  );
  const panel = createSummary();
  await panel.open(ref);
  expect(panel.root.textContent).toContain("Outside turns");
  expect(panel.root.textContent).toContain("Fix the mixer");
  expect(panel.root.textContent).not.toContain("Turn 0");
});

test("leaving aborts a scan and an obsolete or wrong-source report cannot replace the selected session", async () => {
  let finish!: (value: Response) => void;
  let signal!: AbortSignal;
  vi.stubGlobal(
    "fetch",
    vi.fn((_url: string, options: RequestInit) => {
      signal = options.signal!;
      return new Promise<Response>((resolve) => {
        finish = resolve;
      });
    }),
  );
  const panel = createSummary();
  const old = panel.open(ref);
  const resolveOld = finish;
  const oldSignal = signal;
  const other = panel.open({ ...ref, source: "codex" });
  expect(oldSignal.aborted).toBe(true);
  finish(Response.json(report));
  await other;
  resolveOld(Response.json(report));
  await old;
  expect(panel.root.textContent).not.toContain("Audio timeout");
  expect(panel.root.textContent).toContain("Retry");
  const pending = panel.open(ref);
  panel.deactivate();
  expect(signal.aborted).toBe(true);
  finish(Response.json(report));
  await pending;
  expect(panel.root.textContent).not.toContain("Audio timeout");
});

const at = (s: number) => new Date(Date.parse(time) + s * 1000).toISOString();
const spaced = {
  ...report,
  turns: [
    { ...turn, first_time: at(0), last_time: at(60) },
    { ...report.turns[1], first_time: at(120), last_time: at(180) },
  ],
};
const pending = (event_id: string, when: string) => ({
  event_id, source: ref.source, kind: "request", summary: "Run: rm -rf build", time: when, observed_at: when,
});

test("a session opened from a pending request shows that event in its turn, already expanded", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json(spaced)));
  const panel = createSummary();
  document.body.append(panel.root);
  panel.focusRequest(ref, undefined, pending("call1", at(30)));
  await panel.open(ref);
  expect(panel.root.querySelector("select")?.value).toBe("1");
  const step = panel.root.querySelector<HTMLDetailsElement>("details[data-event=call1]")!;
  expect(step.open).toBe(true);
  expect(panel.root.querySelectorAll("details[data-event=call1]")).toHaveLength(1);
  expect(document.activeElement).toBe(step.querySelector("summary"));
});

test("a pending event the report left out is placed by time and stays one click from its evidence", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json(spaced)));
  const panel = createSummary();
  document.body.append(panel.root);
  panel.focusRequest(ref, "p2", pending("q9", at(40)));
  await panel.open(ref);
  expect(panel.root.querySelector("select")?.value).toBe("1");
  const receipt = panel.root.querySelector<HTMLDetailsElement>(".summary-turn details[data-event=q9]")!;
  expect(receipt.open).toBe(true);
  expect(receipt.textContent).toContain("Request · Run: rm -rf build");
  panel.root.querySelector<HTMLButtonElement>("[aria-label=\"Next turn\"]")!.click();
  expect(panel.root.querySelector("details[data-event=q9]")).toBeNull();
});

test("a pending event outside every captured turn opens the latest turn and says so", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json(spaced)));
  const panel = createSummary();
  document.body.append(panel.root);
  panel.focusRequest(ref, undefined, pending("q9", at(900)));
  await panel.open(ref);
  expect(panel.root.querySelector("select")?.value).toBe("2");
  expect(panel.root.textContent).toContain("outside the captured turns");
  expect(panel.root.querySelector("details[data-event=q9]")).not.toBeNull();
});

test("refreshing keeps the opened request with its turn, and a failure is not called a request", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json(spaced)));
  const panel = createSummary();
  document.body.append(panel.root);
  panel.focusRequest(ref, undefined, { ...pending("f9", at(40)), kind: "failure", summary: "API error" });
  await panel.open(ref);
  expect(panel.root.querySelector(".summary-turn")?.textContent).toContain("Failure · API error");
  expect(panel.root.querySelector(".summary-turn")?.textContent).not.toContain("Request you opened");
  await panel.refresh();
  expect(panel.root.querySelector("details[data-event=f9]")).toBeNull();
  panel.root.querySelector<HTMLButtonElement>("[aria-label=\"Previous turn\"]")!.click();
  expect(panel.root.querySelector("details[data-event=f9]")).not.toBeNull();
  const saved = panel.position();
  panel.deactivate();
  panel.restore(saved);
  await panel.open(ref);
  expect(panel.root.querySelector("select")?.value).toBe("1");
  expect(panel.root.querySelector("details[data-event=f9]")).not.toBeNull();
});
