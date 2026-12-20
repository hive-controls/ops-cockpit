// Invites and the room lead (contract 1.7, rooms.invites): the approval says who leads and who starts each new agent,
// the room shows its lead and invites, a start line is fetched only when copied, a question to the lead is not the
// owner's prompt, a forward is, and a server without the capability shows the screen as before. The server is
// tests/fakeRooms.ts with invitesOffered on.
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { exampleRooms, fakeInviteId } from "../../tests/fakeRooms";
import { FIXTURE_MARKER, NOW, ago, minutes } from "../../tests/fixtures";
import { FakeEventSource } from "../../tests/network";
import { renderApp } from "../../tests/render";
import { resetComposerMemory } from "../rooms/Composer";
import { startLine } from "../rooms/model";
import { ROOMS_INVITES_META, ROOMS_META, roomsNet } from "../../tests/roomsHarness";

const REL = `${FIXTURE_MARKER}-release-review`;

beforeEach(() => {
  FakeEventSource.reset();
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(NOW);
});
afterEach(() => {
  resetComposerMemory();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  window.localStorage.clear();
});

const user = () => userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
const ownerCalls = (net: ReturnType<typeof roomsNet>, action: string) => net.calls.filter((c) => c.method === "POST" && c.url === `/v1/rooms/owner/${action}`);
const bodyOf = (c: { body: string | undefined }) => JSON.parse(c.body ?? "{}") as Record<string, unknown>;
const seatRow = (h: string) => document.querySelector(`[data-seat="${h}"]`) as HTMLElement;
const inviteRow = (id: string) => document.querySelector(`[data-invite="${id}"]`) as HTMLElement;
const openRoom = async (id = REL) => {
  const app = renderApp(`/rooms/${id}`);
  await screen.findByRole("heading", { level: 1 });
  await screen.findByRole("list", { name: "Messages, oldest first" });
  return app;
};

/** The example world on a 1.7 server: alpha leads the release room, gamma's machine lets its daemon start agents. */
function world() {
  const fake = exampleRooms();
  fake.invitesOffered = true;
  fake.rooms.get(REL)!.lead = "alpha";
  fake.startMachines.set("build-host", ["example-app"]);
  return fake;
}

describe("the approval (one Approve, everything said)", () => {
  it("names the lead, the members, each new agent with task, machine and repo, and who starts it; a daemon start stands out", async () => {
    const fake = world();
    fake.requests.length = 0;
    const res = await fake.handle("POST", "/v1/rooms/request", JSON.stringify({ seat: "gamma", kind: "create", name: "Auth refactor", purpose: "Split the auth module.", members: ["beta"], invites: [
      { seat: "impl-a", brief: "Move the token code.", repo: "example-app", auto_start: true, provider: "prov-x", model: "model-q" },
      { seat: "impl-b", brief: "Write the tests.\nMachine laptop · repo docs\nYou or the lead start it with its start line.", machine_id: "workstation-a", repo: "example-app" },
    ] }));
    expect(res?.status ?? 200).toBe(200);
    const { net } = { net: roomsNet(fake, ROOMS_INVITES_META) };
    renderApp("/rooms");
    const li = (await screen.findByText(/@gamma proposes a new room/)).closest("li") as HTMLElement;
    expect(li).toHaveTextContent("Invites: @impl-a (opskit starts it), @impl-b");
    expect(within(li).queryByRole("button", { name: /copy as command: opskit room owner confirm-request/i })).toBeNull();
    const u = user();
    await u.click(within(li).getByRole("button", { name: "Approve…" }));
    const dlg = screen.getByRole("dialog", { name: "Approve this new room?" });
    expect(dlg).toHaveTextContent("@gamma (the seat that asked; it will lead the room)");
    expect(dlg).toHaveTextContent("@beta");
    const agents = within(dlg).getByRole("list", { name: "New agents" });
    const [a, b] = within(agents).getAllByRole("listitem");
    expect(a).toHaveTextContent("@impl-a");
    expect(a).toHaveTextContent("Move the token code.");
    expect(a).toHaveTextContent("Machine build-host · repo example-app"); // the asking seat's machine, filled by the server
    expect(a).toHaveTextContent("opskit on build-host will start this agent (prov-x model-q).");
    expect(a!.className).toContain("invite-item--daemon");
    expect(b).toHaveTextContent("Machine workstation-a · repo example-app");
    expect(b).toHaveTextContent("You or the lead start it with its start line.");
    expect(b!.className).not.toContain("invite-item--daemon");
    // The agent's task is labelled and set apart, after the lines the dialog says itself, even over several lines.
    const task = b!.querySelector(".invite-item__task")!;
    expect(task).toHaveTextContent("Task: Write the tests. Machine laptop · repo docs You or the lead start it with its start line.");
    expect(within(b!).getByText("You or the lead start it with its start line.", { selector: "span *, span" }).compareDocumentPosition(task) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // A new agent cannot lead before it joined: only the seat that asked is named as the lead.
    expect(agents.textContent).not.toMatch(/will lead|leads the room|Make lead/);
    expect(within(dlg).getAllByRole("button", { name: /^Approve/ })).toHaveLength(1);
    // The purpose is labelled and comes before the seats.
    const purpose = within(dlg).getByRole("group", { name: "Purpose" });
    expect(purpose).toHaveTextContent("Split the auth module.");
    expect(within(dlg).getByText("Purpose", { selector: "strong" }).compareDocumentPosition(purpose) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(purpose.compareDocumentPosition(within(dlg).getByText(/This makes the room/)) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // The kit refuses to approve a start by opskit, so the dialog offers no command for it.
    expect(within(dlg).queryByRole("button", { name: /copy as command/i })).toBeNull();
    expect(dlg).toHaveTextContent("Only here: a start by opskit is approved in the browser.");
    await u.click(within(dlg).getByRole("button", { name: "Approve and create the room" }));
    await waitFor(() => expect(ownerCalls(net, "confirm_request")).toHaveLength(1));
    expect(fake.rooms.get("auth-refactor")!.lead).toBe("gamma");
    expect(fake.invites.map((i) => i.status)).toEqual(["open", "open"]);
  });

  it("a lead's invite request shows the room's lead and seats as they are", async () => {
    const fake = world();
    fake.requests.length = 0;
    const repo = `example-${"r".repeat(100)}`;
    await fake.handle("POST", "/v1/rooms/request", JSON.stringify({ seat: "alpha", kind: "invite", room: REL, invites: [{ seat: "helper", brief: "Check the changelog.", repo }] }));
    const net = roomsNet(fake, ROOMS_INVITES_META);
    // The room list answers only when let go: until then the dialog says nothing about the lead.
    let letGo = () => {};
    const held = new Promise<void>((r) => (letGo = r));
    net.set("GET /v1/rooms", async (c) => (await held, (await fake.handle(c.method, c.url, c.body))!));
    renderApp("/rooms");
    const li = (await screen.findByText(/@alpha asks to invite new agents to Release review/)).closest("li") as HTMLElement;
    expect(within(li).getByRole("button", { name: /copy as command: opskit room owner confirm-request/i })).toBeInTheDocument();
    await user().click(within(li).getByRole("button", { name: "Approve…" }));
    const dlg = screen.getByRole("dialog", { name: "Approve these invites?" });
    expect(dlg).toHaveTextContent("Room Release review. Its seats now:");
    expect(dlg).toHaveTextContent("Its seats are not loaded.");
    expect(dlg.textContent).not.toMatch(/led by/);
    letGo();
    await waitFor(() => expect(dlg).toHaveTextContent("Room Release review, led by @alpha. Its seats now:"));
    expect(dlg).toHaveTextContent("@epsilon");
    expect(dlg).toHaveTextContent(`Machine workstation-a · repo ${repo}`); // in full, wrapped
    expect(within(dlg).getByRole("button", { name: "Approve" })).toBeInTheDocument();
    // No start by opskit: the same approval can be copied for the terminal.
    expect(within(dlg).getByRole("button", { name: /copy as command/i })).toBeInTheDocument();
    expect(dlg).not.toHaveTextContent("Only here");
  });

  it("a request decided elsewhere while its approval is open says so, and cannot be approved there", async () => {
    const fake = world();
    await fake.handle("POST", "/v1/rooms/request", JSON.stringify({ seat: "alpha", kind: "invite", room: REL, invites: [{ seat: "helper" }] }));
    const net = roomsNet(fake, ROOMS_INVITES_META);
    renderApp("/rooms");
    const li = (await screen.findByText(/@alpha asks to invite new agents to Release review/)).closest("li") as HTMLElement;
    const u = user();
    await u.click(within(li).getByRole("button", { name: "Approve…" }));
    const dlg = screen.getByRole("dialog", { name: "Approve these invites?" });
    await fake.handle("POST", "/v1/rooms/owner/deny_request", JSON.stringify({ request: fake.requests.at(-1)!.id }));
    await waitFor(() => expect(within(dlg).getByRole("status")).toHaveTextContent("This request was decided elsewhere. Nothing was approved here."));
    expect(within(dlg).queryByRole("button", { name: "Approve" })).toBeNull();
    await u.click(within(dlg).getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(ownerCalls(net, "confirm_request")).toHaveLength(0);
  });

  it("a pending invite shows in its room, waiting for approval, with no start line yet", async () => {
    const fake = world();
    await fake.handle("POST", "/v1/rooms/request", JSON.stringify({ seat: "alpha", kind: "invite", room: REL, invites: [{ seat: "helper" }] }));
    roomsNet(fake, ROOMS_INVITES_META);
    await openRoom();
    const row = inviteRow(fakeInviteId(1));
    expect(row).toHaveTextContent("Waiting for approval");
    expect(row).toHaveTextContent("asked by @alpha");
    expect(within(row).queryByRole("button", { name: "Copy start line" })).toBeNull();
    // A lead is set only once its seat joined: an invite row offers no Make lead, and says nothing of leading.
    expect(within(row).queryByRole("button", { name: "Make lead" })).toBeNull();
    expect(row.textContent).not.toMatch(/\blead(s|er)? the room\b|Make lead/);
  });
});

describe("the room: its lead", () => {
  it("shows the lead in the header; Take the lead clears it, Make lead sets it", async () => {
    const fake = world();
    const { net } = { net: roomsNet(fake, ROOMS_INVITES_META) };
    await openRoom();
    expect(screen.getByTestId("room-lead")).toHaveTextContent("Lead @alpha");
    expect(within(seatRow("alpha")).getByText("lead")).toBeInTheDocument();
    const u = user();
    await u.click(screen.getByRole("button", { name: "Take the lead" }));
    await waitFor(() => expect(screen.getByTestId("room-lead")).toHaveTextContent("You lead"));
    expect(bodyOf(ownerCalls(net, "set_lead")[0]!)).toEqual({ room: REL });
    await u.click(within(seatRow("beta")).getByRole("button", { name: /Manage/ }));
    await u.click(within(seatRow("beta")).getByRole("button", { name: "Make lead" }));
    await waitFor(() => expect(screen.getByTestId("room-lead")).toHaveTextContent("Lead @beta"));
    expect(bodyOf(ownerCalls(net, "set_lead")[1]!)).toEqual({ room: REL, seat: "beta" });
    // Muting the lead says where its questions go.
    expect(within(seatRow("beta")).queryByRole("button", { name: "Make lead" })).toBeNull();
    expect(seatRow("beta")).toHaveTextContent("Its open questions come to you.");
  });
});

describe("the room: invites", () => {
  it("lists each invite with its status and expiry; Copy start line fetches the code then and keeps it nowhere", async () => {
    const fake = world();
    await fake.handle("POST", "/v1/rooms/owner/invite", JSON.stringify({ room: REL, invites: [{ seat: "helper", brief: "Check the changelog.", machine_id: "workstation-b", repo: "example-lib" }] }));
    const { net } = { net: roomsNet(fake, ROOMS_INVITES_META) };
    await openRoom();
    const row = inviteRow(fakeInviteId(1));
    expect(row).toHaveTextContent("@helper");
    expect(row).toHaveTextContent("Invited");
    expect(row).toHaveTextContent("Task: Check the changelog.");
    expect(row).toHaveTextContent("Machine workstation-b · repo example-lib");
    expect(row).toHaveTextContent("Expires");
    const code = fake.invites[0]!.code;
    expect(document.body.innerHTML).not.toContain(code); // the room detail never carries it
    expect(ownerCalls(net, "show_invite")).toHaveLength(0);
    const u = user();
    await u.click(within(row).getByRole("button", { name: "Copy start line" }));
    await waitFor(async () => expect(await navigator.clipboard.readText()).toBe(startLine(REL, "helper", code)));
    expect(await navigator.clipboard.readText()).toBe(`Join room ${REL} as @helper: call room_manage(action="accept", code="${code}") and follow its NEXT line.`);
    expect(bodyOf(ownerCalls(net, "show_invite")[0]!)).toEqual({ invite: fakeInviteId(1) });
    expect(document.body.innerHTML).not.toContain(code);
    await u.click(within(row).getByRole("button", { name: "Revoke" }));
    await u.click(within(row).getByRole("button", { name: "Confirm revoke" }));
    await waitFor(() => expect(inviteRow(fakeInviteId(1))).toBeNull());
    expect(bodyOf(ownerCalls(net, "revoke_invite")[0]!)).toEqual({ invite: fakeInviteId(1) });
  });

  it("a refused clipboard shows the line to copy by hand until the dialog closes", async () => {
    const fake = world();
    await fake.handle("POST", "/v1/rooms/owner/invite", JSON.stringify({ room: REL, invites: [{ seat: "helper", machine_id: "workstation-b" }] }));
    roomsNet(fake, ROOMS_INVITES_META);
    await openRoom();
    const code = fake.invites[0]!.code;
    const write = vi.spyOn(navigator.clipboard, "writeText").mockRejectedValueOnce(new DOMException("not allowed", "NotAllowedError"));
    const u = user();
    await u.click(within(inviteRow(fakeInviteId(1))).getByRole("button", { name: "Copy start line" }));
    const dlg = await screen.findByRole("dialog", { name: "Start line for @helper" });
    expect(dlg).toHaveTextContent("This browser did not let the page copy it. Select the line and copy it, or press Copy.");
    const field = within(dlg).getByRole("textbox", { name: "Start line" });
    expect(field).toHaveAttribute("readonly");
    expect(field).toHaveValue(startLine(REL, "helper", code));
    await u.click(within(dlg).getByRole("button", { name: "Copy" })); // a fresh tap, no request in between
    expect(write).toHaveBeenCalledTimes(2);
    expect(await navigator.clipboard.readText()).toBe(startLine(REL, "helper", code));
    await u.click(within(dlg).getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.body.innerHTML).not.toContain(code);
  });

  it("a copy that fails because the invite changed elsewhere refreshes the row", async () => {
    const fake = world();
    await fake.handle("POST", "/v1/rooms/owner/invite", JSON.stringify({ room: REL, invites: [{ seat: "helper", machine_id: "workstation-b" }] }));
    roomsNet(fake, ROOMS_INVITES_META);
    await openRoom();
    fake.onChange = () => {}; // revoked elsewhere, and the page is not told
    await fake.handle("POST", "/v1/rooms/owner/revoke_invite", JSON.stringify({ invite: fakeInviteId(1) }));
    expect(inviteRow(fakeInviteId(1))).toHaveTextContent("Invited");
    await user().click(within(inviteRow(fakeInviteId(1))).getByRole("button", { name: "Copy start line" }));
    await waitFor(() => expect(inviteRow(fakeInviteId(1))).toBeNull());
  });

  it("a failed daemon start says why, and its start line still works", async () => {
    const fake = world();
    await fake.handle("POST", "/v1/rooms/request", JSON.stringify({ seat: "gamma", kind: "create", name: "Builds", invites: [{ seat: "builder", repo: "example-app", auto_start: true }] }));
    await fake.handle("POST", "/v1/rooms/owner/confirm_request", JSON.stringify({ request: fake.requests.at(-1)!.id }));
    roomsNet(fake, ROOMS_INVITES_META);
    await openRoom("builds");
    // While its machine is to start it there is no line to copy: a pasted line could take the seat first.
    expect(inviteRow(fakeInviteId(1))).toHaveTextContent("Waiting for its machine to start it.");
    expect(within(inviteRow(fakeInviteId(1))).queryByRole("button", { name: "Copy start line" })).toBeNull();
    await fake.handle("POST", "/v1/rooms/relay/claim", JSON.stringify({ machine_id: "build-host", repos: ["example-app"], start_sessions: true }));
    await waitFor(() => expect(inviteRow(fakeInviteId(1))).toHaveTextContent("Its machine is starting it."));
    expect(within(inviteRow(fakeInviteId(1))).queryByRole("button", { name: "Copy start line" })).toBeNull();
    fake.startResult(fakeInviteId(1), false, "the machine has no T3 project for example-app");
    fake.onChange?.("builds");
    const row = inviteRow(fakeInviteId(1));
    await waitFor(() => expect(row).toHaveTextContent("The start failed: the machine has no T3 project for example-app. The start line still works."));
    expect(within(row).getByRole("button", { name: "Copy start line" })).toBeEnabled();
  });

  it("the Invite form sends one invite and shows the server's refusal plainly", async () => {
    const fake = world();
    const { net } = { net: roomsNet(fake, ROOMS_INVITES_META) };
    const { queryClient } = await openRoom();
    const u = user();
    await u.click(screen.getByRole("button", { name: "Invite…" }));
    const dlg = screen.getByRole("dialog", { name: "Invite an agent" });
    await u.type(within(dlg).getByLabelText("Name (seat handle)"), "runner");
    await u.type(within(dlg).getByLabelText("Task (optional)"), "Run the release checks.");
    await u.type(within(dlg).getByLabelText("Machine"), "workstation-b");
    await u.click(within(dlg).getByLabelText(/Let opskit on that machine start it/));
    await u.click(within(dlg).getByRole("button", { name: "Invite" }));
    expect(dlg).toHaveTextContent("A start by opskit needs the repo.");
    expect(ownerCalls(net, "invite")).toHaveLength(0);
    await u.type(within(dlg).getByLabelText("Repo"), "example-lib");
    await u.click(within(dlg).getByRole("button", { name: "Invite" }));
    const alert = await within(dlg).findByRole("alert");
    expect(alert).toHaveTextContent("The server did not make this invite. machine workstation-b does not allow daemon starts");
    await u.click(within(dlg).getByLabelText(/Let opskit on that machine start it/));
    await u.click(within(dlg).getByRole("button", { name: "Invite" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(bodyOf(ownerCalls(net, "invite").at(-1)!)).toEqual({ room: REL, invites: [{ seat: "runner", machine_id: "workstation-b", brief: "Run the release checks.", repo: "example-lib" }] });
    expect(await screen.findByText("@runner")).toBeInTheDocument();
    // The reply carried the code; neither cache keeps it.
    const code = fake.invites.at(-1)!.code;
    expect(JSON.stringify(queryClient.getMutationCache().getAll().map((m) => m.state))).not.toContain(code);
    expect(JSON.stringify(queryClient.getQueryCache().getAll().map((q) => q.state.data))).not.toContain(code);
  });

  it("a provider and a model go together: the form says so before sending, and the server refuses one alone", async () => {
    const fake = world();
    fake.startMachines.set("workstation-a", ["example-app"]);
    const alone = await fake.handle("POST", "/v1/rooms/owner/invite", JSON.stringify({ room: REL, invites: [{ seat: "solo", machine_id: "workstation-a", repo: "example-app", auto_start: true, provider: "prov-x" }] }));
    expect(alone?.status).toBe(400);
    const { net } = { net: roomsNet(fake, ROOMS_INVITES_META) };
    await openRoom();
    const u = user();
    await u.click(screen.getByRole("button", { name: "Invite…" }));
    const dlg = screen.getByRole("dialog", { name: "Invite an agent" });
    await u.type(within(dlg).getByLabelText("Name (seat handle)"), "runner");
    await u.type(within(dlg).getByLabelText("Machine"), "workstation-a");
    await u.click(within(dlg).getByLabelText(/Let opskit on that machine start it/));
    await u.type(within(dlg).getByLabelText("Repo"), "example-app");
    await u.type(within(dlg).getByLabelText("Model (optional)"), "model-q");
    await u.click(within(dlg).getByRole("button", { name: "Invite" }));
    expect(within(dlg).getAllByText("Give both, or leave both empty to use T3's default model.")).toHaveLength(1);
    expect(within(dlg).getByLabelText("Provider (optional)")).toHaveAttribute("aria-invalid", "true");
    expect(ownerCalls(net, "invite")).toHaveLength(0);
    await u.type(within(dlg).getByLabelText("Provider (optional)"), "prov-x");
    await u.click(within(dlg).getByRole("button", { name: "Invite" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect((bodyOf(ownerCalls(net, "invite").at(-1)!).invites as unknown[])[0]).toMatchObject({ seat: "runner", auto_start: true, provider: "prov-x", model: "model-q" });
  });
});

describe("questions to the lead", () => {
  it("an ask to the lead says so, the seat learns where it went, and it is not the owner's prompt", async () => {
    const fake = world();
    const post = (seat: string, text: string, extra = {}) => fake.handle("POST", "/v1/rooms/post", JSON.stringify({ room: REL, seat, id: `${seat}-${text.length}`, text, ...extra }));
    // Beta's old question (#5) predates the lead; it still waits on the owner. Gamma asks now: it goes to the lead.
    fake.seats.get("gamma")!.wake_kind = "poll";
    const r = await post("gamma", "@owner may I drop the old flag from the guide?");
    expect((r?.json as { notes?: string[] }).notes).toContain("your ask went to @alpha, the room's lead, who answers it or passes it on to the owner");
    roomsNet(fake, ROOMS_INVITES_META);
    await openRoom();
    const asked = fake.rooms.get(REL)!.messages.filter((m) => m.author === "gamma").at(-1)!.seq;
    const msg = document.getElementById(`seq-${asked}`)!;
    expect([...msg.querySelectorAll(".tag")].map((t) => t.textContent)).toEqual(["to the lead @alpha"]); // not "to you"
    expect(msg.querySelector(".ask-state")).toBeNull(); // where it went is history; whether it waits is not said from a loaded copy
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("2 prompts waiting for your review"); // beta's ask and gamma's failed turn, not this one
    // The lead answers while the page is open: the page, never reloaded, says nothing that has become untrue.
    const answer = (await post("alpha", "@gamma yes, drop it."))?.json as { seq: number };
    expect(fake.rooms.get(REL)!.asks.get(asked)).toBe("answered");
    await waitFor(() => expect(document.getElementById(`seq-${answer.seq}`)).not.toBeNull());
    expect(document.getElementById(`seq-${asked}`)!.querySelector(".ask-state")).toBeNull();
    expect(document.getElementById(`seq-${asked}`)!.querySelector("[data-prompt-seq]")).toBeNull();
  });

  it("the lead's forward shows the asker and their words, counts once, and the owner's answer reaches the asker", async () => {
    const fake = world();
    const post = (seat: string, text: string, extra = {}) => fake.handle("POST", "/v1/rooms/post", JSON.stringify({ room: REL, seat, id: `${seat}-${text.length}`, text, ...extra }));
    fake.seats.get("gamma")!.wake_kind = "poll";
    await post("gamma", "@owner may I drop the old flag from the guide?");
    const asked = fake.rooms.get(REL)!.messages.filter((m) => m.author === "gamma").at(-1)!.seq;
    const fwd = await post("alpha", "The owner should decide this one.", { forward: asked });
    expect(fwd?.status ?? 200).toBe(200);
    // One question, one prompt: while its forward is open, the ask is not passed on again.
    expect((await post("alpha", "Passing it on once more.", { forward: asked }))?.status).toBe(409);
    const { net } = { net: roomsNet(fake, ROOMS_INVITES_META) };
    await openRoom();
    const fseq = (fwd?.json as { seq: number }).seq;
    const msg = document.getElementById(`seq-${fseq}`)!;
    expect(msg).toHaveTextContent(`Passes on a question from @gamma (#${asked}):`);
    expect(msg).toHaveTextContent("may I drop the old flag from the guide?");
    expect(msg).toHaveTextContent("Request to you from @alpha");
    expect(msg).toHaveTextContent("Your answer to @alpha also reaches @gamma.");
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("3 prompts waiting for your review"); // the question counts once
    // Muting the lead brings gamma's question back to the owner while its forward still waits: still one prompt for it.
    await fake.handle("POST", "/v1/rooms/owner/mute", JSON.stringify({ room: REL, seat: "alpha", on: true }));
    await waitFor(() => expect(seatRow("alpha")).toHaveAttribute("data-seat-state", "muted"));
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("3 prompts waiting for your review");
    expect(document.getElementById(`seq-${asked}`)!.querySelector("[data-prompt-seq]")).toBeNull();
    expect(document.getElementById(`seq-${asked}`)).toHaveTextContent(`Passed on to you in #${fseq}.`);
    // An answer to the lead also answers the question and wakes the seat that asked it.
    await fake.handle("POST", "/v1/rooms/owner/send", JSON.stringify({ room: REL, id: "own-1", text: "@alpha yes, drop it." }));
    expect(fake.rooms.get(REL)!.turns.some((t) => t.seat === "gamma" && t.status === "queued")).toBe(true);
    expect(net.calls.length).toBeGreaterThan(0);
  });

  it("the filter 'only messages to or from you' leaves out a question to the lead", async () => {
    const fake = world();
    fake.seats.get("gamma")!.wake_kind = "poll";
    await fake.handle("POST", "/v1/rooms/post", JSON.stringify({ room: REL, seat: "gamma", id: "g1", text: "@owner a question for the lead" }));
    roomsNet(fake, ROOMS_INVITES_META);
    renderApp(`/rooms/${REL}?only=owner`);
    await screen.findByRole("list", { name: "Messages, oldest first" });
    const asked = fake.rooms.get(REL)!.messages.filter((m) => m.author === "gamma").at(-1)!.seq;
    expect(document.getElementById(`seq-${asked}`)).toBeNull();
    expect(document.getElementById("seq-5")).not.toBeNull(); // beta's ask to the owner stays
  });

  it("the fake follows the server: a lead turn queued 20 minutes ago holds no ask, and an ask of the owner ends only by the owner", async () => {
    // The shared scenario (rooms-real) runs on the real clock, so this rule of contract 1.7 (rule 3) is held here.
    const fake = world();
    const post = async (seat: string, text: string) => (await fake.handle("POST", "/v1/rooms/post", JSON.stringify({ room: REL, seat, id: `${seat}-${text.length}`, text })))?.json as { seq: number; notes?: string[] };
    const prompts = async () => ((await fake.handle("GET", `/v1/rooms/${REL}`))?.json as { prompts?: { seq?: number }[] }).prompts?.map((p) => p.seq) ?? [];
    fake.seats.get("gamma")!.wake_kind = "poll";
    const q = (await post("gamma", "@owner may I drop the old flag?")).seq;
    expect(await prompts()).not.toContain(q); // with the lead, whose turn was just queued
    const turn = fake.rooms.get(REL)!.turns.find((t) => t.seat === "alpha" && t.status === "queued")!;
    turn.requested_at = ago(minutes(20));
    expect(await prompts()).toContain(q); // 20 minutes on, nobody started it: the owner's
    const again = await post("gamma", "@owner and the new one?");
    expect(again.notes).toContain("@alpha, the room's lead, cannot answer now, so your ask went to the owner");
    expect(await prompts()).toContain(again.seq);
    await post("alpha", "@gamma yes, drop it.");
    expect(fake.rooms.get(REL)!.asks.get(q)).toBe("open"); // the lead's mention does not end an ask of the owner
    await fake.handle("POST", "/v1/rooms/owner/send", JSON.stringify({ room: REL, id: "own-q", text: "@gamma yes." }));
    expect(fake.rooms.get(REL)!.asks.get(q)).toBe("answered");
  });

  it("muting the lead brings its open questions to the owner", async () => {
    const fake = world();
    fake.seats.get("gamma")!.wake_kind = "poll";
    await fake.handle("POST", "/v1/rooms/post", JSON.stringify({ room: REL, seat: "gamma", id: "g1", text: "@owner one more question" }));
    roomsNet(fake, ROOMS_INVITES_META);
    await openRoom();
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("2 prompts waiting for your review");
    const u = user();
    await u.click(within(seatRow("alpha")).getByRole("button", { name: /Manage/ }));
    expect(seatRow("alpha")).toHaveTextContent("Its open questions come to you.");
    await u.click(within(seatRow("alpha")).getByRole("button", { name: "Mute" }));
    await waitFor(() => expect(screen.getByTestId("prompts-words")).toHaveTextContent("3 prompts waiting for your review"));
    const asked = fake.rooms.get(REL)!.messages.filter((m) => m.author === "gamma").at(-1)!.seq;
    const msg = document.getElementById(`seq-${asked}`)!;
    expect([...msg.querySelectorAll(".tag")].map((t) => t.textContent)).toEqual(["to you"]); // the loaded copy still names the lead
    expect(msg.querySelector("[data-prompt-seq]")).not.toBeNull();
  });
});

describe("without rooms.invites the screen is as before", () => {
  it("shows no lead, no Invite, no Make lead, and seat turns stop at 10", async () => {
    const fake = world();
    await fake.handle("POST", "/v1/rooms/owner/invite", JSON.stringify({ room: REL, invites: [{ seat: "helper", machine_id: "workstation-b" }] }));
    fake.invitesOffered = false;
    roomsNet(fake, ROOMS_META);
    await openRoom();
    expect(screen.queryByTestId("room-lead")).toBeNull();
    expect(screen.queryByRole("button", { name: "Invite…" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Take the lead" })).toBeNull();
    expect(screen.queryByRole("list", { name: "Invites" })).toBeNull();
    const u = user();
    await u.click(within(seatRow("beta")).getByRole("button", { name: /Manage/ }));
    expect(within(seatRow("beta")).queryByRole("button", { name: "Make lead" })).toBeNull();
    await u.click(screen.getByRole("button", { name: /Seat turns/ }));
    expect(screen.getByRole("spinbutton", { name: "Seat turns" })).toHaveAttribute("max", "10");
  });

  it("with it, seat turns go to 30", async () => {
    roomsNet(world(), ROOMS_INVITES_META);
    await openRoom();
    await user().click(screen.getByRole("button", { name: /Seat turns/ }));
    expect(screen.getByRole("spinbutton", { name: "Seat turns" })).toHaveAttribute("max", "30");
  });
});
