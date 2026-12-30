#!/usr/bin/env bash
# Stop everything `make dev-all` started (desktop, API+web, daemon) for this
# checkout. Leaves colima and the shared Postgres container running; stop them
# separately with `docker stop multica-postgres-1` / `colima stop` if wanted.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1090
  . ./.env
  set +a
fi
# shellcheck disable=SC1091
. scripts/local-env.sh

API_PORT="${PORT:-8080}"
WEB_PORT="${FRONTEND_PORT:-3001}"
DESKTOP_PORT="${DESKTOP_RENDERER_PORT:-5273}"
DAEMON_BIN="$REPO_ROOT/server/bin/multica"

step() { printf '\n==> %s\n' "$1"; }
ok()   { printf '    ok  %s\n' "$1"; }

listener_pids() { lsof -nP -tiTCP:"$1" -sTCP:LISTEN 2>/dev/null | sort -u; }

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

kill_repo_pids() { # pid...
  local pid
  for pid in "$@"; do
    [ -n "$pid" ] || continue
    if pid_in_repo "$pid"; then
      kill "$pid" 2>/dev/null || true
      echo "    stopped pid $pid"
    fi
  done
}

# 1) desktop (Electron + its dev server)
step "Desktop app"
found=0
for pid in $(listener_pids "$DESKTOP_PORT") $(pgrep -f 'scripts/dev\.mjs' 2>/dev/null || true) \
           $(pgrep -f "$REPO_ROOT/node_modules/\.pnpm/electron@" 2>/dev/null || true); do
  if pid_in_repo "$pid"; then
    kill "$pid" 2>/dev/null || true
    echo "    stopped pid $pid"
    found=1
  fi
done
[ "$found" = 1 ] || ok "nothing running"

# 2) API + web (the scripts/dev.sh process group's children)
step "API + web"
found=0
for port in "$API_PORT" "$WEB_PORT"; do
  for pid in $(listener_pids "$port"); do
    if pid_in_repo "$pid"; then
      kill "$pid" 2>/dev/null || true
      echo "    stopped pid $pid (:$port)"
      found=1
    fi
  done
done
for pid in $(pgrep -f 'scripts/dev\.sh' 2>/dev/null || true); do
  cwd="$(lsof -a -p "$pid" -d cwd -Fn 2>/dev/null | sed -n 's/^n//p' | head -1)"
  if [ "$cwd" = "$REPO_ROOT" ]; then
    kill "$pid" 2>/dev/null || true
    echo "    stopped pid $pid (dev.sh)"
    found=1
  fi
done
[ "$found" = 1 ] || ok "nothing running"

# 3) agent daemon
step "Daemon"
if [ -x "$DAEMON_BIN" ] && "$DAEMON_BIN" daemon status 2>/dev/null | grep -q '^Daemon: *running'; then
  "$DAEMON_BIN" daemon stop >/dev/null 2>&1 || true
  ok "stopped"
else
  ok "not running"
fi

echo
echo "Stopped. Colima and the shared Postgres container were left running."
echo "To stop those too:  docker stop multica-postgres-1 && colima stop"