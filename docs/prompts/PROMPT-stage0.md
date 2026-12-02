# Этап 0: scaffold и AI-инфраструктура

Ты — senior Go-инженер и DevEx-инженер. На этом этапе **бизнес-логику не пишешь**. Твоя задача — каркас сборки и инфраструктура, в которой на этапе 1 будет реализован сервис.

## 0. Что уже лежит в репозитории

Репозиторий пустой (без коммитов), но в рабочем дереве уже есть bootstrap-комплект. Я подготовил его заранее и проверил хуки руками:

```
CLAUDE.md                         правила проекта — прочитай первым
.claude/settings.json             permissions + хуки (уже активны в этой сессии)
.claude/hooks/                    guard-paths.sh, format.sh, stop-check.sh
.claude/agents/                   reviewer.md, failure-qa.md
.claude/skills/                   commit, go-code-style, go-testing, resolv-conf,
                                  fs-durability, dhcp-simulator, spec, verify
scripts/fake-dhcp.sh              симулятор DHCP-клиента
scripts/check-commits.sh          проверка формата коммитов (читает списки из скилла commit)
docs/ai-process.md                описание AI-процесса и журнал решений
docs/prompts/                     этот промпт и промпт этапа 1
```

**Сначала прочитай** `CLAUDE.md`, `docs/ai-process.md` и все `SKILL.md`. Это контракт проекта.

Эти файлы **не переписывай**. Разрешены только правки, которые прямо названы в этом промпте; каждую такую правку перечисли в отчёте. Если считаешь, что в bootstrap-файле ошибка, остановись и скажи мне, а не исправляй молча.

Хуки уже работают:
- **Stop-hook** пропускает проверку, пока нет `Makefile`. Как только Makefile появится, он будет гонять `make check-fast` в конце каждого хода, если менялся код. Так и задумано. Первый прогон поставит инструменты через `make tools`, это займёт время.
- **Guard-hook** блокирует запись вне репо и в `gen/`. Если он мешает обоснованно, остановись и скажи мне.

## 1. Контекст проекта

Сервис `dnsmgrd` (gRPC) и CLI `dnsctl` для управления DNS-серверами на СХД. Подробности — в `CLAUDE.md` и `docs/prompts/PROMPT-stage1.md`.

- **Стек:** Go **1.26**, gRPC + protobuf, buf (конфиги v2), protovalidate (`buf.build/go/protovalidate`), cobra (CLI пишется руками), `log/slog`, fsnotify, testify, mockery v3, golangci-lint **v2**, GitHub Actions. Перед тем как пинить версии инструментов, проверь, какие актуальны. **Docker не используем**: все команды — обычные таргеты Makefile на локальной машине.
- **Модуль:** `github.com/yadro/dnsmgr`.

Результат этапа — **ровно три коммита**, каждый по скиллу `commit`:
1. `build(repo): scaffold project tooling`
2. `chore(ai): add agent infrastructure`
3. `chore(ai): vendor golang-concurrency and golang-grpc skills`

## 2. Коммит 1 — `build(repo): scaffold project tooling`

В этот коммит входит только каркас. Bootstrap-файлы из §0 сюда **не** попадают, они идут во второй коммит. Застейджь файлы явно.

### 2.1 Минимальный код
Только чтобы сборка была настоящей:
- `go.mod` с `go 1.26`. `go mod init` в 1.26 по умолчанию пишет версию на единицу ниже — поправь вручную.
- `cmd/dnsmgrd/main.go` и `client/main.go` — пустые заготовки `main`, без логики. Никакой версии, флагов и build-info.
- `.gitignore`: `bin/`, `.local/`, `coverage.out`, `.claude/settings.local.json`.
- `.editorconfig`: табы для Go и Makefile, `*.sh` — табы (shfmt-стиль, как в `scripts/`).

### 2.2 Makefile
Самодостаточный. `make help` собирается из комментариев `## ...`.

| Таргет | Что делает |
|---|---|
| `gen` | `go generate ./...` (buf format/lint/generate) + `mockery`. Пока нет proto и моков — корректно ничего не делает. |
| `gen-check` | Проверяет, что сгенерированные файлы актуальны. **Должен работать на грязном рабочем дереве** (его зовут Stop-hook и `/verify` до коммита). Поэтому не `git diff --exit-code` по всему дереву, а так: снять sha256 всех сгенерированных файлов (`gen/**`, `**/mock_*_test.go`), запустить `gen`, снять ещё раз и сравнить. Если отличаются — вывести список и упасть. |
| `fmt` | `golangci-lint fmt` |
| `lint` | `golangci-lint run` + `buf lint` (если есть proto) + `shellcheck` для `scripts/*.sh` и `.claude/hooks/*.sh`. Если `shellcheck` нет локально — предупреждение и пропуск; в toolchain-образе и CI он есть всегда. |
| `test` | `go test -race -count=1 -coverprofile=coverage.out ./...` |
| `build` | `bin/dnsmgrd` из `./cmd/dnsmgrd`, `bin/dnsctl` из `./client` |
| `tools` | ставит зафиксированные версии инструментов в `bin/tools/` через `go install <pkg>@<version>`: golangci-lint v2, buf, protoc-gen-go, protoc-gen-go-grpc, mockery v3. Версии — переменными в начале Makefile. Таргеты файловые: повторный запуск ничего не делает, смена версии — переустановка. Остальные таргеты вызывают инструменты только из `bin/tools/` (`PATH` для `go generate` тоже указывает туда), так что глобальные установки не нужны и не мешают. |
| `check-fast` | `tools lint test` — его зовёт Stop-hook |
| `check` | `tools gen-check lint test build` |
| `commits-check` | `scripts/check-commits.sh` (появится во втором коммите; до тех пор таргет может отсутствовать) |
| `run-local` | заготовка: создаёт `./.local/{etc,state,backup,run}` и пишет понятное сообщение, что сервер появится на этапе 1 |
| `clean` | удаляет `bin/dnsmgrd`, `bin/dnsctl`, `coverage.out`, `.local/`; `bin/tools/` не трогает (для этого `make clean-tools`) |

### 2.3 `.golangci.yml` (v2)
- `version: "2"`, `linters.default: all`. У каждого пункта `disable` — комментарий с причиной. Минимум: `varnamelen`, `nonamedreturns`, `exhaustruct` (если мешает с proto-структурами), `wsl` (устаревший; если нужен — `wsl_v5`).
- Настройки:
  - `wrapcheck`: игнорировать `google.golang.org/grpc/status`;
  - `nlreturn.block-size: 2`;
  - `nakedret.max-func-lines: 0`;
  - `godox`: `BUG`, `FIXME`, `TODO`;
  - `nolintlint`: `require-explanation: true`, `require-specific: true`;
  - `depguard` — правила, согласованные с таблицей границ в скилле `go-code-style`:
    - `client/**` не импортирует `<module>/internal/...`;
    - `internal/dns` и `internal/resolvconf` — только stdlib;
    - разрешённые внешние модули перечислены явно.
  - `exclusions.generated: strict`, исключить `gen/`.
- `formatters`: `gofumpt`, `goimports` (`local-prefixes` = модуль), `gci` (std / third-party / module).
- Проверь конфиг командой `golangci-lint config verify`.

### 2.4 `.mockery.yml` (v3)
Заготовка: моки кладутся рядом с потребителем, в `_test`-пакет, имя файла `mock_<Interface>_test.go` (под это имя настроены guard-hook и `gen-check`). Список пакетов пока пустой; закомментированный пример.

### 2.5 CI — `.github/workflows/ci.yml`
- Триггеры: push в `main`, `pull_request`.
- Job'ы `gen-check`, `lint`, `test`, `build` на `ubuntu-latest`: `actions/setup-go` (версия из `go.mod`), кеш Go и `bin/tools/` (ключ — хэш Makefile), затем `make tools` и соответствующий `make <таргет>`. То есть CI зовёт те же таргеты, что и локально. `shellcheck` на раннере предустановлен. `coverage.out` — артефактом.
- Job `commits` добавляется во втором коммите.

### 2.6 README
Скелет: что это (2–3 строки), сборка (`make tools`, `make build`, `make check`), раздел «Как устроена разработка» со ссылкой на `docs/ai-process.md`.

Перед коммитом: `make check` зелёный.

## 3. Коммит 2 — `chore(ai): add agent infrastructure`

1. Добавь `make commits-check` и CI-job `commits`. Job запускается только на `pull_request` и проверяет диапазон `${{ github.event.pull_request.base.sha }}..${{ github.event.pull_request.head.sha }}` (checkout с `fetch-depth: 0`).
2. Прогони `shellcheck` по `scripts/*.sh` и `.claude/hooks/*.sh`.
   - Предупреждения исправляй **только** если это реальная ошибка, а не стиль. Каждую правку перечисли в отчёте.
   - Ложные срабатывания подавляй комментарием `# shellcheck disable=SCxxxx # причина`.
3. Проверь хуки руками по рецептам из `docs/ai-process.md` §3, а `format.sh` — на настоящем `.go`-файле. Если `buf format -w <абсолютный путь>` не работает из `api/proto`, поправь вызов в `format.sh` и отметь это в отчёте.
4. **Разрешённые правки bootstrap-файлов:**
   - `CLAUDE.md`, таблица «Commands» — привести в соответствие с реальным Makefile;
   - если по ходу scaffold'а появилась новая область — добавь scope в скилл `commit` (в таблицу **и** в строку `commit-lint: scopes=`).
5. Застейджь bootstrap-файлы из §0 и изменения из пунктов 1–4. Сообщение коммита — по скиллу `commit`: заголовок и максимум два предложения, без списков. Подробный состав — в отчёте мне, не в коммите.
6. После коммита — `make commits-check`, должен быть зелёным для обоих коммитов.

## 4. Коммит 3 — `chore(ai): vendor golang-concurrency and golang-grpc skills`

1. Склонируй `https://github.com/samber/cc-skills-golang` во временный каталог. `git clone` спросит у меня подтверждение — это нормально.
2. Зафиксируй SHA коммита. Скопируй `skills/golang-concurrency/` и `skills/golang-grpc/` целиком (со всеми `references/`) в `.claude/skills/`.
3. Создай `.claude/skills/VENDORED.md`:
   - источник, SHA, дата;
   - лицензия MIT и её текст — или ссылка на скопированный `LICENSE`, если лицензия требует сохранить текст;
   - локальные модификации: **нет**;
   - **известные расхождения с правилами проекта**. Прочитай оба скилла и выпиши конкретно. Например, `golang-grpc` предлагает `protoc` и валидацию в хендлерах, а у нас buf и protovalidate. Правило: при конфликте побеждают `CLAUDE.md` и наши скиллы.
4. Сами вендоренные файлы не редактируй.

## 5. Завершение

Отчёт:
- что создано, по коммитам;
- какие решения ты принял сам (версии инструментов, отключённые линтеры с причинами);
- какие правки bootstrap-файлов сделаны и почему;
- результаты ручной проверки хуков.

Последней строкой напомни: **перезапустить сессию Claude Code**, чтобы подхватились вендоренные скиллы, и только потом давать промпт этапа 1.
