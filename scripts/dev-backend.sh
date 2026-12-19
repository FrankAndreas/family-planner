#!/bin/bash
# Start the backend locally on 127.0.0.1:8000 (Vite forwards /api there), with its database in backend/data. It runs in
# the Go dev container (scripts/go-dev.sh; nothing is installed on the host): restart it after a change to the Go code.
#   ENC_KEY_FILE=../secrets/enc_key scripts/dev-backend.sh      (paths from backend/, the container's working directory)
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
# Logins come from a family hub running on this machine (family-hub: scripts/dev-backend.sh, port 8086)
export HUB_URL="${HUB_URL:-http://host.docker.internal:8086}"
export DATA_DIR="${DATA_DIR:-./data}"
mkdir -p "$root/backend/data"
name=family-planner-dev-backend
args="--init --name $name -p 127.0.0.1:8000:8000 --add-host host.docker.internal:host-gateway"
for var in HUB_URL HUB_PUBLIC_URL HUB_APP_KEY ALLOWED_HOSTS DATA_DIR DATABASE_URL ENC_KEY_FILE DEFAULT_LANGUAGE TZ SYNC_DISABLED; do
    args+=" -e $var"
done
GO_DEV_ARGS="$args" exec "$root/scripts/go-dev.sh" go run ./cmd/planner serve
