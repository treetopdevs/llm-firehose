import type {
  AttentionSession,
  FirehoseEvent,
  SessionAutopsy,
} from "../../api";
import { sessionRefKey } from "../../scope";
import { el } from "../../dom";
import { stripControl } from "../score/model";
import { fromLocal, type Row } from "./model";
import { reviewedThrough } from "./review-history";

type Request = {
  id: string;
  text: string;
  at: number;
  turn?: number;
  continuation?: boolean;
  parent?: string | null;
};
const requestKey = (session: string, id: string) =>
  JSON.stringify([session, id]);
const historyPrefix = "firehose.requests.v1.";
const linkKey = "firehose.links.v1";
type Link = [string, string];
function endpoint(key: string) {
  let session = key,
    event = "";
  if (key.startsWith("[")) {
    try {
      const pair = JSON.parse(key);
      if (
        !Array.isArray(pair) ||
        pair.length !== 2 ||
        !pair.every((s) => typeof s === "string")
      )
        return;
      [session, event] = pair;
    } catch {
      return;
    }
  }
  const [source, id] = session.split("\u0000");
  if (source && id) return { source, id, event, session };
}
function groupRequests(items: Request[]) {
  const groups: Request[][] = [];
  const roots = new Map<string, Request[]>();
  let previous: Request[] | undefined;
  for (const p of items) {
    const target = p.parent
      ? roots.get(p.parent)
      : p.parent === undefined && p.continuation
        ? previous
        : undefined;
    const group = target ?? [];
    if (!target) groups.push(group);
    group.push(p);
    roots.set(p.id, group);
    previous = group;
  }
  return groups;
}
export type Assignment = {
  sessionReview?: boolean;
  sessionKey: string;
  original: string;
  objective: string;
  prompt?: Request;
  earlier: boolean;
  custom: boolean;
  followups: Request[];
  previous?: string;
  links: string[];
};
type Edit = { title: string; objective: string };
export function belongsTo(
  key: string,
  rowKey: string,
  a: Pick<Assignment, "earlier" | "sessionKey" | "followups">,
) {
  return (
    key === rowKey ||
    (!a.earlier && key === a.sessionKey) ||
    a.followups.some((p) => requestKey(a.sessionKey, p.id) === key)
  );
}
const prefix = "firehose.assignment.v1.";
const valid = (text: unknown): text is string =>
  typeof text === "string" &&
  !!text.trim() &&
  !/^\s*(?:<task-notification>|Update on pull request #\d+ .*which T3 Code is watching|Delegated task .*\[(completed|failed|cancelled)\]|<system-reminder>|# AGENTS\.md instructions|You are in a side chat beside)/is.test(
    text,
  ) &&
  !/^(yes|ok|okay|thanks|yeah|(?:PR\s*)?#?\d+\s+merged)[.! ]*$/i.test(
    text.trim(),
  );
const titleOf = (text: string) => {
  const line = text.trim().split("\n")[0].replace(/\s+/g, " ");
  return line.length > 96 ? `${line.slice(0, 95)}…` : line;
};

export function createAssignments() {
  const history = new Map<string, Request[]>();
  let links: Link[] = [];
  let warning = "";
  try {
    const saved = JSON.parse(localStorage.getItem(linkKey) ?? "[]");
    if (Array.isArray(saved))
      links = saved.filter(
        (pair) =>
          Array.isArray(pair) &&
          pair.length === 2 &&
          pair.every((id) => typeof id === "string"),
      );
  } catch {
    warning = "Saved assignment links unavailable.";
  }
  function requestsFor(key: string) {
    const existing = history.get(key);
    if (existing) return existing;
    let items: Request[] = [];
    try {
      const saved = JSON.parse(
        localStorage.getItem(historyPrefix + key) ?? "[]",
      );
      if (Array.isArray(saved))
        items = saved
          .filter((p) => typeof p?.id === "string" && Number.isFinite(p.at))
          .slice(-100)
          .map((p) => ({ ...p, text: "" }));
    } catch {
      warning = "Saved request references unavailable.";
    }
    history.set(key, items);
    return items;
  }
  function save(key: string, items: Request[]) {
    // Prompt bodies stay in captured history. Only references and grouping decisions survive restart.
    try {
      localStorage.setItem(
        historyPrefix + key,
        JSON.stringify(
          items.map(({ id, at, turn, continuation, parent }) => ({
            id,
            at,
            turn,
            continuation,
            parent,
          })),
        ),
      );
      return true;
    } catch {
      warning = "Request references could not be saved on this device.";
      return false;
    }
  }
  const edits = new Map<string, Edit | null>();
  function read(key: string) {
    if (!edits.has(key)) {
      let value: Edit | null = null;
      try {
        const v = JSON.parse(localStorage.getItem(prefix + key) ?? "null");
        if (typeof v?.title === "string" && typeof v.objective === "string")
          value = v;
      } catch {
        /* Unavailable storage leaves the source label intact. */
      }
      edits.set(key, value);
    }
    return edits.get(key);
  }
  function add(key: string, p: Request, batch = false) {
    if (!p.id || !valid(p.text)) return false;
    const items = requestsFor(key);
    const existing = items.find((i) => i.id === p.id);
    if (existing) {
      const changed = !existing.text || (!existing.turn && !!p.turn);
      existing.turn ??= p.turn;
      if (!existing.text) existing.text = stripControl(p.text).slice(0, 2000);
      if (changed && !batch) save(key, items);
      return changed;
    }
    const continuation =
      /^(?:please\s+)?(?:try again|continue|keep going|go ahead|do that|use (?:the )?(?:first|second|third|last) (?:one|option)|yes,? (?:please|go ahead))[.! ]*$/i.test(
        p.text.trim(),
      );
    items.push({
      ...p,
      continuation,
      text: stripControl(p.text).slice(0, 2000),
    });
    if (items.length > 1 && items[items.length - 2].at > p.at)
      items.sort((a, b) => a.at - b.at);
    if (items.length > 100) items.shift();
    if (!batch) save(key, items);
    return true;
  }
  function observe(ev: FirehoseEvent) {
    if (ev.category !== "prompt" || !ev.session_id) return false;
    const text = ev.payload?.message ?? ev.payload?.prompt;
    const at = Date.parse(ev.time);
    return (
      valid(text) &&
      Number.isFinite(at) &&
      add(sessionRefKey(ev.source, ev.session_id), { id: ev.id, text, at })
    );
  }
  function importReport(row: Row, report: SessionAutopsy) {
    if (
      report.session_id !== row.session.id ||
      report.sources.length !== 1 ||
      report.sources[0] !== row.session.source
    )
      throw Error();
    const key = row.assignment?.sessionKey ?? row.key;
    for (const t of report.turns) {
      const at = Date.parse(t.first_time);
      for (const p of t.asked)
        if (
          Number.isFinite(at) &&
          valid(p.text) &&
          ["captured", "truncated"].includes(p.status)
        )
          add(key, { id: p.event_id, text: p.text, at, turn: t.index }, true);
    }
    const items = requestsFor(key);
    if (items.length) save(key, items);
    return items.filter((p) => p.text).length;
  }
  function label(
    session: string,
    fallback: string,
    prompt: Request | undefined,
    index: number,
  ) {
    const key = prompt ? requestKey(session, prompt.id) : session;
    const original = prompt?.text
      ? titleOf(prompt.text)
      : prompt
        ? fallback +
          " · " +
          (prompt.turn ? "Turn " + prompt.turn : "Request " + (index + 1))
        : fallback;
    const edit = read(key);
    return { key, original, edit, title: edit?.title || original };
  }
  // A continuation can resume an older group. Only the group containing
  // the newest request owns the session's current status.
  function currentTitle(s: { source: string; id: string }, fallback: string) {
    const session = sessionRefKey(s.source, s.id);
    const list = requestsFor(session);
    const groups = groupRequests(list);
    const index = groups.findIndex((group) =>
      group.includes(list[list.length - 1]),
    );
    return label(session, fallback, groups[index]?.[0], index).title;
  }
  /** The title of the assignment that holds one request; the current one when the request is unknown or not given. */
  function titleFor(s: { source: string; id: string }, eventId: string | undefined, fallback: string) {
    const session = sessionRefKey(s.source, s.id);
    const groups = groupRequests(requestsFor(session));
    const index = eventId ? groups.findIndex((group) => group.some((p) => p.id === eventId)) : -1;
    return index < 0 ? currentTitle(s, fallback) : label(session, fallback, groups[index][0], index).title;
  }
  function project(rows: Row[]): Row[] {
    return rows.flatMap((row) => {
      const list = requestsFor(row.key);
      const groups = groupRequests(list);
      const sessionEdit = read(row.key);
      const through = list.length ? reviewedThrough(row.key) : undefined;
      const anchor =
        through === undefined
          ? undefined
          : [...list].reverse().find((p) => p.at <= through);
      return (groups.length ? groups : [[]]).map((group, i) => {
        const [prompt, ...followups] = group;
        const earlier = !!prompt && !group.includes(list[list.length - 1]);
        const { key, edit, original, title } = label(
          row.key,
          row.title,
          prompt,
          i,
        );
        const assignment: Assignment = {
          sessionReview: anchor && group.includes(anchor),
          sessionKey: row.key,
          original,
          objective:
            edit?.objective ||
            sessionEdit?.objective ||
            sessionEdit?.title ||
            row.title,
          prompt,
          followups,
          previous: groups[i - 1]?.[0].id,
          links: links.flatMap((pair) =>
            pair
              .filter((k) =>
                belongsTo(k, key, { sessionKey: row.key, earlier, followups }),
              )
              .map((k) => (pair[0] === k ? pair[1] : pair[0])),
          ),
          earlier,
          custom: !!(edit?.objective || sessionEdit?.objective),
        };
        return {
          ...row,
          key,
          assignment,
          title,
          ...(earlier
            ? {
                state: "Earlier request",
                needs: false,
                at: prompt!.at,
                request: undefined,
                last: row.title,
              }
            : {}),
        };
      });
    });
  }
  function editor(row: Row, redraw: () => void) {
    const a = row.assignment!;
    const form = el("form", { class: "assignment-edit" });
    const title = el("input", {
      "aria-label": "Assignment name",
      maxlength: "120",
      placeholder: a.original,
    });
    const objective = el("input", {
      "aria-label": "Objective",
      maxlength: "120",
      placeholder: row.session.title || "Use session name",
    });
    title.value = read(row.key)?.title ?? "";
    objective.value = read(row.key)?.objective ?? "";
    const status = el(
      "small",
      { role: "status" },
      "Saved on this device. Clear both fields to reset.",
    );
    const cancel = el("button", { type: "button" }, "Cancel");
    cancel.onclick = () => form.remove();
    form.append(
      el("label", {}, "Assignment name", title),
      el("label", {}, "Objective", objective),
      status,
      el("button", { type: "submit" }, "Save"),
      cancel,
    );
    form.onsubmit = (e) => {
      e.preventDefault();
      const edit = {
        title: title.value.trim(),
        objective: objective.value.trim(),
      };
      try {
        if (edit.title || edit.objective)
          localStorage.setItem(prefix + row.key, JSON.stringify(edit));
        else localStorage.removeItem(prefix + row.key);
      } catch {
        status.textContent = "Could not save on this device.";
        return;
      }
      edits.set(row.key, edit);
      form.remove();
      redraw();
    };
    return form;
  }
  function candidatesFrom(
    rows: Row[],
    sessions: AttentionSession[],
    now: number,
  ) {
    const keys = new Set<string>();
    try {
      for (let i = 0; i < localStorage.length; i++) {
        const k = localStorage.key(i);
        if (k?.startsWith(historyPrefix))
          keys.add(k.slice(historyPrefix.length));
      }
    } catch {
      /* In-memory history still works. */
    }
    for (const [key, requests] of history) if (requests.length) keys.add(key);
    for (const row of rows) keys.delete(row.key);
    const older = sessions
      .filter((s) => keys.has(sessionRefKey(s.source, s.id)))
      .map((s) => fromLocal(s, now, false));
    return project([...rows, ...older]);
  }
  function controls(
    row: Row,
    available: (older?: boolean) => Row[],
    select: (key: string) => void,
    open: (id: string, source: string, event: string) => void,
  ) {
    const a = row.assignment!;
    const box = el("section", { class: "assignment-links" });
    const status = el("div", { role: "status", class: "quiet" });
    const button = (label: string, fn: () => void) => {
      const b = el("button", { type: "button" }, label);
      b.onclick = fn;
      return b;
    };
    function correct(prompt: Request, parent: string | null) {
      const items = requestsFor(a.sessionKey);
      const changed = items.map((p) =>
        p.id === prompt.id ? { ...p, parent } : p,
      );
      if (!save(a.sessionKey, changed)) {
        status.textContent = warning;
        return;
      }
      history.set(a.sessionKey, changed);
      select(requestKey(a.sessionKey, parent ?? prompt.id));
    }
    function update(next: Link[]) {
      try {
        localStorage.setItem(linkKey, JSON.stringify(next));
      } catch {
        status.textContent = "Could not save links on this device.";
        return;
      }
      links = next;
      select(row.key);
    }
    if (a.previous && a.prompt)
      box.append(
        button("Join previous assignment", () =>
          correct(a.prompt!, a.previous!),
        ),
      );
    if (a.followups.length) box.append(el("h3", {}, "Follow-ups"));
    for (const p of a.followups) {
      box.append(
        el(
          "div",
          { class: "assignment-prompt" },
          p.text || "Request text available in session history",
        ),
        el(
          "small",
          { class: "quiet" },
          p.parent ? "Joined manually" : "Grouped by continuation wording",
        ),
        el(
          "div",
          {},
          button("Open turn", () =>
            open(row.session.id, row.session.source, p.id),
          ),
          button("Start new assignment here", () => correct(p, null)),
        ),
      );
    }
    if (a.links.length) box.append(el("h3", {}, "Linked work"));
    for (const key of new Set(a.links)) {
      const ref = endpoint(key);
      if (!ref) continue;
      const target = available().find(
        (r) => r.assignment && belongsTo(key, r.key, r.assignment),
      );
      const label = read(key)?.title || ref.source + " · " + ref.id.slice(-8);
      box.append(
        el(
          "div",
          {},
          target
            ? button(target.title + " · " + target.agent, () =>
                select(target.key),
              )
            : button(label + " · Open in history", () =>
                open(ref.id, ref.source, ref.event),
              ),
          button("Unlink", () =>
            update(
              links.filter(
                (pair) =>
                  !(
                    pair.includes(key) &&
                    pair.some((k) => belongsTo(k, row.key, a))
                  ),
              ),
            ),
          ),
        ),
      );
    }
    const choose = button("Continue an assignment", () => {
      const search = el("input", {
        type: "search",
        placeholder: "Find another session…",
        "aria-label": "Find another assignment",
      });
      const picker = el("select", { "aria-label": "Assignment to link" });
      const candidates = available(true).filter(
        (r) =>
          r.assignment &&
          r.assignment.sessionKey !== a.sessionKey &&
          !a.links.some((k) => belongsTo(k, r.key, r.assignment!)),
      );
      const draw = () => {
        const term = search.value.trim().toLowerCase();
        const matches = candidates.filter((r) =>
          [r.title, r.agent, r.place, r.session.id, r.assignment?.objective]
            .join(" ")
            .toLowerCase()
            .includes(term),
        );
        picker.replaceChildren(
          el(
            "option",
            { value: "" },
            matches.length
              ? "Choose an assignment"
              : "No other assignments found",
          ),
        );
        for (const r of matches.slice(0, 80)) {
          const option = el(
            "option",
            { value: r.key },
            [r.title, r.agent, r.place, r.session.id.slice(-8)].join(" · "),
          );
          picker.append(option);
        }
      };
      search.oninput = draw;
      draw();
      const panel = el(
        "div",
        { class: "assignment-edit" },
        search,
        picker,
        el(
          "small",
          {},
          "Link related work while keeping each session’s requests separate.",
        ),
        button("Link assignment", () => {
          if (picker.value) update([...links, [row.key, picker.value]]);
        }),
        button("Cancel", () => {
          panel.remove();
          choose.hidden = false;
        }),
      );
      choose.hidden = true;
      choose.after(panel);
      search.focus();
    });
    box.append(choose, status);
    return box;
  }
  return {
    observe,
    currentTitle,
    titleFor,
    project,
    editor,
    importReport,
    controls,
    candidatesFrom,
    warning: () => warning,
  };
}
