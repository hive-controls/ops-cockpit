import type { ReactNode } from "react";
import { Glyph, type GlyphName } from "./Icon";

/** A banner that appears only when something is degraded, stale, offline or new. */
export function StatusBanner({ tone, glyph, children, actions }: { tone: "warn" | "danger" | "info"; glyph: GlyphName; children: ReactNode; actions?: ReactNode }) {
  return (
    <div className={`banner banner--${tone}`}>
      <p className="banner__text">
        <Glyph name={glyph} /> {children}
      </p>
      {actions ? <div className="banner__actions">{actions}</div> : null}
    </div>
  );
}
