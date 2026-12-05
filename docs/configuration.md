# Конфигурация

Конфиг — YAML, путь задаёт флаг `--config` (по умолчанию `/etc/dnsmgr/config.yaml`). Полный список полей, дефолты и правила проверки — в [справочнике конфига](gen/config/dnsmgr_config.md), он генерируется из `config.proto`. Здесь — как выбирать значения.

## Как читается файл

- Дефолты лежат в [`cmd/dnsmgrd/internal/config/default_config.yaml`](../cmd/dnsmgrd/internal/config/default_config.yaml), он встроен в бинарник. Файл пользователя накладывается на них по ключам, поэтому писать стоит только то, что отличается.
- Ключ без значения или с пустой строкой берёт дефолт; `0` и `false` его перекрывают.
- Ключи пишутся как в справочнике (`max_servers`) или в lowerCamelCase (`maxServers`). Один ключ в двух написаниях — ошибка.
- Значения enum — короткие (`info`, `enforce`, `inplace`) или полные (`LOG_LEVEL_INFO`). На неизвестное значение сервис называет поле и перечисляет допустимые: `log.level: unknown value "verbose", allowed: debug, info, warn, error`.
- Неизвестный ключ или невалидное значение — отказ старта с кодом 1.
- Единственный обязательный ключ — `backup.dir`.

## `drift_policy`: report или enforce

| | `report` (по умолчанию) | `enforce` |
|---|---|---|
| Внешнее изменение `resolv.conf` | показывается в `dnsctl list` (`DRIFTED`, время изменения) и в логе | то же, и desired возвращается в файл |
| DHCP-клиент переписывает файл снова и снова | ничего не происходит | интервалы растут 1 с → ×2 → 5 мин, в логе `Warn` с подсказкой, как настроить клиент |
| Когда выбирать | DHCP-клиент на контроллере может законно менять DNS, и решать должен человек | DNS задаёт только оператор, а DHCP-клиент нельзя или некогда перенастроить |

Сервис не трогает конфигурацию DHCP-клиента. Правильное решение при постоянном дрейфе — запретить клиенту писать DNS:

| Клиент | Что сделать |
|---|---|
| dhclient | `supersede domain-name-servers ...;` или убрать `domain-name-servers` из `request` в `dhclient.conf` |
| NetworkManager | `[main] dns=none` в `NetworkManager.conf` |
| dhcpcd | `nohook resolv.conf` в `dhcpcd.conf` |
| systemd-networkd | `[DHCPv4] UseDNS=no` |

При любой политике незавершённое применение собственной записи (`APPLY_FAILED`) повторяется. Пустой desired поверх файла с серверами автоматически не применяется.

## `apply_mode`

| Значение | Как пишется файл | Когда выбирать |
|---|---|---|
| `auto` (по умолчанию) | rename; при `EBUSY`/`EXDEV`/`EROFS` — на месте, с одним `Warn` | почти всегда |
| `rename` | только атомарный rename; bind mount — ошибка `APPLY_FAILED` | нужно гарантировать, что читатель никогда не увидит полузаписанный файл |
| `inplace` | всегда truncate + write | `resolv.conf` заведомо bind mount (контейнер), предупреждение в логе не нужно |

Если `resolv.conf` — симлинк (systemd-resolved, resolvconf), сервис в него не пишет ни в каком режиме: статус `UNMANAGED`, запись отклоняется с `RESOLV_CONF_UNMANAGED`.

## Резервный диск: `backup.*`

- `backup.dir` — точка монтирования резервного диска. Копия лежит в `<dir>/dnsmgr/state.json`; сам `dir` сервис не создаёт. Этот же путь указан в `ReadWritePaths=` юнита, см. [Запуск](execution.md#systemd).
- `backup.require_mountpoint: true` (по умолчанию): копия доступна, только если `dir` — точка монтирования, то есть у него другой `st_dev`, чем у родителя. Без этого несмонтированный диск выглядел бы как пустой каталог на системном диске, и «резервная» копия пропала бы вместе с ним. Отключайте только для тестов и локального стенда.
- `backup.required: true` (по умолчанию): без доступного backup запись отклоняется с `BACKUP_UNAVAILABLE`, write health `NOT_SERVING`. `false` — запись идёт только в primary с `Warn`, а когда диск вернётся, копия выравнивается. Это ослабляет главную гарантию: изменение, сделанное без backup, потеряется вместе с системным диском.

## `node_id`

Пишется в каждую копию состояния. По умолчанию — hostname. Задайте явно, если hostname контроллера может смениться: он понадобится, чтобы отличать узлы, когда появится кластер.

## `bootstrap_from_resolv_conf`

При первом старте, когда нет ни одной валидной копии состояния, серверы из `resolv.conf` (не больше `max_servers`) становятся desired с `generation = 1`, а сам файл не переписывается. Включайте при установке на работающий контроллер, чтобы не начинать с пустого desired. Если копии состояния уже есть, флаг ничего не делает.

## Примеры

Обычная установка: DHCP-клиент настроен не трогать DNS, сервис только сообщает о расхождениях.

```yaml
backup:
  dir: /mnt/backup
bootstrap_from_resolv_conf: true
```

DNS задаёт только оператор, DHCP-клиент перенастроить нельзя.

```yaml
backup:
  dir: /mnt/backup
drift_policy: enforce
```

Контейнер с bind-mounted `resolv.conf` и логами для сборщика.

```yaml
apply_mode: inplace
state_dir: /data/dnsmgr
backup:
  dir: /backup
log:
  format: json
```

Отладка на стенде: подробный лог с местом вызова, reflection для `grpcurl`.

```yaml
backup:
  dir: /mnt/backup
listen:
  reflection: true
log:
  level: debug
  add_source: true
```

Локальный запуск без root — [`configs/local.yaml`](../configs/local.yaml), с ним запускается локальный стенд, см. [Запуск](execution.md#локальный-стенд).
