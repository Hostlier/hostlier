# Hostlier

**Hostlier is a self-hosted deployment platform for servers you control.**

Install the **Hostlier controller** on your own Linux server (or a fleet of servers) and deploy from your laptop with the **Hostlier CLI**. Hostlier handles the runtime, automatic HTTPS, secrets, databases, cron jobs, and rollbacks — with an explicit **plan → approve → deploy** workflow for every change.

## How it works

Hostlier ships as two separate binaries published together on every [GitHub Release](https://github.com/Hostlier/hostlier/releases/latest):

- **`hostlier-controller`** runs on your server. It sets up and manages K3s, provisions automatic HTTPS with Caddy (or safely coexists with existing Nginx), stores encrypted secrets and deployment state, and streams live status.
- **`hostlier`** runs on your laptop (macOS, Linux or Windows). It initializes projects, validates `.hostlier` files, previews deployment plans, requests approval, deploys updates, and serves a local dashboard.

## What you can run

- **Apps & containers** — deploy from public/private registries or build directly from a local Dockerfile without pushing to a registry.
- **Docker Compose projects** — convert supported `compose.yaml` files into `.hostlier` configs with `hostlier init --compose`.
- **Automatic HTTPS & domains** — managed TLS certificates with Caddy, or automatic reuse of an existing Nginx + Certbot setup.
- **Databases & storage** — optional packages for PostgreSQL, Redis, and Neo4j with credential bindings and scheduled backups.
- **Cron jobs & durable workflows** — standalone scheduled tasks and checkpointed Go workflows.
- **Multi-server fleets** — enroll additional Linux servers over SSH and manage them from one CLI.

## Quick start

### 1. Install the controller on your server

You need a Linux server (amd64 or arm64) that boots with systemd and uses cgroup v2, with DNS for your domain pointed at it and inbound TCP ports `80` and `443` open. Preflight lists any missing tools, such as `iptables`; see [server requirements](docs/guides/install.md#server-requirements).

| Server | Status | What it needs |
| --- | --- | --- |
| Ubuntu 24.04 / 26.04 | End-to-end tested | Nothing extra |
| Debian 13 | Install tested (K3s, Caddy, reboot) | `iptables` if your image lacks it |
| Debian 12 | Supported, not yet end-to-end tested | `iptables` if your image lacks it |
| Fedora, RHEL / Rocky / Alma 9+, Amazon Linux 2023, Arch | Supported, not yet end-to-end tested | `iptables-nft`; on Fedora/RHEL also SELinux permissive and firewalld ports open (preflight prints the commands) |
| cgroup v1 systems (RHEL/CentOS 7–8, Amazon Linux 2), non-systemd distros (Alpine) | Not supported | — |

Replace `apps.example.com` with your domain. Preview the installation first, then apply it:

```sh
# Preview what the installer will change
curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-controller.sh \
  | sudo sh -s -- --domain apps.example.com --dry-run

# Apply the installation
curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-controller.sh \
  | sudo sh -s -- --domain apps.example.com
```

The script downloads the matching release archive for your server architecture (`amd64` or `arm64`), verifies its SHA-256 checksum, installs `hostlier-controller` and `hostlier.service`, and sets up K3s and HTTPS.

> Need a macOS control plane, manual archive download, or controller upgrades? See [Install on your server](docs/guides/install.md) and [Controller maintenance](docs/controller-maintenance.md).

### 2. Install the CLI on your laptop

**macOS** (Apple Silicon and Intel) and **Linux** (`amd64` and `arm64`):

```sh
curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-cli.sh | sh
```

The script downloads the matching CLI archive from [GitHub Releases](https://github.com/Hostlier/hostlier/releases/latest), verifies its SHA-256 checksum, installs `hostlier` (with its companion files) under `~/.local/share/hostlier`, and links it to `~/.local/bin/hostlier`.

**Windows** (10 21H2+ or 11): install natively from PowerShell, no administrator rights needed:

```powershell
irm https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-cli.ps1 | iex
```

This installs `hostlier.exe` to `%LOCALAPPDATA%\Programs\Hostlier` and adds it to your `PATH`. You can also use the Linux command above inside WSL 2. Windows support is new; see [Use Hostlier from Windows](docs/guides/windows.md) for requirements and limits.

Both install scripts accept `--version vX.Y.Z` to pin a specific release tag (`-Version` in PowerShell).

### 3. Connect and deploy your first app

1. Pair your laptop with your controller:

   ```sh
   hostlier connect https://hostlier.apps.example.com --name production
   ```

2. Create a `.hostlier` file in your project directory (or run `hostlier init` to scaffold one):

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

3. Validate, preview the plan, and deploy:

   ```sh
   hostlier app validate
   hostlier app plan
   hostlier app deploy
   hostlier app status hello
   ```

Hostlier resolves the image digest during planning, asks for approval, starts the workload, and serves it over HTTPS. Push a new image and run `hostlier app deploy` again to roll out an update.

## Upgrading

The CLI and Cloud SDKs communicate with the controller over gRPC (`HTTP/2`). When upgrading across versions, update the controller first (`sudo hostlier-controller update`), then re-run `install-cli.sh`. Custom reverse proxies must forward the [controller gRPC route](STREAMING.md) over HTTP/2.

## Documentation

Hostlier runs on systemd Linux servers (amd64 or arm64) with cgroup v2, and its CLI on macOS, Linux or Windows ([details](docs/guides/windows.md)). Ubuntu 24.04 and 26.04 are covered by end-to-end tests; Debian, Fedora, RHEL-family, Amazon Linux, Arch and other systemd distributions are supported by the installer but not yet covered by end-to-end tests ([requirements](docs/guides/install.md#server-requirements)).

All guides, ordered from first steps to advanced setups: **[docs/guides](docs/guides/README.md)**.

**Start here**
- [Install on your server](docs/guides/install.md) → [Connect your laptop](docs/guides/connect.md) → [Initialize an app](docs/guides/init.md) → [Deploy and update](docs/guides/deploy.md)
- [Domains and routes](docs/guides/domains.md) · [Logs](docs/guides/logs.md) · [App lifecycle](docs/guides/app-lifecycle.md)

**Common next steps**
- [Databases](docs/guides/databases.md) · [Cron jobs](docs/guides/cron.md) · [Functions](docs/guides/functions.md) · [Convert Docker Compose](docs/guides/compose.md)
- [Invite-only apps](docs/guides/invite-access.md) · [Approvals and credentials](docs/guides/approvals-and-credentials.md) · [Server SSH](docs/guides/server-ssh.md)

**Advanced**
- [Autoscaling](docs/guides/autoscaling.md) · [Swarms](docs/guides/swarms.md) · [Backup and recovery](docs/guides/backup-and-recovery.md) · [Private domains](docs/guides/private-domains.md) · [Container security](docs/guides/container-security.md)

**Reference**
- [`.hostlier` schema reference](docs/guides/schema.md) ([JSON Schema](schema/hostlier.schema.json))

**Building from source**
- [Build and release guide](docs/guides/build.md)
- [Architecture notes](IMPLEMENTATION.md)
- [Validation and current limits](VALIDATION.md)
