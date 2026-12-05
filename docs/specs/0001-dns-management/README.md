# 0001. Управление DNS-серверами на контроллере СХД

Статус: согласовано (2026-12-02)

## Контекст

Оператор СХД управляет списком DNS-серверов (строки `nameserver` в `/etc/resolv.conf`) через CLI `dnsctl`. CLI ходит по gRPC в демон `dnsmgrd` на том же контроллере. Операции: посмотреть, добавить, удалить.

Исходные ограничения (из исходного ТЗ):
- настройки переживают отказ системного диска; есть резервный диск, смонтированный в известный каталог;
- на контроллере может работать DHCP-клиент, который в любой момент перезаписывает `resolv.conf`. Присылает ли DHCP-сервер DNS, мы не знаем и не контролируем;
- если файл изменён не нами, GET не показывает устаревшие данные.

Вне рамок этапа:
- кластер из двух узлов (только задел: `generation`, `node_id`, интерфейс хранилища, расширяемая модель ответа);
- изменение конфигурации DHCP-клиента — сервис только обнаруживает и сообщает;
- аутентификация и TLS (см. «Ограничения»);
- e2e-тесты.

Допущения:
- A1. Один экземпляр `dnsmgrd` на контроллер. Обеспечивается `flock` на `<state_dir>/dnsmgrd.lock`: второй экземпляр не стартует (REQ-12).
- A2. Резервный диск смонтирован в `backup.dir`; если точки монтирования нет — backup недоступен, а не «пустой».
- A3. Каталог `resolv.conf` существует на старте сервиса.
- A4. Резолвер — glibc: `MAXNS = 3`, автоматическая перечитка изменённого файла (скилл `resolv-conf` §1).

![C1 — контекст](diagrams/c1-context.svg)

Исходник: [c1-context.puml](diagrams/c1-context.puml)

## Терминология

| Термин | Определение |
|---|---|
| desired | Список серверов, который задал оператор. Хранится у нас (primary + backup), источник правды |
| applied | Список валидных `nameserver` из `resolv.conf` в порядке файла, прочитанный в момент запроса |
| generation | `uint64`, номер версии desired; каждая успешная запись `+1`, компенсирующая `+2`; никогда не уменьшается и не переиспользуется |
| отпечаток файла | sha256 содержимого `resolv.conf`; для отсутствующего файла — специальное значение `absent` |
| `ourHash` | отпечаток последнего содержимого, которое записал сервис |
| `seenHash` | отпечаток последнего учтённого содержимого (нашего или внешнего) |
| внешнее изменение | отпечаток файла ≠ `ourHash` и ≠ `seenHash` |
| дрейф | applied ≠ desired (семантически, с учётом порядка), в файле больше 3 `nameserver` или есть некорректная строка `nameserver` |
| primary / backup | копия состояния на системном диске (`<state_dir>/state.json`) / на резервном (`<backup.dir>/dnsmgr/state.json`) |
| debounce | пауза после последнего события FS, после которой файл читается (по умолчанию 200 мс) |

## Требования

Нумерация стабильна. REQ-1…REQ-11 — из промпта этапа 1, смысл не менялся; REQ-12 и REQ-13 добавлены из §5–§6 промпта (Q3).

### REQ-1. Операции list / add / remove
`dnsctl list`, `dnsctl add <addr>...`, `dnsctl remove <addr>...` вызывают `DnsReadService.ListServers`, `DnsWriteService.AddServers`, `DnsWriteService.RemoveServers`. `add` и `remove` принимают один и более адресов и применяются атомарно: либо все адреса запроса, либо ни один (desired и `generation` не меняются).
- Критерии приёмки:
  - `add a b` к пустому списку даёт desired `[a, b]` в порядке запроса, `generation` +1 ровно один раз;
  - `add a b`, где `b` уже есть, → `ALREADY_EXISTS`, desired не изменён;
  - `remove a c`, где `c` нет, → `NOT_FOUND`, desired не изменён;
  - шаги записи выполняются в порядке «Потока записи»; при ошибке persist in-memory состояние и файл не меняются;
  - ответ write-метода содержит итоговое состояние (как у `ListServers`);
  - две параллельные записи сериализуются, итог содержит обе.
- Проверка: `internal/dns` `TestService_Add`, `TestService_Remove`, `TestService_Add_writeOrder` (записывающий fake: проверки → precheck → save → apply), `TestService_Add_persistFails`, `TestService_concurrentWrites`; `internal/handlers/dns` `TestWriteService_AddRemove`; `internal/handlers/errmap` `TestToStatus_reasons`; `client/internal/cli` `TestCLI_addRemove`.

### REQ-2. GET не показывает устаревшие данные
`ListServers` на каждый вызов перечитывает `resolv.conf` (без кеша) и возвращает: `desired`, `applied`, `status` (`IN_SYNC` / `DRIFTED` / `UNKNOWN` / `UNMANAGED` — Q1), `status_reason`, `generation`, `last_external_change_at`, `observed_at`.
- Критерии приёмки:
  - файл изменён снаружи → ближайший `ListServers` показывает новые applied и статус, даже если watcher ещё не сработал;
  - статус вычисляется по таблице «Поток чтения», в порядке приоритета, для каждой строки таблицы есть тест;
  - больше 3 `nameserver` в файле → `DRIFTED`, причина называет игнорируемые glibc адреса, даже если первые 3 совпадают;
  - файла нет / не читается → `UNKNOWN` с причиной, RPC не падает.
- Проверка: `internal/dns` `TestService_List` (таблица статусов); `internal/handlers/dns` `TestReadService_List`.

### REQ-3. Детект внешних изменений
Изменение `resolv.conf`, сделанное не сервисом, обнаруживается (отпечаток ≠ `ourHash` и ≠ `seenHash`), фиксируется (`last_external_change_at`; в лог — nameserver'ы до и после) и логируется на уровне `Info`. Это касается и изменений, которые не трогают `nameserver` (статус тогда остаётся `IN_SYNC`), и удаления файла (причина «файл удалён»).
- Критерии приёмки:
  - каждый режим таблицы скилла `dhcp-simulator` фиксируется ровно один раз после settle;
  - собственная запись сервиса не фиксируется как внешняя;
  - частичная запись на месте (`inplace`, partial) даёт одно изменение, промежуточное пустое состояние не фиксируется — в том числе если в паузе пришёл `ListServers`;
  - DHCP записал то же содержимое, что и в прошлый раз, после нашего reapply → изменение фиксируется снова;
  - внешнее изменение, случившееся до нашей записи и ещё не обработанное (окно debounce), фиксируется до того, как мы перезапишем файл;
  - пропущенное событие FS ловится периодическим rescan (`rescan_interval`, по умолчанию 30 с), переполнение/ошибка fsnotify вызывает немедленный rescan;
  - повторный rescan того же внешнего содержимого не фиксирует изменение повторно.
- Проверка: `internal/watcher` `TestWatcher_modes` (реальный fsnotify, `Eventually`; тег `integration`), `TestWatcher_partialWrite`, `TestWatcher_rescan`, `TestWatcher_overflow`; `internal/dns` `TestService_Observe/*` (own_write, no_dns, external_after_own, identical_content_after_reapply, deleted), `TestService_listDuringPartialWrite`; `internal/dns` `TestService_Add_externalChangeBeforeWrite`; ручные рецепты `docs/failure-scenarios.md`.

### REQ-4. Политика дрейфа
`drift_policy: report` (по умолчанию) — дрейф только показывается и логируется. `drift_policy: enforce` — после debounce сервис возвращает в файл desired; если файл перетирается снова и снова, задержка перед повторным применением растёт экспоненциально (1 с → ×2 → максимум 5 мин) и сбрасывается после 5 мин без внешних изменений. Если файл стал симлинком — не применяем (REQ-9).
- Критерии приёмки:
  - `report`: при дрейфе файл не трогается;
  - `enforce`: после `rename`, `inplace`, `wipe-dns`, `delete-create` файл в течение debounce + текущей задержки снова содержит desired;
  - `enforce` + `flap` (в том числе каждый раз одинаковым содержимым): интервалы между повторными применениями растут; в лог `Warn` пишется счётчик и вероятные виновники (таблица `resolv-conf` §3);
  - перед каждым reapply статус перепроверяется под мьютексом: симлинк, появившийся во время ожидания backoff, не перезаписывается;
  - пока `generation = 0` (desired не задан), `enforce` ничего не применяет;
  - на старте при `generation > 0` и дрейфе desired применяется один раз при любой политике (Q7); при `report` дальше файл не трогается.
- Проверка: `cmd/dnsmgrd/internal/app` `TestApp_startWithDrift`; `internal/reconciler` `TestReconciler_report`, `TestReconciler_enforce/{drifted,deleted}`, `TestReconciler_enforceModes` (по режимам DHCP), `TestReconciler_enforceBackoff/rewritten`; `internal/dns` `TestService_Observe/identical_content_after_reapply`, `TestReconciler_symlinkDuringBackoff`, `TestReconciler_generationZero` (synctest).

### REQ-5. Отказ системного диска
Состояние хранится в двух копиях: primary и backup. Клиент получает OK только после записи обеих. На старте читаются обе, выбирается валидная копия с наибольшим `generation`, вторая восстанавливается из неё; невалидная копия сохраняется как `state.json.corrupt-<unix-ts>`. Формат и протокол — скилл `fs-durability` §3–§5.
- Критерии приёмки:
  - каждый случай `fs-durability` §7 (обрыв на любом шаге, устаревшая/битая/отсутствующая копия, одинаковый `generation` с разным содержимым, новая `schema_version`, неизвестное поле, слишком большой файл);
  - после потери primary (каталог пуст) старт восстанавливает desired из backup и переписывает primary;
  - `generation` на диске не уменьшается ни в одном сценарии, включая запись после компенсации и backup, смонтированный после старта;
  - нечитаемая копия (`EIO`, `EACCES`) и копия новой `schema_version` не переписываются; если валидной копии нет, старт отклоняется;
  - после любого пути ошибки не остаётся `*.tmp`.
- Проверка: `internal/fsutil/atomicwrite` `TestWriter_*`; `internal/storage` `TestStore_Load/*`, `TestStore_Load_crash/*`, `TestStore_Load_refuses/*`, `TestStore_Save_backupAhead`, `TestStore_Save_*`, `TestStore_Save_afterCompensation` (backup упал, затем успешная запись → `N+3` в обеих копиях).

### REQ-6. Недоступный backup
Backup недоступен, если `backup.dir` не существует, не каталог, не доступен на запись (проба `CreateTemp` + удаление) или (при `require_mountpoint: true`) не является точкой монтирования.

При `backup.required: true` (по умолчанию):
- запись отклоняется с `BACKUP_UNAVAILABLE` до изменения чего-либо;
- чтение работает;
- health `dnsmgr.v1.DnsWriteService` → `NOT_SERVING`, пока backup недоступен.

Если запись backup упала после записи primary (в том числе `ENOSPC`, который проба не ловит), выполняется компенсирующая запись (`fs-durability` §5): primary с прежними серверами и `generation + 2`, in-memory = прежние серверы с `generation + 2`, клиенту `BACKUP_UNAVAILABLE`. Если упала и компенсация — `STATE_CORRUPTED`: это состояние **защёлкивается** до рестарта, все write-RPC отвечают `STATE_CORRUPTED`, write health `NOT_SERVING`, возврат backup его не снимает.

При `backup.required: false` запись идёт только в primary с `Warn`, write health остаётся `SERVING`. Когда backup снова доступен, периодическая проверка (раз в `rescan_interval`, под мьютексом записи) переписывает устаревшую копию backup из primary.

Systemd-юнит стартует и при отсутствующем каталоге backup (REQ-12).
- Критерии приёмки:
  - `backup.dir` отсутствует → `AddServers` = `FailedPrecondition` + `BACKUP_UNAVAILABLE`, файлы не изменились, `ListServers` работает, write health `NOT_SERVING`; backup вернулся → `SERVING` без рестарта;
  - компенсация: primary содержит прежние серверы с `generation = N + 2`, рестарт не воскрешает отклонённое изменение, следующая успешная запись получает `N + 3`;
  - после `STATE_CORRUPTED` любая запись → `STATE_CORRUPTED`, даже если backup вернулся;
  - `required: false` → OK, `Warn`, write health `SERVING`; после возврата backup копия выровнена.
- Проверка: `internal/storage` `TestStore_Save_backupFails`, `TestStore_Save_compensationFails`, `TestStore_Available`, `TestStore_HealBackup`; `internal/dns` `TestService_Add_backupUnavailable`, `TestService_Add_afterStateCorrupted`; `internal/handlers/health` `TestHealth_write`; `internal/handlers/dns` `TestWriteService_healthAfterFailure`; `cmd/dnsmgrd/internal/app` `TestApp_loadFails`.

### REQ-7. Бережная правка resolv.conf
Сервис меняет только блок `nameserver`: новые строки ставятся на место первой существующей `nameserver`, остальные `nameserver` удаляются; если их не было — дописываются в конец. Все прочие строки (`search`, `domain`, `options`, комментарии, пустые строки, CRLF, отсутствие финального `\n`) сохраняются байт в байт. Права и владелец существующего файла сохраняются; новый файл создаётся с `0644`.
- Критерии приёмки:
  - `Render(Parse(x)) == x` для любого `x` (fuzz);
  - golden-файлы: комментарии, `search`/`options`, CRLF, нет финального `\n`, IPv6 с zone, больше 3 `nameserver`, мусорное значение, пустой файл;
  - mode `0640` и владелец (если запуск от root) сохраняются после apply в обоих режимах (rename и на месте).
- Проверка: `internal/resolvconf` `TestParse_golden`, `TestWithNameservers_golden`, `FuzzParse`; `internal/resolvfile` `TestApply_preservesMode`.

### REQ-8. Валидация адресов
Адрес — IPv4 или IPv6 (zone допускается, с `Warn` в лог); нормализуется через `netip` (каноническая форма хранится и сравнивается). Не-IP и пустой список → `InvalidArgument`. Дубликаты → `ALREADY_EXISTS`: и адрес, который уже есть в desired, и адрес, повторённый внутри одного запроса. Итоговый список длиннее `max_servers` (по умолчанию 3) → `TOO_MANY_SERVERS`. Порядок серверов значим: `add` дописывает в конец в порядке запроса. Loopback (`127.0.0.53`, `::1`) допускается. Unspecified (`0.0.0.0`, `::`), multicast и IPv4-mapped IPv6 (`::ffff:a.b.c.d`) → `InvalidArgument` (Q8).
- Критерии приёмки:
  - `2001:DB8::1` и `2001:db8::1` — один и тот же адрес;
  - `add 1.1.1.1 1.1.1.1` → `ALREADY_EXISTS`;
  - `0.0.0.0`, `::`, `224.0.0.1`, `::ffff:1.2.3.4` → `InvalidArgument`;
  - `fe80::1%eth0` принимается, в лог `Warn`;
  - отказ protovalidate (формат) и отказ домена (`netip`) дают одинаковый код `InvalidArgument` с `BadRequest.FieldViolation` на `servers[i].address`.
- Проверка: `internal/dns` `TestParseServer`, `TestService_Add_limits`; `cmd/dnsmgrd/internal/grpc` `TestValidation`.

### REQ-9. Чужой владелец файла
Если `resolv.conf` — симлинк (`os.Lstat`), файлом владеет другая подсистема (systemd-resolved, resolvconf, NetworkManager). Сервис в него не пишет:
- write-запросы отклоняются с `FailedPrecondition` + `RESOLV_CONF_UNMANAGED` до изменения desired;
- `ListServers` показывает `UNMANAGED` с целью симлинка и вероятным владельцем; applied читается через симлинк;
- `enforce` не применяет;
- запись на месте открывает файл с `O_NOFOLLOW`, поэтому симлинк, появившийся после проверки, не перезаписывается насквозь;
- write health остаётся `SERVING` (отказ — на уровне запроса).
- Критерии приёмки:
  - файл заменён на симлинк → `ListServers.status = UNMANAGED`;
  - `AddServers` → `RESOLV_CONF_UNMANAGED`, `generation` не изменился;
  - симлинк появился между проверкой и apply → `APPLY_FAILED`, цель симлинка не изменена;
  - симлинк заменён обратно на файл → обычная работа без рестарта.
- Проверка: `internal/dns` `TestService_unmanaged`, `TestService_Add_symlinkRace`; `internal/reconciler` `TestReconciler_symlink`; `internal/resolvfile` `TestApply_symlink`, `TestApply_inplaceNoFollow`.

### REQ-10. Bind mount
Если `rename` поверх `resolv.conf` невозможен (`EBUSY` или `EXDEV`) или временный файл нельзя создать в read-only каталоге (`EROFS`, `docker --read-only`), и `apply_mode: auto` (по умолчанию), сервис пишет файл на месте (`O_WRONLY|O_TRUNC|O_NOFOLLOW`, одна запись, `fsync`) и логирует `Warn` с errno один раз за время жизни процесса. `apply_mode: rename` — только rename. `apply_mode: inplace` — всегда на месте.
- Критерии приёмки:
  - `EBUSY`, `EXDEV` и `EROFS` (каждый) при `auto` → запись на месте, содержимое верное, `Warn` ровно один раз на несколько применений;
  - `apply_mode: rename` + `EBUSY` → `APPLY_FAILED`;
  - mode и владелец сохраняются и в fallback;
  - в каталоге `resolv.conf` не остаётся `.resolv.conf.*.tmp` ни после ошибки, ни после fallback; оставшиеся от прошлого падения удаляются на старте.
- Проверка: `internal/resolvfile` `TestApply_renameFallback` (инъекция `EBUSY`/`EXDEV`/`EROFS` через FS-интерфейс), `TestApply_noFallback`, `TestApply_fallbackFails`, `TestApply_modes`, `TestApply_noTmpLeft`.

### REQ-11. Первый запуск
Нет ни одной валидной копии состояния → пустой desired, `generation = 0`, `Warn` в лог. При `bootstrap_from_resolv_conf: true` и управляемом файле текущие валидные `nameserver` импортируются и сохраняются как `generation = 1` по обычному протоколу записи **без apply** (файл не трогаем).
- Пустой импорт (в файле нет `nameserver`) → остаётся `generation = 0`: пустой desired с `generation > 0` при `enforce` стирал бы DNS, присланные DHCP.
- Больше `max_servers` → импортируются первые `max_servers`, `Warn`; файл не переписывается (статус `DRIFTED` с причиной MAXNS).
- Если импорт сохранить не удалось (например, backup недоступен) → старт с `generation = 0`, `Warn`; повтор — при следующем старте.
- После импорта, если статус `IN_SYNC`, текущее содержимое считается нашим (`ourHash = seenHash`).
- Критерии приёмки:
  - пустые state- и backup-каталоги, bootstrap выключен → `generation = 0`, статус `UNKNOWN` «желаемый список не задан», файл не тронут;
  - bootstrap включён, файл `nameserver a\n# c\nnameserver b\n` → desired `[a, b]`, `generation = 1`, файл байт в байт тот же, статус `IN_SYNC`;
  - bootstrap, пустой файл → `generation = 0`; bootstrap, 4 сервера → 3 импортированы, файл не изменён.
- Проверка: `internal/dns` `TestService_Bootstrap` (таблица); `cmd/dnsmgrd/internal/app` `TestApp_bootstrap` (`t.TempDir()`).

### REQ-12. Конфигурация и эксплуатация
- Конфиг описан в proto (`app_config/proto/dnsmgr/config/v1/config.proto`, отдельный buf-модуль), загружается YAML → JSON → `protojson` (неизвестные поля — ошибка) → `protovalidate`; невалидный конфиг — отказ старта с понятной ошибкой. Дефолты задаются в одном месте.
- Health (`grpc_health_v1`) — отдельные статусы для `dnsmgr.v1.DnsReadService` и `dnsmgr.v1.DnsWriteService`, плюс общий `""`.
- Reflection — по флагу конфига, по умолчанию выключен.
- Слушатели: unix socket (обязателен, права из конфига, по умолчанию `0600`), TCP — опционально.
- Второй экземпляр с тем же `state_dir` не стартует (`flock`).
- `SIGTERM`/`SIGINT` → graceful stop с таймаутом 10 с. Начатый протокол записи (с шага persist) доводится до конца независимо от отмены контекста клиента или сигнала (`context.WithoutCancel`); клиент при этом может получить `DEADLINE_EXCEEDED` с неизвестным исходом. «Рваных» файлов и `*.tmp` нет.
- Systemd-юнит стартует при отсутствующем каталоге backup.
- Проверка: `cmd/dnsmgrd/internal/config` `TestLoadConfig_*` (golden-конфиги, дефолты, ошибки), `TestDefaults`; `cmd/dnsmgrd/internal/cli` `TestRootCmd_*`; `cmd/dnsmgrd/internal/app` `TestApp_shutdown`, `TestApp_singleInstance`, `TestApp_failsAfterListen`, `TestApp_startupCleanup`; `cmd/dnsmgrd/internal/grpc` `TestListen`, `TestReflection_disabled`; `internal/dns` `TestService_Add_ctxCancelledMidWrite`; `internal/handlers/health` `TestHealth_*`.

### REQ-13. UX CLI
- `dnsctl list [-o table|json]` показывает desired, applied, статус. При `DRIFTED` — заметное предупреждение с причиной и временем внешнего изменения. При `UNMANAGED` — подсказка о вероятном владельце файла.
- Глобальные флаги: `--socket` (по умолчанию `/run/dnsmgr/grpc.sock`), `--addr` (TCP, взаимоисключающий с `--socket`), `--timeout` (по умолчанию 5 с).
- Ошибки — человекочитаемые по `ErrorReason`; для `APPLY_FAILED` — «сохранено (generation N), но не применено».
- Коды выхода: `0` — успех; `1` — ошибка операции (включая ответ сервера `InvalidArgument` и недоступный сервер); `2` — ошибка использования, обнаруженная до вызова сервера (флаги, аргументы, адрес не разбирается `netip`).
- Проверка: `client/internal/cli` `TestList_golden` (table, json; каждый статус), `TestExitCodes`, `TestErrors_byReason`; через настоящий `dnsclient` поверх соединения в памяти (`dnsclienttest.Server.Conn`), без gRPC-сервера.

## Решение

1. **Desired — источник правды, applied всегда читается из файла.** Статус — семантическое сравнение списков `netip.Addr` с учётом порядка (промпт §3.1). Кеша applied нет: `ListServers` читает файл сам и не зависит от задержки watcher'а.
2. **Порядок записи: проверки → backup precheck → primary → backup (компенсация) → in-memory → apply → хэш** (промпт §3.2, `fs-durability` §5). Persist до apply: после ошибки apply desired уже закоммичен и будет доведён reconciler'ом.
3. **Watcher смотрит на каталог файла**, фильтрует по имени, debounce 200 мс, rescan каждые 30 с и при ошибке/переполнении fsnotify (промпт §3.3, `resolv-conf` §4).
4. **Один мьютекс сервиса на запись**, включая apply, reapply и повтор apply. Чтение берёт снапшот под локом, файл читает без лока (промпт §3.4).
5. **Конфиг в proto**, загрузка YAML → JSON → protojson → protovalidate (промпт §3.5). Имена ключей — как в промпте и скиллах (`drift_policy`, `apply_mode`, …).
6. **Состояние — JSON-документ** в двух копиях с checksum и `generation` (`fs-durability` §3), формат не меняется (см. Q7, Q10).
7. **Работа с файлом `resolv.conf` вынесена в пакет `internal/resolvfile`**: `Lstat`, чтение, отпечаток, apply с `apply_mode`, `O_NOFOLLOW`, сохранение прав. `internal/resolvconf` остаётся чистым парсером без I/O (Q4).
8. **systemd: `WantsMountsFor=<backup_dir>` и `ReadWritePaths=-<backup_dir>`, а не `RequiresMountsFor=`.** Важнее стартовать без backup: чтение работает, запись честно отклоняется с `BACKUP_UNAVAILABLE`, health показывает `NOT_SERVING`. `RequiresMountsFor=` (как и `ReadWritePaths=` без `-` на несуществующий путь) не дал бы стартовать вовсе, и оператор потерял бы даже `list`. С `ProtectSystem=strict` пространство имён сервиса — slave, поэтому монтирование, сделанное после старта, видно сервису (Q6).
9. **Интерсепторы (protovalidate, recovery, logging) пишем сами**, без `go-grpc-middleware`: это три коротких функции, отдельный модуль ради них не нужен.

![C2 — контейнеры](diagrams/c2-container.svg)

Исходник: [c2-container.puml](diagrams/c2-container.puml)

## Описание

### Компоненты и данные

| Пакет | Ответственность |
|---|---|
| `internal/dns` | `Server` (нормализованный `netip.Addr`), `State` (`servers`, `generation`, `node_id`, `updated_at`), `Observation`, ошибки, `Service`: `List`, `Add`, `Remove`, `Observe`, `Reapply`, `Bootstrap`. Зависит только от своих интерфейсов `Store`, `ResolvFile`, `Clock` |
| `internal/resolvconf` | `Parse`, `Nameservers`, `WithNameservers`, `Render`; без I/O |
| `internal/fsutil/atomicwrite` | атомарная замена файла и запись на месте; FS-интерфейс для инъекции ошибок |
| `internal/resolvfile` | `Read(ctx) (Snapshot, error)` — `Lstat`, чтение, отпечаток, признак симлинка и его цель; `Apply(ctx, []byte) (hash, error)` — `apply_mode`, `O_NOFOLLOW`, права, fallback |
| `internal/storage` | `Store`: `Load`, `Save` (возвращает фактически записанный `State`), `BackupAvailable`, `HealBackup`; primary + backup, checksum, recovery, компенсация |
| `internal/watcher` | fsnotify на каталог, фильтр по имени, debounce, rescan; сигнал «файл мог измениться» в канал ёмкостью 1 |
| `internal/reconciler` | по сигналу вызывает `Service.Observe`; политика `report`/`enforce`, backoff, повтор неудачного apply; периодическая проверка и выравнивание backup, обновление write health |
| `internal/handlers/{dns,errmap,health}` | `DnsReadService`, `DnsWriteService`; единый маппинг ошибок; health |
| `cmd/dnsmgrd/internal/{cli,config,app,grpc}` | флаги и сигналы; загрузка конфига и встроенные дефолты; `flock`, сборка зависимостей, жизненный цикл через `errgroup`; слушатели, интерсепторы, gRPC-сервер |
| `client/` | `dnsctl`: `internal/cli` (cobra, вывод), `internal/dnsclient` (типизированный gRPC-клиент, ошибки по `ErrorReason`) |

In-memory состояние `dns.Service` (под мьютексом): текущий `State`, `ourHash`, `seenHash`, `lastExternalChangeAt`, `applyPending` (последний apply не удался), `corrupted` (защёлка `STATE_CORRUPTED`).

**Правило отпечатков:** каждая успешная собственная запись файла (Add, Remove, Reapply, повтор apply) устанавливает `ourHash = seenHash = sha256(записанных байт)`. Иначе DHCP, повторно записавший то же содержимое после нашего reapply, остался бы незамеченным.

Задел под кластер: `dns.Service` зависит от интерфейса `Store`, который позже обернёт реплицирующий слой; `State` уже содержит `generation` и `node_id`; ответ можно расширить статусом по узлам новым полем.

### API (набросок)

```proto
message DnsServer { string address = 1; }          // string.ip или CEL с zone id (T-1)

message AddServersRequest {
  repeated DnsServer servers = 1;                   // min_items: 1, max_items: 3
}
message RemoveServersRequest {
  repeated DnsServer servers = 1;                   // min_items: 1, max_items: 3
}

enum SyncStatus {
  SYNC_STATUS_UNSPECIFIED = 0;
  SYNC_STATUS_IN_SYNC = 1;
  SYNC_STATUS_DRIFTED = 2;
  SYNC_STATUS_UNKNOWN = 3;
  SYNC_STATUS_UNMANAGED = 4;                        // Q1
}

message DnsState {                                  // общая модель ответа (Q2)
  repeated DnsServer desired = 1;
  repeated DnsServer applied = 2;
  SyncStatus status = 3;
  string status_reason = 4;
  uint64 generation = 5;
  google.protobuf.Timestamp last_external_change_at = 6;
  google.protobuf.Timestamp observed_at = 7;
}

message ListServersResponse   { DnsState state = 1; }
message AddServersResponse    { DnsState state = 1; }
message RemoveServersResponse { DnsState state = 1; }
```

Поля `DnsState` — из промпта §5. Все три ответа несут одно сообщение `DnsState` (Q2). Уникальность внутри запроса **не** проверяется в protovalidate: дубликаты → `ALREADY_EXISTS` в домене (REQ-8). `ErrorInfo.domain = "dnsmgr.yadro.com"` (Q2).

### Поток записи

`AddServers` / `RemoveServers`, всё под мьютексом сервиса:

1. Защёлка `corrupted` → `STATE_CORRUPTED`.
2. Нормализация адресов (`netip`), правила REQ-8 против текущего desired → `InvalidArgument` / `ALREADY_EXISTS` / `NOT_FOUND` / `TOO_MANY_SERVERS`.
3. `resolvfile.Read`: симлинк → `RESOLV_CONF_UNMANAGED`. Отпечаток ≠ `ourHash` и ≠ `seenHash` → сначала фиксируем внешнее изменение (как в `Observe`).
4. `Store.BackupAvailable`: недоступен и `required` → `BACKUP_UNAVAILABLE`. Внутри `Save` store перед записью читает обе копии: нечитаемая, новой схемы или с `generation` больше загруженного не перезаписывается.
5. С этого шага контекст — `context.WithoutCancel(ctx)`: протокол доводится до конца.
6. `Store.Save(state{generation+1})`: primary → backup; при ошибке backup — компенсация внутри store, `Save` возвращает фактически записанный `State` (прежние серверы, `generation + 2`) и `ErrBackupUnavailable`; та же компенсация при primary, переименованном без `fsync` каталога (`ErrNotDurable`), но клиенту — `Internal` без reason; при ошибке компенсации или backup с бо́льшим `generation` / новой схемой — `ErrStateCorrupted`, `corrupted = true`. Ошибка primary до rename → `Save` возвращает прежний `State`. Сервис всегда берёт возвращённый `State`, кроме `ErrStateCorrupted`.
7. In-memory `State` = то, что фактически записано (новое или компенсированное).
8. Только при успехе шага 6: `resolvfile.Read` ещё раз (под мьютексом; если отпечаток изменился с шага 3 — фиксируем внешнее изменение), `Parse(содержимое).WithNameservers(desired).Render()` → `resolvfile.Apply`. Ошибка → `applyPending = true`, клиенту `Internal` + `APPLY_FAILED` с `generation` в `ErrorInfo.metadata`.
9. `ourHash = seenHash = sha256(записанных байт)`, `applyPending = false`.
10. Ответ: итоговое состояние, вычисленное как в «Потоке чтения».

![Поток записи](diagrams/seq-write.svg)

Исходник: [seq-write.puml](diagrams/seq-write.puml)

### Поток чтения

`ListServers`: снапшот (`State`, `ourHash`, `seenHash`, `lastExternalChangeAt`, `applyPending`) под мьютексом, затем `resolvfile.Read` без мьютекса. Фиксацией внешних изменений `ListServers` не занимается (это делает reconciler после debounce), поэтому GET в момент частичной записи не порождает лишнее событие; статус в ответе всё равно честный.

Статус — первое сработавшее правило:

| # | Условие | Статус | `status_reason` (пример) |
|---|---|---|---|
| 1 | путь — симлинк | `UNMANAGED` | «resolv.conf — симлинк на /run/systemd/resolve/stub-resolv.conf; вероятно, systemd-resolved» |
| 2 | файла нет / не читается | `UNKNOWN` | «resolv.conf не найден» / «нет доступа: …» |
| 3 | `generation = 0` | `UNKNOWN` | «желаемый список не задан» |
| 4 | applied ≠ desired, или > 3 строк, или есть некорректная строка `nameserver` | `DRIFTED` | «в файле 10.0.0.53, 10.0.0.54; ожидается 1.1.1.1» / «9.9.9.9 игнорируется glibc (MAXNS=3)» / «некорректная строка: nameserver foo»; при `applyPending` добавляется «последний apply не удался: …» |
| 5 | иначе | `IN_SYNC` | пусто; при `applyPending` — «файл совпадает, но последний apply завершился ошибкой» (следующий `Observe` снимает `applyPending`) |

`observed_at` — время чтения файла. `last_external_change_at` пусто, пока с момента старта не было внешних изменений.

### Детект внешних изменений

1. Watcher получает событие fsnotify на каталоге по имени файла (Create, Write, Remove, Rename, Chmod) и сбрасывает таймер debounce; по истечении — сигнал в канал ёмкостью 1 (неблокирующая отправка). Rescan по таймеру и при ошибке/переполнении fsnotify даёт тот же сигнал. Если каталог пропал и вернулся, watch переустанавливается на rescan.
2. Reconciler по сигналу вызывает `Service.Observe`. Под мьютексом читается файл и вычисляется отпечаток (`absent`, если файла нет).
   - отпечаток == `ourHash` или == `seenHash` → нового нет;
   - иначе → внешнее изменение: `lastExternalChangeAt = now`, `seenHash = отпечаток`, `Info` в лог с nameserver'ами до/после и статусом (для `absent` — «файл удалён»).
   - если файл совпадает с desired и `applyPending` → `applyPending = false`.
3. Решение reconciler'а:
   - `UNMANAGED` → ничего;
   - `applyPending` → повтор apply с backoff при **любой** политике: это наша незавершённая запись, а не борьба с DHCP;
   - `enforce`, `generation > 0`, статус `DRIFTED` или файла нет → `Service.Reapply` через текущую задержку backoff. `Reapply` под мьютексом заново читает файл и пересчитывает статус; если статус уже `IN_SYNC` или `UNMANAGED` — ничего не пишет;
   - `report` → только лог.
4. Старт: первое `Observe` принимает текущее содержимое как `seenHash`. `IN_SYNC` → `ourHash = seenHash`. `DRIFTED` при `generation > 0` → `Warn` «дрейф на старте», `last_external_change_at` не заполняется (время неизвестно), и desired применяется **один раз при любой политике** (Q7): так доводится apply, оборванный падением между persist и apply. Дальше — по политике. `UNMANAGED` и `generation = 0` на старте файл не трогают.

![Внешнее изменение](diagrams/seq-drift.svg)

Исходник: [seq-drift.puml](diagrams/seq-drift.puml)

![Статус синхронизации](diagrams/state.svg)

Исходник: [state.puml](diagrams/state.puml)

### Ошибки и коды

| Ситуация | Доменная ошибка | gRPC | `ErrorReason` |
|---|---|---|---|
| адрес уже в desired или повторён в запросе | `ErrServerAlreadyExists` | `AlreadyExists` | `SERVER_ALREADY_EXISTS` |
| адреса нет в desired | `ErrServerNotFound` | `NotFound` | `SERVER_NOT_FOUND` |
| больше `max_servers` | `ErrTooManyServers` | `FailedPrecondition` | `TOO_MANY_SERVERS` |
| backup недоступен / компенсирующая запись удалась | `ErrBackupUnavailable` | `FailedPrecondition` | `BACKUP_UNAVAILABLE` |
| файл — симлинк | `ErrResolvConfUnmanaged` | `FailedPrecondition` | `RESOLV_CONF_UNMANAGED` |
| apply после коммита упал | `ErrApply` (wrapped) | `Internal` | `APPLY_FAILED`, `metadata.generation` |
| компенсация упала / защёлка | `ErrStateCorrupted` | `Internal` | `STATE_CORRUPTED` |
| не-IP, пустой список, unspecified / multicast / IPv4-mapped | protovalidate / `*InvalidServerError{Index}` (`errors.As`) | `InvalidArgument` | — (`BadRequest.FieldViolation` на `servers[i].address`) |
| неизвестная ошибка | — | `Internal`, общее сообщение | — |

Маппинг — одна функция в `internal/handlers/errmap`. Путь поля строит хендлер по `Index` из доменной ошибки (домен не знает имён proto-полей). Строка `InvalidServerError` добавляется в таблицу `go-code-style` §2 в том же коммите, что и маппинг (T-10).

### Конфигурация

Имена ключей — как в промпте §3.5 и скиллах.

```yaml
node_id: ""                      # по умолчанию hostname
max_servers: 3                   # 1..3 (Q9)
resolv_conf_path: /etc/resolv.conf
apply_mode: auto                 # auto | rename | inplace
bootstrap_from_resolv_conf: false
state_dir: /var/lib/dnsmgr
backup:
  dir: /mnt/backup               # обязательно, без дефолта
  required: true
  require_mountpoint: true
drift_policy: report             # report | enforce
debounce: 0.2s
rescan_interval: 30s
listen:
  unix_socket: /run/dnsmgr/grpc.sock
  unix_socket_mode: "0600"
  tcp_address: ""                # пусто — выключен
  reflection: false
log:
  level: info                    # debug | info | warn | error
  format: text                   # text | json
```

- Путь к конфигу — флаг `--config`, по умолчанию `/etc/dnsmgr/config.yaml`; файл обязателен.
- Длительности — строки `google.protobuf.Duration` (`0.2s`). Права сокета — строка, чтобы YAML не превратил `0600` в десятичное число.
- Дефолты — `cmd/dnsmgrd/internal/config/default_config.yaml` (встроен в бинарник), файл пользователя накладывается на них по ключам; `configs/local.yaml` — для локального запуска: всё в `./.local/`, `require_mountpoint: false`.
- Параметры backoff (1 с, ×2, 5 мин) — константы, не конфиг.

### systemd

`systemd/dnsmgrd.service`: `Type=exec`, `User=root`, `NoNewPrivileges=yes`, `ProtectSystem=strict`, `ReadWritePaths=/etc -/mnt/backup`, `StateDirectory=dnsmgr`, `RuntimeDirectory=dnsmgr`, `ProtectHome=yes`, `PrivateTmp=yes`, `CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE`, `WantsMountsFor=/mnt/backup`, `Restart=on-failure`.
- `/etc` — каталог, а не файл: rename требует записи в каталог, а bind mount на файл сломал бы rename.
- Путь backup продублирован в юните и в конфиге; при смене — менять оба (сказано в `docs/configuration.md`).

## Сценарии отказов

Тесты `cmd/dnsmgrd/internal/app` (`TestApp_*`), `TestListen`, `TestRootCmd_startErrorLogged`, `TestWatcher_modes` и `TestReconciler_enforceModes` поднимают демон, сокеты или fsnotify: они под тегом `integration` (`make test-integration`), остальные — юнит-тесты в `make check`.

| Сценарий | Ожидаемое поведение | REQ | Тест |
|---|---|---|---|
| DHCP: `rename` | одно внешнее изменение; `DRIFTED`, если серверы другие; `enforce` возвращает | 3, 4 | `TestWatcher_modes/rename`, `TestReconciler_enforceModes/rename` |
| DHCP: `inplace` | то же; нет ложного «пустого» состояния | 3, 4 | `TestWatcher_modes/inplace`, `TestReconciler_enforceModes/inplace` |
| DHCP: `inplace` partial | ровно одно изменение после settle | 3 | `TestWatcher_partialWrite` |
| `ListServers` во время partial | статус честный, лишнего изменения нет | 2, 3 | `TestService_listDuringPartialWrite` |
| DHCP: `delete-create` | пока файла нет — `UNKNOWN`, GET не падает, удаление зафиксировано; после — как `rename`; `enforce` пересоздаёт | 2, 3, 4 | `TestWatcher_modes/delete_create`, `TestReconciler_enforceModes/delete_create` |
| DHCP: `no-dns` | изменение зафиксировано, статус `IN_SYNC` | 3 | `TestService_Observe/no_dns` |
| DHCP: `wipe-dns` | `DRIFTED`, applied пуст; `enforce` возвращает | 2, 3, 4 | `TestWatcher_modes/wipe_dns`, `TestReconciler_enforceModes/wipe_dns` |
| DHCP: `symlink` | `UNMANAGED`, запись отклоняется, `enforce` не трогает | 9 | `TestReconciler_symlink`, `TestService_unmanaged` |
| симлинк появился во время ожидания backoff | reapply не пишет | 4, 9 | `TestReconciler_symlinkDuringBackoff` |
| DHCP: `flap` + `enforce` | backoff растёт, `Warn` со счётчиком | 4 | `TestReconciler_enforceBackoff` |
| `flap` одинаковым содержимым | каждое повторение фиксируется, backoff растёт | 3, 4 | `TestService_Observe/identical_content_after_reapply`, `TestReconciler_enforceBackoff/rewritten` |
| внешняя запись сразу после нашей (окно debounce) | фиксируется как внешняя | 3 | `TestService_Observe/external_after_own` |
| внешняя запись перед нашей (окно debounce) | фиксируется до перезаписи | 3 | `TestService_Add_externalChangeBeforeWrite` |
| своя запись | не фиксируется как внешняя | 3 | `TestService_Observe/own_write` |
| переполнение / ошибка fsnotify | немедленный rescan | 3 | `TestWatcher_overflow` (fake event source) |
| пропущенное событие | rescan в пределах `rescan_interval` | 3 | `TestWatcher_rescan` (synctest) |
| каталог `resolv.conf` удалён во время работы | `UNKNOWN`, watch переустанавливается на rescan | 2, 3 | `TestWatcher_dirRemoved` |
| в файле > 3 nameserver | `DRIFTED` с причиной | 2 | `TestService_List/more_than_maxns` |
| мусорное значение `nameserver` | строка сохраняется, исключается из applied, `DRIFTED` с причиной | 2, 7 | `TestParse_golden/garbage`, `TestService_List/garbage` |
| обрыв на каждом шаге записи | на старте побеждает наибольший валидный `generation` | 5 | `TestStore_Load_crash/*` |
| primary потерян | восстановление из backup, primary переписан | 5 | `TestStore_Load/primary_missing` |
| backup устарел / битый / отсутствует | восстановление из primary, битый → `.corrupt-<ts>` | 5 | `TestStore_Load/*` |
| обе копии битые | пустой desired, `generation = 0`, `Warn` | 5, 11 | `TestStore_Load/both_invalid` |
| одинаковый `generation`, разное содержимое | `Error` в лог, остаётся primary | 5 | `TestStore_Load/equal_generation_conflict` |
| неизвестное поле / > 1 MiB | копия невалидна | 5 | `TestStore_Load/*` |
| новая `schema_version` (откат бинарника) | старт отклоняется, копия не трогается | 5 | `TestStore_Load_refuses/newer_schema_*`, `TestStore_Save_backupNewerSchema` |
| копия не читается (`EIO`, `EACCES`) | пропускается, не переименовывается и не переписывается; нет валидной копии → старт отклоняется | 5 | `TestStore_Load_unreadableCopy`, `TestStore_Load_refuses/*`, `TestStore_Save_primaryUnreadable`, `TestStore_Save_backupUnreadable`, `TestStore_Save_optionalBackupUnreadable` |
| backup смонтирован после старта и новее загруженного | запись и выравнивание → `STATE_CORRUPTED` (`Error` в лог), backup не трогается; рестарт загружает backup | 5, 6 | `TestStore_Save_backupAhead` |
| primary переименован, `fsync` каталога упал | компенсация, как при падении backup | 5 | `TestStore_Save_primaryNotDurable`, `TestStore_Load_crash/primary_renamed_dir_sync_lost` |
| остался `*.tmp` (state или resolv.conf) | удаляется на старте | 5, 10 | `TestStore_Load/leftover_tmp`, `TestApply_noTmpLeft` |
| `backup.dir` отсутствует / не точка монтирования / read-only | `BACKUP_UNAVAILABLE` до записи, health `NOT_SERVING` | 6 | `TestStore_Available/*`, `TestService_Add_backupUnavailable` |
| backup упал после primary (в т.ч. `ENOSPC`) | компенсация, `generation + 2` и в памяти, `BACKUP_UNAVAILABLE` | 5, 6 | `TestStore_Save_backupFails`, `TestStore_Save_afterCompensation` |
| компенсация тоже упала | `STATE_CORRUPTED`, защёлка до рестарта | 6 | `TestStore_Save_compensationFails`, `TestService_Add_afterStateCorrupted` |
| backup вернулся после `required: false` / старта без backup | копия выровнена периодической проверкой | 6 | `TestStore_HealBackup` |
| юнит стартует без каталога backup | старт успешен, `list` работает | 6, 12 | ручной рецепт `docs/failure-scenarios.md` |
| rename → `EBUSY`/`EXDEV`, временный файл → `EROFS` | запись на месте при `auto`, `Warn` один раз | 10 | `TestApply_renameFallback` |
| запись на месте упала после усечения | `APPLY_FAILED`, повтор с backoff | 2, 10 | `TestApply_fallbackFails`, `TestReconciler_retryApply` |
| нет прав на `resolv.conf` | `APPLY_FAILED`, desired закоммичен, reconciler повторяет | 2, 6 | `TestService_Add_applyFails`, `TestReconciler_retryApply` |
| файл стал симлинком между проверкой и apply | `APPLY_FAILED`, цель симлинка не изменена (`O_NOFOLLOW`) | 9 | `TestService_Add_symlinkRace`, `TestApply_inplaceNoFollow` |
| обрыв между persist и apply | desired закоммичен, файл старый; на старте desired применяется один раз (Q7) | 2, 4, 5 | `TestApp_startWithDrift` |
| старт с дрейфом | `Warn`, одно применение desired; дальше `report` — только показ, `enforce` — reapply | 4, 11 | `TestApp_startWithDrift` |
| клиент отменил запрос посреди записи | протокол доводится до конца, клиент — `DEADLINE_EXCEEDED` | 12 | `TestService_Add_ctxCancelledMidWrite` |
| `SIGTERM` во время записи | запись завершается, затем остановка; нет `*.tmp` | 12 | `TestApp_shutdown` |
| второй экземпляр на том же `state_dir` | не стартует с понятной ошибкой | 12 | `TestApp_singleInstance` |
| два клиента пишут одновременно | сериализуются мьютексом, `generation` +2, обе операции видны | 1 | `TestService_concurrentWrites` (`-race`) |

## Альтернативы

| Вариант | Почему отклонён |
|---|---|
| Всегда читать файл напрямую, без desired | Формально выполняет «GET не врёт», но сервис не знает намерения оператора: нечего восстанавливать после DHCP, нечего хранить на резервном диске, нельзя `enforce` и нельзя отличить дрейф от нормы |
| Кешировать applied по событиям watcher'а | Кеш отстаёт от файла на debounce и теряет пропущенные события; GET может солгать |
| БД (bbolt, SQLite) вместо JSON | Для списка из ≤ 3 адресов избыточно; две копии всё равно нужны; SQLite тянет CGO; JSON читается человеком и проверяется глазами при аварии, атомарная замена файла даёт нужную гарантию |
| fsnotify на сам файл | Rename (ISC dhclient) меняет inode, watch теряется; fsnotify сам советует следить за каталогом |
| Только периодический опрос файла | Задержка обнаружения до интервала опроса, лишние чтения; rescan оставлен как страховка |
| `RequiresMountsFor=<backup_dir>` | При несмонтированном резервном диске сервис не стартует, теряется даже чтение (решение 8) |
| `enforce` по умолчанию | Драться с DHCP-клиентом заказчика по умолчанию опасно (журнал решений `docs/ai-process.md`) |
| Хранить на диске признак «применено» (Q7a) | Меняет формат состояния ради редкого случая; одно применение на старте решает его без этого |
| Генерация CLI из proto | Нужен осознанный UX: таблица/JSON, предупреждения, коды выхода (журнал решений) |
| Повтор apply только при `enforce` | Неудачный apply — наша незавершённая запись; без повтора при `report` файл навсегда остался бы старым |
| `ListServers` сам фиксирует внешние изменения | Обходит debounce: GET в окне частичной записи зафиксировал бы пустой файл |
| `go-grpc-middleware` | Модуль ради трёх коротких интерсепторов |

## Ограничения

- `last_external_change_at` хранится в памяти и теряется при рестарте (Q10).
- Окно гонки: DHCP-клиент, записавший файл между нашим последним чтением (шаг 8) и rename, будет перезаписан, и его изменение не зафиксируется. Окно — от чтения до rename под мьютексом, без fsync состояния внутри; закрыть его полностью без общей с DHCP-клиентом блокировки нельзя.
- Время фиксации внешнего изменения — debounce (200 мс), в худшем случае `rescan_interval`. `ListServers` при этом уже показывает честный статус.
- При записи на месте читатели могут на мгновение увидеть пустой или частичный файл — тот же компромисс, что у Debian dhclient-script.
- Нет аутентификации: доступ ограничен правами unix socket (`0600`, root). TCP-слушатель без TLS (Q5), по умолчанию выключен.
- `ReadWritePaths=/etc` шире, чем нужно; сужение до файла ломает rename.
- Процессы с `no-reload`, со старым glibc или не-glibc резолвером, а также с `RES_OPTIONS`/`LOCALDOMAIN` могут не увидеть изменения без перезапуска.
- Сервис не настраивает DHCP-клиент; при повторяющемся дрейфе только подсказывает в логе, как это сделать.
- Один узел; кластер — следующий этап.
- Частичная запись на месте с паузой дольше `debounce` будет прочитана в промежуточном состоянии и зафиксирована как внешнее изменение (затем — ещё одно, когда запись закончится). Debounce прячет только паузы короче себя.
- Bootstrap, у которого после записи primary упала запись backup, оставит после компенсации пустой desired с `generation = 2` (поколение не уменьшаем). Файл он не трогает (пустой desired автоматически не применяется), но импорт и не повторится на следующем старте: статус `DRIFTED`, оператор задаёт серверы явно.
- Гонка с появлением симлинка в режиме rename: между последним `Lstat` и `rename(2)` остаётся окно (микросекунды), в котором появившийся симлинк будет заменён нашим файлом; цель симлинка не меняется. В режиме на месте это окно закрыто `O_NOFOLLOW`.
- Запись на месте, упавшая после усечения (`ENOSPC`, `EIO`), оставляет `resolv.conf` пустым или неполным до успешного повтора (backoff от 1 с); это цена записи на месте при bind mount, та же, что у `cat >` в dhclient-script.
- Если `resolv.conf` — симлинк в другой каталог, изменения его цели watcher видит только на rescan (смотрим каталог ссылки, не цели); для `UNMANAGED` это лишь задержка статуса.
- glibc читает значение `nameserver` как C-строку, поэтому `nameserver 1.1.1.1\x00мусор` для него корректна, а для нас — некорректная строка.
- Сокращённые IPv4 (`127.1`, восьмеричные/шестнадцатеричные формы) glibc принимает через `inet_aton`, а `net/netip` — нет: такие строки показываются как некорректные (`DRIFTED`), хотя резолвер их использует.

## План реализации

| Задача | Содержание | REQ | Коммит(ы) |
|---|---|---|---|
| T-0 | таргет рендера диаграмм (позже удалён: `.svg` закоммичены рядом с `.puml`) | — | `build(build): add diagrams target` |
| T-1 | proto `dnsmgr/v1` (сервисы, сообщения, `ErrorReason`), `buf.yaml`/`buf.gen.yaml`, `api/proto/generate.go`, `gen/`; проверка, принимает ли `string.ip` zone id, иначе CEL-правило | 1, 2, 8 | `feat(api): add dns read and write services` |
| T-2 | proto `dnsmgr/config/v1`, `gen/` | 12 | `feat(config): add config proto` |
| T-3 | `atomicwrite`: атомарная замена + запись на месте, FS-интерфейс, тесты §7 | 5, 7, 10 | `feat(atomicwrite): add durable file replacement` |
| T-4 | `storage`: формат, checksum, две копии, recovery, компенсация с возвратом записанного `State`, `BackupAvailable`, `HealBackup` | 5, 6 | `feat(storage): add two-copy state store with recovery` |
| — | `/verify` | | |
| T-5 | `resolvconf`: lossless парсер/рендерер, golden, fuzz | 7, 2 | `feat(resolvconf): add lossless parser and renderer` |
| T-6 | `resolvfile`: `Lstat`, отпечаток, apply с `apply_mode`, `O_NOFOLLOW`, права; в том же коммите — scope `resolvfile` в скилле `commit`, строка в `go-code-style` §1, правило depguard (stdlib + `atomicwrite`), раскладка в `CLAUDE.md` | 7, 9, 10 | `feat(resolvfile): read and apply resolv.conf` |
| T-7 | `watcher` + `watchertest` | 3 | `feat(watcher): watch resolv.conf directory with debounce` |
| T-8 | `reconciler`: цикл `Observe`, политика, backoff, повтор apply, проверка/выравнивание backup, write health | 3, 4, 6, 9 | `feat(reconciler): add drift detection and policies` |
| — | `/verify` | | |
| T-9 | `internal/dns`: модель, валидация, `Service` (List/Add/Remove/Observe/Reapply/Bootstrap), защёлка `corrupted` | 1, 2, 3, 6, 8, 9, 11 | `feat(service): add dns server use cases` |
| T-10 | `handlers/grpc`: хендлеры, `TestErrorMapping` (сейчас `errmap` `TestToStatus_reasons`; код + `ErrorInfo.Reason` + `metadata.generation` для каждой строки), health, интерсепторы, reflection; строка `InvalidServerError` в `go-code-style` §2 | 1, 2, 6, 8, 12 | `feat(grpc): add read and write handlers` |
| T-11 | загрузка конфига, дефолты, `configs/config.yaml`, `configs/local.yaml` | 12 | `feat(config): load and validate yaml config` |
| T-12 | `cmd/dnsmgrd`: `app.go`, `flock`, слушатели, сигналы, `systemd/dnsmgrd.service` | 10, 11, 12 | `feat(server): wire dnsmgrd lifecycle and systemd unit` |
| T-13 | `make run-local` (позже удалён: бинарники запускаются руками, см. `docs/execution.md`): сборка, `configs/local.yaml`, каталоги `./.local/`, сокет `./.local/run/grpc.sock` | 12 | `build(build): run dnsmgrd locally` |
| — | `/verify` | | |
| T-14 | `dnsctl`: cobra, `dnsclient`, вывод table/json, ошибки, коды выхода | 1, 13 | `feat(client): add dnsctl list add remove` |
| — | `/verify` | | |
| T-15 | `docs/architecture.md`, `configuration.md`, `cli.md`, `failure-scenarios.md` (ручные рецепты обычными командами) | 3, 4, 6, 13 | `docs(docs): add architecture and operations guides` |

Отличия от ориентира промпта (§10.1): `resolvfile` — отдельная задача (Q4); config-proto и загрузка конфига идут со scope `config`, `run-local` — `build`, по таблице scope'ов скилла `commit`.

Новые зависимости (каждая — в allow-лист `depguard` с обоснованием в коммите): `sigs.k8s.io/yaml` (T-11, YAML → JSON) и `buf.build/gen/go/bufbuild/protovalidate` (T-1). Последнее — сгенерированный пакет `buf/validate`, который импортирует `gen/`; `gen/` исключён из линта, но если его импортирует наш код, модуль добавляется в allow-лист.

## Принятые решения

| Дата | Решение | Причина |
|---|---|---|
| 2026-12-02 | `generation = 0` (desired не задан) → статус `UNKNOWN`, `enforce` не применяет | Иначе первый старт без bootstrap при `enforce` стёр бы DNS, присланные DHCP |
| 2026-12-02 | Удаление последнего сервера разрешено: файл без `nameserver` (`generation > 0`) | Это явное намерение оператора; glibc тогда использует локальный сервер |
| 2026-12-02 | Внешнее изменение фиксируется один раз на каждое новое содержимое (`seenHash`); каждая наша запись ставит `ourHash = seenHash` | Без дедупликации rescan фиксировал бы одно изменение каждые 30 с; без сброса `seenHash` повторная одинаковая запись DHCP после reapply осталась бы незамеченной |
| 2026-12-02 | Отсутствие файла — отпечаток `absent`, удаление фиксируется как внешнее изменение | Однозначная семантика `delete-create` |
| 2026-12-02 | После успешной компенсации in-memory = прежние серверы с `generation + 2`; `Store.Save` возвращает фактически записанное | Иначе следующая запись уменьшила бы `generation` на диске (`fs-durability` §3) |
| 2026-12-02 | `STATE_CORRUPTED` — защёлка до рестарта | Иначе следующая запись переиспользовала бы `generation` с другим содержимым |
| 2026-12-02 | `ListServers` не фиксирует внешние изменения и не сигналит reconciler'у | Не обходить debounce при частичной записи |
| 2026-12-02 | Перед apply файл перечитывается под мьютексом, необработанное внешнее изменение фиксируется | Не потерять изменение DHCP, пришедшее в окне debounce перед нашей записью |
| 2026-12-02 | С шага persist протокол записи идёт под `context.WithoutCancel` | Отмена клиента не должна обрывать протокол посередине |
| 2026-12-02 | Запись на месте — с `O_NOFOLLOW`; reapply перепроверяет статус под мьютексом | Не писать насквозь в симлинк нового владельца |
| 2026-12-02 | Bootstrap только сохраняет, файл не переписывает; пустой импорт оставляет `generation = 0` | Первый старт не должен ни менять файл, ни защёлкивать пустой desired |
| 2026-12-02 | Неудачный apply повторяется reconciler'ом при любой политике | Это незавершённая наша запись, а не борьба с DHCP |
| 2026-12-02 | Проверка симлинка до коммита | Иначе desired разошёлся бы с тем, что вообще можно применить |
| 2026-12-02 | Дубликаты внутри запроса → `ALREADY_EXISTS`, как в промпте | Не менять смысл REQ-8 без согласования |
| 2026-12-02 | Имена ключей конфига — как в промпте и скиллах (`drift_policy`, `apply_mode`, `debounce`, …) | Конфиг — публичный контракт, уже названный в промпте |
| 2026-12-02 | `require_mountpoint: true` по умолчанию; `configs/local.yaml` выключает | Пустой каталог на системном диске не должен выдаваться за резервный диск |
| 2026-12-02 | Права сокета `0600` по умолчанию; `flock` на `state_dir` | Нет аутентификации; два экземпляра перемешали бы `generation` |
| 2026-12-02 | `ReadWritePaths=-<backup_dir>` (с `-`) | Иначе юнит не стартует без каталога backup, что противоречит решению 8 |
| 2026-12-02 | Debounce — в watcher (он получатель событий fsnotify), в reconciler идёт сигнал в канал ёмкостью 1 | Согласует раскладку `CLAUDE.md` и `go-code-style` §4 |
| 2026-12-02 | Параметры backoff — константы (1 с, ×2, 5 мин) | Не раздувать конфиг до появления реальной потребности |
| 2026-12-02 | Интерсепторы пишем сами, без `go-grpc-middleware` | Меньше зависимостей |
| 2026-12-02 | Коды выхода CLI: ответ сервера `InvalidArgument` → `1`, локальная ошибка разбора → `2` | `2` — только то, что CLI обнаружил сам, до вызова сервера |
| 2026-12-02 | Диаграммы — только `.puml`; `.svg` рендерит пользователь | рендерера в окружении агента не было |
| 2026-12-05 | `.svg` отрисованы один раз и закоммичены рядом с `.puml`, таргет рендера удалён | GitHub не показывает PlantUML; рендер в проекте не нужен |
| 2026-12-02 | `DnsServer.address` валидируется встроенным `string.ip` без CEL | Проверено на protovalidate-go v1.4.1: `fe80::1%eth0` принимается, `foo` и пустая строка отклоняются (T-1) |
| 2026-12-02 | `ErrorReason` без префикса `ERROR_REASON_` у значений (кроме нулевого), `buf:lint:ignore ENUM_VALUE_PREFIX` | Имена значений заданы промптом и идут в `ErrorInfo.reason` (AIP-193) |
| 2026-12-02 | Категория `buf lint` — `STANDARD` | В buf v2 так называется бывший `DEFAULT` |
| 2026-12-02 | Новая `schema_version` → отказ старта, а не «копия невалидна» | Откат бинарника — не порча; старт с пустым desired стёр бы настройки следующей записью (`fs-durability` §3) |
| 2026-12-02 | Нечитаемая копия не переписывается; нет валидной копии и есть нечитаемая → отказ старта | `EIO`/`EACCES` не доказывает порчу; иначе запись `generation 1` затёрла бы уцелевшие настройки |
| 2026-12-02 | Backup читается на старте, если файл открывается, даже без права записи; выравнивается — только если доступен на запись | REQ-5 «на старте читаются обе»; read-only backup — всё ещё источник для восстановления |
| 2026-12-02 | Перед каждой записью и выравниванием store читает backup; `generation` backup > загруженного → `ErrStateCorrupted` (защёлка), рестарт загружает backup | Старт с пустым системным диском и поздно смонтированным backup иначе затёр бы backup меньшим `generation`; автоматическая подмена desired на лету сложнее и не нужна для редкого сценария |
| 2026-12-02 | Primary переименован без `fsync` каталога (`atomicwrite.ErrNotDurable`) → компенсирующая запись | После рестарта отклонённое клиенту изменение иначе вернулось бы |
| 2026-12-02 | `atomicwrite.Replace` отказывает, если цель — не обычный файл (`ErrNotRegular`) | `Lstat` симлинка даёт `0777`: гонка с появлением симлинка превращала `resolv.conf` в world-writable файл |
| 2026-12-02 | При равном `generation` и разном содержимом backup тоже уходит в `.corrupt-<ts>` перед перезаписью; имена `.corrupt-<ts>` не перезаписываются (суффикс `-N`) | `fs-durability` §4: невалидную копию никогда не удаляем |
| 2026-12-02 | `node_id` из конфига пишется в каждую копию; `max_len` 64 (`HOST_NAME_MAX`) | Дефолт — hostname; база для кластерной стадии |
| 2026-12-02 | `max_servers` — `optional uint32` | Явный `0` иначе неотличим от «не задан» и молча стал бы `3` |
| 2026-12-02 | Перед записью store проверяет обе копии, не только backup: нечитаемый primary тоже блокирует запись (`Internal`) | Иначе primary с бо́льшим `generation`, не прочитанный на старте из-за `EIO`, был бы затёрт меньшим |
| 2026-12-02 | При `backup.required: false` нечитаемая копия backup не трогается, запись идёт только в primary с `Warn` | REQ-6: необязательный backup не блокирует запись |
| 2026-12-02 | `atomicwrite.WriteInPlace` тоже отказывает не-обычному файлу (`ErrNotRegular`); `O_NOFOLLOW` остаётся защитой от гонки | FIFO заблокировал бы `open` навсегда |
| 2026-12-02 | Парсер `nameserver` повторяет glibc `resolv/res_init.c` (проверено по зеркалу github.com/bminor/glibc, master): ключевое слово с колонки 0 и за ним пробел/таб; комментарий — `;`/`#` в колонке 0; адрес до пробела, таба или `\n` | Applied должен совпадать с тем, что реально использует резолвер |
| 2026-12-02 | Строка `nameserver` с CRLF — некорректная (`\r` входит в значение, glibc её отбрасывает); наши строки всегда с `\n` | Иначе `IN_SYNC` при фактически пустом списке DNS; `\r` в наших строках сделал бы их невидимыми для glibc |
| 2026-12-02 | `resolvconf.Parse` отказывает только на входе > 1 MiB | Защита памяти; такой файл — не конфигурация |
| 2026-12-02 | `nameserver` без значения после пробела/таба удаляется при apply; голое `nameserver` (без пробела) — не директива и сохраняется | Так их видит glibc (`MATCH` требует пробел или таб) |
| 2026-12-03 | `resolvfile.Apply`: запись, у которой не удался только `fsync` каталога (`ErrNotDurable`), считается успешной с `Warn` | Содержимое уже на месте и видно резолверу; после рестарта дрейф довёл бы apply (Q7) |
| 2026-12-03 | В режиме `auto` каждый apply сначала пробует rename, fallback на месте — при `EBUSY`/`EXDEV`, а также при `EROFS` на создании временного файла; `Warn` один раз за процесс | Bind mount может исчезнуть без рестарта; лишний `rename` дёшев; `docker --read-only` оставляет bind-mounted `resolv.conf` доступным на запись при read-only `/etc` |
| 2026-12-03 | `resolvfile.Read` открывает файл с `O_NONBLOCK` (и `O_NOFOLLOW`, если `Lstat` не видел симлинк) и проверяет тип по открытому дескриптору; не обычный файл → ошибка | `Read` идёт под мьютексом сервиса: FIFO, подменённый после `Lstat`, повесил бы все записи; симлинк, подменённый после `Lstat`, не читается как наш файл |
| 2026-12-03 | `Observation.FileExists = false` только при отсутствии файла (`ENOENT`, битый симлинк); нечитаемый файл — `UNKNOWN` с причиной и `FileExists = true` | Старт и `enforce` пересоздают только отсутствующий файл, а не перетирают существующий, который не смогли прочитать |
| 2026-12-03 | Backoff reconciler'а — два независимых: для `enforce` против перезаписи и для повтора нашего неудавшегося apply; «тишина» для сброса считается от позднего из (последнее внешнее изменение, последний наш reapply) | Иначе 5 минут нашего же ожидания на потолке считались тишиной, и задержка сбрасывалась в 1 с посреди борьбы с DHCP; успешный повтор apply не должен держать раздутой задержку `enforce` |
| 2026-12-03 | Подсказка о DHCP-клиентах в `Warn` — только при повторной перезаписи файла извне; повтор неудавшегося apply логируется со своей ошибкой | Иначе при `chattr +i` оператора отправили бы искать DHCP |
| 2026-12-03 | Применение один раз на старте (Q7) решается по первому **успешному** `Observe`, а не только по самому первому | Временная ошибка чтения на старте иначе навсегда оставила бы недоведённый apply при `report` |
| 2026-12-03 | Watcher заново добавляет watch каталога на каждом rescan | fsnotify молча снимает watch при `IN_IGNORED`/`IN_UNMOUNT` (перемонтирование) |
| 2026-12-03 | Watcher шлёт сигнал сразу после установки watch и на каждый rescan; потерянный каталог снимается с watch и переустанавливается на rescan | Изменение между стартовым `Observe` и установкой watch не теряется; inotify-watch на удалённый каталог мёртв |
| 2026-12-03 | Ошибка fsnotify (в т.ч. `ErrEventOverflow`) → сигнал без debounce | События уже потеряны, ждать нечего |
| 2026-12-03 | На старте «не совпадает с desired» включает отсутствующий файл при `generation > 0`: он тоже создаётся один раз (Q7) | Обрыв между persist и apply мог оставить файл удалённым так же, как старым |
| 2026-12-03 | `TestService_Observe/own_write`, `_noDNS`, `_listDuringPartialWrite`, `_externalAfterOwn` и `TestReconciler_enforce` «по режимам» (watcher + reconciler + сервис на `t.TempDir()`) проверяют отпечатки, а их ведёт `dns.Service`: эти тесты идут в T-9 вместе с сервисом; в T-8 reconciler тестируется на фейке сервиса | Решение принимает reconciler, факт изменения — сервис; тест на фейке не доказал бы работу отпечатков |
| 2026-12-03 | Запись на месте открывает файл с `O_NONBLOCK` и проверяет тип по дескриптору | FIFO, подменённый после `Lstat`, иначе повесил бы запись под мьютексом сервиса |
| 2026-12-03 | Fallback на месте не выполняется после `ErrNotDurable`, какой бы errno ни дал `fsync` каталога | Содержимое уже на месте; иначе `EROFS` после remount-ro превратил бы успешную запись в `APPLY_FAILED` |
| 2026-12-03 | Один таймер на оба backoff; уже взведённый таймер перевзводится, если новый повтор должен сработать раньше | Иначе повтор неудавшегося apply ждал бы до 5 минут за ожиданием `enforce` |
| 2026-12-03 | Домен читает файл через свой порт `dns.ResolvFile` (снимок уже разобран: nameserver'ы, некорректные строки, отпечаток); адаптер `internal/dnsfile` склеивает `resolvfile` и `resolvconf` | `internal/dns` остаётся без зависимостей, как в таблице компонентов |
| 2026-12-03 | Шаг 4 потока записи (precheck backup) выполняет сам `Store.Save` | Иначе проба записи на backup делалась бы дважды на каждый запрос |
| 2026-12-03 | Повтор адреса в `remove` → `InvalidArgument` (`InvalidServerError`) | В `add` повтор — `ALREADY_EXISTS` по промпту; для `remove` смысла «уже есть» нет, а молча схлопывать повтор нельзя |
| 2026-12-03 | Если на шаге 8 файл не читается, apply не выполняется: `APPLY_FAILED`, повтор reconciler'ом | Нельзя рендерить поверх содержимого, которое не удалось прочитать: потеряли бы `search`/`options` |
| 2026-12-03 | `status_reason` и сообщения ошибок — на английском | Код, логи и сообщения API — английские по `CLAUDE.md`; русский — в документации и комментариях proto |
| 2026-12-03 | Дефолты конфига — один `Config`-шаблон в `cmd/dnsmgrd`, поверх него `proto.Merge` пользовательского файла; затем `protovalidate` | Заданное в файле, даже `0` или `false`, перекрывает дефолт: явный `max_servers: 0` отклоняется валидацией, а не превращается в 3 |
| 2026-12-04 | Тесты отпечатков (своя запись, no-dns, внешняя запись после нашей, частичная запись при GET) — на уровне `dns.Service` (`TestService_Observe/*`, `TestService_listDuringPartialWrite`); связку watcher + reconciler + сервис по режимам DHCP проверяет `TestReconciler_enforceModes` | Факт изменения определяет сервис; стековый тест дублировал бы его медленнее и с `Eventually` |
| 2026-12-04 | Применение один раз на старте (Q7) пропускается, если файл — наше собственное содержимое (`Observation.OwnContent`: то, что сервис записал или импортировал bootstrap'ом) | REQ-11 «файл не переписывается» важнее Q7: после импорта доводить нечего. При `enforce` дрейф импорта (MAXNS, некорректная строка) применяется по политике |
| 2026-12-04 | В маппинге ошибок `STATE_CORRUPTED` и `APPLY_FAILED` проверяются первыми | Их ошибки оборачивают и причину (`BACKUP_UNAVAILABLE`, симлинк): клиент должен узнать, что изменение закоммичено или запись заблокирована |
| 2026-12-04 | Для `STATE_CORRUPTED`, `APPLY_FAILED`, `BACKUP_UNAVAILABLE`, `RESOLV_CONF_UNMANAGED` сообщение клиенту — константа; подробности — в логе | Пути и ошибки ОС не уходят клиенту (`go-code-style` §2) |
| 2026-12-04 | Write health стартует `NOT_SERVING` до первой проверки backup и сразу падает, когда запись получила `BACKUP_UNAVAILABLE` или `STATE_CORRUPTED`; возвращается периодической проверкой | Иначе health врал бы до `rescan_interval` |
| 2026-12-04 | Отменённый до persist запрос отклоняется (`context.Canceled`/`DeadlineExceeded`); с persist — доводится | Клиент, ушедший до коммита, иначе получил бы `ALREADY_EXISTS` на повтор того, чего не видел |
| 2026-12-04 | Пустой запрос отклоняется и доменом (`ErrNoServers` → `InvalidArgument` на `servers`) | Не полагаться только на protovalidate |
| 2026-12-04 | Симлинк с нечитаемой целью — `UNMANAGED`, запись отклоняется до коммита | Признак симлинка сохраняется в снимке и при ошибке чтения |
| 2026-12-04 | Перед приёмом запросов `dnsmgrd` один раз читает файл (`Observe`) | Иначе первая запись приняла бы ещё не обработанное внешнее изменение за исходное состояние |
| 2026-12-04 | Ошибка создания fsnotify-watcher'а (лимиты inotify) завершает `dnsmgrd` с кодом 1; systemd перезапускает (`Restart=on-failure`) | Без watcher'а внешние изменения видны только на rescan; лучше громко упасть |
| 2026-12-04 | Длительности из конфига заменяют дефолт целиком, а не сливаются с ним | `proto.Merge` сливает `Duration` по полям: `debounce: 1s` давал 1.2 с |
| 2026-12-04 | Пустой desired никогда не применяется автоматически (enforce, Q7, `Reapply`) поверх файла с nameserver'ами; стереть все DNS можно только явным `remove`, его незавершённый apply доводится | На диске пустой desired после отката импорта bootstrap (`generation = 2`) неотличим от осознанного «удалить все»; автоматическое применение стёрло бы DNS от DHCP (REQ-11) |
| 2026-12-04 | `Reapply` на симлинке с нечитаемой целью — не ошибка, а `UNMANAGED` | Иначе reconciler бесконечно повторял бы «неудачный apply» чужого файла |
| 2026-12-04 | `dnsctl --timeout` ≤ 0 — ошибка использования (код 2) | Иначе запрос отваливался бы мгновенно с сообщением «запись могла примениться» |
| 2026-12-04 | Ответы `ListServers`/`AddServers`/`RemoveServers` — одно поле `DnsState state = 1` вместо семи продублированных полей (ломающее изменение, релиза не было) | Решение пользователя при рефакторинге: одна модель ответа, без дублирования в proto, хендлере и клиенте |
| 2026-12-04 | Дефолты конфига — встроенный `default_config.yaml`; он и файл пользователя сливаются как YAML-карты, ключ без значения (null) берёт дефолт; `configs/config.yaml` удалён | Решение пользователя при рефакторинге: одно место дефолтов, без ручной починки `Duration` после `proto.Merge` |
| 2026-12-04 | Пустая строка в конфиге берёт дефолт, как null; ключи принимаются и в lowerCamelCase (`maxServers`), один ключ в двух написаниях — ошибка | Так работало до перехода на слияние карт: у строковых полей proto3 нет признака «задано», `proto.Merge` их пропускал; protojson принимал JSON-имена |
| 2026-12-04 | `dnsmgrd` на cobra: `-h` выходит с кодом 0, флаги только в форме `--config` (одинарный дефис не принимается), лишний позиционный аргумент — ошибка использования (код 2). Ошибки после загрузки конфига идут в настроенный логгер (`cannot start`, `stopped with an error`), до неё — строкой в stderr | Решение пользователя перейти на cobra; поведение — стандартное для cobra/pflag, проверено в `TestRootCmd_*` |
| 2026-12-04 | Адаптер `internal/dnsfile` убран: `dns.ResolvFile` реализует `resolvfile.File` (чтение + разбор через `resolvconf`); `Fingerprint` и `Absent` объявлены один раз, в `internal/dns` | Решение пользователя при рефакторинге: один файл обслуживали четыре места, `Absent` был объявлен дважды |
| 2026-12-02 | `debounce` ∈ (0, 10 с], `rescan_interval` ∈ [1 с, 1 ч] | Защита от опечаток в конфиге; спека диапазоны не задавала |
| 2026-12-02 | Новый файл при записи на месте получает ровно `perm` (явный `chmod`) и `fsync` каталога | `OpenFile` применяет umask: при `UMask=0077` `resolv.conf` стал бы `0600` |

## Закрытые вопросы

Все рекомендации приняты пользователем 2026-12-02.

| # | Вопрос | Решение |
|---|---|---|
| Q1 | `UNMANAGED` — отдельный `SyncStatus`? | Да, `SYNC_STATUS_UNMANAGED` |
| Q2 | Форма ответов write-методов, константы API | Те же поля и номера, что у `ListServersResponse`, отдельными сообщениями (2026-12-04 пользователь заменил на общее сообщение `DnsState` в поле `state = 1` всех трёх ответов); `ErrorInfo.domain = "dnsmgr.yadro.com"`; `max_items: 3` в запросах |
| Q3 | Новые REQ-12, REQ-13 | Приняты |
| Q4 | Пакет `internal/resolvfile`, scope `resolvfile` | Принято; обновления границ, depguard, раскладки и scope — в коммите T-6 |
| Q5 | TCP без TLS | TCP выключен по умолчанию, без TLS, `Warn` при включении; TLS — с кластером |
| Q6 | systemd | `WantsMountsFor=` (systemd ≥ 256); на более старом systemd — `After=<mount unit>` без `Requires=`, комментарием в юните |
| Q7 | Незавершённый apply после рестарта | (b): на старте при `generation > 0` и дрейфе desired применяется один раз при любой политике |
| Q8 | Дополнительные классы адресов | unspecified, multicast, IPv4-mapped IPv6 → `InvalidArgument` |
| Q9 | `max_servers` | Валидация `1..3` в конфиге |
| Q10 | `last_external_change_at` на диске | Не хранить; ограничение задокументировано |
