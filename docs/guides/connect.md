# Connect your laptop

`hostlier connect` links the CLI on your laptop to a controller over HTTPS and saves the connection as a named profile. You run it once per controller, and again whenever the credential expires or you need different permissions. After that, every command uses the selected profile.

## Before you start

- A controller installed and reachable over HTTPS. See [Install on your server](install.md).
- The `hostlier` CLI on your laptop, running macOS, Linux or Windows (see [Use Hostlier from Windows](windows.md)).
- For a brand-new controller with no owner yet: SSH access to the server as root or a user with passwordless sudo.

## Quick start

```sh
hostlier connect https://hostlier.apps.example.com --name production
```

1. A browser page opens. Compare the device fingerprint with the one in your terminal.
2. Approve with your owner passkey. Leave every permission field blank for full access with no expiry.
3. The CLI finishes and selects `production`.

Check it works:

```sh
hostlier status
```

**First connection to a new server.** If the controller has no owner yet, the same command asks for an SSH destination (`USER@HOST` or an SSH config alias). The CLI runs the controller's bootstrap command over your existing SSH login, then opens a one-time link where you create your owner passkey. You don't need the `hostlier` CLI on the server. To give the SSH details up front:

```sh
hostlier connect https://hostlier.apps.example.com --name production --ssh admin@vps --ssh-sudo
```

## How it works

- **Profiles.** Each connection is a profile stored in `~/.hostlier` (or `$HOSTLIER_HOME`) with owner-only file permissions. The first unnamed profile is called `default`; later unnamed ones are named after the controller hostname.
- **Selection.** The last connected profile is selected. Commands use it until you choose another with `hostlier server use`. `--server NAME` overrides it for one command.
- **Renewal.** `hostlier connect production` (or just `hostlier connect` for the selected profile) renews using the saved URL and authentication method. The old profile stays until the new authentication succeeds.
- **Restricted access.** In the browser review you can limit the connection to app names, a lifetime, a maximum number of deployments and allowed secret names. For a secret that doesn't exist yet, allow its name for creation as well as use. Full-access connections can create and update any secret.
- **TLS.** Certificate verification is always on. `HOSTLIER_CA_FILE` adds a trusted private CA without disabling verification.
- **SSH trust.** SSH host verification stays on. For a new host, your SSH client shows its fingerprint; verify it through your provider before accepting. Hostlier never answers the prompt for you, disables agent forwarding and doesn't store SSH options in the profile.

## Commands

### `hostlier connect`

```text
connect https://CONTROLLER [--name PROFILE] [--credential-stdin]
connect USER@HOST
connect [PROFILE]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--name PROFILE` | `default`, then derived from hostname | Profile name for a new connection. |
| `--ssh USER@HOST` | prompt | SSH destination for first-owner setup. |
| `--ssh-sudo` | off | Use passwordless sudo on the server for setup. |
| `--ssh-config FILE` | your SSH config | Alternate SSH config file. |
| `--ssh-socket PATH` | standard socket | Nonstandard remote admin socket. |
| `--auth METHOD` | saved method, else `browser` | `browser`, `email`, `request` or `token`. See Advanced. |
| `--credential-stdin` | off | Import a pre-issued scoped CLI or SDK credential from stdin. |
| `--json` | off | Machine-readable output. |

`connect USER@HOST` (an SSH destination) installs and enrolls another box with the selected master. See [Install on your server](install.md#add-more-servers).

`hostlier reauth [PROFILE]`, `hostlier server connect` and `hostlier server reauth` are aliases for renewal.

### Profile and server selection

| Command | Description |
| --- | --- |
| `hostlier server list` | Saved profiles and the current selection. |
| `hostlier server list MASTER` | Boxes enrolled with that master. |
| `hostlier server use PROFILE` | Select a saved profile. |
| `hostlier server use [MASTER/]BOX` | Select an enrolled box for workload commands. |
| `hostlier disconnect [--server NAME]` | Remove a local profile. |

Workload commands accept `--server PROFILE` to target a master directly and `--on BOX` to target an enrolled box for one command.

## Common pitfalls

**New controller, no name.** `ARGUMENTS: Use hostlier connect URL --name NAME for a new controller` or `PROFILE_NAME: Supply --name for this controller`. Add `--name`.

**Profile already points elsewhere.** `PROFILE_EXISTS: Profile belongs to another controller; choose a different --name`. A profile can't be silently redirected to another URL.

**Unknown profile.** `PROFILE_UNKNOWN: No matching server profile; run hostlier connect https://CONTROLLER --name NAME`.

**Two selectors.** `ARGUMENTS: Use hostlier connect [URL | PROFILE]; choose only one profile selector`. Don't combine a positional profile with `--server`.

**Unrelated flags.** Workload flags such as `--on` fail with `ARGUMENTS: Unsupported connection option --on; run hostlier connect --help`.

**Disconnect isn't renewal.** `hostlier disconnect` removes only the local profile. It doesn't revoke the server credential or stop apps. To renew an expired credential, run `hostlier connect PROFILE`.

**`root` isn't required for SSH setup.** The SSH account needs access to the controller's admin socket. Use `--ssh-sudo` for passwordless sudo.

**Restricted connections can't set secrets they weren't granted.** The CLI never broadens a grant. Renew with the right app and secret scope.

## Advanced

### Other authentication methods

Browser approval is the default. Installations that use another method pick it with `--auth`:

| Method | Options | Requirements |
| --- | --- | --- |
| Browser | `--auth browser` | Owner passkey, or an administrator approves the pending request. |
| Email | `--auth email --email owner@example.com` | Configured email delivery and an allowed address. Email alone doesn't grant deployment authority. |
| Administrator request | `--auth request` | A trusted administrator approves the legacy enrollment request. |
| One-time token | `--auth token --token-stdin` | A fresh administrator-issued token on stdin. |

The method and email are saved after success. Token renewal needs a fresh `--token-stdin` each time. Conflicting methods are rejected before contacting the controller, and a failed method never falls back to another. The legacy spellings `--email`, `--request` and `--token-stdin` still work.

### Scoped credentials for other devices and agents

`hostlier token` creates a scoped CLI token or API key in one owner-approved step. Pipe it into `hostlier connect https://CONTROLLER --name PROFILE --credential-stdin` on another device. See [Approvals, devices and credentials](approvals-and-credentials.md).

## Related

- [Install on your server](install.md)
- [Initialize an app](init.md)
- [Controller access](controller-access.md)
- [Approvals, devices and credentials](approvals-and-credentials.md)
