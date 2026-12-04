# dnsmgr

Сервис `dnsmgrd` (gRPC) и CLI `dnsctl` для управления DNS-серверами (`nameserver` в `/etc/resolv.conf`) на контроллере СХД.
Сервис хранит желаемый список серверов в двух копиях (системный и резервный диск), применяет его к `resolv.conf` и сообщает о внешних изменениях файла, например от DHCP-клиента.

## Сборка

Нужны Go (версия — в `go.mod`, тулчейн скачивается автоматически) и в `PATH`: golangci-lint v2, buf, protoc-gen-go, protoc-gen-go-grpc, protoc-gen-doc, mockery v3, jq, по желанию shellcheck. Версии, с которыми работает CI, — в `.github/workflows/ci.yml`.

```bash
make check-deps  # проверить, что инструменты установлены
make build   # bin/dnsmgrd и bin/dnsctl
make check   # gogen-check, lint, test, build — обязательный прогон перед коммитом
make help    # все таргеты
```

## Документация

- [Архитектура](docs/architecture.md) — пакеты, поток записи, хранение, внешние изменения.
- [Конфигурация и эксплуатация](docs/configuration.md) — ключи конфига, systemd, health, восстановление.
- [CLI `dnsctl`](docs/cli.md) — команды, вывод, ошибки и коды выхода.
- [Справочник gRPC API](docs/gen/proto/dnsmgr_api.md) и [справочник конфига](docs/gen/config/dnsmgr_config.md) — генерируются из комментариев proto (`make gogen`).
- [Сценарии отказов](docs/failure-scenarios.md) — ручная проверка на `make run-local`.
- [Спека 0001](docs/specs/0001-dns-management/README.md) — требования REQ-N и принятые решения.

## Локальный запуск

```bash
make run-local                                       # dnsmgrd, всё в ./.local/
bin/dnsctl --socket .local/run/grpc.sock list        # в другом терминале
bin/dnsctl --socket .local/run/grpc.sock add 1.1.1.1
```

## Как устроена разработка

Проект разрабатывается с ИИ-агентами (Claude Code) по спекам с нумерованными требованиями. Роли, guardrails, формат коммитов и журнал решений описаны в [`docs/ai-process.md`](docs/ai-process.md); правила для агента — в [`CLAUDE.md`](CLAUDE.md).
