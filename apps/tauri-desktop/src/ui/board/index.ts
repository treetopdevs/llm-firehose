import {
  capturedEvent,
  sessionAutopsy,
  type AttentionEvidence,
  type AttentionSession,
  type AttentionSnapshot,
  type FirehoseEvent,
} from "../../api";
import { el, keepFocus } from "../../dom";
import { pendingNow, oldestPending, evidenceTime } from "../../needs";
import { formatAge, stateFresh } from "../../spark";
import { idChip } from "../session-id";
import {
  agentReturn,
  decision,
  decisionLabel,
  returnControls,
  type AgentReturn,
} from "./decision";
import type { ActionsUi } from "../actions";
import { changes, fromLocal, groups, type Row, type Grouping } from "./model";
import { createCatchup } from "./catchup";
import { createAssignments } from "./assignments";
import { createOutcomes, outcomeView } from "./outcome";
import { linkedGroup, linkedView, reviewState } from "./review";
import { READ_DEADLINE_MS } from "../../deadlines";
import { sessionRefKey, type SessionRef } from "../../scope";
import {
  reviewControls,
  reviewInfo,
  reviewVersion,
  savedSessions,
  filters,
  type ReviewFilter,
  type ReviewInfo,
} from "./review-history";
import "./style.css";

export interface BoardPosition {
  reviewFilter?: ReviewFilter;
  showArchived?: boolean;
  returnAssignment?: { session: string; key: string };
  view: Grouping;
  query: string;
  key: string;
  index: number;
  scroll: number;
  side: number;
  expanded: string[];
  members?: string[];
}

const day = 86400000;
const clockFormat = new Intl.DateTimeFormat([], {
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
});
const clock = (at: number) =>
  Number.isFinite(at) ? clockFormat.format(at) : "—";
const muted = (text: string) => el("span", { class: "quiet" }, text);
function button(label: string, action: () => void, key = label) {
  const b = el("button", { "data-key": key, type: "button" }, label);
  b.onclick = action;
  return b;
}

interface BoardOptions {
  returnToAgent?: AgentReturn;
  assignments?: ReturnType<typeof createAssignments>;
  /** Opens a session at an assignment's prompt and, when the row shows a request still waiting, at that request. */
  openRequest?: (id: string, source: string, eventId: string | undefined, pending?: AttentionEvidence) => void;
  openRoom?: () => void;
  navigate?: () => void;
  requests?: {
    inspect(id: string): void;
    location(s: AttentionSession): string;
    empty(): string;
  };
  snoozed?: (s: AttentionSession) => boolean;
  toggleSnooze?: (s: AttentionSession) => void;
  name?: (s: AttentionSession) => string;
  run?: ActionsUi["run"];
}

export function createBoard(
  open: (id: string, source: string) => void,
  {
    snoozed = () => false,
    toggleSnooze,
    name,
    run,
    requests,
    navigate,
    openRoom,
    openRequest,
    assignments = createAssignments(),
    returnToAgent = agentReturn,
  }: BoardOptions = {},
) {
  const root = el("div", { class: "coord" });
  const board = el("div", { class: "board" });
  const status = el("span", { class: "quiet" });
  let view: Grouping = "Urgency";
  let active = false;
  let latest:
    | {
        data: AttentionSnapshot;
        now: number;
        fresh: boolean;
        checkedAt?: number;
      }
    | undefined;
  let baseline: { rows: Row[]; now: number } | undefined;
  let selected = "";
  let rows: Row[] = [];
  const journal = createCatchup();
  let returnAssignment: BoardPosition["returnAssignment"];
  let scan: AbortController | undefined;
  const outcomes = createOutcomes();
  let showArchived = false;
  const readErrors = new Set<string>();
  let dirty = false;
  let paint: ReturnType<typeof setTimeout> | undefined;
  let missing = "";
  let ordered: Row[] = [];
  let displayed = "";
  const notice = el("div", { class: "board-notice", role: "status" });
  let signature = "";
  const top = el("div", { class: "top" });
  const split = el("div", { class: "split" }, board);
  root.append(top, notice, split);
  let reviewFilter: ReviewFilter = "all";
  let indexedVersion = -1;
  let indexedSessions = new Set<string>();
  const reviewBar = el("div", {
    class: "review-bar",
    role: "group",
    "aria-label": "Filter by review status",
  });
  const reviewButtons = (Object.keys(filters) as ReviewFilter[]).map(
    (filter) => {
      const b = button(
        filters[filter],
        () => {
          if (reviewFilter === filter) return;
          reviewFilter = filter;
          board.scrollTop = 0;
          missing = "";
          render();
          navigate?.();
        },
        "review-" + filter,
      );
      reviewBar.append(b);
      return { filter, b };
    },
  );
  if (!requests) top.after(reviewBar);
  const modes: Grouping[] = requests
    ? []
    : ["Urgency", "Objectives", "Agents", "Worktrees", "Catch up"];
  if (!requests) top.append(el("strong", {}, "Assignments"));
  const controls = modes.map((mode) => {
    const b = button(mode, () => {
      if (view === mode) return;
      if (mode === "Catch up") {
        const session = ordered.find((r) => r.key === displayed)?.assignment
          ?.sessionKey;
        returnAssignment = session ? { session, key: displayed } : undefined;
        selected = session ?? displayed;
      } else if (view === "Catch up") {
        selected =
          returnAssignment?.session === displayed
            ? returnAssignment.key
            : displayed;
        returnAssignment = undefined;
      }
      view = mode;
      missing = "";
      // Catch up starts at the newest change, even when the selected session is quiet.
      if (mode === "Catch up") board.scrollTop = 0;
      render(mode !== "Catch up");
      navigate?.();
    });
    top.append(b);
    return b;
  });
  const search = el("input", {
    type: "search",
    placeholder: "Find work, agent or path…",
    "aria-label": "Search Board",
  });
  search.oninput = () => {
    missing = "";
    board.scrollTop = 0;
    render();
  };
  top.append(search, status);
  const archiveToggle = button("Show archived", () => {
    showArchived = !showArchived;
    render(true);
  });
  if (!requests) top.append(archiveToggle);
  if (openRoom) {
    const room = button("Room mode", openRoom);
    room.title = "Large display with details hidden (Shift+R)";
    room.setAttribute("aria-keyshortcuts", "Shift+R");
    top.append(room);
  }
  if (requests) top.remove();
  function wait(r: Row) {
    return formatAge(
      Math.max(
        0,
        (latest?.now ?? Date.now()) - evidenceTime(r.session.pending),
      ),
    );
  }
  function choose(key: string) {
    if (key === displayed) return;
    missing = "";
    selected = key;
    render(true);
    navigate?.();
  }
  function entry(r: Row, info: ReviewInfo, changed?: string) {
    const b = button("", () => choose(r.key), "row-" + r.key);
    b.className = "entry";
    const state = el(
      "span",
      { class: r.needs ? "urgent" : "quiet" },
      requests && r.needs
        ? decisionLabel(r.session)
        : requests && !r.needs && r.state !== "snoozed"
          ? "Older than 24 hours"
          : r.state,
    );
    const title = el("strong", {}, r.title);
    if (r.review && (view !== "Urgency" || r.review === "Reopened"))
      title.append(" ", el("span", { class: "change" }, r.review));
    const context = muted(
      r.agent + (view === "Worktrees" ? "" : "  ·  " + r.place),
    );
    if (info.label && !(info.label === "Reviewed" && r.review === "Reviewed"))
      context.append(
        el(
          "span",
          {
            class: info.matches.updated
              ? "review-label updated"
              : "review-label",
          },
          info.label,
        ),
      );
    const story = view === "Catch up" ? journal.get(r.key) : undefined;
    const line = el(
      "span",
      { class: "line" },
      r.request ||
        outcomes.read(r)?.headline ||
        (r.observedState === "done" && story?.reply) ||
        story?.progress ||
        r.last,
    );
    const time = el("time", {}, clock(r.at));
    if (r.needs) state.append(" · ", wait(r));
    const flag = changed ? el("span", { class: "change" }, changed) : null;
    if (view === "Catch up")
      b.append(time, el("div", {}, flag, line, title, context), state);
    else if (view === "Worktrees")
      b.append(
        el("div", { class: "track" }, context, state, time),
        title,
        line,
      );
    else b.append(el("div", {}, title, context), line, state, time);
    if (flag && view !== "Catch up") title.append(" ", flag);
    return b;
  }

  function receipt(id: string, label: string, session: AttentionSession) {
    const details = el(
      "details",
      {
        "data-event": id,
        "data-receipt": JSON.stringify([session.source, session.id, id]),
      },
      el("summary", {}, label),
    );
    details.ontoggle = async () => {
      if (!details.open || details.querySelector("pre")) return;
      const pre = el("pre", {}, "Reading event…");
      details.append(pre);
      try {
        const event = await capturedEvent(id);
        if (
          event.id !== id ||
          event.session_id !== session.id ||
          event.source !== session.source
        )
          throw Error();
        pre.textContent = JSON.stringify(event, null, 2);
      } catch {
        pre.textContent = "Event unavailable.";
      }
    };
    return details;
  }

  function inspector(
    r: Row,
    projected: Row[],
    target: Row,
    info: ReviewInfo,
    linked?: ReturnType<typeof linkedGroup>,
  ) {
    const s = r.session;
    // The request this row shows as still waiting: the decision it draws and where Open session lands.
    const asking =
      !r.assignment?.earlier && (requests || r.needs || r.state === "snoozed")
        ? s.pending
        : undefined;
    const side = el(
      "aside",
      {},
      el(
        "div",
        { class: "track" },
        muted(r.agent),
        el("span", { class: r.needs ? "urgent" : "" }, r.state),
      ),
      el("h2", {}, r.title),
      el("code", {}, s.cwd || r.place),
      asking
        ? decision(s)
        : el("p", {}, r.request || r.last),
      button(
        "Open session",
        () => {
          const prompt = r.assignment?.prompt?.id;
          if (!openRequest || !(prompt || asking)) return open(s.id, s.source);
          return asking
            ? openRequest(s.id, s.source, prompt, asking)
            : openRequest(s.id, s.source, prompt);
        },
        requests ? "history:" + r.key : "Open session",
      ),
    );
    if (run) {
      const actions = returnControls(s, run, returnToAgent);
      const interruption = side.querySelector(".decision");
      if (interruption) interruption.after(actions);
      else {
        if (r.assignment?.earlier)
          actions.prepend(
            muted("Return to the current conversation"),
            el("br", {}),
          );
        side.append(actions);
      }
    }
    side.append(
      reviewControls(
        target,
        info,
        !!latest?.fresh,
        () => {
          render();
          if (!split.contains(document.activeElement)) {
            (
              board.querySelector<HTMLElement>('.entry[aria-pressed="true"]') ??
              reviewBar.querySelector<HTMLElement>('[aria-pressed="true"]')
            )?.focus({ preventScroll: true });
          }
        },
        !!r.assignment,
      ),
    );
    if (r.assignment) {
      const a = r.assignment;
      const edit = button("Edit assignment", () => {
        if (!side.querySelector("form"))
          edit.after(
            assignments.editor(r, () => {
              side.removeAttribute("data-identity");
              render();
            }),
          );
        side.querySelector("input")?.focus();
      });
      const outcome = outcomes.read(r);
      const scanButton = (label: string, discover: boolean) => {
        const load = button(label, async () => {
          scan?.abort();
          const controller = (scan = new AbortController());
          load.disabled = true;
          load.textContent = "Reading session…";
          const deadline = setTimeout(
            () => controller.abort(),
            READ_DEADLINE_MS,
          );
          try {
            const report = await sessionAutopsy(
              s.id,
              s.source,
              controller.signal,
            );
            if (controller.signal.aborted || !split.contains(side)) return;
            outcomes.remember(r, report);
            readErrors.delete(a.sessionKey);
            if (discover && !assignments.importReport(r, report)) {
              load.textContent = "No readable turn requests";
              return;
            }
            side.removeAttribute("data-identity");
            render(true);
          } catch {
            load.textContent = discover
              ? "Retry finding requests"
              : "Retry outcome";
          } finally {
            clearTimeout(deadline);
            load.disabled = false;
            if (load.textContent === "Reading session…")
              load.textContent = label;
            if (scan === controller) scan = undefined;
          }
        });
        return load;
      };
      const load = scanButton("Find requests", true);
      load.title = "Read this session’s latest 100 identifiable requests";
      side.append(edit, load, el("h3", {}, "Objective"), muted(a.objective));
      if (a.prompt)
        side.append(
          el(
            "h3",
            {},
            a.prompt.turn
              ? "Original request · Turn " + a.prompt.turn
              : "Original request",
          ),
          el(
            "div",
            { class: "assignment-prompt" },
            a.prompt.text || "Choose Find requests to reload captured text.",
          ),
        );
      else
        side.append(
          el(
            "div",
            { class: "quiet" },
            "Using session identity until a request is captured.",
          ),
        );
      if (linked) {
        const check = button("Check linked outcomes", async () => {
          scan?.abort();
          const controller = (scan = new AbortController());
          const sessions = new Map(
            linked.members
              .filter((m) => m.assignment?.prompt)
              .map((m) => [m.assignment!.sessionKey, m]),
          );
          check.disabled = true;
          let n = 0;
          for (const [key, member] of sessions) {
            if (controller.signal.aborted || !split.contains(side)) break;
            check.textContent =
              "Reading session " + ++n + " of " + sessions.size;
            try {
              const signal = AbortSignal.any([
                controller.signal,
                AbortSignal.timeout(READ_DEADLINE_MS),
              ]);
              const report = await sessionAutopsy(
                member.session.id,
                member.session.source,
                signal,
              );
              if (signal.aborted || !split.contains(side)) break;
              outcomes.remember(member, report, sessions.size);
              readErrors.delete(key);
            } catch {
              if (!controller.signal.aborted && split.contains(side)) {
                outcomes.forget(key);
                readErrors.add(key);
              }
            }
          }
          check.disabled = false;
          check.textContent = "Check linked outcomes";
          if (scan !== controller) return;
          scan = undefined;
          if (!split.contains(side)) return;
          side.removeAttribute("data-identity");
          render();
        });
        side.append(linkedView(linked, outcomes, check, receipt, readErrors));
      } else if (a.prompt) {
        side.append(
          scanButton(outcome ? "Refresh outcome" : "Check outcome", false),
        );
        if (outcome)
          side.append(
            outcomeView(outcome, (id, label) => receipt(id, label, s)),
          );
      }
      side.append(
        assignments.controls(
          r,
          (older) =>
            older && latest
              ? assignments.candidatesFrom(
                  rows,
                  latest.data.sessions,
                  latest.now,
                )
              : assignments.project(rows),
          (key) => {
            search.value = "";
            reviewFilter = "all";
            if (
              assignments
                .project(rows)
                .some(
                  (row) =>
                    row.key === key &&
                    reviewState(row, outcomes) === "Archived",
                )
            )
              showArchived = true;
            selected = key;
            side.removeAttribute("data-identity");
            render(true);
          },
          (id, source, event) =>
            event && openRequest
              ? openRequest(id, source, event)
              : open(id, source),
        ),
      );
      if (a.earlier) {
        side.append(
          muted(
            outcome ? "Earlier request" : "Earlier request · outcome unknown",
          ),
          receipt(a.prompt!.id, "Prompt evidence", s),
        );
        return side;
      }
    }
    if (requests) {
      const evidence = s.pending ?? s.last;
      side.append(
        button(
          "Inspect evidence",
          () => requests.inspect(evidence.event_id),
          "inspect:" + r.key,
        ),
        el("div", {}, idChip(s.id)),
        muted(
          r.needs || r.state === "snoozed"
            ? "No later resolution captured"
            : "Older than 24 hours · excluded from current requests",
        ),
      );
    }
    if (r.needs || r.state === "snoozed") {
      side.append(
        el(
          "div",
          { class: "quiet wait-age" },
          "Waiting " + wait(r) + " · Last activity " + clock(r.at),
        ),
      );
      if (toggleSnooze)
        side.append(
          button(
            r.needs ? "Snooze 15 minutes" : "Unsnooze",
            () => toggleSnooze(s),
            "snooze",
          ),
        );
    }
    if (s.uncertainty) side.append(muted(s.uncertainty));
    const story = view === "Catch up" ? journal.get(r.key) : undefined;
    if (story?.notes.length) {
      side.append(el("h3", {}, "Since your mark"));
      if (story.reply)
        side.append(
          el(
            "div",
            { class: "catchup-reply" },
            muted("Last captured reply"),
            el("div", {}, story.reply),
          ),
        );
      if (story.omitted)
        side.append(muted("Some earlier observations omitted"));
      for (const n of story.notes) {
        const item = receipt(
          n.id,
          clock(n.at) + " · " + n.kind + " · " + n.text,
          s,
        );
        item.className = "catchup-event";
        side.append(item);
      }
    }
    const peers = projected.filter(
      (p) =>
        !p.assignment?.earlier &&
        r.checkout &&
        p.checkout === r.checkout &&
        (p.assignment?.sessionKey ?? p.key) !==
          (r.assignment?.sessionKey ?? r.key),
    );
    if (peers.length) {
      side.append(el("h3", {}, "Same worktree · " + peers.length));
      for (const p of peers) {
        const link = button(
          p.title,
          () => {
            search.value = "";
            choose(p.key);
          },
          "peer-" + p.key,
        );
        link.className = "peer";
        link.append(muted(p.agent + " · " + p.state));
        side.append(link);
      }
    }
    side.append(el("h3", {}, "Captured evidence"));
    if (s.pending && s.pending.event_id !== s.last.event_id)
      side.append(
        receipt(s.pending.event_id, "Request · " + s.pending.kind, s),
      );
    side.append(receipt(s.last.event_id, clock(r.at) + " · " + r.last, s));
    return side;
  }

  function render(reveal = false) {
    const restore = keepFocus(root);
    const scroll = board.scrollTop;
    controls.forEach((b, i) =>
      b.setAttribute("aria-pressed", String(modes[i] === view)),
    );
    board.className = "board " + view.toLowerCase().replace(" ", "");
    const term = search.value.trim().toLocaleLowerCase();
    const all = requests
      ? rows
      : view === "Catch up"
        ? rows.map((r) => ({
            ...r,
            title: assignments.currentTitle(r.session, r.title),
          }))
        : assignments.project(rows);
    // Saved assignments outside the normal window are only included in
    // Watching and Later. They never enter the journal or Room mode totals.
    if (!requests && indexedVersion !== reviewVersion) {
      indexedSessions = savedSessions();
      indexedVersion = reviewVersion;
    }
    const saved =
      view !== "Catch up" ? new Set(indexedSessions) : new Set<string>();
    for (const r of rows) saved.delete(r.key);
    const older =
      saved.size && latest
        ? assignments.project(
            latest.data.sessions
              .filter((s) => saved.has(sessionRefKey(s.source, s.id)))
              .map((s) => fromLocal(s, latest!.now, false, name)),
          )
        : [];
    const outsideWindow = new Set(older);
    const targets = new Map<Row, Row>();
    const info = new Map<Row, ReviewInfo>();
    for (const row of [...all, ...older]) {
      const target = row.assignment
        ? row
        : (assignments.project([row]).find((r) => !r.assignment?.earlier) ??
          row);
      targets.set(row, target);
      const status = reviewInfo(target);
      info.set(row, status);
      if (row.assignment) row.review = reviewState(row, outcomes, status);
    }
    const include = (row: Row) => showArchived || row.review !== "Archived";
    const projected = all.filter(include);
    const items = [...projected, ...older.filter(include)];
    archiveToggle.hidden =
      view === "Catch up" ||
      ![...all, ...older].some((row) => row.review === "Archived");
    archiveToggle.textContent = showArchived
      ? "Hide archived"
      : "Show archived";
    const matches = term
      ? items.filter((r) =>
          [
            r.title,
            r.assignment?.objective,
            r.assignment?.prompt?.text,
            r.assignment?.followups.map((p) => p.text).join(" "),
            r.session.title,
            r.agent,
            r.place,
            r.session.source,
            r.session.cwd,
            r.session.repo,
            r.session.id,
            r.request,
            r.last,
            r.state,
          ]
            .join(" ")
            .toLocaleLowerCase()
            .includes(term),
        )
      : items;
    const accepts = (r: Row, filter: ReviewFilter) =>
      (!outsideWindow.has(r) || filter === "watching" || filter === "later") &&
      info.get(r)!.matches[filter];
    if (!requests)
      for (const { filter, b } of reviewButtons) {
        const count = matches.filter((r) => accepts(r, filter)).length;
        b.textContent = filters[filter] + " · " + count;
        b.setAttribute("aria-pressed", String(filter === reviewFilter));
      }
    const visible = matches.filter((r) => accepts(r, reviewFilter));
    const sessionKeys = new Set(
      visible.map((r) => r.assignment?.sessionKey ?? r.key),
    );
    const matchingSessions =
      view === "Catch up"
        ? visible
        : rows.filter((r) => sessionKeys.has(r.key));
    const delta = requests
      ? new Map<string, string>()
      : changes(baseline?.rows ?? rows, matchingSessions);
    if (!requests)
      for (const r of matchingSessions) {
        const label = journal.label(r);
        if (label) delta.set(r.key, label);
      }
    const report = journal.sections(matchingSessions, delta);
    const sections =
      view === "Catch up" ? report.groups : groups(view, visible, delta);
    if (view === "Catch up")
      for (const group of sections)
        group.rows.sort((a, b) =>
          a.needs && b.needs
            ? oldestPending(a.session, b.session)
            : b.at - a.at,
        );
    ordered = sections.flatMap((g) => g.rows);
    const current =
      visible.find((r) => r.key === selected) ??
      visible.find(
        (r) => !r.assignment?.earlier && r.assignment?.sessionKey === selected,
      ) ??
      sections[0]?.rows[0];
    displayed = current?.key ?? "";
    if (!term) selected = displayed;
    notice.textContent = missing || assignments.warning();
    notice.hidden = !notice.textContent;
    const needs = visible
      .filter((r) => r.needs)
      .sort((a, b) => oldestPending(a.session, b.session));
    const next = button("Next request", () =>
      choose(needs[(needs.indexOf(current) + 1) % needs.length].key),
    );
    next.disabled = !needs.some((r) => r !== current);
    const mark = button("Mark now", () => {
      baseline = { rows, now: Date.now() };
      journal.mark(rows, baseline.now);
      render();
    });
    mark.disabled = !latest?.fresh || !!term || reviewFilter !== "all";
    if (reviewFilter !== "all") mark.title = "Choose All to mark all sessions";
    if (term) mark.title = "Clear search to mark all sessions";
    board.replaceChildren();
    if (!requests || needs.length)
      board.append(
        el(
          "div",
          { class: "track" },
          muted(
            (term && reviewFilter === "all" ? visible.length + " of " : "") +
              (requests && current?.needs
                ? "Request " +
                  (needs.indexOf(current) + 1) +
                  " of " +
                  needs.length
                : (reviewFilter === "all" ? projected.length : visible.length) +
                  (requests || view === "Catch up"
                    ? " sessions"
                    : " assignments")),
          ),
          el(
            "span",
            { class: needs.length ? "urgent" : "" },
            needs.length +
              " pending" +
              (needs.length ? " · oldest " + wait(needs[0]) : ""),
          ),
          next,
        ),
      );
    if (!requests)
      board.append(
        el(
          "div",
          { class: "track baseline" },
          muted(
            baseline
              ? delta.size + " changed since " + clock(baseline.now)
              : "Waiting for a snapshot",
          ),
          mark,
        ),
      );
    // Sessions in the mark that are no longer in the window. Named, never
    // counted as finished: only a recorded end says how they turned out.
    const present = new Set(rows.map((r) => r.key));
    const lost =
      view === "Catch up" && baseline
        ? baseline.rows
            .filter((r) => !present.has(r.key))
            .map((r) => ({
              ...r,
              title: assignments.currentTitle(r.session, r.title),
            }))
            .filter(
              (r) =>
                !term ||
                [r.title, r.agent, r.place, r.session.id]
                  .join(" ")
                  .toLocaleLowerCase()
                  .includes(term),
            )
            .sort((a, b) => b.at - a.at)
        : [];
    if (view === "Catch up" && baseline) {
      const stats = el("div", {
        class: "catchup-stats",
        "aria-label": "Changes since mark",
      });
      for (const [number, label] of [
        [report.asked, "newly waiting on you"],
        [report.finished, "finished"],
        [report.errors, "with errors"],
        [report.working, "working"],
        [visible.length - delta.size, "unchanged"],
      ] as const)
        stats.append(
          el("span", {}, el("strong", {}, String(number)), " " + label),
        );
      board.append(stats);
      if (journal.incomplete)
        board.append(
          el(
            "div",
            { class: "urgent" },
            "Some activity may be missing since the mark.",
          ),
        );
    }
    for (const group of sections) {
      const entries = el("div", { class: "entries" });
      for (const r of group.rows) {
        const item = entry(
          r,
          info.get(r)!,
          r.assignment?.earlier
            ? undefined
            : delta.get(r.assignment?.sessionKey ?? r.key),
        );
        item.setAttribute("aria-pressed", String(r === current));
        entries.append(item);
      }
      board.append(
        el(
          "section",
          {},
          requests
            ? null
            : el("h3", {}, group.label + " · " + group.rows.length),
          entries,
        ),
      );
    }
    if (lost.length) {
      const entries = el("div", { class: "entries" });
      for (const r of lost.slice(0, 20)) {
        const trail = journal.get(r.key)?.states ?? [r.observedState];
        entries.append(
          el(
            "div",
            { class: "lost" },
            el(
              "div",
              {},
              el("strong", {}, r.title),
              muted(r.agent + "  ·  " + r.place),
              el(
                "span",
                { class: "line" },
                trail.join(" → ") +
                  (trail.at(-1) === "done" ? "" : " · outcome unknown"),
              ),
            ),
            button(
              "Open session",
              () => open(r.session.id, r.session.source),
              "lost-" + r.key,
            ),
          ),
        );
      }
      if (lost.length > 20)
        entries.append(muted("and " + (lost.length - 20) + " more"));
      board.append(
        el(
          "section",
          {},
          el("h3", {}, "No longer visible · " + lost.length),
          entries,
        ),
      );
    }
    const side = split.querySelector("aside");
    if (!current) {
      side?.remove();
      if (latest?.fresh)
        board.append(
          muted(
            requests
              ? requests.empty()
              : reviewFilter !== "all"
                ? "No matching work in " + filters[reviewFilter] + "."
                : term
                  ? "No sessions match this search."
                  : all.length
                    ? "All assignments archived."
                    : "No sessions in the last 24 hours.",
          ),
        );
    } else {
      const linked =
        current.assignment?.links.length && latest
          ? linkedGroup(
              current,
              assignments.candidatesFrom(
                rows,
                latest.data.sessions,
                latest.now,
              ),
            )
          : undefined;
      const identity = JSON.stringify([
        current.review,
        info.get(current),
        latest?.fresh,
        targets.get(current)?.key,
        linked?.members.map((m) => [
          m.key,
          m.title,
          m.revision,
          m.state,
          m.assignment?.links,
          reviewState(m, outcomes),
        ]),
        current.key,
        current.title,
        current.assignment,
        current.place,
        current.revision,
        current.state,
        view,
        view === "Catch up" ? journal.get(current.key) : null,
        projected
          .filter(
            (r) =>
              !r.assignment?.earlier &&
              r.checkout &&
              r.checkout === current.checkout,
          )
          .map((r) => [r.key, r.title, r.state]),
      ]);
      if (!side || side.dataset.identity !== identity) {
        const panel = inspector(
          current,
          reviewFilter === "all" ? projected : visible,
          targets.get(current)!,
          info.get(current)!,
          linked,
        );
        panel.dataset.identity = identity;
        panel.dataset.session = current.key;
        const same = side?.dataset.session === current.key;
        const sideScroll = same ? side.scrollTop : 0;
        if (same) {
          const opened = new Set(
            [
              ...side.querySelectorAll<HTMLDetailsElement>(
                "details[open][data-member]",
              ),
            ].map((d) => d.dataset.member),
          );
          for (const member of panel.querySelectorAll<HTMLDetailsElement>(
            "details[data-member]",
          ))
            member.open = opened.has(member.dataset.member);
          // Reuse the loaded or still loading event without another spool read.
          for (const held of side.querySelectorAll<HTMLDetailsElement>(
            "details[open][data-event]",
          )) {
            const match = [
              ...panel.querySelectorAll("details[data-event]"),
            ].find(
              (d) =>
                d.getAttribute("data-event") === held.dataset.event &&
                d.getAttribute("data-receipt") ===
                  held.getAttribute("data-receipt") &&
                d.className === held.className,
            );
            match?.replaceWith(held);
          }
        }
        if (same && side?.querySelector("form.assignment-edit")) {
          panel
            .querySelector('[data-key="Edit assignment"]')
            ?.after(side.querySelector("form.assignment-edit")!);
        }
        side?.remove();
        split.append(panel);
        panel.scrollTop = sideScroll;
      } else {
        const age = side.querySelector(".wait-age");
        if (age)
          age.textContent =
            "Waiting " +
            wait(current) +
            " · Last activity " +
            clock(current.at);
      }
    }
    board.scrollTop = scroll;
    restore();
    if (reveal)
      board
        .querySelector(".entry[aria-pressed=true]")
        ?.scrollIntoView({ block: "nearest" });
  }

  function apply() {
    if (!latest) {
      status.textContent = "Waiting for the local engine";
      render();
      return;
    }
    const { data, now, fresh } = latest;
    status.textContent =
      (fresh
        ? "Last 24 hours · " + clock(now)
        : "Offline · data may be stale") +
      (data.warnings?.length || data.gaps?.length
        ? " · Capture may be incomplete"
        : "");
    const incoming = data.sessions
      .filter(
        (s) =>
          requests ||
          Date.parse(s.last.time) >= now - day ||
          pendingNow(s, now),
      )
      .map((s) => {
        const row = fromLocal(s, now, !!s.pending && snoozed(s), name);
        if (requests) {
          row.place = requests.location(s);
          row.request = s.pending?.summary;
        }
        return row;
      });
    const next = JSON.stringify([
      fresh,
      reviewVersion,
      requests?.empty(),
      incoming.map((r) => [
        r.key,
        r.place,
        r.title,
        r.revision,
        r.state,
        r.needs,
        r.at,
        r.session.pending ? wait(r) : "",
      ]),
    ]);
    if (signature === next && !dirty) return;
    dirty = false;
    signature = next;
    rows = incoming;
    if (!requests) journal.sample(rows, now, fresh);
    if (!requests && !baseline && fresh) baseline = { rows, now };
    if (active) render();
    else dirty = true;
  }
  function position(): BoardPosition {
    return {
      returnAssignment,
      showArchived,
      reviewFilter,
      view,
      query: search.value,
      key: displayed,
      index: ordered.findIndex((r) => r.key === displayed),
      scroll: board.scrollTop,
      side: split.querySelector("aside")?.scrollTop ?? 0,
      expanded: [
        ...split.querySelectorAll<HTMLDetailsElement>(
          "details[open][data-event]",
        ),
      ].map((d) => d.dataset.receipt ?? d.dataset.event!),
      members: [
        ...split.querySelectorAll<HTMLDetailsElement>(
          "details[open][data-member]",
        ),
      ].map((d) => d.dataset.member!),
    };
  }
  function restorePosition(p: BoardPosition) {
    returnAssignment = p.returnAssignment;
    reviewFilter = p.reviewFilter ?? "all";
    showArchived = !!p.showArchived;
    view = p.view;
    search.value = p.query;
    selected = p.key;
    missing = "";
    render();
    if (
      p.key &&
      displayed !== p.key &&
      ordered.find((r) => r.key === displayed)?.assignment?.sessionKey !== p.key
    ) {
      missing = "The selected session is no longer in this view.";
      selected =
        ordered[Math.max(0, Math.min(p.index, ordered.length - 1))]?.key ?? "";
      render();
    }
    board.scrollTop = p.scroll;
    const side = split.querySelector("aside");
    if (side) {
      side.scrollTop = p.side;
      for (const d of side.querySelectorAll<HTMLDetailsElement>(
        "details[data-event]",
      ))
        d.open = p.expanded.includes(d.dataset.receipt ?? d.dataset.event!);
      for (const d of side.querySelectorAll<HTMLDetailsElement>(
        "details[data-member]",
      ))
        d.open = !!p.members?.includes(d.dataset.member!);
    }
    if (p.key)
      (
        board.querySelector<HTMLButtonElement>(".entry[aria-pressed=true]") ??
        search
      ).focus({ preventScroll: true });
  }
  return {
    root,
    rememberRequests(report: import("../../api").SessionAutopsy) {
      if (!latest || report.sources.length !== 1) return;
      // Linked sessions can be outside the 24-hour Board. Resolve their
      // assignment labels without adding them to the visible rows or totals.
      const session = latest.data.sessions.find(
        (s) => s.id === report.session_id && s.source === report.sources[0],
      );
      if (!session) return;
      const row = fromLocal(session, latest.now, false, name);
      if (assignments.importReport(row, report)) dirty = true;
      outcomes.remember(row, report);
      readErrors.delete(row.key);
      split.querySelector("aside")?.removeAttribute("data-identity");
      const titles = new Map<string, string>();
      for (const item of assignments.project([row])) {
        const a = item.assignment;
        if (!a?.prompt) continue;
        titles.set(a.prompt.id, item.title);
        for (const followup of a.followups) titles.set(followup.id, item.title);
      }
      return titles;
    },
    // Room mode always reflects all projects, independent of Board filters.
    roomStatus(now: number) {
      const pending = rows.filter((r) => pendingNow(r.session, now));
      const waiting = pending
        .filter((r) => !snoozed(r.session))
        .sort((a, b) => oldestPending(a.session, b.session));
      const { finished, errors } = journal.sections(rows, new Map());
      return {
        waiting: waiting.length,
        oldest: waiting[0]?.session,
        snoozed: pending.length - waiting.length,
        working: rows.filter(
          (r) =>
            r.observedState === "working" && stateFresh("working", r.at, now),
        ).length,
        finished,
        errors,
        since: baseline?.now,
        fresh: latest?.fresh,
        checkedAt: latest?.checkedAt,
        incomplete:
          journal.incomplete ||
          !!latest?.data.warnings?.length ||
          !!latest?.data.gaps?.length,
      };
    },
    position,
    restorePosition,
    selectedRef(): SessionRef | undefined {
      const s = ordered.find((r) => r.key === displayed)?.session;
      return s && { id: s.id, source: s.source };
    },
    follow(ref: SessionRef, event?: string) {
      const session = sessionRefKey(ref.source, ref.id);
      const request =
        event &&
        ordered.find((r) => {
          const a = r.assignment;
          return (
            a?.sessionKey === session &&
            (a.prompt?.id === event || a.followups.some((p) => p.id === event))
          );
        });
      const key =
        (request && request.key) ||
        ordered.find(
          (r) => !r.assignment?.earlier && r.assignment?.sessionKey === session,
        )?.key ||
        session;
      if (key === displayed || !ordered.some((r) => r.key === key)) return;
      selected = key;
      missing = "";
      render(true);
    },
    observe(ev: FirehoseEvent) {
      if (!requests && assignments.observe(ev)) {
        dirty = true;
        if (active && paint === undefined) {
          paint = setTimeout(() => {
            paint = undefined;
            if (active && dirty) render();
          }, 300);
        }
      }
      if (!journal.observe(ev)) return;
      dirty = true;
      if (active && view === "Catch up" && paint === undefined) {
        paint = setTimeout(() => {
          paint = undefined;
          if (active && dirty && view === "Catch up") render();
        }, 300);
      }
    },
    activate() {
      active = true;
      apply();
    },
    deactivate() {
      scan?.abort();
      if (scan) split.querySelector("aside")?.removeAttribute("data-identity");
      scan = undefined;
      clearTimeout(paint);
      paint = undefined;
      active = false;
    },
    update(
      data: AttentionSnapshot,
      now: number,
      fresh: boolean,
      checkedAt: number | null = now,
    ) {
      latest = { data, now, fresh, checkedAt: checkedAt ?? undefined };
      if (active || baseline || openRoom) apply();
    },
  };
}
