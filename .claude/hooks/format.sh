#!/usr/bin/env bash
# PostToolUse hook for Edit|Write.
#
# Formats the file that was just written. Never blocks (PostToolUse cannot
# undo the edit anyway). If a formatter or shellcheck reports a problem, exit 2
# so the output is shown to Claude as feedback. Missing tools are skipped
# silently; full checks run in the Stop hook and in CI.

set -uo pipefail

command -v jq >/dev/null 2>&1 || exit 0

input=$(cat)
file=$(jq -r '.tool_input.file_path // empty' <<<"$input")
[[ -n "$file" && -f "$file" ]] || exit 0

root="${CLAUDE_PROJECT_DIR:-$PWD}"
out=""
rc=0

case "$file" in
*/gen/*) exit 0 ;;
*.go)
	if command -v golangci-lint >/dev/null 2>&1 && [[ -f "$root/.golangci.yml" ]]; then
		out=$(cd "$root" && golangci-lint fmt "$file" 2>&1) || rc=$?
	elif command -v gofmt >/dev/null 2>&1; then
		out=$(gofmt -l -w "$file" 2>&1) || rc=$?
	fi
	;;
*.proto)
	if command -v buf >/dev/null 2>&1; then
		out=$(cd "$root/api/proto" 2>/dev/null && buf format -w "$file" 2>&1) || rc=$?
	fi
	;;
*.sh)
	if command -v shellcheck >/dev/null 2>&1; then
		out=$(shellcheck -x "$file" 2>&1) || rc=$?
	fi
	;;
esac

if [[ $rc -ne 0 ]]; then
	printf 'format hook: problems in %s:\n%s\n' "$file" "$out" >&2
	exit 2
fi
exit 0
