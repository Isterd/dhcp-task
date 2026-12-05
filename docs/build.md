# Сборка

## Зависимости

Go — версия в `go.mod`, нужный тулчейн скачивается автоматически. Остальные инструменты берутся из `PATH`:

| Инструмент | Зачем |
|---|---|
| golangci-lint v2 | линтеры и форматтеры Go |
| buf | lint и генерация proto |
| protoc-gen-go, protoc-gen-go-grpc | Go-код из proto |
| protoc-gen-doc | справочники `docs/gen/` из комментариев proto |
| mockery v3 | моки для широких интерфейсов |
| jq | хуки Claude Code |
| shellcheck | по желанию: lint хуков |

```bash
make check-deps   # проверяет, что всё есть в PATH
```

Версии, с которыми работают CI и образ для сборки, заданы строками `ARG` в [`build/Dockerfile`](../build/Dockerfile). Поставить их локально:

```bash
go install github.com/bufbuild/buf/cmd/buf@v1.75.0
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
go install github.com/pseudomuto/protoc-gen-doc/cmd/protoc-gen-doc@v1.5.1
go install github.com/vektra/mockery/v3@v3.9.2
```

## Сборка в контейнере

Если ставить инструменты не хочется, любой таргет запускается в контейнере с готовым тулчейном: `make docker-<target>`.

```bash
make docker-check                                    # то же, что make check
make docker-build                                    # bin/ появляется на хосте
make docker-test GO_PKGS=./internal/storage/...
```

- Образ `dnsmgr-build` собирается из [`build/Dockerfile`](../build/Dockerfile) при первом вызове. Дальше каждый вызов тихо сверяет его с Dockerfile: лог сборки печатается, только если она упала. Пересобрать с полным логом — `make docker-image`. Версии инструментов заданы в нём строками `ARG`, CI читает их оттуда же.
- Репозиторий монтируется в `/src`, контейнер работает от текущего пользователя. Поэтому `bin/`, сгенерированный код и coverage появляются на хосте с вашим владельцем.
- Кеши Go, golangci-lint и buf лежат в Docker volume `dnsmgr-cache`. Первый `make docker-test` идёт около минуты, повторный — секунды.
- `make clean` кеш не трогает. `make docker-clean` удаляет volume и образ.
- В контейнере `GOTOOLCHAIN=local`: если `go.mod` потребует Go новее, чем в образе, это будет ошибка, а не тихая загрузка тулчейна. Тогда поднимите версию в `FROM`.

## Make-таргеты

| Таргет | Что делает |
|---|---|
| `make build` | `bin/dnsmgrd` и `bin/dnsctl` |
| `make check` | gogen-check, lint, test, build — обязательный прогон перед коммитом, его же запускает CI |
| `make check-fast` | lint и test |
| `make test` | юнит-тесты с `-race`; `GO_PKGS=./internal/storage/...` сужает набор |
| `make test-integration` | юнит-тесты и тесты с тегом `integration`: демон, сокеты, fsnotify. Не входит в `make check`, запускается в CI |
| `make cover` | тесты с `coverage.txt` и `coverage.html` |
| `make lint` | golangci-lint, `buf lint` для обоих proto-модулей, shellcheck |
| `make fmts` | форматирование Go |
| `make gogen` | `go generate ./...` |
| `make gogen-check` | `gogen`, затем проверка, что `gen/`, `docs/gen/` и моки закоммичены |
| `make clean-gen` | удалить `gen/` и `docs/gen/` |
| `make diagrams` | `.puml` → `.svg`, если установлен plantuml |
| `make clean` | удалить `bin/`, coverage и `.local/` |
| `make docker-<target>` | любой таргет в контейнере с тулчейном, например `make docker-check` |
| `make docker-image` / `make docker-clean` | собрать образ тулчейна / удалить образ и volume с кешем |
| `make demo-up` / `make demo-down` | демо кластера из двух узлов в docker compose / остановить и удалить тома |
| `make help` | список таргетов |

## Генерация

`make gogen` запускает `go generate` в двух buf-модулях и в пакетах с моками:

| Источник | Результат |
|---|---|
| `api/proto/dnsmgr/v1/*.proto` | `gen/proto/` (Go) и [`docs/gen/proto/dnsmgr_api.md`](gen/proto/dnsmgr_api.md) |
| `app_config/proto/dnsmgr/config/v1/config.proto` | `gen/config/` (Go) и [`docs/gen/config/dnsmgr_config.md`](gen/config/dnsmgr_config.md) |
| интерфейсы из `.mockery.yml` | `mock_*_test.go` |

Сгенерированное коммитится и руками не правится. Описания в справочниках берутся из комментариев proto, поэтому поле без комментария — недоработка. После правки proto: `make gogen`, затем `git add gen docs/gen`, иначе `make gogen-check` упадёт.

## Тесты

- **Юнит-тесты** (`make test`, входят в `make check`) ничего не поднимают: ни gRPC-сервера, ни сокета, ни демона, ни fsnotify. Хендлеры вызываются как методы, `dnsctl` ходит через настоящий клиент поверх соединения в памяти. Файловые тесты работают в `t.TempDir()`.
- **Интеграционные тесты** (`//go:build integration`, `make test-integration`) запускают `dnsmgrd` на unix-сокете, настоящие слушатели и fsnotify.
- Всегда `-race`. Таймеры проверяются через `testing/synctest`, без `time.Sleep`.
- Один тест: `go test -race -count=1 -run 'TestStore_Load/backup_newer_than_primary' ./internal/storage/`.
- Golden-файлы обновляются флагом `-update`, например `go test ./client/internal/cli/ -update`.
- Связь «требование → тест» — имена тестов в спеке: поле «Проверка» у каждого `REQ` и таблица «Сценарии отказов».
