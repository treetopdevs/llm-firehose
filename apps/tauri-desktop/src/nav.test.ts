import { describe, expect, test } from "vitest";
import { currentPlace, isAlias, resolveAlias } from "./nav";

const sc = { window: "live" } as const;

test("legacy routes open recurring errors and the File map", () => {
  expect(resolveAlias("strata", sc)).toEqual({ panel: "fleet", fleetEncoding: "strata" });
  expect(resolveAlias("ecosystem", { ...sc, project: "p" })).toEqual({ panel: "files", fileMode: "map" });
});

test("resolveAlias lands workspace on the Project Graph chip", () => {
  expect(resolveAlias("workspace", sc)).toEqual({ panel: "project", encoding: "graph" });
});

test("isAlias recognises alias names only", () => {
  for (const n of ["live", "attention", "strata", "ecosystem", "workspace"]) expect(isAlias(n), n).toBe(true);
  for (const n of ["score", "fleet", "project", "nope"]) expect(isAlias(n), n).toBe(false);
});

test("resolveAlias live: Fleet Events, or Project Events when the project is registered", () => {
  const reg = (id: string) => id === "p";
  expect(resolveAlias("live", sc, reg)).toEqual({ panel: "fleet", fleetEncoding: "events" });
  expect(resolveAlias("live", { ...sc, project: "p" }, reg)).toEqual({ panel: "project", encoding: "events" });
  expect(resolveAlias("live", { ...sc, project: "ghost" }, reg)).toEqual({ panel: "fleet", fleetEncoding: "events" });
  expect(resolveAlias("live", { ...sc, project: "p", worktree: "w" }, reg)).toEqual({ panel: "project", encoding: "events" });
  expect(resolveAlias("live", { ...sc, worktree: "w" }, reg)).toEqual({ panel: "fleet", fleetEncoding: "events" });
  expect(resolveAlias("live", { ...sc, project: "p" })).toEqual({ panel: "fleet", fleetEncoding: "events" });
});

test("attention lands on the Worktree rung in Needs you mode and never clears scope", () => {
  for (const s of [sc, { ...sc, project: "p" }, { ...sc, project: "p", worktree: "w", session: { id: "x" } }]) {
    const land = resolveAlias("attention", s);
    expect(land).toEqual({ panel: "sessions", needsOnly: true });
    expect("clearContext" in land).toBe(false);
  }
});

test("every alias resolves to a landing", () => {
  for (const n of ["live", "attention", "strata", "ecosystem", "workspace"] as const) {
    expect(["fleet", "project", "sessions", "files"]).toContain(resolveAlias(n, sc).panel);
  }
});

import { inspectorBelongsTo } from "./nav";

test("inspectorBelongsTo is true only for the session panel", () => {
  expect(inspectorBelongsTo("session")).toBe(true);
  for (const n of ["fleet", "project", "sessions", "files", "attention", "live", "doctor"]) expect(inspectorBelongsTo(n), n).toBe(false);
});

describe("a recorded place lands somewhere that still exists", () => {
  const has = (panel: string) => ["fleet", "project", "sessions", "session", "files"].includes(panel);
  test("a live place is returned unchanged", () => {
    expect(currentPlace({ panel: "fleet", view: "lanes" }, sc, has)).toEqual({ panel: "fleet", view: "lanes" });
    expect(currentPlace({ panel: "session", view: "summary" }, sc, has)).toEqual({ panel: "session", view: "summary" });
    expect(currentPlace({ panel: "files" }, sc, has)).toEqual({ panel: "files" });
  });
  test.each(["dwell", "matrix", "airspace"])("the retired Fleet view %s lands on the List", (view) => {
    expect(currentPlace({ panel: "fleet", view }, sc, has)).toEqual({ panel: "fleet", view: "map" });
  });
  test("a retired lens name lands where its alias does", () => {
    expect(currentPlace({ panel: "strata" }, sc, has)).toEqual({ panel: "fleet", view: "strata" });
    expect(currentPlace({ panel: "ecosystem" }, sc, has)).toEqual({ panel: "files", view: "map" });
    expect(currentPlace({ panel: "workspace" }, sc, has)).toEqual({ panel: "project", view: "graph" });
    expect(currentPlace({ panel: "attention" }, sc, has)).toEqual({ panel: "sessions", view: "needs" });
    expect(currentPlace({ panel: "live" }, { ...sc, project: "p" }, has, () => true)).toEqual({ panel: "project", view: "events" });
  });
  test("a panel that no longer exists lands on All projects", () => {
    expect(currentPlace({ panel: "gone", view: "x" }, sc, has)).toEqual({ panel: "fleet" });
  });
});
