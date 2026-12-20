// A discussion counts only from a person, and the server knows a person by the session cookie of a same-origin request
// with no Authorization header (a bearer header makes the server ignore the cookie). Every request goes through
// request() in http.ts; this holds it to that for the two that keep a discussion alive: the owner's message and discuss.
import { afterEach, describe, expect, it, vi } from "vitest";
import { ownerActions } from "./rooms";

afterEach(() => vi.unstubAllGlobals());

function capture() {
  const seen: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      seen.push({ url, init });
      return new Response(JSON.stringify({ room: "r" }), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
  return seen;
}

describe("the owner's writes go as the signed-in person", () => {
  it.each([
    ["send", () => ownerActions.send({ room: "r", text: "hello", id: "m1" }), "/v1/rooms/owner/send"],
    ["discuss", () => ownerActions.discuss({ room: "r", minutes: 30 }), "/v1/rooms/owner/discuss"],
    ["discuss 0", () => ownerActions.discuss({ room: "r", minutes: 0 }), "/v1/rooms/owner/discuss"],
  ])("%s: same origin, the session cookie, no Authorization header", async (_name, call, path) => {
    const seen = capture();
    await call();
    expect(seen).toHaveLength(1);
    const { url, init } = seen[0]!;
    // A path on this origin: the browser sends the page's own Origin, which the server requires of a cookie write.
    expect(url).toBe(path);
    expect(init.method).toBe("POST");
    expect(init.credentials).toBe("same-origin");
    const headers = new Headers(init.headers);
    expect(headers.has("Authorization")).toBe(false);
    expect([...headers.keys()].sort()).toEqual(["accept", "content-type"]);
  });
});
