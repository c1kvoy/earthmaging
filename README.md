# EarthImaging — сервис заказа снимков Земли со спутника

Курсовой проект на Go. Пользователь регистрируется, получает JWT и заказывает съёмку участка Земли.
Заказ проходит этапы `ordered → planned → capturing → processing → ready` (или `failed` из-за облачности).
Этапы имитирует отдельный сервис `processor`, связанный с `api` через RabbitMQ.

## Архитектура

```
              HTTP (JWT)                  images.new                 
  клиент ──────────────▶  api  ─────────────────────────▶  processor
                          │  ▲          (durable, persistent,     │
                          │  └────────── manual ack) ◀────────────┘
                          ▼              images.status
                      PostgreSQL

  Prometheus ◀── /metrics (api:8080, processor:9100, rabbitmq:15692)
  Loki ◀── Alloy ◀── stdout всех контейнеров (JSON-логи)
  Grafana ── дашборд: метрики + логи + трассировка заказа
```

Слои внутри `api`: **handler → service → repository**, связь только через интерфейсы
(интерфейсы объявлены на стороне потребителя: `handler` описывает нужные ему сервисы, `service` — репозитории и publisher).

```
cmd/
  api/          HTTP API + consumer images.status + resender
  processor/    обработчик заказов (consumer images.new → publisher images.status)
  loadgen/      генератор нагрузки
internal/
  handler/      HTTP: маршруты, JSON, auth-middleware, метрики, access-лог
  consumer/     адаптер очереди images.status (транспортный слой, как handler)
  service/      бизнес-логика: валидация, bcrypt/JWT, переходы статусов
  repository/   PostgreSQL (pgx/v5), миграции (embed) — весь SQL только здесь
  broker/       RabbitMQ: переподключение, publisher confirms, ручной ack
  processor/    цепочка статусов с задержками и веткой failed
  domain/       сущности, статусы, сообщения, ошибки
  metrics/      Prometheus-метрики
  logging/      slog JSON + request_id/user_id из context
deploy/         prometheus, loki, alloy, grafana (provisioning + дашборд), rabbitmq
scripts/demo.sh демонстрационный сценарий с сохранением логов
```

## Запуск

Нужен только Docker.

```bash
docker compose up -d --build
```

Поднимаются: `api`, `processor`, `postgres`, `rabbitmq`, `prometheus`, `loki`, `alloy`, `grafana`.
Миграции применяются автоматически при старте `api`.

| Что | Адрес |
| --- | --- |
| API | http://localhost:8080 |
| Grafana (дашборд EarthImaging открывается сразу) | http://localhost:3000 (anonymous; admin/admin) |
| Prometheus | http://localhost:9090 |
| RabbitMQ management | http://localhost:15672 (guest/guest) |

Остановка: `docker compose down` (с удалением данных: `docker compose down -v`).

Локально без Docker (нужны PostgreSQL и RabbitMQ): см. `.env.example`, затем `go run ./cmd/api` и `go run ./cmd/processor`.

### Переменные окружения

| api | по умолчанию | |
| --- | --- | --- |
| `HTTP_PORT` | `8080` | |
| `DB_DSN` | — (обязательна) | `postgres://user:pass@host:5432/db?sslmode=disable` |
| `JWT_SECRET` | — (обязательна) | |
| `JWT_TTL` | `24h` | Go duration |
| `AMQP_URL` | `amqp://guest:guest@localhost:5672/` | |
| `DB_MAX_CONNS` | `20` | размер пула pgx |
| `STATUS_PREFETCH` | `50` | prefetch consumer'а images.status |
| `LOG_LEVEL` | `info` | debug / info / warn / error |

| processor | по умолчанию | |
| --- | --- | --- |
| `AMQP_URL` | `amqp://guest:guest@localhost:5672/` | |
| `METRICS_PORT` | `9100` | |
| `PROCESSOR_PREFETCH` | `100` | максимум одновременно обрабатываемых заказов |
| `STEP_MIN` / `STEP_MAX` | `2s` / `5s` | задержка на шаг |
| `FAIL_PROBABILITY` | `0.1` | вероятность `failed` на шаге capturing |
| `IMAGE_BASE_URL` | `https://images.local` | |

## API

Все ответы — JSON (кроме `GET /test`, который по ТЗ отдаёт текст `Hello!`, и `/metrics`).
Ошибки: `{"error": "текст"}`. Каждый ответ содержит заголовок `X-Request-ID` — по нему запрос находится в логах.

| Метод | Путь | Авторизация | Коды |
| --- | --- | --- | --- |
| GET | `/test` | — | 200 |
| POST | `/dbtest` | — | 201, 400 |
| POST | `/register` | — | 201, 400, 409 |
| POST | `/login` | — | 200, 400, 401 |
| POST | `/images` | Bearer JWT | 201, 400, 401 |
| GET | `/images` | Bearer JWT | 200, 401 |
| GET | `/metrics` | — | 200 |
| GET | `/healthz` | — | 200 (healthcheck Docker, не логируется) |

Неизвестный путь → 404, неверный метод → 405 (с заголовком `Allow`), паника/ошибка БД → 500 без деталей наружу.

Валидация: логин 3–32 символа `[A-Za-z0-9_.-]`, пароль 6–72 байта; `area_name` 1–128 символов,
`lat` ∈ [−90, 90], `lon` ∈ [−180, 180], `resolution_m` ∈ [0.3, 30], все поля обязательны,
неизвестные поля JSON отклоняются.

### Примеры

```bash
curl -s localhost:8080/test
# Hello!

curl -s -X POST localhost:8080/dbtest -d '{"value":"hello"}'
# {"id":1}

curl -s -X POST localhost:8080/register -d '{"login":"astro","password":"secret123"}'
# {"id":1}                                           (повтор → 409 {"error":"login already taken"})

TOKEN=$(curl -s -X POST localhost:8080/login -d '{"login":"astro","password":"secret123"}' | sed 's/.*"token":"\([^"]*\)".*/\1/')

curl -s -X POST localhost:8080/images -H "Authorization: Bearer $TOKEN" \
  -d '{"area_name":"Байконур","lat":45.96,"lon":63.31,"resolution_m":0.5}'
# {"id":7,"status":"ordered"}

curl -s -X POST localhost:8080/images -d '{"area_name":"x","lat":1,"lon":1,"resolution_m":1}'
# 401 {"error":"missing or malformed Authorization header"}

curl -s -X POST localhost:8080/images -H "Authorization: Bearer $TOKEN" \
  -d '{"area_name":"x","lat":95,"lon":1,"resolution_m":1}'
# 400 {"error":"lat is required and must be in [-90, 90]"}

curl -s localhost:8080/images -H "Authorization: Bearer $TOKEN"
# [{"id":7,"area_name":"Байконур","lat":45.96,"lon":63.31,"resolution_m":0.5,"status":"ready",
#   "image_url":"https://images.local/7.png","created_at":"...","updated_at":"..."}]
```

JWT: HS256, `sub` = user_id, `exp` = now + `JWT_TTL`. Middleware кладёт `user_id` в `context`;
`GET /images` выбирает только `WHERE user_id = $1`.

## Демонстрация логов

Все сервисы пишут **структурированные JSON-логи** (`log/slog`) в stdout. Alloy забирает stdout
контейнеров проекта и отправляет в Loki; уровень (`level`) и имя сервиса (`service`) становятся метками.
В каждой строке есть контекст: `request_id`, `user_id`, `order_id`, `status`.

Пример: жизненный цикл одного заказа (сокращено):

```json
{"time":"...","level":"INFO","msg":"order created","service":"api","request_id":"9f2c…","user_id":1,"order_id":7,"area_name":"Байконур","status":"ordered"}
{"time":"...","level":"INFO","msg":"order sent to processor","service":"api","request_id":"9f2c…","user_id":1,"order_id":7,"queue":"images.new"}
{"time":"...","level":"INFO","msg":"http request","service":"api","request_id":"9f2c…","method":"POST","path":"/images","code":201,"duration_ms":4.1,"user_id":1}
{"time":"...","level":"INFO","msg":"order received","service":"processor","order_id":7,"resolution_m":0.5}
{"time":"...","level":"INFO","msg":"status published","service":"processor","order_id":7,"status":"planned"}
{"time":"...","level":"INFO","msg":"order status updated","service":"api","component":"status_consumer","order_id":7,"status":"planned"}
...
{"time":"...","level":"INFO","msg":"order status updated","service":"api","order_id":7,"status":"ready","image_url":"https://images.local/7.png"}
```

Три способа показать:

1. **Скрипт-сценарий** — прогоняет все ЛР (включая 400/401/409), ждёт завершения заказов и сохраняет логи в файлы:
   ```bash
   ./scripts/demo.sh            # ORDERS=10 ./scripts/demo.sh — больше заказов, чаще виден failed
   ```
   Результат в `demo-logs/<время>/`: `requests.txt` (запросы/ответы), `api-processor.log`,
   `order-<id>.log` (трасса каждого заказа через оба сервиса), `warnings-errors.log`.
2. **Grafana** → дашборд EarthImaging, секция «Логи (Loki)»:
   - «Трассировка заказа» — введите номер в переменную `order_id` вверху дашборда;
   - «Предупреждения и ошибки» — 401/409, `failed`, обрывы брокера;
   - «Все логи» + переменная `поиск в логах` (regex).
   Произвольные запросы — в Explore (Loki), например:
   ```logql
   {service="api"} | json | path="/images" | code >= 400
   {service=~"api|processor"} | json | order_id="7"
   {service="processor"} |= "capture failed"
   {service="api"} | json | request_id="9f2c…"
   ```
3. **Терминал**: `docker compose logs -f api processor`.

Демонстрация переподключения к брокеру: `docker compose restart rabbitmq` — в логах видно
`rabbitmq unavailable, retrying` → `connected to rabbitmq` → `consuming`, заказы, созданные во время простоя,
отправляются resender'ом после восстановления.

## Надёжность обмена через RabbitMQ

- Очереди `images.new`, `images.status` — durable, сообщения persistent, **publisher confirms**
  (publish считается успешным только после подтверждения брокера).
- **Ручной ack**: processor подтверждает `images.new` только после прохождения всей цепочки статусов;
  api подтверждает `images.status` только после записи в БД. Ошибка БД → `nack(requeue)`,
  битое сообщение → `reject` без requeue.
- **Переподключение**: при обрыве соединения клиент переподключается с экспоненциальной задержкой
  (0.5 → 10 с), заново объявляет очереди и consumer'ов. Неподтверждённые сообщения брокер вернёт в очередь.
- **Заказ не теряется при недоступном брокере**: `POST /images` сохраняет заказ (`published_at = NULL`)
  и отвечает 201; фоновый resender раз в 10 с переотправляет неопубликованные заказы.
- **Идемпотентность статусов**: `UPDATE … WHERE status = ANY(<допустимые предшественники>)` —
  статус применяется только вперёд по цепочке, повтор или устаревшее сообщение игнорируется
  (`processor_messages_total{result="ignored"}`). Поэтому повторная обработка заказа после
  redelivery безопасна.
- **Graceful shutdown** (SIGINT/SIGTERM): `http.Server.Shutdown` с таймаутом 10 с, затем остановка
  consumer'а и resender'а, закрытие канала/соединения RabbitMQ и пула БД. Processor при остановке
  не ack'ает прерванные заказы — они вернутся в очередь.

## Метрики

| Метрика | Тип | Метки |
| --- | --- | --- |
| `http_requests_total` | counter | method, path, code |
| `http_request_duration_seconds` | histogram | method, path |
| `image_orders_created_total` | counter | — |
| `image_order_status_total` | counter | status |
| `processor_messages_total` | counter | queue, result |
| `processor_inflight_orders` | gauge | — |
| `db_pool_acquired_conns`, `db_pool_idle_conns`, `db_pool_max_conns`, `db_pool_empty_acquire_total` | gauge/counter | — |
| `rabbitmq_detailed_queue_messages_ready/unacked` | gauge (из RabbitMQ) | queue |

`path` — шаблон маршрута, а не URL, чтобы не раздувать кардинальность.
`result` ∈ `published | publish_error | ack | ignored | requeue | reject | interrupted`.

Дашборд и datasource'ы подключаются через provisioning (`deploy/grafana`).

## Нагрузка

```bash
docker compose --profile load run --rm loadgen                       # 50 users, 50 rps, 120 s
LOAD_RPS=200 LOAD_DURATION=180s docker compose --profile load run --rm loadgen
go run ./cmd/loadgen -users 50 -rps 100 -duration 60s -target http://localhost:8080
```

Флаги: `-users`, `-rps` (POST /images в секунду), `-duration`, `-target`,
дополнительно `-poll-rps` (GET /images, по умолчанию = rps), `-timeout`, `-max-inflight`.
Loadgen регистрирует и логинит пользователей, затем с постоянным темпом (open-loop) создаёт заказы
и опрашивает `GET /images`. В конце печатает: всего запросов, ошибок, p50/p95/p99 (общие и по операциям),
коды ошибок и распределение заказов по статусам.

Во время прогона на дашборде видно RPS, латентность, глубину очередей и in-flight processor'а.

## Выводы по пропускной способности и узким местам

### Замеры

Стенд: один ноутбук (Apple Silicon, Docker Desktop), loadgen работает в том же Docker VM, что и сервисы.
Нагрузка open-loop: `rps` запросов `POST /images` в секунду + столько же `GET /images`. Длительность — 60 с.

| # | rps (create + poll) | users | `PROCESSOR_PREFETCH` | факт. req/s | ошибки | p50 | p95 | p99 | заказов в `ordered` в конце |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | 50 + 50 | 50 | 100 | 100 | 0 | 2.1 ms¹ | 4.8 ms | — ¹ | **2550 из 2999** |
| 2 | 50 + 50 | 50 | 1000 | 100 | 0 | 1.4 ms | 3.0 ms | 3.9 ms | 243 из 2999 |
| 3 | 300 + 300 | 100 | 1000 | 600 | 0 | 1.1 ms | 2.0 ms | 2.7 ms | 13 481 из 17 999 |
| 4 | 1000 + 1000 | 100 | 1000 | 1930² | 0 | 1.4 ms | 3.0 ms | 4.3 ms | 57 890 из 57 890³ |

¹ в прогоне 1 TOTAL ещё включал регистрацию/логин (bcrypt); с тех пор фаза подготовки выводится отдельно.
² генератор на `time.Ticker` при интервале 1 мс немного не дотягивает до заданного темпа.
³ processor в этот момент разбирал хвост очереди от прогона 3 (FIFO), до новых заказов не дошёл.

Во время прогона 4 (Prometheus): api — ~1.3 ядра CPU; `db_pool_acquired_conns` максимум **3 из 20**;
`db_pool_empty_acquire_total` +42 за 2 минуты (на 116 тыс. запросов — пренебрежимо); `images.new` ready — **~65 000**.
Ветка `failed`: 206 из 1993 завершённых заказов (10.3%) при заданных 10%.

### Выводы

1. **Узкое место — processor, а не HTTP.** Цепочка = 4 шага × 2–5 с ≈ 14 с, ack — после всей цепочки, поэтому
   одновременно обрабатывается не больше `PROCESSOR_PREFETCH` заказов. Пропускная способность ≈ `prefetch / 14 с`:
   ~7 заказов/с при prefetch = 100, ~70/с при 1000. Прогон 1: при входящих 50/с 85% заказов осталось в `ordered`.
   На дашборде видно: `processor_inflight_orders` упирается в потолок, `images.new ready` растёт линейно.
2. **Масштабирование processor подтверждено.** Тот же прогон с prefetch = 1000 (прогон 2) — в `ordered` только
   «свежие» заказы последних секунд. Работа processor'а — ожидание (sleep), CPU почти не тратится, поэтому prefetch
   можно поднимать дальше или запускать несколько экземпляров: `docker compose up -d --scale processor=N`
   (RabbitMQ распределит сообщения между consumer'ами).
3. **Очередь развязывает приём и обработку.** Даже при backlog в 65 тыс. сообщений `POST /images` отвечает за ~2 ms
   (p99 5.4 ms) без ошибок: клиенту не нужно ждать обработки, заказ гарантированно сохранён (persistent + confirm).
4. **HTTP + PostgreSQL на этом стенде не насыщены даже при ~1930 req/s**: латентность почти не выросла (p99 2.7 → 4.3 ms),
   пул соединений занят на 15%. Предел HTTP здесь не достигнут — его ограничивает CPU Docker VM, общий с loadgen.
   Для поиска реального предела loadgen нужно запускать на отдельной машине.
5. **`POST /images` дороже `GET /images` в ~2 раза** (p50 1.8 vs 0.9 ms в прогоне 4): INSERT + publish с ожиданием
   publisher confirm (round-trip к RabbitMQ и fsync persistent-сообщения).
6. **Потенциальные узкие места при росте:**
   - `GET /images` без пагинации: ответ растёт линейно с числом заказов пользователя (к концу прогона 4 — по ~1000
     заказов у пользователя). Решение — `limit` + keyset-пагинация по `(user_id, id)`;
   - bcrypt на `/register`/`/login`: ~70–100 ms CPU на операцию (таблица setup в loadgen), массовый логин упрёт api в CPU;
   - access-лог на каждый запрос при тысячах rps заметно нагружает Loki; в продакшене его семплируют.

## Тесты

```bash
go test -race ./...
```

Покрыто: валидация и коды ответов, JWT (подпись, `exp`, чужой секрет), изоляция заказов пользователей,
переходы статусов только вперёд, переживание недоступности брокера (resender), цепочка processor'а и ветка `failed`.

## Соответствие критериям

| Оценка | Где |
| --- | --- |
| 4 — ЛР1–ЛР5 | `GET /test`, `POST /dbtest`, `/register`, `/login`, `/images`, auth-middleware |
| 5 — валидация, коды, README | `service/*` валидация, `handler.serviceError`, этот README |
| 6 — processor + RabbitMQ | `cmd/processor`, `internal/broker`, статусы видны в `GET /images` |
| 7 — ручной ack, reconnect, failed | `broker.Consume` (autoAck=false), `broker.ensure`, `processor.Process` |
| 8 — Prometheus, Grafana, одна команда | `internal/metrics`, `deploy/`, `docker compose up` |
| 9 — нагрузка | `cmd/loadgen`, профиль `load` |
| 10 — выводы | раздел выше |
