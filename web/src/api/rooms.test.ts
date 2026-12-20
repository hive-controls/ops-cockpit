// The transcript cache: pages merge in order, a follow adds only what is new, and a wake never costs the reader the
// older pages (UI spec 7). The server is tests/fakeRooms.ts.
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { FakeRooms } from "../../tests/fakeRooms";
import { mockNetwork } from "../../tests/network";
import { DERIVED_STATE_REFRESH_MS, fetchEarlier, fetchTranscript, mergePage, roomDetailOptions, roomMessagesKey, type Transcript } from "./rooms";

afterEach(() => vi.unstubAllGlobals());

function world(n: number) {
  const f = new FakeRooms().seat({ handle: "alpha", model: "model-x" });
  f.room("r1", "Room one", ["alpha"]);
  f.bulk("r1", n);
  const net = mockNetwork({}, (c) => f.handle(c.method, c.url, c.body));
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = roomMessagesKey("r1");
  const load = async () => qc.fetchQuery({ queryKey: key, queryFn: ({ signal }) => fetchTranscript(qc, "r1", signal), staleTime: 0 });
  return { f, net, qc, key, load };
}
const seqs = (t: Transcript | undefined) => (t?.messages ?? []).map((m) => m.seq);
const range = (a: number, b: number) => Array.from({ length: b - a + 1 }, (_, i) => a + i);

describe("mergePage", () => {
  it("keeps seq order, drops a seq it already holds, and takes has_more_before only from a page that reaches back", () => {
    const m = (seq: number) => ({ seq, body: String(seq) });
    const a = mergePage(undefined, { messages: [m(5), m(6)], has_more_before: true, last_seq: 6 }, true);
    expect(seqs(a)).toEqual([5, 6]);
    expect(a.hasMoreBefore).toBe(true);
    const b = mergePage(a, { messages: [m(6), m(7)], last_seq: 7 }, false);
    expect(seqs(b)).toEqual([5, 6, 7]);
    expect(b.hasMoreBefore).toBe(true); // a follow page says nothing about what lies before
    const c = mergePage(b, { messages: [m(3), m(4)], has_more_before: false }, true);
    expect(seqs(c)).toEqual([3, 4, 5, 6, 7]);
    expect(c.hasMoreBefore).toBe(false);
    expect(c.lastSeq).toBe(7);
  });
  it("replaces a turn by the newer answer", () => {
    const a = mergePage(undefined, { messages: [], turns: [{ id: 1, status: "queued" }] }, true);
    const b = mergePage(a, { messages: [], turns: [{ id: 1, status: "running" }] }, false);
    expect(b.turns[1]!.status).toBe("running");
  });
});

describe("fetching", () => {
  it("the first load is the newest 50 and says there is more before", async () => {
    const w = world(120);
    const t = await w.load();
    expect(seqs(t)).toEqual(range(71, 120));
    expect(t.hasMoreBefore).toBe(true);
    expect(w.net.calls.map((c) => c.method)).toEqual(["GET"]);
    expect(new URL(w.net.calls[0]!.url, "http://x").searchParams.get("limit")).toBe("50");
  });

  it("an older page is asked for with before_seq and joins in order; the start is said", async () => {
    const w = world(120);
    await w.load();
    const r = await fetchEarlier(w.qc, "r1");
    expect(r).toEqual({ added: 70, firstSeq: 1 });
    expect(seqs(w.qc.getQueryData<Transcript>(w.key))).toEqual(range(1, 120));
    expect(w.qc.getQueryData<Transcript>(w.key)!.hasMoreBefore).toBe(false);
    expect(await fetchEarlier(w.qc, "r1")).toEqual({ added: 0, firstSeq: undefined }); // nothing asked when nothing remains
    expect(w.net.calls).toHaveLength(2);
  });

  it("a refetch follows with since_seq and keeps the older pages", async () => {
    const w = world(120);
    await w.load();
    await fetchEarlier(w.qc, "r1");
    w.f.say("r1", "alpha", "new one");
    const t = await w.load();
    expect(seqs(t)).toEqual(range(1, 121));
    const follow = new URL(w.net.calls.at(-1)!.url, "http://x").searchParams;
    expect(follow.get("since_seq")).toBe("120");
    expect(follow.get("before_seq")).toBeNull();
  });

  it("a refetch with nothing new returns the same object, so nothing redraws", async () => {
    const w = world(30);
    const a = await w.load();
    const b = await w.load();
    expect(b).toBe(a);
  });

  it("a full follow page is a gap: it starts again from the newest page and does not read on to the end", async () => {
    const w = world(10);
    await w.load();
    for (let i = 0; i < 5000; i++) w.f.say("r1", "alpha", `n${i}`);
    const t = await w.load();
    expect(seqs(t)).toEqual(range(4961, 5010)); // the newest 50, and what lies between is one "Load earlier" away
    expect(t.hasMoreBefore).toBe(true);
    expect(w.net.calls.filter((c) => c.url.includes("since_seq"))).toHaveLength(1);
    expect(w.net.calls).toHaveLength(2 + 1); // the first load, the one follow page, the newest page
  });

  it("fewer than a full page of new messages is still followed in place", async () => {
    const w = world(10);
    await w.load();
    for (let i = 0; i < 150; i++) w.f.say("r1", "alpha", `n${i}`);
    const t = await w.load();
    expect(t.messages).toHaveLength(160);
  });
});

describe("states derived from the clock (the one timer that runs while the stream is Live)", () => {
  afterEach(() => vi.useRealTimers());
  const detailCalls = (w: ReturnType<typeof world>) => w.net.calls.filter((c) => c.url === "/v1/rooms/r1").length;
  async function watch(w: ReturnType<typeof world>) {
    vi.useFakeTimers({ toFake: ["setInterval", "setTimeout", "clearInterval", "clearTimeout", "Date"] });
    const obs = new QueryObserver(w.qc, roomDetailOptions("r1"));
    const stop = obs.subscribe(() => {});
    await vi.advanceTimersByTimeAsync(10);
    return stop;
  }

  it("while a turn is queued or running the open room's detail is read again about every 50 s", async () => {
    const w = world(3);
    w.f.turn("r1", "alpha", "queued");
    const stop = await watch(w);
    expect(detailCalls(w)).toBe(1);
    await vi.advanceTimersByTimeAsync(DERIVED_STATE_REFRESH_MS - 1000);
    expect(detailCalls(w)).toBe(1);
    await vi.advanceTimersByTimeAsync(2000);
    expect(detailCalls(w)).toBe(2);
    await vi.advanceTimersByTimeAsync(DERIVED_STATE_REFRESH_MS);
    expect(detailCalls(w)).toBe(3);
    stop();
  });

  it("with no turn queued or running there is no timer, and it stops once the turn ends", async () => {
    const w = world(3);
    const stop = await watch(w);
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(detailCalls(w)).toBe(1);
    stop();

    const v = world(3);
    const t = v.f.turn("r1", "alpha", "queued");
    const stop2 = await watch(v);
    v.f.setTurn(t.id, "replied");
    await vi.advanceTimersByTimeAsync(DERIVED_STATE_REFRESH_MS + 1000);
    expect(detailCalls(v)).toBe(2); // the read that learned the turn ended
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(detailCalls(v)).toBe(2);
    stop2();
  });
});
