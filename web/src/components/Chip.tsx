import type { ReactNode } from "react";
import { Glyph, type GlyphName } from "./Icon";
import { MechanismAbsent, MechanismArmed, MechanismLive, MechanismPresentInert } from "../generated/cockpitapi";
import { operatorText } from "../lib/text";

export type Tone = "live" | "armed" | "inert" | "absent" | "danger" | "stale" | "accent" | "neutral";

/**
 * Every state chip is a glyph plus a word (X-10): colour is only a reinforcement.
 * `children` is the word; a chip without text is not constructible.
 */
export function Chip({ tone, glyph, children, title, className }: { tone: Tone; glyph: GlyphName; children: ReactNode; title?: string; className?: string }) {
  return (
    <span className={`chip chip--${tone}${className ? " " + className : ""}`} title={title}>
      <Glyph name={glyph} />
      <span className="chip__word">{children}</span>
    </span>
  );
}

const MECH: Record<string, { glyph: GlyphName; tone: Tone; word: string }> = {
  [MechanismAbsent]: { glyph: "mech-absent", tone: "absent", word: "Absent" },
  [MechanismPresentInert]: { glyph: "mech-inert", tone: "inert", word: "Present, inert" },
  [MechanismArmed]: { glyph: "mech-armed", tone: "armed", word: "Armed" },
  [MechanismLive]: { glyph: "mech-live", tone: "live", word: "Live" },
};

/** The honest-state vocabulary: shape, word and colour for absent | present-inert | armed | live. */
export function MechanismState({ state, trusted = true }: { state: string; trusted?: boolean }) {
  const m = MECH[state];
  // Reporter-supplied text: format and bidi characters stripped, truncated.
  if (!m) return <Chip tone="neutral" glyph="info">Unrecognized: {operatorText(state).shown}</Chip>;
  // Mechanism state read from stale or unverifiable data is never shown in a state colour.
  return (
    <Chip tone={trusted ? m.tone : "stale"} glyph={m.glyph}>
      {m.word}
    </Chip>
  );
}

/** What the UI knows about a datum, orthogonal to mechanism state (UI spec 1.3). */
export function EvidenceChip({ kind, title, children }: { kind: "stale" | "not-reported" | "derived" | "error"; title?: string; children?: ReactNode }) {
  switch (kind) {
    case "stale":
      return (
        <Chip tone="stale" glyph="stale" className="chip--hatch" title={title}>
          {children ?? "STALE"}
        </Chip>
      );
    case "not-reported":
      return (
        <Chip tone="neutral" glyph="not-reported" className="chip--dashed" title={title}>
          {children ?? "Not reported"}
        </Chip>
      );
    case "derived":
      return (
        <Chip tone="neutral" glyph="derived" title={title}>
          {children ?? "Derived"}
        </Chip>
      );
    case "error":
      return (
        <Chip tone="danger" glyph="error" title={title}>
          {children ?? "Error"}
        </Chip>
      );
  }
}
