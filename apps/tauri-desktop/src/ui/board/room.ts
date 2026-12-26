import { el } from "../../dom";
import { LOCAL } from "../../keys";
import { evidenceTime, isFailure } from "../../needs";
import { formatAge } from "../../spark";
import { stripControl } from "../score/model";
import type { createBoard } from "./index";
import "./room.css";

const STORAGE_KEY = "firehose.room.active";
const REVEAL_MS = 15000;
const STALE_MS = 60000;
const clock = new Intl.DateTimeFormat([], {
  hour: "2-digit",
  minute: "2-digit",
});
type ReadRoom = ReturnType<typeof createBoard>["roomStatus"];

function button(label: string, run: () => void) {
  const b = el("button", { type: "button" }, label);
  b.onclick = run;
  return b;
}

// Only fixed labels, numbers and times enter the default view. No hidden
// evidence nodes, session attributes, tooltips or accessible names.
export function createRoomMode(host: HTMLElement, read: ReadRoom) {
  const dialog = el("dialog", {
    class: "room",
    "aria-label": "Room mode",
    "aria-modal": "true",
  });
  const signal = el("span", { class: "room-signal" });
  const exit = button("Exit room mode", () => confirmExit(true));
  const headline = el("h1", { "aria-live": "polite" });
  const age = el("div", { class: "room-age" });
  const question = el("div", { class: "room-question", dir: "auto" });
  const reveal = button("Show request for 15s", toggleReveal);
  const privacy = el("span", { class: "room-privacy" });
  const since = el("div", { class: "room-since" });
  const working = el("strong");
  const finished = el("strong", { class: "room-finished" });
  const errors = el("strong");
  const snoozed = el("span");
  const coverage = el("span", { class: "room-coverage" });
  const stay = button("Stay in room mode", () => confirmExit(false));
  const leave = button("Show full app", close);
  const confirmation = el(
    "div",
    { class: "room-confirm" },
    el("strong", {}, "Show session names, paths and prompts again?"),
    el("div", {}, stay, leave),
  );
  const controls = el("div", { class: "room-controls" }, privacy, reveal);
  const statistic = (number: HTMLElement, label: string) =>
    el("div", {}, number, el("span", {}, label));
  dialog.append(
    el(
      "div",
      { class: "room-frame" },
      el(
        "header",
        { "data-tauri-drag-region": "" },
        el(
          "div",
          { class: "room-brand" },
          "Agent Firehose",
          el("span", {}, "Room mode"),
        ),
        signal,
        exit,
      ),
      el(
        "section",
        { class: "room-main" },
        headline,
        age,
        question,
        controls,
        confirmation,
      ),
      el(
        "section",
        { class: "room-totals", "aria-label": "All projects" },
        el("div", { class: "room-context" }, since, snoozed, coverage),
        el(
          "div",
          { class: "room-counts" },
          statistic(working, "Working now"),
          statistic(finished, "Finished since mark"),
          statistic(errors, "With errors since mark"),
        ),
      ),
    ),
  );

  let opener: HTMLElement | null = null;
  let masked: Element[] = [];
  let tick: ReturnType<typeof setInterval> | undefined;
  let timeout: ReturnType<typeof setTimeout> | undefined;
  let revealed: string | undefined;
  let deadline = 0;
  function hide() {
    clearTimeout(timeout);
    revealed = undefined;
    question.replaceChildren();
    question.hidden = true;
    reveal.textContent = "Show request for 15s";
    privacy.textContent = "Details hidden";
  }
  function confirmExit(confirming: boolean) {
    hide();
    controls.hidden = confirming;
    confirmation.hidden = !confirming;
    exit.hidden = confirming;
    if (confirming) stay.focus();
    else exit.focus();
  }
  function snapshot() {
    const now = Date.now();
    const data = read(now);
    const delayed =
      data.checkedAt !== undefined && now - data.checkedAt > STALE_MS;
    const live = data.fresh && !delayed;
    const s = live ? data.oldest : undefined;
    const pending = s?.pending;
    const text = stripControl(pending?.summary ?? "").trim();
    const identity =
      s && pending && text
        ? JSON.stringify([
            s.source,
            s.id,
            pending.episode_id,
            pending.event_id,
            text,
          ])
        : undefined;
    return { data, now, live, s, pending, text, identity };
  }
  function toggleReveal() {
    if (revealed) {
      hide();
      return;
    }
    const { identity, text, now } = snapshot();
    if (!identity || !confirmation.hidden) return;
    revealed = identity;
    deadline = now + REVEAL_MS;
    question.textContent = text;
    question.hidden = false;
    timeout = setTimeout(hide, REVEAL_MS);
    refresh();
  }
  function refresh() {
    if (!dialog.open) return;
    const { data, now, live, s, pending, identity } = snapshot();
    if (revealed && (revealed !== identity || now >= deadline)) hide();
    if (revealed) {
      reveal.textContent = "Hide now";
      privacy.textContent =
        "Request visible · " + Math.ceil((deadline - now) / 1000) + "s";
    }
    reveal.hidden = !identity;
    const unavailable =
      data.checkedAt === undefined
        ? "Waiting for data"
        : !data.fresh
          ? "Offline"
          : "Updates delayed";
    const heading = live
      ? s
        ? data.waiting + " waiting"
        : "No requests waiting"
      : unavailable;
    if (headline.textContent !== heading) headline.textContent = heading;
    dialog.dataset.state = !live ? "offline" : s ? "waiting" : "quiet";
    signal.textContent = live ? "Live" : "Paused";
    age.textContent = live
      ? s && pending
        ? (isFailure(s) ? "Oldest failure" : "Oldest request") +
          " · " +
          formatAge(Math.max(0, now - evidenceTime(pending))) +
          " ago"
        : data.snoozed
          ? "Snoozed requests excluded"
          : ""
      : data.checkedAt === undefined
        ? "Connecting to the local engine"
        : "Last checked " + clock.format(data.checkedAt);
    working.textContent = live ? String(data.working) : "—";
    finished.textContent = live ? String(data.finished) : "—";
    errors.textContent = live ? String(data.errors) : "—";
    since.textContent =
      data.since === undefined
        ? "All projects"
        : "All projects · Marked " + clock.format(data.since);
    snoozed.textContent = live && data.snoozed ? data.snoozed + " snoozed" : "";
    coverage.textContent = data.incomplete ? "Capture may be incomplete" : "";
  }
  function conceal() {
    if (!confirmation.hidden) confirmExit(false);
    else hide();
  }
  function onKey(e: KeyboardEvent) {
    if (!dialog.isConnected) return;
    // The hidden app also has document-level shortcuts and capture handlers.
    e.stopPropagation();
    if (e.repeat && (e.key === "Enter" || e.key === " ")) e.preventDefault();
    if (LOCAL.roomHide.matches(e)) {
      e.preventDefault();
      conceal();
    }
  }
  function open() {
    if (dialog.open) return;
    opener =
      document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
    hide();
    confirmation.hidden = true;
    controls.hidden = false;
    exit.hidden = false;
    host.append(dialog);
    dialog.showModal();
    masked = [...host.children].filter(
      (child) => child !== dialog && !child.hasAttribute("inert"),
    );
    for (const child of masked) child.setAttribute("inert", "");
    try {
      window.sessionStorage.setItem(STORAGE_KEY, "1");
    } catch {
      /* display works without storage */
    }
    window.addEventListener("keydown", onKey, true);
    window.addEventListener("blur", conceal);
    window.addEventListener("pagehide", conceal);
    document.addEventListener("visibilitychange", conceal);
    refresh();
    tick = setInterval(refresh, 1000);
  }
  function close() {
    hide();
    clearInterval(tick);
    window.removeEventListener("keydown", onKey, true);
    window.removeEventListener("blur", conceal);
    window.removeEventListener("pagehide", conceal);
    document.removeEventListener("visibilitychange", conceal);
    try {
      window.sessionStorage.removeItem(STORAGE_KEY);
    } catch {
      /* optional */
    }
    for (const child of masked) child.removeAttribute("inert");
    masked = [];
    dialog.close();
    dialog.remove();
    if (opener?.isConnected) opener.focus({ preventScroll: true });
    opener = null;
  }
  dialog.oncancel = (e) => {
    e.preventDefault();
    conceal();
  };
  function resume() {
    let enabled = false;
    try {
      enabled = window.sessionStorage.getItem(STORAGE_KEY) === "1";
    } catch {
      /* optional */
    }
    if (enabled) open();
  }
  return { open, refresh, resume };
}
