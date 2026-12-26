import { sessions, sessionTranscript, type SessionSummary, type AttentionSession } from "../api";
import type { SessionDirectory } from "../session-directory";
import { el } from "../dom";
import { failureMessage } from "../errors";
import { formatClock, sessionName, sessionWhere } from "../format";
import { sessionRefKey, sameSession, selectSession, type ScopeStore } from "../scope";
import { messageRow, transcriptError, transcriptNotice } from "./score/transcript";

const PAGE = 60;
const date = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", year: "numeric" });
const button = (label: string) => el("button", { type: "button" }, label);

export function createTranscripts(store: ScopeStore, openScore: (id: string, source: string) => void, names?: SessionDirectory, openSummary?: (id: string, source: string) => void, snapshot?: () => readonly AttentionSession[]) {
  const name = names?.name ?? sessionName;
  const search = el("input", { type: "search", placeholder: "Search sessions, agents or paths", "aria-label": "Search sessions, agents or paths" });
  const threads = el("div", { class: "thread-list", role: "group", "aria-label": "Conversation threads" });
  const refreshButton = button("Refresh");
  const title = el("strong", { class: "thread-title" });
  const summary = button("Open summary");
  summary.className = "thread-summary";
  const source = el("select", { "aria-label": "Filter history by source" });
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
    el("div", { class: "thread-head" }, title, score, summary), controls, status, list);
  const root = el("section", { class: "transcripts" },
    el("div", { class: "thread-head" }, el("h2", { tabindex: "-1" }, "History"), refreshButton),
    el("div", { class: "thread-layout" }, el("div", { class: "thread-picker" }, search, source, threads), reader));

  let directory: SessionSummary[] = [];
  let selected: SessionSummary | undefined;
  let listing: AbortController | undefined;
  let reading: AbortController | undefined;
  let timer: ReturnType<typeof setInterval> | undefined;
  const positions = new Map<string, number>();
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
    if (selected) positions.set(sessionRefKey(selected.source, selected.id), i);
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
  summary.onclick = () => { if (selected) openSummary?.(selected.id, selected.source); };
  score.onclick = () => { if (selected) openScore(selected.id, selected.source); };

  function clearReader() {
    reading?.abort();
    pause();
    selected = undefined;
    index = 0;
    title.textContent = status.textContent = "";
    list.replaceChildren();
    list.scrollTop = 0;
    controls.hidden = score.hidden = summary.hidden = true;
  }

  async function read(s: SessionSummary) {
    clearReader();
    selected = s;
    title.textContent = name(s);
    score.hidden = false;
    summary.hidden = !openSummary;
    if (s.source !== "codex" && s.source !== "claude-code") {
      status.textContent = "Chat playback is unavailable for this source. Open the session to review captured activity.";
      return;
    }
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
      mark(Math.min(lines.length - 1, positions.get(sessionRefKey(s.source, s.id)) ?? 0));
    } catch (err) {
      if (!ctl.signal.aborted) status.textContent = transcriptError(err);
    }
  }

  function matchesFilters(s: SessionSummary) {
    const needle = search.value.trim().toLowerCase();
    return (!source.value || source.value === s.source) && (!needle ||
      [name(s), s.source, s.agent, s.cwd, s.repo, s.id, s.last_summary, s.state_reason].join(" ").toLowerCase().includes(needle));
  }
  function drawThreads() {
    const matches = directory.filter(matchesFilters);
    if (selected && !matches.includes(selected)) {
      clearReader();
      status.textContent = "Select a session to review it.";
    }
    threads.replaceChildren();
    if (!matches.length) threads.append(el("p", { class: "dim" }, directory.length ? "No matching sessions." : "No sessions captured yet."));
    for (const s of matches.slice(0, limit)) {
      const when = new Date(s.last_time);
      const location = [s.agent || s.source, sessionWhere(s).label].filter(Boolean).join(" · ");
      const stamp = Number.isFinite(+when) ? `${date.format(when)} · ${formatClock(s.last_time)}` : "";
      const row = el("button", { type: "button", class: "thread-row" },
        el("strong", {}, name(s)), el("span", { class: "dim" }, location), el("span", { class: "dim" }, stamp));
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
      const more = button("Show more sessions");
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

  const visit = () => ({
    ref: selected && {id:selected.id,source:selected.source},
    index, query:search.value, source:source.value, limit, scroll:threads.scrollTop, messageScroll:list.scrollTop,
  });
  async function refresh(saved?: ReturnType<typeof visit>, preferred?: import("../scope").SessionRef) {
    const ref = saved?.ref ?? preferred ?? store.get().session ?? selected;
    deactivate();
    if(saved){
      search.value=saved.query;
      limit=saved.limit;
      if(saved.ref)positions.set(sessionRefKey(saved.ref.source,saved.ref.id),saved.index);
    }
    const ctl = listing = new AbortController();
    threads.textContent = "Loading sessions…";
    source.disabled = search.disabled = true;
    try {
      const all = await sessions(ctl.signal);
      if (ctl.signal.aborted) return;
      names?.remember(all);
      // /sessions can collapse equal ids from different sources. Recover those
      // identities from the existing attention snapshot without a second scan.
      const byKey = new Map(all.map(s => [sessionRefKey(s.source, s.id), s]));
      for (const s of snapshot?.() ?? []) {
        const key = sessionRefKey(s.source, s.id);
        const known = byKey.get(key);
        byKey.set(key, { ...s, first_time: "", last_time: s.last.time, ...known,
          last_summary: s.last.summary || known?.last_summary, state_reason: s.pending?.summary ?? known?.state_reason });
      }
      directory = [...byKey.values()].sort((a,b) => Date.parse(b.last_time) - Date.parse(a.last_time));
      const prior = saved?.source ?? source.value;
      source.replaceChildren(el("option", {value:""}, "All sources"));
      for (const value of [...new Set(directory.map(s => s.source))].sort()) source.append(el("option",{value},value));
      source.value = prior;
      if (source.selectedIndex < 0) source.selectedIndex = 0;
      const current = ref && directory.find(s => s.id === ref.id && (!ref.source || s.source === ref.source));
      if (current && directory.indexOf(current) >= PAGE) {
        directory.splice(directory.indexOf(current), 1);
        directory.unshift(current);
      }
      source.disabled = search.disabled = false;
      const target = current && matchesFilters(current) ? current : directory.find(matchesFilters);
      if (target) void read(target).then(()=>{
        if(saved && !ctl.signal.aborted && selected===current)list.scrollTop=saved.messageScroll;
      });
      drawThreads();
      threads.scrollTop = saved?.scroll ?? 0;
      const row=threads.querySelector<HTMLElement>("[aria-current]");
      if(saved)(row??search).focus({preventScroll:true});
      else row?.scrollIntoView({ block: "nearest" });
    } catch (err) {
      if (!ctl.signal.aborted) threads.textContent = failureMessage("load sessions", err);
    }
  }

  source.onchange = search.oninput = () => { limit = PAGE; drawThreads(); threads.scrollTop = 0; };
  refreshButton.onclick = () => void refresh();
  return { root, refresh, deactivate, position:visit };
}
