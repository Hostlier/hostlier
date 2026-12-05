# Deploy and update

`hostlier deploy` sends the app described in `.hostlier` to your controller. The controller shows you a plan, you approve it, and it rolls the app out with HTTPS. Run the same command again after every change to update the app.

## Before you start

- A [connected laptop](connect.md) with a selected server profile.
- A `.hostlier` file. Create one with [`hostlier init`](init.md) or write it by hand.
- DNS for your route pointing at the server, inside one of the server's [domains](domains.md).

## Quick start

From the Hostlier source directory, deploy the bundled example:

```sh
hostlier deploy --file examples/hello.hostlier --route hello.apps.example.com
```

For your own app, create `.hostlier` in the project directory:

```yaml
version: 1
name: analytics
image: ghcr.io/acme/analytics:1.0
port: 3000
route: analytics.apps.example.com
health:
  path: /health
env:
  NODE_ENV: production
secrets:
  API_KEY: $ANALYTICS_API_KEY
volumes:
  uploads:
    mount: /app/uploads
    size: 5Gi
```

Then:

```sh
export ANALYTICS_API_KEY=...   # read by the CLI, uploaded encrypted
hostlier validate             # offline check
hostlier plan                 # preview the controller plan
hostlier deploy               # review, approve, roll out
hostlier status analytics
hostlier logs analytics --follow
```

To update, change `.hostlier` (for example a new image tag) and run `hostlier deploy` again. `hostlier update` does the same thing.

## How it works

1. **Resolve.** The CLI reads `.hostlier`, resolves [variables](#deploy-time-variables) and secret values locally, and validates the whole project.
2. **Prepare the image.** Registry images resolve to an immutable digest. The controller tries to download the image first; if that fails, the CLI downloads it with your local Docker login and uploads it. Local build contexts and archives are built or packaged on your laptop and uploaded. See [Deploy local containers](container-deploy.md) and [Private images](private-images.md).
3. **Sync secrets.** Declared secret values are uploaded through the encrypted secret API. Plans contain only references.
4. **Plan and approve.** The controller returns a concrete plan. You approve it in the terminal or browser. There is no `--yes` for deployments; a [bounded deployment window](approvals-and-credentials.md) can pre-authorize repeated stateless deployments.
5. **Roll out.** Stateless apps start new capacity, wait for readiness, switch traffic, then stop the old version. Apps with volumes use stop/start so two copies never write the same data.
6. **Record.** Each successful deployment becomes a revision you can [roll back](app-lifecycle.md#roll-back) to.

The CLI follows progress. If you exit or pass `--detach`, the controller keeps going; reattach with `hostlier operation ID --watch`. Retried applies return the original operation. Interrupted jobs are marked for inspection and need renewed approval; they are never silently repeated.

**Readiness.** Without a `health` block, the readiness check is an HTTP GET to `/` on your port. The rollout fails if the app isn't ready in time.

**Routes.** A route is a hostname plus an optional path, such as `example.com/analytics`. The path prefix is passed to your app unless `proxy.stripPrefix: true`. Without a route, `deploy` asks for one.

## Properties

Version 1 top-level fields. Version 2 uses `source` and `endpoint` instead of `image`, `port` and `route`; see [schema](schema.md) and [Named endpoints](endpoints.md).

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` **(required)** | integer | — | `1` or `2` | Config format. |
| `name` **(required)** | string | — | `^[a-z][a-z0-9-]{0,62}$` | App name. |
| `image` **(required in v1)** | string | — | Up to 512 chars, `^[A-Za-z0-9][A-Za-z0-9._/:@-]*$` | Registry image. |
| `port` **(required in v1 services)** | integer | — | 1–65535 | Port your app listens on. |
| `route` | string | prompt | HTTPS host + optional path, max 2048 chars; host inside a server domain | Public address. `https://` prefix optional. |
| `health.path` | string | `/` | Starts with `/`; no spaces, `\`, `?` or `#` | HTTP readiness path. |
| `health.exec` | string list | — | Not combined with `path` | Command readiness probe. |
| `health.timeoutSeconds` | integer | runtime default | 0–600 | Readiness timeout. |
| `env` | map | — | Up to 128; names `^[A-Za-z_][A-Za-z0-9_]*$`; values ≤ 64 KiB | Plain environment variables. |
| `secrets` | map | — | Up to 128 | Secret environment variables. See below. |
| `volumes.NAME.mount` | string | — | Absolute, normalized, not `/`, unique | Mount path in the container. |
| `volumes.NAME.size` | string | — | `Ki`/`Mi`/`Gi`/`Ti` quantity, e.g. `5Gi` | Requested capacity. |
| `resources.cpu` | string | unlimited | `0.001`–`1024`, millicore precision | CPU limit per replica. |
| `resources.memory` | string | unlimited | Positive quantity, e.g. `512Mi` | Memory limit per replica. |
| `replicas` | integer | `1` | ≥ 0; max 1 with volumes | Desired replicas. |
| `proxy.stripPrefix` | boolean | `false` | Needs a non-root route path | Remove the route path before forwarding. |
| `sleepAfter` | duration | — | `1s`–`720h` | Sleep when idle. See [Scale and monitor](scale-and-monitor.md). |
| `on` | string | selected target | `local` or an enrolled host name | Default fleet host. |

### Secret values

```yaml
secrets:
  INLINE_TOKEN: "literal-value"
  API_KEY: $ANALYTICS_API_KEY
  EXISTING_TOKEN: secret://analytics-api-key
  LITERAL_DOLLAR: $$starts-with-a-dollar
```

| Form | Meaning |
| --- | --- |
| `literal` | The value itself. It stays in your file and may end up in source control. |
| `$VARIABLE` | One exported environment variable on the machine running the CLI. No `.env` loading, interpolation or shell. |
| `secret://NAME` | An existing controller secret. Nothing is uploaded. |
| `$$...` | Literal value starting with `$`. |

## Commands

| Command | Description |
| --- | --- |
| `hostlier validate` | Check the project offline. Contacts nothing. |
| `hostlier plan` | Ask the controller for a plan without deploying. Can upload secrets. |
| `hostlier deploy` | Plan, approve and roll out. |
| `hostlier update` | Same as `deploy`. |
| `hostlier operation ID --watch` | Reattach to a running operation. |

### `deploy` / `update` / `plan` flags

| Flag | Default | Description |
| --- | --- | --- |
| `--file FILE` | `.hostlier` | Project file. |
| `--route ADDRESS` | from file | Replace the primary route for this deployment. |
| `--var KEY=VALUE` | — | Set a variable. Repeatable. |
| `--var-file FILE` | — | YAML mapping or `.env` file of variables. Repeatable. |
| `--server NAME` | selected profile | Target controller. |
| `--on HOST` | `on:` or selected target | Target fleet host; `local` for the master. Not on `update`/`plan`. |
| `--swarm NAME` | from file | Existing swarm; must agree with the project. |
| `--architecture amd64\|arm64` | discovered | Target architecture for local builds. |
| `--package NAME` | saved selection | Use a local project package. |
| `--detach` | off | Return once the controller accepts the job. |

`validate` also takes `--domain HOSTNAME` to supply `hostlier.domain` offline.

## Common pitfalls

**Secrets uploaded by `plan`.** `plan` and `deploy` both upload declared secret values before planning. Only `deploy` changes the running app. Uploads need secret write permission; use-only credentials can't overwrite stored values.

**Bare secret names changed meaning.** A plain string in `secrets` is now a literal value. Older files that used bare stored names must change to `secret://NAME`.

**Missing variable or secret.** `VAR_REQUIRED: Missing required variable NAME (...)` or `VAR_REQUIRED: Missing environment variable KEY` for `$KEY`. Missing controller secrets fail with `SECRET_NOT_FOUND`. Values are never printed.

**Env and secret with the same name.** `INVALID_CONFIG: Environment name cannot also reference a secret`.

**Route outside your domains.** `UNSUPPORTED_DOMAIN: Route hostname is outside supported domains`. Add the domain with `hostlier domains add`.

**Route on the controller hostname.** `RESERVED_ROUTE: Controller hostname is reserved`.

**Route already in use.** `ROUTE_CONFLICT` names the other app. Choose another host or path.

**Route on a private app.** `--route requires public or internal exposure`; v2 also rejects routes on private apps: "Only public or internal services may declare a route".

**Prefix stripping on a root route.** `INVALID_CONFIG: Prefix stripping requires a non-root route path`.

**Volumes and replicas.** `INVALID_CONFIG: Persistent volumes support only one replica`.

**Volume size isn't a quota.** K3s local-path storage records the requested size but doesn't enforce it.

**App busy.** `APP_BUSY: Application has active operation`. Wait for it, or watch it with `hostlier operation ID --watch`.

**Plan went stale.** `STALE_PLAN: Plan expired or server changed; review new plan`. The CLI asks you to review the new plan.

**YAML features.** `.hostlier` must be one YAML document of at most 1 MiB, without aliases.

## Advanced

### Deploy-time variables

Any field can use `${{ var.NAME }}` or a built-in variable, including non-string fields like `port` and `replicas`:

```yaml
version: 2
name: ${{ var.APP }}
replicas: ${{ var.REPLICAS }}
vars:
  APP: analytics
  REPLICAS:
    type: int
    default: 1
  TAG:
    default: ${{ git.short_sha }}
  API_KEY:
    secret: true
source:
  image: ghcr.io/acme/analytics:${{ var.TAG }}
endpoint:
  exposure: public
  port: 3000
  route: https://${{ var.APP }}.${{ hostlier.domain }}
secrets:
  API_KEY: ${{ var.API_KEY }}
```

```sh
hostlier deploy --var-file deploy.yaml --var TAG=v1.4.2 --var REPLICAS=3
```

- **Precedence:** `--var` > `--var-file` (in order) > `HOSTLIER_VAR_<NAME>` > `vars.<NAME>.default` > interactive prompt. Non-interactive runs fail when a required variable has no value.
- **Declarations:** `vars.NAME` takes a shorthand default or `description`, `type` (`string`, `int`, `float`, `bool`, `list`, `map`, `any`), `required`, `secret` and `default`. `secret: true` variables can only be used inside `secrets:`. Values are limited to 64 KiB.
- **Built-ins:** `hostlier.server`, `hostlier.host`, `hostlier.domain`, `hostlier.swarm`, `hostlier.architecture`; `git.sha`, `git.short_sha`, `git.branch`, `git.tag`; `time.utc`, `time.date`, `time.unix`; `env.NAME`. Each fails with `VAR_UNAVAILABLE` when it can't be resolved (for example `git.*` outside a repository).
- **Escaping:** `$${{` gives a literal `${{`.

Everything resolves in the CLI before planning, so the plan shows concrete values and rollbacks don't need the flags again.

### Secret storage details

Hostlier names stored secrets per app, component and key, and encrypts them on the controller. Unchanged values reuse their revision; changed values create a new one for the next deployment. Deployed revisions keep their pinned secret revisions. Uploads aren't a transaction: a later failure leaves earlier uploads stored for retry.

### Multiple listeners and config files

For several HTTP/gRPC listeners, streaming and managed config files, see [Named endpoints and managed files](endpoints.md).

## Related

- [App lifecycle](app-lifecycle.md)
- [Domains and routes](domains.md)
- [Logs](logs.md)
- [Deploy local containers](container-deploy.md)
- [Databases and bindings](databases.md)
