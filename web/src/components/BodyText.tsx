import { useMemo, useState, type ReactNode } from "react";
import { collapse, parseBody, type Segment } from "../lib/body";
import { bodyText } from "../lib/text";
import { useCopy } from "./CopyButton";
import { Glyph } from "./Icon";

/** A fenced code block: a labelled, focusable scroll region with a Copy control. */
function CodeBlock({ text }: { text: string }) {
  const copy = useCopy("code");
  return (
    <div className="code-block">
      {/* A scrollable region must be keyboard focusable (WCAG 2.1.1). */}
      {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
      <pre className="code-block__pre" role="region" tabIndex={0} aria-label="Code">
        <code>{text}</code>
      </pre>
      <button type="button" className="btn btn--icon btn--quiet" onClick={() => void copy(text)} aria-label="Copy code">
        <Glyph name="copy" />
        <span className="btn__text">Copy</span>
      </button>
    </div>
  );
}

function Piece({ s, annotate }: { s: Segment; annotate?: (text: string) => ReactNode }) {
  switch (s.kind) {
    case "text":
      return <span className="body-text__text">{annotate ? annotate(s.text) : s.text}</span>;
    case "code":
      return <CodeBlock text={s.text} />;
    case "link":
      // The URL stays text; Open is offered for http(s) only and always names the host (UI spec 1.5).
      return (
        <>
          <span className="body-text__text">{s.text}</span>{" "}
          <a className="extlink" href={s.href} target="_blank" rel="noopener noreferrer">
            Open ({s.host}) <Glyph name="external" />
          </a>
        </>
      );
  }
}

/**
 * Agent-written text (memory bodies, bus messages) as inert, isolated text:
 * control and bidirectional characters removed, markup never parsed, fenced
 * code in scroll regions, http(s) URLs with an Open link that shows its host,
 * and long text collapsed after `collapseAt` lines or `collapseChars`
 * characters, whichever comes first (UI spec 1.5, 5, 6).
 */
export function BodyText({
  text,
  label,
  collapseAt = 60,
  collapseChars = 8000,
  annotate,
  moreLabel,
}: {
  text: string;
  label: string;
  collapseAt?: number;
  collapseChars?: number;
  /** Turns a run of plain text into text and inert marks (a message number, a mention). Never receives code or links. */
  annotate?: (text: string) => ReactNode;
  /** The words of the control that shows a collapsed body in full. */
  moreLabel?: (cut: { lines: number; chars: number; byLines: boolean }) => string;
}) {
  const [open, setOpen] = useState(false);
  const clean = useMemo(() => bodyText(text), [text]);
  const cut = useMemo(() => collapse(clean, collapseAt, collapseChars), [clean, collapseAt, collapseChars]);
  const segments = useMemo(() => parseBody(open || !cut.cut ? clean : cut.shown), [clean, open, cut.cut, cut.shown]);
  const all = moreLabel ? moreLabel(cut) : cut.byLines ? `Show all ${cut.lines} lines` : `Show all ${cut.chars.toLocaleString("en-US")} characters`;
  return (
    <div className="body-text" role="group" aria-label={label}>
      <div className="body-text__flow" dir="auto">
        {segments.map((s, i) => (
          <Piece key={i} s={s} annotate={annotate} />
        ))}
      </div>
      {cut.cut ? (
        <button type="button" className="btn" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
          {open ? "Show less" : all}
        </button>
      ) : null}
    </div>
  );
}
