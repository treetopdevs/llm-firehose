import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, test } from "vitest";
import { parseRules, type Rule } from "./tokens-helpers";

// Press feedback and focus fills live in plain CSS, so these tests read the
// stylesheet: jsdom neither runs transitions nor matches :active or :focus-visible.
const all: Rule[] = parseRules(readFileSync(resolve(process.cwd(), "src/styles.css"), "utf8"));
/** A rule's selector list, split and trimmed. */
const items = (r: Rule): string[] => r.selector.split(",").map((s) => s.trim());
const top = all.filter((r) => r.context.length === 0);
const reduced = all.filter((r) => r.context.some((c) => /prefers-reduced-motion:\s*reduce/.test(c)));
/** Every declaration block among `rules` whose selector list contains `sel` exactly, joined. */
const body = (rules: Rule[], sel: string): string => rules.filter((r) => items(r).includes(sel)).map((r) => r.body).join(";");

describe("motion tokens", () => {
  test("strong easing curves are defined on :root", () => {
    const root = body(top, ":root");
    expect(root).toMatch(/--ease-out:\s*cubic-bezier\(0\.23,\s*1,\s*0\.32,\s*1\)/);
    expect(root).toMatch(/--ease-in-out:\s*cubic-bezier\(0\.77,\s*0,\s*0\.175,\s*1\)/);
  });
});

describe("detail pane", () => {
  test("opens in one frame: it opens on every row click, and animating width reflows the feed", () => {
    expect(body(top, ".detail")).not.toMatch(/transition/);
    expect(body(top, ".detail.open")).not.toMatch(/transition/);
  });
});

describe("press feedback", () => {
  // The `scale` property, not `transform`, so positioned buttons (graph edge hints
  // use translate) keep their offset and still get feedback.
  test("buttons scale subtly on press with a fast ease-out", () => {
    expect(body(top, "button")).toMatch(/transition:\s*scale\s+1[0-6]0ms\s+var\(--ease-out\)/);
    expect(body(top, "button:active")).toMatch(/(?:^|[;\s])scale:\s*0\.96/);
  });

  test.each([
    ".nav-btn:active",
    ".session-tabs button:active",
    '[role="tablist"] button:active',
    "button:disabled:active",
    'button[aria-disabled="true"]:active',
  ])("%s stays still: switched constantly, or inert", (sel) => {
    expect(body(top, sel)).toMatch(/(?:^|[;\s])scale:\s*none/);
  });

  test("reduced motion drops the press scale", () => {
    expect(body(reduced, "button:active")).toMatch(/(?:^|[;\s])scale:\s*none/);
  });
});

describe("control states", () => {
  const ACTIVE = ':where(:not(:disabled):not([aria-disabled="true"]))';
  test("a disabled control looks disabled and does not take the hover fill", () => {
    expect(body(top, "button:disabled")).toMatch(/opacity:\s*0\.45/);
    expect(body(top, "button:disabled")).toMatch(/cursor:\s*not-allowed/);
    expect(body(top, "button:hover")).toBe("");
    expect(body(top, `button${ACTIVE}:hover`)).toMatch(/background:\s*var\(--bg-hover\)/);
    expect(body(top, ".workspace-graph button:hover")).toBe("");
    expect(body(top, `.workspace-graph button${ACTIVE}:hover`)).toMatch(/background:\s*var\(--bg-hover\)/);
  });

  test("the disabled look comes after every panel button reset that sets a pointer cursor", () => {
    const at = (sel: string) => top.map((r) => items(r).includes(sel)).lastIndexOf(true);
    for (const reset of [".workspace-graph button", ".action-menu > button", ".action-dialog-buttons button", ".session-tabs button"]) {
      expect(at("button:disabled")).toBeGreaterThan(at(reset));
    }
  });

  test.each([".feed-row.selected:hover", ".feed-row.selected:focus-visible", ".fleet-fork.selected:hover", ".fleet-need.selected:hover", ".fleet-dwell-row.selected:hover"])(
    "%s keeps the selected fill",
    (sel) => expect(body(top, sel)).toMatch(/background:\s*var\(--selected\)/),
  );

  test.each([".loops-signatures button[aria-pressed=\"true\"]", ".strata-signatures button[aria-pressed=\"true\"]", ".court button[aria-pressed=\"true\"]"])(
    "%s is a selected fill, not a copy of the focus ring",
    (sel) => {
      expect(body(top, sel)).toMatch(/background:\s*var\(--selected\)/);
      expect(body(top, sel)).not.toMatch(/outline/);
    },
  );

  // `.workspace-graph button` is (0,1,1): a bare class loses to it, so these must be scoped.
  test.each([
    [".workspace-graph .agent-open", /padding:\s*3px 8px/],
    [".workspace-graph .parent-link", /font-family:\s*var\(--font-mono\)/],
    [".workspace-graph .graph-expand", /padding:\s*3px 10px/],
    [".workspace-graph .detail-close", /border:\s*0/],
  ])("%s beats the graph's button reset", (sel, want) => expect(body(top, sel)).toMatch(want));

  test.each([".workspace-graph .agent-open", ".workspace-graph .parent-link", ".workspace-graph .graph-expand"])("%s keeps a 24px target", (sel) => {
    expect(body(top, sel)).toMatch(/min-height:\s*24px/);
  });
});

describe("rendered alignment", () => {
  test("the breadcrumb wrapper is a block: an inline one around the block crumb pushes the title off centre", () => {
    expect(body(top, ".toolbar-crumb .scope-crumb")).toMatch(/display:\s*block/);
    expect(body(top, ".toolbar-crumb .scope-crumb")).toMatch(/margin-left:\s*0/);
  });

  test("worktree children and the needs queue share one left edge", () => {
    expect(body(top, ".fleet-queue")).toMatch(/padding-left:\s*40px/);
  });

  test("child ages line up with the project age past the reserved Actions column", () => {
    expect(body(top, ".fleet-row > .unit-actions")).toMatch(/flex:\s*0 0 60px/);
    expect(body(top, ".fleet-forks")).toMatch(/padding-right:\s*68px/);
  });

  test("feed and worktree columns are wide enough for their longest word", () => {
    expect(body(top, ".cell.source")).toMatch(/min-width:\s*7rem/);
    expect(body(top, ".worktree-item .band-row .state")).toMatch(/min-width:\s*13ch/);
  });

  test("an opened session history keeps a readable column", () => {
    expect(body(top, ".sessions-body:has(.sessions-events:not(:empty)) .sessions-list")).toMatch(/flex:\s*0 1 50%/);
  });
});

describe("colour and surface meaning", () => {
  test("a routine notice is not painted as success", () => {
    expect(body(top, ".sev-notice .cell.summary")).not.toMatch(/--ok/);
  });

  test("the inspector close button rests without a fill", () => {
    expect(body(top, ".detail-close")).toMatch(/background:\s*none/);
  });

  test("the range trigger reads as a control, with tabular numerals", () => {
    const rule = body(top, ".transport-trigger .transport-range");
    expect(rule).toMatch(/font-family:\s*var\(--font-sans\)/);
    expect(rule).toMatch(/font-variant-numeric:\s*tabular-nums/);
  });

  test("file rows sit on the same soft hairline as every other list", () => {
    expect(body(top, ".files-table td")).toMatch(/border-bottom-color:\s*color-mix\(in srgb, var\(--border\) 35%, transparent\)/);
  });
});

describe("motion that fights the pointer", () => {
  test("the range thumb tracks a drag directly", () => {
    expect(body(top, ".transport-thumb")).not.toMatch(/transition/);
  });

  test("the Fleet failure ring animates only the marker and is disabled by Reduce Motion", () => {
    const css = readFileSync(resolve(process.cwd(), "src/styles.css"), "utf8");
    expect(css).toMatch(/\.fleet \.fleet-failure-mark\.changed \{ animation: fleet-failure-pulse/);
    expect(css).toMatch(/@media \(prefers-reduced-motion: reduce\) \{[^}]*\.fleet-failure-mark\.changed \{ animation: none/);
  });

  test("the change flash settles on the row's own fill", () => {
    const css = readFileSync(resolve(process.cwd(), "src/styles.css"), "utf8");
    const flash = css.match(/@keyframes fleet-change \{[\s\S]*?\n\}/)?.[0] ?? "";
    expect(flash).toMatch(/from \{/);
    expect(flash).not.toMatch(/\bto \{/);
  });
});

describe("concentric surfaces", () => {
  const radius = (sel: string) => body(top, sel).match(/border-radius:\s*var\(--radius-(\w+)\)/)?.[1];
  // outer = inner + padding on the token scale: 10 = 6 + 4, and 10 = 4 + 6 for the graph menu.
  test.each([
    [".graph-search-results", ".graph-search-option", "md"],
    [".more-pop", ".more-item", "md"],
    [".action-menu", ".action-menu > button", "md"],
    [".graph-menu", ".graph-menu > button", "sm"],
  ])("%s wraps %s concentrically", (outer, inner, want) => {
    expect(radius(outer)).toBe("lg");
    expect(radius(inner)).toBe(want);
  });

  test.each([".legend", ".action-dialog-card", ".onboarding-card"])("%s uses the one dialog radius", (sel) => {
    expect(radius(sel)).toBe("lg");
  });

  test.each([".court textarea", ".replay textarea", ".court-confirmation:not(:empty)", ".handoff-confirm:not(:empty)", ".replay-confirmation:not(:empty)"])(
    "%s is not a square box among rounded controls",
    (sel) => expect(radius(sel)).toBe("md"),
  );

  test("icons draw at the 1.5 stroke that sits beside regular text", () => {
    const src = readFileSync(resolve(process.cwd(), "src/ui/graph/toolbar.ts"), "utf8");
    expect(src).toContain('s.setAttribute("stroke-width", "1.5")');
  });
});

describe("focus fills", () => {
  // A bare :focus fill sticks after a mouse click, so a clicked row looks hovered
  // until focus moves. Only keyboard focus (:focus-visible) keeps the fill.
  test.each([
    [".matrix-cell:focus", ".matrix-cell:focus-visible"],
    [".dwell-row:focus", ".dwell-row:focus-visible"],
    [".lane-row:focus .lane-hit", ".lane-row:focus-visible .lane-hit"],
    [".score-track:focus .score-hit", ".score-track:focus-visible .score-hit"],
    [".fleet-lane-row:focus .lane-hit", ".fleet-lane-row:focus-visible .lane-hit"],
  ])("%s does not paint the hover fill; %s does", (bare, visible) => {
    expect(body(top, bare)).not.toMatch(/(background|fill):\s*var\(--bg-hover\)/);
    expect(body(top, visible)).toMatch(/(background|fill):\s*var\(--bg-hover\)/);
  });
});
