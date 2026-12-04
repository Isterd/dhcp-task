# Конфигурация и эксплуатация dnsmgrd

Конфиг — YAML, путь задаётся флагом `--config` (по умолчанию `/etc/dnsmgr/config.yaml`). Неизвестный ключ или невалидное значение — отказ старта с понятной ошибкой. Дефолты с комментариями — [`cmd/dnsmgrd/internal/config/default_config.yaml`](../cmd/dnsmgrd/internal/config/default_config.yaml): единственное место, где они заданы; файл пользователя накладывается на них по ключам. Ключ без значения или с пустой строкой берёт дефолт; `0` и `false` его перекрывают. Ключи — как в таблице (`max_servers`) или в lowerCamelCase (`maxServers`). Пример для локального запуска — [`configs/local.yaml`](../configs/local.yaml). Полное описание полей и правил проверки генерируется из `config.proto` — [справочник конфига](gen/config/dnsmgr_config.md).

| Ключ | По умолчанию | Смысл |
|---|---|---|
| `node_id` | hostname | идентификатор узла, пишется в состояние |
| `max_servers` | `3` | максимум серверов, 1..3 (glibc использует первые три) |
| `resolv_conf_path` | `/etc/resolv.conf` | управляемый файл |
| `apply_mode` | `auto` | `auto` — rename, при bind mount (`EBUSY`/`EXDEV`/`EROFS`) — запись на месте; `rename`; `inplace` |
| `bootstrap_from_resolv_conf` | `false` | при первом старте взять серверы из файла как `generation = 1`, файл не трогать |
| `state_dir` | `/var/lib/dnsmgr` | основная копия состояния (системный диск) |
| `backup.dir` | — (обязательно) | точка монтирования резервного диска; копия лежит в `<dir>/dnsmgr/` |
| `backup.required` | `true` | без backup запись отклоняется с `BACKUP_UNAVAILABLE` |
| `backup.require_mountpoint` | `true` | backup доступен, только если `dir` — точка монтирования |
| `drift_policy` | `report` | `report` — показывать расхождение; `enforce` — возвращать desired с backoff 1 с → ×2 → 5 мин |
| `debounce` | `0.2s` | пауза после последнего события FS перед чтением файла |
| `rescan_interval` | `30s` | полное перечитывание файла и проверка backup |
| `listen.unix_socket` | `/run/dnsmgr/grpc.sock` | сокет gRPC |
| `listen.unix_socket_mode` | `"0600"` | права сокета (строкой, чтобы YAML не испортил восьмеричное число) |
| `listen.tcp_address` | пусто | TCP-слушатель без TLS и аутентификации; по умолчанию выключен |
| `listen.reflection` | `false` | gRPC reflection |
| `log.level` / `log.format` | `info` / `text` | `debug`/`info`/`warn`/`error`; `text`/`json` |

## systemd

Юнит — [`systemd/dnsmgrd.service`](../systemd/dnsmgrd.service). Важное:

- `WantsMountsFor=/mnt/backup` и `ReadWritePaths=/etc -/mnt/backup`: сервис стартует и без резервного диска. Чтение работает, запись отклоняется с `BACKUP_UNAVAILABLE`, health `dnsmgr.v1.DnsWriteService` — `NOT_SERVING`. Диск смонтировали — запись снова принимается без рестарта.
- **Путь backup указан дважды — в юните и в конфиге. Меняете один — меняйте и другой.**
- На systemd старше 256 нет `WantsMountsFor=`: замените на `After=<unit монтирования>` без `Requires=`.
- `/etc` открыт на запись целиком: rename поверх `resolv.conf` требует записи в каталог.

## Health

`grpc.health.v1.Health/Check`:

- `dnsmgr.v1.DnsReadService` — всегда `SERVING`;
- `dnsmgr.v1.DnsWriteService` — `NOT_SERVING` до первой проверки backup после старта, пока недоступен обязательный backup и после `STATE_CORRUPTED`. Падает сразу, как только запись получила такую ошибку; возвращается периодической проверкой (`rescan_interval`);
- `""` — общий статус процесса.

## Когда DHCP-клиент перетирает resolv.conf

`dnsctl list` показывает `DRIFTED` и время внешнего изменения, в логе — серверы до и после. Сервис не правит конфигурацию DHCP-клиента; чтобы тот оставил DNS в покое:

| Клиент | Что сделать |
|---|---|
| dhclient | `supersede domain-name-servers ...;` или убрать `domain-name-servers` из `request` в `dhclient.conf` |
| NetworkManager | `[main] dns=none` в `NetworkManager.conf` |
| dhcpcd | `nohook resolv.conf` в `dhcpcd.conf` |
| systemd-networkd | `[DHCPv4] UseDNS=no` |

Если `resolv.conf` — симлинк (systemd-resolved, resolvconf), файлом владеет другая подсистема: статус `UNMANAGED`, запись отклоняется с `RESOLV_CONF_UNMANAGED`.

## Восстановление

- **Заменили системный диск.** На старте состояние восстанавливается из резервной копии, основная переписывается.
- **Резервный диск подключили после старта с пустым системным диском.** Запись отвечает `STATE_CORRUPTED`, чтобы не затереть более новую копию; перезапустите сервис — он загрузит её.
- **`STATE_CORRUPTED` после сбоя компенсирующей записи.** Запись заблокирована до рестарта; после рестарта побеждает копия с наибольшим `generation`, повреждённые лежат рядом как `state.json.corrupt-<ts>`.
