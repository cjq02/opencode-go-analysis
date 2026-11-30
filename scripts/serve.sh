#!/usr/bin/env sh
# Start the local site on :18080 (Linux / macOS / WSL, no make needed).
#
#   scripts/serve.sh          # or PORT=18081 scripts/serve.sh
#
# Frees the port first, then runs the server in the foreground.

set -u

PORT="${PORT:-18080}"
cd "$(dirname "$0")/.." || exit 1

fuser -k "$PORT/tcp" 2>/dev/null || true
lsof -ti:"$PORT" 2>/dev/null | xargs -r kill -9 2>/dev/null || true
pkill -9 -f 'go-build.*/server' 2>/dev/null || true
sleep 1

exec go run ./cmd/server -addr ":$PORT"
