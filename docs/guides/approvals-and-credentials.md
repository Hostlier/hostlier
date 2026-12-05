# Approvals, devices and credentials

Every change to a Hostlier controller is either approved by you, the owner, or covered by a credential you issued earlier. This guide covers the owner approval flow, the devices that hold credentials, bounded authorization windows, API keys and CLI tokens for scripts and other machines, OAuth for AI agents, and how to revoke any of them.

## Before you start

- An enrolled owner passkey or hardware key and a connected CLI ([Controller access](controller-access.md)).
- Issuing tokens or authorization windows needs owner approval or an all-access login.

## Quick start

Issue a deploy-only API key for CI and save it as an SDK credential file:

```sh
hostlier access token create --name ci --preset app-deployer --app web,api --for 30d \
  --output ./ci-credential.json
```

Approve the request in the browser. Then, on the CI machine or another laptop:

```sh
hostlier connect https://hostlier.example.com --name ci --credential-stdin < ci-credential.json
```

List and revoke:

```sh
hostlier access clients list
hostlier access clients revoke CLIENT_ID
```

## How it works

**Owner approval.** When a credential does not already cover a request, the controller stores the exact request (method, path, payload and a fingerprint of controller state) as a pending approval and returns its ID and a code. The CLI opens `https://CONTROLLER/approve?request=ID`, where you review what will change and approve with your passkey. Approval requests expire after 10 minutes. If the controller changes before approval, the request fails with `STALE_PLAN` and you review again. Ctrl-C in the CLI stops waiting; it never approves or cancels the request.

**Devices (clients).** Each CLI, API key, OAuth client or Minion is a client with its own Ed25519 signing key. A token alone cannot authenticate without the matching key. Revoking a client also revokes its authorization grant, its OAuth tokens and its managed SSH account.

**Grants.** A client's authority is one grant with a scope:

| Scope | Meaning |
| --- | --- |
| `all` | Full administration, including issuing other grants. |
| `actions` | A list of permissions (below), optionally limited to apps, a swarm or an app-name prefix. |
| `deploy` | Legacy deployment window: stateless deploys to exact apps. |

Each approved mutation under a bounded grant reserves one use, even if it later fails. Grants never revive an expired or revoked client.

**Permissions.**

| Permission | Allows |
| --- | --- |
| `apps.read`, `logs.read`, `metrics.read` | Read status, logs and metrics of granted apps |
| `apps.deploy` | Prepare and apply deployments |
| `apps.rollback` | Roll back to a retained revision |
| `apps.scale` | Change capacity |
| `apps.start`, `apps.stop`, `apps.restart` | Lifecycle actions. Scaling or deploying to zero also needs `apps.stop` |
| `apps.remove` | Delete an app, keeping data |
| `apps.purge` | Also delete data; needs `apps.remove` |
| `apps.volumes` | Deploy or replace apps that have persistent volumes |
| `apps.cron` | Deploy cron jobs and scheduled functions/workflows |
| `apps.backups` | Volume backups |
| `sidecars.remove` | Remove a sidecar during a deploy or rollback |
| `workflows.run` | Deploy and run durable workflows (`--on local` only) |
| `fused.read`, `fused.deploy` | Read Fused status; deploy using the controller's Fused account (`--on local` only) |
| `swarms.view` | See a swarm and its apps |
| `swarms.manage` | Manage swarm membership; cannot be combined with app selection |
| `servers.add`, `servers.remove` | Approve or revoke fleet servers (`--on local` only, no swarm) |

The controller derives required permissions from the resolved plan, so a different command spelling or a direct API call cannot bypass them. One grant must cover the whole change.

**Presets.** Named bundles for common jobs (`hostlier access token presets` lists them):

| Preset | Permissions |
| --- | --- |
| `read-only` | `apps.read`, `logs.read`, `metrics.read`, `swarms.view`, `fused.read` |
| `app-deployer` | `apps.deploy`, `apps.restart`, `apps.read`, `logs.read`, `metrics.read` |
| `fused-deployer` | `apps.deploy`, `apps.volumes`, `apps.cron`, `apps.restart`, `apps.read`, `logs.read`, `metrics.read`, `fused.read`, `fused.deploy` |
| `swarm-operator` | `swarms.view`, `apps.deploy`, `apps.rollback`, `apps.scale`, `apps.start`, `apps.stop`, `apps.restart`, `apps.read`, `logs.read`, `metrics.read` |
| `sandbox-agent` | `apps.deploy`, `apps.start`, `apps.stop`, `apps.restart`, `apps.remove`, `apps.read`, `logs.read`, `metrics.read` |
| `fleet-admin` | `servers.add`, `servers.remove` |

**What bounded grants never allow.** Reading secret values, administering clients, issuing grants, deploying apps with dependencies, custom networks or bind mounts, memory controllers, and using secrets not named in the grant.

**OAuth for agents.** MCP clients and other agents can use standard OAuth 2.0 against the controller: discovery at `/.well-known/oauth-authorization-server`, dynamic client registration at `/v1/oauth/register`, authorization code with PKCE `S256` only, and rotating refresh tokens. Scopes are preset names or permission names. The authorization page asks you to approve the scope with your passkey. Access tokens last 1 hour; refresh tokens last 30 days. Revoke the OAuth client with `clients revoke` or `/v1/oauth/revoke`.

## Properties

### Grant limits

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| apps | list | — | 1–20 exact names, no `*`, `/` or `\` | Apps covered. Required for app permissions unless a swarm or prefix is chosen. |
| actions | list | — | 1–32 known permissions, no duplicates | Use either a preset or actions, not both. |
| secrets | list | none | up to 20 exact names | Secrets deployments may reference. |
| create-secrets | list | none | must also be in secrets | Secrets the client may create if missing (never overwrite or read). |
| duration | duration | `30d` for tokens; required for `authorize` | 1m to 365d, or no expiry | Lifetime. |
| max uses | integer | `100` for tokens, `20` for `authorize` | 1 to 10,000, or unlimited | Approved mutations allowed. |
| app prefix | string | — | lowercase letters, digits, hyphens, ending in `-` | Sandbox: any app whose name starts with it. `--on local` only. |
| max apps | integer | `5` | 1–20 | Sandbox app count. |

The controller retains at most 1,000 clients and 1,000 authorizations (`AUTHORIZATION_LIMIT`) and 1,000 pending approvals (`APPROVAL_LIMIT`).

## Commands

All commands accept `--server PROFILE`. Most are also available without the `access` prefix.

### `hostlier access token create --name NAME`

Creates a client and its grant in one owner-approved step and prints the credential once.

| Flag | Default | Description |
| --- | --- | --- |
| `--name NAME` (required) | — | Label, up to 100 characters. |
| `--type api_key\|cli` | `api_key` | `cli` for a CLI profile on another device; `api_key` for SDKs and scripts. |
| `--preset NAME` | — | Permission preset. `all` (or no scope flags) issues all access. |
| `--actions A,B` | — | Explicit permissions instead of a preset. |
| `--app A,B` | — | Exact apps. |
| `--swarm NAME` | — | Whole swarm, or narrow with `--app`. |
| `--app-prefix P- --max-apps N` | —, `5` | Sandbox scope. |
| `--route-domain DOMAIN` | — | Sandbox route domain. Needs `--app-prefix`. |
| `--keep-apps` | off | Keep sandbox apps when the grant ends. Needs `--app-prefix`. |
| `--secrets A,B` | none | Allowed secret names. |
| `--create-secrets A,B` | none | Secrets it may create if missing. |
| `--for D` / `--no-expiry` | `30d` | Lifetime. Mutually exclusive. |
| `--max-uses N` / `--unlimited` | `100` | Use limit. Mutually exclusive. |
| `--output FILE` | stdout | Write `{controllerUrl, credential, clientId}` JSON with mode `0600`. Refuses to overwrite (`SDK_CREDENTIAL_EXISTS`). |

`hostlier access token presets` lists presets.

### `hostlier access authorize`

Adds a grant to an existing device (find IDs with `clients list`).

```sh
hostlier access authorize --device DEVICE_ID --on local --scope actions \
  --actions servers.add --for 2h --max-uses 5
hostlier access authorize --device DEVICE_ID --on worker-1 --scope actions \
  --actions apps.deploy,apps.rollback --app api --secrets api-token --for 2h
```

| Flag | Default | Description |
| --- | --- | --- |
| `--device ID` (required) | — | Enrolled, unrevoked device. |
| `--on local\|HOST` (required) | — | Controller (`local`) or an enrolled fleet server. |
| `--scope actions\|deploy` | `actions` with `--preset` | Grant kind. |
| `--preset` / `--actions` | — | Permissions. |
| `--app`, `--swarm`, `--app-prefix`, `--max-apps`, `--route-domain`, `--keep-apps` | — | Target, as for `token create`. |
| `--secrets A,B` | none | Allowed secrets. |
| `--for D` / `--no-expiry` | required | Lifetime. |
| `--max-uses N` / `--unlimited` | `20` | Use limit. |
| `--key FILE` | — | Approve with a hardware key instead of the browser. |

### `hostlier access authorizations list | revoke ID`

Lists grants with scope, expiry and remaining uses; revokes one immediately, including pending work that depends on it.

### `hostlier access clients list | revoke ID`

Lists clients (no secrets). `revoke` disables the client, its grant, its OAuth tokens and its managed SSH account.

### `hostlier approval ID [--watch]`

Shows a pending or finished approval. `--watch` waits for your decision and then runs the exact approved request from this CLI.

### `hostlier approve CODE --key FILE [--url https://CONTROLLER]`

Approves a request with an OpenSSH FIDO hardware key in a trusted terminal, instead of the browser. The key must be enrolled (`security enroll`).

## Common pitfalls

**`HUMAN_APPROVAL_REQUIRED` or `SCOPE_DENIED`.** The request is outside your credential. `SCOPE_DENIED` "Request exceeds this deployment credential; obtain a new explicit grant" never falls through to owner approval for bounded credentials; issue a wider grant.

**Preset and actions together.** `INVALID_AUTHORIZATION` "Specify either a permission preset or explicit actions, not both".

**Misleading limit message.** `INVALID_AUTHORIZATION` for bad limits still says "1–100 uses, and a duration from one minute to eight hours". The actual limits are 1–10,000 uses and 1 minute to 365 days (or no expiry/unlimited).

**Volumes, cron and workflows.** Plans with persistent volumes need `apps.volumes`; cron jobs and scheduled functions/workflows need `apps.cron`; `kind: workflow` needs `workflows.run`. Plans with dependencies, custom networks or replacements of apps with networks or bound resources need all access.

**Host-only permissions.** `servers.*`, `fused.*` and `workflows.run` require `--on local`. Sandbox prefixes also require `--on local`.

**Expired approval.** `APPROVAL_UNAVAILABLE` "Approval is … or expired". Rerun the original command.

**Passkey or key revoked.** Grants approved by a revoked passkey stop working (`UNAUTHORIZED` "Approver authority is no longer available").

**Credential file leaks.** `--output` files and printed tokens grant real access. Store them as secrets in CI; revoke the client if one leaks.

## Related

- [Controller access](controller-access.md)
- [Connect your laptop](connect.md)
- [Swarms](swarms.md)
- [Server SSH](server-ssh.md)
- [Fused integration](fused.md)
