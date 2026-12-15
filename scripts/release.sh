#!/bin/sh
# Produce self-contained Linux controller releases with architecture-matched collector OCI assets.
set -eu
cd "$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)"
export GOTOOLCHAIN=go1.27.3
build_version=${HOSTLIER_BUILD_VERSION:-}
if [ -z "$build_version" ]; then
  if [ "${GITHUB_REF_TYPE:-}" = "tag" ] && [ -n "${GITHUB_REF_NAME:-}" ]; then
    build_version=$GITHUB_REF_NAME
  else
    build_version=$(git describe --tags --exact-match 2>/dev/null || git rev-parse --short=12 HEAD 2>/dev/null || echo dev)
  fi
fi
build_commit=${GITHUB_SHA:-$(git rev-parse HEAD 2>/dev/null || true)}
build_date=${HOSTLIER_BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
ctrl_ldflags="-s -w -X hostlier/internal/buildinfo.Version=$build_version -X hostlier/internal/buildinfo.Commit=$build_commit -X hostlier/internal/buildinfo.Date=$build_date"
mkdir -p dist/releases
for architecture in arm64 amd64; do
  ./collector/package-image.sh "$architecture"
  release="dist/releases/hostlier-controller-linux-$architecture"
  # A fresh directory prevents accidentally packaging files from an older release.
  staging=$(mktemp -d "dist/releases/.hostlier-$architecture-XXXXXX")
  trap 'rm -rf "$staging"' EXIT HUP INT TERM
  CGO_ENABLED=0 GOOS=linux GOARCH="$architecture" go build -mod=readonly -trimpath -ldflags="$ctrl_ldflags" -o "$staging/hostlier-controller" ./cmd/hostlier-controller
  cp -R "collector/dist/collector-image-linux-$architecture" "$staging/collector-image"
  # The archive's two top-level entries work with automatic sibling-image discovery.
  COPYFILE_DISABLE=1 tar -czf "$release.tar.gz.tmp" -C "$staging" hostlier-controller collector-image
  mv "$release.tar.gz.tmp" "$release.tar.gz"
  rm -rf "$staging"
  trap - EXIT HUP INT TERM
  if command -v sha256sum >/dev/null 2>&1; then
    (cd dist/releases && sha256sum "hostlier-controller-linux-$architecture.tar.gz" > "hostlier-controller-linux-$architecture.tar.gz.sha256")
  else
    (cd dist/releases && shasum -a 256 "hostlier-controller-linux-$architecture.tar.gz" > "hostlier-controller-linux-$architecture.tar.gz.sha256")
  fi
  printf 'Created %s.tar.gz\n' "$release"
done
