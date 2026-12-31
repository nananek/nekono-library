#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
for t in "$ROOT"/e2e/scripts/tests/test-*.sh; do
  echo "== $(basename "$t")"
  bash "$t"
done
