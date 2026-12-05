# dnsmgr

Service that manages the DNS servers (the `nameserver` entries of `/etc/resolv.conf`) on a storage-system controller.

- Server: `dnsmgrd` — gRPC over a unix socket, optionally TCP.
- CLI: `dnsctl` — a separate utility in `client/`.
- Operations: list, add, remove.

The behaviour is defined by the specs — **source of truth**, requirements numbered `REQ-N` per spec:
`docs/specs/0001-dns-management/README.md` (one node), `docs/specs/0002-cluster/README.md` (two-node cluster).

## Invariants — never break these

- **Two states:**
  - `desired` — our store, the source of truth;
  - `applied` — what `resolv.conf` actually contains.
  
  Never conflate them.
- **GET never lies.** `ListServers` re-reads `resolv.conf` on every call and returns desired + applied + sync status.
- **External change** = the file content hash differs from the hash of our last write. A DHCP client may rewrite the file at any time.
- **Survive loss of the system disk.** Every committed change is written to the primary **and** the backup copy before the client gets OK. The protocol is in the `fs-durability` skill.
- **Persist first, then apply** to `resolv.conf`.
- **No real system paths in tests or local runs.** Paths always come from config. Tests use `t.TempDir()`; local runs use `configs/local.yaml` with `./.local/`.

## Layout

```
cmd/dnsmgrd/            server: main → internal/cli (cobra, signals) → internal/config (embedded defaults + file) → internal/app (the only place deps are assembled) → internal/grpc (listeners, server, interceptors)
client/                 dnsctl: main.go, internal/cli (cobra), internal/dnsclient (typed gRPC client)
api/proto/              buf v2 module: dnsmgr/v1/{dns,error_reason,cluster}.proto (API); go:generate in generate.go
app_config/proto/       buf v2 module: dnsmgr/config/v1/config.proto (dnsmgrd config), generated into gen/config
gen/                    generated code (gen/proto, gen/config) — committed, never edited by hand
docs/gen/               generated API and config reference (protoc-gen-doc) — committed, never edited by hand
internal/dns/           domain: Server, State, errors, Service (List/Add/Remove)
internal/resolvconf/    pure lossless parser/renderer
internal/fsutil/atomicwrite/  atomic replace + in-place fallback
internal/resolvfile/    resolv.conf I/O, implements dns.ResolvFile: read + parse, fingerprint, apply (apply_mode, symlink refusal)
internal/storage/       state store: primary + backup, checksum, generation, recovery
internal/watcher/       fsnotify on the parent dir, debounce, periodic rescan (+ watchertest helper)
internal/reconciler/    external-change detection, drift policy report|enforce, backoff
internal/cluster/       spec 0002: Replicator (push after a write), Follower (catch-up), Startup (primary polls followers); Peer interface
internal/logattr/       shared log attribute keys
internal/handlers/      dns/ (dns.go, convert.go), errmap/ (the single domain→gRPC error mapping), health/, cluster/ (ClusterService, peer clients, forwarder)
configs/ systemd/
docs/                   pillars (index, build, execution, architecture, cluster, configuration, cli, failure-scenarios, ai-process), c4/, gen/, specs/
```

## Commands

| Command | What it does |
|---|---|
| `make check` | the gate before every commit: gogen-check, lint, test, build |
| `make check-fast` | lint + test (used by the Stop hook) |
| `make check-deps` | check that the tools are in `PATH`: go, golangci-lint, buf, protoc-gen-go, protoc-gen-go-grpc, protoc-gen-doc, mockery, jq |
| `make gogen` | `go generate ./...` (buf: Go code and the `docs/gen/` reference, mockery) |
| `make gogen-check` | `gogen`, then `git diff --exit-code` on `gen/`, `docs/gen/` and `mock_*_test.go`: regenerated code must be staged |
| `make test-integration` | unit + `//go:build integration` tests (daemon, sockets, fsnotify); not part of `make check`, run in CI |
| `make test` / `make lint` / `make fmts` / `make build` | the usual; lint = golangci-lint + buf lint + shellcheck; `GO_PKGS=./internal/x/...` narrows |
| `make cover` | tests with `coverage.txt` + `coverage.html` |
| `make gomod` / `make clean-gen` | `go mod tidy` / delete `gen/` |
| `make clean` | remove `bin/`, coverage files, `.local/` |
| `make docker-<target>` | run any target in the toolchain image (`build/Dockerfile`), e.g. `make docker-check`; `docker-clean` drops the image and cache volume |
| `make help` | list all targets |

If `make check-deps` fails locally, run the same target as `make docker-<target>` instead of installing tools.

Run one test: `go test -race -count=1 -run 'TestStore_Load/backup_newer' ./internal/storage/`

## Skills — use them

| Skill | When |
|---|---|
| `commit` | **every** commit: split, verify, message format, `Refs: spec-0001 REQ-N` |
| `go-code-style` | writing or reviewing Go: boundaries, errors and the gRPC mapping, concurrency, logging |
| `go-testing` | tests: fakes vs mockery, synctest vs Eventually, golden files, fuzz |
| `fs-durability` | anything that writes to disk: state store, atomic writes, resolv.conf apply |
| `resolv-conf` | parsing/rendering/watching resolv.conf; how DHCP clients rewrite it |
| `dhcp-simulator` | reproducing external modifications in tests and manual runs |
| `/spec`, `/verify` | user-invoked workflows: write a spec with REQs; check + independent review |
| `golang-concurrency`, `golang-grpc` | vendored generic skills (`.claude/skills/VENDORED.md`); **project rules win on conflict** |

Subagents: `reviewer` (independent review, read-only), `failure-qa` (failure-scenario matrix, read-only).

## Rules (details in the skills)

- Generated proto types stay inside `internal/handlers/**`, `cmd/dnsmgrd/**` and `client/internal/dnsclient`.
- `client/` never imports server `internal/`.
- Interfaces live in the consumer and are small. Constructors return concrete types.
- Wrap errors with the action and identifiers. Sentinels live in `errors.go` and are matched with `errors.Is`. The domain→gRPC mapping lives in one place.
- No `time.Now()`, system paths or env reads in `internal/`. Inject them.
- Every goroutine stops on ctx and is awaited.
- Tests:
  - unit by default: nothing is started (no gRPC server, socket, daemon, fsnotify); such tests carry `//go:build integration`;
  - no `time.Sleep` synchronisation;
  - `-race` always;
  - no `REQ-N` in code or tests: names describe the case; the REQ → test link is the spec's "Проверка" and failure-scenario table.
- `//nolint:<linter> // <reason>` only. Many identical `nolint` in one file → one `exclusions.rules` entry.
- Density (`wsl_v5`): a blank line between logical blocks (a step + its error check); one assignment per line, no `a, b := x, y`; a call or signature over ~100 columns puts every argument on its own line.
- Comments only where non-obvious (invariant, ordering, OS quirk, reason). No package comments, no `doc.go`, no godoc that restates the signature.

## Workflow

1. Spec first (`/spec`). Stop for the user's approval before writing code.
2. Implement in small commits that follow the spec's plan (T-N → REQ-N). Each commit passes `make check` on its own.
3. After each significant step, run `/verify`. Fix blockers and majors before moving on.
4. Ambiguity that affects the API, the config or the on-disk format → ask the user. Smaller decisions → decide, then record them in the spec's "Принятые решения".
5. Notable disagreements with an agent's suggestion → the spec's "Принятые решения", with who proposed what.

## Never

- Touch real `/etc`, `/run`, `/var/lib` (guarded by permissions and a hook).
- Edit `gen/` or generated mocks by hand.
- Commit red, use `--no-verify`, `git push`, or rewrite history the user has seen.
- Disable a linter or skip a test to get green.
- Edit DHCP client configuration from the service. It is out of scope: we detect and report.

## Languages

- English: code, comments, commit messages, `CLAUDE.md`, skills, agents.
- Russian: `docs/` (specs, guides) and proto comments.

## Keeping this file alive

When the user corrects the same agent mistake twice, add a rule here (or to the relevant skill) in a separate commit, `chore(ai): ...`; the commit body says which mistake it prevents. Keep this file under ~150 lines. Move details into skills.
