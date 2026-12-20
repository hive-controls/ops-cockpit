// One machine (UI spec section 4, "Machine page"): overview, the checks the
// push reported, repos, overlays and the commands to run on that machine. The
// push carries no detail text and no paths, so none is shown or invented.
import { useState, type ReactNode } from "react";
import { Link } from "wouter";
import { ApiError } from "../api/http";
import { useNode, useNodes } from "../api/nodes";
import { Chip, EvidenceChip } from "../components/Chip";
import { DataState } from "../components/DataState";
import { DataTable, type Column } from "../components/DataTable";
import { OperatorText } from "../components/OperatorText";
import { TerminalCommand } from "../components/TerminalCommand";
import { Time } from "../components/Time";
import { ErrorState } from "../components/states";
import { DoctorStatusFail, DoctorStatusPass, DoctorStatusSkip, DoctorStatusWarn, MechanismAbsent, MechanismArmed, MechanismLive, MechanismPresentInert, type Node } from "../generated/cockpitapi";
import { MechanismCell, HealthCell, StatusWord, UpdateCell, VersionCell } from "../fleet/cells";
import { freshness, isTrusted, machineName, mechanismCounts, notReportedHere, overlayDrift } from "../fleet/model";
import { commandArg, shortCommit } from "../lib/text";
import { useNow } from "../lib/time";
import { FleetNav } from "./FleetNav";

const CHECK_COLS: readonly Column<"id" | "status" | "mechanism">[] = [
  { key: "id", header: "Check" },
  { key: "status", header: "Status" },
  { key: "mechanism", header: "Mechanism" },
];

const STATUS_ORDER: Record<string, number> = { [DoctorStatusFail]: 0, [DoctorStatusWarn]: 1, [DoctorStatusPass]: 3, [DoctorStatusSkip]: 4 };

function Accordion({ title, defaultOpen = true, children }: { title: string; defaultOpen?: boolean; children: ReactNode }) {
  // Phones open one section at a time by default; wider screens open all.
  const [open, setOpen] = useState(defaultOpen);
  return (
    <details className="accordion" open={open} onToggle={(e) => setOpen((e.currentTarget as HTMLDetailsElement).open)}>
      <summary>
        <h2>{title}</h2>
      </summary>
      <div className="accordion__body">{children}</div>
    </details>
  );
}

const wide = () => typeof window.matchMedia === "function" && window.matchMedia("(min-width: 768px)").matches;

function Overview({ node, now }: { node: Node; now: number }) {
  const inv = node.inventory;
  const f = freshness(node, now);
  return (
    <dl className="facts">
      <dt>Health</dt>
      <dd>
        <HealthCell node={node} now={now} />
      </dd>
      <dt>Data age</dt>
      <dd>
        {node.inventory_received_at ? <Time iso={node.inventory_received_at} suffix="old" /> : <EvidenceChip kind="not-reported" />}
        {f.kind === "stale" ? (
          <>
            {" "}
            <EvidenceChip kind="stale" />
          </>
        ) : null}
      </dd>
      <dt>Doctor ran</dt>
      <dd>{node.doctor ? <Time iso={node.doctor.generated_at} suffix="ago" /> : <EvidenceChip kind="not-reported" />}</dd>
      <dt>Last contact</dt>
      <dd>
        <Time iso={node.last_seen} suffix="ago" /> <span className="muted">(liveness only; not health)</span>
      </dd>
      <dt>Kit version</dt>
      <dd>
        <VersionCell node={node} />
      </dd>
      <dt>Commit</dt>
      <dd>{shortCommit(inv?.commit) ?? <EvidenceChip kind="not-reported" />}</dd>
      <dt>OS / arch</dt>
      <dd>{inv ? `${inv.os} / ${inv.arch}` : <EvidenceChip kind="not-reported" />}</dd>
      <dt>Update</dt>
      <dd>
        <UpdateCell node={node} now={now} />
      </dd>
      <dt>Repos</dt>
      <dd>{inv ? (inv.repos?.length ?? 0) : <EvidenceChip kind="not-reported" />}</dd>
      <dt>Overlays</dt>
      <dd>{inv ? (inv.overlays?.length ?? 0) : <EvidenceChip kind="not-reported" />}</dd>
    </dl>
  );
}

function Checks({ node, all, allFailed, now }: { node: Node; all: Node[] | undefined; allFailed: boolean; now: number }) {
  const checks = node.doctor?.checks ?? [];
  if (!node.doctor || checks.length === 0) {
    return (
      <p>
        <EvidenceChip kind="not-reported" /> {node.doctor ? "The push has no checks." : "Not reported — this machine's push has no doctor summary."}
      </p>
    );
  }
  const counts = mechanismCounts(checks);
  const trusted = isTrusted(node, now);
  const rows = [...checks].sort((a, b) => (STATUS_ORDER[a.status] ?? 2) - (STATUS_ORDER[b.status] ?? 2) || a.id.localeCompare(b.id));
  const missing = all ? notReportedHere(node, all, now) : [];
  return (
    <>
      {!trusted ? (
        <p>
          <EvidenceChip kind="stale">{freshness(node, now).kind === "stale" ? "STALE" : "Unverified"}</EvidenceChip> These checks are as last reported{" "}
          <Time iso={node.inventory_received_at} suffix="ago" />; they say nothing about the machine now.
        </p>
      ) : null}
      <p className="mech-counts" aria-label="Mechanism counts">
        {[MechanismLive, MechanismArmed, MechanismPresentInert, MechanismAbsent].map((m) => (
          <span key={m} className="mech-count">
            <MechanismCount state={m} n={counts[m] ?? 0} trusted={trusted} />
          </span>
        ))}
      </p>
      <DataTable caption="Checks reported by this machine" columns={CHECK_COLS}>
        {rows.map((c, i) => (
          <tr key={`${i}:${c.id}`}>
            <th scope="row">
              <code>{c.id}</code>
            </th>
            <td>
              <StatusWord check={c} trusted={trusted} />
            </td>
            <td>
              <MechanismCell check={c} trusted={trusted} />
            </td>
          </tr>
        ))}
      </DataTable>
      {all ? (
        missing.length > 0 ? (
          <div>
            <h3>Not reported here</h3>
            <p className="muted">
              <EvidenceChip kind="derived" title="Check ids that other fresh machines report and this one does not">
                Derived
              </EvidenceChip>{" "}
              Other fresh machines report these checks; this one does not.
            </p>
            <ul className="plain-list">
              {missing.map((id, i) => (
                <li key={`${i}:${id}`}>
                  <code>{id}</code> <EvidenceChip kind="not-reported">n/r</EvidenceChip>
                </li>
              ))}
            </ul>
          </div>
        ) : null
      ) : allFailed ? (
        <p className="muted">The comparison with other machines could not be loaded.</p>
      ) : null}
    </>
  );
}

function MechanismCount({ state, n, trusted }: { state: string; n: number; trusted: boolean }) {
  const word = state === MechanismPresentInert ? "present, inert" : state;
  const tone = state === MechanismLive ? "live" : state === MechanismArmed ? "armed" : state === MechanismPresentInert ? "inert" : "absent";
  return (
    <Chip tone={trusted ? tone : "stale"} glyph={`mech-${state === MechanismPresentInert ? "inert" : state}` as "mech-live"}>
      {n} {word}
    </Chip>
  );
}

const REPO_COLS = [
  { key: "slug", header: "Repo" },
  { key: "projection", header: "Projection" },
  { key: "state", header: "State" },
  { key: "updated", header: "Updated" },
] as const;

const OVERLAY_COLS = [
  { key: "name", header: "Overlay" },
  { key: "head", header: "Head commit" },
  { key: "state", header: "State" },
  { key: "drift", header: "Across machines" },
] as const;

function MachineDetail({ node, now, list, listFailed }: { node: Node; now: number; list: Node[] | undefined; listFailed: boolean }) {
  const inv = node.inventory;
  const drift = list ? overlayDrift(node, list, now) : new Map<string, string[]>();
  const idCmd = commandArg(node.machine_id, "<machine-id>");
  const open = wide();
  return (
    <>
      <Accordion title="Overview" defaultOpen>
        <Overview node={node} now={now} />
      </Accordion>
      <Accordion title="Checks" defaultOpen={open}>
        <Checks node={node} all={list} allFailed={listFailed} now={now} />
      </Accordion>
      <Accordion title="Repos" defaultOpen={open}>
        {!inv ? (
          <EvidenceChip kind="not-reported" />
        ) : (inv.repos ?? []).length === 0 ? (
          <p className="muted">This machine reports no enrolled repos.</p>
        ) : (
          <DataTable caption="Repos enrolled on this machine" columns={REPO_COLS}>
            {(inv.repos ?? []).map((r, i) => (
              <tr key={`${i}:${r.slug}`}>
                <th scope="row">
                  <OperatorText value={r.slug} />
                </th>
                <td>{r.projection ? <OperatorText value={r.projection} /> : <span className="muted">none</span>}</td>
                <td>{r.exists ? "Enrolled" : <Chip tone="inert" glyph="warn">Enrolled path missing</Chip>}</td>
                <td>{r.updated_at ? <Time iso={r.updated_at} suffix="ago" /> : <span className="muted">not reported</span>}</td>
              </tr>
            ))}
          </DataTable>
        )}
      </Accordion>
      <Accordion title="Overlays" defaultOpen={open}>
        {!inv ? (
          <EvidenceChip kind="not-reported" />
        ) : (inv.overlays ?? []).length === 0 ? (
          <p className="muted">This machine reports no overlays.</p>
        ) : (
          <DataTable caption="Overlays on this machine" columns={OVERLAY_COLS}>
            {(inv.overlays ?? []).map((o, i) => (
              <tr key={`${i}:${o.name}`}>
                <th scope="row">
                  <OperatorText value={o.name} />
                </th>
                <td>{o.head_commit ? <code>{shortCommit(o.head_commit)}</code> : <span className="muted">not reported</span>}</td>
                <td>
                  {o.exists ? (o.enabled ? "Enabled" : "Disabled") : <Chip tone="inert" glyph="warn">Missing</Chip>}
                  {o.trusted_adopt_rules ? <span className="muted"> · trusted adopt rules</span> : null}
                </td>
                <td>
                  {drift.has(o.name) ? (
                    <EvidenceChip kind="derived" title={`Head commit differs from ${drift.get(o.name)!.join(", ")}`}>
                      Differs from {drift.get(o.name)!.length} {drift.get(o.name)!.length === 1 ? "machine" : "machines"}
                    </EvidenceChip>
                  ) : listFailed ? (
                    <span className="muted">comparison unavailable</span>
                  ) : (
                    <span className="muted">no difference among fresh machines</span>
                  )}
                </td>
              </tr>
            ))}
          </DataTable>
        )}
      </Accordion>
      <Accordion title="Details are not in the push" defaultOpen>
        <p>
          The push carries each check's id, status and mechanism only, never message text. To see why a check failed, run this on{" "}
          <OperatorText value={machineName(node)} />:
        </p>
        <TerminalCommand command="opskit doctor --board" />
        <p>To read this machine's record from a terminal:</p>
        <TerminalCommand command={`opskit fleet nodes ${idCmd}`} />
      </Accordion>
    </>
  );
}

export function MachinePage({ id }: { id: string }) {
  const query = useNode(id);
  const list = useNodes();
  const now = useNow();
  const notFound = query.error instanceof ApiError && query.error.status === 404;

  if (notFound && query.data === undefined) {
    return (
      <section className="view" aria-labelledby="machine-title">
        <h1 id="machine-title" tabIndex={-1} data-route-heading>
          Unknown machine
        </h1>
        <p role="status">No machine with this id has reported. It may never have been paired.</p>
        <p>
          <Link href="/fleet">Back to Fleet</Link>
        </p>
      </section>
    );
  }
  return (
    <section className="view" aria-labelledby="machine-title">
      <div className="view__head">
        <p>
          <Link href="/fleet">← Fleet</Link>
        </p>
        <FleetNav />
      </div>
      <DataState query={query} what="this machine" verb="read machines">
        {(node) => (
          <>
            <header className="machine-head">
              <h1 id="machine-title" tabIndex={-1} data-route-heading>
                <OperatorText value={machineName(node)} />
              </h1>
              <p>
                <code>{node.machine_id}</code>
              </p>
            </header>
            {list.error && list.data === undefined ? (
              <ErrorState inline what="the other machines (needed for comparisons)" error={list.error} lastLoadedAt={undefined} onRetry={() => void list.refetch()} />
            ) : null}
            <MachineDetail node={node} now={now} list={list.data} listFailed={list.error !== null && list.data === undefined} />
          </>
        )}
      </DataState>
    </section>
  );
}
