import {
  ApiError,
  capturedEvent,
  sessionAutopsy,
  type AttentionEvidence,
  type AutopsyText,
  type AutopsyTurn,
  type SessionAutopsy,
} from "../../api";
import { READ_DEADLINE_MS } from "../../deadlines";
import { el } from "../../dom";
import { formatClock } from "../../format";
import type { SessionRef } from "../../scope";
import { stripControl } from "../score/model";
import "./summary.css";

const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`;
const dim = (text: string) => el("span", { class: "dim" }, text);
const heading = (text: string) => el("h3", {}, text);
function button(text: string, click: () => void) {
  const b = el("button", { type: "button" }, text);
  b.onclick = click;
  return b;
}

function message(item: AutopsyText | undefined, kind: string) {
  if (item?.status === "digested")
    return el(
      "p",
      { class: "dim" },
      kind + " stored as a digest. Text unavailable.",
    );
  if (!item?.text || item.status === "not_captured")
    return el(
      "p",
      { class: "dim" },
      "No " + kind.toLowerCase() + " text captured.",
    );
  return el(
    "div",
    { class: "summary-message" },
    stripControl(item.text),
    item.status === "truncated" ? dim(" · truncated") : null,
  );
}

function list<T>(items: T[], row: (item: T) => HTMLElement) {
  const host = el("div");
  let offset = 0;
  const more = button("Show more", append);
  function append() {
    more.remove();
    const page = items.slice(offset, offset + 12);
    for (const item of page) host.append(row(item));
    offset += page.length;
    if (offset < items.length) host.append(more);
  }
  append();
  return host;
}

function reportView(
  report: SessionAutopsy,
  refresh: () => void,
  signal: AbortSignal,
  onTurn: (turn: AutopsyTurn) => void,
  openFile?: (path: string) => void,
  saved?: SummaryPosition,
  assignmentTitles?: ReadonlyMap<string,string>,
  opened?: { turn: number; request: AttentionEvidence },
) {
  const { end, files, errors, unknowns } = report;
  const turns = [...report.turns];
  if (report.unassigned) turns.push(report.unassigned);
  const label = (t: AutopsyTurn) =>
    t.index ? "Turn " + t.index : "Outside turns";
  const selector = el("select", { "aria-label": "Captured turn" });
  for (const t of turns)
    selector.append(
      el(
        "option",
        { value: String(t.index) },
        label(t) + " · " + formatClock(t.first_time),
      ),
    );
  const prev = button("Previous", () => show(selector.selectedIndex - 1));
  const next = button("Next", () => show(selector.selectedIndex + 1));
  prev.setAttribute("aria-label", "Previous turn");
  next.setAttribute("aria-label", "Next turn");
  selector.onchange = () => show(selector.selectedIndex);
  const turnBody = el("div", { class: "summary-turn" });
  const navigation = el(
    "div",
    { class: "summary-controls" },
    prev,
    selector,
    next,
  );
  const main = el("div", { class: "summary-main" }, navigation, turnBody);
  const facts = el(
    "div",
    { class: "summary-facts" },
    heading("Where the session left off"),
  );
  facts.append(
    el(
      "strong",
      {},
      end.state === "session_end_captured"
        ? "Session end recorded"
        : end.state === "turn_end_captured"
          ? "Turn ended · session end unknown"
          : "No ending captured",
    ),
  );
  if (end.summary)
    facts.append(el("p", {}, "Last event · " + stripControl(end.summary)));
  facts.append(heading("What remains open"));
  if (end.open_calls)
    facts.append(
      el("p", {}, count(end.open_calls, "call") + " without a captured result"),
    );
  else facts.append(el("p", {}, "No tool calls missing results."));
  facts.append(
    dim("Captured events alone can’t confirm whether the task was completed."),
  );

  function receipt(id: string, summary: string) {
    const detail = el(
      "details",
      { "data-event": id },
      el("summary", {}, summary),
    );
    detail.ontoggle = async () => {
      if (!detail.open || detail.querySelector("pre") || signal.aborted) return;
      const pre = el("pre", {}, "Reading event…");
      detail.append(pre);
      try {
        const ev = await capturedEvent(id, signal);
        if (signal.aborted) return;
        if (
          ev.id !== id ||
          ev.session_id !== report.session_id ||
          ev.source !== report.sources[0]
        )
          throw Error();
        pre.textContent = JSON.stringify(ev, null, 2);
      } catch {
        pre.textContent = "Event unavailable for this session.";
      }
    };
    return detail;
  }

  function show(i: number) {
    const t = turns[i];
    if (!t) {
      navigation.hidden = true;
      turnBody.replaceChildren(
        dim(
          "No turn details captured. Open Score to inspect individual events.",
        ),
      );
      return;
    }
    onTurn(t);
    selector.selectedIndex = i;
    prev.disabled = i === 0;
    next.disabled = i === turns.length - 1;
    const state = {
      ended: "End recorded",
      failed: "Failure recorded",
      aborted: "Aborted",
      no_end_captured: "No end recorded",
    }[t.state];
    turnBody.replaceChildren(
      dim(count(t.events, "event") + " · " + state),
    );
    // The report keeps at most 40 steps a turn and no questions: the request that brought the reader here stays reachable.
    const failure = opened?.request.kind === "failure";
    if (opened?.turn === t.index && !t.steps.some((s) => s.event_id === opened.request.event_id))
      // Not a heading: the first heading of a turn marks what was asked.
      turnBody.append(
        el(
          "div",
          { class: "summary-item" },
          el("strong", {}, failure ? "Failure you opened" : "Request you opened"),
          receipt(
            opened.request.event_id,
            [failure ? "Failure" : "Request", stripControl(opened.request.summary)].filter(Boolean).join(" · "),
          ),
        ),
      );
    turnBody.append(heading(t.index ? "What you asked" : "Requests outside turns"));
    if (!t.asked.length) turnBody.append(message(undefined, "Request"));
    if (t.asked.length)
      turnBody.append(list(t.asked, (text) => {
        const title = assignmentTitles?.get(text.event_id);
        const body = message(text, "Request");
        if (!title || title === text.text || !text.text ||
            !["captured","truncated"].includes(text.status)) return body;
        return el("div", {}, el("strong", {class:"summary-assignment"},title), body);
      }));
    turnBody.append(heading("Last captured reply"), message(t.reply, "Reply"));
    turnBody.append(heading("What happened"));
    if (t.tools.length)
      turnBody.append(
        el(
          "p",
          {},
          t.tools
            .map(
              (tool) =>
                stripControl(tool.name) +
                " × " +
                tool.calls +
                (tool.failed ? " (" + tool.failed + " failed)" : "") +
                (tool.no_result
                  ? " (" + tool.no_result + " without results)"
                  : ""),
            )
            .join(" · "),
        ),
      );
    if (!t.steps.length)
      turnBody.append(dim("No steps recorded in this group."));
    for (const step of t.steps)
      turnBody.append(
        receipt(
          step.event_id,
          [
            formatClock(step.time),
            stripControl(step.summary || step.category),
            step.outcome === "no_result" ? "No result captured" : step.outcome,
          ]
            .filter(Boolean)
            .join(" · "),
        ),
      );
    if (t.omitted_steps)
      turnBody.append(
        dim(count(t.omitted_steps, "step") + " omitted from this summary."),
      );
  }
  // A tool or hook may have no native turn ID. Keep those observations separate.
  const prior = turns.findIndex((t) => t.index === saved?.turn);
  show(prior >= 0 ? prior : Math.max(0, report.turns.length - 1));
  function turnLinks(indices: number[]) {
    const links = el("div", { class: "summary-links" });
    for (const n of indices) {
      const i = turns.findIndex((t) => t.index === n);
      if (i < 0) continue;
      links.append(
        button(label(turns[i]), () => {
          show(i);
          selector.focus();
        }),
      );
    }
    return links;
  }
  if (unknowns.length) {
    const gaps = el(
      "details",
      {},
      el("summary", {}, "Capture limits · " + unknowns.length),
    );
    for (const u of unknowns)
      gaps.append(
        el(
          "p",
          {},
          stripControl(u.detail) + (u.count ? " (" + u.count + ")" : ""),
        ),
      );
    facts.append(gaps);
  }
  facts.append(heading("Recorded errors · " + errors.length));
  if (!errors.length) facts.append(dim("No error signatures recorded."));
  else
    facts.append(
      list(errors, (e) =>
        el(
          "div",
          { class: "summary-item" },
          el("strong", {}, stripControl(e.summary)),
          dim(
            count(e.count, "occurrence") + (e.recurred ? " · recurring" : ""),
          ),
          turnLinks(e.turns),
          ...e.event_ids.map((id, i) => receipt(id, "Evidence " + (i + 1))),
        ),
      ),
    );
  facts.append(heading("Files touched · " + files.length));
  if (!files.length) facts.append(dim("No file paths captured."));
  else
    facts.append(
      list(files, (f) =>
        el(
          "div",
          { class: "summary-item" },
          openFile
            ? fileButton(f.path, openFile)
            : el("code", {}, stripControl(f.path)),
          dim(
            count(f.calls, "call") +
              (f.failed ? " · " + f.failed + " failed" : ""),
          ),
          turnLinks(f.turns),
        ),
      ),
    );
  return el(
    "div",
    {},
    el(
      "div",
      { class: "summary-meta" },
      dim(
        [
          count(report.events, "event"),
          count(report.turns.length, "turn"),
          "Snapshot through " + new Date(report.last_time).toLocaleString(),
        ].join(" · "),
      ),
      button("Refresh summary", refresh),
    ),
    el("div", { class: "summary-layout" }, main, facts),
  );
}

function fileButton(path: string, open: (path: string) => void) {
  const b = button(stripControl(path), () => open(path));
  b.className = "summary-file";
  b.dataset.path = path;
  b.title = "Find this path in Files";
  return b;
}

interface SummaryPosition {
  turn: number;
  expanded: string[];
  path?: string;
  scroll: number;
  pages: number;
  /** The request or failure this visit arrived on: Back, Forward and Refresh keep it with its turn. */
  opened?: AttentionEvidence;
}
export function createSummary(openFile?: (path: string) => void, rememberRequests?: (report:SessionAutopsy)=>ReadonlyMap<string,string> | undefined, onReading?: () => void) {
  const root = el("section", {
    class: "session-summary",
    "aria-label": "Session summary",
  });
  let controller: AbortController | undefined;
  let selected: SessionRef | null = null;
  let reading: {ref: SessionRef; event: string} | undefined;
  let saved: SummaryPosition | undefined;
  let targetRequest: {ref:SessionRef; id?:string; pending?:AttentionEvidence}|undefined;
  let arrivedOn: AttentionEvidence | undefined;
  function position(): SummaryPosition | undefined {
    const select = root.querySelector("select");
    if (!select) return saved;
    return {
      turn: Number(select.value),
      expanded: [
        ...root.querySelectorAll<HTMLDetailsElement>(
          "details[open][data-event]",
        ),
      ].map((d) => d.dataset.event!),
      path: root.contains(document.activeElement)
        ? (document.activeElement as HTMLElement).dataset.path
        : undefined,
      scroll: root.parentElement?.scrollTop ?? 0,
      pages: root.querySelectorAll(".summary-file").length,
      opened: arrivedOn,
    };
  }
  const refresh = () => open(selected);
  function deactivate() {
    controller?.abort();
    controller = undefined;
    selected = null;
    reading = undefined;
    arrivedOn = undefined;
    root.replaceChildren();
  }
  async function open(ref: SessionRef | null) {
    let prior = saved;
    // A refresh of the same session keeps the request it arrived on; a restored visit brings its own.
    const carried = saved?.opened ?? (ref && selected?.id === ref.id && selected.source === ref.source ? arrivedOn : undefined);
    const target=targetRequest;
    targetRequest=undefined;
    saved = undefined;
    deactivate();
    if (!ref) {
      root.append(dim("Open a session to see its summary."));
      return;
    }
    selected = ref;
    const request = new AbortController();
    controller = request;
    const { signal } = controller;
    const timer = setTimeout(() => request.abort(), READ_DEADLINE_MS);
    root.append(
      el("p", { role: "status" }, "Reading captured session history…"),
    );
    try {
      const report = await sessionAutopsy(ref.id, ref.source, signal);
      if (signal.aborted) return;
      if (
        report.session_id !== ref.id ||
        report.sources?.length !== 1 ||
        (ref.source && report.sources[0] !== ref.source)
      )
        throw Error();
      const titles = rememberRequests?.(report);
      const mine = target && target.ref.id===ref.id && target.ref.source===ref.source ? target : undefined;
      const id = mine?.id, pending = mine?.pending;
      const groups = [...report.turns,report.unassigned].filter(t=>!!t);
      const match = id && groups.find(t=>t.asked.some(p=>p.event_id===id));
      // A pending request leads: its own step first, else the turn whose captured span holds its time.
      const request = pending ?? carried;
      const at = request ? Date.parse(request.time) : NaN;
      const holds = request && (groups.find(t=>t.steps.some(s=>s.event_id===request.event_id)) ??
        [...report.turns].reverse().find(t=>Date.parse(t.first_time)<=at && at<=Date.parse(t.last_time)));
      const opened = request && {request, turn:(holds ?? report.turns.at(-1) ?? report.unassigned)?.index ?? 0};
      arrivedOn = request;
      // Only a fresh arrival moves the reader; a refresh or a return keeps the place they had.
      if(opened && pending) prior={turn:opened.turn,expanded:[opened.request.event_id],pages:0,scroll:0};
      else if(match) prior={turn:match.index,expanded:[],pages:0,scroll:0};
      root.replaceChildren(
        reportView(report, refresh, signal, (turn) => {
          const request = turn.asked.find(p=>p.event_id===id) ??
            turn.asked.find(p=>titles?.has(p.event_id));
          reading = request ? {ref:{id:report.session_id,source:report.sources[0]}, event:request.event_id} : undefined;
          onReading?.();
        }, openFile, prior, titles, opened),
      );
      if(pending&&!holds) root.prepend(el("p",{role:"status"},
        "This " + (pending.kind === "failure" ? "failure" : "request") + " falls outside the captured turns. Showing the latest turn."));
      else if(!pending&&id&&!match) root.prepend(el("p",{role:"status"},"This request could not be located. Showing the latest available turn."));
      if (prior) {
        const files =
          root.querySelector(".summary-file")?.parentElement?.parentElement;
        for (let n = 12; files && n < prior.pages; n += 12)
          files.querySelector<HTMLButtonElement>(":scope > button")?.click();
        for (const detail of root.querySelectorAll<HTMLDetailsElement>(
          "details[data-event]",
        ))
          if (prior.expanded.includes(detail.dataset.event!))
            detail.open = true;
        const target = [
          ...root.querySelectorAll<HTMLButtonElement>(".summary-file"),
        ].find((b) => b.dataset.path === prior?.path);
        (target ?? root.querySelector("select"))?.focus({
          preventScroll: true,
        });
        if (root.parentElement) root.parentElement.scrollTop = prior.scroll;
        const step = opened && pending && [...root.querySelectorAll<HTMLDetailsElement>(".summary-turn details[data-event]")]
          .find((d) => d.dataset.event === opened.request.event_id);
        if (step) {
          step.querySelector("summary")?.focus({ preventScroll: true });
          step.scrollIntoView?.({ block: "center" });
        }
      }
    } catch (err) {
      if (controller?.signal !== signal) return;
      const reason =
        err instanceof ApiError && err.status === 400
          ? "Choose a session with a specific source."
          : err instanceof ApiError && err.status === 404
            ? "No report available for this session or daemon."
            : signal.aborted
              ? "Reading the session timed out."
              : "Couldn’t read this session’s summary.";
      root.replaceChildren(
        el("p", { role: "status" }, reason + " Score is still available."),
        button("Retry", refresh),
      );
    } finally {
      clearTimeout(timer);
    }
  }
  return {
    root,
    open,
    openSession: open,
    refresh,
    deactivate,
    position,
    reading: () => reading,
    /** The next open of this session lands on a prompt's turn, or on a request still waiting when the reader left. */
    focusRequest(ref: SessionRef,id?:string,pending?:AttentionEvidence) {targetRequest={ref,id,pending};},
    restore(p?: SummaryPosition) {
      saved = p;
    },
  };
}
