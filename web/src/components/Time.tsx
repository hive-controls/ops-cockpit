import { ageMs, FUTURE_TOLERANCE_MS, formatAge, formatDateTime, formatReportedAge, isFuture, parseTime, useNow } from "../lib/time";

/**
 * A timestamp as `<time datetime>` with its ISO value, showing a relative age
 * and the full local date on hover. The age is against SERVER time and
 * refreshes with the shared clock; it is never announced (X-13). A timestamp
 * in the future beyond the tolerance says so instead of showing zero.
 */
export function Time({ iso, suffix }: { iso: string | undefined; suffix?: string }) {
  const now = useNow();
  const age = ageMs(iso, now);
  if (!iso || age === null) return <span>unknown</span>;
  if (isFuture(age)) {
    return (
      <time dateTime={iso} title={`${formatDateTime(iso)} — ${formatAge(-age)} ahead of the server's clock`}>
        in the future (clock skew?)
      </time>
    );
  }
  return (
    <time dateTime={iso} title={formatDateTime(iso)}>
      {formatAge(age < 0 && age >= -FUTURE_TOLERANCE_MS ? 0 : age)}
      {suffix ? ` ${suffix}` : ""}
    </time>
  );
}

/**
 * "reported 12 min ago": how old a machine's last push is, beside the state it
 * pushed, so the state reads as what the machine last said and not as a claim
 * about now. Against SERVER time, on the shared clock; never announced.
 */
export function ReportedAge({ iso }: { iso: string | undefined }) {
  const now = useNow();
  const age = ageMs(iso, now);
  if (!iso || age === null) return null;
  return (
    <time dateTime={iso} title={formatDateTime(iso)}>
      reported {formatReportedAge(age)}
    </time>
  );
}

/** An absolute clock time ("as of 14:02:11") from epoch ms. */
export function ClockTime({ at }: { at: number }) {
  const iso = new Date(at).toISOString();
  return (
    <time dateTime={iso} title={iso}>
      {new Intl.DateTimeFormat(undefined, { timeStyle: "medium" }).format(at)}
    </time>
  );
}

/**
 * A point in time that may be ahead of now by design (a lease's end): the
 * absolute local date and time with the ISO value in `<time datetime>`, never
 * an age, which would call a legitimate future "clock skew".
 */
export function DateTime({ iso }: { iso: string | undefined }) {
  if (!iso || parseTime(iso) === null) return <span>unknown</span>;
  return <time dateTime={iso}>{formatDateTime(iso)}</time>;
}
