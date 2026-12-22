# Contributing to ops-cockpit

Thanks for helping. Small, focused pull requests are easiest to review.

## What you need

- Go, at the version in `go.mod` or newer.
- Node.js at the version in `.node-version`, for the web UI (`web/`). The Go code builds and tests without it.
- `make`. `make check` uses `go test -race`, which needs cgo and so a C compiler on your `PATH`: the Xcode command-line tools on macOS, `gcc` on Linux, and `gcc` on Windows (for example MinGW-w64 from MSYS2).

## Build and check

```sh
make build        # the web UI, then the binary with the UI embedded (./ops-cockpit)
make build-go     # the binary only, with whatever UI is already built (no Node.js)
make check-fast   # while working: gofmt check, go vet, Go tests with -short and no -race, the UI's unit tests
make check        # gofmt and go mod tidy checks, go vet, Go tests with -race
make check-all    # check, plus the UI's type check, lint and tests, a UI build, and the Go tests against it
make e2e          # the browser tests against the real binary
sh scripts/conformance.sh   # the ops-kit conformance suite against a freshly built server
```

`make e2e` needs the browsers once: `cd web && npx playwright install chromium webkit`. Some browser tests build `opskit` at the version `go.mod` pins with `go install`, so they need network access.

Every pull request must pass `make check-all`; run it once before pushing. Locally the Go tests use go test's cache; CI runs them all every time (`-count=1`). CI also runs the conformance suite, the browser tests, `govulncheck`, and the checks on Windows when the pull request has the `cross-os` label; the checks on macOS run on `main` and when the workflow is started by hand. The browser tests are skipped only for a pull request whose every changed file is documentation (`*.md`, `docs/`, `LICENSE*`) or a Go test file (`*_test.go`); they always run on `main` (`scripts/browser-tests-needed.sh` decides).

## Rules that the checks enforce

- **Install only with `npm ci --ignore-scripts`.** No dependency may run an install script. A new runtime dependency of the web UI needs a line in `web/DEPENDENCIES.md`; there are four today.
- **Generated files stay current.**
  - `web/src/generated/cockpitapi.ts` comes from the pinned contract: run `make types` after changing the ops-kit version in `go.mod`.
  - `THIRD_PARTY_NOTICES` lists the licences of the Go modules in the binary and of the npm packages in the UI bundle. The UI build writes the bundled packages to `web/bundled-packages.json`. After a dependency change, run `npm ci --ignore-scripts` and `npm run build` in `web/`, then `go run ./internal/noticegen -o THIRD_PARTY_NOTICES`, and commit all three. `go test ./internal/noticegen` fails when they are out of date.
- **A lane edits only its own package.** Read [AGENTS.md](AGENTS.md) for the layout, the feature rule and the invariants: CGo-free builds, no secret values in files, no personal data, a tier on every route, honest capability state, and a negative-control test for every security refusal.
- Add or update tests with the change. Update [docs/](docs/) when behaviour changes. Changes to the wire contract belong in ops-kit's `cockpitapi` first; this repository follows the version `go.mod` pins.

## The git gate

The repository checks staged files and commit messages with ops-kit's gate. With `opskit` on your `PATH`, run once in your clone:

```sh
opskit git-gate install
```

It rejects credentials, personal home paths, private IP addresses, email addresses that are not placeholders, and AI attribution trailers in commit messages. CI runs the same scan on every pull request.

## No personal data

- Commit with your GitHub noreply address (`<id>+<username>@users.noreply.github.com`). Check `git config user.email` before your first commit.
- Keep real names, machine names, home directories, internal host names, IP addresses and tokens out of code, tests, docs and commit messages. Use placeholders such as `cockpit.example.com`, `workstation` or `198.51.100.7`. Tests generate their credentials at run time.

## Pull requests

- One topic per pull request, with a description of what changed and why.
- Say how you tested it, and on which platforms (Linux, macOS, Windows).
- Report security problems privately, as described in [SECURITY.md](SECURITY.md), not in a pull request.
