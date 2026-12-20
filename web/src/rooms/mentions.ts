// The server's rule for a mention, ported line for line from internal/rooms/rules.go (blankCode and parseMentions), so
// that what the screen says a message will start is what the server starts. The cases both sides pass are one file,
// internal/rooms/testdata/mentions.json: the Go test and src/rooms/mentions.test.ts read it, so they cannot drift.
// Every place that reads a mention (the effect line, the suggestions, the marks in the transcript, the fake server)
// uses this one rule.

/** The form of a seat handle (internal/rooms/model.go validHandle): 2 to 40 of a-z 0-9 -, starting with a letter or digit, not ending in "-". */
export const isHandle = (s: string): boolean => /^[a-z0-9][a-z0-9-]{1,39}$/.test(s) && !s.endsWith("-");

/** Fenced blocks (to the end of the text when unterminated) and inline code spans on one line become spaces; newlines stay. */
export function blankCode(text: string): string {
  const b = text.split("");
  const blank = (from: number, to: number) => {
    for (let i = from; i < to; i++) if (b[i] !== "\n") b[i] = " ";
  };
  for (let i = 0; i < b.length; ) {
    if (text.startsWith("```", i)) {
      const end = text.indexOf("```", i + 3);
      const stop = end >= 0 ? end + 3 : b.length;
      blank(i, stop);
      i = stop;
    } else if (b[i] === "`") {
      const rest = text.slice(i + 1);
      const end = rest.search(/[`\n]/);
      if (end >= 0 && rest[end] === "`") {
        blank(i, i + 1 + end + 1);
        i += end + 2;
      } else i++;
    } else i++;
  }
  return b.join("");
}

const isWord = (c: string | undefined): boolean => c !== undefined && /^[A-Za-z0-9_]$/.test(c);
const isHandleChar = (c: string | undefined): boolean => c !== undefined && (/^[A-Za-z0-9]$/.test(c) || c === "-");

export interface Mention {
  /** Lower-cased, without a trailing "-". */
  handle: string;
  /** Where the "@" is, and where the handle ends (end of the handle's own characters, a trailing "-" not part of it). */
  start: number;
  end: number;
}

/** Every mention in the text, in order, each occurrence (`parseMentions` is the distinct handles). */
export function mentionSpans(text: string): Mention[] {
  const t = blankCode(text);
  const out: Mention[] = [];
  for (let i = 0; i < t.length; i++) {
    if (t[i] !== "@" || (i > 0 && (isWord(t[i - 1]) || "@/.-".includes(t[i - 1]!)))) continue;
    let j = i + 1;
    while (j < t.length && isHandleChar(t[j])) j++;
    if ((j < t.length && (isWord(t[j]) || t[j] === "/")) || j - i - 1 > 40) continue;
    const h = t.slice(i + 1, j).toLowerCase().replace(/-+$/, "");
    if (h.length >= 2) out.push({ handle: h, start: i, end: i + 1 + h.length });
    i = j - 1;
  }
  return out;
}

/** The distinct handles a text addresses, lower-cased, in order of first appearance ("owner" included). */
export function parseMentions(text: string): string[] {
  const seen = new Set<string>();
  for (const m of mentionSpans(text)) seen.add(m.handle);
  return [...seen];
}

/** The handle being typed at the end of `before` ("@al"), when the "@" starts a mention by the same rule; null otherwise. */
export function typingMention(before: string): { start: number; query: string } | null {
  const t = blankCode(before);
  let i = t.length;
  while (i > 0 && isHandleChar(t[i - 1])) i--;
  if (i === 0 || t[i - 1] !== "@") return null;
  const at = i - 1;
  if (at > 0 && (isWord(t[at - 1]) || "@/.-".includes(t[at - 1]!))) return null;
  if (t.length - i > 40) return null;
  return { start: at, query: t.slice(i).toLowerCase() };
}
