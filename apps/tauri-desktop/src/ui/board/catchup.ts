import type { FirehoseEvent } from "../../api";
import { sessionRefKey } from "../../scope";
import type { Row } from "./model";

type Note = { id: string; at: number; text: string; kind: string };
type Story = {
  states: string[];
  notes: Note[];
  errors: number;
  resumed?: boolean;
  reply?: string;
  progress?: string;
  omitted: number;
  revision?: string;
  observed?: string;
  // The last state change came from time passing, with no new event.
  quiet?: boolean;
};
// A re-emitted request keeps its episode, so it is still the same request.
const asking = (r: Row) =>
  r.session.pending && (r.needs || r.state === "snoozed")
    ? (r.session.pending.episode_id ?? r.session.pending.event_id)
    : undefined;
const excerpt = (value: unknown) =>
  typeof value === "string"
    ? value.replace(/\s+/g, " ").trim().slice(0, 300)
    : "";

function replyOf(ev: FirehoseEvent) {
  if (
    ev.source === "codex" &&
    (ev.name === "task_complete" || ev.name === "Stop")
  )
    return excerpt(ev.payload?.output);
  if (ev.source === "claude-code" && ev.name === "Stop" && ev.raw) {
    try {
      return excerpt(JSON.parse(ev.raw).last_assistant_message);
    } catch {
      return "";
    }
  }
  return ev.category === "message" ? excerpt(ev.payload?.message) : "";
}

// A mark belongs to this window. Keep small excerpts and ids for drill-down,
// never the raw events or one history request per session.
export function createCatchup() {
  const stories = new Map<string, Story>();
  const seen = new Set<string>();
  let since: number | undefined;
  let incomplete = false;
  let initial = new Set<string>();
  // The request each session was waiting on at the mark. Kept apart from
  // `seen`, which is evicted.
  const waiting = new Map<string, string>();
  function story(key: string) {
    let s = stories.get(key);
    if (!s) {
      s = { states: [], notes: [], errors: 0, omitted: 0 };
      stories.set(key, s);
    }
    return s;
  }
  function state(s: Story, value: string) {
    if (s.states.at(-1) === value) return;
    s.states.push(value);
    if (s.states.length > 10) {
      s.states.splice(1, 1);
      s.omitted++;
    }
  }
  function note(s: Story, n: Note) {
    if (s.notes.some((x) => x.id === n.id)) return;
    s.notes.push(n);
    if (s.notes.length > 12) {
      const disposable = s.notes.findIndex(
        (n) =>
          ![
            "Error",
            "Request",
            "Response",
            "failed",
            "needs you",
            "End recorded",
          ].includes(n.kind),
      );
      s.notes.splice(disposable < 0 || disposable === 12 ? 0 : disposable, 1);
      s.omitted++;
    }
  }
  function mark(rows: Row[], now: number) {
    since = now;
    incomplete = false;
    stories.clear();
    seen.clear();
    waiting.clear();
    initial = new Set(rows.map((r) => r.key));
    for (const r of rows) {
      const s = story(r.key);
      state(s, r.observedState);
      s.revision = r.revision;
      s.observed = r.observedState;
      const request = asking(r);
      if (request) waiting.set(r.key, request);
      seen.add(r.key + "\0" + r.session.last.event_id);
      if (r.session.pending)
        seen.add(r.key + "\0" + r.session.pending.event_id);
    }
  }
  function sample(rows: Row[], now: number, fresh: boolean) {
    if (!fresh) {
      if (since !== undefined) incomplete = true;
      return;
    }
    if (since === undefined) {
      mark(rows, now);
      return;
    }
    for (const r of rows) {
      const s = story(r.key);
      if (s.revision === r.revision && s.observed === r.observedState)
        continue;
      // Time alone can change the state: a session with no new event goes
      // stale. Record the state, but there is no new event to cite.
      const timeOnly = s.revision === r.revision;
      const prior = s.states.at(-1);
      s.revision = r.revision;
      s.observed = r.observedState;
      state(s, r.observedState);
      s.quiet = timeOnly;
      if (timeOnly) continue;
      const evidence = r.request ? r.session.pending! : r.session.last;
      if (
        prior !== r.observedState &&
        !s.notes.some((n) => n.id === evidence.event_id)
      ) {
        if (r.observedState === "failed") {
          s.errors++;
          s.resumed = false;
        }
        if (s.errors && r.observedState === "working") s.resumed = true;
        note(s, {
          id: evidence.event_id,
          at: Date.parse(evidence.time),
          kind: r.observedState,
          text: r.request || r.last,
        });
      }
    }
  }
  function observe(ev: FirehoseEvent) {
    // Synthetic state.transition frames have only a native id, shared across adapters.
    if (
      since === undefined ||
      !ev.id ||
      !ev.session_id ||
      ev.source === "firehose"
    )
      return false;
    const key = sessionRefKey(ev.source, ev.session_id);
    const identity = key + "\0" + ev.id;
    if (seen.has(identity)) return;
    const at = Date.parse(ev.capture_time || ev.time);
    if (!Number.isFinite(at) || at < since) return;
    if (seen.size >= 50000) {
      incomplete = true;
      seen.delete(seen.values().next().value!);
    }
    seen.add(identity);
    if (stories.size >= 10000 && !stories.has(key)) {
      incomplete = true;
      return;
    }
    const s = story(key);
    s.quiet = false;
    const reply = replyOf(ev);
    const error = ev.category === "error" || ev.severity === "error";
    const progress = ["file", "shell", "tool", "prompt", "message"].includes(
      ev.category,
    );
    const permission = ev.category === "permission";
    const answered =
      permission &&
      ["permission.replied", "PermissionDenied", "ElicitationResult"].includes(
        ev.name ?? "",
      );
    const ended =
      ev.category === "session" &&
      [
        "Stop",
        "SessionEnd",
        "task_complete",
        "session.idle",
        "session.deleted",
      ].includes(ev.name ?? "");
    if (!progress && !error && !permission && !ended) return;
    if (error) {
      if (!s.notes.some((n) => n.id === ev.id)) s.errors++;
      s.resumed = false;
    } else if (s.errors && progress) s.resumed = true;
    if (permission && !answered) state(s, "needs you");
    else if (ended) state(s, "done");
    else if (
      answered ||
      (!error && progress && s.states.at(-1) !== "needs you")
    )
      state(s, "working");
    const kind = error
      ? "Error"
      : permission
        ? answered
          ? "Response"
          : "Request"
        : ended
          ? "End recorded"
          : ev.category;
    const text = reply || excerpt(ev.summary) || ev.name || ev.category;
    if (reply) s.reply = reply;
    if (progress && !error) s.progress = text;
    note(s, { id: ev.id, at, kind, text });
    return true;
  }
  function label(r: Row) {
    const s = stories.get(r.key);
    if (!s) return;
    const parts = [];
    if (!initial.has(r.key)) parts.push("New session");
    if (s.states.length > 1) parts.push(s.states.join(" → "));
    if (s.errors) parts.push(s.errors + " error" + (s.errors === 1 ? "" : "s"));
    if (s.resumed) parts.push("Activity resumed");
    if (!parts.length && s.notes.length) parts.push("Activity");
    return parts.join(" · ");
  }
  function sections(rows: Row[], delta: Map<string, string>) {
    const groups = [
      "Newly waiting on you",
      "Still waiting on you",
      "Reported finished",
      "Errors observed",
      "Went quiet",
      "Still working",
      "Other changes",
      "Unchanged",
    ].map((label) => ({ label, rows: [] as Row[] }));
    let asked = 0,
      finished = 0,
      errors = 0,
      working = 0;
    for (const r of rows) {
      const s = stories.get(r.key);
      const done =
        r.observedState === "done" &&
        s?.states.includes("done") &&
        (s.states.length > 1 || !initial.has(r.key));
      const failed = !!s?.errors;
      const active = r.observedState === "working";
      const fresh = r.needs && waiting.get(r.key) !== asking(r);
      const quiet = r.observedState === "unknown" && !!s?.quiet;
      if (fresh) asked++;
      if (done) finished++;
      if (failed) errors++;
      if (active) working++;
      groups[
        fresh
          ? 0
          : r.needs
            ? 1
            : done
              ? 2
              : failed
                ? 3
                : quiet
                  ? 4
                  : !delta.has(r.key)
                    ? 7
                    : active
                      ? 5
                      : 6
      ].rows.push(r);
    }
    return {
      groups: groups.filter((g) => g.rows.length),
      asked,
      finished,
      errors,
      working,
    };
  }
  return {
    mark,
    sample,
    observe,
    label,
    sections,
    get: (key: string) => stories.get(key),
    get incomplete() {
      return incomplete;
    },
  };
}
