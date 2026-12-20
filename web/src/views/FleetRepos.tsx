// The repo x machine matrix (the "Repos" segment of the Fleet Board). A cell
// says "not enrolled" only for a machine whose data is fresh; for a stale or
// not-reporting machine the honest answer is "unknown".
import { useMemo } from "react";
import { Link } from "wouter";
import { useNodes } from "../api/nodes";
import { DataState } from "../components/DataState";
import { EvidenceChip } from "../components/Chip";
import { OperatorText } from "../components/OperatorText";
import { freshness, machineName } from "../fleet/model";
import { useNow } from "../lib/time";
import type { Node } from "../generated/cockpitapi";
import { FleetNav } from "./FleetNav";
import { FirstRunEmpty } from "./FleetBoard";

function Cell({ node, slug, now }: { node: Node; slug: string; now: number }) {
  const f = freshness(node, now);
  const repo = node.inventory?.repos?.find((r) => r.slug === slug);
  if (repo) {
    return (
      <>
        {repo.exists ? "Enrolled" : "Enrolled path missing"}
        {repo.projection ? <span className="muted"> · {repo.projection}</span> : null}
      </>
    );
  }
  if (f.kind === "fresh") return <span className="muted">not enrolled</span>;
  if (f.kind === "stale") return <EvidenceChip kind="stale">unknown (machine stale)</EvidenceChip>;
  return <EvidenceChip kind="not-reported">unknown (not reported)</EvidenceChip>;
}

export function FleetRepos() {
  const query = useNodes();
  const now = useNow();
  const slugs = useMemo(() => {
    const s = new Set<string>();
    for (const n of query.data ?? []) for (const r of n.inventory?.repos ?? []) s.add(r.slug);
    return [...s].sort((a, b) => a.localeCompare(b));
  }, [query.data]);
  return (
    <section className="view" aria-labelledby="repos-title">
      <div className="view__head">
        <h1 id="repos-title" tabIndex={-1} data-route-heading>
          Fleet repos
        </h1>
        <FleetNav />
      </div>
      <DataState query={query} what="machines" verb="read machines" isEmpty={(d) => d.length === 0} empty={<FirstRunEmpty />}>
        {(nodes) =>
          slugs.length === 0 ? (
            <p className="muted">No machine reports an enrolled repo.</p>
          ) : (
            // A horizontally scrollable region must be keyboard focusable (WCAG 2.1.1).
            // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
            <div className="table-wrap" role="region" aria-label="Repos by machine" tabIndex={0}>
              <table className="data-table matrix">
                <caption>Repos by machine</caption>
                <thead>
                  <tr>
                    <th scope="col">Repo</th>
                    {nodes.map((n) => (
                      <th key={n.machine_id} scope="col">
                        <Link href={`/fleet/machines/${encodeURIComponent(n.machine_id)}`}>
                          <OperatorText value={machineName(n)} />
                        </Link>
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {slugs.map((slug) => (
                    <tr key={slug}>
                      <th scope="row">
                        <OperatorText value={slug} />
                      </th>
                      {nodes.map((n) => (
                        <td key={n.machine_id}>
                          <Cell node={n} slug={slug} now={now} />
                        </td>
                      ))}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )
        }
      </DataState>
    </section>
  );
}
