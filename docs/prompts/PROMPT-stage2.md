# Рефакторинг: стиль кода, cmd/dnsmgrd, хендлеры, API, генерация доки

Это рефакторинг, а не новая функциональность.
- **Поведение сервиса не меняется.** Единственное исключение — форма gRPC-ответов в §2: это осознанное ломающее изменение API, релиза ещё не было.
- **Тесты не ослабляются.** Их можно переносить и переименовывать вслед за кодом.

Каждый пункт ниже — отдельный коммит по скиллу `commit`. После каждого `make check` должен быть зелёным, в конце — `/verify` по всему диапазону.

Примеры кода ниже задают **форму**: раскладку, имена, разбивку на блоки, стиль. Сигнатуры подгоняй под реальный код. Если пример расходится с реальными типами, прав реальный код, но форма сохраняется.

## 0. Правила (`chore(ai)`)

Обнови `.claude/skills/go-code-style/SKILL.md` и `CLAUDE.md`, чтобы дальнейшие пункты делались уже по ним.

**Плотность кода:**
- Логические блоки разделяются пустой строкой. Блок — это шаг плюс его проверка ошибки.
- Одно присваивание на строку. Кортежи ради экономии строк запрещены: `a, b := x, y`, `o.Status, o.Reason = ...`. Разрешены только множественный возврат функции (`v, err := f()`) и swap.
- Если вызов или сигнатура не помещается в ~100 символов, **каждый** аргумент переносится на свою строку, закрывающая скобка — на отдельной строке.

**Комментарии:**
- Над `package` комментариев нет, `doc.go` нет.
- Комментарий пишется только там, где есть неочевидное: инвариант, порядок операций, особенность ОС, причина решения.
- Godoc, который повторяет сигнатуру, удаляется: `// New returns ...`, `// Config of the service.`, `// Read implements X`.
- Если `revive exported` требует godoc на всё экспортируемое — отключи это правило в `.golangci.yml` с причиной «comments only where non-obvious».

**Раскладка:** добавь в скилл таблицы из §3 (хендлеры) и §4 (`cmd/dnsmgrd`) и обнови таблицу границ пакетов.

## 1. `wsl_v5` и переформатирование (`chore(lint)`)

Плотный код — следствие отключённого `wsl_v5` в `.golangci.yml`. Принятый у нас стандарт — форматирование с `wsl --fix`, поэтому линтер включается обратно.

- **Включи `wsl_v5`.** Отдельные его проверки можно отключить в `linters.settings.wsl_v5` с причиной, только если они противоречат правилам §0. Весь линтер не отключать.
- **Отформатируй.** Прогони `golangci-lint run --fix ./...` и `make fmts`, остальное поправь руками.
- **Убери кортежные присваивания** по всему коду. Найти их можно так:
  ```
  grep -rnE '^\s+\w[\w.]*, \w[\w.]* :?= [^(]+, ' --include=*.go internal client cmd
  ```
- **Замени повторяющиеся `//nolint` одним правилом.** 32 `//nolint:wrapcheck` в `internal/fsutil/atomicwrite/fs.go` и `atomicwritetest/faultfs.go` — это тонкие обёртки над `os`. Вместо них одно правило в `linters.exclusions.rules` с путём и причиной. То же самое для других случаев, где в одном файле много однотипных `nolint`.
- **Коммит только механический**, без изменения логики.

## 2. Общее сообщение `DnsState` в API (`feat(api)!`)

Сейчас три ответа дублируют одни и те же семь полей. Из-за этого в хендлере есть `fill(o, &r.Desired, &r.Applied, &r.Status, ...)` с семью указателями на выход. Вынеси поля в одно сообщение:

```proto
// Состояние DNS-серверов узла: что задал пользователь и что фактически в resolv.conf.
message DnsState {
  // Список, заданный пользователем (источник правды сервиса).
  repeated DnsServer desired = 1;
  // Nameserver'ы, фактически записанные в resolv.conf на момент observed_at.
  repeated DnsServer applied = 2;
  SyncStatus status = 3;
  // Почему статус не IN_SYNC; пусто для IN_SYNC.
  string status_reason = 4;
  // Поколение desired; растёт на каждую успешную запись.
  uint64 generation = 5;
  // Когда resolv.conf последний раз изменили не через dnsmgrd.
  google.protobuf.Timestamp last_external_change_at = 6;
  google.protobuf.Timestamp observed_at = 7;
}

message ListServersResponse {
  DnsState state = 1;
}

message AddServersResponse {
  DnsState state = 1;
}

message RemoveServersResponse {
  DnsState state = 1;
}
```

- В том же коммите `make gogen` и правка клиента (`client/internal/dnsclient`, `client/internal/cli`, golden-файлы CLI). Вывод `dnsctl` для пользователя **не меняется**: golden-файлы table и json остаются прежними, если json не печатал proto напрямую. Если печатал — обнови golden и упомяни это в коммите.
- Трейлеры коммита:
  ```
  BREAKING CHANGE: list/add/remove responses wrap the fields in DnsState.
  Refs: spec-0001 REQ-1, REQ-2
  ```
- В спеке, в разделе API, отрази новую форму ответов.

## 3. Хендлеры по сервисам (`refactor(grpc)`)

Принцип: по файлу на gRPC-сервис, отдельный `convert.go`, общий маппинг ошибок в отдельном пакете. Хендлер — это только «запрос → сервис → ответ». Interceptors и сборка сервера уходят в `cmd/dnsmgrd/internal/grpc` (§4).

```
internal/handlers/
  dns/
    read.go       ReadService  (DnsReadService)
    write.go      WriteService (DnsWriteService)
    convert.go    dns.Observation <-> proto
  errmap/
    errmap.go     доменная ошибка -> status + ErrorInfo (бывший errors.go)
  health/
    health.go     health.Server + SetWriteServing/Shutdown
```

`internal/handlers/dns/read.go`:

```go
package dns

import (
    "context"
    "log/slog"

    dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
    "github.com/yadro/dnsmgr/internal/dns"
)

type reader interface {
    List(ctx context.Context) dns.Observation
}

type ReadService struct {
    dnsmgrv1.UnimplementedDnsReadServiceServer

    svc reader
    log *slog.Logger
}

var _ dnsmgrv1.DnsReadServiceServer = (*ReadService)(nil)

func NewReadService(svc reader, log *slog.Logger) *ReadService {
    return &ReadService{
        svc: svc,
        log: log,
    }
}

func (s *ReadService) ListServers(
    ctx context.Context,
    _ *dnsmgrv1.ListServersRequest,
) (*dnsmgrv1.ListServersResponse, error) {
    o := s.svc.List(ctx)

    return &dnsmgrv1.ListServersResponse{State: toProtoState(o)}, nil
}
```

`internal/handlers/dns/write.go`:

```go
type writer interface {
    Add(ctx context.Context, servers []string) (dns.Observation, error)
    Remove(ctx context.Context, servers []string) (dns.Observation, error)
}

type writeHealth interface {
    SetWriteServing(serving bool)
}

type WriteService struct {
    dnsmgrv1.UnimplementedDnsWriteServiceServer

    svc    writer
    health writeHealth
    log    *slog.Logger
}

var _ dnsmgrv1.DnsWriteServiceServer = (*WriteService)(nil)

func NewWriteService(svc writer, health writeHealth, log *slog.Logger) *WriteService {
    return &WriteService{
        svc:    svc,
        health: health,
        log:    log,
    }
}

func (s *WriteService) AddServers(
    ctx context.Context,
    req *dnsmgrv1.AddServersRequest,
) (*dnsmgrv1.AddServersResponse, error) {
    o, err := s.svc.Add(ctx, fromProtoServers(req.GetServers()))
    if err != nil {
        return nil, s.fail(ctx, "AddServers", err)
    }

    return &dnsmgrv1.AddServersResponse{State: toProtoState(o)}, nil
}

// RemoveServers — так же.

// A write that hit an unavailable backup or corrupted state takes write
// health down right away instead of at the next periodic check.
func (s *WriteService) fail(ctx context.Context, method string, err error) error {
    if errors.Is(err, dns.ErrStateCorrupted) || errors.Is(err, dns.ErrBackupUnavailable) {
        s.health.SetWriteServing(false)
    }

    return errmap.ToStatus(ctx, s.log, method, err)
}
```

`internal/handlers/dns/convert.go`:

```go
func toProtoState(o dns.Observation) *dnsmgrv1.DnsState {
    state := &dnsmgrv1.DnsState{
        Desired:      toProtoServers(o.Desired.Servers),
        Applied:      toProtoServers(o.Applied),
        Status:       toProtoStatus(o.Status),
        StatusReason: o.Reason,
        Generation:   o.Desired.Generation,
    }

    if !o.LastExternalChangeAt.IsZero() {
        state.LastExternalChangeAt = timestamppb.New(o.LastExternalChangeAt)
    }

    if !o.ObservedAt.IsZero() {
        state.ObservedAt = timestamppb.New(o.ObservedAt)
    }

    return state
}

func toProtoServers(addrs []netip.Addr) []*dnsmgrv1.DnsServer {
    out := make([]*dnsmgrv1.DnsServer, 0, len(addrs))

    for _, a := range addrs {
        out = append(out, &dnsmgrv1.DnsServer{Address: a.String()})
    }

    return out
}

func fromProtoServers(servers []*dnsmgrv1.DnsServer) []string { ... }

func toProtoStatus(s dns.SyncStatus) dnsmgrv1.SyncStatus { ... } // switch как сейчас
```

`internal/handlers/health/health.go`:

```go
type Health struct {
    srv *health.Server
}

func New() *Health {
    h := &Health{srv: health.NewServer()}

    h.srv.SetServingStatus(dnsmgrv1.DnsReadService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)

    // Writes stay off until the first backup check passes.
    h.SetWriteServing(false)

    return h
}

func (h *Health) Server() *health.Server { return h.srv }

func (h *Health) SetWriteServing(serving bool) { ... }

func (h *Health) Shutdown() { h.srv.Shutdown() }
```

- Тесты хендлеров (bufconn) переезжают в соответствующие пакеты. Проверки кодов и `ErrorInfo.Reason` остаются все.
- Обнови `depguard`: сгенерированные proto-типы разрешены в `internal/handlers/**`, `client/internal/dnsclient/**`, `cmd/dnsmgrd/**`.

## 4. Раскладка `cmd/dnsmgrd` (`refactor(server)`)

Цепочка `main` → `cli` (cobra: флаги, конфиг, сигналы) → `app` (`New`, `Run`, `init*`) → `grpc` (listeners, serve, stop, сборка сервера). Всё, что нужно, описано ниже: другого образца нет, ориентируйся на эти примеры.

```
cmd/dnsmgrd/
  main.go
  internal/cli/
    root.go               cobra root: --config, сигналы, запуск app
    config.go             загрузка: default_config.yaml + файл пользователя, валидация
    default_config.yaml   //go:embed, единственное место дефолтов
    log.go                логгер из конфига
    config_test.go        бывший cmd/dnsmgrd/config_test.go + testdata/
  internal/app/
    app.go                App, New, Run, close
    init.go               initStore, initResolvFile, initService, initWatcher, initReconciler, lockStateDir
    app_test.go
  internal/grpc/
    server.go             Server: New, Run(ctx, eg), stop с таймаутом
    grpc.go               newGRPCServer: interceptors, список сервисов, health, reflection
    interceptors.go       recover, logging, protovalidate (переезжают из handlers)
    listen.go             unix socket (stale socket, chmod) и tcp
```

`main.go`:

```go
package main

import (
    "os"

    "github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/cli"
)

func main() {
    if err := cli.NewRootCmd().Execute(); err != nil {
        os.Exit(1)
    }
}
```

`internal/cli/root.go`:

```go
const defaultConfigPath = "/etc/dnsmgr/config.yaml"

func NewRootCmd() *cobra.Command {
    var configPath string

    cmd := &cobra.Command{
        Use:          "dnsmgrd",
        Short:        "DNS servers management daemon",
        Args:         cobra.NoArgs,
        SilenceUsage: true,
        RunE: func(cmd *cobra.Command, _ []string) error {
            return run(cmd.Context(), configPath)
        },
    }

    cmd.Flags().StringVar(&configPath, "config", defaultConfigPath, "path to the config file")

    return cmd
}

func run(ctx context.Context, configPath string) error {
    ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
    defer stop()

    cfg, err := loadConfig(configPath, os.Hostname)
    if err != nil {
        return err
    }

    log := newLogger(cfg.GetLog())

    a, err := app.New(ctx, cfg, log)
    if err != nil {
        return fmt.Errorf("init app: %w", err)
    }

    if err := a.Run(ctx); err != nil {
        return fmt.Errorf("run app: %w", err)
    }

    return nil
}
```

`internal/cli/config.go` — дефолты из встроенного YAML. Сливаем **карты**, а не proto-сообщения: тогда не нужны `defaults()` в Go и ручная починка `Duration` после `proto.Merge`.

```go
//go:embed default_config.yaml
var defaultConfig []byte

func loadConfig(path string, hostname func() (string, error)) (*configv1.Config, error) {
    defaults, err := parseYAML(defaultConfig)
    if err != nil {
        return nil, fmt.Errorf("parse default config: %w", err)
    }

    raw, err := os.ReadFile(path)
    if err != nil {
        return nil, fmt.Errorf("read config: %w", err)
    }

    user, err := parseYAML(raw)
    if err != nil {
        return nil, fmt.Errorf("parse config %s: %w", path, err)
    }

    merged, err := json.Marshal(mergeMaps(defaults, user))
    if err != nil {
        return nil, fmt.Errorf("merge config: %w", err)
    }

    cfg := &configv1.Config{}

    // protojson rejects unknown keys, so a typo in the file is an error.
    if err := protojson.Unmarshal(merged, cfg); err != nil {
        return nil, fmt.Errorf("parse config %s: %w", path, err)
    }

    if cfg.GetNodeId() == "" {
        ... // hostname, как сейчас
    }

    if err := protovalidate.Validate(cfg); err != nil {
        return nil, fmt.Errorf("invalid config %s: %w", path, err)
    }

    return cfg, nil
}

func parseYAML(raw []byte) (map[string]any, error) {
    m := map[string]any{}

    if err := yaml.Unmarshal(raw, &m); err != nil {
        return nil, err
    }

    if m == nil {
        return map[string]any{}, nil
    }

    return m, nil
}

func mergeMaps(dst, src map[string]any) map[string]any {
    for k, v := range src {
        srcMap, srcIsMap := v.(map[string]any)
        dstMap, dstIsMap := dst[k].(map[string]any)

        if srcIsMap && dstIsMap {
            dst[k] = mergeMaps(dstMap, srcMap)

            continue
        }

        dst[k] = v
    }

    return dst
}
```

- `configs/config.yaml` дублирует дефолты — удали его. В `docs/configuration.md` сошлись на `cmd/dnsmgrd/internal/cli/default_config.yaml`. `configs/local.yaml` оставь.
- **Golden-тесты конфига обязаны дать тот же результат, что сейчас.** Это доказательство, что поведение не изменилось. Добавь кейс: в файле только `debounce: 1s` → ровно 1s (раньше ради этого был костыль).

`internal/app/app.go` — `New` читается сверху вниз, каждый шаг отдельным блоком:

```go
type App struct {
    cfg        *configv1.Config
    log        *slog.Logger
    lock       *os.File
    svc        *dns.Service
    server     *grpcserver.Server
    watcher    *watcher.Watcher
    reconciler *reconciler.Reconciler
}

func New(ctx context.Context, cfg *configv1.Config, log *slog.Logger) (_ *App, err error) {
    a := &App{
        cfg: cfg,
        log: log,
    }

    defer func() {
        if err != nil {
            a.close()
        }
    }()

    a.lock, err = lockStateDir(cfg.GetStateDir())
    if err != nil {
        return nil, err
    }

    store, state, err := initStore(ctx, cfg, log)
    if err != nil {
        return nil, err
    }

    file, err := initResolvFile(cfg, log)
    if err != nil {
        return nil, err
    }

    a.svc = initService(ctx, cfg, state, store, file, log)

    a.server, err = grpcserver.New(ctx, cfg.GetListen(), a.svc, log)
    if err != nil {
        return nil, fmt.Errorf("init grpc server: %w", err)
    }

    a.watcher = initWatcher(cfg, log)

    a.reconciler, err = initReconciler(cfg, a.svc, a.server.Health(), a.watcher, log)
    if err != nil {
        return nil, err
    }

    return a, nil
}

func (a *App) Run(ctx context.Context) error {
    defer a.close()

    eg, ctx := errgroup.WithContext(ctx)

    eg.Go(func() error { return a.watcher.Run(ctx) })
    eg.Go(func() error { return a.reconciler.Run(ctx) })

    a.server.Run(ctx, eg)

    a.log.Info(
        "dnsmgrd started",
        "resolv_conf", a.cfg.GetResolvConfPath(),
        "drift_policy", a.cfg.GetDriftPolicy(),
    )

    if err := eg.Wait(); err != nil {
        return fmt.Errorf("dnsmgrd: %w", err)
    }

    return nil
}
```

`internal/app/init.go` — каждая зависимость своей функцией. Bootstrap и первичный `Observe` — внутри `initService`, с тем же комментарием, почему `Observe` нужен до первого запроса:

```go
func initStore(
    ctx context.Context,
    cfg *configv1.Config,
    log *slog.Logger,
) (*storage.Store, dns.State, error) {
    store := storage.New(
        storage.Config{
            NodeID:            cfg.GetNodeId(),
            StateDir:          cfg.GetStateDir(),
            BackupDir:         cfg.GetBackup().GetDir(),
            BackupRequired:    cfg.GetBackup().GetRequired(),
            RequireMountpoint: cfg.GetBackup().GetRequireMountpoint(),
        },
        atomicwrite.OS{},
        time.Now,
        log,
    )

    state, err := store.Load(ctx)
    if err != nil {
        return nil, dns.State{}, fmt.Errorf("load state: %w", err)
    }

    return store, state, nil
}
```

`internal/grpc/server.go`:

```go
const shutdownTimeout = 10 * time.Second

type Server struct {
    log       *slog.Logger
    srv       *grpc.Server
    health    *health.Health
    listeners []net.Listener
}

func New(ctx context.Context, cfg *configv1.Listen, svc Service, log *slog.Logger) (*Server, error) {
    h := health.New()

    srv, err := newGRPCServer(cfg.GetReflection(), svc, h, log)
    if err != nil {
        return nil, err
    }

    listeners, err := listen(ctx, cfg, log)
    if err != nil {
        return nil, err
    }

    return &Server{
        log:       log,
        srv:       srv,
        health:    h,
        listeners: listeners,
    }, nil
}

func (s *Server) Health() *health.Health { return s.health }

func (s *Server) Run(ctx context.Context, eg *errgroup.Group) {
    for _, l := range s.listeners {
        eg.Go(func() error {
            s.log.Info("serving grpc", "addr", l.Addr().String())

            if err := s.srv.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
                return fmt.Errorf("serve %s: %w", l.Addr(), err)
            }

            return nil
        })
    }

    eg.Go(func() error {
        <-ctx.Done()

        s.stop()

        return nil
    })
}

func (s *Server) stop() { ... } // health.Shutdown, GracefulStop с таймаутом, затем Stop
```

`internal/grpc/grpc.go` — явный список сервисов:

```go
type service struct {
    desc *grpc.ServiceDesc
    impl any
}

func newGRPCServer(
    reflectionEnabled bool,
    svc Service,
    h *health.Health,
    log *slog.Logger,
) (*grpc.Server, error) {
    validator, err := protovalidate.New()
    if err != nil {
        return nil, fmt.Errorf("create validator: %w", err)
    }

    srv := grpc.NewServer(
        grpc.ChainUnaryInterceptor(
            recoverInterceptor(log),
            logInterceptor(log),
            validateInterceptor(validator, log),
        ),
    )

    services := []service{
        {desc: &dnsmgrv1.DnsReadService_ServiceDesc, impl: dnshandler.NewReadService(svc, log)},
        {desc: &dnsmgrv1.DnsWriteService_ServiceDesc, impl: dnshandler.NewWriteService(svc, h, log)},
        {desc: &healthpb.Health_ServiceDesc, impl: h.Server()},
    }

    for _, s := range services {
        srv.RegisterService(s.desc, s.impl)

        log.Info("register grpc service", "name", s.desc.ServiceName)
    }

    if reflectionEnabled {
        reflection.Register(srv)
    }

    return srv, nil
}
```

- `Service` в `internal/grpc` — интерфейс, объединяющий `reader` и `writer` хендлеров.
- Тесты из `cmd/dnsmgrd/app_test.go` переезжают в `internal/app`. Тесты interceptors — в `internal/grpc`.
- Makefile: `CMDS` берёт `cmd/*`, `cmd/dnsmgrd` остаётся бинарником — проверь `make build`.

## 5. Убрать лишний слой вокруг resolv.conf (`refactor(service)`)

Сейчас один файл обслуживают четыре места:
- `resolvconf` — разбор и рендер;
- `resolvfile` — ввод-вывод;
- `dnsfile` — адаптер между ними;
- `dns.FileSnapshot` / `dns.ResolvFile` — интерфейс в домене.

При этом константа `Absent` объявлена дважды.

- Удали пакет `dnsfile`. Теперь `resolvfile.File` сам реализует `dns.ResolvFile`: читает файл, парсит через `resolvconf` и возвращает `dns.FileSnapshot`. Обнови `depguard`: `resolvfile` может импортировать `dns` и `resolvconf`.
- `Absent` и тип отпечатка держи в одном месте.
- `resolvconf` остаётся чистым, без I/O.

## 6. CLI по файлам (`refactor(client)`)

`client/internal/cli/cli.go` (266 строк) разнеси по файлам:
- `root.go` — корневая команда, глобальные флаги, `Run`;
- `list.go`, `add.go`, `remove.go` — по команде;
- `output.go` — вывод table и json;
- `errors.go` — коды выхода и человекочитаемые ошибки.

Golden-файлы не меняются.

## 7. Генерация документации API (`docs(api)`)

Простая генерация, **без своих шаблонов**: встроенный markdown-шаблон `protoc-gen-doc`.

`api/proto/buf.gen.yaml` — добавь плагин:

```yaml
  - local: protoc-gen-doc
    out: ../../docs/gen/proto
    opt: markdown,dnsmgr_api.md
    strategy: all
```

`config/proto/buf.gen.yaml` — так же, чтобы описание конфига тоже было в доке:

```yaml
  - local: protoc-gen-doc
    out: ../../docs/gen/config
    opt: markdown,dnsmgr_config.md
    strategy: all
```

- `strategy: all` даёт один файл на модуль. Без этой опции плагин создаёт по файлу на каталог.
- В `buf.gen.yaml` стоит `clean: true`. Проверь, что он не сносит ничего лишнего: выходные каталоги доки должны быть только под генерацию.
- Makefile: добавь `protoc-gen-doc` в `check-deps`. Установка — `go install github.com/pseudomuto/protoc-gen-doc/cmd/protoc-gen-doc@latest`, версию зафиксируй в CI.
- CI: поставь плагин рядом с остальными.
- Сгенерированные `docs/gen/**` коммитятся. `gogen-check` должен проверять и их: добавь `docs/gen/` в его `git diff`.
- Сошлись на сгенерированные файлы из `README.md` и `docs/cli.md` / `docs/configuration.md`.
- Проверь, что комментарии в proto читаются как документация: у каждого сервиса, rpc, сообщения, поля и значения enum есть понятный комментарий на русском. Где его нет — допиши. Это единственная правка proto в этом коммите.

## 8. Только анализ, без правок

В `dns.Service` помимо desired state живёт учёт внешних изменений: `ourHash`, `seenHash`, `seenServers`, `lastExternal`, `applyPending`, `applyErr`, `observed`, `corrupted`. При этом рядом есть пакет `reconciler`. В отчёте напиши:
- какие обязанности сейчас у каждого из них;
- где граница размыта;
- 1–2 варианта, как её провести, с плюсами и минусами.

Код не меняй: решу сам, делать ли это следующим шагом.

## Завершение

Отчёт:
- список коммитов;
- что поменялось в `.golangci.yml` и почему;
- где пример из промпта не подошёл к реальному коду и как ты это решил;
- результат анализа из §8.
