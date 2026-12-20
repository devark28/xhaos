#!/usr/bin/env bash
# Builds Xhaos from a worktree and starts a throwaway server on a free port with a temp DB.
# Prints URL=... and PID=...; stop it with kill <PID>. Never touches the live server.
set -euo pipefail
WT="$(cd "${1:-.}" && pwd)"
T="${TMPDIR:-/tmp}/xhaos-shots-$$"
mkdir -p "$T"
cd "$WT"
if [ ! -d node_modules ] && [ -f package.json ]; then npm install --no-audit --no-fund --silent; fi
if [ -d frontend ] && [ -f frontend/package.json ] && [ ! -d frontend/node_modules ]; then (cd frontend && npm install --no-audit --no-fund --silent); fi
node scripts/build.mjs >"$T/build.log" 2>&1
CGO_ENABLED=0 go build -tags server -o "$T/xhaos" ./cmd/xhaos
PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
[ "$PORT" != 5180 ] || { echo "refusing port 5180"; exit 1; }
WAILS_SERVER_HOST=127.0.0.1 WAILS_SERVER_PORT=$PORT nohup "$T/xhaos" -db "$T/xhaos.db" >"$T/server.log" 2>&1 &
PID=$!
for _ in $(seq 60); do curl -sf "http://127.0.0.1:$PORT/health" >/dev/null && break; sleep 0.5; done
curl -sf "http://127.0.0.1:$PORT/health" >/dev/null || { echo "server did not start; see $T/server.log"; tail -20 "$T/server.log"; kill $PID 2>/dev/null; exit 1; }
echo "URL=http://127.0.0.1:$PORT/"
echo "PID=$PID"
echo "LOG=$T/server.log"
