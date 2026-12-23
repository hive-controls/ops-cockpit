# Reference

What the server serves, what it accepts and how each part behaves. Deployment (shapes, TLS, services, backups, upgrades) is in [deployment.md](deployment.md). The trust model is in [SECURITY.md](../SECURITY.md).

The wire contract is the `cockpitapi` package of [ops-kit](https://github.com/hive-controls/ops-kit), version 1.10, at the version `go.mod` pins. This server offers all three capabilities 1.8 adds: `rooms.all`, `rooms.alias` and `rooms.discussion`. The web app has screens for all three and shows each only when `/v1/meta` lists it. It serves the `approvals` capability that 1.9 adds only when `--approvals` is on (off by default); the web app shows its Approvals screen and enrollment page only then. Its doc comments are the rules for every request and answer; this server imports its types and limits and keeps no copy. Each lane's package comment in `internal/` is the detailed specification of that lane.

## Commands

```
ops-cockpit serve      serve the HTTP API and the web app (ops-cockpit serve -h lists every flag; the variables are in the tables below)
ops-cockpit token      issue, list and revoke per-machine tokens
ops-cockpit nodes      forget a machine's stored inventory
ops-cockpit web-push   list the browsers subscribed to web push, and forget one or all ("Web push" below)
ops-cockpit backup     write a consistent copy of the database while the server runs
ops-cockpit prune      count old data by the retention ages; remove it with --yes
ops-cockpit import     check an export file of memory or bus rows; write it with --apply ("Import" below)
ops-cockpit version    print the version and the wire-contract version
```

Only `fleet` mode exists (`--mode`); `local` is refused as not implemented.

## Settings

Each setting comes from its flag, then its environment variable, then the default. `internal/config`'s package comment is the full statement.

| Flag | Environment variable | Default |
|---|---|---|
| `--listen` | `OPS_COCKPIT_LISTEN` | `127.0.0.1:8740` |
| `--data-dir` | `OPS_COCKPIT_DATA_DIR` | `<user config dir>/ops-cockpit` (`~/.config` on Linux, `~/Library/Application Support` on macOS, `%AppData%` on Windows) |
| `--mode` | `OPS_COCKPIT_MODE` | `fleet` |
| `--tls-cert`, `--tls-key` | `OPS_COCKPIT_TLS_CERT`, `OPS_COCKPIT_TLS_KEY` | none |
| `--behind-tls-proxy` | `OPS_COCKPIT_BEHIND_TLS_PROXY` | `false` |
| `--public-origin` | `OPS_COCKPIT_PUBLIC_ORIGIN` | the listen address on a loopback bind; required otherwise |
| `--session-idle-timeout` | `OPS_COCKPIT_SESSION_IDLE_TIMEOUT` | `30m` |
| `--session-max-lifetime` | `OPS_COCKPIT_SESSION_MAX_LIFETIME` | `12h` |
| `--retain-bus-days`, `--retain-memory-days`, `--retain-rooms-days` | `OPS_COCKPIT_RETAIN_BUS_DAYS`, `OPS_COCKPIT_RETAIN_MEMORY_DAYS`, `OPS_COCKPIT_RETAIN_ROOMS_DAYS` | `0` (off: kept forever); else 7 to 3650 days ([deployment.md](deployment.md#retention)) |
| `--approvals` | `OPS_COCKPIT_APPROVALS` | `false`; on, it needs `--public-origin` set explicitly ([Phone approval](#phone-approval)) |
| `--web-push` | `OPS_COCKPIT_WEB_PUSH` | `false`; on, it needs `--approvals` ([Web push](#web-push)) |
| `--web-push-contact` | `OPS_COCKPIT_WEB_PUSH_CONTACT` | the public origin; must be an `https:` URL or a `mailto:` address with `@` ([Web push](#web-push)) |

### Secrets

Every secret comes from an environment variable holding the value, or from a file named by a flag or a `_FILE` variable (one trailing line ending is removed); never from a flag value, because a command line is visible to other processes. Setting both for one secret is an error. Each secret is at least 32 bytes without whitespace, and no two may be equal. The variables are removed from the server's environment after start-up.

| Secret | Variable / file flag | If not supplied |
|---|---|---|
| Login secret (human sign-in) | `OPS_COCKPIT_LOGIN_SECRET` / `--login-secret-file` | Sign-in is off; `POST /v1/session` answers `501`. |
| Session key (signs the cookie; invite codes are derived from it) | `OPS_COCKPIT_SESSION_KEY` / `--session-key-file` | Generated once as `<data-dir>/session-key` and reused. |
| Token pepper (hashes machine tokens) | `OPS_COCKPIT_TOKEN_PEPPER` / `--token-pepper-file` | Generated once as `<data-dir>/token-pepper` and reused. |
| Read, machine, admin tokens | `OPS_COCKPIT_<TIER>_TOKEN` / `--<tier>-token-file` | That tier is absent. |

The start-up log line `"msg":"sessions"` says where each secret came from (`environment`, `file`, `generated`, `reused` or `absent`), never its value.

### Plain HTTP, TLS and proxies

A non-loopback listen address needs one of two options, or the server refuses to start:

1. **Built-in TLS:** `--tls-cert cert.pem --tls-key key.pem`, a certificate and key you supply. A new certificate needs a restart.
2. **Behind a TLS-terminating proxy or tunnel:** `--behind-tls-proxy`, when a proxy fronts the server and talks plain HTTP to it. Plain HTTP is then reachable on the listen address: restrict it to the proxy (bind to loopback, or firewall it). The server logs a warning at start-up.

A loopback bind is a loopback IP literal or the name `localhost` (for `localhost` the server refuses to start if the address it bound is not loopback). A loopback bind reached through a local tunnel or proxy still needs `--behind-tls-proxy` and `--public-origin`, or every client arrives from `127.0.0.1` and all share one sign-in rate-limit bucket. With `--behind-tls-proxy`, exactly one trusted proxy hop is assumed: the client address is the right-most `X-Forwarded-For` entry, so the proxy must append it.

A loopback-bound server answers only requests whose `Host` is a loopback address or `localhost` with the listen port, or the public origin's host (a defense against DNS rebinding); any other `Host` is `403`.

## Tiers and credentials

| Credential | Tier | What it may do |
|---|---|---|
| none | anonymous | `GET /healthz`, the web app, `GET /v1/meta` (contract version and mode only), sign-in |
| read token (one, shared) | read | every `GET` of the API, the event stream |
| machine token, per machine | machine | the read tier, plus every write a machine makes, as that machine only |
| shared machine token (`OPS_COCKPIT_MACHINE_TOKEN`) | machine | the same, but as any machine it names |
| admin token | admin | the machine tier for any machine, plus the room owner actions except daemon starts |
| signed-in browser | person | every `GET`; the room owner actions, including daemon starts, and the approval decisions (with the server's `Origin`) |

`401` means a missing or invalid credential, `403` one of too low a tier, a machine token used for another machine, or a cookie write without the server's `Origin`. Every non-2xx answer is the contract's `ErrorBody` (`{"error", "hint"}`) and never echoes a credential.

## Routes

| Route | Tier | Lane |
|---|---|---|
| `GET /healthz` | none | liveness for process supervisors |
| `GET /v1/meta` | optional | the contract handshake: anonymous callers get `contract_version` and `mode`; the read tier and a signed-in browser also get `server_version` and the capabilities |
| `POST /v1/session`, `DELETE /v1/session` | none / person | sign-in and sign-out |
| `GET /v1/fleet-events/stream` | read | server-sent wake events (a type and an id, never content); the client refetches through the routes below |
| `POST /v1/fleet/nodes` | machine | a machine pushes its inventory and doctor summary (`fleet.nodes`) |
| `GET /v1/fleet/nodes`, `GET /v1/fleet/nodes/{machine_id}` | read | the Fleet board |
| `POST /v1/bus/messages` | machine | send bus messages (`bus`) |
| `GET /v1/bus/messages` | read | list bus messages |
| `POST /v1/bus/claim`, `/complete`, `/release`, `/read` | machine | move a bus message |
| `POST /v1/memory` | machine | push a memory entry (`memory`) |
| `GET /v1/memory/search`, `GET /v1/memory/{id}` | read | search and read memory (`memory.search.fts`) |
| `POST /v1/rooms/seats/take`, `/seats/accept`, `/seats/invites`, `/read`, `/post`, `/pass`, `/brief`, `/busy`, `/pin`, `/react`, `/join`, `/leave`, `/request`, `/wait` | machine | a seat (an agent session) in rooms (`rooms`) |
| `POST /v1/rooms/relay/claim`, `/relay/done`, `/relay/started` | machine | a machine's daemon: claim and report the turns and starts of its seats |
| `GET /v1/rooms`, `/listed`, `/requests`, `/{id}`, `/{id}/messages` | read | read rooms, requests and transcripts (never moves a seat's read cursor) |
| `POST /v1/rooms/request/confirm` | machine | always `403`: a seat cannot approve its own request |
| `POST /v1/rooms/owner/{action}` | admin or person | the owner's actions (`rooms.owner`, `rooms.invites`, `set_alias` of `rooms.alias`, and `discuss` of `rooms.discussion`); an unknown action is 404 |
| `POST /v1/approvals` | machine | upload an approval request (`approvals`; only with `--approvals`) |
| `GET /v1/approvals`, `GET /v1/approvals/{id}` | read | list and read approval requests |
| `POST /v1/approvals/{id}/approve`, `/deny` | person only | a person's decision; every bearer token is `403` |
| `POST /v1/approvals/{id}/status` | machine | the request's own machine reports what it did |
| `POST /v1/approval-enrolments`, `GET /v1/approval-enrolments/{id}` | machine / read | a passkey enrollment intent, and reading it |
| `POST /v1/approval-enrolments/{id}/complete` | person only | the new passkey and its proof |
| `GET /v1/web-push/key` | read | the server's web push key (only with `--web-push`) |
| `PUT /v1/web-push/subscription`, `POST /v1/web-push/devices` | person only | store this browser's subscription; list every device |
| `POST /v1/web-push/subscription/{id}/test`, `DELETE /v1/web-push/subscription/{id}` | person only | a test push to one device; remove one device |
| `POST /v1/web-push/ack` | none | a device's delivery receipt; always `204` |
| `/` and other paths | none | the web app, when the binary was built with it; otherwise a page that says this build has no web UI |

`/v1/meta` advertises only what is served. An API path that does not exist is `404` and is never answered by the web app.

Every request body is capped at 1 MiB (`cockpitapi.MaxRequestBytes`); a route may apply a smaller cap. A write waits at most 1.5 s for the database and then answers `503` with `Retry-After`. Every API answer carries `Cache-Control: no-store`.

Event streams and the rooms' held waits share one bound: at most 512 open at once, and 16 for one per-machine token or one signed-in person. 64 of the 512 are kept for per-machine tokens and signed-in people; the holders of the shared tokens (read, shared machine, admin) share the other 448. Over the total the answer is `503`, over a caller's share `429`, both with `Retry-After: 5`.

## Sign-in and sessions

The web app posts `{"login_secret":"..."}` to `POST /v1/session` and receives an `HttpOnly; Secure; SameSite=Strict` session cookie. On an `https` origin the cookie is named `__Host-ops-cockpit-session`; on an `http` loopback origin it is `ops-cockpit-session-<port>`, so two servers on one machine keep separate sessions. The cookie is always `Secure`: Chrome and Firefox keep it on plain `http://127.0.0.1` and `http://localhost`, Safari does not, so with Safari a loopback server needs TLS.

- A session ends after 30 minutes without a request (`--session-idle-timeout`, at least 1 minute) and 12 hours after sign-in (`--session-max-lifetime`, at most 30 days, not shorter than the idle timeout). An open event stream counts as use. A new sign-in replaces the previous session.
- Changing or removing the login secret and restarting signs everyone out: the server keeps a keyed fingerprint of the secret, never the secret, and ends the sessions made under another. A changed session key ends every session and changes every open invite's code.
- A signed-in browser reads every `GET` route and may use the room owner actions. A state-changing request made with the cookie must carry exactly the public origin as `Origin`.
- `--public-origin` is the `scheme://host[:port]` browsers use. It defaults to the listen address on a loopback bind and is required for a non-loopback bind and with `--behind-tls-proxy`. It must be `https`, except for a loopback address or `localhost`.
- Sign-in is rate-limited per client address: 5 a minute (IPv6 by /64). There is no global limit, so guesses from many addresses cannot lock the operator out; the login secret is too long to guess. If the database is busy, sign-in and sign-out answer `503` with `Retry-After` after at most 1.5 s.

## Machine tokens

Each machine gets its own machine-tier token, bound to its `machine_id`. The server stores only a keyed hash. Manage them with the server binary on the server host, as the same OS user as the server, with the same data directory (and the same `OPS_COCKPIT_TOKEN_PEPPER` if you supply one):

```sh
ops-cockpit token issue --machine-id <id> --data-dir <dir>   # prints the token once, on stdout
ops-cockpit token list --data-dir <dir>                      # ids, machines, times; never a token
ops-cockpit token revoke <token-id> --data-dir <dir>
ops-cockpit token revoke --all --data-dir <dir>              # revoke every token (the lost-pepper recovery)
```

- The commands may run while the server runs. An issued or revoked token is in effect for the server's next request, and an event stream opened with a revoked token ends within one ping interval (25 s) plus the time the credential check takes (it can wait up to the database's 10 s busy timeout).
- `token issue` creates the database when the data directory has none. `token list`, `token revoke`, `nodes forget`, `backup` and `prune` open an existing database only, and fail with a message that names `--data-dir` (creating nothing) when there is none, so a mistyped directory is an error and not an empty database.
- On the machine, store each token under that machine's own secret reference (the kit's `OPSKIT_COCKPIT_INGEST_TOKEN`). "Last used" times are written about every 30 seconds.
- **A lost pepper.** A database without its pepper cannot verify any machine token. The server never generates a new pepper over a database that records one: `serve` and `token issue` then refuse and name the recovery, `ops-cockpit token revoke --all`, which revokes every machine token so that a new pepper can be adopted. Then issue new tokens. `token list` and `token revoke` need no pepper.

## Fleet board (node inventory)

A machine's daemon pushes its inventory and doctor summary with its machine token (`POST /v1/fleet/nodes`, `204` when accepted); the board and `opskit fleet nodes` read them. A machine-bound token writes only its own machine; the shared machine token and the admin token must name the machine in `inventory.machine_id`. The last push of a machine wins.

- **What is stored** is only what the contract's types carry, and every string in them has a closed shape: a version, `none` or a lower-case hex commit, a lower-case id, the contract's status and mechanism values, an RFC 3339 time, a release URL on `github.com` or `api.github.com` with token path segments. A repository or overlay name may be any text without a path separator, a control character or a format character other than U+200C and U+200D, and not `.` or `..`. A push with any other value is refused whole with `400` naming the field, so no local path or free text can be stored. The table is in `internal/nodes/validate.go`.
- **Sizes.** A push body is at most 96 KiB (`cockpitapi.NodePushMaxBodyBytes`) and the server stores at most 32 machines, so a list answer stays under the 4 MiB the kit's client reads. A push over the cap, or one whose served node would exceed it by more than the server's own fields, is `413`; a push for a 33rd machine is `409`.
- **Times.** `last_seen` is the later of the machine's latest use of its per-machine tokens and its latest push; `inventory_received_at` is the server time of the latest push. A daemon pushes when it starts, when its profile or repository list changes, and at least hourly, so an inventory up to about an hour old is normal. The server never decides "stale" or "healthy"; the board does, from these times.
- A machine that has never pushed is listed only while it holds an unrevoked token it has used.
- **Forgetting a machine.** There is no route to delete one. On the server host: `ops-cockpit nodes forget <machine_id> --data-dir <dir>`. It removes the stored inventory only; a machine that still holds an active token reappears on its next push, so revoke its token first.

## Message bus

Agents on different machines send each other addressed messages. `internal/bus`'s package comment is the reference for the state machine, the all-or-nothing batch rule and the idempotency rule the kit's outbox relies on.

- **Send** (`POST /v1/bus/messages`, machine tier): a JSON array of at most 50 messages, each body at most 64 KiB; the whole request is at most 1 MiB, so a client splits a large batch by size as well as by count. The sending machine's token must be bound to the `machine_id` its messages carry.
- **States:** `unread`, `in_progress`, `done`, `failed`. `claim`, `complete`, `release` and `read` move a message (machine tier). Any machine may claim an unread message, and complete one that nobody has claimed. A claim belongs to the machine whose per-machine token made it: while the claim is live only that machine may complete or release it, and after it has finished the message only that machine may release it (to replay it). Anyone may release a claim whose lease has passed.
- **Who sent it.** The stamped `machine_id` is the only sender field the server checks. `from_agent` and `from_project` are the sender's own words.
- **List** (`GET /v1/bus/messages`, read tier): newest arrival first, paged with the opaque `next_cursor` / `cursor`.
- With no `cockpit.machine_id` configured, or one the server would refuse, the kit sends nothing: the message waits in its local outbox.
- **Retention:** off by default. With `--retain-bus-days N` a `done` or `failed` message is deleted N days after it finished; an unread or in-progress one never is (`internal/bus/retention.go`).

## Fleet memory

Machines push curated memory entries; any machine, or a signed-in browser, searches them and reads one. `internal/memory`'s package comment is the reference.

- **Push** (`POST /v1/memory`, machine tier): a one-element array, as the kit sends it; no reply body. The first machine to push an id owns it. An identical push is a no-op, any other push from the owner replaces the entry, and a differing push from another machine is `409`. A machine-bound token writes only as its own machine.
- **Search** (`GET /v1/memory/search?q=&limit=&repo=`, read tier): the query is plain text, never search syntax; every word must match, and the uppercase words `AND`, `OR`, `NOT`, `NEAR` are dropped. An entry whose summary holds every word ranks ahead of the rest; within each group BM25 (summary weighted over body) times `(0.8 + 0.2 x recency)` orders the best 1,000 matches, so relevance decides and an old exact match is not buried. `limit` defaults to 10 and is at most 100; `repo` is an exact match of at most 256 bytes. At most four searches run at once and one caller holds at most two; a search waits up to 250 ms for a slot, then answers `503` with `Retry-After`, and is cut off after 2 s. The index is SQLite FTS5 (`unicode61`): words are whole tokens, so there is no substring or prefix matching, and unsegmented scripts (for example Japanese) match only as whole runs.
- **Read** (`GET /v1/memory/{id}`): the exact id.
- **Bounds**, counted on decoded text: body 128 KiB, narrative 16 KiB, summary 4 KiB, 32 tags of 128 B (the contract's `limits.go`); over a bound is `413`. A search hit whose narrative or body was shortened carries `"truncated": true`; the whole entry is at `GET /v1/memory/{id}`. The machine label shown is the one from the machine's latest inventory push; a label a pusher sends is stored and not served.
- **Retention:** off by default, and then entries are never deleted, so the database, its full-text index (about as large as the entries) and its backups grow with every distinct entry and every edited re-push. With `--retain-memory-days N` an entry is deleted N days after the server last stored a change to it; an identical re-push is no change (`internal/memory/retention.go`). Measured on a Windows workstation: 10,000 entries about 19 MiB; 100,000 entries about 182 MiB, with a search p50 of 53 ms and p95 of 157 ms.

## Import

`ops-cockpit import <file> [--data-dir <dir>] [--apply | --verify]` reads an export file of memory entries or bus messages into the database: for moving data from another system into the Cockpit once. The file format below is this server's own; the program that writes it reads the other system and is not part of this repository. Rooms, nodes, machine tokens and approvals are not imported.

- **Before you start.** Run `ops-cockpit backup` first. The database must exist (start the server on the data directory once). The command may run while the server runs, as the same OS user and with the same data directory.
- **Without `--apply`** nothing is written: the command reads the whole file, checks every row as the real write would (each batch is written and rolled back) and prints how many rows an import would insert, how many are stored already with the same content (unchanged) and how many it would reject, by reason. **`--apply`** writes. **`--verify`** writes nothing and compares every row of the file with the database, field by field.
- **Output** is line numbers, counts and reasons, never the content of a row. Exit status: `0` every row was inserted or unchanged (with `--verify`: every row matches), `1` a row was rejected, the file was refused, a row differs or is missing, or the import stopped; `2` usage.

### The file

JSON Lines in UTF-8, one kind of row per file. Line 1 is the header, with exactly these fields:

- `format`: `"ops-cockpit-import"`; `version`: `1`; `kind`: `"memory"` or `"bus"`;
- `count`: the number of row lines after line 1;
- `sha256`: the SHA-256 of every byte after the newline that ends line 1, in lowercase hex.

Each following line is one row: one JSON object. Every row line ends with a newline (the last one may leave it out). A key is spelled exactly as below and given at most once; a field left out is empty.

- **A memory row** has the fields of the contract's memory push entry (`cockpitapi.MemoryPushEntry`): `id`, `machine_id`, `origin_id`, `content_hash`, `summary`, `narrative`, `body`, `repo`, `top_type`, `subtype`, `action`, `tags`, `created_at`, `machine_label`, `scope`, `runtime`, `thread_id`.
- **A bus row** has the fields of a bus message (`cockpitapi.BusEnvelope`): `id`, `machine_id`, `from_project`, `to_project`, `from_session`, `from_agent`, `to_agent`, `kind`, `subject`, `body`, `created_at`, `status`, and the life-cycle fields `read_at`, `claimed_by`, `claimed_at`, `lease_until`, `completed_at`, `attempts`, `last_error`, which are accepted and not imported.

An example with two memory rows (invented):

```jsonl
{"format":"ops-cockpit-import","version":1,"kind":"memory","count":2,"sha256":"c6f2f5b57ef971e957bd62dff800d5a32ba8868ee2f3172d3ed96e1e1c43c131"}
{"id":"imp:example-0001","machine_id":"build-01","summary":"Use the staging bucket for test uploads","body":"Uploads from tests go to the staging bucket.","repo":"example-repo","subtype":"decision","tags":["uploads"],"created_at":"2025-06-01T09:30:00Z"}
{"id":"imp:example-0002","machine_id":"build-01","summary":"Pin the formatter version","narrative":"Two versions formatted the same file differently.","subtype":"lesson","created_at":"2025-06-02T14:00:00Z"}
```

### Refused and rejected

- **The whole file is refused**, and nothing is written, when line 1 is not a header of this format and version, the kind is neither `memory` nor `bus`, the count or the checksum is wrong, a line is not exactly one JSON object, a row has a field the format does not have (or one twice), or a field has the wrong JSON type.
- **One row is rejected**, counted by reason while the other rows go on, when it breaks a rule a push or a send is held to: the contract's limits (a row over one is never shortened to fit), the id rule, no NUL, a memory entry with some content, a bus message with a subject and an RFC 3339 `created_at`. Besides those: `machine_id` must be a valid machine id (no token decides it); a bus row's `status` must be `unread` or `in_progress` (a finished message is not imported); an id may appear once in a file; and a row whose id is stored with other content is a conflict.

### What is stored

- **An import never changes a stored row.** A row whose id is stored with the same content is unchanged, with other content it is rejected as a conflict, so a second run of the same file inserts nothing and changes nothing.
- **Memory** is stored as a push stores it, owned by the row's `machine_id`, with the server's digest and in the search index.
- **A bus message** arrives `unread`, not claimed and not read, whatever its row said.
- **Times.** The row's `created_at` is kept. The server's own time of the row (a memory entry's last change, a message's arrival) is the time of the import, so **retention counts an imported row from the day it was imported, not from its `created_at`**. The retention clock guard reads only those server times, so an old or a future `created_at` does not make a pass skip.
- **No wake events.** No machine is woken for an imported row; it sees it the next time it reads its inbox or searches.
- **Batches.** Rows are written in batches of at most 500 rows (and at most 2 MiB of row text), one transaction each. A batch holds the database's write lock, and a running server's writes wait for it, so the batches are sized by time: the first has 50 rows, each next one as many as took about a quarter of a second in the last, and the command pauses 150 ms after each so a waiting server write goes first. On a slow host the batches are smaller and the import takes longer. A server write waits for a batch only within its own budget (1.5 s), so on a slow disk a few of the server's writes may be answered 503 with `Retry-After` while the import runs; that answer writes nothing, a machine sends the row again after the delay, and nothing is lost. If the command stops in the middle, every batch it wrote is whole: run the same command again to finish (the rows stored already count as unchanged).
- **`--verify`** compares a memory row with every stored field of its entry, and a bus row with the fields the import stored from it (the sender's, not the life cycle, which may have moved on since). A row the import rejects never verifies.

## Rooms

[rooms-design.md](rooms-design.md) is the design and `internal/rooms`'s package comment the reference: seats, turns, the turn budget, owner actions, requests, invites and the room lead. Every holder of the read token can read every room: all machines of a fleet belong to one operator, and an unlisted room is only hidden from join requests.

## Phone approval

Contract 1.9 lets a person approve a guarded command on a phone with a passkey (ADR-0008 in ops-kit). This server carries the requests and the answers; it never checks a signature and never approves anything itself: the machine checks every answer. `internal/approvals`'s package comment is the reference.

- **Off by default.** `--approvals` (or `OPS_COCKPIT_APPROVALS=true`) turns it on. Off, `/v1/meta` does not list `approvals` and every approvals path answers `404` like an unknown route. On, the server refuses to start unless `--public-origin` is set explicitly. Passkeys work only on an `https` origin or on `localhost`.
- **Who may do what.** A machine uploads, reports status and starts an enrollment with its own per-machine token, for its own id only; the shared machine token is refused (`403`). The admin token may upload only for a machine id that has never held a per-machine token (a revoked one counts), and may not report status or enroll. Only a signed-in person, with the server's `Origin`, may approve, deny or complete an enrollment.
- **Limits.** Per machine id and uploader (machine or admin, counted apart): at most 3 pending requests (one more is `409`) and 10 in a rolling hour (one more is `429` with `Retry-After`). Per machine: one open enrollment (`409`) and 5 in a rolling hour (`429`). A request lives at most 15 minutes and an enrollment 10, from the server's own arrival time, whatever the machine's clock says.
- **Bodies.** Each approvals route caps its body at the longest valid body the contract's field limits allow plus 4 KiB (from about 4 KiB for a status to about 152 KiB for an upload; the numbers are next to each route in `internal/approvals/approvals.go`); a longer body is `413`. A body that is not valid UTF-8, or that escapes half of a surrogate pair, is `400` and nothing is stored.
- **Passkey hints (1.10).** Every upload must carry `rp_id` and `credential_ids`, the values the phone page passes to `navigator.credentials.get`. They are stored and returned as sent, the ids in the order sent, and a retry must match them. The server compares them with nothing. A request stored before 1.10 (only test data can exist) reads with `rp_id` `""` and `credential_ids` `[]`, which a 1.10 upload cannot carry.
- **Retention:** none. Requests and enrollments are never deleted.

## Web push

With web push on, the server tells the owner's browsers that a request is waiting, so a phone can show it on its lock screen. `internal/webpush`'s package comment is the reference. In the browser, the Approvals view has a Notifications panel: it turns notifications on for that device (the browser's own prompt appears only after the person taps **Turn on notifications**, never on load), says what the server knows of the device (off, failed and how, accepted but not confirmed, or arrived), sends a test, turns notifications off on that device, and lists the other devices with Remove. Signing out removes that browser's device first, if it can; a device left behind is removed with **Turn off on this device** in the Approvals view, with Remove from another device, or with `ops-cockpit web-push forget`. The service worker (`/sw.js`) writes every notification from fixed text: "Cockpit: approval waiting", "A machine asks you to approve a command. Open the Cockpit to read it. Expires at 14:32." and, on a line of its own, "From machine: " and the machine id. A tap only opens the Approvals view; a notification approves nothing. The worker has no `fetch` handler and stores nothing. On an iPhone or iPad, notifications need the Cockpit added to the Home Screen (the page says so); the web app manifest is `/manifest.json`.

- **Off by default.** `--web-push` (or `OPS_COCKPIT_WEB_PUSH=true`) turns it on, and it needs `--approvals`: the server refuses to start without it. Off, every `/v1/web-push/` path answers `404` like an unknown route, the server derives no key and makes no outbound connection. On, it is the only part of the server that connects out: to the push service each browser chose, on port 443.
- **When it sends.** Once for each new request a machine uploads with its own token that is stored pending with more than 5 seconds of its life left, to every subscribed device. Never for an upload with the admin token, a retry of an upload, an answer, a machine's status report or an expiry. A new device gets one test push, unless the server has queued 10 test pushes in the last minute: then the device is still stored and answered `201`, gets no test push (it reads `present-inert`), and the log has one line. A push expires when its request does (a test after 60 seconds).
- **What it carries.** A push is encrypted for the browser (RFC 8291) and padded to one size. It carries the request id, when the request stops waiting, the machine id (at most 40 characters, and only if it passes the server's machine id rule) and a receipt, and nothing else of the request: no command, repository, folder, approval code or label. The lock screen can show the machine id.
- **What it stores.** Per device: the endpoint the browser gave, its two keys, the server key it was made with, when it was added, and the state of the last message (when it started, the push service's status, the failure kind, when it was accepted and when the device confirmed it). At most 10 devices; the 11th is `409`. A device is not tied to a sign-in. It ends when the browser removes it, `ops-cockpit web-push forget` removes it, the push service answers `404` or `410`, or the server key changes.
- **The server key** is derived from the session key, so it has no file of its own: back up and restore the session key, and a new session key means every device must turn notifications on again. At start the server removes every device made with another key.
- **Contact.** Each push names `--web-push-contact` to the push service (RFC 8292). Its default is the public origin, which a push service then learns. An `http` origin (loopback) is not a valid contact, so set one there.
- **State of a device**, in the devices list (which shows `state` and `last_failure`, not the push service's HTTP status; `ops-cockpit web-push list` and the log show that): `present-inert` (no message has worked yet, or the last one failed: `unreachable`, `refused`, `auth`, `too-large` or `rate-limited`), `armed` (the push service accepted the latest message) or `live` (the device confirmed the latest message with its receipt). Why a connection failed is in the server's log only, so the routes cannot be used to tell whether a name exists on the server's network.
- **Limits.** The subscription body is at most 4 KiB, the devices and test bodies 256 bytes, a receipt 256 bytes; a longer body is `413`. The endpoint is at most 2,048 bytes. One test push per device every 30 seconds, and 10 test pushes a minute for the whole server, new devices and the test route together, in a sliding window (`429` with `Retry-After`); approval pushes are not counted. At most 32 notices wait to be sent; one more is dropped with a warning in the log.
- **The outbound rule.** The endpoint must be an `https` URL on port 443 whose host is a DNS name, with no user info and no fragment; anything else is `400`, and the answer never repeats the endpoint. When the server connects, it refuses any address that is not public unicast (loopback, private, shared, link-local, unique-local, multicast, documentation and other reserved ranges, also inside IPv4-mapped, NAT64, 6to4 and ISATAP forms), and any address of the server's own interfaces or inside an interface's network (the log names that cause `own network`, and warns when an interface's network is wider than /8 for IPv4 or /16 for IPv6, since every push into it is refused). It follows no redirect and uses no proxy (behind an egress proxy, push does not work and devices read `unreachable`). This does not close a public address range that is routed to the server's network some other way than through one of its interfaces; an egress firewall that lets the server reach only the push services closes that.
- **Receipt.** `POST /v1/web-push/ack` needs no sign-in (a phone's session has often ended) and answers `204` whatever it decides. Only a receipt made with the server's key for the latest message to that device counts, once.

## Request log

The server writes one JSON line per request to standard error: method, path without its query string, status, size, duration, the kind of credential and the client address; never a header or a body. A relay claim (`POST /v1/rooms/relay/claim`, which every daemon sends every few seconds) that changed nothing is logged at debug level, which the server does not write: one that found nothing to do, or that only refreshed the machine's last claim time. Every web push receipt (`POST /v1/web-push/ack`, which needs no sign-in and always answers `204`) is also logged at debug level, so a flood of receipts does not show at info. A machine's first claim, a claim with a new `relay_started_at` (a daemon restart, or two daemons with one machine id), new start settings, a claim that hands out, fails or ends a turn or a start, and every error are logged at info. A request the client cancelled while it was being served (a browser that abandons it, or the server shutting down) is not an error: if its credential lookup was cut short it is answered 503, and any 5xx line for a request whose client had gone is written at debug level with `client_gone: true`.

## Web UI

The web app (React, TypeScript, Vite) lives in `web/` and is embedded in the binary with `go:embed`. Views: sign-in, the Fleet board (machines, one machine, repositories), Memory search, a read-only Bus inbox, Rooms with the owner's controls, and, when the server offers `approvals`, the Approvals screen and the passkey enrollment page. Each view shows the equivalent `opskit` command, quoted so that bash and PowerShell run exactly what it shows; in `cmd.exe` it runs nothing else, but a quoted value with spaces is split. Text written by agents and machines is shown as inert text only: never parsed as markup, with control and bidirectional characters removed, and links offered for `http(s)` only with their host shown.

The content-security policy is strict and same-origin (`script-src 'self'`, `style-src 'self'`, no inline style or script, `connect-src 'self'`, `worker-src 'self'` and `manifest-src 'self'` for the service worker and the web app manifest, no framing). Built assets under `/assets/` are content-hashed and cached for a year; `index.html` is revalidated on every load. An unknown path is answered with the app (client routes), except one that looks like a static file, which is `404`.

How the build fits together:

| Rule | How it is met |
|---|---|
| `go build ./...` and `go test ./...` work on a fresh clone with no Node.js | The UI is built into `internal/web/dist/`, embedded with `//go:embed all:dist`. A fresh clone has only the tracked placeholder `internal/web/dist/.gitkeep`, so the embed pattern is valid and Go never calls Node. |
| Built assets are never committed | `.gitignore` ignores everything in `internal/web/dist/` except `.gitkeep`; the Vite build re-creates `.gitkeep` after it empties the directory. |
| A binary built without the UI says so | `internal/web` serves `internal/web/fallback/index.html` ("This build does not include the web UI", with the command to build it) whenever `dist/` has no `index.html`. It never serves a half-built app. |
| A release always has its UI | The release build runs the UI build first and then the tests with `COCKPIT_REQUIRE_WEB_UI=1`, which fail when no UI is embedded. |
| Dependencies are few and locked | Four runtime dependencies (`web/DEPENDENCIES.md`), locked in `web/package-lock.json` and installed with `npm ci --ignore-scripts` (no dependency may run an install script). The Node version is in `.node-version`. |
| Wire types are not hand-copied | `internal/tsgen` generates `web/src/generated/cockpitapi.ts` from the pinned contract (`make types`); a Go test fails when the committed file differs. |
| The notices cover the bundle | The UI build writes `web/bundled-packages.json`, the npm packages whose code is in the bundle; `THIRD_PARTY_NOTICES` is generated from it and from the Go modules the binary links, and a Go test fails when it is out of date. |

## Conformance suite

The wire contract is checked by the conformance suite in ops-kit (`internal/cockpit/conformance*_test.go`): it drives the kit's real client against a server on loopback. This repository's CI runs it at the ops-kit version `go.mod` pins, against a freshly built server, and the same script runs it locally:

```sh
sh scripts/conformance.sh                                              # builds the server, starts it on 127.0.0.1:18740 with a fresh data directory, runs the suite
COCKPIT_CONFORMANCE_KIT_DIR=/path/to/ops-kit sh scripts/conformance.sh # against a kit checkout instead of the pin
```

The script fails, and does not skip, when the pinned kit has no suite, when the suite did not run, or when it ran fewer cases than the floor set at the top of the script. It never prints a token.

## Known gaps

- No write quota per machine. Retention covers finished bus messages, memory entries and closed rooms; the transcripts of open rooms, ended turns, room requests, approval requests and enrollments are kept forever. The web app does not show the retention state (the contract has no field for it; `ops-cockpit prune --dry-run` does). With rooms retention on, the server departs from the contract's "a closed room keeps its transcript" after the age: the room then reads as unknown (`404`).
- TLS certificate reload without a restart.
- `If-None-Match` with a list of ETags (only a single exact ETag revalidates).
- The web app has no views yet for the armoury and the architecture.
- The Approvals screen offers Approve only for a request that carries the RP ID and the machine's passkey credential ids (`rp_id` and `credential_ids`, contract 1.10). A request stored before 1.10 reads `rp_id` `""` and `credential_ids` `[]`: its card has no Approve and says so in one line; Refuse still works.
