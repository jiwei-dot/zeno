#!/usr/bin/env bash
# Build the React frontend + Go control plane binary and print the public-access checklist.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

if [[ -x "${HOME}/.local/go/bin/go" ]]; then
  export PATH="${HOME}/.local/go/bin:${PATH}"
fi
if [[ -x "${HOME}/.local/node/bin/node" ]]; then
  export PATH="${HOME}/.local/node/bin:${PATH}"
fi

if [[ -f "$ROOT/web/package.json" ]]; then
  npm --prefix "$ROOT/web" install
  npm --prefix "$ROOT/web" run build
fi

mkdir -p "$ROOT/bin"
go build -o "$ROOT/bin/sandboxd" ./cmd/sandboxd
chmod +x "$ROOT/bin/sandboxd"

echo
echo "Built ${ROOT}/bin/sandboxd"
echo
echo "Public deployment checklist:"
echo "1. Copy deploy/zeno.env.example to deploy/zeno.env (chmod 600)."
echo "2. Install systemd unit: sudo cp deploy/zeno.service /etc/systemd/system/zeno.service"
echo "   sudo systemctl daemon-reload && sudo systemctl enable --now zeno"
echo "3. Put Caddy or Nginx in front (deploy/Caddyfile.example or deploy/nginx.conf.example)."
echo "4. Run: ./scripts/smoke-check.sh http://127.0.0.1:8090"
