import { describe, expect, test, vi } from "vitest";
import { createSessionDirectory, sessionRefName } from "./session-directory";
import { sessionRefLabel } from "./format";
import type { SessionLike } from "./format";

const A = "2385e3bc-aaaa-bbbb-cccc-111122223333";
const s = (over: Partial<SessionLike> = {}): SessionLike => ({ id: A, source: "codex", agent: "codex", title: "Fix login bug", ...over });

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}
const flush = async () => { for (let i = 0; i < 5; i++) await Promise.resolve(); };

describe("session directory", () => {
  test("duplicate names have stable, distinct labels even for matching ID prefixes", () => {
    const d = createSessionDirectory();
    const a = s(), b = s({id: A.slice(0,-1)+"4"}), c = s({source:"claude-code"});
    d.remember([a,b,c]);
    const labels = [a,b,c].map(row=>d.name(row));
    expect(new Set(labels).size).toBe(3);
    expect(labels.some(label=>label.includes(A))).toBe(false);
    expect(labels.every(n=>n.startsWith("Fix login bug"))).toBe(true);
    d.remember([c,b,a]);
    expect([a,b,c].map(row=>d.name(row))).toEqual(labels);
    d.remember([{...b,title:"Other"},{...c,title:"Third"}]);
    expect(d.name(a)).toBe("Fix login bug");
  });
  test("remember and lookup by source; id-only when exactly one source holds the id", () => {
    const d = createSessionDirectory();
    d.remember([s()]);
    expect(d.lookup({ id: A, source: "codex" })?.title).toBe("Fix login bug");
    expect(d.lookup({ id: A })?.title).toBe("Fix login bug");
    expect(d.lookup({ id: A, source: "claude-code" })).toBeUndefined();
  });

  test("an ambiguous id-only lookup is undefined and the label is unresolved", () => {
    const d = createSessionDirectory();
    d.remember([s(), s({ source: "claude-code", title: "Other" })]);
    expect(d.lookup({ id: A })).toBeUndefined();
    expect(d.lookup({ id: A, source: "claude-code" })?.title).toBe("Other");
    expect(sessionRefLabel({ id: A }, d.lookup({ id: A }))).toEqual({ label: "2385e3bc", resolved: false });
  });

  test("subscribers are told once about changed data and not about identical data", () => {
    const d = createSessionDirectory();
    const fn = vi.fn();
    d.subscribe(fn);
    d.remember([s()]);
    expect(fn).toHaveBeenCalledTimes(1);
    d.remember([s()]);
    expect(fn).toHaveBeenCalledTimes(1);
    d.remember([s({ title: "New" }), s({ id: "b", title: "B" })]);
    expect(fn).toHaveBeenCalledTimes(2);
  });

  test("an entry without last_time (an /attention row) does not erase the one a /sessions row gave", () => {
    const d = createSessionDirectory();
    d.remember([s({ first_time: "2026-11-01T00:00:00Z", last_time: "2026-11-02T00:00:00Z" })]);
    d.remember([s()]);
    expect(d.lookup({ id: A, source: "codex" })?.last_time).toBe("2026-11-02T00:00:00Z");
  });

  test("a timestamp-only change notifies; identical timestamps and omitted ones stay silent", () => {
    const d = createSessionDirectory();
    d.remember([s({ first_time: "2026-11-01T00:00:00Z", last_time: "2026-11-02T00:00:00Z" })]);
    const fn = vi.fn();
    d.subscribe(fn);
    d.remember([s({ first_time: "2026-11-01T00:00:00Z", last_time: "2026-11-02T00:00:00Z" })]);
    d.remember([s()]);
    expect(fn).not.toHaveBeenCalled();
    d.remember([s({ first_time: "2026-11-01T00:00:00Z", last_time: "2026-11-03T00:00:00Z" })]);
    expect(fn).toHaveBeenCalledTimes(1);
    d.remember([s({ first_time: "2026-10-31T00:00:00Z", last_time: "2026-11-03T00:00:00Z" })]);
    expect(fn).toHaveBeenCalledTimes(2);
  });

  test("an entry without first_time neither notifies nor erases the one that had it", () => {
    const d = createSessionDirectory();
    d.remember([s({ first_time: "2026-11-01T00:00:00Z" })]);
    const fn = vi.fn();
    d.subscribe(fn);
    d.remember([s()]);
    d.remember([s({ first_time: "2026-11-01T00:00:00Z" })]);
    expect(fn).not.toHaveBeenCalled();
    d.remember([s()]);
    expect(d.lookup({ id: A, source: "codex" })?.first_time).toBe("2026-11-01T00:00:00Z");
  });

  test("unsubscribe stops notifications", () => {
    const d = createSessionDirectory();
    const fn = vi.fn();
    const off = d.subscribe(fn);
    off();
    d.remember([s()]);
    expect(fn).not.toHaveBeenCalled();
  });

  test("ensure loads once, not while in flight, not within 10s, and not when resolvable", async () => {
    let t = 1000;
    const first = deferred<SessionLike[]>();
    const loader = vi.fn(() => first.promise);
    const d = createSessionDirectory(loader, () => t);
    d.ensure({ id: "x", source: "codex" });
    d.ensure({ id: "x", source: "codex" });
    expect(loader).toHaveBeenCalledTimes(1);
    first.resolve([]);
    await flush();
    t += 9_000;
    d.ensure({ id: "x", source: "codex" });
    expect(loader).toHaveBeenCalledTimes(1);
    t += 2_000;
    d.ensure({ id: "x", source: "codex" });
    expect(loader).toHaveBeenCalledTimes(2);
    d.remember([s()]);
    t += 60_000;
    d.ensure({ id: A, source: "codex" });
    expect(loader).toHaveBeenCalledTimes(2);
  });

  test("a rejecting loader is swallowed", async () => {
    const d = createSessionDirectory(() => Promise.reject(new Error("down")), () => 0);
    expect(() => d.ensure({ id: "x" })).not.toThrow();
    await flush();
    expect(d.lookup({ id: "x" })).toBeUndefined();
  });

  test("ORDERING: a load that began before a remember never overwrites it, but still adds absent entries", async () => {
    const gate = deferred<SessionLike[]>();
    const d = createSessionDirectory(() => gate.promise, () => 0);
    d.remember([s({ title: "Old" })]);
    d.ensure({ id: "missing", source: "codex" });
    d.remember([s({ title: "Newer" })]);
    gate.resolve([s({ title: "Old" }), s({ id: "missing", title: "Added" })]);
    await flush();
    expect(d.lookup({ id: A, source: "codex" })?.title).toBe("Newer");
    expect(d.lookup({ id: "missing", source: "codex" })?.title).toBe("Added");
  });

  test("a load fills an entry that no remember touched", async () => {
    const gate = deferred<SessionLike[]>();
    const d = createSessionDirectory(() => gate.promise, () => 0);
    const fn = vi.fn();
    d.subscribe(fn);
    d.ensure({ id: A, source: "codex" });
    gate.resolve([s()]);
    await flush();
    expect(d.lookup({ id: A, source: "codex" })?.title).toBe("Fix login bug");
    expect(fn).toHaveBeenCalledTimes(1);
  });

  test("an entry without a title neither notifies nor erases the one that had it", () => {
    const d = createSessionDirectory();
    d.remember([s()]);
    const fn = vi.fn();
    d.subscribe(fn);
    d.remember([s({ title: undefined })]);
    expect(fn).not.toHaveBeenCalled();
    expect(d.lookup({ id: A, source: "codex" })?.title).toBe("Fix login bug");
  });

  test("ensure still loads for an entry that nothing names", async () => {
    const d = createSessionDirectory(async () => [s()], () => 0);
    d.remember([s({ title: undefined, agent: "codex", cwd: undefined, repo: undefined })]);
    d.ensure({ id: A, source: "codex" });
    await flush();
    expect(d.lookup({ id: A, source: "codex" })?.title).toBe("Fix login bug");
  });
});

test("a bare reference is named the way lists name it: shared titles carry source and id, unknown ones stay unresolved", () => {
  const d = createSessionDirectory();
  const a = s(), c = s({ source: "claude-code" });
  d.remember([a, c]);
  const named = sessionRefName(d, { id: a.id, source: a.source });
  expect(named).toEqual({ label: d.name(a), resolved: true });
  expect(named.label).toContain(" · " + a.source + " ");
  expect(sessionRefName(d, { id: "0000aaaa-unknown", source: "codex" }).resolved).toBe(false);
  expect(sessionRefName(undefined, { id: a.id, source: a.source }).resolved).toBe(false);
});
