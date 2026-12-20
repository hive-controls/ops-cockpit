// Operator text and command-safety rules (UI spec section 1.5).

/** Unicode format characters (bidi overrides, zero-width), control characters and line/paragraph separators. */
const INVISIBLE = /[\p{Cf}\p{Cc}\p{Zl}\p{Zp}]/gu;

export function stripFormatChars(s: string): string {
  return s.replace(INVISIBLE, "");
}

export interface OperatorText {
  /** What is displayed: format characters removed, truncated. */
  shown: string;
  /** The full cleaned value (tooltip and accessible name). */
  full: string;
  truncated: boolean;
}

/** Cleans operator-chosen text (labels, overlay names, slugs) and truncates it at max code points. */
export function operatorText(raw: string, max = 40): OperatorText {
  const full = stripFormatChars(raw).trim();
  const points = Array.from(full);
  if (points.length <= max) return { shown: full, full, truncated: false };
  return { shown: points.slice(0, max).join("") + "…", full, truncated: true };
}

/** A dynamic value may enter a displayed or copied command only if it matches this. */
const COMMAND_SAFE = /^[A-Za-z0-9._:/-]{1,128}$/;

/**
 * Returns value when it is safe to place in a command, otherwise the
 * placeholder (for example "<machine-id>"). The caller displays and copies the
 * same string, so what is copied always equals what is shown.
 */
export function commandArg(value: string | undefined, placeholder: string): string {
  return value !== undefined && COMMAND_SAFE.test(value) ? value : placeholder;
}

/**
 * What cannot sit inside single quotes in both bash and PowerShell, so a value holding it is not quoted at all: the quote
 * itself, PowerShell's typographic single quotes (U+2018 to U+201B also end a string there), a double quote (it is lost on
 * the way to a program in some PowerShell versions), and control and format characters (a newline ends the line, a bidi
 * control changes what a person reads). Also what cmd.exe acts on, for which a single quote is no quote at all
 * (& | < > ^ %): a command pasted there must not run another, redirect or expand a variable.
 */
const QUOTE_UNSAFE = /['"&|<>^%\u2018-\u201B\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u;

/**
 * Like commandArg, for text a person wrote (a room's name or purpose) that may hold spaces: a value that is not
 * command-safe is put in single quotes when one quoting is correct in both bash and PowerShell (inside them nothing
 * expands in either) and holds nothing cmd.exe acts on, and is otherwise its placeholder. A value that starts with "-"
 * would read as an option, so it is the placeholder too. The caller displays and copies the same string. In cmd.exe the
 * quotes are kept and a value with spaces arrives as several arguments, but nothing else runs.
 */
export function commandText(value: string | undefined, placeholder: string): string {
  if (value === undefined || value === "" || value.startsWith("-")) return placeholder;
  if (COMMAND_SAFE.test(value)) return value;
  if (value.length > 200 || QUOTE_UNSAFE.test(value)) return placeholder;
  return `'${value}'`;
}

export interface SafeLink {
  href: string;
  host: string;
}

/** Only https links are offered, and they always display their host. */
export function httpsLink(raw: string | undefined): SafeLink | null {
  if (!raw) return null;
  try {
    const u = new URL(raw);
    if (u.protocol !== "https:" || !u.host) return null;
    return { href: u.href, host: u.host };
  } catch {
    return null;
  }
}

/** First seven characters of a commit id. */
export function shortCommit(c: string | undefined): string | undefined {
  if (!c) return undefined;
  return stripFormatChars(c).slice(0, 7) || undefined;
}

const BODY_CONTROL = /(?![\n\t])\p{Cc}/gu;
// U+200C and U+200D are kept: they are part of emoji families and of Persian and other scripts (UI spec 1.5 strips
// format characters from operator text, which is stripFormatChars; a body is not operator text).
const BODY_FORMAT = /(?![\u200C\u200D])[\p{Cf}\p{Zl}\p{Zp}]/gu;

/**
 * Cleans a multi-line, agent-written body (memory entries, bus messages): line
 * endings become "\n", tabs stay, every other control character and every
 * format character (bidirectional overrides, zero-width space) is removed,
 * except the zero-width joiner and non-joiner, which spell emoji and scripts. The
 * result is displayed as text only (UI spec 1.5, X-17).
 */
export function bodyText(raw: string): string {
  return raw.replace(/\r\n?/g, "\n").replace(BODY_CONTROL, "").replace(BODY_FORMAT, "");
}

/** Collapses whitespace and clips to max code points with an ellipsis: a one-paragraph snippet of a longer text. */
export function clip(raw: string, max: number): string {
  const flat = bodyText(raw).replace(/\s+/g, " ").trim();
  const points = Array.from(flat);
  return points.length <= max ? flat : points.slice(0, max).join("").trimEnd() + "…";
}
