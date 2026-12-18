# Соответствие критериям оценки

Для каждого уровня: требование → где реализовано → как проверить → что получено.
Проверки выполнены 2026-10-07 и 2026-10-22 на локальном стенде (`docker compose up -d --build`).
Каждый уровень засчитывается только вместе с предыдущими, поэтому проверяются все.

Общие проверки:

```bash
go test -race ./...        # 17 юнит-тестов, все PASS
./scripts/demo.sh          # сценарий ЛР1–ЛР5, логи → demo-logs/<время>/
```

---

## Оценка 4 — ЛР1–ЛР5 работают

| ЛР | Требование | Где | Подтверждение |
| --- | --- | --- | --- |
| 1 | HTTP-сервер, `GET /test` → `Hello!` через 3 слоя, graceful shutdown | `internal/handler/routes.go:11` → `internal/service/test.go` → `internal/repository/test_repo.go`; shutdown `cmd/api/main.go:43`, `:117` | `curl localhost:8080/test` → `Hello!` [200]; тест `TestTestEndpoint` |
| 2 | PostgreSQL, миграции при старте, `POST /dbtest`, SQL только в repository | `internal/repository/migrate.go:21`, `migrations/001_init.sql`; `routes.go:26` | demo.sh: `POST /dbtest` → 201 `{"id":1}`; в логе api `migration applied` |
| 3 | `/register`, `/login`, bcrypt, JWT (`sub` = user_id, `exp`) | `internal/service/auth.go:52`, `:66`; claims `auth.go:84–86` | demo.sh: register → 201, login → 200 `{"token":…}`; тест `TestAuthRegisterLoginParse` |
| 4 | `POST /images`, `GET /images` | `routes.go:90`, `:126`; `internal/service/order.go:69`; `internal/repository/order_repo.go` | demo.sh: 201 `{"id":…,"status":"ordered"}`, список с `image_url` у готовых |
| 5 | Middleware `Bearer` → `user_id` в context; видны только свои заказы | `internal/handler/middleware.go:31`; SQL `order_repo.go:34` (`WHERE user_id = $1`) | demo.sh: второй пользователь получает `[]`; тест `TestUsersSeeOnlyOwnOrders` |

## Оценка 5 — валидация, корректные HTTP-коды, README

| Требование | Где | Подтверждение |
| --- | --- | --- |
| Валидация заказа: `area_name` 1–128, `lat` ±90, `lon` ±180, `resolution_m` 0.3–30 | `internal/service/order.go:46` (`validateNewOrder`), плюс CHECK в `001_init.sql` | demo.sh: `lat:95` → 400, `resolution_m:0.1` → 400; тест `TestCreateOrderValidation` (6 случаев) |
| Валидация логина 3–32 символа и пароля | `internal/service/auth.go:22`, `:52` | demo.sh: `{"login":"a"}` → 400; тест `TestAuthValidation` |
| Коды: 400 / 401 / 404 / 405 / 409 / 500, ошибки `{"error": "…"}` | `routes.go:148` (`serviceError`), `handler.go:81` (405), `json.go:23` (битый JSON) | тест `TestStatusCodes` — 13 случаев, каждый проверяет код и формат тела; demo.sh: 409 занятый логин, 401 неверный пароль, 401 без токена |
| JWT: просроченный и чужой токен отклоняются | `auth.go:96` (`ParseToken`) | тест `TestParseTokenRejectsExpiredAndForeign` |
| README: запуск и примеры запросов | `README.md` | разделы «Запуск», «API → Примеры» |

## Оценка 6 — сервис обработки, обмен через RabbitMQ, статусы меняются в `GET /images`

| Требование | Где | Подтверждение |
| --- | --- | --- |
| Отдельный бинарник `cmd/processor` | `cmd/processor/main.go`, логика `internal/processor/processor.go:57` | контейнер `processor` в `docker compose ps` |
| Очереди `images.new` (api → processor), `images.status` (processor → api) | `internal/domain/messages.go`; publish `service/order.go`, consumer `internal/consumer/status.go:30` | RabbitMQ UI → Queues: обе очереди, у каждой 1 consumer |
| Форматы сообщений из ТЗ | `internal/domain/messages.go` | лог processor `order received … resolution_m`; лог api `order status updated … image_url` |
| Цепочка с задержкой 2–5 с на шаг | `processor.go:57`, `:106` (`delay`) | тест `TestDelayWithinBounds` (1000 замеров в [2 с, 5 с]); `order-<id>.log`: интервалы между статусами 2–5 с |
| Статусы видны в `GET /images` | `order_repo.go:53` (`UpdateStatus`) | demo.sh печатает статусы по ходу: `ordered → planned → capturing → processing → ready` для всех 10 заказов |

## Оценка 7 — ручной ack, переподключение к брокеру, ветка `failed`

| Требование | Где | Подтверждение |
| --- | --- | --- |
| Durable-очереди, persistent-сообщения | `internal/broker/rabbit.go:115` (`QueueDeclare(q, true, …)`), `:140` (`amqp.Persistent`) | RabbitMQ UI: очереди с флагом `D` |
| Ручной ack: `autoAck=false`, ack после всей цепочки | `rabbit.go:206` (`Consume(…, false, …)`); `cmd/processor/main.go:98`; api: `consumer/status.go` (ack после записи в БД, `Nack(requeue)` при ошибке БД, `Reject` битых) | RabbitMQ UI: во время работы около 100 сообщений `Unacked` = prefetch |
| Переподключение с паузой 0.5 → 10 с | `rabbit.go:48` (`ensure`), `:65` | `docker compose restart rabbitmq` во время обработки 5 заказов → в логах `rabbitmq unavailable` → `reconnected to rabbitmq` → `order redelivered` ×5, `status ignored (duplicate or stale)` ×14; все 5 заказов `ready` |
| Заказ не теряется, если брокер лежит при создании | `service/order.go:154` (`RunResender`), колонка `published_at` | `docker compose stop rabbitmq` → `POST /images` → 201; после `start` заказ ушёл в обработку и стал `ready` (~30 с); тест `TestCreateOrderSurvivesBrokerOutage` |
| Статус применяется только вперёд | `internal/domain/order.go` (`predecessors`), `order_repo.go:53` (`WHERE status = ANY($4)`) | тест `TestApplyStatusForwardOnly` (повтор, устаревшее, `failed` после `ready` — игнорируются) |
| Ветка `failed` ~10% на шаге `capturing` | `processor.go:68` | тесты `TestProcessFailedBranch`, `TestProcessSuccessChain`; на нагрузке: 206 из 1993 (10.3%), 419 из 4285 (9.8%) |

## Оценка 8 — Prometheus, дашборд Grafana, запуск одной командой

| Требование | Где | Подтверждение |
| --- | --- | --- |
| Метрики `http_requests_total`, `http_request_duration_seconds`, `image_orders_created_total`, `image_order_status_total`, `processor_messages_total` с метками из ТЗ | `internal/metrics/metrics.go`; запись в `handler/middleware.go:67` (`instrument`) | `curl localhost:8080/metrics`; запросы Prometheus к каждой метрике возвращают данные |
| Prometheus | `deploy/prometheus/prometheus.yml` | http://localhost:9090/targets — `api`, `processor`, `rabbitmq` в состоянии UP |
| Дашборд и datasource через provisioning | `deploy/grafana/provisioning/`, `deploy/grafana/dashboards/earthimaging.json` | Grafana API: дашборд `EarthImaging`, datasource `Prometheus` и `Loki` появились без ручной настройки |
| `docker compose up` поднимает api, processor, postgres, rabbitmq, prometheus, grafana (+ loadgen по профилю) | `docker-compose.yml`, `Dockerfile` | 8 контейнеров одной командой (плюс loki и alloy для логов); loadgen — `profiles: ["load"]` (`docker-compose.yml:133`) |
| Healthcheck postgres и rabbitmq | `docker-compose.yml:17`, `:32` | `docker compose ps` → `(healthy)`; api стартует только после них (`depends_on: service_healthy`) |

## Оценка 9 — сервис нагрузки, демонстрация под нагрузкой на дашборде

| Требование | Где | Подтверждение |
| --- | --- | --- |
| `cmd/loadgen`, флаги `-users -rps -duration -target` | `cmd/loadgen/main.go` | `docker compose --profile load run --rm loadgen` |
| Регистрирует и логинит, создаёт заказы с заданным RPS, опрашивает `GET /images` | `main.go` (`setupUsers`, `createOrder`, `listOrders`) | вывод: таблица `setup` (register/login) + таблица нагрузки |
| В конце: всего запросов, ошибок, p50/p95/p99 | `main.go:263` (`percentile`), `:318` (`report`) | см. результаты ниже |
| Демонстрация на дашборде | дашборд EarthImaging | во время прогона видны RPS, латентность, рост очереди `images.new`, потолок `processor_inflight_orders` = 100 |

Результаты прогонов:

| Прогон | Нагрузка | Запросов | Ошибок | p50 | p95 | p99 |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 50 + 50 rps, 60 с, prefetch 100 | 5 999 | 0 | — | — | — |
| 2 | 50 + 50 rps, 60 с, prefetch 1000 | 5 998 | 0 | 1.4 ms | 3.0 ms | 3.9 ms |
| 3 | 300 + 300 rps, 60 с | 35 997 | 0 | 1.1 ms | 2.0 ms | 2.7 ms |
| 4 | 1000 + 1000 rps, 60 с | 115 783 | 0 | 1.4 ms | 3.0 ms | 4.3 ms |
| 5 | 10 + 10 rps, 10 мин (демо дашборда) | 11 999 | 0 | 3.1 ms | 7.9 ms | 10.0 ms |

В прогоне 1 перцентили не приводятся: тогда TOTAL ещё смешивал фазу подготовки с bcrypt. После исправления loadgen подготовка выводится отдельно.

## Оценка 10 — выводы по пропускной способности и узким местам

| Требование | Где | Подтверждение |
| --- | --- | --- |
| Выводы | `README.md`, раздел «Выводы по пропускной способности и узким местам» | таблица замеров и шесть выводов |
| Узкое место найдено | processor: пропускная способность ≈ `PROCESSOR_PREFETCH` / ~14 с | прогон 1: 2550 из 2999 заказов остались в `ordered`; на дашборде in-flight упёрся в 100 |
| Вывод подтверждён экспериментом | `PROCESSOR_PREFETCH=1000` | прогон 2 при той же нагрузке: 243 из 2999 в `ordered` |
| HTTP и БД не насыщены | метрики `db_pool_*`, `process_cpu_seconds_total` | прогон 4: 1930 req/s, 0 ошибок, пул БД — максимум 3 из 20 соединений, api ~1.3 ядра |

---

## Отклонения от ТЗ и додуманные решения

- `GET /test` отдаёт текст `Hello!`, а не JSON: в ТЗ сказано «вернуть `Hello!`», взято буквально.
- Сверх ТЗ: `/healthz` для healthcheck, колонка `published_at` с фоновой переотправкой, дополнительные метрики, Loki + Alloy для логов, `scripts/demo.sh`.
- Правила, которых нет в ТЗ: пароль 6–72 байта, логин из `[A-Za-z0-9_.-]`, тело `/dbtest` = `{"value": "…"}`.
- Go 1.26: этого требуют актуальные версии библиотек (ТЗ: 1.22+).
- Замеры сделаны на одной машине, loadgen делил CPU с сервисами, поэтому предел HTTP не найден.
