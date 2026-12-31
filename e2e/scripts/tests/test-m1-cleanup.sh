#!/usr/bin/env bash
# Regression test for failure-safe cleanup in the M1 browser E2E.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
M1="$ROOT/e2e/tests/m1.spec.ts"

python3 - "$M1" <<'PY'
import re
import sys

path = sys.argv[1]
src = open(path, encoding="utf-8").read()

def require(ok: bool, message: str) -> None:
    if not ok:
        raise SystemExit("FAIL: " + message)

require("test.afterEach(" in src, "m1 must clean up in afterEach/finally on failure")
require("test.beforeEach(" in src, "m1 must reset cleanup state before each test")
require(re.search(r"const\s+deleteScanBook\s*=\s*await\s+page\.request\.delete\s*\(", src) is not None,
        "inline scan-book DELETE response must be captured")
require(re.search(r"expect\(\s*deleteScanBook\.status\(\)\s*\)\.toBe\(204\)", src) is not None,
        "inline scan-book DELETE must assert HTTP 204")
require(re.search(r"const\s+deleteResp\s*=\s*await\s+page\.request\.delete\s*\(", src) is not None,
        "afterEach must issue DELETE requests and inspect their responses")
require(re.search(r"expect\(\s*deleteResp\.status\(\).*?\)\.toBe\(204\)", src, re.S) is not None,
        "afterEach passkey DELETE must assert HTTP 204")
require(re.search(r"/api/v1/auth/passkeys/\$\{encodeURIComponent\(", src) is not None,
        "afterEach must delete registered passkeys through the API")
require("scanBookDeleted = true" in src and "pdfBookDeleted = true" in src and "passkeyCleared = true" in src,
        "cleanup must record successful inline deletions to stay idempotent")
require("scanBookId = await uploadBook(" in src and "pdfBookId = await uploadBook(" in src,
        "uploadBook must return tracked book ids for cleanup")
after_start = src.find("test.afterEach(")
after_end = src.find("test('login", after_start)
after_block = src[after_start:after_end]
require(re.search(r"request\.get\s*\([^\n]*/api/v1/books", after_block) is not None,
        "afterEach must reconcile books via GET /api/v1/books when uploadBook failed before returning its id")
require("M1_BOOK_TITLES.has(" in after_block and "M1_BOOK_TAGS.has(" in after_block,
        "afterEach reconciliation must be limited to m1-specific titles and tags")
require("uploadMayExist = true" in src,
        "uploadBook must mark that a server-side book may exist before starting upload")

print("OK: m1 cleanup is failure-safe, idempotent, checks DELETE statuses, and reconciles mid-upload failures")
PY
