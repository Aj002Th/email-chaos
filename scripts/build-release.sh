#!/usr/bin/env bash
set -euo pipefail

VERSION="${1:-}"
if [[ -z "$VERSION" ]]; then
  echo "usage: $0 <version>  (e.g. v0.0.1)" >&2
  exit 2
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST="${DIST:-$ROOT/dist}"
TARGETS=(
  "linux/amd64"
  "linux/arm64"
  "darwin/amd64"
  "darwin/arm64"
  "windows/amd64"
)

rm -rf "$DIST"
mkdir -p "$DIST"

for target in "${TARGETS[@]}"; do
  os="${target%/*}"
  arch="${target#*/}"
  name="mail-chaos_${VERSION}_${os}_${arch}"
  stage="$(mktemp -d)"
  trap 'rm -rf "$stage"' EXIT

  bin="mail-chaos"
  ext=""
  if [[ "$os" == "windows" ]]; then
    bin="mail-chaos.exe"
    ext=".exe"
  fi

  echo "building ${os}/${arch}..."
  (cd "$ROOT" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build \
    -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o "$stage/$bin" .)

  cp "$ROOT/README.md" "$ROOT/config.example.yaml" "$ROOT/LICENSE" "$stage/"
  mkdir -p "$stage/docs"
  cp "$ROOT"/docs/*.md "$stage/docs/"

  if [[ "$os" == "windows" ]]; then
    (cd "$stage" && zip -qr "$DIST/${name}.zip" .)
  else
    tar -C "$stage" -czf "$DIST/${name}.tar.gz" .
  fi
  rm -rf "$stage"
  trap - EXIT
done

(
  cd "$DIST"
  sha256sum mail-chaos_*.tar.gz mail-chaos_*.zip > checksums.txt
)

echo "release archives written to $DIST"
ls -lh "$DIST"
