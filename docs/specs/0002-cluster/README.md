# 0002. Кластер из двух узлов

Статус: реализовано (2026-12-05)

Читабельное изложение — в [docs/cluster.md](../../cluster.md).

## Контекст

Исходное ТЗ: «плюсом будет, если реализовать этот сервис в рамках кластерной СХД, а не одноконтроллерной. Кластер состоит из двух узлов, настройки DNS должны быть одинаковыми».

СХД — это два контроллера. У каждого свой Linux, системный диск, резервный диск, `resolv.conf`, DHCP-клиент и свой `dnsmgrd` по спеке [0001](../0001-dns-management/README.md). Сейчас два экземпляра ничего друг о друге не знают: оператор, который добавил сервер на одном контроллере, должен повторить то же на втором.

Цель: desired (список серверов и его `generation`) одинаков на обоих узлах, а оператор может менять его через любой узел. Applied у каждого узла свой: файл пишет свой DHCP-клиент, и дрейф на одном узле не трогает другой.

Вне рамок этапа:
- автоматический выбор главного и failover: роль задаётся в конфиге;
- TLS и аутентификация между узлами;
- арбитр (третий голос);
- синхронизация конфигурации самого `dnsmgrd` (`max_servers`, `drift_policy` и т.п.): её выкатывает тот же, кто ставит сервис.

Допущения:
- A1. Узлы видят друг друга по TCP в сети кластера (внутренняя сеть СХД, недоступная клиентам).
- A2. На узлах одинаковые `max_servers`: ведомый не примет состояние, которое не может применить.
- A3. Часы узлов не используются для решений: порядок задаёт только `generation`.

## Как это сделано в индустрии

Есть четыре подхода. Все ссылки открыты и проверены 2026-12-05.

**1. Каждый контроллер настраивается отдельно.** NetApp E-Series: команда `set controller[a|b] DNSServers=...` «controller-specific», и её нужно «send this command to both controllers». Значение `auto` берёт DNS от DHCP ([CLI reference](https://docs.netapp.com/us-en/e-series-cli/commands-a-z/set-controller-dnsservers.html)). Lenovo ThinkSystem DE (та же платформа) в System Manager: выбрать контроллер, задать DNS вручную или «Automatically obtain DNS server addresses from DHCP server», затем «Repeat these steps for the other controller» ([Lenovo Docs](https://pubs.lenovo.com/thinksystem_system_manager_11.50.0/C825451A-94B6-494C-B492-5562BE6E4DD4_)). Синхронизации нет, одинаковость настроек — забота оператора.

**2. Реплицируемая база конфигурации с кворумом.** NetApp ONTAP: «RDB Quorum is a precondition for a fully functioning cluster», а кворум — это простое большинство здоровых узлов ([KB: Cluster HA и epsilon](https://kb.netapp.com/on-prem/ontap/Ontap_OS/OS-KBs/What_is_Cluster_HA_and_how_is_Epsilon_utilized_to_maintain_RDB_Quorum)). В двухузловом кластере большинства из одного узла нет, поэтому «Two-node clusters use cluster HA, in which neither node holds epsilon» ([ONTAP docs](https://docs.netapp.com/us-en/ontap/system-admin/quorum-epsilon-concept.html)). Цена: «If the partner is neither responding over the interconnect, nor taken over, a node will stop to serve data, despite being online» ([KB: two node clusters](https://kb.netapp.com/on-prem/ontap/Ontap_OS/OS-KBs/What_are_the_ONTAP_quorum_considerations_for_two_node_clusters)).

**3. Кворум для двух узлов и внешний арбитр.** Corosync votequorum: при двух голосах большинство — 2, поэтому `two_node: 1` ставит кворум «artificially to 1» и автоматически включает `wait_for_all`: кластер становится кворумным впервые, только когда «all nodes have been visible at least once at the same time» ([votequorum(5)](https://manpages.debian.org/trixie/corosync/votequorum.5.en.html)). Для честного решения при обрыве связи нужен третий голос: qdevice получает голос от «third-party arbitrator» и «highly recommended for 2 node clusters» ([corosync-qdevice(8)](https://manpages.debian.org/trixie/corosync-qdevice/corosync-qdevice.8.en.html)). ONTAP Select решает то же внешним mediator: «The salient feature of a two-node ONTAP Select cluster is the use of an external mediator service to resolve split-brain scenarios» ([ONTAP Select](https://docs.netapp.com/us-en/ontap-select/concept_ha_config.html)).

**4. Консенсус (Raft).** Лидера выбирает большинство: кандидат становится лидером, получив голоса «from a majority of the servers», и кластер работает, пока большинство серверов доступно ([статья Raft](https://raft.github.io/raft.pdf), [raft.github.io](https://raft.github.io/)). Реализация на Go [hashicorp/raft](https://github.com/hashicorp/raft) прямо разбирает два узла: «The quorum size is also 2... If either A or B fails, it is now impossible to reach quorum», и рекомендует 3 или 5 серверов.

### Вывод из обзора

1. Без третьей стороны два узла не могут честно решить, кто прав при обрыве связи: каждый видит только, что второй молчит. Индустрия либо добавляет арбитра (qdevice, mediator), либо останавливает обслуживание (ONTAP cluster HA), либо не синхронизирует вовсе (E-Series).
2. Безопасный вариант по умолчанию — не допускать двух пишущих. Тогда обрыв связи не порождает двух разных историй, а только останавливает запись на одной стороне.
3. Свежевключённый узел не должен затереть более новую конфигурацию. Это идея `wait_for_all`: не начинать решать, пока не увидел остальных.

## Рассмотренные варианты

| Вариант | Как работает | Плюсы | Минусы | Решение |
|---|---|---|---|---|
| Каждый узел отдельно | как E-Series: оператор повторяет команду на втором узле | ничего не нужно делать | не выполняет требование «настройки одинаковые»: забытый второй узел — разные DNS | отклонён |
| Равноправные узлы, синхронная отправка соседу | любой узел пишет у себя и отправляет соседу | запись работает на любом живом узле | две записи одновременно на разных узлах с одним `generation` — конфликт; при обрыве связи — две истории (split-brain), нужны правила слияния | отклонён: сложность и риск выше пользы |
| Общий диск | состояние лежит на диске, видном обоим контроллерам | одна копия — нет репликации | в задании такого диска нет, это допущение про железо; нужна блокировка между узлами | отклонён |
| Raft / etcd | консенсус, лидер по большинству | корректен, автоматический failover | на двух узлах большинства нет: отказ любого узла останавливает запись (у нас — только отказ главного), и ценой тяжёлой зависимости; для трёх строк в файле избыточно | отклонён для двух узлов, путь для 3+ |
| **Главный и ведомые** | пишет только главный, рассылает состояние ведомым; ведомые пересылают записи главному | конфликтов нет по построению: `generation` растёт в одном месте; просто проверять | запись стоит, пока главный недоступен; смена главного ручная | **выбран** |

## Терминология

| Термин | Определение |
|---|---|
| Роль | `standalone` (как в 0001), `primary` (главный) или `follower` (ведомый); задаётся в конфиге |
| Главный | единственный узел, который выполняет запись и увеличивает `generation` |
| Ведомый | узел, который принимает состояние главного и пересылает ему записи |
| Пир | другой узел из `cluster.peers`: у главного — ведомые, у ведомого — главный |
| Реплицируемое состояние | desired из 0001: `servers`, `generation`, `node_id` (кто записал), `updated_at` |
| Push | главный отправляет ведомому новое состояние после записи (`PushState`) |
| Догонялка | ведомый сам спрашивает состояние главного (`GetState`) при старте и раз в `sync_interval` |
| Закоммичено | запись сохранена в обе копии: `Add`/`Remove`/`Adopt` вернули успех или `APPLY_FAILED` (0001) |
| Стартовый опрос | главный спрашивает ведомых перед открытием записи (REQ-6) |

## Требования

Нумерация своя для спеки 0002. Требования 0001 действуют на каждом узле без изменений, если ниже не сказано иное. Интеграционные тесты `TestCluster_*` лежат в `cmd/dnsmgrd/internal/app` под тегом `integration`.

### REQ-1. Роли и обратная совместимость
Сервис ДОЛЖЕН работать в одной из ролей `standalone`, `primary`, `follower`, заданной в `cluster.role`. По умолчанию — `standalone`, и тогда поведение, API-ответы и конфиг совпадают с 0001.
- Критерии приёмки: без блока `cluster` все тесты 0001 зелёные; `ListServers` в `standalone` возвращает пустой `nodes`; межузловой listener не открывается.
- Проверка: все тесты 0001; `TestLoadConfig_cluster/standalone_default`; `TestCluster_standalone`.

### REQ-2. Запись выполняет только главный
КОГДА ведомый получает `AddServers` или `RemoveServers`, он ДОЛЖЕН переслать запрос главному с дедлайном клиента и вернуть клиенту ответ главного как есть (состояние главного или его gRPC-статус). КОГДА запрос не удалось отправить главному (соединение не установлено), ведомый ДОЛЖЕН вернуть `PRIMARY_UNAVAILABLE`. Если запрос отправлен, а ответа нет до дедлайна, ведомый ДОЛЖЕН вернуть `DEADLINE_EXCEEDED`: результат неизвестен, как у таймаута в 0001.
- Критерии приёмки: ошибки главного (`ALREADY_EXISTS`, `TOO_MANY_SERVERS`, ...) доходят до клиента ведомого с тем же кодом и `reason`; при недоступном главном — `UNAVAILABLE` с `reason` `PRIMARY_UNAVAILABLE`, desired и `resolv.conf` ведомого не изменились. Своё состояние ведомый меняет только через push или догонялку.
- Проверка: `TestForward_passesPrimaryError`, `TestForward_success`, `TestForward_unreachable`, `TestForward_deadlineAfterSend`, `TestToStatus_passesStatus`, `TestToStatus_reasons/PRIMARY_UNAVAILABLE`; `TestCluster_addOnFollower`, `TestCluster_primaryDown`.

### REQ-3. Рассылка после записи
Главный ДОЛЖЕН выполнять запись по протоколу 0001, а после того как она закоммичена, синхронно отправить снимок закоммиченного состояния каждому ведомому (`PushState`, параллельно, каждому с `push_timeout`) и только затем ответить клиенту. Ошибка отправки НЕ ДОЛЖНА проваливать запись: она логируется, а ведомый догоняет сам (REQ-5). Незакоммиченная запись не рассылается.
- Критерии приёмки: после успешного `add` на главном ведомый имеет тот же desired и `generation`, его `resolv.conf` обновлён; при недоступном ведомом клиент главного получает OK, в логе главного `Warn` «follower did not take the state» с `node_id`. Рассылка выполняется и после `APPLY_FAILED` главного и не выполняется после `BACKUP_UNAVAILABLE`. Push не держит мьютекс записи.
- Проверка: `TestReplicator_pushesCommitted`, `TestReplicator_pushBeforeReply`, `TestReplicator_peerDown`, `TestReplicator_afterApplyFailed`, `TestReplicator_notCommitted`, `TestReplicator_followerAhead/ahead_reported`, `TestReplicator_followerAhead/reordered_push_not_reported`; `TestCluster_addOnPrimary`.

### REQ-4. Ведомый принимает только более новое состояние
Ведомый ДОЛЖЕН принять состояние (`PushState` или ответ `GetState`), только если его `generation` больше своего. Принятое состояние сохраняется в обе копии как есть: `generation`, `node_id` и `updated_at` берутся из присланного, без `+1`. Затем оно применяется к своему `resolv.conf` по 0001; если файл — симлинк, состояние всё равно сохраняется, а apply пропускается (статус `UNMANAGED`). Состояние с равным `generation` и другим содержимым НЕ ДОЛЖНО приниматься: это `Error` в логе. Если не удалось записать резервную копию, ведомый ДОЛЖЕН вернуть основную копию к прежнему документу байт в байт (тот же `generation`), а не делать компенсирующую запись с `+1`.
- Критерии приёмки:
  - старый или равный `generation` → `accepted: false`, `local_generation` = свой, состояние и файл не изменились;
  - новый → `accepted: true`, обе копии содержат присланный `generation`, `node_id` главного;
  - закоммичено, но apply упал или файл — симлинк → `accepted: true`, статус ведомого `DRIFTED` или `UNMANAGED`;
  - отказ backup → ошибка `BACKUP_UNAVAILABLE`, `generation` и обе копии ведомого прежние;
  - ведомый с защёлкой `STATE_CORRUPTED` → ошибка `STATE_CORRUPTED`.
- Проверка: `TestService_Adopt/newer`, `TestService_Adopt/older`, `TestService_Adopt/same`, `TestService_Adopt/same_generation_conflict`, `TestService_Adopt/apply_failed`, `TestService_Adopt/unmanaged_target`, `TestService_Adopt/unmanaged_missing_target`, `TestService_Adopt/backup_unavailable`, `TestService_Adopt/corrupted`, `TestService_Adopt/duplicate_server`, `TestService_Adopt/invalid_server`, `TestService_Adopt/too_many_servers`; `TestStore_Commit/writes_as_is`, `TestStore_Commit_primaryNotDurable`; `TestStore_Commit_backupWriteFailsRestoresPrevious`, `TestStore_Commit_restoreFails`, `TestStore_Commit/not_newer`; `TestClusterHandler_PushState/accepted`, `TestClusterHandler_PushState/not_newer`, `TestClusterHandler_PushState/apply_failed`, `TestClusterHandler_PushState/conflict`, `TestClusterHandler_PushState/backup_unavailable`.

### REQ-5. Догонялка ведомого
Ведомый ДОЛЖЕН сразу после старта и затем каждые `sync_interval` (по умолчанию 10 с) запрашивать `GetState` у главного и принимать состояние по REQ-4. КОГДА у главного `generation` меньше своего, ведомый ДОЛЖЕН писать `Error` «primary is behind follower».
- Критерии приёмки: ведомый, пропустивший push (был остановлен), догоняет главного не позже чем через `sync_interval` после старта; недоступный главный не мешает ведомому стартовать и обслуживать чтение.
- Проверка: `TestFollower_catchUp/missed_push`, `TestFollower_catchUp/after_error`, `TestFollower_catchUp/primary_behind`, `TestFollower_catchUp/stops_on_cancel`, `TestFollower_catchUp/primary_down`, `TestFollower_peerNotPrimary` (synctest); `TestCluster_followerCatchUp`.

### REQ-6. Старт главного не затирает более новое состояние
Перед тем как открыть запись, главный ДОЛЖЕН запросить `GetState` у всех ведомых и, если у кого-то `generation` больше своего, сначала принять наибольший (REQ-4). Пока опрос не закончен, записи отклоняются с `PRIMARY_UNAVAILABLE`, а write health главного — `NOT_SERVING`. Опрос заканчивается, когда:
- ответили все ведомые и более новое состояние принято (или его нет);
- или истёк `startup_peer_timeout` (по умолчанию 30 с), и ни один ответивший не прислал более новое состояние — тогда запись открывается с `Warn` «startup without followers» и `node_id` неопрошенных.

Если более новое состояние прислано, но `Adopt` не удался (например, у главного недоступен backup), запись НЕ ДОЛЖНА открываться по таймауту: главный повторяет `Adopt` раз в `sync_interval`.
- Критерии приёмки: главный со старым состоянием (потерян системный диск, backup старый) после старта имеет состояние ведомого; с недоступным ведомым запись открывается через `startup_peer_timeout`; при неудачном `Adopt` запись остаётся закрытой; отмена ctx во время опроса не открывает запись.
- Проверка: `TestStartup_adoptsNewest/old_backup`, `TestStartup_adoptsNewest/primary_empty`, `TestStartup_timeout`, `TestStartup_lateFollower`, `TestStartup_adoptFails`, `TestStartup_gateClosed`, `TestStartup_canceled`, `TestStartup_peerNotFollower` (synctest); `TestService_holdWrites`; `TestReconciler_checkWritesNow`; `TestCluster_primaryStartupAdopts`, `TestCluster_primaryStartupTimeout`.

### REQ-7. Дрейф у каждого узла свой
Детект внешних изменений, `drift_policy` и reconciler (0001 REQ-3, REQ-4) ДОЛЖНЫ работать на каждом узле независимо, со своим `resolv.conf`. Дрейф на ведомом не меняет desired и не затрагивает главного.
- Критерии приёмки: DHCP перетёр файл ведомого → у ведомого `DRIFTED`, у главного `IN_SYNC`; дрейф ведомого виден в `list` обоих узлов через `nodes`.
- Проверка: `TestCluster_followerDrift`.

### REQ-8. Чтение показывает все известные узлы
`ListServers` ДОЛЖЕН возвращать локальное состояние в `state`, как в 0001, и в `nodes` — локальный узел и каждого пира из конфига (`GetState` с таймаутом `push_timeout`, параллельно). Недоступный пир — строка с `reachable: false`, `role` и `node_id` из конфига и пустым `state`, а не ошибка запроса. `GetState` сам пиров не опрашивает.
- Критерии приёмки: при недоступном пире `list` отвечает OK не дольше `push_timeout` плюс локальное чтение; в `standalone` `nodes` пуст.
- Проверка: `TestHandler_ListServers_nodes/all_reachable`, `TestHandler_ListServers_nodes/peer_down`, `TestHandler_ListServers_nodes/peer_hangs`, `TestHandler_ListServers_nodes/role_from_answer`, `TestHandler_ListServers_nodes/standalone_empty`; `TestCluster_followerDrift`, `TestCluster_primaryDown`.

### REQ-9. Межузловой порт и неверные роли
Межузловой сервис ДОЛЖЕН слушать отдельный TCP-адрес `cluster.listen`, а не клиентский unix-сокет. Узел ДОЛЖЕН отклонять с `NOT_PRIMARY` запросы, которые в его роли невозможны: `PushState` на узел не в роли ведомого; запись, пришедшую на межузловой порт ведомого (иначе при двух ведомых запись ходила бы по кругу).
- Критерии приёмки: в `primary`/`follower` открыт TCP `cluster.listen`; `PushState` на главного → `FAILED_PRECONDITION`, `reason` `NOT_PRIMARY`, состояние не изменилось; оба узла `primary` → push отклоняется, `Error` в логе обоих; оба `follower` → пересланная запись получает `NOT_PRIMARY`.
- Проверка: `TestClusterHandler_PushState/on_primary`, `TestForwardTarget_onFollower`, `TestReplicator_peerNotFollower`, `TestClusterServices`; `TestCluster_bothPrimary`, `TestCluster_bothFollower`.

### REQ-10. Конфиг кластера проверяется на старте
Конфиг ДОЛЖЕН отклоняться на старте (код 1, ошибка с именем поля), если:
- в `standalone` задан `peers` или `listen`;
- в `primary`/`follower` не задан `listen`;
- у `follower` не ровно один пир, у `primary` нет пиров;
- у пира пустой `node_id` или `address` не `host:port`;
- `node_id` пиров повторяются или совпадают со своим;
- `sync_interval`, `push_timeout` или `startup_peer_timeout` не больше нуля.
- Проверка: `TestLoadConfig_cluster/standalone_default`, `TestLoadConfig_cluster/standalone_with_peers`, `TestLoadConfig_cluster/standalone_with_listen`, `TestLoadConfig_cluster/no_listen`, `TestLoadConfig_cluster/follower_two_peers`, `TestLoadConfig_cluster/primary_no_peers`, `TestLoadConfig_cluster/bad_peer_address`, `TestLoadConfig_cluster/duplicate_peer`, `TestLoadConfig_cluster/peer_is_self`, `TestLoadConfig_cluster/zero_duration`, `TestLoadConfig_cluster/primary_ok`, `TestLoadConfig_cluster/follower_ok`, `TestLoadConfig_cluster/unknown_role`; `TestClusterRole`. Пустой `node_id` пира отклоняет protovalidate (`min_len: 1`).

### REQ-11. `dnsctl list` показывает узлы
КОГДА `nodes` не пуст, `dnsctl list` ДОЛЖЕН выводить таблицу узлов (`node_id`, роль, reachable, generation, status), а под ней desired и applied локального узла, как сейчас. `-o json` отдаёт ответ целиком.
- Проверка: golden-тесты `TestList_golden/cluster_table`, `TestList_golden/cluster_json`, `TestList_golden/cluster_peer_unreachable_table` в `client/internal/cli`; `TestErrors_byReason/primary_unavailable`, `TestErrors_byReason/not_primary`.

## Решение

1. **Главный и ведомые, роль в конфиге.** Пишет один узел, поэтому `generation` растёт в одном месте, и конфликтов нет по построению. Ручная роль — честная замена арбитру, которого в задании нет: при отказе главного оператор решает сам (см. «Ограничения»).
2. **Сначала локальный протокол, потом рассылка.** Главный отвечает за свою запись по 0001 и не ждёт подтверждения ведомых для OK. Ведомый, пропустивший push, догоняет сам, поэтому отказ ведомого не останавливает запись на главном — в отличие от ONTAP cluster HA, где без партнёра останавливается всё.
3. **Ведомый пересылает, а не пишет сам.** Иначе два узла увеличивали бы `generation` независимо — это вариант «равноправные узлы» с его конфликтами.
4. **«Новее» = больше `generation`.** Это единственный порядок, который не зависит от часов узлов. Равный `generation` с другим содержимым не может возникнуть при одном главном; если возник — это ошибка конфигурации, и молча выбирать одну сторону нельзя.
5. **Ведомый не создаёт своих поколений.** Поэтому при отказе backup во время `Adopt` основная копия возвращается к прежнему документу, а не получает компенсирующий `generation + 1`, как запись на главном (`fs-durability` §5). Иначе у ведомого появился бы `generation`, которого нет у главного, и он отвергал бы все следующие push.
6. **Старт главного ждёт ведомых — аналог `wait_for_all`.** Главный, потерявший системный диск, иначе поднялся бы со старым backup, записал бы `generation` поверх и разослал бы старый список. Ожидание ограничено `startup_peer_timeout`: сломанный ведомый не должен навсегда запрещать запись (в corosync это ручное снятие `wait_for_all`; у нас — таймаут с предупреждением). Но если более новое состояние уже прислано, таймаут запись не открывает: его нельзя потерять.
7. **Межузловой трафик — отдельный TCP-порт.** Клиентский сокет остаётся `0600` для root на своём узле; межузловой адрес слушает сеть кластера. Ведомый пересылает записи в `DnsWriteService` главного, зарегистрированный и на межузловом порту.
8. **Чтение опрашивает пиров каждый раз.** Это продолжение «GET не врёт» из 0001: показывать кешированный статус соседа значило бы показывать устаревшие данные.

## Описание

### Компоненты и данные

![Кластер из двух узлов](diagrams/c2-container-cluster.svg)

Исходник: [c2-container-cluster.puml](diagrams/c2-container-cluster.puml)

```
internal/dns/service.go        + Adopt, флаг «идёт стартовый опрос»
internal/storage/store.go      + Commit (запись готового состояния)
internal/cluster/
  peer.go         интерфейс Peer (Push, GetState) в доменных типах
  replicator.go   главный: Push всем ведомым после записи, логи об отставании
  follower.go     ведомый: цикл догонялки
  startup.go      главный: опрос ведомых перед открытием записи
internal/handlers/cluster/
  cluster.go      ClusterService (PushState, GetState)
  peers.go        gRPC-клиенты к пирам: реализация cluster.Peer и forwarder
internal/handlers/dns/dns.go   WriteService пишет через локальный сервис или forwarder
cmd/dnsmgrd/internal/app       выбор по роли, межузловой listener, запуск горутин
```

`internal/cluster` работает с `dns.State` через интерфейс `Peer`; сгенерированные типы из `gen/proto` используются там же, где сейчас: в `internal/handlers/**` и `cmd/dnsmgrd/**`.

### API

Межузловой сервис — соседний файл `api/proto/dnsmgr/v1/cluster.proto` в том же модуле и пакете `dnsmgr.v1`; код генерируется в `gen/proto/dnsmgr/v1`, как для `dns.proto`:

```proto
// Внутренний сервис для обмена состоянием между узлами кластера.
// Не предназначен для клиентов: dnsctl его не использует.
service ClusterService {
  // Главный отправляет ведомому новое состояние после записи.
  rpc PushState(PushStateRequest) returns (PushStateResponse);
  // Текущее состояние узла: desired с generation и локальный статус.
  rpc GetState(GetStateRequest) returns (GetStateResponse);
}

message ReplicatedState {
  uint64 generation = 1;
  string node_id = 2; // узел, сделавший запись (всегда главный)
  google.protobuf.Timestamp updated_at = 3;
  repeated string servers = 4; // protovalidate: каждый — ip
}

message PushStateRequest {
  ReplicatedState state = 1; // protovalidate: required
}

message PushStateResponse {
  // Принято ли состояние; false, если generation не больше локального.
  bool accepted = 1;
  uint64 local_generation = 2;
}

message GetStateRequest {}

message GetStateResponse {
  string node_id = 1;
  Role role = 2;
  ReplicatedState state = 3;
  DnsState local = 4; // статус resolv.conf этого узла
}
```

Клиентский API, `dnsmgr.v1` (добавления обратно совместимы):

```proto
enum Role { ROLE_UNSPECIFIED = 0; ROLE_STANDALONE = 1; ROLE_PRIMARY = 2; ROLE_FOLLOWER = 3; }

message NodeState {
  string node_id = 1;
  Role role = 2;
  bool reachable = 3;
  DnsState state = 4; // пусто, если reachable = false
}

message ListServersResponse {
  DnsState state = 1;            // локальный узел, как раньше
  repeated NodeState nodes = 2;  // все известные узлы, включая локальный; пусто в standalone
}
```

`Role`, `NodeState` и `ClusterService` — в одном пакете `dnsmgr.v1`: межузловой сервис использует `DnsState` и `Role`, и отдельный пакет ничего бы не дал. Клиенту `dnsctl` межузловой сервис не нужен, он его не вызывает.

### Как `Adopt` ложится на текущую запись

Сейчас `dns.Service.write`:
1. `prepare`: защёлка `corrupted`, разбор адресов, мутация;
2. чтение файла, отказ при симлинке (`ErrResolvConfUnmanaged`);
3. `store.Save(cur, servers)` — store сам ставит `generation + 1`, `node_id`, `updated_at`, а при отказе backup делает компенсирующую запись с `+1`;
4. чтение файла и `apply`.

`Adopt` отличается в трёх местах: вместо `prepare` — проверка «новее локального»; вместо `Save` — запись готового состояния без компенсации с `+1` (решение 5); симлинк не отменяет сохранение. Поэтому до фичи — два `refactor`-коммита без изменения поведения:

1. `storage`: новый `Commit(ctx, cur, next State)` пишет `next` как есть. Общая часть с `Save` (проверка копий, запись primary, затем backup) выносится; различается только откат при сбое: `Save` — компенсация с `+1`, как сейчас; `Commit` — возврат основной копии к документу `cur` байт в байт. `Commit` проверяет `next.Generation > cur.Generation`. В `dns.Store` добавляется `Commit`, фейки обновляются.
2. `dns.Service`: шаги 3–4 выносятся в `commitLocked(ctx, persist func(cur State) (State, error))`. `write` передаёт `store.Save(cur, servers)`, `Adopt` — `store.Commit(cur, st)`. Проверка симлинка остаётся в `write`; в `commitLocked` при симлинке apply пропускается, состояние остаётся сохранённым.

Существующие `TestStore_*` и `TestService_*` проверяют, что поведение 0001 не изменилось.

```go
// Adopt stores a state written by the primary: it keeps the primary's
// generation instead of incrementing, and refuses anything not newer.
func (s *Service) Adopt(ctx context.Context, st State) (Observation, error)
```

`Adopt` возвращает `ErrNotNewer`, если `st.Generation` меньше или равен своему с тем же содержимым, и `ErrStateConflict`, если `generation` равен, а серверы другие. Адреса проверяются той же валидацией, что и `add`, включая `max_servers` (A2). Новые sentinel-ошибки — в `internal/dns/errors.go`.

### Поток записи

На главном:
1. Клиент или ведомый вызывает `AddServers` на главном.
2. `dns.Service.Add` — протокол 0001. Если идёт стартовый опрос — `ErrPrimaryUnavailable` («primary is syncing with followers») до любых проверок.
3. Если закоммичено (`err == nil` или `errors.Is(err, dns.ErrApply)`), обёртка записи на главном берёт снимок закоммиченного состояния и вызывает `Replicator.Push` вне мьютекса сервиса. Ответ клиенту — после рассылки.
4. Ведомый не ответил или ответил ошибкой → `Warn` «follower did not take the state» с `node_id`. Ответ `accepted: false` с `local_generation` больше **текущего** `generation` главного → `Error` «follower is ahead of primary». С отправленным `generation` не сравнивается: при двух записях подряд push может прийти позже следующего.

На ведомом (диаграмма «Запись на ведомом» в разделе «Диаграммы»):
1. `WriteService` ведомого вызывает forwarder: тот же интерфейс из промпта, proto на входе и выходе, без перевода в доменные типы.
2. Forwarder зовёт главного с дедлайном клиента. Ответ главного (`DnsState` главного или его gRPC-статус) возвращается клиенту как есть: `errmap.ToStatus` пропускает ошибки, которые уже несут gRPC-статус, без повторного маппинга. Соединение не установлено → `PRIMARY_UNAVAILABLE`.

Выбор «локальный сервис или forwarder» делается один раз в `cmd/dnsmgrd/internal/app/init.go`. Проверок роли в методах нет.

### Догонялка и старт

- Ведомый (диаграмма «Догонялка ведомого»): горутина `Follower.Run` в errgroup приложения; сразу и раз в `sync_interval` — `GetState` главного, затем `Adopt`. `ErrNotNewer` при равном `generation` — норма, не логируется; меньший `generation` у главного — `Error` «primary is behind follower»; недоступный главный — `Debug`.
- Главный (диаграмма «Старт главного»): `dns.Service` создаётся с флагом «идёт стартовый опрос». Горутина `Startup.Run` в errgroup приложения стартует после listeners, опрашивает ведомых, при необходимости делает `Adopt` и снимает флаг. Отмена ctx флаг не снимает.
- Bootstrap: на главном `bootstrap_from_resolv_conf` выполняется после стартового опроса и только если ни один ведомый не ответил с `generation > 0`. На ведомом флаг игнорируется с `Warn`: импорт создал бы свой `generation = 1` (решение 4).

### Write health

- Главный: `SERVING` = backup доступен (как в 0001) **и** стартовый опрос закончен. Владелец один — reconciler, как сейчас: `dns.Service.CheckWrites` возвращает `ErrPrimaryUnavailable` («primary is syncing with followers»), пока флаг стоит, поэтому периодическая проверка не откроет health раньше времени.
- Ведомый: состояние своего backup, как в 0001: без него ведомый не может принять состояние главного. Пересылка health не трогает: недоступность главного видна по ответу `PRIMARY_UNAVAILABLE` и по `nodes` в `list`.

### Поток чтения

`ListServers`: локальное наблюдение (0001) → `state`. Затем параллельно `GetState` каждого пира с `push_timeout`; `nodes` = локальный узел + пиры в порядке конфига. Ведомый знает только главного, поэтому у него в `nodes` два узла. Отставание видно по `generation` в `nodes`, отдельного поля нет.

### Ошибки и коды

| `ErrorReason` | Код gRPC | Когда |
|---|---|---|
| `PRIMARY_UNAVAILABLE` | `UNAVAILABLE` | ведомый не смог отправить запись главному; главный ещё не закончил стартовый опрос (`ErrPrimaryUnavailable` («primary is syncing with followers»)) |
| `NOT_PRIMARY` | `FAILED_PRECONDITION` | запрос невозможен в роли узла: `PushState` на узел не в роли ведомого; запись на межузловой порт ведомого |

Маппинг — в `internal/handlers/errmap`, как остальные. Ошибка, которая уже несёт gRPC-статус (пересланный ответ главного), не перемаппится.

### Конфигурация

```yaml
cluster:
  role: primary            # standalone | primary | follower
  listen: 0.0.0.0:7070     # TCP для межузлового сервиса
  peers:                   # у главного — ведомые, у ведомого — один главный
    - node_id: ctrl-b
      address: 10.0.0.2:7070
  sync_interval: 10s
  push_timeout: 2s
  startup_peer_timeout: 30s
```

`role` — enum в `config.proto` с короткими значениями в YAML, как остальные. Правила проверки — REQ-10.

## Сценарии отказов

| Сценарий | Ожидаемое поведение | REQ | Тест |
|---|---|---|---|
| `add` на главном | ведомый получил тот же desired и `generation`, его файл обновлён | 3, 4 | `TestCluster_addOnPrimary` |
| `add` на ведомом | переслан главному, дальше как выше | 2, 3 | `TestCluster_addOnFollower` |
| ошибка главного при пересылке (`ALREADY_EXISTS`) | клиент ведомого получает тот же код и `reason` | 2 | `TestForward_passesPrimaryError` |
| главный остановлен, `add` на ведомом | `PRIMARY_UNAVAILABLE`; desired и файл ведомого не изменились | 2 | `TestCluster_primaryDown`, `TestForward_unreachable` |
| связь с главным оборвалась посреди пересланной записи | `PRIMARY_UNAVAILABLE`: gRPC не отличает «не отправлено» от «оборвано после отправки», запись могла пройти; `dnsctl` просит проверить `list` | 2 | `TestForward_unreachable` |
| пересылка отправлена, главный не ответил до дедлайна | `DEADLINE_EXCEEDED`: запись могла пройти; ведомый узнает о ней через push или догонялку | 2 | `TestForward_deadlineAfterSend` |
| ведомый остановлен, на главном 2 записи, ведомый запущен | главный отвечает OK с `Warn`; ведомый догнал за ≤ `sync_interval` | 3, 5 | `TestCluster_followerCatchUp`, `TestFollower_catchUp/missed_push` |
| ведомый недоступен во время записи | запись на главном OK, `Warn` с `node_id` ведомого | 3 | `TestReplicator_peerDown` |
| главный упал после коммита, до push | ведомый догоняет за ≤ `sync_interval` после возврата главного | 5 | `TestFollower_catchUp/missed_push` |
| `APPLY_FAILED` на главном | изменение закоммичено и разослано | 3 | `TestReplicator_afterApplyFailed` |
| `BACKUP_UNAVAILABLE` на главном | компенсация 0001 (`generation + 1` со старым списком), рассылки нет; ведомый позже догонит тот же список с большим `generation` | 3, 5 | `TestReplicator_notCommitted`, `TestFollower_catchUp/after_compensation` |
| главный стартует со старым состоянием, у ведомого новее | главный принял состояние ведомого до открытия записи | 6 | `TestCluster_primaryStartupAdopts`, `TestStartup_adoptsNewest` |
| главный потерял обе копии (`generation = 0`), ведомый жив | главный принял состояние ведомого; bootstrap не выполняется | 6 | `TestStartup_adoptsNewest/primary_empty` |
| ведомый недоступен при старте главного | запись открылась по `startup_peer_timeout`, `Warn` | 6 | `TestCluster_primaryStartupTimeout`, `TestStartup_timeout` |
| стартовый `Adopt` главного упал (нет backup) | запись не открывается, `Adopt` повторяется раз в `sync_interval`; отмена ctx оставляет запись закрытой | 6 | `TestStartup_adoptFails`, `TestStartup_gateClosed` |
| запись на главном до окончания опроса | `PRIMARY_UNAVAILABLE`, write health `NOT_SERVING`; после опроса health `SERVING` сразу | 6 | `TestService_holdWrites`, `TestReconciler_checkWritesNow`, `TestCluster_primaryStartupTimeout` |
| `PushState` со старым или равным `generation` | `accepted: false`, состояние не изменилось | 4 | `TestService_Adopt/older`, `TestService_Adopt/same`, `TestClusterHandler_PushState/not_newer` |
| равный `generation`, другие серверы | `accepted: false`, `Error` в логе ведомого | 4 | `TestService_Adopt/same_generation_conflict` |
| backup ведомого недоступен при push | `BACKUP_UNAVAILABLE`, `generation` ведомого прежний; главный: `Warn`; ведомый догонит после возврата диска | 4, 5 | `TestService_Adopt/backup_unavailable`, `TestStore_Commit_backupWriteFailsRestoresPrevious`, `TestStore_Commit_restoreFails`, `TestFollower_catchUp/after_error` |
| сбой ведомого посреди `Adopt` | как сбой посреди записи 0001: на старте выигрывает валидная копия с большим `generation`; догонялка довершает | 4, 5 | существующие `TestStore_Load_crash/*`, `TestStore_Commit/crash_between_copies` |
| apply на ведомом упал после сохранения | `accepted: true`, статус ведомого `DRIFTED`, reconciler повторит | 4 | `TestService_Adopt/apply_failed` |
| файл ведомого — симлинк при push (в том числе висячий) | `accepted: true`, состояние сохранено, статус `UNMANAGED`, повторов apply нет | 4 | `TestService_Adopt/unmanaged_target`, `TestService_Adopt/unmanaged_missing_target` |
| ведомый с защёлкой `STATE_CORRUPTED` | `PushState` → `STATE_CORRUPTED`; главный: `Warn`; лечится перезапуском ведомого | 4 | `TestService_Adopt/corrupted` |
| у ведомого `max_servers` меньше (нарушено A2) | `Adopt` → `TOO_MANY_SERVERS`, главный: `Warn` при каждом push; расхождение до исправления конфига | 4 | `TestService_Adopt/too_many_servers` |
| DHCP перетёр файл на ведомом | у ведомого `DRIFTED`, у главного `IN_SYNC`; виден в `nodes` обоих | 7, 8 | `TestCluster_followerDrift` |
| пир недоступен при `list` | `reachable: false`, остальное OK | 8 | `TestHandler_ListServers_nodes/peer_down` |
| оба узла `primary` | push отклоняется с `NOT_PRIMARY`, `Error` «peer is not a follower» в логе обоих, в том числе у уже работающего главного | 9 | `TestCluster_bothPrimary`, `TestReplicator_peerNotFollower`, `TestStartup_peerNotFollower` |
| оба узла `follower` | пересланная запись получает `NOT_PRIMARY`, по кругу не ходит | 9 | `TestCluster_bothFollower` |
| на старте главного ведомый отвечает с `role: primary` | `Error` «peer is not a follower»; его состояние не принимается | 6, 9 | `TestStartup_peerNotFollower` |
| ведомый впереди главного во время работы (главный стартовал по таймауту без него и записал) | push отклоняется, `Error` «follower is ahead of primary» у главного и «primary is behind follower» у ведомого; desired расходятся до ручного вмешательства | 3, 5 | `TestReplicator_followerAhead`, `TestFollower_catchUp/primary_behind` |
| ответ догонялки пришёл после более новой рассылки | ответ старше состояния ведомого, но `Error` нет: это гонка, а не отставший главный | 5 | `TestFollower_pushDuringCatchUp` |
| `bootstrap_from_resolv_conf` на обоих узлах | ведомый не создаёт своего `generation`; главный импортирует свой файл после опроса, ведомый догоняет | 6 | `TestCluster_bootstrapByRole` |
| две записи подряд, push второй пришёл раньше первой | первый push отклонён как не новее, ошибки «ahead» нет; итог — последняя запись | 3, 4 | `TestReplicator_followerAhead/reordered_push_not_reported` |
| `standalone` | поведение и ответы 0001, `nodes` пуст | 1 | все тесты 0001, `TestCluster_standalone` |
| неверный блок `cluster` | отказ старта, код 1, ошибка с именем поля | 10 | `TestLoadConfig_cluster/*` (перечислены в REQ-10) |
| главный вернулся после долгого отказа | ведомый переподключается не позже чем через секунду и снова пересылает записи | 2, 5 | ручная проверка на демо (`dc stop node-a`, подождать, `dc start node-a`, запись на `node-b`); `TestCluster_addOnFollower` проверяет только короткий разрыв |
| роль в конфиге не задана (конфиг без проверки) | `app.New` отказывает с ошибкой, без паники | 1 | `TestClusterRole`, `TestInitRole_unknown` |

Интеграционные тесты (`TestCluster_*`, тег `integration`) поднимают два настоящих `app.App` в одном процессе: у каждого свои `t.TempDir()` для `resolv.conf`, state и backup, и межузловой TCP на loopback: порт заранее занимается и освобождается (`freeAddr`), а заведомо недоступный пир — `127.0.0.1:1`; короткие интервалы в конфиге и `require.Eventually`. Unit-тесты таймеров — `testing/synctest`.

## Диаграммы

![Кластер из двух узлов](diagrams/c2-container-cluster.svg)

Исходник: [c2-container-cluster.puml](diagrams/c2-container-cluster.puml)

![Запись на ведомом](diagrams/seq-write-on-follower.svg)

Исходник: [seq-write-on-follower.puml](diagrams/seq-write-on-follower.puml)

![Догонялка ведомого](diagrams/seq-follower-catch-up.svg)

Исходник: [seq-follower-catch-up.puml](diagrams/seq-follower-catch-up.puml)

![Старт главного](diagrams/seq-primary-startup.svg)

Исходник: [seq-primary-startup.puml](diagrams/seq-primary-startup.puml)

## Ограничения

- **Смена главного ручная.** Автоматического failover нет: при отказе главного запись стоит, чтение работает. Оператор переводит ведомого в `primary` правкой конфига и перезапуском (порядок — в `docs/configuration.md`). Старого главного перед возвратом нужно перевести в `follower`, иначе будет два главных (это обнаруживается, но не исправляется само).
- **В проде нужен арбитр или выборы лидера.** Без третьей стороны два узла не отличают «сосед умер» от «пропала связь» (вывод из обзора). Ручная роль перекладывает это решение на человека.
- **Старт главного по таймауту может разойтись с ведомым.** Если ведомый недоступен все `startup_peer_timeout`, а у него было более новое состояние, главный откроет запись со своим. Это видно (`Error` у обоих, разные `generation` в `nodes`), но не исправляется само — та же цена, что у ручного снятия `wait_for_all`.
- **Межузловой TCP без TLS и аутентификации.** Любой, кто достанет до `cluster.listen`, может отправить `PushState`, а также изменить DNS через `DnsWriteService` на этом порту. Защита — только сеть кластера (A1); при старте — `Warn`, как для клиентского TCP в 0001. TLS — следующий шаг.
- **Ручная смена главного может потерять запись,** если старый главный успел закоммитить и не разослать её: вернувшись ведомым, он окажется впереди нового главного. Это видно (`Error` «primary is behind follower»); порядок действий, который её сохраняет, — в `docs/configuration.md` (перезапуск нового главного до первой записи).
- **Разошедшиеся истории не сливаются.** Если ведомый оказался впереди (главный стартовал по таймауту без него), при равном `generation` ведомый отклоняет состояние главного с `Error`, а при большем — принимает его и теряет свою запись. Так же на старте главного равный `generation` с другим содержимым не принимается и не считается ошибкой. Видно по `Error` у ведомого и разным `generation` в `nodes`; исправляется вручную.
- **Пир не проверяется по `node_id`.** Узел верит адресу из конфига: неверный адрес (чужой кластер) будет принят за своего пира. Защита — сеть кластера и конфиг.
- **Ведомый не видит свою запись сразу при обрыве только рассылки.** Если главный не может отправить состояние ведомому, а пересылка работает, запись на ведомом вернёт OK, а его `list` покажет её не раньше `sync_interval`. Таймаут клиента должен покрывать запись плюс `push_timeout`.
- **Состояние, которое главный не может принять на старте** (например, у ведомого больше серверов, чем `max_servers` главного), держит запись закрытой, пока конфиг не исправят: в логе `Warn` раз в `sync_interval`.
- **Ведомый видит только главного,** а не других ведомых (для N > 2): в его `nodes` только два узла.

## Масштабирование на N узлов

Схема та же: главный рассылает состояние всем ведомым из `peers`, ведомые догоняют сами, старт главного опрашивает всех. Для автоматического failover на трёх и более узлах — Raft (например, `hashicorp/raft`): там лидера выбирает большинство. Наша схема похожа на «Raft без выборов»: один пишущий, монотонный номер, ведомые принимают только более новое. Разница не только в выборах: Raft подтверждает запись после репликации на большинство, а у нас OK приходит после записи на главном. При переходе на Raft `Adopt` остаётся способом применить принятое состояние, а подтверждение записи и выбор главного меняются.

## План реализации

| Задача | Содержание | REQ | Коммит(ы) |
|---|---|---|---|
| T-1 | `Store.Commit` с возвратом к прежнему документу при сбое | 4 | `refactor(storage): write a ready state without stamping it` |
| T-2 | `Service.commitLocked`: общий хвост записи для `write` и будущего `Adopt` | — | `refactor(service): share the persist and apply steps of a write` |
| T-3 | `cluster.proto`, `Role`, `NodeState`, `nodes`, `PRIMARY_UNAVAILABLE`, `NOT_PRIMARY`; `make gogen` | 1, 8 | `feat(api): add the cluster service and node states` |
| T-4 | блок `cluster` в `config.proto` и проверки | 10 | `feat(config): add the cluster block` |
| T-5 | `Service.Adopt`, `ErrPrimaryUnavailable` («primary is syncing with followers»); `internal/cluster`: replicator, follower, startup | 3, 4, 5, 6 | `feat(cluster): replicate desired state from the primary` |
| T-6 | CLAUDE.md (Layout), `go-code-style` §1, depguard для `internal/cluster` и `internal/handlers/cluster` | — | `chore(ai): add the cluster packages to the layout and boundaries` |
| T-7 | `ClusterService`, клиенты пиров, forwarder, `ToStatus` для готовых статусов, `nodes` в `ListServers` | 2, 8, 9 | `feat(grpc): serve the cluster service and forward writes` |
| T-8 | сборка по роли, межузловой listener, горутины follower/startup | 1, 5, 6, 7 | `feat(server): wire cluster roles into dnsmgrd` |
| T-9 | таблица узлов в `dnsctl list` | 11 | `feat(client): show cluster nodes in dnsctl list` |
| T-10 | интеграционные `TestCluster_*` (если не вошли в T-5…T-8) | 1–9 | `test(cluster): run two nodes in one process` |
| T-11 | runtime `Dockerfile`, `deploy/compose`, `demo-up`/`demo-down` | — | `build(build): run a two-node demo in docker compose` |
| T-12 | `architecture.md`, `configuration.md`, `failure-scenarios.md`, README | — | `docs(docs): describe the two-node cluster` |

После T-5, T-8 и T-11 — `/verify`.

## Принятые решения

| Дата | Решение | Причина |
|---|---|---|
| 2026-12-05 | Схема «главный и ведомые», роль в конфиге | выбрана пользователем; обоснование — «Решение», п. 1 |
| 2026-12-05 | Ссылка на Red Hat (configuring-quorum-devices) заменена на man-страницу `corosync-qdevice(8)` | страница Red Hat без JavaScript отдаёт только оглавление; рекомендация qdevice для двух узлов подтверждена в `corosync-qdevice(8)` |
| 2026-12-05 | «Конфигурация ONTAP лежит в RDB» сформулировано как «кворум RDB — условие работы кластера» | на проверенных страницах есть только второе |
| 2026-12-05 | При сбое backup во время `Adopt` основная копия возвращается к прежнему документу, без компенсации с `+1` (отступление от `fs-durability` §5) | предложил ревьюер (blocker): компенсация с `+1` на ведомом создаёт `generation`, которого нет у главного, и ломает репликацию навсегда; прежний документ — законное состояние главного, повторное использование номера не возникает |
| 2026-12-05 | Ответ главного на ведомом — как есть (состояние главного) | «ответ главного» из промпта; своё состояние ведомого видно в `nodes` |
| 2026-12-05 | `accepted: true` для любого закоммиченного `Adopt`, в том числе с `APPLY_FAILED` и `UNMANAGED` | состояние уже сохранено; статус apply ведомого виден в `nodes` (ревьюер) |
| 2026-12-05 | Отставание ведомого видно по `generation` в `nodes`, отдельного поля нет | меньше API; сравнение делает `dnsctl` |
| 2026-12-05 | `bootstrap_from_resolv_conf`: на ведомом игнорируется, на главном — после стартового опроса | иначе узел создал бы свой `generation = 1` с другим содержимым (решение 4; ревьюер) |
| 2026-12-05 | `GetState` пиров в `list` — с таймаутом `push_timeout`, без отдельного параметра | один таймаут межузлового вызова проще |
| 2026-12-05 | Write health ведомого = его backup; пересылка health не трогает | без backup ведомый не примет состояние; недоступность главного видна по ответу и `nodes` (ревьюер) |
| 2026-12-05 | Межузловой API — соседний файл `api/proto/dnsmgr/v1/cluster.proto`, код в `gen/proto`; `internal/cluster` работает с доменными типами через `Peer`, gRPC-реализация — `internal/handlers/cluster/peers.go` | решение пользователя (Q1): сгенерированное всегда в `gen/`, API — рядом с `dns.proto`; граница использования proto-типов из `CLAUDE.md` не меняется |
| 2026-12-05 | Запись на главном до конца стартового опроса отклоняется с `PRIMARY_UNAVAILABLE` | решение пользователя (Q2): клиент с таймаутом 5 с иначе ждал бы до 30 с |
| 2026-12-05 | Ведомый пересылает запись в `DnsWriteService` главного, зарегистрированный и на `cluster.listen`; на ведомом этот сервис отвечает `NOT_PRIMARY` | решение агента по поручению пользователя (Q3): не дублирует API записи; открытость межузлового порта та же при любом варианте и записана в «Ограничения» |
| 2026-12-05 | Хендлер записи остаётся в `internal/handlers/dns/dns.go`, а не `write.go` | решение пользователя (Q4), как на этапе рефакторинга |
| 2026-12-05 | `PRIMARY_UNAVAILABLE` при пересылке не обещает «ничего не изменилось» | предложил ревьюер: gRPC не отличает «не дошло» от «оборвалось после отправки»; честнее попросить проверить `list` |
| 2026-12-05 | Соединение к соседу переподключается не реже раза в секунду (`reconnectMax`) | найдено интеграционным тестом: стандартный backoff gRPC растёт до 2 минут, и всё это время вызовы к вернувшемуся главному сразу падают |
| 2026-12-05 | После стартового опроса главный сразу проверяет запись (`Reconciler.CheckWritesNow`) | предложил ревьюер: иначе health оставался `NOT_SERVING` до `rescan_interval` (30 с), хотя запись уже открыта |
| 2026-12-05 | Ведомый берёт состояние только у узла в роли primary (`Error` «peer is not a primary») | предложил ревьюер: симметрично проверке ролей у главного на старте |
| 2026-12-05 | Отказ `PushState` с `NOT_PRIMARY` у работающего главного — `Error` «peer is not a follower», а не `Warn` | предложил ревьюер (major): иначе два главных выглядели как выключенный ведомый |
| 2026-12-05 | Отдельный sentinel `ErrPrimarySyncing` не заведён: удержание записи — `ErrPrimaryUnavailable` с текстом «primary is syncing with followers» | у клиента и у health один и тот же смысл: записать нельзя, ничего не изменилось |
| 2026-12-05 | В интеграционных тестах порт пира резервируется и освобождается до старта (`freeAddr`), недоступный пир — `127.0.0.1:1` | пирам нужен адрес друг друга до старта; окно между освобождением и `Listen` на loopback принято как редкое |
| 2026-12-05 | Ручная смена главного: перезапуск нового главного до первой записи, если вернувшийся ведомый впереди | предложил ревьюер (major): иначе запись, закоммиченная старым главным, молча перекрывалась |
