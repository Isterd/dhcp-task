# dnsctl

```
dnsctl list [-o table|json]
dnsctl add ADDRESS...
dnsctl remove ADDRESS...
```

Глобальные флаги: `--socket` (по умолчанию `/run/dnsmgr/grpc.sock`), `--addr host:port` (TCP, вместо `--socket`), `--timeout` (по умолчанию `5s`), `-o table|json`.

`add` и `remove` атомарны: применяются все адреса или ни один. `add` дописывает в конец в порядке аргументов. Ответ — итоговое состояние, как у `list`.

`dnsctl` вызывает gRPC API `dnsmgrd`; поля ответа (`DnsState`), коды ошибок и `ErrorReason` — в сгенерированном [справочнике API](gen/proto/dnsmgr_api.md).

```
$ dnsctl list
Status:           DRIFTED
Generation:       3
Desired:          10.0.0.1
Applied:          192.0.2.1
External change:  2026-12-03T09:59:00Z

WARNING: resolv.conf differs from desired: file has 192.0.2.1; expected 10.0.0.1
```

| Статус | Значит |
|---|---|
| `IN_SYNC` | файл совпадает с desired |
| `DRIFTED` | файл отличается: другие серверы, больше трёх, некорректная строка или незавершённый apply |
| `UNKNOWN` | файла нет, он не читается или desired ещё не задан |
| `UNMANAGED` | файл — симлинк, им управляет другая подсистема |

## Ошибки и коды выхода

| Код | Когда |
|---|---|
| `0` | успех |
| `1` | ошибка операции: ответ сервера (в том числе отказ в адресе), сервер недоступен |
| `2` | ошибка использования, найденная до вызова сервера: флаги, число аргументов, адрес не IP |

| Сообщение | Причина |
|---|---|
| `already in the list` / `not in the list` | адрес уже есть / его нет |
| `too many servers` | больше `max_servers` |
| `backup disk unavailable, nothing changed` | резервный диск недоступен |
| `resolv.conf is managed by another subsystem` | файл — симлинк |
| `saved (generation N), but not applied` | изменение сохранено, файл не записан; сервис повторит |
| `writes are blocked until dnsmgrd restarts` | копии состояния разошлись |
| `no answer in time; a write may still have been applied` | таймаут: проверьте `dnsctl list` |
