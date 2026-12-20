#!/bin/sh
# Run a command with a time limit, and fail when it leaves processes behind.
# For CI; works on Linux, macOS and Git Bash on Windows.
#
#   scripts/ci-time-limit.sh SECONDS command [args...]
#   scripts/ci-time-limit.sh --list
#
# The command runs with its output unchanged. Then:
#   - if it is still running after SECONDS, the script prints every process
#     still running that could be the cause, kills the command and what it
#     started, and exits 124;
#   - if it ended in time but left processes running (a test binary, a
#     server, a test's shell script, a go command), the script names them,
#     kills them and exits 1, even when the command itself passed;
#   - otherwise it exits with the command's own status.
# --list prints the processes the script looks for, and exits 0.
#
# It kills processes it did not start (orphans of the command) only on CI
# (CI=true, as GitHub Actions sets it), where the machine runs nothing else:
# on a developer's machine it finds them by name, so it only names them.
#
# Why: a Windows CI job once sat in `go test` for over 45 minutes until it
# was cancelled, and GitHub kept no log of it. With this script a repeat
# ends at the limit, with the list of what was still running in the log.

set -u

# ours_windows is a PowerShell filter for the processes a test run starts:
# test binaries, the servers and programs tests build, the go command, and
# a shell running a test's script. The CI shell itself (bash, sh running
# this script) and PowerShell are not in it.
ours_windows='($_.Name -match "\.test\.exe$|^(go|ops-cockpit|opskit|claude|curl|compile|link|gcc|cc1|ld)\.exe$" -or ($_.Name -match "^(sh|bash)\.exe$" -and $_.CommandLine -like "*conformance.sh*"))'

windows() {
  case "$(uname -s)" in MINGW* | MSYS* | CYGWIN*) return 0 ;; esac
  return 1
}

# since is the time the command started (UTC), "" for --list; on Windows only
# processes started since then are listed.
since=""

# list prints the processes of a test run still running, one per line, with
# parent and command line. It prints nothing when there are none.
list() {
  if windows; then
    filter=$ours_windows
    [ -z "$since" ] || filter="$filter -and \$_.CreationDate -ge [datetime]'$since'"
    powershell -NoProfile -NonInteractive -Command "Get-CimInstance Win32_Process | Where-Object { $filter } | ForEach-Object { '{0,7} {1,7}  {2}' -f \$_.ProcessId, \$_.ParentProcessId, \$(if (\$_.CommandLine) { \$_.CommandLine } else { \$_.Name }) }" 2>&1 | tr -d '\r'
  else
    ps -eo pid=,ppid=,args= 2>/dev/null |
      grep -E '\.test( |$)|ops-cockpit|opskit|claude|conformance\.sh|(^|/| )go (test|build|install|list|run|vet)' |
      grep -v -E 'grep|ci-time-limit' || true
  fi
}

# kill_listed kills every process list prints, on CI only.
kill_listed() {
  [ "${CI:-}" = "true" ] || { echo "(not on CI: these processes are not killed)"; return 0; }
  if windows; then
    filter=$ours_windows
    [ -z "$since" ] || filter="$filter -and \$_.CreationDate -ge [datetime]'$since'"
    powershell -NoProfile -NonInteractive -Command "Get-CimInstance Win32_Process | Where-Object { $filter } | ForEach-Object { Stop-Process -Id \$_.ProcessId -Force -ErrorAction SilentlyContinue }" >/dev/null 2>&1
  else
    list | while read -r p _; do kill -KILL "$p" 2>/dev/null; done
  fi
}

if [ "${1:-}" = "--list" ]; then
  echo "processes of a test run still running (pid, parent, command line):"
  out=$(list)
  echo "${out:-  none}"
  exit 0
fi

case "${1:-}" in
'' | *[!0-9]*)
  echo "usage: $0 SECONDS command [args...] | $0 --list" >&2
  exit 2
  ;;
esac
limit=$1
shift
[ "$#" -gt 0 ] || { echo "usage: $0 SECONDS command [args...]" >&2; exit 2; }

since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
"$@" &
pid=$!
waited=0
while kill -0 "$pid" 2>/dev/null; do
  if [ "$waited" -ge "$limit" ]; then
    echo "::error::'$*' was still running after $limit s; these processes were running:"
    list
    if windows && [ -r "/proc/$pid/winpid" ]; then
      taskkill //F //T //PID "$(cat "/proc/$pid/winpid")" >/dev/null 2>&1
    fi
    kill -KILL "$pid" 2>/dev/null
    kill_listed
    wait "$pid" 2>/dev/null
    exit 124
  fi
  sleep 1
  waited=$((waited + 1))
done
wait "$pid"
status=$?

left=$(list)
if [ -n "$left" ]; then
  echo "::error::'$*' ended (exit status $status) but left these processes running (pid, parent, command line); they are killed now (on CI):"
  echo "$left"
  kill_listed
  exit 1
fi
exit "$status"
