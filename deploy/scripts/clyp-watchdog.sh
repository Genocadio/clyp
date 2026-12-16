#!/usr/bin/env bash
# Clyp health watchdog. Run from cron every 2 minutes on the production host.
# It checks the local API and worker endpoints and the public health endpoint.
# Alerts go to a log file; an alert repeats at most once every 30 minutes
# while a check stays failing, and again at once after it recovers and fails.
set -u

ALERT_LOG="${CLYP_ALERT_LOG:-/home/pro/backups/clyp-alerts.log}"
STATE_DIR="${CLYP_WATCHDOG_STATE_DIR:-/home/pro/backups/clyp-watchdog}"
API_BASE="${CLYP_API_BASE:-http://127.0.0.1:8083}"
WORKER_BASE="${CLYP_WORKER_BASE:-http://127.0.0.1:8085}"
PUBLIC_BASE="${CLYP_PUBLIC_BASE:-https://clyp.app}"
REPEAT_SECONDS="${CLYP_ALERT_REPEAT_SECONDS:-1800}"
WORKER_STALE_SECONDS="${CLYP_WORKER_STALE_SECONDS:-300}"

mkdir -p "$STATE_DIR" "$(dirname "$ALERT_LOG")"
now_text=$(date -u +%Y-%m-%dT%H:%M:%SZ)
now=$(date +%s)

alert() {
  local check="$1" message="$2"
  local state_file="$STATE_DIR/$check.state"
  local status="" last=0
  if [ -f "$state_file" ]; then
    read -r status last < "$state_file" || true
  fi
  if [ "$status" = "fail" ] && [ $((now - last)) -lt "$REPEAT_SECONDS" ]; then
    return
  fi
  printf 'fail %s\n' "$now" > "$state_file"
  printf '%s [%s] %s\n' "$now_text" "$check" "$message" >> "$ALERT_LOG"
}

clear_state() {
  printf 'ok %s\n' "$now" > "$STATE_DIR/$1.state"
}

read_counter() {
  local file="$STATE_DIR/$1.count" value=0
  if [ -f "$file" ]; then
    read -r value < "$file" || value=0
  fi
  printf '%s\n' "$value"
}

write_counter() {
  printf '%s\n' "$2" > "$STATE_DIR/$1.count"
}

check_http() {
  local name="$1" url="$2" timeout="${3:-8}"
  local code
  code=$(curl -sS -m "$timeout" -o /dev/null -w '%{http_code}' "$url" 2>/dev/null)
  code="${code:-000}"
  if [ "$code" != "200" ]; then
    alert "$name" "$url returned HTTP $code (want 200)"
  else
    clear_state "$name"
  fi
}

check_http public_health "$PUBLIC_BASE/healthz"
check_http api_health "$API_BASE/healthz"
check_http api_ready "$API_BASE/readyz" 15

api_metrics=$(curl -fsS -m 8 "$API_BASE/metrics" 2>/dev/null)
if [ -z "$api_metrics" ]; then
  alert api_metrics "could not read $API_BASE/metrics"
else
  clear_state api_metrics
  errors=$(printf '%s\n' "$api_metrics" | awk '
    /^clyp_http_requests_total\{/ && /status="5[0-9][0-9]"/ { sum += $NF }
    END { print sum + 0 }')
  previous=$(read_counter api_5xx)
  if [ "$errors" -gt "$previous" ]; then
    alert api_5xx "$((errors - previous)) new HTTP 5xx response(s); total is now $errors"
  fi
  write_counter api_5xx "$errors"
fi

worker_metrics=$(curl -fsS -m 8 "$WORKER_BASE/metrics" 2>/dev/null)
if [ -z "$worker_metrics" ]; then
  alert worker_metrics "could not read $WORKER_BASE/metrics"
else
  clear_state worker_metrics
  failures=$(printf '%s\n' "$worker_metrics" | awk '/^clyp_cleanup_sweep_failures_total / { print $NF + 0 }')
  previous=$(read_counter worker_failures)
  if [ "${failures:-0}" -gt "${previous:-0}" ]; then
    alert worker_failures $((failures - previous))" new cleanup sweep failure(s); total is now $failures"
  fi
  write_counter worker_failures "${failures:-0}"

  last_success=$(printf '%s\n' "$worker_metrics" | awk '/^clyp_cleanup_last_success_timestamp_seconds / { print int($NF) }')
  last_success="${last_success:-0}"
  if [ "$last_success" -gt 0 ] && [ $((now - last_success)) -gt "$WORKER_STALE_SECONDS" ]; then
    alert worker_stale "cleanup worker has no successful sweep for $((now - last_success))s (limit ${WORKER_STALE_SECONDS}s)"
  else
    clear_state worker_stale
  fi
fi
