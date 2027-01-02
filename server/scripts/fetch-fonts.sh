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

PARENT="$(dirname "$OUT")"
mkdir -p "$PARENT"
TMP="$(mktemp -d "$PARENT/.fonts.XXXXXX")"
cleanup() {
  rm -rf "$TMP"
}
trap cleanup EXIT

curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notosansjp/NotoSansJP%5Bwght%5D.ttf" -o "$TMP/NotoSansJP.ttf"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notoserifjp/NotoSerifJP%5Bwght%5D.ttf" -o "$TMP/NotoSerifJP.ttf"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notosansjp/OFL.txt" -o "$TMP/OFL-NotoSansJP.txt"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notoserifjp/OFL.txt" -o "$TMP/OFL-NotoSerifJP.txt"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/mplusrounded1c/MPLUSRounded1c-Regular.ttf" -o "$TMP/MPLUSRounded1c-Regular.ttf"
curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/mplusrounded1c/MPLUSRounded1c-Bold.ttf" -o "$TMP/MPLUSRounded1c-Bold.ttf"
curl -fsSL --retry 3 --retry-delay 2 "${mplus_base}/OFL.txt" -o "$TMP/OFL-MPLUSRounded1c.txt"
printf '%s  %s\n' \
  'c2f3b4d463500a2ddcd3849cded1fceeb9fd6d1c32e6cbecd568453ba50fc68f' "$TMP/NotoSansJP.ttf" \
  '2fd527ba12b6a44ec30d796d633360da0aeba6c5d4af1304ce12bb4dc15a7dfc' "$TMP/NotoSerifJP.ttf" \
  '1c05c68c34f9708415aada51f17e1b0092d2cea709bf4a94cd38114f9e73d7d9' "$TMP/OFL-NotoSansJP.txt" \
  '5e0da210fb04058a8c0087985d2d456b931c2579811a49655721d3cf0c36b6d6' "$TMP/OFL-NotoSerifJP.txt" \
  'fd003ca21668b7f1ab5665accd1a785587b75e18b8edff65c663fa6facefd882' "$TMP/MPLUSRounded1c-Regular.ttf" \
  'c698330e24aadd0da80cab1f321eee9c052d41b66ef84e7e5379e81fb084a890' "$TMP/MPLUSRounded1c-Bold.ttf" \
  '04971e3fcee60b247395150d93b3616f6a0b092572332c96187b472976553abc' "$TMP/OFL-MPLUSRounded1c.txt" \
  | sha256sum -c -
test -s "$TMP/NotoSansJP.ttf"
test -s "$TMP/NotoSerifJP.ttf"
test -s "$TMP/MPLUSRounded1c-Regular.ttf"
test -s "$TMP/MPLUSRounded1c-Bold.ttf"

mkdir -p "$OUT"
for name in \
  NotoSansJP.ttf \
  NotoSerifJP.ttf \
  OFL-NotoSansJP.txt \
  OFL-NotoSerifJP.txt \
  MPLUSRounded1c-Regular.ttf \
  MPLUSRounded1c-Bold.ttf \
  OFL-MPLUSRounded1c.txt; do
  mv -f "$TMP/$name" "$OUT/$name"
done
