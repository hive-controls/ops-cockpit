// Shared renderings of fleet facts, used by the board's table, its phone cards
// and the machine page, so one fact never reads two ways.
import { type DoctorCheck, DoctorStatusFail, DoctorStatusPass, DoctorStatusSkip, DoctorStatusWarn, type Node } from "../generated/cockpitapi";
import { Chip, EvidenceChip, MechanismState } from "../components/Chip";
import { Glyph } from "../components/Icon";
import { ReportedAge, Time } from "../components/Time";
import { ageMs, formatAge } from "../lib/time";
import { shortCommit } from "../lib/text";
import { operatorText } from "../lib/text";
import { checkDisplay, freshness, healthOf, isTrusted, updateStateOf, type CheckCounts } from "./model";

function CountsText({ c }: { c: CheckCounts }) {
  const parts: string[] = [];
  if (c.fail) parts.push(`${c.fail} fail`);
  if (c.warn) parts.push(`${c.warn} warn`);
  if (c.unrecognised) parts.push(`${c.unrecognised} unrecognised`);
  if (c.skip) parts.push(`${c.skip} skipped`);
  return <>{parts.join(" · ") || `${c.pass} pass`}</>;
}

const NOT_REPORTED_WHY = {
  "no-doctor": "This machine's push has no doctor summary",
  "no-checks": "The push has no checks",
  "no-inventory": "No inventory has been received",
  "clock-skew": "Its data is timestamped in the future: the server's and the browser's clocks disagree",
} as const;

export function HealthCell({ node, now }: { node: Node; now: number }) {
  const h = healthOf(node, now);
  const doc = node.doctor;
  const inv = ageMs(node.inventory_received_at, now);
  const docAge = ageMs(doc?.generated_at, now);
  const showDoctorAge = doc && docAge !== null && inv !== null && Math.abs(docAge - inv) > 60_000;
  let main;
  switch (h.kind) {
    case "fail":
    case "warn":
    case "unrecognised":
      main = (
        <span className="chips">
          {h.counts.fail > 0 ? (
            <Chip tone="danger" glyph="fail">
              {h.counts.fail} fail
            </Chip>
          ) : null}
          {h.counts.warn > 0 ? (
            <Chip tone="inert" glyph="warn">
              {h.counts.warn} warn
            </Chip>
          ) : null}
          {h.counts.unrecognised > 0 ? (
            <Chip tone="neutral" glyph="info">
              {h.counts.unrecognised} unrecognised
            </Chip>
          ) : null}
          {h.counts.skip > 0 ? <span className="muted">{h.counts.skip} skipped</span> : null}
        </span>
      );
      break;
    case "healthy":
      main = (
        <span className="chips">
          <Chip tone="live" glyph="pass">
            Healthy
          </Chip>
          {h.counts.skip > 0 ? <span className="muted">{h.counts.skip} skipped</span> : null}
        </span>
      );
      break;
    case "stale": {
      const f = freshness(node, now);
      main = (
        <span className="chips chips--stack">
          <EvidenceChip kind="stale">STALE — data {f.kind === "stale" ? formatAge(f.ageMs) : "?"} old</EvidenceChip>
          {h.lastKnown ? (
            <span className="muted">
              Last reported: <CountsText c={h.lastKnown} />
            </span>
          ) : null}
        </span>
      );
      break;
    }
    case "not-reported":
      main = (
        <span className="chips chips--stack">
          <EvidenceChip kind="not-reported" />
          <span className="muted">{NOT_REPORTED_WHY[h.reason]}</span>
        </span>
      );
      break;
  }
  // A stale chip already says how old its data is; a machine that has not reported says nothing to age.
  const showReported = h.kind !== "stale" && h.kind !== "not-reported";
  return (
    <div className="health">
      {main}
      {showReported ? (
        <span className="muted">
          <ReportedAge iso={node.inventory_received_at} />
        </span>
      ) : null}
      {showDoctorAge && doc ? (
        <span className="muted">
          Doctor ran <Time iso={doc.generated_at} suffix="ago" />
        </span>
      ) : null}
    </div>
  );
}

export function VersionCell({ node }: { node: Node }) {
  const inv = node.inventory;
  if (!inv?.opskit_version) return <EvidenceChip kind="not-reported" />;
  const c = shortCommit(inv.commit);
  return (
    <span>
      {inv.opskit_version}
      {c ? <span className="muted"> ({c})</span> : null}
    </span>
  );
}

export function UpdateCell({ node, now }: { node: Node; now: number }) {
  const u = updateStateOf(node, now);
  const trusted = isTrusted(node, now);
  // What stale or unverifiable inventory says about updates is old news: stale tone, "as last reported".
  const asReported = trusted ? null : (
    <span className="muted">
      as last reported <Time iso={node.inventory_received_at} suffix="ago" />
    </span>
  );
  switch (u.kind) {
    case "not-reported":
      return <EvidenceChip kind="not-reported" />;
    case "never-checked":
      return (
        <Chip tone="neutral" glyph="info">
          No update information
        </Chip>
      );
    case "current":
      return (
        <span className="chips chips--stack">
          <Chip tone={trusted ? "live" : "stale"} glyph={trusted ? "current" : "stale"}>
            Current
          </Chip>
          {asReported ?? (
            <span className="muted">
              checked <Time iso={u.checkedAt} suffix="ago" />
            </span>
          )}
        </span>
      );
    case "available":
      return (
        <span className="chips chips--stack">
          <Chip tone={trusted ? "accent" : "stale"} glyph={trusted ? "update" : "stale"}>
            Update available{u.latest ? ` ${u.latest}` : ""}
          </Chip>
          {asReported}
          {u.prerelease ? <span className="muted">prerelease</span> : null}
          {u.link ? (
            <a href={u.link.href} rel="noopener noreferrer" target="_blank" className="extlink">
              Release notes <Glyph name="external" /> <span className="muted">({u.link.host})</span>
            </a>
          ) : null}
        </span>
      );
  }
}

export function StatusWord({ check, trusted = true }: { check: DoctorCheck; trusted?: boolean }) {
  const t = (tone: "live" | "inert" | "danger" | "absent"): "live" | "inert" | "danger" | "absent" | "stale" => (trusted ? tone : "stale");
  switch (check.status) {
    case DoctorStatusPass:
      return (
        <Chip tone={t("live")} glyph="pass">
          Pass
        </Chip>
      );
    case DoctorStatusWarn:
      return (
        <Chip tone={t("inert")} glyph="warn">
          Warn
        </Chip>
      );
    case DoctorStatusFail:
      return (
        <Chip tone={t("danger")} glyph="fail">
          Fail
        </Chip>
      );
    case DoctorStatusSkip:
      return (
        <Chip tone={t("absent")} glyph="skip">
          Skipped
        </Chip>
      );
    default:
      return (
        <Chip tone="neutral" glyph="info">
          Unrecognised: {operatorText(check.status).shown}
        </Chip>
      );
  }
}

export function MechanismCell({ check, trusted = true }: { check: DoctorCheck; trusted?: boolean }) {
  const d = checkDisplay(check);
  switch (d.kind) {
    case "skipped":
      return <span className="muted">Skipped (no mechanism state)</span>;
    case "no-mechanism":
      return <EvidenceChip kind="not-reported" />;
    case "mechanism":
      return <MechanismState state={d.mechanism} trusted={trusted} />;
  }
}
