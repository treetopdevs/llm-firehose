import type { FirehoseEvent, SessionAutopsy } from "../../api";
import { sessionRefKey } from "../../scope";
import { el } from "../../dom";
import { stripControl } from "../score/model";
import type { Row } from "./model";

type Request = { id: string; text: string; at: number; turn?: number };
export type Assignment = {
  sessionKey: string;
  original: string;
  objective: string;
  prompt?: Request;
  earlier: boolean;
  custom: boolean;
};
type Edit = { title: string; objective: string };
const prefix = "firehose.assignment.v1.";
const valid = (text: unknown): text is string =>
  typeof text === "string" &&
  !!text.trim() &&
  !/^\s*(?:<task-notification>|Update on pull request #\d+ .*which T3 Code is watching|Delegated task .*\[(completed|failed|cancelled)\]|<system-reminder>|# AGENTS\.md instructions|You are in a side chat beside)/is.test(
    text,
  ) &&
  !/^(yes|ok|okay|thanks|continue|keep going|go ahead|yeah|(?:PR\s*)?#?\d+\s+merged)[.! ]*$/i.test(
    text.trim(),
  );
const titleOf = (text: string) => {
  const line = text.trim().split("\n")[0].replace(/\s+/g, " ");
  return line.length > 96 ? `${line.slice(0, 95)}…` : line;
};

export function createAssignments() {
  const history = new Map<string, Request[]>();
  const edits = new Map<string, Edit | null>();
  function read(key: string) {
    if (!edits.has(key)) {
      let value: Edit | null = null;
      try {
        const v = JSON.parse(localStorage.getItem(prefix + key) ?? "null");
        if (typeof v?.title === "string" && typeof v.objective === "string")
          value = v;
      } catch {
        /* Unavailable storage leaves the source label intact. */
      }
      edits.set(key, value);
    }
    return edits.get(key);
  }
  function add(key: string, p: Request) {
    if (!p.id || !valid(p.text)) return false;
    const items = history.get(key) ?? [];
    const existing = items.find((i) => i.id === p.id);
    if (existing) {
      existing.turn ??= p.turn;
      return false;
    }
    items.push({ ...p, text: stripControl(p.text).slice(0, 2000) });
    if (items.length > 1 && items[items.length - 2].at > p.at)
      items.sort((a, b) => a.at - b.at);
    if (items.length > 100) items.shift();
    history.set(key, items);
    return true;
  }
  function observe(ev: FirehoseEvent) {
    if (ev.category !== "prompt" || !ev.session_id) return false;
    const text = ev.payload?.message ?? ev.payload?.prompt;
    const at = Date.parse(ev.time);
    return (
      valid(text) &&
      Number.isFinite(at) &&
      add(sessionRefKey(ev.source, ev.session_id), { id: ev.id, text, at })
    );
  }
  function importReport(row: Row, report: SessionAutopsy) {
    if (
      report.session_id !== row.session.id ||
      report.sources.length !== 1 ||
      report.sources[0] !== row.session.source
    )
      throw Error();
    const key = row.assignment?.sessionKey ?? row.key;
    for (const t of report.turns) {
      const at = Date.parse(t.first_time);
      for (const p of t.asked)
        if (
          Number.isFinite(at) &&
          valid(p.text) &&
          ["captured", "truncated"].includes(p.status)
        )
          add(key, { id: p.event_id, text: p.text, at, turn: t.index });
    }
    return history.get(key)?.length ?? 0;
  }
  function project(rows: Row[]): Row[] {
    return rows.flatMap((row) => {
      const list = history.get(row.key);
      const sessionEdit = read(row.key);
      return (list?.length ? list : [undefined]).map((prompt, i) => {
        const earlier = !!list && i < list.length - 1;
        const key = prompt ? JSON.stringify([row.key, prompt.id]) : row.key;
        const edit = read(key);
        const original = prompt ? titleOf(prompt.text) : row.title;
        const assignment: Assignment = {
          sessionKey: row.key,
          original,
          objective:
            edit?.objective ||
            sessionEdit?.objective ||
            sessionEdit?.title ||
            row.title,
          prompt,
          earlier,
          custom: !!(edit?.objective || sessionEdit?.objective),
        };
        return {
          ...row,
          key,
          assignment,
          title: edit?.title || original,
          ...(earlier
            ? {
                state: "Earlier request",
                needs: false,
                at: prompt!.at,
                request: undefined,
                last: row.title,
              }
            : {}),
        };
      });
    });
  }
  function editor(row: Row, redraw: () => void) {
    const a = row.assignment!;
    const form = el("form", { class: "assignment-edit" });
    const title = el("input", {
      "aria-label": "Assignment name",
      maxlength: "120",
      placeholder: a.original,
    });
    const objective = el("input", {
      "aria-label": "Objective",
      maxlength: "120",
      placeholder: row.session.title || "Use session name",
    });
    title.value = read(row.key)?.title ?? "";
    objective.value = read(row.key)?.objective ?? "";
    const status = el(
      "small",
      { role: "status" },
      "Saved on this device. Clear both fields to reset.",
    );
    const cancel = el("button", { type: "button" }, "Cancel");
    cancel.onclick = () => form.remove();
    form.append(
      el("label", {}, "Assignment name", title),
      el("label", {}, "Objective", objective),
      status,
      el("button", { type: "submit" }, "Save"),
      cancel,
    );
    form.onsubmit = (e) => {
      e.preventDefault();
      const edit = {
        title: title.value.trim(),
        objective: objective.value.trim(),
      };
      try {
        if (edit.title || edit.objective)
          localStorage.setItem(prefix + row.key, JSON.stringify(edit));
        else localStorage.removeItem(prefix + row.key);
      } catch {
        status.textContent = "Could not save on this device.";
        return;
      }
      edits.set(row.key, edit);
      form.remove();
      redraw();
    };
    return form;
  }
  return { observe, project, editor, importReport };
}
