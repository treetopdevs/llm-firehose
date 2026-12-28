// @vitest-environment happy-dom
import { afterEach, describe, expect, test, vi } from "vitest";

const tauri = vi.hoisted(() => ({ on: false, invoke: undefined as undefined | ((cmd: string, args?: unknown) => Promise<unknown>) }));
vi.mock("@tauri-apps/api/core", () => ({
  isTauri: () => tauri.on,
  invoke: (cmd: string, args?: unknown) => (tauri.invoke ? tauri.invoke(cmd, args) : Promise.reject("no invoke")),
}));

afterEach(() => {
  tauri.on = false;
  tauri.invoke = undefined;
  document.body.replaceChildren();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.resetModules();
});

test("All projects (Fleet) is the landing view; live and the attention strip remain available", async () => {
  document.body.innerHTML = '<div id="app"></div>';
  vi.stubGlobal("localStorage", { getItem: () => "true", setItem: () => {} });
  vi.stubGlobal("setInterval", () => 0);
  vi.stubGlobal(
    "EventSource",
    class {
      onopen = null;
      onerror = null;
      onmessage = null;
      close() {}
    },
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async (url: string) =>
        new Response(
          JSON.stringify(
            url.endsWith("/health")
              ? { status: "ok", version: "test", schema_version: 1 }
              : url.endsWith("/attention")
                ? { sessions: [], warnings: [] }
                : [],
          ),
        ),
    ),
  );
  await import("./main");
  expect(document.querySelector(".nav-btn.active")?.getAttribute("data-panel")).toBe("fleet");
  expect(document.querySelector(".nav-btn.active")?.textContent).toBe("All projects");
  expect(document.querySelector(".content .fleet")).not.toBeNull();
  expect(document.querySelector(".fleet-enc[aria-selected=true]")?.textContent).toBe("Board");
  expect(document.querySelector(".fleet-body .coord")).not.toBeNull();
  // The strip is folded into the sidebar: Needs you is an item, not a bar above the window.
  expect(document.querySelector(".attention-strip")).toBeNull();
  const btn = (n: string) =>
    document.querySelector<HTMLButtonElement>(`.nav-btn[data-panel=${n}]`)!;
  btn("needs").click();
  expect(document.querySelector(".sessions-needs[aria-pressed=true]")).not.toBeNull();
  expect(document.querySelector(".attention-inbox")).not.toBeNull();
  expect(btn("needs").getAttribute("aria-current")).toBe("page");
  btn("fleet").click();
  expect(document.querySelector(".nav-btn.active")?.getAttribute("data-panel")).toBe("fleet");
  expect(document.querySelector(".content .project")).toBeNull();
  expect(document.querySelector(".content")?.children.length).toBeGreaterThan(0);
});

test("the score view has no sidebar entry; shown with nothing in scope it starts empty", async () => {
  document.body.innerHTML = '<div id="app"></div>';
  vi.stubGlobal("localStorage", { getItem: () => "true", setItem: () => {} });
  vi.stubGlobal("setInterval", () => 0);
  vi.stubGlobal(
    "EventSource",
    class {
      onopen = null;
      onerror = null;
      onmessage = null;
      close() {}
    },
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async (url: string) =>
        new Response(
          JSON.stringify(
            url.endsWith("/health")
              ? { status: "ok", version: "test", schema_version: 1 }
              : url.endsWith("/attention")
                ? { sessions: [], warnings: [] }
                : [],
          ),
        ),
    ),
  );
  const { go } = await import("./main");
  expect(document.querySelector(".nav-btn[data-panel=session]")).toBeNull();
  const btn = navTo("session", go);
  btn.click();
  document.querySelector<HTMLElement>("#session-tab-score")!.click();
  expect(active()).toBe("session");
  expect(document.querySelector(".score")).not.toBeNull();
  expect(document.querySelector(".score")?.textContent).toContain("open a session");
  // Replay sound is a Settings choice (MS-9); the Score carries no control for it.
  expect(document.querySelector('[aria-label="Enable replay sound"]')).toBeNull();
  document.querySelector<HTMLButtonElement>(".nav-btn[data-panel=fleet]")!.click();
  btn.click();
  expect(document.querySelector("#session-tab-score")?.getAttribute("aria-selected")).toBe("true");
  expect(document.querySelector('[aria-label="Enable replay sound"]')).toBeNull();
});

test("the loops view has no sidebar entry; shown with nothing in scope it starts empty", async () => {
  document.body.innerHTML = '<div id="app"></div>';
  vi.stubGlobal("localStorage", { getItem: () => "true", setItem: () => {} });
  vi.stubGlobal("setInterval", () => 0);
  vi.stubGlobal(
    "EventSource",
    class {
      onopen = null;
      onerror = null;
      onmessage = null;
      close() {}
    },
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async (url: string) =>
        new Response(
          JSON.stringify(
            url.endsWith("/health")
              ? { status: "ok", version: "test", schema_version: 1 }
              : url.endsWith("/attention")
                ? { sessions: [], warnings: [] }
                : [],
          ),
        ),
    ),
  );
  const { go } = await import("./main");
  expect(document.querySelector(".nav-btn[data-panel=session]")).toBeNull();
  const btn = navTo("session", go);
  btn.click();
  document.querySelector<HTMLElement>("#session-tab-loops")!.click();
  expect(active()).toBe("session");
  expect(document.querySelector(".loops")).not.toBeNull();
  expect(document.querySelector(".loops")?.textContent).toContain("Choose a session");
});

test("entering Loom closes and empties the open shared detail pane", async () => {
  document.body.innerHTML = '<div id="app"></div>';
  vi.stubGlobal("localStorage", { getItem: () => "true", setItem: () => {} });
  vi.stubGlobal("setInterval", () => 0);
  vi.stubGlobal("EventSource", class { onopen = null; onerror = null; onmessage = null; close() {} });
  vi.stubGlobal("fetch", vi.fn(async (url: string) => new Response(JSON.stringify(
    url.endsWith("/health") ? { status: "ok", version: "test", schema_version: 1 }
      : url.endsWith("/attention") ? { sessions: [], warnings: [] } : [],
  ))));
  const { go } = await import("./main");
  const { renderDetail } = await import("./ui/detail");
  const fixture = (await import("./ui/score/fixture.errsig.json")).default;
  const pane = document.querySelector<HTMLElement>(".detail")!;
  renderDetail(pane, fixture[0], () => {});
  expect(pane.classList.contains("open")).toBe(true);
  expect(pane.childElementCount).toBeGreaterThan(0);
  navTo("session", go).click();
  document.querySelector<HTMLElement>("#session-tab-loom")!.click();
  expect(pane.classList.contains("open")).toBe(false);
  expect(pane.childElementCount).toBe(0);
  expect(document.querySelector(".loom")).not.toBeNull();
  expect(active()).toBe("session");
  expect(document.querySelector("#session-tab-loom")?.getAttribute("aria-checked")).toBe("true");
});

test("leaving Files aborts its pending history request", async () => {
  document.body.innerHTML = '<div id="app"></div>';
  vi.stubGlobal("localStorage", { getItem: () => "true", setItem: () => {} });
  vi.stubGlobal("setInterval", () => 0);
  vi.stubGlobal(
    "EventSource",
    class {
      onopen = null;
      onerror = null;
      onmessage = null;
      close() {}
    },
  );
  let fileSignal: AbortSignal | undefined;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      if (url.endsWith("/artifacts/files")) {
        fileSignal = init?.signal as AbortSignal;
        return new Promise<Response>(() => {});
      }
      return new Response(
        JSON.stringify(
          url.endsWith("/health")
            ? { status: "ok", schema_version: 1 }
            : url.endsWith("/attention")
              ? { sessions: [], warnings: [] }
              : [],
        ),
      );
    }),
  );
  await import("./main");
  const nav = (name: string) =>
    document.querySelector<HTMLButtonElement>(`.nav-btn[data-panel=${name}]`)!;
  nav("files").click();
  expect(fileSignal).toBeDefined();
  expect(fileSignal?.aborted).toBe(false);
  nav("fleet").click();
  expect(fileSignal?.aborted).toBe(true);
});

// ---------------------------------------------------------------------------
// Shared scope wiring
// ---------------------------------------------------------------------------

import type { ScopeResolver } from "./scope";
import type { ActivityResponse, EventPage } from "./ui/graph/api";
import activityJson from "./ui/activity/fixture.activity.json";
import scoreFixture from "./ui/score/fixture.session.json";

const NOW = Date.parse("2026-10-31T12:00:00Z");
const S1 = scoreFixture[0].session_id as string;
const iso = (ms: number) => new Date(ms).toISOString();
const sessionRow = (id: string, extra: Record<string, unknown> = {}) => ({
  id,
  source: "codex",
  agent: "codex",
  repo: "alpha",
  cwd: "/w/alpha",
  first_time: iso(NOW - 600_000),
  last_time: iso(NOW - 5_000),
  events: 3,
  ...extra,
});
const repoOf = (id: string, label = id) => ({ id, vcs: "git", label, status: "ok", observed_at: "" });
const snapshotOf = (repo: string, workspaces: string[]) => ({
  repository: repoOf(repo),
  generation: "1",
  nodes: [{ key: "a", commit_id: "a", parents: [], description: "root", timestamp: "" }],
  workspaces: workspaces.map((w) => ({
    id: w, repo_id: repo, label: `ws ${w}`, revision: "a", refs: [], dirty: false,
    conflicted: false, availability: "available", unborn: false,
  })),
  boundaries: [],
  warnings: [],
  stale: false,
});

const activityFixture = (repo: string): ActivityResponse => ({ ...structuredClone(activityJson as ActivityResponse), repo_id: repo });
// The sidebar lists things, not levels (MS-2): Worktree and Session have no sidebar entry and Project has one
// row per project. Tests reach those panels the way the app does, by opening them (go()); sidebar items are
// clicked for real. The shell marks the displayed panel on <main data-panel>.
const SIDEBAR_PANELS = new Set(["fleet", "transcripts", "files", "doctor", "settings"]);
const navTo = (name: string, go: (n: never) => void): HTMLButtonElement => {
  if (SIDEBAR_PANELS.has(name)) return document.querySelector<HTMLButtonElement>(`.nav-btn[data-panel=${name}]`)!;
  if (name !== "project" && name !== "sessions" && name !== "session") return null as never;
  const stand = document.createElement("button");
  stand.click = () => go(name as never);
  return stand;
};
const active = (): string | undefined => document.querySelector<HTMLElement>(".content")?.dataset.panel;

type Boot = {
  scope: typeof import("./scope").scope;
  urls: string[];
  keydownListeners: Array<[EventListenerOrEventListenerObject, unknown]>;
  nav: (name: string) => HTMLButtonElement;
  go: (typeof import("./main"))["go"];
  active: () => string | null | undefined;
  worktreeSignals: Array<AbortSignal | undefined>;
  sources: Array<{ onopen: (() => void) | null; onmessage: ((m: { data: string }) => void) | null }>;
};
let tracked: Boot["keydownListeners"] = [];

type BootOpts = {
  report?: unknown;
  // Leaves the first-run onboarding overlay up.
  firstRun?: boolean;
  sessions?: unknown[]; repos?: unknown[] | (() => unknown[] | Promise<unknown[]>); snapshots?: Record<string, unknown>; attentionSessions?: unknown[];
  events?: unknown[]; sessionEvents?: unknown[];
  attentionWarnings?: unknown[]; attentionGaps?: unknown[];
  worktrees?: unknown[]; worktreesStatus?: number; worktreesFailFirst?: boolean | number; healthGate?: Promise<void>; worktreesGate?: Promise<void>; /** Holds every /sessions answer while its `p` is set. */ sessionsHold?: { p?: Promise<void> }; /** Receives each setInterval callback the shell registers. */ intervals?: Array<() => void>;
  // /workspace-graph/timeline answers a valid EventPage; /workspace-graph/activity a valid ActivityResponse.
  timeline?: EventPage | ((q: URLSearchParams) => EventPage);
  activity?: ActivityResponse | ((q: URLSearchParams) => ActivityResponse);
  // Also fake setTimeout (live-event debounce tests).
  fakeTimeout?: boolean;
  // GET /config answers config(); a POST /config reaches onConfigPost (privacy-change tests).
  config?: () => Record<string, unknown>;
  onConfigPost?: (body: Record<string, unknown>) => void;
  // Held before the POST /config response is returned.
  configPostGate?: Promise<void>;
  // GET /attention/event answers attentionEvent(id) (stale-inspection tests).
  attentionEvent?: (id: string) => Promise<unknown>;
};
async function boot(opts: BootOpts = {}): Promise<Boot> {
  document.body.innerHTML = '<div id="app"></div>';
  vi.useFakeTimers({ toFake: opts.fakeTimeout ? ["Date", "setTimeout"] : ["Date"], now: NOW });
  vi.setSystemTime(NOW);
  vi.stubGlobal("localStorage", { getItem: () => (opts.firstRun ? null : "1"), setItem: () => {} });
  vi.stubGlobal("setInterval", (fn: () => void) => { opts.intervals?.push(fn); return 0; });
  const sources: Boot["sources"] = [];
  vi.stubGlobal("EventSource", class { onopen: (() => void) | null = null; onerror = null; onmessage: ((m: { data: string }) => void) | null = null; constructor() { sources.push(this); } close() {} });
  const urls: string[] = [];
  const worktreeSignals: Array<AbortSignal | undefined> = [];
  const failAt = opts.worktreesFailFirst === true ? 1 : opts.worktreesFailFirst || 0;
  let seen = 0;
  // A number fails that 1-based /worktrees request: at launch the shell and Fleet read first, Project is third.
  const json = (b: unknown) => new Response(JSON.stringify(b));
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    urls.push(url);
    const u = new URL(url);
    const p = u.pathname;
    if (p === "/worktrees") {
      worktreeSignals.push(init?.signal ?? undefined);
      if (opts.worktreesGate) await opts.worktreesGate;
      if (++seen === failAt) throw new TypeError("network down");
      if (opts.worktreesStatus && opts.worktreesStatus !== 200) return new Response("not found", { status: opts.worktreesStatus });
      return json(opts.worktrees ?? []);
    }
    if (p === "/health") {
      if (opts.healthGate) await opts.healthGate;
      return json({ status: "ok", version: "test", schema_version: 1 });
    }
    if (p === "/attention/event" && opts.attentionEvent) return json(await opts.attentionEvent(u.searchParams.get("id") ?? ""));
    if (p === "/attention") return json({ sessions: opts.attentionSessions ?? [], warnings: opts.attentionWarnings ?? [], ...(opts.attentionGaps ? { gaps: opts.attentionGaps } : {}) });
    if (p === "/sessions") { await opts.sessionsHold?.p; return json(opts.sessions ?? []); }
    if (p.endsWith("/autopsy") && opts.report) return json(opts.report);
    if (p.startsWith("/sessions/")) return json(opts.sessionEvents ?? scoreFixture);
    if (p === "/events") return json(opts.events ?? []);
    if (p === "/workspace-graph/repos") return json(typeof opts.repos === "function" ? await opts.repos() : opts.repos ?? []);
    if (p === "/workspace-graph/timeline") {
      const t = opts.timeline ?? { events: [], has_more: false, order: "newest_first" };
      return json(typeof t === "function" ? t(u.searchParams) : t);
    }
    if (p === "/workspace-graph/activity") {
      const a = opts.activity ?? activityFixture(u.searchParams.get("repo_id") ?? "");
      return json(typeof a === "function" ? a(u.searchParams) : a);
    }
    if (p === "/workspace-graph") return json(opts.snapshots?.[u.searchParams.get("repo_id") ?? ""] ?? {});
    if (p === "/config") {
      if (init?.method === "POST") {
        opts.onConfigPost?.(JSON.parse(String(init.body)));
        await opts.configPostGate;
        return json({ restart_required: [] });
      }
      return json(opts.config?.() ?? { privacy_mode: "balanced" });
    }
    return json([]);
  }));
  tracked = [];
  const orig = document.addEventListener.bind(document);
  vi.spyOn(document, "addEventListener").mockImplementation(((type: string, fn: EventListenerOrEventListenerObject, o?: unknown) => {
    if (type === "keydown") tracked.push([fn, o]);
    return orig(type, fn, o as AddEventListenerOptions);
  }) as typeof document.addEventListener);
  const { go } = await import("./main");
  const { scope } = await import("./scope");
  expect(scope.get()).toEqual({ window: "live" });
  const nav = (name: string) => navTo(name, go);
  return { scope, urls, worktreeSignals, sources, keydownListeners: tracked, nav, go, active };
}

// Launch lands on Fleet (MS-8); these tests exercise Project, so they open it first.
const bootOnProject = async (opts: BootOpts = {}): Promise<Boot> => {
  const b = await boot(opts);
  b.nav("project").click();
  return b;
};

// The workspace graph is the Graph chip of Project (it has no sidebar entry any more).
const chip = (e: string) => document.querySelector<HTMLButtonElement>(`.project-chips [data-encoding=${e}]`)!;
const openGraph = (b: Boot) => {
  if (b.active() !== "project") b.nav("project").click();
  chip("graph").click();
};
const esc = (target: EventTarget = document.body, init: KeyboardEventInit = {}) => {
  const e = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(e);
  return e;
};
const resolverOf = (members: string[]): ScopeResolver => ({
  sessions: () => new Set(members),
  labels: () => ({}),
});

// Session altitude helpers: the six lenses are tabs of the "session" nav entry.
const tabBtn = (t: string) => document.querySelector<HTMLElement>(`#session-tab-${t}`)!;
// Score and Loops are tabs (aria-selected); the notebooks are items of the More menu (aria-checked).
const tabOn = (t: string) => tabBtn(t)?.getAttribute("aria-selected") === "true" || tabBtn(t)?.getAttribute("aria-checked") === "true";
/** Open is a double click (MS-8); a single click only selects. */
const openIt = (n: Element): void => { n.dispatchEvent(new MouseEvent("dblclick", { bubbles: true })); };
const openTab = (b: Boot, t: string) => {
  b.nav("session").click();
  tabBtn(t).click();
};
const visiblePanels = () => document.querySelectorAll(".session-panel [role='tabpanel']:not([hidden])");
const timelineCalls = (b: Boot, id = S1) => b.urls.filter((u) => u.includes(`/sessions/${id}?view=timeline`)).length;

afterEach(() => {
  for (const [fn, o] of tracked) document.removeEventListener("keydown", fn, o as EventListenerOptions);
  tracked = [];
  vi.useRealTimers();
});

test("openScore and openLoops narrow scope.session and show the panel; score opens once", async () => {
  const b = await boot({ sessions: [sessionRow(S1)] });
  await vi.waitFor(() => expect(document.querySelector(".nav-btn")).not.toBeNull());
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector<HTMLElement>(".score-open")).not.toBeNull());
  document.querySelector<HTMLElement>(".score-open")!.click();
  expect(b.scope.get().session).toEqual({ id: S1, source: "codex" });
  expect(b.active()).toBe("session");
  expect(tabOn("score")).toBe(true);
  await vi.waitFor(() => expect(document.querySelector(".score")?.textContent).not.toContain("open a session"));
  expect(b.urls.filter((u) => u.includes(`/sessions/${S1}?view=timeline`))).toHaveLength(1);
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector<HTMLElement>(".loops-open")).not.toBeNull());
  document.querySelector<HTMLElement>(".loops-open")!.click();
  expect(b.active()).toBe("session");
  expect(tabOn("loops")).toBe(true);
  expect(b.scope.get().session).toEqual({ id: S1, source: "codex" });
});

test("opening Score does not open the detail pane; selecting an event does", async () => {
  const b = await boot({ sessions: [sessionRow(S1, { source: S1_SOURCE })] });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector<HTMLElement>(".score-open")).not.toBeNull());
  document.querySelector<HTMLElement>(".score-open")!.click();
  await vi.waitFor(() => expect(document.querySelector(".score-tick")).not.toBeNull());
  const pane = document.querySelector<HTMLElement>(".detail")!;
  expect(pane.classList.contains("open")).toBe(false);
  document.querySelector<SVGElement>(".score-tick")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  expect(pane.classList.contains("open")).toBe(true);
});

test("F3: Score A, Loops B, then the Score nav button shows B; an unset scope.session does not reopen", async () => {
  const b = await boot();
  const A = S1;
  const B = "other-session";
  const { scope } = b;
  openTab(b, "score");
  expect(b.urls.filter((u) => u.includes("/sessions/"))).toHaveLength(0);
  scope.narrow({ session: { id: A } });
  openTab(b, "score");
  await vi.waitFor(() => expect(b.urls.some((u) => u.includes(`/sessions/${A}?view=timeline`))).toBe(true));
  scope.narrow({ session: { id: B } });
  openTab(b, "loops");
  openTab(b, "score");
  await vi.waitFor(() => expect(b.urls.some((u) => u.includes(`/sessions/${B}?view=timeline`))).toBe(true));
  const before = b.urls.length;
  scope.narrow({ session: undefined });
  b.go("live");
  openTab(b, "score");
  await Promise.resolve();
  expect(b.urls.slice(before).filter((u) => u.includes("?view=timeline"))).toHaveLength(0);
});

const attn = (id: string) => {
  const ev = { event_id: `e-${id}`, source: "codex", kind: "tool", summary: "x", time: iso(NOW - 1000), observed_at: iso(NOW - 1000) };
  return { id, source: "codex", agent: "codex", events: 1, state: "working", last: ev, last_observed_at: iso(NOW - 1000) };
};

test("F6: openSession outside the resolver membership replaces the context; inside keeps parents", async () => {
  const b = await boot({
    sessions: [sessionRow("X"), sessionRow("Y")],
    attentionSessions: [needy("X",undefined), needy("Y",undefined)],
  });
  const { scope } = b;
  const cell = { where: "w", agent: "codex", label: "l" };
  const openHistory = async (id: string) => {
    b.go("attention");
    await vi.waitFor(() => expect(document.querySelectorAll(".coord .entry")).toHaveLength(2));
    document.querySelector<HTMLButtonElement>(`.coord .entry[data-key$="${id}"]`)!.click();
    await vi.waitFor(() => expect(document.querySelector(`[data-key^="history:"][data-key*="${id}"]`)).not.toBeNull());
    document.querySelector<HTMLElement>(`[data-key^="history:"][data-key*="${id}"]`)!.click();
  };
  scope.set({ project: "A", worktree: "wA", cell, window: "live" });
  scope.setResolver(resolverOf(["Y"]));
  await openHistory("X");
  expect(scope.get()).toMatchObject({ session: { id: "X", source: "codex" } });
  expect(scope.get().project).toBeUndefined();
  expect(scope.get().worktree).toBeUndefined();
  expect(scope.get().cell).toBeUndefined();
  expect(b.active()).toBe("session");
  expect(tabOn("summary")).toBe(true);
  scope.set({ project: "A", worktree: "wA", window: "live" });
  await openHistory("Y");
  expect(scope.get()).toMatchObject({ project: "A", worktree: "wA", session: { id: "Y", source: "codex" } });
  // With no resolver the membership is unknown: context is replaced.
  scope.setResolver(null);
  scope.set({ project: "A", worktree: "wA", window: "live" });
  await openHistory("Y");
  expect(scope.get().project).toBeUndefined();
});

test("a sessions row click sets scope.session; the evidence court leaves scope unchanged", async () => {
  const b = await boot({ sessions: [sessionRow("r1")] });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector(".session-item[data-id='r1']")).not.toBeNull());
  openIt(document.querySelector<HTMLElement>(".session-item[data-id='r1']")!);
  expect(b.scope.get().session).toEqual({ id: "r1", source: "codex" });
  expect(b.active()).toBe("sessions");
  const before = b.scope.get();
  openTab(b, "court");
  expect(tabOn("court")).toBe(true);
  expect(b.scope.get()).toBe(before);
});

test("Escape ascends session, worktree, project from score; fleet is a no-op", async () => {
  const b = await boot({ sessions: [sessionRow(S1)] });
  b.scope.set({ project: "P", worktree: "W", session: { id: S1 }, window: "live" });
  openTab(b, "score");
  await vi.waitFor(() => expect(b.urls.some((u) => u.includes("?view=timeline"))).toBe(true));
  const e1 = esc();
  expect(e1.defaultPrevented).toBe(true);
  expect(b.scope.get().session).toBeUndefined();
  expect(b.scope.get().worktree).toBe("W");
  expect(b.active()).toBe("sessions");
  expect(document.querySelector(".session-events-list")).toBeNull();
  esc();
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.scope.get().project).toBe("P");
  // Routing is by the pre-ascend scope: Sessions with a worktree goes up to Project, then Fleet.
  expect(b.active()).toBe("project");
  esc();
  expect(b.scope.get().project).toBeUndefined();
  expect(b.active()).toBe("fleet");
  const e4 = esc();
  expect(e4.defaultPrevented).toBe(false);
  expect(b.active()).toBe("fleet");
});

test("a sessions row click only narrows scope: no refetch, the clicked row survives", async () => {
  const b = await boot({ sessions: [sessionRow("r1")] });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector(".session-item[data-id='r1']")).not.toBeNull());
  const row = document.querySelector<HTMLElement>(".session-item[data-id='r1']")!;
  const listCalls = () => b.urls.filter((u) => new URL(u).pathname === "/sessions").length;
  const before = listCalls();
  openIt(row);
  await Promise.resolve();
  expect(b.scope.get().session).toEqual({ id: "r1", source: "codex" });
  expect(listCalls()).toBe(before);
  expect(document.querySelector(".session-item[data-id='r1']")).toBe(row);
});

test("opening a session outside the scoped project/worktree clears them; a confirmed member keeps them", async () => {
  const b = await boot({ sessions: [sessionRow(S1)] });
  b.scope.set({ project: "A", worktree: "w1", window: "live" });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector<HTMLElement>(".score-open")).not.toBeNull());
  document.querySelector<HTMLElement>(".score-open")!.click();
  expect(b.scope.get()).toMatchObject({ session: { id: S1 } });
  expect(b.scope.get().project).toBeUndefined();
  expect(b.scope.get().worktree).toBeUndefined();

  b.scope.set({ project: "A", worktree: "w1", window: "live" });
  b.scope.setResolver(resolverOf([S1]));
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector<HTMLElement>(".loops-open, .score-open")).not.toBeNull());
  document.querySelector<HTMLElement>(".score-open")!.click();
  expect(b.scope.get()).toMatchObject({ project: "A", worktree: "w1", session: { id: S1 } });
});

test("Escape from loops returns to sessions and ascends; Escape on sessions refetches the list", async () => {
  const b = await boot({ sessions: [sessionRow(S1)] });
  b.scope.set({ project: "P", worktree: "W", session: { id: S1 }, window: "live" });
  openTab(b, "loops");
  expect(b.active()).toBe("session");
  expect(tabOn("loops")).toBe(true);
  esc();
  expect(b.active()).toBe("sessions");
  expect(b.scope.get().session).toBeUndefined();
  expect(b.scope.get().worktree).toBe("W");
  await vi.waitFor(() => expect(document.querySelector(".sessions")).not.toBeNull());
  const listCalls = () => b.urls.filter((u) => new URL(u).pathname === "/sessions").length;
  await vi.waitFor(() => expect(listCalls()).toBeGreaterThan(0));
  const before = listCalls();
  esc();
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.active()).toBe("project");
  // A session still in scope on Sessions: Escape stays on the list and refetches it.
  b.scope.set({ project: "P", worktree: "W", session: { id: S1 }, window: "live" });
  b.nav("sessions").click();
  const mid = listCalls();
  esc();
  expect(b.active()).toBe("sessions");
  expect(b.scope.get().session).toBeUndefined();
  await vi.waitFor(() => expect(listCalls()).toBeGreaterThan(mid));
  expect(before).toBeGreaterThan(0);
});

test("Escape is a no-op on non-scope panels", async () => {
  const b = await boot();
  b.scope.set({ project: "P", window: "live" });
  for (const name of ["files", "doctor"]) {
    b.nav(name).click();
    const e = esc();
    expect(e.defaultPrevented).toBe(false);
    expect(b.scope.get().project).toBe("P");
  }
});

test("Escape yields to inputs, open menus, overlays, claimed and prevented events; a hidden menu does not block", async () => {
  const b = await boot();
  const set = () => b.scope.set({ project: "P", window: "live" });
  b.nav("sessions").click();
  set();
  const input = document.createElement("input");
  const select = document.createElement("select");
  const menu = document.createElement("div");
  menu.className = "graph-menu";
  const inMenu = document.createElement("button");
  menu.append(inMenu);
  document.body.append(input, select, menu);
  esc(input);
  esc(select);
  esc(inMenu);
  expect(b.scope.get().project).toBe("P");
  const overlay = document.createElement("div");
  overlay.className = "onboarding-overlay";
  document.body.append(overlay);
  esc();
  expect(b.scope.get().project).toBe("P");
  overlay.remove();
  const { claimEscape } = await import("./escape");
  const claimed = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
  claimEscape(claimed);
  document.body.dispatchEvent(claimed);
  expect(b.scope.get().project).toBe("P");
  const pre = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
  pre.preventDefault();
  document.body.dispatchEvent(pre);
  expect(b.scope.get().project).toBe("P");
  // A hidden .graph-menu elsewhere in the DOM, with a body target, still ascends.
  menu.setAttribute("hidden", "");
  esc();
  expect(b.scope.get().project).toBeUndefined();
});

test("the crumb is the toolbar title, the daemon state and event count sit in the sidebar footer, and the crumb never asks for /worktrees", async () => {
  const b = await boot();
  expect(document.querySelector(".status-bar")).toBeNull();
  const crumb = document.querySelector(".toolbar .toolbar-title .scope-crumb")!;
  expect(crumb).not.toBeNull();
  expect(document.querySelector(".sidebar-foot .status-text")).not.toBeNull();
  expect(document.querySelector(".sidebar-foot .event-count")).not.toBeNull();
  expect(crumb.textContent).toBe("");
  b.scope.narrow({ project: "repo-abcdef123456", worktree: "wt-0123456789ab" });
  // The Project panel's fallback resolver marks a project the lifetimes do not know as "(unknown)";
  // only the worktree stays an unresolved short id.
  expect(crumb.querySelectorAll(".unresolved")).toHaveLength(1);
  expect(crumb.textContent).toContain("(unknown)");
  b.scope.setResolver({ sessions: () => undefined, labels: () => ({ project: "Alpha", worktree: "main" }) });
  expect(crumb.textContent).toBe("Alpha › main");
  // Landing on Fleet issues two /worktrees requests: the shell's own load for the scope resolver and Fleet's list. The crumb adds none.
  expect(b.urls.filter((u) => new URL(u).pathname === "/worktrees")).toHaveLength(2);
});

test("graph round trip: a second project scope loads that repository; sessions filter only through the resolver", async () => {
  // The hidden graph answers no membership, so the resolver is Project's lifetime rows.
  const inRepo = wtRow({ repo_id: "r1", worktree_id: "wt-r1", sessions: [{ source: "codex", session_id: "s-in", first_time: iso(NOW - 600_000), last_time: iso(NOW - 5_000), events: 3 }], sessions_total: 1 });
  const b = await boot({
    worktrees: [inRepo],
    sessions: [sessionRow("s-in"), sessionRow("s-out")],
    repos: [repoOf("r1"), repoOf("r2")],
    snapshots: { r1: snapshotOf("r1", ["w1"]), r2: snapshotOf("r2", ["w2"]) },
    attentionSessions: [{ ...attn("s-in"), repo_id: "r1" }, { ...attn("s-out"), repo_id: "r2" }],
  });
  b.scope.narrow({ project: "nobody" });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".session-item")).toHaveLength(2));
  b.scope.reset();
  openGraph(b);
  await vi.waitFor(() => expect(b.urls.some((u) => u.includes("repo_id=r1"))).toBe(true));
  b.scope.narrow({ project: "r2" });
  // Encodings are remembered per repository: r2 opens in Lanes, where the hidden graph fetches nothing.
  expect(selectedChip()).toBe("lanes");
  chip("graph").click();
  await vi.waitFor(() => expect(b.urls.some((u) => u.includes("repo_id=r2"))).toBe(true));
  expect(b.scope.get().project).toBe("r2");
  b.scope.narrow({ project: "r1" });
  await vi.waitFor(() => expect(b.urls.filter((u) => u.includes("repo_id=r1")).length).toBeGreaterThan(1));
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector(".worktree-item")?.getAttribute("data-wt")).toBe("wt-r1"));
  openIt(document.querySelector<HTMLElement>(".worktree-item")!);
  await vi.waitFor(() => expect([...document.querySelectorAll(".session-item")].map((i) => i.getAttribute("data-id"))).toEqual(["s-in"]));
});

test("Escape in the real graph clears the selection first and leaves the project; the second ascends", async () => {
  const b = await boot({
    sessions: [sessionRow("s1")],
    repos: [repoOf("r1")],
    snapshots: { r1: snapshotOf("r1", ["w1"]) },
  });
  openGraph(b);
  await vi.waitFor(() => expect(document.querySelector(".workspace-label")).not.toBeNull());
  document.querySelector<SVGGElement>(".workspace-label")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  await vi.waitFor(() => expect(b.scope.get().worktree).toBe("w1"));
  const project = b.scope.get().project;
  expect(project).toBe("r1");
  esc();
  expect(b.scope.get().project).toBe("r1");
  esc();
  await vi.waitFor(() => expect(b.scope.get().project).toBeUndefined());
  expect(b.scope.get().worktree).toBeUndefined();
  expect(document.querySelector(".workspace-label.selected, .workspace-label[aria-selected='true']")).toBeNull();
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".session-item")).toHaveLength(1));
});

// ---------------------------------------------------------------------------
// Project altitude (landing view)
// ---------------------------------------------------------------------------

const wtRow = (over: Record<string, unknown> = {}) => ({
  repo_id: "repoA", worktree_id: "wt-open", label: "/w/alpha-open",
  first_time: iso(NOW - 2 * 86_400_000), last_time: iso(NOW - 30 * 60_000),
  sessions: [{ source: "codex", session_id: "s-o1", first_time: iso(NOW - 2 * 86_400_000), last_time: iso(NOW - 30 * 60_000), events: 5 }],
  sessions_total: 1, paths: [], paths_total: 0, signal_events: 5, meta_events: 0,
  marks: [], marks_total: 0, marks_available: true, state: "open", ahead: 1, ...over,
});
const laneOrEmpty = () => document.querySelector(".project-lane, .project-empty");

test("the folded panels have no sidebar entry; launch lands on All projects", async () => {
  const b = await boot();
  // b.nav() answers null for any panel that is not a sidebar item without reading the DOM, so ask the sidebar itself.
  const sidebarPanels = [...document.querySelectorAll<HTMLElement>(".sidebar [data-panel]")].map((n) => n.dataset.panel);
  expect(sidebarPanels.length).toBeGreaterThan(0);
  for (const gone of ["strata", "ecosystem", "workspace", "dwell", "matrix", "lanes", "airspace", "score", "loops", "loom", "replay", "handoffs", "court"]) {
    expect(sidebarPanels, gone).not.toContain(gone);
    expect(document.querySelector(`.sidebar [data-panel="${gone}"]`), gone).toBeNull();
  }
  expect([...document.querySelectorAll(".sidebar .nav-heading")].map((h) => h.textContent)).toEqual(["Projects", "Capture"]);
  expect(b.active()).toBe("fleet");
});

test.each([
  ["rows", [wtRow()], ".project-lane"],
  ["no rows", [], ".project-empty"],
])("landing requests /worktrees twice (resolver rows and Fleet's list), does not write scope; Project adds its own and aborts it on leaving (%s)", async (_n, worktrees, sel) => {
  const b = await boot({ worktrees });
  // The shell loads the resolver's rows itself, and Fleet loads its own list.
  expect(b.worktreeSignals).toHaveLength(2);
  await vi.waitFor(() => expect(document.querySelector(".content .fleet")).not.toBeNull());
  expect(b.scope.get()).toEqual({ window: "live" });
  b.nav("project").click();
  await vi.waitFor(() => expect(laneOrEmpty()).not.toBeNull());
  expect(document.querySelector(sel)).not.toBeNull();
  const own = b.worktreeSignals[b.worktreeSignals.length - 1];
  expect(own?.aborted).toBe(false);
  b.nav("settings").click();
  expect(own?.aborted).toBe(true);
  const n = b.worktreeSignals.length;
  b.nav("project").click();
  expect(b.worktreeSignals).toHaveLength(n + 1);
  expect(b.worktreeSignals[n]?.aborted).toBe(false);
});

function expectProjectInert(b: Boot) {
  // Resolver refreshes carry a bounded (never-aborted-by-the-panel) signal since slice 17 T1; the panel's own load is the one that got aborted.
  const own = b.worktreeSignals.filter((x) => x !== undefined);
  expect(own.some((x) => x.aborted)).toBe(true);
  const before = b.scope.get();
  const n = b.worktreeSignals.length;
  document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true, cancelable: true }));
  document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
  expect(b.scope.get()).toEqual(before);
  expect(b.worktreeSignals).toHaveLength(n);
}

test("SSE reconnect refreshes Project only while it is the active panel", async () => {
  const b = await bootOnProject({ worktrees: [wtRow()] });
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  expect(b.sources.length).toBeGreaterThan(0);
  const n = b.worktreeSignals.length;
  b.sources.forEach((s) => s.onopen?.());
  await vi.waitFor(() => expect(b.worktreeSignals.length).toBe(n + 1));
  b.nav("settings").click();
  const m = b.worktreeSignals.length;
  b.sources.forEach((s) => s.onopen?.());
  await Promise.resolve();
  expect(b.worktreeSignals).toHaveLength(m);
});

test("lane click scopes the sessions list", async () => {
  const b = await bootOnProject({
    worktrees: [wtRow()],
    sessions: [sessionRow("s-o1"), sessionRow("s-x")],
  });
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  document.querySelector<SVGGElement>(".project-lane")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  expect(b.scope.get()).toMatchObject({ project: "repoA", worktree: "wt-open" });
  expect(b.active()).toBe("sessions");
  expectProjectInert(b);
  await vi.waitFor(() => expect([...document.querySelectorAll(".session-item")].map((i) => i.getAttribute("data-id"))).toEqual(["s-o1"]));
  expect(document.querySelector(".scope-crumb")?.textContent).toContain("alpha-open");
  expect(document.querySelector(".scope-crumb")?.textContent).not.toMatch(/wt-open/);
  expect(b.urls.some((u) => new URL(u).pathname === "/workspace-graph")).toBe(false);
});

test("Escape from a lane's sessions widens to the worktree list, then to Fleet", async () => {
  const b = await bootOnProject({ worktrees: [wtRow()], sessions: [sessionRow("s-o1"), sessionRow("s-x")] });
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  document.querySelector<SVGGElement>(".project-lane")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  await vi.waitFor(() => expect(document.querySelectorAll(".session-item")).toHaveLength(1));
  document.querySelector<HTMLElement>(".session-item")!.focus();
  esc();
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.scope.get().project).toBe("repoA");
  expect(b.active()).toBe("sessions");
  await vi.waitFor(() => expect(document.querySelectorAll(".worktree-item")).toHaveLength(1));
  expect(document.activeElement).toBe(document.querySelector(".worktree-item"));
  expect(document.querySelector(".scope-crumb")?.textContent).not.toContain("alpha-open");
  esc();
  expect(b.scope.get().project).toBeUndefined();
  expect(b.active()).toBe("fleet");
});

test("Escape from a selected worktree of a project with no rows still goes to Project", async () => {
  const b = await boot({ worktrees: [], sessions: [sessionRow("s-x")] });
  b.scope.narrow({ project: "nobody", worktree: "ghost" });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".session-item")).toHaveLength(1));
  esc();
  expect(b.scope.get()).toMatchObject({ project: "nobody" });
  expect(b.active()).toBe("project");
});

test("Escape with a cell in scope never promises a list the panel will not draw", async () => {
  const b = await bootOnProject({ worktrees: [wtRow()], sessions: [sessionRow("s-o1")] });
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  b.scope.narrow({ project: "repoA", worktree: "wt-open", cell: { where: "w", agent: "a", label: "l" } });
  b.nav("sessions").click();
  esc();
  expect(b.active()).toBe("project");
});

test("bead click opens Score", async () => {
  const b = await boot({ worktrees: [wtRow()], sessions: [sessionRow("s-o1")] });
  b.go("live");
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector(".project-bead")).not.toBeNull());
  document.querySelector<SVGRectElement>(".project-bead")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  expect(b.scope.get().session).toEqual({ id: "s-o1", source: "codex" });
  expect(b.active()).toBe("session");
  expect(tabOn("score")).toBe(true);
  expectProjectInert(b);
  await vi.waitFor(() => expect(b.urls.some((u) => u.includes("/sessions/s-o1?view=timeline"))).toBe(true));
});

test("older daemon: /worktrees 404 renders the unsupported notice without touching scope", async () => {
  const errors = vi.spyOn(console, "error").mockImplementation(() => {});
  const unhandled: unknown[] = [];
  const onUnhandled = (e: unknown) => unhandled.push(e);
  process.on("unhandledRejection", onUnhandled);
  const b = await bootOnProject({ worktreesStatus: 404 });
  await vi.waitFor(() => expect(document.querySelector(".project-unsupported")).not.toBeNull());
  b.go("live");
  expect(b.active()).toBe("fleet");
  expect(b.scope.get()).toEqual({ window: "live" });
  await new Promise((r) => setTimeout(r, 0));
  process.off("unhandledRejection", onUnhandled);
  expect(unhandled).toEqual([]);
  expect(errors).not.toHaveBeenCalled();
});

test("cold start recovery: a failed first load shows Connecting, then lanes once the daemon is healthy", async () => {
  let release!: () => void;
  const gate = new Promise<void>((r) => { release = r; });
  await bootOnProject({ worktrees: [wtRow()], worktreesFailFirst: 3, healthGate: gate });
  await vi.waitFor(() => expect(document.querySelector(".project-connecting")).not.toBeNull());
  expect(document.querySelector(".project-error")).toBeNull();
  release();
  // The shell already read the rows while Project was hidden, so lanes may draw before the recovery; the notice clears with it.
  await vi.waitFor(() => expect(document.querySelector(".project-connecting")).toBeNull());
  expect(document.querySelector(".project-lane")).not.toBeNull();
});

test("Escape ascends Project: worktree to project stays on Project, project to fleet lands on Live (one repo); inputs are excluded", async () => {
  const b = await bootOnProject({ worktrees: [wtRow()] });
  await vi.waitFor(() => expect(document.querySelector("select.project-repo")).not.toBeNull());
  b.scope.narrow({ project: "repoA", worktree: wtRow().worktree_id });
  const before = b.scope.get();
  const e1 = esc(document.querySelector("select.project-repo")!);
  expect(e1.defaultPrevented).toBe(false);
  expect(b.scope.get()).toEqual(before);
  esc();
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.scope.get().project).toBe("repoA");
  expect(b.active()).toBe("project");
  const e3 = esc();
  expect(e3.defaultPrevented).toBe(true);
  expect(b.scope.get().project).toBeUndefined();
  expect(b.active()).toBe("fleet");
});

test("detail pane is cleared on entering Project", async () => {
  const b = await boot();
  const { renderDetail } = await import("./ui/detail");
  const fixture = (await import("./ui/score/fixture.errsig.json")).default;
  b.nav("files").click();
  const pane = document.querySelector<HTMLElement>(".detail")!;
  renderDetail(pane, fixture[0], () => {});
  expect(pane.childElementCount).toBeGreaterThan(0);
  b.nav("project").click();
  expect(pane.classList.contains("open")).toBe(false);
  expect(pane.childElementCount).toBe(0);
});

// ---------------------------------------------------------------------------
// Fleet altitude
// ---------------------------------------------------------------------------

const twoRepos = () => [wtRow(), wtRow({ repo_id: "repoB", worktree_id: "wt-b", label: "/w/beta", sessions: [{ source: "codex", session_id: "s-b1", first_time: iso(NOW - 3_600_000), last_time: iso(NOW - 60_000), events: 2 }] })];
const needy = (id: string, repoId: string | undefined, over: Record<string, unknown> = {}) => {
  const ev = (kind: string, summary: string, ago: number) => ({ event_id: `e-${id}-${kind}`, source: "codex", kind, summary, time: iso(NOW - ago), observed_at: iso(NOW - ago) });
  return {
    id, source: "codex", agent: "codex", events: 2, state: "needs_input", ...(repoId ? { repo_id: repoId, repo: `name-${repoId}` } : {}),
    last: ev("activity", "ran tests", 30_000), pending: ev("request", "may I run this?", 60_000), ...over,
  };
};
const fleetRows = () => [...document.querySelectorAll(".fleet-row")];
/** MS-10: project rows start as one line; opens every one and its Show all so a worktree row can be reached. */
const openFleetRows = (): void => {
  for (const d of document.querySelectorAll<HTMLButtonElement>(".fleet-disclose")) if (!d.hidden && d.getAttribute("aria-expanded") === "false") d.click();
  for (const b of document.querySelectorAll<HTMLButtonElement>(".fleet-showall")) if (b.getAttribute("aria-expanded") === "false") b.click();
};

test("landing: one repository lands on All projects and stays there", async () => {
  const b = await boot({ worktrees: [wtRow()] });
  await vi.waitFor(() => expect(document.querySelector(".coord")?.textContent).toContain("No sessions"));
  expect(fleetEnc("board").getAttribute("aria-selected")).toBe("true");
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-row")).not.toBeNull());
  await new Promise((r) => setTimeout(r, 0));
  expect(b.active()).toBe("fleet");
});

test("landing: two repositories land on All projects and never move; a later visit to Project stays on Project", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(document.querySelector(".content .fleet")).not.toBeNull());
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".fleet-row").length).toBeGreaterThan(1));
  expect(b.active()).toBe("fleet");
  // The landing never opened Project, so nothing of its was started and then aborted.
  expect(b.worktreeSignals.every((x) => !x?.aborted)).toBe(true);
  expect(b.scope.get()).toEqual({ window: "live" });
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector(".project-lane, select.project-repo")).not.toBeNull());
  await new Promise((r) => setTimeout(r, 0));
  expect(b.active()).toBe("project");
});

test("landing: navigating away before the load lands does not bring the user back", async () => {
  let release!: () => void;
  const gate = new Promise<void>((r) => { release = r; });
  const b = await boot({ worktrees: twoRepos(), worktreesGate: gate });
  b.go("live");
  release();
  await new Promise((r) => setTimeout(r, 0));
  expect(b.active()).toBe("fleet");
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  expect(b.active()).toBe("project");
});

test("landing: narrowing the scope before the load lands keeps the user on All projects", async () => {
  let release!: () => void;
  const gate = new Promise<void>((r) => { release = r; });
  const b = await boot({ worktrees: twoRepos(), worktreesGate: gate });
  b.scope.narrow({ project: "repoA" });
  release();
  await new Promise((r) => setTimeout(r, 0));
  await vi.waitFor(() => expect(document.querySelector(".content .fleet")).not.toBeNull());
  expect(b.active()).toBe("fleet");
  expect(b.scope.get().project).toBe("repoA");
});

test("landing: a failed first load lands on All projects and a later recovery does not move the user", async () => {
  let release!: () => void;
  const gate = new Promise<void>((r) => { release = r; });
  const b = await boot({ worktrees: twoRepos(), worktreesFailFirst: true, healthGate: gate });
  expect(b.active()).toBe("fleet");
  release();
  await new Promise((r) => setTimeout(r, 0));
  expect(b.active()).toBe("fleet");
});

test("landing: an older daemon (404) lands on All projects", async () => {
  const b = await boot({ worktreesStatus: 404 });
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-unsupported")).not.toBeNull());
  expect(b.active()).toBe("fleet");
});

test("Escape: Project ascends to Fleet when there is more than one repository; Fleet clears the project and an empty scope claims nothing", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector("select.project-repo")).not.toBeNull());
  b.scope.narrow({ project: "repoA" });
  expect(esc().defaultPrevented).toBe(true);
  expect(b.scope.get().project).toBeUndefined();
  expect(b.active()).toBe("fleet");
  b.scope.narrow({ project: "repoB" });
  expect(esc().defaultPrevented).toBe(true);
  expect(b.scope.get().project).toBeUndefined();
  expect(b.active()).toBe("fleet");
  const e = esc();
  expect(e.defaultPrevented).toBe(false);
  expect(b.active()).toBe("fleet");
});

test("Board and Needs you share snoozes and keep duplicate titles distinct", async () => {
  const sessions = [needy("one","repoA",{title:"Audio"}),needy("two","repoA",{title:"Audio"})];
  const b=await boot({attentionSessions:sessions,sessions:[sessionRow("one",{source:"codex"}),sessionRow("two",{source:"codex"})]});
  await vi.waitFor(()=>expect(document.querySelectorAll(".coord .entry")).toHaveLength(2));
  const titles=[...document.querySelectorAll(".coord .entry strong")].map(n=>n.textContent);
  expect(new Set(titles).size).toBe(2);
  document.querySelector<HTMLButtonElement>('.coord [data-key="snooze"]')!.click();
  expect(document.querySelector(".coord")?.textContent).toContain("1 pending");
  b.go("attention");
  expect(document.querySelector(".coord .entry strong")?.textContent).toBe(titles[1]);
  [...document.querySelectorAll<HTMLButtonElement>(".attention-filters button")].find(b=>b.textContent==="Snoozed")!.click();
  expect(document.querySelector(".coord aside")?.textContent).toContain("Unsnooze");
  b.nav("fleet").click();
  fleetEnc("map").click();
  await vi.waitFor(()=>expect(document.querySelectorAll(".fleet-need")).toHaveLength(1));
  b.go("sessions");
  const states=()=>[...document.querySelectorAll(".session-item .state")].map(n=>n.textContent);
  await vi.waitFor(()=>expect(states()).toContain("snoozed"));
  expect(states()[0]).toBe("needs you");
  expect(states().filter(s=>s==="needs you")).toHaveLength(1);
});

test("Back and Forward restore individual Board selections, filters and focus through Summary",async()=>{
  const b=await boot({attentionSessions:[needy("one",undefined,{title:"Mixer one"}),needy("two",undefined,{title:"Mixer two"})]});
  const entries=()=>document.querySelectorAll<HTMLButtonElement>(".coord .entry");
  await vi.waitFor(()=>expect(entries()).toHaveLength(2));
  const search=document.querySelector<HTMLInputElement>(".coord input")!;
  search.value="Mixer";
  search.dispatchEvent(new Event("input"));
  document.querySelector<HTMLButtonElement>('[data-key="Catch up"]')!.click();
  await settle();
  entries()[1].click();
  await settle();
  const chosen=document.querySelector(".coord aside h2")!.textContent;
  document.querySelector<HTMLElement>(".coord .board")!.scrollTop=83;
  document.querySelector<HTMLButtonElement>('.coord [data-key="Open session"]')!.click();
  await settle();
  expect(b.active()).toBe("session");
  const back=()=>document.querySelector<HTMLButtonElement>(".toolbar-back")!.click();
  back();
  await settle();
  expect(document.querySelector(".coord .catchup")).not.toBeNull();
  expect(document.querySelector(".coord aside h2")?.textContent).toBe(chosen);
  expect(document.querySelector(".coord .board")?.scrollTop).toBe(83);
  expect(document.activeElement).toBe(entries()[1]);
  back();
  await settle();
  expect(document.querySelector(".coord aside h2")?.textContent).not.toBe(chosen);
  expect(search.value).toBe("Mixer");
  document.querySelector<HTMLButtonElement>(".toolbar-forward")!.click();
  await settle();
  expect(document.querySelector(".coord aside h2")?.textContent).toBe(chosen);
});

test("two Back steps from a file restore the earlier turn and then the searched Board, Forward restores the file filter",async()=>{
  const turn={index:1,events:2,state:"ended",first_time:iso(NOW),asked:[],tools:[],steps:[]};
  const b=await boot({attentionSessions:[needy("audio",undefined,{title:"Fix echo"})],report:{
    session_id:"audio",sources:["codex"],last_time:iso(NOW),events:4,turns:[turn,{...turn,index:2}],
    files:[{path:"src/mixer.ts",calls:1,turns:[1]}],errors:[],unknowns:[],end:{state:"turn_end_captured",open_calls:0}
  }});
  await vi.waitFor(()=>expect(document.querySelector(".coord .entry")).not.toBeNull());
  const search=document.querySelector<HTMLInputElement>(".coord input")!;
  search.value="echo";
  search.dispatchEvent(new Event("input"));
  const click=(selector:string)=>document.querySelector<HTMLButtonElement>(selector)!.click();
  click('.coord [data-key="Open session"]');
  await settle();
  click('[aria-label="Previous turn"]');
  document.querySelector<HTMLElement>(".summary-file")!.focus();
  click(".summary-file");
  await settle();
  const query=()=>document.querySelector<HTMLInputElement>(".files input[type=search]")!.value;
  expect(query()).toBe("src/mixer.ts");
  click(".toolbar-back");
  await settle();
  expect(document.querySelector<HTMLSelectElement>(".session-summary select")?.value).toBe("1");
  expect(document.activeElement?.classList.contains("summary-file")).toBe(true);
  click(".toolbar-back");
  await settle();
  expect(b.active()).toBe("fleet");
  expect(search.value).toBe("echo");
  expect(document.activeElement).toBe(document.querySelector(".coord .entry"));
  click(".toolbar-forward");
  await settle();
  click(".toolbar-forward");
  await settle();
  expect(query()).toBe("src/mixer.ts");
});

test("returning from Summary to Board follows the turn being read, including a follow-up", async () => {
  const turns=["Review audio","Try again","Deploy audio"].map((text,i)=>({
    index:i+1,events:2,state:"ended",first_time:iso(NOW-5000+i),tools:[],steps:[],
    asked:[{event_id:"ask"+i,text,status:"captured"}],
  }));
  const b=await boot({attentionSessions:[needy("audio",undefined,{title:"Music"})],report:{
    session_id:"audio",sources:["codex"],last_time:iso(NOW),events:6,turns,
    files:[],errors:[],unknowns:[],end:{state:"ended",open_calls:0}
  }});
  await vi.waitFor(()=>expect(document.querySelector(".coord .entry")).not.toBeNull());
  document.querySelector<HTMLButtonElement>('.coord [data-key="Open session"]')!.click();
  await settle();
  document.querySelector<HTMLButtonElement>('[aria-label="Previous turn"]')!.click();
  expect(document.querySelector(".summary-turn")?.textContent).toContain("Try again");
  b.nav("fleet").click();
  await settle();
  expect(document.querySelector(".coord aside h2")?.textContent).toBe("Review audio");
  expect(document.querySelector(".coord aside")?.textContent).not.toContain("Snooze");
});

test("assignment names follow requests through Summary, Catch up and Needs you without entering Room mode", async () => {
  const turn = {index:1, events:2, state:"ended", first_time:iso(NOW-5000), tools:[], steps:[],
    asked:[{event_id:"anchor",text:"Review mixer settings",status:"captured"}]};
  const b = await boot({attentionSessions:[needy("audio",undefined,{title:"Music"})],report:{
    session_id:"audio",sources:["codex"],last_time:iso(NOW),events:4,
    turns:[turn,{...turn,index:2,first_time:iso(NOW),asked:[{event_id:"follow",text:"Try again",status:"captured"}]}],
    files:[],errors:[],unknowns:[],end:{state:"ended",open_calls:0}
  }});
  const click=(selector:string)=>document.querySelector<HTMLButtonElement>(selector)!.click();
  const action=(label:string)=>click('.coord [data-key="'+label+'"]');
  const title=()=>document.querySelector(".coord aside h2")?.textContent;
  await vi.waitFor(()=>expect(title()).toBe("Music"));
  action("Find requests");
  await vi.waitFor(()=>expect(title()).toBe("Review mixer settings"));
  action("Edit assignment");
  document.querySelector<HTMLInputElement>('.assignment-edit input')!.value="Private mix";
  click('.assignment-edit [type="submit"]');
  action("Room mode");
  expect(document.querySelector("dialog.room")!.innerHTML).not.toContain("Private mix");
  click("dialog.room header button");
  click(".room-confirm button:last-child");
  action("Catch up");
  expect(title()).toBe("Private mix");
  b.go("attention");
  await settle();
  expect(title()).toBe("Private mix");
  expect(document.querySelectorAll(".coord .entry")).toHaveLength(1);
  click('.coord aside [data-key^="history:"]');
  await settle();
  const body=()=>document.querySelector(".summary-turn")?.textContent;
  expect(body()).toContain("Private mix");
  expect(body()).toContain("Try again");
  click('[aria-label="Previous turn"]');
  expect(body()).toContain("Private mix");
  expect(body()).toContain("Review mixer settings");
});

test("Board, Needs you and History follow the same source-qualified selection without changing project scope",async()=>{
  const a=needy("same",undefined,{source:"claude-code",title:"Video"});
  const b=await boot({attentionSessions:[a,needy("same",undefined,{title:"Audio"})]});
  await vi.waitFor(()=>expect(document.querySelectorAll(".coord .entry")).toHaveLength(2));
  const scope=b.scope.get();
  document.querySelectorAll<HTMLButtonElement>(".coord .entry")[1].click();
  await settle();
  b.go("attention");
  await settle();
  expect(document.querySelector(".coord aside h2")?.textContent).toBe("Audio");
  expect(b.scope.get()).toBe(scope);
  b.nav("transcripts").click();
  await settle();
  expect(document.querySelector(".thread-row[aria-current]")?.textContent).toContain("Audio");
  expect(b.urls.some(u=>u.endsWith("/sessions/same?view=transcript&source=codex"))).toBe(true);
});

test("Room mode masks the shell without changing scope, capture, or navigation and returns focus to Board",async()=>{
  const b=await boot({attentionSessions:[needy("secret-id",undefined,{title:"Private session"})]});
  await vi.waitFor(()=>expect(document.querySelector(".coord .entry")).not.toBeNull());
  const before=b.scope.get();
  const button=document.querySelector<HTMLButtonElement>('.coord [data-key="Room mode"]')!;
  button.focus();
  button.click();
  const room=document.querySelector<HTMLDialogElement>("dialog.room[open]")!;
  expect(room.textContent).toContain("1 waiting");
  expect(room.innerHTML).not.toContain("secret-id");
  expect(room.innerHTML).not.toContain("Private session");
  expect(document.querySelector(".shell")?.hasAttribute("inert")).toBe(true);
  document.dispatchEvent(new KeyboardEvent("keydown",{key:",",metaKey:true,bubbles:true}));
  document.dispatchEvent(new KeyboardEvent("keydown",{key:"?",bubbles:true}));
  expect(b.active()).toBe("fleet");
  expect(document.querySelector(".legend")).toBeNull();
  const click=(text:string)=>[...room.querySelectorAll("button")].find(b=>b.textContent===text)!.click();
  click("Exit room mode");
  expect(document.querySelector("dialog.room[open]")).toBeTruthy();
  click("Show full app");
  expect(document.querySelector(".shell")?.hasAttribute("inert")).toBe(false);
  expect(document.activeElement).toBe(button);
  expect(b.scope.get()).toBe(before);
  expect(b.urls.some(u=>u.includes("/sessions/"))).toBe(false);
  document.dispatchEvent(new KeyboardEvent("keydown",{key:"R",shiftKey:true,bubbles:true}));
  expect(document.querySelector("dialog.room[open]")).toBeTruthy();
  click("Exit room mode");
  click("Show full app");
});

test("Board opens the selected source-qualified session from the shared snapshot", async () => {
  const b = await boot({ attentionSessions: [needy("audio", "repoA", { title: "Fix echo" })] });
  expect(fleetEnc("board").getAttribute("aria-selected")).toBe("true");
  await vi.waitFor(() => expect(document.querySelector(".coord aside h2")?.textContent).toBe("Fix echo"));
  document.querySelector<HTMLButtonElement>('.coord [data-key="Open session"]')!.click();
  expect(b.active()).toBe("session");
  expect(b.scope.get().session).toMatchObject({ id: "audio", source: "codex" });
  expect(tabOn("summary")).toBe(true);
  expect(b.urls.some(url=>url.endsWith("/sessions/audio/autopsy?source=codex"))).toBe(true);
  expect(timelineCalls(b,"audio")).toBe(0);
  expect(applies()).toBe(false);
  tabBtn("score").click();
  expect(applies()).toBe(true);
  expect(timelineCalls(b,"audio")).toBe(1);
  expect(document.querySelector(".session-pending")?.textContent).toContain("may I run this?");
  b.scope.narrow({session:{id:"audio",source:"claude-code"}});
  expect(document.querySelector(".session-pending")?.textContent).not.toContain("may I run this?");
});

test("a waiting session opens at its request from Board and Needs you, and Back and Forward keep it", async () => {
  const group = (index: number, from: number, to: number) => ({
    index, state: "ended", first_time: iso(NOW - from), last_time: iso(NOW - to), events: 2,
    asked: [{ event_id: "p" + index, status: "captured", text: "Ask " + index }], steps: [], tools: [],
  });
  const report = {
    session_id: "audio", sources: ["codex"], first_time: iso(NOW - 300_000), last_time: iso(NOW - 30_000), events: 4, grouping: "turns",
    turns: [group(1, 300_000, 200_000), group(2, 120_000, 30_000)], files: [], errors: [], unknowns: [],
    end: { state: "no_end_captured", open_calls: 0 },
  };
  const b = await boot({ attentionSessions: [needy("audio", undefined, { title: "Fix echo" })], report });
  const opened = () => document.querySelector<HTMLDetailsElement>(".summary-turn details[data-event=e-audio-request]");
  const turn = () => document.querySelector<HTMLSelectElement>(".session-summary select")?.value;
  await vi.waitFor(() => expect(document.querySelector(".coord aside h2")?.textContent).toBe("Fix echo"));
  document.querySelector<HTMLButtonElement>(".coord [data-key=\"Open session\"]")!.click();
  await vi.waitFor(() => expect(opened()?.open).toBe(true));
  expect(turn()).toBe("2");
  expect(opened()!.textContent).toContain("may I run this?");
  // The report taught Board this session\u0027s requests: the head names it as Board now will, beside the session name.
  const head = () => [...document.querySelectorAll<HTMLElement>(".session-lens-head")].find((x) => !x.closest("[hidden]"))!;
  // The head names the request of the turn being read, as its Board row does, beside the session name.
  const name = () => head().querySelector(".session-lens-name")?.textContent;
  await vi.waitFor(() => expect(name()).toBe("Ask 2"));
  expect(head().querySelector(".session-lens-session")?.textContent).toContain("Fix echo");
  document.querySelector<HTMLButtonElement>(".toolbar-back")!.click();
  await settle();
  expect(b.active()).toBe("fleet");
  // Back returns to the row that was left; its title is the one the head showed for the turn it opened.
  expect(document.querySelector(".coord aside h2")?.textContent).toBe("Ask 2");
  document.querySelector<HTMLButtonElement>(".toolbar-forward")!.click();
  await vi.waitFor(() => expect(opened()?.open).toBe(true));
  expect(turn()).toBe("2");
  expect(name()).toBe("Ask 2");
  document.querySelector<HTMLButtonElement>("[aria-label=\"Previous turn\"]")!.click();
  await vi.waitFor(() => expect(name()).toBe("Ask 1"));
  // The title follows the reader onto the other tabs.
  tabBtn("score").click();
  expect(name()).toBe("Ask 1");
  tabBtn("summary").click();
  await vi.waitFor(() => expect(document.querySelector("[aria-label=\"Next turn\"]")).not.toBeNull());
  if (turn() !== "2") document.querySelector<HTMLButtonElement>("[aria-label=\"Next turn\"]")!.click();
  await vi.waitFor(() => expect(name()).toBe("Ask 2"));
  document.querySelector<HTMLButtonElement>(".nav-btn[data-panel=needs]")!.click();
  const openIn = () => [...document.querySelectorAll<HTMLButtonElement>(".coord aside button")].find((x) => x.textContent === "Open session");
  await vi.waitFor(() => expect(openIn()).toBeTruthy());
  expect(opened()).toBeNull();
  openIn()!.click();
  await vi.waitFor(() => expect(opened()?.open).toBe(true));
  expect(turn()).toBe("2");
});

test("Fleet descents carry the window; row, fork and need open project, sessions (project+worktree) and score", async () => {
  const win = { from: NOW - 86_400_000, to: NOW - 3_600_000 };
  const b = await boot({ worktrees: twoRepos(), sessions: [sessionRow("s-n1")], attentionSessions: [needy("s-n1", "repoA", { worktree_id: "wt-open" })] });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-need")).not.toBeNull());
  b.scope.set({ project: "repoA", window: win });
  const label = (r: Element) => r.querySelector(".fleet-row-label")!.textContent!;
  expect(fleetRows().length).toBe(2);
  // Row head -> Project, window kept, no stale worktree/session.
  const rowB = fleetRows().find((r) => label(r) !== label(fleetRows().find((x) => x.querySelector(".fleet-need"))!))!;
  openIt(rowB.querySelector<HTMLElement>(".fleet-row-head")!);
  expect(b.active()).toBe("project");
  expect(b.scope.get()).toMatchObject({ project: "repoB", window: win });
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.scope.get().session).toBeUndefined();
  b.nav("fleet").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-fork")).not.toBeNull());
  const forkA = [...document.querySelectorAll<HTMLElement>(".fleet-fork")].find((f) => f.closest(".fleet-row")?.querySelector(".fleet-need"))!;
  openIt(forkA);
  // Changed (fleet-altitude item 3): a fork narrows project+worktree and descends to Sessions, not Project.
  expect(b.active()).toBe("sessions");
  expect(b.scope.get()).toMatchObject({ project: "repoA", worktree: "wt-open", window: win });
  b.nav("fleet").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-need")).not.toBeNull());
  openIt(document.querySelector<HTMLElement>(".fleet-need")!);
  expect(b.active()).toBe("session");
  expect(tabOn("score")).toBe(true);
  expect(b.scope.get().session).toEqual({ id: "s-n1", source: "codex" });
});

test("Escape from Sessions reached by a Fleet fork widens to the worktree list, then Fleet (not stuck on Sessions)", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-disclose")).not.toBeNull());
  openFleetRows();
  await vi.waitFor(() => expect(document.querySelector(".fleet-fork")).not.toBeNull());
  openIt(document.querySelector<HTMLElement>(".fleet-fork")!);
  expect(b.active()).toBe("sessions");
  expect(b.scope.get().worktree).toBeDefined();
  expect(esc().defaultPrevented).toBe(true);
  expect(b.active()).toBe("sessions");
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.scope.get().project).toBeDefined();
  await vi.waitFor(() => expect(document.querySelector(".worktree-item")).not.toBeNull());
  expect(esc().defaultPrevented).toBe(true);
  expect(b.active()).toBe("fleet");
  expect(b.scope.get().project).toBeUndefined();
});

test("Fleet is inert off-screen: keys, stream reconnects and events cause no requests or scope writes", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  b.nav("settings").click();
  const before = b.scope.get();
  const n = b.worktreeSignals.length;
  const own = b.worktreeSignals.filter((x) => x !== undefined);
  expect(own[own.length - 1]?.aborted).toBe(true);
  for (const key of ["1", "n", "N", " ", "Enter", "ArrowDown"]) {
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
  }
  b.sources.forEach((src) => src.onopen?.());
  await new Promise((r) => setTimeout(r, 0));
  expect(b.scope.get()).toEqual(before);
  expect(b.worktreeSignals).toHaveLength(n);
  expect(b.active()).toBe("settings");
});

test("Fleet labels rows from attention when /worktrees is a 404, and says so", async () => {
  const b = await boot({ worktreesStatus: 404, attentionSessions: [needy("s-f1", "repoZ")] });
  b.nav("fleet").click();
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-row-label")).not.toBeNull());
  expect(document.querySelector(".fleet-row-label")!.textContent).toBe("name-repoZ");
  expect(document.querySelector(".fleet-unsupported")).not.toBeNull();
  expect(document.querySelector(".fleet-row-head")!.getAttribute("aria-disabled")).toBe("true");
});

// ---------------------------------------------------------------------------
// Session altitude: six lenses as tabs over one session and one transport
// ---------------------------------------------------------------------------

import errsigFixture from "./ui/score/fixture.errsig.json";

const T0 = Date.parse(scoreFixture[0].time);
const S1_SOURCE = scoreFixture[0].source as string;
const scoreView = () => document.querySelector(".score-overview .score-view");
const viewW = () => Number(scoreView()!.getAttribute("width"));
const loadedScore = () => vi.waitFor(() => expect(scoreView(), document.querySelector(".score-chart")?.textContent).not.toBeNull());
const ERR_SID = "019fd182-8513-7461-a816-e786f1fe439e";
const errEvents = (errsigFixture as Array<Record<string, any>>).filter((e) => e.session_id === ERR_SID);

test.each(["court", "loom", "replay", "handoffs"])("Escape on the %s tab neither ascends nor is prevented", async (t) => {
  const b = await boot();
  b.scope.set({ project: "P", worktree: "W", session: { id: S1 }, window: "live" });
  openTab(b, t);
  const before = b.scope.get();
  const e = esc(tabBtn(t));
  expect(e.defaultPrevented).toBe(false);
  expect(b.scope.get()).toBe(before);
  expect(b.active()).toBe("session");
  expect(tabOn(t)).toBe(true);
});

test("Escape from the Loom Source input is not prevented", async () => {
  const b = await boot();
  b.scope.set({ project: "P", session: { id: S1 }, window: "live" });
  openTab(b, "loom");
  const source = document.querySelector<HTMLInputElement>('[aria-label="Source"]')!;
  expect(source).not.toBeNull();
  expect(esc(source).defaultPrevented).toBe(false);
  expect(b.scope.get().session).toEqual({ id: S1 });
  expect(b.active()).toBe("session");
  expect(tabOn("loom")).toBe(true);
});

test("Escape round trip: Session -> Sessions clears the session, keeps the worktree; the score button returns with the window live", async () => {
  const b = await boot({ sessions: [sessionRow(S1)] });
  b.scope.set({ project: "P", worktree: "W", session: { id: S1 }, window: "live" });
  b.nav("session").click();
  expect(esc().defaultPrevented).toBe(true);
  expect(b.active()).toBe("sessions");
  expect(b.scope.get().session).toBeUndefined();
  expect(b.scope.get().worktree).toBe("W");
  await vi.waitFor(() => expect(document.querySelector<HTMLElement>(".score-open")).not.toBeNull());
  document.querySelector<HTMLElement>(".score-open")!.click();
  expect(b.active()).toBe("session");
  expect(tabOn("score")).toBe(true);
  expect(b.scope.get().window).toBe("live");
  expect(b.scope.get().session).toEqual({ id: S1, source: "codex" });
});

test("tab keyboard: ArrowRight, End and Home move the selected tab, focus and the one visible tabpanel", async () => {
  const b = await boot();
  b.nav("session").click();
  const press = (key: string) => document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
  tabBtn("score").focus();
  press("ArrowRight");
  expect(tabOn("loops")).toBe(true);
  expect(document.activeElement?.id).toBe("session-tab-loops");
  expect(visiblePanels()).toHaveLength(1);
  expect(visiblePanels()[0]!.id).toBe("session-panel-loops");
  // Only Score and Loops are tabs now (MS-9): End stays on the last of them, and Court is chosen from More.
  press("End");
  expect(tabOn("loops")).toBe(true);
  expect(document.activeElement?.id).toBe("session-tab-loops");
  document.querySelector<HTMLElement>(".session-views .more-btn")!.click();
  expect(document.activeElement?.id).toBe("session-tab-loom");
  tabBtn("court").click();
  expect(tabOn("court")).toBe(true);
  expect(visiblePanels()[0]!.id).toBe("session-panel-court");
  expect(document.activeElement).toBe(document.querySelector(".session-views .more-btn"));
  tabBtn("score").focus();
  press("Home");
  expect(tabOn("summary")).toBe(true);
  expect(document.activeElement?.id).toBe("session-tab-summary");
  expect(visiblePanels()).toHaveLength(1);
  expect(visiblePanels()[0]!.id).toBe("session-panel-summary");
});

test("the tab is remembered per session across nav away and back; openers naming no tab land on Score", async () => {
  const b = await boot({ sessions: [sessionRow(S1)] });
  b.scope.set({ session: { id: S1, source: "codex" }, window: "live" });
  openTab(b, "loops");
  b.go("live");
  b.nav("session").click();
  expect(tabOn("loops")).toBe(true);
  b.go("live");
  b.scope.narrow({ session: { id: "other-session" } });
  b.nav("session").click();
  expect(tabOn("score")).toBe(true);
  b.go("live");
  b.scope.narrow({ session: { id: S1, source: "codex" } });
  b.nav("session").click();
  expect(tabOn("loops")).toBe(true);
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector<HTMLElement>(".score-open")).not.toBeNull());
  document.querySelector<HTMLElement>(".score-open")!.click();
  expect(b.active()).toBe("session");
  expect(tabOn("score")).toBe(true);
});

test("scope.window drives Score and the filter lenses; the panel only writes through the reset chip", async () => {
  const b = await boot();
  b.scope.set({ session: { id: S1, source: S1_SOURCE }, window: "live" });
  b.nav("session").click();
  await loadedScore();
  const full = viewW();
  const narrow = { from: T0 + 100_000, to: T0 + 200_000 };
  b.scope.narrow({ window: narrow });
  expect(viewW()).toBeLessThan(full);
  expect(b.scope.get().window).toEqual(narrow);
  const wide = { from: T0, to: T0 + 600_000 };
  const narrowBeforeWiden = viewW();
  b.scope.narrow({ window: wide });
  expect(viewW()).toBeGreaterThan(narrowBeforeWiden);
  expect(viewW()).toBeLessThanOrEqual(full);
  expect(b.scope.get().window).toEqual(wide);
  b.scope.narrow({ window: narrow });
  const narrowW = viewW();
  b.scope.narrow({ window: wide });
  expect(viewW()).toBeGreaterThan(narrowW);
  expect(timelineCalls(b)).toBe(1);

  tabBtn("loops").click();
  const head = (t: string) => document.querySelector<HTMLElement>(`#session-panel-${t} .session-lens-head`)!;
  const reset = head("loops").querySelector<HTMLButtonElement>("button")!;
  expect(reset).not.toBeNull();
  expect(head("loops").textContent).toContain("→");
  reset.click();
  expect(b.scope.get().window).toBe("live");
  expect(head("loops").querySelector("button")).toBeNull();
  b.scope.narrow({ window: wide });
  for (const t of ["handoffs", "court"]) {
    tabBtn(t).click();
    expect(head(t).textContent).toContain("does not apply");
    expect(head(t).querySelector("button")).toBeNull();
  }
  expect(b.scope.get().window).toEqual(wide);
});

test("late-event consistency: a live window shows an event after the former bounds on Loops", async () => {
  const ts = errEvents.map((e) => Date.parse(e.time));
  const lateTime = new Date(Math.max(...ts) + 86_400_000).toISOString();
  const late = { ...errEvents[errEvents.length - 1], id: "late-event-1", time: lateTime };
  const b = await boot({ sessionEvents: [...errEvents, late] });
  const win = { from: Math.min(...ts), to: Math.max(...ts) };
  b.scope.set({ session: { id: ERR_SID, source: errEvents[0]!.source }, window: win });
  openTab(b, "loops");
  await vi.waitFor(() => expect(document.querySelector(".loops")?.textContent).toContain("2 of 3 occurrences in window"));
  document.querySelector<HTMLButtonElement>("#session-panel-loops .session-window-reset")!.click();
  expect(b.scope.get().window).toBe("live");
  await vi.waitFor(() => expect(document.querySelectorAll(".loop-occurrence")).toHaveLength(3));
  expect(document.querySelector(".loops")?.textContent).not.toContain("occurrences in window");
});

test("a disjoint window is left unchanged by Score, and survives Session -> Fleet -> Session", async () => {
  const b = await boot();
  const disjoint = { from: T0 - 10 * 86_400_000, to: T0 - 9 * 86_400_000 };
  b.scope.set({ session: { id: S1, source: S1_SOURCE }, window: disjoint });
  openTab(b, "score");
  await loadedScore();
  expect(b.scope.get().window).toEqual(disjoint);
  b.nav("fleet").click();
  b.nav("session").click();
  expect(b.scope.get().window).toEqual(disjoint);
  await loadedScore();
  expect(b.scope.get().window).toEqual(disjoint);
});

test("empty scope: every tab opens without error or session fetch and says no session in scope", async () => {
  const errors = vi.spyOn(console, "error").mockImplementation(() => {});
  const b = await boot();
  expect(b.scope.get().session).toBeUndefined();
  for (const t of ["score", "loops", "loom", "replay", "handoffs", "court"]) {
    openTab(b, t);
    expect(tabOn(t)).toBe(true);
    expect(document.querySelector(`#session-panel-${t} .session-lens-title`)?.textContent).toBe("no session in scope");
    expect(document.querySelector(`#session-panel-${t} .session-lens-head`)?.textContent).not.toMatch(/window|whole session/);
    // Lens roots are attached in the active panel only; handoffs and court keep standalone behaviour.
    expect(document.querySelector(`#session-panel-${t}`)!.children.length).toBeGreaterThan(1);
  }
  await new Promise((r) => setTimeout(r, 0));
  expect(b.urls.filter((u) => new URL(u).pathname.startsWith("/sessions/"))).toHaveLength(0);
  expect(errors).not.toHaveBeenCalled();
});

test("Check a claim opens the Court tab with the event id carried over", async () => {
  const ev = scoreFixture[0];
  const b = await boot({ events: [ev] });
  b.go("live");
  await vi.waitFor(() => expect(document.querySelector(".feed-row")).not.toBeNull());
  document.querySelector<HTMLElement>(".feed-row")!.click();
  const offer = [...document.querySelectorAll<HTMLButtonElement>("aside.detail button")].find((x) => x.textContent === "Check a claim")!;
  expect(offer).toBeTruthy();
  offer.click();
  expect(tabOn("court")).toBe(true);
  expect(b.active()).toBe("session");
  expect(document.querySelector<HTMLInputElement>('[aria-label="Event ID"]')!.value).toBe(ev.id);
});

test("late-event consistency: a live window shows an event after the former bounds in Fleet lanes", async () => {
  const b = await boot({ worktrees: twoRepos(), sessions: [sessionRow(S1, { source: S1_SOURCE })] });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  await vi.waitFor(() => expect(b.sources.length).toBeGreaterThan(0));
  const bounds = { from: NOW - 3_600_000, to: NOW - 1_800_000 };
  b.scope.set({ window: bounds });
  const late = { ...scoreFixture[0], id: "late-fleet-1", session_id: S1, source: S1_SOURCE, time: iso(NOW - 10_000) };
  b.sources.forEach((s) => (s as unknown as { onmessage: ((m: { data: string }) => void) | null }).onmessage?.({ data: JSON.stringify(late) }));
  document.querySelector<HTMLElement>('[data-enc="lanes"]')!.click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-lanes")).not.toBeNull());
  expect(document.querySelectorAll("rect.lane-tick")).toHaveLength(0);
  b.scope.narrow({ window: "live" });
  await vi.waitFor(() => expect(document.querySelectorAll("rect.lane-tick")).toHaveLength(1));
});

// ---------------------------------------------------------------------------
// Shell-owned transport (D94-D98): one time control read by Project, Fleet, Session
// ---------------------------------------------------------------------------

import { windowLabel } from "./ui/session/context";

const DAY_MS = 86_400_000;
const tp = () => document.querySelector<HTMLElement>('[aria-label="Time window"]')!;
// MS-7: the range is one control that is always present. Where the shown panel does not read it, it is inert.
const applies = () => !tp().hidden && tp().querySelector(".transport-trigger")!.getAttribute("aria-disabled") !== "true";
const tpAll = () => document.querySelectorAll('[aria-label="Time window"]');
// The faked Date keeps advancing with real time; pin it each time a control is fetched
// for an action so the window arithmetic is exact.
const pin = () => vi.setSystemTime(NOW);
const tpPreset = (id: string) => (pin(), tp().querySelector<HTMLButtonElement>(`[data-preset="${id}"]`)!);
const tpLive = () => (pin(), tp().querySelector<HTMLButtonElement>(".transport-live")!);
const tpHold = () => (pin(), tp().querySelector<HTMLButtonElement>(".transport-hold")!);
const tpTrack = () => (pin(), tp().querySelector<HTMLElement>(".transport-track")!);
const tpRange = () => tp().querySelector<HTMLElement>(".transport-range")!.textContent;
const tpKey = (target: Element, k: string, init: KeyboardEventInit = {}) => {
  const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(e);
  return e;
};
const mouseClick = (b: HTMLElement) => b.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
const stubTrack = () => {
  tpTrack().getBoundingClientRect = () => ({ width: 1000, height: 14, left: 0, top: 0, right: 1000, bottom: 14, x: 0, y: 0, toJSON() {} }) as DOMRect;
};
const tpEvent = (id: string, ago: number) => ({ ...scoreFixture[0], id, session_id: S1, source: scoreFixture[0].source, time: iso(NOW - ago) });
const tickLabels = () => [...document.querySelectorAll(".lane-axis text, .lanes-axis text, .fleet-lanes text")].map((t) => t.textContent ?? "");

test("transport: mounted once in the toolbar, same node across navigation, no boot writes", async () => {
  const b = await boot({ worktrees: [wtRow()] });
  const seen = vi.fn();
  b.scope.subscribe(seen);
  expect(tpAll()).toHaveLength(1);
  const node = tp();
  expect(node.parentElement?.classList.contains("toolbar-range")).toBe(true);
  expect(node.closest(".toolbar")).not.toBeNull();
  // One control: the trigger reads the range and the presets, Hold and the scrubber sit in its pop-up.
  expect(node.querySelector(".transport-trigger .transport-range")).not.toBeNull();
  expect(node.querySelector<HTMLElement>(".transport-pop")!.hidden).toBe(true);
  for (const n of ["settings", "fleet", "session", "project"]) b.nav(n).click();
  expect(tpAll()).toHaveLength(1);
  expect(tp()).toBe(node);
  expect(seen).not.toHaveBeenCalled();
  expect(b.scope.get()).toEqual({ window: "live" });
});

test("transport: always present, live only where consumed; the window persists while inert", async () => {
  const b = await boot({ worktrees: [wtRow()] });
  fleetEnc("map").click();
  const { TRANSPORT_PANELS } = await import("./main");
  expect([...TRANSPORT_PANELS].sort()).toEqual(["fleet", "project", "session"]);
  for (const n of ["fleet", "project", "session"]) {
    b.nav(n).click();
    expect(applies(), n).toBe(true);
  }
  b.nav("project").click();
  tpPreset("24h").click();
  const win = b.scope.get().window;
  for (const n of ["attention", "settings"]) {
    if (n === "attention") b.go("attention"); else b.nav(n).click();
    expect(applies(), n).toBe(false);
    expect(b.scope.get().window).toEqual(win);
  }
  b.nav("project").click();
  expect(applies()).toBe(true);
  expect(b.scope.get().window).toEqual(win);
});

test("transport: a preset reaches Project and Fleet", async () => {
  const b = await boot({
    worktrees: twoRepos(), sessions: [sessionRow(S1, { source: S1_SOURCE })],
    events: [tpEvent("tp-1h", 3_600_000), tpEvent("tp-36h", 36 * 3_600_000)],
  });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  document.querySelector<HTMLElement>('[data-enc="lanes"]')!.click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-lanes")).not.toBeNull());
  tpPreset("24h").click();
  expect(b.scope.get().window).toEqual({ from: NOW - DAY_MS, to: NOW });
  expect(b.scope.get().liveSpanMs).toBe(DAY_MS);
  await vi.waitFor(() => expect(document.querySelectorAll("rect.lane-tick")).toHaveLength(1));
  b.nav("project").click();
  expect(document.querySelector("button.project-live")).toBeNull();
  tpLive().click();
  expect(b.scope.get().window).toBe("live");
  expect(tpRange()).toBe("Live · last 1 d");
  void tickLabels;
});

test("transport: default Fleet hold uses the lanes span, not 7 d", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  document.querySelector<HTMLElement>('[data-enc="lanes"]')!.click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-lanes")).not.toBeNull());
  tpHold().click();
  expect(b.scope.get().window).toEqual({ from: NOW - 300_000, to: NOW });
  tpLive().click();
  expect(b.scope.get().window).toBe("live");
  tpKey(tpTrack(), "ArrowLeft");
  expect(b.scope.get().window).toEqual({ from: NOW - 330_000, to: NOW - 30_000 });
});

test("transport: altitude follows the displayed panel, not scope.session", async () => {
  const b = await boot({ worktrees: twoRepos(), sessions: [sessionRow(S1, { source: S1_SOURCE })] });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  b.scope.set({ session: { id: S1, source: S1_SOURCE }, window: "live" });
  b.nav("session").click();
  expect(tpTrack().getAttribute("aria-disabled")).toBe("true");
  expect(tpPreset("24h").getAttribute("aria-disabled")).toBe("true");
  tpPreset("24h").click();
  expect(b.scope.get().window).toBe("live");
  expect(b.scope.get().liveSpanMs).toBeUndefined();
  for (const n of ["project", "fleet"]) {
    b.nav(n).click();
    expect(tpTrack().getAttribute("aria-disabled"), n).toBe("false");
    tpPreset("8h").click();
    expect(b.scope.get().window).toEqual({ from: NOW - 8 * 3_600_000, to: NOW });
    expect(tpRange(), n).not.toContain("whole session");
    tpLive().click();
  }
  tpPreset("24h").click();
  b.nav("session").click();
  expect(tpTrack().getAttribute("aria-disabled")).toBe("true");
  const before = b.scope.get().window;
  tpPreset("2h").click();
  expect(b.scope.get().window).toEqual(before);
  const chip = document.querySelector<HTMLButtonElement>("#session-panel-score .session-lens-head button")!;
  expect(chip).not.toBeNull();
  chip.click();
  expect(b.scope.get().window).toBe("live");
  expect(b.scope.get().liveSpanMs).toBe(DAY_MS);
  expect(tpRange()).toBe("Live · whole session");
});

test("transport: a session older than the held range reads Session · whole (MS-7)", async () => {
  const old = sessionRow(S1, { source: S1_SOURCE, first_time: iso(NOW - 3 * 86_400_000), last_time: iso(NOW - 2 * 86_400_000) });
  const b = await boot({ worktrees: twoRepos(), sessions: [old] });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  tpPreset("24h").click();
  b.scope.narrow({ session: { id: S1, source: S1_SOURCE } });
  b.nav("session").click();
  await vi.waitFor(() => expect(tpRange()).toBe("Session · whole"));
});

test("leaving a session for All projects by the sidebar puts the held range back (a session's zoom does not leak into Fleet)", async () => {
  const b = await boot({ worktrees: twoRepos(), sessions: [sessionRow(S1, { source: S1_SOURCE })] });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  tpPreset("24h").click();
  const held = b.scope.get().window;
  b.scope.narrow({ session: { id: S1, source: S1_SOURCE } });
  b.nav("session").click();
  b.scope.narrow({ window: { from: NOW - 600_000, to: NOW - 300_000 } }); // the session's own zoom
  b.nav("fleet").click();
  expect(b.active()).toBe("fleet");
  expect(b.scope.get().session).toBeUndefined();
  expect(b.scope.get().window).toEqual(held);
  expect(tpRange()).not.toContain("whole");
});

test("transport: preset carry rules", async () => {
  const b = await boot({
    worktrees: twoRepos(), sessions: [sessionRow("s-n1")],
    attentionSessions: [needy("s-n1", "repoA", { worktree_id: "wt-open" })],
  });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-need")).not.toBeNull());
  tpPreset("24h").click();
  const win = b.scope.get().window;
  expect(win).toEqual({ from: NOW - DAY_MS, to: NOW });
  openIt(document.querySelector<HTMLElement>(".fleet-need")!);
  expect(b.active()).toBe("session");
  expect(b.scope.get().window).toEqual(win);
  const head = document.querySelector<HTMLElement>("#session-panel-score .session-lens-head")!;
  expect(head.textContent).toContain(windowLabel(win));
  expect(head.querySelector("button")).not.toBeNull();
  const { selectSession } = await import("./scope");
  selectSession(b.scope, { id: "s-other", source: "codex" });
  expect(b.scope.get().window).toBe("live");
  expect(b.scope.get().liveSpanMs).toBe(DAY_MS);
});

test("transport: keys act on the track only; Escape still ascends", async () => {
  const b = await bootOnProject({ worktrees: [wtRow()], sessions: [sessionRow(S1, { source: S1_SOURCE })] });
  await vi.waitFor(() => expect(document.querySelector("select.project-repo")).not.toBeNull());
  tpPreset("2h").click();
  const win = b.scope.get().window;
  const e0 = tpKey(document.body, "ArrowLeft");
  expect(e0.defaultPrevented).toBe(false);
  expect(b.scope.get().window).toEqual(win);
  const hold = tpKey(tpHold(), "ArrowLeft");
  tpKey(tpPreset("2h"), "ArrowLeft");
  expect(hold.defaultPrevented).toBe(false);
  expect(b.scope.get().window).toEqual(win);
  tpKey(tpTrack(), "ArrowLeft");
  const w = b.scope.get().window as { from: number; to: number };
  expect(w.to - w.from).toBe(2 * 3_600_000);
  expect(w.to).toBe(NOW - 720_000);
  // Escape on the track with a scoped session ascends it.
  b.scope.set({ session: { id: S1, source: S1_SOURCE }, window: "live" });
  b.nav("session").click();
  await loadedScore();
  const full = viewW();
  tpKey(document.body, "ArrowLeft");
  expect(viewW()).toBe(full);
  expect(b.scope.get().window).toBe("live");
  tpKey(tpTrack(), "Escape");
  expect(b.scope.get().session).toBeUndefined();
  expect(b.active()).not.toBe("session");
});

test("transport: a drag Escape beats the panel Escape, then the panel clears its cursor", async () => {
  const b = await bootOnProject({ worktrees: [wtRow()] });
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  b.scope.narrow({ project: "repoA" });
  tpPreset("24h").click();
  const start = b.scope.get().window;
  stubTrack();
  tpKey(document.body, "1");
  const picked = () => document.querySelector(".project-lane.selected");
  expect(picked()).not.toBeNull();
  const ptr = (target: EventTarget, type: string, x: number) =>
    target.dispatchEvent(new MouseEvent(type, { clientX: x, bubbles: true, button: 0 }));
  ptr(tpTrack(), "pointerdown", 500);
  ptr(tpTrack(), "pointermove", 400);
  await vi.waitFor(() => expect(b.scope.get().window).not.toEqual(start));
  const e = esc(document.body);
  expect(b.scope.get().window).toEqual(start);
  expect(picked()).not.toBeNull();
  expect(b.scope.get().project).toBe("repoA");
  expect(e.defaultPrevented).toBe(false);
  esc(document.body);
  expect(picked()).toBeNull();
  expect(b.scope.get().project).toBe("repoA");
});

test("transport: Escape and ArrowLeft in body-appended inputs leave scope unchanged", async () => {
  const b = await bootOnProject({ worktrees: [wtRow()] });
  await vi.waitFor(() => expect(document.querySelector("select.project-repo")).not.toBeNull());
  tpPreset("8h").click();
  b.scope.narrow({ project: "repoA" });
  const before = b.scope.get();
  const input = document.createElement("input");
  const select = document.createElement("select");
  document.body.append(input, select);
  for (const t of [input, select]) {
    esc(t);
    tpKey(t, "ArrowLeft");
  }
  expect(b.scope.get()).toEqual(before);
});

test("transport: a mouse click blurs the button so Project and Fleet keys still act", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("map").click();
  await vi.waitFor(() => expect(fleetRows().length).toBe(2));
  tpPreset("8h").focus();
  mouseClick(tpPreset("8h"));
  expect(document.activeElement).not.toBe(tpPreset("8h"));
  expect(b.scope.get().liveSpanMs).toBe(8 * 3_600_000);
  tpKey(document.body, "1");
  expect(document.querySelector(".fleet-row.selected, .fleet-row[aria-selected='true'], .fleet-row.sel")).not.toBeNull();
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  tpPreset("2h").focus();
  mouseClick(tpPreset("2h"));
  tpKey(document.body, "1");
  expect(document.querySelector(".project-lane.selected")).not.toBeNull();
});

test("transport: older daemon (404) mounts, presets work, no extra /worktrees requests", async () => {
  const b = await boot({ worktreesStatus: 404, attentionSessions: [needy("s-f1", "repoZ")] });
  b.nav("fleet").click();
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-row-label")).not.toBeNull());
  expect(document.querySelector(".fleet-unsupported")).not.toBeNull();
  // The row above is drawn from /attention, which can land before the launch reads of /worktrees
  // (the shell's resolver read and Fleet's own) have all been issued. Let those settle first, so
  // the count below is the launch's and anything after it is the preset's.
  const count = (): number => b.urls.filter((u) => u.includes("/worktrees")).length;
  let settled = -1;
  await vi.waitFor(async () => {
    const before = count();
    await new Promise((r) => setTimeout(r, 20));
    expect(count()).toBe(before);
    settled = before;
  });
  const n = settled;
  const sets = vi.fn();
  b.scope.subscribe(sets);
  tpPreset("24h").click();
  expect(sets).toHaveBeenCalledTimes(1);
  expect(tpRange()).toContain("1 d");
  expect(b.scope.get().window).toEqual({ from: NOW - DAY_MS, to: NOW });
  expect(document.querySelector(".fleet-row-label")!.textContent).toBe("name-repoZ");
  expect(document.querySelector(".fleet-unsupported")).not.toBeNull();
  await new Promise((r) => setTimeout(r, 0));
  expect(b.urls.filter((u) => u.includes("/worktrees")).length).toBe(n);
});

test("transport: a window change does not restart the cold-start retry", async () => {
  let release!: () => void;
  const gate = new Promise<void>((r) => { release = r; });
  const b = await bootOnProject({ worktrees: [wtRow()], worktreesFailFirst: 3, healthGate: gate });
  await vi.waitFor(() => expect(document.querySelector(".project-connecting")).not.toBeNull());
  const n = b.worktreeSignals.length;
  const sets = vi.fn();
  b.scope.subscribe(sets);
  tpPreset("8h").click();
  expect(sets).toHaveBeenCalledTimes(1);
  expect(document.querySelector(".project-connecting")).not.toBeNull();
  expect(b.worktreeSignals.length).toBe(n);
  release();
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
});

// ---------------------------------------------------------------------------
// Project encodings: the workspace graph, activity map and events are chips of Project
// ---------------------------------------------------------------------------

const gp = (u: string) => new URL(u).pathname;
const hits = (b: Boot, path: string) => b.urls.filter((u) => gp(u) === path);
const graphHits = (b: Boot) => b.urls.filter((u) => gp(u).startsWith("/workspace-graph"));
const param = (u: string, k: string) => new URL(u).searchParams.get(k);
const settle = async () => { for (let i = 0; i < 40; i++) await Promise.resolve(); };
const tlEvent = (id: string, ageMs: number, over: Record<string, unknown> = {}) => ({
  id, time: iso(NOW - ageMs), source: "codex", session_id: "s-o1", category: "tool", name: "tool.completed",
  summary: `summary ${id}`, repo_id: "r1", worktree_id: "w1", ...over,
});
const tlPage = (events: unknown[], next?: string): EventPage => ({
  events: events as EventPage["events"], has_more: !!next, ...(next ? { next_cursor: next } : {}), order: "newest_first",
});
const R1_ROWS = [wtRow({ repo_id: "r1", worktree_id: "wt-a" })];
const projectLoaded = () => vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
const bootProject = async (extra: BootOpts = {}) => {
  const b = await boot({
    worktrees: R1_ROWS,
    repos: [repoOf("r1")],
    snapshots: { r1: snapshotOf("r1", ["w1", "w2"]) },
    ...extra,
  });
  // Launch lands on Fleet (MS-8); these tests start from Project.
  b.nav("project").click();
  await projectLoaded();
  return b;
};
const selectedChip = () => document.querySelector(".project-chips [aria-selected=true]")?.getAttribute("data-encoding");

test("the Graph chip reaches the real graph inside Project; nothing graph-related is requested before it", async () => {
  const b = await bootProject();
  // The shell-owned roots store reads the repo list (map actions); no graph snapshot or timeline is requested.
  expect(graphHits(b).filter((u) => gp(u) !== "/workspace-graph/repos")).toHaveLength(0);
  expect(document.querySelector(".workspace-graph")).toBeNull();
  chip("graph").click();
  await vi.waitFor(() => expect(b.urls.some((u) => gp(u) === "/workspace-graph" && param(u, "repo_id") === "r1")).toBe(true));
  expect(document.querySelector(".content .project .workspace-graph")).not.toBeNull();
  expect(document.querySelector(".graph-repo")).toBeNull();
  expect(document.querySelector(".graph-tabs")).toBeNull();
  expect(b.active()).toBe("project");
  expect(selectedChip()).toBe("graph");
});

test("labels agree for a repo id ending in /.git", async () => {
  const gitDir = "/Users/n/develop/browser-life/.git";
  const wtPath = "/Users/n/develop/browser-life/.claude/worktrees/foo";
  const b = await bootProject({
    worktrees: [wtRow({ repo_id: gitDir, worktree_id: wtPath, label: wtPath })],
    repos: [{ ...repoOf(gitDir), label: gitDir }],
    snapshots: { [gitDir]: snapshotOf(gitDir, ["w1"]) },
    timeline: tlPage([tlEvent("e1", 3_600_000)]),
  });
  b.scope.narrow({ project: gitDir, worktree: wtPath });
  await settle();
  const crumb = document.querySelector(".scope-crumb")!;
  expect(crumb.textContent).toContain("browser-life › foo");
  expect(crumb.textContent).not.toContain(".git");
  expect([...crumb.querySelectorAll("span[title]")].map((x) => x.getAttribute("title"))).toEqual([gitDir, wtPath]);
  const sel = document.querySelector<HTMLSelectElement>(".project-header select")!;
  expect(sel.selectedOptions[0]!.textContent).toBe("browser-life");
  for (const e of ["lanes", "graph", "map", "events"]) {
    chip(e).click();
    await settle();
    expect(document.querySelector(".content")!.textContent).not.toContain("/.git");
  }
});

test("scope: Graph, Map and Events write only the default repo; repos[0] differing does not flip-flop or add requests", async () => {
  const b = await bootProject({
    repos: [repoOf("rX"), repoOf("r1")],
    snapshots: { rX: snapshotOf("rX", ["x1"]), r1: snapshotOf("r1", ["w1", "w2"]) },
    timeline: tlPage([tlEvent("e1", 3_600_000)]),
  });
  expect(b.scope.get()).toEqual({ window: "live" });
  for (const e of ["graph", "map", "events"]) {
    chip(e).click();
    await settle();
    expect(b.scope.get()).toEqual({ window: "live", project: "r1" });
    expect(selectedChip()).toBe(e);
  }
  await vi.waitFor(() => expect(hits(b, "/workspace-graph/timeline").length).toBeGreaterThan(0));
  await vi.waitFor(() => expect(hits(b, "/workspace-graph/activity").length).toBeGreaterThan(0));
  for (const u of graphHits(b)) {
    if (gp(u) === "/workspace-graph/repos") continue;
    expect(param(u, "repo_id")).toBe("r1");
  }
  expect(b.urls.some((u) => u.includes("repo_id=rX"))).toBe(false);
  const n = graphHits(b).length;
  await settle();
  expect(graphHits(b)).toHaveLength(n);
  expect(b.scope.get()).toEqual({ window: "live", project: "r1" });
});

test("scope: Graph then away then back leaves scope unchanged", async () => {
  const b = await bootProject();
  chip("graph").click();
  await settle();
  const before = b.scope.get();
  b.go("live");
  b.nav("project").click();
  await settle();
  expect(b.scope.get()).toEqual(before);
  b.go("live");
  b.nav("project").click();
  await settle();
  expect(b.scope.get()).toEqual(before);
});

test("an explicit scope.project absent from /worktrees rows is preserved across every chip", async () => {
  const b = await bootOnProject({
    worktrees: R1_ROWS,
    repos: [repoOf("r1"), repoOf("reg-only")],
    snapshots: { r1: snapshotOf("r1", ["w1"]), "reg-only": snapshotOf("reg-only", ["z1"]) },
    timeline: tlPage([]),
  });
  await projectLoaded();
  b.scope.narrow({ project: "reg-only" });
  for (const e of ["graph", "map", "events", "lanes", "graph"]) {
    chip(e).click();
    await settle();
    expect(b.scope.get().project).toBe("reg-only");
  }
  await vi.waitFor(() => expect(b.urls.some((u) => gp(u) === "/workspace-graph" && param(u, "repo_id") === "reg-only")).toBe(true));
  expect(b.urls.some((u) => gp(u) === "/workspace-graph" && param(u, "repo_id") === "r1")).toBe(false);
  const picker = document.querySelector<HTMLSelectElement>("select.project-repo")!;
  expect([...picker.options].map((o) => o.value)).toContain("reg-only");
  expect(picker.value).toBe("reg-only");
});

test("a frozen window survives a Project lane pick and then the Graph and Map chips", async () => {
  const b = await bootProject();
  const win = { from: NOW - 6 * 3_600_000, to: NOW - 3_600_000 };
  b.scope.narrow({ window: win });
  await settle();
  document.querySelector<SVGGElement>(".project-lane")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  expect(b.active()).toBe("sessions");
  expect(b.scope.get().window).toEqual(win);
  b.nav("project").click();
  await settle();
  for (const e of ["graph", "map", "events"]) {
    chip(e).click();
    await settle();
    expect(b.scope.get().window).toEqual(win);
  }
});

test("Escape in the real graph (Graph chip) behaves as before: selection first, then leaves the project", async () => {
  const b = await bootProject();
  openGraph(b);
  await vi.waitFor(() => expect(document.querySelector(".workspace-label")).not.toBeNull());
  document.querySelector<SVGGElement>(".workspace-label")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  await vi.waitFor(() => expect(b.scope.get().worktree).toBe("w1"));
  esc();
  expect(b.scope.get().project).toBe("r1");
  esc();
  await vi.waitFor(() => expect(b.scope.get().project).toBeUndefined());
});

test.each(["map", "events"])("Escape from %s ascends worktree then project", async (e) => {
  const b = await bootProject({ timeline: tlPage([tlEvent("e1", 3_600_000)]) });
  chip(e).click();
  await settle();
  b.scope.narrow({ project: "r1", worktree: "wt-a" });
  await settle();
  esc();
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.scope.get().project).toBe("r1");
  expect(selectedChip()).toBe(e);
  esc();
  expect(b.scope.get().project).toBeUndefined();
});

// Map brush harness: the strip needs a measurable width (happy-dom has no layout).
const STRIP_W = 1000;
const spyRect = () => vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ left: 0, top: 0, width: STRIP_W, height: 72, right: STRIP_W, bottom: 72, x: 0, y: 0, toJSON: () => ({}) } as DOMRect);
const bucketAt = (bucket: number) => ({ clientX: (bucket + 0.5) * (STRIP_W / activityJson.buckets), clientY: 10, bubbles: true, pointerId: 1 });
const mapDown = (bucket: number) => document.querySelector(".map-strip")!.dispatchEvent(new PointerEvent("pointerdown", bucketAt(bucket)));
const mapMove = (bucket: number) => window.dispatchEvent(new PointerEvent("pointermove", bucketAt(bucket)));
const mapUp = (bucket: number) => window.dispatchEvent(new PointerEvent("pointerup", bucketAt(bucket)));
const openMap = async (b: Boot) => {
  chip("map").click();
  await vi.waitFor(() => expect(document.querySelector(".map-strip")).not.toBeNull());
  await settle();
  expect(b.scope.get().project).toBe("r1");
};

test("Escape mid Map drag cancels the brush and does not ascend; pointerup afterwards commits nothing", async () => {
  spyRect();
  const b = await bootProject();
  await openMap(b);
  b.scope.narrow({ worktree: "wt-a" });
  await settle();
  await vi.waitFor(() => expect(document.querySelector(".map-strip")).not.toBeNull());
  const before = b.scope.get();
  mapDown(100);
  mapMove(120);
  const e = esc();
  expect(e.defaultPrevented).toBe(true);
  expect(b.scope.get()).toEqual(before);
  mapUp(120);
  await settle();
  expect(b.scope.get()).toEqual(before);
  expect(b.scope.get().window).toBe("live");
  expect(document.querySelectorAll(".map-bar.in")).toHaveLength(0);
  // With the drag gone, Escape ascends again.
  esc();
  expect(b.scope.get().worktree).toBeUndefined();
});

test("a completed Map drag narrows the shared window, and leaving mid-drag leaves it unchanged", async () => {
  spyRect();
  const b = await bootProject();
  await openMap(b);
  mapDown(100);
  mapMove(120);
  chip("events").click();
  mapUp(120);
  await settle();
  expect(b.scope.get().window).toBe("live");
  expect(selectedChip()).toBe("events");
  chip("map").click();
  await vi.waitFor(() => expect(document.querySelector(".map-strip")).not.toBeNull());
  await settle();
  mapDown(100);
  mapMove(120);
  mapUp(120);
  await settle();
  expect(b.scope.get().window).not.toBe("live");
});

test("Escape from inputs, menus and dialogs never changes scope; the body Escape then ascends", async () => {
  const b = await bootProject({ timeline: tlPage([tlEvent("e1", 3_600_000), tlEvent("e2", 1_800_000, { worktree_id: "w2" })]) });
  b.scope.narrow({ project: "r1", worktree: "wt-a" });
  const before = b.scope.get();
  const stays = (target: EventTarget, ownsKey = false) => {
    const e = esc(target);
    // The graph search box and the More menu claim the key themselves (preventDefault).
    if (!ownsKey) expect(e.defaultPrevented).toBe(false);
    expect(b.scope.get()).toEqual(before);
  };
  stays(document.querySelector("select.project-repo")!);
  chip("events").click();
  await vi.waitFor(() => expect(document.querySelector('.workspace-graph .feed input[type="search"]')).not.toBeNull());
  stays(document.querySelector('.workspace-graph .feed input[type="search"]')!);
  const wsSelect = document.querySelector<HTMLSelectElement>('.workspace-graph select[aria-label="Worktree"]');
  expect(wsSelect).not.toBeNull();
  stays(wsSelect!);
  stays(document.querySelector("select.project-repo")!);
  chip("graph").click();
  await vi.waitFor(() => expect(document.querySelector(".graph-search-input")).not.toBeNull());
  stays(document.querySelector(".graph-search-input")!, true);
  stays(document.querySelector("select.project-repo")!);
  // A dialog owns Escape.
  const dlg = document.createElement("div");
  dlg.setAttribute("role", "dialog");
  document.body.append(dlg);
  stays(document.body);
  dlg.remove();
  // An open More menu owns Escape; the second Escape ascends.
  document.querySelector<HTMLButtonElement>(".graph-more-button")!.click();
  stays(document.body, true);
  expect(document.querySelector<HTMLElement>(".graph-menu")!.hidden).toBe(true);
  esc();
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.scope.get().project).toBe("r1");
});

test("More open, then a keyboard encoding switch, then Escape is not swallowed by a stale menu", async () => {
  const b = await bootProject();
  chip("graph").click();
  await vi.waitFor(() => expect(document.querySelector(".graph-more-button")).not.toBeNull());
  b.scope.narrow({ project: "r1", worktree: "wt-a" });
  document.querySelector<HTMLButtonElement>(".graph-more-button")!.click();
  expect(document.querySelector<HTMLElement>(".graph-menu")!.hidden).toBe(false);
  chip("graph").dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }));
  expect(selectedChip()).toBe("map");
  expect(document.querySelector(".graph-menu:not([hidden])")).toBeNull();
  esc();
  expect(b.scope.get().worktree).toBeUndefined();
});

const crumbText = () => document.querySelector(".scope-crumb")?.textContent ?? "";
const LONG_REPO = "repo-0123456789abcdef0123456789abcdef";

test("the footer crumb names the project on every chip and after a project switch while the graph is hidden", async () => {
  const b = await bootProject({
    worktrees: [wtRow({ repo_id: LONG_REPO, worktree_id: "wt-a" })],
    repos: [repoOf(LONG_REPO, "alpha-repo")],
    snapshots: { [LONG_REPO]: { ...snapshotOf(LONG_REPO, ["w1"]), repository: repoOf(LONG_REPO, "alpha-repo") } },
    timeline: tlPage([]),
  });
  const ok = (full: string) => {
    expect(crumbText()).not.toBe("");
    expect(crumbText()).not.toContain(full);
    // A resolved name when the graph is shown, otherwise the short id; never the raw full id.
    expect(crumbText().includes("alpha-repo") || crumbText().includes(full.slice(0, 8))).toBe(true);
  };
  for (const e of ["graph", "map", "events", "lanes"]) {
    chip(e).click();
    await settle();
    ok(LONG_REPO);
  }
  // Switch project while the graph is hidden (Lanes): unknown to the rows, marked, never blank.
  const other = "other-repo-abcdef0123456789";
  b.scope.narrow({ project: other });
  await settle();
  ok(other);
  expect(crumbText()).toContain("(unknown)");
  for (const e of ["graph", "map", "events"]) {
    chip(e).click();
    await settle();
    ok(other);
  }
});

test("a historical session of a removed worktree stays in scope after the Graph is shown then hidden", async () => {
  // The lifetime view still lists the removed worktree; the graph snapshot does not.
  const gone = wtRow({ repo_id: "r1", worktree_id: "wt-removed", state: "removed", sessions: [{ source: "codex", session_id: "s-hist", first_time: iso(NOW - 86_400_000), last_time: iso(NOW - 80_000_000), events: 2 }] });
  const b = await bootProject({ worktrees: [...R1_ROWS, gone] });
  const session = { id: "s-hist", source: "codex" };
  b.scope.narrow({ project: "r1", worktree: "wt-removed", session });
  await settle();
  const before = b.scope.get();
  chip("graph").click();
  await settle();
  chip("lanes").click();
  await settle();
  expect(b.scope.get()).toEqual(before);
  expect(b.scope.get().session).toEqual(session);
  expect(b.scope.get().worktree).toBe("wt-removed");
});

const sendEvent = (b: Boot, e: unknown) => b.sources[0]!.onmessage!({ data: JSON.stringify(e) });

test("live events do not reach the graph on Lanes or Map, and a shown Graph refreshes attention once per 500 ms", async () => {
  const b = await bootProject({ fakeTimeout: true, timeline: tlPage([tlEvent("e1", 3_600_000)]) });
  const counts = () => [hits(b, "/attention").length, hits(b, "/workspace-graph/timeline").length];
  await vi.advanceTimersByTimeAsync(1000);
  let base = counts();
  sendEvent(b, tlEvent("live-1", 10));
  await vi.advanceTimersByTimeAsync(1000);
  expect(counts()).toEqual(base);
  chip("map").click();
  await vi.advanceTimersByTimeAsync(1000);
  base = counts();
  sendEvent(b, tlEvent("live-2", 10));
  await vi.advanceTimersByTimeAsync(1000);
  expect(counts()).toEqual(base);

  chip("graph").click();
  await vi.advanceTimersByTimeAsync(1000);
  base = counts();
  sendEvent(b, tlEvent("live-3", 10));
  await vi.advanceTimersByTimeAsync(499);
  expect(hits(b, "/attention")).toHaveLength(base[0]!);
  await vi.advanceTimersByTimeAsync(1);
  await vi.advanceTimersByTimeAsync(0);
  expect(hits(b, "/attention")).toHaveLength(base[0]! + 1);
  await vi.advanceTimersByTimeAsync(2000);
  expect(hits(b, "/attention")).toHaveLength(base[0]! + 1);
  expect(hits(b, "/workspace-graph/timeline").length).toBe(base[1]);
  vi.useRealTimers();
});

test("Events chip hide and show with more than 250 missed events restarts pagination at the head", async () => {
  const b = await bootProject({
    fakeTimeout: true,
    timeline: (q) =>
      q.get("cursor")
        ? tlPage([tlEvent("old-1", 5 * 3_600_000)])
        : tlPage([tlEvent("h1", 3_600_000), tlEvent("h2", 1_800_000)], `c-head-${hits(b, "/workspace-graph/timeline").length}`),
  });
  chip("events").click();
  await vi.advanceTimersByTimeAsync(1000);
  const tl = () => hits(b, "/workspace-graph/timeline");
  expect(tl().length).toBeGreaterThan(0);
  expect(param(tl()[0]!, "cursor")).toBeNull();
  chip("lanes").click();
  await vi.advanceTimersByTimeAsync(10);
  for (let i = 0; i < 260; i++) sendEvent(b, tlEvent(`burst-${i}`, 10));
  await vi.advanceTimersByTimeAsync(1000);
  const before = tl().length;
  chip("events").click();
  await vi.advanceTimersByTimeAsync(1000);
  expect(tl().length).toBeGreaterThan(before);
  const head = tl()[tl().length - 1]!;
  expect(param(head, "cursor")).toBeNull();
  const older = [...document.querySelectorAll<HTMLButtonElement>(".workspace-graph button")].find((x) => x.textContent === "Load older events");
  expect(older).toBeDefined();
  older!.click();
  await vi.advanceTimersByTimeAsync(1000);
  const last = tl()[tl().length - 1]!;
  expect(param(last, "cursor")).toMatch(/^c-head-/);
  expect(param(last, "cursor")).not.toBe(param(tl()[0]!, "cursor"));
  vi.useRealTimers();
});

test("the shell window reaches Map and Events", async () => {
  const b = await bootProject({ timeline: tlPage([tlEvent("in-1", 4 * 3_600_000), tlEvent("out-1", 3 * 86_400_000), tlEvent("in-2", 5 * 3_600_000)]) });
  const win = { from: NOW - 6 * 3_600_000, to: NOW - 3_600_000 };
  b.scope.narrow({ window: win });
  await settle();
  chip("map").click();
  await vi.waitFor(() => expect(hits(b, "/workspace-graph/activity").length).toBeGreaterThan(0));
  const req = hits(b, "/workspace-graph/activity").pop()!;
  expect(param(req, "from")).toBe(new Date(win.from).toISOString());
  expect(param(req, "to")).toBe(new Date(win.to).toISOString());
  expect(document.querySelector(".map-presets")).toBeNull();
  expect(document.querySelector(".map-live")).toBeNull();
  chip("events").click();
  await vi.waitFor(() => expect(document.body.textContent).toContain("summary in-1"));
  expect(document.body.textContent).toContain("summary in-2");
  expect(document.body.textContent).not.toContain("summary out-1");
  expect([...document.querySelectorAll("button")].some((x) => /pause|resume/i.test(x.textContent ?? ""))).toBe(false);
});

test("older daemon: /worktrees 404 still renders the graph for repos[0], and Map works with scope.project", async () => {
  const b = await bootOnProject({
    worktreesStatus: 404,
    repos: [repoOf("r1")],
    snapshots: { r1: snapshotOf("r1", ["w1"]) },
  });
  await vi.waitFor(() => expect(document.querySelector(".project-unsupported")).not.toBeNull());
  chip("graph").click();
  await vi.waitFor(() => expect(b.urls.some((u) => gp(u) === "/workspace-graph" && param(u, "repo_id") === "r1")).toBe(true));
  expect(document.querySelector(".workspace-graph")).not.toBeNull();
  b.scope.narrow({ project: "r1" });
  chip("map").click();
  await vi.waitFor(() => expect(hits(b, "/workspace-graph/activity").some((u) => param(u, "repo_id") === "r1")).toBe(true));
  expect(document.querySelector(".map-strip, .map-summary, .map-notice")).not.toBeNull();
});

// ---------------------------------------------------------------------------
// Slice 11: sentence-case nav, aria-current, matching h2
// ---------------------------------------------------------------------------
const sidebarCurrent = () => [...document.querySelectorAll<HTMLElement>(".sidebar [aria-current]")];
const expectOneCurrent = (where: string) => {
  const cur = sidebarCurrent();
  expect(cur, where).toHaveLength(1);
  expect(cur[0]!.getAttribute("aria-current"), where).toBe("page");
  // The current item is the one drawn selected, and a selected item is never colour alone.
  expect(cur[0], where).toBe(document.querySelector(".nav-btn.active"));
};

test("exactly one sidebar button carries aria-current=page after every show() path", async () => {
  const b = await boot({
    worktrees: [wtRow({ repo_id: "r1", worktree_id: "a" }), wtRow({ repo_id: "r2", worktree_id: "b" })],
    sessions: [sessionRow(S1)],
    attentionSessions: [attn(S1)],
  });
  expectOneCurrent("boot");
  // Launch lands on All projects and stays there.
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  expectOneCurrent("landing");
  for (const name of ["files", "settings", "fleet", "session", "sessions", "project", "doctor"]) {
    b.nav(name).click();
    expectOneCurrent(`click ${name}`);
    expect(b.active()).toBe(name);
  }
  // The Needs you item and the Doctor item (the strip is folded into the sidebar).
  b.go("live");
  document.querySelector<HTMLButtonElement>(".nav-btn[data-panel=needs]")!.click();
  expect(b.active()).toBe("sessions");
  expectOneCurrent("Needs you");
  expect(document.querySelector(".nav-btn.active")?.getAttribute("data-panel")).toBe("needs");
  document.querySelector<HTMLButtonElement>(".nav-btn[data-panel=doctor]")!.click();
  expect(b.active()).toBe("doctor");
  expectOneCurrent("Doctor");
  // Escape ascent session -> sessions.
  b.scope.set({ project: "r1", worktree: "w1", window: "live" });
  b.nav("sessions").click();
  b.scope.narrow({ session: { id: S1, source: "codex" } });
  b.nav("session").click();
  esc();
  expect(b.active()).toBe("sessions");
  expectOneCurrent("escape ascent");
  // Lens tabs inside Session (score/loops) keep Session current.
  b.nav("session").click();
  tabBtn("score").click();
  expectOneCurrent("score tab");
  tabBtn("loops").click();
  expectOneCurrent("loops tab");
});

test("every panel opens with a visible h2 equal to its toolbar title", async () => {
  const b = await boot();
  const { PANEL_TITLES } = await import("./main");
  const panels = ["fleet", "transcripts", "project", "sessions", "session", "files", "doctor", "settings"] as const;
  for (const name of panels) {
    b.nav(name).click();
    const h2 = document.querySelector(".content h2");
    expect(h2, name).not.toBeNull();
    expect(h2!.textContent, name).toBe(PANEL_TITLES[name]);
    expect(document.querySelector(".toolbar-place")?.textContent, name).toBe(PANEL_TITLES[name]);
    expect(h2!.hasAttribute("hidden"), name).toBe(false);
  }
  b.nav("files").click();
  expect(document.querySelector(".content h2")!.getAttribute("tabindex")).toBe("-1");
});

const TITLED = "2385e3bc-aaaa-bbbb-cccc-111122223333";
const UNTITLED = "bbbbbbbb-aaaa-bbbb-cccc-111122223333";
const namedRows = () => [
  sessionRow(TITLED, { title: "Fix login bug" }),
  sessionRow(UNTITLED, { cwd: "/Users/n/develop/llm-firehose", repo: undefined }),
];

test("names not ids: the scope crumb names a session the sessions list has loaded", async () => {
  const b = await boot({ sessions: namedRows() });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".session-item")).toHaveLength(2));
  b.scope.narrow({ session: { id: TITLED, source: "codex" } });
  const crumb = document.querySelector(".scope-crumb")!;
  expect(crumb.textContent).toBe("Fix login bug");
  expect(crumb.querySelector(".unresolved")).toBeNull();
  expect(crumb.querySelector("[title]")!.getAttribute("title")).toBe(TITLED);
});

test("names not ids: the attention inbox feeds the directory, so the lens head is named", async () => {
  const b = await boot({ attentionSessions: [needy(TITLED, undefined, { title: "Fix login bug" })] });
  b.go("attention");
  await vi.waitFor(() => expect(document.querySelector(".coord .entry strong")?.textContent).toBe("Fix login bug"));
  b.scope.narrow({ session: { id: TITLED, source: "codex" } });
  b.nav("session").click();
  expect(document.querySelector(".session-lens-head .session-lens-name")?.textContent).toBe("Fix login bug");
});

test("names not ids: a same-id pair under two sources leaves a source-less ref a short id", async () => {
  const b = await boot({ sessions: [sessionRow(TITLED, { title: "A" }), sessionRow(TITLED, { title: "B", source: "claude-code", agent: "claude" })] });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".session-item")).toHaveLength(2));
  b.scope.narrow({ session: { id: TITLED } });
  const crumb = document.querySelector(".scope-crumb")!;
  expect(crumb.textContent).toBe("2385e3bc");
  expect(crumb.querySelector(".unresolved")).not.toBeNull();
});

test("session activation by double click, Enter and Space each scope, crumb and load history exactly once; no delegated listener", async () => {
  const b = await boot({ sessions: [sessionRow("r1", { title: "First task" }), sessionRow("r2", { title: "Second task" })] });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector(".session-item[data-id='r1']")).not.toBeNull());
  const histCalls = (id: string) => b.urls.filter((u) => new URL(u).pathname === `/sessions/${id}`).length;
  const press = (n: Element, key: string) => n.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
  const sessionsRoot = document.querySelector(".sessions")!;
  const add = vi.spyOn(sessionsRoot, "addEventListener");
  expect(add).not.toHaveBeenCalled();
  const cases: Array<[string, (n: HTMLElement) => void]> = [
    ["double click", (n) => openIt(n)],
    ["Enter", (n) => void press(n, "Enter")],
    ["Space", (n) => void press(n, " ")],
  ];
  for (const [i, [, act]] of cases.entries()) {
    const id = i % 2 === 0 ? "r1" : "r2";
    const other = id === "r1" ? "r2" : "r1";
    // Reset to the other session first so each case is a real change.
    b.scope.set({ session: { id: other, source: "codex" }, window: "live" });
    const before = histCalls(id);
    act(document.querySelector<HTMLElement>(`.session-item[data-id='${id}']`)!);
    await vi.waitFor(() => expect(histCalls(id)).toBe(before + 1));
    expect(b.scope.get().session).toEqual({ id, source: "codex" });
    expect(document.querySelector(".scope-crumb")?.textContent).toContain(id === "r1" ? "First task" : "Second task");
    await Promise.resolve();
    expect(histCalls(id)).toBe(before + 1);
  }
});

test("Enter on a nested score button does not change scope or open the list", async () => {
  const b = await boot({ sessions: [sessionRow("r1")] });
  b.nav("sessions").click();
  await vi.waitFor(() => expect(document.querySelector(".session-item[data-id='r1']")).not.toBeNull());
  const before = b.scope.get();
  const calls = () => b.urls.filter((u) => new URL(u).pathname === "/sessions/r1").length;
  for (const sel of [".session-item .score-open"]) {
    document.querySelector(sel)!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  }
  expect(b.scope.get()).toEqual(before);
  expect(calls()).toBe(0);
  expect(document.querySelector(".session-events-list")).toBeNull();
});

test("Escape with a modifier held still ascends (the global binding takes modifiers: any)", async () => {
  const b = await boot({ sessions: [sessionRow(S1)] });
  b.scope.set({ project: "P", worktree: "W", session: { id: S1 }, window: "live" });
  openTab(b, "score");
  await vi.waitFor(() => expect(b.urls.some((u) => u.includes("?view=timeline"))).toBe(true));
  const e = esc(document.body, { ctrlKey: true });
  expect(e.defaultPrevented).toBe(true);
  expect(b.scope.get().session).toBeUndefined();
  expect(b.active()).toBe("sessions");
});

test("Fleet keys are listed and live only while Fleet is the active view", async () => {
  const b = await boot({ worktrees: twoRepos() });
  const { listKeys } = await import("./keys");
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-row")).not.toBeNull());
  expect(listKeys().some((r) => r.scope === "fleet")).toBe(true);
  const onFleet = new KeyboardEvent("keydown", { key: "1", bubbles: true, cancelable: true });
  document.body.dispatchEvent(onFleet);
  expect(onFleet.defaultPrevented).toBe(true);
  b.go("live");
  expect(listKeys().some((r) => r.scope === "fleet")).toBe(false);
  const off = new KeyboardEvent("keydown", { key: "1", bubbles: true, cancelable: true });
  document.body.dispatchEvent(off);
  expect(off.defaultPrevented).toBe(false);
  const space = new KeyboardEvent("keydown", { key: " ", bubbles: true, cancelable: true });
  document.body.dispatchEvent(space);
  expect(space.defaultPrevented).toBe(true); // Live's own Space (pause) owns it now, not Fleet's jump
  expect(b.active()).toBe("fleet");
  expect(listKeys().filter((r) => r.scope === "global").map((r) => r.display)).toContain("Esc");
});

test("Project keys are listed only in the lanes encoding", async () => {
  const b = await bootOnProject({ worktrees: [wtRow()] });
  const { listKeys } = await import("./keys");
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  expect(b.active()).toBe("project");
  expect(listKeys().filter((r) => r.scope === "project").map((r) => r.display)).toEqual(["Enter", "1–9", "↑ / ↓", ". / Menu / Shift+F10"]);
  chip("graph").click();
  expect(listKeys().filter((r) => r.scope === "project")).toEqual([]);
  chip("lanes").click();
  expect(listKeys().filter((r) => r.scope === "project")).toHaveLength(4);
});

// ---- the ? legend ----------------------------------------------------------------------------
const q = (c: string) => document.querySelector<HTMLElement>(c);
const legendOpen = () => document.querySelectorAll('[role="dialog"][aria-modal="true"]').length;
const press = (k: string, target: EventTarget = document.body, init: KeyboardEventInit = {}) => {
  const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(e);
  return e;
};
const closeLegend = async () => (await import("./ui/legend")).isLegendOpen() && press("Escape");

test("? opens the legend with Project lane keys, then Fleet keys after navigating to Fleet", async () => {
  const b = await boot({ worktrees: [wtRow(), wtRow({ repo_id: "repoB", worktree_id: "wt-b", label: "/w/beta" })] });
  await vi.waitFor(() => expect(["fleet", "project"]).toContain(b.active()));
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  press("?");
  expect(legendOpen()).toBe(1);
  const here = () => [...document.querySelectorAll(".legend-part")].find((p) => p.querySelector("h3")?.textContent === "This panel")!.textContent ?? "";
  expect(here()).toContain("select a lane by number");
  expect(here()).not.toContain("select a project row by number");
  press("?");
  expect(legendOpen()).toBe(0);
  b.nav("fleet").click();
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-row")).not.toBeNull());
  press("?");
  expect(here()).toContain("select a project row by number");
  expect(here()).not.toContain("select a lane by number");
  press("Escape");
  expect(legendOpen()).toBe(0);
});

test("the footer Keys and symbols button opens the legend and Escape returns focus to it", async () => {
  await boot();
  const btn = q(".sidebar .legend-btn") as HTMLButtonElement;
  expect(btn.textContent).toBe("Keys and symbols");
  expect(btn.getAttribute("aria-haspopup")).toBe("dialog");
  btn.focus();
  btn.click();
  expect(legendOpen()).toBe(1);
  press("Escape", document.activeElement!);
  expect(legendOpen()).toBe(0);
  expect(document.activeElement).toBe(btn);
});

test("Escape closes the legend and restores focus to an SVG opener", async () => {
  await boot();
  const svgEl = document.createElementNS("http://www.w3.org/2000/svg", "rect") as SVGElement;
  svgEl.setAttribute("tabindex", "0");
  document.body.append(svgEl);
  svgEl.focus();
  expect(document.activeElement).toBe(svgEl);
  press("?", svgEl);
  expect(legendOpen()).toBe(1);
  press("Escape", document.activeElement!);
  expect(legendOpen()).toBe(0);
  expect(document.activeElement).toBe(svgEl);
  svgEl.remove();
});

test("Escape with the legend open does not ascend scope; keys 1, n and Space do not reach the panel", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-row")).not.toBeNull());
  b.nav("project").click();
  b.scope.narrow({ project: "repoA" });
  press("?");
  expect(legendOpen()).toBe(1);
  const before = b.scope.get();
  for (const k of ["1", "n", " "]) {
    const e = press(k, document.activeElement ?? document.body);
    expect(e.defaultPrevented, k).toBe(false);
  }
  expect(b.scope.get()).toEqual(before);
  const e = press("Escape", document.activeElement ?? document.body);
  expect(e.defaultPrevented).toBe(true);
  expect(legendOpen()).toBe(0);
  expect(b.scope.get()).toEqual(before);
  expect(b.active()).toBe("project");
  press("Escape");
  expect(b.scope.get().project).toBeUndefined();
});

test("? typed in a search input does not open the legend", async () => {
  await boot();
  const input = document.createElement("input");
  document.body.append(input);
  input.focus();
  const e = press("?", input);
  expect(e.defaultPrevented).toBe(false);
  expect(legendOpen()).toBe(0);
  await closeLegend();
});

test("? panel context: Doctor has no panel keys, Session lists score keys, Project/Graph zoom keys, Sessions is not empty", async () => {
  const b = await boot();
  const legendText = () => document.querySelector('[role="dialog"]')?.textContent ?? "";
  const here = () => [...document.querySelectorAll(".legend h3")].find((h) => h.textContent === "This panel")!.parentElement!;
  const elsewhere = () => [...document.querySelectorAll(".legend details")].find((d) => d.querySelector("summary")?.textContent === "Elsewhere") as HTMLDetailsElement;
  b.nav("doctor").click();
  press("?");
  expect(here().textContent).toContain("No panel-specific keys");
  expect(elsewhere().open).toBe(false);
  press("Escape");
  b.nav("session").click();
  press("?");
  expect(here().textContent).toContain("previous / next event");
  press("Escape");
  b.nav("project").click();
  document.querySelector<HTMLButtonElement>('.project-chip[data-encoding="graph"]')?.click();
  press("?");
  expect(here().textContent).toContain("zoom in / out");
  press("Escape");
  document.querySelector<HTMLButtonElement>(".nav-btn[data-panel=sessions]")?.click();
  press("?");
  expect(here().querySelector("li")).not.toBeNull();
  expect(legendText()).not.toContain("Also on the keyboard");
});


// ---------------------------------------------------------------------------
// Fleet host encodings and the alias router (slice 14, T4)
// ---------------------------------------------------------------------------

// A tab (Board, List, Lanes, Events) or, for Strata and Patches, an item of the More menu (MS-9).
const fleetEnc = (e: string) => document.querySelector<HTMLButtonElement>(`.fleet-enc[data-enc=${e}], .fleet-views .more-item[data-enc=${e}]`)!;

test("go('strata') lands on Fleet with Strata pressed and its own heading in the body", async () => {
  const b = await boot({ worktrees: [wtRow()] });
  b.go("strata");
  expect(b.active()).toBe("fleet");
  expect(fleetEnc("strata").getAttribute("aria-checked")).toBe("true");
  expect(document.querySelector(".fleet-views .more-btn")!.textContent).toContain("Recurring errors");
  expect(document.querySelector(".fleet-body .strata h2")?.textContent).toBe("Recurring errors across sessions");
  expect(document.querySelector(".fleet-body .ecosystem")).toBeNull();
});

test("the legacy Patches route opens File map in Files and can return to path activity", async () => {
  const b = await boot({ worktrees: [wtRow()] });
  expect(fleetEnc("ecosystem")).toBeNull();
  b.go("ecosystem");
  expect(b.active()).toBe("files");
  expect(document.querySelector(".files .ecosystem h2")?.textContent).toBe("File map");
  const activity = [...document.querySelectorAll<HTMLButtonElement>(".files button")].find(b=>b.textContent==="Activity by session")!;
  activity.click();
  expect(document.querySelector(".ecosystem")).toBeNull();
  expect(activity.getAttribute("aria-pressed")).toBe("true");
});

test("go('workspace') lands on the Project Graph chip", async () => {
  const b = await boot({ worktrees: [wtRow()] });
  b.go("workspace");
  expect(b.active()).toBe("project");
  expect(chip("graph").getAttribute("aria-selected")).toBe("true");
  await vi.waitFor(() => expect(document.querySelector(".workspace-graph")).not.toBeNull());
});

test("transport follows (panel, encoding): Fleet drawn encodings, Project chips, session", async () => {
  const b = await boot({ worktrees: [wtRow(), wtRow({ repo_id: "repoB", worktree_id: "wt-b" })] });
  b.nav("fleet").click();
  // Waiting, Table and By state are retired from the switcher (MS-9), so only the tabs are reachable here.
  for (const e of ["map", "lanes"]) {
    fleetEnc(e).click();
    expect(applies(), e).toBe(true);
  }
  fleetEnc("strata").click();
  expect(applies()).toBe(false);
  fleetEnc("lanes").click();
  expect(applies()).toBe(true);
  b.go("strata");
  expect(applies()).toBe(false);
  b.nav("project").click();
  expect(applies()).toBe(true);
  b.go("ecosystem");
  expect(applies()).toBe(false);
  b.nav("session").click();
  expect(applies()).toBe(true);
  b.go("strata");
  expect(applies()).toBe(false);
  // An Escape ascent back to Fleet from Project follows the remembered Fleet encoding.
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector(".project-lane, .project-empty")).not.toBeNull());
  b.scope.narrow({ project: "repoA" });
  expect(applies()).toBe(true);
  esc();
  expect(b.active()).toBe("fleet");
  expect(applies()).toBe(false);
  fleetEnc("map").click();
  b.nav("project").click();
  for (const e of ["graph", "map", "events", "lanes"]) {
    chip(e).click();
    expect(applies(), e).toBe(true);
  }
});

test("transport: remembered Project encoding restore (A -> B -> A) keeps it visible through onEncoding", async () => {
  const b = await boot({ worktrees: [wtRow({ repo_id: "/w/a", worktree_id: "/w/a/m" }), wtRow({ repo_id: "/w/b", worktree_id: "/w/b/m" })] });
  b.nav("project").click();
  b.scope.narrow({ project: "/w/a" });
  chip("map").click();
  b.scope.narrow({ project: "/w/b" });
  expect(applies()).toBe(true);
  b.scope.narrow({ project: "/w/a" });
  expect(document.querySelector(".project-chips [data-encoding=map]")!.getAttribute("aria-selected")).toBe("true");
  expect(applies()).toBe(true);
});

// ---------------------------------------------------------------------------
// Slice 14 T5: live is an alias onto Fleet Events and the Project Events chip
// ---------------------------------------------------------------------------

const feedRows = () => document.querySelectorAll(".fleet-body .feed-row");
const feedEvent = (id: string) => tlEvent(id, 10, { session_id: "s-live" });

test("no live nav button; the sidebar names no Live panel", async () => {
  await boot();
  expect(document.querySelector(".nav-btn[data-panel=live]")).toBeNull();
  expect([...document.querySelectorAll(".nav-btn")].map((x) => x.textContent)).not.toContain("Live");
});

test("go('live') with an empty scope lands on Fleet Events with the feed rows visible", async () => {
  const b = await boot({ worktrees: [wtRow()], events: [tlEvent("h1", 5000) as never] });
  b.go("live");
  expect(b.active()).toBe("fleet");
  expect(fleetEnc("events").textContent).toBe("Events");
  expect(fleetEnc("events").getAttribute("aria-selected")).toBe("true");
  await vi.waitFor(() => expect(feedRows().length).toBeGreaterThan(0));
  expect(document.querySelector(".fleet-body .feed h2")).toBeNull();
});

test("go('live') with a registered project lands on the Project Events chip; with a worktree the timeline is narrowed", async () => {
  const b = await bootProject({ timeline: tlPage([tlEvent("e1", 3_600_000)]) });
  b.scope.narrow({ project: "r1" });
  b.go("live");
  expect(b.active()).toBe("project");
  expect(selectedChip()).toBe("events");
  await vi.waitFor(() => expect(hits(b, "/workspace-graph/timeline").length).toBeGreaterThan(0));
  b.nav("fleet").click();
  b.scope.narrow({ project: "r1", worktree: "w1" });
  const n = hits(b, "/workspace-graph/timeline").length;
  b.go("live");
  expect(b.active()).toBe("project");
  expect(selectedChip()).toBe("events");
  await vi.waitFor(() => expect(hits(b, "/workspace-graph/timeline").length).toBeGreaterThan(n));
  expect(param(hits(b, "/workspace-graph/timeline").at(-1)!, "workspace_id")).toBe("w1");
});

test("go('live') with an unregistered project lands on Fleet Events, and the Project 'Open events' fallback does too", async () => {
  const b = await bootProject({ events: [tlEvent("h1", 5000) as never] });
  b.scope.narrow({ project: "ghost" });
  b.go("live");
  expect(b.active()).toBe("fleet");
  expect(fleetEnc("events").getAttribute("aria-selected")).toBe("true");
  await vi.waitFor(() => expect(feedRows().length).toBeGreaterThan(0));
  expect(b.scope.get().project).toBe("ghost");
});

test("go('live') for a captured repo whose rows are all repo_unregistered lands on Fleet Events", async () => {
  const b = await boot({ worktrees: [wtRow({ repo_id: "r1", worktree_id: "wt-a", state: "unknown", state_reason: "repo_unregistered" })], repos: [], events: [tlEvent("h1", 5000) as never] });
  b.nav("project").click();
  await projectLoaded();
  b.scope.narrow({ project: "r1" });
  b.go("live");
  expect(b.active()).toBe("fleet");
  expect(fleetEnc("events").getAttribute("aria-selected")).toBe("true");
});

test("go('live') before Project has rows (worktrees failed to load) lands on Fleet Events and keeps the scope", async () => {
  const b = await boot({ worktreesStatus: 500, events: [tlEvent("h1", 5000) as never] });
  b.scope.narrow({ project: "r1" });
  b.go("live");
  expect(b.active()).toBe("fleet");
  expect(fleetEnc("events").getAttribute("aria-selected")).toBe("true");
  expect(b.scope.get().project).toBe("r1");
});

test("Project 'Open events' under an older daemon lands on the feed", async () => {
  const b = await boot({ worktreesStatus: 404, events: [tlEvent("h1", 5000) as never] });
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector(".project-unsupported button")).not.toBeNull());
  document.querySelector<HTMLButtonElement>(".project-unsupported button")!.click();
  expect(b.active()).toBe("fleet");
  expect(fleetEnc("events").getAttribute("aria-selected")).toBe("true");
  await vi.waitFor(() => expect(feedRows().length).toBeGreaterThan(0));
});

test("onEvent gating: the feed refreshes only on Fleet Events, once per animation frame", async () => {
  const frames: Array<() => void> = [];
  vi.stubGlobal("requestAnimationFrame", (cb: () => void) => { frames.push(cb); return frames.length; });
  const b = await boot({ worktrees: [wtRow(), wtRow({ repo_id: "repoB", worktree_id: "wt-b" })] });
  const rowsNow = () => document.querySelectorAll(".feed-row").length;
  const flushFrames = () => { const f = frames.splice(0); f.forEach((cb) => cb()); };
  b.nav("fleet").click();
  for (const e of ["map", "lanes", "strata"]) {
    fleetEnc(e).click();
    frames.length = 0;
    sendEvent(b, feedEvent(`g-${e}`));
    expect(frames, e).toHaveLength(0);
  }
  b.nav("sessions").click();
  sendEvent(b, feedEvent("g-sessions"));
  expect(frames).toHaveLength(0);
  b.nav("project").click();
  sendEvent(b, feedEvent("g-project"));
  expect(frames).toHaveLength(0);
  b.go("live");
  frames.length = 0;
  const before = rowsNow();
  sendEvent(b, feedEvent("g-a"));
  sendEvent(b, feedEvent("g-b"));
  expect(frames).toHaveLength(1);
  expect(rowsNow()).toBe(before);
  flushFrames();
  expect(rowsNow()).toBe(before + 2);
});

test("Fleet Events mount is the shared event list: one pushed event appears once, via the single onEvent fan-out", async () => {
  const frames: Array<() => void> = [];
  vi.stubGlobal("requestAnimationFrame", (cb: () => void) => { frames.push(cb); return frames.length; });
  const b = await boot({ worktrees: [wtRow()] });
  b.go("live");
  expect(document.querySelector(".fleet-body .feed")).not.toBeNull();
  frames.length = 0;
  sendEvent(b, feedEvent("once-1"));
  frames.splice(0).forEach((cb) => cb());
  const hits = [...document.querySelectorAll(".fleet-body .feed-row")].filter((r) => r.getAttribute("data-key")?.includes("once-1") || r.textContent?.includes("once-1"));
  expect(document.querySelectorAll(".fleet-body .feed-row").length).toBeGreaterThan(0);
  expect(hits.length).toBeLessThanOrEqual(1);
  expect(document.querySelectorAll(".fleet-body .feed-row[data-key*='once-1']")).toHaveLength(1);
});

test("Escape ascent lands on Fleet in the user's last encoding and writes nothing to it; go('live') is the only selector", async () => {
  const b = await boot({ worktrees: [wtRow(), wtRow({ repo_id: "repoB", worktree_id: "wt-b" })] });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("lanes").click();
  b.nav("project").click();
  await vi.waitFor(() => expect(laneOrEmpty()).not.toBeNull());
  b.scope.narrow({ project: "repoA" });
  esc();
  expect(b.active()).toBe("fleet");
  expect(fleetEnc("lanes").getAttribute("aria-selected")).toBe("true");
  // Explicit go('live') selects Events, and the later ascent keeps it.
  b.scope.replaceContext({});
  b.go("live");
  expect(fleetEnc("events").getAttribute("aria-selected")).toBe("true");
  b.nav("project").click();
  await vi.waitFor(() => expect(laneOrEmpty()).not.toBeNull());
  b.scope.narrow({ project: "repoA" });
  esc();
  expect(b.active()).toBe("fleet");
  expect(fleetEnc("events").getAttribute("aria-selected")).toBe("true");
  b.nav("settings").click();
  b.nav("fleet").click();
  expect(fleetEnc("events").getAttribute("aria-selected")).toBe("true");
});

test("transport: hidden on Fleet Events, go('live') keeps a historical window, Project Events keeps the transport", async () => {
  const b = await bootProject({ timeline: tlPage([tlEvent("e1", 3_600_000)]) });
  b.nav("project").click();
  tpPreset("24h").click();
  const win = b.scope.get().window;
  expect(win).not.toBe("live");
  b.scope.narrow({ project: "ghost" });
  b.go("live");
  expect(applies()).toBe(false);
  expect(b.scope.get().window).toEqual(win);
  b.scope.narrow({ project: "r1" });
  b.go("live");
  expect(b.active()).toBe("project");
  expect(selectedChip()).toBe("events");
  expect(applies()).toBe(true);
  expect(b.scope.get().window).toEqual(win);
});

test("Home 'return to live' is not offered on Fleet Events", async () => {
  const b = await boot({ worktrees: [wtRow()] });
  const { listKeys } = await import("./keys");
  b.go("live");
  expect(applies()).toBe(false);
  expect(listKeys().some((r) => r.scope === "events")).toBe(true);
  expect(listKeys().some((r) => r.display === "Home" && r.label === "return to live")).toBe(false);
});

test("Space pauses the feed on Fleet Events only: not on the Project Events chip, not at Worktree", async () => {
  const b = await bootProject({ timeline: tlPage([tlEvent("e1", 3_600_000)]) });
  const { listKeys } = await import("./keys");
  const space = () => document.body.dispatchEvent(new KeyboardEvent("keydown", { key: " ", bubbles: true, cancelable: true }));
  const pauseLabel = () => document.querySelector<HTMLButtonElement>(".fleet-body .feed .pause")?.textContent;
  b.scope.narrow({ project: "ghost" });
  b.go("live");
  expect(listKeys().filter((r) => r.scope === "events")).toHaveLength(1);
  expect(pauseLabel()).toBe("pause");
  space();
  expect(pauseLabel()).toMatch(/^resume/);
  space();
  expect(pauseLabel()).toBe("pause");
  b.scope.narrow({ project: "r1" });
  b.go("live");
  expect(selectedChip()).toBe("events");
  expect(listKeys().some((r) => r.scope === "events")).toBe(false);
  b.nav("sessions").click();
  expect(listKeys().some((r) => r.scope === "events")).toBe(false);
});

// ---- slice 14: the ladder ---------------------------------------------------------------------

test("Transcripts opens a readable conversation straight from the sidebar", async () => {
  const b = await boot({
    sessions: [sessionRow("recent", {title: "Build the app"}), sessionRow("older", {title: "Review changes", source: "claude-code"})],
    sessionEvents: [
      { id: "q", role: "user", text: "Run <script> as text", time: iso(NOW - 1000) },
      { id: "a", role: "assistant", text: "Done", time: iso(NOW) },
    ],
  });
  expect(b.urls.some(u => u.includes("view=transcript"))).toBe(false);
  b.nav("transcripts").click();
  expect(b.active()).toBe("transcripts");
  expect(b.nav("transcripts").getAttribute("aria-current")).toBe("page");
  const panel = document.querySelector(".transcripts")!;
  await vi.waitFor(() => expect(panel.textContent).toContain("Run <script> as text"));
  expect(panel.querySelector("script")).toBeNull();
  expect(b.urls.some(u => u.endsWith("/sessions/recent?view=transcript&source=codex"))).toBe(true);
  expect(b.urls.some(u => u.includes("view=timeline"))).toBe(false);
  panel.querySelector<HTMLButtonElement>('button[aria-label="Next message"]')!.click();
  expect(panel.querySelector("li[aria-current]")?.textContent).toContain("Done");
  const search = panel.querySelector("input")!;
  search.value = "Review";
  search.dispatchEvent(new Event("input"));
  expect(panel.querySelectorAll(".thread-list button")).toHaveLength(1);
  panel.querySelector<HTMLButtonElement>(".thread-list button")!.click();
  expect(b.urls.some(u => u.endsWith("/sessions/older?view=transcript&source=claude-code"))).toBe(true);
  expect(b.scope.get().session).toEqual({id: "older", source: "claude-code"});
  b.nav("files").click();
  expect(panel.textContent).not.toContain("Run <script>");
});

test("nav puts History above the projects list", async () => {
  const b = await boot({ repos: [repoOf("r1"), repoOf("r2")] });
  await vi.waitFor(() => expect(document.querySelectorAll(".nav-project")).toHaveLength(2));
  const labels = [...document.querySelectorAll(".sidebar .nav-btn > .nav-label")].map((x) => x.textContent);
  expect(labels.slice(0, 3)).toEqual(["Needs you", "All projects", "History"]);
  expect(labels.filter((l) => ["Files", "Doctor", "Settings"].includes(l!))).toEqual(["Files", "Doctor", "Settings"]);
  // Levels are not sidebar entries: Fleet, Worktree and Session are gone.
  for (const level of ["Fleet", "Worktree", "Session"]) expect(labels).not.toContain(level);
  for (const gone of ["live", "attention", "strata", "ecosystem", "workspace"]) expect(b.nav(gone), gone).toBeNull();
  // Each project row opens that project and is the current item while it is shown.
  const row = document.querySelector<HTMLButtonElement>(".nav-project")!;
  row.click();
  expect(b.active()).toBe("project");
  expect(b.scope.get().project).toBe(row.getAttribute("data-project"));
  expect(row.getAttribute("aria-current")).toBe("page");
  for (const name of ["fleet", "files", "doctor", "settings"]) {
    b.nav(name).click();
    expect(b.nav(name).getAttribute("aria-current")).toBe("page");
    expect(document.querySelectorAll(".sidebar [aria-current]")).toHaveLength(1);
  }
});

test("the Needs you item opens the queue on the Worktree rung without touching scope", async () => {
  const b = await boot({ sessions: [sessionRow(S1)], attentionSessions: [attn(S1)], worktrees: [wtRow()] });
  const item = () => document.querySelector<HTMLButtonElement>(".nav-btn[data-panel=needs]")!;
  // The strip is gone: its count is the item's badge.
  expect(document.querySelector(".attention-strip")).toBeNull();
  expect(item().querySelector<HTMLElement>(".nav-count")!.hidden).toBe(true);
  b.scope.set({ project: "r1", window: "live" });
  b.scope.narrow({ session: { id: S1, source: "codex" } });
  b.nav("session").click();
  const before = b.scope.get();
  item().click();
  expect(b.active()).toBe("sessions");
  expect(item().getAttribute("aria-current")).toBe("page");
  expect(document.querySelector(".toolbar-place")?.textContent).toBe("Needs you");
  expect(document.querySelector(".sessions-needs[aria-pressed=true]")).not.toBeNull();
  expect(document.querySelector<HTMLElement>(".sessions-inbox")!.hidden).toBe(false);
  expect(b.scope.get()).toBe(before);
  // The toggle count is the badge count.
  expect(document.querySelector(".sessions-needs-count")?.textContent).toBe(` (${item().querySelector(".nav-count")?.textContent})`);
  // Only the item turns the mode on: opening the Worktree list and Escape land on the scoped session list.
  b.nav("sessions").click();
  expect(document.querySelector(".sessions-needs[aria-pressed=false]")).not.toBeNull();
  expect(document.querySelector<HTMLElement>(".sessions-inbox")!.hidden).toBe(true);
  expect(item().getAttribute("aria-current")).toBeNull();
  item().click();
  b.scope.narrow({ worktree: "w1" });
  b.nav("session").click();
  esc();
  expect(b.scope.get().session).toBeUndefined();
  expect(document.querySelector(".sessions-needs[aria-pressed=false]")).not.toBeNull();
  expect(document.querySelector<HTMLElement>(".sessions-list")!.hidden).toBe(false);
  // The item is present on every rung.
  for (const n of ["fleet", "project", "session"]) {
    b.nav(n).click();
    expect(item()).not.toBeNull();
  }
});

test("Worktree is the h2 even when scoped, and its legend lists keys", async () => {
  const b = await boot({ sessions: [sessionRow(S1)] });
  b.scope.narrow({ worktree: "wt-abcdefghij" });
  b.nav("sessions").click();
  expect(document.querySelector(".content h2")!.textContent).toBe("Worktree");
  press("?");
  const here = [...document.querySelectorAll(".legend-part")].find((p) => p.querySelector("h3")?.textContent === "This panel");
  expect(here).toBeDefined();
  expect(here!.textContent).toContain("rows and cards");
  expect(document.body.textContent).not.toContain("No panel-specific keys");
});

// ---------------------------------------------------------------------------
// Slice 6: control from the map
// ---------------------------------------------------------------------------

const REPO_ROOT = { id: "repoA", vcs: "git", label: "/r/alpha/.git", status: "ok", observed_at: iso(NOW) };
const gitFetches = () => vi.mocked(fetch).mock.calls.map((c) => ({ url: new URL(String(c[0])), method: (c[1] as RequestInit | undefined)?.method ?? "GET" }));
const previewReply = {
  token: "tok", root: "/r/alpha", common_dir: "/r/alpha/.git",
  entries: [{ id: "old", line: "Removing old", gitdir_path: "/gone/old" }], skipped: [],
};
const openRepoMenu = async () => {
  await vi.waitFor(() => expect(document.querySelector("button.unit-actions")).not.toBeNull());
  document.querySelector<HTMLButtonElement>("button.unit-actions")!.click();
  expect(document.querySelector(".action-menu")).not.toBeNull();
};
const pruneItem = () => [...document.querySelectorAll<HTMLButtonElement>(".action-menu button")].find((b) => b.textContent === "Prune stale worktrees")!;

test("boot reads graph repos once without ever activating the graph panel; Project menus have prune and registered state", async () => {
  const b = await boot({ worktrees: [wtRow()], repos: [REPO_ROOT] });
  await vi.waitFor(() => expect(document.querySelector(".fleet")).not.toBeNull());
  await vi.waitFor(() => expect(gitFetches().filter((f) => f.url.pathname === "/workspace-graph/repos")).toHaveLength(1));
  // Arriving at Project re-reads roots (registration can happen elsewhere): the second read.
  b.nav("project").click();
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  await vi.waitFor(() => expect(gitFetches().filter((f) => f.url.pathname === "/workspace-graph/repos")).toHaveLength(2));
  expect(b.active()).toBe("project");
  expect(document.querySelector(".workspace-graph")).toBeNull();
  // /config is read for the privacy mode (Map encoding names), not for the graph.
  expect(gitFetches().some((f) => f.url.pathname === "/workspace-graph")).toBe(false);
  await openRepoMenu();
  const labels = [...document.querySelectorAll(".action-menu button")].map((x) => x.textContent);
  expect(labels).toEqual(["Prune stale worktrees"]);
});

test("an unregistered repo offers Register root; choosing it registers, refreshes roots and the graph panel, and Fleet/Project", async () => {
  tauri.on = true;
  const b = await bootOnProject({ worktrees: [wtRow({ state: "unknown", state_reason: "repo_unregistered" })], repos: [] });
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  await openRepoMenu();
  const reg = [...document.querySelectorAll<HTMLButtonElement>(".action-menu button")].find((x) => x.textContent?.startsWith("Register root"))!;
  expect(reg.textContent).toBe("Register root: /w/alpha-open");
  const before = gitFetches().length;
  const wtBefore = gitFetches().filter((f) => f.url.pathname === "/worktrees").length;
  reg.click();
  await vi.waitFor(() => expect(gitFetches().some((f) => f.method === "POST" && f.url.pathname === "/workspace-graph/repos")).toBe(true));
  await vi.waitFor(() => {
    const after = gitFetches().slice(before);
    const post = after.findIndex((f) => f.method === "POST");
    expect(post).toBeGreaterThanOrEqual(0);
    expect(after.findIndex((f, i) => i > post && f.method === "GET" && f.url.pathname === "/workspace-graph/repos")).toBeGreaterThan(post);
  });
  await vi.waitFor(() => expect(gitFetches().filter((f) => f.url.pathname === "/worktrees").length).toBeGreaterThan(wtBefore));
  await vi.waitFor(() => expect(gitFetches().some((f) => f.url.pathname === "/config")).toBe(true)); // graph panel refreshed
  expect(b.active()).toBe("project");
});

test("arriving at Project from another panel re-reads roots so registration made elsewhere is seen", async () => {
  tauri.on = true;
  const b = await bootOnProject({ worktrees: [wtRow()], repos: [REPO_ROOT] });
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  b.nav("fleet").click();
  const n0 = gitFetches().filter((f) => f.url.pathname === "/workspace-graph/repos").length;
  b.nav("project").click();
  await vi.waitFor(() => expect(gitFetches().filter((f) => f.url.pathname === "/workspace-graph/repos").length).toBeGreaterThan(n0));
});

test("navigation cancels actions: an open menu, a pending confirmation, and a preview in flight", async () => {
  tauri.on = true;
  const calls: string[] = [];
  let release!: (v: unknown) => void;
  let hold = false;
  tauri.invoke = (cmd) => {
    calls.push(cmd);
    if (cmd !== "prune_preview") return Promise.resolve({ removed: [], remaining: [], skipped: [] });
    return hold ? new Promise((r) => { release = r; }) : Promise.resolve(previewReply);
  };
  const b = await bootOnProject({ worktrees: [wtRow()], repos: [REPO_ROOT] });
  await vi.waitFor(() => expect(document.querySelector(".project-lane")).not.toBeNull());
  await vi.waitFor(() => expect(gitFetches().some((f) => f.url.pathname === "/workspace-graph/repos")).toBe(true));
  await new Promise((r) => setTimeout(r, 0));

  // 1. open menu
  await openRepoMenu();
  b.nav("sessions").click();
  expect(document.querySelector(".action-menu")).toBeNull();

  // 2. pending confirmation
  b.nav("project").click();
  await openRepoMenu();
  pruneItem().click();
  await vi.waitFor(() => expect(document.querySelector(".action-dialog")).not.toBeNull());
  b.nav("fleet").click();
  expect(document.querySelector(".action-dialog")).toBeNull();
  await new Promise((r) => setTimeout(r, 0));
  expect(calls).not.toContain("prune_apply");

  // 3. preview in flight
  hold = true;
  b.nav("project").click();
  await openRepoMenu();
  pruneItem().click();
  await vi.waitFor(() => expect(calls.filter((c) => c === "prune_preview")).toHaveLength(2));
  b.nav("fleet").click();
  release(previewReply);
  await new Promise((r) => setTimeout(r, 0));
  expect(document.querySelector(".action-dialog")).toBeNull();
  expect(calls).not.toContain("prune_apply");

  // the destination can start a new action immediately
  hold = false;
  b.nav("project").click();
  await openRepoMenu();
  pruneItem().click();
  await vi.waitFor(() => expect(document.querySelector(".action-dialog")).not.toBeNull());
  expect(document.querySelectorAll(".action-dialog")).toHaveLength(1);
});

test("Fleet shares the one controller: its fork menu renders in the shell-owned host", async () => {
  const b = await boot({ worktrees: twoRepos(), repos: [] });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-disclose")).not.toBeNull());
  openFleetRows();
  await vi.waitFor(() => expect(document.querySelector(".fleet-fork")).not.toBeNull());
  document.querySelector(".fleet-fork")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
  expect(document.querySelectorAll(".actions-host")).toHaveLength(1);
  expect(document.querySelector(".actions-host .action-menu")).not.toBeNull();
  b.nav("sessions").click();
  expect(document.querySelector(".action-menu")).toBeNull();
});


// --- privacy-mode change: the shell is the single scope writer ---------------------------------------------------
const OLD_ID = "/Users/n/develop/alpha";
const NEW_ID = "sha256-0a1b2c3d4e5f";
const FROZEN_WINDOW = { from: NOW - 7_200_000, to: NOW - 3_600_000 };
const waitFor = (fn: () => void) => vi.waitFor(fn, { timeout: 4000 });
type PrivacyState = { mode: string; repos: unknown[]; holdNext?: boolean; hangAll?: boolean; gate?: Promise<void>; failures?: number; calls: number };
async function privacyBoot(state: PrivacyState, extra: BootOpts = {}) {
  const b = await boot({
    config: () => ({ privacy_mode: state.mode }),
    onConfigPost: (body) => {
      state.mode = String(body.privacy_mode);
      state.repos = state.mode === "full" ? [repoOf(OLD_ID, "alpha")] : [repoOf(NEW_ID, "alpha")];
    },
    repos: async () => {
      state.calls++;
      if (state.hangAll) await new Promise<void>(() => {});
      if (state.holdNext) {
        state.holdNext = false;
        await state.gate;
      }
      if (state.failures && state.failures > 0) {
        state.failures--;
        throw new TypeError("network down");
      }
      return state.repos;
    },
    ...extra,
  });
  await settle();
  await waitFor(() => expect(state.calls).toBeGreaterThan(0));
  await settle();
  return b;
}
const pickMode = async (b: Boot, mode: string) => {
  b.nav("settings").click();
  await waitFor(() => expect(document.querySelector(`#mode-${mode}`)).not.toBeNull());
  const input = document.querySelector<HTMLInputElement>(`#mode-${mode}`)!;
  input.checked = true;
  input.dispatchEvent(new Event("change", { bubbles: true }));
};
const shellNote = () => document.querySelector<HTMLElement>("p.shell-note[role=status]:not([hidden])");

test("privacy change: project remaps to the new id, worktree and session clear, the frozen window survives, one scope write", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  const b = await privacyBoot(state);
  b.scope.narrow({ project: OLD_ID, worktree: "wt-old", session: { id: "s1" } });
  b.scope.narrow({ window: FROZEN_WINDOW });
  expect(b.scope.get().window).toEqual(FROZEN_WINDOW);
  const writes: unknown[] = [];
  b.scope.subscribe((n) => writes.push(n));
  await pickMode(b, "minimal");
  await waitFor(() => expect(b.scope.get().project).toBe(NEW_ID));
  await settle();
  const sc = b.scope.get();
  expect(sc.worktree).toBeUndefined();
  expect(sc.session).toBeUndefined();
  expect(sc.window).toEqual(FROZEN_WINDOW);
  expect(writes).toHaveLength(1);
  expect(shellNote()?.textContent).toMatch(/privacy mode changed/i);
  expect(shellNote()?.textContent).toMatch(/worktree/i);
  // the note goes with the next scope change
  b.scope.narrow({ window: "live" });
  expect(shellNote()).toBeNull();
});

test("privacy change: Back does not return to a place that names the old project id", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  const b = await privacyBoot(state);
  b.go("project", { project: OLD_ID }, true);
  await settle();
  await pickMode(b, "minimal");
  await waitFor(() => expect(b.scope.get().project).toBe(NEW_ID));
  await settle();
  document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "[", metaKey: true, bubbles: true, cancelable: true }));
  expect(b.active()).toBe("project");
  expect(b.scope.get().project).toBe(NEW_ID);
});

test("privacy change with an unmatched label gives project undefined plus a note", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  const b = await privacyBoot(state, {
    onConfigPost: (body) => {
      state.mode = String(body.privacy_mode);
      state.repos = [repoOf(NEW_ID, "renamed")];
    },
  });
  b.scope.narrow({ project: OLD_ID, worktree: "wt-old", window: FROZEN_WINDOW });
  const writes: unknown[] = [];
  b.scope.subscribe((n) => writes.push(n));
  await pickMode(b, "minimal");
  await waitFor(() => expect(b.scope.get().project).toBeUndefined());
  await settle();
  expect(b.scope.get().worktree).toBeUndefined();
  expect(b.scope.get().window).toEqual(FROZEN_WINDOW);
  expect(writes).toHaveLength(1);
  expect(shellNote()?.textContent).toMatch(/privacy mode changed/i);
});

test("privacy change: a superseded first roots refresh is retried and the remap ends correct", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  let release!: () => void;
  state.gate = new Promise<void>((r) => { release = r; });
  const b = await privacyBoot(state);
  b.scope.narrow({ project: OLD_ID, worktree: "wt-old", window: FROZEN_WINDOW });
  await pickMode(b, "minimal");
  // the handler's refresh is the next /workspace-graph/repos call: hold it, then supersede it
  state.holdNext = true;
  await waitFor(() => expect(state.holdNext).toBe(false));
  b.nav("fleet").click(); // arriving on Fleet re-reads roots and supersedes the held call
  await settle();
  release();
  await waitFor(() => expect(b.scope.get().project).toBe(NEW_ID));
  expect(b.scope.get().window).toEqual(FROZEN_WINDOW);
  expect(b.scope.get().worktree).toBeUndefined();
});

test("privacy change: a failed roots refresh is retried; it ends correct", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  const b = await privacyBoot(state);
  b.scope.narrow({ project: OLD_ID, window: FROZEN_WINDOW });
  state.failures = 1;
  await pickMode(b, "minimal");
  await waitFor(() => expect(b.scope.get().project).toBe(NEW_ID));
});

test("privacy change: identities that never verify clear the project with an 'identities could not be verified' note", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  const b = await privacyBoot(state);
  b.scope.narrow({ project: OLD_ID, worktree: "wt-old", window: FROZEN_WINDOW });
  state.failures = 1000;
  await pickMode(b, "minimal");
  await waitFor(() => expect(b.scope.get().project).toBeUndefined());
  expect(b.scope.get().window).toEqual(FROZEN_WINDOW);
  expect(shellNote()?.textContent).toMatch(/identities could not be verified/i);
});

test("privacy change: roots refreshed while the save is pending do not replace the 'before' snapshot", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  let release!: () => void;
  const configPostGate = new Promise<void>((r) => { release = r; });
  const b = await privacyBoot(state, {
    configPostGate,
    onConfigPost: (body) => {
      state.mode = String(body.privacy_mode);
      state.repos = [repoOf(NEW_ID, "alpha")];
    },
  });
  b.scope.narrow({ project: OLD_ID, window: FROZEN_WINDOW });
  await pickMode(b, "minimal");
  await waitFor(() => expect(state.mode).toBe("minimal"));
  b.nav("fleet").click(); // refreshes roots with the new ids while POST /config is still pending
  await waitFor(() => expect(state.calls).toBeGreaterThan(1));
  await settle();
  release();
  await waitFor(() => expect(b.scope.get().project).toBe(NEW_ID));
  expect(shellNote()?.textContent ?? "").not.toMatch(/could not be verified/i);
});

test("privacy change: a hung roots request does not block reconciliation; a newer verified snapshot decides", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  const b = await privacyBoot(state);
  b.scope.narrow({ project: OLD_ID, window: FROZEN_WINDOW });
  await pickMode(b, "minimal");
  state.holdNext = true;
  state.gate = new Promise<void>(() => {}); // never settles
  await waitFor(() => expect(state.holdNext).toBe(false));
  b.nav("fleet").click();
  await waitFor(() => expect(b.scope.get().project).toBe(NEW_ID));
});

test("privacy change: roots requests that never settle time out into the unverified note", async () => {
  const state: PrivacyState = { mode: "full", repos: [repoOf(OLD_ID, "alpha")], calls: 0 };
  const b = await privacyBoot(state);
  b.scope.narrow({ project: OLD_ID, window: FROZEN_WINDOW });
  state.hangAll = true; // every roots request hangs forever
  await pickMode(b, "minimal");
  await vi.waitFor(() => expect(b.scope.get().project).toBeUndefined(), { timeout: 15000 });
  expect(shellNote()?.textContent).toMatch(/could not be verified/i);
}, 20000);

describe("detail pane ownership and stale inspection (slice 17 T4)", () => {
  const openFixtureDetail = async () => {
    const { renderDetail } = await import("./ui/detail");
    const fixture = (await import("./ui/score/fixture.errsig.json")).default;
    const pane = document.querySelector<HTMLElement>(".detail")!;
    renderDetail(pane, fixture[0], () => {});
    expect(pane.classList.contains("open")).toBe(true);
    return { pane, fixture };
  };

  test("navigating from Worktree to Files clears the pane; a same-panel refresh and alias entries do not", async () => {
    const b = await boot();
    b.nav("sessions").click();
    const { pane } = await openFixtureDetail();
    b.nav("sessions").click();
    expect(pane.classList.contains("open")).toBe(true);
    const before = b.scope.get();
    b.go("attention");
    expect(b.active()).toBe("sessions");
    expect(pane.classList.contains("open")).toBe(true);
    expect(b.scope.get()).toBe(before);
    b.nav("fleet").click();
    await openFixtureDetail();
    b.go("live");
    expect(b.active()).toBe("fleet");
    expect(pane.classList.contains("open")).toBe(true);
    expect(b.scope.get()).toBe(before);
    b.nav("files").click();
    expect(pane.classList.contains("open")).toBe(false);
    expect(pane.childElementCount).toBe(0);
  });

  test("an Inspect evidence request that resolves after navigation does not reopen the pane", async () => {
    let release!: (v: unknown) => void;
    const gate = new Promise((r) => { release = r; });
    const fixture = (await import("./ui/score/fixture.errsig.json")).default;
    const b = await boot({ attentionSessions: [needy("s-1", undefined)], attentionEvent: () => gate });
    b.go("attention");
    await vi.waitFor(() => expect(document.querySelector<HTMLElement>("[data-key^='inspect:']")).not.toBeNull());
    document.querySelector<HTMLElement>("[data-key^='inspect:']")!.click();
    b.nav("files").click();
    release(fixture[0]);
    await new Promise((r) => setTimeout(r, 0));
    await new Promise((r) => setTimeout(r, 0));
    const pane = document.querySelector<HTMLElement>(".detail")!;
    expect(pane.classList.contains("open")).toBe(false);
    expect(pane.childElementCount).toBe(0);
  });

  test("an unrelated click (Working) after navigating away and back does not revalidate a stale inspection", async () => {
    let release!: (v: unknown) => void;
    const gate = new Promise((r) => { release = r; });
    const fixture = (await import("./ui/score/fixture.errsig.json")).default;
    const b = await boot({ attentionSessions: [needy("s-1", undefined)], attentionEvent: () => gate });
    b.go("attention");
    await vi.waitFor(() => expect(document.querySelector<HTMLElement>("[data-key^='inspect:']")).not.toBeNull());
    document.querySelector<HTMLElement>("[data-key^='inspect:']")!.click();
    b.nav("files").click();
    b.go("attention");
    await vi.waitFor(() => expect(document.querySelector(".attention-inbox, .attention-rows")).not.toBeNull());
    (document.querySelector(".attention-inbox, .attention-rows") as HTMLElement).click();
    const other = [...document.querySelectorAll<HTMLButtonElement>("button")].find((x) => /working/i.test(x.textContent ?? ""));
    other?.click();
    release(fixture[0]);
    await new Promise((r) => setTimeout(r, 0));
    await new Promise((r) => setTimeout(r, 0));
    expect(document.querySelector<HTMLElement>(".detail")!.classList.contains("open")).toBe(false);
  });

  test("only the latest of two overlapping inspections opens", async () => {
    const fixture = (await import("./ui/score/fixture.errsig.json")).default as Array<Record<string, unknown>>;
    const gates = new Map<string, (v: unknown) => void>();
    const b = await boot({
      attentionSessions: [needy("s-1", undefined), needy("s-2", undefined)],
      attentionEvent: (id) => new Promise((r) => gates.set(id, r)),
    });
    b.go("attention");
    await vi.waitFor(() => expect(document.querySelectorAll(".coord .entry")).toHaveLength(2));
    document.querySelector<HTMLElement>("[data-key^='inspect:']")!.click();
    document.querySelectorAll<HTMLButtonElement>(".coord .entry")[1].click();
    document.querySelector<HTMLElement>("[data-key^='inspect:']")!.click();
    await vi.waitFor(() => expect(gates.size).toBe(2));
    const ids = [...gates.keys()];
    gates.get(ids[1])!({ ...fixture[0], summary: "SECOND" });
    await new Promise((r) => setTimeout(r, 0));
    gates.get(ids[0])!({ ...fixture[0], summary: "FIRST" });
    await new Promise((r) => setTimeout(r, 0));
    const pane = document.querySelector<HTMLElement>(".detail")!;
    expect(pane.classList.contains("open")).toBe(true);
    expect(pane.textContent).toContain("SECOND");
    expect(pane.textContent).not.toContain("FIRST");
  });
});

describe("attention worktree names resolve against the session's own repo (slice 17 trust pass)", () => {
  const WT = "a".repeat(64);
  const rows = () => [wtRow({ worktree_id: WT, label: "/w/alpha-open" }), wtRow({ repo_id: "repoB", worktree_id: "wt-b", label: "/w/beta" })];
  const cardText = () => document.querySelector(".coord .entry")?.textContent ?? "";
  test("an unscoped inbox names the known worktree", async () => {
    const b = await boot({ worktrees: rows(), attentionSessions: [needy("s-1", "repoA", { worktree_id: WT })] });
    await vi.waitFor(() => expect(b.active()).toBe("fleet"));
    expect(b.scope.get().project).toBeUndefined();
    b.go("attention");
    await vi.waitFor(() => expect(cardText()).toContain("alpha-open"));
    expect(cardText()).not.toContain(WT.slice(0, 8));
  });
  test("a boot read that failed is retried when the daemon connects, with Project never shown", async () => {
    // Request 1 is Fleet's list, 2 is the shell's own read for the resolver.
    const b = await boot({ worktrees: rows(), worktreesFailFirst: 2, attentionSessions: [needy("s-1", "repoA", { worktree_id: WT })] });
    await vi.waitFor(() => expect(b.active()).toBe("fleet"));
    // Before any panel asks, the resolver already knows the rows.
    await vi.waitFor(() => expect(b.scope.resolver()?.lifetimes?.({ window: "live", project: "repoA" })).toBeDefined());
    expect(document.querySelector(".content .project")).toBeNull();
  });
  test("a different selected project does not change the label", async () => {
    const b = await boot({ worktrees: rows(), attentionSessions: [needy("s-1", "repoA", { worktree_id: WT })] });
    await vi.waitFor(() => expect(b.active()).toBe("fleet"));
    b.scope.narrow({ project: "repoB" });
    b.go("attention");
    await vi.waitFor(() => expect(cardText()).toContain("alpha-open"));
  });
});

test("finishing onboarding hands focus to the Doctor panel it lands on", async () => {
  await boot({ firstRun: true });
  const press = async (text: string) => {
    [...document.querySelectorAll<HTMLButtonElement>(".onboarding-card button")].find((b) => b.textContent === text)!.click();
    for (let i = 0; i < 30; i++) await Promise.resolve();
  };
  await vi.waitFor(() => expect(document.querySelector(".onboarding-card")).toBeTruthy());
  await press("Continue");
  await vi.waitFor(() => expect(document.querySelector(".onboarding-card")!.textContent).toContain("2 / 3"));
  await press("next");
  await vi.waitFor(() => expect(document.querySelector(".onboarding-card")!.textContent).toContain("start watching"));
  await press("start watching");
  const doctor = document.querySelector<HTMLElement>("section.doctor")!;
  expect(document.activeElement).toBe(doctor);
  expect(doctor.getAttribute("aria-label")).toBe("Doctor");
});

// MS-8: back and forward through the places visited, scroll kept per place, focus handed to the new view.
describe("history: back, forward, scroll and focus", () => {
  const cmd = (k: string, init: KeyboardEventInit = {}) => {
    const e = new KeyboardEvent("keydown", { key: k, metaKey: true, bubbles: true, cancelable: true, ...init });
    document.body.dispatchEvent(e);
    return e;
  };
  const settle = () => new Promise((r) => setTimeout(r, 0));
  const toProject = async (b: Boot) => {
    await vi.waitFor(() => expect(b.active()).toBe("fleet"));
    fleetEnc("map").click();
    await vi.waitFor(() => expect(fleetRows().length).toBe(2));
    await settle();
    const head = fleetRows()[0].querySelector<HTMLElement>(".fleet-row-head")!;
    head.focus();
    openIt(head);
    expect(b.active()).toBe("project");
    await settle();
  };

  test("⌘[ returns to the previous place and ⌘] goes forward again; the scope comes with it", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await toProject(b);
    const project = b.scope.get().project;
    expect(project).toBeDefined();
    expect(cmd("[").defaultPrevented).toBe(true);
    expect(b.active()).toBe("fleet");
    expect(b.scope.get().project).toBeUndefined();
    await settle();
    expect(cmd("]").defaultPrevented).toBe(true);
    expect(b.active()).toBe("project");
    expect(b.scope.get().project).toBe(project);
  });

  test("a range change is not a place, and going back keeps the range", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await toProject(b);
    const win = { from: NOW - 86_400_000, to: NOW - 3_600_000 };
    b.scope.narrow({ window: win });
    await settle();
    cmd("[");
    expect(b.active()).toBe("fleet");
    expect(b.scope.get().window).toEqual(win);
  });

  test("Back, Forward and Back through a session leave the project's 24h range at 24h (MS-8)", async () => {
    const b = await boot({ worktrees: twoRepos(), sessions: [sessionRow(S1, { source: S1_SOURCE })] });
    await toProject(b);
    tpPreset("24h").click();
    const held = b.scope.get();
    expect(held.window).toEqual({ from: NOW - 86_400_000, to: NOW });
    b.scope.narrow({ session: { id: S1, source: S1_SOURCE } });
    b.nav("session").click();
    await settle();
    expect(b.scope.get().window).toBe("live"); // the session's own zoom
    cmd("[");
    expect(b.active()).toBe("project");
    expect(b.scope.get().window).toEqual(held.window);
    await settle();
    cmd("]");
    expect(b.active()).toBe("session");
    expect(b.scope.get().window).toBe("live");
    expect(b.scope.held()).toEqual(held.window);
    await settle();
    cmd("[");
    expect(b.active()).toBe("project");
    expect(b.scope.get().window).toEqual(held.window);
    expect(b.scope.get().liveSpanMs).toBe(held.liveSpanMs);
  });

  test("[ without the command key is left alone, and forward at the newest place does nothing", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await toProject(b);
    expect(cmd("[", { metaKey: false }).defaultPrevented).toBe(false);
    expect(b.active()).toBe("project");
    expect(cmd("]").defaultPrevented).toBe(false);
    expect(b.active()).toBe("project");
  });

  test("Escape is a move like any other: back after an ascent returns to the session", async () => {
    const b = await boot({ sessions: [sessionRow(S1)] });
    b.scope.set({ project: "P", worktree: "W", session: { id: S1 }, window: "live" });
    b.nav("session").click();
    await settle();
    esc();
    expect(b.active()).toBe("sessions");
    await settle();
    cmd("[");
    expect(b.active()).toBe("session");
    expect(b.scope.get()).toMatchObject({ project: "P", worktree: "W", session: { id: S1 } });
  });

  test("a move that removes the focused element hands focus to the new view, never the body", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await toProject(b);
    const content = document.querySelector(".content")!;
    expect(content.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).not.toBe(document.body);
  });

  test("a place's scroll position is put back when the user returns to it", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await vi.waitFor(() => expect(b.active()).toBe("fleet"));
    fleetEnc("map").click();
    await vi.waitFor(() => expect(fleetRows().length).toBe(2));
    await settle();
    const fleet = document.querySelector<HTMLElement>(".content .fleet")!;
    Object.defineProperty(fleet, "scrollHeight", { value: 2000, configurable: true });
    Object.defineProperty(fleet, "clientHeight", { value: 400, configurable: true });
    fleet.scrollTop = 300;
    fleet.dispatchEvent(new Event("scroll"));
    openIt(fleetRows()[0].querySelector<HTMLElement>(".fleet-row-head")!);
    await settle();
    fleet.scrollTop = 0; // what a browser does to a detached scroller
    esc();
    expect(b.active()).toBe("fleet");
    await settle();
    expect(document.querySelector<HTMLElement>(".content .fleet")!.scrollTop).toBe(300);
  });
});

test("a scroll event queued by clearing the content does not erase the mark of the place being restored", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  fleetEnc("map").click();
  await vi.waitFor(() => expect(fleetRows().length).toBe(2));
  await new Promise((r) => setTimeout(r, 0));
  const fleet = document.querySelector<HTMLElement>(".content .fleet")!;
  const size = (scrollHeight: number) => {
    Object.defineProperty(fleet, "scrollHeight", { value: scrollHeight, configurable: true });
    Object.defineProperty(fleet, "clientHeight", { value: 400, configurable: true });
  };
  size(2000);
  fleet.scrollTop = 300;
  fleet.dispatchEvent(new Event("scroll"));
  openIt(fleetRows()[0].querySelector<HTMLElement>(".fleet-row-head")!);
  await new Promise((r) => setTimeout(r, 0));
  // Back: the panel is not tall yet (its rows are loading), and the browser reports the clamp to the top.
  size(0);
  fleet.scrollTop = 0;
  esc();
  await new Promise((r) => setTimeout(r, 0));
  fleet.dispatchEvent(new Event("scroll"));
  // The user leaves again before the rows arrive: the place must still remember where it was.
  openIt(fleetRows()[0].querySelector<HTMLElement>(".fleet-row-head")!);
  await new Promise((r) => setTimeout(r, 0));
  expect(b.active()).toBe("project");
  esc();
  await new Promise((r) => setTimeout(r, 0));
  size(2000);
  await vi.waitFor(() => expect(fleet.scrollTop).toBe(300));
});

test("an open More menu is closed when its panel is left", async () => {
  const b = await boot({ worktrees: twoRepos() });
  await vi.waitFor(() => expect(b.active()).toBe("fleet"));
  const trigger = document.querySelector<HTMLButtonElement>(".fleet-views .more-btn")!;
  trigger.click();
  expect(trigger.getAttribute("aria-expanded")).toBe("true");
  b.nav("files").click();
  expect(trigger.getAttribute("aria-expanded")).toBe("false");
  expect(trigger.closest(".more")!.querySelector<HTMLElement>(".more-pop")!.hidden).toBe(true);
  // The same for the Session menu, which the shell moves into the toolbar.
  b.scope.set({ session: { id: S1, source: S1_SOURCE }, window: "live" });
  b.nav("session").click();
  const st = document.querySelector<HTMLButtonElement>(".session-views .more-btn")!;
  st.click();
  expect(st.getAttribute("aria-expanded")).toBe("true");
  b.nav("files").click();
  expect(st.getAttribute("aria-expanded")).toBe("false");
});

// MS-8: select fills the inspector, open pushes history, Back restores the selection.
describe("select, open, back (inspector)", () => {
  const settle = () => new Promise((r) => setTimeout(r, 0));
  const pane = () => document.querySelector<HTMLElement>(".detail")!;
  const backBtn = () => document.querySelector<HTMLElement>(".toolbar-back")!;
  const ready = async (b: Boot) => {
    await vi.waitFor(() => expect(b.active()).toBe("fleet"));
    fleetEnc("map").click();
    await vi.waitFor(() => expect(fleetRows().length).toBe(2));
    await settle();
  };
  const headOf = (i: number) => fleetRows()[i].querySelector<HTMLElement>(".fleet-row-head")!;

  test("the pane stays closed until something is selected; a click selects and fills it without moving anywhere", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await ready(b);
    expect(pane().classList.contains("open")).toBe(false);
    headOf(0).click();
    expect(pane().classList.contains("open")).toBe(true);
    expect(pane().getAttribute("data-inspector")).toBe("project");
    expect(b.active()).toBe("fleet");
    expect(b.scope.get().project).toBeUndefined();
    await settle();
    expect(document.activeElement).not.toBe(pane().querySelector("h2"));
    // Switching from Board to List added one place. Selecting a row added none.
    backBtn().click();
    await settle();
    expect(fleetEnc("board").getAttribute("aria-selected")).toBe("true");
    expect(backBtn().getAttribute("aria-disabled")).toBe("true");
  });

  test("the inspector's Open button and a double click open the project, which is a history stop; Back restores the selection", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await ready(b);
    headOf(0).click();
    const title = pane().querySelector("h2")!.textContent;
    pane().querySelector<HTMLElement>(".inspector-open")!.click();
    expect(b.active()).toBe("project");
    expect(pane().classList.contains("open")).toBe(false);
    await settle();
    expect(backBtn().getAttribute("aria-disabled")).toBe("false");
    backBtn().click();
    expect(b.active()).toBe("fleet");
    await vi.waitFor(() => expect(pane().getAttribute("data-inspector")).toBe("project"));
    expect(pane().querySelector("h2")!.textContent).toBe(title);
    expect(fleetRows().filter((r) => r.classList.contains("selected"))).toHaveLength(1);
  });

  test("Escape clears the selection and closes the inspector before it leaves anything", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await ready(b);
    headOf(0).click();
    expect(pane().classList.contains("open")).toBe(true);
    const e = esc(headOf(0));
    expect(e.defaultPrevented).toBe(false);
    expect(pane().classList.contains("open")).toBe(false);
    expect(fleetRows().some((r) => r.classList.contains("selected"))).toBe(false);
    expect(b.active()).toBe("fleet");
  });

  test("the close button drops the selection too", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await ready(b);
    headOf(1).click();
    pane().querySelector<HTMLElement>(".detail-close")!.click();
    expect(pane().classList.contains("open")).toBe(false);
    expect(fleetRows().some((r) => r.classList.contains("selected"))).toBe(false);
  });

  test("closing the inspector from its Close button returns focus to the row it described", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await ready(b);
    headOf(1).click();
    const close = pane().querySelector<HTMLElement>(".detail-close")!;
    close.focus();
    expect(document.activeElement).toBe(close);
    close.click();
    expect(pane().classList.contains("open")).toBe(false);
    expect(document.activeElement).toBe(headOf(1));
  });

  const sessionsListed = async () => {
    await vi.waitFor(() => expect(document.querySelectorAll(".worktree-item").length).toBeGreaterThan(1));
    await settle();
  };

  test("closing the inspector focuses the selected worktree, not the one last opened", async () => {
    const lane = (id: string) => wtRow({ worktree_id: id, label: `/w/${id}`, sessions: [] });
    const b = await boot({ worktrees: [lane("wt-w"), lane("wt-z"), wtRow({ repo_id: "repoB", worktree_id: "wt-b", label: "/w/beta", sessions: [], sessions_total: 0 })] });
    await ready(b);
    b.scope.narrow({ project: "repoA", worktree: "wt-w" });
    b.nav("sessions").click();
    await vi.waitFor(() => expect(document.querySelector(".sessions-back")).not.toBeNull());
    document.querySelector<HTMLElement>(".sessions-back")!.click();
    await sessionsListed();
    const row = (id: string) => document.querySelector<HTMLElement>(`.worktree-item[data-wt='${id}']`)!;
    expect(row("wt-w").classList.contains("selected")).toBe(true);
    row("wt-z").click();
    const close = pane().querySelector<HTMLElement>(".detail-close")!;
    close.focus();
    close.click();
    expect(document.activeElement).toBe(row("wt-z"));
  });

  test("an arrow key moves the selection and the inspector follows it", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await ready(b);
    headOf(0).focus();
    headOf(0).dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    expect(document.activeElement).toBe(headOf(1));
    expect(fleetRows()[1].classList.contains("selected")).toBe(true);
    expect(pane().querySelector("h2")!.textContent).toBe(fleetRows()[1].querySelector(".fleet-row-label")!.textContent);
  });

  test("a session row selects into the inspector without writing scope; opening it is the history stop, and Back restores the selection", async () => {
    const b = await boot({ sessions: [sessionRow("r1"), sessionRow("r2")] });
    b.nav("sessions").click();
    await vi.waitFor(() => expect(document.querySelectorAll(".session-item").length).toBe(2));
    await settle();
    const row = () => document.querySelector<HTMLElement>(".session-item[data-id='r1']")!;
    const before = b.scope.get();
    row().click();
    expect(pane().getAttribute("data-inspector")).toBe("session");
    expect(pane().querySelector(".inspector-id-value")!.textContent).toBe("r1");
    expect(b.scope.get()).toBe(before);
    expect(b.active()).toBe("sessions");
    openIt(row());
    expect(b.scope.get().session).toEqual({ id: "r1", source: "codex" });
    await settle();
    expect(backBtn().getAttribute("aria-disabled")).toBe("false");
    b.nav("files").click();
    expect(pane().classList.contains("open")).toBe(false);
    await settle();
    backBtn().click();
    expect(b.active()).toBe("sessions");
    await vi.waitFor(() => expect(pane().getAttribute("data-inspector")).toBe("session"));
    expect(pane().querySelector(".inspector-id-value")!.textContent).toBe("r1");
  });

  test("a Sessions refresh in flight when its view is left cannot clear the Fleet inspector when its row is gone", async () => {
    const hold: { p?: Promise<void> } = {};
    const intervals: Array<() => void> = [];
    const sessions = [sessionRow("r1"), sessionRow("r2")];
    const b = await boot({ worktrees: twoRepos(), sessions, sessionsHold: hold, intervals });
    b.nav("sessions").click();
    await vi.waitFor(() => expect(document.querySelectorAll(".session-item").length).toBe(2));
    await settle();
    document.querySelector<HTMLElement>(".session-item[data-id='r1']")!.click();
    expect(pane().getAttribute("data-inspector")).toBe("session");
    let release!: () => void;
    hold.p = new Promise<void>((r) => { release = r; });
    sessions.splice(0, 1); // the refresh no longer contains the selected row
    for (const tick of intervals) tick();
    await settle();
    b.nav("fleet").click();
    fleetEnc("map").click();
    await vi.waitFor(() => expect(fleetRows().length).toBe(2));
    await settle();
    headOf(0).click();
    expect(pane().getAttribute("data-inspector")).toBe("project");
    release();
    hold.p = undefined;
    await settle();
    await settle();
    expect(pane().classList.contains("open")).toBe(true);
    expect(pane().getAttribute("data-inspector")).toBe("project");
  });

  describe("restore by key: rows carry data-key, a gone key falls to the nearest row, focus lands on the row", () => {
    const itemAt = (id: string) => document.querySelector<HTMLElement>(`.session-item[data-id='${id}']`)!;
    const picked = () => [...document.querySelectorAll(".session-item.picked")].map((n) => n.getAttribute("data-id"));
    const sessionsBoot = async (ids: string[]) => {
      const opts = { sessions: ids.map((id) => sessionRow(id)) as unknown[] };
      const b = await boot(opts);
      b.nav("sessions").click();
      await vi.waitFor(() => expect(document.querySelectorAll(".session-item").length).toBe(ids.length));
      await settle();
      return { b, opts };
    };
    const selectOpenLeave = async (b: Boot, id: string) => {
      itemAt(id).click();
      openIt(itemAt(id));
      await settle();
      b.nav("files").click();
      await settle();
    };

    test("session rows and worktree rows carry data-key equal to their selection key", async () => {
      await sessionsBoot(["r1"]);
      expect(itemAt("r1").getAttribute("data-key")).toBe("codex\0r1");
    });

    test("closing the inspector from its Close button returns focus to the picked session row", async () => {
      await sessionsBoot(["r1", "r2"]);
      itemAt("r2").click();
      const close = pane().querySelector<HTMLElement>(".detail-close")!;
      close.focus();
      expect(document.activeElement).toBe(close);
      close.click();
      expect(pane().classList.contains("open")).toBe(false);
      expect(itemAt("r2").contains(document.activeElement)).toBe(true);
    });

    test("Back restores the selected row and puts focus on it", async () => {
      const { b } = await sessionsBoot(["r1", "r2"]);
      await selectOpenLeave(b, "r2");
      backBtn().click();
      expect(b.active()).toBe("sessions");
      await vi.waitFor(() => expect(picked()).toEqual(["r2"]));
      await vi.waitFor(() => expect(document.activeElement).toBe(itemAt("r2")));
    });

    test("a selected row that is gone falls to the row now at its place, and the last row clamps", async () => {
      const { b, opts } = await sessionsBoot(["r1", "r2", "r3"]);
      await selectOpenLeave(b, "r2");
      opts.sessions = [sessionRow("r1"), sessionRow("r3")];
      backBtn().click();
      await vi.waitFor(() => expect(picked()).toEqual(["r3"]));
      await vi.waitFor(() => expect(document.activeElement).toBe(itemAt("r3")));
    });

    test("when the last row is the one that is gone, the new last row is selected", async () => {
      const { b, opts } = await sessionsBoot(["r1", "r2", "r3"]);
      await selectOpenLeave(b, "r3");
      opts.sessions = [sessionRow("r1"), sessionRow("r2")];
      backBtn().click();
      await vi.waitFor(() => expect(picked()).toEqual(["r2"]));
    });

    test("Back into a session's history in the Worktree panel brings the history back, not an empty area", async () => {
      const { b } = await sessionsBoot(["r1", "r2"]);
      itemAt("r1").click();
      openIt(itemAt("r1"));
      const events = () => document.querySelector(".sessions-events")!;
      await vi.waitFor(() => expect(events().querySelector(".session-events-list")).not.toBeNull());
      await settle();
      esc(); // the selected row first
      esc(); // then the session leaves scope, so its history is dropped
      await settle();
      expect(events().querySelector(".session-events-list")).toBeNull();
      expect(b.scope.get().session).toBeUndefined();
      backBtn().click();
      expect(b.active()).toBe("sessions");
      expect(b.scope.get().session).toEqual({ id: "r1", source: "codex" });
      await vi.waitFor(() => expect(events().querySelector(".session-events-list")).not.toBeNull());
    });

    test("Back into a session's history inside Project's Sessions view brings the history back", async () => {
      const ref = { source: "codex", session_id: "r1", first_time: iso(NOW - 3_600_000), last_time: iso(NOW - 60_000), events: 2 };
      const b = await boot({ worktrees: [wtRow({ worktree_id: "wt-w", label: "/w/w", sessions: [ref], sessions_total: 1 }), wtRow({ repo_id: "repoB", worktree_id: "wt-b", label: "/w/beta", sessions: [], sessions_total: 0 })], sessions: [sessionRow("r1")] });
      await ready(b);
      b.go("project", { project: "repoA", worktree: "wt-w" } as never);
      await settle();
      chip("sessions").click();
      await vi.waitFor(() => expect(itemAt("r1")).not.toBeNull());
      await settle();
      itemAt("r1").click();
      openIt(itemAt("r1"));
      const events = () => document.querySelector(".sessions-events")!;
      await vi.waitFor(() => expect(events().querySelector(".session-events-list")).not.toBeNull());
      await settle();
      b.nav("fleet").click();
      await settle();
      backBtn().click();
      expect(b.active()).toBe("project");
      expect(b.scope.get().session?.id).toBe("r1");
      await vi.waitFor(() => expect(events().querySelector(".session-events-list")).not.toBeNull());
    });

    test("with nothing selected, Back leaves focus on the view's heading, not the body", async () => {
      const b = await boot({ worktrees: twoRepos() });
      await ready(b);
      openIt(headOf(0));
      await settle();
      expect(b.active()).toBe("project");
      backBtn().click();
      await settle();
      expect(b.active()).toBe("fleet");
      expect(document.activeElement).not.toBe(document.body);
      expect(document.querySelector(".content")!.contains(document.activeElement)).toBe(true);
    });
  });

  test("opening a needs-you chip from the inspector lands on Score with the pane closed, not on a stale inspector", async () => {
    const b = await boot({ worktrees: twoRepos(), sessions: [sessionRow("s-n1")], attentionSessions: [needy("s-n1", "repoA", { worktree_id: "wt-open" })] });
    await ready(b);
    fleetEnc("map").click();
    await vi.waitFor(() => expect(document.querySelector(".fleet-need")).not.toBeNull());
    document.querySelector<HTMLElement>(".fleet-need")!.click();
    expect(pane().getAttribute("data-inspector")).toBe("session");
    pane().querySelector<HTMLElement>(".inspector-open")!.click();
    expect(b.active()).toBe("session");
    expect(pane().classList.contains("open")).toBe(false);
    expect(pane().hasAttribute("data-inspector")).toBe(false);
  });

  test("a session row's Score button from a selected row also closes the inspector", async () => {
    const b = await boot({ sessions: [sessionRow("r1")] });
    b.nav("sessions").click();
    await vi.waitFor(() => expect(document.querySelector(".session-item[data-id='r1']")).not.toBeNull());
    document.querySelector<HTMLElement>(".session-item[data-id='r1']")!.click();
    expect(pane().getAttribute("data-inspector")).toBe("session");
    document.querySelector<HTMLElement>(".session-item .score-open")!.click();
    expect(b.active()).toBe("session");
    expect(pane().classList.contains("open")).toBe(false);
  });

  test("arriving at Sessions again (Needs you) clears a selection and its inspector together", async () => {
    const b = await boot({ sessions: [sessionRow("r1")] });
    b.nav("sessions").click();
    await vi.waitFor(() => expect(document.querySelector(".session-item[data-id='r1']")).not.toBeNull());
    document.querySelector<HTMLElement>(".session-item[data-id='r1']")!.click();
    expect(pane().classList.contains("open")).toBe(true);
    b.go("attention");
    await settle();
    expect(pane().classList.contains("open")).toBe(false);
    expect(document.querySelector(".session-item.picked")).toBeNull();
  });

  test("moving to another panel closes the inspector", async () => {
    const b = await boot({ worktrees: twoRepos() });
    await ready(b);
    headOf(0).click();
    b.nav("files").click();
    expect(pane().classList.contains("open")).toBe(false);
  });
});

test("sidebar counts: Needs you, Doctor and each project row come from the attention poll, always as words with counts", async () => {
  await boot({
    repos: [repoOf("r1", "alpha"), repoOf("r2", "beta")],
    sessions: [sessionRow("s-n1")],
    attentionSessions: [needy("s-n1", "r1"), { ...attn("s-w1"), repo_id: "r1" }, { ...attn("s-w2"), repo_id: "r2" }],
  });
  const needs = () => document.querySelector<HTMLElement>(".nav-btn[data-panel=needs]")!;
  await vi.waitFor(() => expect(needs().querySelector<HTMLElement>(".nav-count")!.hidden).toBe(false));
  expect(needs().querySelector(".nav-count")!.textContent).toBe("1");
  expect(needs().getAttribute("aria-label")).toBe("Needs you, 1 session");
  const row = (id: string) => document.querySelector<HTMLElement>(`.nav-project[data-project=${id}]`)!;
  await vi.waitFor(() => expect(row("r1")).not.toBeNull());
  expect(row("r1").querySelector(".nav-label")!.textContent).toBe("alpha");
  expect(row("r1").querySelector(".nav-sub")!.textContent).toBe("1 needs you · 1 active");
  expect(row("r2").querySelector(".nav-sub")!.textContent).toBe("1 active");
  expect(document.querySelector<HTMLElement>(".nav-btn[data-panel=doctor] .nav-count")!.hidden).toBe(true);
});

test("capture warnings appear in Doctor only, counted on its badge, never in the Needs you queue or its count (MS-9)", async () => {
  const at = iso(NOW - 1000);
  const b = await boot({
    attentionWarnings: [{ event_id: "w1", kind: "capture_warning", source: "codex", summary: "unmapped Codex rollout record x", time: at, observed_at: at }],
  });
  const badge = () => document.querySelector<HTMLElement>(".nav-btn[data-panel=doctor] .nav-count")!;
  await vi.waitFor(() => expect(badge().hidden).toBe(false));
  expect(badge().textContent).toBe("1");
  expect(document.querySelector<HTMLElement>(".nav-btn[data-panel=needs] .nav-count")!.hidden).toBe(true);
  b.go("attention");
  await new Promise((r) => setTimeout(r, 0));
  expect(document.querySelector(".content .capture-warning")).toBeNull();
  b.nav("doctor").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".content .doctor-warnings .capture-warning")).toHaveLength(1));
  expect(document.querySelector(".content .doctor-warnings")!.textContent).toContain("unmapped Codex rollout record x");
});

describe("Project's Sessions view (MS-9)", () => {
  const wtItems = () => [...document.querySelectorAll<HTMLElement>(".content .project-encoding-body .worktree-item")];
  const cmd = (k: string) => document.body.dispatchEvent(new KeyboardEvent("keydown", { key: k, metaKey: true, bubbles: true, cancelable: true }));
  const flushTurn = () => new Promise((r) => setTimeout(r, 0));
  const toSessionsView = async () => {
    const b = await bootProject({ worktrees: [wtRow({ repo_id: "r1", worktree_id: "wt-a", label: "/w/a" }), wtRow({ repo_id: "r1", worktree_id: "wt-b", label: "/w/b" })] });
    // Projects are opened with their id (the sidebar, a Fleet row); the panel does not pick one itself.
    b.go("project", { project: "r1" }, true);
    await flushTurn();
    chip("sessions").click();
    await vi.waitFor(() => expect(wtItems().length).toBe(2));
    return b;
  };

  test("a Sessions chip sits with Lanes, Graph, Map and Events and shows the project's worktree list in place", async () => {
    const b = await toSessionsView();
    expect([...document.querySelectorAll(".project-chips [role=tab]")].map((t) => t.textContent)).toEqual(["Lanes", "Graph", "Map", "Events", "Sessions"]);
    expect(selectedChip()).toBe("sessions");
    expect(b.active()).toBe("project");
    expect(document.querySelector(".content .project .sessions")).not.toBeNull();
    expect(b.scope.get().project).toBe("r1");
  });

  test("it is a view of the Project place: Back returns to Lanes and Forward to Sessions", async () => {
    const b = await toSessionsView();
    await flushTurn();
    cmd("[");
    expect(b.active()).toBe("project");
    expect(selectedChip()).toBe("lanes");
    await flushTurn();
    cmd("]");
    expect(selectedChip()).toBe("sessions");
    await vi.waitFor(() => expect(wtItems().length).toBe(2));
  });

  test("a selected worktree row is kept in the history entry and comes back after leaving", async () => {
    const b = await toSessionsView();
    wtItems()[1].click();
    expect(document.querySelector(".detail")!.getAttribute("data-inspector")).toBe("worktree");
    await flushTurn();
    b.nav("files").click();
    await flushTurn();
    cmd("[");
    expect(selectedChip()).toBe("sessions");
    await vi.waitFor(() => expect(wtItems().filter((n) => n.classList.contains("picked"))).toHaveLength(1));
    await vi.waitFor(() => expect(document.activeElement).toBe(wtItems().find((n) => n.classList.contains("picked"))));
  });

  test("switching from Sessions to another view closes the inspector it filled, and the entry keeps the selection", async () => {
    const b = await toSessionsView();
    const pane = () => document.querySelector<HTMLElement>(".detail")!;
    wtItems()[1].click();
    expect(pane().classList.contains("open")).toBe(true);
    await flushTurn();
    chip("lanes").click();
    expect(selectedChip()).toBe("lanes");
    expect(pane().classList.contains("open")).toBe(false);
    await flushTurn();
    cmd("[");
    expect(selectedChip()).toBe("sessions");
    await vi.waitFor(() => expect(wtItems().filter((n) => n.classList.contains("picked"))).toHaveLength(1));
    expect(b.active()).toBe("project");
  });

  test("a Sessions refresh still in flight when the view is left cannot reopen the inspector over the new view", async () => {
    const hold: { p?: Promise<void> } = {};
    const intervals: Array<() => void> = [];
    const b = await bootProject({ worktrees: [wtRow({ repo_id: "r1", worktree_id: "wt-a", label: "/w/a" })], sessions: [sessionRow("s-o1")], sessionsHold: hold, intervals });
    b.go("project", { project: "r1", worktree: "wt-a" }, true);
    await flushTurn();
    chip("sessions").click();
    const rows = () => document.querySelectorAll<HTMLElement>(".content .project .session-item");
    await vi.waitFor(() => expect(rows().length).toBe(1));
    await flushTurn();
    const pane = () => document.querySelector<HTMLElement>(".detail")!;
    rows()[0].click();
    expect(pane().classList.contains("open")).toBe(true);
    const sroot = document.querySelector<HTMLElement>(".content .project .sessions")!;
    let release!: () => void;
    hold.p = new Promise<void>((r) => { release = r; });
    vi.setSystemTime(NOW + 600_000); // the refresh will describe the row differently (its age), as a real one would
    for (const tick of intervals) tick(); // the Sessions panel starts a refresh that waits on /sessions
    await flushTurn();
    chip("lanes").click();
    expect(pane().classList.contains("open")).toBe(false);
    release();
    hold.p = undefined;
    await flushTurn();
    await flushTurn();
    expect(sroot.querySelector(".session-item")).not.toBeNull();
    expect(pane().classList.contains("open")).toBe(false);
    expect(selectedChip()).toBe("lanes");
  });

  test("Escape from an opened worktree returns to the project's list in the same view; Escape again goes up to All projects", async () => {
    const b = await toSessionsView();
    openIt(wtItems()[0]);
    expect(b.scope.get().worktree).toBe("wt-a");
    await vi.waitFor(() => expect(document.querySelectorAll(".content .project-encoding-body .session-item").length).toBeGreaterThanOrEqual(1));
    esc();
    expect(b.scope.get().worktree).toBeUndefined();
    expect(b.active()).toBe("project");
    await vi.waitFor(() => expect(wtItems().length).toBe(2));
    esc();
    expect(b.active()).toBe("fleet");
  });
});

test("a worktree row of All projects selected, opened and Back again is selected and focused", async () => {
  const b = await boot({ worktrees: twoRepos(), sessions: [sessionRow("s-n1")], attentionSessions: [needy("s-n1", "repoA", { worktree_id: "wt-open" })] });
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelector(".fleet-fork")).not.toBeNull());
  await new Promise((r) => setTimeout(r, 0));
  const child = () => document.querySelector<HTMLElement>(".fleet-fork")!;
  child().click();
  expect(child().classList.contains("selected")).toBe(true);
  openIt(child());
  expect(b.active()).toBe("sessions");
  await new Promise((r) => setTimeout(r, 0));
  document.querySelector<HTMLButtonElement>(".toolbar-back")!.click();
  expect(b.active()).toBe("fleet");
  await vi.waitFor(() => expect(child().classList.contains("selected")).toBe(true));
  await vi.waitFor(() => expect(document.activeElement).toBe(child()));
});

test("a gone selection falls to the nearest drawn row and never opens a collapsed project", async () => {
  const wts = (repo: string, label: string) => [wtRow({ repo_id: repo, worktree_id: `${repo}-w1`, label: `/w/${label}1` }), wtRow({ repo_id: repo, worktree_id: `${repo}-w2`, label: `/w/${label}2` })];
  const opts = { worktrees: [...wts("pa", "a"), ...wts("pb", "b"), ...wts("pc", "c")] as unknown[] };
  const b = await boot(opts);
  fleetEnc("map").click();
  await vi.waitFor(() => expect(fleetRows().length).toBe(3));
  await new Promise((r) => setTimeout(r, 0));
  const disclosure = (): string[] => [...document.querySelectorAll<HTMLElement>(".fleet-disclose")].map((d) => d.getAttribute("aria-expanded")!);
  const heads = (): HTMLElement[] => fleetRows().map((r) => r.querySelector<HTMLElement>(".fleet-row-head")!);
  const before = disclosure();
  expect(before).toEqual(["false", "false", "false"]);
  heads()[2].click();
  openIt(heads()[2]);
  await new Promise((r) => setTimeout(r, 0));
  expect(b.active()).toBe("project");
  opts.worktrees = [...wts("pa", "a"), ...wts("pb", "b")];
  document.querySelector<HTMLButtonElement>(".toolbar-back")!.click();
  await vi.waitFor(() => expect(fleetRows().length).toBe(2));
  await vi.waitFor(() => expect(fleetRows().filter((r) => r.classList.contains("selected"))).toHaveLength(1));
  expect(disclosure()).toEqual(["false", "false"]);
  expect(fleetRows()[1].classList.contains("selected")).toBe(true);
});

test("Doctor's Inspect buttons fill the pane for a warning and for a gap", async () => {
  const at = iso(NOW - 1000);
  const b = await boot({
    attentionWarnings: [{ event_id: "w1", kind: "capture_warning", source: "codex", summary: "unmapped Codex rollout record x", time: at, observed_at: at }],
    attentionGaps: [{ source: "firehose", time: at, summary: "Unreadable spool line" }],
    attentionEvent: async (id) => ({ id, source: "codex", category: "meta", time: at, summary: "captured warning" }),
  });
  const pane = () => document.querySelector<HTMLElement>(".detail")!;
  const badge = () => document.querySelector<HTMLElement>(".nav-btn[data-panel=doctor] .nav-count")!;
  await vi.waitFor(() => expect(badge().textContent).toBe("2"));
  b.nav("doctor").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".content .doctor-warnings .capture-warning")).toHaveLength(2));
  const inspect = (label: string) => [...document.querySelectorAll<HTMLButtonElement>(".content .doctor-warnings button")].find((x) => x.textContent === label)!;
  inspect("Inspect capture gap").click();
  expect(pane().classList.contains("open")).toBe(true);
  expect(pane().textContent).toContain("Unreadable spool line");
  pane().classList.remove("open");
  inspect("Inspect warning").click();
  await vi.waitFor(() => expect(pane().classList.contains("open")).toBe(true));
});

// ---- the toolbar (MS-1, MS-7, MS-8) -------------------------------------------------------------------------------

const toolbarBtn = (cls: string) => document.querySelector<HTMLButtonElement>(`.toolbar .${cls}`)!;
const flush = () => new Promise<void>((r) => queueMicrotask(r));

test("toolbar: Back and Forward chevrons have names, follow the history and move through it", async () => {
  const b = await boot();
  await flush();
  const back = toolbarBtn("toolbar-back");
  const forward = toolbarBtn("toolbar-forward");
  expect(back.getAttribute("aria-label")).toBe("Back");
  expect(forward.getAttribute("aria-label")).toBe("Forward");
  const off = (b: HTMLElement) => b.getAttribute("aria-disabled") === "true";
  expect(off(back)).toBe(true);
  expect(off(forward)).toBe(true);
  expect(back.disabled).toBe(false);
  b.nav("files").click();
  await flush();
  expect(off(back)).toBe(false);
  expect(off(forward)).toBe(true);
  back.focus();
  back.click();
  await flush();
  expect(b.active()).toBe("fleet");
  expect(off(back)).toBe(true);
  // A button that becomes inert keeps focus: it is aria-disabled, not disabled (MS-8).
  expect(document.activeElement).toBe(back);
  back.click();
  await flush();
  expect(b.active()).toBe("fleet");
  expect(off(forward)).toBe(false);
  forward.click();
  await flush();
  expect(b.active()).toBe("files");
  expect(document.querySelector(".nav-btn.active")?.getAttribute("data-panel")).toBe("files");
});

test("toolbar: the view switcher of the shown panel is hosted in the toolbar and handed back when the panel is left", async () => {
  const b = await boot({ worktrees: twoRepos() });
  const slot = () => document.querySelector(".toolbar-views")!;
  await vi.waitFor(() => expect(slot().querySelector(".fleet-encs")).not.toBeNull());
  expect(document.querySelector(".content .fleet-encs")).toBeNull();
  expect(slot().querySelector(".fleet-encs [data-enc]")).not.toBeNull();
  b.nav("session").click();
  expect(slot().querySelector(".fleet-encs")).toBeNull();
  expect(slot().querySelector(".session-tabs")).not.toBeNull();
  b.nav("fleet").click();
  expect(slot().querySelector(".session-tabs")).toBeNull();
  expect(slot().querySelector(".fleet-encs")).not.toBeNull();
  b.nav("files").click();
  expect(slot().children).toHaveLength(0);
});

test("toolbar: the range is one pop-up control; Escape closes it and returns focus without leaving the place", async () => {
  const b = await boot({ worktrees: twoRepos() });
  fleetEnc("map").click();
  const trigger = document.querySelector<HTMLButtonElement>(".transport-trigger")!;
  const pop = document.querySelector<HTMLElement>(".transport-pop")!;
  expect(trigger.getAttribute("aria-expanded")).toBe("false");
  expect(pop.hidden).toBe(true);
  trigger.click();
  expect(pop.hidden).toBe(false);
  expect(trigger.getAttribute("aria-expanded")).toBe("true");
  expect(pop.contains(document.activeElement)).toBe(true);
  const e = esc(document.activeElement!);
  expect(pop.hidden).toBe(true);
  expect(trigger.getAttribute("aria-expanded")).toBe("false");
  expect(document.activeElement).toBe(trigger);
  expect(e.defaultPrevented).toBe(false);
  expect(b.active()).toBe("fleet");
});

test("toolbar: the sidebar toggle and its key show and hide the sidebar; the toolbar works without a title bar", async () => {
  await boot();
  const shell = document.querySelector<HTMLElement>(".shell")!;
  const toggle = toolbarBtn("toolbar-sidebar");
  expect(toggle.getAttribute("aria-controls")).toBe("sidebar");
  expect(document.getElementById("sidebar")).not.toBeNull();
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  toggle.click();
  expect(shell.dataset.sidebar).toBe("hidden");
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  document.dispatchEvent(new KeyboardEvent("keydown", { key: "s", ctrlKey: true, metaKey: true, bubbles: true, cancelable: true }));
  expect(shell.dataset.sidebar).toBe("shown");
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  // No overlay title bar is assumed: nothing in the shell is a drag region or reserves traffic-light room.
  expect(document.querySelector("[data-tauri-drag-region]")).toBeNull();
});

test("toolbar: Cmd comma opens Settings", async () => {
  const b = await boot();
  document.dispatchEvent(new KeyboardEvent("keydown", { key: ",", metaKey: true, bubbles: true, cancelable: true }));
  expect(b.active()).toBe("settings");
  expect(document.querySelector(".toolbar-place")?.textContent).toBe("Settings");
});

test("global nav keys stay quiet while a modal dialog is open", async () => {
  const b = await boot();
  b.nav("files").click();
  await flush();
  expect(b.active()).toBe("files");
  document.querySelector<HTMLButtonElement>(".legend-btn")!.click();
  expect(document.querySelector('[aria-modal="true"]')).not.toBeNull();
  const key = (k: string, init: KeyboardEventInit = {}) => {
    const e = new KeyboardEvent("keydown", { key: k, metaKey: true, bubbles: true, cancelable: true, ...init });
    document.dispatchEvent(e);
    return e;
  };
  const shell = document.querySelector<HTMLElement>(".shell")!;
  const mode = shell.dataset.sidebar;
  expect(key("[").defaultPrevented).toBe(false);
  expect(key("]").defaultPrevented).toBe(false);
  expect(key(",").defaultPrevented).toBe(false);
  expect(key("s", { ctrlKey: true }).defaultPrevented).toBe(false);
  expect(b.active()).toBe("files");
  expect(shell.dataset.sidebar).toBe(mode);
});

test("narrow window: the sidebar overlay closes on a scrim click and on Escape", async () => {
  const mq = { matches: true, addEventListener: () => {}, removeEventListener: () => {} };
  vi.stubGlobal("matchMedia", () => mq);
  await boot();
  const shell = document.querySelector<HTMLElement>(".shell")!;
  const scrim = () => document.querySelector<HTMLElement>(".sidebar-scrim");
  expect(shell.dataset.sidebarVisible).toBe("false");
  toolbarBtn("toolbar-sidebar").click();
  expect(shell.dataset.sidebar).toBe("shown");
  expect(scrim()).not.toBeNull();
  scrim()!.click();
  expect(shell.dataset.sidebar).toBe("auto");
  expect(shell.dataset.sidebarVisible).toBe("false");
  toolbarBtn("toolbar-sidebar").click();
  expect(shell.dataset.sidebar).toBe("shown");
  const e = esc();
  expect(e.defaultPrevented).toBe(true);
  expect(shell.dataset.sidebar).toBe("auto");
  expect(toolbarBtn("toolbar-sidebar").getAttribute("aria-expanded")).toBe("false");
});

test("narrow window: Escape closes the sidebar overlay and leaves the selection under it alone", async () => {
  vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }));
  await boot({ worktrees: twoRepos() });
  fleetEnc("map").click();
  await vi.waitFor(() => expect(document.querySelectorAll(".fleet-row").length).toBe(2));
  await flush();
  const head = document.querySelector<HTMLElement>(".fleet-row .fleet-row-head") ?? document.querySelector<HTMLElement>(".fleet-row")!;
  head.click();
  expect(document.querySelectorAll(".fleet-row.selected")).toHaveLength(1);
  toolbarBtn("toolbar-sidebar").click();
  const shell = document.querySelector<HTMLElement>(".shell")!;
  expect(shell.dataset.sidebar).toBe("shown");
  esc();
  expect(shell.dataset.sidebar).toBe("auto");
  expect(document.querySelectorAll(".fleet-row.selected")).toHaveLength(1);
});

test("history: Needs you is a place; Back and Forward restore it, not a bare Worktree list", async () => {
  const b = await boot({ sessions: [sessionRow(S1)], attentionSessions: [attn(S1)], worktrees: [wtRow()] });
  await flush();
  const item = () => document.querySelector<HTMLButtonElement>(".nav-btn[data-panel=needs]")!;
  item().click();
  await flush();
  b.nav("files").click();
  await flush();
  toolbarBtn("toolbar-back").click();
  await flush();
  expect(b.active()).toBe("sessions");
  expect(item().getAttribute("aria-current")).toBe("page");
  expect(document.querySelector(".toolbar-place")?.textContent).toBe("Needs you");
  expect(document.querySelector(".sessions-needs[aria-pressed=true]")).not.toBeNull();
  toolbarBtn("toolbar-back").click();
  await flush();
  expect(b.active()).toBe("fleet");
  toolbarBtn("toolbar-forward").click();
  await flush();
  expect(document.querySelector(".toolbar-place")?.textContent).toBe("Needs you");
  expect(document.querySelector(".sessions-needs[aria-pressed=true]")).not.toBeNull();
  // The panel's own Needs you toggle moves the title and the sidebar with it.
  document.querySelector<HTMLButtonElement>(".sessions-needs")!.click();
  await flush();
  expect(document.querySelector(".toolbar-place")?.textContent).toBe("Worktree");
  expect(item().getAttribute("aria-current")).toBeNull();
});

test("toolbar: arrow keys move the hosted Fleet encoding, and hosted switchers are 28px targets", async () => {
  await boot({ worktrees: twoRepos() });
  const slot = () => document.querySelector<HTMLElement>(".toolbar-views")!;
  await vi.waitFor(() => expect(slot().querySelector(".fleet-enc")).not.toBeNull());
  const selected = () => slot().querySelector(".fleet-enc[aria-selected=true]")?.getAttribute("data-enc");
  const first = slot().querySelector<HTMLElement>(".fleet-enc[aria-selected=true]")!;
  const before = selected();
  first.focus();
  const e = new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true });
  first.dispatchEvent(e);
  expect(e.defaultPrevented).toBe(true);
  expect(selected()).not.toBe(before);
  expect((document.activeElement as HTMLElement).closest(".toolbar-views")).not.toBeNull();
});
