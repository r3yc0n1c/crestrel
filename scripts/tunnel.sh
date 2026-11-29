#!/usr/bin/env bash
set -euo pipefail
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/env.sh"

if ! command -v cloudflared >/dev/null 2>&1; then
  echo "cloudflared is required on PATH" >&2
  exit 1
fi

PORT="${CRESTREL_GATEWAY_PORT:-8080}"
echo "Exposing Crestrel Gateway http://127.0.0.1:${PORT} via Cloudflare Quick Tunnel..."
echo "Paste the generated https://*.trycloudflare.com URL into the Crestrel Web Viewer endpoint switcher."
exec cloudflared tunnel --url "http://127.0.0.1:${PORT}"
