#!/usr/bin/env bash
# Starts PostgreSQL+PGroonga, VersityGW, library-server (on UDS), and a
# localhost TCP->UDS proxy, then runs the given command (default: Playwright).
set -euo pipefail

wait_for_services() {
  local pg_name="$1"
  local sgw_name="$2"
  local pg_socket_dir="$3"
  local sgw_socket_dir="$4"
  local pg_attempts="${PG_WAIT_ATTEMPTS:-90}"
  local sgw_attempts="${SGW_WAIT_ATTEMPTS:-60}"
  local interval="${WAIT_INTERVAL:-1}"

  pg_ready() {
    test -S "$pg_socket_dir/.s.PGSQL.5432" || return 1
    # initdb 用の一時サーバーではなく、最終的な postgres が PID 1 になるまで待つ。
    [ "$(docker exec "$pg_name" cat /proc/1/comm 2>/dev/null || true)" = "postgres" ] || return 1
    docker exec "$pg_name" pg_isready -U library -d library -h /var/run/postgresql >/dev/null 2>&1 || return 1
    docker exec "$pg_name" psql -U library -d library -h /var/run/postgresql \
      -v ON_ERROR_STOP=1 -Atc 'SELECT 1' >/dev/null 2>&1 || return 1
  }
  sgw_ready() {
    test -S "$sgw_socket_dir/s3.sock" || return 1
    curl --silent --max-time 2 --unix-socket "$sgw_socket_dir/s3.sock" \
      http://localhost/ >/dev/null 2>&1 || return 1
  }

  for _ in $(seq 1 "$pg_attempts"); do
    if pg_ready; then
      break
    fi
    sleep "$interval"
  done
  for _ in $(seq 1 "$sgw_attempts"); do
    if sgw_ready; then
      break
    fi
    sleep "$interval"
  done

  if ! pg_ready; then
    echo "PostgreSQL + PGroonga is not ready" >&2
    docker logs "$pg_name" >&2 || true
    return 1
  fi
  if ! sgw_ready; then
    echo "VersityGW is not ready" >&2
    docker logs "$sgw_name" >&2 || true
    return 1
  fi
}

if [ "${1:-}" = "--wait-services" ]; then
  shift
  if [ "$#" -ne 4 ]; then
    echo "usage: $0 --wait-services <pg-container> <sgw-container> <pg-socket-dir> <sgw-socket-dir>" >&2
    exit 2
  fi
  wait_for_services "$@"
  exit 0
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
PORT="${E2E_PORT:-8080}"
USERNAME="${E2E_USERNAME:-owner}"
PASSWORD="${E2E_PASSWORD:-e2e-password}"
PG_IMAGE="${E2E_PG_IMAGE:-groonga/pgroonga:4.1.1-debian-17@sha256:a9969fe0aba14ebbbab66e2d1e8acd1a7d6a1314e28785646cf0bf3acd80aae4}"
SGW_IMAGE="${E2E_SGW_IMAGE:-versity/versitygw:v1.12.0@sha256:6c597c8e9f7aa4ea25ebc1c414349949d1b385a08eac84705e1ec2a876bb8158}"
RUN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/nekono-e2e.XXXXXX")"
LOG_DIR="$ROOT/e2e/service-logs"
PG_NAME="nekono-e2e-pg-$$"
SGW_NAME="nekono-e2e-sgw-$$"
APP_PID=""
PROXY_PID=""

rm -rf "$LOG_DIR"
mkdir -p "$LOG_DIR" "$RUN_DIR/pg-socket" "$RUN_DIR/pg-data" "$RUN_DIR/sgw-socket" "$RUN_DIR/sgw-data" "$RUN_DIR/cache"
chmod 0777 "$RUN_DIR/pg-socket" "$RUN_DIR/sgw-socket"

cleanup() {
  rc=$?
  if [ -n "$APP_PID" ]; then
    kill "$APP_PID" 2>/dev/null || true
    wait "$APP_PID" 2>/dev/null || true
  fi
  if [ -n "$PROXY_PID" ]; then
    kill "$PROXY_PID" 2>/dev/null || true
    wait "$PROXY_PID" 2>/dev/null || true
  fi
  docker rm -f "$PG_NAME" "$SGW_NAME" >/dev/null 2>&1 || true
  if [ "$rc" -ne 0 ]; then
    echo "E2E failed (exit $rc). Service logs: $LOG_DIR" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT INT TERM

if ! docker image inspect "$PG_IMAGE" >/dev/null 2>&1; then
  docker pull "$PG_IMAGE"
fi
if ! docker image inspect "$SGW_IMAGE" >/dev/null 2>&1; then
  docker pull "$SGW_IMAGE"
fi

docker run -d --name "$PG_NAME" --network=none \
  -v "$RUN_DIR/pg-socket:/var/run/postgresql" \
  -v "$RUN_DIR/pg-data:/var/lib/postgresql/data" \
  -e POSTGRES_DB=library \
  -e POSTGRES_USER=library \
  -e POSTGRES_HOST_AUTH_METHOD=trust \
  "$PG_IMAGE" \
  postgres -c listen_addresses= -c unix_socket_directories=/var/run/postgresql -c unix_socket_permissions=0777 \
  >"$LOG_DIR/pg-docker.log" 2>&1
docker run -d --name "$SGW_NAME" --network=none \
  -v "$RUN_DIR/sgw-socket:/run/storage" \
  -v "$RUN_DIR/sgw-data:/data" \
  -e ROOT_ACCESS_KEY=testkey \
  -e ROOT_SECRET_KEY=testsecret \
  -e VGW_REGION=library \
  -e VGW_PORT=/run/storage/s3.sock \
  -e VGW_BACKEND=posix \
  -e VGW_BACKEND_ARG=/data \
  -e VGW_FSYNC=true \
  --entrypoint /bin/sh \
  "$SGW_IMAGE" \
  -c 'umask 000; exec /usr/local/bin/docker-entrypoint.sh' \
  >"$LOG_DIR/sgw-docker.log" 2>&1

WAIT_SERVICES="$ROOT/e2e/scripts/wait-services.sh"
if [ -f "$WAIT_SERVICES" ]; then
  bash "$WAIT_SERVICES" "$PG_NAME" "$SGW_NAME" "$RUN_DIR/pg-socket" "$RUN_DIR/sgw-socket"
else
  bash "${BASH_SOURCE[0]}" --wait-services "$PG_NAME" "$SGW_NAME" "$RUN_DIR/pg-socket" "$RUN_DIR/sgw-socket"
fi

if [ -n "${LIBRARY_SERVER_BIN:-}" ]; then
  BIN="$LIBRARY_SERVER_BIN"
else
  BIN="$RUN_DIR/library-server"
  (cd "$ROOT/server" && CGO_ENABLED=1 go build -o "$BIN" ./cmd/library-server)
fi
test -x "$BIN" || { echo "library-server binary not executable: $BIN" >&2; exit 1; }

HASH="$(printf '%s\n' "$PASSWORD" | "$BIN" hash-password)"

DATABASE_DSN="host=$RUN_DIR/pg-socket user=library dbname=library sslmode=disable" \
LISTEN_UDS="$RUN_DIR/app.sock" \
LIBRARY_CACHE="$RUN_DIR/cache" \
LIBRARY_USERNAME="$USERNAME" \
LIBRARY_PASSWORD_HASH="$HASH" \
LIBRARY_RP_ID="localhost" \
LIBRARY_ORIGIN="http://localhost:$PORT" \
S3_SOCKET="$RUN_DIR/sgw-socket/s3.sock" \
S3_ENDPOINT="http://storage" \
S3_REGION="library" \
S3_BUCKET="library" \
S3_ACCESS_KEY="testkey" \
S3_SECRET_KEY="testsecret" \
"$BIN" >"$LOG_DIR/library-server.log" 2>&1 &
APP_PID=$!

for _ in $(seq 1 60); do
  if [ -S "$RUN_DIR/app.sock" ]; then
    break
  fi
  if ! kill -0 "$APP_PID" 2>/dev/null; then
    echo "library-server exited early" >&2
    cat "$LOG_DIR/library-server.log" >&2 || true
    exit 1
  fi
  sleep 1
done
test -S "$RUN_DIR/app.sock" || { echo "app socket not ready" >&2; cat "$LOG_DIR/library-server.log" >&2 || true; exit 1; }

python3 "$ROOT/e2e/scripts/uds_proxy.py" "$RUN_DIR/app.sock" "$PORT" >"$LOG_DIR/uds-proxy.log" 2>&1 &
PROXY_PID=$!

for _ in $(seq 1 60); do
  if curl -fsS "http://localhost:$PORT/api/v1/auth/me" >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
if ! curl -fsS "http://localhost:$PORT/api/v1/auth/me" >/dev/null 2>&1; then
  echo "app is not reachable via localhost:$PORT" >&2
  cat "$LOG_DIR/library-server.log" >&2 || true
  cat "$LOG_DIR/uds-proxy.log" >&2 || true
  exit 1
fi

export E2E_BASE_URL="http://localhost:$PORT"
export E2E_USERNAME="$USERNAME"
export E2E_PASSWORD="$PASSWORD"

set +e
"$@"
rc=$?
set -e
exit "$rc"
