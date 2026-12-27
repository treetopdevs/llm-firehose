import { el } from "../../dom";
import type { Row } from "./model";
import type { Review } from "./review";

// Extend the existing review record. Never persist a full revision: it contains
// captured excerpts, paths and titles. Early v1 records have only state/scope/event.
type Saved = {
  session?: string;
  through?: number;
  watching?: boolean;
  later?: boolean;
  state?: Exclude<Review, "Ready to review">;
  scope?: string;
  event?: string;
  at?: number;
  events?: number;
  pending?: string;
  observed?: string;
};
const prefix = "firehose.review.v1.";
export const filters = {
  all: "All",
  todo: "To review",
  updated: "Updated",
  watching: "Watching",
  later: "Later",
  reviewed: "Reviewed",
};
export type ReviewFilter = keyof typeof filters;
export type ReviewInfo = ReturnType<typeof reviewInfo>;
export let reviewVersion = 0;

function read(key: string): Saved {
  const data = JSON.parse(localStorage.getItem(prefix + key) ?? "{}");
  if (!data || typeof data !== "object" || Array.isArray(data)) throw Error();
  if (
    data.state !== undefined &&
    !["Reviewed", "Reopened", "Archived"].includes(data.state)
  )
    throw Error();
  return data;
}
const scope = (row: Row) =>
  JSON.stringify(row.assignment?.followups.map((p) => p.id) ?? []);

// Work may have been saved before its prompts were loaded. Associate that
// session record with the last request known at the snapshot's time only.
export function reviewedThrough(key: string) {
  try {
    return read(key).through;
  } catch {
    return undefined;
  }
}

const recordKey = (row: Row) =>
  row.assignment?.sessionReview ? row.assignment.sessionKey : row.key;

export function savedSessions() {
  const sessions = new Set<string>();
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i);
      if (!key?.startsWith(prefix)) continue;
      try {
        const s = read(key.slice(prefix.length));
        if ((s.watching || s.later) && s.session) sessions.add(s.session);
      } catch {
        continue;
      }
    }
  } catch {
    /* Storage may be unavailable. */
  }
  return sessions;
}

function differences(row: Row, prior: Saved) {
  const changes: string[] = [];
  if (!prior.state) return changes;
  if (scope(row) !== prior.scope) changes.push("Follow-ups changed");
  // Activity from the current assignment never reopens all its predecessors.
  if (row.assignment?.earlier) return changes;
  const s = row.session;
  const pending = s.pending?.event_id ?? "";
  if (prior.pending !== undefined && pending !== prior.pending)
    changes.push(
      pending
        ? s.pending?.kind === "failure"
          ? "Failure reported"
          : "New request"
        : "Request no longer pending",
    );
  if (typeof prior.observed === "string" && s.state !== prior.observed)
    changes.push(
      prior.observed.replaceAll("_", " ") +
        " → " +
        s.state.replaceAll("_", " "),
    );
  const count = s.events - (prior.events ?? s.events);
  if (count > 0) changes.push(count + " new event" + (count === 1 ? "" : "s"));
  else if (s.last.event_id !== prior.event || count < 0)
    changes.push("Activity changed");
  return changes;
}

export function reviewInfo(row: Row) {
  let saved: Saved = {};
  try {
    saved = read(recordKey(row));
  } catch {
    /* Never hide work on a failed read. */
  }
  const changes = differences(row, saved);
  const updated =
    changes.length > 0 &&
    (saved.state === "Reviewed" || saved.state === "Archived");
  const state = !changes.length ? saved.state : undefined;
  const reviewed = state === "Reviewed" || state === "Archived";
  const watching = saved.watching === true;
  const later = saved.later === true;
  return {
    state,
    changes,
    at: saved.at,
    matches: {
      all: true,
      watching,
      later,
      reviewed,
      updated,
      todo: !later && !reviewed,
    },
    label: [
      watching && "Watching",
      later && "Saved for later",
      updated ? "Updated since review" : reviewed && "Reviewed",
    ]
      .filter(Boolean)
      .join(" · "),
  };
}

type Action = NonNullable<Saved["state"]> | "watch" | "later";
export function saveReview(row: Row, action: Action) {
  const key = recordKey(row);
  const value = read(key);
  value.session = row.assignment?.sessionKey ?? row.key;
  if (!row.assignment?.prompt) value.through = row.at;
  if (action === "watch") value.watching = !value.watching;
  else if (action === "later") value.later = !value.later;
  else {
    const s = row.session;
    Object.assign(value, {
      state: action,
      scope: scope(row),
      event: s.last.event_id,
      events: s.events,
      at: Date.now(),
      pending: s.pending?.event_id ?? "",
      observed: s.state,
      later: false,
    });
  }
  if (!value.state && !value.later && !value.watching)
    localStorage.removeItem(prefix + key);
  else localStorage.setItem(prefix + key, JSON.stringify(value));
  reviewVersion++;
}

export function reviewControls(
  row: Row,
  info: ReviewInfo,
  fresh: boolean,
  refresh: () => void,
  allowArchive: boolean,
) {
  const box = el("div", {
    class: "review-actions",
    role: "group",
    "aria-label": "Assignment review",
  });
  const { reviewed, watching, later, updated } = info.matches;
  const details = [
    row.review ?? (reviewed ? "Reviewed" : undefined),
    later && "Saved for later",
  ];
  if (info.at && (reviewed || updated)) {
    const date = new Date(info.at).toLocaleString([], {
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
    });
    details.push(updated ? "Last reviewed " + date : date);
  }
  if (details.some(Boolean))
    box.append(
      el("div", { class: "quiet" }, details.filter(Boolean).join(" · ")),
    );
  if (updated) {
    box.append(
      el(
        "div",
        { class: "review-delta" },
        "Since review · " + info.changes.join(" · "),
      ),
    );
    if (
      !row.assignment?.earlier &&
      row.session.last.summary &&
      row.session.last.summary !== row.request
    )
      box.append(
        el("div", { class: "review-latest" }, row.session.last.summary),
      );
  }
  const error = el("div", { role: "status" });
  function add(key: string, text: string, action: Action, pressed?: boolean) {
    const b = el("button", { type: "button", "data-key": key }, text);
    if (pressed !== undefined) b.setAttribute("aria-pressed", String(pressed));
    b.onclick = () => {
      try {
        saveReview(row, action);
      } catch {
        error.textContent = "Could not save review on this device.";
        return;
      }
      refresh();
    };
    box.append(b);
    return b;
  }
  if (reviewed) add("reopen", "Reopen", "Reopened");
  else {
    const mark = add("mark-reviewed", "Mark reviewed", "Reviewed");
    if (!fresh) {
      mark.disabled = true;
      mark.title = "Waiting for a fresh snapshot";
    }
  }
  add("watch", watching ? "Unwatch" : "Watch", "watch", watching);
  const defer = add(
    "later",
    later ? "Remove from later" : "Save for later",
    "later",
    later,
  );
  defer.title =
    "Keep in Later until reviewed or removed. Requests stay in Needs you.";
  if (
    allowArchive &&
    row.assignment?.prompt &&
    !row.needs &&
    row.state !== "snoozed" &&
    info.state !== "Archived"
  )
    add("archive", "Archive", "Archived").disabled = !fresh;
  box.append(error);
  return box;
}
