---
name: commit
description: Use whenever you are about to create a git commit in this repository. Covers splitting changes into logical commits, verifying each one, and writing the message in the project's Conventional Commits format with spec references instead of ticket IDs.
---

# Commit

Every commit in this repo is **one logical change**, passes `make check` on its own, and has a **short** message in the format below: a header, optionally one or two sentences, and trailers.

There is no issue tracker. Two things take the place of a ticket ID:
- the **scope** says where the change is;
- the **`Refs:` trailer** links the commit to the requirements (`REQ-N`) of a spec in `docs/specs/`.

`git log --grep 'REQ-5'` must find every commit that implements REQ-5.

## Procedure

1. **Inspect.** Run `git status`, `git diff`, `git diff --staged`.
2. **Split.** If the diff contains unrelated changes (a feature plus a drive-by refactor, code plus an unrelated doc fix), make several commits.
   These always go **into the same commit**:
   - a `.proto` change and the regenerated `gen/` code;
   - an interface change and its regenerated mocks;
   - code and the tests for it;
   - a new scope and its addition to the scope table in this file.
3. **Stage explicitly.** Use `git add <paths>` or `git add -p`. Never use `git add -A` / `git add .` without reading `git status` first.
   Never stage `.claude/settings.local.json`, `.local/`, `bin/`, `coverage.txt`, `coverage.html`.
4. **Verify the staged state, not the working tree.** If unstaged or untracked changes remain that are not part of this commit:
   ```bash
   git stash push --keep-index --include-untracked -m pre-commit-check
   make check
   git stash pop
   ```
   If nothing else is left in the working tree, plain `make check` is enough. A red check means: fix it, do not commit. Never use `--no-verify`.
5. **Write the message** (format below) and commit via heredoc, so that formatting is preserved:
   ```bash
   git commit -F - <<'EOF'
   feat(storage): restore state from backup disk on startup

   The valid copy with the highest generation wins, so the state survives
   loss of the system disk.

   Refs: spec-0001 REQ-5
   EOF
   ```
6. **Self-check:** run `git log -1 --stat` and re-read the message against the format below.

Never do any of these:
- `git push`;
- rewrite history the user has already seen (`--amend`, `rebase`) without being asked;
- commit WIP;
- commit with `--no-verify`.

## Message format (Conventional Commits 1.0)

```
<type>(<scope>)[!]: <summary>

<body>

<trailers>
```

### type

| type | when |
|---|---|
| `feat` | new behaviour visible to a user of the service: API, CLI, service behaviour, config options |
| `fix` | a bug fix |
| `refactor` | a code change with no behaviour change |
| `perf` | a performance improvement |
| `test` | tests only |
| `docs` | documentation, specs, proto comments only |
| `build` | Makefile, tool versions, go.mod, build scripts |
| `ci` | GitHub Actions |
| `chore` | everything else: repo housekeeping, AI infrastructure (`chore(ai)`) |
| `revert` | a revert of an earlier commit |

### scope

Required. Exactly one, from this list:

| scope | area |
|---|---|
| `api` | `api/proto`, generated code |
| `config` | config proto, loading, defaults, `configs/` |
| `storage` | `internal/storage` (state store, backup) |
| `atomicwrite` | `internal/fsutil/atomicwrite` |
| `resolvconf` | `internal/resolvconf` (parser/renderer) |
| `resolvfile` | `internal/resolvfile` (read, fingerprint and apply of resolv.conf) |
| `watcher` | `internal/watcher` |
| `reconciler` | `internal/reconciler` (drift detection and policy) |
| `service` | `internal/dns` (domain, use cases) |
| `grpc` | `internal/handlers/...` (gRPC handlers, error mapping, health) |
| `server` | `cmd/dnsmgrd/...` (cli, app wiring, gRPC server assembly), systemd unit |
| `client` | `client/` (`dnsctl`) |
| `cluster` | `internal/cluster` (two-node replication, spec 0002) |
| `build` | Makefile, `go.mod` |
| `ci` | `.github/` |
| `lint` | `.golangci.yml`, lint fixes across packages |
| `deps` | dependency bumps |
| `ai` | `CLAUDE.md`, `.claude/`, `docs/ai-process.md` |
| `spec` | `docs/specs/` |
| `docs` | other documentation |
| `repo` | repository-wide housekeeping |

If a change spans several scopes, it is probably several commits. For a cross-cutting feature, use the scope of the main entry point (`server`, `client`).

### summary

- English, imperative mood: "add", not "added" or "adds".
- Starts with a lowercase letter, no trailing period.
- The whole header line is ≤ 72 characters; aim for ~50.
- Says **what changes for the reader of the log**, not which files were touched.

### breaking changes

When the change breaks the gRPC API, the CLI interface, the config format or the on-disk state format:
- add `!` after the scope;
- add a `BREAKING CHANGE: <what breaks and how to migrate>` trailer.

### body

- **At most two short sentences**, plain prose, no bullets, no headings, no lists of files.
- Says **why** the change is needed or the one non-obvious decision. If the header already says everything, omit the body.
- Separated from the header by a blank line, wrapped at 72 columns.
- Details (alternatives, trade-offs, limitations) belong in the spec or the PR, not in the commit message.

### trailers

- `Refs: spec-NNNN REQ-N[, REQ-M ...]` — **required** for `feat` and `fix`, optional for others. One line, after the body, separated by a blank line.
  - `NNNN` is the spec number in `docs/specs/NNNN-<slug>/`.
  - A `feat`/`fix` that implements no requirement means the spec is missing one: ask the user instead of inventing a REQ.
- `BREAKING CHANGE: <one sentence>` — when `!` is used.
- **No `Co-Authored-By:` and no other attribution trailers.** The project settings turn the tool's attribution off; never add it by hand.

## Examples

Good:

```
feat(storage): restore state from backup disk on startup

The valid copy with the highest generation wins and the other copy is
rewritten, so the service survives loss of the system disk.

Refs: spec-0001 REQ-5
```

```
fix(watcher): detect resolv.conf replaced via rename

Upstream dhclient-script replaces the file with mv, which breaks a watch
on the file inode.

Refs: spec-0001 REQ-3
```

```
build(repo): scaffold project tooling
```

```
feat(api)!: return applied servers and sync status from ListServers

BREAKING CHANGE: ListServersResponse.servers is replaced by desired and applied.
Refs: spec-0001 REQ-2
```

Bad:

| Message | Why it is bad |
|---|---|
| `update` | no type, no scope, says nothing |
| `[dns] fixes` | not our format |
| `feat: Added storage and watcher and CLI.` | several changes, past tense, capitalised, trailing period, no scope |
| `fix(storage): fix bug` | does not say which bug, no `Refs` |
| `chore(repo): wip` | never commit WIP |
| a body with a bullet list of changed files | the diff already shows files; at most two sentences of *why* |
