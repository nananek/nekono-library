#!/usr/bin/env bash
# Fetches the fixed-commit web/export fonts into internal/web/static/fonts.
# Docker builds do the same in server/Dockerfile; CI and local tests use this
# script so the fonts are embedded for annotated PDF rendering tests.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="$ROOT/internal/web/static/fonts"
GOOGLE_FONTS_COMMIT="${GOOGLE_FONTS_COMMIT:-d50d12f162efc7bde4ce60f64b03949c56c9f317}"
MPLUS_FONTS_COMMIT="${MPLUS_FONTS_COMMIT:-eb604901d6f04b6f7f2a84b0378c58df84a9dba6}"
base="https://raw.githubusercontent.com/google/fonts/${GOOGLE_FONTS_COMMIT}"
mplus_base="https://raw.githubusercontent.com/coz-m/MPLUS_FONTS/${MPLUS_FONTS_COMMIT}"

mkdir -p "$OUT"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notosansjp/NotoSansJP%5Bwght%5D.ttf" -o "$OUT/NotoSansJP.ttf"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notoserifjp/NotoSerifJP%5Bwght%5D.ttf" -o "$OUT/NotoSerifJP.ttf"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notosansjp/OFL.txt" -o "$OUT/OFL-NotoSansJP.txt"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notoserifjp/OFL.txt" -o "$OUT/OFL-NotoSerifJP.txt"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/mplusrounded1c/MPLUSRounded1c-Regular.ttf" -o "$OUT/MPLUSRounded1c-Regular.ttf"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/mplusrounded1c/MPLUSRounded1c-Bold.ttf" -o "$OUT/MPLUSRounded1c-Bold.ttf"
curl -fsSL --retry 3 --retry-delay 2 "${mplus_base}/OFL.txt" -o "$OUT/OFL-MPLUSRounded1c.txt"
test -s "$OUT/NotoSansJP.ttf"
test -s "$OUT/NotoSerifJP.ttf"
test -s "$OUT/MPLUSRounded1c-Regular.ttf"
test -s "$OUT/MPLUSRounded1c-Bold.ttf"
