import { CapabilityApprovals, CapabilityBus, CapabilityFleetNodes, CapabilityMemory, CapabilityRooms } from "../generated/cockpitapi";
import type { GlyphName } from "../components/Icon";

export interface NavItem {
  id: string;
  label: string;
  path: string;
  capability: string;
  glyph: GlyphName;
  /** False while this build of the app has no view for the capability. */
  built: boolean;
}

/**
 * Capability -> navigation (UI spec 1.1). The nav shows only what the server
 * advertises; a capability this table does not know is ignored.
 * Architecture is not built yet.
 */
export const NAV_ITEMS: NavItem[] = [
  { id: "fleet", label: "Fleet", path: "/fleet", capability: CapabilityFleetNodes, glyph: "live", built: true },
  { id: "memory", label: "Memory", path: "/memory", capability: CapabilityMemory, glyph: "search", built: true },
  { id: "bus", label: "Bus", path: "/bus", capability: CapabilityBus, glyph: "derived", built: true },
  { id: "rooms", label: "Rooms", path: "/rooms", capability: CapabilityRooms, glyph: "rooms", built: true },
  { id: "approvals", label: "Approvals", path: "/approvals", capability: CapabilityApprovals, glyph: "lock", built: true },
];

export function offeredNav(capabilities: readonly string[] | undefined): NavItem[] {
  const caps = new Set(capabilities ?? []);
  return NAV_ITEMS.filter((n) => caps.has(n.capability));
}

/** Where to land after sign-in at "/" or "/signin": Fleet if offered, else the first offered item. */
export function defaultRoute(capabilities: readonly string[] | undefined): string | null {
  const offered = offeredNav(capabilities);
  return (offered.find((n) => n.id === "fleet") ?? offered[0])?.path ?? null;
}
