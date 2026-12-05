# Fused integration

[Fused](https://usefused.com) is an integration layer: its Engine runs apps that call third-party services on your behalf. Hostlier connects to it in three ways. The controller holds an OAuth connection to a Fused Engine (`hostlier fused …`). An app can declare a `fused:` block so it receives its Engine address, app ID and execution token at runtime. And the controller can send sign-in emails through Fused instead of SMTP. Use this guide for Minion apps, apps that call Fused, and Fused email delivery. To expose a local app through Fused Bridge, see [Bridge tunnels](bridge-tunnels.md).

## Before you start

- A running controller and a saved login ([connect](connect.md)).
- A Fused account on the hosted Engine (`https://eng.usefused.com`, the default) or your own Engine's HTTPS origin.
- Configuring the controller's Engine URL needs an administrator (all-access) login.
- For Minion apps, read [Minion apps](minion.md) first; `hostlier deploy` in a Minion directory runs the Fused steps below for you.

## Quick start

Connect the controller to Fused. A browser opens for consent:

```sh
hostlier fused connect
hostlier fused status
```

Deploy a compiled Minion app. Its build writes `BUILD/artifact/hostlier-pending.json`:

```sh
hostlier fused provision default --file build/artifact/hostlier-pending.json
hostlier deploy --file build/artifact/.hostlier
```

`provision` asks for app-specific consent, stores the runtime token as a Hostlier secret and writes a bound `.hostlier` beside the pending file.

## How it works

- **Connections.** Each connection has a name (`default` if omitted) and belongs to the controller, not your laptop. The CLI never sees Engine tokens. Without `--client-id`, `connect` uses Engine's dynamic client registration and a one-time callback on `127.0.0.1` on your machine; the controller completes the exchange.
- **App consent.** `provision` sends the compiled manifest (`fused-access.json`) to Engine for consent bound to that app. Engine returns an app ID and a runtime token. The token goes straight into an encrypted Hostlier secret. `bind` writes the `.hostlier` again from an existing consent without another OAuth round trip.
- **Runtime injection.** A project with `fused:` gets these at deploy time:

  | Variable | Source |
  | --- | --- |
  | `FUSED_ENGINE_GRPC_URL` | `fused.grpcUrl` (trailing `/` removed) |
  | `FUSED_APP_ID` | `fused.appId` |
  | `FUSED_ENGINE_URL` | `fused.engineUrl`, if set |
  | `FUSED_APP_TOKEN` | secret named by `fused.tokenSecret` |

- **Runtime tokens for a family.** `fused token` mints a named token for an app family with an explicit operation allowlist and stores it directly as a secret.

## Properties

### `fused` (top level of `.hostlier`)

Usually written by `fused provision` / `fused bind`; you rarely author it by hand.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `grpcUrl` (required) | string | none | Origin only (no user info, query, fragment or path). `https://` or `grpcs://`; `http://`/`grpc://` only for a loopback IP. Port 1–65535. | Engine gRPC endpoint. |
| `appId` (required) | string | none | UUID | Immutable Fused app (version) ID. |
| `tokenSecret` (required) | string | none | `^[A-Za-z_][A-Za-z0-9_.-]{0,127}$` | Hostlier secret holding the execution token. |
| `engineUrl` | string | none | Origin only. `https://`; `http://` only for a loopback IP. | Engine HTTP origin. |

### Fused email delivery

Enrollment emails (controller `--auth-config FILE` or `HOSTLIER_AUTH_CONFIG`) and invite-only app sign-in codes (`/etc/hostlier/app-access.yaml`, under `email:`) share the same delivery block. Unknown keys are rejected; files must be owner-only.

```yaml
provider: resend            # resend or plunk sends via Fused; smtp sends directly
from: access@acme.dev
fused:
  tokenFile: fused-email.token   # or tokenEnv: FUSED_EMAIL_TOKEN
  # engineURL: https://eng.usefused.com
  # appFamilyID: 1b1a3e00-54c3-458f-92c2-d9522d083eab
```

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `provider` (required) | string | none | `resend`, `plunk` (through Fused) or `smtp` | Email provider. |
| `from` (required) | string | none | one bare address verified with the provider | Sender. |
| `fused.engineURL` | string | `https://eng.usefused.com` | HTTPS origin, no path/query/credentials | Engine to call. |
| `fused.appFamilyID` | string | `1b1a3e00-54c3-458f-92c2-d9522d083eab` | UUID | Fused email app family. |
| `fused.tokenEnv` | string | none | Set exactly one of `tokenEnv`/`tokenFile` | Environment variable holding the execution token. |
| `fused.tokenFile` | path | none | owner-only file, at most 8 KiB, relative to the config file | File holding the execution token. No spaces or newlines inside the token. |

Provider API keys stay in your Fused bucket; Hostlier only holds the execution token. Delivery never falls back to another provider.

## Commands

| Command | Description |
| --- | --- |
| `fused status` | Show connections, their status, buckets and the controller's Engine URL. `fused` and `fused list` do the same. |
| `fused config [--engine-url HTTPS_ORIGIN]` | Show, or (admin) set, the controller's default Engine URL. |
| `fused connect [NAME] [--engine-url URL] [--client-id ID --client-secret-ref SECRET]` | Connect via OAuth. |
| `fused provision NAME --file PENDING_JSON` | Get app consent, store the runtime token, write `.hostlier`. |
| `fused bind NAME --file PENDING_JSON` | Rewrite `.hostlier` from existing consent. |
| `fused token NAME --family-id UUID --secret-name SECRET --name TOKEN --allow OP[,OP]` | Mint a runtime token for an app family into a secret. |
| `fused refresh [NAME]` | Refresh the management OAuth grant. |
| `fused disconnect [NAME]` | Remove a connection. |

| Flag | Default | Description |
| --- | --- | --- |
| `--engine-url` | controller setting, else `https://eng.usefused.com` | Engine HTTPS origin. |
| `--client-id` | none (dynamic registration) | Pre-registered OAuth client. |
| `--client-secret-ref` | none | Controller secret holding that client's secret. |
| `--file` | none (required) | Path to `hostlier-pending.json`. |
| `--family-id` | none | App family UUID. |
| `--secret-name` | none | New secret to hold the token (`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`). |
| `--name` | none | Unique token name. |
| `--allow` | none | Comma-separated operations; at least one. |
| `--server` | current profile | Controller profile. |

Mutations use the normal owner approval flow.

## Common pitfalls

**Connecting twice.** `CONFLICT: Fused connection exists; disconnect it first`. Use `fused refresh`, or `fused disconnect` then `connect`.

**Provision before connect / consent.** `FUSED_OAUTH: Connect to Engine before provisioning a Minion token` or `Authorize this Minion with app-specific deployment consent first`. Run `fused provision` (not `bind`) first.

**OAuth window closed.** `OAuth connection timed out or was cancelled; reconnect to try again`. The callback listens only until the attempt expires; run the command again.

**Callback from another machine.** The callback is on `127.0.0.1` of the machine running the CLI. Open the authorization URL in a browser on that machine.

**Artifact and consent disagree.** `controller runtime consent does not match this compiled artifact`, or `INVALID_REQUEST: Use a compiled manifest for this connection's Engine and gRPC endpoint`. Rebuild, then run `fused provision` again.

**Secret name already taken.** `CONFLICT: Secret already exists; choose a new runtime-token secret` (or `Runtime-token secret already exists`). Pick a new `tokenSecret`/`--secret-name`.

**Token in `env`.** Putting `FUSED_APP_TOKEN` in `env` fails with "Fused execution tokens require a stored secret". Let `fused.tokenSecret` supply it.

**Hand-set Fused variables.** If `env`, `secrets` or `bindings` already define `FUSED_ENGINE_GRPC_URL`, `FUSED_APP_ID`, `FUSED_ENGINE_URL` or `FUSED_APP_TOKEN` with a different value, validation fails with "Fused connection conflicts with environment" (or `secret binding` / `dependency binding`). Remove them.

**Plain-HTTP Engine.** "Fused gRPC requires TLS except for loopback development". Only `127.0.0.1`/`::1` may use `http`/`grpc`; `localhost` by name is not accepted.

**Engine URL with a path.** `INVALID_REQUEST: Fused Engine URL must be a plain HTTPS origin such as https://eng.usefused.com`.

**Scoped login with a custom Engine.** `SCOPE_DENIED: Scoped credentials must use the controller's configured Fused Engine URL`. Ask an admin to run `fused config --engine-url`, or drop `--engine-url`.

**Missing runtime secret.** `FUSED_OAUTH: Runtime secret is missing; revoke the app in Fused Connected Apps`. Revoke it in Fused, then provision again.

**Email provider `fused`.** There is no `provider: fused`. The controller fails with "choose resend, plunk or smtp". Use `resend` or `plunk` with a `fused:` block. (The app-access error text "smtp or fused" refers to the delivery route, not the value.)

**Both token sources.** "choose either a credential environment variable or a credential file". Set only one.

## Advanced

- **Pre-registered OAuth clients.** Store the client secret as a controller secret (not app-owned), then `fused connect NAME --client-id ID --client-secret-ref SECRET`. App-owned secrets are refused (`SCOPE_DENIED`).
- **Several Engines.** Use named connections (`fused connect staging --engine-url https://engine.staging.example`).
- **Private Engine for email.** Set `fused.engineURL` and `fused.appFamilyID` to your own deployment.

## Related

- [Minion apps](minion.md)
- [Bridge tunnels](bridge-tunnels.md)
- [Invite-only apps](invite-access.md)
- [Approvals, devices and credentials](approvals-and-credentials.md)
