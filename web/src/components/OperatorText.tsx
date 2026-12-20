import { operatorText } from "../lib/text";

/**
 * Operator-chosen text (labels, overlay names, slugs): inert, format
 * characters stripped, isolated with <bdi>, truncated with the full value in
 * the tooltip and accessible name (UI spec 1.5, X-17). React escapes the
 * string; it is never parsed as HTML.
 */
export function OperatorText({ value, max = 40, className }: { value: string; max?: number; className?: string }) {
  const t = operatorText(value, max);
  return (
    <bdi className={className} title={t.truncated ? t.full : undefined} aria-label={t.truncated ? t.full : undefined}>
      {t.shown}
    </bdi>
  );
}
