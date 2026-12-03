#!/usr/bin/env bash
set -euo pipefail

BASE_URL="${1:-http://127.0.0.1:8090}"
CURL_ARGS=(--noproxy '*' -fsS --max-time 10)

echo "[1/5] Checking /healthz ..."
curl "${CURL_ARGS[@]}" "${BASE_URL}/healthz" | grep -q '"ok":true'

echo "[2/5] Checking /readyz ..."
curl "${CURL_ARGS[@]}" "${BASE_URL}/readyz" | grep -q '"ok":true'

echo "[3/5] Checking security headers ..."
headers="$(curl --noproxy '*' -fsSI --max-time 10 "${BASE_URL}/")"
echo "$headers" | grep -iq 'X-Content-Type-Options: nosniff'
echo "$headers" | grep -iq 'X-Frame-Options: DENY'

echo "[4/5] Checking /api/auth/me ..."
curl "${CURL_ARGS[@]}" "${BASE_URL}/api/auth/me" | grep -q '"has_users"'

echo "[5/5] Checking unauthenticated /api/cluster returns 401 ..."
status="$(curl --noproxy '*' -s -o /dev/null -w '%{http_code}' --max-time 10 "${BASE_URL}/api/cluster")"
if [[ "$status" != "401" ]]; then
  echo "FAIL: expected 401 on unauthenticated /api/cluster, got ${status}" >&2
  exit 1
fi

echo "PASS: all Zeno production smoke checks passed against ${BASE_URL}"
