import {
  capturedEvent,
  sessionAutopsy,
  type AttentionSession,
  type AttentionSnapshot,
  type FirehoseEvent,
} from "../../api";
import { el, keepFocus } from "../../dom";
import { pendingNow, oldestPending, evidenceTime } from "../../needs";
import { formatAge, stateFresh } from "../../spark";
import { idChip } from "../session-id";
import { actionsForSession } from "../actions/model";
import type { ActionsUi } from "../actions";
import { changes, fromLocal, groups, type Row, type Grouping } from "./model";
import { createCatchup } from "./catchup";
import { createAssignments } from "./assignments";
import { createOutcomes, outcomeView } from "./outcome";
import { READ_DEADLINE_MS } from "../../deadlines";
import { sessionRefKey, type SessionRef } from "../../scope";
import "./style.css";

export interface BoardPosition {
  view: Grouping;
  query: string;
  key: string;
  index: number;
  scroll: number;
  side: number;
  expanded: string[];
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
  openRequest?: (id: string, source: string, eventId: string) => void;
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
  const assignments = createAssignments();
  let scan: AbortController | undefined;
  const outcomes = createOutcomes();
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
  const modes: Grouping[] = requests
    ? []
    : ["Urgency", "Objectives", "Agents", "Worktrees", "Catch up"];
  if (!requests) top.append(el("strong", {}, "Assignments"));
  const controls = modes.map((mode) => {
    const b = button(mode, () => {
      if (view === mode) return;
      if (mode === "Catch up")
        selected =
          ordered.find((r) => r.key === displayed)?.assignment?.sessionKey ??
          displayed;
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
  function entry(r: Row, changed?: string) {
    const b = button("", () => choose(r.key), "row-" + r.key);
    b.className = "entry";
    const state = el(
      "span",
      { class: r.needs ? "urgent" : "quiet" },
      requests && !r.needs && r.state !== "snoozed"
        ? "Older than 24 hours"
        : r.state,
    );
    const title = el("strong", {}, r.title);
    const context = muted(
      r.agent + (view === "Worktrees" ? "" : "  ·  " + r.place),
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
      { "data-event": id },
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

  function inspector(r: Row) {
    const s = r.session;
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
      el("p", { class: r.needs ? "urgent" : "" }, r.request || r.last),
      button(
        "Open session",
        () =>
          r.assignment?.prompt && openRequest
            ? openRequest(s.id, s.source, r.assignment.prompt.id)
            : open(s.id, s.source),
        requests ? "history:" + r.key : "Open session",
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
      if (a.prompt) {
        side.append(scanButton(outcome ? "Refresh outcome" : "Check outcome", false));
        if (outcome)
          side.append(outcomeView(outcome, (id, label) => receipt(id, label, s)));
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
          muted(outcome ? "Earlier request" : "Earlier request · outcome unknown"),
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
    if (run) {
      for (const action of actionsForSession(s)) {
        side.append(
          button(
            action.label,
            () => void run(action.request, action.label),
            action.id,
          ),
        );
      }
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
    const peers = (r.assignment ? assignments.project(rows) : rows).filter(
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
    const projected =
      !requests && view !== "Catch up" ? assignments.project(rows) : rows;
    const visible = term
      ? projected.filter((r) =>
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
      : projected;
    const sessionKeys = new Set(
      visible.map((r) => r.assignment?.sessionKey ?? r.key),
    );
    const matchingSessions = rows.filter((r) => sessionKeys.has(r.key));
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
    mark.disabled = !latest?.fresh || !!term;
    if (term) mark.title = "Clear search to mark all sessions";
    board.replaceChildren();
    if (!requests || needs.length)
      board.append(
        el(
          "div",
          { class: "track" },
          muted(
            (term ? visible.length + " of " : "") +
              projected.length +
              (requests || view === "Catch up" ? " sessions" : " assignments"),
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
    if (view === "Catch up" && baseline) {
      const present = new Set(rows.map((r) => r.key));
      const lost = baseline.rows.filter((r) => !present.has(r.key)).length;
      const stats = el("div", {
        class: "catchup-stats",
        "aria-label": "Changes since mark",
      });
      for (const [number, label] of [
        [report.finished, "finished"],
        [report.errors, "with errors"],
        [report.working, "working"],
        [visible.length - delta.size, "unchanged"],
      ] as const)
        stats.append(
          el("span", {}, el("strong", {}, String(number)), " " + label),
        );
      board.append(stats);
      if (lost && !term)
        board.append(muted(lost + " no longer visible · outcome unknown"));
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
    const side = split.querySelector("aside");
    if (!current) {
      side?.remove();
      if (latest?.fresh)
        board.append(
          muted(
            requests
              ? requests.empty()
              : term
                ? "No sessions match this search."
                : "No sessions in the last 24 hours.",
          ),
        );
    } else {
      const identity = JSON.stringify([
        current.key,
        current.title,
        current.assignment,
        current.place,
        current.revision,
        current.state,
        view,
        view === "Catch up" ? journal.get(current.key) : null,
        rows
          .filter((r) => r.checkout && r.checkout === current.checkout)
          .map((r) => [r.key, r.title, r.state]),
      ]);
      if (!side || side.dataset.identity !== identity) {
        const panel = inspector(current);
        panel.dataset.identity = identity;
        panel.dataset.session = current.key;
        const same = side?.dataset.session === current.key;
        const sideScroll = same ? side.scrollTop : 0;
        if (same) {
          // Reuse the loaded or still loading event without another spool read.
          for (const held of side.querySelectorAll<HTMLDetailsElement>(
            "details[open][data-event]",
          )) {
            const match = [
              ...panel.querySelectorAll("details[data-event]"),
            ].find(
              (d) =>
                d.getAttribute("data-event") === held.dataset.event &&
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
      ].map((d) => d.dataset.event!),
    };
  }
  function restorePosition(p: BoardPosition) {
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
        d.open = p.expanded.includes(d.dataset.event!);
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
      const row = rows.find(
        (r) =>
          r.session.id === report.session_id &&
          report.sources.length === 1 &&
          r.session.source === report.sources[0],
      );
      if (!row) return;
      if (assignments.importReport(row, report)) dirty = true;
      outcomes.remember(row, report);
      split.querySelector("aside")?.removeAttribute("data-identity");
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
    follow(ref: SessionRef) {
      const session = sessionRefKey(ref.source, ref.id);
      const key =
        ordered.find(
          (r) => !r.assignment?.earlier && r.assignment?.sessionKey === session,
        )?.key ?? session;
      if (key === displayed || !ordered.some((r) => r.key === key)) return;
      selected = key;
      missing = "";
      render(true);
    },
    observe(ev: FirehoseEvent) {
      if (!requests && assignments.observe(ev)) {
        dirty = true;
        if (active && view !== "Catch up" && paint === undefined) {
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
