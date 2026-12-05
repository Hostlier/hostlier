# Controller access

Controller access decides who can talk to your Hostlier controller and with what authority. You, the owner, sign in with a browser passkey (platform or synced) or an OpenSSH FIDO hardware key. Each CLI, agent or script gets its own device-bound credential, approved by you: either **all access** or a **restricted** scope with exact apps, secrets, lifetime and use limits. Read this when you set up a new controller, connect a new device, or need to recover owner access.

## Before you start

- A running controller with an HTTPS URL ([Install on your server](install.md)).
- For the first owner: an SSH administrator account on the server (with passwordless sudo if it is not root).
- The day-to-day laptop workflow is in [Connect your laptop](connect.md). Tokens, windows and revocation are in [Approvals, devices and credentials](approvals-and-credentials.md).

## Quick start

```sh
hostlier connect https://hostlier.example.com --name laptop
```

On a new controller with no owner, the CLI asks for your SSH destination (or pass `--ssh USER@HOST`, plus `--ssh-sudo` if needed). It runs `hostlier-controller bootstrap` on the server over SSH and opens a one-time enrollment link. Choose **Create passkey**, then review the CLI connection, compare the device fingerprint, choose **All access**, and approve. The CLI finishes on its own.

Later, renew an expired profile:

```sh
hostlier connect laptop
```

## How it works

**Connecting a device.** `hostlier connect URL` generates an Ed25519 signing key locally and opens the controller's review page (it also prints the URL, request ID and fingerprint). The same page handles CLI, Minion and dashboard connections and shows device identity, request expiry and the chosen permission. Polling requires the CLI's private request secret and a device signature, so nobody else can collect the credential. Requests expire after 10 minutes. The CLI saves the token and signing key in an owner-only profile; both are needed for every request.

**All access vs restricted.**

- **All access**: every app, secret and management API, no expiry, no use limit. Stored as `scope: "all"`, `expiresAt: 0`, `maxUses: 0`. Still device-bound and revocable.
- **Restricted**: exact apps (or a swarm or app prefix), permissions, optional secret names and secrets it may create, a lifetime and a use count. A blank or invalid restricted selection is rejected; it never becomes all access. Omitted secret names mean no secret access.

**First owner.** A public HTTPS caller can never create an owner. `hostlier-controller bootstrap` talks to the controller through its local socket (`/run/hostlier/controller.sock`), checks that the HTTPS origin and pending device request match, and returns a 10-minute single-use enrollment link. If an owner exists, it returns ready without a new link. The link contains a temporary administrator secret; keep it private. The controller stores only public key material.

**Renewal.** `hostlier connect PROFILE` reuses the saved URL and authentication method. The old profile is replaced only after a new credential is issued; cancel, expiry or rejection leaves it intact. Renewal needs fresh approval and issues a new device identity. It does not change the selected server. `hostlier reauth`, `hostlier server connect` and `hostlier server reauth` are aliases.

**Restart behavior.** Restarting the controller cancels pending pairing and browser ceremonies. Enrolled passkeys and issued grants survive.

## Commands

### `hostlier connect`

```
connect https://CONTROLLER [--name PROFILE] [--credential-stdin]
connect USER@HOST
connect [PROFILE]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--name PROFILE` | derived from host | Profile name to save. |
| `--ssh USER@HOST` | prompt | SSH administrator for first-owner bootstrap. Also saved for [Server SSH](server-ssh.md). |
| `--ssh-sudo` | off | Run bootstrap through passwordless sudo. |
| `--credential-stdin` | off | Import a credential JSON from `hostlier access token create --output`. |
| `--auth email\|request\|token-stdin` | browser | Legacy enrollment methods. They do not gain deployment authority. |

### `hostlier-controller bootstrap` (on the server)

```sh
hostlier-controller bootstrap --url https://hostlier.example.com --request PENDING_CLI_REQUEST_ID
```

| Flag | Default | Description |
| --- | --- | --- |
| `--url` (required) | — | The controller's public HTTPS URL. |
| `--request` (required) | — | Pending CLI request ID. |
| `--socket PATH` | `/run/hostlier/controller.sock` | Local controller socket. The service must be running. |

### `hostlier pairing` (local administration)

Approve a pending CLI request on the server without a browser:

```sh
sudo hostlier pairing code REQUEST_ID --socket /run/hostlier/controller.sock     # all access
sudo hostlier pairing code REQUEST_ID --app minion-stocks \
  --secrets minion-stocks-engine-token --create-secrets minion-stocks-engine-token \
  --for 2h --max-uses 20 --socket /run/hostlier/controller.sock
sudo hostlier access pairing code REQUEST_ID --actions servers.add --for 2h --max-uses 5 \
  --socket /run/hostlier/controller.sock
```

| Flag | Default | Description |
| --- | --- | --- |
| `--socket PATH` (required) | — | Local socket; grants server-administrator authority. |
| `--app`, `--swarm`, `--app-prefix` | — | Target. Omit every permission flag for all access. |
| `--scope deploy\|actions` | inferred | Grant kind. |
| `--preset` / `--actions` | — | Permissions. |
| `--secrets`, `--create-secrets` | none | Secret names. |
| `--for D` / `--no-expiry` | required when restricted | Lifetime, 1m–365d. |
| `--max-uses N` / `--unlimited` | `20` | Use limit, 1–10,000. |

`pairing create [--name DEVICE]`, `pairing list` and `pairing cancel ID` manage pending requests. Older CLIs enter the returned single-use code by hand; five wrong attempts cancel the request.

### `hostlier security`

| Command | Description |
| --- | --- |
| `security status` | Show enrolled approvers. |
| `security keygen --key FILE` | Create an OpenSSH FIDO key in a trusted terminal. |
| `security enroll --name OWNER --public-key FILE.pub --socket PATH` | Enroll a hardware key (local administration). |
| `security revoke --fingerprint SHA256:... --socket PATH` | Revoke a passkey or hardware key and every grant and pending approval it approved. |

## Common pitfalls

**`HUMAN_NOT_ENROLLED`.** "Enroll a browser passkey or hardware key, or obtain a scoped deployment credential". No owner exists yet; run `hostlier connect URL` with `--ssh` to bootstrap.

**Bootstrap from the internet.** Owner bootstrap only works through the local socket. You need SSH access to the server; there is no remote path.

**Enrollment link shared.** The link carries an administrator secret for 10 minutes. Don't paste it into chat or tickets.

**Request expired.** Pairing requests and enrollment links last 10 minutes; a controller restart cancels them. Run `connect` again.

**Restricted credentials stay restricted.** Existing grants never gain new permissions, such as secret creation. Reconnect and approve a new selection.

**`--socket` is root authority.** Any command given `--socket` uses local administrator authority. Remote bearer credentials never inherit it.

**Lost owner passkey.** Recover through protected server administration (`security enroll` or `bootstrap` over the local socket). Grants approved by a revoked passkey stop working.

## Advanced

### Creating secrets from a restricted device

List a secret in both **Allowed secret names** and **Secrets this CLI may create if missing**. Then `hostlier secret set NAME` prompts for the value and sends it over HTTPS, encrypted on the controller. The device can create that secret once; it cannot read, overwrite (`SCOPE_DENIED` "Secret creation permission does not allow overwriting an existing secret") or delete it. Creation does not use a deployment use. Anyone who can deploy code referencing a secret can make that code use it, so grant names deliberately.

### Approving fleet servers from your laptop

```sh
hostlier server approve APPROVAL_CODE --server primary
```

Needs `servers.add` or all access. The member identity is confirmed in the terminal; no browser opens. Starting a join still needs local administration of the member (`sudo hostlier-controller connect HTTPS_MASTER`). See [Swarms](swarms.md).

## Related

- [Connect your laptop](connect.md)
- [Approvals, devices and credentials](approvals-and-credentials.md)
- [Server SSH](server-ssh.md)
- [Swarms](swarms.md)
