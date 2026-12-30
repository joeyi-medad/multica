#!/usr/bin/env bash
# One-command local stack for this machine: `make dev-all`.
#
# Brings up everything the desktop app needs, and is safe to re-run:
#   1. colima (Docker)           — started only if stopped
#   2. pnpm 10.28.2 shim         — recreated in /tmp/multica-bin if missing
#   3. host :8080                — if colima forwards it from another project's
#                                  docker container (dekaf-my-pulsar-1), stop it
#   4. API (:8080) + web (:3001) — reuse if healthy, else (re)start scripts/dev.sh
#   5. daemon                    — start server/bin/multica daemon if not running
#   6. desktop Electron app      — start pnpm dev:desktop if renderer :5273 is down
#
# Every step is an `if`: nothing already running is restarted, and a known
# blocker is fixed automatically instead of failing on bind.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

ENV_FILE=".env"
if [ ! -f "$ENV_FILE" ]; then
  echo "Missing $ENV_FILE" >&2
  exit 1
fi
set -a
# shellcheck disable=SC1090
. "./$ENV_FILE"
set +a
# shellcheck disable=SC1091
. scripts/local-env.sh

API_PORT="${PORT:-8080}"
WEB_PORT="${FRONTEND_PORT:-3001}"
WEB_ORIGIN="http://localhost:${WEB_PORT}"
DESKTOP_PORT="${DESKTOP_RENDERER_PORT:-5273}"
PNPM_BIN_DIR="/tmp/multica-bin"
DEV_LOG="/tmp/multica-dev.log"
DESKTOP_LOG="/tmp/multica-desktop.log"
DAEMON_BIN="$REPO_ROOT/server/bin/multica"
DOUBAO_PATH="${MULTICA_DOUBAO_PATH:-$HOME/Library/Application Support/doubao_cli/app/current/doubao}"
# On this machine this container (another project) publishes 8080 inside the
# colima VM, and colima forwards that to the host — stealing Multica's API port.
PORT_HIJACKER="${MULTICA_PORT_HIJACKER:-dekaf-my-pulsar-1}"

step() { printf '\n==> %s\n' "$1"; }
ok()   { printf '    ok  %s\n' "$1"; }
warn() { printf '    !!  %s\n' "$1"; }
die()  { printf '\nFAILED: %s\n' "$1" >&2; exit 1; }

http_code() { curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$1" 2>/dev/null || true; }
listener_pid() { lsof -nP -tiTCP:"$1" -sTCP:LISTEN 2>/dev/null | head -1; }

# True when the pid's command line or cwd belongs to this checkout.
pid_in_repo() {
  local pid="$1" cmd cwd
  [ -n "$pid" ] || return 1
  cmd="$(ps -o command= -p "$pid" 2>/dev/null || true)"
  cwd="$(lsof -a -p "$pid" -d cwd -Fn 2>/dev/null | sed -n 's/^n//p' | head -1)"
  case "$cmd" in
    *"$REPO_ROOT"*) return 0 ;;
  esac
  [ "$cwd" = "$REPO_ROOT" ] || [ "$cwd" = "$REPO_ROOT/server" ]
}

# Poll an URL until it answers 200. Returns 1 after timeout.
wait_http() {
  local url="$1" secs="$2" waited=0
  while [ "$waited" -lt "$secs" ]; do
    if [ "$(http_code "$url")" = "200" ]; then
      return 0
    fi
    sleep 2
    waited=$((waited + 2))
  done
  return 1
}

# ---------------------------------------------------------------- 1. colima ---
step "Docker (colima)"
if ! colima status >/dev/null 2>&1; then
  echo "    colima is stopped — starting it..."
  colima start
else
  ok "colima is running"
fi
if ! docker info >/dev/null 2>&1; then
  die "docker is not reachable even after colima start"
fi

# ------------------------------------------------------------ 2. pnpm shim ---
step "pnpm shim ($PNPM_BIN_DIR/pnpm)"
if [ ! -x "$PNPM_BIN_DIR/pnpm" ] || ! "$PNPM_BIN_DIR/pnpm" --version 2>/dev/null | grep -q '^10\.'; then
  mkdir -p "$PNPM_BIN_DIR"
  printf '#!/bin/sh\nexec "%s" pnpm "$@"\n' "$(command -v corepack)" > "$PNPM_BIN_DIR/pnpm"
  chmod +x "$PNPM_BIN_DIR/pnpm"
  ok "created ($("$PNPM_BIN_DIR/pnpm" --version 2>/dev/null || echo '?'))"
else
  ok "present ($("$PNPM_BIN_DIR/pnpm" --version 2>/dev/null || echo '?'))"
fi

# ------------------------------------------------------- 3. free the API port ---
step "Port :$API_PORT"
api_holder="$(listener_pid "$API_PORT" || true)"
if [ -n "$api_holder" ] && ! pid_in_repo "$api_holder"; then
  holder_cmd="$(ps -o command= -p "$api_holder" 2>/dev/null || true)"
  case "$holder_cmd" in
    *colima*ssh.sock*)
      # colima's ssh mux forwards VM ports to the host. Find the container
      # publishing this port inside the VM.
      vm_holder="$(colima ssh -- docker ps --format '{{.Names}} {{.Ports}}' 2>/dev/null | awk -v p=":${API_PORT}->" 'index($0,p){print $1; exit}')"
      if [ -n "$vm_holder" ] && [ "$vm_holder" = "$PORT_HIJACKER" ]; then
        echo "    :$API_PORT is forwarded by colima from container '$vm_holder' — stopping it"
        docker stop "$vm_holder" >/dev/null
        sleep 1
      elif [ -n "$vm_holder" ]; then
        die ":$API_PORT is forwarded by colima from container '$vm_holder'. Run 'docker stop $vm_holder' (or remap its host port), then rerun 'make dev-all'."
      else
        die ":$API_PORT is held by colima's ssh forwarder but no docker container maps :$API_PORT in the VM."
      fi
      ;;
    *)
      die ":$API_PORT is held by pid $api_holder ($(printf '%s' "$holder_cmd" | cut -c1-80)). Stop it or change PORT in .env, then rerun."
      ;;
  esac
else
  ok "free (or held by this checkout's own API)"
fi

# -------------------------------------------------------------- 4. API + web ---
step "API + web"
if [ "$(http_code "http://localhost:$API_PORT/healthz")" = "200" ] && [ "$(http_code "$WEB_ORIGIN/")" = "200" ]; then
  ok "already running (API :$API_PORT, web :$WEB_PORT)"
else
  # Stop a half-started stack owned by this checkout (e.g. web up, API failed),
  # or fail clearly if the port belongs to somebody else.
  for port in "$API_PORT" "$WEB_PORT"; do
    pid="$(listener_pid "$port" || true)"
    if [ -n "$pid" ] && pid_in_repo "$pid"; then
      echo "    stopping stale process on :$port (pid $pid)"
      kill "$pid" 2>/dev/null || true
    elif [ -n "$pid" ]; then
      die ":$port is already in use by pid $pid ($(ps -o command= -p "$pid" 2>/dev/null | cut -c1-80))."
    fi
  done
  for pid in $(pgrep -f 'scripts/dev\.sh' 2>/dev/null || true); do
    cwd="$(lsof -a -p "$pid" -d cwd -Fn 2>/dev/null | sed -n 's/^n//p' | head -1)"
    if [ "$cwd" = "$REPO_ROOT" ]; then
      kill "$pid" 2>/dev/null || true
    fi
  done
  sleep 1

  echo "    starting scripts/dev.sh (log: $DEV_LOG)..."
  PATH="$PNPM_BIN_DIR:$PATH" nohup bash scripts/dev.sh >"$DEV_LOG" 2>&1 < /dev/null &
  disown 2>/dev/null || true

  if ! wait_http "http://localhost:$API_PORT/healthz" 180; then
    tail -20 "$DEV_LOG" 2>/dev/null || true
    die "API did not become healthy on :$API_PORT (see $DEV_LOG)"
  fi
  ok "API is up (http://localhost:$API_PORT)"
  if ! wait_http "$WEB_ORIGIN/" 180; then
    tail -20 "$DEV_LOG" 2>/dev/null || true
    die "web did not come up on :$WEB_PORT (see $DEV_LOG)"
  fi
  ok "web is up ($WEB_ORIGIN)"
fi

# ----------------------------------------------------------------- 5. daemon ---
step "Daemon"
if [ -x "$DAEMON_BIN" ] && "$DAEMON_BIN" daemon status 2>/dev/null | grep -q '^Daemon: *running'; then
  ok "already running"
else
  if [ ! -x "$DAEMON_BIN" ]; then
    echo "    building $DAEMON_BIN..."
    (cd server && go build -o bin/multica ./cmd/multica)
  fi
  if [ -x "$DOUBAO_PATH" ]; then
    MULTICA_DOUBAO_PATH="$DOUBAO_PATH" "$DAEMON_BIN" daemon start --server-url "http://localhost:$API_PORT" >/dev/null 2>&1 || true
  else
    "$DAEMON_BIN" daemon start --server-url "http://localhost:$API_PORT" >/dev/null 2>&1 || true
  fi
  if "$DAEMON_BIN" daemon status 2>/dev/null | grep -q '^Daemon: *running'; then
    ok "started"
  else
    warn "daemon did not start — check ~/.multica/daemon.log or run: $DAEMON_BIN daemon start --server-url http://localhost:$API_PORT"
  fi
fi

# ---------------------------------------------------------------- 6. desktop ---
step "Desktop app"
if [ -n "$(listener_pid "$DESKTOP_PORT" || true)" ]; then
  ok "already running (renderer :$DESKTOP_PORT)"
else
  echo "    starting pnpm dev:desktop (log: $DESKTOP_LOG)..."
  PATH="$PNPM_BIN_DIR:$PATH" DESKTOP_RENDERER_PORT="$DESKTOP_PORT" \
    VITE_API_URL="http://localhost:$API_PORT" VITE_APP_URL="$WEB_ORIGIN" \
    nohup pnpm dev:desktop >"$DESKTOP_LOG" 2>&1 < /dev/null &
  disown 2>/dev/null || true
  if wait_http "http://localhost:$DESKTOP_PORT/" 120; then
    ok "desktop renderer is up (: $DESKTOP_PORT)"
  else
    tail -20 "$DESKTOP_LOG" 2>/dev/null || true
    warn "desktop renderer not responding yet — check $DESKTOP_LOG"
  fi
fi

echo
echo "Everything is up:"
echo "  API:     http://localhost:$API_PORT"
echo "  Web:     $WEB_ORIGIN"
echo "  Desktop: Electron window (renderer :$DESKTOP_PORT)"
echo "Logs: $DEV_LOG, $DESKTOP_LOG, ~/.multica/daemon.log"