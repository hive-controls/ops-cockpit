// One script of requests, run against the real rooms server and against FakeRooms, and the two answers compared step by
// step (e2e/rooms-real.spec.ts). A difference between them is a bug in the fake: the fake exists to stand in for the
// server in tests that cannot run it, so what it answers must have the server's shape, status codes and rules for
// everything the screen reads. Times are the only thing normalised.

export interface Step {
  label: string;
  status: number;
  body: unknown;
}

/** Sends one request. `as` says who: a person's session or a machine token (a seat). */
export type Send = (as: "human" | "machine", method: "GET" | "POST", path: string, body?: unknown) => Promise<{ status: number; json: unknown }>;

const owner = (action: string, body: unknown) => ["human", "POST", `/v1/rooms/owner/${action}`, body] as const;

/** The machine id the scenario's seats are registered under: the machine token the real run uses is issued for it. */
export const SCENARIO_MACHINE = "e2e-seats";

/** Runs the script: every route a screen reads and every owner action, from a clean database, the same requests on both sides. */
export async function runScenario(send: Send): Promise<Step[]> {
  const steps: Step[] = [];
  const run = async (label: string, as: "human" | "machine", method: "GET" | "POST", path: string, body?: unknown) => {
    const r = await send(as, method, path, body);
    // A copy: a fake hands out its own objects, which later steps change.
    const copy = JSON.parse(JSON.stringify(r.json ?? null));
    // The list's order is the server's own (created_at, id; get.go): the screen sorts the rooms itself, so it is not compared.
    if (Array.isArray(copy?.rooms)) copy.rooms.sort((a: { id: string }, b: { id: string }) => (a.id < b.id ? -1 : 1));
    steps.push({ label, status: r.status, body: copy });
  // eslint-disable-next-line @typescript-eslint/no-explicit-any -- an answer is read by key in a script, not typed
    return copy as Record<string, any>;
  };
  const act = (label: string, [as, method, path, body]: readonly ["human", "POST", string, unknown]) => run(label, as, method, path, body);
  const take = (handle: string, wake: string, label = `take ${handle}`, session = true) =>
    run(label, "machine", "POST", "/v1/rooms/seats/take", { handle, repo: `repo-${handle}`, machine_id: SCENARIO_MACHINE, runtime: "claude", ...(session ? { session_id: `session-${handle}` } : {}), wake_kind: wake, ...(wake === "t3" ? { wake_address: `thread-${handle}` } : {}) });
  const post = (label: string, room: string, seat: string, id: string, text: string) => run(label, "machine", "POST", "/v1/rooms/post", { room, seat, id, text, doing: "working on it" });
  const read = async (tag: string, room: string) => {
    await run(`${tag}: detail`, "human", "GET", `/v1/rooms/${room}`);
    await run(`${tag}: messages`, "human", "GET", `/v1/rooms/${room}/messages`);
    await run(`${tag}: list`, "human", "GET", "/v1/rooms");
  };

  await run("rooms before any", "human", "GET", "/v1/rooms");
  await take("scout", "poll");
  await take("ranger", "t3");
  await take("scout", "poll", "take scout again");
  const made = await act("create", owner("create", { name: "Probe Room", purpose: "Check the shape of every answer.", members: ["scout"] }));
  const room = String(made.room);
  await act("create again", owner("create", { name: "Probe Room" }));
  await act("create without a name", owner("create", { purpose: "x" }));
  await act("create with a control character in the name", owner("create", { name: "Bad\u0007Name" }));
  await act("create with a direction character in the purpose", owner("create", { name: "Bidi Room", purpose: "a\u202Eb" }));
  const jp = await act("create with a Japanese name", owner("create", { name: "\u8A2D\u8A08\u4F1A\u8B70" }));
  await act("create it again", owner("create", { name: "\u8A2D\u8A08\u4F1A\u8B70" }));
  await run("the room with the Japanese name", "human", "GET", `/v1/rooms/${jp.room}`);
  await read("a new room", room);
  await new Promise((r) => setTimeout(r, 1100)); // members are listed by the second they joined: ranger joins a second after scout
  await act("add a member", owner("add_member", { room, seat: "ranger" }));
  await act("add the same member", owner("add_member", { room, seat: "ranger" }));
  await act("add an unknown seat", owner("add_member", { room, seat: "nobody-here" }));
  await act("add to an unknown room", owner("add_member", { room: "no-such-room", seat: "scout" }));

  await act("send with a mention", owner("send", { room, text: "@scout please look at this", id: "s1" }));
  await act("send again", owner("send", { room, text: "@scout please look at this", id: "s1" }));
  await act("send other text under that id", owner("send", { room, text: "another text", id: "s1" }));
  await act("send without an id", owner("send", { room, text: "no id" }));
  await act("send with a control character", owner("send", { room, text: "bell\u0007", id: "s-ctl" }));
  await act("send with a direction character", owner("send", { room, text: "a\u202Eb", id: "s-bidi" }));
  await act("send without text", owner("send", { room, id: "s-empty" }));
  await act("send to an unknown room", owner("send", { room: "no-such-room", text: "hi", id: "s-x" }));
  await act("send to a seat that is not a member", owner("send", { room, text: "@ghost are you there?", id: "s2" }));
  await read("after the mention", room);

  await post("the seat answers with a question for the owner", room, "scout", "p1", "I read it. @owner should I check the appendix too?");
  await post("the same post again", room, "scout", "p1", "I read it. @owner should I check the appendix too?");
  await read("with an open ask", room);
  await act("answer it", owner("send", { room, text: "Yes, @scout check the appendix", id: "s3" }));
  await read("after the answer", room);

  await post("the seat asks another seat", room, "scout", "p2", "@ranger can you run the tests?");
  await read("a seat mentions a seat", room);
  await post("a seat that is not a member posts", room, "nobody-here", "p3", "hello");
  await take("outsider", "poll");
  await take("sleeper", "poll", "take a poll seat without a session", false);
  await post("a known seat that is not in the room posts", room, "outsider", "p4", "hello");
  await act("send mentioning a seat that is not in the room", owner("send", { room, text: "@outsider are you there?", id: "s6" }));
  await read("mentions that start nothing", room);
  // Seats hand turns to each other until the room's budget (6) is spent: the seventh is refused and the room waits on the owner.
  for (let i = 1; i <= 8; i++) {
    const [from, to] = i % 2 === 1 ? ["ranger", "scout"] : ["scout", "ranger"];
    await post(`round ${i}: ${from} passes to ${to}`, room, from, `r${i}`, `@${to} round ${i}`);
  }
  await read("the budget is spent", room);

  const many = await act("create the long room", owner("create", { name: "Long Room", members: ["scout"] }));
  const long = String(many.room);
  for (let i = 1; i <= 60; i++) await send("human", "POST", `/v1/rooms/owner/send`, { room: long, text: `message number ${i}`, id: `n${i}` });
  await run("the newest page", "human", "GET", `/v1/rooms/${long}/messages?limit=5`);
  await run("a page before", "human", "GET", `/v1/rooms/${long}/messages?limit=5&before_seq=30`);
  await run("a page after", "human", "GET", `/v1/rooms/${long}/messages?since_seq=57`);
  await run("since and before", "human", "GET", `/v1/rooms/${long}/messages?since_seq=1&before_seq=5`);
  await run("since past the end", "human", "GET", `/v1/rooms/${long}/messages?since_seq=9999`);
  await run("the default page", "human", "GET", `/v1/rooms/${long}/messages`);
  await run("an unknown room", "human", "GET", "/v1/rooms/no-such-room");
  await run("the requests", "human", "GET", "/v1/rooms/requests");
  await run("an unknown action", "human", "POST", "/v1/rooms/owner/make_tea", {});

  // ---- requests: a seat asks, the owner decides --------------------------------------------------------------------------
  const open = await act("create a listed room", owner("create", { name: "Open House", listed: true, members: ["ranger"] }));
  const reqJoin = await run("a seat asks to join", "machine", "POST", "/v1/rooms/request", { seat: "outsider", room: open.room, kind: "join", note: "I can help." });
  const reqNew = await run("a seat proposes a room", "machine", "POST", "/v1/rooms/request", { seat: "outsider", kind: "create", name: "Side Quest", purpose: "Try something.", members: ["scout", "ranger", "scout"], note: "A small side task." });
  await run("a seat proposes a room with a control character in the name", "machine", "POST", "/v1/rooms/request", { seat: "outsider", kind: "create", name: "Bad\u0007Room" });
  await run("a seat proposes a room with a seat that does not exist", "machine", "POST", "/v1/rooms/request", { seat: "outsider", kind: "create", name: "Ghost Quest", members: ["nobody-here"] });
  await run("a seat asks again", "machine", "POST", "/v1/rooms/request", { seat: "outsider", room: open.room, kind: "join", note: "I can help." });
  await run("a seat asks to join a room that is not listed", "machine", "POST", "/v1/rooms/request", { seat: "outsider", room: room, kind: "join" });
  const reqNo = await run("a seat proposes another", "machine", "POST", "/v1/rooms/request", { seat: "outsider", kind: "create", name: "Other Quest", note: "Please?" });
  await run("the requests", "human", "GET", "/v1/rooms/requests");
  await new Promise((r) => setTimeout(r, 1100)); // members are listed by the second they joined
  await act("approve the join", owner("confirm_request", { request: reqJoin.request.id }));
  await act("approve it again", owner("confirm_request", { request: reqJoin.request.id }));
  await act("approve the proposal", owner("confirm_request", { request: reqNew.request.id }));
  await act("deny the other proposal", owner("deny_request", { request: reqNo.request.id, reason: "Not now." }));
  await act("deny a decided request", owner("deny_request", { request: reqNo.request.id }));
  await act("approve an unknown request", owner("confirm_request", { request: "rq-99999" }));
  await act("approve with no request id", owner("confirm_request", {}));
  await run("the requests after", "human", "GET", "/v1/rooms/requests");
  await run("the requests of every status", "human", "GET", "/v1/rooms/requests?status=all");
  await read("after the decisions", String(open.room));
  await run("the proposed room", "human", "GET", "/v1/rooms/side-quest");

  // ---- the owner's actions on one room, with a t3 seat's relay ------------------------------------------------------------
  const ar = await act("create the action room", owner("create", { name: "Action Room", members: ["ranger", "scout"] }));
  const act1 = String(ar.room);
  const claim = (label: string) => run(label, "machine", "POST", "/v1/rooms/relay/claim", { label: "scenario", machine_id: SCENARIO_MACHINE, relay_started_at: "2026-12-17T00:00:00Z", repos: [], runtimes: [] });
  const done = (label: string, turn: unknown, ok: boolean, reason?: string) => run(label, "machine", "POST", "/v1/rooms/relay/done", { turn_id: turn, machine_id: SCENARIO_MACHINE, ok, ...(reason ? { reason } : {}) });
  await act("ask the t3 seat", owner("send", { room: act1, text: "@ranger please run the tests", id: "a1" }));
  await read("a t3 seat has a queued turn", act1);
  const c1 = await claim("the daemon claims");
  await read("a t3 seat is working", act1);
  await done("the turn fails", c1.turns?.[0]?.turn_id, false, "the session did not answer");
  await read("a failed turn waits on the owner", act1);
  await done("the same result again", c1.turns?.[0]?.turn_id, false, "the session did not answer");
  await act("try again", owner("force_turn", { room: act1, seat: "ranger" }));
  await act("try again while it has a turn", owner("force_turn", { room: act1, seat: "ranger" }));
  const c2 = await claim("the daemon claims the retry");
  await done("the retry ends with nothing said", c2.turns?.[0]?.turn_id, true);
  await read("after the retry", act1);
  await act("ask the t3 seat again", owner("send", { room: act1, text: "@ranger once more", id: "a2" }));
  const c3 = await claim("the daemon claims again");
  await done("it fails again", c3.turns?.[0]?.turn_id, false, "x".repeat(200));
  const failedDetail = await run("the second failure", "human", "GET", `/v1/rooms/${act1}`);
  await act("dismiss the failed turn", owner("dismiss", { room: act1, turn_id: failedDetail.prompts?.find((p: { kind: string }) => p.kind === "failed")?.turn_id }));
  await act("dismiss it again", owner("dismiss", { room: act1, turn_id: failedDetail.prompts?.find((p: { kind: string }) => p.kind === "failed")?.turn_id }));
  await read("after the dismissal", act1);
  const asked = await post("a seat asks the owner", act1, "scout", "q1", "@owner may I proceed?");
  await act("dismiss the ask", owner("dismiss", { room: act1, seq: asked.seq }));
  await act("dismiss the ask again", owner("dismiss", { room: act1, seq: asked.seq }));
  await act("dismiss with neither", owner("dismiss", { room: act1 }));
  await act("dismiss with both", owner("dismiss", { room: act1, seq: 1, turn_id: 1 }));
  await act("dismiss something that is not an ask", owner("dismiss", { room: act1, seq: 1 }));
  await read("after dismissing an ask", act1);

  await act("pause", owner("pause", { room: act1, on: true }));
  await act("pause again", owner("pause", { room: act1, on: true }));
  await act("send while paused", owner("send", { room: act1, text: "@scout still there?", id: "a3" }));
  await read("paused", act1);
  await act("resume", owner("pause", { room: act1, on: false }));
  await act("pause without on", owner("pause", { room: act1 }));
  await act("set the budget", owner("set_budget", { room: act1, budget: 2 }));
  await act("set a budget that is too large", owner("set_budget", { room: act1, budget: 500 }));
  await act("set a negative budget", owner("set_budget", { room: act1, budget: -1 }));
  await act("mute", owner("mute", { room: act1, seat: "ranger", on: true }));
  await act("mute again", owner("mute", { room: act1, seat: "ranger", on: true }));
  await read("a muted seat", act1);
  await act("force a turn on a muted seat", owner("force_turn", { room: act1, seat: "ranger" }));
  await act("unmute", owner("mute", { room: act1, seat: "ranger", on: false }));
  await act("force a turn on a poll seat", owner("force_turn", { room: act1, seat: "scout" }));
  await read("a forced turn", act1);
  await act("force a turn for a seat that is not a member", owner("force_turn", { room: act1, seat: "outsider" }));
  await act("remove a member", owner("remove_member", { room: act1, seat: "scout" }));
  await act("remove it again", owner("remove_member", { room: act1, seat: "scout" }));
  await read("after the removal", act1);
  await act("add the seat back", owner("add_member", { room: act1, seat: "scout" }));
  await act("mute it", owner("mute", { room: act1, seat: "scout", on: true }));
  await act("remove the muted seat", owner("remove_member", { room: act1, seat: "scout" }));
  await act("add the muted seat back", owner("add_member", { room: act1, seat: "scout" }));
  await read("a muted seat added back", act1);
  await act("unmute it", owner("mute", { room: act1, seat: "scout", on: false }));

  // a t3 turn is running when the room closes
  await act("ask the t3 seat once more", owner("send", { room: act1, text: "@ranger last one", id: "a4" }));
  const c4 = await claim("the daemon claims before the close");
  await post("the t3 seat posts during its turn", act1, "ranger", "q2", "Done: all of it passes.");
  await read("a t3 seat posted in its running turn", act1);
  await act("close", owner("close", { room: act1 }));
  await act("close again", owner("close", { room: act1 }));
  await read("a closed room", act1);
  await done("the result of a turn the close ended", c4.turns?.[0]?.turn_id, true);
  for (const [label, action, body] of [
    ["send to a closed room", "send", { text: "too late", id: "a5" }],
    ["add to a closed room", "add_member", { seat: "outsider" }],
    ["remove from a closed room", "remove_member", { seat: "scout" }],
    ["force a turn in a closed room", "force_turn", { seat: "scout" }],
    ["pause a closed room", "pause", { on: true }],
    ["mute in a closed room", "mute", { seat: "scout", on: true }],
    ["set the budget of a closed room", "set_budget", { budget: 3 }],
  ] as const) await act(label, owner(action, { room: act1, ...body }));
  await act("dismiss an ask in a closed room", owner("dismiss", { room: act1, seq: asked.seq }));
  await act("dismiss something else in a closed room", owner("dismiss", { room: act1, seq: 1 }));
  await run("closed rooms", "human", "GET", "/v1/rooms?status=closed");
  await run("open rooms", "human", "GET", "/v1/rooms");
  await act("delete a seat", owner("delete_seat", { seat: "outsider" }));
  await act("delete it again", owner("delete_seat", { seat: "outsider" }));
  await act("delete a seat that has a running turn", owner("delete_seat", { seat: "ranger" }));
  await read("after the deletions", String(open.room));

  // ---- invites and the lead (contract 1.7) -------------------------------------------------------------------------------
  await take("lead-a", "poll");
  await take("member-b", "poll");
  const startClaim = (label: string, starts: boolean) => run(label, "machine", "POST", "/v1/rooms/relay/claim", { label: "scenario", machine_id: SCENARIO_MACHINE, relay_started_at: "2026-12-17T00:00:00Z", repos: ["repo-start"], runtimes: [], ...(starts ? { start_sessions: true } : {}) });
  const auto = { seat: "auto-d", brief: "Build it.", repo: "repo-start", auto_start: true, provider: "prov-x", model: "model-y" };
  const ask = (label: string, body: object) => run(label, "machine", "POST", "/v1/rooms/request", { seat: "lead-a", kind: "create", name: "Invite Room", members: ["member-b"], ...body });
  await ask("a daemon start before the machine allows starts", { invites: [auto] });
  await startClaim("the daemon allows starts in one repo", true);
  await ask("a provider without a model", { invites: [{ ...auto, model: undefined }] });
  await ask("a provider without a daemon start", { invites: [{ seat: "helper-c", provider: "prov-x", model: "model-y" }] });
  await ask("a daemon start in a repo the machine does not list", { invites: [{ ...auto, repo: "repo-other" }] });
  await ask("an invite with a reserved handle", { invites: [{ seat: "owner" }] });
  await ask("the same handle twice", { invites: [{ seat: "helper-c" }, { seat: "helper-c" }] });
  await ask("an invite for a seat that exists", { invites: [{ seat: "member-b" }] });
  const reqInv = await ask("a room with two invites", { purpose: "Try the invites.", invites: [{ seat: "helper-c", brief: "Check the notes." }, auto] });
  await take("helper-c", "poll", "take a handle an invite holds");
  await run("the requests with invites", "human", "GET", "/v1/rooms/requests");
  await act("approve the room with its invites", owner("confirm_request", { request: reqInv.request?.id }));
  const ir = "invite-room";
  const det = await run("the invite room", "human", "GET", `/v1/rooms/${ir}`);
  await read("invites approved", ir);
  const idOf = (seat: string) => String((det.invites ?? []).find((i: { seat: string }) => i.seat === seat)?.id);
  const shown = await act("show the invite", owner("show_invite", { invite: idOf("helper-c") }));
  await run("the lead's invites", "machine", "POST", "/v1/rooms/seats/invites", { seat: "lead-a" });
  await run("a member's invites", "machine", "POST", "/v1/rooms/seats/invites", { seat: "member-b" });
  const accept = (label: string, code: unknown, session: string) => run(label, "machine", "POST", "/v1/rooms/seats/accept", { code, machine_id: SCENARIO_MACHINE, repo: "repo-helper", runtime: "claude", session_id: session, wake_kind: "poll" });
  const code = shown.invites?.[0]?.code;
  await accept("accept from a session that holds a seat", code, "session-member-b");
  await accept("accept a code that is not one", "iv-aaaaaaaaaaaaaaaa.aaaaaaaaaaaaaaaaaaaaaaaaaa", "session-helper");
  await new Promise((r) => setTimeout(r, 1100)); // members are listed by the second they joined
  await accept("accept the invite", code, "session-helper");
  await accept("accept it again from the same session", code, "session-helper");
  await accept("accept it from another session", code, "session-other");
  await read("after the accept", ir);
  await startClaim("a claim without start_sessions hands out no start", false);
  const handed = await startClaim("the daemon claims the start", true);
  await startClaim("the start is handed out once", true);
  const started = (label: string, body: object) => run(label, "machine", "POST", "/v1/rooms/relay/started", { machine_id: SCENARIO_MACHINE, ...body });
  await started("the daemon reports the start failed", { invite: handed.starts?.[0]?.invite, ok: false, reason: "no T3 project for repo-start" });
  await started("a second report changes nothing", { invite: handed.starts?.[0]?.invite, ok: true, thread_id: "thread-late" });
  await started("a report for an unknown invite", { invite: "iv-aaaaaaaaaaaaaaaa", ok: false });
  await read("a failed start", ir);
  await act("show the failed start's invite", owner("show_invite", { invite: idOf("auto-d") }));
  await run("the lead's invites after the failure", "machine", "POST", "/v1/rooms/seats/invites", { seat: "lead-a" });

  // a question to the lead, passed on to the owner, answered
  const q = await post("a member asks the owner", ir, "member-b", "i1", "@owner may I merge the notes?");
  await read("an ask to the lead", ir);
  await run("a member passes an ask on", "machine", "POST", "/v1/rooms/post", { room: ir, seat: "member-b", id: "i2", text: "Passing it on.", forward: q.seq });
  await run("the lead passes it on", "machine", "POST", "/v1/rooms/post", { room: ir, seat: "lead-a", id: "i3", text: "The owner should decide this.", forward: q.seq });
  await run("the lead passes it on twice", "machine", "POST", "/v1/rooms/post", { room: ir, seat: "lead-a", id: "i4", text: "Again.", forward: q.seq });
  await read("a forwarded ask", ir);
  await act("the owner answers the lead", owner("send", { room: ir, text: "@lead-a yes, merge them.", id: "i5" }));
  await read("after the answer to the forward", ir);

  // the lead: taken, given back; muted, its asks come to the owner
  await act("take the lead", owner("set_lead", { room: ir }));
  await read("the owner leads", ir);
  await act("give it to a seat that is not a member", owner("set_lead", { room: ir, seat: "scout" }));
  await act("give the lead back", owner("set_lead", { room: ir, seat: "lead-a" }));
  await post("a member asks again", ir, "member-b", "i6", "@owner and the changelog too?");
  await act("mute the lead", owner("mute", { room: ir, seat: "lead-a", on: true }));
  await read("the lead muted", ir);
  await post("a member asks while the lead is muted", ir, "member-b", "i7", "@owner one more thing?");
  await act("unmute the lead", owner("mute", { room: ir, seat: "lead-a", on: false }));

  // the owner's own invites, and the lead's request for more
  const inv = (label: string, spec: object) => act(label, owner("invite", { room: ir, invites: [spec] }));
  await inv("invite without a machine", { seat: "extra-e" });
  await inv("invite with a model alone", { seat: "extra-e", machine_id: SCENARIO_MACHINE, repo: "repo-start", auto_start: true, model: "model-y" });
  const own = await inv("invite one", { seat: "extra-e", machine_id: SCENARIO_MACHINE, brief: "Proofread." });
  await act("revoke it", owner("revoke_invite", { invite: own.invites?.[0]?.id }));
  await act("revoke it again", owner("revoke_invite", { invite: own.invites?.[0]?.id }));
  await act("show the revoked invite", owner("show_invite", { invite: own.invites?.[0]?.id }));
  await act("revoke the accepted invite", owner("revoke_invite", { invite: idOf("helper-c") }));
  await run("a member asks for invites", "machine", "POST", "/v1/rooms/request", { seat: "member-b", kind: "invite", room: ir, invites: [{ seat: "helper-f" }] });
  const more = await run("the lead asks for one more", "machine", "POST", "/v1/rooms/request", { seat: "lead-a", kind: "invite", room: ir, invites: [{ seat: "helper-f", brief: "Check the links." }] });
  await read("a pending invite", ir);
  await act("deny the lead's request", owner("deny_request", { request: more.request?.id, reason: "Not now." }));
  await read("after the denial", ir);
  await act("close the invite room", owner("close", { room: ir }));
  await read("a closed room's invites", ir);
  await act("show an invite of a closed room", owner("show_invite", { invite: idOf("auto-d") }));
  await act("revoke an invite of a closed room", owner("revoke_invite", { invite: idOf("auto-d") }));

  // ---- where asks to a lead end (contract 1.7 rules A to D) -------------------------------------------------------------
  for (const h of ["lead-x", "ask-y", "ask-z"]) await take(h, "poll");
  const ak = String((await act("create the ask room", owner("create", { name: "Ask Room", members: ["lead-x", "ask-y", "ask-z"] }))).room);
  await act("make lead-x the lead", owner("set_lead", { room: ak, seat: "lead-x" }));
  const say = (label: string, seat: string, id: string, text: string, forward?: number) => run(label, "machine", "POST", "/v1/rooms/post", { room: ak, seat, id, text, ...(forward ? { forward } : {}) });
  // Two asks to the lead; it answers one; once no turn is left in the room, the other is the owner's (A).
  await say("ask-y asks", "ask-y", "y1", "@owner may I start?");
  const z1 = await say("ask-z asks", "ask-z", "z1", "@owner may I start too?");
  await read("two asks to the lead", ak);
  await say("the lead answers ask-y", "lead-x", "x1", "@ask-y yes, start.");
  await read("one answered; ask-y has a turn", ak);
  await say("ask-y posts and the room goes quiet", "ask-y", "y2", "Started.");
  await read("the room is quiet: the other ask is the owner's", ak);
  await say("the lead forwards an ask that went to the owner", "lead-x", "x0", "Passing it on.", z1.seq);
  // Once the owner's, an ask ends only by the owner (rule 5): the lead's mention of the asker leaves it open.
  await say("the lead mentions ask-z, whose ask is the owner's", "lead-x", "x7", "@ask-z hold on, I am checking.");
  await read("an ask of the owner stays open after the lead's mention", ak);
  await act("the owner answers ask-z", owner("send", { room: ak, text: "@ask-z yes.", id: "k1" }));
  await say("ask-z posts", "ask-z", "z2", "Thanks.");
  // A forward dismissed by the owner: the ask ends with it (C).
  const y3 = await say("ask-y asks again", "ask-y", "y3", "@owner may I merge?");
  const f1 = await say("the lead forwards it", "lead-x", "x2", "For you to decide.", y3.seq);
  await say("the lead forwards it again", "lead-x", "x3", "Again.", y3.seq);
  await read("a forwarded ask", ak);
  await act("dismiss the forward", owner("dismiss", { room: ak, seq: f1.seq }));
  await read("the forward dismissed: both ended", ak);
  // Who answers (rule 5): the lead's mention does not answer an ask that went to the owner (here: during a turn the owner caused).
  await act("the owner asks ask-y", owner("send", { room: ak, text: "@ask-y please check the build.", id: "k2" }));
  await say("ask-y asks during the owner's turn", "ask-y", "y4", "@owner done; may I ship?");
  await say("the lead says nice work", "lead-x", "x5", "@ask-y nice work.");
  await read("an ask to the owner stays open after the lead's mention", ak);
  await act("the owner answers ask-y", owner("send", { room: ak, text: "@ask-y yes, ship it.", id: "k3" }));
  await say("ask-y posts", "ask-y", "y5", "Shipped.");
  // nor a new lead an ask that went to the old one
  await say("ask-z asks the lead", "ask-z", "z4", "@owner may I rename it?");
  await act("make ask-y the lead", owner("set_lead", { room: ak, seat: "ask-y" }));
  await say("the new lead mentions ask-z", "ask-y", "y6", "@ask-z go ahead.");
  await read("the old lead's ask stays open after the new lead's mention", ak);
  await act("the owner answers ask-z", owner("send", { room: ak, text: "@ask-z yes, rename it.", id: "k4" }));
  await say("ask-z posts", "ask-z", "z5", "Renamed.");
  await act("make lead-x the lead again", owner("set_lead", { room: ak, seat: "lead-x" }));
  // A lead deleted with a forward open: the forward ends alone and the ask is the owner's (C).
  const z3 = await say("ask-z asks again", "ask-z", "z3", "@owner may I deploy?");
  await say("the lead forwards that", "lead-x", "x4", "Owner, this one is yours.", z3.seq);
  await say("the lead mentions the asker meanwhile", "lead-x", "x6", "@ask-z meanwhile, write the notes.");
  await read("a forward open after the lead's mention", ak);
  await act("delete the lead", owner("delete_seat", { seat: "lead-x" }));
  await read("the lead deleted: the ask is the owner's", ak);
  return steps;
}

const TIME = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/;

/** The answer with its times replaced and its keys sorted, so two answers compare as text. */
/** An invite's id and its code are the server's own random text (invites.go): compared by their shape. */
const INVITE = /iv-[a-z2-7]{16}(\.[a-z2-7]{26})?/g;

export function normalise(v: unknown): unknown {
  if (typeof v === "string") return TIME.test(v) ? "<time>" : v.replace(INVITE, (_m, code?: string) => (code ? "<code>" : "<invite>"));
  if (Array.isArray(v)) return v.map(normalise);
  if (v && typeof v === "object") return Object.fromEntries(Object.entries(v as Record<string, unknown>).sort(([a], [b]) => (a < b ? -1 : 1)).map(([k, x]) => [k, normalise(x)]));
  return v;
}

/** Every place the two answers differ, as readable lines ("step: path: real X, fake Y"). */
export function differences(real: Step[], fake: Step[]): string[] {
  const out: string[] = [];
  const walk = (label: string, path: string, a: unknown, b: unknown) => {
    if (JSON.stringify(a) === JSON.stringify(b)) return;
    if (a && b && typeof a === "object" && typeof b === "object" && !Array.isArray(a) === !Array.isArray(b)) {
      const keys = new Set([...Object.keys(a as object), ...Object.keys(b as object)]);
      for (const k of keys) walk(label, `${path}.${k}`, (a as Record<string, unknown>)[k], (b as Record<string, unknown>)[k]);
      return;
    }
    out.push(`${label}: ${path || "."}: real ${JSON.stringify(a)}, fake ${JSON.stringify(b)}`);
  };
  for (let i = 0; i < Math.max(real.length, fake.length); i++) {
    const r = real[i];
    const f = fake[i];
    if (!r || !f) {
      out.push(`${(r ?? f)!.label}: only one side has this step`);
      continue;
    }
    if (r.status !== f.status) out.push(`${r.label}: status: real ${r.status}, fake ${f.status} (real said ${JSON.stringify(normalise(r.body))})`);
    else if (r.status >= 400) {
      // A refusal: its words are the server's own; what a screen depends on is the status and that it carries the two fields.
      for (const side of [r, f]) for (const k of ["error", "hint"]) if (typeof (side.body as Record<string, unknown> | undefined)?.[k] !== "string") out.push(`${r.label}: a ${r.status} answer has no "${k}" string on the ${side === r ? "real" : "fake"} side`);
    } else walk(r.label, "", normalise(r.body), normalise(f.body));
  }
  return out;
}
