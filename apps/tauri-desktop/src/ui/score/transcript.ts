import { sessionTranscript, type TranscriptLine } from "../../api";
import { el } from "../../dom";
import { failureMessage } from "../../errors";
import { formatClockMs } from "../../format";
import type { ScoreEvent } from "./model";

const labels = { user: "You", assistant: "Assistant", commentary: "Assistant · progress" };

export function messageRow(line: TranscriptLine, stamp: string, seek: () => void) {
  const jump = el("button", { type: "button", "aria-label": `Jump to ${labels[line.role]} at ${stamp}` }, stamp);
  jump.addEventListener("click", seek);
  const body = line.omitted
    ? el("div", { class: "dim" }, "Firehose skipped this message because the record exceeded 8 MiB.")
    : el("div", { dir: "auto" }, line.text);
  return el("li", {}, el("header", {}, jump, labels[line.role]), body);
}

export function transcriptNotice(total: number, source: string, omitted: number): string {
  if (!total) return "No chat text was saved for this session. Capture depends on the agent and privacy mode.";
  const count = total - omitted;
  const gaps = omitted ? ` · ${omitted} omitted` : "";
  const coverage = source === "claude-code"
    ? "Claude hooks capture prompts and final replies only."
    : "Earlier captures may omit prompts or progress. Balanced mode shortens long messages.";
  return `${count} captured ${count === 1 ? "message" : "messages"}${gaps} · ${coverage}`;
}

export function transcriptError(err: unknown): string {
  return (err as { status?: number })?.status === 400
    ? "This engine doesn’t support transcripts. Update firehosed and reopen Transcripts."
    : failureMessage("load the transcript", err);
}

/** A second view of the loaded score, with no independent playback clock. */
export function createTranscript(currentId: () => string | undefined, seek: (event: ScoreEvent) => void) {
  const toggle = el("button", { type: "button", "aria-pressed": "false" }, "Transcript");
  const status = el("div", { class: "dim", role: "status" });
  const list = el("ol");
  const root = el("section", { class: "score-transcript", "aria-label": "Chat transcript", hidden: "" }, status, list);
  let pending: AbortController | undefined;
  let active: HTMLElement | undefined;
  const rowAt = new Map<string, HTMLElement>();
  toggle.disabled = true;

  function close() {
    pending?.abort();
    pending = undefined;
    toggle.setAttribute("aria-pressed", "false");
    root.hidden = true;
    active = undefined;
    rowAt.clear();
    status.textContent = "";
    list.replaceChildren();
  }

  function reset() {
    close();
    toggle.disabled = true;
    toggle.onclick = null;
  }

  function follow() {
    if (root.hidden) return;
    const row = rowAt.get(currentId() ?? "");
    if (row === active) return;
    active?.removeAttribute("aria-current");
    active = row;
    if (!row) {
      list.scrollTop = 0;
      return;
    }
    row.setAttribute("aria-current", "true");
    const top = row.offsetTop;
    if (top < list.scrollTop || top + row.offsetHeight > list.scrollTop + list.clientHeight) {
      list.scrollTop = top;
    }
  }

  async function show(id: string, source: string, events: ScoreEvent[]) {
    const ctl = pending = new AbortController();
    toggle.setAttribute("aria-pressed", "true");
    root.hidden = false;
    status.textContent = "Loading captured messages…";
    try {
      const lines = await sessionTranscript(id, source, ctl.signal);
      if (ctl.signal.aborted) return;
      const byId = new Map(lines.map(line => [line.id, line]));
      // Join in score order, including ties. Ignore events that arrived after
      // the score loaded. Tool events keep the last message highlighted.
      let row: HTMLElement | undefined;
      let omitted = 0;
      for (const target of events) {
        const ev = target.event;
        if (ev.source !== source || ev.session_id !== id) continue;
        const line = byId.get(ev.id);
        if (line) {
          if (line.omitted) omitted++;
          row = messageRow(line, formatClockMs(ev.time), () => seek(target));
          list.append(row);
        }
        if (row) rowAt.set(ev.id, row);
      }
      status.textContent = transcriptNotice(list.childElementCount, source, omitted);
      follow();
    } catch (err) {
      if (ctl.signal.aborted) return;
      status.textContent = transcriptError(err);
    }
  }

  function bind(id: string, source: string | undefined, events: ScoreEvent[]) {
    const family = source || events[0]?.event.source;
    if (!family || !events.length) return;
    toggle.disabled = false;
    toggle.onclick = () => {
      if (!root.hidden) close();
      else if (!source && events.some(e => e.event.source !== family)) {
        root.hidden = false;
        toggle.setAttribute("aria-pressed", "true");
        status.textContent = "Several agents share this session ID. Open a session from its agent to see the transcript.";
      } else void show(id, family, events);
    };
  }

  return { toggle, root, close, reset, bind, follow };
}
