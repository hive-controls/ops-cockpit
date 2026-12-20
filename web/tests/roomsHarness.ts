// Wires a FakeRooms to the mocked network and the fake event stream, so a test can drive a rooms page the way the
// real server would: a committed change wakes the page with a `rooms` event that carries only the room's id.
import { act } from "@testing-library/react";
import { exampleFleet, FULL_META, metaWith } from "./fixtures";
import { FakeEventSource, mockNetwork } from "./network";
import type { FakeRooms } from "./fakeRooms";

export const ROOMS_META = metaWith(["bus", "fleet.nodes", "memory", "memory.search.fts", "stream.typed", "rooms", "rooms.owner"]);
export const ROOMS_INVITES_META = metaWith(["bus", "fleet.nodes", "memory", "memory.search.fts", "stream.typed", "rooms", "rooms.owner", "rooms.invites"]);
/** A contract 1.8 server: the 1.7 owner's screen plus @all, shown names and timed discussions. */
export const ROOMS_18_META = metaWith(["bus", "fleet.nodes", "memory", "memory.search.fts", "stream.typed", "rooms", "rooms.owner", "rooms.invites", "rooms.all", "rooms.alias", "rooms.discussion"]);
export const ROOMS_READ_ONLY_META = metaWith(["fleet.nodes", "stream.typed", "rooms"]);

export function roomsNet(fake: FakeRooms, meta = ROOMS_META) {
  fake.onChange = (room) => {
    // A wake after the answer left, as on the real stream.
    setTimeout(() => act(() => FakeEventSource.last?.emit("rooms", JSON.stringify(room ? { id: room } : {}))), 0);
  };
  return mockNetwork(
    {
      "GET /v1/meta": { json: meta ?? FULL_META },
      "GET /v1/fleet/nodes": { json: { nodes: exampleFleet() } },
      "GET /v1/fleet-events/stream": { status: 404 },
    },
    (c) => fake.handle(c.method, c.url, c.body),
  );
}
