# Build and test Hostlier

Build the `hostlier` CLI and the `hostlier-controller` server executable from source, run the test and quality gates, and produce release archives. Use this guide if you contribute to Hostlier, need a build for an unreleased commit, or author packages against this checkout. Most users install released binaries instead ([install](install.md)).

## Before you start

- Go 1.27.3 or newer (from `go.mod`).
- Node.js only if you change the dashboard UI (`make ui-build`) or develop Minion apps (Node.js 24+). Ordinary Go builds use the checked-in UI assets.
- Linux servers: any supported systemd Linux server (see [server requirements](install.md#server-requirements)). The CLI also builds and runs on macOS.

## Quick start

```sh
cd hostlier
make build
./dist/hostlier help
./dist/hostlier-controller help
make check
```

## How it works

- **Two executables.** `dist/hostlier` is the CLI and local dashboard. `dist/hostlier-controller` installs the server, runs the daemon, runs fleet agents and does offline recovery. The CLI doesn't link controller, runtime, state-store or S3 code; the controller doesn't link the CLI, dashboard or skills. CLI aliases such as `hostlier controller backup` start the sibling `hostlier-controller`. `scripts/check-binary-boundaries.sh` enforces this in CI.
- **Static builds.** All targets build with `CGO_ENABLED=0`, `-trimpath` and stripped symbols.
- **Release archives.** Controller archives contain `hostlier-controller` plus `collector-image/` (the telemetry collector image the installer stages). CLI archives contain `hostlier` plus `minion/`, the Minion framework package; keep it beside the binary (a symlink to the binary is fine).

## Properties

### Make targets

| Target | Output / effect |
| --- | --- |
| `build` | `cli` + `controller` |
| `cli` | `dist/hostlier` and `dist/packages/minion` |
| `controller` | `dist/hostlier-controller` |
| `linux` | `dist/hostlier-linux-{amd64,arm64}` and `dist/hostlier-controller-linux-{amd64,arm64}` |
| `test` / `test-race` | `go test ./...` / with `-race` |
| `quality` | Cyclomatic complexity ≤ 10 for every Go function and closure (tests included) and required comments |
| `check` | `quality`, `go vet ./...`, race tests |
| `packages` / `packages-linux` | Bundled package binaries (`postgres`, `redis`, `neo4j`, `aiven`, `railway`, `package`) |
| `release` | Linux amd64/arm64 controller archives under `dist/releases/` (`scripts/release.sh`) |
| `cli-release` | Standalone CLI archive (`scripts/package-cli.sh [OS ARCH]`) |
| `minion-package` | `dist/minion` framework payload |
| `ui-build` | Rebuild checked-in dashboard assets (needs Node) |
| `control-proto` | Regenerate the controller gRPC contract (needs `protoc` and plugins) |
| `e2e-fleet`, `e2e-k3s-idle`, `e2e-k3s-swarms` | End-to-end suites (Python, real VMs) |
| `clean` | Remove `dist/` |

## Commands

### Build a server release

```sh
make release
```

Copy the archive for your server's architecture, verify and extract it, keep `collector-image/` beside `hostlier-controller`, then run `sudo ./hostlier-controller init` ([install](install.md)). The controller installer doesn't need the CLI.

### Verify downloaded CI artifacts

```sh
shasum -a 256 -c hostlier-cli-darwin-arm64.tar.gz.sha256
tar -xzf hostlier-cli-darwin-arm64.tar.gz
./hostlier help
```

### Package SDK and external packages

```sh
hostlier sdk install --version TAG_OR_COMMIT --directory GO_PROJECT
HOSTLIER_PACKAGES_DIR=/absolute/path/to/hostlier-packages \
  go test -race ./internal/resourceclient -run TestExternalPackageRepository
```

`sdk install` adds the Go package-authoring SDK from `Hostlier/hostlier-packages` to an existing module, pinned to a resolved commit. The test checks freshly built packages (run `make build` in that repository first) with temporary local installs and read-only plans. For installing packages, see [project package hooks](package-project.md#commands).

## Common pitfalls

**`make quality` fails.** A function exceeds complexity 10 or lacks a comment. Split it or add the comment; the limit applies to tests too.

**Socket tests fail in a sandbox.** Some tests bind local listeners. Run them where creating sockets is allowed.

**CLI can't find the controller.** `hostlier controller backup|restore` runs the sibling `hostlier-controller`; put both executables in the same directory.

**Missing `collector-image/`.** The installer stages the collector from beside `hostlier-controller`. Extract the whole archive.

**Missing `minion/`.** Minion commands from a CLI archive need the `minion/` directory beside the binary.

**Edited UI sources but nothing changed.** Go builds embed checked-in assets. Run `make ui-build` and commit the output.

**Package module path.** The package SDK's Go module is still `github.com/Usefused/hostlier-packages`, while the repository lives at `Hostlier/hostlier-packages`. Import the module path.

## Advanced

### GitHub Actions

**Build Hostlier** runs on pull requests, pushes to `main` that touch code or packaging, and manual runs. It verifies modules and binary boundaries, runs the Node package tests and one race-enabled Go suite, then builds and checks controller and CLI artifacts for Linux and macOS. Manual runs can add `linux-ssh` or `macos-memory` environment checks. Artifacts are kept for 14 days:

| Artifact | Contents |
| --- | --- |
| `hostlier-controller-linux-amd64` / `-arm64` | Server installation archive with `collector-image/`, and checksum |
| `hostlier-controller-darwin-amd64` / `-arm64` | macOS controller binary (control-plane and memory modes), and checksum |
| `hostlier-cli-linux-amd64` / `-arm64` | CLI archive and checksum |
| `hostlier-cli-darwin-amd64` / `-arm64` | CLI archive and checksum |

Tags matching `v*` on a commit reachable from `main` in `Hostlier/hostlier` publish a GitHub Release, reusing the passing `main` test run for that commit when one exists. Releases feed `scripts/install-cli.sh`, `scripts/install-controller.sh` and `hostlier controller update`. Download controller and CLI artifacts from the same commit for a matched pair.

## Related

- [Install on your server](install.md)
- [Project package hooks](package-project.md)
- [Backup and recovery](backup-and-recovery.md#controller-updates)
