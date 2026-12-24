#!/usr/bin/env bash
# Build and start one checkout's demo, take its screenshots, stop it.
#
#   demo.sh <checkout dir> <before|after> <out dir> <page>...
#
# The tools come from the PR's checkout (after/), the app from <checkout dir>.
# compose.yaml here turns the demo on. SHOTS_PORT: another port than 8080.
set -euo pipefail
dir="$1" side="$2" out="$3"
shift 3
tools="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export SHOTS_PORT="${SHOTS_PORT:-8080}"
url="http://localhost:$SHOTS_PORT/hsa"

compose() { docker compose -p "hsa-tracker-app-shots-$side" --project-directory "$dir" -f "$dir/docker-compose.yaml" -f "$tools/compose.yaml" "$@"; }
cleanup() { compose down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT

# --build: this checkout's code, never the released images.
compose up -d --build web
for _ in $(seq 1 60); do
    curl -sf "$url/api/demo" >/dev/null && break
    sleep 2
done
curl -sf "$url/api/demo" >/dev/null || { compose logs; exit 1; }

node "$tools/shoot.mjs" "$url" "$side" "$out" "$@"
