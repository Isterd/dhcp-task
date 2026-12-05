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
| Domain: `Server`, `State`, domain errors, use cases `List/Add/Remove/Adopt` | `internal/dns` | stdlib, `internal/logattr` (+ small interfaces it declares itself) |
| resolv.conf parse/render (pure, no I/O) | `internal/resolvconf` | stdlib |
| Atomic file writes | `internal/fsutil/atomicwrite` | stdlib |
| resolv.conf I/O: `Lstat`, read, fingerprint, apply with `apply_mode`; implements `dns.ResolvFile` | `internal/resolvfile` | stdlib, `atomicwrite`, `internal/dns`, `resolvconf`, `internal/logattr` |
| State store: primary + backup, checksum, generation | `internal/storage` | `internal/dns`, `atomicwrite` |
| Filesystem watch, debounce, rescan | `internal/watcher` | stdlib, `fsnotify` |
| Drift detection and policy | `internal/reconciler` | `internal/dns`, `internal/resolvconf` |
| Cluster: push after a write, follower catch-up, primary startup poll; peers as the `Peer` interface in domain types | `internal/cluster` | stdlib, `internal/dns`, `internal/logattr` |
| Shared log attribute keys | `internal/logattr` | nothing |
| gRPC handlers, `dns.Observation` ↔ proto | `internal/handlers/dns` | `gen/`, `internal/dns`, `handlers/errmap` |
| The single domain → gRPC error mapping | `internal/handlers/errmap` | `gen/`, `internal/dns` |
| gRPC health (read/write serving) | `internal/handlers/health` | `gen/` |
| `ClusterService`, gRPC clients to peers (`cluster.Peer`), write forwarder | `internal/handlers/cluster` | `gen/`, `internal/dns`, `internal/cluster`, `handlers/{dns,errmap}` |
| Flags, logger, signals, exit codes | `cmd/dnsmgrd/internal/cli` | `gen/config`, `cmd/dnsmgrd/internal/{config,app}` |
| Config loading, embedded defaults | `cmd/dnsmgrd/internal/config` | `gen/config` |
| Wiring and lifecycle: `New`, `Run`, `init*` | `cmd/dnsmgrd/internal/app` | everything above |
| gRPC server: listeners, interceptors, service list, stop | `cmd/dnsmgrd/internal/grpc` | `gen/`, `internal/dns`, `internal/handlers/...` |
| CLI | `client/` | `gen/` and `client/internal/...` only — **never** server `internal/` |

Rules:
- Generated proto types never travel past `internal/handlers/**` and `cmd/dnsmgrd/**` (server side) or `client/internal/dnsclient` (client side). Convert at the boundary (`internal/handlers/dns/convert.go`).
- `internal/dns` knows nothing about gRPC, files or fsnotify. It talks to the outside world only through interfaces it declares.
- No packages named `util`, `common`, `helpers`, `misc`. Name a package after what it provides.
- Dependency wiring lives only in `cmd/dnsmgrd/internal/app`. No package-level mutable state; no `init()` with side effects.

### Handlers (`internal/handlers`)

The DNS handlers in one `dns.go`, conversions in `convert.go`, the error mapping in its own package. A handler is only "request → service → response": no interceptors, no server assembly.

| Path | Holds |
|---|---|
| `internal/handlers/dns/dns.go` | `ReadService` (`DnsReadService`) and `WriteService` (`DnsWriteService`), consumer interfaces `reader`, `writer`, `writeHealth` |
| `internal/handlers/dns/convert.go` | `dns.Observation` ↔ proto (`toProtoState`, `toProtoServers`, `fromProtoServers`, `toProtoStatus`) |
| `internal/handlers/errmap/errmap.go` | `ToStatus`: domain error → `status` + `ErrorInfo` / `BadRequest` |
| `internal/handlers/health/health.go` | `Health`: `health.Server`, `SetWriteServing`, `Shutdown` |

### Server binary (`cmd/dnsmgrd`)

The chain is `main` → `cli` → `config`, `app` → `grpc`. `main.go` only executes the cobra root command.

| Path | Holds |
|---|---|
| `cmd/dnsmgrd/main.go` | `cli.NewRootCmd().Execute()`, `cli.Report`, exit code |
| `internal/cli/root.go` | cobra root: `--config`, signals, `app.New` + `Run`; errors after the config loads go to the logger |
| `internal/config/config.go` | `Load`: embedded defaults + the user's file merged as maps, protojson, protovalidate; `Defaults` for tests |
| `internal/config/default_config.yaml` | `//go:embed`, the only place defaults live |
| `internal/cli/log.go` | logger from config |
| `internal/app/app.go` | `App`, `New` (one block per step, top to bottom), `Run`, `close` |
| `internal/app/init.go` | `initStore`, `initResolvFile`, `initService`, `initWatcher`, `initReconciler`, `lockStateDir` |
| `internal/grpc/server.go` | `Server`: `New`, `Run(ctx, eg)`, stop with a timeout |
| `internal/grpc/grpc.go` | `newGRPCServer`: interceptors, the explicit service list, health, reflection |
| `internal/grpc/interceptors.go` | recover, logging, protovalidate |
| `internal/grpc/listen.go` | unix socket (stale socket, chmod) and TCP |

## 2. Errors

- **Wrap with the action, not with "failed":** `fmt.Errorf("read state %s: %w", path, err)`.
  - Lowercase, no "failed to", "error while", "unable to".
  - Include the identifiers that make the log line actionable: path, address, generation.
- **Sentinel errors** live in the owning package's `errors.go`:
  ```go
  var ErrServerNotFound = errors.New("server not found")
  ```
  Match them with `errors.Is`. For typed errors use `errors.As`, or Go 1.26 `errors.AsType[T]`.
- **Domain errors map to gRPC in one place:** `errmap.ToStatus` in `internal/handlers/errmap`. It turns domain errors into `status` with a code and a `google.rpc.ErrorInfo` reason from `error_reason.proto`. Rules for that function:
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
  | `ErrPrimaryUnavailable` | `Unavailable` | `PRIMARY_UNAVAILABLE` |
  | `ErrNotPrimary` | `FailedPrecondition` | `NOT_PRIMARY` |
  | an error that already is a gRPC status (a primary's answer forwarded by a follower) | as is | as is |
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
- No hard-coded system paths outside the config defaults (`cmd/dnsmgrd/internal/config/default_config.yaml`) and the `--config` default. Every path (`resolv.conf`, state dir, backup dir, socket) comes from config.
- No reading env vars deep in the code. Config is loaded once in `cmd/dnsmgrd` and passed down.

## 6. Logging

- `log/slog` only, passed as `*slog.Logger` dependency; no global logger in packages.
- Messages are lowercase, short, and constant, with variable parts as attributes:
  ```go
  log.Info("resolv.conf changed externally", logattr.Path, p, "before", old, "after", cur)
  ```
- Attribute keys: `snake_case`, stable. Keys used by more than one package are constants in `internal/logattr` (`logattr.Err`, `Path`, `Generation`, `Servers`, `Method`, `Status`, `Reason`, `Files`); one-off keys stay as literals at the call. An error is always `logattr.Err, err`. Key-value pairs only, no `slog.Attr` mixed in (sloglint).
- Levels:
  - `Debug` — events and decisions;
  - `Info` — state changes: write, restore, drift detected;
  - `Warn` — degraded but working: backup stale, enforce backoff;
  - `Error` — an operation failed.

## 7. Naming and comments

- Initialisms keep their case: `DNS`, `IP`, `ID`, `GRPC`, `URL` (`dnsServerID`, `parseIPAddr`).
- Receivers: 1–2 letters, consistent within a type.
- The default is **no comment**. Write one only where something is non-obvious: an invariant, an ordering, an OS quirk, the reason for a decision. One or two lines above the statement or declaration.
- No comment above `package` and no `doc.go`: packages are described by the layout in `CLAUDE.md` and §1.
- Godoc that restates the signature is deleted: `// New returns ...`, `// Config of the service.`, `// Read implements X`. revive `exported` is disabled for that reason ("comments only where non-obvious").
- Never restate what the code does, never comment every field or step.
- Tests: no `REQ-N` comments; the test and subtest names say what is checked. A comment only where the setup is truly non-obvious.
- Code: no `REQ-N` either; say why the code is the way it is.
- `TODO`/`FIXME` are linted by `godox`. Do not leave them in committed code. Write the limitation into the spec's "Ограничения" section instead.

## 7a. Density and layout

`wsl_v5` (with `--fix`) enforces most of this; the rest is review.

- Logical blocks are separated by a blank line. A block is one step plus its error check:
  ```go
  state, err := store.Load(ctx)
  if err != nil {
      return fmt.Errorf("load state: %w", err)
  }

  file, err := initResolvFile(cfg, log)
  ```
- One assignment per line. No tuple assignments to save lines: `a, b := x, y`, `o.Status, o.Reason = ...` are banned. Allowed: a multi-value function result (`v, err := f()`) and a swap (`a, b = b, a`).
- A call or signature that does not fit in ~100 columns puts **every** argument on its own line, closing parenthesis on its own line:
  ```go
  func (s *WriteService) AddServers(
      ctx context.Context,
      req *dnsmgrv1.AddServersRequest,
  ) (*dnsmgrv1.AddServersResponse, error) {
  ```
  The same for struct literals that do not fit: one field per line.
- Many identical `//nolint` in one file (thin wrappers over `os`, for example) become one `linters.exclusions.rules` entry with a path and a reason.

## 8. Modern Go (1.26)

- Use `slices`, `maps`, `min`/`max`, range-over-int, `errors.AsType`, `t.Context()`.
- `new(expr)` is allowed when it removes a helper variable, e.g. optional pointer fields. Do not use it for cleverness.
- `go fix ./...` runs Go 1.26 modernizers. They should not change behaviour, but still review the diff and commit it separately (`refactor(<scope>): apply go fix modernizers`).

## 9. Lint suppressions

`//nolint:<linter> // <reason>` — always name the linter and give a reason (enforced by `nolintlint`). A suppression without a convincing reason is a review finding.

## Checklist

- [ ] Package placement matches the tables in §1; no proto types outside the boundary.
- [ ] Errors are wrapped with an action and identifiers; sentinels are matched with `errors.Is`; the mapping table is up to date.
- [ ] Every `Close` of a written file is checked.
- [ ] No `time.Now()` / system paths / env reads in internal packages.
- [ ] Every goroutine stops on ctx and is awaited.
- [ ] Logs use constant messages and stable keys; no log-and-return.
- [ ] No comment that restates the code; no package comments, no `doc.go`.
- [ ] Blank line between blocks; one assignment per line; long calls one argument per line.
- [ ] `//nolint` only with a linter name and a reason.
