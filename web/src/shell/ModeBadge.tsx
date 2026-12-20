import { MetaModeFleet, MetaModeLocal } from "../generated/cockpitapi";

/** The text of the mode badge, from /v1/meta's mode: "Fleet · {host}" or "Local · this workstation". */
export function modeLabel(mode: string | undefined, host: string): string {
  switch (mode) {
    case MetaModeFleet:
      return `Fleet · ${host}`;
    case MetaModeLocal:
      return "Local · this workstation";
    case undefined:
    case "":
      return "Mode unknown";
    default:
      return `Mode: ${mode}`;
  }
}

export function ModeBadge({ mode }: { mode: string | undefined }) {
  return (
    <span className="mode-badge" data-testid="mode-badge">
      {modeLabel(mode, window.location.host)}
    </span>
  );
}
