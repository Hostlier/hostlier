#!/bin/sh
# Build one or both Linux collector architectures, then atomically publish controller-served OCI assets.
set -eu
cd "$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)"
# The released collector must trust exactly the reviewed roots on every build host.
expected_ca='5961c0a3c65459931c023e0075c09733f09aea4ca439cb85bc4a08bb4f3f568b'
# Support both Linux release runners and macOS developers without Docker Hub access.
if command -v sha256sum >/dev/null 2>&1; then
  actual_ca=$(sha256sum lock/ca-certificates.crt)
else
  # macOS includes shasum for the same SHA-256 calculation.
  actual_ca=$(shasum -a 256 lock/ca-certificates.crt)
fi
# Reject an altered bundle before building either architecture or replacing any output.
if [ "${actual_ca%% *}" != "$expected_ca" ]; then
  printf '%s\n' 'Pinned collector certificate bundle checksum mismatch' >&2
  exit 1
fi
arch=${1:-all}
case "$arch" in
  amd64)
    ./build.sh amd64
    target_dir="collector/dist/collector-image-linux-amd64"
    ;;
  arm64)
    ./build.sh arm64
    target_dir="collector/dist/collector-image-linux-arm64"
    ;;
  all)
    ./build.sh arm64
    ./build.sh amd64
    target_dir="collector/dist/collector-image"
    ;;
  *)
    printf '%s\n' 'Usage: package-image.sh [amd64|arm64|all]' >&2
    exit 2
    ;;
esac
cd ..
unset GOOS GOARCH GOARM GOARM64 GOAMD64 CGO_ENABLED GOFLAGS
export GOWORK=off
staging=$(mktemp -d collector/dist/.collector-image.XXXXXX)
cleanup() {
  # Restore the previous valid release if publication failed after moving it aside.
  if [ -d "$staging/previous" ] && [ ! -e "$target_dir" ]; then
    mv "$staging/previous" "$target_dir"
  fi
  rm -rf "$staging"
}
trap cleanup EXIT HUP INT TERM
GOTOOLCHAIN=go1.27.3 go run ./collector/package-image.go \
  --arch "$arch" --ca collector/lock/ca-certificates.crt --output "$staging/image"
if [ -L "$target_dir" ]; then
  printf '%s\n' 'Refusing to replace a symlinked release image directory' >&2
  exit 1
fi
if [ -e "$target_dir" ]; then
  mv "$target_dir" "$staging/previous"
fi
mv "$staging/image" "$target_dir"
