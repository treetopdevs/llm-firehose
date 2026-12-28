// Navigation aliases: retired lens names that now land on an altitude and an
// encoding. Pure, so the shell, the tests and later slices share one table.
import type { Scope } from "./scope";

export type AliasName = "live" | "attention" | "strata" | "ecosystem" | "workspace";

const ALIASES: ReadonlySet<string> = new Set<AliasName>(["live", "attention", "strata", "ecosystem", "workspace"]);

export const isAlias = (n: string): n is AliasName => ALIASES.has(n);

export interface Landing {
  panel: "fleet" | "project" | "sessions" | "files";
  fileMode?: "map";
  /** Project encoding chip. */
  encoding?: string;
  /** Fleet host encoding. */
  fleetEncoding?: "events" | "strata";
  needsOnly?: true;
}

/** Where an alias lands. Landings never clear scope; Needs you shows the inbox on the Worktree rung. */
export function resolveAlias(name: AliasName, sc: Scope, isRegistered?: (projectId: string) => boolean): Landing {
  switch (name) {
    case "strata": return { panel: "fleet", fleetEncoding: "strata" };
    case "ecosystem": return { panel: "files", fileMode: "map" };
    case "workspace": return { panel: "project", encoding: "graph" };
    case "live":
      // A registered project lands on its Events chip (already narrowed by the scope); anything else on Fleet Events.
      if (sc.project !== undefined && isRegistered?.(sc.project)) return { panel: "project", encoding: "events" };
      return { panel: "fleet", fleetEncoding: "events" };
    case "attention": return { panel: "sessions", needsOnly: true };
  }
}

export interface RecordedPlace { panel: string; view?: string }

/** Views that were removed, by panel, and the view that now carries what they showed. */
const RETIRED_VIEWS: Readonly<Record<string, Readonly<Record<string, string>>>> = {
  fleet: { dwell: "map", matrix: "map", airspace: "map" },
};

/**
 * Where a recorded place (a Back or Forward entry) lands now. A live place is returned as it is;
 * a retired lens name lands where its alias does, a retired view on its replacement, and a panel
 * that no longer exists on All projects. Retiring a view means adding it here, not at each caller.
 */
export function currentPlace(p: RecordedPlace, sc: Scope, hasPanel: (panel: string) => boolean, isRegistered?: (projectId: string) => boolean): RecordedPlace {
  if (isAlias(p.panel)) {
    const land = resolveAlias(p.panel, sc, isRegistered);
    const view = land.fleetEncoding ?? land.encoding ?? land.fileMode ?? (land.needsOnly ? "needs" : undefined);
    return view === undefined ? { panel: land.panel } : { panel: land.panel, view };
  }
  if (!hasPanel(p.panel)) return { panel: "fleet" };
  const view = p.view === undefined ? undefined : (RETIRED_VIEWS[p.panel]?.[p.view] ?? p.view);
  return view === undefined ? { panel: p.panel } : { panel: p.panel, view };
}

/** The shared detail pane's inspector belongs only to the Session panel; every other real panel change closes it. */
export const inspectorBelongsTo = (panel: string): boolean => panel === "session";
