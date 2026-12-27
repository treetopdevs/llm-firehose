import { invoke, isTauri } from "@tauri-apps/api/core";
import { el } from "../../dom";
import { isFailure } from "../../needs";
import { sessionEvents, type AttentionSession } from "../../api";
import { READ_DEADLINE_MS } from "../../deadlines";
import { stripControl } from "../score/model";
import { actionsForSession, isAbsPath } from "../actions/model";
import type { ActionsUi } from "../actions";

export interface AgentReturn {
  lookup(source: string, id: string): Promise<string>;
  launch(url: string): Promise<void>;
  desktop: boolean;
}
const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
function validThread(url: string) {
  const match = /^t3code:\/\/threads\/([a-f0-9-]+)\/([a-z0-9._%-]+)$/i.exec(
    url,
  );
  if (!match || !uuid.test(match[1])) return false;
  try {
    const id = decodeURIComponent(match[2]);
    return uuid.test(id) || /^thread:[a-z0-9._:%-]{1,505}$/i.test(id);
  } catch {
    return false;
  }
}

export const agentReturn: AgentReturn = {
  get desktop() {
    return isTauri() && /Macintosh|Mac OS X/.test(navigator.userAgent);
  },
  async lookup(source, id) {
    if (isTauri()) return invoke<string>("find_agent_thread", { source, id });
    const res = await fetch("/__firehose/thread/" + source + "/" + id, {
      method: "POST",
      signal: AbortSignal.timeout(16000),
    });
    if (!res.ok) throw Error();
    return res.text();
  },
  async launch(url) {
    if (isTauri()) return invoke<void>("open_agent_thread", { url });
    window.location.assign(url);
  },
};

export function decisionLabel(s: AttentionSession) {
  if (isFailure(s)) return "Failure reported";
  return s.pending?.kind === "request"
    ? "Permission requested"
    : "Input requested";
}

export function decision(s: AttentionSession) {
  const pending = s.pending!;
  const block = el(
    "div",
    { class: "decision" },
    el("strong", { class: "urgent" }, decisionLabel(s)),
    el(
      "div",
      { class: "decision-question" },
      pending.summary || "No request text captured.",
    ),
  );
  if (
    s.last.event_id !== pending.event_id &&
    s.last.summary &&
    s.last.summary !== pending.summary
  )
    block.append(
      el(
        "div",
        { class: "decision-context" },
        el("span", { class: "quiet" }, "Last activity"),
        el("div", {}, s.last.summary),
      ),
    );
  const review = el(
    "button",
    { type: "button", "data-key": "review-context", "aria-expanded": "false" },
    "Review context",
  );
  const history = el("div", { class: "decision-history", role: "status" });
  let request: AbortController | undefined;
  review.onclick = async () => {
    if (review.getAttribute("aria-expanded") === "true") {
      request?.abort();
      request = undefined;
      review.setAttribute("aria-expanded", "false");
      review.textContent = "Review context";
      history.replaceChildren();
      return;
    }
    review.setAttribute("aria-expanded", "true");
    review.textContent = "Hide context";
    history.textContent = "Reading earlier activity…";
    const controller = (request = new AbortController());
    const timer = setTimeout(() => controller.abort(), READ_DEADLINE_MS);
    try {
      if (!s.id || s.id === "." || s.id === "..") throw Error();
      const events = await sessionEvents(s.id, "timeline", controller.signal);
      if (request !== controller || !block.isConnected) return;
      // The timeline endpoint is native-ID scoped. Check both source and
      // session even when locating the request itself.
      const here = events.filter(
        (e) => e.source === s.source && e.session_id === s.id,
      );
      const end = here.findIndex((e) => e.id === pending.event_id);
      if (end < 0) throw Error();
      const before = here
        .slice(0, end)
        .filter((e) => e.summary && e.name !== "state.transition")
        .slice(-3);
      history.textContent = before.length
        ? "Before this interruption"
        : "No earlier activity captured.";
      for (const e of before) {
        const at = Date.parse(e.source_time ?? e.time);
        history.append(
          el(
            "div",
            {},
            el(
              "time",
              {},
              Number.isFinite(at) ? new Date(at).toLocaleTimeString() : "",
            ),
            " ",
            stripControl(e.summary!),
          ),
        );
      }
    } catch {
      if (request === controller)
        history.textContent = "Earlier activity unavailable for this request.";
    } finally {
      clearTimeout(timer);
    }
  };
  block.append(review, history);
  return block;
}

export function returnControls(
  s: AttentionSession,
  run: ActionsUi["run"],
  bridge: AgentReturn,
) {
  const host = el("div", { class: "agent-return" });
  const status = el("div", { role: "status", class: "quiet" });
  const active = () =>
    host.isConnected &&
    !host.closest("[inert]") &&
    !document.querySelector("dialog.room[open]");
  const add = (key: string, label: string, action: () => void) => {
    const b = el("button", { type: "button", "data-key": key }, label);
    b.onclick = action;
    host.append(b);
    return b;
  };
  if (uuid.test(s.id) && ["claude-code", "codex"].includes(s.source)) {
    const go = add("go-agent", "Go to agent", async () => {
      go.disabled = true;
      status.textContent = "Looking for this session in T3 Code…";
      try {
        const url = await bridge.lookup(s.source, s.id);
        if (!active()) {
          status.textContent = "";
          return;
        }
        if (!validThread(url)) {
          status.textContent =
            "No unique T3 thread found. Use the resume command in the project folder.";
          return;
        }
        await bridge.launch(url);
        status.textContent =
          "Sent to T3 Code. Return here for the next request.";
      } catch {
        status.textContent =
          "Could not open T3 Code. Use the resume command in the project folder.";
      } finally {
        go.disabled = false;
      }
    });
    go.className = "primary";
    go.title =
      "Find the exact session in local T3 Code logs and open its thread";
  }
  for (const action of actionsForSession(s)) {
    add(action.id, action.label, () => void run(action.request, action.label));
  }
  if (bridge.desktop && isAbsPath(s.cwd)) {
    const path = s.cwd!;
    for (const [kind, label] of [
      ["terminal", "Open folder in Terminal"],
      ["editor", "Open folder in VS Code"],
    ] as const)
      add(
        "agent-" + kind,
        label,
        () => void run({ type: "open", kind, path }, label),
      );
  }
  if (!host.childElementCount)
    status.textContent =
      "No direct return available. Copy the session ID to locate this agent.";
  host.append(status);
  return host;
}
