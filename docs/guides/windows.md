# Use Hostlier from Windows

The `hostlier` CLI runs on Windows natively (`hostlier.exe`) or through **WSL 2**, where it is the normal Linux CLI. Both are new: CI builds and vets the Windows CLI, but neither path has been through the end-to-end tests yet. The controller always runs on an Ubuntu server; nothing about the server changes.

## Before you start

- Windows 10 (21H2 or later) or Windows 11 with **WSL 2** and an Ubuntu distribution. In an administrator PowerShell: `wsl --install -d Ubuntu`.
- A controller installed on your server. See [Install on your server](install.md).

## Quick start (WSL 2)

Open the Ubuntu terminal and install the CLI exactly as on Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-cli.sh | sh
hostlier connect https://hostlier.apps.example.com --name prod
```

Keep your projects inside the WSL filesystem (for example `~/code/my-app`), not under `/mnt/c/...`. Builds and file watching are much faster there, and Linux file permissions behave as Hostlier expects.

## Do I need Docker?

Only to build images on your machine from a `source.container` Dockerfile. You do **not** need Docker to deploy a registry image (`image: nginx:1.28-alpine`) or to use package builds such as Harnest.

For local builds inside WSL, choose one:

| Option | Setup |
| --- | --- |
| Docker Desktop | Install Docker Desktop for Windows and turn on **Settings → Resources → WSL integration** for your distribution. |
| Docker Engine in WSL | Install Docker Engine and the Buildx plugin inside the Ubuntu distribution, as on any Ubuntu machine. |
| BuildKit, no Docker | Run `buildkitd` and set `HOSTLIER_CONTAINER_BUILDER=buildkit`. See [Deploy local containers](container-deploy.md). |

## Security keys

Owner approvals are signed with an OpenSSH FIDO security key. WSL cannot see USB devices by default, so a key plugged into Windows is invisible to the CLI in WSL. Either attach the key to WSL with [usbipd-win](https://github.com/dorssel/usbipd-win), or approve from a macOS or Linux machine. Deployments inside an authorization window you have already issued do not need the key; issuing the window does. See [Approvals, devices and credentials](approvals-and-credentials.md).

## Native Windows CLI

Install from PowerShell (no administrator rights needed):

```powershell
irm https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-cli.ps1 | iex
```

The installer downloads `hostlier-cli-windows-<arch>.zip` from the release, verifies its SHA-256 checksum, installs to `%LOCALAPPDATA%\Programs\Hostlier` and adds that folder to your user `PATH`. Set `HOSTLIER_VERSION`, `HOSTLIER_INSTALL_DIR` or `HOSTLIER_REPO` first to change the defaults, or pass `-Version`, `-InstallDir`, `-Repo` and `-NoPath`:

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-cli.ps1))) -Version v0.1.20
```

Requirements and behaviour on Windows:

- **SSH.** `hostlier server ssh` and owner bootstrap use the OpenSSH client that ships with Windows 10 and 11 (`ssh.exe`). Security-key approvals need OpenSSH 8.9 or later with FIDO support.
- **Credentials.** Saved profiles in `%USERPROFILE%\.hostlier` and managed SSH keys are restricted to your account and SYSTEM with Windows access-control lists, the same guarantee `0600`/`0700` gives on macOS and Linux.
- **Local packages** install to `%ProgramData%\Hostlier\packages` (the Windows counterpart of `/var/lib/hostlier/packages`), so `hostlier package install` needs an administrator terminal unless you pass `--state-dir` to a folder you own. A package must publish a Windows build named `hostlier-NAME-windows-ARCH.exe`; packages without one stay unavailable on Windows.
- **Not available natively:** `hostlier memory mount` (Windows WebDAV maps drive letters, not folders) and building the Minion framework from a source checkout (it runs `sh`). Released CLIs bundle Minion, so this only affects development builds. Use WSL 2 for either.

`make windows` builds both `.exe` files locally, and `scripts/package-cli.sh windows ARCH` builds the release `.zip`.

## Common pitfalls

**`unsupported operating system` from `install-cli.sh`.** You ran the shell installer outside WSL. Use `install-cli.ps1` in PowerShell for the native CLI, or run `install-cli.sh` inside the WSL Ubuntu terminal.

**`SSH private key must be a private regular file`.** Another account can read the managed key. Delete it from `%USERPROFILE%\.hostlier\ssh` and connect again; Hostlier recreates it with owner-only access.

**`package is missing or unsafe` on Windows.** The package folder or file can be changed by accounts other than you, SYSTEM or Administrators. Reinstall from an administrator terminal so Hostlier creates the folder with the right permissions.

**`CONTAINER_BUILD: Local container build failed`.** Docker Desktop is not running, or WSL integration is off for your distribution. Check with `docker buildx version` inside WSL.

**Slow builds or uploads.** The project is under `/mnt/c`. Move it into your WSL home directory.
