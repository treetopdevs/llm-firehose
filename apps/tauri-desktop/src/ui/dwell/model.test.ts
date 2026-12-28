import { describe, expect, test } from "vitest";
import type { AttentionEvidence, AttentionSession } from "../../api";
import { liveSessions, sessionKey } from "./model";

const now = Date.parse("2026-10-02T12:00:00Z");
const ago = (ms: number) => new Date(now - ms).toISOString();

function evidence(over: Partial<AttentionEvidence> & { at: number }): AttentionEvidence {
  const { at, ...rest } = over;
  return {
    event_id: `e-${at}`,
    source: "claude-code",
    kind: "activity",
    summary: "edit view.go",
    time: ago(at),
    observed_at: ago(at),
    ...rest,
  };
}

function session(over: Partial<AttentionSession> & { id: string }): AttentionSession {
  return {
    source: "claude-code",
    agent: "claude",
    cwd: "/home/me/dev/app",
    events: 3,
    state: "working",
    last: evidence({ at: 60_000 }),
    ...over,
  };
}

describe("liveSessions", () => {
  test("keeps fresh sessions in input order, a pending one measured from its request", () => {
    const sessions = [
      session({ id: "fresh-pending", state: "needs_input", pending: evidence({ at: 60_000, kind: "request" }), last: evidence({ at: 30_000 }) }),
      session({ id: "old-pending", state: "needs_input", pending: evidence({ at: 3 * 24 * 3_600_000, kind: "request" }), last: evidence({ at: 3 * 24 * 3_600_000 }) }),
      session({ id: "idle-fresh", state: "idle", last: evidence({ at: 60_000 }) }),
      session({ id: "idle-old", state: "idle", last: evidence({ at: 30 * 60_000 }) }),
    ];
    const live = liveSessions(sessions, now);
    expect(live.map((l) => l.s.id)).toEqual(["fresh-pending", "idle-fresh"]);
    expect(live[0].since).toBe(now - 60_000);
    expect(live[0].last).toBe(now - 30_000);
  });

  test("prefers the source's own clock when it is captured", () => {
    const live = liveSessions([session({ id: "s", last: { ...evidence({ at: 1_000 }), source_time: ago(180_000) } })], now);
    expect(live[0].since).toBe(now - 180_000);
  });

  test("drops sessions that are no longer plausibly live", () => {
    const live = liveSessions(
      [
        session({ id: "long-quiet", last: evidence({ at: 20 * 60_000 }) }),
        session({ id: "stale-working", last: evidence({ at: 31 * 60_000 }) }),
        session({ id: "done", state: "done", last: evidence({ at: 11 * 60_000 }) }),
        session({ id: "unknown", state: "unknown", last: evidence({ at: 11 * 60_000 }) }),
        session({ id: "ghost", state: "needs_input", last: evidence({ at: 48 * 3_600_000 }), pending: evidence({ at: 48 * 3_600_000, kind: "request" }) }),
      ],
      now,
    );
    expect(live.map((l) => l.s.id)).toEqual(["long-quiet"]);
  });

  test("skips unreadable evidence instead of reporting a NaN time", () => {
    expect(liveSessions([session({ id: "bad", last: { ...evidence({ at: 0 }), time: "nonsense", observed_at: "nonsense" } })], now)).toEqual([]);
  });

  test("sessionKey scopes by source and native id", () => {
    expect(sessionKey(session({ id: "a", source: "codex" }))).toBe(JSON.stringify(["codex", "a"]));
    expect(sessionKey(session({ id: "a", source: "claude-code" }))).not.toBe(sessionKey(session({ id: "a", source: "codex" })));
  });
});
