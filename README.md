# dnsmgr

Демон `dnsmgrd` и CLI `dnsctl` управляют DNS-серверами контроллера СХД: строками `nameserver` в `/etc/resolv.conf`. Сервис хранит желаемый список в двух копиях, на системном и резервном диске, применяет его к файлу и замечает, когда файл переписал кто-то другой, например DHCP-клиент.

## Быстрый старт

```bash
make check-deps && make build && make run-local     # терминал 1: dnsmgrd, всё в ./.local/
```

```bash
bin/dnsctl --socket .local/run/grpc.sock list       # терминал 2
bin/dnsctl --socket .local/run/grpc.sock add 1.1.1.1 8.8.8.8
bin/dnsctl --socket .local/run/grpc.sock remove 8.8.8.8
```

## Документация

- [Обзор](docs/index.md)
- [Сборка](docs/build.md) — инструменты, make-таргеты, генерация, тесты
- [Запуск](docs/execution.md) — локальный стенд, примеры `dnsctl` и вызовов gRPC, health, логи, systemd
- [Архитектура](docs/architecture.md) — компоненты, C4, потоки записи и чтения, хранение
- [Конфигурация](docs/configuration.md) и [справочник конфига](docs/gen/config/dnsmgr_config.md)
- [Справочник gRPC API](docs/gen/proto/dnsmgr_api.md)
- [CLI `dnsctl`](docs/cli.md)
- [Сценарии отказов](docs/failure-scenarios.md)
- [Разработка с ИИ-агентами](docs/ai-process.md)
- [Спека 0001](docs/specs/0001-dns-management/README.md)
