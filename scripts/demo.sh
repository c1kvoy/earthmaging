#!/usr/bin/env bash
# Демонстрационный сценарий: прогоняет все эндпоинты (успешные и ошибочные
# случаи), ждёт завершения заказов и сохраняет логи в demo-logs/<время>/.
set -euo pipefail

API=${API:-http://localhost:8080}
ORDERS=${ORDERS:-3}
cd "$(dirname "$0")/.."

OUT="demo-logs/$(date +%Y%m%d-%H%M%S)"
mkdir -p "$OUT"
START=$(date -u +%Y-%m-%dT%H:%M:%SZ)
TRANSCRIPT="$OUT/requests.txt"

step() { printf '\n\033[1;34m== %s\033[0m\n' "$*" | tee -a "$TRANSCRIPT"; }

# req METHOD PATH [BODY] [TOKEN] — печатает запрос, код и тело ответа
req() {
  local method=$1 path=$2 body=${3:-} token=${4:-}
  local args=(-s -o /tmp/earth_body -w '%{http_code}' -X "$method" "$API$path")
  [[ -n $body ]] && args+=(-H 'Content-Type: application/json' -d "$body")
  [[ -n $token ]] && args+=(-H "Authorization: Bearer $token")
  local code
  code=$(curl "${args[@]}")
  BODY=$(cat /tmp/earth_body)
  printf '%s %s %s\n  -> %s %s\n' "$method" "$path" "${body:+$body}" "$code" "$BODY" | tee -a "$TRANSCRIPT"
}

json_field() { sed -n "s/.*\"$1\":\"\{0,1\}\([^,\"}]*\)\"\{0,1\}.*/\1/p" <<<"$BODY" | head -1; }

LOGIN="astro_$RANDOM"

step "ЛР1: GET /test"
req GET /test

step "ЛР2: POST /dbtest"
req POST /dbtest '{"value":"hello from demo"}'

step "ЛР3: регистрация и логин"
req POST /register "{\"login\":\"$LOGIN\",\"password\":\"secret123\"}"
req POST /register "{\"login\":\"$LOGIN\",\"password\":\"secret123\"}"          # 409
req POST /register '{"login":"a","password":"1"}'                                 # 400
req POST /login "{\"login\":\"$LOGIN\",\"password\":\"wrong-pass\"}"            # 401
req POST /login "{\"login\":\"$LOGIN\",\"password\":\"secret123\"}"
TOKEN=$(json_field token)

step "ЛР4/ЛР5: заказы снимков"
req POST /images '{"area_name":"Байконур","lat":45.96,"lon":63.31,"resolution_m":0.5}'            # 401
req POST /images '{"area_name":"Байконур","lat":95,"lon":63.31,"resolution_m":0.5}' "$TOKEN"      # 400
req POST /images '{"area_name":"Байконур","lat":45.96,"lon":63.31,"resolution_m":0.1}' "$TOKEN"   # 400
IDS=()
AREAS=("Байконур" "Плесецк" "Восточный" "Камчатка" "Эльбрус")
for i in $(seq 1 "$ORDERS"); do
  req POST /images "{\"area_name\":\"${AREAS[$(( (i-1) % 5 ))]}\",\"lat\":45.96,\"lon\":63.31,\"resolution_m\":0.5}" "$TOKEN"
  IDS+=("$(json_field id)")
done

step "Изоляция: другой пользователь не видит чужие заказы"
req POST /register "{\"login\":\"${LOGIN}_2\",\"password\":\"secret123\"}"
req POST /login "{\"login\":\"${LOGIN}_2\",\"password\":\"secret123\"}"
req GET /images "" "$(json_field token)"

step "Ожидание обработки (processor: 2–5 с на шаг)"
for _ in $(seq 1 40); do
  req GET /images "" "$TOKEN" >/dev/null
  pending=$( (grep -oE '"status":"(ordered|planned|capturing|processing)"' <<<"$BODY" || true) | wc -l | tr -d ' ')
  printf '  статусы: %s\n' "$(grep -oE '"status":"[a-z]+"' <<<"$BODY" | cut -d'"' -f4 | tr '\n' ' ')" | tee -a "$TRANSCRIPT"
  [[ $pending == 0 ]] && break
  sleep 2
done
req GET /images "" "$TOKEN"

step "Сохранение логов"
sleep 2
# JSON-строки начинаются с "time" — лексикографическая сортировка = хронологическая
docker compose logs --no-color --no-log-prefix --since "$START" api processor | sort > "$OUT/api-processor.log"
for id in "${IDS[@]}"; do
  grep -E "\"order_id\":$id[,}]" "$OUT/api-processor.log" > "$OUT/order-$id.log" || true
done
grep -E '"level":"(WARN|ERROR)"' "$OUT/api-processor.log" > "$OUT/warnings-errors.log" || true

cat <<MSG | tee -a "$TRANSCRIPT"

Готово. Файлы в $OUT/:
  requests.txt         — запросы и ответы сценария
  api-processor.log    — все логи api и processor за сценарий
  order-<id>.log       — жизненный цикл каждого заказа (${IDS[*]})
  warnings-errors.log  — предупреждения и ошибки

Grafana: http://localhost:3000 (дашборд EarthImaging, переменная order_id = ${IDS[0]})
MSG
