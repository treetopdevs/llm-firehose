import { expect, test } from "vitest";
import type { AttentionSession } from "../../api";
import { deriveAgents, memberKeys, scopedSessions, agentRows } from "./agents";
import { TimelineState } from "./model";

const now = Date.UTC(2026, 10, 1);
const time = new Date(now).toISOString();
const last = { event_id: "e", source: "a", kind: "tool", summary: "", time, observed_at: time };
const active: AttentionSession = { source: "a", id: "1", events: 1, state: "working", last, repo_id: "r", worktree_id: "gone" };
const context = {
  repo: "r", timeline: new TimelineState(),
  snapshot: {
    repository: { vcs: "git" }, workspaces: [{ id: "w" }],
    attention_associations: { "a\u00001": { event_id: "e", repo_id: "r", workspace_id: "w" } },
  },
  sessions: [
    active,
    { ...active, source: "b" },
    { ...active, id: "2", worktree_id: "w", pending: last },
    { ...active, id: "3", worktree_id: "w", last: { ...last, source_time: new Date(0).toISOString() } },
  ],
};

test("windowed agents use source-specific associations while membership spans history", () => {
  const range = { from: now - 100 };
  const result = deriveAgents(context, now, range);
  expect(result.unassigned).toBe(1);
  expect(result.agentInfo.get("w")).toEqual({ count: 2, state: "attention" });
  const sessions = scopedSessions(context, "w", range);
  expect(sessions).toEqual(result.agentSessions.get("w"));
  expect(agentRows(sessions, now).map(r => r.id)).toEqual(["2", "1"]);
  expect(memberKeys(context, { worktree: "w", window: "live" })).toEqual(new Set(["a\u00001", "a\u00002", "a\u00003"]));
});
