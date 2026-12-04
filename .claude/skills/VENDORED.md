# Vendored skills

| Skill | Upstream path |
|---|---|
| `golang-concurrency` | `skills/golang-concurrency/` (SKILL.md, references/, evals/) |
| `golang-grpc` | `skills/golang-grpc/` (SKILL.md, references/, evals/) |

- **Source:** https://github.com/samber/cc-skills-golang
- **Commit:** `545e9d9aaf00df6a5ac8ff6c7bb3f977a6621bbf` (upstream commit date 2026-12-01)
- **Vendored on:** 2026-12-02
- **License:** MIT, full text below (the license requires the notice to travel with the copies).
- **Local modifications:** none. The directories are byte-for-byte copies. Do not edit them: to update, copy a newer upstream commit over them and update this file in the same commit.

## Precedence

When a vendored skill disagrees with `CLAUDE.md` or a project skill (`go-code-style`, `go-testing`, `fs-durability`, `resolv-conf`, `commit`), **the project rules win**. The vendored skills are generic background on patterns, not project policy.

## Known conflicts with project rules

### golang-grpc

| Vendored skill says | Project rule | Where |
|---|---|---|
| Install `protoc` via `brew`, `go install protoc-gen-go@latest` / `protoc-gen-go-grpc@latest`; generate with `protoc` | buf v2 only, no `protoc`. Tools come from `PATH` (`make check-deps`); CI installs pinned versions. Generation runs through `make gogen` (`go generate` → buf) | `Makefile`, `CLAUDE.md` |
| `buf.gen.yaml` with **remote** plugins (`buf.build/protocolbuffers/go`, `buf.build/grpc/go`) | Local plugins from `PATH` (`protoc-gen-go`, `protoc-gen-go-grpc`), so generation works offline | `Makefile`, CI |
| Validation with `protoc-gen-validate` (`--validate_out`) or in handlers (`InvalidArgument` for an empty field inside the handler, `errdetails.BadRequest` by hand) | Validation rules live in the `.proto` (`buf.validate`) and run in a **protovalidate interceptor** (`buf.build/go/protovalidate`); the domain re-validates addresses with `net/netip` | `go-code-style` §2 |
| Map errors inline in each handler: `status.Errorf(codes.NotFound, ...)`, `status.Errorf(codes.Internal, "lookup failed: %v", err)` | **One** domain→gRPC mapping function in `internal/handlers/errmap` with `ErrorInfo` reasons; unknown errors become `Internal` with a generic message; raw errors never reach the client | `go-code-style` §2 (mapping table) |
| Proto layout `proto/<domain>/v1/`, `buf.yaml` module `path: proto` | `api/proto/dnsmgr/v1/*.proto`, generated code in `gen/proto/` (committed, never edited by hand) | `CLAUDE.md` Layout |
| Logging with `log.Printf` in interceptors | `log/slog`, logger injected, constant messages, `snake_case` keys | `go-code-style` §6 |
| Server shutdown: `go srv.Serve(lis)` unawaited, `time.After` fallback | Every goroutine is owned, stops on ctx and is awaited (`errgroup` in `cmd/dnsmgrd/internal/app`) | `go-code-style` §4 |
| Client: `dns:///` + `round_robin`, a service-config `retryPolicy`, Kubernetes headless services | `dnsctl` talks to one local daemon over a unix socket (TCP optional). No automatic retries of mutating RPCs (`Add`/`Remove`): the outcome of a failed call is unknown and a blind retry turns it into `ALREADY_EXISTS`/`NOT_FOUND` | spec (stage 1) |
| "TLS MUST be enabled in production"; health checks for Kubernetes probes | Transport security is decided in the spec: the unix socket is protected by file permissions; TLS for the optional TCP listener is a spec decision. The health service is used for `NOT_SERVING` on state corruption (`fs-durability` §5), not for Kubernetes | spec, `fs-durability` |
| Tests: `context.Background()`, `t.Fatalf`/`t.Errorf` by hand, assert only `status.Code` | `t.Context()`, testify `require`/`assert`; assert the code **and** the `ErrorInfo.Reason`; unit tests start no server, not even bufconn: handlers are called directly, the production interceptor chain is run around them, the client uses an in-memory conn; real servers only under `//go:build integration` | `go-testing` §2, §7 |
| Deadline test with a handler that sleeps 5 s | No `time.Sleep` synchronisation; block the handler on a channel instead | `go-testing` §5 |
| Integration tests against `localhost:50051` behind a build tag | No real network or system paths; no e2e in this stage | `CLAUDE.md`, `go-testing` §4 |
| Streaming examples | The API has no streaming RPCs | spec |

### golang-concurrency

| Vendored skill says | Project rule | Where |
|---|---|---|
| "NEVER hold a mutex across I/O" | `dns.Service` **deliberately** holds one write mutex across persist and apply, so the commit protocol is serialised; reads snapshot `desired` under the lock and read `resolv.conf` without it | `go-code-style` §4, `fs-durability` §5 |
| "Default to unbuffered channels" | "Something changed" signals (watcher → reconciler) use a buffered channel of size 1 with a non-blocking send; debounce lives on the receiver (the reference itself allows buffer 1 for signals) | `go-code-style` §4 |
| `samber/ro` for pipelines | Not an allowed dependency (depguard allowlist in `.golangci.yml`) | `.golangci.yml` |
| `time.After` / sleeps in examples | Timer logic is tested with `testing/synctest`; real FS events with `require.Eventually`; no `time.Sleep` synchronisation | `go-testing` §5 |
| Goroutine leak profile "generally available since Go 1.27" | The project is on Go 1.26, where it is behind `GOEXPERIMENT=goroutineleakprofile`; in tests use `goleak` or explicit done channels | `go.mod`, `go-testing` §5 |

### Both skills (frontmatter and tooling)

- `allowed-tools` in the frontmatter (`Bash(go:*)`, `Bash(git:*)`, `Edit`, `Write`, `WebFetch`, `mcp__context7__*`, `godig`, `gopls`, …) widens what runs without a prompt while the skill is active. The `deny` and `ask` rules in `.claude/settings.json` still apply (no `git push`, confirmation for `git reset`/`checkout`/`clean`, …), and the guard hook still blocks writes outside the repo and into `gen/`.
- `golang-concurrency` describes an "audit mode" that fans out five parallel subagents. In this project, subagents are `reviewer` and `failure-qa`, launched by `/verify` or on the user's request; do not fan out audit agents on your own.
- Cross-references to other `samber/cc-skills-golang@...` skills (`golang-context`, `golang-error-handling`, `golang-testing`, …) point to skills that are **not** vendored. Use `go-code-style` and `go-testing` instead.
- `godig`, `gopls` MCP and Context7 are not part of the project toolchain.

## License

```
MIT License

Copyright (c) 2026 Samuel Berthe

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
