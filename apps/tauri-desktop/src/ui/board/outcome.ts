import type { AutopsyTurn, SessionAutopsy } from "../../api";
import { el } from "../../dom";
import { stripControl } from "../score/model";
import type { Row } from "./model";

type Step = AutopsyTurn["steps"][number];
const failed = (s: Step) =>
  s.outcome === "failed" ||
  s.category === "error" ||
  (s.exit_code != null && s.exit_code !== 0);

function evidence(turn: AutopsyTurn) {
  const steps = turn.steps ?? [];
  const byId = new Map(steps.map((s) => [s.event_id, s]));
  const repeated = new Set<string>();
  const recovered = new Set<string>();
  // Only an explicit zero for the same command can qualify a prior failure.
  // Follow consecutive failures, never cross a missing or ambiguous result.
  for (const step of steps) {
    if (step.exit_code !== 0 || step.outcome !== "ended" || turn.omitted_steps)
      continue;
    let prior = byId.get(step.previous_event_id ?? "");
    while (prior && failed(prior) && !recovered.has(prior.event_id)) {
      recovered.add(prior.event_id);
      repeated.add(step.event_id);
      prior = byId.get(prior.previous_event_id ?? "");
    }
  }
  const tools = turn.tools ?? [];
  const missing = tools.reduce((n, t) => n + t.no_result, 0);
  const failures = tools.reduce((n, t) => n + t.failed, 0);
  const problem =
    turn.state === "failed" ||
    failures > recovered.size ||
    steps.some((s) => failed(s) && !recovered.has(s.event_id));
  const reply = turn.reply;
  const text =
    reply?.text && ["captured", "truncated"].includes(reply.status)
      ? stripControl(reply.text)
      : "";
  const headline = problem
    ? text
      ? "Compare reply with failure"
      : "Failure recorded"
    : turn.state === "aborted"
      ? "Turn aborted"
      : missing
        ? "Missing tool results"
        : repeated.size
          ? "Repeat exited 0 after failure"
          : turn.state === "no_end_captured"
            ? "No turn end captured"
            : text
              ? "Reply captured"
              : "No readable reply";
  return { turn, steps, text, headline, problem, repeated, missing, failures };
}

// Keep a few explicitly requested snapshots in memory. Never persist reply text.
export function createOutcomes() {
  const cache = new Map<
    string,
    {
      revision: string;
      report: SessionAutopsy;
      turns: Map<string, AutopsyTurn>;
    }
  >();
  function remember(row: Row, report: SessionAutopsy, capacity = 6) {
    if (
      report.sources.length !== 1 ||
      report.sources[0] !== row.session.source ||
      report.session_id !== row.session.id
    )
      throw Error("Wrong session");
    const key = row.assignment?.sessionKey ?? row.key;
    const turns = new Map<string, AutopsyTurn>();
    for (const turn of report.turns)
      for (const p of turn.asked) turns.set(p.event_id, turn);
    cache.delete(key);
    while (cache.size >= Math.max(6, capacity))
      cache.delete(cache.keys().next().value!);
    cache.set(key, { revision: row.revision, report, turns });
  }
  function read(row: Row) {
    const a = row.assignment;
    if (!a?.prompt) return;
    const snapshot = cache.get(a.sessionKey);
    if (!snapshot || snapshot.revision !== row.revision) return;
    const ids = new Set([a.prompt, ...a.followups].map((p) => p.id));
    const matched = new Set<AutopsyTurn>();
    let gaps = 0;
    for (const id of ids) {
      const turn = snapshot.turns.get(id);
      if (!turn?.index || turn.asked.some((p) => !ids.has(p.event_id))) gaps++;
      else matched.add(turn);
    }
    const items = [...matched].reverse().map(evidence);
    const important = items.find((item) => item.problem) ?? items[0];
    return {
      items,
      gaps,
      report: snapshot.report,
      headline: important
        ? "Turn " + important.turn.index + " · " + important.headline
        : "No attributable turn",
    };
  }
  return { remember, read, forget: (key: string) => cache.delete(key) };
}

type Outcome = NonNullable<
  ReturnType<ReturnType<typeof createOutcomes>["read"]>
>;
const note = (text: string) => el("div", { class: "quiet" }, text);

export function outcomeView(
  outcome: Outcome,
  receipt: (id: string, label: string) => HTMLElement,
) {
  const box = el(
    "section",
    { class: "assignment-outcome" },
    el("h3", {}, "Outcome"),
  );
  if (outcome.report.last_time)
    box.append(
      note(
        "Snapshot through " +
          new Date(outcome.report.last_time).toLocaleString(),
      ),
    );
  if (outcome.gaps)
    box.append(
      note(
        "Some requests have no separate captured turn. Shared or unassigned evidence is excluded.",
      ),
    );
  for (const item of outcome.items) {
    const {
      turn,
      text,
      steps,
      headline,
      repeated,
      problem,
      missing,
      failures,
    } = item;
    const group = el(
      "div",
      { class: "outcome-turn" },
      el(
        "strong",
        { class: problem ? "urgent" : "" },
        "Turn " + turn.index + " · " + headline,
      ),
    );
    const reply = turn.reply;
    group.append(el("h4", {}, "Last agent reply"));
    if (text) group.append(el("div", { class: "assignment-prompt" }, text));
    if (reply)
      group.append(
        receipt(
          reply.event_id,
          {
            captured: "Reply evidence",
            truncated: "Reply truncated · Evidence",
            digested: "Only a digest captured",
            not_captured: "Reply text unavailable",
          }[reply.status],
        ),
      );
    else group.append(note("No reply captured."));
    group.append(el("h4", {}, "Observed evidence"));
    const state = {
      ended: "Turn ended",
      failed: "Turn failed",
      aborted: "Turn aborted",
      no_end_captured: "No end captured",
    }[turn.state];
    group.append(
      note(
        [
          state,
          failures && failures + " failed calls",
          missing && missing + " missing results",
          turn.omitted_steps && turn.omitted_steps + " steps omitted",
        ]
          .filter(Boolean)
          .join(" · "),
      ),
    );
    for (const step of steps) {
      const result = repeated.has(step.event_id)
        ? "Repeat exited 0"
        : step.exit_code != null
          ? "Exit " + step.exit_code
          : step.outcome === "no_result"
            ? "No result captured"
            : step.outcome === "ended"
              ? "Call ended"
              : step.outcome;
      const detail = receipt(
        step.event_id,
        [
          result,
          stripControl(step.summary || step.category),
          ...(step.paths ?? []).map(
            (path) => "File activity · " + stripControl(path),
          ),
        ]
          .filter(Boolean)
          .join(" · "),
      );
      if (failed(step)) detail.classList.add("urgent");
      group.append(detail);
    }
    if (!steps.length) group.append(note("No steps captured."));
    box.append(group);
  }
  box.append(
    note(
      "An ended call or file path alone can’t confirm the requested change.",
    ),
  );
  const limits = outcome.report.unknowns ?? [];
  if (limits.length)
    box.append(
      el(
        "details",
        {},
        el("summary", {}, "Session capture limits"),
        ...limits.map((u) => note(stripControl(u.detail))),
      ),
    );
  return box;
}
