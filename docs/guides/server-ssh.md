# Server SSH

`hostlier server ssh` opens a shell or runs a command on your Hostlier server over OpenSSH. It reuses the SSH connection you used during setup or, when there is none, provisions a dedicated unprivileged Linux account for your device through owner approval. When you need root for a while, `--sudo` or `--root` grants passwordless sudo that expires on its own.

## Before you start

- A connected CLI profile ([Connect your laptop](connect.md)).
- An OpenSSH server already running on the host and reachable at the controller's hostname. Hostlier does not install SSH, open firewall ports or change `sshd` authentication settings.
- For managed accounts: an all-access login ([Controller access](controller-access.md)) and a CLI and controller recent enough to support managed SSH. Temporary sudo also needs `sudo` and `visudo` on the server.

## Quick start

```sh
hostlier server ssh                                 # interactive bash shell
hostlier server ssh -- uname -a                     # one command
hostlier server ssh -- sh -lc 'df -h && free -m'    # shell syntax
hostlier server ssh --root                          # root shell for 1 hour
hostlier server ssh --root --for 15m -- systemctl restart caddy
hostlier server ssh --sudo-revoke                   # drop root early
```

The first managed connection prints an approval request. Approve it with your passkey in the browser; the CLI then connects.

## How it works

**Which connection is used.** `server ssh` picks, in order:

1. A one-off `--ssh USER@HOST` on the command line (never saved).
2. The saved SSH connection for the selected profile or box. `hostlier connect URL --ssh USER@HOST`, `hostlier connect USER@HOST` and `hostlier server add USER@HOST` save it. A fleet box uses its own saved connection, never its master's.
3. Otherwise, a managed account requested through your Hostlier login.

**Commands.** Everything after `--` is the remote command, including flags such as `--help`. Each argument is quoted literally; use `sh -lc '…'` for pipes, globbing or variables. Input, output and errors stream directly and the CLI exits with the remote command's status. A terminal is allocated for interactive sessions without a command, or with `--tty`.

**Managed accounts.** The CLI generates an Ed25519 key in its protected state directory and sends only the public key. The owner approval shows the key fingerprint and the privileges granted. The controller then:

- creates a dedicated Linux user for this device, with a locked password and only its own group (not `docker`, no sudo),
- sets the login shell to bash (`/bin/bash` or `/usr/bin/bash` when executable and listed in `/etc/shells`), falling back to `/bin/sh`,
- keeps the home and `~/.ssh` root-owned, and gives you a writable `~/work`,
- installs a managed `~/.bash_profile` that loads `~/.bashrc`, keeps history in `~/work/.bash_history`, and starts interactive shells in `~/work`,
- writes the key with `restrict,pty`, which disables agent, X11 and port forwarding and user `rc` files,
- returns the server's host key, which the CLI pins. Strict host-key checking is always on for managed connections.

Managed access persists until you revoke it. It is a normal host account, not a sandbox: world-readable host files and outbound networking are available.

**Temporary root.** `--sudo` and `--root` ask the controller for a time-limited grant. After owner approval, the controller validates a sudoers drop-in with `visudo` and installs it in `/etc/sudoers.d`, giving that account `NOPASSWD: ALL` until the expiry time.

- `--sudo` grants the window and logs you in as your managed user; run `sudo` yourself.
- `--root` grants the window and runs `sudo -i` (no command) or `sudo -- COMMAND` for you.
- The default window is 1 hour; `--for` accepts 1m to 24h.
- While a grant has more than a minute left, later `--sudo`/`--root` connections reuse it without new approval. Passing `--for` always requests a new grant.
- The controller removes expired drop-ins every 30 seconds.
- A plain `server ssh enable` (without `--sudo`) re-provisions the account and removes any sudo grant.

## Commands

### `hostlier server ssh [-- COMMAND ARG...]`

| Flag | Default | Description |
| --- | --- | --- |
| `--server PROFILE[/BOX]` | selected server | Profile, or a fleet box under a master. |
| `--ssh USER@HOST` | saved connection | One-off destination or SSH alias. Not saved. |
| `--ssh-config FILE` | OpenSSH default | SSH config file for aliases, identities and ports. |
| `--tty` | off | Force a terminal for a command (for example `top`). |
| `--sudo` | off | Request temporary passwordless sudo for the managed account. |
| `--root` | off | Like `--sudo`, and run the shell or command as root. |
| `--for DURATION` | `1h` | Sudo window, `1m` to `24h`. Needs `--sudo` or `--root`. |
| `--sudo-revoke` | off | Remove sudo now; keep SSH access. Takes no other options. |

### `hostlier server ssh enable [--sudo [--for D]]`

Provisions (or re-provisions) the managed account without opening a shell and prints the connection. Without `--sudo` it also clears any active sudo grant.

### `hostlier server ssh revoke [--sudo]`

Without `--sudo`: empties the authorized key, removes any sudo grant, sets the shell to `nologin` and kills the account's processes. Files in `~/work` are kept. With `--sudo` (same as `--sudo-revoke`): removes only the sudo grant.

### `hostlier server ssh configure --ssh USER@HOST [--ssh-config FILE]`

Saves an existing SSH connection for profiles created before setup connections were recorded. Passwords and private keys are never stored in Hostlier metadata; your SSH config, keys and agent work as usual.

## Common pitfalls

**`--sudo` on your own SSH user.** With a saved administrator connection, `--sudo`/`--root` fail with `SSH_NOT_MANAGED` ("--sudo and --root apply to Hostlier-managed SSH accounts…"). Use that account's own sudo, or connect with `--ssh root@HOST`. Combining `--ssh` with `--sudo` fails with `ARGUMENTS` for the same reason.

**Root shells outlive the window.** Expiry removes the sudoers rule; it does not end a root shell that is already open, and `sudo` may reuse its cached credential for a few minutes. Exit root shells when done, or run `hostlier server ssh revoke` to kill every process of the account.

**Sudo unavailable.** `SSH_SUDO_UNAVAILABLE` means `sudo` or `visudo` is missing, `/etc/sudoers.d` is not root-protected, or the generated rule failed validation. Install `sudo` or fix the directory permissions.

**Bad duration.** `--for` outside 1m–24h fails with `ARGUMENTS` ("SSH sudo --for must be between 1m and 24h"). `--for` without `--sudo`/`--root` fails with "--for requires --sudo or --root".

**Not an all-access login.** Managed SSH and sudo require an owner device with live all-access authority. Restricted deployment or action credentials get `SCOPE_DENIED` ("Controller maintenance requires an all-access login"). The local administration socket gets `SSH_IDENTITY` because the account is bound to a named device.

**sshd not compatible.** `SSH_UNAVAILABLE` messages name the problem: no OpenSSH server, more than one listener port, no Ed25519 host key, PAM or public-key login disabled, an `AuthorizedKeysCommand`, or a custom `AuthorizedKeysFile`. Managed SSH also requires the controller to run as root on Linux.

**Account conflicts.** `SSH_ACCOUNT` ("Existing unowned SSH account requires administrator review", "Dedicated SSH account has changed…") means a user or home with the managed name already exists or was modified outside Hostlier. Review it on the server before retrying.

**Old controller.** `MAINTENANCE_UNAVAILABLE` ("Upgrade the controller for managed SSH access") means the controller predates managed SSH or sudo. Upgrade it.

**No saved connection.** `SSH_NOT_CONFIGURED` for fleet boxes without a saved setup connection. Run `hostlier server ssh configure --ssh USER@HOST --server MASTER/BOX`.

**Revoking other things is not SSH revocation.** Deleting the local profile or ending a deployment authorization leaves the SSH key valid. Use `server ssh revoke`, or revoke the Hostlier device (which also revokes its managed SSH access).

## Related

- [Connect your laptop](connect.md)
- [Controller access](controller-access.md)
- [Approvals, devices and credentials](approvals-and-credentials.md)
- [Diagnostics: doctor, telemetry, hosts](diagnostics.md)
