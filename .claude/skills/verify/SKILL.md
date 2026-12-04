---
name: verify
description: Run the full local verification for the current work — make check, independent review by the reviewer subagent, and failure-scenario QA for durability/watcher code — and summarize what must be fixed. User-invoked as /verify [git range].
argument-hint: "[git range, default: changes since main]"
disable-model-invocation: true
---

# /verify — check the current work

Range: `$ARGUMENTS`.
- If empty: uncommitted changes plus the commits since the merge base with `main`.
- If there is no `main`, or the merge base is `HEAD`: uncommitted changes plus the last commit.

## Steps

1. **Build and tests.** Run `make check`. If it is red, stop here and report the failure: reviewing red code wastes the reviewer's context.
2. **Commit messages.** The reviewer reads the messages of the committed part of the range (`git log --format=%B <range>`) and checks them against the `commit` skill: type, scope, summary, body length, `Refs:` for `feat`/`fix`, no attribution trailers.
3. **Code review.** Delegate to the `reviewer` subagent. Give it:
   - the exact range;
   - the spec path;
   - the REQ IDs the work claims to implement (from the `Refs:` trailers); coverage is checked against the test names in the spec, not against comments.
4. **Failure QA.** If the range touches `internal/storage`, `internal/fsutil`, `internal/watcher`, `internal/reconciler` or `internal/resolvconf`, also delegate to the `failure-qa` subagent with the same inputs.
5. **Report** to the user:
   - green/red status of steps 1–2;
   - findings grouped by severity (`blocker`, `major`, `minor`, `nit`), each with file:line and the reviewer's suggestion;
   - the `failure-qa` gap table, if it ran;
   - **your proposal**: which findings to fix now (always all blockers and majors) and which to defer, and why.

   Do not start fixing before the user has seen the report, unless the user asked for "verify and fix".
6. If findings show the same mistake recurring, propose a rule for `CLAUDE.md`. That is a separate commit: `chore(ai): ...`.
