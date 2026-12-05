# CLI `dnsctl`

```
dnsctl list [-o table|json]
dnsctl add ADDRESS...
dnsctl remove ADDRESS...
```

`dnsctl` ходит по gRPC в `dnsmgrd` на том же контроллере. Поля ответа и коды ошибок API — в [справочнике API](gen/proto/dnsmgr_api.md).

## Флаги

| Флаг | По умолчанию | Смысл |
|---|---|---|
| `--socket PATH` | `/run/dnsmgr/grpc.sock` | unix-сокет `dnsmgrd`; относительный путь тоже работает |
| `--addr HOST:PORT` | — | TCP вместо сокета, если в сервисе включён `listen.tcp_address` |
| `--timeout D` | `5s` | сколько ждать ответа; должен быть больше нуля |
| `-o table\|json` | `table` | формат вывода |

## Команды

- `list` — desired, applied, статус. Файл перечитывается на каждый вызов.
- `add` — дописывает адреса в конец desired в порядке аргументов и применяет их к файлу.
- `remove` — удаляет адреса.

В кластере `add` и `remove` на ведомом пересылаются главному, и ответ — ответ главного. `add` и `remove` атомарны: применяются все адреса или ни один. Ответ — итоговое состояние, как у `list`. Адреса — IPv4 или IPv6, с зоной (`fe80::1%eth0`) тоже; дубликаты, multicast, `0.0.0.0` и IPv4-mapped IPv6 отклоняются. Больше `max_servers` (по умолчанию 3) — ошибка: glibc использует только первые три.

## Вывод

Таблица:

```
$ dnsctl list
Status:           DRIFTED
Generation:       3
Desired:          10.0.0.1
Applied:          192.0.2.1
External change:  2026-12-03T09:59:00Z

WARNING: resolv.conf differs from desired: file has 192.0.2.1; expected 10.0.0.1
```

```
$ dnsctl list
Status:      UNMANAGED
Generation:  3
Desired:     10.0.0.1
Applied:     127.0.0.53

NOTE: resolv.conf is a symlink to /run/systemd/resolve/stub-resolv.conf; likely systemd-resolved; dnsmgr does not write it.
```

В кластере таблица начинается со строки на каждый узел, ответивший узел — первым. Ниже — desired и applied ответившего узла:

```
$ dnsctl list
NODE    ROLE      REACHABLE  GENERATION  STATUS
ctrl-a  primary   yes        3           IN_SYNC
ctrl-b  follower  yes        3           DRIFTED

Status:      IN_SYNC
Generation:  3
Desired:     10.0.0.1
Applied:     10.0.0.1
```

Недоступный узел — `no` и прочерки. Ведомый с меньшим `generation`, чем у главного, ещё не догнал его. В `-o json` узлы — массив `nodes` с `node_id`, `role`, `reachable` и `state`.

JSON, для скриптов:

```
$ dnsctl list -o json
{
  "desired": [
    "10.0.0.1"
  ],
  "applied": [
    "192.0.2.1"
  ],
  "status": "DRIFTED",
  "status_reason": "file has 192.0.2.1; expected 10.0.0.1",
  "generation": 3,
  "last_external_change_at": "2026-12-03T09:59:00Z",
  "observed_at": "2026-12-03T10:00:00Z"
}
```

| Статус | Значит |
|---|---|
| `IN_SYNC` | файл совпадает с desired |
| `DRIFTED` | файл отличается: другие серверы, больше трёх, некорректная строка или незавершённое применение |
| `UNKNOWN` | файла нет, он не читается или desired ещё не задан |
| `UNMANAGED` | файл — симлинк, им управляет другая подсистема |

## Коды выхода

| Код | Когда |
|---|---|
| `0` | успех |
| `1` | ошибка операции: отказ сервера, в том числе в адресе; сервер недоступен; таймаут |
| `2` | ошибка использования, найденная до вызова сервера: флаги, число аргументов, адрес не IP |

## Типовые ошибки

Сообщение — одно предложение, выбранное по `ErrorReason` ответа.

| Сообщение (после `dnsctl: `) | Причина | Что делать |
|---|---|---|
| `already in the list` / `not in the list` | адрес уже есть / его нет | проверить `dnsctl list` |
| `invalid servers[1].address: ...` | сервер отклонил адрес: multicast, `0.0.0.0`, IPv4-mapped | исправить адрес |
| `4 servers, max 3: too many servers` | больше `max_servers` | сначала удалить лишний |
| `backup disk unavailable, nothing changed` | резервный диск не смонтирован или не пишется | смонтировать; запись примется без перезапуска |
| `resolv.conf is managed by another subsystem` | файл — симлинк | DNS задаётся в той подсистеме (systemd-resolved, resolvconf) |
| `saved (generation N), but not applied` | изменение сохранено, файл не записан | ничего: сервис повторит; причина — в логе |
| `state copies diverged, writes are blocked until dnsmgrd restarts` | копии состояния разошлись (`STATE_CORRUPTED`) | `systemctl restart dnsmgrd` |
| `the cluster primary cannot take the write now` | ведомый не дозвался главного, или главный после старта ещё опрашивает ведомых. Если связь оборвалась посреди пересланной записи, она могла пройти | `dnsctl list`: доступен ли главный; при отказе главного — [ручная смена](configuration.md#если-главный-отказал) |
| `not possible in this node's cluster role` | неверные роли: оба узла `follower` или запись пришла не туда | проверить `cluster.role` на обоих узлах |
| `dnsmgrd is not reachable` | нет сокета или сервис не запущен | `systemctl status dnsmgrd`, проверить `--socket` |
| `no answer in time; a write may still have been applied` | таймаут | проверить `dnsctl list`, прежде чем повторять |
