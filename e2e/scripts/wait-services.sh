#!/usr/bin/env bash
# Waits until PostgreSQL/PGroonga and VersityGW are fully ready.
# Implementation is shared with run-e2e.sh so CI integration tests and E2E
# shards cannot drift.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec bash "$SCRIPT_DIR/run-e2e.sh" --wait-services "$@"
