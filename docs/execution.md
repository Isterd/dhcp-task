# Запуск

## Локальный стенд

Без root и системных путей: всё лежит под `./.local/`.

```bash
make build                                       # bin/dnsmgrd и bin/dnsctl
mkdir -p .local/etc .local/backup                # каталог resolv.conf и «резервный диск»
printf 'search example.com\nnameserver 192.0.2.53\n' > .local/etc/resolv.conf
bin/dnsmgrd --config configs/local.yaml          # терминал 1
alias dnsctl='bin/dnsctl --socket .local/run/grpc.sock'   # терминал 2
```

[`configs/local.yaml`](../configs/local.yaml) направляет все пути в `./.local/`: `drift_policy: report`, уровень лога `debug`, reflection включён, проверка точки монтирования выключена. Каталоги состояния (`.local/state`) и сокета (`.local/run`) демон создаёт сам. Каталог `resolv.conf` и резервный диск — нет: на контроллере они уже есть. `resolv.conf` можно не создавать, тогда статус будет `UNKNOWN`. Остановить демон — Ctrl+C. `make clean` удаляет `bin/` и `.local/`.

Флаг у демона один, `--config`; всё остальное задаётся в [конфиге](configuration.md). Свой вариант — скопируйте `configs/local.yaml` и поменяйте, например, `drift_policy: enforce`.

## Работа через `dnsctl`

Ниже — настоящая сессия на стенде. Флаги и коды выхода — в [CLI](cli.md).

Исходный файл:

```
search example.com
nameserver 192.0.2.53
```

Первый запуск: desired ещё не задан, applied читается из файла.

```
$ dnsctl list
Status:      UNKNOWN
Generation:  0
Desired:     -
Applied:     192.0.2.53

NOTE: desired list is not set
```

Добавить два сервера: они записываются в обе копии состояния, затем в файл. Строка `search` не меняется.

```
$ dnsctl add 10.0.0.1 10.0.0.2
Status:      IN_SYNC
Generation:  1
Desired:     10.0.0.1, 10.0.0.2
Applied:     10.0.0.1, 10.0.0.2

$ cat .local/etc/resolv.conf
search example.com
nameserver 10.0.0.1
nameserver 10.0.0.2
```

Удалить. Каждое изменение увеличивает `generation`.

```
$ dnsctl remove 10.0.0.2
Status:      IN_SYNC
Generation:  2
Desired:     10.0.0.1
Applied:     10.0.0.1
```

Ошибки: сервер отказывает, код выхода 1, ничего не меняется.

```
$ dnsctl add 10.0.0.1
dnsctl: already in the list: add 10.0.0.1: server already exists
$ dnsctl remove 10.9.9.9
dnsctl: not in the list: remove 10.9.9.9: server not found
$ dnsctl add 10.0.0.3 10.0.0.4 10.0.0.5
dnsctl: 4 servers, max 3: too many servers
```

Ошибки использования ловит сам `dnsctl`, до запроса, код выхода 2.

```
$ dnsctl add
dnsctl: at least one address is required
$ dnsctl add foo
dnsctl: "foo": not an IP address
$ dnsctl list -o yaml
dnsctl: "yaml": unknown output format, use table or json
```

JSON для скриптов:

```
$ dnsctl list -o json
{
  "desired": [
    "10.0.0.1"
  ],
  "applied": [
    "10.0.0.1"
  ],
  "status": "IN_SYNC",
  "generation": 2,
  "observed_at": "2026-12-04T16:26:42.843858902Z"
}

$ dnsctl list -o json | jq -r .status
IN_SYNC
```

## Файл изменил кто-то другой

DHCP-клиент переписывает файл, здесь это сделано руками:

```bash
printf 'search corp.example\nnameserver 192.0.2.1\n' > .local/etc/resolv.conf.t \
  && mv -f .local/etc/resolv.conf.t .local/etc/resolv.conf
```

С `drift_policy: report` сервис только показывает расхождение. `list` всегда перечитывает файл:

```
$ dnsctl list
Status:           DRIFTED
Generation:       2
Desired:          10.0.0.1
Applied:          192.0.2.1
External change:  2026-12-04T16:26:43Z

WARNING: resolv.conf differs from desired: file has 192.0.2.1; expected 10.0.0.1
         changed externally at 2026-12-04T16:26:43Z
```

В логе:

```
level=INFO msg="resolv.conf changed externally" before=10.0.0.1 after=192.0.2.1 status=DRIFTED reason="file has 192.0.2.1; expected 10.0.0.1"
level=INFO msg="resolv.conf drifted from desired, reporting only" status=DRIFTED reason="file has 192.0.2.1; expected 10.0.0.1" policy=report
```

Следующая запись возвращает desired в файл. Строки, кроме `nameserver`, остаются от DHCP-клиента:

```
$ dnsctl add 10.0.0.2
Status:           IN_SYNC
Generation:       3
Desired:          10.0.0.1, 10.0.0.2
Applied:          10.0.0.1, 10.0.0.2
External change:  2026-12-04T16:26:43Z

$ cat .local/etc/resolv.conf
search corp.example
nameserver 10.0.0.1
nameserver 10.0.0.2
```

С `drift_policy: enforce` в конфиге desired возвращается в файл сам, примерно через секунду. Если файл переписывают снова и снова, паузы растут до 5 минут. Остальные сценарии отказов (резервный диск, битые копии, симлинк) — в [Сценариях отказов](failure-scenarios.md).

## Вызовы gRPC напрямую

`dnsctl` — тонкий клиент к трём методам. Без него, например из своей автоматизации, их можно вызвать любым gRPC-клиентом. С включённым `listen.reflection` (на стенде он включён) подойдёт `grpcurl`:

| Метод | Запрос | Ответ |
|---|---|---|
| `dnsmgr.v1.DnsReadService/ListServers` | `{}` | `{"state": DnsState}` |
| `dnsmgr.v1.DnsWriteService/AddServers` | `{"servers": [{"address": "..."}]}` | `{"state": DnsState}` после изменения |
| `dnsmgr.v1.DnsWriteService/RemoveServers` | `{"servers": [{"address": "..."}]}` | `{"state": DnsState}` после изменения |

```bash
sock=.local/run/grpc.sock
grpcurl -plaintext -unix "$sock" list
grpcurl -plaintext -unix "$sock" dnsmgr.v1.DnsReadService/ListServers
grpcurl -plaintext -unix -d '{"servers":[{"address":"10.0.0.3"}]}' \
  "$sock" dnsmgr.v1.DnsWriteService/AddServers
grpcurl -plaintext -unix -d '{"servers":[{"address":"10.0.0.3"}]}' \
  "$sock" dnsmgr.v1.DnsWriteService/RemoveServers
```

Ошибка — gRPC-статус с деталью `google.rpc.ErrorInfo`: `domain` `dnsmgr.yadro.com`, `reason` из `ErrorReason`. Решать, что делать, стоит по `reason`, а не по тексту.

| `reason` | Код gRPC |
|---|---|
| `SERVER_ALREADY_EXISTS` | `ALREADY_EXISTS` |
| `SERVER_NOT_FOUND` | `NOT_FOUND` |
| `TOO_MANY_SERVERS`, `BACKUP_UNAVAILABLE`, `RESOLV_CONF_UNMANAGED` | `FAILED_PRECONDITION` |
| `APPLY_FAILED` (в `metadata.generation` — сохранённое поколение), `STATE_CORRUPTED` | `INTERNAL` |

Некорректный адрес — `INVALID_ARGUMENT` с `google.rpc.BadRequest`: в нарушении указано поле, например `servers[0].address`. Поля `DnsState` и все причины — в [справочнике API](gen/proto/dnsmgr_api.md).

### Health

`grpc.health.v1.Health/Check` знает три сервиса:

| Сервис | `SERVING` | `NOT_SERVING` |
|---|---|---|
| `""` | процесс работает | идёт остановка |
| `dnsmgr.v1.DnsReadService` | пока процесс работает | идёт остановка |
| `dnsmgr.v1.DnsWriteService` | запись принимается | до первой проверки резервного диска; резервный диск недоступен при `backup.required: true`; после `STATE_CORRUPTED`, до перезапуска |

Мониторингу стоит смотреть на write-сервис: `NOT_SERVING` у него значит, что менять DNS сейчас нельзя, хотя `list` работает. Статус падает сразу после такой ошибки и возвращается проверкой раз в `rescan_interval`.

```bash
grpcurl -plaintext -unix -d '{"service":"dnsmgr.v1.DnsWriteService"}' \
  .local/run/grpc.sock grpc.health.v1.Health/Check
```

### TCP

По умолчанию сервис слушает только unix-сокет. TCP включается в конфиге:

```yaml
listen:
  tcp_address: 127.0.0.1:50051
```

```
$ bin/dnsctl --addr 127.0.0.1:50051 list
Status:      IN_SYNC
...
```

TLS и аутентификации нет, при старте в логе `Warn` «tcp listener without tls or authentication». Слушайте только loopback или закрытую сеть.

## Логи

`log/slog` пишет в stderr. Формат задаёт `log.format` (`text` или `json`), уровень — `log.level`; `log.add_source: true` добавляет файл и строку. На уровне `debug` видна каждая RPC: метод, код, время. Главное:

| Сообщение | Уровень | Что значит |
|---|---|---|
| `dnsmgrd started` | Info | старт; в атрибутах путь `resolv.conf` и политика |
| `resolv.conf changed externally` | Info | файл переписал кто-то другой; `before`, `after`, `status` |
| `request failed` | Info / Warn / Error | запрос отклонён; `method`, `reason`, `err` |
| `resolv.conf keeps being rewritten, backing off` | Warn | `enforce` борется с DHCP-клиентом; в `hint` — как его настроить |
| `resolv.conf differs from desired at startup, applying once` | Warn | на старте файл не совпал с desired и был переписан один раз |
| `writes not accepted` / `writes accepted` | Warn / Info | изменился write health; `writes not accepted yet` (Info) — главный кластера опрашивает ведомых после старта |
| `writes open after polling followers` | Info | главный кластера опросил ведомых и открыл запись |
| `startup without followers` | Warn | главный открыл запись по `startup_peer_timeout`, не дождавшись ведомых из `missing` |
| `replicated state taken` | Info | узел принял состояние главного (или главный — ведомого на старте) |
| `cannot take the replicated state` / `replicated state taken, applying it failed` | Warn | не удалось сохранить чужое состояние / сохранено, но `resolv.conf` не записан |
| `request failed upstream` | Info | ведомый вернул клиенту ошибку главного как есть |
| `follower did not take the state` | Warn | главный не смог отправить состояние ведомому; тот догонит сам |
| `peer is not a follower` / `peer is not a primary` | Error | неверные роли в кластере, например два главных |
| `follower is ahead of primary` / `primary is behind follower` | Error | у ведомого `generation` больше, чем у главного: главный стартовал без него, desired разошлись |
| `cannot replace resolv.conf, writing in place` | Warn | bind mount или каталог только для чтения: файл пишется на месте |
| `compensating write failed, state copies diverged` | Error | запись заблокирована до перезапуска (`STATE_CORRUPTED`) |
| `cannot start` | Error | старт не удался; причина в `err` |

## Поведение процесса

- **Один экземпляр.** `dnsmgrd` берёт `flock` на `<state_dir>/dnsmgrd.lock`. Второй экземпляр не стартует: `another dnsmgrd holds the state directory`.
- **Сокет.** Оставшийся от прошлого запуска сокет заменяется. Если по этому пути лежит не сокет, старт отклоняется, файл не трогается. Права задаёт `listen.unix_socket_mode` (`0600`).
- **Остановка.** По `SIGTERM` или `SIGINT` сервис перестаёт принимать запросы, health переходит в `NOT_SERVING`, начатая запись доводится до конца. На всё отводится 10 с, затем соединения закрываются.
- **Без резервного диска.** Сервис стартует, `list` работает, запись отклоняется с `BACKUP_UNAVAILABLE`. Когда диск появится, запись снова принимается без перезапуска.

## Демо кластера

Два узла в docker compose: `node-a` — главный, `node-b` — ведомый, у каждого свои тома для состояния, резервной копии и `resolv.conf`. Сервис управляет файлом `/data/etc/resolv.conf` в томе, а не настоящим `/etc/resolv.conf` контейнера: тот смонтирован Docker'ом и нужен контейнеру для имён. Образ собирается из [`Dockerfile`](../Dockerfile), конфиги — [`deploy/compose/`](../deploy/compose/).

```bash
make demo-up
alias dc='docker compose -f deploy/compose/compose.yaml'
```

Запись на ведомом уходит главному и возвращается на ведомого рассылкой:

```
$ dc exec node-b dnsctl add 1.1.1.1
Status:      IN_SYNC
Generation:  1
Desired:     1.1.1.1
Applied:     1.1.1.1

$ dc exec node-a dnsctl list
NODE    ROLE      REACHABLE  GENERATION  STATUS
node-a  primary   yes        1           IN_SYNC
node-b  follower  yes        1           IN_SYNC

Status:      IN_SYNC
Generation:  1
Desired:     1.1.1.1
Applied:     1.1.1.1
```

Ведомый остановлен, главный продолжает писать; после старта ведомый догоняет:

```
$ dc stop node-b
$ dc exec node-a dnsctl add 8.8.8.8
Status:      IN_SYNC
Generation:  2
Desired:     1.1.1.1, 8.8.8.8
Applied:     1.1.1.1, 8.8.8.8

$ dc start node-b
$ dc exec node-b dnsctl list
NODE    ROLE      REACHABLE  GENERATION  STATUS
node-b  follower  yes        2           IN_SYNC
node-a  primary   yes        2           IN_SYNC
...
```

В логе главного, пока ведомый был остановлен, — `Warn` «follower did not take the state»; в логе ведомого после старта — «replicated state taken» с `generation=2`.

DHCP-клиент ведомого переписал файл — дрейф виден с любого узла, главный не затронут:

```
$ dc exec node-b sh -c 'echo "nameserver 9.9.9.9" > /data/etc/resolv.conf'
$ dc exec node-a dnsctl list
NODE    ROLE      REACHABLE  GENERATION  STATUS
node-a  primary   yes        2           IN_SYNC
node-b  follower  yes        2           DRIFTED
...
```

Логи — `dc logs -f`. Остановить и удалить тома — `make demo-down`. Остальные кластерные сценарии — в [Сценариях отказов](failure-scenarios.md#кластер).

## systemd

Для установки на контроллер есть юнит [`systemd/dnsmgrd.service`](../systemd/dnsmgrd.service):

```bash
install -m 0755 bin/dnsmgrd bin/dnsctl /usr/local/bin/
install -D -m 0644 my-config.yaml /etc/dnsmgr/config.yaml   # хотя бы backup.dir
install -m 0644 systemd/dnsmgrd.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now dnsmgrd
journalctl -u dnsmgrd
```

- Сокет — `/run/dnsmgr/grpc.sock`, основная копия — `/var/lib/dnsmgr`; это значения по умолчанию у `dnsctl` и в конфиге.
- Сервис работает от root, но ему оставлены только `CAP_CHOWN`, `CAP_FOWNER` и `CAP_DAC_OVERRIDE`, чтобы сохранять владельца и права `resolv.conf`. Писать можно только в `/etc` и в каталог резервного диска.
- Резервный диск подключён через `WantsMountsFor=`, а не `RequiresMountsFor=`: без диска сервис стартует и отвечает на `list`. На systemd старше 256 замените на `After=<unit монтирования>`.
- Путь резервного диска указан дважды: в `ReadWritePaths=` юнита и в `backup.dir` конфига. Меняете один — меняйте и другой.
