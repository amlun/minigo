#!/usr/bin/env bash
set -euo pipefail

# All paths can be overridden for a deployment; defaults work after make build.
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
APP_HOME="${APP_HOME:-$SCRIPT_DIR}"
APP_BINARY="${APP_BINARY:-$APP_HOME/build/minigo}"
APP_PID="${APP_PID:-$APP_HOME/build/minigo.pid}"
APP_OUT="${APP_OUT:-$APP_HOME/build/minigo.log}"
APP_PORT="${APP_PORT:-${PORT:-8808}}"
APP_START_TIMEOUT="${APP_START_TIMEOUT:-20}"
APP_STOP_TIMEOUT="${APP_STOP_TIMEOUT:-15}"
ACTION="${1:-}"

usage() {
  echo "Usage: $0 {start|stop|restart|status|health-check}" >&2
  exit 2
}

# Avoid broad process-name matches and refuse stale/reused PID files.
read_running_pid() {
  [[ -f "$APP_PID" ]] || return 1
  IFS= read -r app_pid < "$APP_PID" || return 1
  [[ "$app_pid" =~ ^[0-9]+$ && "$app_pid" -gt 1 ]] || return 1
  kill -0 "$app_pid" 2>/dev/null || return 1
  local process_command
  process_command="$(ps -p "$app_pid" -o args=)" || return 1
  [[ "$process_command" == "$APP_BINARY" || "$process_command" == "$APP_BINARY "* ]]
}

health_check() {
  local expected_pid="${1:-}"
  local started=$SECONDS
  while (( SECONDS - started < APP_START_TIMEOUT )); do
    if [[ -n "$expected_pid" ]] && { ! read_running_pid || [[ "$app_pid" != "$expected_pid" ]]; }; then
      echo "Started process exited; inspect $APP_OUT" >&2
      return 1
    fi
    if curl --fail --silent --output /dev/null --connect-timeout 1 --max-time 2 "http://127.0.0.1:${APP_PORT}/api/ready"; then
      if [[ -z "$expected_pid" ]] || { read_running_pid && [[ "$app_pid" == "$expected_pid" ]]; }; then
        echo "Application is ready on port $APP_PORT"
        return 0
      fi
    fi
    sleep 1
  done
  echo "Readiness check failed; inspect $APP_OUT" >&2
  return 1
}

start_application() {
  if read_running_pid; then
    echo "Application already running (PID $app_pid)"
    return 0
  fi
  [[ -x "$APP_BINARY" ]] || { echo "Build the executable first: make build ($APP_BINARY)" >&2; return 1; }
  # A healthy process on this port must not be mistaken for the new instance.
  if ( : > "/dev/tcp/127.0.0.1/$APP_PORT" ) 2>/dev/null; then
    echo "Port $APP_PORT is already in use; inspect the listener before starting" >&2
    return 1
  fi
  mkdir -p -- "$(dirname -- "$APP_PID")" "$(dirname -- "$APP_OUT")"
  (
    cd -- "$APP_HOME"
    nohup "$APP_BINARY" >> "$APP_OUT" 2>&1 &
    echo "$!" > "$APP_PID"
  )
  local started_pid
  IFS= read -r started_pid < "$APP_PID"
  health_check "$started_pid"
}

stop_application() {
  if ! read_running_pid; then
    echo "Application is not running (or PID file does not match)"
    return 0
  fi
  echo "Sending SIGTERM to PID $app_pid"
  kill -TERM "$app_pid"
  local started=$SECONDS
  while read_running_pid; do
    if (( SECONDS - started >= APP_STOP_TIMEOUT )); then
      echo "Application did not exit in ${APP_STOP_TIMEOUT}s; inspect it before forcing termination" >&2
      return 1
    fi
    sleep 1
  done
  echo "Application stopped"
}

case "$ACTION" in
  start) start_application ;;
  stop) stop_application ;;
  restart) stop_application; start_application ;;
  status) if read_running_pid; then echo "Running (PID $app_pid)"; else echo "Not running"; exit 1; fi ;;
  health-check) health_check ;;
  *) usage ;;
esac
