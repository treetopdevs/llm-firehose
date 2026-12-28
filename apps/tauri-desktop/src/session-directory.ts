// One shared answer to "what is this session called?". Sessions arrive from
// /sessions and /attention at different times; the directory remembers them by
// source and id so a bare ref (scope crumb, lens head) can be named without a
// fetch of its own. A load never overwrites what was remembered after it began.
import { sessionName, sessionRefLabel, shortId } from "./format";
import type { SessionLike } from "./format";
import { sessionRefKey } from "./scope";

export type SessionRefLike = { id: string; source?: string };

export interface SessionDirectory {
  name(s: SessionLike): string;
  remember(list: readonly SessionLike[]): void;
  /** A ref with a source is exact; an id alone resolves only when one source holds it. */
  lookup(ref: SessionRefLike): SessionLike | undefined;
  subscribe(fn: () => void): () => void;
  /** Asks the loader (at most once per 10 s) for a ref nothing has named yet. */
  ensure(ref: SessionRefLike): void;
}

const COOLDOWN_MS = 10_000;
const same = (a: SessionLike, b: SessionLike) =>
  a.title === b.title && a.agent === b.agent && a.repo === b.repo && a.cwd === b.cwd && a.first_time === b.first_time && a.last_time === b.last_time;

export function createSessionDirectory(
  loader?: () => Promise<readonly SessionLike[]>,
  now: () => number = Date.now,
): SessionDirectory {
  const entries = new Map<string, { s: SessionLike; gen: number }>();
  const byId = new Map<string, Set<string>>();
  // Index both the friendly label and the short reference. UUIDs can share
  // prefixes, particularly when several agents started at the same time.
  const counts = new Map<string, number>();
  const prefix = (s: SessionLike) => JSON.stringify([s.source, shortId(s.id)]);
  const suffix = (s: SessionLike) => JSON.stringify([s.source, s.id.slice(-8)]);
  function index(s: SessionLike, delta: number) {
    for (const field of ["name:" + sessionName(s), "head:" + prefix(s), "tail:" + suffix(s)]) {
      const count = (counts.get(field) ?? 0) + delta;
      if (count) counts.set(field, count);
      else counts.delete(field);
    }
  }
  function name(s: SessionLike): string {
    const known = lookup(s) ?? s;
    const label = sessionName(known);
    if ((counts.get("name:" + label) ?? 0) < 2) return label;
    const id = (counts.get("head:" + prefix(known)) ?? 0) < 2 ? shortId(known.id)
      : counts.get("tail:" + suffix(known)) === 1 ? `…${known.id.slice(-8)}` : known.id;
    return `${label} · ${known.source} ${id}`;
  }
  const subs = new Set<() => void>();
  let counter = 0;
  let loading = false;
  let lastStart = -Infinity;

  /** Stores one entry; true when the visible data changed. */
  function put(s: SessionLike, gen: number): boolean {
    const k = sessionRefKey(s.source, s.id);
    const prev = entries.get(k);
    // An entry without first_time, last_time or title (an /attention row) never erases one a /sessions row supplied.
    const merged = { ...s };
    for (const f of ["first_time", "last_time", "title"] as const)
      if (merged[f] === undefined && prev?.s[f] !== undefined) merged[f] = prev.s[f];
    if (!prev || sessionName(prev.s) !== sessionName(merged)) {
      if (prev) index(prev.s, -1);
      index(merged, 1);
    }
    entries.set(k, { s: merged, gen });
    let set = byId.get(s.id);
    if (!set) byId.set(s.id, (set = new Set()));
    set.add(s.source);
    return !prev || !same(prev.s, merged);
  }

  function lookup(ref: SessionRefLike): SessionLike | undefined {
    if (ref.source !== undefined) return entries.get(sessionRefKey(ref.source, ref.id))?.s;
    const sources = byId.get(ref.id);
    if (!sources || sources.size !== 1) return undefined;
    return entries.get(sessionRefKey([...sources][0]!, ref.id))?.s;
  }

  function notify() {
    for (const fn of [...subs]) fn();
  }

  return {
    remember(list) {
      let changed = false;
      for (const s of list) if (put(s, ++counter)) changed = true;
      if (changed) notify();
    },
    lookup, name,
    subscribe(fn) {
      subs.add(fn);
      return () => void subs.delete(fn);
    },
    ensure(ref) {
      const known = lookup(ref);
      if (!loader || loading || (known && sessionRefLabel(ref, known).resolved)) return;
      const t = now();
      if (t - lastStart < COOLDOWN_MS) return;
      lastStart = t;
      loading = true;
      const startGen = counter;
      let pending: Promise<readonly SessionLike[]>;
      try {
        pending = loader();
      } catch {
        loading = false;
        return;
      }
      pending.then(
        (list) => {
          loading = false;
          let changed = false;
          for (const s of list) {
            const prev = entries.get(sessionRefKey(s.source, s.id));
            if (prev && prev.gen > startGen) continue;
            if (put(s, ++counter)) changed = true;
          }
          if (changed) notify();
        },
        () => {
          loading = false;
        },
      );
    },
  };
}

/**
 * The name for a bare reference, as every list shows it: the directory\u0027s name (which tells sessions sharing a
 * title apart) when it knows the session, else the short id flagged unresolved. No view should name a session any other way.
 */
export function sessionRefName(directory: SessionDirectory | undefined, ref: SessionRefLike): { label: string; resolved: boolean } {
  const known = directory?.lookup(ref);
  const named = sessionRefLabel(ref, known);
  if (known && directory) named.label = directory.name(known);
  return named;
}
