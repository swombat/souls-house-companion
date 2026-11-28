#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${VERSION:-0.1.0-dev}"
OUT_DIR="${OUT_DIR:-$ROOT/dist/windows}"
ARCHES="${ARCHES:-amd64 arm64}"

mkdir -p "$OUT_DIR"

cleanup() {
  rm -f "$ROOT"/cmd/winapp/rsrc_windows_*.syso \
        "$ROOT"/cmd/winsetup/rsrc_windows_*.syso \
        "$ROOT"/cmd/winsetup/payload/souls-house-companion*.exe
}
trap cleanup EXIT

for arch in $ARCHES; do
  echo "=== Building Windows ($arch) version $VERSION ==="
  mkdir -p "$ROOT/cmd/winsetup/payload"

  go run "$ROOT/cmd/winrsrc" \
    -arch "$arch" \
    -app "souls.house.companion" \
    -desc "souls.house companion" \
    -out "$ROOT/cmd/winapp/rsrc_windows_${arch}.syso"

  go run "$ROOT/cmd/winrsrc" \
    -arch "$arch" \
    -app "souls.house.companion.setup" \
    -desc "souls.house companion installer" \
    -out "$ROOT/cmd/winsetup/rsrc_windows_${arch}.syso"

  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build \
    -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o "$ROOT/cmd/winsetup/payload/souls-house-companion.exe" \
    "$ROOT/cmd/companion"

  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build \
    -trimpath \
    -ldflags "-s -w -H=windowsgui -X main.version=${VERSION}" \
    -o "$ROOT/cmd/winsetup/payload/souls-house-companion-app.exe" \
    "$ROOT/cmd/winapp"

  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build \
    -trimpath \
    -tags winsetup_embed \
    -ldflags "-s -w -H=windowsgui -X main.version=${VERSION}" \
    -o "$OUT_DIR/souls-house-companion-setup-windows-${arch}.exe" \
    "$ROOT/cmd/winsetup"

  cp "$ROOT/cmd/winsetup/payload/souls-house-companion.exe" \
     "$OUT_DIR/souls-house-companion-windows-${arch}.exe"
  cp "$ROOT/cmd/winsetup/payload/souls-house-companion-app.exe" \
     "$OUT_DIR/souls-house-companion-app-windows-${arch}.exe"

  rm -f "$ROOT/cmd/winapp/rsrc_windows_${arch}.syso" \
        "$ROOT/cmd/winsetup/rsrc_windows_${arch}.syso" \
        "$ROOT/cmd/winsetup/payload/souls-house-companion.exe" \
        "$ROOT/cmd/winsetup/payload/souls-house-companion-app.exe"
done

(cd "$OUT_DIR" && sha256sum *.exe > SHA256SUMS.txt)
ls -lh "$OUT_DIR"
