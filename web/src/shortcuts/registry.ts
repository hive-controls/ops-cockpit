// The one module that owns every key binding (UI spec section 2). A key
// belongs to exactly one scope, "global" or one view; a duplicate registration
// throws, and a test pins the table.

export type Scope = "global" | (string & {});

export interface Shortcut {
  /** Normalised: lower-case key, with "mod+" for Ctrl/Cmd, for example "mod+k", "/", "?". */
  key: string;
  scope: Scope;
  description: string;
  /** Needs no modifier: can be turned off in Preferences (WCAG 2.1.4) and never fires inside inputs. */
  singleKey: boolean;
}

const table = new Map<string, Shortcut>();

export function registerShortcut(s: Shortcut): void {
  const existing = table.get(s.key);
  if (existing) {
    throw new Error(`shortcut ${s.key} is already bound in scope ${existing.scope}; ${s.scope} may not reuse it`);
  }
  table.set(s.key, s);
}

export function shortcuts(): Shortcut[] {
  return [...table.values()];
}

/** For tests only. */
export function resetShortcutsForTest(): void {
  table.clear();
}

export function normaliseKey(e: Pick<KeyboardEvent, "key" | "ctrlKey" | "metaKey" | "altKey">): string {
  const k = e.key.length === 1 ? e.key.toLowerCase() : e.key;
  return (e.ctrlKey || e.metaKey ? "mod+" : "") + (e.altKey ? "alt+" : "") + k;
}

export function isEditable(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target.isContentEditable;
}

export const GLOBAL_SHORTCUTS: Shortcut[] = [
  { key: "/", scope: "global", description: "Search", singleKey: true },
  { key: "mod+k", scope: "global", description: "Search", singleKey: false },
  { key: "?", scope: "global", description: "Show keyboard shortcuts", singleKey: true },
];

let registered = false;
/** Registers the global bindings once. */
export function registerGlobalShortcuts(): void {
  if (registered && table.has("/")) return;
  registered = true;
  for (const s of GLOBAL_SHORTCUTS) if (!table.has(s.key)) registerShortcut(s);
}
