# Hostlier

Hostlier deploys containers to servers you control. A controller on the server
runs apps, routes traffic, and manages HTTPS; a CLI on your laptop validates,
plans, and deploys each change.

## Install Hostlier

### Install the CLI on macOS or Linux

Choose `darwin` for macOS or `linux` for Linux. Use `arm64` for Apple Silicon
or ARM64 Linux, and `amd64` for Intel Macs or x86-64 Linux.

Download the matching CLI artifact with an authenticated GitHub CLI, or
download and unzip it from a successful main-branch run. [Build Hostlier CLI](https://github.com/Hostlier/hostlier/actions/workflows/hostlier-cli.yml)

```sh
os=darwin
arch=arm64
artifact="hostlier-cli-$os-$arch"
run_id=$(gh run list --repo Hostlier/hostlier --workflow hostlier-cli.yml \
  --branch main --status success --limit 1 --json databaseId --jq '.[0].databaseId')
gh run download "$run_id" --repo Hostlier/hostlier --name "$artifact"
```

In the directory containing the downloaded archive and checksum, set `archive`
to the filename you downloaded. Keep the extracted companion directories
beside the binary.

```sh
archive=hostlier-cli-darwin-arm64.tar.gz
cli_dir="$HOME/.local/share/hostlier"
mkdir -p "$cli_dir" "$HOME/.local/bin"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum -c "$archive.sha256"
else
  shasum -a 256 -c "$archive.sha256"
fi &&
  tar -xzf "$archive" -C "$cli_dir" &&
  ln -s "$cli_dir/hostlier" "$HOME/.local/bin/hostlier" &&
  export PATH="$HOME/.local/bin:$PATH" &&
  hostlier --help
```

Add the PATH line to your shell startup file for future sessions. If the
artifact has expired, run `make cli-release` in a source checkout and use the
archive and checksum in `dist/releases/`. [Build guide](docs/guides/build.md)

### Install the controller on Ubuntu

Point your deployment domain, controller hostname, and app hostnames at the
server. Allow inbound TCP 80 and 443. On the server, choose `amd64` or `arm64`
and download the controller archive and checksum into a fresh directory.
[Controller releases](https://github.com/Hostlier/hostlier/releases/latest)

```sh
arch=amd64
archive="hostlier-controller-linux-$arch.tar.gz"
release=https://github.com/Hostlier/hostlier/releases/latest/download
curl -fLO "$release/$archive" &&
  curl -fLO "$release/$archive.sha256" &&
  sha256sum -c "$archive.sha256" &&
  tar -xzf "$archive"
```

Keep `collector-image/` beside the extracted binary. Replace
`apps.example.com` with your domain, then preview and apply the installation.
The installer starts `hostlier.service` and uses K3s for a new install.

```sh
sudo ./hostlier-controller init --domain apps.example.com --dry-run
sudo ./hostlier-controller init --domain apps.example.com
```

### Install the control plane on macOS

Use `arm64` for Apple Silicon or `amd64` for Intel. Run these commands in a
fresh directory as your logged-in user and replace `apps.example.com` with
your domain. The installer starts a per-user LaunchAgent. Enrolled Linux
workers run the workloads.

```sh
arch=arm64
binary="hostlier-controller-darwin-$arch"
release=https://github.com/Hostlier/hostlier/releases/latest/download
curl -fLO "$release/$binary" &&
  curl -fLO "$release/$binary.sha256" &&
  shasum -a 256 -c "$binary.sha256" &&
  chmod +x "$binary" &&
  "./$binary" init --domain apps.example.com --dry-run
```

Apply after reviewing the preview.

```sh
"./$binary" init --domain apps.example.com
```

See the setup guides for remote workers or for running a dedicated memory
controller. [macOS control plane](docs/guides/install.md#install-the-control-plane-on-macos) · [Memory controller](docs/guides/memory.md)

## Deploy your first app

1. Connect the CLI from your laptop:

   ```sh
   hostlier connect https://hostlier.apps.example.com --name production
   ```

2. Save this file as `.hostlier` in your app directory:

   ```yaml
   version: 2
   name: hello
   source:
     image: nginx:1.28-alpine
   endpoint:
     exposure: public
     port: 80
     route: https://hello.apps.example.com
   ```

3. Validate, review, and deploy:

   ```sh
   hostlier app validate
   hostlier app plan
   hostlier app deploy
   hostlier app status hello
   ```

Hostlier resolves the image during planning, asks for deployment approval, and
serves the app over HTTPS. Publish a new image and run `hostlier app deploy` again
to update it.

The CLI and Cloud SDKs use gRPC through the saved controller address. When
upgrading, update the controller and its managed proxy before the CLI, then
reinstall Cloud SDKs and rebuild backend projects. Custom proxies must forward
the [controller gRPC route](STREAMING.md) over HTTP/2.

## Guides

- [Server SSH and automatic unprivileged access](docs/guides/server-ssh.md)
- [Controller updates and migration previews](docs/controller-maintenance.md)
- [Docker to k3s migration, backups and rollback](docs/runtime-migration.md)

- [Install and connect](docs/guides/install.md)
- [Deploy and update apps](docs/guides/deploy.md)
- [Private images](docs/guides/private-images.md)
- [Databases and storage](docs/guides/databases.md)
- [Memory controllers and native shared storage](docs/guides/memory.md)
- [Minion apps](docs/guides/minion.md)
- [All guides](GUIDE.md)

To build Hostlier from source or contribute, see the [build guide](docs/guides/build.md)
and [validation notes](VALIDATION.md).

See [application grouping and swarm permissions](docs/guides/swarms.md) for the K3s-only grouping CLI.
