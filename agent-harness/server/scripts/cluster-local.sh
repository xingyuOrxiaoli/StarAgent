#!/usr/bin/env bash
# 本地三副本 + 网关一键启动（复用本机 Docker 中的 Redis 6379 / PostgreSQL 5433）
# 用法：HARNESS_POSTGRES_DSN='postgres://user:pass@127.0.0.1:5433/postgres?sslmode=disable' ./scripts/cluster-local.sh
set -euo pipefail
cd "$(dirname "$0")/.."

: "${HARNESS_POSTGRES_DSN:?请设置本机回环 PostgreSQL DSN，例如 postgres://user:pass@127.0.0.1:5433/postgres?sslmode=disable}"
export HARNESS_CLUSTER_ENABLED=true
export HARNESS_REDIS_ADDR="${HARNESS_REDIS_ADDR:-127.0.0.1:6379}"
export HARNESS_LOCAL_TOKEN="${HARNESS_LOCAL_TOKEN:-}"
export HARNESS_CLUSTER_AUTO_TAKEOVER="${HARNESS_CLUSTER_AUTO_TAKEOVER:-true}"
export HARNESS_CLUSTER_MAX_ATTEMPTS="${HARNESS_CLUSTER_MAX_ATTEMPTS:-3}"

BIN="$(mktemp -d)"
PIDS=()
cleanup() {
  for pid in "${PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
  rm -rf "$BIN"
}
trap cleanup EXIT INT TERM

go build -o "$BIN/agent-server" ./cmd/server
go build -o "$BIN/agent-gateway" ./cmd/gateway

for i in 1 2 3; do
  HARNESS_REPLICA_ID="replica-$i" \
  HARNESS_ADDR="127.0.0.1:$((8080 + i))" \
  HARNESS_PPROF_ADDR="127.0.0.1:$((6060 + i))" \
    "$BIN/agent-server" >"$BIN/replica-$i.log" 2>&1 &
  PIDS+=($!)
done

# 等待副本完成后端连接，再启动网关
for i in 1 2 3; do
  for _ in $(seq 1 30); do
    if curl -fsS "http://127.0.0.1:$((8080 + i))/healthz" >/dev/null 2>&1; then break; fi
    sleep 0.2
  done
done

"$BIN/agent-gateway" -addr 127.0.0.1:8080 \
  -upstreams 127.0.0.1:8081,127.0.0.1:8082,127.0.0.1:8083 >"$BIN/gateway.log" 2>&1 &
PIDS+=($!)

echo "gateway: http://127.0.0.1:8080 | replicas: 8081/8082/8083 | pprof: 6061/6062/6063"
echo "gateway health: http://127.0.0.1:8080/gateway/healthz"
wait
