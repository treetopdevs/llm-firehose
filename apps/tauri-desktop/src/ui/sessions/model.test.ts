import { expect, test } from "vitest";
import { rowsInScope, deriveSessions, sessionActivity } from "./model";

const now = Date.UTC(2026, 10, 1);
const time = new Date(now).toISOString();
const old = new Date(0).toISOString();
const listed = { source: "a", id: "1", first_time: old, last_time: old, events: 3, title: "A" };
const last = { event_id: "e", source: "b", kind: "tool", summary: "", time, observed_at: time };
const waiting = { source: "b", id: "1", state: "needs_input", events: 1, last, pending: last };
const attended = new Map([["b\u00001", waiting]]);
const window = { from: now - 100, to: now };

test("a waiting sibling keeps an aggregate visible without lending its status", () => {
  const result = deriveSessions({ window }, [listed], attended, undefined, now);
  expect(result.all).toMatchObject([{ s: listed, status: { unknown: true, needs: false } }]);
});

test("worktree rows recover missing sources and apply the range per source", () => {
  const refs = ["a", "b"].map(source => ({ source, session_id: "1", first_time: old, last_time: old, events: 1 }));
  const rows = rowsInScope(refs, [listed], attended);
  expect(rows.map(s => [s.source, s.title, s.events])).toEqual([["a", "A", 1], ["b", undefined, 1]]);
  const result = deriveSessions({ window, worktree: "w" }, rows, attended, undefined, now);
  expect(result.all).toMatchObject([{ s: { source: "b" }, status: { needs: true } }]);
});

test("activity merges native ids only outside worktrees", () => {
  const events = ["a", "b"].map(source => ({ source, time, id: source, session_id: "1", category: "tool", status: "ok" }));
  const aggregate = sessionActivity(events, false, now);
  const separate = sessionActivity(events, true, now);
  expect(aggregate.scale).toBe(2);
  expect(separate.scale).toBe(1);
  expect(separate.buckets(listed).at(-1)).toBe(1);
});

test("waiting rows queue as Board does and a snoozed request stops leading", () => {
  const row = (source: string, id: string) => ({ source, id, first_time: time, last_time: time, events: 1 });
  const asks = (source: string, id: string) => ({ ...waiting, source, id });
  const rows = [row("codex", "a"), row("claude-code", "b"), row("codex", "c")];
  const inbox = new Map(rows.map((r) => [r.source + "\u0000" + r.id, asks(r.source, r.id)]));
  const order = (snoozed?: (a: { id: string }) => boolean) =>
    deriveSessions({ window, worktree: "w" }, rows, inbox, undefined, now, snoozed).all.map(({ s, status }) => [s.id, status.label, status.needs]);
  expect(order()).toEqual([["b", "needs you", true], ["a", "needs you", true], ["c", "needs you", true]]);
  expect(order((a) => a.id === "b")).toEqual([["a", "needs you", true], ["c", "needs you", true], ["b", "snoozed", false]]);
  // A snoozed request is still pending: the range does not hide its session.
  const stale = { ...row("codex", "a"), first_time: old, last_time: old };
  const kept = deriveSessions({ window, worktree: "w" }, [stale], inbox, undefined, now, () => true).all;
  expect(kept.map(({ s, status }) => [s.id, status.label])).toEqual([["a", "snoozed"]]);
  expect(deriveSessions({ window }, [stale], inbox, undefined, now, () => true).all).toHaveLength(1);
});
