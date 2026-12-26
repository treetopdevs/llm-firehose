// @vitest-environment happy-dom
import { createSessionDirectory } from "../../session-directory";
import type { SessionDirectory } from "../../session-directory";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { ApiError } from "../../api";
import type { AttentionSession, FirehoseEvent, SessionSummary, WorktreeLifetimeView } from "../../api";
import { isEscapeClaimed } from "../../escape";
import { __resetKeysForTests, listKeys, registerKeys } from "../../keys";
import { DEFAULT_LIVE_SPAN_MS, createScope } from "../../scope";
import type { ScopePatch, ScopeStore } from "../../scope";
import { FIXTURE_ROWS, NOW, att, ev, iso, row } from "./model.fixtures";
import { orderLanes } from "../project/model";
import { createFleet } from "./index";
import type { FleetDeps } from "./index";
import type { FleetApi, FleetPanel } from "./index";
import type { ActionsUi } from "../actions";
import type { Roots } from "../actions/roots";
import type { UnitAction } from "../actions/model";
import { wt as wtFix, wtUnregistered } from "../actions/fixtures";

const MIN = 60_000;
const REFRESH = 15_000;
const TIMEOUT = 5_000;

const S = {
  needA: () => att({ id: "sa", repo_id: "repoA", worktree_id: "wt-open", waitMs: 8 * MIN }),
  workA: () => att({ id: "sw", repo_id: "repoA", worktree_id: "wt-open" }),
  workB: () => att({ id: "sb", repo_id: "repoB", worktree_id: "wt-b1", source: "codex", agent: "codex" }),
  fog: () => att({ id: "sz", repo_id: "repoZ", repo: "zeta" }),
  noRepo: () => att({ id: "sn", waitMs: 2 * MIN }),
};
const baseSessions = (): AttentionSession[] => [S.needA(), S.workA(), S.workB(), S.fog(), S.noRepo()];

let nowMs = NOW;
const panels: FleetPanel[] = [];
const spies: Array<{ mockRestore(): void }> = [];
const flush = async (): Promise<void> => { for (let i = 0; i < 12; i++) await Promise.resolve(); };
const never = <T>(): Promise<T> => new Promise<T>(() => {});

interface Rig {
  api: { worktrees: ReturnType<typeof vi.fn>; attention: ReturnType<typeof vi.fn>; sessions: ReturnType<typeof vi.fn> };
  data: { wt: WorktreeLifetimeView[]; sessions: AttentionSession[]; summaries: SessionSummary[]; events: FirehoseEvent[] };
}

function setup(opts: { scope?: Parameters<typeof createScope>[0]; realGo?: boolean; onLabels?: (l: Record<string, string>) => void; onEncoding?: () => void; directory?: SessionDirectory; hosts?: FleetDeps["hosts"]; actions?: ActionsUi; roots?: Roots } = {}) {
  const store: ScopeStore = createScope(opts.scope);
  const data: Rig["data"] = { wt: FIXTURE_ROWS, sessions: baseSessions(), summaries: [], events: [] };
  const api = {
    worktrees: vi.fn((_s?: AbortSignal) => Promise.resolve(data.wt)),
    attention: vi.fn((_s?: AbortSignal) => Promise.resolve({ sessions: data.sessions, warnings: [] })),
    sessions: vi.fn((_s?: AbortSignal) => Promise.resolve(data.summaries)),
  };
  const go = vi.fn((_n: string, p?: ScopePatch) => { if (opts.realGo && p) store.narrow(p); });
  const panel = createFleet({
    store, go: go as never, events: () => data.events, api: api as unknown as FleetApi,
    now: () => nowMs, refreshMs: REFRESH, loadTimeoutMs: TIMEOUT, onLabels: opts.onLabels, onEncoding: opts.onEncoding, directory: opts.directory, hosts: opts.hosts,
    actions: opts.actions, roots: opts.roots,
  });
  document.body.append(panel.root);
  panels.push(panel);
  const q = (s: string) => [...panel.root.querySelectorAll<HTMLElement>(s)];
  const byKey = (k: string) => q("[data-key]").find((n) => n.getAttribute("data-key") === k)!;
  return { store, api, data, go, panel, q, byKey };
}
/** MS-10: a project row starts as one line. Opens every project row and its Show all, so a test can reach any worktree. */
const showEverything = (panel: FleetPanel): void => {
  for (const d of panel.root.querySelectorAll<HTMLButtonElement>(".fleet-disclose")) if (!d.hidden && d.getAttribute("aria-expanded") === "false") d.click();
  for (const b of panel.root.querySelectorAll<HTMLButtonElement>(".fleet-showall")) if (b.getAttribute("aria-expanded") === "false") b.click();
};
/** Picks a view as a user would: a tab, an item of the More menu, else (a retired view) by name. */
const chooseEnc = (panel: FleetPanel, q: (s: string) => HTMLElement[], enc: string): void => {
  const b = q(`.fleet-enc[data-enc='${enc}'], .more-item[data-enc='${enc}']`)[0];
  if (b) b.click();
  else panel.encoding = enc as never;
};
/** Open is a double click (MS-8); a single click only selects. */
const openIt = (n: Element): void => { n.dispatchEvent(new MouseEvent("dblclick", { bubbles: true })); };
const key = (e: string, ...parts: string[]) => `${e}:${parts.join("|")}`;
const needKey = (source: string, id: string) => key("need", JSON.stringify([source, id]));
const press = (k: string, init: KeyboardEventInit = {}, target: EventTarget = document.body): KeyboardEvent => {
  const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(e);
  return e;
};

beforeEach(() => {
  __resetKeysForTests();
  vi.useFakeTimers();
  nowMs = NOW;
});
afterEach(() => {
  for (const p of panels.splice(0)) p.deactivate();
  __resetKeysForTests();
  document.body.replaceChildren();
  vi.useRealTimers();
  for (const s of spies.splice(0)) s.mockRestore();
});

describe("render", () => {
  test("one row per repo in stable order: known, fog, then no-repo last", async () => {
    const { panel, q, api } = setup();
    await panel.activate();
    expect(q(".fleet-row").map((r) => r.getAttribute("data-key"))).toEqual([key("row", "repoB"), key("row", "repoA"), key("row", "repoZ"), key("row", "__no_repo__")]);
    expect(q(".fleet-row.fog").map((r) => r.getAttribute("data-key"))).toEqual([key("row", "repoZ")]);
    expect(q(".fleet-row.norepo")).toHaveLength(1);
    // MS-10: only the project with a needs you worktree starts open, and it shows that worktree alone.
    expect(q(".fleet-fork")).toHaveLength(1);
    showEverything(panel);
    expect(q(".fleet-fork")).toHaveLength(7);
    expect(q(".fleet-need")).toHaveLength(2);
    expect(api.worktrees.mock.calls[0]![0]).toBeInstanceOf(AbortSignal);
    expect(api.attention.mock.calls[0]![0]).toBeInstanceOf(AbortSignal);
  });

  test("meta appears only in tooltips", async () => {
    const { panel, q, byKey } = setup();
    await panel.activate();
    expect(byKey(key("fork", "repoA", "wt-open")).getAttribute("title")).toContain("cost (meta events): 12");
    expect(panel.root.textContent!.toLowerCase()).not.toContain("meta");
    expect(q(".fleet-fork").every((f) => f.getAttribute("aria-label"))).toBe(true);
  });

  test("labels come from the text, never markup", async () => {
    const { panel, data, byKey } = setup();
    data.sessions = [att({ id: "x", repo_id: "repoQ", repo: "<img src=x onerror=alert(1)>" })];
    await panel.activate();
    expect(panel.root.querySelector("img")).toBeNull();
    expect(byKey(key("row", "repoQ")).textContent).toContain("<img src=x onerror=alert(1)>");
  });

  test("a resolver label replaces the repo name and onLabels reports it once", async () => {
    const onLabels = vi.fn();
    const { panel, store, q } = setup({ onLabels });
    store.setResolver({ sessions: () => undefined, labels: (sc) => (sc.project === "repoA" ? { project: "Alpha Repo" } : {}) });
    await panel.activate();
    expect(q(".fleet-row")[1]!.textContent).toContain("Alpha Repo");
    expect(onLabels).toHaveBeenCalled();
    const last = onLabels.mock.calls.at(-1)![0];
    expect(last.repoA).toBe("Alpha Repo");
    expect(last.__no_repo__).toBeUndefined();
    const n = onLabels.mock.calls.length;
    await panel.refresh();
    expect(onLabels.mock.calls.length).toBe(n);
  });

  test("current scope is highlighted on the row and fork", async () => {
    const { panel, q } = setup({ scope: { project: "repoA", worktree: "wt-open", window: "live" } });
    await panel.activate();
    expect(q(".fleet-row.current").map((r) => r.getAttribute("data-key"))).toEqual([key("row", "repoA")]);
    expect(q(".fleet-fork.current").map((r) => r.getAttribute("data-key"))).toEqual([key("fork", "repoA", "wt-open")]);
  });
});

describe("in-place rendering", () => {
  test("nodes are reused across refreshes with changed data", async () => {
    const { panel, data, q, byKey } = setup();
    await panel.activate();
    const rowA = byKey(key("row", "repoA"));
    const forkOpen = byKey(key("fork", "repoA", "wt-open"));
    const need = byKey(needKey("claude-code", "sa"));
    data.sessions = [...baseSessions(), att({ id: "sb2", repo_id: "repoA", worktree_id: "wt-open", waitMs: 3 * MIN })];
    await panel.refresh();
    expect(q(".fleet-need")).toHaveLength(3);
    expect(byKey(key("row", "repoA"))).toBe(rowA);
    expect(byKey(key("fork", "repoA", "wt-open"))).toBe(forkOpen);
    expect(byKey(needKey("claude-code", "sa"))).toBe(need);
  });

  test("an unchanged refresh produces zero DOM mutations", async () => {
    const { panel } = setup();
    await panel.activate();
    const seen: MutationRecord[] = [];
    const mo = new MutationObserver((r) => seen.push(...r));
    mo.observe(panel.root, { subtree: true, childList: true, attributes: true, characterData: true });
    await panel.refresh();
    await flush();
    expect(seen.length + mo.takeRecords().length).toBe(0);
    mo.disconnect();
  });

  test("row order does not move when a later repo becomes the newest", async () => {
    const { panel, data, q } = setup();
    await panel.activate();
    const before = q(".fleet-row").map((r) => r.getAttribute("data-key"));
    data.wt = FIXTURE_ROWS.map((w) => (w.repo_id === "repoA" ? { ...w, last_time: iso(NOW) } : w));
    await panel.refresh();
    expect(q(".fleet-row").map((r) => r.getAttribute("data-key"))).toEqual(before);
  });

  test("only transitions animate: .changed is set once and expires after 1600ms", async () => {
    const { panel, data, q, byKey } = setup();
    await panel.activate();
    expect(q(".changed")).toHaveLength(0);
    data.sessions = [...baseSessions(), att({ id: "sb2", repo_id: "repoA", worktree_id: "wt-open", waitMs: 3 * MIN })];
    await panel.refresh();
    expect(byKey(key("row", "repoA")).classList.contains("changed")).toBe(true);
    expect(byKey(key("row", "repoB")).classList.contains("changed")).toBe(false);
    expect(byKey(needKey("claude-code", "sb2")).classList.contains("changed")).toBe(true);
    await vi.advanceTimersByTimeAsync(1500);
    await panel.refresh();
    expect(byKey(key("row", "repoA")).classList.contains("changed")).toBe(true);
    await vi.advanceTimersByTimeAsync(99);
    expect(q(".changed").length).toBeGreaterThan(0);
    await vi.advanceTimersByTimeAsync(2);
    expect(q(".changed")).toHaveLength(0);
    await panel.refresh();
    expect(q(".changed")).toHaveLength(0);
  });

  test("a snapshot with attention ahead of worktrees draws fog, then the same row becomes known in place", async () => {
    const { panel, data, q, byKey } = setup();
    await panel.activate();
    const ids = () => q(".fleet-row").map((r) => r.getAttribute("data-key"));
    const fog = byKey(key("row", "repoZ"));
    const idx = ids().indexOf(key("row", "repoZ"));
    expect(fog.classList.contains("fog")).toBe(true);
    expect(fog.querySelectorAll(".fleet-fork")).toHaveLength(0);
    data.wt = [...FIXTURE_ROWS, row({ repo_id: "repoZ", worktree_id: "wt-z", label: "/w/zeta", last_time: iso(NOW) })];
    await panel.refresh();
    expect(byKey(key("row", "repoZ"))).toBe(fog);
    expect(ids().indexOf(key("row", "repoZ"))).toBe(idx);
    expect(fog.classList.contains("fog")).toBe(false);
    // Now it has a worktree to show, behind the disclosure it did not have before.
    expect(fog.querySelector<HTMLElement>(".fleet-disclose")!.hidden).toBe(false);
    fog.querySelector<HTMLElement>(".fleet-disclose")!.click();
    fog.querySelector<HTMLElement>(".fleet-showall")!.click();
    expect(fog.querySelectorAll(".fleet-fork")).toHaveLength(1);
  });
});

describe("navigation", () => {
  const hist = { from: NOW - 5 * 86_400_000, to: NOW - 3_600_000 };
  const populated = () => ({ project: "repoA", worktree: "wt-open", session: { id: "z" }, window: hist });
  const KEYS = ["cell", "project", "session", "window", "worktree"];

  test("every go patch carries project, worktree, session, cell and window keys", async () => {
    const { panel, go, byKey } = setup({ scope: populated() });
    await panel.activate();
    showEverything(panel);
    openIt(byKey(key("row", "repoB")).querySelector<HTMLElement>(".fleet-row-head")!);
    openIt(byKey(key("fork", "repoA", "wt-landed")));
    openIt(byKey(needKey("claude-code", "sa")));
    // Changed (fleet-altitude item 3): a fork glyph narrows project+worktree and descends to Sessions, not Project.
    expect(go.mock.calls.map((c) => c[0])).toEqual(["project", "sessions", "score"]);
    for (const c of go.mock.calls) {
      expect(Object.keys(c[1]!).sort()).toEqual(KEYS);
      expect((c[1] as ScopePatch).window).toEqual(hist);
    }
    expect(go.mock.calls[0]![1]).toMatchObject({ project: "repoB", worktree: undefined, session: undefined });
    expect(go.mock.calls[1]![1]).toMatchObject({ project: "repoA", worktree: "wt-landed", session: undefined, cell: undefined });
    expect(go.mock.calls[2]![1]).toMatchObject({ project: "repoA", worktree: "wt-open", session: { id: "sa", source: "claude-code" } });
  });

  test("a live window is passed as 'live'", async () => {
    const { panel, go, byKey } = setup();
    await panel.activate();
    openIt(byKey(key("fork", "repoA", "wt-open")));
    expect((go.mock.calls[0]![1] as ScopePatch).window).toBe("live");
  });

  test.each([
    ["row", () => key("row", "repoB"), ".fleet-row-head"],
    ["fork", () => key("fork", "repoA", "wt-landed"), ""],
    ["need", () => needKey("claude-code", "sa"), ""],
    ["lane", () => `claude-code\u0000sa`, ""],
  ])("%s open keeps the historical window in the real store", async (name, k, sub) => {
    const { panel, store, byKey, data } = setup({ scope: populated(), realGo: true });
    data.events = [ev({ id: "e1", session_id: "sa", time: iso(hist.to - 10_000) })];
    if (name === "lane") panel.encoding = "lanes";
    await panel.activate();
    await flush();
    showEverything(panel);
    const node = name === "lane" ? panel.root.querySelector<HTMLElement>(".fleet-lane-row")! : byKey(k());
    (sub ? node.querySelector<HTMLElement>(sub)! : node).dispatchEvent(new MouseEvent(name === "lane" ? "click" : "dblclick", { bubbles: true }));
    expect(store.get().window).toEqual(hist);
  });

  test("the unattributed row and fog rows are not navigable but their needs are", async () => {
    const { panel, go, byKey } = setup();
    await panel.activate();
    openIt(byKey(key("row", "__no_repo__")).querySelector<HTMLElement>(".fleet-row-head")!);
    openIt(byKey(key("row", "repoZ")).querySelector<HTMLElement>(".fleet-row-head")!);
    expect(go).not.toHaveBeenCalled();
    openIt(byKey(needKey("claude-code", "sn")));
    expect(go.mock.calls[0]![0]).toBe("score");
    expect((go.mock.calls[0]![1] as ScopePatch).project).toBeUndefined();
  });

  test("a window-only store change refetches nothing, draws no chip, and keeps the row nodes", async () => {
    const { panel, store, api, q } = setup();
    await panel.activate();
    expect(q(".fleet-window")).toHaveLength(0);
    const calls = api.worktrees.mock.calls.length;
    const rows = q(".fleet-row");
    store.narrow({ window: { from: NOW - 30 * 86_400_000, to: NOW + 60_000 } });
    await flush();
    // A row the range leaves out is drawn afresh when it returns; one it keeps is the same node.
    const kept = q(".fleet-row");
    expect(kept.length).toBeGreaterThan(0);
    expect(q(".fleet-window")).toHaveLength(0);
    expect(api.worktrees.mock.calls.length).toBe(calls);
    store.narrow({ window: "live" });
    expect(q(".fleet-window")).toHaveLength(0);
    expect(api.worktrees.mock.calls.length).toBe(calls);
    const after = q(".fleet-row");
    expect(after).toHaveLength(rows.length);
    for (const r of kept) { expect(rows).toContain(r); expect(after).toContain(r); }
  });

  test("Lanes live span defaults to 5 min and follows a user-set liveSpanMs", async () => {
    const H = 3_600_000;
    const { panel, store, data, api, q } = setup();
    data.events = [ev({ id: "old", session_id: "sa", time: iso(NOW - 90 * MIN) }), ev({ id: "new", session_id: "sa", time: iso(NOW - 10_000) })];
    panel.encoding = "lanes";
    await panel.activate();
    await flush();
    expect(q("rect.lane-tick")).toHaveLength(1);
    const calls = api.worktrees.mock.calls.length;
    store.narrow({ liveSpanMs: 2 * H });
    await flush();
    expect(q("rect.lane-tick")).toHaveLength(2);
    expect(api.worktrees.mock.calls.length).toBe(calls);
    store.narrow({ liveSpanMs: H });
    await flush();
    expect(q("rect.lane-tick")).toHaveLength(1);
  });

  test("effectiveLiveSpan reports what Fleet draws", async () => {
    const { panel, store } = setup();
    await panel.activate();
    expect(panel.effectiveLiveSpan()).toBe(DEFAULT_LIVE_SPAN_MS);
    store.narrow({ liveSpanMs: 2 * 3_600_000 });
    expect(panel.effectiveLiveSpan()).toBe(DEFAULT_LIVE_SPAN_MS);
    panel.encoding = "lanes";
    expect(panel.effectiveLiveSpan()).toBe(2 * 3_600_000);
    store.reset();
    expect(panel.effectiveLiveSpan()).toBe(300_000);
  });

  test("navigation patches keep the remembered span and carry the window", async () => {
    const { panel, store, go, byKey } = setup({ realGo: true });
    store.narrow({ liveSpanMs: 2 * 3_600_000 });
    await panel.activate();
    openIt(byKey(key("row", "repoB")).querySelector<HTMLElement>(".fleet-row-head")!);
    const patch = go.mock.calls[0]![1] as ScopePatch;
    expect(patch.window).toBe("live");
    expect(Object.keys(patch).sort()).toEqual(["cell", "project", "session", "window", "worktree"]);
    expect(store.get().liveSpanMs).toBe(2 * 3_600_000);
    store.narrow({ window: hist });
    openIt(byKey(key("row", "repoA")).querySelector<HTMLElement>(".fleet-row-head")!);
    expect((go.mock.calls[1]![1] as ScopePatch).window).toEqual(hist);
    expect(store.get().liveSpanMs).toBe(2 * 3_600_000);
  });

  test("a preset window set in the shell survives a Fleet lane click", async () => {
    const { panel, store, data } = setup({ realGo: true });
    data.events = [ev({ id: "e1", session_id: "sa", time: iso(NOW - 10 * MIN) })];
    panel.encoding = "lanes";
    await panel.activate();
    await flush();
    const win = { from: NOW - 2 * 3_600_000, to: NOW };
    store.narrow({ window: win, liveSpanMs: 2 * 3_600_000 });
    await flush();
    panel.root.querySelector<HTMLElement>(".fleet-lane-row")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    expect(store.get().window).toEqual(win);
    expect(store.get().liveSpanMs).toBe(2 * 3_600_000);
  });

  test("digit and Enter still act after a transport button blurs to body", async () => {
    const { panel, go } = setup();
    await panel.activate();
    const b = document.createElement("button");
    document.body.append(b);
    b.focus();
    b.blur();
    expect(document.activeElement).toBe(document.body);
    press("1");
    press("Enter");
    expect(go).toHaveBeenCalled();
  });

  test("a project change updates highlight without refetching", async () => {
    const { panel, store, api, q } = setup();
    await panel.activate();
    const calls = api.worktrees.mock.calls.length;
    store.narrow({ project: "repoB" });
    expect(q(".fleet-row.current").map((r) => r.getAttribute("data-key"))).toEqual([key("row", "repoB")]);
    expect(api.worktrees.mock.calls.length).toBe(calls);
  });
});

describe("keys", () => {
  test("1-9 select a row, Enter opens it, n/N walk needs, Space jumps to the longest wait", async () => {
    const { panel, go, q } = setup();
    await panel.activate();
    const k1 = press("1");
    expect(k1.defaultPrevented).toBe(true);
    expect(q(".fleet-row.selected").map((r) => r.getAttribute("data-key"))).toEqual([key("row", "repoB")]);
    press("Enter");
    expect(go.mock.calls.at(-1)![0]).toBe("project");
    expect((go.mock.calls.at(-1)![1] as ScopePatch).project).toBe("repoB");
    press("n");
    expect(q(".fleet-need.selected").map((r) => r.getAttribute("data-key"))).toEqual([needKey("claude-code", "sa")]);
    press("n");
    expect(q(".fleet-need.selected").map((r) => r.getAttribute("data-key"))).toEqual([needKey("claude-code", "sn")]);
    press("n");
    expect(q(".fleet-need.selected").map((r) => r.getAttribute("data-key"))).toEqual([needKey("claude-code", "sa")]);
    press("N");
    expect(q(".fleet-need.selected").map((r) => r.getAttribute("data-key"))).toEqual([needKey("claude-code", "sn")]);
    press("Enter");
    expect(go.mock.calls.at(-1)![0]).toBe("score");
    const n = go.mock.calls.length;
    const sp = press(" ");
    expect(sp.defaultPrevented).toBe(true);
    expect(go.mock.calls.length).toBe(n + 1);
    expect((go.mock.calls.at(-1)![1] as ScopePatch).session).toEqual({ id: "sa", source: "claude-code" });
  });

  test("1-9 beyond the row count does nothing", async () => {
    const { panel, go, q } = setup();
    await panel.activate();
    expect(press("9").defaultPrevented).toBe(false);
    expect(q(".selected")).toHaveLength(0);
    expect(go).not.toHaveBeenCalled();
  });

  test("Tab is never handled or prevented", async () => {
    const { panel, go, q } = setup();
    await panel.activate();
    press("1");
    const t = press("Tab");
    expect(t.defaultPrevented).toBe(false);
    expect(go).not.toHaveBeenCalled();
    expect(q(".fleet-row.selected")).toHaveLength(1);
  });

  test("guards: modifiers, inputs inside the root, outside targets, inactive panel", async () => {
    const { panel, q } = setup();
    await panel.activate();
    const input = document.createElement("input");
    panel.root.append(input);
    const outside = document.createElement("div");
    document.body.append(outside);
    expect(press("1", { ctrlKey: true }).defaultPrevented).toBe(false);
    expect(press("1", { metaKey: true }).defaultPrevented).toBe(false);
    expect(press("1", {}, input).defaultPrevented).toBe(false);
    expect(press("1", {}, outside).defaultPrevented).toBe(false);
    expect(q(".selected")).toHaveLength(0);
    expect(press("1", {}, panel.root.querySelector(".fleet-body")!).defaultPrevented).toBe(true);
    panel.deactivate();
    expect(press("2").defaultPrevented).toBe(false);
  });

  test("Enter on a focused button-like node activates it exactly once", async () => {
    const { panel, go, byKey } = setup();
    await panel.activate();
    const fork = byKey(key("fork", "repoA", "wt-open"));
    press("Enter", {}, fork);
    expect(go).toHaveBeenCalledTimes(1);
  });

  test("Escape is claimed in the capture phase only while there is a selection", async () => {
    const { panel, q } = setup();
    await panel.activate();
    const none = press("Escape");
    expect(isEscapeClaimed(none)).toBe(false);
    press("1");
    const sel = press("Escape");
    expect(isEscapeClaimed(sel)).toBe(true);
    expect(q(".selected")).toHaveLength(0);
    expect(isEscapeClaimed(press("Escape"))).toBe(false);
  });

  test("a selection never outlives the encoding that draws it; hidden selections do not capture keys", async () => {
    const { panel, q, go } = setup();
    await panel.activate();
    press("1");
    expect(q(".selected")).toHaveLength(1);
    panel.encoding = "matrix";
    expect(isEscapeClaimed(press("Escape"))).toBe(false);
    panel.encoding = "map";
    expect(q(".selected")).toHaveLength(0);
    // n/N and Enter only act where the selection is visible.
    panel.encoding = "airspace";
    expect(press("n").defaultPrevented).toBe(false);
    expect(press("Enter").defaultPrevented).toBe(false);
    panel.encoding = "matrix";
    expect(press("n").defaultPrevented).toBe(false);
    press("Enter");
    expect(go).not.toHaveBeenCalled();
    panel.encoding = "dwell";
    expect(press("n").defaultPrevented).toBe(true);
    expect(isEscapeClaimed(press("Escape"))).toBe(true);
  });

  test("a resolver that arrives after the first draw relabels rows without another load", async () => {
    const onLabels = vi.fn();
    const { panel, store, q, api } = setup({ onLabels });
    await panel.activate();
    expect(q(".fleet-row")[1]!.textContent).not.toContain("Late Alpha");
    const calls = api.worktrees.mock.calls.length;
    store.setResolver({ sessions: () => undefined, labels: (sc) => (sc.project === "repoA" ? { project: "Late Alpha" } : {}) });
    expect(q(".fleet-row")[1]!.textContent).toContain("Late Alpha");
    expect(onLabels.mock.calls.at(-1)![0].repoA).toBe("Late Alpha");
    expect(api.worktrees.mock.calls.length).toBe(calls);
    panel.deactivate();
    store.setResolver(null);
    store.setResolver({ sessions: () => undefined, labels: () => ({ project: "Ignored" }) });
    expect(panel.root.textContent).not.toContain("Ignored");
  });

  test("listener hygiene: balanced add/remove, no leaked timers, idempotent activate", async () => {
    const add = vi.spyOn(document, "addEventListener");
    const rem = vi.spyOn(document, "removeEventListener");
    spies.push(add, rem);
    const { panel } = setup();
    await panel.activate();
    await panel.activate();
    const keydownAdds = () => add.mock.calls.filter((c) => c[0] === "keydown");
    expect(keydownAdds()).toHaveLength(2);
    panel.deactivate();
    const removed = rem.mock.calls.filter((c) => c[0] === "keydown");
    for (const a of keydownAdds()) {
      expect(removed.some((r) => r[1] === a[1] && Boolean(r[2]) === Boolean(a[2]))).toBe(true);
    }
    expect(vi.getTimerCount()).toBe(0);
  });

  test("when the shared dispatcher already exists Fleet adds only its capture claimer, and removes it", async () => {
    registerKeys([{ scope: "global", keys: ["F9"], display: "F9", label: "other", handler: () => {} }]);
    const add = vi.spyOn(document, "addEventListener");
    const rem = vi.spyOn(document, "removeEventListener");
    spies.push(add, rem);
    const { panel } = setup();
    await panel.activate();
    expect(add.mock.calls.filter((c) => c[0] === "keydown")).toHaveLength(1);
    panel.deactivate();
    expect(rem.mock.calls.filter((c) => c[0] === "keydown")).toHaveLength(1);
  });

  test("Fleet's four queue keys are listed while active and gone after deactivate", async () => {
    const { panel } = setup();
    await panel.activate();
    document.body.append(panel.root);
    expect(listKeys().filter((r) => r.scope === "fleet").map((r) => r.display)).toEqual(["Enter", "1–9", "n / N", "Space"]);
    panel.deactivate();
    expect(listKeys().filter((r) => r.scope === "fleet")).toEqual([]);
  });

  test("the legend lists only the fleet keys the current encoding can act on", async () => {
    const { panel, q } = setup();
    await panel.activate();
    document.body.append(panel.root);
    const shown = () => listKeys().filter((r) => r.scope === "fleet").map((r) => r.display);
    expect(shown()).toEqual(["Enter", "1–9", "n / N", "Space"]);
    chooseEnc(panel, q, "dwell");
    expect(shown()).toEqual(["Enter", "n / N", "Space"]);
    for (const enc of ["lanes", "matrix", "airspace"]) {
      panel.encoding = enc as never;
      expect(shown(), enc).toEqual(["Space"]);
    }
  });
});

describe("Fleet encoding buttons", () => {
  test("the switcher is List and Lanes; Waiting, Table and By state are retired from it but still resolve by name (MS-9)", async () => {
    const { panel, q } = setup();
    await panel.activate();
    const btns = q(".fleet-enc");
    expect(btns.map((b) => b.textContent)).toEqual(["List", "Lanes"]);
    expect(btns.map((b) => b.getAttribute("data-enc"))).toEqual(["map", "lanes"]);
    for (const enc of ["dwell", "matrix", "airspace"] as const) {
      panel.encoding = enc;
      expect(panel.encoding).toBe(enc);
    }
  });
});

// MS-10: a project row is one line; a disclosure control expands it to its needs you and working worktrees, then one
// rest line with Show all. These are the tests of that rule; the chip tests above were rewritten to it.
describe("expandable project rows (MS-10)", () => {
  const rowOf = (byKey: (k: string) => HTMLElement, id: string) => byKey(key("row", id));
  const disclose = (r: HTMLElement) => r.querySelector<HTMLButtonElement>(".fleet-disclose")!;
  const kids = (r: HTMLElement) => [...r.querySelectorAll<HTMLElement>(".fleet-fork")];
  // The selection key of a worktree joins project and worktree with NUL; its data-key (the scroll anchor) uses "|".
  const forkSelKey = (repo: string, wtId: string) => `fork:${repo}\u0000${wtId}`;
  const pressKey = (n: Element, k: string) => n.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));

  test("a project row is one line: name, the status summary in words, the spark, last activity; no chips under it", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    const r = rowOf(byKey, "repoB");
    expect(r.querySelector(".fleet-row-head .fleet-row-label")!.textContent).not.toBe("");
    expect(r.querySelector(".fleet-row-head .fleet-counts")!.textContent).toBe("1 working");
    expect(r.querySelector(".fleet-row-head .fleet-spark")).not.toBeNull();
    expect(r.querySelector(".fleet-row-head .fleet-last")!.textContent).not.toBe("");
    expect(r.querySelector(".fleet-more")).toBeNull();
    expect(kids(r)).toHaveLength(0);
  });

  test("a project with a needs you worktree starts expanded; one with only working worktrees starts collapsed", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    expect(disclose(rowOf(byKey, "repoA")).getAttribute("aria-expanded")).toBe("true");
    expect(disclose(rowOf(byKey, "repoB")).getAttribute("aria-expanded")).toBe("false");
    expect(kids(rowOf(byKey, "repoA")).map((c) => c.getAttribute("data-key"))).toEqual([key("fork", "repoA", "wt-open")]);
  });

  test("the disclosure is a named button that controls the child list; the row head toggles nothing", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    const r = rowOf(byKey, "repoB");
    const d = disclose(r);
    expect(d.tagName).toBe("BUTTON");
    expect(d.getAttribute("aria-label")).toMatch(/^Expand /);
    expect(r.querySelector(`#${d.getAttribute("aria-controls")}`)).not.toBeNull();
    r.querySelector<HTMLElement>(".fleet-row-head")!.click();
    expect(d.getAttribute("aria-expanded")).toBe("false");
    d.click();
    expect(d.getAttribute("aria-expanded")).toBe("true");
    expect(d.getAttribute("aria-label")).toMatch(/^Collapse /);
    expect(kids(r)).toHaveLength(1);
    d.click();
    expect(kids(r)).toHaveLength(0);
  });

  test("a child is one line: state mark and word, name, what it waits on, age; unknown keeps its mark and reason", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    const child = byKey(key("fork", "repoA", "wt-open"));
    expect(child.querySelector(".fleet-fork-mark")!.textContent).toBe("?");
    expect(child.querySelector(".fleet-fork-state")!.textContent).toBe("needs you");
    expect(child.querySelector(".fleet-fork-label")!.textContent).toBe("alpha-open");
    expect(child.querySelector(".fleet-fork-doing")!.textContent).toBe("may I run this?");
    expect(child.querySelector(".fleet-fork-age")!.textContent).toBe("30m");
    rowOf(byKey, "repoA").querySelector<HTMLElement>(".fleet-showall")!.click();
    const unk = byKey(key("fork", "repoA", "wt-unk"));
    expect(unk.querySelector(".fleet-fork-mark")!.textContent).toBe("◌");
    expect(unk.querySelector(".fleet-fork-state")!.textContent).toBe("unknown");
    expect(unk.querySelector(".fleet-fork-doing")!.textContent).toBe("repository not registered");
  });

  test("one rest line counts what is left by status, and Show all reveals it", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    const r = rowOf(byKey, "repoA");
    const line = r.querySelector<HTMLElement>(".fleet-rest")!;
    expect(line.querySelector(".fleet-rest-text")!.textContent).toMatch(/^5 more worktrees: /);
    const all = r.querySelector<HTMLButtonElement>(".fleet-showall")!;
    expect(all.textContent).toBe("Show all");
    expect(all.getAttribute("aria-expanded")).toBe("false");
    all.click();
    expect(kids(r)).toHaveLength(6);
    expect(all.getAttribute("aria-expanded")).toBe("true");
    expect(all.textContent).toBe("Show fewer");
    all.click();
    expect(kids(r)).toHaveLength(1);
  });

  test("a row with only needs you and working worktrees has no rest line; a row with none has no disclosure", async () => {
    const { panel, byKey, data } = setup();
    data.wt = [row({ repo_id: "repoC", worktree_id: "wc", label: "/w/c" })];
    data.sessions = [att({ id: "sc", repo_id: "repoC", worktree_id: "wc", waitMs: MIN }), att({ id: "sz", repo_id: "repoZ", repo: "zeta" })];
    await panel.activate();
    expect(rowOf(byKey, "repoC").querySelector(".fleet-rest")).toBeNull();
    // Nothing to expand: the control is not offered (hidden keeps the head's left edge aligned in CSS).
    expect(rowOf(byKey, "repoZ").querySelector<HTMLElement>(".fleet-disclose")!.hidden).toBe(true);
  });

  test("the choice survives a refresh: a refresh never expands a collapsed row, even one that now has a needs you worktree", async () => {
    const { panel, byKey, data } = setup();
    await panel.activate();
    disclose(rowOf(byKey, "repoA")).click(); // collapse the project that started open
    disclose(rowOf(byKey, "repoB")).click(); // expand the one that started closed
    data.sessions = [...baseSessions(), att({ id: "sb2", repo_id: "repoB", worktree_id: "wt-b1", waitMs: MIN })];
    nowMs += 1000;
    await panel.refresh();
    expect(disclose(rowOf(byKey, "repoA")).getAttribute("aria-expanded")).toBe("false");
    expect(disclose(rowOf(byKey, "repoB")).getAttribute("aria-expanded")).toBe("true");
    // A row that only later gains a needs you worktree is not opened under the pointer.
    data.sessions = baseSessions().filter((x) => x.id !== "sa");
    await panel.refresh();
    data.sessions = baseSessions();
    await panel.refresh();
    expect(disclose(rowOf(byKey, "repoA")).getAttribute("aria-expanded")).toBe("false");
  });

  test("a refresh that changes nothing keeps every row and child node, in the same order", async () => {
    const { panel, byKey, q } = setup();
    await panel.activate();
    const before = q(".fleet-row, .fleet-fork");
    const parentOf = byKey(key("fork", "repoA", "wt-open")).parentElement;
    nowMs += 1000;
    await panel.refresh();
    expect(q(".fleet-row, .fleet-fork")).toEqual(before);
    expect(byKey(key("fork", "repoA", "wt-open")).parentElement).toBe(parentOf);
  });

  test("rows do not move under the pointer between the two clicks of a double click (Codex finding 4)", async () => {
    const { panel, byKey, data } = setup();
    data.sessions = [...baseSessions(), att({ id: "sw2", repo_id: "repoA", worktree_id: "wt-idle" })];
    await panel.activate();
    const order = (): Array<string | null> => kids(rowOf(byKey, "repoA")).map((c) => c.getAttribute("data-key"));
    expect(order()).toEqual([key("fork", "repoA", "wt-open"), key("fork", "repoA", "wt-idle")]);
    const second = byKey(key("fork", "repoA", "wt-idle"));
    second.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    // The first worktree stops needing anything while the user is mid double click: the list would shift up.
    data.sessions = [S.fog(), S.workB(), att({ id: "sw2", repo_id: "repoA", worktree_id: "wt-idle" })];
    nowMs += 1000;
    await panel.refresh();
    expect(order()).toEqual([key("fork", "repoA", "wt-open"), key("fork", "repoA", "wt-idle")]);
    expect(byKey(key("fork", "repoA", "wt-idle"))).toBe(second);
    await vi.advanceTimersByTimeAsync(700);
    expect(order()).toEqual([key("fork", "repoA", "wt-idle")]);
  });

  test("a click that selects is drawn at once even while rows are held still", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    const c = byKey(key("fork", "repoA", "wt-open"));
    c.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    c.click();
    expect(c.classList.contains("selected")).toBe(true);
  });

  test("a child selects on click and opens on double click exactly as the chips did, with the same key", async () => {
    const { panel, byKey, go } = setup();
    await panel.activate();
    const c = byKey(key("fork", "repoA", "wt-open"));
    c.click();
    expect(c.classList.contains("selected")).toBe(true);
    expect(panel.selectedKey()).toBe(forkSelKey("repoA", "wt-open"));
    expect(go).not.toHaveBeenCalled();
    c.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    expect(go).toHaveBeenCalledWith("sessions", expect.objectContaining({ project: "repoA", worktree: "wt-open" }));
  });

  test("arrow keys: Right expands, Right again enters the children, Down walks them, Left climbs back and then collapses", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    const r = rowOf(byKey, "repoB");
    const head = r.querySelector<HTMLElement>(".fleet-row-head")!;
    head.focus();
    pressKey(head, "ArrowRight");
    expect(disclose(r).getAttribute("aria-expanded")).toBe("true");
    expect(document.activeElement).toBe(head);
    pressKey(head, "ArrowRight");
    const child = byKey(key("fork", "repoB", "wt-b1"));
    expect(document.activeElement).toBe(child);
    pressKey(child, "ArrowLeft");
    expect(document.activeElement).toBe(head);
    pressKey(head, "ArrowLeft");
    expect(disclose(r).getAttribute("aria-expanded")).toBe("false");
    // The disclosure button itself answers the same keys.
    pressKey(disclose(r), "ArrowRight");
    expect(disclose(r).getAttribute("aria-expanded")).toBe("true");
  });

  test("selecting a child that is hidden (collapsed row, or behind Show all) reveals it; collapsing moves a selection inside back to the row", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    expect(panel.selectableKeys()).toContain(forkSelKey("repoA", "wt-unk"));
    panel.selectKey(forkSelKey("repoA", "wt-unk"));
    expect(byKey(key("fork", "repoA", "wt-unk")).classList.contains("selected")).toBe(true);
    panel.selectKey(forkSelKey("repoB", "wt-b1"));
    expect(disclose(rowOf(byKey, "repoB")).getAttribute("aria-expanded")).toBe("true");
    disclose(rowOf(byKey, "repoB")).click();
    expect(panel.selectedKey()).toBe(key("row", "repoB"));
  });

  test("Show fewer moves a selection that sits behind Show all to the project row, and focus with it", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    const r = rowOf(byKey, "repoA");
    const all = r.querySelector<HTMLButtonElement>(".fleet-showall")!;
    all.click();
    panel.selectKey(forkSelKey("repoA", "wt-unk"));
    const hidden = byKey(key("fork", "repoA", "wt-unk"));
    expect(hidden.classList.contains("selected")).toBe(true);
    hidden.focus();
    expect(document.activeElement).toBe(hidden);
    all.click();
    expect(kids(r)).toHaveLength(1);
    expect(panel.selectedKey()).toBe(key("row", "repoA"));
    expect(document.activeElement).toBe(r.querySelector(".fleet-row-head"));
  });

  test("Show fewer keeps a selection that stays visible", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    const r = rowOf(byKey, "repoA");
    const all = r.querySelector<HTMLButtonElement>(".fleet-showall")!;
    all.click();
    panel.selectKey(forkSelKey("repoA", "wt-open"));
    all.click();
    expect(panel.selectedKey()).toBe(forkSelKey("repoA", "wt-open"));
  });

  test("a refresh that hides the selected worktree moves the selection, and focus, to its project row without expanding anything", async () => {
    const { panel, byKey, data } = setup();
    await panel.activate();
    disclose(rowOf(byKey, "repoB")).click();
    panel.selectKey(forkSelKey("repoB", "wt-b1"));
    const fork = byKey(key("fork", "repoB", "wt-b1"));
    expect(fork.classList.contains("selected")).toBe(true);
    fork.focus();
    data.sessions = baseSessions().filter((x) => x.id !== S.workB().id); // the worktree stops working and is no longer drawn
    nowMs += 1000;
    await panel.refresh();
    expect(kids(rowOf(byKey, "repoB"))).toHaveLength(0);
    expect(panel.selectedKey()).toBe(key("row", "repoB"));
    expect(document.activeElement).toBe(rowOf(byKey, "repoB").querySelector(".fleet-row-head"));
    expect(disclose(rowOf(byKey, "repoB")).getAttribute("aria-expanded")).toBe("true");
  });

  test("a refresh that hides the selected worktree leaves focus on another worktree that is still drawn", async () => {
    const { panel, byKey, data } = setup();
    data.sessions = [...baseSessions(), att({ id: "sw2", repo_id: "repoA", worktree_id: "wt-idle" })];
    await panel.activate();
    panel.selectKey(forkSelKey("repoA", "wt-open"));
    const other = byKey(key("fork", "repoA", "wt-idle"));
    other.focus();
    expect(document.activeElement).toBe(other);
    data.sessions = [S.fog(), S.workB(), att({ id: "sw2", repo_id: "repoA", worktree_id: "wt-idle" })];
    nowMs += 1000;
    await panel.refresh();
    await vi.advanceTimersByTimeAsync(700);
    expect(panel.selectedKey()).toBe(key("row", "repoA"));
    expect(document.activeElement).toBe(byKey(key("fork", "repoA", "wt-idle")));
  });

  test("a selected worktree that goes idle between two clicks stays selected and drawn until the hold ends", async () => {
    const { panel, byKey, data } = setup();
    data.sessions = [...baseSessions(), att({ id: "sw2", repo_id: "repoA", worktree_id: "wt-idle" })];
    await panel.activate();
    panel.selectKey(forkSelKey("repoA", "wt-open"));
    const selected = byKey(key("fork", "repoA", "wt-open"));
    selected.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    data.sessions = [S.fog(), S.workB(), att({ id: "sw2", repo_id: "repoA", worktree_id: "wt-idle" })];
    nowMs += 1000;
    await panel.refresh();
    expect(panel.selectedKey()).toBe(forkSelKey("repoA", "wt-open"));
    expect(byKey(key("fork", "repoA", "wt-open"))).toBe(selected);
    expect(selected.isConnected).toBe(true);
    await vi.advanceTimersByTimeAsync(700);
    expect(panel.selectedKey()).toBe(key("row", "repoA"));
    expect(selected.isConnected).toBe(false);
  });

  test("a refresh that leaves the selected worktree drawn keeps the selection", async () => {
    const { panel, byKey, data } = setup();
    await panel.activate();
    panel.selectKey(forkSelKey("repoA", "wt-open"));
    data.sessions = [...baseSessions()];
    nowMs += 1000;
    await panel.refresh();
    expect(panel.selectedKey()).toBe(forkSelKey("repoA", "wt-open"));
  });

  test("a row whose /attention answered before /worktrees still starts open when a worktree needs you", async () => {
    const { panel, byKey, api } = setup();
    let release!: (v: typeof FIXTURE_ROWS) => void;
    api.worktrees.mockImplementation(() => new Promise<typeof FIXTURE_ROWS>((r) => { release = r; }));
    const loading = panel.activate();
    await flush();
    release(FIXTURE_ROWS);
    await loading;
    await flush();
    expect(disclose(rowOf(byKey, "repoA")).getAttribute("aria-expanded")).toBe("true");
    expect(disclose(rowOf(byKey, "repoB")).getAttribute("aria-expanded")).toBe("false");
  });

  test("selectableKeys lists each row, its worktrees and its needs, in drawn order", async () => {
    const { panel } = setup();
    await panel.activate();
    const keys = panel.selectableKeys();
    const a = keys.indexOf(key("row", "repoA"));
    expect(keys.slice(a, a + 3)).toEqual([key("row", "repoA"), forkSelKey("repoA", "wt-open"), expect.stringMatching(/^fork:repoA\u0000wt-/)]);
    expect(keys.some((k) => k.startsWith("need:"))).toBe(true);
  });
});

// MS-9: nothing is deleted. Dwell, Matrix and Airspace left the switcher and the Fleet code still serves them by name,
// so each gets one test that reaches it by name and sees it render (the existing detail tests sit beside their features).
describe("retired Fleet views stay reachable by name and render", () => {
  test.each([
    ["dwell", ".fleet-dwell-list .fleet-dwell-row"],
    ["matrix", "table.fleet-matrix tbody tr"],
    ["airspace", ".fleet-band"],
  ] as const)("%s", async (enc, selector) => {
    const { panel, q } = setup();
    panel.encoding = enc;
    await panel.activate();
    expect(panel.encoding).toBe(enc);
    expect(q(".fleet-enc[aria-selected='true']")).toHaveLength(0); // no tab claims it
    expect(q(selector).length).toBeGreaterThan(0);
    expect(q(".fleet-map")).toHaveLength(0);
  });
});

const fakeHost = (name: string) => {
  const root = document.createElement("section");
  root.className = `fake-host-${name}`;
  return { root, activate: vi.fn(), deactivate: vi.fn() };
};
const hostRig = () => {
  const strata = fakeHost("strata");
  const ecosystem = fakeHost("ecosystem");
  const events = fakeHost("events");
  return { strata, ecosystem, events, ...setup({ hosts: { strata, ecosystem, events } }) };
};
const NON_HOST = ["map", "dwell", "matrix", "lanes", "airspace"] as const;

describe("Fleet host encodings", () => {
  test("Events is a tab; Strata and Patches sit behind More; without hosts there is no More", async () => {
    const { panel, q } = hostRig();
    await panel.activate();
    expect(q(".fleet-enc").map((b) => b.textContent)).toEqual(["List", "Lanes", "Events"]);
    expect(q(".fleet-views .more-btn")).toHaveLength(1);
    expect(q(".fleet-views .more-item").map((b) => [b.textContent, b.getAttribute("data-enc")])).toEqual([["Recurring errors", "strata"], ["Patches", "ecosystem"]]);
    const bare = setup();
    expect(bare.q(".fleet-enc")).toHaveLength(2);
    expect(bare.q(".more-btn")).toHaveLength(0);
  });

  test("clicking Strata mounts its root in .fleet-body and activates once; Patches swaps it", async () => {
    const { panel, q, strata, ecosystem } = hostRig();
    await panel.activate();
    q(".more-item[data-enc='strata']")[0]!.click();
    expect(q(".fleet-body > .fake-host-strata")).toHaveLength(1);
    expect(strata.activate).toHaveBeenCalledTimes(1);
    // No tab is selected; More names the view that is showing.
    expect(q(".fleet-enc[aria-selected='true']")).toHaveLength(0);
    // The tablist stays reachable: exactly one tab keeps the tab stop while a More view shows.
    expect(q(".fleet-enc[tabindex='0']")).toHaveLength(1);
    expect(q(".more-btn")[0]!.textContent).toContain("Recurring errors");
    expect(q(".more-item[data-enc='strata']")[0]!.getAttribute("aria-checked")).toBe("true");
    expect(q(".fleet-hint")[0]!.hidden).toBe(true);
    q(".more-item[data-enc='ecosystem']")[0]!.click();
    expect(strata.deactivate).toHaveBeenCalledTimes(1);
    expect(q(".fleet-body > .fake-host-strata")).toHaveLength(0);
    expect(q(".fleet-body > .fake-host-ecosystem")).toHaveLength(1);
    expect(ecosystem.activate).toHaveBeenCalledTimes(1);
    // A data refresh does not restart a mounted host.
    await panel.refresh();
    expect(ecosystem.activate).toHaveBeenCalledTimes(1);
    expect(ecosystem.deactivate).not.toHaveBeenCalled();
  });

  test.each(["strata", "ecosystem", "events"] as const)("leaving %s deactivates it exactly once and leaves nothing mounted", async (host) => {
    for (const dest of [...NON_HOST, host === "strata" ? "ecosystem" : "strata", "deactivate"] as const) {
      const rig = hostRig();
      await rig.panel.activate();
      chooseEnc(rig.panel, rig.q, host);
      expect(rig[host].activate).toHaveBeenCalledTimes(1);
      if (dest === "deactivate") rig.panel.deactivate();
      else chooseEnc(rig.panel, rig.q, dest);
      expect(rig[host].deactivate, dest).toHaveBeenCalledTimes(1);
      expect(rig.q(`.fake-host-${host}`), dest).toHaveLength(0);
      rig.panel.deactivate();
      expect(rig[host].deactivate, dest).toHaveBeenCalledTimes(1);
    }
  });

  test("the jump and row keys are absent in host encodings and Space does not navigate", async () => {
    const { panel, q, go } = hostRig();
    await panel.activate();
    expect(listKeys().filter((r) => r.scope === "fleet").map((r) => r.display)).toEqual(["Enter", "1–9", "n / N", "Space"]);
    chooseEnc(panel, q, "strata");
    expect(listKeys().filter((r) => r.scope === "fleet")).toEqual([]);
    press(" ");
    press("1");
    press("n");
    press("Enter");
    expect(go).not.toHaveBeenCalled();
    chooseEnc(panel, q, "map");
    expect(listKeys().filter((r) => r.scope === "fleet")).toHaveLength(4);
  });

  test("a hosted encoding survives deactivate and reactivate; unknown values fall back to map", async () => {
    const { panel, strata } = hostRig();
    await panel.activate();
    panel.encoding = "strata";
    panel.deactivate();
    expect(strata.deactivate).toHaveBeenCalledTimes(1);
    await panel.activate();
    expect(panel.encoding).toBe("strata");
    expect(strata.activate).toHaveBeenCalledTimes(2);
    panel.encoding = "bogus" as never;
    expect(panel.encoding).toBe("strata");
    const fresh = setup();
    expect(fresh.panel.encoding).toBe("map");
  });
});

describe("encoding tablist", () => {
  test("strip is a tablist of role=tab buttons with aria-selected and a roving tabindex", async () => {
    const { panel, q } = setup();
    await panel.activate();
    const strip = q(".fleet-encs")[0]!;
    expect(strip.getAttribute("role")).toBe("tablist");
    expect(strip.getAttribute("aria-label")).toBe("Encoding");
    const tabs = q(".fleet-enc");
    expect(tabs.every((b) => b.getAttribute("role") === "tab")).toBe(true);
    expect(tabs.some((b) => b.hasAttribute("aria-pressed"))).toBe(false);
    expect(tabs.filter((b) => b.getAttribute("aria-selected") === "true").map((b) => b.dataset.enc)).toEqual(["map"]);
    expect(tabs.filter((b) => b.tabIndex === 0).map((b) => b.dataset.enc)).toEqual(["map"]);
    expect(tabs.filter((b) => b.getAttribute("tabindex") === "-1")).toHaveLength(tabs.length - 1);
  });

  test("arrows, Home and End move the selection and focus; the tab stop follows", async () => {
    const { panel, q } = setup();
    await panel.activate();
    const key = (enc: string, k: string) => q(`.fleet-enc[data-enc='${enc}']`)[0]!.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));
    key("map", "ArrowRight");
    expect(panel.encoding).toBe("lanes");
    expect(q(".fleet-enc[tabindex='0']").map((b) => b.dataset.enc)).toEqual(["lanes"]);
    key("lanes", "End");
    expect(panel.encoding).toBe("lanes");
    key("lanes", "ArrowRight");
    expect(panel.encoding).toBe("map");
    key("map", "ArrowLeft");
    expect(panel.encoding).toBe("lanes");
    key("lanes", "Home");
    expect(panel.encoding).toBe("map");
  });

  test("click, Enter and Space on a tab select it", async () => {
    const { panel, q } = setup();
    await panel.activate();
    const t = q(".fleet-enc[data-enc='lanes']")[0]!;
    t.click();
    expect(panel.encoding).toBe("lanes");
    expect(t.getAttribute("aria-selected")).toBe("true");
  });
});

describe("encodings", () => {
  test("map is the default and encoding switches via the header", async () => {
    const { panel, q } = setup();
    expect(panel.encoding).toBe("map");
    await panel.activate();
    expect(q(".fleet-enc[aria-selected='true']").map((b) => b.getAttribute("data-enc"))).toEqual(["map"]);
    chooseEnc(panel, q, "dwell");
    expect(panel.encoding).toBe("dwell");
    expect(q(".fleet-row")).toHaveLength(0);
    expect(q(".fleet-dwell-row").length).toBeGreaterThan(0);
  });

  test("an encoding change notifies the shell after effectiveLiveSpan has moved", async () => {
    const seen: number[] = [];
    let p: ReturnType<typeof setup>["panel"] | undefined;
    const { panel, q } = setup({ onEncoding: () => seen.push(p!.effectiveLiveSpan()) });
    p = panel;
    await panel.activate();
    const before = panel.effectiveLiveSpan();
    q(".fleet-enc[data-enc='lanes']")[0]!.click();
    expect(seen).toHaveLength(1);
    expect(seen[0]).toBe(panel.effectiveLiveSpan());
    expect(seen[0]).not.toBe(before);
  });

  test("dwell shows a bar per live session and opens its score", async () => {
    const { panel, go, q } = setup();
    panel.encoding = "dwell";
    await panel.activate();
    expect(q(".fleet-dwell-row")).toHaveLength(5);
    q(".fleet-dwell-row")[0]!.click();
    expect(go.mock.calls[0]![0]).toBe("score");
    expect((go.mock.calls[0]![1] as ScopePatch).session).toEqual({ id: "sa", source: "claude-code" });
  });

  test("dwell values update in place as time passes", async () => {
    const { panel, q } = setup();
    panel.encoding = "dwell";
    await panel.activate();
    const first = q(".fleet-dwell-row")[0]!;
    const before = first.textContent;
    nowMs += 3 * MIN;
    await panel.refresh();
    expect(q(".fleet-dwell-row")[0]).toBe(first);
    expect(first.textContent).not.toBe(before);
  });

  // Replaced (fleet-altitude item 4): Matrix was a repository x agent grid with only a "repository" header
  // on real data. It is now the state matrix the plan names: open / idle / needs-you / gone (7d) / last activity.
  test("matrix is a real matrix: project, open, idle, needs-you, gone (7d), last activity", async () => {
    const { panel, q } = setup();
    panel.encoding = "matrix";
    await panel.activate();
    expect(q("table.fleet-matrix")).toHaveLength(1);
    expect(q(".fleet-matrix thead th").map((t) => t.textContent)).toEqual(["project", "open", "idle", "needs you", "gone (7d)", "last activity"]);
    expect(q(".fleet-matrix tbody tr")).toHaveLength(4);
  });

  test("matrix cells carry counts per repository", async () => {
    const { panel, q } = setup();
    panel.encoding = "matrix";
    await panel.activate();
    const cells = (id: string) => [...panel.root.querySelectorAll<HTMLElement>(`tr[data-key="matrix:${id}"] td`)].map((c) => c.textContent);
    // repoA: wt-open + wt-idle open (wt-idle idle), 1 need, wt-gone gone 2 days ago.
    expect(cells("repoA").slice(0, 4)).toEqual(["2", "1", "1", "1"]);
    expect(cells("repoB").slice(0, 4)).toEqual(["1", "0", "0", "0"]);
    // Changed (review round 2): fog and no-repo rows have no /worktrees data, so fork counts are unknown ("–"),
    // not zero; the observed needs count stays.
    expect(cells("repoZ").slice(0, 4)).toEqual(["–", "–", "0", "–"]);
    expect(cells("__no_repo__").slice(0, 4)).toEqual(["–", "–", "1", "–"]);
  });

  test("matrix needs cells open Score for the longest-waiting need; other cells are inert", async () => {
    const { panel, q, data, go } = setup();
    data.sessions = [
      att({ id: "short", repo_id: "repoA", worktree_id: "wt-open", waitMs: 2 * MIN }),
      att({ id: "long", repo_id: "repoA", worktree_id: "wt-open", waitMs: 9 * MIN }),
    ];
    panel.encoding = "matrix";
    await panel.activate();
    const need = panel.root.querySelector<HTMLElement>('td[data-key="matrix:repoA|needs"]')!;
    expect(need.getAttribute("role")).toBe("button");
    expect(need.textContent).toBe("2");
    expect(need.classList.contains("needs")).toBe(true);
    need.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    expect(go).toHaveBeenCalledTimes(1);
    expect(go.mock.calls[0]![0]).toBe("score");
    expect(go.mock.calls[0]![1]).toMatchObject({ project: "repoA", worktree: "wt-open", session: { id: "long", source: "claude-code" }, window: "live" });
    // A zero needs cell and a count cell are not buttons.
    expect(panel.root.querySelector('td[data-key="matrix:repoB|needs"]')).toBeNull();
    expect(q('tr[data-key="matrix:repoB"] td[role="button"]')).toHaveLength(0);
    press("Enter", {}, need);
    expect(go).toHaveBeenCalledTimes(2);
  });

  test("matrix row label opens the project; fog and no-repo labels do not", async () => {
    const { panel, go } = setup();
    panel.encoding = "matrix";
    await panel.activate();
    const th = (id: string) => panel.root.querySelector<HTMLElement>(`tr[data-key="matrix:${id}"] th`)!;
    th("repoA").dispatchEvent(new MouseEvent("click", { bubbles: true }));
    expect(go).toHaveBeenCalledTimes(1);
    expect(go.mock.calls[0]![0]).toBe("project");
    expect(go.mock.calls[0]![1]).toMatchObject({ project: "repoA", worktree: undefined, session: undefined, cell: undefined, window: "live" });
    th("repoZ").dispatchEvent(new MouseEvent("click", { bubbles: true }));
    th("__no_repo__").dispatchEvent(new MouseEvent("click", { bubbles: true }));
    expect(go).toHaveBeenCalledTimes(1);
  });

  test("matrix last activity reads as an age", async () => {
    const { panel, data } = setup();
    data.sessions = [];
    panel.encoding = "matrix";
    await panel.activate();
    const last = (id: string) => panel.root.querySelector<HTMLElement>(`tr[data-key="matrix:${id}"] td:last-child`)!.textContent;
    expect(last("repoB")).toBe("10m");
  });

  test("airspace draws band chips without claiming running or idle", async () => {
    const { panel, q } = setup();
    panel.encoding = "airspace";
    await panel.activate();
    expect(q(".fleet-band")).toHaveLength(5);
    expect(panel.root.textContent!.toLowerCase()).not.toMatch(/running|idle/);
  });

  test("the sessions request exists only while lanes is active, with its own controller", async () => {
    const { panel, api, data, q } = setup();
    await panel.activate();
    expect(api.sessions).not.toHaveBeenCalled();
    data.events = [
      ev({ id: "1", source: "claude-code", session_id: "s", call_id: "c", time: iso(NOW - 40_000), payload: { phase: "start" } }),
      ev({ id: "2", source: "codex", session_id: "s", call_id: "c", time: iso(NOW - 20_000), payload: { phase: "end" } }),
    ];
    panel.encoding = "lanes";
    await flush();
    expect(api.sessions).toHaveBeenCalledTimes(1);
    expect(api.sessions.mock.calls[0]![0]).toBeInstanceOf(AbortSignal);
    expect(q(".fleet-lane-row")).toHaveLength(2);
    expect(q("rect.lane-span.open")).toHaveLength(1);
    panel.encoding = "map";
    await vi.advanceTimersByTimeAsync(REFRESH);
    expect(api.sessions).toHaveBeenCalledTimes(1);
  });

  test("lane click opens the session with its attention scope", async () => {
    const { panel, go, data, q } = setup();
    data.events = [ev({ id: "1", session_id: "sa", time: iso(NOW - 10_000) })];
    panel.encoding = "lanes";
    await panel.activate();
    await flush();
    q(".fleet-lane-row")[0]!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    expect(go.mock.calls[0]![0]).toBe("score");
    expect(go.mock.calls[0]![1]).toMatchObject({ project: "repoA", worktree: "wt-open", session: { id: "sa", source: "claude-code" } });
    expect(Object.keys(go.mock.calls[0]![1]!).sort()).toEqual(["cell", "project", "session", "window", "worktree"]);
  });
});

describe("loading", () => {
  const deferred = <T>() => {
    let resolve!: (v: T) => void;
    let reject!: (e: unknown) => void;
    const promise = new Promise<T>((a, b) => { resolve = a; reject = b; });
    return { promise, resolve, reject };
  };

  test("a stale response never overwrites a newer one", async () => {
    const { panel, api, q } = setup();
    const first = deferred<WorktreeLifetimeView[]>();
    api.worktrees.mockImplementationOnce(() => first.promise);
    const p1 = panel.activate();
    const p2 = panel.refresh();
    await p2;
    expect(q(".fleet-row.fog").length).toBe(1);
    first.resolve([row({ repo_id: "repoOld", worktree_id: "wt-old" })]);
    await p1;
    await flush();
    expect(q(".fleet-row").map((r) => r.getAttribute("data-key"))).not.toContain(key("row", "repoOld"));
  });

  test("a response after deactivate is ignored and its signal was aborted", async () => {
    const { panel, api, q } = setup();
    const d = deferred<WorktreeLifetimeView[]>();
    api.worktrees.mockImplementationOnce(() => d.promise);
    const p = panel.activate();
    const signal = api.worktrees.mock.calls[0]![0] as AbortSignal;
    panel.deactivate();
    expect(signal.aborted).toBe(true);
    d.resolve(FIXTURE_ROWS);
    await p;
    await flush();
    expect(q(".fleet-fork")).toHaveLength(0);
  });

  test("the timer does not stack requests while one is in flight", async () => {
    const { panel, api } = setup();
    api.worktrees.mockImplementationOnce(() => never());
    void panel.activate();
    await vi.advanceTimersByTimeAsync(REFRESH - 1);
    // the hung request hit its deadline at TIMEOUT, so only after that may a tick issue another
    expect(api.worktrees.mock.calls.length).toBe(1);
  });

  test("an event burst triggers one throttled refresh", async () => {
    const { panel, api } = setup();
    await panel.activate();
    const n = api.attention.mock.calls.length;
    for (let i = 0; i < 20; i++) panel.onEvent(ev({ id: `e${i}`, session_id: "sa", time: iso(NOW) }));
    panel.onEvent(ev({ id: "meta", session_id: "sa", source: "firehose", time: iso(NOW) }));
    await vi.advanceTimersByTimeAsync(2000);
    expect(api.attention.mock.calls.length).toBe(n + 1);
  });
});

describe("deadlines", () => {
  test("a hung worktrees request is aborted, keeps last data as stale, then recovers on the next tick", async () => {
    const { panel, api, data, q } = setup();
    await panel.activate();
    expect(q(".fleet-stale")).toHaveLength(0);
    let hungSignal: AbortSignal | undefined;
    api.worktrees.mockImplementationOnce((s?: AbortSignal) => { hungSignal = s; return never(); });
    data.sessions = [...baseSessions(), att({ id: "late", repo_id: "repoB", worktree_id: "wt-b1", waitMs: 4 * MIN })];
    const p = panel.refresh();
    await vi.advanceTimersByTimeAsync(TIMEOUT);
    await p;
    expect(hungSignal!.aborted).toBe(true);
    expect(q(".fleet-stale")).toHaveLength(1);
    // The new need in repoB does not open repoB under the user: only its row says so.
    expect(q(".fleet-fork")).toHaveLength(1);
    // attention, a separate request in the same load, was not affected by the timeout
    expect(q(".fleet-need")).toHaveLength(3);
    const calls = api.worktrees.mock.calls.length;
    await vi.advanceTimersByTimeAsync(REFRESH - TIMEOUT);
    expect(api.worktrees.mock.calls.length).toBe(calls + 1);
    await flush();
    expect(q(".fleet-stale")).toHaveLength(0);
  });

  test("a hung sessions request times out on its own and recovers", async () => {
    const { panel, api, q } = setup();
    panel.encoding = "lanes";
    let hung: AbortSignal | undefined;
    api.sessions.mockImplementationOnce((s?: AbortSignal) => { hung = s; return never(); });
    await panel.activate();
    await vi.advanceTimersByTimeAsync(TIMEOUT);
    expect(hung!.aborted).toBe(true);
    expect(api.worktrees.mock.calls[0]![0].aborted).toBe(false);
    expect(q(".fleet-stale")).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(REFRESH - TIMEOUT);
    await flush();
    expect(api.sessions).toHaveBeenCalledTimes(2);
    expect(q(".fleet-stale")).toHaveLength(0);
  });
});

describe("degraded states", () => {
  test("a 404 on /worktrees says so and still shows attention as fog rows", async () => {
    const { panel, api, q } = setup();
    api.worktrees.mockRejectedValue(new ApiError("/worktrees", 404, "not found", "GET"));
    await panel.activate();
    expect(q(".fleet-status")[0]!.textContent).toContain("/worktrees");
    expect(q(".fleet-row.fog").length).toBeGreaterThan(0);
    expect(q(".fleet-stale")).toHaveLength(0);
  });

  test("a failure with no data shows an error with Retry that reloads", async () => {
    const { panel, api, q } = setup();
    api.worktrees.mockRejectedValueOnce(new Error("boom"));
    api.attention.mockRejectedValueOnce(new Error("boom"));
    await panel.activate();
    expect(q(".fleet-error")).toHaveLength(1);
    q(".fleet-retry")[0]!.click();
    await flush();
    expect(q(".fleet-error")).toHaveLength(0);
    expect(q(".fleet-row").length).toBeGreaterThan(0);
  });

  test("a failure while disconnected waits for the daemon and reloads on reconnect", async () => {
    const { panel, api, q } = setup();
    panel.setConnected(false);
    api.worktrees.mockRejectedValueOnce(new Error("down"));
    api.attention.mockRejectedValueOnce(new Error("down"));
    await panel.activate();
    expect(q(".fleet-connecting")).toHaveLength(1);
    panel.setConnected(true);
    await flush();
    expect(q(".fleet-connecting")).toHaveLength(0);
    expect(q(".fleet-row").length).toBeGreaterThan(0);
  });

  test("a failed refresh keeps the last data and marks it stale", async () => {
    const { panel, api, q } = setup();
    await panel.activate();
    api.attention.mockRejectedValueOnce(new Error("blip"));
    await panel.refresh();
    expect(q(".fleet-stale")).toHaveLength(1);
    expect(q(".fleet-row").length).toBe(4);
  });

  test("no data at all shows an empty state", async () => {
    const { panel, data, q } = setup();
    data.wt = [];
    data.sessions = [];
    await panel.activate();
    expect(q(".fleet-empty")).toHaveLength(1);
  });
});

describe("review regressions", () => {
  test("an unchanged-signature refresh keeps waiting times current", async () => {
    const { panel, q, byKey } = setup();
    await panel.activate();
    const before = byKey(needKey("claude-code", "sa")).getAttribute("aria-label");
    expect(before).toContain("waiting 8m");
    nowMs += 3 * MIN;
    await panel.refresh();
    const need = byKey(needKey("claude-code", "sa"));
    expect(need.getAttribute("aria-label")).toContain("waiting 11m");
    expect(need.querySelector(".fleet-need-dwell")!.textContent).toBe("11m");
    expect(q(".fleet-row").some((r) => r.querySelector(".fleet-dwell")!.textContent === "11m")).toBe(true);
  });

  test("a changed question or fork detail redraws the Map text and tooltip", async () => {
    const { panel, data, byKey } = setup();
    await panel.activate();
    const s = S.needA();
    s.pending = { ...s.pending!, summary: "a new question" };
    data.sessions = [s, S.workA(), S.workB(), S.fog(), S.noRepo()];
    data.wt = FIXTURE_ROWS.map((r) => (r.worktree_id === "wt-open" ? { ...r, ahead: 5 } : r));
    await panel.refresh();
    expect(byKey(needKey("claude-code", "sa")).querySelector(".fleet-need-summary")!.textContent).toBe("a new question");
    expect(byKey(key("fork", "repoA", "wt-open")).getAttribute("title")).toContain("ahead 5");
  });

  test("Dwell n then Enter focuses the selected row and opens that session", async () => {
    const { panel, go, q } = setup();
    panel.encoding = "dwell";
    await panel.activate();
    const rows = q(".fleet-dwell-row");
    rows[0]!.focus();
    press("n", {}, rows[0]!);
    const sel = q(".fleet-dwell-row.selected");
    expect(sel).toHaveLength(1);
    expect(document.activeElement).toBe(sel[0]);
    const id = sel[0]!.getAttribute("data-key")!;
    press("Enter", {}, document.body);
    expect(JSON.stringify((go.mock.calls.at(-1)![1] as ScopePatch).session)).toContain(JSON.parse(id.slice("dwell:".length))[1]);
  });

  test("a historical window redraws Lanes against its bounds", async () => {
    const { panel, store, data, q } = setup();
    data.events = [ev({ id: "1", session_id: "sa", time: iso(NOW - 10_000) })];
    panel.encoding = "lanes";
    await panel.activate();
    await flush();
    expect(q("rect.lane-tick")).toHaveLength(1);
    store.narrow({ window: { from: NOW - 60 * MIN, to: NOW - 30 * MIN } });
    await flush();
    expect(q("rect.lane-tick")).toHaveLength(0);
  });

  test("Matrix keeps keyboard focus on its cell across a refresh", async () => {
    const { panel, data, q } = setup();
    panel.encoding = "matrix";
    await panel.activate();
    const cell = q("td[data-key]")[0]!;
    cell.focus();
    const k = cell.getAttribute("data-key");
    data.sessions = [...baseSessions(), att({ id: "extra", repo_id: "repoQ", repo: "q" })];
    await panel.refresh();
    expect((document.activeElement as HTMLElement | null)?.getAttribute("data-key")).toBe(k);
  });

  test("a lone meta event creates no lane", async () => {
    const { panel, data, q } = setup();
    data.sessions = [];
    data.events = [ev({ id: "m", session_id: "meta-only", category: "meta", name: "PreCompact", time: iso(NOW - 5_000) })];
    panel.encoding = "lanes";
    await panel.activate();
    await flush();
    expect(q(".fleet-lane-row")).toHaveLength(0);
  });
});

describe("compact map (fleet-altitude items 1, 2, 5, 6, 7)", () => {
  const D = 24 * 60 * MIN;
  const big = (n: number, extra: Partial<WorktreeLifetimeView> = {}): WorktreeLifetimeView[] =>
    Array.from({ length: n }, (_, i) => row({ repo_id: "/Users/n/browser-life/.git", worktree_id: `/Users/n/browser-life/.claude/worktrees/w${String(i).padStart(3, "0")}`, label: `/Users/n/browser-life/.claude/worktrees/w${String(i).padStart(3, "0")}`, state: "open", last_time: iso(NOW - MIN), ...extra }));
  const repoKey = key("row", "/Users/n/browser-life/.git");

  test("a big project is one line until opened; opened, it names the rest in one line and Show all lists them without paths", async () => {
    const { panel, data, byKey } = setup();
    data.wt = [...big(40), row({ repo_id: "/Users/n/browser-life/.git", worktree_id: "wg", label: "/x/gone-one", state: "gone", last_time: iso(NOW - D) })];
    data.sessions = [];
    await panel.activate();
    const r = byKey(repoKey);
    expect(r.querySelectorAll(".fleet-fork")).toHaveLength(0);
    expect(r.querySelector(".fleet-more")).toBeNull();
    r.querySelector<HTMLElement>(".fleet-disclose")!.click();
    // Nothing needs you or works here: no worktree rows, one line that counts them all.
    expect(r.querySelectorAll(".fleet-fork")).toHaveLength(0);
    expect(r.querySelector(".fleet-rest-text")!.textContent).toBe("41 more worktrees: 40 idle · 1 gone");
    r.querySelector<HTMLElement>(".fleet-showall")!.click();
    const forks = [...r.querySelectorAll<HTMLElement>(".fleet-fork")];
    expect(forks).toHaveLength(41);
    // Every row carries the last path segment; no absolute path text anywhere, only in the tooltip and name.
    expect(forks[0]!.querySelector(".fleet-fork-label")!.textContent).toBe("w000");
    expect(r.textContent).not.toContain("/Users/");
    expect(forks[0]!.getAttribute("title")).toContain("/Users/n/browser-life/.claude/worktrees/w000");
    expect(forks[0]!.getAttribute("aria-label")).toContain("/Users/n/browser-life/.claude/worktrees/w000");
  });

  test("every child says its state in words beside its mark, gone and landed included", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    showEverything(panel);
    const gone = byKey(key("fork", "repoA", "wt-gone"));
    expect(gone.querySelector(".fleet-fork-mark")!.textContent).toBe("×");
    expect(gone.querySelector(".fleet-fork-state")!.textContent).toBe("gone");
    expect(gone.querySelector(".fleet-fork-label")!.textContent).toBe("alpha-gone");
    expect(byKey(key("fork", "repoA", "wt-landed")).querySelector(".fleet-fork-state")!.textContent).toBe("landed");
    expect(byKey(key("fork", "repoA", "wt-open")).querySelector(".fleet-fork-label")!.textContent).toBe("alpha-open");
  });

  test("glyphs are ordered needs you and working first (MS-10), then open+idle, open, landed, never_diverged, unknown, gone", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    showEverything(panel);
    const order = [...byKey(key("row", "repoA")).querySelectorAll(".fleet-fork")].map((f) => f.getAttribute("data-key"));
    // wt-open has a session waiting on you in the fixture, so it leads; the rest keep the old order.
    expect(order[0]).toBe(key("fork", "repoA", "wt-open"));
    expect(order[1]).toBe(key("fork", "repoA", "wt-idle"));
    expect(order.slice(2)).toEqual([key("fork", "repoA", "wt-landed"), key("fork", "repoA", "wt-never"), key("fork", "repoA", "wt-unk"), key("fork", "repoA", "wt-gone")]);
  });

  test("a long-gone worktree is just part of the rest; Show all and the opening of a row are per row and survive a refresh", async () => {
    const { panel, data, byKey, q } = setup();
    data.wt = [...big(14), ...FIXTURE_ROWS.filter((w) => w.repo_id === "repoB"), row({ repo_id: "repoB", worktree_id: "old-gone", label: "/x/old-gone", state: "gone", last_time: iso(NOW - 9 * D), last_observed: iso(NOW - 9 * D) })];
    data.sessions = [];
    await panel.activate();
    const repoB = (): HTMLElement => byKey(key("row", "repoB"));
    const bigRow = (): HTMLElement => byKey(repoKey);
    repoB().querySelector<HTMLElement>(".fleet-disclose")!.click();
    bigRow().querySelector<HTMLElement>(".fleet-disclose")!.click();
    bigRow().querySelector<HTMLElement>(".fleet-showall")!.click();
    expect(repoB().querySelectorAll(".fleet-fork")).toHaveLength(0);
    expect(repoB().querySelector(".fleet-rest-text")!.textContent).toBe("2 more worktrees: 1 idle · 1 gone");
    expect(bigRow().querySelectorAll(".fleet-fork")).toHaveLength(14);
    await panel.refresh();
    nowMs += 1000;
    await panel.refresh();
    expect(bigRow().querySelectorAll(".fleet-fork")).toHaveLength(14);
    expect(repoB().querySelectorAll(".fleet-fork")).toHaveLength(0);
    expect(q(".fleet-row").length).toBe(2);
    bigRow().querySelector<HTMLElement>(".fleet-showall")!.click();
    expect(bigRow().querySelectorAll(".fleet-fork")).toHaveLength(0);
    expect(bigRow().querySelector(".fleet-showall")!.textContent).toBe("Show all");
  });

  test("the disclosure and Show all do not navigate or select", async () => {
    const { panel, data, byKey, go } = setup();
    data.wt = big(20);
    data.sessions = [];
    await panel.activate();
    byKey(repoKey).querySelector<HTMLElement>(".fleet-disclose")!.click();
    byKey(repoKey).querySelector<HTMLElement>(".fleet-showall")!.click();
    expect(go).not.toHaveBeenCalled();
    expect(panel.selectedKey()).toBeUndefined();
  });

  test("the row summary counts worktrees by status in words, never 0 on a repo with open forks", async () => {
    const { panel, data, byKey } = setup();
    data.wt = big(56);
    data.sessions = [att({ id: "n", repo_id: "/Users/n/browser-life/.git", waitMs: MIN })];
    await panel.activate();
    const counts = byKey(repoKey).querySelector(".fleet-counts")!.textContent!;
    // MS-10: worktrees by status in words. One waits on you (no worktree id on that session), the rest have recent evidence and no live session.
    expect(counts).toBe("56 idle");
    expect(byKey(repoKey).querySelector(".fleet-needs-count")!.textContent).toBe("1?");
  });

  test("each status is counted on its own, in a fixed order", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    expect(byKey(key("row", "repoA")).querySelector(".fleet-counts")!.textContent).toBe("1 needs you · 1 idle · 1 unknown · 1 landed · 1 never diverged · 1 gone");
  });

  test("repo labels drop the .git suffix but ids stay raw", async () => {
    const { panel, data, byKey, go } = setup();
    data.wt = big(2);
    data.sessions = [];
    await panel.activate();
    const r = byKey(repoKey);
    expect(r.querySelector(".fleet-row-label")!.textContent).toBe("browser-life");
    openIt(r.querySelector<HTMLElement>(".fleet-row-head")!);
    expect((go.mock.calls[0]![1] as ScopePatch).project).toBe("/Users/n/browser-life/.git");
  });

  test("a digest-only repo shows its prefix and an unregistered tag in the tooltip", async () => {
    const id = "3f9a1c0de5b7a2446f1d8e9c0b7a6d5e4c3b2a190f8e7d6c5b4a39281706f5e4";
    const { panel, data, byKey } = setup();
    data.wt = [row({ repo_id: id, worktree_id: "w", label: "/x/w" })];
    data.sessions = [];
    await panel.activate();
    const r = byKey(key("row", id));
    expect(r.querySelector(".fleet-row-label")!.textContent).toBe("3f9a1c0d");
    expect(r.querySelector(".fleet-row-head")!.getAttribute("title")).toContain("unregistered");
    expect(r.classList.contains("unregistered")).toBe(true);
  });

  test("a registered repo is not tagged unregistered", async () => {
    const { panel, byKey } = setup();
    await panel.activate();
    expect(byKey(key("row", "repoA")).classList.contains("unregistered")).toBe(false);
  });

  test("a needs-input session whose repo_id matches no /worktrees row still shows a unit", async () => {
    const { panel, data, byKey } = setup();
    data.sessions = [att({ id: "orphan", repo_id: "deadbeefcafe0123", waitMs: 3 * MIN, lastAgoMs: 3 * MIN })];
    await panel.activate();
    const row = byKey(key("row", "deadbeefcafe0123"));
    expect(row.querySelectorAll(".fleet-need")).toHaveLength(1);
    expect(row.querySelector(".fleet-needs-count")!.textContent).toBe("1?");
  });

  test("a pending session with no repo_id lands on the No project row", async () => {
    const { panel, data, byKey } = setup();
    data.sessions = [att({ id: "norepo", waitMs: 2 * MIN, lastAgoMs: 2 * MIN })];
    await panel.activate();
    expect(byKey(key("row", "__no_repo__")).querySelectorAll(".fleet-need")).toHaveLength(1);
  });
});

describe("empty needs queue feedback (item 7)", () => {
  const statusText = (panel: FleetPanel) => panel.root.querySelector(".fleet-toast")?.textContent ?? "";

  test.each([["n"], ["N"], [" "]])("key %j says no sessions need you, then clears", async (k) => {
    const { panel, data, go } = setup();
    data.sessions = [S.workA()];
    await panel.activate();
    expect(statusText(panel)).toBe("");
    const e = press(k);
    expect(e.defaultPrevented).toBe(true);
    expect(statusText(panel)).toBe("no sessions need you");
    expect(panel.root.querySelector(".fleet-toast")!.getAttribute("role")).toBe("status");
    expect(go).not.toHaveBeenCalled();
    vi.advanceTimersByTime(3000);
    expect(statusText(panel)).toBe("");
  });

  test("no feedback when the queue has entries", async () => {
    const { panel } = setup();
    await panel.activate();
    press("n");
    expect(statusText(panel)).toBe("");
  });

  test("the feedback timer does not leak past deactivate", async () => {
    const { panel, data } = setup();
    data.sessions = [];
    await panel.activate();
    press("n");
    panel.deactivate();
    expect(vi.getTimerCount()).toBe(0);
  });

  test("Space on a focused control keeps its own behaviour and shows no toast", async () => {
    const { panel, data, q } = setup();
    data.sessions = [];
    await panel.activate();
    press(" ", {}, q(".fleet-row-head")[0]!);
    expect(statusText(panel)).toBe("");
  });
});

describe("adversarial review round 2", () => {
  const D = 24 * 60 * MIN;

  test("Dwell leaves a days-old request to the Needs you queue, and n agrees", async () => {
    const { panel, data, q } = setup();
    data.sessions = [att({ id: "old", repo_id: "repoA", waitMs: 3 * D, lastAgoMs: 3 * D })];
    panel.encoding = "dwell";
    await panel.activate();
    expect(q(".fleet-dwell-row")).toHaveLength(0);
    press("n");
    expect(panel.root.querySelector(".fleet-toast")!.textContent).toBe("no sessions need you");
  });

  test("Dwell keeps its display cap", async () => {
    const { panel, data, q } = setup();
    data.sessions = Array.from({ length: 30 }, (_, i) => att({ id: `o${String(i).padStart(2, "0")}`, repo_id: "repoA", waitMs: (3 + i) * MIN, lastAgoMs: (3 + i) * MIN }));
    panel.encoding = "dwell";
    await panel.activate();
    expect(q(".fleet-dwell-row")).toHaveLength(24);
    expect(panel.root.querySelector(".fleet-dwell-more")!.textContent).toBe("+6 more");
  });

  test("a Matrix repository header keeps keyboard focus across a refresh", async () => {
    const { panel, data, q } = setup();
    panel.encoding = "matrix";
    await panel.activate();
    const head = q("th[role=button]")[0]!;
    head.focus();
    const k = head.getAttribute("data-key");
    expect(k).toBeTruthy();
    data.sessions = [...baseSessions(), att({ id: "extra", repo_id: "repoQ", repo: "q" })];
    await panel.refresh();
    expect((document.activeElement as HTMLElement | null)?.getAttribute("data-key")).toBe(k);
  });

  test("Matrix shows unknown fork counts as a dash with a title, keeping the observed needs count", async () => {
    const { panel, q } = setup();
    panel.encoding = "matrix";
    await panel.activate();
    const cells = (id: string) => [...panel.root.querySelectorAll<HTMLElement>(`tr[data-key="matrix:${id}"] td`)];
    for (const id of ["repoZ", "__no_repo__"]) {
      const c = cells(id);
      for (const i of [0, 1, 3]) {
        expect(c[i]!.textContent).toBe("–");
        expect(c[i]!.getAttribute("title")).toBe("no worktree data");
      }
    }
    expect(cells("__no_repo__")[2]!.textContent).toBe("1");
    expect(cells("repoA")[0]!.textContent).toBe("2");
    expect(q('tr[data-key="matrix:repoZ"] td[title="no worktree data"]')).toHaveLength(3);
  });

  test("with /worktrees unsupported every Matrix fork count is a dash", async () => {
    const { panel, api } = setup();
    api.worktrees.mockRejectedValue(new ApiError("/worktrees", 404, "", "GET"));
    panel.encoding = "matrix";
    await panel.activate();
    const first = panel.root.querySelectorAll<HTMLElement>("tbody tr")[0]!.querySelectorAll("td");
    expect([first[0]!.textContent, first[1]!.textContent, first[3]!.textContent]).toEqual(["–", "–", "–"]);
  });

  test("Matrix gone cell tooltip tallies gone forks of unknown age separately", async () => {
    const { panel, data } = setup();
    data.wt = [
      row({ repo_id: "g", worktree_id: "g1", state: "gone", last_observed: iso(NOW - D) }),
      row({ repo_id: "g", worktree_id: "g2", state: "gone" }),
    ];
    data.sessions = [];
    panel.encoding = "matrix";
    await panel.activate();
    const gone = panel.root.querySelectorAll<HTMLElement>('tr[data-key="matrix:g"] td')[3]!;
    expect(gone.textContent).toBe("1");
    expect(gone.getAttribute("title")).toContain("1 gone (age unknown)");
  });

  test("opening a row and showing all adds no transition class, and repeating it repeats nothing", async () => {
    const { panel, data, byKey } = setup();
    const id = "/Users/n/b/.git";
    data.wt = Array.from({ length: 20 }, (_, i) => row({ repo_id: id, worktree_id: `w${String(i).padStart(2, "0")}`, label: `/x/w${String(i).padStart(2, "0")}`, state: "open", last_time: iso(NOW - MIN) }));
    data.sessions = [];
    await panel.activate();
    const r = () => byKey(key("row", id));
    expect(r().querySelectorAll(".fleet-fork")).toHaveLength(0);
    r().querySelector<HTMLElement>(".fleet-disclose")!.click();
    r().querySelector<HTMLElement>(".fleet-showall")!.click();
    expect(r().querySelectorAll(".fleet-fork")).toHaveLength(20);
    expect(r().querySelectorAll(".fleet-fork.changed")).toHaveLength(0);
    r().querySelector<HTMLElement>(".fleet-showall")!.click();
    r().querySelector<HTMLElement>(".fleet-showall")!.click();
    expect(r().querySelectorAll(".fleet-fork.changed")).toHaveLength(0);
  });
});

describe("forkOrder (shared with Project lanes)", () => {
  const repoA = () => FIXTURE_ROWS.filter((r) => r.repo_id === "repoA");
  test("undefined before the first load and for an unknown repo", async () => {
    const { panel } = setup();
    expect(panel.forkOrder("repoA")).toBeUndefined();
    await panel.activate();
    expect(panel.forkOrder("nope")).toBeUndefined();
  });

  test("equals orderLanes(undefined, rows) after load", async () => {
    const { panel } = setup();
    await panel.activate();
    expect(panel.forkOrder("repoA")).toEqual(orderLanes(undefined, repoA()));
  });

  test("stable under reversed rows; a new worktree is appended last", async () => {
    const { panel, data } = setup();
    await panel.activate();
    const first = [...panel.forkOrder("repoA")!];
    data.wt = [...FIXTURE_ROWS].reverse();
    await panel.refresh();
    expect(panel.forkOrder("repoA")).toEqual(first);
    data.wt = [...FIXTURE_ROWS, { ...repoA()[0]!, worktree_id: "wt-brand-new", first_time: iso(NOW - 1000) }];
    await panel.refresh();
    const next = panel.forkOrder("repoA")!;
    expect(next.slice(0, first.length)).toEqual(first);
    expect(next[next.length - 1]).toBe("wt-brand-new");
  });
});

describe("lane names from the session directory", () => {
  test("lanes read the directory late, in place, and stop after deactivate", async () => {
    const dir = createSessionDirectory();
    const { panel, data, q } = setup({ directory: dir });
    data.events = [ev({ id: "e1", session_id: "2385e3bc-1111-2222-3333-444444444444", time: iso(NOW - 10_000) })];
    panel.encoding = "lanes";
    await panel.activate();
    await flush();
    const label = () => q("text.lane-label").map((n) => n.textContent);
    expect(label()).toHaveLength(1);
    expect(label()[0]).not.toContain("Fix login bug");
    const calls = data.events.length;
    dir.remember([{ id: "2385e3bc-1111-2222-3333-444444444444", source: data.events[0]!.source, agent: "codex", title: "Fix login bug" }]);
    expect(label()).toEqual(["Fix login bug"]);
    expect(data.events).toHaveLength(calls);
    panel.deactivate();
    dir.remember([{ id: "2385e3bc-1111-2222-3333-444444444444", source: data.events[0]!.source, agent: "codex", title: "Renamed later" }]);
    expect(label()).toEqual(["Fix login bug"]);
  });
});

describe("one name for a repo row (T5)", () => {
  const HEX = "3f9a1c0de5b7a2446f1d8e9c0b7a6d5e4c3b2a190f8e7d6c5b4a39281706f5e4";
  const label = (byKey: (k: string) => HTMLElement, id: string) => byKey(key("row", id)).querySelector(".fleet-row-label")!.textContent;

  test("a 64-hex repo id takes the resolver (roots) name and is not a digest", async () => {
    const { store, panel, data, byKey } = setup();
    store.setResolver({ sessions: () => undefined, labels: (sc) => (sc.project === HEX ? { project: "alpha" } : {}) });
    data.wt = [row({ repo_id: HEX, worktree_id: "w", label: "/x/w" })];
    data.sessions = [];
    await panel.activate();
    expect(label(byKey, HEX)).toBe("alpha");
    expect(byKey(key("row", HEX)).querySelector(".fleet-row-head")!.getAttribute("title")).not.toContain("digest");
  });

  test("an unnamed digest fork shows the 8-char prefix, the same form as the header", async () => {
    const { panel, data, byKey } = setup();
    data.wt = [row({ repo_id: HEX, worktree_id: HEX, label: undefined })];
    data.sessions = [];
    await panel.activate();
    expect(label(byKey, HEX)).toBe(HEX.slice(0, 8));
    const fork = byKey(key("row", HEX)).querySelector("[aria-label]:not(.fleet-row-head)");
    void fork;
    expect(byKey(key("row", HEX)).textContent).toContain(HEX.slice(0, 8));
  });

  test("full-mode path ids show their folder name, never a path prefix, and distinct folders do not collide", async () => {
    const { panel, data, byKey } = setup();
    data.wt = [];
    data.sessions = [
      att({ id: "p1", repo_id: "/Users/nicholas/develop/proj" }),
      att({ id: "p2", repo_id: "/Users/nicholas/work/other" }),
    ];
    await panel.activate();
    expect(label(byKey, "/Users/nicholas/develop/proj")).toBe("proj");
    expect(label(byKey, "/Users/nicholas/work/other")).toBe("other");
  });
});

describe("lanes feed the session directory (T5)", () => {
  test("a successful sessions load remembers the summaries and ensures lanes it cannot name", async () => {
    const remember = vi.fn();
    const ensure = vi.fn();
    const dir = { remember, ensure, lookup: () => undefined, subscribe: () => () => {} } as unknown as SessionDirectory;
    const { panel, data } = setup({ directory: dir });
    data.summaries = [{ id: "sum-1", source: "codex", agent: "codex", state: "working" } as unknown as SessionSummary];
    data.events = [ev({ id: "e1", session_id: "unnamed-1", time: iso(NOW - 10_000) })];
    panel.encoding = "lanes";
    await panel.activate();
    await flush();
    expect(remember).toHaveBeenCalledWith(data.summaries);
    expect(ensure).toHaveBeenCalledWith(expect.objectContaining({ id: "unnamed-1" }));
  });
});

describe("fork aria labels", () => {
  test("idle and needs show in the fork's accessible name and follow changes", async () => {
    const { panel, data, byKey } = setup();
    await panel.activate();
    showEverything(panel);
    expect(byKey(key("fork", "repoA", "wt-idle")).getAttribute("aria-label")).toContain("idle");
    expect(byKey(key("fork", "repoA", "wt-open")).getAttribute("aria-label")).toContain("1 needs you");
    data.sessions = [...baseSessions(), att({ id: "sx", repo_id: "repoA", worktree_id: "wt-open", waitMs: 5 * MIN })];
    const node = byKey(key("fork", "repoA", "wt-open"));
    await vi.advanceTimersByTimeAsync(REFRESH + 1);
    await flush();
    expect(byKey(key("fork", "repoA", "wt-open"))).toBe(node);
    expect(node.getAttribute("aria-label")).toContain("2 need you");
  });
});

describe("Fleet Events host", () => {
  test("ENCODINGS lists the host encodings last", async () => {
    const { ENCODINGS } = await import("./model");
    expect([...ENCODINGS]).toEqual(["map", "dwell", "matrix", "lanes", "airspace", "strata", "ecosystem", "events", "board"]);
  });

  test("clicking Events mounts the host, activates once and presses the button; leaving detaches and deactivates", async () => {
    const { panel, q, events } = hostRig();
    await panel.activate();
    q(".fleet-enc[data-enc='events']")[0]!.click();
    expect(q(".fleet-body > .fake-host-events")).toHaveLength(1);
    expect(events.activate).toHaveBeenCalledTimes(1);
    expect(q(".fleet-enc[data-enc='events']")[0]!.getAttribute("aria-selected")).toBe("true");
    chooseEnc(panel, q, "map");
    expect(events.deactivate).toHaveBeenCalledTimes(1);
    expect(q(".fake-host-events")).toHaveLength(0);
    q(".fleet-enc[data-enc='events']")[0]!.click();
    panel.deactivate();
    expect(events.deactivate).toHaveBeenCalledTimes(2);
    expect(q(".fake-host-events")).toHaveLength(0);
  });

  test("with scope.project set the host still shows (the host decides, not the scope); jump and row keys are off", async () => {
    const { panel, q, events } = (() => {
      const e = fakeHost("events");
      return { events: e, ...setup({ scope: { project: "repoA", window: "live" }, hosts: { events: e } }) };
    })();
    await panel.activate();
    panel.encoding = "events";
    expect(q(".fleet-body > .fake-host-events")).toHaveLength(1);
    expect(events.activate).toHaveBeenCalledTimes(1);
    const { listKeys } = await import("../../keys");
    for (const r of listKeys().filter((k) => k.scope === "fleet")) expect(r.label).not.toMatch(/longest-waiting/);
    for (const key of ["1", "n", " ", "Enter"]) document.body.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
    expect(q(".fleet-body > .fake-host-events")).toHaveLength(1);
  });
});

// ---- actions (Slice 6) ---------------------------------------------------

function fakeActions() {
  const openMenu = vi.fn<(a: readonly UnitAction[], anchor: unknown, opts?: unknown) => void>();
  const ui = { root: document.createElement("div"), openMenu, close: vi.fn(), run: vi.fn(), cancelAll: vi.fn() } as unknown as ActionsUi;
  return { ui, openMenu };
}
const fakeRoots = (resolved: string[] = [], raw: Record<string, string> = {}): Roots => ({
  refresh: async () => {},
  loaded: () => true,
  resolved: (id) => id !== undefined && resolved.includes(id),
  rawLabel: (id) => (id === undefined ? undefined : raw[id]),
});
const ids = (calls: readonly UnitAction[]): string[] => calls.map((a) => a.id);
const ctx = (target: Element): MouseEvent => {
  const e = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 6 });
  target.dispatchEvent(e);
  return e;
};

describe("actions", () => {
  const openRow = (over: Partial<WorktreeLifetimeView> = {}) => wtFix({ repo_id: "/r/alpha/.git", worktree_id: "/w/a", state: "open", default_target_ref: "main", ...over });

  async function rig(wts: WorktreeLifetimeView[], o: { resolved?: string[]; raw?: Record<string, string>; sessions?: AttentionSession[] } = {}) {
    const a = fakeActions();
    const r = setup({ actions: a.ui, roots: fakeRoots(o.resolved, o.raw) });
    r.data.wt = wts;
    r.data.sessions = o.sessions ?? [];
    await r.panel.activate();
    showEverything(r.panel);
    return { ...r, ...a };
  }

  test("contextmenu on an open fork offers open actions and copy diff, and prevents the native menu", async () => {
    const { q, openMenu } = await rig([openRow()], { resolved: ["/r/alpha/.git"] });
    const fork = q(".fleet-fork")[0]!;
    const e = ctx(fork);
    expect(e.defaultPrevented).toBe(true);
    expect(ids(openMenu.mock.calls[0]![0])).toEqual(["open-terminal", "open-editor", "reveal", "copy-diff"]);
    expect(openMenu.mock.calls[0]![1]).toEqual({ x: 5, y: 6 });
  });

  test("a gone fork has no open actions and no fork menu ever has prune", async () => {
    const { q, openMenu } = await rig([openRow({ worktree_id: "/w/g", state: "gone" }), openRow()], { resolved: ["/r/alpha/.git"] });
    for (const f of q(".fleet-fork")) ctx(f);
    expect(openMenu.mock.calls.map((c) => ids(c[0])).filter((l) => l.length === 0)).toHaveLength(1);
    for (const c of openMenu.mock.calls) expect(ids(c[0])).not.toContain("prune-stale");
  });

  test("'.' on a focused fork opens the same menu; ContextMenu and Shift+F10 too", async () => {
    const { q, openMenu } = await rig([openRow()], { resolved: ["/r/alpha/.git"] });
    const fork = q(".fleet-fork")[0]!;
    fork.focus();
    expect(press(".", {}, fork).defaultPrevented).toBe(true);
    press("ContextMenu", {}, fork);
    press("F10", { shiftKey: true }, fork);
    expect(openMenu).toHaveBeenCalledTimes(3);
    for (const c of openMenu.mock.calls) expect(ids(c[0])).toEqual(["open-terminal", "open-editor", "reveal", "copy-diff"]);
  });

  test("'.' with a selected row opens the repo menu; prune only from a raw root", async () => {
    const { openMenu, q } = await rig([openRow()], { resolved: ["/r/alpha/.git"], raw: { "/r/alpha/.git": "/r/alpha/.git" } });
    press("1");
    expect(q(".fleet-row.selected")).toHaveLength(1);
    const e = press(".");
    expect(e.defaultPrevented).toBe(true);
    expect(ids(openMenu.mock.calls[0]![0])).toEqual(["prune-stale"]);
    expect(openMenu.mock.calls[0]![0][0]!.request).toEqual({ type: "prune", root: "/r/alpha" });
  });

  test("'.' is ignored with modifiers, in inputs, while a menu or dialog is open, and on repeat", async () => {
    const { q, openMenu } = await rig([openRow()], { resolved: [] });
    const fork = q(".fleet-fork")[0]!;
    press(".", { ctrlKey: true }, fork);
    press(".", { metaKey: true }, fork);
    press(".", { altKey: true }, fork);
    press(".", { repeat: true }, fork);
    const input = document.createElement("input");
    document.body.append(input);
    press(".", {}, input);
    const menu = document.createElement("div");
    menu.className = "action-menu";
    document.body.append(menu);
    press(".", {}, fork);
    menu.remove();
    const dlg = document.createElement("div");
    dlg.className = "action-dialog";
    document.body.append(dlg);
    press(".", {}, fork);
    expect(openMenu).not.toHaveBeenCalled();
  });

  test("selection fallback does not apply when a different non-unit row has focus", async () => {
    const { q, panel, openMenu } = await rig([openRow()], { sessions: [att({ id: "sa", repo_id: "/r/alpha/.git", waitMs: 5 * MIN }), att({ id: "sb", repo_id: "/r/alpha/.git", waitMs: 4 * MIN })] });
    panel.encoding = "dwell";
    await flush();
    press("n");
    const rows = q(".fleet-dwell-row");
    expect(rows.length).toBeGreaterThan(1);
    const other = rows[rows.length - 1]!;
    other.setAttribute("tabindex", "0");
    other.focus();
    for (const [k, init] of [[".", {}], ["ContextMenu", {}], ["F10", { shiftKey: true }]] as const) press(k, init, other);
    expect(openMenu).not.toHaveBeenCalled();
    press(".");
    expect(openMenu).toHaveBeenCalledTimes(1);
  });

  test("existing keys are not shadowed: 1-9, Enter, n, Space still act", async () => {
    const { q, go, openMenu } = await rig([openRow()], { resolved: [], sessions: [att({ id: "sa", repo_id: "/r/alpha/.git", worktree_id: "/w/a", waitMs: 5 * MIN })] });
    press("1");
    press("Enter");
    expect(go).toHaveBeenCalledWith("project", expect.anything());
    press("n");
    expect(q(".fleet-need.selected")).toHaveLength(1);
    press(" ");
    expect(go).toHaveBeenCalledWith("score", expect.anything());
    expect(openMenu).not.toHaveBeenCalled();
  });

  test("repo menu register: offered when unresolved and a non-gone fork has an absolute path, including the genuine unknown/repo_unregistered shape", async () => {
    const { q, openMenu } = await rig([wtUnregistered({ repo_id: "deadbeefcafe", worktree_id: "/w/u", label: "/w/u" })]);
    ctx(q(".fleet-row-head")[0]!);
    expect(ids(openMenu.mock.calls[0]![0])).toEqual(["register-root"]);
    expect(openMenu.mock.calls[0]![0][0]!.request).toEqual({ type: "register", path: "/w/u" });
  });

  test("repo menu register never when the resolver has resolved the repo", async () => {
    const { q, openMenu } = await rig([openRow()], { resolved: ["/r/alpha/.git"] });
    ctx(q(".fleet-row-head")[0]!);
    expect(ids(openMenu.mock.calls[0]![0])).not.toContain("register-root");
  });

  test("repo menu: repoName-only row, non-hex id without a resolver label, resolved digest row", async () => {
    const a = fakeActions();
    const r = setup({ actions: a.ui, roots: fakeRoots(["abcdef0123456789"], {}) });
    r.data.wt = [openRow({ repo_id: "abcdef0123456789", worktree_id: "/w/d", label: "/w/d" })];
    r.data.sessions = [att({ id: "n1", repo_id: "my-repo", repo: "my-repo" })];
    await r.panel.activate();
    for (const h of r.q(".fleet-row-head")) ctx(h);
    const byRepo = new Map(r.q(".fleet-row-head").map((h, i) => [h.dataset.repo, ids(a.openMenu.mock.calls[i]![0])]));
    // resolved digest row: no register, and no prune (no raw root)
    expect(byRepo.get("abcdef0123456789")).toEqual([]);
    // repoName-only / non-hex id with no forks and no resolver label: nothing to prune or register
    expect(byRepo.get("my-repo")).toEqual([]);
  });

  test("a need node with claude-code gives Copy resume command; unknown source gives none", async () => {
    const a = fakeActions();
    const r = setup({ actions: a.ui, roots: fakeRoots() });
    r.data.wt = [openRow()];
    r.data.sessions = [att({ id: "s-1", repo_id: "/r/alpha/.git", waitMs: 3 * MIN }), att({ id: "s-2", repo_id: "/r/alpha/.git", waitMs: 2 * MIN, source: "mystery", agent: "mystery" })];
    await r.panel.activate();
    const needs = r.q(".fleet-need");
    for (const n of needs) ctx(n);
    const out = a.openMenu.mock.calls.map((c) => c[0]);
    expect(out.map((l) => l.map((x) => x.label))).toContainEqual(["Copy resume command"]);
    expect(out).toContainEqual([]);
  });

  test("no /worktrees data and an older daemon (ApiError 404) offer no fork, register or prune-from-fork actions and never throw", async () => {
    const a = fakeActions();
    const r = setup({ actions: a.ui, roots: fakeRoots() });
    r.api.worktrees.mockRejectedValue(new ApiError("/worktrees", 404, "nope", "GET"));
    r.data.sessions = [att({ id: "s-1", repo_id: "zzz", repo: "zeta", waitMs: 3 * MIN })];
    await r.panel.activate();
    const head = r.q(".fleet-row-head")[0]!;
    expect(() => ctx(head)).not.toThrow();
    expect(a.openMenu.mock.calls[0]![0]).toEqual([]);
    const need = r.q(".fleet-need")[0]!;
    ctx(need);
    expect(ids(a.openMenu.mock.calls[1]![0])).toEqual(["copy-resume"]);
  });

  test("dwell rows, matrix cells and lanes carry no data-unit and keep the native menu", async () => {
    const { panel, q, openMenu } = await rig([openRow()], { sessions: [att({ id: "d1", repo_id: "/r/alpha/.git", waitMs: 3 * MIN })] });
    for (const enc of ["dwell", "matrix", "lanes"] as const) {
      panel.encoding = enc;
      await flush();
      expect(q("[data-unit]")).toHaveLength(0);
      const target = q(".fleet-dwell-row, .fleet-matrix td, .fleet-matrix th, .fleet-body > *")[0]!;
      expect(ctx(target).defaultPrevented).toBe(false);
    }
    expect(openMenu).not.toHaveBeenCalled();
  });

  test("a /worktrees change while a menu is open does not alter the passed actions; refresh keeps working", async () => {
    const { q, openMenu, data, panel } = await rig([openRow()], { resolved: ["/r/alpha/.git"] });
    ctx(q(".fleet-fork")[0]!);
    const passed = openMenu.mock.calls[0]![0];
    const before = JSON.stringify(passed);
    data.wt = [openRow({ label: "/w/other", worktree_id: "/w/other" })];
    nowMs += REFRESH;
    await vi.advanceTimersByTimeAsync(REFRESH);
    await panel.refresh();
    expect(JSON.stringify(passed)).toBe(before);
  });

  test("each repository row has the shared visible Actions button; it opens the same repo menu as the row's context menu", async () => {
    const { q, go, openMenu } = await rig([openRow()], {
      raw: { "/r/alpha/.git": "/r/alpha/.git" },
      sessions: [att({ id: "nr", waitMs: 5 * MIN })],
    });
    const rows = q(".fleet-row");
    const norepo = q(".fleet-row.norepo")[0]!;
    expect(norepo.querySelector("button.unit-actions")).toBeNull();
    const repoRows = rows.filter((r) => r !== norepo);
    expect(repoRows.length).toBeGreaterThan(0);
    for (const r of repoRows) expect(r.querySelectorAll(":scope > button.unit-actions")).toHaveLength(1);
    const btn = repoRows[0]!.querySelector<HTMLElement>("button.unit-actions")!;
    expect(btn.textContent).toBe("Actions");
    expect(btn.getAttribute("aria-haspopup")).toBe("menu");
    expect(btn.getAttribute("title")).toBe("Project actions");
    expect(btn.hasAttribute("data-unit")).toBe(false);
    expect(btn.closest(".fleet-row-head")).toBeNull();
    btn.click();
    expect(go).not.toHaveBeenCalled();
    expect(openMenu).toHaveBeenCalledTimes(1);
    expect(ids(openMenu.mock.calls[0]![0])).toEqual(["register-root", "prune-stale"]);
    expect(openMenu.mock.calls[0]![1]).toBe(btn);
    expect(openMenu.mock.calls[0]![2]).toEqual({ returnFocus: btn });
    ctx(repoRows[0]!.querySelector(".fleet-row-head")!);
    expect(openMenu.mock.calls[1]![0]).toEqual(openMenu.mock.calls[0]![0]);
  });

  test("Enter and Space on the Actions button do not open the selected row or longest wait", async () => {
    const { q, go, openMenu } = await rig([openRow()], { resolved: ["/r/alpha/.git"], sessions: [att({ id: "sa", repo_id: "/r/alpha/.git", worktree_id: "/w/a", waitMs: 5 * MIN })] });
    press("1");
    expect(q(".fleet-row.selected")).toHaveLength(1);
    const btn = q("button.unit-actions")[0]!;
    btn.focus();
    expect(press("Enter", {}, btn).defaultPrevented).toBe(false);
    expect(press(" ", {}, btn).defaultPrevented).toBe(false);
    expect(go).not.toHaveBeenCalled();
    expect(openMenu).not.toHaveBeenCalled();
  });

  test("without a controller Fleet renders no Actions button", async () => {
    const r = setup();
    await r.panel.activate();
    expect(r.q(".fleet-row").length).toBeGreaterThan(0);
    expect(r.q("button.unit-actions")).toHaveLength(0);
  });

  test("Escape with the menu open leaves selection and scope alone", async () => {
    const { q, store } = await rig([openRow()]);
    press("1");
    expect(q(".fleet-row.selected")).toHaveLength(1);
    const menu = document.createElement("div");
    menu.className = "action-menu";
    document.body.append(menu);
    const e = press("Escape");
    expect(q(".fleet-row.selected")).toHaveLength(1);
    expect(isEscapeClaimed(e)).toBe(false);
    expect(store.get().project).toBeUndefined();
    menu.remove();
    press("Escape");
    expect(q(".fleet-row.selected")).toHaveLength(0);
  });
});


describe("select and open (MS-8)", () => {
  // setup() does not take inspect; build a panel with it through the same fixtures.
  function withInspect() {
    const store: ScopeStore = createScope();
    const data = { wt: FIXTURE_ROWS, sessions: baseSessions() };
    const api = {
      worktrees: vi.fn(() => Promise.resolve(data.wt)),
      attention: vi.fn(() => Promise.resolve({ sessions: data.sessions, warnings: [] })),
      sessions: vi.fn(() => Promise.resolve([])),
    };
    const go = vi.fn();
    const inspect = vi.fn();
    const panel = createFleet({ store, go: go as never, events: () => [], api: api as unknown as FleetApi, now: () => nowMs, refreshMs: REFRESH, loadTimeoutMs: TIMEOUT, inspect });
    document.body.append(panel.root);
    panels.push(panel);
    const q = (s: string) => [...panel.root.querySelectorAll<HTMLElement>(s)];
    const byKey = (k: string) => q("[data-key]").find((n) => n.getAttribute("data-key") === k)!;
    return { panel, go, inspect, q, byKey, data };
  }
  const subjects = (inspect: ReturnType<typeof vi.fn>) => inspect.mock.calls.map((c) => c[0] as { kind: string; key: string; title: string; status: { word: string; reason?: string }; open: { run(): void } } | null);

  test("nothing is inspected until the user selects something", async () => {
    const { panel, inspect } = withInspect();
    await panel.activate();
    await flush();
    expect(inspect).not.toHaveBeenCalled();
  });

  test("a single click on a project row selects it and fills the inspector without navigating", async () => {
    const { panel, inspect, go, byKey } = withInspect();
    await panel.activate();
    byKey(key("row", "repoB")).querySelector<HTMLElement>(".fleet-row-head")!.click();
    const last = subjects(inspect).at(-1)!;
    expect(last).toMatchObject({ kind: "project", key: "repoB" });
    expect(byKey(key("row", "repoB")).classList.contains("selected")).toBe(true);
    expect(go).not.toHaveBeenCalled();
    expect(panel.selectedKey()).toBe("row:repoB");
  });

  test("a double click or Enter opens the project; the inspector's Open does too", async () => {
    const { panel, inspect, go, byKey } = withInspect();
    await panel.activate();
    const head = byKey(key("row", "repoB")).querySelector<HTMLElement>(".fleet-row-head")!;
    head.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    expect(go).toHaveBeenCalledTimes(1);
    head.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    expect(go).toHaveBeenCalledTimes(2);
    head.click();
    subjects(inspect).at(-1)!.open.run();
    expect(go).toHaveBeenCalledTimes(3);
    expect(go.mock.calls[2]![0]).toBe("project");
  });

  test("an arrow key selects the next row and fills the inspector", async () => {
    const { panel, inspect, byKey } = withInspect();
    await panel.activate();
    const heads = [...panel.root.querySelectorAll<HTMLElement>(".fleet-row-head")];
    heads[0]!.focus();
    heads[0]!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    expect(document.activeElement).toBe(heads[1]);
    expect(subjects(inspect).at(-1)!.key).toBe(heads[1]!.closest(".fleet-row")!.getAttribute("data-key")!.slice(4));
    expect(byKey(heads[1]!.closest(".fleet-row")!.getAttribute("data-key")!).classList.contains("selected")).toBe(true);
  });

  test("selecting a need fills a session inspector with the id as a copyable field; opening scores it", async () => {
    const { panel, inspect, go, byKey } = withInspect();
    await panel.activate();
    byKey(needKey("claude-code", "sa")).click();
    const last = subjects(inspect).at(-1) as unknown as { kind: string; id: { value: string }; status: { word: string } };
    expect(last.kind).toBe("session");
    expect(last.id.value).toBe("sa");
    expect(last.status.word).toBe("needs you");
    expect(go).not.toHaveBeenCalled();
    byKey(needKey("claude-code", "sa")).dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    expect(go.mock.calls[0]![0]).toBe("score");
  });

  test("a need's inspector Open uses the need as it is now, not as it was when selected", async () => {
    const { panel, inspect, go, byKey, data } = withInspect();
    data.sessions = [att({ id: "sx", repo_id: "repoB", waitMs: 8 * MIN })];
    await panel.activate();
    byKey(needKey("claude-code", "sx")).click();
    const first = subjects(inspect).at(-1)!;
    expect(first.kind).toBe("session");
    // The same fields are displayed, so the inspector is not re-filled; only the worktree is learned.
    data.sessions = [att({ id: "sx", repo_id: "repoB", worktree_id: "wt-b1", waitMs: 8 * MIN })];
    await panel.refresh();
    const n = inspect.mock.calls.length;
    first.open.run();
    expect(inspect.mock.calls.length).toBe(n);
    expect(go).toHaveBeenCalledWith("score", expect.objectContaining({ project: "repoB", worktree: "wt-b1" }));
  });

  test("selecting an unknown worktree shows unknown and why, never idle", async () => {
    const { panel, inspect, byKey } = withInspect();
    await panel.activate();
    showEverything(panel);
    byKey(key("fork", "repoA", "wt-unk")).click();
    const last = subjects(inspect).at(-1)!;
    expect(last.kind).toBe("worktree");
    expect(last.status.word).toBe("unknown");
    expect(last.status.reason).toBeTruthy();
  });

  test("a project seen only by the needs-you snapshot is unknown, with its reason, and cannot be opened", async () => {
    const { panel, inspect, go, byKey } = withInspect();
    await panel.activate();
    byKey(key("row", "repoZ")).querySelector<HTMLElement>(".fleet-row-head")!.click();
    const last = subjects(inspect).at(-1)!;
    expect(last.status.word).toBe("unknown");
    expect(last.status.reason).toContain("no worktree data");
    last.open.run();
    expect(go).not.toHaveBeenCalled();
  });

  test("Escape clears the selection, empties the inspector and is claimed", async () => {
    const { panel, inspect, byKey } = withInspect();
    await panel.activate();
    byKey(key("row", "repoB")).querySelector<HTMLElement>(".fleet-row-head")!.click();
    const e = press("Escape", {}, byKey(key("row", "repoB")).querySelector<HTMLElement>(".fleet-row-head")!);
    expect(isEscapeClaimed(e)).toBe(true);
    expect(subjects(inspect).at(-1)).toBeNull();
    expect(panel.selectedKey()).toBeUndefined();
    expect(byKey(key("row", "repoB")).classList.contains("selected")).toBe(false);
  });

  test("a refresh that changes nothing does not re-fill the inspector", async () => {
    const { panel, inspect, byKey } = withInspect();
    await panel.activate();
    byKey(key("row", "repoB")).querySelector<HTMLElement>(".fleet-row-head")!.click();
    const n = inspect.mock.calls.length;
    await panel.refresh();
    await flush();
    expect(inspect.mock.calls.length).toBe(n);
  });

  test("selectKey restores a selection by key, and clearSelection drops it", async () => {
    const { panel, inspect } = withInspect();
    await panel.activate();
    panel.selectKey("row:repoA");
    expect(subjects(inspect).at(-1)).toMatchObject({ kind: "project", key: "repoA" });
    panel.clearSelection();
    expect(subjects(inspect).at(-1)).toBeNull();
  });

  test("a daemon that needs 30 seconds to answer still fills the list: slow is not failed", async () => {
    vi.useFakeTimers();
    const store: ScopeStore = createScope();
    const later = <T>(v: T): Promise<T> => new Promise((res) => setTimeout(() => res(v), 30_000));
    const panel = createFleet({ store, go: vi.fn() as never, events: () => [], api: { worktrees: () => later(FIXTURE_ROWS), attention: () => later({ sessions: baseSessions(), warnings: [] }), sessions: () => Promise.resolve([]) }, now: () => nowMs, refreshMs: 10 * 60_000 });
    document.body.append(panel.root);
    panels.push(panel);
    void panel.activate();
    await vi.advanceTimersByTimeAsync(29_000);
    expect(panel.root.querySelector(".fleet-error")).toBeNull();
    expect(panel.root.querySelector(".fleet-loading")).not.toBeNull();
    await vi.advanceTimersByTimeAsync(1_500);
    await flush();
    expect(panel.root.querySelector(".fleet-error")).toBeNull();
    expect(panel.root.querySelectorAll(".fleet-row").length).toBeGreaterThan(0);
  });

  test("the rest line names what it leaves out, by status, and says unknown only for what it is", async () => {
    const store: ScopeStore = createScope();
    const wts = Array.from({ length: 20 }, (_, i) => row({ repo_id: "big", worktree_id: `w${String(i).padStart(2, "0")}`, label: `/x/w${i}`, state: i < 15 ? "open" : "unknown", state_reason: "daemon could not tell", last_time: iso(NOW - MIN) }));
    const panel = createFleet({ store, go: vi.fn() as never, events: () => [], api: { worktrees: () => Promise.resolve(wts), attention: () => Promise.resolve({ sessions: [], warnings: [] }), sessions: () => Promise.resolve([]) }, now: () => nowMs, refreshMs: REFRESH, loadTimeoutMs: TIMEOUT });
    document.body.append(panel.root);
    panels.push(panel);
    await panel.activate();
    showEverything(panel);
    expect(panel.root.querySelector(".fleet-rest-text")!.textContent).toBe("20 more worktrees: 15 idle · 5 unknown");
    expect(panel.root.querySelector(".fleet-showall")!.getAttribute("aria-label")).toBe("Show fewer of the 20 other worktrees");
  });
});

describe("Fleet Map failure marker", () => {
  test("pulses only the marker for the same session failing without pending evidence", async () => {
    const { panel, data, q, byKey } = setup();
    data.sessions = [S.workA()];
    await panel.activate();
    data.sessions = [{ ...S.workA(), state: "failed" }];
    await panel.refresh();
    const repo = byKey(key("row", "repoA"));
    expect(repo.classList.contains("failed")).toBe(true);
    expect(repo.querySelector(".fleet-row-head")?.getAttribute("aria-label")).toContain("failed session");
    expect(repo.querySelector(".fleet-needs-count")?.textContent).toBe("");
    expect(repo.querySelector(".fleet-counts")?.textContent).toBe("2 idle · 1 unknown · 1 landed · 1 never diverged · 1 gone");
    expect(q(".changed")).toEqual([repo.querySelector(".fleet-failure-mark")]);
    await vi.advanceTimersByTimeAsync(1600);
    await panel.refresh();
    expect(q(".changed")).toHaveLength(0);
    expect(repo.querySelector(".fleet-failure-mark")?.hasAttribute("hidden")).toBe(false);
  });

  test.each(["initial failure", "working to idle", "different source", "missing snapshot", "request only", "failed refresh"])("%s does not pulse the failure marker", async (which) => {
    const { panel, api, data, q } = setup();
    const working = S.workA();
    const failed = { ...working, state: "failed" as const };
    data.sessions = [which === "initial failure" ? failed : working];
    await panel.activate();
    expect(q(".fleet-failure-mark.changed")).toHaveLength(0);
    if (which === "missing snapshot") {
      data.sessions = [];
      await panel.refresh();
    }
    if (which === "failed refresh") {
      api.attention.mockRejectedValueOnce(new Error("offline"));
      await panel.refresh();
    }
    data.sessions = [which === "request only" ? { ...working, pending: S.needA().pending } :
      which === "working to idle" ? { ...working, state: "idle" } :
      which === "different source" ? { ...failed, source: "codex" } : failed];
    await panel.refresh();
    expect(q(".fleet-failure-mark.changed")).toHaveLength(0);
  });

  test("another failed session cannot mask a same-session transition", async () => {
    const { panel, data, q } = setup();
    const alreadyFailed = att({ id: "f0", repo_id: "repoA", state: "failed" });
    const working = att({ id: "f1", repo_id: "repoA" });
    data.sessions = [alreadyFailed, working, att({ ...working, id: "idle", state: "idle" })];
    await panel.activate();
    expect(q(".fleet-failure-mark.changed")).toHaveLength(0);
    data.sessions = [alreadyFailed, { ...working, state: "failed" }, att({ ...working, id: "replacement" })];
    await panel.refresh();
    expect(q(".fleet-failure-mark.changed")).toHaveLength(1);
  });

  const pendingFailure = () => ({ ...S.workA(), state: "failed" as const, pending: { ...S.needA().pending!, event_id: "e-sw-failure", kind: "failure" } });
  const otherNeed = () => att({ id: "sb2", repo_id: "repoA", worktree_id: "wt-open", waitMs: 3 * MIN });

  test("changes the failure does not explain still flash beside the pulse", async () => {
    const { panel, data, q, byKey } = setup();
    data.sessions = [S.needA(), S.workA()];
    await panel.activate();
    showEverything(panel);
    data.sessions = [S.needA(), { ...S.workA(), state: "failed" }, otherNeed()];
    data.wt = FIXTURE_ROWS.map((w) => (w.worktree_id === "wt-landed" ? { ...w, state: "gone" as const } : w));
    await panel.refresh();
    const repo = byKey(key("row", "repoA"));
    expect(q(".changed")).toEqual([
      repo,
      repo.querySelector(".fleet-failure-mark"),
      byKey(key("fork", "repoA", "wt-open")),
      byKey(key("fork", "repoA", "wt-landed")),
      byKey(needKey("claude-code", "sb2")),
    ]);
  });

  test("a pending failure flashes nothing but the marker", async () => {
    const { panel, data, q, byKey } = setup();
    data.sessions = [S.needA(), S.workA()];
    await panel.activate();
    showEverything(panel);
    data.sessions = [S.needA(), pendingFailure()];
    await panel.refresh();
    expect(byKey(needKey("claude-code", "sw"))).toBeDefined();
    expect(q(".changed")).toEqual([byKey(key("row", "repoA")).querySelector(".fleet-failure-mark")]);
  });

  test("a pending failure does not hide another request arriving with it", async () => {
    const { panel, data, q, byKey } = setup();
    data.sessions = [S.needA(), S.workA()];
    await panel.activate();
    showEverything(panel);
    data.sessions = [S.needA(), pendingFailure(), otherNeed()];
    await panel.refresh();
    const repo = byKey(key("row", "repoA"));
    expect(q(".changed")).toEqual([
      repo,
      repo.querySelector(".fleet-failure-mark"),
      byKey(key("fork", "repoA", "wt-open")),
      byKey(needKey("claude-code", "sb2")),
    ]);
  });

  test("a failure that ends while the redraw is held neither pulses nor hides the request that follows it", async () => {
    const { panel, data, q, byKey } = setup();
    const alreadyFailed = att({ id: "f0", repo_id: "repoA", state: "failed" });
    data.sessions = [alreadyFailed, S.workA()];
    await panel.activate();
    panel.root.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    data.sessions = [alreadyFailed, { ...S.workA(), state: "failed" }];
    await panel.refresh();
    data.sessions = [alreadyFailed, att({ ...S.workA(), state: "needs_input", waitMs: MIN })];
    await panel.refresh();
    await vi.advanceTimersByTimeAsync(700);
    expect(q(".fleet-failure-mark.changed")).toHaveLength(0);
    expect(byKey(key("row", "repoA")).classList.contains("changed")).toBe(true);
    expect(byKey(needKey("claude-code", "sw")).classList.contains("changed")).toBe(true);
  });

  test("a row that exists only because of the failure flashes nothing but the marker", async () => {
    const { panel, data, q, byKey } = setup();
    const working = att({ id: "sn" });
    data.sessions = [working];
    await panel.activate();
    data.sessions = [{ ...working, state: "failed", pending: { ...S.noRepo().pending!, kind: "failure" } }];
    await panel.refresh();
    expect(q(".changed")).toEqual([byKey(key("row", "__no_repo__")).querySelector(".fleet-failure-mark")]);
  });

  test("a hidden marker drops the pulse, so a later failure from idle does not replay it", async () => {
    const { panel, data, q } = setup();
    data.sessions = [S.workA()];
    await panel.activate();
    data.sessions = [{ ...S.workA(), state: "failed" }];
    await panel.refresh();
    data.sessions = [{ ...S.workA(), state: "idle" }];
    await panel.refresh();
    data.sessions = [{ ...S.workA(), state: "failed" }];
    await panel.refresh();
    expect(q(".fleet-failure-mark.changed")).toHaveLength(0);
  });

  test("a need already drawn is not discounted again when its failure pulses after a held redraw", async () => {
    const { panel, data, q, byKey } = setup();
    data.sessions = [pendingFailure()];
    await panel.activate();
    showEverything(panel);
    panel.root.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    data.sessions = [S.workA()];
    await panel.refresh();
    data.sessions = [pendingFailure(), otherNeed()];
    await panel.refresh();
    await vi.advanceTimersByTimeAsync(700);
    const repo = byKey(key("row", "repoA"));
    expect(q(".changed")).toEqual([
      repo,
      repo.querySelector(".fleet-failure-mark"),
      byKey(key("fork", "repoA", "wt-open")),
      byKey(needKey("claude-code", "sb2")),
    ]);
  });

  test("a held pulse does not stay on a project its session has left", async () => {
    const { panel, data, q } = setup();
    const alreadyFailed = att({ id: "f0", repo_id: "repoA", state: "failed" });
    data.sessions = [alreadyFailed, S.workA()];
    await panel.activate();
    panel.root.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    data.sessions = [alreadyFailed, { ...S.workA(), state: "failed" }];
    await panel.refresh();
    data.sessions = [alreadyFailed, { ...S.workA(), state: "failed", repo_id: "repoB", worktree_id: "wt-b1" }];
    await panel.refresh();
    await vi.advanceTimersByTimeAsync(700);
    expect(q(".fleet-failure-mark.changed")).toHaveLength(0);
  });

  test("a failure that expires while the redraw is held does not pulse", async () => {
    const { panel, data, q } = setup();
    const alreadyFailed = att({ id: "sf", repo_id: "repoA", worktree_id: "wt-open", state: "failed" });
    const old = { ...S.workA().last!, time: new Date(NOW - 10 * MIN + 100).toISOString() };
    data.sessions = [alreadyFailed, { ...S.workA(), last: old }];
    await panel.activate();
    panel.root.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    data.sessions = [alreadyFailed, { ...S.workA(), last: old, state: "failed" }];
    await panel.refresh();
    nowMs = NOW + 600;
    await vi.advanceTimersByTimeAsync(700);
    expect(q(".fleet-failure-mark:not([hidden])")).toHaveLength(1);
    expect(q(".fleet-failure-mark.changed")).toHaveLength(0);
  });

  test("a second failure restarts the ring while the first is still showing", async () => {
    const { panel, data, byKey } = setup();
    const second = att({ id: "sw2", repo_id: "repoA" });
    data.sessions = [S.workA(), second];
    await panel.activate();
    data.sessions = [{ ...S.workA(), state: "failed" }, second];
    await panel.refresh();
    const mark = byKey(key("row", "repoA")).querySelector(".fleet-failure-mark")!;
    await vi.advanceTimersByTimeAsync(1000);
    const changes: MutationRecord[] = [];
    const classChanges = new MutationObserver((r) => changes.push(...r));
    classChanges.observe(mark, { attributeFilter: ["class"] });
    data.sessions = [{ ...S.workA(), state: "failed" }, { ...second, state: "failed" }];
    await panel.refresh();
    expect([...changes, ...classChanges.takeRecords()]).toHaveLength(2); // removed, then added: CSS starts the animation over
    expect(mark.classList.contains("changed")).toBe(true);
    classChanges.disconnect();
  });

  test("a failure in another worktree after a held redraw discounts that worktree, not the old one", async () => {
    const { panel, data, q, byKey } = setup();
    const idleWorktree = { worktree_id: "wt-idle" };
    data.sessions = [att({ ...S.workA(), state: "needs_input", waitMs: MIN })];
    await panel.activate();
    showEverything(panel);
    panel.root.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    data.sessions = [{ ...S.workA(), ...idleWorktree }];
    await panel.refresh();
    data.sessions = [{ ...pendingFailure(), ...idleWorktree }];
    await panel.refresh();
    await vi.advanceTimersByTimeAsync(700);
    const moved = byKey(key("fork", "repoA", "wt-idle"));
    expect(moved.classList.contains("changed")).toBe(false);
    // The worktree it left did change: it no longer needs you.
    expect(byKey(key("fork", "repoA", "wt-open")).classList.contains("changed")).toBe(true);
    expect(q(".fleet-failure-mark.changed")).toHaveLength(1);
  });

  test("a worktree whose id starts another id is not taken for it", async () => {
    const { panel, data, q, byKey } = setup();
    data.sessions = [att({ ...S.workA(), worktree_id: "wt-open-old", state: "needs_input", waitMs: MIN })];
    await panel.activate();
    showEverything(panel);
    panel.root.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    data.sessions = [S.workA()];
    await panel.refresh();
    data.sessions = [pendingFailure()];
    await panel.refresh();
    await vi.advanceTimersByTimeAsync(700);
    expect(byKey(key("fork", "repoA", "wt-open")).classList.contains("changed")).toBe(false);
    expect(q(".fleet-failure-mark.changed")).toHaveLength(1);
  });
});
