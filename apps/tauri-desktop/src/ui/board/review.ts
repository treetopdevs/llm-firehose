import type { Row } from "./model";
import { el } from "../../dom";
import { belongsTo } from "./assignments";
import { createOutcomes, outcomeView } from "./outcome";

import { reviewInfo } from "./review-history";

export type Review = "Reviewed" | "Reopened" | "Archived" | "Ready to review";

export function reviewState(
  row: Row,
  outcomes: ReturnType<typeof createOutcomes>,
  info = reviewInfo(row),
): Review | undefined {
  const a = row.assignment;
  if (!a?.prompt || row.needs || row.state === "snoozed") return;
  const saved = info.state;
  if (saved && ["Reviewed", "Reopened", "Archived"].includes(saved))
    return saved;
  if (
    row.state === "done" ||
    row.state === "failed" ||
    (a.earlier &&
      outcomes
        .read(row)
        ?.items.some((i) => i.turn.state === "ended" || i.problem))
  )
    return "Ready to review";
}

// Links can point at follow-ups that have since been joined or split.
export function linkedGroup(root: Row, candidates: Row[]) {
  const members = [root];
  const seen = new Set([root.key]);
  const missing = new Set<string>();
  for (const row of members) {
    for (const key of row.assignment!.links) {
      const target = candidates.find(
        (r) => r.assignment && belongsTo(key, r.key, r.assignment),
      );
      if (!target) {
        missing.add(key);
        continue;
      }
      if (!seen.has(target.key)) {
        members.push(target);
        seen.add(target.key);
      }
    }
  }
  return { members, missing: missing.size };
}

export function linkedView(
  group: ReturnType<typeof linkedGroup>,
  outcomes: ReturnType<typeof createOutcomes>,
  check: HTMLElement,
  receipt: (id: string, label: string, session: Row["session"]) => HTMLElement,
  errors: Set<string>,
) {
  const box = el(
    "section",
    { class: "linked-outcomes" },
    el("h3", {}, "Linked outcomes"),
  );
  let failures = 0,
    waiting = 0,
    replies = 0,
    unknown = group.missing;
  const rows = el("div");
  for (const row of group.members) {
    const key = row.assignment!.sessionKey;
    const result = errors.has(key) ? undefined : outcomes.read(row);
    if (result?.items.some((i) => i.problem)) failures++;
    if (result?.items.some((i) => i.text)) replies++;
    if (row.needs || row.state === "snoozed") waiting++;
    if (
      !result?.items.length ||
      result.gaps ||
      result.items.some(
        (item) =>
          item.missing ||
          item.turn.omitted_steps ||
          item.turn.state === "no_end_captured",
      )
    )
      unknown++;
    const detail = el(
      "details",
      { "data-member": row.key },
      el(
        "summary",
        {},
        el("strong", {}, row.agent + " · " + row.title),
        el(
          "div",
          {
            class:
              row.needs || result?.items.some((i) => i.problem)
                ? "urgent"
                : "quiet",
          },
          [
            row.request || row.state,
            reviewState(row, outcomes),
            errors.has(key)
              ? "Unable to read session"
              : (result?.headline ??
                (row.assignment?.prompt ? "Unchecked" : "No captured request")),
          ]
            .filter(Boolean)
            .join(" · "),
        ),
      ),
    );
    if (result)
      detail.append(
        outcomeView(result, (id, label) => receipt(id, label, row.session)),
      );
    else
      detail.append(
        el(
          "div",
          { class: "quiet" },
          "No evidence loaded for this assignment.",
        ),
      );
    rows.append(detail);
  }
  box.append(
    el(
      "div",
      {},
      [
        waiting + " waiting",
        failures + " with failures",
        replies + " with replies",
        unknown + " incomplete",
      ].join(" · "),
    ),
    check,
    rows,
  );
  if (group.missing)
    box.append(
      el(
        "div",
        { class: "quiet" },
        group.missing + " linked assignments unavailable in this snapshot.",
      ),
    );
  return box;
}
