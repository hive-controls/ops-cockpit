// An inline SVG sprite and a reference to it (no icon library, no icon font).
// Glyph shapes differ from one another, so state never depends on colour.

export type GlyphName =
  | "mech-absent"
  | "mech-inert"
  | "mech-armed"
  | "mech-live"
  | "pass"
  | "warn"
  | "fail"
  | "skip"
  | "stale"
  | "not-reported"
  | "derived"
  | "update"
  | "current"
  | "info"
  | "error"
  | "paused"
  | "offline"
  | "connecting"
  | "live"
  | "lock"
  | "copy"
  | "search"
  | "menu"
  | "external"
  | "refresh"
  | "check"
  | "rooms";

/** Rendered once, by AppShell and by the sign-in page. */
export function IconSprite() {
  return (
    <svg className="sprite" aria-hidden="true" focusable="false" width="0" height="0">
      <defs>
        <symbol id="g-mech-absent" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.75" strokeDasharray="2.6 2.4" />
        </symbol>
        <symbol id="g-mech-inert" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.75" />
          <path d="M4.8 8h6.4" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" />
        </symbol>
        <symbol id="g-mech-armed" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.75" />
          <circle cx="8" cy="8" r="2.2" fill="currentColor" />
        </symbol>
        <symbol id="g-mech-live" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="7" fill="currentColor" />
          <path className="glyph-cut" d="M4.9 8.3l2.2 2.2 4-4.4" fill="none" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
        </symbol>
        <symbol id="g-pass" viewBox="0 0 16 16">
          <path d="M3 8.4l3.2 3.2L13 4.6" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        </symbol>
        <symbol id="g-warn" viewBox="0 0 16 16">
          <path d="M8 2.2L14.6 13.6H1.4z" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M8 6.4v3.4M8 11.6v.4" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </symbol>
        <symbol id="g-fail" viewBox="0 0 16 16">
          <path d="M3.6 3.6l8.8 8.8M12.4 3.6l-8.8 8.8" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" />
        </symbol>
        <symbol id="g-skip" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="5.6" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path d="M4.4 11.6l7.2-7.2" stroke="currentColor" strokeWidth="1.6" />
        </symbol>
        <symbol id="g-stale" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.5" />
          <path d="M4.4 10.6l5.2-5.2M6.2 12l5.8-5.8M4 8.4l3.4-3.4" stroke="currentColor" strokeWidth="1.3" />
        </symbol>
        <symbol id="g-not-reported" viewBox="0 0 16 16">
          <rect x="2" y="3.5" width="12" height="9" rx="2" fill="none" stroke="currentColor" strokeWidth="1.5" strokeDasharray="2.4 2" />
          <path d="M6.6 6.6a1.5 1.5 0 1 1 2.2 1.3c-.5.3-.8.6-.8 1.2" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
          <circle cx="8" cy="10.9" r=".8" fill="currentColor" />
        </symbol>
        <symbol id="g-derived" viewBox="0 0 16 16">
          <path d="M4 4.5h8M4 8h8M4 11.5h5" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
          <path d="M11 10.5l2 2-2 2" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
        </symbol>
        <symbol id="g-update" viewBox="0 0 16 16">
          <path d="M8 13V3M3.8 7.2L8 3l4.2 4.2" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" />
        </symbol>
        <symbol id="g-current" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="5.6" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path d="M5.4 8.2l1.8 1.8 3.4-3.6" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
        </symbol>
        <symbol id="g-info" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path d="M8 7.2v4M8 4.8v.2" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </symbol>
        <symbol id="g-error" viewBox="0 0 16 16">
          <path d="M5.2 2.2h5.6l3 3v5.6l-3 3H5.2l-3-3V5.2z" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M8 5v4M8 10.8v.4" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </symbol>
        <symbol id="g-paused" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path d="M6.2 5.4v5.2M9.8 5.4v5.2" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </symbol>
        <symbol id="g-offline" viewBox="0 0 16 16">
          <path d="M2 6.2a8.4 8.4 0 0 1 12 0M4.4 8.8a5 5 0 0 1 7.2 0" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
          <circle cx="8" cy="11.8" r="1" fill="currentColor" />
          <path d="M2.6 2.6l10.8 10.8" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
        </symbol>
        <symbol id="g-connecting" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.6" strokeDasharray="3 2.2" />
        </symbol>
        <symbol id="g-live" viewBox="0 0 16 16">
          <circle cx="8" cy="8" r="2.6" fill="currentColor" />
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.5" />
        </symbol>
        <symbol id="g-lock" viewBox="0 0 16 16">
          <rect x="3.2" y="7" width="9.6" height="6.6" rx="1.4" fill="none" stroke="currentColor" strokeWidth="1.5" />
          <path d="M5.4 7V5.4a2.6 2.6 0 0 1 5.2 0V7" fill="none" stroke="currentColor" strokeWidth="1.5" />
        </symbol>
        <symbol id="g-copy" viewBox="0 0 16 16">
          <rect x="5.2" y="5.2" width="8" height="8" rx="1.4" fill="none" stroke="currentColor" strokeWidth="1.5" />
          <path d="M10.6 5.2V3.6a1.4 1.4 0 0 0-1.4-1.4H3.6a1.4 1.4 0 0 0-1.4 1.4v5.6a1.4 1.4 0 0 0 1.4 1.4h1.6" fill="none" stroke="currentColor" strokeWidth="1.5" />
        </symbol>
        <symbol id="g-search" viewBox="0 0 16 16">
          <circle cx="7" cy="7" r="4.4" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path d="M10.4 10.4L14 14" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </symbol>
        <symbol id="g-menu" viewBox="0 0 16 16">
          <path d="M2.5 4.5h11M2.5 8h11M2.5 11.5h11" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </symbol>
        <symbol id="g-external" viewBox="0 0 16 16">
          <path d="M9 2.5h4.5V7M13.5 2.5L7.5 8.5M11.5 9.5v3a1 1 0 0 1-1 1h-7a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1h3" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
        </symbol>
        <symbol id="g-refresh" viewBox="0 0 16 16">
          <path d="M13.2 8a5.2 5.2 0 1 1-1.6-3.7M13 2.6v3h-3" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
        </symbol>
        <symbol id="g-rooms" viewBox="0 0 16 16">
          <path d="M2.5 3.5h11v7h-6l-3 2.6v-2.6h-2z" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinejoin="round" />
          <path d="M5.2 6h5.6M5.2 8h3.4" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
        </symbol>
        <symbol id="g-check" viewBox="0 0 16 16">
          <path d="M3 8.4l3.2 3.2L13 4.6" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        </symbol>
      </defs>
    </svg>
  );
}

/** A decorative glyph: the adjacent text always carries the meaning. */
export function Glyph({ name, className }: { name: GlyphName; className?: string }) {
  return (
    <svg className={`glyph glyph--${name}${className ? " " + className : ""}`} aria-hidden="true" focusable="false" viewBox="0 0 16 16">
      <use href={`#g-${name}`} />
    </svg>
  );
}
