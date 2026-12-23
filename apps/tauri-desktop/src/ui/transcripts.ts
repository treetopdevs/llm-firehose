import { sessions, sessionTranscript, type SessionSummary } from "../api";
import { el } from "../dom";
import { failureMessage } from "../errors";
import { formatClock, sessionName, sessionWhere } from "../format";
import { sameSession, selectSession, type ScopeStore } from "../scope";
import { messageRow, transcriptError, transcriptNotice } from "./score/transcript";

const PAGE = 60;
const date = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", year: "numeric" });
const button = (label: string) => el("button", { type: "button" }, label);

export function createTranscripts(store: ScopeStore, openScore: (id: string, source: string) => void) {
  const search = el("input", { type: "search", placeholder: "Find a thread or project", "aria-label": "Find a thread or project" });
  const threads = el("div", { class: "thread-list", role: "group", "aria-label": "Conversation threads" });
  const refreshButton = button("Refresh");
  const title = el("strong", { class: "thread-title" });
  const score = button("Open Score");
  const previous = el("button", { type: "button", "aria-label": "Previous message" }, "Previous");
  const play = button("Play");
  const next = el("button", { type: "button", "aria-label": "Next message" }, "Next");
  const position = el("span", { class: "mono dim" });
  const pace = el("select", { "aria-label": "Seconds per message" });
  for (const seconds of [1, 3, 5, 10]) pace.append(el("option", { value: String(seconds) }, `${seconds}s / message`));
  pace.value = "3";
  const controls = el("div", { class: "thread-controls" }, previous, play, next, pace, position);
  const status = el("div", { role: "status", class: "dim" });
  const list = el("ol", { class: "thread-messages" });
  const reader = el("section", { class: "score-transcript", "aria-label": "Chat transcript" },
    el("div", { class: "thread-head" }, title, score), controls, status, list);
  const root = el("section", { class: "transcripts" },
    el("div", { class: "thread-head" }, el("h2", { tabindex: "-1" }, "Transcripts"), refreshButton),
    el("div", { class: "thread-layout" }, el("div", { class: "thread-picker" }, search, threads), reader));

  let directory: SessionSummary[] = [];
  let selected: SessionSummary | undefined;
  let listing: AbortController | undefined;
  let reading: AbortController | undefined;
  let timer: ReturnType<typeof setInterval> | undefined;
  let index = 0;
  let limit = PAGE;

  function pause() {
    clearInterval(timer);
    timer = undefined;
    play.textContent = "Play";
  }

  function mark(i: number) {
    const row = list.children[i] as HTMLElement | undefined;
    if (!row) return;
    list.children[index]?.removeAttribute("aria-current");
    index = i;
    row.setAttribute("aria-current", "true");
    position.textContent = `${i + 1} / ${list.childElementCount}`;
    previous.disabled = i === 0;
    next.disabled = i === list.childElementCount - 1;
    if (next.disabled) pause();
    if (row.offsetTop < list.scrollTop || row.offsetTop + row.offsetHeight > list.scrollTop + list.clientHeight) {
      list.scrollTop = row.offsetTop;
    }
  }

  function seek(i: number) {
    pause();
    mark(i);
  }

  previous.onclick = () => seek(index - 1);
  next.onclick = () => seek(index + 1);
  play.onclick = () => {
    if (timer !== undefined) return pause();
    if (next.disabled) mark(0);
    play.textContent = "Pause";
    timer = setInterval(() => mark(index + 1), Number(pace.value) * 1000);
  };
  pace.onchange = pause;
  score.onclick = () => { if (selected) openScore(selected.id, selected.source); };

  function clearReader() {
    reading?.abort();
    pause();
    selected = undefined;
    index = 0;
    title.textContent = status.textContent = "";
    list.replaceChildren();
    list.scrollTop = 0;
    controls.hidden = score.hidden = true;
  }

  async function read(s: SessionSummary) {
    clearReader();
    selected = s;
    title.textContent = sessionName(s);
    score.hidden = false;
    status.textContent = "Loading captured messages…";
    const ctl = reading = new AbortController();
    try {
      const lines = await sessionTranscript(s.id, s.source, ctl.signal);
      if (ctl.signal.aborted) return;
      const rows = document.createDocumentFragment();
      lines.forEach((line, i) => {
        const stamp = line.time ? formatClock(line.time) : String(i + 1);
        rows.append(messageRow(line, stamp, () => seek(i)));
      });
      list.append(rows);
      status.textContent = transcriptNotice(lines.length, s.source, lines.filter(line => line.omitted).length);
      controls.hidden = lines.length < 2;
      mark(0);
    } catch (err) {
      if (!ctl.signal.aborted) status.textContent = transcriptError(err);
    }
  }

  function drawThreads() {
    const needle = search.value.trim().toLowerCase();
    const matches = needle ? directory.filter(s =>
      [sessionName(s), s.source, s.cwd, s.repo, s.id].join(" ").toLowerCase().includes(needle)) : directory;
    threads.replaceChildren();
    if (!matches.length) threads.append(el("p", { class: "dim" }, directory.length ? "No matching threads." : "No Claude or Codex threads yet."));
    for (const s of matches.slice(0, limit)) {
      const when = new Date(s.last_time);
      const location = [s.agent || s.source, sessionWhere(s).label].filter(Boolean).join(" · ");
      const stamp = Number.isFinite(+when) ? `${date.format(when)} · ${formatClock(s.last_time)}` : "";
      const row = el("button", { type: "button", class: "thread-row" },
        el("strong", {}, sessionName(s)), el("span", { class: "dim" }, location), el("span", { class: "dim" }, stamp));
      if (sameSession(selected, s)) row.setAttribute("aria-current", "true");
      row.onclick = () => {
        threads.querySelector("[aria-current]")?.removeAttribute("aria-current");
        row.setAttribute("aria-current", "true");
        selectSession(store, { id: s.id, source: s.source });
        void read(s);
      };
      threads.append(row);
    }
    if (matches.length > limit) {
      const more = button("Show more threads");
      more.onclick = () => {
        const first = limit;
        limit += PAGE;
        drawThreads();
        (threads.children[first] as HTMLElement)?.focus();
      };
      threads.append(more);
    }
  }

  function deactivate() {
    listing?.abort();
    clearReader();
    directory = [];
    threads.replaceChildren();
  }

  async function refresh() {
    const ref = store.get().session ?? selected;
    deactivate();
    const ctl = listing = new AbortController();
    threads.textContent = "Loading threads…";
    search.disabled = true;
    try {
      const all = await sessions(ctl.signal);
      if (ctl.signal.aborted) return;
      directory = all.filter(s => s.source === "codex" || s.source === "claude-code");
      const current = ref && directory.find(s => s.id === ref.id && (!ref.source || s.source === ref.source));
      if (current && directory.indexOf(current) >= PAGE) {
        directory.splice(directory.indexOf(current), 1);
        directory.unshift(current);
      }
      search.disabled = false;
      search.value = "";
      limit = PAGE;
      const target = current || directory[0];
      if (target) void read(target);
      drawThreads();
      threads.scrollTop = 0;
      threads.querySelector("[aria-current]")?.scrollIntoView({ block: "nearest" });
    } catch (err) {
      if (!ctl.signal.aborted) threads.textContent = failureMessage("load threads", err);
    }
  }

  search.oninput = () => { limit = PAGE; drawThreads(); threads.scrollTop = 0; };
  refreshButton.onclick = () => void refresh();
  return { root, refresh, deactivate };
}
