import type { AttentionSession, FirehoseEvent, SessionSummary, WorktreeSessionRef } from "../../api";
import { workspaceKey } from "../../format";
import { evidenceTime, needsLabel, pendingNow, stateWord, waitOrder } from "../../needs";
import { scopeRange, sessionRefKey, touchesRange, type Scope, type SessionRef } from "../../scope";
import { bucketCountsByKey } from "../../spark";
import type { CellScope } from "../workspace/model";

export type Status = {
  label: string;
  /** No evidence of its state was captured: drawn as unknown, with a reason (MS-10). */
  unknown?: boolean;
  needs: boolean;
  /** A live pending episode, snoozed or not: it keeps the row in view. */
  pending?: boolean;
  /** When the oldest live pending episode was captured. */
  since: number;
  text?: string;
};

/**
 * A row joins only its own source's /attention entry. /sessions keys rows by native id
 * alone with the first event's source (projection ix.sessions), while /attention keys by
 * (source, id): another agent sharing the id has no row of its own and shows in the Needs
 * you inbox only, never on this row. An entry /attention does not know (legacy history,
 * or /attention down) is "unknown", never "needs you".
 */
function statusOf(entry: AttentionSession | undefined, nowMs: number, snoozed?: (a: AttentionSession) => boolean): Status {
  if (!entry) return { label: "unknown", unknown: true, needs: false, since: NaN };
  // A snoozed request is still pending, but it does not lead or count, as on Board.
  if (pendingNow(entry, nowMs) && snoozed?.(entry)) return { label: "snoozed", needs: false, pending: true, since: NaN, text: entry.pending?.summary };
  if (pendingNow(entry, nowMs)) return { label: needsLabel(entry, nowMs), needs: true, pending: true, since: evidenceTime(entry.pending), text: entry.pending?.summary };
  return { label: stateWord(entry.state), needs: false, since: NaN };
}

function inCell(s: SessionSummary, cell: CellScope | undefined): boolean {
  return !cell || (workspaceKey(s.repo, s.cwd) === cell.where && (s.agent || s.source) === cell.agent);
}

/**
 * The rows of a selected worktree. /sessions holds one row per native id, aggregated over every
 * source. A row is proven to be one source's only when that source's attention entry accounts for
 * all its events (both count the same stream). Otherwise, including when /attention is down or
 * another project holds the other source, a member's row is rebuilt from its lifetime reference,
 * and a member with no row at all gets one the same way. Only the title is bound to the row's
 * source in the projection, so agent, repo and cwd come from the member's attention entry.
 * Elsewhere rows stay as /sessions has them.
 */
export function rowsInScope(refs: readonly WorktreeSessionRef[] | undefined, listed: readonly SessionSummary[], attended: ReadonlyMap<string, AttentionSession>): readonly SessionSummary[] {
  if (!refs) return listed;
  const fromRef = (r: WorktreeSessionRef, s: SessionSummary | undefined): SessionSummary => {
    const own = attended.get(sessionRefKey(r.source, r.session_id));
    const title = s?.title ?? own?.title;
    return {
      id: r.session_id,
      source: r.source,
      first_time: r.first_time,
      last_time: r.last_time,
      events: r.events,
      ...(own?.agent ? { agent: own.agent } : {}),
      ...(own?.repo ? { repo: own.repo } : {}),
      ...(own?.cwd ? { cwd: own.cwd } : {}),
      ...(title ? { title } : {}),
    };
  };
  const member = new Map(refs.map((r) => [sessionRefKey(r.source, r.session_id), r]));
  const have = new Set<string>();
  const kept = listed.map((s) => {
    const key = sessionRefKey(s.source, s.id);
    have.add(key);
    const r = member.get(key);
    return r && attended.get(key)?.events !== s.events ? fromRef(r, s) : s;
  });
  return [...kept, ...refs.filter((r) => !have.has(sessionRefKey(r.source, r.session_id))).map((r) => fromRef(r, undefined))];
}

export function deriveSessions(
  sc: Scope,
  scopedRows: readonly SessionSummary[],
  attended: ReadonlyMap<string, AttentionSession>,
  members: ((ref: SessionRef) => boolean) | undefined,
  now: number,
  snoozed?: (a: AttentionSession) => boolean,
) {
  const scopedAll = scopedRows
    .filter((s) => inCell(s, sc.cell) && (!members || members({ id: s.id, source: s.source })))
    .map((s) => ({ s, status: statusOf(attended.get(sessionRefKey(s.source, s.id)), now, snoozed) }));
  // A session waiting on you is never hidden by the range.
  // Outside a worktree a row stands for every source of its native id, so any of them waiting keeps it.
  const waitingIds = new Set(sc.worktree ? [] : [...attended.values()].filter((a) => statusOf(a, now, snoozed).pending).map((a) => a.id));
  const range = scopeRange(sc, now, { defaultSpan: false });
  const all = scopedAll
    .filter(({ s, status }) => status.pending || waitingIds.has(s.id) || touchesRange(Date.parse(s.first_time), Date.parse(s.last_time), range))
    .sort((a, b) => {
      if (a.status.needs !== b.status.needs) return a.status.needs ? -1 : 1;
      // Waiting rows in the one queue order; the rest by most recent activity, then id.
      if (a.status.needs) return waitOrder({ since: a.status.since, source: a.s.source, id: a.s.id }, { since: b.status.since, source: b.s.source, id: b.s.id });
      const d = Date.parse(b.s.last_time) - Date.parse(a.s.last_time);
      if (Number.isFinite(d) && d !== 0) return d;
      return a.s.id < b.s.id ? -1 : a.s.id > b.s.id ? 1 : 0;
    });
  return { scopedAll, all };
}

/** Worktree rows represent one source. Elsewhere activity spans the native id. */
export function sessionActivity(events: readonly FirehoseEvent[], inWorktree: boolean, now: number) {
  const key = (source: string, id: string) => inWorktree ? sessionRefKey(source, id) : id;
  const counts = bucketCountsByKey(events, (ev) => key(ev.source, ev.session_id!), now);
  let scale = 0;
  for (const buckets of counts.values()) {
    for (const n of buckets) scale = Math.max(scale, n);
  }
  return {
    scale,
    buckets: (s: SessionSummary) => counts.get(key(s.source, s.id)) ?? [],
  };
}
