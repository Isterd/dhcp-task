# Архитектура dnsmgr

Требования и решения — в спеке [`specs/0001-dns-management`](specs/0001-dns-management/README.md); здесь — как это устроено в коде.

## Два состояния

- **desired** — желаемый список DNS-серверов. Источник правды, хранится сервисом.
- **applied** — `nameserver`-строки, которые реально лежат в `resolv.conf`. Читаются заново на каждый `ListServers`, кеша нет.

Статус (`IN_SYNC`, `DRIFTED`, `UNKNOWN`, `UNMANAGED`) — результат сравнения этих двух списков с учётом порядка.

## Пакеты

```
dnsctl (client/) ──gRPC──► internal/handlers/dns ──► internal/dns.Service
                                                         │        │
                                       internal/storage ◄┘        └► internal/resolvfile
                                       (primary + backup)               │
                                                                internal/resolvconf
internal/watcher ──сигнал──► internal/reconciler ──► dns.Service (Observe / Reapply / CheckWrites)
```

| Пакет | Что делает |
|---|---|
| `internal/dns` | домен: состояние, статус, правила адресов, сценарии List/Add/Remove/Observe/Reapply/Bootstrap; зависит только от своих интерфейсов `Store` и `ResolvFile` |
| `internal/storage` | две копии состояния (системный и резервный диск), checksum, `generation`, восстановление на старте, компенсирующая запись |
| `internal/fsutil/atomicwrite` | атомарная замена файла (temp + fsync + rename + fsync каталога) и запись на месте для bind mount |
| `internal/resolvconf` | разбор и сборка `resolv.conf` без потери байтов, правила glibc |
| `internal/resolvfile` | реализует порт домена `dns.ResolvFile`: чтение и разбор через `resolvconf`, отпечаток, запись `resolv.conf` по `apply_mode`; симлинк не пишется |
| `internal/watcher` | fsnotify на каталог файла, debounce, периодический rescan |
| `internal/reconciler` | реакция на изменения: `report` / `enforce` с backoff, повтор неудачного apply, write health |
| `internal/handlers/dns` | gRPC-хендлеры `DnsReadService` и `DnsWriteService` (`dns.go`), преобразование в proto (`convert.go`) |
| `internal/handlers/errmap` | единый маппинг доменных ошибок в gRPC-статус и `ErrorInfo` |
| `internal/handlers/health` | health: чтение и запись по отдельности |
| `cmd/dnsmgrd` | `main` → `internal/cli` (флаги, сигналы, коды выхода) → `internal/config` (встроенные дефолты + файл, валидация) → `internal/app` (`flock`, сборка зависимостей, жизненный цикл) → `internal/grpc` (слушатели, gRPC-сервер, интерсепторы, reflection) |
| `client/` | `dnsctl`: cobra-CLI и типизированный gRPC-клиент |

## Запись (`AddServers` / `RemoveServers`)

Всё под одним мьютексом сервиса:

1. Проверки без I/O: защёлка `STATE_CORRUPTED`, адреса, дубликаты, `max_servers`.
2. Чтение файла: симлинк → `RESOLV_CONF_UNMANAGED`; несохранённое внешнее изменение фиксируется до нашей записи.
3. Persist: primary, затем backup. Если backup упал — компенсирующая запись (прежние серверы, `generation + 2`). С этого шага протокол доводится до конца, даже если клиент отключился.
4. Apply в `resolv.conf`: меняется только блок `nameserver`, права и владелец сохраняются.
5. Ответ — итоговое состояние, как у `ListServers`.

Клиент получает OK только когда изменение лежит на обоих дисках. Ошибка apply после persist — `APPLY_FAILED` с номером `generation`: изменение сохранено, reconciler доведёт его.

## Внешние изменения

Watcher смотрит каталог `resolv.conf` (DHCP-клиент может заменить файл через rename, и watch на самом файле потерялся бы), ждёт `debounce` после последнего события и сигналит reconciler'у. Reconciler просит сервис прочитать файл: изменение считается внешним, если его отпечаток не совпадает ни с нашей последней записью, ни с последним учтённым содержимым. Дальше — политика `drift_policy`.

## Хранение на диске

`<state_dir>/state.json` и `<backup.dir>/dnsmgr/state.json` — JSON с `schema_version`, `generation`, `node_id`, `servers` и checksum. На старте побеждает валидная копия с наибольшим `generation`, вторая выравнивается, повреждённая сохраняется как `state.json.corrupt-<ts>`. Если копию нельзя прочитать или она от более новой версии, старт отклоняется: начать с пустого списка значило бы затереть её следующей записью.
