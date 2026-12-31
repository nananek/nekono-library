#!/usr/bin/env bash
# Regression test for the shared PostgreSQL/VersityGW readiness wait.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/wait-services-test.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/bin" "$WORK/pg-socket" "$WORK/sgw-socket" "$WORK/state"
python3 - "$WORK" <<'PY'
import os, socket, sys
work = sys.argv[1]
for path in (os.path.join(work, "pg-socket", ".s.PGSQL.5432"),
             os.path.join(work, "sgw-socket", "s3.sock")):
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    sock.bind(path)
    sock.close()
PY

cat >"$WORK/bin/docker" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
state="${TEST_STATE:?}"
mode="${TEST_PG_MODE:-eventual}"
count_file="$state/cat-count"
cmd="${1:-}"; shift || true
if [ "$cmd" = "exec" ]; then
  container="${1:-}"; shift || true
  sub="${1:-}"; shift || true
  case "$container $sub" in
    "pg cat")
      count=$(( $(cat "$count_file" 2>/dev/null || echo 0) + 1 ))
      echo "$count" >"$count_file"
      if [ "$mode" = "always-ready" ]; then
        echo postgres
      elif [ "$mode" = "never-ready" ]; then
        echo bash
      elif [ "$count" -ge 2 ]; then
        echo postgres
      else
        echo bash
      fi
      ;;
    "pg pg_isready")
      exit 0
      ;;
    "pg psql")
      if [ "$mode" = "always-ready" ] || { [ "$mode" != "never-ready" ] && [ "$(cat "$count_file" 2>/dev/null || echo 0)" -ge 2 ]; }; then
        exit 0
      fi
      exit 1
      ;;
  esac
elif [ "$cmd" = "logs" ]; then
  echo "${1:-}-log"
fi
exit 0
EOF
chmod +x "$WORK/bin/docker"

cat >"$WORK/bin/curl" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
state="${TEST_STATE:?}"
mode="${TEST_SGW_MODE:-eventual}"
case " $* " in
  *" --unix-socket "*)
    count_file="$state/curl-count"
    count=$(( $(cat "$count_file" 2>/dev/null || echo 0) + 1 ))
    echo "$count" >"$count_file"
    if [ "$mode" = "always-ready" ]; then
      exit 0
    fi
    if [ "$mode" = "never-ready" ]; then
      exit 1
    fi
    [ "$count" -ge 2 ] && exit 0
    exit 1
    ;;
esac
exit 0
EOF
chmod +x "$WORK/bin/curl"

export TEST_STATE="$WORK/state"
export PATH="$WORK/bin:$PATH"
WAIT_SCRIPT="$ROOT/e2e/scripts/wait-services.sh"

run_wait() {
  WAIT_INTERVAL=0.05 PG_WAIT_ATTEMPTS=10 SGW_WAIT_ATTEMPTS=10 \
    bash "$WAIT_SCRIPT" pg sgw "$WORK/pg-socket" "$WORK/sgw-socket"
}

# Temporary initdb server answers pg_isready, but psql fails until final postgres is PID 1.
# VersityGW's socket exists before its HTTP endpoint answers.
rm -f "$WORK/state/cat-count" "$WORK/state/curl-count"
TEST_PG_MODE=eventual TEST_SGW_MODE=eventual run_wait
test "$(cat "$WORK/state/cat-count")" -ge 2
test "$(cat "$WORK/state/curl-count")" -ge 2

# Readiness failures must be bounded and exit non-zero with service diagnostics.
if TEST_PG_MODE=never-ready TEST_SGW_MODE=always-ready \
  WAIT_INTERVAL=0.05 PG_WAIT_ATTEMPTS=2 SGW_WAIT_ATTEMPTS=2 \
  bash "$WAIT_SCRIPT" pg sgw "$WORK/pg-socket" "$WORK/sgw-socket" >"$WORK/pg-fail.log" 2>&1; then
  echo "expected PostgreSQL readiness wait to fail" >&2
  exit 1
fi
grep -q "PostgreSQL + PGroonga is not ready" "$WORK/pg-fail.log"
grep -q "pg-log" "$WORK/pg-fail.log"

if TEST_PG_MODE=always-ready TEST_SGW_MODE=never-ready \
  WAIT_INTERVAL=0.05 PG_WAIT_ATTEMPTS=2 SGW_WAIT_ATTEMPTS=2 \
  bash "$WAIT_SCRIPT" pg sgw "$WORK/pg-socket" "$WORK/sgw-socket" >"$WORK/sgw-fail.log" 2>&1; then
  echo "expected VersityGW readiness wait to fail" >&2
  exit 1
fi
grep -q "VersityGW is not ready" "$WORK/sgw-fail.log"
grep -q "sgw-log" "$WORK/sgw-fail.log"

echo "OK: shared service wait handles transient and failing readiness"
