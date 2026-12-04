---
name: spec
description: Create or update a design spec in docs/specs/NNNN-<slug>/README.md with numbered requirements (REQ-N), failure scenarios and an implementation plan, then have it reviewed. User-invoked as /spec <slug>.
argument-hint: <slug> [what changed]
disable-model-invocation: true
---

# /spec — write or update a spec

Arguments: `$ARGUMENTS` (first word = slug, the rest = optional context).

## Steps

1. Find `docs/specs/*-<slug>/README.md`.
   - It exists → **update mode**: keep REQ numbers stable, append to the decisions log, never renumber.
   - It does not exist → **create mode**: the next free number `NNNN` (4 digits), directory `docs/specs/NNNN-<slug>/`.
2. Read `CLAUDE.md`, the user's task description (the message that started this work), existing specs, and the skills relevant to the area (`resolv-conf`, `fs-durability`, ...).
3. Write the spec using the template below.
   - Language: **Russian** for prose. **English** for identifiers, REQ/T IDs, code, paths, commands.
   - State assumptions explicitly. Do not silently assume.
4. Run the `reviewer` subagent on the spec. Its task: find ambiguities, untestable requirements, missing failure scenarios, contradictions with the task or with `CLAUDE.md`.
5. Fix what is clearly right to fix. List the rest as open questions.
6. **Stop.** Show the user:
   - a summary;
   - the REQ list;
   - the open questions;
   - the reviewer's findings, with what you changed.
   
   Do not start implementation and do not commit until the user approves. After approval, commit as `docs(spec): ...` (see the `commit` skill).
7. If the user rejects the same spec three times, stop iterating and ask for direction.

## Template

```markdown
# NNNN. <Название>

Статус: черновик | согласовано (<дата>) | реализовано (<дата>)

## Контекст
Задача своими словами, исходные ограничения, что вне рамок.

## Терминология
| Термин | Определение |

## Требования
Каждое требование — проверяемое утверждение. Нумерация стабильна, удалённые помечаются «(снято)», номера не переиспользуются.

### REQ-1. <Короткое название>
Сервис ДОЛЖЕН ... (или: КОГДА <условие>, сервис ДОЛЖЕН ...)
- Критерии приёмки: ...
- Проверка: <имена тестов: `TestX_y/subtest`, или ручной сценарий>

## Решение
Ключевые архитектурные решения, кратко и с обоснованием.

## Описание
### Компоненты и данные
### Поток записи
### Поток чтения
### Детект внешних изменений
### Ошибки и коды
### Конфигурация

## Сценарии отказов
| Сценарий | Ожидаемое поведение | REQ | Тест |

В колонке «Тест» и в «Проверка» — имена тестов: это единственное место связи «требование → тест», в коде комментариев `REQ-N` нет.

## Альтернативы
| Вариант | Почему отклонён |

## Ограничения
Что сознательно не решается и почему.

## План реализации
| Задача | Содержание | REQ | Коммит(ы) |
| T-1 | ... | REQ-1, REQ-3 | feat(api): ... |

## Принятые решения
| Дата | Решение | Причина |
```
