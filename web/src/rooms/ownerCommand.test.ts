// "Copy as command" must be a command the kit accepts. The kit's table of owner verbs is copied into ownerVerbs.json (its
// header says from where); every command this screen can copy is held to it here, and so are the parity rows, so a verb
// or flag that changes in the kit shows up as a failing test the day the JSON is updated, and a command that drifts from
// the JSON fails at once. Nothing here imports the kit.
import { describe, expect, it } from "vitest";
import parity from "../parity.json";
import verbs from "./ownerVerbs.json";
import { listCommand, ownerCommand, readCommand } from "./model";

/** Words of a command line as a shell reads them: single-quoted runs are one word. */
function words(line: string): string[] {
  const out: string[] = [];
  let cur = "";
  let quoted = false;
  let any = false;
  for (const ch of line) {
    if (ch === "'") {
      quoted = !quoted;
      any = true;
    } else if (ch === " " && !quoted) {
      if (any || cur) out.push(cur);
      cur = "";
      any = false;
    } else cur += ch;
  }
  if (any || cur) out.push(cur);
  return out;
}

interface Parsed { verb: string; flags: Map<string, string[]> }

function parseOwner(line: string): Parsed {
  const w = words(line);
  expect(w.slice(0, 3).join(" ")).toBe(verbs.command);
  const flags = new Map<string, string[]>();
  for (let i = 4; i < w.length; i++) {
    const m = /^--([a-z-]+)$/.exec(w[i]!);
    expect(m, `${w[i]} is not a flag in: ${line}`).not.toBeNull();
    const name = m![1]!;
    const value = verbs.switches.includes(name) ? [] : [w[++i] ?? ""];
    flags.set(name, [...(flags.get(name) ?? []), ...value]);
  }
  return { verb: w[3]!, flags };
}

// Every way this screen copies each verb (the most flags it can carry, and the fewest).
const copied: Record<string, string[]> = {
  create: [ownerCommand.create({ name: "Docs sweep", purpose: "Fix links.", members: ["alpha", "beta"], budget: 4, listed: true }), ownerCommand.create({})],
  "add-member": [ownerCommand.addMember("r", "alpha"), ownerCommand.addMember("r", undefined)],
  "remove-member": [ownerCommand.removeMember("r", "alpha")],
  send: [ownerCommand.send("r", "Status please"), ownerCommand.send("r")],
  "force-turn": [ownerCommand.forceTurn("r", "alpha")],
  pause: [ownerCommand.pause("r", true), ownerCommand.pause("r", false)],
  close: [ownerCommand.close("r")],
  mute: [ownerCommand.mute("r", "alpha", true), ownerCommand.mute("r", "alpha", false)],
  "delete-seat": [ownerCommand.deleteSeat("alpha")],
  "set-budget": [ownerCommand.setBudget("r", 3), ownerCommand.setBudget("r", undefined)],
  dismiss: [ownerCommand.dismissAsk("r", 5), ownerCommand.dismissTurn("r", 9)],
  "confirm-request": [ownerCommand.confirmRequest("rq-1")],
  "deny-request": [ownerCommand.denyRequest("rq-1", "Not now."), ownerCommand.denyRequest("rq-1")],
  invite: [ownerCommand.invite("r", { seat: "alpha", machine: "m1", repo: "app", brief: "Fix the tests." }), ownerCommand.invite("r", {}), ownerCommand.invite("r", { seat: "alpha", machine: "" })],
  "show-invite": [ownerCommand.showInvite("inv-1")],
  "revoke-invite": [ownerCommand.revokeInvite("inv-1")],
  "set-lead": [ownerCommand.setLead("r", "alpha"), ownerCommand.setLead("r")],
  discuss: [ownerCommand.endDiscussion("r")],
  "set-alias": [ownerCommand.setAlias("alpha", "reviewer"), ownerCommand.setAlias("alpha")],
};

describe("ownerVerbs.json is the kit's table", () => {
  it("names the kit as its source, and each verb once", () => {
    expect(verbs.source).toMatch(/internal\/rooms\/owner\.go/);
    expect(new Set(verbs.actions.map((a) => a.verb)).size).toBe(verbs.actions.length);
    for (const a of verbs.actions) expect(a.verb).toBe(a.action.replaceAll("_", "-"));
  });

  it("has a command here for every verb, and every command here is a verb of it", () => {
    expect(Object.keys(copied).sort()).toEqual(verbs.actions.map((a) => a.verb).sort());
    for (const line of Object.values(copied).flat()) expect(verbs.actions.map((a) => a.verb)).toContain(parseOwner(line).verb);
  });
});

describe("every copied command is one the kit takes", () => {
  for (const a of verbs.actions) {
    it(`opskit room owner ${a.verb}`, () => {
      const takes = [...a.required, ...a.optional];
      for (const line of copied[a.verb]!) {
        const p = parseOwner(line);
        expect(p.verb).toBe(a.verb);
        for (const f of p.flags.keys()) expect(takes, `${line}: --${f} is not a flag of ${a.verb}`).toContain(f);
        for (const f of a.required) expect(p.flags.has(f), `${line}: --${f} is required by ${a.verb}`).toBe(true);
        for (const [f, v] of p.flags) {
          if (verbs.switches.includes(f)) expect(v, `${line}: --${f} is a switch`).toEqual([]);
          else {
            expect(v.length, `${line}: --${f} takes one value${verbs.repeatable.includes(f) ? " per use" : ""}`).toBeGreaterThan(0);
            if (!verbs.repeatable.includes(f)) expect(v, `${line}: --${f} is given once`).toHaveLength(1);
          }
        }
        if ("exactlyOneOf" in a) expect((a.exactlyOneOf as string[]).filter((f) => p.flags.has(f)), line).toHaveLength(1);
      }
    });
  }

  it("invite leaves --machine to the kit's default unless one is named; one not chosen is a placeholder", () => {
    expect(ownerCommand.invite("r", { seat: "alpha" })).toBe("opskit room owner invite --room r --seat alpha");
    expect(ownerCommand.invite("r", { seat: "alpha", machine: "m1" })).toBe("opskit room owner invite --room r --seat alpha --machine m1");
    expect(ownerCommand.invite("r", { seat: "alpha", machine: "" })).toBe("opskit room owner invite --room r --seat alpha --machine <machine>");
  });

  it("the read commands are the kit's, with their placeholders", () => {
    expect(listCommand).toBe("opskit room list");
    expect(readCommand("r")).toBe("opskit room read r");
    expect(readCommand("x y")).toBe("opskit room read <room>");
    expect(verbs.reads.map((r) => r.verb)).toEqual(expect.arrayContaining([listCommand, "opskit room read"]));
  });
});

describe("parity.json names the same verbs", () => {
  it("each owner row is `opskit room owner <verb>` of the table, and every row exists in the kit", () => {
    const rows = parity.actions.filter((r) => r.route.startsWith("/v1/rooms/owner/"));
    expect(rows.map((r) => r.cli_verb).sort()).toEqual(verbs.actions.map((a) => `${verbs.command} ${a.verb}`).sort());
    for (const r of rows) {
      expect(r.status, r.action_id).toBe("existing");
      expect(r.route).toBe(`/v1/rooms/owner/${verbs.actions.find((a) => r.cli_verb === `${verbs.command} ${a.verb}`)!.action}`);
    }
  });

  it("the read rows are the kit's read verbs", () => {
    const reads = parity.actions.filter((r) => r.action_id.startsWith("rooms.") && !r.action_id.startsWith("rooms.owner."));
    for (const r of reads) expect(verbs.reads.some((k) => (r.cli_verb ?? "").startsWith(k.verb)), r.cli_verb ?? "").toBe(true);
  });
});
