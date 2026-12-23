// The Fleet Board (UI spec section 4): the shortest honest answer to "what is
// the state of the fleet?". Problem rows first; stale and not-reported data is
// said, never rendered as healthy; last contact is liveness only.
import { useMemo, useRef } from "react";
import { Link } from "wouter";
import type { Node } from "../generated/cockpitapi";
import { useNodes } from "../api/nodes";
import { DataState } from "../components/DataState";
import { DataTable, type Column } from "../components/DataTable";
import { EvidenceChip } from "../components/Chip";
import { OperatorText } from "../components/OperatorText";
import { Time, ClockTime } from "../components/Time";
import { EmptyState } from "../components/states";
import { TerminalCommand } from "../components/TerminalCommand";
import { useNow } from "../lib/time";
import { useLiveSnapshot } from "../live/LiveProvider";
import { HealthCell, UpdateCell, VersionCell } from "../fleet/cells";
import { freshness, machineName, sortNodes, summarize, versionSkew, type SortKey, type Skew, type Summary } from "../fleet/model";
import { useChangedIds } from "../fleet/useChanged";
import { useSortParams } from "../fleet/sortParams";
import { FleetNav } from "./FleetNav";
import { Chip } from "../components/Chip";

const COLUMNS: readonly Column<SortKey>[] = [
  { key: "machine", header: "Machine", sortable: true },
  { key: "health", header: "Health", sortable: true },
  { key: "version", header: "Kit version", sortable: true },
  { key: "update", header: "Update", sortable: true },
  { key: "dataAge", header: "Data age", sortable: true },
  { key: "lastContact", header: "Last contact", sortable: true },
];

export function summaryText(s: Summary): string {
  const parts = [`${s.machines} ${s.machines === 1 ? "machine" : "machines"}`];
  if (s.failing) parts.push(`${s.failing} failing`);
  if (s.warning) parts.push(`${s.warning} with warnings`);
  if (s.unrecognised) parts.push(`${s.unrecognised} with unrecognized status`);
  if (s.stale) parts.push(`${s.stale} stale`);
  if (s.notReported) parts.push(`${s.notReported} not reported`);
  if (s.updateAvailable) parts.push(`${s.updateAvailable} ${s.updateAvailable === 1 ? "update" : "updates"} available`);
  return parts.join(" · ");
}

export function skewText(k: Skew): string {
  const g = k.groups.map((x, i) => (i === 0 ? `${x.count} of ${k.considered} on ${versionLabel(x)}` : `${x.count} on ${versionLabel(x)}`));
  return g.join("; ");
}
const versionLabel = (g: { version: string; commit: string | undefined }) => (g.commit ? `${g.version} (${g.commit})` : g.version);

function SkewNote({ skew }: { skew: Skew }) {
  if (skew.considered === 0) return null;
  const inputs = `from ${skew.considered} fresh ${skew.considered === 1 ? "machine" : "machines"} that report a kit version${
    skew.staleExcluded || skew.notReportedExcluded || skew.noVersion
      ? `; left out: ${skew.staleExcluded} stale, ${skew.notReportedExcluded} not reported, ${skew.noVersion} without a version`
      : ""
  }`;
  return (
    <p className="derived" data-testid="skew">
      <EvidenceChip kind="derived" title={inputs}>
        Derived
      </EvidenceChip>{" "}
      {skew.skewed ? <strong>Kit versions differ: {skewText(skew)}.</strong> : <>All {skew.considered} on {versionLabel(skew.groups[0]!)}.</>}{" "}
      <span className="muted">({inputs})</span>
    </p>
  );
}

function MachineName({ node, changed }: { node: Node; changed: boolean }) {
  return (
    <div className="machine">
      <Link href={`/fleet/machines/${encodeURIComponent(node.machine_id)}`} className="machine__link">
        <OperatorText value={machineName(node)} />
      </Link>
      {node.label ? <code className="machine__id">{node.machine_id}</code> : null}
      {changed ? <span className="updated">Updated</span> : null}
    </div>
  );
}

function Row({ node, now, changed }: { node: Node; now: number; changed: boolean }) {
  const stale = freshness(node, now).kind === "stale";
  return (
    <tr className={stale ? "row--stale" : undefined}>
      <th scope="row">
        <MachineName node={node} changed={changed} />
      </th>
      <td>
        <HealthCell node={node} now={now} />
      </td>
      <td>
        <VersionCell node={node} />
      </td>
      <td>
        <UpdateCell node={node} now={now} />
      </td>
      <td>{node.inventory_received_at ? <Time iso={node.inventory_received_at} /> : <EvidenceChip kind="not-reported" />}</td>
      <td>
        <Time iso={node.last_seen} />
      </td>
    </tr>
  );
}

/** The phone form: the same facts as a table row, in the spec's field order, losing none. */
function Card({ node, now, changed }: { node: Node; now: number; changed: boolean }) {
  const stale = freshness(node, now).kind === "stale";
  return (
    <li className={`card${stale ? " row--stale" : ""}`}>
      <MachineName node={node} changed={changed} />
      <dl className="card__fields">
        <dt>Health</dt>
        <dd>
          <HealthCell node={node} now={now} />
        </dd>
        <dt>Data age</dt>
        <dd>{node.inventory_received_at ? <Time iso={node.inventory_received_at} /> : <EvidenceChip kind="not-reported" />}</dd>
        <dt>Kit version</dt>
        <dd>
          <VersionCell node={node} />
        </dd>
        <dt>Update</dt>
        <dd>
          <UpdateCell node={node} now={now} />
        </dd>
        <dt>Last contact</dt>
        <dd>
          <Time iso={node.last_seen} />
        </dd>
        <dt>Repos / overlays</dt>
        <dd>
          {node.inventory ? `${node.inventory.repos?.length ?? 0} repos · ${node.inventory.overlays?.length ?? 0} overlays` : <EvidenceChip kind="not-reported" />}
        </dd>
      </dl>
    </li>
  );
}

export function FirstRunEmpty() {
  return (
    <EmptyState title="No machines have reported yet.">
      <p>
        A machine appears after it is paired and its daemon pushes inventory. On that machine, set <code>cockpit.machine_id</code> to{" "}
        <code>{"<machine-id>"}</code> in <code>profile.yaml</code>, then join the overlay:
      </p>
      <TerminalCommand command="opskit fleet join <overlay-url>" />
      <p>Store the per-machine token under the secret reference the overlay seed names, then install the daemon:</p>
      <TerminalCommand command="opskit daemon install" />
    </EmptyState>
  );
}

export function FleetBoard() {
  const query = useNodes();
  const now = useNow();
  const sort = useSortParams();
  const live = useLiveSnapshot();
  const scope = useRef<HTMLDivElement>(null);
  const changed = useChangedIds(query.data, scope);
  const sorted = useMemo(() => (query.data ? sortNodes(query.data, sort.key, sort.dir, now) : []), [query.data, sort.key, sort.dir, now]);
  const notLive = live !== null && live.state !== "live" && live.state !== "connecting";

  return (
    <section ref={scope} className="view" aria-labelledby="fleet-title">
      <div className="view__head">
        <h1 id="fleet-title" tabIndex={-1} data-route-heading>
          Fleet
        </h1>
        <FleetNav />
      </div>
      <DataState query={query} what="machines" verb="read machines" isEmpty={(d) => d.length === 0} empty={<FirstRunEmpty />}>
        {(nodes) => {
          const summary = summarize(nodes, now);
          return (
            <>
              <p className="summary" data-testid="summary">
                {summaryText(summary)}
                {notLive && query.dataUpdatedAt ? (
                  <>
                    {" "}
                    <Chip tone="inert" glyph="paused">
                      as of <ClockTime at={query.dataUpdatedAt} />
                    </Chip>
                  </>
                ) : null}
              </p>
              <SkewNote skew={versionSkew(nodes, now)} />
              <div className="board-table">
                <DataTable
                  caption={`Machines, ${sort.key === "health" ? "problems first" : `sorted by ${COLUMNS.find((c) => c.key === sort.key)?.header ?? sort.key}`}`}
                  columns={COLUMNS}
                  sortKey={sort.key}
                  sortDir={sort.dir}
                  onSort={sort.set}
                >
                  {sorted.map((n) => (
                    <Row key={n.machine_id} node={n} now={now} changed={changed.has(n.machine_id)} />
                  ))}
                </DataTable>
              </div>
              <ul className="cards" aria-label="Machines">
                {sorted.map((n) => (
                  <Card key={n.machine_id} node={n} now={now} changed={changed.has(n.machine_id)} />
                ))}
              </ul>
            </>
          );
        }}
      </DataState>
    </section>
  );
}
