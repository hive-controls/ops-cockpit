import { describe, expect, it } from "vitest";
import { ago, check, doctor, exampleFleet, hours, makeNode, minutes, NOW } from "../../tests/fixtures";
import { checkDisplay, freshness, healthOf, mechanismCounts, notReportedHere, overlayDrift, problemRank, sortNodes, summarize, updateStateOf, versionSkew } from "./model";

describe("FB-1: no doctor data is Not reported, never Healthy", () => {
  it("a machine without doctor", () => {
    expect(healthOf(makeNode("a"), NOW).kind).toBe("not-reported");
  });
  it("a doctor with no checks is not zero counts and not Healthy", () => {
    expect(healthOf(makeNode("a", { doctor: doctor([]) }), NOW).kind).toBe("not-reported");
  });
  it("a machine that never pushed inventory", () => {
    const n = makeNode("a", { receivedAgoMs: null });
    expect(freshness(n, NOW).kind).toBe("not-reported");
    expect(healthOf(n, NOW).kind).toBe("not-reported");
  });
});

describe("FB-2: stale is decided by inventory_received_at only", () => {
  it("fresh last_seen with old inventory is stale", () => {
    const n = makeNode("a", { receivedAgoMs: hours(5), lastSeenAgoMs: minutes(1), doctor: doctor([check("x", "pass", "live")]) });
    expect(freshness(n, NOW).kind).toBe("stale");
    expect(healthOf(n, NOW).kind).toBe("stale");
  });
  it("old last_seen with fresh inventory is not stale", () => {
    const n = makeNode("a", { receivedAgoMs: minutes(5), lastSeenAgoMs: hours(30), doctor: doctor([check("x", "pass", "live")]) });
    expect(freshness(n, NOW).kind).toBe("fresh");
    expect(healthOf(n, NOW).kind).toBe("healthy");
  });
  it("the boundary is exactly twice the push interval", () => {
    expect(freshness(makeNode("a", { receivedAgoMs: hours(2) }), NOW).kind).toBe("fresh");
    expect(freshness(makeNode("a", { receivedAgoMs: hours(2) + 1000 }), NOW).kind).toBe("stale");
  });
  it("stale data keeps what it last said, labelled, but is never Healthy", () => {
    const n = makeNode("a", { receivedAgoMs: hours(5), doctor: doctor([check("x", "fail", "absent")]) });
    const h = healthOf(n, NOW);
    expect(h).toMatchObject({ kind: "stale", lastKnown: { fail: 1 } });
  });
});

describe("FB-11: one failing check is not Healthy and is counted", () => {
  it("1 fail 0 warn", () => {
    const n = makeNode("a", { doctor: doctor([check("x", "fail", "absent"), check("y", "pass", "live")]) });
    expect(healthOf(n, NOW)).toMatchObject({ kind: "fail", counts: { fail: 1, warn: 0 } });
    expect(summarize([n], NOW).failing).toBe(1);
    expect(summarize([n], NOW).healthy).toBe(0);
  });
  it("an unrecognised status prevents Healthy (a roll-up is never greener than its child)", () => {
    const n = makeNode("a", { doctor: doctor([check("x", "mystery", "live")]) });
    expect(healthOf(n, NOW).kind).toBe("unrecognised");
  });
  it("skipped checks stay visible and do not make a machine unhealthy", () => {
    const n = makeNode("a", { doctor: doctor([check("x", "pass", "live"), check("y", "skip", "absent")]) });
    expect(healthOf(n, NOW)).toMatchObject({ kind: "healthy", counts: { skip: 1 } });
  });
});

describe("FB-3: update state mapping", () => {
  const u = (o: Parameters<typeof makeNode>[1]) => updateStateOf(makeNode("a", o), NOW);
  it("never checked without update_check", () => expect(u({ update: null }).kind).toBe("never-checked"));
  it("never Current without checked_at", () => {
    expect(u({ update: { checked_at: "", update_available: false } }).kind).toBe("never-checked");
    expect(u({ update: { checked_at: "garbage", update_available: false } }).kind).toBe("never-checked");
  });
  it("current with its age", () => {
    expect(u({ update: { checked_at: ago(hours(2)), update_available: false } })).toMatchObject({ kind: "current", ageMs: hours(2) });
  });
  it("available with latest, prerelease and an https release link that names its host", () => {
    const s = u({ update: { checked_at: ago(1000), update_available: true, latest_version: "0.2.0", prerelease: true, release_url: "https://releases.example.com/x" } });
    expect(s).toMatchObject({ kind: "available", latest: "0.2.0", prerelease: true, link: { host: "releases.example.com" } });
  });
  it("a non-https release link is dropped", () => {
    const s = u({ update: { checked_at: ago(1000), update_available: true, release_url: "http://releases.example.com/x" } });
    expect(s).toMatchObject({ kind: "available", link: null });
  });
  it("not reported with no inventory", () => expect(updateStateOf(makeNode("a", { receivedAgoMs: null }), NOW).kind).toBe("not-reported"));
});

describe("FB-5: skip with mechanism absent is Skipped, not Absent", () => {
  it("skip", () => expect(checkDisplay(check("x", "skip", "absent"))).toEqual({ kind: "skipped" }));
  it("absent stays absent for a real status", () => expect(checkDisplay(check("x", "fail", "absent"))).toMatchObject({ kind: "mechanism", mechanism: "absent" }));
  it("skipped checks are not counted in mechanism counts", () => {
    expect(mechanismCounts([check("a", "skip", "absent"), check("b", "pass", "live"), check("c", "pass", "live"), check("d", "pass")])).toEqual({ live: 2 });
  });
});

describe("FB-6: the reported set drives the rows", () => {
  it("a new check id is simply data", () => {
    const n = makeNode("a", { doctor: doctor([check("brand.new.check", "pass", "armed")]) });
    expect(mechanismCounts(n.doctor?.checks)).toEqual({ armed: 1 });
  });
  it("lists ids other fresh machines report but this one does not (n/r)", () => {
    const a = makeNode("a", { doctor: doctor([check("shared", "pass")]) });
    const b = makeNode("b", { doctor: doctor([check("shared", "pass"), check("only.b", "pass")]) });
    const stale = makeNode("c", { receivedAgoMs: hours(9), doctor: doctor([check("only.stale", "pass")]) });
    expect(notReportedHere(a, [a, b, stale], NOW)).toEqual(["only.b"]);
  });
});

describe("FB-7: version skew names its inputs", () => {
  it("2 of 3 on 0.1.0; 1 on 0.1.0-rc1, with stale machines left out", () => {
    const nodes = [makeNode("a"), makeNode("b"), makeNode("c", { version: "0.1.0-rc1" }), makeNode("d", { receivedAgoMs: hours(9), version: "0.0.1" }), makeNode("e", { receivedAgoMs: null })];
    const k = versionSkew(nodes, NOW);
    expect(k).toMatchObject({ considered: 3, total: 5, staleExcluded: 1, notReportedExcluded: 1, skewed: true });
    expect(k.groups.map((g) => [g.version, g.count])).toEqual([["0.1.0", 2], ["0.1.0-rc1", 1]]);
  });
  it("not skewed when one version", () => {
    expect(versionSkew([makeNode("a"), makeNode("b")], NOW).skewed).toBe(false);
  });
  it("splits one version by commit only when commits differ", () => {
    const k = versionSkew([makeNode("a", { commit: "aaaaaaa1" }), makeNode("b", { commit: "bbbbbbb2" })], NOW);
    expect(k.skewed).toBe(true);
    expect(k.groups.map((g) => g.commit)).toEqual(["aaaaaaa", "bbbbbbb"]);
  });
});

describe("overlay drift (derived)", () => {
  it("flags a head_commit that differs between fresh machines", () => {
    const [build, , ws] = exampleFleet();
    expect(overlayDrift(build!, exampleFleet(), NOW).get("team-overlay")).toEqual([ws!.machine_id]);
  });
  it("ignores stale machines", () => {
    const a = makeNode("a", { overlays: [{ name: "o", enabled: true, exists: true, head_commit: "1" }] });
    const b = makeNode("b", { receivedAgoMs: hours(9), overlays: [{ name: "o", enabled: true, exists: true, head_commit: "2" }] });
    expect(overlayDrift(a, [a, b], NOW).size).toBe(0);
  });
});

describe("FB-12: default sort is problem rows first", () => {
  const fail = makeNode("z-fail", { doctor: doctor([check("x", "fail", "absent")]) });
  const warn = makeNode("y-warn", { doctor: doctor([check("x", "warn", "armed")]) });
  const stale = makeNode("x-stale", { receivedAgoMs: hours(6) });
  const noDoc = makeNode("w-nodoc");
  const update = makeNode("v-update", { doctor: doctor([check("x", "pass", "live")]), update: { checked_at: ago(1000), update_available: true } });
  const healthy = makeNode("u-ok", { doctor: doctor([check("x", "pass", "live")]) });
  it("fail, warn, stale, not reported, update available, then healthy", () => {
    const sorted = sortNodes([healthy, update, noDoc, stale, warn, fail], "health", "asc", NOW).map((n) => n.machine_id.replace("cockpit-fixture-", ""));
    expect(sorted).toEqual(["z-fail", "y-warn", "x-stale", "w-nodoc", "v-update", "u-ok"]);
  });
  it("ranks", () => {
    expect([fail, warn, stale, noDoc, update, healthy].map((n) => problemRank(n, NOW))).toEqual([0, 1, 2, 3, 4, 5]);
  });
  it("ties break by label then id", () => {
    const a = makeNode("b-id", { label: "alpha" });
    const b = makeNode("a-id", { label: "beta" });
    expect(sortNodes([b, a], "health", "asc", NOW).map((n) => n.label)).toEqual(["alpha", "beta"]);
  });
  it("sorts by machine name descending and by data age", () => {
    const names = (k: "machine" | "dataAge", d: "asc" | "desc") => sortNodes(exampleFleet(), k, d, NOW).map((n) => n.label);
    expect(names("machine", "desc")).toEqual(["workstation-b", "workstation-a", "Build host"]);
    expect(names("dataAge", "asc")).toEqual(["Build host", "workstation-a", "workstation-b"]);
  });
});

describe("summary", () => {
  it("counts the spec example", () => {
    expect(summarize(exampleFleet(), NOW)).toMatchObject({ machines: 3, failing: 1, stale: 1, healthy: 1, updateAvailable: 1 });
  });
  it("does not count a stale machine's pending update", () => {
    const n = makeNode("a", { receivedAgoMs: hours(9), update: { checked_at: ago(hours(9)), update_available: true } });
    expect(summarize([n], NOW).updateAvailable).toBe(0);
  });
});
