# Запуск

## systemd

Юнит — [`systemd/dnsmgrd.service`](../systemd/dnsmgrd.service). Установка:

```bash
install -m 0755 bin/dnsmgrd /usr/local/bin/dnsmgrd
install -m 0755 bin/dnsctl  /usr/local/bin/dnsctl
install -d /etc/dnsmgr && install -m 0644 my-config.yaml /etc/dnsmgr/config.yaml
install -m 0644 systemd/dnsmgrd.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now dnsmgrd
```

Конфиг должен задать хотя бы `backup.dir`, см. [Конфигурация](configuration.md).

### Пользователь и права

Сервис работает от `root`, но с урезанным набором прав:

| Настройка | Зачем |
|---|---|
| `CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE` | сохранить владельца и права `resolv.conf` при замене через rename; больше ничего |
| `NoNewPrivileges=yes`, `ProtectHome=yes`, `PrivateTmp=yes` | обычный хардинг |
| `ProtectSystem=strict` + `ReadWritePaths=/etc -/mnt/backup` | вся ФС только для чтения, кроме каталога `resolv.conf` и резервного диска. Пишется весь `/etc`: rename поверх `resolv.conf` требует записи в каталог |
| `StateDirectory=dnsmgr` (`0750`) | `/var/lib/dnsmgr` — основная копия состояния и `dnsmgrd.lock` |
| `RuntimeDirectory=dnsmgr` | `/run/dnsmgr` — каталог сокета, удаляется при остановке |
| `Restart=on-failure` | после падения (например, при ошибке fsnotify) сервис перезапускается |

**Путь резервного диска задан дважды: в `ReadWritePaths=` юнита и в `backup.dir` конфига. Меняете один — меняйте и другой.**

### Резервный диск

- `WantsMountsFor=/mnt/backup` упорядочивает старт после монтирования, но **не требует** его. Сервис стартует и без резервного диска: чтение работает, запись отклоняется с `BACKUP_UNAVAILABLE`. Когда диск смонтируют, запись снова принимается без перезапуска, на следующей проверке (`rescan_interval`). `RequiresMountsFor=` здесь не подходит: без диска сервис не стартовал бы, и `list` тоже был бы недоступен.
- На systemd старше 256 нет `WantsMountsFor=`. Замените на `After=<unit монтирования>` без `Requires=`.
- По умолчанию (`backup.require_mountpoint: true`) копия считается доступной, только если `backup.dir` — точка монтирования. Иначе сервис писал бы «резервную» копию на системный диск в пустой каталог.
- Сам `backup.dir` сервис не создаёт; копия лежит в `<backup.dir>/dnsmgr/state.json`.

### Сокет

- `listen.unix_socket`, по умолчанию `/run/dnsmgr/grpc.sock`, права `listen.unix_socket_mode` (`0600`): ходить в сервис может только root.
- Оставшийся от прошлого запуска сокет заменяется. Если по этому пути лежит не сокет, старт отклоняется, файл не трогается.
- TCP (`listen.tcp_address`) выключен по умолчанию: он без TLS и аутентификации, при включении в логе `Warn`.

### Один экземпляр

`dnsmgrd` берёт `flock` на `<state_dir>/dnsmgrd.lock`. Второй экземпляр на том же `state_dir` не стартует: `another dnsmgrd holds the state directory`.

### Остановка

По `SIGTERM` сервис перестаёт принимать запросы, health переходит в `NOT_SERVING`, начатая запись доводится до конца. На корректную остановку отводится 10 с, затем соединения закрываются.

## Health

`grpc.health.v1.Health/Check` знает три сервиса:

| Сервис | `SERVING` | `NOT_SERVING` |
|---|---|---|
| `""` | процесс работает | идёт остановка |
| `dnsmgr.v1.DnsReadService` | всегда, пока процесс работает | идёт остановка |
| `dnsmgr.v1.DnsWriteService` | запись принимается | см. ниже |

`DnsWriteService` в `NOT_SERVING`:
- до первой проверки резервного диска после старта;
- пока недоступен обязательный резервный диск (`backup.required: true`);
- после `STATE_CORRUPTED`: копии состояния разошлись, запись заблокирована до перезапуска.

Статус падает сразу, как только запись получила такую ошибку, и возвращается периодической проверкой раз в `rescan_interval`. Мониторингу стоит смотреть именно на write-сервис: `NOT_SERVING` у него означает, что изменить DNS сейчас нельзя, хотя `dnsctl list` работает.

С включённым `listen.reflection` health можно спросить через `grpcurl`:

```bash
grpcurl -plaintext -unix /run/dnsmgr/grpc.sock grpc.health.v1.Health/Check
grpcurl -plaintext -unix -d '{"service":"dnsmgr.v1.DnsWriteService"}' \
  /run/dnsmgr/grpc.sock grpc.health.v1.Health/Check
```

## Логи

`log/slog` в stderr, то есть в journald: `journalctl -u dnsmgrd`. Формат `log.format` (`text` или `json`), уровень `log.level`. Важные сообщения:

| Сообщение | Уровень | Что значит |
|---|---|---|
| `resolv.conf changed externally` | Info | кто-то переписал файл; атрибуты `before`, `after`, `status` |
| `resolv.conf keeps being rewritten, backing off` | Warn | `enforce` борется с DHCP-клиентом; в `hint` — как его настроить |
| `resolv.conf differs from desired at startup, applying once` | Warn | на старте файл не совпал с desired и был переписан один раз |
| `writes not accepted` / `writes accepted` | Warn / Info | write health изменился |
| `cannot replace resolv.conf, writing in place` | Warn | bind mount или каталог только для чтения: файл пишется на месте |
| `compensating write failed, state copies diverged` | Error | запись заблокирована до перезапуска (`STATE_CORRUPTED`) |
| `cannot start` | Error | старт не удался; в `err` — причина |

## Локальный запуск

Без root и системных путей: всё под `./.local/`.

```bash
make run-local                                        # терминал 1
bin/dnsctl --socket .local/run/grpc.sock list         # терминал 2
bin/dnsctl --socket .local/run/grpc.sock add 1.1.1.1
```

`make run-local` создаёт `.local/{etc,state,backup,run}` и стартовый `.local/etc/resolv.conf`, затем запускает `dnsmgrd` с [`configs/local.yaml`](../configs/local.yaml): `require_mountpoint: false`, уровень `debug`, reflection включён. `make clean` удаляет `.local/`. Как воспроизвести отказы на этом стенде — в [Сценариях отказов](failure-scenarios.md).
