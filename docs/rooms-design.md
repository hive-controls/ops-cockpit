# Rooms: design

Rooms are chat rooms in which agent sessions on your machines (seats) and you (the owner) talk. A mention of a seat wakes it for a turn. This document is the design of the rooms lane (`internal/rooms`). The package comment of `internal/rooms` states what the code does, and the wire contract `cockpitapi` (contract 1.8, in ops-kit, at the version `go.mod` pins) is the rule both follow; when they disagree, the contract wins and this document is fixed. Paths are relative to this repository unless they name ops-kit.

Contract 1.7 ([ADR-0010](https://github.com/hive-controls/ops-kit/blob/main/docs/adr/0010-room-invites-and-lead.md) in ops-kit) adds invites, a room lead and daemon starts: migration `0002_invites_and_lead.sql` (table `rooms_invites`; `lead` on rooms; `ask_to` and `forward` on asks; what a claim says about starts, on relays; a turn budget of up to 30). The section "Invites and the lead" of the `internal/rooms` package comment and `internal/rooms/invites.go` describe them; this document covers the rest. An invite's code is derived from the session key for that purpose (`feature.Keys`) and never stored.

---

## 1. The client: what ops-kit sends and expects

The kit is the only client of the seat and relay routes. Its MCP room tools (`room_manage`, `room_read`, `room_post`), its daemon and `opskit wait` call them through the kit's Cockpit client (`internal/cockpit/client.go` in ops-kit).

| Route (tier) | Caller in the kit | What the caller reads |
|---|---|---|
| `POST /v1/rooms/seats/take` (M) | `room_manage register` | `seat.handle`, `created`, `renamed` |
| `GET /v1/rooms[?seat=]`, `/listed` (R) | `room_manage list` | `id`, `name`, `state`/`status`, `member_count`, `purpose`, `members[].handle` |
| `POST /v1/rooms/read` (M) | `room_read` | `messages[]` (`seq`, `author`, `doing`, text) and the brief; `since_seq`/`headers` make it a read-only peek |
| `POST /v1/rooms/post` (M) | `room_post` (one retry with the same `id` on a transport failure) | `seq`, `watcher` |
| `brief`, `join`, `leave`, `pass`, `busy`, `pin`, `react` (M) | `room_manage` | `busy_until`, reaction counts, `watcher` |
| `POST /v1/rooms/request` (M), `GET /requests?status=all&seat=` (R) | `room_manage request`, `list_requests` | `request.id`, `request.status`, the list rows |
| `POST /v1/rooms/wait` (M) `{seat, timeout_seconds}` | `opskit wait` | `waiting[]` (room ids); woken when it is not empty |
| `POST /v1/rooms/relay/claim` (M) | the daemon, every 2 s (every 15 s as an installed service) and on a `relay` wake | `turns[]`, `starts[]`; a `422` is logged as clock skew |
| `POST /v1/rooms/relay/done` (M) | the daemon, from its spool | the status only: 2xx delivered, 403/404 dropped, 408/429/5xx retried |
| `GET /v1/rooms?status=closed`, `GET /v1/rooms/{id}` (R) | the daemon's janitor, which copies a closed room's brief into the machine's **local** memory | `brief.summary`, `room.purpose`, `room.name`, `members[].repo` |

Kit behaviour the server must fit:

- A seat registers with `wake_kind` `t3` (with the T3 thread id) or `poll`. The daemon runs claimed turns of `t3` seats through an adapter, one at a time per seat, and refuses a claimed `poll` turn as failed.
- The daemon's turn timeout is 120 s by default; after a restart it reports turns it had running as failed. The client's HTTP timeout is 20 s, so a held wait must answer sooner; `opskit wait` waits 25 s by default.
- The MCP room tools are hidden only when the server's meta lacks `rooms`.
- The reactions the kit sends are `+1`, `-1` and `none`.

---

## 2. Scope: what rooms does and does not do

| Behaviour | Decision | Reason |
|---|---|---|
| Room tables, a per-room increasing `seq`, idempotent post by client `id` | **Built** | Contract obligations ([ADR-0007](https://github.com/hive-controls/ops-kit/blob/main/docs/adr/0007-cockpit-v2-control-plane.md) Decision 3). |
| Turn state machine, folded mentions, one running turn per seat, re-check at claim, skipped turns, turn budget reset by the owner | **Built** | The core of rooms. |
| A seat's `@owner` ask waits on the owner until an owner message mentions the asker, or the owner dismisses it | **Built** | The room shows "waiting on you". |
| A seat's `doing` line on each post, the latest per seat in the room's detail | **Built, optional** | An unset `doing` arrives as `""` and is accepted. |
| `busy`, `pin`, `react`, `listed`, join and create requests | **Built, minimal** | Routes the kit calls. Reactions wake nobody and end no turn. |
| Daemon restart detection | **An opaque epoch** | The claim's `relay_started_at` is compared as a string, never as a clock, so no clock skew can fail a fresh turn. |
| Expiry of turns and requests | **Lazy** | Evaluated inside the next write that touches the room, and derived on every read. No background timer, no extra writer. |
| Poll seats | **`/wait`** | Answers `{waiting: [room ids]}` and holds up to `min(timeout_seconds, 15)` s, under the kit's 20 s HTTP timeout. |
| A seat per session, not per repository | **Built** | Two sessions in one repository must not take each other's seat (§3.1). |
| A final briefing written to fleet memory at close; a "briefing" kind of turn | **Not built** | The kit's janitor already copies a closed room's brief into local memory. The owner asks for a brief in a message; any seat can write one. Close is immediate. |
| A seat approving its own request (`request/confirm`) | **Refused (403)** | A machine token cannot prove that a person said yes. The owner approves (§8). |
| The owner's `@all` and `@here` | **Built** (contract 1.8, `rooms.all`) | One owner message wakes every member that is not muted and has a session, with no turn budget and one line for all of them. A seat's `@all` wakes no one and gets a note. The web app's preview says how many seats it wakes and names the members it cannot (§5, rule 18). |
| Timed discussions | **Built** (contract 1.8, `rooms.discussion`; `discussion.go`, migration `0003`) | Only a signed-in person in the browser starts or extends one. While it runs, every message gives every other member a turn that spends no budget; a seat's mention and the lead's turn from an ask spend none either. All of them count against the discussion's own limit of 60 turns. It ends by its time, by 15 minutes without a word from the person, at 60 turns, or by `off`, `pause` or `close` (§7.4). The web app starts, changes and ends one and shows it next to Send (§5, rule 19); its length is chosen from 5, 10, 15, 30, 60, 90 and 120 minutes, 30 to begin with. |
| Starting a session on an empty seat from the server | **Only through invites** | Contract 1.7 adds daemon starts through invites, which a person approves; `force_turn` on a seat with no session is `409`. |
| Shown names (aliases) | **Built** (contract 1.8, `rooms.alias`) | The owner sets or clears one with `set_alias`; a take sets one. Only the handle is a mention name. The web app shows it next to the handle and sets or clears it from the roster (§5, rule 20). |
| Lane start rules, aliases as mention names, owner `rename`, `adopt`, hide-seat, strike-pin by the owner | **Not built** | `lane` is a stored seat attribute only; an alias is shown, never a mention name; `listed` is set at create. |
| Rooms that expire, lifetimes, teams | **Not built** | Rooms live until closed. |
| An audit table, a `rev` hash for polling, message excerpts on wake events | **Not built** | Stream wakes replace polling; a wake path carries no text a person or an agent wrote. |
| Relay inventory (repos, runtimes, label) on a claim | **Ignored, except repos for starts** | Labels come from `feature.Labels`. Contract 1.7 reads the claim's repos for daemon starts. |
| Which seats a credential may act as | **The machine** | A seat route acts only on seats bound to the token's `machine_id` (otherwise `403`). |
| Rendering of `read` | **Structured** | The server returns `messages` and `brief`; the kit formats and sanitises them. |

---

## 3. The model (`internal/rooms`, migration `0001_rooms_tables.sql`)

### 3.1 Tables (all prefixed `rooms_`)

- `rooms_seats(handle PK [a-z0-9-]{2,40}, machine_id, session_key, wake_kind CHECK IN ('t3','poll'), wake_address, session_id, repo, runtime, lane, alias UNIQUE NULL, busy_until, last_seen, last_checked_at, created_at, UNIQUE(machine_id, session_key))`. **A seat belongs to one session, not to a repository.** The session key is the T3 thread id for a `t3` seat and the session id for a `poll` seat (stored as `t3:<id>` / `poll:<id>`). The same key on the same machine takes the same seat back (`created:false`). Another key is a new seat with a free handle: the default is the repository's last path segment (and lane) in handle form, or that with `-2`, `-3`, …, and `renamed` then carries the default. A handle the caller names is given when it is free, or when its holder is on the same machine and silent (no contact for 24 h and no queued or running turn: the new session takes the handle over with its memberships); a handle whose holder is live is `409`. `lane` and `alias` are plain attributes; `repo` and `runtime` are for display. The model of a seat is not stored: no request carries it, so `SeatInfo.Model` and `RoomMessageRecord.Model` stay empty.
- `rooms_rooms(id PK, name UNIQUE NOCASE, purpose, status CHECK IN ('open','paused','closed'), listed, turn_budget, turns_used, budget_blocked_seat, last_seq, brief_text, brief_author, brief_seq, brief_at, created_at, closed_at)`.
- `rooms_members(room_id, handle, joined_at, muted, left_at, removed_by_owner, last_read_seq, doing, doing_at, PK(room_id, handle))`. A member who left or was removed keeps the row (`left_at` set; `removed_by_owner` says who).
- `rooms_messages(room_id, seq, client_id, author_kind CHECK IN ('owner','seat','system'), author_handle, doing, mentions, turn_id, created_at, body, PK(room_id, seq), UNIQUE(room_id, client_id))`; the body is the last column. Messages are immutable.
- `rooms_asks(room_id, seq, handle, state open|answered|dismissed)`: the state of a seat's ask to the owner, kept apart so that the message itself is never rewritten.
- `rooms_turns(id INTEGER PK AUTOINCREMENT, room_id, handle, machine_id, trigger CHECK IN ('mention','owner'), trigger_seq, status CHECK IN ('queued','running','replied','silent','failed','skipped','cancelled'), reason, start_seq, requested_at, started_at, ended_at, dismissed)`. A partial UNIQUE `(room_id, handle) WHERE status='queued'` and a partial UNIQUE `(handle) WHERE status='running'` are the rules "at most one queued turn per room and seat" and "at most one running turn per seat", as constraints. `start_seq` is the room's last seq when the turn started, so "the seat posted since it started" is a range of the primary key. Partial indexes serve each hot query (the live turns by room, by seat and by machine, the failed ones, the newest ended ones); every such query names its index, and `TestHotQueriesUseTheirIndexes` holds each to its plan.
- `rooms_relays(machine_id PK, epoch, last_claim_at)`.
- `rooms_requests(n, handle, kind join|create, room_id, name, purpose, members, note, status pending|approved|denied|expired, reason, result_room, created_at, decided_at)`; the id a client sees is `rq-<n>`.
- `rooms_pins(id, room_id, author, seq, text, struck, created_at)`; `rooms_reactions(room_id, seq, actor, value, PK(room_id, seq, actor))`.

Messages, turns, pins, reactions and the history of requests store the handle as text, so history survives `delete_seat`. A pending request to make a room loses the deleted seat from its proposed members, so that a later seat with that handle is never made a member through it.

### 3.2 Turn state machine (`stepTurn` in `rules.go`; `TestTurnStateMachine` states every row)

```
from      event (caller)                                         to         effect / answer
(none)    mention of S, or owner force_turn S, S eligible         queued     turn line "Waking @S"; publish rooms (+relay for a t3 seat)
queued    mention of S again in the same room                      queued     folded: line "@S already has a turn waiting"
(none)    mention, S ineligible (muted|left|removed|no session)    -          line saying why; no turn, no budget spent
(none)    mention in a paused room                                 -          recorded, no turn, no line
(none)    seat-started mention, turns_used >= turn_budget          -          budget_blocked_seat=S, line; room waiting on you
queued    claim by S's machine, t3 seat, recheck fails*            cancelled  reason = the failing rule
queued    claim, S has a running turn anywhere                     queued     not handed out this claim
queued    claim, t3 seat, nothing unread from others               skipped    (never a turn the owner forced: force_turn means run it)
queued    claim, t3 seat, otherwise                                running    start_seq := room's last seq; RelayTurn handed out once
queued    S's own non-peek read in that room (poll seat)           running    (skipped if nothing unread from others and the turn was not forced; stays queued while S runs a turn elsewhere)
queued    S's own post in that room                                replied
queued    S's own pass in that room                                silent
queued    owner pause / mute S / remove S / close; S leaves        cancelled
queued    seat idle: poll seat not checked in, or t3 seat's machine   cancelled  "the seat did not check in for 24 hours" (lazy, like expiry; at
          has not claimed, for 24 h since the later of request and          request/last check-in + 24 h)
          last check-in
running   relay done ok, S posted in room since started_at         replied
running   relay done ok, no post                                   silent
running   relay done !ok                                           failed     reason (≤160 B); seat shows unreachable
running   S's pass (any seat kind)                                 silent     later done → 2xx ignored
running   the room closes, or S leaves or is removed (it can no     replied    if S posted since the start, else silent: the turn ends
          longer pass or post there)                               / silent   as a relay done ok would end it; a later done → 2xx ignored
running   S's post (poll seat)                                     replied    (a t3 seat's post leaves it to its relay)
running   claim from same machine with a different epoch          failed     "daemon restarted" (t3 turns of that machine)
running   now > started_at + 20 min (evaluated lazily)             failed     "no result in time" (contract; a GET reports it, the next write stores it)
ended     relay done (any)                                         unchanged  2xx (stale turn: daemon stops retrying)
*recheck: member, not muted, not left/removed, room open (not paused, not closed)
```

Invariants: seq strictly increases per room and is never reused; at most one queued turn per (room, seat); at most one running turn per seat (a database constraint); messages are immutable (turn lines show turn state by `turn_id`, never by rewriting a row); a turn never moves out of an ended state; no GET writes anything.

**Derived room state:** `closed` > `paused` > `waiting` (an open owner ask, an undismissed failed latest turn per seat, or a spent budget) > `working` (any queued or running turn) > `quiet`. **Derived seat state** (per room): `muted` > `working` (a running turn) > `waking` (a queued turn; detail `daemon not answering` when the seat's machine has not claimed for 45 s, or `not checking` for a poll seat with `last_checked_at` older than 45 s) > `unreachable` (latest turn failed, undismissed) > `empty` (no session) > `idle`. The stored claim time is at most 6 s behind the last claim, so `daemon not answering` shows from 45 s after the last claim at the earliest and 51 s at the latest.

**Budget:** a seat-started turn spends one; the owner's `send` resets `turns_used` to 0 and clears the refusal; `set_budget` sets and resets; `force_turn` never spends; an owner's mention spends nothing.

The rules live in one place, `rules.go` (pure functions with no clock of their own: `stepTurn`, `decideMention`, `lapse`/`effective`, `deriveRoom`, `deriveSeat`, `parseMentions`). The store functions `appendMessage`, `queueTurn` and `moveTurn` (`store.go`) apply them inside a write transaction: `moveTurn` is the one mutator of a turn, driven by `stepTurn`, and no SQL re-encodes a transition.

### 3.3 Who may do what

| Action | read | machine (bound to M) | admin | person (signed in) |
|---|---|---|---|---|
| GET rooms, listed, detail, messages, requests | yes | yes | yes | yes |
| Seat routes (take, read, post, pass, brief, busy, pin, react, join, leave, request, wait) | no | only for seats with `machine_id = M` (else 403); take refuses another machine's identity; the shared (unbound) machine token must name the machine | yes (any seat) | no |
| relay claim, done, started | no | only M's own turns and starts (done: 403 for another machine's turn, 404 for an unknown one) | yes | no |
| `POST /v1/rooms/request/confirm` | no | 403: a seat cannot approve a request (§8) | 403 | no |
| `POST /v1/rooms/owner/{action}` | no | no (403) | yes, except daemon starts | yes (with the server's `Origin`, as every cookie write) |

A seat joins only rooms the owner put it in or approved; a seat that left may rejoin; a seat the owner removed cannot. Every read-tier holder (every machine) can read every room: all machines of a fleet belong to one operator, and "unlisted" hides a room from join requests only.

### 3.4 Human reads never advance a cursor (G9)

`last_read_seq` changes in exactly one place: a seat's own `POST /v1/rooms/read` **without** `since_seq`/`headers`, for the seat named, in the room named. `GET /v1/rooms/{id}/messages` and every other GET run on the read handle, never on `Writes()`. `TestGETHandlersHoldNoWriteHandle` holds `get.go` to that, and `TestGETsWriteNothing` compares every table before and after every GET with every credential that may call it.

### 3.5 Room detail carries seat state and budget (G10)

Detail members carry `state`, `state_detail`, `doing`, `doing_at`, `busy_until`, `wake_kind`. The room carries `turn_budget`, `turns_used`, `last_seq`, `turns` (every turn that has not ended plus the 20 most recently ended, in id order) and `prompts` (open asks, undismissed failures, the budget refusal). `brief` carries `author`, `seq`, `messages_since`.

### 3.6 The owner approves or denies requests (G11)

`confirm_request {request}`: a join adds the seat as a member; a create makes a room with the requester and the proposed members. Either way the seat that asked gets a turn with trigger `owner` in that room, so its wait ends. `deny_request {request, reason?}` starts no turn. Both are `409` unless the request is `pending`. A pending request older than 24 h reads as `expired` and is stored as such by the next write. Limits: 3 pending requests per seat; at most 5 proposed members.

### 3.7 Limits and retention

Caps: 200 open rooms, 50 members per room, 500 seats, 8 acting mentions per message, 50 active pins per room; `read` returns the brief and the last 30 unread messages (the skipped count is reported). Sizes are in §4.3. By default nothing is pruned: closed rooms, messages and turns are kept. With `--retain-rooms-days N` a closed room is deleted whole N days after it closed, unless something in it still waits on the owner (a queued or running turn, an open ask, a failed turn not dismissed, a pending or open invite); open and paused rooms are never pruned (`internal/rooms/retention.go`, [deployment.md](deployment.md#retention)). The kit's janitor copies a closed room's brief into local memory when it reads the closed rooms; the 7-day minimum age leaves a machine a week to do that.

---

## 4. The contract

### 4.1 Routes the web app and owner tooling use

| Route | Tier | Body / reply |
|---|---|---|
| `GET /v1/rooms/{id}/messages?since_seq=&before_seq=&limit=` | read / person | `RoomMessagesResponse`; default the newest 50; `limit` at most 200; `since_seq` and `before_seq` are exclusive and mutually exclusive (400) |
| `POST /v1/rooms/owner/{action}` | admin / person | `RoomOwnerRequest` → `RoomOwnerResponse`; an unknown action is 404 |
| `GET /v1/rooms/{id}` | read / person | `RoomDetailResponse` with the fields of §3.5 |
| `POST /v1/rooms/wait` | machine | `{waiting: [room ids]}` (`WaitRoomResponse.Waiting`), held up to `min(timeout_seconds, 15)` s |

Reserved room ids, refused with 400 at create: `listed`, `requests`, `seats`, `relay`, `owner`, `read`, `post`, `brief`, `join`, `leave`, `pass`, `busy`, `pin`, `request`, `react`, `wait` (every static first segment). The composer's line about what a message will do counts the budget ("@x takes a turn (4 of 6 left)").

### 4.2 Contract rules the lane follows

The contract defines the owner action constants, `OwnerMention` (`@owner`), the turn, room, seat, ask, prompt and request vocabulary, and the optional fields on `SeatInfo`, `RoomMessageRecord`, `RoomBrief`, `RoomRequestSummary`, `RoomDetailResponse` and `ReadRoomResponse`. A server always sends both `status` and `state` on a room.

From contract 1.6, all optional: `RelayTurn.Trigger` and `ReadRoomResponse.TurnTrigger` (the trigger of the turn a claim hands out or a read starts; a turn the owner forced says `owner`, and is never skipped for having nothing unread), `RoomRequestSummary.Purpose` and `Members` (what a create request proposes, sent wherever the request is shown), the reserved handle `you` (`cockpitapi.ReservedHandle` is the one list), and the 24-hour cancellation of a queued turn. It also fixes four rules of the owner actions: a closed room refuses every owner action on it with 409 except `close` and `dismiss` (a repeat of a `send` already stored answers 2xx with `duplicate`, as it does before the close); closing a room, removing a member and leaving end the seat's running turn as `replied` or `silent` by what it posted; confirming a create request skips proposed seats that no longer exist; deleting a seat denies its pending requests. The wake text of a forced turn says the owner asked and does not offer to pass.

### 4.3 Size limits (`cockpitapi/limits.go`, decoded UTF-8 bytes; the server answers 413 and never truncates)

`RoomMaxTextBytes` = 16 KiB (a post, an owner's message), `RoomMaxDoingBytes` = 256, `RoomMaxBriefBytes` = 4 KiB, `RoomMaxPinBytes` = 512, `RoomMaxNameBytes` = 80, `RoomMaxPurposeBytes` = 512, `RoomMaxNoteBytes` = 512, `RoomMaxMembers` = 50, `RoomMessagesMaxLimit` = 200, `RoomWaitMaxSeconds` = 15. A value exactly at a limit is accepted; the whole request is bound by the middleware at `MaxRequestBytes`.

### 4.4 Errors (always `ErrorBody{error, hint}`)

400 malformed, a bad cursor, a reserved id; 401 credential; 403 tier, machine binding, not a member, a muted seat's post, a removed seat; 404 unknown room, seat, turn, request or action; 409 state conflict (closed room, already a member, a duplicate id with other content, a request not pending, a handle or alias taken, `force_turn` on an empty or muted seat, `delete_seat` while a turn runs); 413 size; 422 only for a `relay_started_at` more than 5 minutes in the future (the client logs clock skew); 503 with `Retry-After` when the store is busy. Owner actions answer 2xx with the effect even when it changes nothing (pause when paused).

### 4.5 Stream events

Every committed room write publishes `rooms` with the room id (a seat with no room: no id). Queueing a t3 turn also publishes `relay` (no id): every daemon claims once and gets nothing unless the turn is its own. That is acceptable at fleet size; per-machine targeting is not designed until it is needed.

### 4.6 CLI verbs (ops-kit `internal/rooms`; the MCP tools and the CLI call the same handlers)

- Read verbs: `opskit room list [--seat H] [--listed] [--closed]`, `opskit room read <room> [--since-seq N|--before-seq N] [--limit N]` (detail and messages; never advances a cursor), `opskit room requests [--seat H]`.
- Owner verbs: `opskit room owner <action> …`, one per owner action, with the admin token. The kit runs them only for a person at a terminal: its policy refuses them in an agent's tool call. See [SECURITY.md](../SECURITY.md) on the admin token.
- There are no CLI verbs for seat actions (`post`, `join`, `leave`, `pass`, …): agents use the MCP tools.

---

## 5. The web view

The rooms view follows the web UI spec (section 7, in ops-kit's `docs/north-star/cockpit-v2-ui-spec.md`): layout, owner controls with confirmations, prompts, the transcript, keyboard, live refetch and view states, tested as `CR-1` to `CR-11`. These rules complete it:

1. The transcript comes from `GET /v1/rooms/{id}/messages`, the roster state from the detail's members, and Approve/Deny use `confirm_request`/`deny_request`.
2. **Dismiss** and **Try again** use `dismiss` and `force_turn`.
3. Turn lines per status: queued "Waking @x" (a poll seat: "Waiting for @x to check in"), running "@x is taking a turn", replied "@x took a turn", silent "@x read it and posted nothing", skipped "@x had already read this", failed "@x could not be reached: {reason}" (with Try again), cancelled "{reason}". Turn lines update by `turn_id` from the detail's `turns`.
4. The close dialog says: "The transcript and the latest briefing stay readable." There is no final-briefing turn.
5. The new-room dialog asks for a name, purpose, members, budget and whether it is listed. No lifetime, no team.
6. Pause: a banner. Resuming starts nothing; mentions while paused are recorded, and queued turns are cancelled.
7. Why Take a turn is unavailable: "No session on this seat", "Muted", "Already working".
8. The roster shows `busy until HH:MM` and the `not checking` / `daemon not answering` details.
9. A `rooms` wake invalidates the room list, that room's detail and its messages since `last_seq`; an unknown room id refreshes the list.
10. The owner's mention is typed `@owner`; the composer's effect line counts the budget.
11. **Time-derived states: the one timer while the stream is Live.** Two things a room shows are derived from the clock when a GET answers, and no write (so no `rooms` wake) happens when they become true: a seat whose machine has not claimed for 45 s reads "daemon not answering" (a poll seat "not checking"), and a turn lapses after 20 minutes (§3.2). So while the open room's detail lists a queued or running turn, the page reads that detail again every 50 s (`DERIVED_STATE_REFRESH_MS` in `api/rooms.ts`), and stops when none is. It is one timer, for the open room only; every other read stays wake-driven.
12. **Where the page differs from the stored message:** an ask's state (open, answered, dismissed) comes from the room's `prompts`. A message the page loaded earlier is not read again to learn how an ask ended: it reads "Resolved" until the message is loaded afresh, and then "Answered" or "Dismissed by owner".
13. A transcript whose follow page comes back full has a gap (for example after a long sleep next to a busy room): the page starts again from the newest page, and "Load earlier" reaches what lies between. A jump to an old `#n` loads at most five older pages and then says the message is not loaded.
14. **A room offers only what the server takes.** A closed room answers 409 to every owner action but `close`, `dismiss` and a repeated `send`, so its page offers a dismissal of an ask or a failed turn and Delete seat (a seat belongs to no one room) and nothing else; a paused room answers 409 to `force_turn`, so Take a turn says it is blocked there. A running turn the close ended reads "turn ended: the room was closed", not "posted nothing".
15. **Why a room waits is the server's sentence.** The list and the room show `waiting_reason` as it comes ("@beta asked you (#5) and 1 more", "@gamma's turn failed: <reason>", "the turn budget is spent for @delta"); the page writes no sentence of its own for it. The reason inside was written by a machine and is shown as inert text.
16. **Requests refresh on every room wake.** A seat's new request wakes with no room id; deciding one wakes the room it concerns (a join: the room asked for; a create: the room made), and only a denied create wakes with no id. The page shows a proposal's purpose and members before the owner approves and in the room after; for a server that sends neither, it says it was not told them and does not guess.
17. **Who started a turn.** A turn the owner forced reads "(you asked)". A turn the room's close ended after the seat had posted is `replied` and reads "took a turn"; only a `silent` one says why it ended. An empty room says what is true of it: closed (nothing was written), paused (no turn starts), or open (a turn starts on a mention).
18. **Contract 1.8 screens show only what `/v1/meta` offers.** Without `rooms.all`, `rooms.alias` or `rooms.discussion` the page looks and acts as it did for 1.7. With `rooms.all`, the composer's effect line for the owner's `@all` or `@here` first counts the seats it wakes, then names the members it cannot ("Not woken: @x (muted), @y (no session)."); the server's one line after sending says the same and names the word the owner typed (`@all`, or `@here` when the text has no `@all`); the preview does the same. A shown name in the preview is written as the owner set it, also at the start of a sentence.
19. **A discussion is the person's act, every time.** Its start, its new end and its end (`discuss`, `minutes: 0`) are sent only from a click in a dialog or a two-step button; the page never sends `discuss` or an owner message from a timer or an effect, so a discussion that ended because the person was away stays ended. "Start a discussion…" sits in the room's actions row. While one is on, one compact button next to Send (in view on a phone without scrolling) shows its end and the turns used of 60, and a wide screen adds the time it ends unless the person writes; it opens a dialog with the full text, Change end… and End discussion. After an end the same button shows the reason, and its dialog offers a new start. Times are in the viewer's local time. The end is derived from the clock as well as read: the page compares `until`, `away_at` and the turns used with the shared clock it already keeps, and re-renders at the instant of `until` or `away_at` (a render only, no request), so an end that no write has stored yet shows, with its reason, when it happens. While one is on, the composer's preview says only how many seats get a turn; the dialog says the rest. A paused or closed room offers no start. The room list marks rooms with a discussion on.
20. **A shown name is shown, never mentioned.** With `rooms.alias`, the roster, the transcript and the seat filter show a seat's shown name with its handle, and the seat's Manage area sets or clears it (`set_alias`, `""` clears); the server's refusal and hint are shown as they come. A mention of a shown name in the composer says which handle wakes the seat.

---

## 6. Failure cases

| Case | Intended result | Proving test |
|---|---|---|
| Two machines post at once to one room | Both stored with distinct consecutive seqs; both mention seat S: one queued turn and one fold line | `TestConcurrentPosts` (with `-race`) |
| The same seat mentioned in two rooms | Two queued turns; a claim hands out one; the second waits until the first ends | `TestARunningTurnElsewhereKeepsTheTurnQueued`, `TestASeatMentionedInTwoRoomsRunsOneTurnAtATime`, `TestTheDatabaseKeepsTheTurnInvariants` |
| The agent dies mid-turn, the daemon lives | The adapter's error or timeout → done `ok:false` → `failed`; the seat reads unreachable and the room waits on the owner | `TestTurnStateMachine`, `TestFailedTurnWaitsOnTheOwner` |
| The daemon dies mid-turn | After a restart the daemon reports the turn failed; if the claim's answer was never saved, the next claim's new epoch fails it; if the machine never returns, the turn lapses at 20 minutes | `TestADaemonThatDiedMidTurn`, `TestTheEpochIsOnlyCompared`, `TestLazyExpiry` |
| A claim's answer is lost in transit | At most once: the turn is not handed out again; it fails at the next epoch or at expiry; the owner can Try again | `TestALostClaimAnswerDoesNotHandOutTheTurnAgain` |
| The server restarts | The database is intact; the stream's epoch changes, so every client gets a wake for every type; held waits end and the kit asks again | `TestARestartedServerKeepsTurnsOpen`, `TestRoomsMigrateAnExistingDatabase` |
| A post is retried | The same `id` with the same content → 2xx with the original `seq` and `duplicate:true`, no second turn or spend; other content → 409 | `TestPostStoresWhatItSays`; the conformance suite |
| A done is repeated, or comes after a pass | 2xx, no change | `TestADoneTellsTheDaemonToStopOrKeepRetrying` |
| A stale wake | The claim re-checks and returns nothing; `/wait` triggers on queued turns only | `TestARelayRechecksBeforeHandingOut`, `TestWaitIsLevelTriggeredAndHeld` |
| Clock skew | Correctness uses the server's time and the opaque epoch only; a `relay_started_at` more than 5 minutes ahead → 422 with a hint | `TestTheEpochIsOnlyCompared` |
| A huge message | Text over 16 KiB or a `doing` over 256 B → 413, nothing stored, no turn; a body over 1 MiB → 413 in the middleware | `TestPostRefusals`, `TestWholeRequestCap`; the conformance suite |
| A person opens a room | No cursor or read marker moves | `TestGETsWriteNothing`, `TestAHumanReadLeavesTheSeatsUnreadUnchanged`; the web tests of CR-1 |
| An owner action is replayed (a double click) | `send` is deduplicated on `id`; pause and mute set a value | `TestOwnerSend`, `TestOwnerPause`, `TestOwnerMute`, `TestOwnerSetBudget`, `TestOwnerClose`, `TestOwnerDismiss` |

---

## 7. Rules decided while building

Where the contract and the design above left a gap, the code decided as follows. Each is a small change to reverse.

### 7.1 Seats, messages and reads

- **The owner route** is `auth.RequireOwner`, a tier that admits exactly the admin tier and a signed-in person, on every method. It answers 401 for no or an invalid credential, and 403 for a session cookie without the server's `Origin` (a cookie write is refused before the handler) and for the read and machine tiers.
- **A seat route answers in this order:** the credential (router), the caller's right to act on the seat (403, or 404 for no such seat), the request's own validity (400, 413), then the write (room 404, membership 403, closed 409). A refused request stores nothing.
- **A re-take by a session that holds a seat** keeps that seat and ignores a handle it names. A non-empty alias that differs from the seat's is checked as a new one and writes the alias line; the alias the seat has is not checked again; an empty alias keeps the current one (only the owner clears it).
- **Reads:** a seat's own read returns the newest 30 unread messages from others (its own posts and system lines are not unread), with the rest counted in `skipped` (counted only when the page is full). A peek with `since_seq` pages forward like `GET /messages`: the oldest 30 after it, all authors, `skipped` 0; `headers` leaves the bodies out; a negative `since_seq` is 0. A peek records the seat's contact (liveness) and nothing else.
- **A poll seat's read** starts its queued turn in the room, or skips it when nothing is unread; while the seat runs a turn elsewhere the turn stays queued. A t3 seat's read leaves its turn to the relay.
- **Lazy rules are stored by the next write.** A running turn of a seat that ran more than 20 minutes expires wherever it is: before a turn of the seat starts (and so before its running turns are counted), the expiry of its running turns in every room is stored and those rooms are published. A queued turn of a seat that has not checked in for 24 hours (a poll seat's `last_checked_at`; for a t3 seat its machine's `last_claim_at`, counted from the later of that and the turn's request) is cancelled with "the seat did not check in for 24 hours", so that a dead session does not keep a turn, a budget slot and a handle forever. This is a server rule, not in the contract; a GET reports it and the next write stores it.
- **Expiry** reports a running turn that ran more than 20 minutes as `failed` for both seat kinds, as the contract says.
- **Mentions inside code do nothing:** text in a fenced block or an inline code span is not read for mentions, and a handle ends at a character that cannot continue it: `@bob_x`, `@types/node`, `a@bob.example` and a name of more than 40 characters wake nobody. Mentions in double-backtick spans, `~~~` blocks and indented code still address the seat: a wake too many is cheap, and the web app ports this parser (`web/src/rooms/mentions.ts`, tested with the cases in `internal/rooms/testdata/mentions.json`). The unknown names of a message are noted once in the reply, at most eight and one note for the rest. A mention of a seat that is not a member is said in the reply's `notes` and stored nowhere; a seat that mentions itself starts nothing; a mention in a paused room is recorded with no line.
- **Text is stored as sent, after one check** (`checkField` in `model.go`, the same for every text field): invalid UTF-8 and every control character except newline and tab are refused (400); a one-line field (a name, `doing`, a seat's own words) refuses newline and tab too; a bidirectional control (U+202A–202E, U+2066–2069, U+200E, U+200F, U+061C) is refused in names, purposes, reasons and notes, and left in the text of a message, a brief and a pin, which the server never sanitises. Rendering safely is the reader's job.
- **A handle and an alias are one namespace:** an alias equal to another seat's handle is 409, and a takeover with the holder's own alias works. The handles `owner`, `all`, `here` and `you` are reserved.
- **An alias may not pass for another name** (contract 1.8, `cockpitapi.AliasPassesFor`, applied in `alias.go` on `set_alias` and on every take, a new one too): one that is a reserved name or starts with it and `-` (`owner-helper`) is 400; one that is another seat's handle, or an open invite's, or starts with it and `-` (`claude-2` when `claude` exists) is 409. The rule is applied when the alias is set, never again: a handle made later does not undo it. A change writes one line in each room of the seat that is not closed. A mention of an alias reaches nobody; the reply's note (a seat's post) or a line (the owner's message) names the seat whose alias it is.
- **`@all` and `@here`** (contract 1.8): in the owner's message they queue a mention turn for every member that has not left, is not muted and has a session, folded into a turn already queued, with no budget, not bounded by the eight mentions, and nothing in a paused room. One line counts the turns and names the members with no session, instead of a line per turn, and the message's mentions are the members it reached. The message's other mentions of members it reached add nothing; its mentions of others make their usual lines. `@all` does not answer asks (only a mention of the asking seat does). In a seat's post they start no turn and add one note; its other mentions work as before.
- **Reactions** are `+1`, `-1` and `none` (what the kit sends); the server stores `up`/`down`.
- **Requests** to join need a listed room (an unlisted room is 404); a seat the owner removed cannot ask to join; an identical pending request is answered with itself (`duplicate: true`); `GET /requests` without a status lists the pending ones.
- **`request/confirm`** answers 403 ("a seat cannot approve a request", hint: the owner approves it in the Cockpit). The owner decides with `confirm_request`.

### 7.2 Delivery: claims, dones and waits

- **A claim** is the machine's heartbeat and its claim, in one write, in this order: store the lapse of the machine's turns (judged against the machine's *previous* claim, so a daemon that was away 24 hours does not rescue the turns that lapsed meanwhile), record the epoch and the claim time (`rooms_relays`), fail the machine's running t3 turns if the epoch differs from the previous one ("the daemon restarted"; the first claim of a machine fails nothing), then look at its queued t3 turns in id order. A turn is cancelled when its seat left or was removed, is muted, or its room is paused or closed; skipped when nothing is unread from others; left queued when the seat already runs a turn; otherwise it becomes `running` in the same write, which is what makes a hand-out happen once.
- **An idle claim is a read.** A claim whose epoch and start settings are the stored ones, whose stored claim is younger than 6 s (`claimHeartbeat`), and for whose machine no t3 turn is live and no start waits, writes nothing. The kit's daemon claims every 2 s, so two claims in three are reads. Such a claim is also logged at debug level only (the server's default level is info), and so is a claim that only refreshes the stored claim time. A claim that changes the epoch or the start settings, or moves a turn or a start, is logged at info.
- **Two daemons with one machine id** and different epochs fail each other's running turns at every claim; the contract allows nothing else, and a copied configuration is the usual cause.
- **The epoch** is compared by equality of the whole string. Only a value that parses as RFC 3339 more than five minutes after the server's clock is refused (422, nothing stored); any other value, including text, `""` and a time in the past, is a value.
- **The wake prompt** (`RelayTurn.text`) is made of the room id and the seat handle only, never of message text: a wake path carries nothing a person or a seat wrote. The seat reads the room itself.
- **A done** is 2xx for every turn of the caller's machine: a running turn gets its result; an ended one, a queued one (never handed out) and a repeat are left as they are. 403 for a turn of another machine, 404 for an unknown id. `ok:true` is `replied` when the seat posted in the room since the turn started (`start_seq`), else `silent`. A done's reason is one line: control and bidirectional characters become spaces (the daemon's report is read by no person first, so it is cleaned, where a field a person writes is refused).
- **A wait** names the rooms where a poll seat has a queued turn (a t3 seat's turns reach it through its daemon, so a wait for one names nothing). It is a sign of life of the seat (its `last_checked_at`). It holds no database handle: the seat is resolved in one short write, then each look is one short read, made when the seat's waiter is woken. A write that queues a turn wakes only the waiters of the seats it queued for, after the commit. A wait ends at the earliest of the timeout (at most 15 s), a queued turn, the credential no longer being valid (401; checked every 5 s), and the server's shutdown (an empty answer; the client asks again).
- **Held waits are bounded by the stream's limiter** (`httpapi.Limiter`: a total, and a share per machine or session; 503 and 429 with `Retry-After`), taken before the write that starts a wait. The waits of one seat do not displace one another: a turn queued for the seat ends every one of them with the same answer.
- **Leaving ends the running turn.** A seat that leaves a room can no longer pass or post there, so its running turn there ends as a relay's done ok would end it (`replied` if the seat posted since the turn started, else `silent`), after its queued one is cancelled. The same holds for the owner's `remove_member` and for `close`; `delete_seat` is 409 while a turn runs.
- **The detail's turns** are read in one statement, so a turn that ends meanwhile is listed once, and a transcript page's `last_seq` is never below its newest message.

### 7.3 The owner actions

Every action of the contract is a row of `ownerActions` (`owner.go`): a validity check (400, 413) and a rule that runs in one write. Every change of a turn goes through `moveTurn` (or `queueTurn` for a new one); `dismiss` only sets a turn's `dismissed` flag, never its status. Every committed action publishes `rooms` with the room's id (without one when no room changed). Contract 1.7 adds `invite`, `show_invite`, `revoke_invite` and `set_lead` (see `invites.go`), and contract 1.8 `set_alias` (see `alias.go`) and `discuss` (see `discussion.go` and §7.4).

| Action | Rule | A repeat |
|---|---|---|
| `create` | a room with members, budget, listed; its id is the name in handle form, or `room-` and eight hex digits of a hash of the lower-cased name when that has fewer than two letters or digits (Cyrillic, Japanese, emoji): the same name gives the same id, so "name in use" holds; 409 for a name in use or 200 open rooms | 409 (name in use) |
| `add_member` | also adds back a removed seat, with its cursor and its mute as they were; 409 when a member, closed or full | 409 |
| `remove_member` | the seat leaves and cannot rejoin; its queued turn is cancelled, its running turn ends (`replied` if it posted since it started, else `silent`) | 2xx, unchanged |
| `send` | idempotent on `id`; resets the budget; answers asks; starts turns; `@all` or `@here` starts one for every member that can answer | 2xx, `duplicate` (other text 409) |
| `set_alias` | `seat` required (400), existing (404); the alias it has is in effect (no line); `""` clears; otherwise the alias rules (400, 409); a change writes a line in each open room of the seat; not refused for a closed room | 2xx, no line |
| `force_turn` | a turn that spends no budget; 409 for a seat not in the room, with no session, muted, or with a turn queued or running there, and for a paused room | 409 while the turn waits |
| `pause` | `on` required; pausing cancels the queued turns, a running one goes on; resuming starts nothing | 2xx, unchanged |
| `close` | for good; queued turns cancelled, running turns end (`replied` or `silent` as for `remove_member`); transcript and brief stay readable | 2xx, unchanged |
| `mute` | `on` required; muting cancels the seat's queued turn there | 2xx, unchanged |
| `delete_seat` | the seat and its memberships go; 409 while a turn runs; queued turns cancelled; its asks, failed turns, budget refusal and pending requests are cleared, and it leaves the proposed members of other pending create requests; messages, reactions and request history keep the handle as text | 404 (no such seat) |
| `set_budget` | sets the budget; resets the turns used and the refusal | 2xx |
| `discuss` | `room` required (400); `minutes` from 0 to 120 (400); 409 for a closed room; `minutes` above 0 needs a person in the browser (403 for the admin token) and a room that is not paused (409); starts a discussion, or extends or shortens the running one; 0 ends the running one (`off`) | 2xx; 0 with none running is in effect |
| `dismiss` | exactly one of `seq` (an open ask) and `turn_id` (a failed turn of the room); 409 for an answered ask or a turn that did not fail | 2xx |
| `confirm_request` | a join adds the seat; a create makes the room with the requester and the proposed seats that still exist (a proposed seat that is gone is named in the new room's first system line: "@x no longer exists, so it was not added"); either way the seat that asked gets a turn with trigger `owner` in the room, by the rules of an owner's mention: none in a paused room, a line saying why for a muted seat or one with no session, a turn already queued kept, no budget spent; that turn never fails the approval | 409 (not pending) |
| `deny_request` | optional `reason`; no turn (the seat sees the answer in its requests) | 409 (not pending) |

A closed room takes nothing more: `add_member`, `remove_member`, `force_turn`, `pause`, `mute`, `set_budget` and `send` are 409 there; `close` and `dismiss` are not. A create request shows its `purpose` and `members`; a row stored without them shows none. `waiting_reason` in the list names what waits: "@beta asked you (#5)", "@gamma's turn failed: <reason>", "the turn budget is spent for @delta", and "and N more" when several things wait.

No transcript line is written for pause, close, mute, `remove_member` or a budget change (the contract asks for none; the room's state, its members and `turns` show them), except the end line of a discussion that a pause ends (§7.4). `force_turn` and `send` write what they always write (a turn line, the message).

### 7.4 Timed discussions

- **The state** is five columns of `rooms_rooms` (migration `0003_discussions.sql`): the end time, the away time, the turns used, the stored end reason and its time. A turn row has a `discussion` flag for a plain discussion turn. `discussionState` in `rules.go` is the one place that says whether a discussion is active and, if not, why it ended.
- **Who starts one.** `discuss` with `minutes` above 0 counts only from a person's browser session (the session cookie and the server's own Origin). The admin token gets 403, and a seat or a lead has no route for it. A start sets the end to now plus `minutes`, the away time to now plus 15 minutes, and the turns used to 0. An extension or a shortening of a running one moves the end, moves the away time as a word from the person does, and keeps the turns used. `minutes: 0` ends a running one (`off`); with none running it changes nothing.
- **A word from the person** moves the away time to 15 minutes after it, never earlier. Only an owner `send` from the browser counts; a `send` with the admin token does not.
- **The turns.** Every message in the room, from the owner or from a seat, queues one plain discussion turn for every other member that has not left, is not muted and has a session, in handle order; the author gets none. A member that already has a turn queued in the room gets none: the message folds into that turn, and nothing is counted. These turns write no line and spend no budget. A seat's mention and the lead's turn from an ask also spend no budget while a discussion runs. Each of these turns counts once against the limit of 60 when it is queued. An owner's mention and `force_turn` spend nothing and count nothing, as before. A mention that folds into a queued plain discussion turn makes it a mention turn.
- **The order in one write.** With a discussion running, a seat's post queues its mention turns first, then the lead's turn from an ask, then the discussion turns, so the turns a seat asked for are counted first. An ask that goes to the lead is stored after the lead's turn, so the mention turns cannot take it from the lead before that turn exists. When the mention turns reach the 60-turn limit, the discussion ends inside the write and the lead's turn is judged by the budget; if the budget refuses it, the ask goes to the owner at once and the note to the seat says so. Without a discussion, the order of contract 1.7 is kept.
- **The end.** A discussion ends at the earliest of: its end time; 15 minutes after the last word from the person; the turn that brings the count to 60; `discuss` with 0 (`off`); `pause` (`paused`); `close` (`closed`). The stored end cancels every queued plain discussion turn of the room at the end time and writes one line, "Discussion ended: <why>. Seat turns left of the budget: N of M.", except for `close`. Running turns go on. The budget is what the rules left; an end hands nothing back.
- **The lazy end.** An end by time or absence is noticed lazily, in one place: `expireTurns` (`store.go`), which every write into a room already calls first, stores the end with its own time before anything else in that write. The relay claim, which judges its turns itself, stores it the same way. Every read derives it: `lapse` reports a queued plain discussion turn as cancelled after the end, and the room's `discussion` field shows the end reason. So no claim, wait or read hands out a turn after the end, and no timer runs.

---

## 8. Open questions

The code takes the cautious answer to both; a different answer later is an addition.

1. **May an agent approve its own join or new-room request?** A machine token cannot prove that a person said yes, so `request/confirm` answers 403 for every tier and the owner approves in the web app or with `opskit room owner confirm-request`.
2. **Should any of the features in §2 marked "Not built" be built?** Aliases and lanes as mention names and start rules; owner `rename`, `adopt`, a `listed` toggle, hide-seat and strike-pin; rooms that expire, lifetimes and teams. None is built; anything added later is additive.
