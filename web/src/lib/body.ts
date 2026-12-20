// The one parser for agent-written bodies (UI spec 1.5 and 13: "plain text +
// fenced code via a ~150-line renderer"). It produces segments and nothing
// else: no HTML, no Markdown, no sanitiser. Everything a segment holds is
// rendered as a React text node, so no content can become markup. The only
// thing it recognises beyond text is a fenced code block and an http(s) URL,
// which gets an Open link that always shows its host.
import { bodyText } from "./text";

export type Segment =
  | { kind: "text"; text: string }
  | { kind: "code"; text: string }
  | { kind: "link"; text: string; href: string; host: string };

/** More links than this in one body stay text: a hostile body cannot make a page of anchors. */
export const MAX_LINKS = 20;

const FENCE = /^ {0,3}(`{3,}|~{3,})/;
// The scheme may itself hold joiner characters ("ht\u200Dtps://"): they are ignored here as everywhere else.
const J = "[\\u200C\\u200D]*";
const URL_RE = new RegExp(`\\bh${J}t${J}t${J}p${J}(?:s${J})?:${J}\\/${J}\\/[^\\s<>"'\`\\\\^{}|]+`, "gi");
/** The only format characters a cleaned body still holds (bodyText keeps them). Link detection ignores them. */
const JOINERS = /[\u200C\u200D]/g;
const PAIRS: Record<string, string> = { ")": "(", "]": "[" };
const count = (s: string, c: string): number => s.split(c).length - 1;

/** Strips sentence punctuation from the end of a URL, and a closing bracket only when it closes nothing inside it. */
function trimTrailing(s: string): string {
  for (;;) {
    const c = s[s.length - 1];
    if (c === undefined) return s;
    const open = PAIRS[c];
    if (".,;:!?".includes(c) || (open !== undefined && count(s, c) > count(s, open))) s = s.slice(0, -1);
    else return s;
  }
}

/**
 * The link for a URL-looking token, or null. The token is read without joiner
 * characters, so what is parsed is what a reader sees; href and host both come
 * from that one parse, so the host shown on Open is the host the browser
 * navigates to. A URL with credentials is not offered (its text can name one
 * host while the user info hides another).
 */
function linkOf(token: string): { text: string; href: string; host: string; consumed: number } | null {
  const clean = trimTrailing(token.replace(JOINERS, ""));
  try {
    const u = new URL(clean);
    if ((u.protocol !== "https:" && u.protocol !== "http:") || !u.host || u.username !== "" || u.password !== "") return null;
    // How much of the raw token the link covers: its characters up to the last one that survived trimming.
    let seen = 0;
    let consumed = 0;
    while (consumed < token.length && seen < clean.length) {
      if (token[consumed] !== "\u200C" && token[consumed] !== "\u200D") seen++;
      consumed++;
    }
    return { text: token.slice(0, consumed), href: u.href, host: u.host, consumed };
  } catch {
    return null;
  }
}

function withLinks(text: string, budget: { left: number }): Segment[] {
  const out: Segment[] = [];
  let at = 0;
  for (const m of text.matchAll(URL_RE)) {
    if (budget.left <= 0) break;
    const link = linkOf(m[0]);
    if (!link) continue;
    const start = m.index;
    if (start > at) out.push({ kind: "text", text: text.slice(at, start) });
    out.push({ kind: "link", text: link.text, href: link.href, host: link.host });
    budget.left--;
    at = start + link.consumed;
  }
  if (at < text.length) out.push({ kind: "text", text: text.slice(at) });
  return out;
}

/** Splits cleaned body text into text, fenced code and link segments. An unterminated fence stays text. */
export function parseBody(raw: string): Segment[] {
  const lines = bodyText(raw).split("\n");
  const out: Segment[] = [];
  const budget = { left: MAX_LINKS };
  let text: string[] = [];
  const flush = () => {
    if (text.length > 0) out.push(...withLinks(text.join("\n"), budget));
    text = [];
  };
  for (let i = 0; i < lines.length; i++) {
    const open = FENCE.exec(lines[i]!);
    if (open) {
      const marker = open[1]!;
      let end = -1;
      for (let j = i + 1; j < lines.length; j++) {
        const c = FENCE.exec(lines[j]!);
        if (c && c[1]![0] === marker[0] && c[1]!.length >= marker.length && lines[j]!.trim() === c[1]) {
          end = j;
          break;
        }
      }
      if (end !== -1) {
        flush();
        out.push({ kind: "code", text: lines.slice(i + 1, end).join("\n") });
        i = end;
        continue;
      }
    }
    text.push(lines[i]!);
  }
  flush();
  return out.filter((s) => s.kind !== "text" || s.text !== "");
}

/** Number of lines in a text. */
export function lineCount(s: string): number {
  return s === "" ? 0 : s.split("\n").length;
}

/**
 * The start of a long text to show before the reader asks for the rest: at
 * most `maxLines` lines and at most `maxChars` characters (an unbroken
 * 128 KiB token is one line and still costs seconds to lay out on a phone).
 * The cut never splits a surrogate pair.
 */
export function collapse(s: string, maxLines: number, maxChars: number): { shown: string; lines: number; chars: number; cut: boolean; byLines: boolean } {
  const f = firstLines(s, maxLines);
  let shown = f.shown;
  const byChars = shown.length > maxChars;
  if (byChars) {
    shown = shown.slice(0, maxChars);
    const last = shown.charCodeAt(shown.length - 1);
    if (last >= 0xd800 && last <= 0xdbff) shown = shown.slice(0, -1);
  }
  return { shown, lines: f.total, chars: s.length, cut: f.cut || byChars, byLines: f.cut };
}

/** The first `max` lines of a text, and whether lines were left out. */
export function firstLines(s: string, max: number): { shown: string; total: number; cut: boolean } {
  const lines = s.split("\n");
  return { shown: lines.slice(0, max).join("\n"), total: lines.length, cut: lines.length > max };
}

/**
 * Parses JSON text into a pretty-printed form when it is an object or array
 * (a "structured" narrative, UI spec 5); anything else, including a bare
 * number or string, invalid JSON and over-long text, is not structured.
 */
export function structuredJson(raw: string | undefined): string | null {
  if (!raw) return null;
  const t = raw.trim();
  if (t.length > 200_000 || (t[0] !== "{" && t[0] !== "[")) return null;
  try {
    const v: unknown = JSON.parse(t);
    return typeof v === "object" && v !== null ? JSON.stringify(v, null, 2) : null;
  } catch {
    return null;
  }
}
