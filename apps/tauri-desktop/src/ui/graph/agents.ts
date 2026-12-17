import type { AttentionSession } from "../../api";
import { sessionName } from "../../format";
import { sessionRefKey, touchesRange, type Scope } from "../../scope";
import type { Snapshot } from "./api";
import type { AgentInfo } from "./canvas";
import type { AgentRow } from "./inspector";
import type { TimelineState } from "./model";
import { aggregateState, sessionState, sessionStateWord, stateRank } from "./names";

interface AgentContext {
  repo: string;
  sessions: readonly AttentionSession[];
  timeline: Pick<TimelineState, "event" | "association">;
  snapshot?: {
    repository: { vcs: string };
    workspaces: readonly { id: string }[];
    attention_associations?: Snapshot["attention_associations"];
  };
}

type Range = { from?: number; to?: number };

/** Hosted: whether the session's last activity falls in the window (halo, counts). Standalone: always. */
function inWindow(s: AttentionSession, range?: Range): boolean {
  const t = Date.parse(s.last?.source_time ?? s.last?.time ?? s.last_observed_at ?? "");
  return touchesRange(t, t, range);
}

function sessionAssociation({ timeline, snapshot, repo }: AgentContext, s: AttentionSession) {
  const last = s.last?.event_id ? timeline.event(s.last.event_id) : undefined;
  if (last && (last.repo_id || last.jj_repo_id))
    return timeline.association(last, repo);
  const observed = snapshot?.attention_associations?.[sessionRefKey(s.source, s.id)];
  return (
    (observed?.event_id === s.last?.event_id ? observed : undefined) ?? {
      repo_id: snapshot?.repository.vcs === "git" ? s.repo_id : s.jj_repo_id,
      workspace_id:
        snapshot?.repository.vcs === "git"
          ? s.worktree_id
          : s.jj_workspace_id,
    }
  );
}

export function scopedSessions(ctx: AgentContext, workspace: string, range?: Range) {
  return ctx.sessions.filter((s) => {
    if (!inWindow(s, range)) return false;
    const a = sessionAssociation(ctx, s);
    return a.repo_id === ctx.repo && (!workspace || a.workspace_id === workspace);
  });
}

export function deriveAgents(ctx: AgentContext, now: number, range?: Range) {
  const { sessions, snapshot, repo } = ctx;
  const known = new Set((snapshot?.workspaces ?? []).map((w) => w.id));
  const agentSessions = new Map<string, AttentionSession[]>();
  let unassigned = 0;
  for (const s of sessions) {
    if (!inWindow(s, range)) continue;
    const a = sessionAssociation(ctx, s);
    if (a.repo_id !== repo) continue;
    if (!a.workspace_id || !known.has(a.workspace_id)) {
      unassigned++;
      continue;
    }
    const list = agentSessions.get(a.workspace_id);
    if (list) list.push(s);
    else agentSessions.set(a.workspace_id, [s]);
  }
  const agentInfo = new Map<string, AgentInfo>();
  for (const [id, list] of agentSessions)
    agentInfo.set(id, {
      state: aggregateState(list.map((s) => sessionState(s, now))),
      count: list.length,
    });
  return { agentInfo, agentSessions, unassigned };
}

export function agentRows(sessions: readonly AttentionSession[], now: number): AgentRow[] {
  return sessions
    .map((s) => ({
      source: s.source,
      id: s.id,
      name: sessionName(s),
      state: sessionState(s, now),
      word: sessionStateWord(s, now),
      uncertainty: s.uncertainty,
    }))
    .sort(
      (a, b) =>
        stateRank(b.state) - stateRank(a.state) ||
        a.source.localeCompare(b.source) ||
        a.id.localeCompare(b.id),
    );
}

// Scope membership includes sessions outside the visible time window.
export function memberKeys(ctx: AgentContext, sc: Scope): Set<string> | undefined {
  const { sessions, snapshot, repo } = ctx;
  if (!sc.project && !sc.worktree) return undefined;
  if ((sc.project ?? repo) !== repo || !repo) return undefined;
  const known = snapshot ? new Set(snapshot.workspaces.map((w) => w.id)) : undefined;
  const out = new Set<string>();
  for (const s of sessions) {
    const a = sessionAssociation(ctx, s);
    if (a.repo_id !== repo) continue;
    if (sc.worktree) {
      if (a.workspace_id !== sc.worktree) continue;
      if (known && !known.has(a.workspace_id)) continue;
    }
    out.add(sessionRefKey(s.source, s.id));
  }
  return out;
}
