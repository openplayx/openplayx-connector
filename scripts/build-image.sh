#!/usr/bin/env bash
# Build the container image for this machine, or publish every architecture.
# Usage: scripts/build-image.sh [--push]     (IMAGE overrides the name)
# LATEST=false publishes the version tag only. Releases run this through
# .github/workflows/image.yml.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
version="${VERSION:-$(cat "$root/VERSION")}"
image="${IMAGE:-ghcr.io/openplayx/openplayx-connector}"
platforms=linux/amd64,linux/arm64,linux/arm/v7,linux/arm/v6,linux/386,linux/riscv64
arguments=(--build-arg "VERSION=$version"
  --build-arg "COMMIT=$(git -C "$root" rev-parse HEAD)"
  --label "org.opencontainers.image.version=$version"
  --label "org.opencontainers.image.source=https://github.com/openplayx/openplayx-connector"
  --label "org.opencontainers.image.licenses=GPL-3.0-or-later"
  --label "org.opencontainers.image.revision=$(git -C "$root" rev-parse HEAD)")
case "${1:-}" in
  "") docker buildx build "${arguments[@]}" --load -t "$image:$version" "$root" ;;
  --push)
    [ -z "$(git -C "$root" status --porcelain)" ] || { echo "refusing to publish uncommitted changes" >&2; exit 1; }
    tags=(-t "$image:$version")
    [ "${LATEST:-true}" != true ] || tags+=(-t "$image:latest")
    docker buildx build "${arguments[@]}" --platform "$platforms" --push "${tags[@]}" "$root" ;;
  *) echo "usage: $0 [--push]" >&2; exit 2 ;;
esac
