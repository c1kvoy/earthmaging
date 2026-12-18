# ТЗ: сервис заказа снимков Земли со спутника

Курсовой проект на Go по образцу 2248_FoodDeliveryService.

## 1. Назначение

Пользователь регистрируется, авторизуется и заказывает съёмку участка Земли. Заказ проходит этапы от планирования до готового снимка. Этапы имитирует отдельный сервис обработки, связанный с основным через RabbitMQ.

## 2. Стек

| Компонент | Технология |
| --- | --- |
| Язык | Go 1.22+ |
| HTTP | `net/http` (допустимы `chi` или `gin`) |
| БД | PostgreSQL 16, драйвер `pgx/v5` |
| Авторизация | JWT (`golang-jwt/jwt/v5`), пароли через `bcrypt` |
| Брокер | RabbitMQ 3.13, `rabbitmq/amqp091-go` |
| Метрики | Prometheus (`client_golang`) + Grafana |
| Деплой | Docker, Docker Compose |

## 3. Общие требования

- Чистая архитектура: слои **handler → service → repository**, связь только через интерфейсы.
- Конфигурация через переменные окружения: `HTTP_PORT`, `DB_DSN`, `JWT_SECRET`, `JWT_TTL`, `AMQP_URL`.
- Graceful shutdown по SIGINT/SIGTERM: `http.Server.Shutdown` с таймаутом 10 с, закрытие БД и канала RabbitMQ.
- Все ответы в JSON. Ошибки: `{"error": "текст"}` с корректным HTTP-кодом.
- Репозиторий с README: запуск и примеры запросов.

## 4. Предметная область

### 4.1. Пользователь

| Поле | Тип | Ограничения |
| --- | --- | --- |
| id | bigserial | PK |
| login | text | уникальный, 3–32 символа |
| password_hash | text | bcrypt |
| created_at | timestamptz | default now() |

### 4.2. Заказ снимка (`ImageOrder`)

| Поле | Тип | Ограничения |
| --- | --- | --- |
| id | bigserial | PK |
| user_id | bigint | FK → users.id |
| area_name | text | название района, 1–128 символов |
| lat | double | −90…90, центр участка |
| lon | double | −180…180, центр участка |
| resolution_m | double | метров на пиксель, 0.3…30 |
| status | text | см. 4.3 |
| image_url | text | NULL, заполняется при статусе `ready` |
| created_at, updated_at | timestamptz | |

### 4.3. Статусы

```
ordered → planned → capturing → processing → ready
                         └──────────→ failed   (облачность, ~10%)
```

| Статус | Смысл |
| --- | --- |
| ordered | заказ создан |
| planned | спутник и окно съёмки назначены |
| capturing | идёт съёмка |
| processing | обработка снимка |
| ready | снимок готов, есть `image_url` |
| failed | съёмка не удалась (облачность) |

## 5. API основного сервиса

| Метод | Путь | Авторизация | Назначение |
| --- | --- | --- | --- |
| GET | `/test` | нет | вернуть `Hello!` (ЛР1) |
| POST | `/dbtest` | нет | записать строку в БД (ЛР2) |
| POST | `/register` | нет | регистрация |
| POST | `/login` | нет | выдача JWT |
| POST | `/images` | Bearer JWT | создать заказ снимка |
| GET | `/images` | Bearer JWT | список своих заказов со статусами |
| GET | `/metrics` | нет | метрики Prometheus |

**POST /register** → `{"login": "astro", "password": "secret123"}` → `201 {"id": 1}`; занятый логин → 409; невалидные данные → 400.

**POST /login** → `{"login": "astro", "password": "secret123"}` → `200 {"token": "<jwt>"}`; неверная пара → 401.

**POST /images** → `{"area_name": "Байконур", "lat": 45.96, "lon": 63.31, "resolution_m": 0.5}` → `201 {"id": 7, "status": "ordered"}`; без токена → 401; невалидные координаты → 400.

**GET /images** → `200 [{"id": 7, "area_name": "Байконур", "lat": 45.96, "lon": 63.31, "resolution_m": 0.5, "status": "ready", "image_url": "https://images.local/7.png", "created_at": "...", "updated_at": "..."}]`

## 6. Лабораторные работы

1. **ЛР1.** HTTP-сервер, `GET /test` → `Hello!` через все 3 слоя, graceful shutdown.
2. **ЛР2.** Подключение PostgreSQL, миграции при старте, `POST /dbtest`. SQL только в repository.
3. **ЛР3.** `POST /register` и `POST /login` с bcrypt и JWT (`sub` = user_id, `exp`).
4. **ЛР4.** `POST /images` и `GET /images`.
5. **ЛР5.** Middleware: `Authorization: Bearer <token>` → `user_id` в `context`; пользователи видят только свои заказы.

## 7. Сервис обработки и RabbitMQ

- Отдельный бинарник `cmd/processor`.
- Очереди: `images.new` (api → processor), `images.status` (processor → api). Durable, сообщения persistent, ручной ack.
- Сообщение о новом заказе: `{"order_id": 7, "resolution_m": 0.5, "created_at": "..."}`.
- Сообщение о смене статуса: `{"order_id": 7, "status": "ready", "image_url": "https://images.local/7.png", "at": "..."}`.
- Processor проходит цепочку статусов с задержкой 2–5 с на шаг; на шаге `capturing` с вероятностью 10% ставит `failed`.
- Api применяет статус только вперёд по цепочке (повтор или устаревшее сообщение игнорируется).

## 8. Мониторинг и деплой

Метрики:

| Метрика | Тип | Метки |
| --- | --- | --- |
| `http_requests_total` | counter | method, path, code |
| `http_request_duration_seconds` | histogram | method, path |
| `image_orders_created_total` | counter | — |
| `image_order_status_total` | counter | status |
| `processor_messages_total` | counter | queue, result |

`docker compose up` поднимает: api, processor, postgres, rabbitmq, prometheus, grafana (и loadgen по профилю). Healthcheck для postgres и rabbitmq. Дашборд Grafana и datasource подключаются через provisioning из репозитория.

## 9. Сервис нагрузки

- Бинарник `cmd/loadgen`, флаги: `-users`, `-rps`, `-duration`, `-target`.
- Регистрирует и логинит пользователей, затем создаёт заказы с заданным RPS и опрашивает `GET /images`.
- В конце печатает: всего запросов, ошибок, p50/p95/p99 задержки.

## 10. Критерии оценки

| Оценка | Требования |
| --- | --- |
| 4 | ЛР1–ЛР5 работают |
| 5 | + валидация, корректные HTTP-коды, README |
| 6 | + сервис обработки, обмен через RabbitMQ, статусы меняются в `GET /images` |
| 7 | + ручной ack, переподключение к брокеру, ветка `failed` |
| 8 | + Prometheus, дашборд Grafana, запуск одной командой `docker compose up` |
| 9 | + сервис нагрузки, демонстрация под нагрузкой на дашборде |
| 10 | + выводы по пропускной способности и узким местам |

Каждый уровень засчитывается только если работает всё из предыдущих.
