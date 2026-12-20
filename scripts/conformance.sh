#!/bin/sh
# Run the ops-kit conformance suite (ADR-0007 Decision 3.3) against a freshly
# built ops-cockpit on loopback. This one script is what CI runs and what a
# developer runs locally (Linux, macOS, Git Bash on Windows).
#
#   scripts/conformance.sh
#
# What it does: builds the server (or uses $COCKPIT_BIN), starts it on a fixed
# loopback port with a fresh data directory and one token per tier, and runs
# `go test -run '^TestCockpitConformance' ./internal/cockpit/` in the ops-kit
# source at the commit this repository's go.mod pins (the module cache holds
# it, test files included: there is one pin and no second place to update).
# It always stops the server and, on failure, prints the server log and the
# suite output with every secret replaced by ***.
#
# It FAILS, never skips, when the pinned kit has no suite, when the suite did
# not run (the root test skipped, did not pass, or the URL never reached it)
# or ran fewer than MIN_CASES cases.
#
# Settings (environment, all optional):
#   COCKPIT_CONFORMANCE_KIT_DIR    an ops-kit source tree to use instead of the pinned one
#   COCKPIT_BIN                    an ops-cockpit binary to use instead of building one
#   COCKPIT_CONFORMANCE_PORT       loopback port (default 18740)
#   COCKPIT_CONFORMANCE_MIN_CASES  floor for passing cases (default 90; at the pinned kit 202 pass with approvals on, 177 off)
#   COCKPIT_CONFORMANCE_RACE       1 (default) runs the suite with -race; 0 without
#   COCKPIT_CONFORMANCE_RUN        the go test -run pattern (default: the whole suite); a narrower one
#                                  runs part of it, with a lower MIN_CASES
#   COCKPIT_CONFORMANCE_APPROVALS  1 (default) serves with --approvals and requires the suite to
#                                  run the approvals family with no skipped case; 0 serves without
#                                  it and requires the family to be skipped (not advertised)
#
# The script never turns on shell tracing and never writes a secret to a file
# outside its own private temporary directory (removed on exit).

set -eu
set +x 2>/dev/null || true

PORT=${COCKPIT_CONFORMANCE_PORT:-18740}
MIN_CASES=${COCKPIT_CONFORMANCE_MIN_CASES:-90}
RACE=${COCKPIT_CONFORMANCE_RACE:-1}
RUN=${COCKPIT_CONFORMANCE_RUN:-^TestCockpitConformance}
APPROVALS=${COCKPIT_CONFORMANCE_APPROVALS:-1}
MACHINE_ID=conformance-1
SUITE_ROOT=TestCockpitConformance

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
cd "$root"

work=$(mktemp -d 2>/dev/null || mktemp -d -t conformance)
chmod 700 "$work"
pid=""
suite_printed=0
secrets_file="$work/redact.sed"
: > "$secrets_file"

# redact copies stdin to stdout with every known secret replaced.
redact() {
  if [ -s "$secrets_file" ]; then sed -f "$secrets_file"; else cat; fi
}

fail() {
  echo "conformance: FAIL: $*" >&2
  exit 1
}

cleanup() {
  status=$?
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  if [ "$status" -ne 0 ]; then
    if [ -s "$work/server.log" ]; then
      echo "---- server log (secrets redacted) ----" >&2
      redact < "$work/server.log" >&2
    fi
    if [ -s "$work/suite.out" ] && [ "$suite_printed" != 1 ]; then
      echo "---- suite output (secrets redacted) ----" >&2
      redact < "$work/suite.out" >&2
    fi
  fi
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT INT TERM

# secret prints 64 hex characters of randomness and registers them for redaction.
secret() {
  v=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
  [ "${#v}" -eq 64 ] || fail "no randomness"
  echo "s/$v/***/g" >> "$secrets_file"
  printf '%s' "$v"
}

# --- the kit at the pinned commit -------------------------------------------
if [ -n "${COCKPIT_CONFORMANCE_KIT_DIR:-}" ]; then
  kit=$COCKPIT_CONFORMANCE_KIT_DIR
  kit_version="(directory given by COCKPIT_CONFORMANCE_KIT_DIR)"
else
  kit=$(go list -m -f '{{.Dir}}' github.com/hive-controls/ops-kit) || fail "cannot locate the pinned ops-kit module (go list -m)"
  kit_version=$(go list -m -f '{{.Version}}' github.com/hive-controls/ops-kit)
fi
[ -d "$kit/internal/cockpit" ] || fail "ops-kit $kit_version has no internal/cockpit directory"
if ! ls "$kit"/internal/cockpit/conformance*_test.go >/dev/null 2>&1 ||
   ! grep -q "^func $SUITE_ROOT(" "$kit"/internal/cockpit/conformance*_test.go 2>/dev/null; then
  fail "ops-kit $kit_version has no conformance suite (no func $SUITE_ROOT in internal/cockpit/conformance*_test.go): bump the go.mod pin to a kit commit that has it"
fi
echo "conformance: ops-kit $kit_version"

# --- the server --------------------------------------------------------------
bin=${COCKPIT_BIN:-}
if [ -z "$bin" ]; then
  bin="$work/ops-cockpit$(go env GOEXE)"
  CGO_ENABLED=0 go build -o "$bin" ./cmd/ops-cockpit || fail "building ops-cockpit"
fi

read_tok=$(secret)
admin_tok=$(secret)
login=$(secret)
data="$work/data"
mkdir -p "$data"

machine_tok=$(OPS_COCKPIT_DATA_DIR="$data" "$bin" token issue --machine-id "$MACHINE_ID" 2>"$work/issue.err") || {
  cat "$work/issue.err" >&2
  fail "issuing the machine token"
}
[ -n "$machine_tok" ] || fail "the machine token is empty"
echo "s/$machine_tok/***/g" >> "$secrets_file"

url="http://127.0.0.1:$PORT"
# The port must be free: if something already answers there (a server left
# over from an earlier run, or another program), the readiness check below
# would reach it, and the suite would run against it. curl exits 7 when
# nothing listens.
held=0
curl -s -o /dev/null --max-time 5 "$url/" 2>/dev/null || held=$?
[ "$held" -eq 7 ] || fail "port $PORT on 127.0.0.1 is already in use (curl exit $held): stop what holds it, or set COCKPIT_CONFORMANCE_PORT"
# The approvals capability needs an explicit public origin; the suite then
# also requires it to be advertised, on top of its default set.
require=""
case "$APPROVALS" in
  1)
    set -- --approvals --public-origin "$url"
    require="bus,memory,memory.search.fts,stream.typed,fleet.nodes,approvals"
    ;;
  0) set -- ;;
  *) fail "COCKPIT_CONFORMANCE_APPROVALS must be 0 or 1" ;;
esac
OPS_COCKPIT_READ_TOKEN=$read_tok OPS_COCKPIT_ADMIN_TOKEN=$admin_tok OPS_COCKPIT_LOGIN_SECRET=$login \
  "$bin" serve --data-dir "$data" --listen "127.0.0.1:$PORT" "$@" >"$work/server.log" 2>&1 &
pid=$!

i=0
until curl -fsS "$url/healthz" >/dev/null 2>&1; do
  kill -0 "$pid" 2>/dev/null || fail "the server exited at start-up (is port $PORT in use?)"
  i=$((i + 1))
  [ "$i" -le 150 ] || fail "the server did not answer on $url within 30 s"
  sleep 0.2
done
kill -0 "$pid" 2>/dev/null || fail "the server exited at start-up, and something else answers on $url"
echo "conformance: ops-cockpit serving on $url (approvals $APPROVALS)"

# --- the suite ---------------------------------------------------------------
race=""
[ "$RACE" = "1" ] && race="-race"
status=0
(
  cd "$kit"
  if [ -n "$require" ]; then OPSKIT_CONFORMANCE_REQUIRE=$require; export OPSKIT_CONFORMANCE_REQUIRE; fi
  OPSKIT_CONFORMANCE_URL=$url \
  OPSKIT_CONFORMANCE_READ_TOKEN=$read_tok \
  OPSKIT_CONFORMANCE_MACHINE_TOKEN=$machine_tok \
  OPSKIT_CONFORMANCE_MACHINE_ID=$MACHINE_ID \
  OPSKIT_CONFORMANCE_ADMIN_TOKEN=$admin_tok \
  OPSKIT_CONFORMANCE_LOGIN_SECRET=$login \
  OPSKIT_CONFORMANCE_PUBLIC_ORIGIN=$url \
  go test -count=1 $race -v -run "$RUN" ./internal/cockpit/
) >"$work/suite.out" 2>&1 || status=$?

redact < "$work/suite.out"
suite_printed=1

[ "$status" -eq 0 ] || fail "the suite failed (go test exit status $status)"

# A green exit is not enough: the suite must really have run.
grep -q -- "--- PASS: $SUITE_ROOT " "$work/suite.out" || fail "the root test $SUITE_ROOT has no pass line"
if grep -q -- "--- SKIP: $SUITE_ROOT " "$work/suite.out"; then
  fail "the root test $SUITE_ROOT was skipped: the environment did not reach the suite"
fi
cases=$(grep -c -- "--- PASS: $SUITE_ROOT/.*/" "$work/suite.out" || true)
echo "conformance: $cases cases passed (floor $MIN_CASES)"
[ "$cases" -ge "$MIN_CASES" ] || fail "only $cases cases passed, fewer than the floor of $MIN_CASES: the suite did not run in full"
fam="$SUITE_ROOT/approvals"
if [ "$APPROVALS" = 1 ]; then
  grep -q -- "--- PASS: $fam " "$work/suite.out" || fail "the approvals family did not pass"
  if grep -q -- "--- SKIP: $fam[ /]" "$work/suite.out"; then fail "an approvals case was skipped"; fi
  echo "conformance: $(grep -c -- "--- PASS: $fam/" "$work/suite.out" || true) approvals cases passed, none skipped"
else
  grep -q -- "--- SKIP: $fam " "$work/suite.out" || fail "the approvals family was not skipped on a server without --approvals"
  if grep -q -- "--- PASS: $fam[ /]" "$work/suite.out"; then fail "an approvals case ran on a server without --approvals"; fi
  echo "conformance: the approvals family was skipped (not advertised)"
fi
echo "conformance: PASS"
