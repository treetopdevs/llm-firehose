import { sessionRefKey } from "../../scope";
import type { AttentionSession } from "../../api";
import { sessionName, projectName, worktreeName } from "../../format";
import { pendingNow, needsLabel, oldestPending } from "../../needs";
import { stateFresh } from "../../spark";

export type Grouping =
  "Urgency" | "Objectives" | "Agents" | "Worktrees" | "Catch up";
export type Row = {
  review?: import("./review").Review;
  assignment?: import("./assignments").Assignment;
  key: string;
  agent: string;
  title: string;
  checkout: string;
  place: string;
  state: string;
  observedState: string;
  needs: boolean;
  at: number;
  last: string;
  request?: string;
  revision: string;
  session: AttentionSession;
};

export function fromLocal(
  s: AttentionSession,
  now: number,
  snoozed: boolean,
  name: (s: AttentionSession) => string = sessionName,
): Row {
  const at = Date.parse(s.last.source_time ?? s.last.time);
  const pending = pendingNow(s, now);
  const needs = pending && !snoozed;
  const stale =
    ["working", "needs_input"].includes(s.state) &&
    !stateFresh(s.state, at, now);
  const repo = s.repo || s.repo_id;
  const tree = s.worktree_id || s.cwd;
  const observedState = pending
    ? needsLabel(s, now)
    : stale || s.state === "needs_input"
      ? "unknown"
      : s.state || "unknown";
  return {
    key: sessionRefKey(s.source, s.id),
    agent: s.agent || s.source,
    title: name(s),
    checkout: tree ? JSON.stringify([s.repo_id || s.repo, tree]) : "",
    place:
      [
        repo && projectName(repo).label,
        tree && worktreeName(s.cwd || tree).label,
      ]
        .filter(Boolean)
        .join(" / ") || "Location unknown",
    observedState,
    state: pending && snoozed ? "snoozed" : observedState,
    needs,
    at,
    last: s.last.summary || s.last.kind,
    request: pending ? s.pending?.summary : undefined,
    revision: JSON.stringify([
      s.last.event_id,
      s.last.summary,
      s.pending?.summary,
      s.cwd,
      tree,
      s.events,
      s.pending?.event_id,
      s.pending?.episode_id,
      s.pending?.source_time ?? s.pending?.time,
      s.state,
      s.title,
      s.uncertainty,
    ]),
    session: s,
  };
}

export function changes(before: Row[], after: Row[]) {
  const previous = new Map(before.map((r) => [r.key, r]));
  const delta = new Map<string, string>();
  for (const row of after) {
    const prev = previous.get(row.key);
    if (!prev) delta.set(row.key, "New session");
    else if (
      prev.revision !== row.revision ||
      prev.observedState !== row.observedState
    ) {
      const prior = prev.observedState;
      const state = row.observedState;
      delta.set(row.key, prior === state ? "Updated" : prior + " → " + state);
    }
  }
  return delta;
}

export function groups(
  view: Grouping,
  rows: Row[],
  delta: Map<string, string>,
) {
  const buckets = new Map<string, { label: string; rows: Row[] }>();
  for (const r of [...rows].sort(
    (a, b) =>
      Number(b.needs) - Number(a.needs) ||
      (a.needs ? oldestPending(a.session, b.session) : b.at - a.at),
  )) {
    const label =
      view === "Objectives"
        ? r.assignment?.objective || r.title
        : view === "Agents"
          ? r.agent
          : view === "Urgency"
            ? r.needs
              ? "Needs you"
              : r.review ?? (r.state === "working"
                ? "Working"
                : r.assignment?.earlier
                  ? "Earlier requests"
                  : "Other assignments")
            : view === "Worktrees"
              ? r.place
              : delta.has(r.key)
                ? "New or changed"
                : "No captured change";
    const key =
      view === "Objectives" && !r.assignment?.custom
        ? r.assignment?.sessionKey || r.key
        : view === "Worktrees"
          ? r.checkout || r.key
          : label;
    if (!buckets.has(key)) buckets.set(key, { label, rows: [] });
    buckets.get(key)!.rows.push(r);
  }
  const order = [
    "Needs you",
    "Reopened",
    "Ready to review",
    "Working",
    "Other assignments",
    "Earlier requests",
    "Reviewed",
    "Archived",
    "New or changed",
    "No captured change",
  ];
  const result = [...buckets.values()];
  if (view === "Catch up")
    for (const g of result) g.rows.sort((a, b) => b.at - a.at);
  return view === "Worktrees"
    ? result
    : result.sort((a, b) => order.indexOf(a.label) - order.indexOf(b.label));
}
