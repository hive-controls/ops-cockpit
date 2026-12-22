EXEEXT  := $(shell go env GOEXE)
BINARY  := ops-cockpit$(EXEEXT)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

.PHONY: build build-go ui ui-deps ui-check e2e types types-check test test-race fmt-check tidy-check vet check check-all check-fast

# build is the real thing: build the web UI, then the Go binary with the UI
# embedded. It needs Node.js (the version in .node-version).
build: ui build-go

# build-go builds the binary with whatever web UI is already in
# internal/web/dist (none on a fresh clone, so its page says the build has no
# UI). It needs no Node.js.
build-go:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/ops-cockpit

# ui builds the web app into internal/web/dist (git-ignored) and runs the
# build-time checks (no inline style/script, no fixture data, size budget).
ui: ui-deps
	cd web && npm run build

ui-deps:
	node web/scripts/check-node.mjs
	cd web && npm ci --ignore-scripts

# ui-check is the UI's type check, lint and unit/component tests.
ui-check: ui-deps
	cd web && npm run typecheck && npm run lint && npm test

# e2e drives the real binary (built with the UI) in Chromium and WebKit: CSP,
# axe, keyboard, layout. Needs `cd web && npx playwright install chromium webkit` once.
e2e: build
	cd web && npm run e2e

# types regenerates web/src/generated/cockpitapi.ts from the pinned contract;
# types-check fails when the committed file differs (it is also a Go test).
types:
	go run ./cmd/gen-ts-types

types-check:
	go test -count=1 -run TestCommittedOutputMatchesContract ./internal/tsgen

# test and test-race use go test's cache: a package whose code, and whose
# files and environment variables its tests read, are unchanged is not run
# again. CI passes -count=1 and runs everything every time.
test:
	go test ./...

test-race:
	go test -race ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || { echo "not formatted; run: gofmt -w ."; gofmt -l .; exit 1; }

# tidy-check fails when go.mod or go.sum holds entries nothing needs.
tidy-check:
	go mod tidy -diff

vet:
	go vet ./...

# check-fast is the loop while working: no race detector, the slow tests
# skipped (-short; each says what it covers), and the UI's unit tests (it
# needs `make ui-deps` once). check is the Go gate; check-all adds the UI's
# and requires the embedded UI: run it once before pushing.
check-fast: fmt-check vet
	go test -short ./...
	cd web && npm test

check: fmt-check tidy-check vet test-race

check-all: check ui-check ui
	COCKPIT_REQUIRE_WEB_UI=1 go test ./...
