#!/usr/bin/env bash
# Build the Zeno control plane and print the public-access checklist.
# sandboxd stays on 127.0.0.1. Caddy or Nginx is the public HTTPS entry.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

if [[ -x "${HOME}/.local/go/bin/go" ]]; then
  export PATH="${HOME}/.local/go/bin:${PATH}"
fi

mkdir -p "$ROOT/bin"
go build -o "$ROOT/bin/sandboxd" ./cmd/sandboxd
chmod +x "$ROOT/bin/sandboxd"

echo
echo "Built ${ROOT}/bin/sandboxd"
echo
echo "Public deployment checklist"
echo "1. Copy deploy/zeno.env.example to deploy/zeno.env (chmod 600) and set:"
echo "     ZENO_ADDR=127.0.0.1:8090"
echo "     ZENO_PUBLIC_URL=https://your.domain"
echo "     ZENO_DRIVER=qemu   # or docker / mock"
echo "     ZENO_FAST_PAUSE=true"
echo "     ZENO_TENANT_DEFAULT_SLOTS=2"
echo "2. Install the systemd unit: sudo cp deploy/zeno.service /etc/systemd/system/zeno.service"
echo "   Point EnvironmentFile and ExecStart at this checkout, then:"
echo "     sudo systemctl daemon-reload && sudo systemctl enable --now zeno"
echo "3. Publish only the reverse proxy. Copy deploy/Caddyfile.example or deploy/nginx.conf.example,"
echo "   replace zeno.example.com, and reload Caddy or Nginx. DNS A/AAAA must point at this machine."
echo "4. Open https://your.domain/api/public and confirm multi_tenant=true and the provider list."
echo "   Then run: ./scripts/smoke-check.sh http://127.0.0.1:8090"
echo
echo "Memory resume is milliseconds (QEMU stop/cont or docker pause). Disk snapshots run only when a slot is taken or the service stops."
