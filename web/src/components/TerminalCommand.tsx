import { useCopy } from "./CopyButton";
import { Glyph } from "./Icon";

/**
 * A copy-only command card. `command` is exactly what is displayed and exactly
 * what Copy puts on the clipboard (the TerminalCommand rule): callers build it
 * with commandArg(), so a dynamic value that is not command-safe has already
 * become its placeholder. Nothing is ever executed.
 */
export function TerminalCommand({ command, label }: { command: string; label?: string }) {
  const copy = useCopy("command");
  return (
    <div className="terminal">
      {label ? <p className="terminal__label">{label}</p> : null}
      <div className="terminal__row">
        {/* A scrollable command must be keyboard focusable so it can be read and selected (WCAG 2.1.1). */}
        {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
        <code className="terminal__code" tabIndex={0} aria-label={`Command: ${command}`}>
          {command}
        </code>
        <button type="button" className="btn btn--icon" onClick={() => void copy(command)} aria-label={`Copy command: ${command}`}>
          <Glyph name="copy" />
          <span className="btn__text">Copy</span>
        </button>
      </div>
    </div>
  );
}
