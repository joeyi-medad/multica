# Starting the Multica desktop app (local dev)

The desktop app is an Electron client of the same backend the web UI uses. In dev mode it talks to
`http://localhost:8080`, so start the API first.

## One command: `make dev-all`

```bash
cd ~/Desktop/MyMultica/multica && make dev-all
```

Starts (or reuses, if already up) everything: colima + Postgres, pnpm 10 shim, API :8080, web :3001,
the agent daemon, and the Electron desktop app (:5273). Safe to re-run. It also fixes the common
blockers automatically — recreates `/tmp/multica-bin/pnpm`, and if colima forwards :8080 from the
`dekaf-my-pulsar-1` container (another project) it stops that container first. Logs:
`/tmp/multica-dev.log`, `/tmp/multica-desktop.log`, `~/.multica/daemon.log`.

```bash
cd ~/Desktop/MyMultica/multica
make dev                      # API :8080 + web :3001 (leave running)
```

Then, in a second terminal:

```bash
cd ~/Desktop/MyMultica/multica
PATH=/tmp/multica-bin:$PATH DESKTOP_RENDERER_PORT=5273 \
  VITE_API_URL=http://localhost:8080 VITE_APP_URL=http://localhost:3001 \
  pnpm dev:desktop
```

Web runs on **:3001**, not Next's default 3000, because another local project's vite server holds
3000 (see trap 5). If 3000 is free, set `FRONTEND_PORT=3000` in `.env` and drop `VITE_APP_URL`.

Both variables exist for a reason on this machine — see the traps below. Without them the launch fails.

## Prerequisites

| Piece | Required | This machine |
|---|---|---|
| Node.js | 22 | 22.23.2 |
| pnpm | 10.28.2 (pinned by `packageManager`) | 11.9.0 globally — must go through corepack |
| Go | 1.26.9 | 1.26.4, toolchain auto-upgrades |
| Docker | for Postgres | Colima, running |

Run `corepack pnpm install` once in the repo root before the first desktop launch. It also builds the
native Electron dependencies (`electron-builder install-app-deps`).

## Machine-specific traps

**1. pnpm version.** The repo pins `pnpm@10.28.2`, but `/opt/homebrew/bin/pnpm` is 11.9.0. Turbo spawns
`pnpm` from `PATH`, so `dev:desktop` dies with:

```
[ERROR] This project is configured to use 10.28.2 of pnpm. Your current pnpm is v11.9.0
```

Corepack ignores the wrapper once it is already running, so the fix is a shim earlier in `PATH`:

```bash
mkdir -p /tmp/multica-bin
printf '#!/bin/sh\nexec "%s" pnpm "$@"\n' "$(command -v corepack)" > /tmp/multica-bin/pnpm
chmod +x /tmp/multica-bin/pnpm
```

Verify with `PATH=/tmp/multica-bin:$PATH pnpm --version` → `10.28.2`.

**2. Renderer port 5173 is taken.** An SSH tunnel on this Mac listens on both 5432 and 5173, so Vite
fails with `Error: Port 5173 is already in use`. The dev launcher honours `DESKTOP_RENDERER_PORT`:

```bash
DESKTOP_RENDERER_PORT=5273 pnpm dev:desktop
```

Check what holds a port with `lsof -nP -iTCP:5173 -sTCP:LISTEN`.

**3. The installed app is not this build.** `/Applications/Multica.app` is a production build whose
daemon profile targets `desktop-api.multica.ai` (Multica Cloud). The dev Electron window runs with
userData `Multica Canary` and, in dev mode, uses `http://localhost:8080` — `appUrl` `http://localhost:3000`.
Don't confuse the two; runtime lists differ because they point at different servers.

**4. The daemon must not be started with `go run`.** Every run executes
`<own binary> __multica_execenv_prepare` in a helper process to prepare the worktree. With
`make multica` (a `go run` wrapper) that path is `/var/folders/…/go-build…/exe/multica`, which Go deletes;
runs then fail with:

```
The machine running the agent couldn't set this run up, so it never started.
… prepare execution environment: execenv: start preparation helper:
fork/exec /var/folders/…/go-build…/exe/multica: no such file or directory
```

Build first, then start the daemon from the artifact. `server/bin/multica` also has a 10-minute
auto-reload watcher, so rebuilding the binary refreshes a running daemon on its own.

**5. Port 3000 is held by another project's vite.** `ayshei-web-application` runs its dev server on
3000, so `apps/web` is pinned via `.env`: `FRONTEND_PORT=3001` (which also moves `FRONTEND_ORIGIN`
and `MULTICA_APP_URL`). The desktop dev app needs the matching `VITE_APP_URL=http://localhost:3001`
— without it links open `localhost:3000` (the wrong app).

**6. After a reboot.** Colima (Docker) is down, `/tmp/multica-bin` is gone and the Postgres
container is stopped. Re-run `colima start`, recreate the pnpm shim (trap 1), then `make dev`.

## What you should see

- A window titled Multica Canary, signing in against the local API.
- `pnpm dev:desktop` logs `[api] ← 200 /api/config (http://localhost:5273/...)` when the renderer reaches the backend.
- Sign in with the local account (email code; `888888` works while `MULTICA_DEV_VERIFICATION_CODE=888888`
  and `APP_ENV=development`, which `make dev` sets).

The desktop app does **not** replace the daemon. Runtimes appear only when a daemon is attached — and
the daemon must run from a **built binary**, not `go run` (see trap 4):

```bash
cd server && go build -o bin/multica ./cmd/multica && cd ..
./server/bin/multica login --token <mul_...> --server-url http://localhost:8080
MULTICA_DOUBAO_PATH="$HOME/Library/Application Support/doubao_cli/app/current/doubao" \
  ./server/bin/multica daemon start --server-url http://localhost:8080
./server/bin/multica daemon status
```

## Stopping / resetting

```bash
make stop-all                              # stop desktop, API+web and daemon (keeps colima + Postgres)
pkill -f "electron/dist/Electron"          # close the dev app (equivalent, desktop only)
rm -rf "~/Library/Application Support/Multica Canary"   # wipe its window state and local settings
```

## Pointing at a different backend

Dev mode derives the API from `VITE_API_URL` (falls back to `http://localhost:8080`) and the web origin
from `VITE_APP_URL` (falls back to `http://localhost:3000`). Set both to target a remote server:

```bash
VITE_API_URL=https://api.example.com VITE_APP_URL=https://example.com \
  PATH=/tmp/multica-bin:$PATH pnpm dev:desktop
```

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `configured to use 10.28.2 of pnpm` | homebrew pnpm wins the PATH lookup | use the `/tmp/multica-bin` shim |
| `Port 5173 is already in use` | SSH tunnel holds 5173 | `DESKTOP_RENDERER_PORT=5273` |
| Blank window, `/api/config` failing | API not running | `make dev` first, check `curl localhost:8080/healthz` |
| Window opens but no runtimes | no daemon for that server | `daemon start --server-url http://localhost:8080` |
| "The machine running the agent couldn't set this run up" | daemon was started via `go run`; its temp binary is gone | build `server/bin/multica`, restart daemon from it (trap 4) |
| Login code never arrives | no SMTP/Resend configured | read `/tmp/multica-dev.log`, or use `888888` |
| Wrong app launched | `/Applications/Multica.app` is the production build | run from the repo, watch for "Multica Canary" |