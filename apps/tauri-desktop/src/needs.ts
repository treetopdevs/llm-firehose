import type { AttentionEvidence, AttentionSession } from "./api";
import { stateFresh } from "./spark";

// Who needs you, decided once from /attention so every view agrees with the
// strip: only a captured request or failure the engine still holds pending.

/** The source's own clock when captured, else the envelope time. */
export function evidenceTime(ev: AttentionEvidence | undefined): number {
  return ev ? Date.parse(ev.source_time ?? ev.time) : NaN;
}

/** A pending episode that is still plausible; days-old requests do not lead. */
export function pendingNow(s: AttentionSession, nowMs: number): boolean {
  const since = evidenceTime(s.pending);
  if (!Number.isFinite(since)) return false;
  const last = evidenceTime(s.last);
  return stateFresh("needs_input", Number.isFinite(last) ? Math.max(since, last) : since, nowMs);
}

export type Waiting = { since: number; source: string; id: string };

/** The one queue order for who needs you: oldest request first, ties by source then id. */
export function waitOrder(a: Waiting, b: Waiting): number {
  return a.since - b.since ||
    (a.source < b.source ? -1 : a.source > b.source ? 1 :
      a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
}

/** New activity on another turn cannot move a waiting episode ahead in line. */
export function oldestPending(a: AttentionSession, b: AttentionSession): number {
  return waitOrder(
    { since: evidenceTime(a.pending), source: a.source, id: a.id },
    { since: evidenceTime(b.pending), source: b.source, id: b.id },
  );
}

export function isFailure(s: AttentionSession): boolean {
  return s.pending?.kind === "failure" || s.state === "failed";
}

/**
 * The one place a session state becomes words. Casing is presentational (the
 * .badge/.state CSS uppercases it); the words are the same on every surface.
 */
export function stateWord(state: string): string {
  if (state === "needs_input") return "needs you";
  return state;
}

/** "needs you" or "failed" for a live pending episode, else the reported state in the same words. */
export function needsLabel(s: AttentionSession, nowMs: number): string {
  if (!pendingNow(s, nowMs)) return stateWord(s.state);
  return isFailure(s) ? stateWord("failed") : stateWord("needs_input");
}

/** `1 needs you`, `3 need you`. */
export function needYouCount(n: number): string {
  return `${n} ${n === 1 ? "needs" : "need"} you`;
}
