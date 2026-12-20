import { beforeEach, describe, expect, it } from "vitest";
import { GLOBAL_SHORTCUTS, normaliseKey, registerGlobalShortcuts, registerShortcut, resetShortcutsForTest, shortcuts } from "./registry";

beforeEach(() => resetShortcutsForTest());

describe("shortcut registry (SH-11)", () => {
  it("rejects a duplicate key binding, in any scope", () => {
    registerShortcut({ key: "j", scope: "fleet", description: "next", singleKey: true });
    expect(() => registerShortcut({ key: "j", scope: "fleet", description: "again", singleKey: true })).toThrow(/already bound/);
    expect(() => registerShortcut({ key: "j", scope: "bus", description: "other view", singleKey: true })).toThrow(/already bound/);
  });
  it("a view may not reuse a global key", () => {
    registerGlobalShortcuts();
    for (const g of GLOBAL_SHORTCUTS) {
      expect(() => registerShortcut({ key: g.key, scope: "memory", description: "x", singleKey: g.singleKey })).toThrow(/already bound in scope global/);
    }
  });
  it("global registration is idempotent", () => {
    registerGlobalShortcuts();
    registerGlobalShortcuts();
    expect(shortcuts().map((s) => s.key).sort()).toEqual([...GLOBAL_SHORTCUTS.map((s) => s.key)].sort());
  });
  it("the shipped global table itself has no duplicate", () => {
    const keys = GLOBAL_SHORTCUTS.map((s) => s.key);
    expect(new Set(keys).size).toBe(keys.length);
  });
  it("normalises modifiers", () => {
    expect(normaliseKey({ key: "K", ctrlKey: true, metaKey: false, altKey: false })).toBe("mod+k");
    expect(normaliseKey({ key: "k", ctrlKey: false, metaKey: true, altKey: false })).toBe("mod+k");
    expect(normaliseKey({ key: "/", ctrlKey: false, metaKey: false, altKey: false })).toBe("/");
  });
});
