# Сценарии отказов: ручная проверка

Автотесты покрывают все строки таблицы отказов из [спеки](specs/0001-dns-management/README.md#сценарии-отказов); сценарии с настоящим демоном и fsnotify — под тегом `integration` (`make test-integration`). Здесь — как воспроизвести отказы руками на локальном стенде из [Запуска](execution.md#локальный-стенд): все команды работают только внутри `./.local/`, системные пути не трогаются. Сообщения логов и `dnsctl` — дословные.

Подготовка, в двух терминалах:

```bash
bin/dnsmgrd --config configs/local.yaml         # терминал 1, после подготовки .local/
alias dnsctl='bin/dnsctl --socket .local/run/grpc.sock'
f=.local/etc/resolv.conf
dnsctl add 10.0.0.1 10.0.0.2                     # desired задан, generation 1
```

Для режима `enforce` поменяйте `drift_policy` в `configs/local.yaml` и перезапустите.

## DHCP-клиент переписывает файл

Режимы повторяют то, как переписывают файл реальные DHCP-клиенты: dhclient (rename или запись на месте в Debian), NetworkManager, dhcpcd, systemd-resolved (симлинк). После каждого: `dnsctl list`, в логе сервера — строка `resolv.conf changed externally` с серверами до и после.

| Режим | Команды | `report` | `enforce` |
|---|---|---|---|
| rename (upstream dhclient) | `printf 'nameserver 192.0.2.1\n' > new && cp new "$f.tmp" && mv -f "$f.tmp" "$f"` | `DRIFTED`, время изменения | через ~1 с файл снова с desired |
| inplace (Debian dhclient) | `cat new > "$f"` | то же | то же |
| inplace, частичная запись | `head -c 12 new > "$f"; sleep 0.1; tail -c +13 new >> "$f"` | одно изменение после записи | то же |
| delete-create | `rm "$f"; sleep 1; cat new > "$f"` | пока файла нет — `UNKNOWN` «resolv.conf not found» | файл пересоздаётся |
| no-dns (lease без DNS) | `{ echo 'search corp.example'; grep '^nameserver' "$f"; } > "$f.tmp" && mv -f "$f.tmp" "$f"` | изменение записано, статус остаётся `IN_SYNC` | ничего не делает |
| wipe-dns | `{ grep -v '^nameserver' "$f" \|\| true; } > "$f.tmp" && mv -f "$f.tmp" "$f"` | `DRIFTED`, applied пуст | серверы возвращаются |
| symlink (systemd-resolved) | `cp new .local/run/other-resolv.conf && ln -sfn "$PWD/.local/run/other-resolv.conf" "$f"` | `UNMANAGED` с подсказкой о владельце; `dnsctl add` → «managed by another subsystem» | файл не трогается |
| flap N S | rename N раз через S секунд | N изменений | интервалы между возвратами растут (1, 2, 4 … 300 с), в логе `Warn` со счётчиком и подсказкой про DHCP-клиенты |

Чтобы вернуть файл после symlink: `rm "$f" && dnsctl add 10.0.0.3` — сервис снова управляет обычным файлом.

## Резервный диск

| Сценарий | Команды | Ожидание |
|---|---|---|
| backup недоступен | `mv .local/backup .local/backup.off`, подождать `rescan_interval` | `dnsctl list` работает; `dnsctl add 10.0.0.3` → «backup disk unavailable, nothing changed», код 1 |
| backup вернулся | `mv .local/backup.off .local/backup` | через `rescan_interval` запись снова принимается |
| `backup.required: false` | поменять конфиг, убрать backup | запись идёт, в логе `Warn`; после возврата копия выравнивается |
| старт без каталога backup | убрать `.local/backup`, перезапустить | старт успешен, `list` работает |

## Системный диск и копии состояния

| Сценарий | Команды (сервис остановлен) | Ожидание после старта |
|---|---|---|
| потеря системного диска | `rm -rf .local/state` | desired восстановлен из `.local/backup/dnsmgr/state.json`, primary переписан |
| битая копия | `echo garbage > .local/state/state.json` | восстановление из backup, битая лежит как `state.json.corrupt-<ts>` |
| устаревший backup | скопировать старый `state.json` в backup | backup выровнен по primary |
| обе копии битые | испортить обе | пустой desired, `generation = 0`, `Warn` |
| копия от новой версии | в одной копии `"schema_version": 2` | старт отклонён с ошибкой, файлы не тронуты |
| оставшийся `*.tmp` | `touch .local/state/.state.json.1.tmp .local/etc/.resolv.conf.1.tmp` | удалены на старте |

## Процесс

| Сценарий | Команды | Ожидание |
|---|---|---|
| второй экземпляр | второй `bin/dnsmgrd --config configs/local.yaml` | отказ: «another dnsmgrd holds the state directory» |
| остановка во время записи | `dnsctl add ...` и сразу Ctrl+C в терминале сервера | запись доводится, файлы целые, нет `*.tmp` |
| дрейф на старте | остановить, `printf 'nameserver 192.0.2.9\n' > "$f"`, запустить | `Warn` «differs from desired at startup», desired применён один раз |

## Кластер

На демо из [Запуска](execution.md#демо-кластера): `make demo-up`, `alias dc='docker compose -f deploy/compose/compose.yaml'`. Автотесты — `TestCluster_*` (интеграционные) и юнит-тесты `internal/cluster`, `internal/handlers/cluster`.

| Сценарий | Команды | Ожидание |
|---|---|---|
| запись на ведомом | `dc exec node-b dnsctl add 1.1.1.1` | переслана главному; `dc exec node-a dnsctl list` — оба узла с одним `generation` |
| главный недоступен | `dc stop node-a`, `dc exec node-b dnsctl add 8.8.8.8` | «the cluster primary cannot take the write now; check dnsctl list before retrying», код 1; `list` на ведомом работает, `node-a` — `reachable no` |
| ведомый пропустил запись | `dc stop node-b`, `dc exec node-a dnsctl add 8.8.8.8`, `dc start node-b` | у главного `Warn` «follower did not take the state»; ведомый догоняет за `sync_interval` |
| дрейф на ведомом | `dc exec node-b sh -c 'echo "nameserver 9.9.9.9" > /data/etc/resolv.conf'` | в `list` обоих узлов `node-b` — `DRIFTED`, `node-a` — `IN_SYNC` |
| главный потерял состояние | `dc stop node-a`, `dc run --rm --entrypoint sh node-a -c 'rm -rf /data/state /backup/dnsmgr'`, `dc start node-a` | главный забирает состояние ведомого до открытия записи: `generation` как у ведомого |
| ведомый не отвечает на старте главного | `dc stop node-b`, `dc restart node-a`, сразу `dc exec node-a dnsctl add 9.9.9.9` | сначала «the cluster primary cannot take the write now»; через `startup_peer_timeout` (30 с) запись открыта, `Warn` «startup without followers» |
| оба узла `primary` | в `deploy/compose/node-b.yaml` `role: primary`, `dc restart node-b`, `dc exec node-a dnsctl add 1.1.1.1`; потом верните файл (`git checkout deploy/compose/node-b.yaml`) и снова `dc restart node-b` | в логе обоих узлов `Error` «peer is not a follower»: у `node-b` — на стартовом опросе, у `node-a` — на рассылке после записи |

