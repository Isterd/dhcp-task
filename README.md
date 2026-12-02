# dnsmgr

Сервис `dnsmgrd` (gRPC) и CLI `dnsctl` для управления DNS-серверами (`nameserver` в `/etc/resolv.conf`) на контроллере СХД.
Сервис хранит желаемый список серверов в двух копиях (системный и резервный диск), применяет его к `resolv.conf` и сообщает о внешних изменениях файла, например от DHCP-клиента.

## Сборка

Нужны Go (версия — в `go.mod`, тулчейн скачивается автоматически) и в `PATH`: golangci-lint v2, buf, protoc-gen-go, protoc-gen-go-grpc, mockery v3, jq, по желанию shellcheck. Версии, с которыми работает CI, — в `.github/workflows/ci.yml`.

```bash
make check-deps  # проверить, что инструменты установлены
make build   # bin/dnsmgrd и bin/dnsctl
make check   # gogen-check, lint, test, build — обязательный прогон перед коммитом
make help    # все таргеты
```

## Как устроена разработка

Проект разрабатывается с ИИ-агентами (Claude Code) по спекам с нумерованными требованиями. Роли, guardrails, формат коммитов и журнал решений описаны в [`docs/ai-process.md`](docs/ai-process.md); правила для агента — в [`CLAUDE.md`](CLAUDE.md).
