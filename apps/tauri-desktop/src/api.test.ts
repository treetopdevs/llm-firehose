import { afterEach, describe, expect, test, vi } from "vitest";
import { ApiError, DAEMON_URL, attention, capturedEvent, clearResponseCache, sessionEvents, sessionTranscript, errorSignatureSessions, sessions, worktrees, worktree } from "./api";
import type { WorktreeDetail, WorktreeLifetimeView, WorktreeState } from "./api";

function stubFetch() {
  const f = vi.fn(async () => new Response("[]", { status: 200 }));
  vi.stubGlobal("fetch", f);
  return f;
}

afterEach(() => {
  clearResponseCache();
  vi.unstubAllGlobals();
});

describe("session timeline requests", () => {
  test("transcript requires an exact source and forwards cancellation", async () => {
    const f = stubFetch();
    const ctl = new AbortController();
    await sessionTranscript("a/b", "agent & 2", ctl.signal);
    expect(f.mock.calls[0][0]).toBe(`${DAEMON_URL}/sessions/a%2Fb?view=transcript&source=agent%20%26%202`);
    expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].signal).toBe(ctl.signal);
  });

  test("sessionEvents builds the plain path and the timeline view path", async () => {
    const f = stubFetch();
    await sessionEvents("a/b c");
    await sessionEvents("a/b c", "timeline");
    expect(f.mock.calls[0][0]).toBe(`${DAEMON_URL}/sessions/a%2Fb%20c`);
    expect(f.mock.calls[1][0]).toBe(`${DAEMON_URL}/sessions/a%2Fb%20c?view=timeline`);
  });

  test("capturedEvent forwards an AbortSignal", async () => {
    const f = stubFetch();
    const ctl = new AbortController();
    await capturedEvent("e 1", ctl.signal);
    expect(f.mock.calls[0][0]).toBe(`${DAEMON_URL}/attention/event?id=e%201`);
    expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].signal).toBe(ctl.signal);
  });
});

test("sessionEvents forwards cancellation for superseded history scans", async () => {
  const f = stubFetch();
  const ctl = new AbortController();
  await sessionEvents("session", "timeline", ctl.signal);
  expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].signal).toBe(ctl.signal);
});

test("errorSignatureSessions encodes keys and forwards page bounds and cancellation", async () => {
  const f = stubFetch(); const ctl = new AbortController();
  await errorSignatureSessions("codex|shell|a/b &c", 50, 50, ctl.signal);
  expect(f.mock.calls[0][0]).toBe(`${DAEMON_URL}/errors/sessions?key=codex%7Cshell%7Ca%2Fb%20%26c&offset=50&limit=50`);
  expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].signal).toBe(ctl.signal);
});

test("sessionEvents requests additive correlation metadata with cancellation", async () => {
  const f = stubFetch(); const ctl = new AbortController();
  await sessionEvents("a/b c", "correlation", ctl.signal);
  expect(f.mock.calls[0][0]).toBe(`${DAEMON_URL}/sessions/a%2Fb%20c?view=correlation`);
  expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].signal).toBe(ctl.signal);
});

describe("worktree requests", () => {
  test("worktrees requests the list and forwards the AbortSignal", async () => {
    const f = stubFetch();
    const ctl = new AbortController();
    const rows = await worktrees(ctl.signal);
    expect(rows).toEqual([]);
    expect(f.mock.calls[0][0]).toBe(`${DAEMON_URL}/worktrees`);
    expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].signal).toBe(ctl.signal);
  });

  test("worktree percent-encodes the id and forwards the AbortSignal", async () => {
    const f = stubFetch();
    const ctl = new AbortController();
    await worktree("/work/alpha-feat", ctl.signal);
    await worktree("a b&c");
    expect(f.mock.calls[0][0]).toBe(`${DAEMON_URL}/worktrees/%2Fwork%2Falpha-feat`);
    expect(f.mock.calls[1][0]).toBe(`${DAEMON_URL}/worktrees/${encodeURIComponent("a b&c")}`);
    expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].signal).toBe(ctl.signal);
  });

  test("worktree rejects with ApiError 404", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("worktree not found", { status: 404 })));
    const err = await worktree("nope").catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(404);
  });

  test("worktrees 404 rejects with ApiError", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("nope", { status: 404 })));
    const err = await worktrees().catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(404);
    expect((err as ApiError).path).toBe("/worktrees");
    expect((err as ApiError).message).toBe("GET /worktrees: 404 nope");
  });

  test("GET 500 keeps its message", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("boom", { status: 500 })));
    const err = await sessions().catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as Error).message).toBe("GET /sessions: 500 boom");
  });

  test("type-level literals compile", () => {
    const states: WorktreeState[] = ["open", "landed", "never_diverged", "gone", "unknown"];
    const view: WorktreeLifetimeView = {
      repo_id: "r", worktree_id: "w", first_time: "t", last_time: "t",
      sessions: [{ source: "claude-code", session_id: "s", first_time: "t", last_time: "t", events: 1 }],
      sessions_total: 1, paths: [], paths_total: 0, signal_events: 1, meta_events: 0,
      marks: [{ kind: "commit", time: "t", event_id: "e" }], marks_total: 1, marks_available: true,
      state: "gone", outcome: "landed", state_reason: "compare_failed", ahead: 0, behind: 0, dirty: false,
      head: "h", label: "/work/a", default_target_ref: "main", last_observed: "t",
    };
    const detail: WorktreeDetail = { ...view, commits: [{ commit_id: "c", attribution: "time_join" }] };
    expect(states).toHaveLength(5);
    expect(detail.commits[0].attribution).toBe("time_join");
  });
});

test("sessions forwards an AbortSignal and still works with no argument", async () => {
  const f = stubFetch(); const ctl = new AbortController();
  await sessions(ctl.signal);
  expect(f.mock.calls[0][0]).toBe(`${DAEMON_URL}/sessions`);
  expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].signal).toBe(ctl.signal);
  await sessions();
  expect(f.mock.calls[1][0]).toBe(`${DAEMON_URL}/sessions`);
});

describe("ETag conditional snapshot caching", () => {
  test("sends If-None-Match and reuses parsed body on 304, updates on new ETag", async () => {
    const snap1 = { sessions: [{ id: "s1" }], warnings: [], gaps: [] };
    const snap2 = { sessions: [{ id: "s1" }, { id: "s2" }], warnings: [], gaps: [] };
    const f = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify(snap1), { status: 200, headers: { ETag: 'W/"b1-g1"' } }))
      .mockResolvedValueOnce(new Response(null, { status: 304, headers: { ETag: 'W/"b1-g1"' } }))
      .mockResolvedValueOnce(new Response(JSON.stringify(snap2), { status: 200, headers: { ETag: 'W/"b1-g2"' } }));
    vi.stubGlobal("fetch", f);

    const r1 = await attention();
    expect(r1).toEqual(snap1);
    expect((f.mock.calls[0][1] as RequestInit).headers).toBeUndefined();

    const r2 = await attention();
    expect(r2).toBe(r1);
    expect((f.mock.calls[1][1] as RequestInit).headers).toEqual({ "If-None-Match": 'W/"b1-g1"' });

    const r3 = await attention();
    expect(r3).toEqual(snap2);
    expect((f.mock.calls[2][1] as RequestInit).headers).toEqual({ "If-None-Match": 'W/"b1-g1"' });
  });

  test("in-flight response started before clearResponseCache does not repopulate cache", async () => {
    let resolveFirst!: (resp: Response) => void;
    const f = vi.fn()
      .mockReturnValueOnce(new Promise<Response>((r) => { resolveFirst = r; }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ sessions: [{ id: "fresh" }], warnings: [], gaps: [] }), { status: 200 }));
    vi.stubGlobal("fetch", f);

    const p1 = attention();
    clearResponseCache();
    resolveFirst(new Response(JSON.stringify({ sessions: [{ id: "stale" }], warnings: [], gaps: [] }), { status: 200, headers: { ETag: 'W/"stale"' } }));
    await p1;

    const r2 = await attention();
    expect(r2.sessions).toEqual([{ id: "fresh" }]);
    expect((f.mock.calls[1][1] as RequestInit).headers).toBeUndefined();
  });
});
