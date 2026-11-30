# Deploy and update applications

[All guides](../../GUIDE.md)

For a first deployment from the Hostlier source directory, the included nginx example needs only a route under your configured domain:

```sh
hostlier deploy --file examples/hello.hostlier --route hello.apps.example.com
```

Both top-level `image` and version 2 `source.image` discover the receiving
controller's architecture, try downloading there first, and automatically fall
back to your local Docker login and upload if its registry access fails.
See [private images](private-images.md) for registry setup.

Create `.hostlier` in the current project directory:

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

Set `ANALYTICS_API_KEY` in the local shell, then deploy. Hostlier synchronizes it automatically; a separate `secret set` command is optional:

```sh
hostlier validate
hostlier plan
hostlier deploy
hostlier status analytics
hostlier logs analytics --follow
```

Secret declarations use flat strings:

```yaml
secrets:
  INLINE_TOKEN: "literal-value"
  API_KEY: $ANALYTICS_API_KEY
  EXISTING_TOKEN: secret://analytics-api-key
  LITERAL_DOLLAR: $$starts-with-a-dollar
```

A plain string is the value itself. `$VARIABLE` reads one exported environment variable from the machine running the CLI; it does not read the VPS environment, load `.env` files, interpolate strings or run shell commands. `$$` escapes a leading dollar. `secret://NAME` references an existing controller secret without uploading a value. Quote numeric values to keep them strings.

`validate` checks local sources offline. `plan`, `deploy`, and sidecar attachment synchronize declared values through the normal authenticated secret API before planning. Both `plan` and `deploy` can therefore create or update secret storage, but only deployment changes a running application. All local values and the complete project must validate before secret uploads begin. Missing, empty and oversized values fail without printing their contents. Uploads require secret write permission; restricted use-only or creation-only credentials cannot overwrite stored values. An all-access connection can synchronize them.

Hostlier assigns stable names per application, component and environment key. Values are encrypted on the controller, and plans contain references only. Unchanged values reuse their revision on an updated controller; changed values create a revision for the next deployment. Existing deployments and rollback history keep their pinned revisions. Failed later uploads or deployments leave earlier synchronized secrets stored for retry; uploads are not a multi-secret transaction. Literal values remain plaintext in the authored file and may enter source control or a Docker build context; `$VARIABLE` keeps the value out of that file.

**Migration:** application `secrets` entries that previously used bare stored names must become `secret://NAME`. Bare strings now mean literal values. Controller API projects and workflow/package secret references retain their existing reference-only contract.

## Deploy-time and magic variables

Any field in `.hostlier` — including non-string fields such as `port`, `replicas`, `proxy.stripPrefix`, `configs.*.mode`, `command`, `args`, and `resources` — can reference `${{ var.NAME }}` or built-in magic variables:

```yaml
version: 2
name: ${{ var.APP }}
replicas: ${{ var.REPLICAS }}
vars:
  APP: analytics
  PORT:
    type: int
    default: 3000
  REPLICAS:
    type: int
    default: 1
  TAG:
    default: ${{ git.short_sha }}
  API_KEY:
    secret: true
    description: upstream API key
source:
  image: ghcr.io/acme/analytics:${{ var.TAG }}
endpoint:
  exposure: public
  port: ${{ var.PORT }}
  route: https://${{ var.APP }}.${{ hostlier.domain }}
env:
  GIT_SHA: ${{ git.sha }}
  DEPLOYED_AT: ${{ time.utc }}
secrets:
  API_KEY: ${{ var.API_KEY }}
```

Pass values at `validate`, `plan`, `deploy`, `update`, or `sidecar attach` time:

```sh
hostlier app deploy \
  --var-file deploy.yaml \
  --var TAG=v1.4.2 \
  --var REPLICAS=3
```

- **Precedence:** `--var KEY=VALUE` > `--var-file FILE` (YAML mapping or `.env`, repeatable in merge order) > `HOSTLIER_VAR_<NAME>` environment variable > `vars.<NAME>.default` > interactive terminal prompt (hidden for `secret: true` or secret-only variables). Non-interactive runs fail when a required variable has no value.
- **Optional `vars:` block:** variables can be used ad-hoc (`${{ var.TAG }}`) or declared under top-level `vars:` with shorthand defaults (`APP: analytics`) or `description`, `type` (`string`, `int`, `float`, `bool`, `list`, `map`, `any`), `required`, `secret`, and `default`. Variables marked `secret: true` can only be referenced inside `secrets:` and are uploaded via the encrypted secret API rather than placed in plans.
- **Built-in magic variables:**
  - `${{ hostlier.server }}` — selected server profile name
  - `${{ hostlier.host }}` — selected fleet target host (`local` for the controller itself)
  - `${{ hostlier.domain }}` — controller's primary configured domain (or `--domain HOSTNAME` for offline `validate`)
  - `${{ hostlier.swarm }}` — selected `--swarm` name
  - `${{ hostlier.architecture }}` — target Linux architecture (`--architecture` or discovered from controller)
  - `${{ git.sha }}`, `${{ git.short_sha }}`, `${{ git.branch }}`, `${{ git.tag }}` — git metadata relative to the `.hostlier` file
  - `${{ time.utc }}`, `${{ time.date }}`, `${{ time.unix }}` — single-snapshot UTC timestamp for the invocation
  - `${{ env.NAME }}` — local shell environment variable
- **Escaping & determinism:** use `$${{` for a literal `${{`. All variables resolve locally in the CLI before validation, secret upload, and planning, so plans display the exact concrete values for approval and rollbacks remain deterministic without re-supplying flags.

Deployments and protected changes show a concrete plan and require approval. A matching [bounded deployment window](../email-device-auth.md#authorize-a-bounded-deployment-window) can authorize repeated stateless deployments without another prompt. There is no deployment `--yes` bypass. `--detach` returns after durable acceptance; the controller continues the job. Apply retries return the original operation. Interrupted jobs are marked for inspection and renewed approval rather than repeating uncertain mutations automatically.

`--file FILE` selects a project file, `--server NAME` selects a profile, and `--route ADDRESS` replaces the complete route for one plan/deployment. Routes support a hostname and optional path, such as `example.com/analytics`. Prefixes are preserved unless `proxy.stripPrefix: true` is set. Domain membership, reserved controller addresses, and overlapping routes are enforced by the controller.

Images resolve to immutable digests during preparation and planning. Updates with persistent volumes use a stop/start strategy to prevent simultaneous writers. Ordinary Docker volume sizes are requested capacity, not enforced quotas. Stop keeps the workload's containers, images, and data while its capacity remains stopped across restarts. Delete removes all containers owned by that application, including stopped older revisions, and releases image cache entries once no active app or plan needs them. Normal deletion retains data and hides the app from the default `hostlier list`; use `hostlier list --all` to inspect retained records. Explicit purge removes owned data.

Roll back to the revision immediately before the active deployment with `hostlier rollback NAME`, or choose a retained revision with `hostlier rollback NAME --revision ID`. Use `hostlier status NAME --json` to inspect revision history. The default requires a previous revision and pins its ID before plan review, including if a stale plan needs renewed approval. Each successful rollback creates a new revision, so another default rollback returns to the deployment that preceded it. Rollback restores application configuration and pinned secrets; it does not undo database or persistent-volume data changes.

Other commands include `list`, `update`, `start NAME`, `stop NAME`, `restart NAME`, `delete NAME`, `domains`, `clients`, and `controller logs`. Use `--json` for data output. Server-local administration uses the protected Unix socket.

For multiple HTTP/gRPC listeners, streaming transports and versioned config files, see [Named endpoints and managed files](endpoints.md).

Next: [Scale and monitor](scale-and-monitor.md) or [add a database](databases.md).
