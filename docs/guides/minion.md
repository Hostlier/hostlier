# Minion apps

Minion is Hostlier's framework for small TypeScript apps built from typed server actions, with an optional React page and calls to Fused integrations. You develop locally with `hostlier minion dev`, then `hostlier deploy` builds and ships the app like any other Hostlier workload. Use Minion when you (or a coding agent) want a deterministic internal tool or API without writing a server or Dockerfile.

## Before you start

- The complete [Hostlier CLI archive](build.md), with its `minion/` directory kept beside the executable.
- Node.js 24 or newer and npm.
- To deploy: a connected server ([Connect your laptop](connect.md)) and Docker on the CLI machine for the image build.
- For Fused integrations: a Fused Engine app version and an execution token stored as a Hostlier secret. See [Fused integration](fused.md).
- Coding agents: `hostlier skills install minion` installs a Minion skill.

## Quick start

```sh
mkdir customers && cd customers
hostlier init --package minion          # add --ui for a React page
hostlier minion dev
```

`dev` prints a loopback URL (port 4317 by default). Call the starter action:

```sh
curl --json '{"name":"Ada"}' http://127.0.0.1:4317/api/actions/greet
```

Deploy:

```sh
hostlier plan
hostlier deploy --route customers.example.com
```

## How it works

- **Project files.** `hostlier init --package minion` creates the app and enrolls it under `packages.minion` in `.hostlier`. `minion.json` names the entry (`{ "entry": "app.ts" }`) and optionally a UI (`"ui": { "entry": "ui.tsx", "load": "load.ts" }`).
- **Local development.** `minion dev` installs the bundled framework if needed, serves the app, and rebuilds on file changes. If a rebuild fails, the last good version keeps serving. No controller or Docker is needed. Local runs read Fused credentials from your environment.
- **Pages.** With a UI and `load.ts`, the server runs the loader on each page request, calls actions in-process, and passes `{ data, actions }` to the default component in `ui.tsx`. After hydration, the same actions are called over same-origin HTTP. Loader results are embedded in the HTML, so return only what that visitor may see. Mark actions safe for page loads with `readOnly: true`.
- **API-only apps.** `GET /` returns the app name, the optional `description` from `minion.json`, and the routes of public actions.
- **Deploy.** From the app directory, `hostlier deploy` installs the Minion compiler if missing, builds a fresh image, checks that the packaged manifest matches the plan, asks for Fused consent when a new grant is needed (reusing matching grants), and then goes through the normal plan approval. The controller runs no TypeScript compiler and stores no provider keys.
- **Framework pinning.** The exact `@fused/minion` package is kept under `.minion/framework/`. Commit it with `package.json` and the lockfile. If your `.gitignore` excludes `.minion/` or `*.tgz`, add an exception.
- **Path prefixes.** A route can be a hostname (`apps.example.com`) or a hostname with a path (`apps.example.com/crm`). With a path, Hostlier sets `MINION_BASE_PATH`, actions and assets are served under it, and health checks answer on both `/healthz` and `PREFIX/healthz`.

## Properties

A deployed Minion is an ordinary service. The Minion-specific pieces are:

### `fused`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `grpcUrl` (required) | string | — | `https://` origin with no credentials or path; plain HTTP only for loopback | Fused Engine gRPC origin. |
| `appId` (required) | string | — | Immutable Engine app version UUID | App identity. |
| `tokenSecret` (required) | string | — | Existing Hostlier secret name | Engine execution token. Not a provider key or Engine management key. |
| `engineUrl` | string | — | HTTP(S) origin, no credentials or path; TLS except loopback | Engine HTTP origin, exposed as `FUSED_ENGINE_URL`. Needed for Unified Apps. |

### `minion.json`

| Property | Type | Default | Description |
| --- | --- | --- | --- |
| `entry` (required) | string | — | Server entry, e.g. `app.ts`. |
| `ui.entry` | string | — | React component file. |
| `ui.load` | string | — | Server loader file. |
| `description` | string | — | Shown on `GET /` for API-only apps. |
| `baseImage` | string | pinned Node image | Override the base image. |

## Commands

| Command | Description |
| --- | --- |
| `hostlier init --package minion [--ui]` | Create an app. |
| `hostlier minion install` | Install the bundled framework into the app. |
| `hostlier minion dev [CONFIG]` | Run locally with reload. |
| `hostlier minion prepare [CONFIG]` | Generate Fused contract types for editor autocomplete. |
| `hostlier minion build [CONFIG]` | Produce a Docker build context (and deployment metadata if a route is set). |
| `hostlier deploy` | Build and deploy. |

| Flag | Default | Description |
| --- | --- | --- |
| `CONFIG` or `--file CONFIG` | `minion.json` | App config. |
| `--port PORT` (dev) | `4317` | Listen port. `0` picks a free port. |
| `--directory DIR` (install) | current directory | App directory. |
| `--file PACKAGE.tgz` (install) | bundled | Framework archive. |
| `--route ADDRESS` (deploy) | from `.hostlier` | Public address. |

## Common pitfalls

**Deploying with `--file`.** `--file` skips the Minion build and deploys a prepared project directly. Run `hostlier deploy` without it from the app directory.

**Fused validation errors.** `Fused requires an immutable app UUID and stored execution-token secret name`; `Fused gRPC requires TLS except for loopback development`; `Fused requires a gRPC origin without credentials or paths`; `Fused connection conflicts with environment` (or with a secret or dependency binding). Remove manual `FUSED_*` variables that clash with the `fused` block.

**Private Fused contracts.** Sign in with `fused-cli` for the configured Engine or set `FUSED_API_KEY` before `deploy` or `prepare`.

**Leaking data through the page.** Loader output is in the HTML. Check authorization in actions and loaders.

**Fresh checkout won't install.** The framework archive under `.minion/framework/` was ignored by git. Commit it.

**Token revocation.** Deleting the workload does not revoke a shared Engine token. Rollbacks need the old Engine version and token to still work. Coordinate token rotation in Fused.

## Advanced

### Deploy a prebuilt image

```yaml
version: 2
name: customers
source:
  image: registry.example.com/customers:1.0.0
endpoint:
  exposure: public
  port: 8080
  route: customers.example.com
health:
  path: /healthz
fused:
  grpcUrl: https://engine.example.com:443
  appId: 11111111-2222-3333-4444-555555555555
  tokenSecret: customers-engine-token
env:
  MINION_ORIGIN: https://customers.example.com
```

```sh
hostlier secret set customers-engine-token
hostlier validate && hostlier plan && hostlier deploy
```

Or run `hostlier minion build` and point `source.container.context` at the output to have the CLI build and upload it. See [Deploy local containers](container-deploy.md). Each sidecar can declare its own `fused` connection.

### Framework features

- **Auth presets** in `@fused/minion/auth`: `bearerTokenAuth`, `basicAuth`, `cookieSessionAuth` (signed `HttpOnly` cookies) and `combineAuth`.
- **Streaming**: `defineStreamAction` on the server and `createStreamClient` in the browser stream server-sent events. `streamOperation` consumes streamed Engine results.
- **Webhooks**: `webhooks: { receiver, handlers }` with `defineWebhook` subscribes to Engine's webhook stream with ack/nack and reconnect.
- **Unified Apps**: `defineUnifiedApps`, `defineUnifiedApp` or `callUnifiedApp` call Engine's `POST /v1/apps/{appId}/executions` with the execution token. Requires `fused.engineUrl`.
- Not yet available: `fused.db`, Engine-worker snapshot/replay, and exposing Minion actions back to Engine over Bridge.

### Examples

The [Ollama Chat example](../../examples/ollama-chat/README.md) is a Minion browser app backed by the [Ollama agent](../../examples/ollama-agent/README.md).

## Related

- [Fused integration](fused.md)
- [Functions](functions.md) — `runtime: minion` for single-handler functions
- [Project package hooks](package-project.md)
- [Deploy local containers](container-deploy.md)
- [Coding-agent skills](coding-agents.md)
