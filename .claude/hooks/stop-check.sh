#!/usr/bin/env bash
# Stop hook.
#
# Prevents the agent from ending a turn with red lint/tests when code-relevant
# files are changed in the working tree. Exit 2 keeps the conversation going
# and shows stderr to Claude.
#
# - Runs at most once per stop: if Claude is already continuing because of this
#   hook (stop_hook_active=true), let it stop. The agent may then explain to the
#   user why the tree is red (e.g. it needs a decision).
# - Skips when there is no Makefile yet (bootstrap) or nothing relevant changed.
# - Tools come from PATH; when they are missing and docker is available, the
#   same check runs in the toolchain image (make docker-check-fast).

set -uo pipefail

command -v jq >/dev/null 2>&1 || exit 0
input=$(cat)

if [[ "$(jq -r '.stop_hook_active // false' <<<"$input")" == "true" ]]; then
	exit 0
fi

cd "${CLAUDE_PROJECT_DIR:-.}" || exit 0
[[ -f Makefile ]] || exit 0
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit 0

changed=$(git status --porcelain --untracked-files=all -- \
	'*.go' '*.proto' go.mod go.sum Makefile .golangci.yml .mockery.yml 2>/dev/null)
[[ -n "$changed" ]] || exit 0

cmd=(make check-fast)
if ! make check-deps >/dev/null 2>&1 && command -v docker >/dev/null 2>&1; then
	cmd=(make docker-check-fast)
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT

if ! "${cmd[@]}" >"$log" 2>&1; then
	{
		echo "Stop hook: '${cmd[*]}' is red. Fix it before finishing the turn,"
		echo "or tell the user explicitly why it is expected to be red right now."
		echo "--- last 60 lines ---"
		tail -n 60 "$log"
	} >&2
	exit 2
fi
exit 0
