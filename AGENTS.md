# AGENTS.md

Руководство для AI-агентов и разработчиков по проекту **uptimer** — лёгкому self-hosted аналогу Uptime Kuma. Пользовательская документация находится в [README.md](README.md).

## Цели и ограничения

- **Минимум ресурсов**: при 50 мониторах ~13,5 МиБ RAM, CPU в простое около 0%. Новые зависимости добавляются только при реальной необходимости. В контейнере `GOMEMLIMIT=64MiB`, `GOGC=50` и `mem_limit: 128m`.
- **Один статический бинарник**: `CGO_ENABLED=0`, шаблоны и статика встроены через `embed`, финальный образ — distroless `static:nonroot`.
- **Проверки не должны блокировать HTTP-сервер**: каждая выполняется в своей горутине, общая параллельность ограничена семафором `MAX_CONCURRENT_CHECKS`.
- **Семантика как в Kuma**: UP / DOWN / PENDING / PAUSED, `max_retries` → PENDING → DOWN, `retry_interval`.
- **Один администратор**: учётная запись задаётся через env, таблицы пользователей нет.
- **БД — только внешняя MySQL** (8.x). В compose MySQL есть лишь в профиле `local-db` для разработки.
- Код xray-checker (AGPL) не копировать. xray-core подключается как библиотека (MPL-2.0).

## Стек

- Go 1.26+ (этого требует xray-core). Модуль называется `uptimer`.
- Зависимости: `github.com/go-sql-driver/mysql`, `github.com/xtls/xray-core`, `golang.org/x/crypto` (bcrypt).
- Веб: стандартный `net/http.ServeMux` (паттерны с методами), `html/template`, ванильный JS без библиотек, графики — серверный SVG.

## Структура

```
cmd/uptimer/main.go            запуск; подкоманды `hash-password`, `healthcheck`; graceful shutdown
internal/config                конфигурация из переменных окружения
internal/model                 Monitor, Heartbeat, Notification, MonitorState, Status, Stats
internal/store                 MySQL: CRUD, батч-запись, агрегаты, очистка; migrations/*.sql (embed)
internal/checker
  checker.go                   HTTP-проверка; VLESS-проверка — тот же HTTP-запрос через туннель
  assert.go                    коды ответа, заголовки, keyword; парсеры текстовых полей формы
  vless_link.go                парсер vless:// → JSON outbound для xray
  vless.go                     сборка xray-конфига, пул инстансов (один на монитор), DialContext
internal/scheduler
  state.go                     Evaluate — чистая машина состояний и решение об уведомлении
  scheduler.go                 runner'ы мониторов, кольцевой буфер последних 50 проверок, writer, janitor
internal/notify
  telegram.go                  sendMessage (HTML), форматирование событий
  dispatcher.go                очередь с rate limit: 1 сообщение/с на чат, ~25/с всего, 429 retry_after
internal/web                   auth (HMAC-cookie, CSRF, bcrypt, защита от перебора), обработчики, шаблоны, статика
```

## Ключевые механизмы

- **Scheduler.** Для каждого активного монитора работает своя горутина с таймером, при старте добавляется jitter. В состоянии PENDING используется `retry_interval_sec`. Результат проверки, пришедший после отмены контекста (монитор изменён или удалён), отбрасывается. После CRUD в UI вызываются `Upsert`, `Remove` или `UpdateNotifications` — перезапуск не нужен.
- **Запись в БД.** `writer` накапливает heartbeat'ы и сбрасывает их каждые 2 с или по 200 штук одной транзакцией `SaveBatch`: multi-row INSERT, upsert в `stats_hourly`, upsert в `monitor_state`. Аптайм в UI берётся из `stats_hourly`, не из сырых heartbeat'ов.
- **Состояние** (`monitor_state`) хранится в БД, поэтому рестарт не вызывает повторных уведомлений.
- **Тротлинг** (`scheduler/state.go`):
  - `notify_cooldown_sec` — подавленный DOWN отправляется после окончания паузы, если монитор всё ещё DOWN;
  - `resend_every` — напоминание каждые N проверок в DOWN;
  - UP отправляется только после доставленного DOWN.

  Любое изменение этой логики сопровождается тестом в `state_test.go`.
- **VLESS.** `BuildXrayConfig` собирает outbound-only конфиг → `core.New` → `core.Dial` используется в `http.Transport.DialContext`. Регистрация компонентов xray выполняется через blank-импорты в `vless.go`. Импорт `app/proxyman/inbound` обязателен, даже без inbound'ов. `TestVLESSInstanceStarts` защищает набор импортов: при добавлении транспорта импортируй его там же и расширь тест.
- **Очистка.** `janitor` раз в час удаляет записи чанками по 5000. Важные события (смены статуса) хранятся в 4 раза дольше `HEARTBEAT_RETENTION_DAYS`, почасовая статистика — год.
- **Безопасность веба.** Все POST-запросы требуют CSRF (`X-CSRF-Token` или `_csrf`). Заданы CSP и security-заголовки, inline-скриптов нет. Bot token не выводится в UI и ошибках: применяются `maskToken` и пустое поле, сохраняющее старое значение. URL статики содержат `?v=<hash>` и отдаются как `immutable`.

## Миграции

Файлы `internal/store/migrations/NNN_name.sql` применяются по порядку при старте и учитываются в `schema_migrations`. Скрипт делится на запросы по `;`, поэтому внутри литералов `;` использовать нельзя. Применённую миграцию не менять — добавлять новую.

## Команды

Все сценарии собраны в `Makefile`, список выводит `make help`.

```bash
make env          # .env из .env.example со случайным SECRET_KEY
make check        # gofmt + go vet + go test -race — то же, что в CI
make dev          # MySQL в Docker (127.0.0.1:13306) + приложение на хосте через go run
make up-local     # приложение и MySQL в Docker
make build        # bin/uptimer с версией из git describe
make release      # тег vX.Y.Z (BUMP=patch|minor|major, VERSION=…, PUSH=1 сразу отправит в origin)
VLESS_TEST_LINK='vless://...' go test -run Integration -v ./internal/checker/   # реальный сервер (REALITY)
```

`make run` и `make dev` читают `.env` построчно и не интерпретируют его в shell, поэтому `$` и скобки в значениях безопасны. `make dev` подменяет `DB_DSN` на локальную MySQL. Версия зашивается через `-ldflags "-X main.version=…"` (`uptimer version`), в Docker передаётся аргументом сборки `VERSION`.

REALITY-сервер и клиент xray нельзя поднять в одном процессе. Поэтому end-to-end тест в репозитории использует ws без TLS, а REALITY проверяется только опциональным интеграционным тестом.

Для ручной проверки уведомлений можно указать в `TELEGRAM_API_URL` локальный фейковый Bot API.

## CI/CD

`.github/workflows/ci.yml`:

- **test** — gofmt, `go vet`, `go test -race`.
- **image** — smoke-тест образа на MySQL 8.4, затем multi-arch сборка (amd64 и arm64). Кросс-компиляция идёт через `--platform=$BUILDPLATFORM` в Dockerfile, без QEMU.
  - В PR образ только собирается.
  - При push в `main` и тегах `v*` образ публикуется в `ghcr.io/<owner>/uptimer`. Теги: `latest`, `main`, `sha-…`, `X.Y.Z`, `X.Y`. Релиз выпускается через `make release`.

## Правила работы

- Все создаваемые файлы добавлять в git stage (`git add`), но не коммитить. Посторонние и пользовательские изменения в stage не добавлять: `.env`, `.idea/`.
- Не коммитить секреты. `.env` в `.gitignore`, шаблон — `.env.example`.
- При добавлении переменной окружения обновить `config.go`, `.env.example` и таблицу в README.
- Тексты README и комментарии для пользователя — на русском, код и комментарии в коде — на английском.
