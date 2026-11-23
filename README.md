# uptimer

Лёгкий self-hosted аналог Uptime Kuma. Один статический Go-бинарник с серверным веб-интерфейсом и встроенным xray-core для проверки `vless://` (в т.ч. REALITY). Хранилище — внешняя MySQL, уведомления — Telegram.

**Ресурсы** (замер в Docker): ~12 МиБ RAM без нагрузки, ~13,5 МиБ при 50 мониторах с интервалом 10–20 с, CPU в простое около 0%. Образ весит ~49 МБ (distroless).

## Возможности

- **HTTP(S)**: метод, заголовки и тело запроса, лимит редиректов, игнорирование ошибок TLS.
- **Проверки ответа**:
  - допустимые коды (`200-299, 301, 4xx`);
  - ключевое слово в теле (подстрока или regex, с инверсией);
  - заголовки ответа (`exists`, `absent`, `equals`, `contains`, `regex`).
- **VLESS**: из ссылки `vless://` поднимается outbound xray-core внутри процесса. Через туннель выполняется HTTP-запрос к целевому URL (по умолчанию `https://cp.cloudflare.com/generate_204`), и к ответу применяются те же проверки.
  - транспорты: `raw/tcp` (в т.ч. `headerType=http`), `ws`, `grpc`, `httpupgrade`, `xhttp`;
  - security: `none`, `tls`, `reality` (`pbk`, `sid`, `spx`, `pqv`, `fp`);
  - flow: `xtls-rprx-vision`.
- **Интервалы**: у каждого монитора свой интервал, таймаут, число повторов до DOWN (статус PENDING, как в Kuma) и интервал повторов.
- **Тротлинг уведомлений**:
  - уведомление только при смене статуса;
  - `cooldown` — минимальная пауза между DOWN-алертами. Подавленный алерт отправится, когда пауза кончится, если монитор всё ещё DOWN;
  - напоминание каждые N проверок, пока монитор в DOWN;
  - UP отправляется, только если был доставлен DOWN — защита от флаппинга;
  - глобальный лимит Telegram: 1 сообщение/с на чат и 25 сообщений/с всего, `retry_after` при 429.
- **Telegram**: несколько ботов/чатов, топики (`message_thread_id`), тихие сообщения, каналы по умолчанию, кнопка «Тест».
- **UI**:
  - дашборд с полосой последних 50 проверок и аптаймом за 24ч/30д, автообновление;
  - страница монитора: график отклика за 24ч, журнал событий, «Проверить сейчас», пауза, клонирование.

## Архитектура

```
cmd/uptimer          точка входа, graceful shutdown, `hash-password`, `healthcheck`
internal/checker     HTTP-проверка, ассерты, парсер vless:// и пул xray-инстансов
internal/scheduler   горутина-таймер на монитор + семафор (MAX_CONCURRENT_CHECKS),
                     машина состояний UP/DOWN/PENDING, батч-запись в БД, очистка истории
internal/notify      Telegram Bot API, очередь с rate limit
internal/store       MySQL, встроенные миграции
internal/web         html/template + ванильный JS (без внешних библиотек), сессии HMAC, CSRF
```

Все проверки — сетевой I/O, поэтому они выполняются в фоновых горутинах и не блокируют HTTP-сервер. Число одновременных проверок ограничено семафором. Аптайм считается по почасовым агрегатам (`stats_hourly`), а не по сырым heartbeat-ам, так что дашборд дёшев при любом объёме истории.

## Запуск

```bash
cp .env.example .env   # задайте DB_DSN, ADMIN_PASSWORD, SECRET_KEY
docker compose up -d --build
```

Для локальной разработки с MySQL в контейнере (DSN по умолчанию в `.env.example` указывает на неё):

```bash
docker compose --profile local-db up -d --build
```

UI: http://localhost:8080. При старте приложение само создаёт таблицы в указанной БД.

Хэш пароля вместо открытого текста:

```bash
docker run --rm uptimer:latest hash-password 'my-secret'   # → ADMIN_PASSWORD_HASH
```

### Переменные окружения

| Переменная | По умолчанию | Описание |
|---|---|---|
| `DB_DSN` | — | `user:pass@tcp(host:3306)/db` (go-sql-driver/mysql) |
| `ADMIN_USER` / `ADMIN_PASSWORD` / `ADMIN_PASSWORD_HASH` | `admin` / — / — | учётная запись администратора |
| `SECRET_KEY` | случайный | подпись сессий. Если пусто, сессии сбрасываются при рестарте |
| `SECURE_COOKIE` | `false` | `true`, если UI отдаётся по HTTPS |
| `LISTEN_ADDR` | `:8080` | адрес HTTP-сервера |
| `MAX_CONCURRENT_CHECKS` | `20` | максимум одновременных проверок |
| `HEARTBEAT_RETENTION_DAYS` | `30` | хранение сырых проверок; смены статуса хранятся в 4 раза дольше, почасовая статистика — год |
| `TZ` | `UTC` | часовой пояс в UI и уведомлениях |
| `LOG_LEVEL` | `info` | `debug` логирует каждую проверку |
| `XRAY_LOG_LEVEL` | `none` | логи встроенного xray-core для отладки VLESS |
| `TELEGRAM_API_URL` | `https://api.telegram.org` | свой Bot API сервер |
| `HTTPS_PROXY` | — | прокси для запросов к Telegram |

`GOMEMLIMIT=64MiB` и `GOGC=50` заданы в Dockerfile, лимит контейнера в compose — 128 МБ.

## Разработка

```bash
make help        # все команды
make env         # создать .env
make dev         # MySQL в Docker + приложение на хосте (go run)
make check       # gofmt, vet, тесты с -race (как в CI)
make release     # создать тег vX.Y.Z; после git push origin vX.Y.Z CI опубликует образ в GHCR
```

Проверка VLESS-ссылки на реальном сервере (REALITY-сервер и клиент xray нельзя поднять в одном процессе, поэтому этот тест опциональный):

```bash
VLESS_TEST_LINK='vless://...' go test -run Integration -v ./internal/checker/
```
