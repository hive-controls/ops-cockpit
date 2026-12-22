#!/bin/sh
# Whether CI runs the browser tests for a change. Prints "true" or "false" on
# standard output, and why on standard error.
#
#   scripts/browser-tests-needed.sh            on CI: reads EVENT, BASE and HEAD
#   scripts/browser-tests-needed.sh --stdin    the changed files, one per line, on standard input
#   scripts/browser-tests-needed.sh --matching prints the files on standard input that the rule skips (for the
#                                              test that holds no such file can reach the browser)
#
# The browser tests run against the real server, so Go server code can change
# what they see. They are skipped only for a pull request whose every changed
# file is documentation (*.md anywhere, docs/, LICENSE* at the top) or a Go test
# file (*_test.go). Anything else runs them, and so does every event that is
# not a pull request (a push to main, a run started by hand). When the changed
# files cannot be worked out, they run.

set -u

# The rule, in one place: a file that cannot change what the browser gets.
skippable() {
	case "$1" in
	*.md | docs/* | LICENSE* | *_test.go) return 0 ;;
	esac
	return 1
}

decide() {
	any=false
	while IFS= read -r f || [ -n "$f" ]; do
		[ -n "$f" ] || continue
		any=true
		if ! skippable "$f"; then
			echo "$f can change what the browser gets: run" >&2
			echo true
			return
		fi
	done
	if $any; then
		echo "every changed file is documentation or a Go test: skip" >&2
		echo false
	else
		echo "no changed file listed: run" >&2
		echo true
	fi
}

if [ "${1:-}" = "--stdin" ]; then
	decide
	exit 0
fi
if [ "${1:-}" = "--matching" ]; then
	while IFS= read -r f || [ -n "$f" ]; do
		[ -n "$f" ] && skippable "$f" && printf '%s\n' "$f"
	done
	exit 0
fi

if [ "${EVENT:-}" != "pull_request" ]; then
	echo "not a pull request (${EVENT:-no event}): run" >&2
	echo true
	exit 0
fi
# Both names of a renamed file (--no-renames): moving a file out of web/ into
# docs/ changes web/.
if mb=$(git merge-base "${BASE:-}" "${HEAD:-}" 2>/dev/null) &&
	files=$(git diff --no-renames --name-only "$mb" "$HEAD" 2>/dev/null); then
	printf '%s\n' "$files" >&2
	printf '%s\n' "$files" | decide
else
	echo "the changed files could not be worked out: run" >&2
	echo true
fi
