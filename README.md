# dnsmgr

Демон `dnsmgrd` и CLI `dnsctl` управляют DNS-серверами контроллера СХД: строками `nameserver` в `/etc/resolv.conf`. Сервис хранит желаемый список в двух копиях, на системном и резервном диске, применяет его к файлу и замечает, когда файл переписал кто-то другой, например DHCP-клиент. В кластере из двух контроллеров список одинаков на обоих: пишет главный и рассылает ведомому — демо в docker compose: `make demo-up`, см. [Запуск](docs/execution.md#демо-кластера).

## Быстрый старт

Собрать бинарники — один из двух вариантов:

```bash
make check-deps && make build    # инструменты стоят локально
make docker-build                # нужен только Docker: тулчейн в контейнере
```

В обоих случаях `bin/dnsmgrd` и `bin/dnsctl` появляются на хосте. Дальше всё лежит под `./.local/`, системные файлы не трогаются:

```bash
mkdir -p .local/etc .local/backup                # каталог resolv.conf и «резервный диск»
printf 'search example.com\nnameserver 192.0.2.53\n' > .local/etc/resolv.conf
bin/dnsmgrd --config configs/local.yaml          # терминал 1
```

```bash
bin/dnsctl --socket .local/run/grpc.sock list    # терминал 2
bin/dnsctl --socket .local/run/grpc.sock add 1.1.1.1 8.8.8.8
bin/dnsctl --socket .local/run/grpc.sock remove 8.8.8.8
```

## Документация

- [Обзор](docs/index.md)
- [Сборка](docs/build.md) — инструменты, make-таргеты, генерация, тесты
- [Запуск](docs/execution.md) — локальный стенд, примеры `dnsctl` и вызовов gRPC, health, логи, systemd
- [Кластер](docs/cluster.md) — почему два узла устроены так, как делают другие, отказы
- [Архитектура](docs/architecture.md) — компоненты, C4, потоки записи и чтения, хранение
- [Конфигурация](docs/configuration.md) и [справочник конфига](docs/gen/config/dnsmgr_config.md)
- [Справочник gRPC API](docs/gen/proto/dnsmgr_api.md)
- [CLI `dnsctl`](docs/cli.md)
- [Сценарии отказов](docs/failure-scenarios.md)
- [Разработка с ИИ-агентами](docs/ai-process.md)
- [Спека 0001](docs/specs/0001-dns-management/README.md), [спека 0002: кластер](docs/specs/0002-cluster/README.md)
