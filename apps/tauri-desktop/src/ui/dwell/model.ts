import type { AttentionSession } from "../../api";
import { evidenceTime } from "../../needs";
import { stateFresh } from "../../spark";

export type LiveSession = { s: AttentionSession; since: number; last: number };

/**
 * Sessions still worth showing: the freshness rule behind every live view. A
 * pending request or failure is measured from when it was captured and stays
 * plausible as long as a waiting session does; any other session needs recent
 * evidence for its reported state. Input order is preserved.
 */
export function liveSessions(sessions: readonly AttentionSession[], nowMs: number): LiveSession[] {
  const live: LiveSession[] = [];
  for (const s of sessions) {
    if (!s.id) continue;
    const last = evidenceTime(s.last);
    const since = s.pending ? evidenceTime(s.pending) : last;
    if (!Number.isFinite(since)) continue;
    // A pending episode stays plausible as long as a waiting session does.
    const freshness = s.pending ? "needs_input" : s.state;
    const lastOrSince = Number.isFinite(last) ? last : since;
    if (!stateFresh(freshness, Math.max(since, lastOrSince), nowMs)) {
      continue;
    }
    live.push({ s, since, last: lastOrSince });
  }
  return live;
}

/** Sessions are scoped by source and native id, as /attention scopes them. */
export function sessionKey(s: AttentionSession): string {
  return JSON.stringify([s.source, s.id]);
}
