#!/bin/sh
# Install or upgrade the Hostlier CLI from a verified GitHub Release archive.
set -eu

usage() {
  cat <<'EOF'
Install the Hostlier CLI on macOS or Linux.

Usage:
  install-cli.sh [options]

Options:
  --version TAG        Release tag to install (default: latest, e.g. v0.1.11)
  --install-dir DIR    Directory for the CLI binary and companion files
                       (default: $HOME/.local/share/hostlier)
  --bin-dir DIR        Directory for the hostlier symlink
                       (default: $HOME/.local/bin)
  --repo OWNER/REPO    GitHub repository (default: Hostlier/hostlier)
  -h, --help           Show this help message

Environment variables:
  HOSTLIER_VERSION, HOSTLIER_INSTALL_DIR, HOSTLIER_BIN_DIR, HOSTLIER_REPO
EOF
}

die() {
  printf 'install-cli: %s\n' "$*" >&2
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
  install_dir=${HOSTLIER_INSTALL_DIR:-${HOME:?HOME must be set}/.local/share/hostlier}
  bin_dir=${HOSTLIER_BIN_DIR:-$HOME/.local/bin}

  while [ "$#" -gt 0 ]; do
    case "$1" in
      --version)
        [ "$#" -ge 2 ] || die "--version requires a value"
        version=$2
        shift 2
        ;;
      --version=*)
        version=${1#*=}
        shift
        ;;
      --install-dir)
        [ "$#" -ge 2 ] || die "--install-dir requires a value"
        install_dir=$2
        shift 2
        ;;
      --install-dir=*)
        install_dir=${1#*=}
        shift
        ;;
      --bin-dir)
        [ "$#" -ge 2 ] || die "--bin-dir requires a value"
        bin_dir=$2
        shift 2
        ;;
      --bin-dir=*)
        bin_dir=${1#*=}
        shift
        ;;
      --repo)
        [ "$#" -ge 2 ] || die "--repo requires a value"
        repo=$2
        shift 2
        ;;
      --repo=*)
        repo=${1#*=}
        shift
        ;;
      -h|--help)
        usage
        exit 0
        ;;
      *)
        die "unknown option: $1 (run with --help for usage)"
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

  [ -n "$install_dir" ] && [ "$install_dir" != "/" ] || die "invalid install directory: $install_dir"
  [ -n "$bin_dir" ] && [ "$bin_dir" != "/" ] || die "invalid bin directory: $bin_dir"

  case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    MINGW*|MSYS*|CYGWIN*) die "on Windows, use install-cli.ps1 in PowerShell, or run this script inside WSL" ;;
    *) die "unsupported operating system: $(uname -s) (supported: macOS, Linux)" ;;
  esac

  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) die "unsupported architecture: $(uname -m) (supported: amd64, arm64)" ;;
  esac

  need_cmd curl
  need_cmd tar
  need_cmd awk

  archive="hostlier-cli-${os}-${arch}.tar.gz"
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

  printf 'Downloading %s (%s)...\n' "$archive" "$version"
  download_file "$base_url/$archive" "$tmp/$archive"
  download_file "$base_url/$archive.sha256" "$tmp/$archive.sha256"

  printf 'Verifying SHA-256 checksum...\n'
  (cd "$tmp" && verify_sha256 "$archive" "$archive.sha256")

  mkdir -p "$tmp/extract"
  verify_tar_archive "$tmp/$archive"
  tar -xzf "$tmp/$archive" -C "$tmp/extract"
  [ -f "$tmp/extract/hostlier" ] && [ ! -L "$tmp/extract/hostlier" ] || die "archive is missing the regular hostlier binary"
  chmod 0755 "$tmp/extract/hostlier"

  mkdir -p "$install_dir" "$bin_dir"
  # Replace managed CLI payload cleanly so upgrades never leave stale framework files.
  rm -rf "$install_dir/hostlier" "$install_dir/minion" "$install_dir/packages"
  mv "$tmp/extract/hostlier" "$install_dir/hostlier"
  if [ -d "$tmp/extract/minion" ] && [ ! -L "$tmp/extract/minion" ]; then
    mv "$tmp/extract/minion" "$install_dir/minion"
  fi
  if [ -d "$tmp/extract/packages" ] && [ ! -L "$tmp/extract/packages" ]; then
    mv "$tmp/extract/packages" "$install_dir/packages"
  fi

  ln -sf "$install_dir/hostlier" "$bin_dir/hostlier"

  printf 'Installed Hostlier CLI to %s (linked at %s/hostlier)\n' "$install_dir" "$bin_dir"
  case ":${PATH:-}:" in
    *":$bin_dir:"*) ;;
    *)
      printf '\nAdd %s to your PATH to run hostlier from any shell:\n' "$bin_dir"
      printf '  export PATH="%s:$PATH"\n' "$bin_dir"
      ;;
  esac
  printf '\nNext step:\n  hostlier connect https://hostlier.<your-domain> --name production\n'
}

main "$@"
