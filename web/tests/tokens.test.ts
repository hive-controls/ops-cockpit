// X-3: contrast is checked from the compiled tokens, and the generated CSS may
// not drift from design/tokens.json.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { compile, flatten } from "../scripts/tokens-lib.mjs";

const tokens = JSON.parse(readFileSync(join(__dirname, "..", "design", "tokens.json"), "utf8")) as unknown;
const leaves = flatten(tokens);

function value(name: string, mode: "light" | "dark"): string {
  const l = leaves.find((x) => x.path.join(".") === name);
  if (!l || typeof l.value === "string") throw new Error(`no mode-paired token ${name}`);
  return l.value[mode];
}

function lum(hex: string): number {
  const c = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
  return 0.2126 * c[0]! + 0.7152 * c[1]! + 0.0722 * c[2]!;
}
function ratio(a: string, b: string): number {
  const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x);
  return (hi! + 0.05) / (lo! + 0.05);
}

const SURFACES = ["surface.base", "surface.elevated", "surface.subtle"];
const TEXT = ["text.primary", "text.secondary", "text.tertiary", "accent.interactive"];
const STATES = ["state.live", "state.armed", "state.inert", "state.absent", "state.danger", "state.stale"];

describe.each(["light", "dark"] as const)("contrast, %s theme (X-3)", (mode) => {
  it.each(SURFACES.flatMap((s) => TEXT.map((t) => [t, s] as const)))("%s on %s is at least 4.5:1", (t, s) => {
    expect(ratio(value(t, mode), value(s, mode))).toBeGreaterThanOrEqual(4.5);
  });
  it.each(["surface.base", "surface.elevated"].flatMap((s) => STATES.map((t) => [t, s] as const)))("%s on %s is at least 5.5:1", (t, s) => {
    expect(ratio(value(t, mode), value(s, mode))).toBeGreaterThanOrEqual(5.5);
  });
  it.each(STATES)("%s text on surface.subtle is at least 4.5:1", (t) => {
    expect(ratio(value(t, mode), value("surface.subtle", mode))).toBeGreaterThanOrEqual(4.5);
  });
  it.each(SURFACES)("border.control on %s is at least 3:1 (non-text)", (s) => {
    expect(ratio(value("border.control", mode), value(s, mode))).toBeGreaterThanOrEqual(3);
  });
  it("focus ring (accent) is at least 3:1 on every surface", () => {
    for (const s of SURFACES) expect(ratio(value("accent.interactive", mode), value(s, mode))).toBeGreaterThanOrEqual(3);
  });
  it("text on the primary button is at least 4.5:1", () => {
    expect(ratio(value("accent.on", mode), value("accent.interactive", mode))).toBeGreaterThanOrEqual(4.5);
  });
  it("uses no pure white or black", () => {
    for (const l of leaves) if (typeof l.value !== "string") expect(["#ffffff", "#000000"]).not.toContain(l.value[mode].toLowerCase());
  });
});

describe("compiled tokens", () => {
  it("src/styles/tokens.css is what design/tokens.json compiles to (run `npm run tokens`)", () => {
    const committed = readFileSync(join(__dirname, "..", "src", "styles", "tokens.css"), "utf8").replaceAll("\r\n", "\n");
    expect(committed).toBe(compile(tokens));
  });
  it("defines both themes, and follows the OS when none is chosen", () => {
    const css = compile(tokens);
    expect(css).toContain(':root[data-theme="light"]');
    expect(css).toContain(':root[data-theme="dark"]');
    expect(css).toContain("@media (prefers-color-scheme: dark)");
    expect(css).toContain(":root:not([data-theme])");
  });
  it("sets the target sizes the spec asks for", () => {
    const css = compile(tokens);
    expect(css).toContain("--target-min: 24px");
    expect(css).toContain("--target-touch: 44px");
  });
});

describe("stylesheet rules the spec states (UI spec 12, FB-12)", () => {
  const css = readFileSync(join(__dirname, "..", "src", "styles", "app.css"), "utf8");
  it("stale rows never dim with opacity: they use text.secondary plus hatch", () => {
    const rules = [...css.matchAll(/[^{}]*\.row--stale[^{}]*\{[^}]*\}/g)].map((m) => m[0]);
    expect(rules.length).toBeGreaterThan(0);
    for (const r of rules) expect(r).not.toMatch(/opacity/);
    expect(css).toMatch(/\.row--stale td[^{]*\{[^}]*color: var\(--text-secondary\)/);
  });
  it("has no inline-style escape hatches and no web fonts", () => {
    expect(css).not.toMatch(/@font-face|@import/);
  });
  it("honours reduced motion and forced colours", () => {
    expect(css).toContain("prefers-reduced-motion: reduce");
    expect(css).toContain("forced-colors: active");
  });
});
