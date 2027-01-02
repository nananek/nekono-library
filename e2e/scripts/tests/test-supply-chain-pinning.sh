#!/usr/bin/env bash
# Regression test for pinned CI actions, external images, and font checksums.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"

python3 - "$ROOT" <<'PY'
import re
import sys
from pathlib import Path

root = Path(sys.argv[1])
ci_path = root / ".github/workflows/ci.yml"
ci = ci_path.read_text(encoding="utf-8")

def require(ok: bool, message: str) -> None:
    if not ok:
        raise SystemExit("FAIL: " + message)

actions = {
    "actions/checkout": ("v4", "11d5960a326750d5838078e36cf38b85af677262"),
    "actions/setup-go": ("v5", "40f1582b2485089dde7abd97c1529aa768e1baff"),
    "actions/setup-node": ("v4", "49933ea5288caeca8642d1e84afbd3f7d6820020"),
    "actions/cache": ("v4", "0057852bfaa89a56745cba8c7296529d2fc39830"),
    "actions/upload-artifact": ("v4", "ea165f8d65b6e75b540449e92b4886f43607fa02"),
    "docker/setup-buildx-action": ("v3", "8d2750c68a42422c14e847fe6c8ac0403b4cbd6f"),
    "docker/login-action": ("v3", "c94ce9fb468520275223c153574b00df6fe4bcc9"),
    "docker/metadata-action": ("v5", "c299e40c65443455700f0fdfc63efafe5b349051"),
    "docker/build-push-action": ("v6", "10e90e3645ae34f1e60eeb005ba3a3d33f178e8"),
}
uses = re.findall(r"^\s*-?\s*uses:\s*(\S+)(.*)$", ci, re.M)
require(bool(uses), "ci.yml must contain uses:")
for ref, rest in uses:
    require("@" in ref, f"unpinned action reference: {ref}")
    name, version = ref.rsplit("@", 1)
    require(name in actions, f"unexpected action reference: {name}")
    tag, sha = actions[name]
    require(version == sha, f"action SHA mismatch for {name}: {version}")
    require(re.search(rf"#\s*{re.escape(tag)}\b", rest) is not None,
            f"action comment must record tag {tag}: {ref}{rest}")

images = {
    "golang:1.26-bookworm": "d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0",
    "gcr.io/distroless/cc-debian12:latest": "e5d81ddde149641e2a9ba55be4545bc125c67de07508b03ba4c22e6eb0ded5aa",
    "groonga/pgroonga:4.1.1-debian-17": "a9969fe0aba14ebbbab66e2d1e8acd1a7d6a1314e28785646cf0bf3acd80aae4",
    "versity/versitygw:v1.12.0": "6c597c8e9f7aa4ea25ebc1c414349949d1b385a08eac84705e1ec2a876bb8158",
    "tailscale/tailscale:v1.106.6": "b6f00ab1c0a8423591e587847c58ac21f64c043fc644a161a7f85791dbd94f45",
    "caddy:2.10-alpine": "4c6e91c6ed0e2fa03efd5b44747b625fec79bc9cd06ac5235a779726618e530d",
}
files = [
    root / ".github/workflows/ci.yml",
    root / "server/Dockerfile",
    root / "deploy/docker-compose.yml",
    root / "e2e/scripts/run-e2e.sh",
]
for path in files:
    text = path.read_text(encoding="utf-8")
    require("ghcr.io/versity/versitygw" not in text,
            f"{path}: VersityGW must use the Docker Hub image")
    for image, digest in images.items():
        pattern = re.escape(image) + r"(?!@sha256:[0-9a-f]{64})"
        match = re.search(pattern, text)
        if match is None:
            continue
        # A tag-only occurrence is allowed only when it is just the documented tag
        # prefix of a correctly digest-pinned reference.
        tail = text[match.end():]
        require(tail.startswith("@sha256:" + digest), f"{path}: unpinned or wrong digest: {image}")

for path in files:
    text = path.read_text(encoding="utf-8")
    for image, digest in images.items():
        for match in re.finditer(re.escape(image) + r"(?=@sha256:([0-9a-f]{64}))", text):
            require(match.group(1) == digest,
                    f"{path}: wrong digest for {image}: {match.group(1)}")

# Required external images must actually be referenced where expected.
require(f"golang:1.26-bookworm@sha256:{images['golang:1.26-bookworm']}" in (root / "server/Dockerfile").read_text(),
        "Dockerfile build image is not digest-pinned")
compose = (root / "deploy/docker-compose.yml").read_text()
for image in ("tailscale/tailscale:v1.106.6", "caddy:2.10-alpine",
              "groonga/pgroonga:4.1.1-debian-17", "versity/versitygw:v1.12.0"):
    ref = f"{image}@sha256:{images[image]}"
    require(ref in compose, f"compose is missing pinned image: {ref}")
require("image: ghcr.io/nananek/nekono-library:latest" in compose,
        "self-built app image must stay on its existing tag")
e2e = (root / "e2e/scripts/run-e2e.sh").read_text()
for image in ("groonga/pgroonga:4.1.1-debian-17", "versity/versitygw:v1.12.0"):
    ref = f"{image}@sha256:{images[image]}"
    require(ref in e2e, f"run-e2e.sh default is missing pinned image: {ref}")

font_hashes = {
    "NotoSansJP.ttf": "c2f3b4d463500a2ddcd3849cded1fceeb9fd6d1c32e6cbecd568453ba50fc68f",
    "NotoSerifJP.ttf": "2fd527ba12b6a44ec30d796d633360da0aeba6c5d4af1304ce12bb4dc15a7dfc",
    "OFL-NotoSansJP.txt": "1c05c68c34f9708415aada51f17e1b0092d2cea709bf4a94cd38114f9e73d7d9",
    "OFL-NotoSerifJP.txt": "5e0da210fb04058a8c0087985d2d456b931c2579811a49655721d3cf0c36b6d6",
    "MPLUSRounded1c-Regular.ttf": "fd003ca21668b7f1ab5665accd1a785587b75e18b8edff65c663fa6facefd882",
    "MPLUSRounded1c-Bold.ttf": "c698330e24aadd0da80cab1f321eee9c052d41b66ef84e7e5379e81fb084a890",
    "OFL-MPLUSRounded1c.txt": "04971e3fcee60b247395150d93b3616f6a0b092572332c96187b472976553abc",
}
for path in (root / "server/Dockerfile", root / "server/scripts/fetch-fonts.sh"):
    text = path.read_text(encoding="utf-8")
    for name, digest in font_hashes.items():
        require(re.search(rf"{digest}[^\n]*{re.escape(name)}", text) is not None,
                f"{path}: missing SHA-256 verification for {name}: {digest}")
PY

# fetch-fonts.sh must abort with a non-zero status when a downloaded file does not
# match its expected checksum.
WORK="$(mktemp -d "${TMPDIR:-/tmp}/pinning-test.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/bin" "$WORK/server/scripts"
cp "$ROOT/server/scripts/fetch-fonts.sh" "$WORK/server/scripts/fetch-fonts.sh"
cat >"$WORK/bin/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    out="$2"
    shift 2
  else
    shift
  fi
done
printf 'tampered-font-data\n' >"$out"
EOF
chmod +x "$WORK/bin/curl"

if PATH="$WORK/bin:$PATH" bash "$WORK/server/scripts/fetch-fonts.sh" >"$WORK/out.log" 2>&1; then
  echo "expected fetch-fonts.sh to fail on checksum mismatch" >&2
  exit 1
fi
grep -q "FAILED" "$WORK/out.log"

echo "OK: CI actions, external images, and font checksums are pinned"
