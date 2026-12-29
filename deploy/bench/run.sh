#!/bin/sh
# Runs the capacity benchmark (backend/cmd/aduana-bench) against a throwaway aduana: the
# real backend image and a Postgres of its own, each in a container capped in CPU and
# memory, removed when the run ends. Arguments are passed on to aduana-bench.
#
# It never touches the Compose stack: other container names, other ports, no named volume.
#
#   BENCH_BACKEND_CPUS        CPU limit of the backend (default 1). The chart sets none,
#                             so the result reads as "people per backend core".
#   BENCH_BACKEND_MEMORY_MIB  Memory limit of the backend (default 1024, the chart's limit)
#   BENCH_PG_CPUS             CPU limit of Postgres (default 2)
#   BENCH_PG_MEMORY_MIB       Memory limit of Postgres (default 2048)
#   BENCH_POOL_MAX_CONNS      The backend's database pool size, as pool_max_conns in its
#                             ADUANA_DATABASE_URL (default: unset, so pgx's own default)
#   GO                        The go command (default go)
set -eu
cd "$(dirname "$0")/../.."

PG=aduana-bench-postgres
BACKEND=aduana-bench-backend
NETWORK=aduana-bench
IMAGE=aduana-bench/backend:local
BACKEND_CPUS=${BENCH_BACKEND_CPUS:-1}
BACKEND_MEMORY=${BENCH_BACKEND_MEMORY_MIB:-1024}
PG_CPUS=${BENCH_PG_CPUS:-2}
PG_MEMORY=${BENCH_PG_MEMORY_MIB:-2048}
POOL=${BENCH_POOL_MAX_CONNS:+?pool_max_conns=$BENCH_POOL_MAX_CONNS}
PG_IMAGE=$(sed -n 's/^ *image: *\(postgres:.*\)$/\1/p' docker-compose.yml | head -1)

cleanup() {
  # An interrupted run leaves the program running: stop it before its backend goes.
  if [ -n "${bench_pid:-}" ]; then kill "$bench_pid" 2>/dev/null || true; fi
  rm -f bench-results/.aduana-bench
  # Keep the backend's log of the run that just ended, to see why a step failed.
  if [ -n "${started:-}" ]; then
    mkdir -p bench-results
    docker logs "$BACKEND" >bench-results/backend.log 2>&1 || true
  fi
  # Only these two containers and their anonymous volumes. Never "docker compose down -v".
  docker rm -f -v "$BACKEND" "$PG" >/dev/null 2>&1 || true
  docker network rm "$NETWORK" >/dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 130' INT TERM
cleanup

echo "==> Building the backend image"
docker build -q -f backend/Dockerfile -t "$IMAGE" . >/dev/null

echo "==> Starting Postgres ($PG_IMAGE, $PG_CPUS CPU, $PG_MEMORY MiB)"
docker network create "$NETWORK" >/dev/null
docker run -d --name "$PG" --network "$NETWORK" --cpus "$PG_CPUS" --memory "${PG_MEMORY}m" \
  -p 127.0.0.1:55432:5432 -e POSTGRES_PASSWORD=postgres_bench \
  -v "$PWD/deploy/bench/postgres-init.sql:/docker-entrypoint-initdb.d/init.sql:ro" \
  "$PG_IMAGE" -c shared_preload_libraries=pg_stat_statements >/dev/null
# Over TCP, because the server that runs the init script only listens on its socket.
tries=0
until docker exec "$PG" pg_isready -q -h 127.0.0.1 -U postgres -d aduana_bench; do
  tries=$((tries + 1))
  if [ "$tries" -gt 60 ]; then echo "Postgres didn't start:"; docker logs --tail 30 "$PG"; exit 1; fi
  sleep 1
done

echo "==> Starting the backend ($BACKEND_CPUS CPU, $BACKEND_MEMORY MiB)"
docker run -d --name "$BACKEND" --network "$NETWORK" --cpus "$BACKEND_CPUS" --memory "${BACKEND_MEMORY}m" \
  -p 127.0.0.1:18080:8080 \
  -e ADUANA_DATABASE_URL="postgres://aduana_app:aduana_app_bench@$PG:5432/aduana_bench$POOL" \
  -e ADUANA_MIGRATE_DATABASE_URL="postgres://aduana_owner:aduana_owner_bench@$PG:5432/aduana_bench" \
  -e ADUANA_PUBLIC_URL=http://localhost:18080 \
  -e ADUANA_MASTER_KEY="$(openssl rand -base64 32)" \
  -e ADUANA_OIDC_ISSUER=http://idp.bench.invalid -e ADUANA_OIDC_CLIENT_ID=aduana -e ADUANA_OIDC_CLIENT_SECRET=unused \
  -e ADUANA_ROLE_ADMIN_SG=admins \
  -e ADUANA_SCANNING=off \
  -e ADUANA_TRUST_PROXY_HEADERS=true \
  "$IMAGE" >/dev/null
tries=0
until curl -fsS -o /dev/null http://localhost:18080/api/v1/auth/config 2>/dev/null; do
  tries=$((tries + 1))
  if [ "$tries" -gt 120 ]; then echo "The backend didn't start:"; docker logs --tail 40 "$BACKEND"; exit 1; fi
  sleep 1
done

commit=$(git rev-parse --short HEAD)
[ -z "$(git status --porcelain)" ] || commit="$commit-dirty"
# Every simulated person holds a few connections.
ulimit -n 65536 2>/dev/null || ulimit -n 10240 2>/dev/null || true

echo "==> Running the benchmark"
out=$PWD/bench-results
mkdir -p "$out"
started=1
# Built first and run in the background, so that an interrupt reaches this script, which
# then stops the program and removes the containers.
(cd backend && "${GO:-go}" build -o "$out/.aduana-bench" ./cmd/aduana-bench)
"$out/.aduana-bench" \
  --database-url "postgres://aduana_app:aduana_app_bench@127.0.0.1:55432/aduana_bench" \
  --admin-database-url "postgres://postgres:postgres_bench@127.0.0.1:55432/aduana_bench" \
  --backend-cpus "$BACKEND_CPUS" --backend-memory-mib "$BACKEND_MEMORY" \
  --postgres-cpus "$PG_CPUS" --postgres-memory-mib "$PG_MEMORY" \
  --commit "$commit" --out "$out" "$@" &
bench_pid=$!
wait "$bench_pid" || status=$?
bench_pid=
echo "==> The backend's log is in bench-results/backend.log"
exit "${status:-0}"
