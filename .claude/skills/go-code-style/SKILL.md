---
name: go-code-style
description: Use when writing, reviewing or refactoring Go code in this repository (dnsmgrd server, dnsctl client). Project-specific rules for errors, package boundaries, interfaces, concurrency, logging and naming that go beyond gofmt and golangci-lint.
---

# Go code style (dnsmgr)

Read `CLAUDE.md` first. The spec in `docs/specs/` defines behaviour; this skill defines how the code is shaped.

Linters (`.golangci.yml`) enforce a lot mechanically. This skill covers what they cannot, plus the reasons behind the configuration.

When an external or vendored skill (for example `golang-grpc`) disagrees with this file or with `CLAUDE.md`, the project rules win.

## 1. Package boundaries

| Area | Package | May import |
|---|---|---|
| Domain: `Server`, `State`, domain errors, use cases `List/Add/Remove` | `internal/dns` | stdlib only (+ small interfaces it declares itself) |
| resolv.conf parse/render (pure, no I/O) | `internal/resolvconf` | stdlib |
| Atomic file writes | `internal/fsutil/atomicwrite` | stdlib |
| resolv.conf I/O: `Lstat`, read, fingerprint, apply with `apply_mode` | `internal/resolvfile` | stdlib, `atomicwrite` |
| Adapter of the file to the domain port `dns.ResolvFile` | `internal/dnsfile` | `internal/dns`, `resolvfile`, `resolvconf` |
| State store: primary + backup, checksum, generation | `internal/storage` | `internal/dns`, `atomicwrite` |
| Filesystem watch, debounce, rescan | `internal/watcher` | stdlib, `fsnotify` |
| Drift detection and policy | `internal/reconciler` | `internal/dns`, `internal/resolvconf` |
| gRPC transport, error mapping | `internal/handlers/grpc/...` | `gen/`, `internal/dns` |
| Wiring, config, lifecycle | `cmd/dnsmgrd` | everything above |
| CLI | `client/` | `gen/` and `client/internal/...` only — **never** server `internal/` |

Rules:
- Generated proto types never travel past `internal/handlers/grpc` (server side) or `client/internal/dnsclient` (client side). Convert at the boundary.
- `internal/dns` knows nothing about gRPC, files or fsnotify. It talks to the outside world only through interfaces it declares.
- No packages named `util`, `common`, `helpers`, `misc`. Name a package after what it provides.
- Dependency wiring lives only in `cmd/dnsmgrd/app.go`. No package-level mutable state; no `init()` with side effects.

## 2. Errors

- **Wrap with the action, not with "failed":** `fmt.Errorf("read state %s: %w", path, err)`.
  - Lowercase, no "failed to", "error while", "unable to".
  - Include the identifiers that make the log line actionable: path, address, generation.
- **Sentinel errors** live in the owning package's `errors.go`:
  ```go
  var ErrServerNotFound = errors.New("server not found")
  ```
  Match them with `errors.Is`. For typed errors use `errors.As`, or Go 1.26 `errors.AsType[T]`.
- **Domain errors map to gRPC in one place:** a single function in `internal/handlers/grpc`. It turns domain errors into `status` with a code and a `google.rpc.ErrorInfo` reason from `error_reason.proto`. Rules for that function:
  - an unknown error becomes `codes.Internal` with a generic message;
  - the error is logged once at that point;
  - a raw error never leaks to the client.

  | Domain error | gRPC code | ErrorReason |
  |---|---|---|
  | `ErrServerAlreadyExists` | `AlreadyExists` | `SERVER_ALREADY_EXISTS` |
  | `ErrServerNotFound` | `NotFound` | `SERVER_NOT_FOUND` |
  | `ErrTooManyServers` | `FailedPrecondition` | `TOO_MANY_SERVERS` |
  | `ErrBackupUnavailable` | `FailedPrecondition` | `BACKUP_UNAVAILABLE` |
  | `ErrResolvConfUnmanaged` | `FailedPrecondition` | `RESOLV_CONF_UNMANAGED` |
  | `ErrApply` (wrapped) | `Internal` | `APPLY_FAILED` |
  | `ErrStateCorrupted` | `Internal` | `STATE_CORRUPTED` |
  | `*InvalidServerError{Index}` (`errors.As`) | `InvalidArgument` | — (`BadRequest.FieldViolation` on `servers[Index].address`) |
  | `ErrNoServers` | `InvalidArgument` | — (`BadRequest.FieldViolation` on `servers`) |
  | validation (protovalidate) | `InvalidArgument` | — (field violations in details) |

  Keep this table in sync with the code.
- **Log where you handle, return where you don't.** Lower layers wrap and return. Never log an error and then return the same error.
- **Close errors:**
  - Files opened for **writing**: check the `Close` error and return it, combined via `errors.Join` if another error already exists. A lost close error is lost data.
  - Read-only handles: `defer func() { _ = f.Close() }()` is acceptable.
- **No `panic`** outside `main` startup. Returning an error is always possible.

## 3. Interfaces and constructors

- Declare interfaces **in the consumer**, as small as the consumer needs (1–3 methods). No `I` prefix, no `...Interface` suffix.
- Constructors are `New(...)` or `NewX(...)` and return a concrete `*T`.
  - Required dependencies are positional arguments.
  - Optional settings go into a config struct, not functional options, unless there are many.
- Add `var _ Consumer = (*T)(nil)` next to the implementation when the implementation exists mainly to satisfy one interface (gRPC servers, stores).

## 4. Context, goroutines, concurrency

- `ctx context.Context` is the first parameter of anything that does I/O, waits or can be cancelled. `error` is the last result.
- Every goroutine has an owner, stops when its context is cancelled, and is awaited on shutdown. Use `errgroup.Group` (`golang.org/x/sync/errgroup`) for the app lifecycle. Leaked goroutines are bugs; tests check for them.
- `dns.Service` serializes writes with one `sync.Mutex`, held across persist and apply. Contention is negligible and correctness is easy to reason about.
- Reads take a snapshot of `desired` under the lock, then read `resolv.conf` **without** holding it.
- Channels: the sender closes. Prefer a buffered channel of size 1 with a non-blocking send for "something changed" signals (watcher → reconciler). Debounce lives on the receiving side.
- For the patterns themselves (worker loops, select with ctx, timers), see the vendored `golang-concurrency` skill.

## 5. Time, paths, environment

- No `time.Now()` in domain or reconciler logic. Inject `now func() time.Time` (or a tiny `Clock` interface) so tests can control time. `testing/synctest` covers timers.
- No hard-coded system paths outside the config defaults in `cmd/dnsmgrd`. Every path (`resolv.conf`, state dir, backup dir, socket) comes from config.
- No reading env vars deep in the code. Config is loaded once in `cmd/dnsmgrd` and passed down.

## 6. Logging

- `log/slog` only, passed as `*slog.Logger` dependency; no global logger in packages.
- Messages are lowercase, short, and constant, with variable parts as attributes:
  ```go
  log.Info("external resolv.conf change detected", "path", p, "before", old, "after", cur)
  ```
- Attribute keys: `snake_case`, stable (`path`, `generation`, `servers`, `node_id`, `err`).
- Levels:
  - `Debug` — events and decisions;
  - `Info` — state changes: write, restore, drift detected;
  - `Warn` — degraded but working: backup stale, enforce backoff;
  - `Error` — an operation failed.

## 7. Naming and comments

- Initialisms keep their case: `DNS`, `IP`, `ID`, `GRPC`, `URL` (`dnsServerID`, `parseIPAddr`).
- Receivers: 1–2 letters, consistent within a type.
- Comments are few and short. The default is no comment.
- Exported identifiers get **one line** of godoc starting with the name (revive `exported` requires it); grouped `const`/`var` get one line on the block.
- No package comments and no `doc.go` (revive `package-comments` is excluded): packages are described by the layout in `CLAUDE.md`.
- Otherwise comment only a non-obvious **why**: an invariant, an ordering, an OS quirk, a spec decision. One line above the statement. Never restate what the code does, never comment every field or step.
- Tests: the `// REQ-N: ...` line, nothing else unless the setup is truly non-obvious.
- `TODO`/`FIXME` are linted by `godox`. Do not leave them in committed code. Write the limitation into the spec's "Ограничения" section instead.

## 8. Modern Go (1.26)

- Use `slices`, `maps`, `min`/`max`, range-over-int, `errors.AsType`, `t.Context()`.
- `new(expr)` is allowed when it removes a helper variable, e.g. optional pointer fields. Do not use it for cleverness.
- `go fix ./...` runs Go 1.26 modernizers. They should not change behaviour, but still review the diff and commit it separately (`refactor(<scope>): apply go fix modernizers`).

## 9. Lint suppressions

`//nolint:<linter> // <reason>` — always name the linter and give a reason (enforced by `nolintlint`). A suppression without a convincing reason is a review finding.

## Checklist

- [ ] Package placement matches the table; no proto types outside the boundary.
- [ ] Errors are wrapped with an action and identifiers; sentinels are matched with `errors.Is`; the mapping table is up to date.
- [ ] Every `Close` of a written file is checked.
- [ ] No `time.Now()` / system paths / env reads in internal packages.
- [ ] Every goroutine stops on ctx and is awaited.
- [ ] Logs use constant messages and stable keys; no log-and-return.
- [ ] Godoc on exported identifiers; `doc.go` exists.
- [ ] `//nolint` only with a linter name and a reason.
