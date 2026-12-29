#!/usr/bin/env bash
# 冒烟：只起本机两个进程 + 只发 GET（不 POST 任何外部地址；批量 POST 由 Go 套件在进程内 httptest 里跑）。
set -u
cd "$(dirname "$0")/.."

API_PORT=${API_PORT:-18088}
GW_PORT=${GW_PORT:-19090}

cd 03_reference
go build -o /tmp/kit20726_gw ./cmd/fakegw || exit 1
go build -o /tmp/kit20726_api ./cmd/api || exit 1
cd ..

PORT="$GW_PORT" /tmp/kit20726_gw >/tmp/kit20726_gw.log 2>&1 &
GW_PID=$!
PORT="$API_PORT" UPSTREAM="http://127.0.0.1:$GW_PORT" /tmp/kit20726_api >/tmp/kit20726_api.log 2>&1 &
API_PID=$!
trap 'kill $GW_PID $API_PID 2>/dev/null' EXIT

for i in $(seq 1 40); do
  curl -fs "http://127.0.0.1:$API_PORT/healthz" >/dev/null 2>&1 && break
  sleep 0.1
done

echo "== healthz";  curl -s "http://127.0.0.1:$API_PORT/healthz"; echo
echo "== single full";  curl -s "http://127.0.0.1:$API_PORT/api/v1/traces/SF0001?detail=full" | head -c 300; echo
echo "== single summary (无 events 键)"; curl -s "http://127.0.0.1:$API_PORT/api/v1/traces/SF0001?detail=summary"; echo
echo "== bad id (期望 400)"; curl -s -o /tmp/k20726_bad.json -w "%{http_code} " "http://127.0.0.1:$API_PORT/api/v1/traces/NOPE"; cat /tmp/k20726_bad.json; echo
echo "== unknown route (期望 404)"; curl -s -o /dev/null -w "%{http_code}\n" "http://127.0.0.1:$API_PORT/api/v1/nope"
