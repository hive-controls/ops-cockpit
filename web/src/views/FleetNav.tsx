import { Link, useLocation } from "wouter";

/** Machines | Repos segment of the Fleet area. */
export function FleetNav() {
  const [loc] = useLocation();
  const repos = loc.startsWith("/fleet/repos");
  return (
    <nav className="segment" aria-label="Fleet views">
      <Link href="/fleet" aria-current={!repos ? "page" : undefined}>
        Machines
      </Link>
      <Link href="/fleet/repos" aria-current={repos ? "page" : undefined}>
        Repos
      </Link>
    </nav>
  );
}
