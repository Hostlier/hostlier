# Install on your server

Install the Hostlier controller on a Linux server so it can run your apps. The controller manages K3s, the HTTPS proxy, certificates and deployments. You install it once per server, then manage everything from your laptop with the `hostlier` CLI.

## Before you start

- A Linux server on **amd64** or **arm64** that boots with **systemd**, uses **cgroup v2**, and gives you root access (`sudo`). See [Server requirements](#server-requirements) for the tools it needs and the per-distribution status.
- A laptop running **macOS, Linux or Windows** for the `hostlier` CLI. On Windows, install natively with `install-cli.ps1` or use WSL 2; see [Use Hostlier from Windows](windows.md). The controller always runs on a Linux server.
- A domain for your apps, such as `apps.example.com`. Point DNS for the controller hostname (`hostlier.apps.example.com` by default) and your app hostnames at the server. A wildcard record such as `*.apps.example.com` is easiest. See [Domains and routes](domains.md).
- Inbound TCP **80** and **443** open in your provider's firewall. Hostlier does not manage provider firewalls or DNS.

## Server requirements

Hostlier does not check the distribution name and does not run a package manager. Preflight (`init --dry-run`) checks these requirements and names anything missing:

| Requirement | Why | If it is missing |
| --- | --- | --- |
| Linux on amd64 or arm64 | Pinned K3s and Caddy builds | Use a supported CPU. |
| systemd as PID 1, running | Hostlier, K3s and Caddy are systemd services | Use a distribution that boots with systemd. |
| cgroup v2 (`/sys/fs/cgroup/cgroup.controllers`) | Required by K3s `v1.37.2+k3s1` | Add `systemd.unified_cgroup_hierarchy=1` to the kernel command line and reboot, or use a newer release. |
| SELinux not enforcing | Hostlier's K3s setup does not configure SELinux policy yet | `setenforce 0` and `SELINUX=permissive` in `/etc/selinux/config`. |
| `iptables` and `ip6tables` | The K3s management-port guard | Install the `iptables` package (`iptables-nft` on Fedora, RHEL, Amazon Linux and Arch). |
| A CA certificate bundle | Downloading pinned binaries, ACME certificates, image pulls | Install `ca-certificates`. |
| `useradd` (Caddy only, when no `caddy` user exists) | Creates the `caddy` service account | Install the shadow utilities, or create the `caddy` user and group yourself. |
| `logrotate` (optional) | Rotates `/var/log/hostlier/hostlier.log` | Without it the log is not rotated; the plan says so. Install `logrotate` and rerun `init`. |

| Distribution family | Status |
| --- | --- |
| Ubuntu 24.04 and 26.04 LTS | Supported and covered by the end-to-end VM tests. |
| Debian 13 | Full install tested on a Debian 13 VM: preflight, K3s, Caddy, firewall guards and reboot. HTTPS issuance and app deploys still need a run with real DNS. |
| Debian 12+, Fedora, RHEL / Rocky / Alma 9+, Amazon Linux 2023, Arch, openSUSE and other systemd distributions with cgroup v2 | Supported by the installer, but **not yet covered by end-to-end tests**. Run `init --dry-run` first and report problems. |
| RHEL / CentOS 7 and 8, Amazon Linux 2, other cgroup v1 hosts | Refused: cgroup v2 is required. |
| Alpine, Devuan and other non-systemd distributions | Refused: systemd is required. |

Firewalls: Hostlier adds its web rules through **UFW** when UFW is active. An active **firewalld** is never changed; preflight checks that it already allows TCP 80/443 and the K3s networks and otherwise prints the `firewall-cmd` commands to run. Any other active nftables/iptables input restriction stops preflight.

## Quick start

Preview first, then install:

```sh
curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-controller.sh \
  | sudo sh -s -- --domain apps.example.com --dry-run
curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-controller.sh \
  | sudo sh -s -- --domain apps.example.com
```

The script downloads the latest release bundle, verifies its checksum and runs `hostlier-controller init` with your flags. The installer shows a plan (runtime, proxy and every change) and asks you to approve it.

Install the CLI on your laptop (macOS or Linux):

```sh
curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-cli.sh | sh
```

Then [connect your laptop](connect.md):

```sh
hostlier connect https://hostlier.apps.example.com
```

## How it works

- **Runtime.** Hostlier installs its own checksum-pinned K3s (`v1.37.2+k3s1`) with bundled containerd. K3s is the only supported runtime.
- **Proxy.** If Nginx is already installed, Hostlier selects `nginx-existing` and checks that it can reuse it safely. Otherwise it installs Caddy: the checksum-pinned `/usr/local/bin/hostlier-caddy` (Caddy 2.11.8), run by a Hostlier-owned `caddy.service` under a `caddy` system user, with state in `/var/lib/caddy`. Hostlier never installs Caddy from a distribution package. Existing Docker installs and other services on the host are left alone.
- **Files.** The controller binary goes to `/usr/local/bin/hostlier-controller` and runs as `hostlier.service` (`hostlier-controller run`). Configuration is `/etc/hostlier/config.yaml`, state is `/var/lib/hostlier`, logs are `/var/log/hostlier/hostlier.log` (rotated by `/etc/logrotate.d/hostlier` when logrotate is installed).
- **Controller hostname.** Defaults to `hostlier.<domain>`. It is reserved: apps cannot use it as a route.
- **Collector.** A minimal telemetry collector is installed automatically. It waits until the controller's HTTPS certificate is issued; until then telemetry status shows `starting`.
- **Re-running.** `init` is safe to run again. On an existing install it reuses the saved domain, controller hostname, runtime and proxy when you omit those flags.

## Commands

### `install-controller.sh`

| Flag | Default | Description |
| --- | --- | --- |
| `--version TAG` | latest | Release tag to install. |
| `--repo OWNER/REPO` | `Hostlier/hostlier` | GitHub repository to download from. |
| `--download-only` | off | Download and verify only; don't run `init`. |
| `--dir DIR` | `./hostlier-controller-release` | Destination for `--download-only`. |

Every other flag is passed to `hostlier-controller init`.

### `hostlier-controller init`

| Flag | Default | Description |
| --- | --- | --- |
| `--domain DOMAIN` | saved domain | Application domain. Required on a new install. |
| `--controller-hostname HOST` | `hostlier.<domain>` | Hostname for the controller API and dashboard. |
| `--proxy MODE` | auto | `caddy` or `nginx-existing`. Auto reuses a detected Nginx, otherwise Caddy, and keeps an installed proxy. |
| `--runtime MODE` | auto | `auto` or `k3s`. |
| `--dry-run` | off | Show the plan without changing the server. |
| `--yes` | off | Approve the displayed plan without a prompt. |
| `--json` | off | Machine-readable output. |
| `--approved-fingerprint FP` | — | Apply only if the plan matches this previously reviewed fingerprint. |
| `--state-dir DIR` | `/var/lib/hostlier` | Controller state directory. |
| `--config PATH` | `/etc/hostlier/config.yaml` | Controller configuration path. |

`init` takes flags only; positional arguments fail with `ARGUMENTS: Server init accepts flags only`.

### `hostlier-controller update`

Downloads, verifies and installs the newest stable release from `Hostlier/hostlier`.

```sh
sudo hostlier-controller update --dry-run
sudo hostlier-controller update
```

| Flag | Default | Description |
| --- | --- | --- |
| `--dry-run` | off | Verify the release and preview only. |
| `--yes` | off | Approve the reviewed plan. |
| `--state-dir DIR` | `/var/lib/hostlier` | Installed state directory. |
| `--config PATH` | `/etc/hostlier/config.yaml` | Installed configuration. |

The updater checks the release asset URLs, GitHub's SHA-256 digests and the `.sha256` file before extracting. It keeps your hostname, runtime, proxy and app configuration. Private repositories need `GH_TOKEN` or `GITHUB_TOKEN` in root's environment. From your laptop you can also run `hostlier controller update`.

### `install-cli.sh`

| Flag | Default | Description |
| --- | --- | --- |
| `--version TAG` | latest | Release tag. |
| `--install-dir DIR` | `$HOME/.local/share/hostlier` | Where the CLI and companion files go. |
| `--bin-dir DIR` | `$HOME/.local/bin` | Where the `hostlier` symlink goes. |
| `--repo OWNER/REPO` | `Hostlier/hostlier` | GitHub repository. |

## Common pitfalls

**Installing the CLI on Windows.** `install-cli.sh` is for macOS, Linux and WSL; in Git Bash or MSYS it stops and points you to `install-cli.ps1`. See [Use Hostlier from Windows](windows.md).

**Unsupported platform.** Preflight names the missing requirement and the fix, for example "systemd must be the init system (PID 1 is …)", "Hostlier controllers support amd64 and arm64 CPUs; this host is …" or "K3s v1.37.2+k3s1 needs cgroup v2 (the unified hierarchy) … Add systemd.unified_cgroup_hierarchy=1 to the kernel command line and reboot". The distribution name itself is never the reason.

**SELinux enforcing.** Preflight stops with "SELinux is enforcing. Hostlier's K3s setup does not yet configure SELinux …". Run `sudo setenforce 0`, set `SELINUX=permissive` in `/etc/selinux/config`, then rerun `init`.

**Missing tools.** Hostlier does not install packages. Preflight stops with, for example, "Missing required tools: iptables, ip6tables. Hostlier does not install packages; install iptables (Debian/Ubuntu: apt install iptables; Fedora/RHEL/Amazon Linux: dnf install iptables-nft; …) with your distribution's package manager, then rerun init." A missing CA bundle reports "No system CA certificate bundle was found … Install the ca-certificates package".

**firewalld is active.** Hostlier does not change firewalld. Preflight lists only the missing rules, for example:

```sh
sudo firewall-cmd --permanent --add-port=80/tcp
sudo firewall-cmd --permanent --add-port=443/tcp
sudo firewall-cmd --permanent --zone=trusted --add-source=10.42.0.0/16
sudo firewall-cmd --permanent --zone=trusted --add-source=10.43.0.0/16
sudo firewall-cmd --reload
```

Run them and rerun `init`, or stop firewalld with `systemctl disable --now firewalld`. The `http`/`https` services count as open web ports.

**Other active firewall.** "An active nftables/iptables firewall restricts inbound traffic, and Hostlier only manages UFW (or verifies firewalld)…" Allow inbound TCP 80 and 443 and remove the other INPUT restrictions, or manage the firewall with UFW.

**Not running as root.** Preflight reports "Run init as root on the target server (for example with sudo)." Apply fails with `UNSUPPORTED_INSTALLATION`. Use `sudo`.

**Missing `--domain` on a new server.** The script stops with "pass --domain YOUR_DOMAIN for a new installation". On an existing install with a missing or invalid saved domain, pass `--domain` to repair it.

**Removed proxy modes.** `--proxy nginx` and `--proxy nginx-gateway` fail with `PROXY: Supported proxies are caddy and nginx-existing; the nginx and nginx-gateway modes were removed`. A server still on a removed mode must migrate to `nginx-existing` or `caddy` with a reviewed reinstall.

**Existing Caddy.** Hostlier never takes over a Caddy it did not install, whether it came from a package or elsewhere. Preflight stops with "Caddy (…) is already installed at /usr/bin/caddy and was not installed by Hostlier…" or "A caddy.service unit already exists and was not created by Hostlier…". Remove that Caddy, or install on a server without it. Servers installed by earlier Hostlier releases with the Ubuntu Caddy package keep working: their recorded ownership is honoured and `init` writes an equivalent `/etc/systemd/system/caddy.service` that runs the pinned binary.

**Incompatible existing Nginx.** Hostlier never replaces it. `nginx-existing` supports the standard Debian/Ubuntu and Fedora/RHEL layout: `nginx.service` running `/usr/sbin/nginx` with `/etc/nginx/nginx.conf`, an `http` block that includes `/etc/nginx/conf.d/*.conf`, and Certbot at `/usr/bin/certbot`. Preflight reports any other layout (for example Arch's `/usr/bin/nginx`) with the `ExecStart` it found, and a missing Certbot with how to install it.

**Old Docker-runtime installs.** `INSTALL_RUNTIME: Existing Hostlier installation uses the removed Docker runtime; migrate it to k3s on v0.1.17 before upgrading`. `--runtime docker` fails with "Docker runtime was removed; Hostlier requires k3s".

**Upgrading with the old binary.** Running the installed controller's `init` does not upgrade it. Extract the new bundle and run its `hostlier-controller init`, or use `hostlier-controller update`.

**Plan changed before approval.** `STALE_PLAN: Server conditions changed; inspect and approve a new plan`. Run `init --dry-run` again and approve the new plan.

**Interrupted install.** `INSTALL_STEP_FAILED` lists completed steps. Fix the cause and run `init` again; progress is kept. If a K3s upgrade was interrupted, run `init --dry-run` from the verified bundle before retrying.

**Controller doesn't start.** `CONTROLLER_NOT_READY: Controller not locally ready; inspect journalctl -u hostlier.service`.

**Collector stuck.** `COLLECTOR_NOT_READY` usually means DNS or the HTTPS certificate isn't ready yet. Check DNS and ports 80/443, then rerun `init`.

## Advanced

### Manual bundle install

Download the controller bundle for your architecture from [GitHub Releases](https://github.com/Hostlier/hostlier/releases/latest), verify its checksum and extract it. The directory must contain `hostlier-controller` and `collector-image/`.

```sh
sudo ./hostlier-controller init --domain apps.example.com --dry-run
sudo ./hostlier-controller init --domain apps.example.com
```

### K3s upgrades

On an existing Hostlier-managed K3s, the plan lists each pinned release the installer will step through. For example, `v1.34.11+k3s1` goes through `v1.34.13+k3s1`, `v1.35.10+k3s1` and `v1.36.6+k3s1` before `v1.37.2+k3s1`. The installer waits for the API server and node at every step. `K3S_BUSY` means another install or upgrade is running.

### `nginx-existing` retries

With `nginx-existing`, rerunning `init` refreshes only Hostlier's controller route, keeps app routes and certificate references, validates the full Nginx configuration and reloads the existing master. It also installs the certificate issuance unit needed when Certbot is a Snap package.

### Local socket administration

To enroll an owner passkey from the server itself, install the optional Linux CLI and run:

```sh
sudo hostlier security passkey --name OWNER --socket /run/hostlier/controller.sock
```

Most people don't need this: `hostlier connect` handles first-owner setup over SSH (see [Connect your laptop](connect.md)).

### macOS control plane

You can run the control plane on a Mac and enroll Linux workers that run the workloads.

```sh
./hostlier-controller init --domain example.com --dry-run
./hostlier-controller init --domain example.com
```

`init` installs a per-user LaunchAgent (`~/Library/LaunchAgents/com.hostlier.controller.plist`). Binary, state, admin socket and logs live in `~/.hostlier/control-plane/`. The API listens on loopback by default. For workers on other machines, give a reachable hostname and a TLS certificate:

```sh
./hostlier-controller init --domain example.com \
  --controller-hostname control.example.com --host 0.0.0.0 \
  --tls-cert /path/to/fullchain.pem --tls-key /path/to/key.pem
```

Workers need TCP 7463 (HTTPS API) and 7464 (fleet). On a worker run `sudo hostlier-controller connect https://control.example.com:7463 --name worker-1`, then approve on the Mac with `hostlier-controller approve CODE --socket "$HOME/.hostlier/control-plane/controller.sock"`.

### Add more servers

From a connected laptop, `hostlier connect admin@box.example.com` installs a controller on another Linux box over SSH and enrolls it with your master. To enroll without changing your current selection, use `hostlier server add admin@box.example.com`. Members connect outbound to TCP 7464 on the master; only the master needs that port open.

You can also enroll from terminals only: run `sudo hostlier-controller connect https://primary.example.com --name worker-1` on the member, then `sudo hostlier-controller approve CODE` on the master (or `hostlier server approve CODE --server primary` from a laptop login with `servers.add` permission). Requests expire after ten minutes. See [Swarms](swarms.md) and [Controller access](controller-access.md).

## Related

- [Connect your laptop](connect.md)
- [Domains and routes](domains.md)
- [Diagnostics: doctor, telemetry, hosts](diagnostics.md)
- [Backup and recovery](backup-and-recovery.md)
