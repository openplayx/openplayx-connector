#!/usr/bin/env bash
# Build static release binaries (no cgo) with the pinned sing-box and frp
# modules from src/go.mod. Usage: scripts/build.sh [os/arch ...]
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root/src"
name="$(basename "$(go list -m)")"
version="${VERSION:-$(cat "$root/VERSION")}"
commit="${OPX_SOURCE_SHA:-$(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)}"
targets=("$@")
[ ${#targets[@]} -gt 0 ] || targets=(linux/amd64 linux/arm64)
mkdir -p "$root/dist"
# http2legacy: sing-box 1.12 needs the original x/net HTTP/2 transport on Go 1.27+.
for target in "${targets[@]}"; do
  os="${target%/*}" arch="${target#*/}"
  output="$root/dist/${name}-${os}-${arch}"
  [ "$os" = windows ] && output="${output}.exe"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -tags http2legacy -trimpath \
    -ldflags "-s -w -X main.version=${version} -X main.commit=${commit}" -o "$output" .
  echo "dist/${name}-${os}-${arch}"
done
(cd "$root/dist" && shasum -a 256 "${name}"-* > SHA256SUMS)
