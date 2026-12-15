#!/bin/sh
# Download, verify, and initialize the Hostlier controller from a GitHub Release.
set -eu

usage() {
  cat <<'EOF'
Install or upgrade the Hostlier controller on a systemd Linux server or macOS.

Usage:
  install-controller.sh [script options] [-- <hostlier-controller init flags>]

Examples:
  # Linux server (preview first, then apply):
  curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-controller.sh \
    | sudo sh -s -- --domain apps.example.com --dry-run
  curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-controller.sh \
    | sudo sh -s -- --domain apps.example.com

  # macOS control plane (run without sudo):
  curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-controller.sh \
    | sh -s -- --domain apps.example.com

Script options:
  --version TAG        Release tag to install (default: latest, e.g. v0.1.11)
  --repo OWNER/REPO    GitHub repository (default: Hostlier/hostlier)
  --download-only      Download and verify the release without running init
  --dir DIR            Destination directory for --download-only
                       (default: ./hostlier-controller-release)
  -h, --help           Show this help message

All other flags (such as --domain, --dry-run, --yes, --proxy, --runtime,
--controller-hostname, --tls-cert, --tls-key) are passed to
`hostlier-controller init`.

Environment variables:
  HOSTLIER_VERSION, HOSTLIER_REPO
EOF
}

die() {
  printf 'install-controller: %s\n' "$*" >&2
  exit 1
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

verify_sha256() {
  _h_file=$1
  _h_checksum=$2
  _h_expected_name=$(awk 'NR == 1 { print $2 }' "$_h_checksum")
  [ "$_h_expected_name" = "$_h_file" ] || die "checksum file does not match $_h_file"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c "$_h_checksum"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 -c "$_h_checksum"
  else
    die "required command not found: sha256sum or shasum"
  fi
}

verify_tar_archive() {
  _h_tar=$1
  tar -tzf "$_h_tar" | while IFS= read -r _h_entry; do
    case "$_h_entry" in
      /*|..|../*|*/..|*/../*|*\\*) die "unsafe archive path: $_h_entry" ;;
    esac
  done
  tar -tvzf "$_h_tar" | while IFS= read -r _h_line; do
    case "$_h_line" in
      -*|d*) ;;
      *) die "unsupported archive entry type (links and special files are rejected)" ;;
    esac
  done
}

validate_repo() {
  _h_repo=$1
  case "$_h_repo" in
    */*)
      case "$_h_repo" in
        */*/*|*[!A-Za-z0-9._/-]*) die "invalid repository: $_h_repo" ;;
      esac
      _h_owner=${_h_repo%/*}
      _h_name=${_h_repo#*/}
      case "$_h_owner" in
        ""|.|..|*..*) die "invalid repository owner: $_h_repo" ;;
      esac
      case "$_h_name" in
        ""|.|..|*..*) die "invalid repository name: $_h_repo" ;;
      esac
      ;;
    *) die "invalid repository: $_h_repo" ;;
  esac
}

validate_base_url() {
  _h_url=$1
  case "$_h_url" in
    https://*)
      return 0
      ;;
    http://127.0.0.1:*|http://127.0.0.1/*|http://localhost:*|http://localhost/*)
      [ "${HOSTLIER_ALLOW_INSECURE_TEST_URL:-0}" = "1" ] || die "release base URL must use https:// (set HOSTLIER_ALLOW_INSECURE_TEST_URL=1 for local testing)"
      return 0
      ;;
    *)
      die "release base URL must use https://: $_h_url"
      ;;
  esac
}

download_file() {
  _h_dl_url=$1
  _h_dl_dest=$2
  case "$_h_dl_url" in
    https://*)
      curl --proto '=https' --tlsv1.2 -fsSL "$_h_dl_url" -o "$_h_dl_dest" || die "failed to download $_h_dl_url"
      ;;
    *)
      curl --proto '=http,https' -fsSL "$_h_dl_url" -o "$_h_dl_dest" || die "failed to download $_h_dl_url"
      ;;
  esac
}

main() {
  repo=${HOSTLIER_REPO:-Hostlier/hostlier}
  version=${HOSTLIER_VERSION:-latest}
  download_only=0
  dest_dir=./hostlier-controller-release
  non_interactive=0

  # Separate script options from flags forwarded to `hostlier-controller init` while preserving quoting.
  count=$#
  i=0
  while [ "$i" -lt "$count" ]; do
    arg=$1
    shift
    i=$((i + 1))
    case "$arg" in
      --version)
        [ "$i" -lt "$count" ] || die "--version requires a value"
        version=$1
        shift
        i=$((i + 1))
        ;;
      --version=*)
        version=${arg#*=}
        ;;
      --repo)
        [ "$i" -lt "$count" ] || die "--repo requires a value"
        repo=$1
        shift
        i=$((i + 1))
        ;;
      --repo=*)
        repo=${arg#*=}
        ;;
      --download-only)
        download_only=1
        ;;
      --dir)
        [ "$i" -lt "$count" ] || die "--dir requires a value"
        dest_dir=$1
        shift
        i=$((i + 1))
        ;;
      --dir=*)
        dest_dir=${arg#*=}
        ;;
      -h|--help)
        usage
        exit 0
        ;;
      --)
        while [ "$i" -lt "$count" ]; do
          case "$1" in
            --dry-run|--yes) non_interactive=1 ;;
          esac
          set -- "$@" "$1"
          shift
          i=$((i + 1))
        done
        break
        ;;
      *)
        case "$arg" in
          --dry-run|--yes) non_interactive=1 ;;
        esac
        set -- "$@" "$arg"
        ;;
    esac
  done

  validate_repo "$repo"

  if [ "$version" != "latest" ]; then
    case "$version" in
      v[0-9]*)
        case "$version" in
          *..*|*[!A-Za-z0-9._-]*) die "invalid release version: $version" ;;
        esac
        ;;
      *) die "release version must be 'latest' or a tag like v0.1.11" ;;
    esac
  fi

  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) die "unsupported operating system: $(uname -s) (supported: Linux, macOS)" ;;
  esac

  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) die "unsupported architecture: $(uname -m) (supported: amd64, arm64)" ;;
  esac

  if [ "$download_only" -eq 0 ]; then
    if [ "$os" = "darwin" ] && [ "$(id -u)" -eq 0 ]; then
      die "on macOS, run install-controller.sh as your logged-in user (without sudo)"
    fi
    if [ "$#" -eq 0 ]; then
      if [ "$os" = "linux" ] && [ ! -f /var/lib/hostlier/installation.json ]; then
        die "pass --domain YOUR_DOMAIN for a new installation (or run with --help)"
      fi
      if [ "$os" = "darwin" ] && [ ! -f "${HOME:-}/.hostlier/control-plane/config.yaml" ]; then
        die "pass --domain YOUR_DOMAIN for a new macOS control plane (or run with --help)"
      fi
    fi
  fi

  need_cmd curl
  need_cmd awk
  if [ "$os" = "linux" ]; then
    need_cmd tar
  fi

  if [ -n "${HOSTLIER_RELEASE_BASE_URL:-}" ]; then
    base_url=${HOSTLIER_RELEASE_BASE_URL%/}
  elif [ "$version" = "latest" ]; then
    base_url="https://github.com/${repo}/releases/latest/download"
  else
    base_url="https://github.com/${repo}/releases/download/${version}"
  fi
  validate_base_url "$base_url"

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT HUP INT TERM

  if [ "$os" = "linux" ]; then
    asset="hostlier-controller-linux-${arch}.tar.gz"
  else
    asset="hostlier-controller-darwin-${arch}"
  fi

  printf 'Downloading %s (%s)...\n' "$asset" "$version"
  download_file "$base_url/$asset" "$tmp/$asset"
  download_file "$base_url/$asset.sha256" "$tmp/$asset.sha256"

  printf 'Verifying SHA-256 checksum...\n'
  (cd "$tmp" && verify_sha256 "$asset" "$asset.sha256")

  mkdir -p "$tmp/bundle"
  if [ "$os" = "linux" ]; then
    verify_tar_archive "$tmp/$asset"
    tar -xzf "$tmp/$asset" -C "$tmp/bundle"
    [ -f "$tmp/bundle/hostlier-controller" ] && [ ! -L "$tmp/bundle/hostlier-controller" ] || die "archive is missing regular hostlier-controller binary"
    [ -d "$tmp/bundle/collector-image" ] && [ ! -L "$tmp/bundle/collector-image" ] || die "archive is missing collector-image/"
    chmod 0755 "$tmp/bundle/hostlier-controller"
    controller_bin="$tmp/bundle/hostlier-controller"
  else
    mv "$tmp/$asset" "$tmp/bundle/hostlier-controller"
    [ -f "$tmp/bundle/hostlier-controller" ] && [ ! -L "$tmp/bundle/hostlier-controller" ] || die "downloaded controller binary is invalid"
    chmod 0755 "$tmp/bundle/hostlier-controller"
    controller_bin="$tmp/bundle/hostlier-controller"
  fi

  if [ "$download_only" -eq 1 ]; then
    [ -n "$dest_dir" ] && [ "$dest_dir" != "/" ] || die "invalid destination directory: $dest_dir"
    mkdir -p "$dest_dir"
    rm -rf "$dest_dir/hostlier-controller" "$dest_dir/collector-image"
    mv "$tmp/bundle/hostlier-controller" "$dest_dir/hostlier-controller"
    if [ -d "$tmp/bundle/collector-image" ]; then
      mv "$tmp/bundle/collector-image" "$dest_dir/collector-image"
    fi
    printf 'Downloaded verified controller release to %s\n' "$dest_dir"
    if [ "$os" = "linux" ]; then
      printf 'Run: sudo %s/hostlier-controller init --domain apps.example.com --dry-run\n' "$dest_dir"
    else
      printf 'Run: %s/hostlier-controller init --domain apps.example.com --dry-run\n' "$dest_dir"
    fi
    exit 0
  fi

  if [ "$os" = "linux" ] && [ "$(id -u)" -ne 0 ]; then
    command -v sudo >/dev/null 2>&1 || die "installing on Linux requires root privileges; re-run with sudo"
    if [ ! -t 0 ] && [ "$non_interactive" -eq 0 ] && ( : < /dev/tty ) 2>/dev/null; then
      sudo "$controller_bin" init "$@" < /dev/tty
    else
      sudo "$controller_bin" init "$@"
    fi
  else
    if [ ! -t 0 ] && [ "$non_interactive" -eq 0 ] && ( : < /dev/tty ) 2>/dev/null; then
      "$controller_bin" init "$@" < /dev/tty
    else
      "$controller_bin" init "$@"
    fi
  fi
}

main "$@"
