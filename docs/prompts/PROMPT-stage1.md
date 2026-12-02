# Этап 1: сервис управления DNS-серверами (одноконтроллерная версия)

Ты — senior Go-инженер. Каркас репозитория и AI-инфраструктура готовы (этап 0).

**Перед любой работой прочитай** `CLAUDE.md`, `docs/ai-process.md` и скиллы:
- `commit`
- `go-code-style`
- `go-testing`
- `fs-durability`
- `resolv-conf`
- `dhcp-simulator`
- `spec`
- `verify`

Они действуют на протяжении всего этапа. Этот промпт описывает **что** сделать, скиллы — **как**.

## 1. Исходное ТЗ

- Пользователь управляет DNS-серверами на СХД через CLI. CLI ходит на сервер по gRPC.
- Операции: посмотреть установленные DNS-серверы, добавить, удалить.
- Настройки должны переживать отказ системного диска. Есть резервный диск, смонтированный в известный каталог; туда можно класть бэкап в любом виде.
- На сервере может работать DHCP-клиент, который в любой момент может перезаписать `/etc/resolv.conf`. DHCP-сервер заказчика может присылать DNS, а может и нет; мы это не контролируем и узнать не можем.
- Нужно следить за изменениями файла. Если файл изменён не нашим сервисом, GET не должен показывать устаревшие данные.
- Кластер из двух узлов с одинаковыми настройками — **следующий этап, не сейчас** (§9).

## 2. Требования — основа для спеки

В спеке (§10, шаг 0) каждое требование ниже становится `REQ-N` с критериями приёмки и способом проверки. Нумерацию можешь уточнить, но смысл не меняй без согласования со мной.

| Черновой ID | Требование |
|---|---|
| REQ-1 | `dnsctl list/add/remove` → gRPC → сервис. `add` и `remove` принимают несколько адресов и применяются атомарно: все или ничего. |
| REQ-2 | **GET не показывает устаревшие данные.** `ListServers` на каждый вызов перечитывает `resolv.conf` и возвращает `desired`, `applied`, статус (`IN_SYNC` / `DRIFTED` / `UNKNOWN`), причину и время последнего внешнего изменения. |
| REQ-3 | **Детект внешних изменений.** Изменение, сделанное не нашим сервисом, обнаруживается (хэш содержимого ≠ хэш нашей последней записи), фиксируется (время, diff nameserver'ов) и логируется. Это касается и изменений, которые не трогают nameserver'ы. |
| REQ-4 | **Политика дрейфа.** `drift_policy: report` (по умолчанию) — только показывать. `enforce` — возвращать desired после debounce, с экспоненциальным backoff при постоянном перетирании. Если файл стал симлинком — не бороться. |
| REQ-5 | **Отказ системного диска.** Состояние хранится в двух копиях: primary на системном диске и backup на резервном. На старте выбирается валидная копия с наибольшим `generation`, вторая восстанавливается. Протокол — скилл `fs-durability`. |
| REQ-6 | **Недоступный backup.** При `backup.required: true` (по умолчанию) запись отклоняется с `BACKUP_UNAVAILABLE`, чтение работает, health write-сервиса → `NOT_SERVING`. Если backup отказал после записи primary — компенсирующая запись (`fs-durability` §5). |
| REQ-7 | **Бережная правка `resolv.conf`.** Меняется только блок `nameserver`. `search`, `options`, комментарии и прочие строки сохраняются байт в байт. Права и владелец файла сохраняются. |
| REQ-8 | **Валидация.** IPv4/IPv6 (zone допускается, с предупреждением), нормализация через `netip`, дубликаты → `ALREADY_EXISTS`, лимит `max_servers` (по умолчанию 3, MAXNS) → `TOO_MANY_SERVERS`. Порядок серверов значим. |
| REQ-9 | **Чужой владелец файла.** Если `resolv.conf` — симлинк (systemd-resolved, resolvconf), по умолчанию не пишем: `RESOLV_CONF_UNMANAGED`, это отражается в GET. |
| REQ-10 | **Bind mount.** Если rename поверх `resolv.conf` невозможен (`EBUSY`/`EXDEV`), при `apply_mode: auto` выполняется запись на месте с предупреждением в лог (`fs-durability` §2). |
| REQ-11 | **Первый запуск.** Без состояния — пустой desired; при `bootstrap_from_resolv_conf: true` — импорт текущих nameserver'ов. |

## 3. Ключевые архитектурные решения

Не пересматривай без согласования. Детали — в скиллах.

1. **Источник правды для сервиса — desired.** Applied всегда читается из файла. Статус — семантическое сравнение списков nameserver'ов: `netip.Addr`, порядок важен. Больше трёх nameserver'ов в файле — это `DRIFTED` с причиной.
2. **Порядок записи:**
   1. проверка backup;
   2. persist primary;
   3. persist backup (при отказе — компенсирующая запись);
   4. обновление in-memory;
   5. apply к `resolv.conf`;
   6. запоминание хэша.
   
   Если apply упал, desired не откатывается: статус `DRIFTED`, reconciler повторит попытку, клиент получает `APPLY_FAILED` с закоммиченным `generation`.
3. **Watcher следит за каталогом** файла:
   - фильтр по имени;
   - debounce ~200 мс, чтобы не реагировать на частичную запись при `cat >`;
   - периодический rescan (30 с) и форс-rescan при ошибке или переполнении fsnotify.
4. **Конкурентность.** Запись — под одним мьютексом сервиса. Чтение — снапшот desired под локом, файл читается без лока.
5. **Конфиг описан в proto** (`api/proto/dnsmgr/config/v1/config.proto`). Загрузка: YAML → JSON → `protojson` → `protovalidate`. Пути, `drift_policy`, `apply_mode`, `max_servers`, backup (`dir`, `required`, `require_mountpoint`), `debounce`, `rescan_interval`, `node_id`, `bootstrap_from_resolv_conf`, listeners (unix socket, опционально TCP), уровень и формат логов, reflection. Дефолты — в одном месте.

## 4. Раскладка

Раскладка описана в `CLAUDE.md` и в таблице границ скилла `go-code-style`. Дополнительно:
- `internal/watcher/watchertest/` — Go-реализация режимов из таблицы скилла `dhcp-simulator` (ручные сценарии — обычными командами над `.local/etc/resolv.conf`);
- `configs/config.yaml` — пример конфига; `configs/local.yaml` — конфиг для `make run-local` с путями в `./.local/`;
- `systemd/dnsmgrd.service`:
  - хардинг: `ProtectSystem=strict`, `ReadWritePaths=` на каталог `resolv.conf`, state и backup, `StateDirectory`, `RuntimeDirectory`, `NoNewPrivileges` и т.д.;
  - `RequiresMountsFor=<backup_dir>` — подумай и зафиксируй в спеке, нужен ли он: что важнее, стартовать без backup (чтение работает) или не стартовать вовсе.

## 5. API (proto, `dnsmgr.v1`)

```proto
service DnsReadService {
  rpc ListServers(ListServersRequest) returns (ListServersResponse);
}
service DnsWriteService {
  rpc AddServers(AddServersRequest) returns (AddServersResponse);
  rpc RemoveServers(RemoveServersRequest) returns (RemoveServersResponse);
}
```

- `DnsServer { string address; }`. Валидация protovalidate (`string.ip`); если встроенное правило не принимает zone id — CEL-правило. На сервере дополнительно `netip`.
- `ListServersResponse`:
  - `repeated DnsServer desired`;
  - `repeated DnsServer applied`;
  - `SyncStatus status`;
  - `string status_reason`;
  - `uint64 generation`;
  - `google.protobuf.Timestamp last_external_change_at`;
  - `google.protobuf.Timestamp observed_at`.
- Ответы write-методов возвращают итоговое состояние. Модель — та же, что `ListServersResponse`, но отдельным сообщением.
- `error_reason.proto` — enum `ErrorReason`: `ERROR_REASON_UNSPECIFIED`, `SERVER_ALREADY_EXISTS`, `SERVER_NOT_FOUND`, `TOO_MANY_SERVERS`, `BACKUP_UNAVAILABLE`, `RESOLV_CONF_UNMANAGED`, `APPLY_FAILED`, `STATE_CORRUPTED`. Передаётся в `google.rpc.ErrorInfo`. Маппинг — таблица в `go-code-style` §2; держи её в синхроне с кодом.
- Health (`grpc_health_v1`): отдельные статусы для `DnsReadService` и `DnsWriteService`.
- Reflection — по флагу конфига, по умолчанию выключен.
- Комментарий на каждое поле и rpc — на русском.
- `buf lint` `DEFAULT`. `buf breaking` — закомментированная заготовка.

## 6. CLI `dnsctl`

- `dnsctl list [-o table|json]` — desired и applied, статус. При `DRIFTED` — заметное предупреждение с причиной и временем внешнего изменения. При `RESOLV_CONF_UNMANAGED` — подсказка, кто, вероятно, владеет файлом.
- `dnsctl add <addr>...`, `dnsctl remove <addr>...`.
- Глобальные флаги:
  - `--socket` — по умолчанию `/run/dnsmgr/grpc.sock`;
  - `--addr` — TCP, взаимоисключающий с `--socket`;
  - `--timeout`.
- Ошибки — человекочитаемые, по `ErrorReason`.
- Коды выхода: `0` — успех, `1` — ошибка операции, `2` — ошибка использования.
- CLI тонкий: весь gRPC — в `client/internal/dnsclient`.

## 7. Сборка и линт

Настроены на этапе 0. Поддерживай их по ходу:
- новые моки — в `.mockery.yml`;
- новые зависимости — в allow-листы `depguard`, с обоснованием в теле коммита;
- `make run-local` — наполни: сборка, `configs/local.yaml`, каталоги в `./.local/`, сокет `./.local/run/dnsmgr.sock`;
- новые scope'ы — в скилл `commit`.

## 8. Тесты (e2e на этом этапе не делаем)

Правила — `go-testing`. Обязательный минимум:
- **`resolvconf`:**
  - golden-тесты: комментарии, `search`/`options`, CRLF, нет финального `\n`, IPv6 с zone, больше 3 nameserver, мусорное значение, пустой файл;
  - lossless round trip;
  - `FuzzParse` с инвариантами из `go-testing` §8.
- **`atomicwrite` и `storage`:** каждый пункт чеклиста `fs-durability` §7, включая компенсирующую запись и отсутствие `*.tmp`.
- **`watcher`** (реальная FS, `require.Eventually`): каждый режим `watchertest`; частичная запись даёт ровно одно событие после settle; rescan ловит пропущенное.
- **`reconciler`** (`testing/synctest`):
  - своя запись не считается внешней;
  - `no-dns` → внешнее изменение при `IN_SYNC`;
  - `enforce` + `flap` → backoff растёт;
  - симлинк → не боремся.
- **`dns.Service`:** fakes для store и applier; порядок шагов записи; откат при ошибке persist; поведение при ошибке apply.
- **`handlers/grpc`** через bufconn с production-интерсепторами: коды и `ErrorInfo.Reason` для каждой строки таблицы маппинга, работа protovalidate.
- **`client`:** против in-process сервера, golden-вывод `list` в table и json, коды выхода.
- Каждая строка таблицы скилла `dhcp-simulator` — Go-тест **и** ручной рецепт в `docs/failure-scenarios.md`.

## 9. Задел под кластер — НЕ реализовывать

Следующим этапом будет кластер из двух узлов с одинаковыми настройками. Сейчас только не мешай этому:
- в состоянии уже есть `generation` и `node_id`;
- `dns.Service` зависит от интерфейса хранилища, чтобы позже обернуть его реплицирующим слоем;
- статус сейчас считается для локального узла, но модель ответа расширяема: позже добавится статус по узлам.

Никаких заглушек `Replicator` и peer-конфигов.

## 10. Порядок работы

0. **Спека.** `/spec dns-management` создаёт `docs/specs/0001-dns-management/README.md`:
   - требования из §2 в виде `REQ-N`;
   - решения из §3;
   - потоки записи и чтения;
   - сценарии отказов (таблица со ссылками на REQ и будущие тесты);
   - альтернативы: почему не «всегда читать файл напрямую», почему JSON, а не БД, почему не fsnotify на сам файл;
   - ограничения;
   - **план реализации T-N → REQ → коммиты**.
   
   Скилл сам прогонит `reviewer`. **Остановись и покажи мне** спеку, открытые вопросы и находки ревьюера. После моего апрува — коммит `docs(spec): add spec 0001 dns management`.
1. Дальше — строго по плану из спеки. Ориентир по крупным шагам:
   1. `feat(api)` — proto сервисов и конфига, сгенерированный код;
   2. `feat(atomicwrite)`, `feat(storage)` — запись и хранилище;
   3. `feat(resolvconf)` — парсер и рендерер;
   4. `feat(watcher)` + `watchertest`, `feat(reconciler)`;
   5. `feat(service)`, `feat(grpc)`, `feat(server)` — use cases, хендлеры, health, wiring, конфиг, systemd, `run-local`;
   6. `feat(client)` — `dnsctl`;
   7. `docs` — `architecture.md`, `configuration.md`, `cli.md`, `failure-scenarios.md`.
2. После шагов 2, 4, 5 и 6 — `/verify`. Blocker и major исправь до перехода дальше. Остальное — в отчёт.
3. Заметные расхождения с предложениями агентов — в журнал решений `docs/ai-process.md`. Если я поправил тебя дважды в одном и том же — предложи правило в `CLAUDE.md` отдельным коммитом.
4. В конце каждого шага — короткий отчёт:
   - что сделано (коммиты);
   - какие REQ закрыты и какими тестами;
   - какие решения приняты;
   - что дальше.

Диаграммы (C4 на PlantUML, как принято в docs/specs):
- кладутся в docs/specs/0001-dns-management/diagrams/, рядом .puml и отрендеренный .svg;
  в README.md спеки вставляются как ![](diagrams/<name>.svg);
- C4 через стандартную библиотеку PlantUML (!include <C4/C4_Context>, <C4/C4_Container>,
  <C4/C4_Component>), без внешних URL;
- только там, где помогают понять, не больше 4–5:
  1. c1-context — оператор, dnsctl, dnsmgrd, DHCP-клиент, resolv.conf, системный и резервный диск;
  2. c2-container — dnsctl, dnsmgrd (gRPC API, reconciler, watcher, state store), файлы;
  3. seq-write — Add/Remove: проверка backup → primary → backup (компенсация) → apply → хэш;
  4. seq-drift — внешнее изменение: событие → debounce → чтение → сравнение хэша → статус/enforce;
  5. (по желанию) state — состояния IN_SYNC / DRIFTED / UNKNOWN / UNMANAGED и переходы;
- рендер: make diagrams (plantuml -tsvg), если plantuml установлен; если нет — закоммить
  только .puml и скажи мне, я отрендерю сам. В make check диаграммы не включать.
- Диаграммы обновляются в том же коммите, что и изменение поведения, которое они описывают.
