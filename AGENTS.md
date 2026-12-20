# ops-cockpit Engineering Guide

- **What this is:** ops-cockpit, the optional control plane for machines running `ops-kit`: one Go binary (`./cmd/ops-cockpit`) serving the HTTP API and an embedded single-page app. The kit works fully without it.
- **Architecture source of truth:** ADR-0007 in the `ops-kit` repository, `docs/adr/0007-cockpit-v2-control-plane.md`, with the UI spec at `docs/north-star/cockpit-v2-ui-spec.md` and the review charter at `docs/north-star/review-charter.md`. Changes are reviewed against all three. When this repository and the ADR disagree, fix one of them in the same change. Human docs: `README.md`, `docs/reference.md` (settings, routes, limits, behaviour), `docs/deployment.md`, `docs/rooms-design.md`, `SECURITY.md` (trust model and limits): a change of behaviour updates the one place that states it.
- **Stack:** Go (version in `go.mod`), standard-library `flag` dispatch, `net/http` `ServeMux` patterns, `modernc.org/sqlite`, `go:embed` for the app. The wire contract is `github.com/hive-controls/ops-kit/cockpitapi` (contract 1.8).

## Layout

- `cmd/ops-cockpit` — subcommands; loads config, scrubs token env vars, calls `app.Run`.
- `internal/app` — composition: `wiring.go` is the ONE feature list (fixed order: session, bus, memory, nodes, rooms, stream, retention); `app.go` builds the stream and session services once, opens the store, builds the verifier chain and `feature.Deps` once, runs the server.
- `internal/feature` — the shared lines: `Deps`, `Feature`, `Publisher` (+ `NopPublisher`), `Contacts` (last authenticated contact per machine, read from `Deps.Contacts`; the sessions lane implements it), `Keys` (a key for one purpose derived from the session key, read from `Deps.Keys`; the sessions lane implements it, the rooms lane derives its invite codes from it) and `Labels` (the one source of machine labels, read from `Deps.Labels`; the nodes lane implements it as `nodes.NewLabels`, `internal/app` wires it). A lane never imports another lane: what two lanes need of each other is a line here.
- `internal/config` — the one typed config; flag > environment > default, documented in its package comment.
- `internal/auth` — the `Verifier` seam, `Chain`, tiers, principals, static tier tokens.
- `internal/httpapi` — `Router` (every route declares its tier; API 404/405; web fallback), `WriteError`/`WriteJSON`, middleware chain, and the three shared answers: `ReadJSON` (the one bounded JSON body reader: 413 / 400 in the `ErrorBody` shape), `WriteBusy` / `WriteUnavailable` (the one 503 with `Retry-After`) and `WriteDatabaseError` (the one rule of what a client is told when a lane's database work failed: busy, a spent write budget or an ended context is that 503, anything else a 500). The chain caps every body at `cockpitapi.MaxRequestBytes`, the contract's one whole-request cap; a route may apply a smaller cap, never a larger one.
- `internal/server` — core routes (`/v1/meta`, `/healthz`), feature registration, capabilities, TLS (HTTP/2), shutdown.
- `internal/store` — SQLite, per-feature forward-only migrations, owner-only permissions; `IsBusy` (the one busy-database test), `Open` (creates the database) and `OpenExisting` (never creates one: commands that only read or remove use it); `Backup` (the copy `ops-cockpit backup` writes: `VACUUM INTO` on a read-only connection of its own, no migration, no write to the database, so it needs neither the gate nor `Unguarded()`); `DB` (the handle `Open` returns: it owns the database's one first-come-first-served write gate, `Writes()`, and offers reads plus the named escape hatch `Unguarded()`; it does not embed `*sql.DB`, so `Exec` and `BeginTx` are not reachable from a lane) and `WriteTimeout`, the one budget of a write request. The gate covers one process: operator commands open a handle of their own and write on SQLite's lock.
- `internal/retention` — runs the retention rules the lanes write (`feature.Retention`: each lane's `retention.go` is the exact rule on its own tables) for the kinds the operator gave an age (`--retain-<kind>-days`, off by default): the server's hourly pass in batches through the write gate, and `ops-cockpit prune [--dry-run]`; it owns `retention_state` (the server's ages and its last pass) and serves no route.
- `internal/noticegen` — generates `THIRD_PARTY_NOTICES` from the Go modules the release targets link and `web/bundled-packages.json` (written by the UI build: the npm packages in the bundle); its test fails when the file is stale.
- `internal/web` — the embedded app: `dist/` (git-ignored build output of `web/`) or, when it has no `index.html`, the committed `fallback/` page that says the build has no UI.
- `web/` — the UI source (React, TypeScript, Vite); `web/src/generated/cockpitapi.ts` is generated from the contract by `internal/tsgen` and must not be edited.
- Lanes: `internal/session`, `internal/bus`, `internal/memory`, `internal/nodes`, `internal/rooms`, `internal/stream` all serve routes today; each package comment is its spec (`bus`: `/v1/bus/*`; `nodes`: `POST`/`GET /v1/fleet/nodes`, `GET /v1/fleet/nodes/{machine_id}`, and the operator command `ops-cockpit nodes forget <machine_id>`; `memory`: push, FTS5 search and entry read — its package comment has the write rule, the query rule and the ranking formula; `rooms`: `/v1/rooms/*` — the seat routes, the GETs, the owner actions `create`, `add_member` and `send`, the relay (`relay/claim`, `relay/done`) and `wait`, and every owner action; `rules.go` is the one place of the turn state machine and the derived states, `docs/rooms-design.md` is the design; invites, the room lead and daemon starts (`seats/accept`, `seats/invites`, `relay/started`); aliases and the owner's `@all` of contract 1.8 (`alias.go`, `owner.go`); timed discussions of contract 1.8 (`discussion.go`, migration `0003`); the lane advertises `rooms`, `rooms.owner`, `rooms.invites`, `rooms.alias`, `rooms.all` and `rooms.discussion`).

## Feature rule

**A lane edits only its own package.** It fills in `Feature()`: routes in `Register` (each with its tier), capability strings (`cockpitapi.Capability*`) in `Capabilities` in the same change that serves them, and tables in its own embedded `migrations/NNNN_name.sql`, numbered from `0001`, referencing only its own tables (prefix them with the feature name). Exceptions: the sessions lane also edits `internal/auth` and adds its settings to `internal/config`; the UI lane edits `internal/web`. Every write a lane makes while serving a request goes through `d.DB.Writes().Do` (one gate per handle, one budget `store.WriteTimeout`) and a failure is answered with `httpapi.WriteDatabaseError`; the handle has no `Exec`/`BeginTx`, and a guard test in `internal/app` fails if a lane declares its own write timeout, calls `Unguarded()` outside the listed operator and start-up paths, or opens the database file itself. Reads never use the gate. A lane reaches another lane only through `internal/feature` (`Publisher`, `Contacts`, `Labels`, `Keys`), never by importing it. Wake events go through `Deps.Publisher` with `cockpitapi.StreamEvent*` types and an id, never content. Long-lived handlers end when `Deps.BaseContext` is done. A stream does not outlive its credential: when a ping is due the handler asks `Deps.Verifier` again with `auth.WithRecheck` (a read, once per ping per connection) and ends the stream when the credential is revoked, signed out or expired; a recheck records no machine-token use but does refresh a session's last-seen time (the one statement of the session rule is the `internal/config` package comment, "Session lifetimes").

## Route kinds (package `auth`)

- `auth.Unauthenticated` — never verifies; any credential is ignored (`/healthz`, the web app).
- `auth.Optional` — verifies when present: none → anonymous; valid → principal; an invalid explicit credential → 401 (`/v1/meta`). A session cookie that is absent, expired or invalid counts as no credential.
- `auth.RequireRead` / `RequireMachine` / `RequireAdmin` — none or invalid → 401; too low → 403.

## Verifier chain rule

Each profile returns a principal, `ErrNoCredential` (none of its kind), `ErrUnrecognizedCredential` (a credential of its form it did not issue, e.g. another profile's bearer), `ErrInvalidCredential` (its own credential, invalid) or another error (500). `auth.Chain` asks profiles in order and returns the first principal; `ErrInvalidCredential` or a failure ends it; a credential only found unrecognized is invalid after every profile was asked; otherwise the request is anonymous. Static tier tokens come first; the session service's `Verifiers()` are appended.

## Invariants

1. CGo-free: `CGO_ENABLED=0 go build ./...` must pass on Linux, macOS and Windows.
2. No secret values in files: tokens arrive by environment variable (removed from the environment after start-up) or a deployer-controlled file path, never as flags, fixtures or logs. Test credentials are generated at run time.
3. No personal data: no names, emails, machine names, real hostnames (use `cockpit.example.com`), home paths or private IP addresses.
4. Vendor-neutral core: no cloud, tunnel, CDN or identity provider is required or named in code.
5. Every route declares its kind through `httpapi.Router.Handle`. `401` means missing or invalid credential, `403` insufficient tier.
6. Every non-2xx response is `cockpitapi.ErrorBody` and never echoes a credential. `/v1/` is never answered by the web app.
7. `github.com/hive-controls/ops-kit/cockpitapi` is the only import from ops-kit; use its types and constants rather than local copies. That includes the size limits (`cockpitapi/limits.go`, contract 1.3): the largest value a client may send and every conforming server must accept. A server limit below one is a defect, so a lane imports them and keeps no copy; only what the contract does not size (an id, a hash, a label) is local.
8. Honest state: `/v1/meta` advertises only what is served; report mechanisms as `absent | present-inert | armed | live`.
9. Fail closed: a non-loopback bind needs built-in TLS or `--behind-tls-proxy`. Every security refusal has a negative-control test.

## Notes for the UI lane

**Build layout.** The UI source is `web/`; `make ui` builds it into `internal/web/dist/`, which is embedded (`go:embed all:dist`) and never committed — only `dist/.gitkeep` is tracked, so a fresh clone builds with no Node.js and serves the `internal/web/fallback` page. `make build` = UI then Go. The Node version is pinned in `.node-version` only. `go test` includes the drift check for `web/src/generated/cockpitapi.ts` (run `make types` after a contract bump); `COCKPIT_REQUIRE_WEB_UI=1 go test ./...` fails when no UI is embedded (CI sets it). The build-time check (`web/scripts/check-build.mjs`) rejects inline style/script, fixture data and third-party origins in the output; test fixtures live in `web/tests` and carry the marker `cockpit-fixture`.

**Memory and Bus.** The Memory view (`/memory`, `/memory/:id`) and the read-only Bus inbox (`/bus`, `/bus/:id`) are one page each, with the open entry or message beside the list and every filter in the URL. Their text is written by agents and other machines: it is rendered only as text, through `OperatorText` (short fields) and `BodyText` (bodies: control and bidirectional characters removed, markup never parsed, fenced code in a scroll region, an Open link for `http(s)` URLs only, always showing its host). The inbox pages with the server's opaque `next_cursor` one page per click; a `bus` wake refetches the newest page and drops the older ones. Neither view has a control that writes. The browser tests for them (`web/e2e/memory-bus.spec.ts`) run against a fourth, seeded server: the test issues a machine token with `ops-cockpit token issue` and seeds memory, bus and a node through the real API.

**Rooms.** The chatrooms view (`/rooms`, `/rooms/:id`; `web/src/views/RoomsView.tsx` and `web/src/rooms/`) shows only what the server advertises: the view needs `rooms`, every owner control needs `rooms.owner`, and each absence is said in words. Its state is in the address (`?only=owner&turns=hide&seat=…&seats=1`). It reads with four `GET` routes and nothing else (rooms, one room, its messages, requests), so a person looking at a room moves no seat's cursor; a test holds the page to that. The transcript lives in the query cache (`api/rooms.ts`): the newest 50 messages, older pages on request with `before_seq`, newer ones with `since_seq` on a `rooms` wake; the reader's place is kept while pages are added above it. Agent text goes through `BodyText` (with `annotate` for `#12` and `@handle` marks, which only wrap text matched by a fixed pattern) and `OperatorText`. A seat or room state the server did not send reads "State not reported", never idle. The owner actions are `ownerActions` in `api/rooms.ts`, one function and one `parity.json` row each; a control is never optimistic: it says Pending until the rooms queries have refetched, and a refusal is shown in words next to it. `src/rooms/mentions.ts` is the one port of the server's mention rule (`internal/rooms/rules.go`), tested with the cases in `internal/rooms/testdata/mentions.json`, which the Go test runs too. `tests/fakeRooms.ts` is a fake rooms server (derived states, prompts, the budget, idempotent send) that the unit tests (`src/views/RoomsView.test.tsx`) and the browser tests (`e2e/rooms.spec.ts`, which also writes screenshots when `COCKPIT_SCREENSHOT_DIR` is set) run against: `e2e/rooms-real.spec.ts` runs the page against the real server (a normal build, over a temporary database, with nothing mocked) and runs `tests/roomsScenario.ts` against the real server and the fake: every route a screen reads, every owner action and a t3 seat's relay. It fails on any difference in status, fields or states, so a difference is a bug in the fake. `e2e/rooms-owner.spec.ts` drives every owner action in a browser against the real server, and `e2e/rooms-kit.spec.ts` does it with the kit's own `opskit mcp` and `opskit wait` as the agent (its wait, started after its request, ends when the owner approves it in the browser; built with `go install` at the version in `go.mod`, in a sandbox; skipped without a network). An omitted list or count on a server that reports a room's `state` and `status` means empty (`omitsWhatIsEmpty` in `rooms/model.ts`). With `rooms.invites` (contract 1.7) the view also shows the room's lead and its invites, approves a request with invites in one step (saying who leads and who starts each new agent), and offers Invite, Make lead and Take the lead; a start line's code is fetched with `show_invite` only when it is copied and is kept nowhere; without the capability the screen is as before and seat turns stop at 10 (`src/views/RoomsInvites.test.tsx`, `e2e/rooms-invites.spec.ts`). The view is a lazy route: `scripts/check-lib.mjs` budgets the initial route (what `index.html` loads, 120 KB gzip) and each other route chunk (40 KB) separately.

**Serving.** An unmatched path is the app (client routes), except a request that looks like a static file — under `/assets/` or one segment with an extension — which is 404; a deeper segment may contain a dot (a machine id such as `build.01`).

The content-security policy is strict and same-origin: `script-src 'self'`, `style-src 'self'` (no inline styles or `style=` attributes), `connect-src 'self'`, no framing. Build output replaces `internal/web/dist/`; the server serves it with content-hash ETags (`/assets/*`, which the build content-hashes, is `public, max-age=31536000, immutable`; `index.html`, `theme-init.js` and everything else `no-cache`), falls back to `index.html` for extensionless paths, and never for `/v1/`.

## Known gaps (decided, not in the current scope)

- No write quota per machine. Retention does not cover open rooms' transcripts, ended turns or room requests, and the web app cannot show its state (the contract has no field for it).
- UI: Armoury, architecture, approvals; the `parity.json` check does not verify CLI verbs against `opskit help` (the kit is not available to this repository's CI).
- TLS certificate reload without restart.
- `If-None-Match` with a list of ETags (only a single exact ETag revalidates).
- Per-feature config files (only the sessions lane adds settings, in `internal/config`).

## Verification

Run `make check` (`gofmt` and `go mod tidy -diff` checks, `go vet ./...` and `go test -race -count=1 ./...`) before committing, and `make check-all` (adds the UI's checks and build, and the Go tests against it) when the UI or a dependency changed. Releases are built by `.goreleaser.yaml` (UI first; the tests then require it) on a `v*` tag.

<!-- opskit:begin -->
# Evidence and Investigation

- **Read before editing:** Inspect target files, callers, and adjacent tests before modifying code or claiming how a system behaves. Never assert unseen behavior from memory.
- **No fix-on-fix stacking:** If a fix fails verification once, stop patching symptoms. Re-trace the execution path from its entry point to locate the root cause. Never exceed 3 fix-verify cycles without escalating or resetting approach.
- **Prove every fix:** Verify changes with tests or reproducible checks that fail without the fix and pass with it. Report only directly observed results and exact scope.
- **Label certainty explicitly:** Separate `VERIFIED` facts (observed in tool output or read files) from `ASSUMED` or `UNVERIFIED` claims. Never present inferences as verified.
- **Push back with evidence:** When a premise, constraint, or proposed design conflicts with observed code or runtime behavior, object with concrete file/line or command evidence rather than silently complying.
- **Greenfield vs. precedent:** On non-trivial architecture, evaluate the clean greenfield design against local repo precedent before choosing; justify deviations explicitly.

# Scope and Communication

- **Surgical edits only:** Change only what the task requires. Do not refactor unrelated code, alter existing comments/docstrings, or add unrequested abstractions.
- **Clarify before irreversible action:** When requirements are ambiguous, destructive, or have multiple incompatible interpretations, ask concise clarifying questions before executing.
- **Inventory before proposing:** Search and list existing modules, schemas, CLI commands, and helpers before proposing new files or interfaces so capabilities are reused rather than duplicated.
- **Keep replies tight:** Write large artifacts, logs, or analysis dumps (>50 lines) to an appropriate file and return a concise summary with file links and exact outcomes.
- **Independent engineering judgment:** Treat review agents and sub-agents as independent perspectives, never mandates or blocker-only checklists. Evaluate every finding—blockers, simplifications, and test gaps—against architectural cleanliness and extensibility; adopt high-leverage improvements for future savings, skip speculative churn with rationale, and report all findings transparently.
- **Milestone check-ins:** On multi-module or cross-cutting changes, report verified progress and open risks at natural module boundaries rather than running open-endedly without alignment.

# Safety Boundaries

- **Protected branches & history:** Never commit or push directly to protected branches (`main`, `master`, or repo-configured protected branches), never force-push without `--force-with-lease`, and never rewrite shared history.
- **Preserve user work:** Never discard, reset, or overwrite uncommitted user changes or untracked files without explicit confirmation.
- **Zero secret or PII leaks:** Never commit credentials, private keys, personal emails, personal home paths, or private/CGNAT IPv4 addresses. Never write resolved plaintext secret values into harness config files on disk (store secret references such as `env.NAME` or `bws:<id>` only).
- **Repo isolation:** Never modify files in sibling repositories or outside the authorized workspace without explicit instruction.
- **Defer gate syntax to hooks:** Do not memorize or pre-announce gate override syntax; let mechanical git-gates and policy hooks emit their exact error and override instructions only when triggered.

# Memory and Context

- **Session orientation:** At session start when no SessionStart hook has injected context, establish repository orientation immediately using `opskit` context tools (or `/orient`) before planning edits.
- **Record durable knowledge:** Persist cross-session architecture decisions, non-obvious invariants, and verified dead-ends via memory tools with clear provenance and scope rather than leaving them ephemeral in chat.
- **Human-confirmed promotion:** Never silently mutate canonical documentation with session conclusions. Propose a human-confirmed `/memory promote` step when an insight or decision belongs in permanent project docs.
<!-- opskit:end -->
