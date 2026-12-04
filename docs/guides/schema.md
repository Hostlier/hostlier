# `.hostlier` Schema Reference

[All guides](../../GUIDE.md) · [Machine-readable JSON Schema](../../schema/hostlier.schema.json)

This document is the complete, self-contained specification for Hostlier project manifests (`.hostlier`, `hostlier.toml`, or `hostlier.json`). It is written so both developers and coding agents / LLMs without access to the Hostlier source code can author valid manifests accurately.

- **Machine-readable JSON Schema (Draft 2020-12):**
  `https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json`
- **Offline CLI access for editors & agents:**
  `hostlier schema` (prints the raw JSON Schema; use `--output hostlier.schema.json` to write it locally) and `hostlier skills show schema` (prints the concise Markdown guide)
- **Offline validation:**
  `hostlier validate --file .hostlier` (validates schema, types, bounds, and local paths without contacting a controller)

---

## File formats, limits, and `$schema`

| Property | Rule |
| --- | --- |
| Supported formats | YAML (`.hostlier`, `.yaml`, `.yml`), TOML (`*.toml`), JSON (`*.json`) |
| Document size limit | 1 MiB (both raw and after `vars` template expansion) |
| YAML restrictions | Single document only; **no YAML anchors/aliases**; max nesting depth 32; unknown fields are rejected (`KnownFields`) |
| Editor / LLM `$schema` | Optional top-level `$schema` string (max 1024 chars), stripped locally before planning. In YAML you may also add a comment header: `# yaml-language-server: $schema=https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json` |

---

## Choosing a manifest shape

Every `.hostlier` file selects one of six manifest shapes via `version` and `kind`:

| Manifest shape | `version` | `kind` | Use when |
| --- | --- | --- | --- |
| **Service / Worker (recommended)** | `2` | *(omitted)* | HTTP/gRPC apps, private services, background workers, multi-endpoint apps, sidecars, confined security, managed configs, Compose conversions |
| **Legacy Service** | `1` | *(omitted)* | Minimal single-container public HTTP app, or when using Kubernetes HPA `autoscaling` + `requests` |
| **Serverless Function** | `2` | `function` | Stateless HTTP/webhook/scheduled FaaS scaling `0..1` via `idleGateway`, with optional zero-Dockerfile Go/Minion runtimes and gateway `bearer`/`hmac` auth |
| **Durable Workflow** | `2` | `workflow` | Installed Go durable workflow package with optional HTTPS API (`api:`) and/or recurring `schedule:` |
| **Standalone Cron** | `2` | `cron` | Scheduled container job (`source.image` / `source.container`), outbound HTTP request (`http:`), or Go workflow (`source.workflow`) |
| **Memory Export** | `3` | `memory` | Confined host storage export over `webdav` and/or `s3` (memory controller) |

---

## Common scalar conventions

| Type | Pattern / Constraint | Examples |
| --- | --- | --- |
| **Identifier** (`name`, `swarm`, map keys for `endpoints`, `configs`, `volumes`, `binds`, `networks`, `dependencies`, `sidecars`, `exports`) | `^[a-z][a-z0-9-]{0,62}$` (cron names and workflow packages also cannot end in `-`) | `web`, `api-v2`, `pg-primary` |
| **Environment var name** (`env`, `secrets`, `bindings` keys) | `^[A-Za-z_][A-Za-z0-9_]*$` | `DATABASE_URL`, `LOG_LEVEL` |
| **Stored secret name** | `^[A-Za-z_][A-Za-z0-9_.-]{0,127}$` | `api-key`, `prod.stripe_secret` |
| **CPU quantity** (`resources.cpu`, `requests.cpu`) | Decimal string `0.001`–`1024` in `0.001` increments | `"0.25"`, `"0.5"`, `"1"`, `"2"` |
| **Memory / Storage size** (`resources.memory`, `volumes.*.size`, `dependencies.*.storage`, `tmpfs.*.size`) | `^[1-9][0-9]*(Ki\|Mi\|Gi\|Ti)$` | `64Mi`, `256Mi`, `2Gi`, `10Gi` |
| **Route** (`route`, `endpoint.route`, `api.route`) | Canonical HTTPS hostname or `hostname/path` (optional `https://` prefix, max 2048 chars; no query, fragment, `..`, or `//`; must fall under a controller-authorized domain) | `https://app.example.com`, `api.example.com/v1` |
| **Cron schedule** (`schedule`) | Standard 5-field cron or macros (`@hourly`, `@daily`, etc.); **no `TZ=` prefix and no `@every`** | `"0 7 * * 1-5"`, `"*/5 * * * *"` |
| **Time zone** (`timeZone`) | Named IANA zone (default `Etc/UTC`; `Local` is forbidden) | `Etc/UTC`, `America/New_York`, `Europe/London` |
| **Go duration** (`sleepAfter`, `idleTimeout`, `access.sessionTTL`, `backup.every`) | Go `time.ParseDuration` string | `5m`, `15m`, `24h`, `168h` |

---

## 1. Application Service or Worker (`version: 2`, no `kind`)

### Top-level fields

| Field | Type | Required | Default / Notes |
| --- | --- | --- | --- |
| `$schema` | `string` | No | JSON Schema URL for editor/LLM validation |
| `vars` | `object` | No | Deploy-time template variables (see [Variables & templating](#variables--templating-vars)) |
| `version` | `2` | **Yes** | Must be `2` |
| `name` | `identifier` | **Yes** | Unique app name on the target server |
| `swarm` | `identifier` | No | Logical K3s swarm grouping |
| `workload` | `"service" \| "worker"` | No | Default `"service"`. Workers must have `endpoint.exposure: none`, no `port`, no `cron`, and an explicit `health.exec`. |
| `source` | `object` | **Yes*** | Exactly one of `source.image` or `source.container` (*may be omitted when supplied by a CLI `package` hook) |
| `endpoint` | `Endpoint` | No | Single listener. Defaults to `{exposure: none}`. Do not mix contradictory `endpoint` and `endpoints`. |
| `endpoints` | `map<id, Endpoint>` | No | 1–16 named listeners (services only). Secondary routed endpoints require explicit `route`. |
| `primaryEndpoint` | `identifier` | No | Selects primary listener in `endpoints` (defaults to `http`, `main`, `default`, or first lexical key). Must be `public` or `internal` if any sibling endpoint is routed. |
| `proxy` | `{stripPrefix: bool}` | No | Strips non-root route prefix before proxying. Forbidden on root routes (`/`), native gRPC, and endpoints with `http`/`grpc` traffic policies. |
| `health` | `Health` | No | Readiness probe (`path` OR `exec`, plus `timeoutSeconds` 1–600). **Required `health.exec`** for `private` services, `worker`s, sidecars, and primary protocols other than `http`. |
| `command` | `string[]` | No | Literal OCI entrypoint argv (max 128 items, 8192 bytes each; never shell-split) |
| `args` | `string[]` | No | Literal OCI arguments argv (max 128 items, 8192 bytes each) |
| `shutdown` | `{graceSeconds: int}` | No | Termination grace window `1`–`600` (default `20`) |
| `replicas` | `int` | No | `>= 0`, default `1`. Apps with `volumes` or `binds` (primary or sidecar) are limited to `<= 1`. |
| `sleepAfter` | `duration` | No | Idle scale-to-zero (`1s`–`720h`). Requires a single-replica, stateless, public HTTP/1 service with no sidecars and no autoscaling. |
| `resources` | `{cpu, memory}` | No | Per-container limits. `resources.memory` is required when `security` is set. |
| `env` | `map<envName, string>` | No | Max 128 entries, 64 KiB each. Keys cannot collide with `secrets`, `bindings`, or `workflow.bindings`. |
| `secrets` | `map<envName, string>` | No | Max 128 entries. Values: `secret://NAME`, `$LOCAL_ENV`, `$$literal`, or literal (see [Secrets](#secrets)). |
| `configs` | `map<id, ConfigFile>` | No | Max 32 immutable read-only files per component, 64 KiB each, 256 KiB total plaintext per group. |
| `volumes` | `map<id, Volume>` | No | Max 128 persistent volumes (limits app to 1 replica). |
| `binds` | `map<id, BindMount>` | No | Max 128 server-local host path bind mounts (never uploads CLI files). |
| `networks` | `map<id, Network>` | No | Max 16 shared bridge networks (declared on owning app, never on sidecars). |
| `security` | `ContainerSecurity` | No | Confined nonroot security profile (K3s). |
| `dependencies` | `map<id, Dependency>` | No | Max 128 managed databases (`postgres`, `redis`, `neo4j`). |
| `bindings` | `map<envName, string>` | No | Max 128 bindings to dependency outputs or service/sidecar URLs. |
| `access` | `AccessPolicy` | No | Invite-only email & personal access token gating at the edge. |
| `cron` | `map<strictId, CronEntry>` | No | Service-attached scheduled jobs (services only; forbidden on workers). |
| `sidecars` | `map<id, Sidecar>` | No | Max 16 co-located containers sharing `127.0.0.1`. Names cannot be `app`, `files`, or `auth`. |
| `fused` | `FusedConnection` | No | Immutable Fused Engine app binding (`FUSED_ENGINE_GRPC_URL`, `FUSED_APP_ID`, `FUSED_APP_TOKEN`, optional `FUSED_ENGINE_URL`). |
| `workflow` | `DeploymentWorkflow` | No | Controller-side package steps executed around rollout. |
| `package` / `packages` | `string` / `map` | No | Local CLI package hooks and authoring settings (not sent to controller). |
| `image`, `port`, `route`, `namespaceImage`, `required` | scalar | No | Compatibility / advanced fields (`image`/`port`/`route` must match `source.image` and primary endpoint if also set). |

> **Note:** On `version: 2` services, explicit `requests` and `autoscaling` (HPA) are currently rejected by validation; those are supported on `version: 1` services (while `requests` is also accepted on `function`, `workflow`, and container/workflow `cron`).

---

## 2. Legacy Application Service (`version: 1`, no `kind`)

Use for simple single-container public HTTP services or when you need Kubernetes HPA CPU `autoscaling`.

- **Required:** `version: 1`, `name`, `image`, `port` (1–65535).
- **Optional:** `$schema`, `vars`, `swarm`, `route`, `proxy`, `health` (`path`, `timeoutSeconds` only — no `exec`), `replicas`, `sleepAfter`, `resources`, `requests`, `autoscaling`, `env`, `secrets`, `volumes`, `dependencies`, `bindings`, `access`, `workflow`, `fused`, `cron`.
- **Forbidden on v1:** `source`, `workload`, `endpoint`, `endpoints`, `primaryEndpoint`, `configs`, `binds`, `networks`, `security`, `sidecars`, `command`, `args`, `shutdown`, `health.exec`.

### `requests` and `autoscaling` (v1)

```yaml
version: 1
name: api
image: ghcr.io/acme/api:1.0
port: 8080
route: https://api.apps.example.com
replicas: 2
requests:
  cpu: "0.25"
  memory: 256Mi
resources:
  cpu: "1"
  memory: 512Mi
autoscaling:
  minReplicas: 2       # 1..100
  maxReplicas: 10      # minReplicas..100
  cpuTargetPercent: 70 # 1..100
```

- `requests` requires both `cpu` and `memory` on both `requests` and `resources`, with `requests <= resources`.
- `autoscaling` requires `version: 1`, no `volumes`/`sidecars`, explicit `requests` and `resources`, and `minReplicas <= replicas <= maxReplicas`.

---

## 3. Serverless Function (`version: 2`, `kind: function`)

Stateless single-endpoint FaaS workload scaling `0..1` via `idleGateway`.

- **Required:** `version: 2`, `kind: function`, `name`, `source` (one of `source.function`, `source.image`, or `source.container`).
- **Defaults applied automatically:**
  - `endpoint.exposure: public`, `endpoint.port: 8080`, `endpoint.protocol: http`
  - `idleTimeout: 5m` (bounded `1s`–`720h`; `sleepAfter` is an alias and must match if both are set)
  - `timeoutSeconds: 30` (bounded `1`–`300`)
  - `health.path: /healthz` (or `<FUNCTION_BASE_PATH>/healthz` / `<MINION_BASE_PATH>/healthz` when set in `env`)
- **Optional:** `$schema`, `vars`, `swarm`, `endpoint` (public HTTP only), `port`, `route`, `proxy`, `auth`, `access`, `idleTimeout`, `sleepAfter`, `timeoutSeconds`, `schedule`, `timeZone` (requires `schedule`), `health`, `command`, `args`, `shutdown`, `resources`, `requests`, `env`, `secrets`, `configs`, `security`, `dependencies`, `bindings`, `fused`, `package`, `packages`.
- **Forbidden:** `volumes`, `binds`, `networks`, `sidecars`, `endpoints`, `primaryEndpoint`, `autoscaling`, `cron`, `workflow`, `workload: worker`, `replicas != 1`.

### `source.function`

| Field | Type | Required | Values / Notes |
| --- | --- | --- | --- |
| `runtime` | `string` | **Yes** | `"go"` (static Go binary via `pkg/functionkit`), `"minion"` (Node 24 TS/JS handler), or `"container"` |
| `entry` | `string` | **Yes** | Project-relative path (Go package dir or TS/JS file) for `go`/`minion`, or image/context for `container` |
| `architecture` | `"amd64" \| "arm64"` | No | Optional target architecture |

### `auth` (Function gateway authentication, verified before wake)

| Field | Type | Notes |
| --- | --- | --- |
| `mode` | `"public" \| "bearer" \| "hmac"` | Default `"public"`. |
| `secret` | `string` | Stored secret name or `secret://NAME`. Required for `bearer` and `hmac`; forbidden for `public`. |
| `header` | `string` | HMAC signature header (default `X-Hostlier-Signature-256`). Only valid for `hmac`; forbidden for `public` and `bearer`. |

> **Compatibility with `access`:** `access.mode: invite` cannot be combined with `auth.mode: hmac`. When combined with `auth.mode: bearer`, `access.clients` must include `token`.

---

## 4. Durable Workflow (`version: 2`, `kind: workflow`)

Consolidated durable Go workflow deployment with optional HTTPS API and/or cron schedule.

- **Required:** `version: 2`, `kind: workflow`, `name`, `source.workflow`.
- **Optional:** `$schema`, `vars`, `swarm`, `schedule`, `timeZone` (requires `schedule`), `api`, `access` (requires `api.route`; incompatible with `api.auth.mode: hmac`), `secrets`, `resources`, `requests`.
- **Forbidden:** container `image`, `command`, `args`, `env`, `configs`, `security`, `shutdown`, `endpoint`/`endpoints`, `volumes`, `sidecars`, `dependencies`, `bindings`, `cron`, `auth`, `idleTimeout`, `timeoutSeconds`.

### `source.workflow`

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `package` | `strictIdentifier` | **Yes** | Installed Go workflow package name |
| `digest` | `string` | No | Optional 64-char lowercase SHA-256 hex digest pin |
| `input` | `any` (JSON) | No | Default input object passed to scheduled runs (< 64 KiB serialized) |
| `timeoutSeconds` | `int` | No | `1`–`86400` (default `3600`) |

### `api` (Workflow HTTPS API)

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `route` | `string` | **Yes** | Canonical HTTPS hostname or path route |
| `auth` | `object` | No | `{mode: "controller" \| "public" \| "bearer" \| "hmac", secret?, header?}`. Defaults to `mode: controller`. `secret` required for `bearer`/`hmac` (also pinned as `secrets.WORKFLOW_API_SECRET`). |
| `syncWaitSeconds` | `int` | No | `0`–`60` seconds to wait synchronously before returning HTTP 202 |
| `allowSignals` | `bool` | No | Expose signal endpoint |
| `allowCancel` | `bool` | No | Expose cancel endpoint |

---

## 5. Standalone Cron (`version: 2`, `kind: cron`)

All standalone cron manifests require `version: 2`, `kind: cron`, `name`, `schedule` (and optional `timeZone`, `swarm`, `vars`, `$schema`), plus **exactly one** target shape:

1. **Container cron:** `source` (`source.image` or `source.container`) + optional `command`, `args`, `env`, `secrets`, `configs`, `security`, `shutdown`, `resources`, `requests`.
2. **HTTP cron:** `http` (`url`, optional `method` [`GET`\|`POST`\|`PUT`\|`PATCH`\|`DELETE`\|`HEAD`, default `GET`], `headers` [max 32], `body` [max 64 KiB; forbidden on `GET`/`HEAD`], `timeoutSeconds` [1–300, default 30]) + optional `secrets`. No container fields allowed.
3. **Workflow cron:** `source.workflow` (`package`, optional `digest`, `input`, `timeoutSeconds`) + optional `resources`, `requests`. No container fields or `secrets` allowed.

### Service-attached `cron` (inside a service manifest)

Each entry under `cron.<job-name>` requires `schedule` (optional `timeZone`) and **exactly one** of:
- `command` (non-empty argv array) + optional `args` (inherits the service's image, env, secrets, configs, security, resources)
- `http` (`CronHTTP`)
- `workflow` (`CronWorkflow`)

---

## 6. Memory Export (`version: 3`, `kind: memory`)

Confined host storage export managed by a Hostlier memory controller. Accepts **only** `version: 3`, `kind: memory`, `name`, `exports` (plus optional `$schema`, `vars`). All workload fields are forbidden.

```yaml
version: 3
kind: memory
name: team-files
exports:
  shared:
    path: /srv/team-files   # canonical absolute host path on server, never "/"
    protocols: [webdav, s3] # 1-2 unique values: webdav, s3
    readOnly: false         # optional, default false
```

---

## Detailed object schemas

### `source`

Provide **exactly one** source key:

- `source.image`: OCI image reference (e.g. `ghcr.io/acme/app:1.0`, max 512 chars).
- `source.container`: local build or archive:
  - `context`: project-relative Docker build context directory (mutually exclusive with `archive`)
  - `dockerfile`: optional Dockerfile path relative to `context` (forbidden with `archive`)
  - `archive`: path to a prebuilt `docker save` tar archive (mutually exclusive with `context`)
  - `architecture`: optional `"amd64"` or `"arm64"` (omitted follows the target controller)
- `source.function`: only valid for `kind: function` (`runtime`, `entry`, optional `architecture`).
- `source.workflow`: only valid for `kind: cron` or `kind: workflow` (`package`, optional `digest`, `input`, `timeoutSeconds`).

### `endpoint` / `endpoints.<name>`

| Field | Type | Notes |
| --- | --- | --- |
| `exposure` | `"public" \| "internal" \| "private" \| "loopback" \| "none"` | **Required.** `public` = internet HTTPS; `internal` = VPN/VPC private-domain HTTPS; `private` = cluster-internal (primary endpoint only); `loopback` = `127.0.0.1` shared namespace (sidecars); `none` = no inbound port (workers). |
| `port` | `int` (`1`–`65535`) | Required for services; forbidden for `workload: worker`. |
| `route` | `string` | Only valid when `exposure` is `public` or `internal`. Required on secondary routed endpoints. |
| `protocol` | `"http" \| "https" \| "h2c" \| "grpc" \| "grpcs"` | Default `"http"`. Primary protocols other than `http` require `health.exec`. (`nginx-existing` rejects `h2c` and `h3`.) |
| `httpVersions` | `("h1" \| "h2" \| "h3")[]` | Unique client-to-edge HTTP versions. |
| `streaming` | `bool` | Enable unbuffered streaming (SSE / Streamable HTTP / duplex). |
| `websocket` | `bool` | Enable WebSocket upgrades (lowercase `websocket`; forbidden on `grpc`/`grpcs`). |
| `idleTimeoutSeconds` | `int` (`1`–`86400`) | Edge proxy idle I/O timeout. |
| `upstreamServerName` | `string` | Expected TLS SNI hostname for `https`/`grpcs` upstreams. |
| `consumers` | `identifier[]` | Max 64 authorized caller app names (only valid with `exposure: private`; cannot include self). |
| `http` | `HTTPPolicy` | Default-deny HTTP route allowlist (mutually exclusive with `grpc`; requires routed HTTP upstream; no `proxy.stripPrefix`). |
| `grpc` | `GRPCPolicy` | Default-deny gRPC method allowlist (mutually exclusive with `http`; requires routed `grpc`/`grpcs` upstream; no `proxy.stripPrefix`). |

### Traffic policies (`endpoint.http` and `endpoint.grpc`)

- **HTTP policy (`http.routes.<name>`):** 1–64 rules. Each rule requires:
  - `path`: exact, case-sensitive canonical absolute path within the endpoint's route scope (no wildcards).
  - `protocol`: `"http"` | `"websocket"` | `"sse"` | `"streamable-http"`.
  - `methods`: 1–8 unique uppercase verbs allowed for that protocol:
    - `http`: `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `OPTIONS`
    - `websocket`: `GET` (for `h1`) and/or `CONNECT` (for `h2`/`h3` extended CONNECT via Caddy 2.11.7+)
    - `sse`: `GET`, `OPTIONS`
    - `streamable-http`: `GET`, `POST`, `DELETE`, `OPTIONS`
  - Optional `httpVersions` (`["h1", "h2", "h3"]`) and `idleTimeoutSeconds` (`0`–`86400`).
  - Unlisted paths/methods return HTTP `403`. Include your `health.path` when applying an HTTP policy to a primary endpoint.
- **gRPC policy (`grpc.services.<pkg.Service>.methods.<Method>`):** 1–32 services, 1–64 methods per service, 256 total methods per endpoint. Both service and method objects accept optional `idleTimeoutSeconds` (`0`–`86400`; inherits method → service → endpoint). Unlisted RPCs return `PERMISSION_DENIED`.

### `access` (Visitor & token gating)

Available on services (v1/v2), `kind: function`, and `kind: workflow` (with `api.route`). Requires at least one routed (`public` or `internal`) endpoint.

```yaml
access:
  mode: invite                    # invite | public
  invites:                        # optional seed list (max 500 emails); revocations persist across deploys
    - ada@example.com
  sessionTTL: 168h                # optional, 5m..720h, default 168h
  clients: [browser, token]       # optional; defaults to [browser] for plain HTTP services,
                                  # [token] for gRPC, traffic-policy endpoints, functions, and workflow APIs.
                                  # gRPC endpoints require "token".
```

When `mode: public`, `invites`, `sessionTTL`, and `clients` must be omitted.

### `secrets`

Values under `secrets.<ENV_NAME>` must be strings (1–65536 bytes):

| Syntax | Behavior |
| --- | --- |
| `secret://NAME` | References an existing stored Hostlier secret by name (recommended). |
| `$LOCAL_ENV` | Reads `LOCAL_ENV` from the CLI's local environment and syncs it into an encrypted app-scoped secret before planning. |
| `$$value` | Escapes a leading `$` to store literal `$value`. |
| `"literal"` | Syncs the literal string into an encrypted app-scoped secret before planning (avoid committing credentials to Git). |

### `configs.<name>` (Immutable read-only files, v2)

| Field | Type | Notes |
| --- | --- | --- |
| `mount` | `string` | **Required.** Canonical absolute container path (not `/`, `/proc/*`, `/sys/*`, `/dev/*`; cannot overlap other configs, volumes, binds, or tmpfs). |
| `file` | `string` | Project-relative UTF-8 file snapshotted by the CLI (choose one of `file`, `content`, or `secret`). |
| `content` | `string` | Inline UTF-8 literal content (max 64 KiB, non-secret). |
| `secret` | `secretName` | Stored Hostlier secret mounted as a read-only file. |
| `mode` | `int` | Optional read-only permission bits (`0444` default, e.g. `0400` or `0444`). Write/execute bits are rejected. |

### `volumes.<name>`, `binds.<name>`, `networks.<name>`

- **`volumes.<name>`:** `{ mount: "/data", size: "5Gi", backup?: { every: "24h", retain: 7, destination?: "s3-prod" } }`. `backup.every` must be `1h`–`744h`, `retain` `1`–`100`.
- **`binds.<name>` (v2 apps only):** `{ source: "/srv/data", mount: "/app/data", readOnly?: true }`. `source` is an existing path on the server, never uploaded from the laptop.
- **`networks.<name>` (v2 apps only):** `{ internal?: false, aliases: ["api"], peers: { api: "my-api", db: "my-db" } }`. Every entry in `aliases` must appear in `peers` mapped to this app's `name`.

### `dependencies.<name>` and `bindings`

- **`dependencies.<name>`:**
  - `type`: `"postgres"` | `"redis"` | `"neo4j"`
  - Provision new: `source: provision`, `storage: "2Gi"`, optional `backup` (`postgres` and `redis` only; forbidden on `neo4j`).
  - Reuse existing: `source: existing`, `instance: "existing-db-name"` (no `storage` or `backup`).
- **`bindings.<ENV_NAME>`:**
  - PostgreSQL / Redis: `<dep>.url` (or `dependencies.<dep>.url`)
  - Neo4j: `<dep>.uri`, `<dep>.username`, `<dep>.password`
  - Peer / sidecar URLs (v2): `applications.<app-name>.url`, `sidecars.<sidecar-name>.url`

### `security` (Confined nonroot container, v2 K3s)

All of these fields are required together whenever `security` is present, and `resources.memory` must also be set:

```yaml
resources:
  cpu: "1"
  memory: 512Mi
security:
  runAsUser: 1000                # nonroot UID (1..4294967294)
  runAsGroup: 1000               # nonroot GID (1..4294967294)
  readOnlyRootFilesystem: true   # must be true
  noNewPrivileges: true          # must be true
  noSwap: true                   # must be true
  dropCapabilities: [ALL]        # must be [ALL]
  pidsLimit: 512                 # 16..4096
  seccompConfig: seccomp-profile # optional: name of a nonsecret entry in configs (SCMP_ACT_ERRNO JSON)
  appArmorProfile: hostlier-app  # optional: host-installed profile starting with "hostlier-"
  tmpfs:                         # optional: up to 4 mounts, each <= 1Gi
    /tmp:
      size: 256Mi
      mode: 01777                # optional (default 0700)
```

### `sidecars.<name>` (v2 apps only)

- Max 16 sidecars; names cannot be `app`, `files`, or `auth`.
- Sidecars share the primary's network namespace (`127.0.0.1`), must use distinct ports, must declare `exposure: loopback` or `exposure: none`, and must declare `health.exec`.
- Sidecars inherit `swarm` and `dependencies` from the parent and cannot declare their own `sidecars`, `replicas`, `dependencies`, `networks`, `cron`, `workflow`, or `kind`.

### `fused`

Binds an immutable Fused Engine app version and execution-token secret:

```yaml
fused:
  grpcUrl: https://engine.example.com       # https:// or grpcs:// (http/grpc only for loopback)
  engineUrl: https://engine-api.example.com # optional HTTP(S) origin
  appId: 550e8400-e29b-41d4-a716-446655440000
  tokenSecret: fused-app-token              # stored Hostlier secret name
```

Automatically injects `FUSED_ENGINE_GRPC_URL`, `FUSED_APP_ID`, optional `FUSED_ENGINE_URL` into `env`, and `FUSED_APP_TOKEN` into `secrets` (conflicts with manually set keys are rejected).

### `workflow` (Deployment package workflow graph)

Runs 1–32 server-installed controller package steps around rollout:

```yaml
workflow:
  product:                    # optional release metadata
    name: billing
    revision: "2026.12.01"
  productPolicy:              # optional retained capacity guardrails
    maxReplicas: 5
    allowZero: false
    maxCPU: 4
    maxMemoryBytes: 4294967296
  steps:
    - id: migrate
      package: db-migrator
      phase: beforeDeploy     # optional: beforeDeploy | afterSuccess
      # hook: project-deploy  # optional (requires phase: beforeDeploy)
      # lifecycle: managed    # optional (only when phase is omitted)
      needs: []               # direct predecessor step IDs
      config:
        target: prod
      secrets:
        DB_PASS: db-password
      inputs: {}              # map of alias -> "<neededStepId>.<outputKey>"
  bindings:                   # optional: map of ENV_NAME -> "<stepId>.<outputKey>"
    MIGRATION_VERSION: migrate.version
```

---

## Variables & templating (`vars`)

Any manifest may declare a top-level `vars` block (max 128 variables) and interpolate values with `${{ namespace.key }}`. The `vars` block is expanded and removed locally by the CLI before strict decoding.

- **Precedence:** `--var KEY=VALUE` > `--var-file FILE` (YAML or `.env`) > `HOSTLIER_VAR_<NAME>` env var > `default` > interactive prompt.
- **Typed whole-node expansion:** If an entire scalar is a single expression like `replicas: "${{ var.REPLICAS }}"`, Hostlier coerces it to the destination field's Go type (or the declared `vars.<NAME>.type`: `string`, `int`, `float`, `bool`, `list`, `map`, `any`, `yaml`).
- **Escaping:** Use `$${{ ... }}` to emit a literal `${{ ... }}`.
- **Built-in namespaces:**
  - `${{ var.NAME }}` — user variable (declared in `vars:` or ad-hoc)
  - `${{ env.NAME }}` — local CLI environment variable
  - `${{ hostlier.server }}`, `${{ hostlier.host }}`, `${{ hostlier.domain }}`, `${{ hostlier.swarm }}`, `${{ hostlier.architecture }}`
  - `${{ git.sha }}`, `${{ git.short_sha }}`, `${{ git.branch }}`, `${{ git.tag }}`
  - `${{ time.utc }}`, `${{ time.date }}`, `${{ time.unix }}`

```yaml
vars:
  TAG: latest                       # shorthand default
  REPLICAS:
    type: int
    default: 2
    description: Number of web replicas
  API_KEY:
    required: true                  # cannot combine required: true with default
    secret: true
```

---

## Complete copy-paste examples

### Public web service with Postgres, sidecar, configs, cron, and invite access

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json
version: 2
name: portal
swarm: core
source:
  image: ghcr.io/acme/portal:1.4.0
endpoint:
  exposure: public
  port: 3000
  route: https://portal.apps.example.com
  protocol: http
  websocket: true
  streaming: true
health:
  path: /healthz
  timeoutSeconds: 60
resources:
  cpu: "1"
  memory: 512Mi
env:
  NODE_ENV: production
secrets:
  SESSION_SECRET: secret://portal-session-secret
configs:
  app-config:
    file: config/prod.yaml
    mount: /app/config.yaml
dependencies:
  db:
    type: postgres
    source: provision
    storage: 5Gi
    backup:
      every: 24h
      retain: 7
bindings:
  DATABASE_URL: db.url
access:
  mode: invite
  invites:
    - admin@example.com
  sessionTTL: 168h
  clients: [browser, token]
cron:
  nightly-cleanup:
    schedule: "0 3 * * *"
    timeZone: Etc/UTC
    command: ["/app/portal", "cleanup"]
```

### Background worker (v2)

```yaml
version: 2
name: email-worker
workload: worker
source:
  container:
    context: .
    dockerfile: Dockerfile.worker
endpoint:
  exposure: none
health:
  exec: ["/app/worker", "healthcheck"]
  timeoutSeconds: 30
resources:
  cpu: "0.5"
  memory: 256Mi
secrets:
  SMTP_PASSWORD: secret://smtp-password
```

### Multi-endpoint HTTP + gRPC service with traffic policies

```yaml
version: 2
name: engine
source:
  image: ghcr.io/acme/engine:2.0.0
primaryEndpoint: http
endpoints:
  http:
    exposure: public
    port: 8080
    route: https://engine.apps.example.com
    protocol: http
    streaming: true
    websocket: true
    http:
      routes:
        health: { path: /health, protocol: http, methods: [GET] }
        mcp: { path: /mcp, protocol: streamable-http, methods: [GET, POST, DELETE] }
        socket: { path: /ws, protocol: websocket, methods: [GET] }
  grpc:
    exposure: public
    port: 50051
    route: https://grpc.engine.apps.example.com
    protocol: grpc
    idleTimeoutSeconds: 600
    grpc:
      services:
        engine.v1.EngineService:
          methods:
            Execute: {}
            StreamEvents:
              idleTimeoutSeconds: 3600
health:
  path: /health
```

### Serverless function (`kind: function`)

```yaml
version: 2
kind: function
name: stripe-webhook
source:
  function:
    runtime: go
    entry: ./cmd/webhook
endpoint:
  exposure: public
  route: https://api.apps.example.com/fn/stripe
auth:
  mode: hmac
  secret: secret://stripe-webhook-secret
  header: Stripe-Signature
idleTimeout: 5m
timeoutSeconds: 30
resources:
  cpu: "0.25"
  memory: 128Mi
```

### Durable workflow (`kind: workflow`)

```yaml
version: 2
kind: workflow
name: invoice-sync
source:
  workflow:
    package: invoice-sync-wf
    timeoutSeconds: 1800
    input:
      mode: incremental
schedule: "0 * * * *"
timeZone: Etc/UTC
api:
  route: https://workflows.apps.example.com/invoice-sync
  auth:
    mode: bearer
    secret: secret://invoice-sync-token
  syncWaitSeconds: 15
  allowSignals: true
  allowCancel: true
```

### Standalone HTTP cron (`kind: cron`)

```yaml
version: 2
kind: cron
name: heartbeat
schedule: "*/5 * * * *"
timeZone: Etc/UTC
http:
  method: POST
  url: https://status.example.com/ping
  headers:
    Content-Type: application/json
  body: '{"source":"hostlier"}'
  timeoutSeconds: 15
```

---

## Common LLM pitfalls to avoid

1. **`websocket` is all lowercase** (`endpoint.websocket: true`, not `webSocket`).
2. **Valid `endpoint.protocol` values** are `http`, `https`, `h2c`, `grpc`, `grpcs` — there is **no** `tcp`.
3. **Private services, workers, sidecars, and non-`http` primary endpoints require `health.exec`** (not `health.path`).
4. **Never pass `kind: service`** — services and workers omit `kind` entirely (`version: 2` + optional `workload: service | worker`).
5. **Do not use `requests` or `autoscaling` on `version: 2` services** — HPA autoscaling currently requires `version: 1`.
6. **Do not use `binds` or `networks` on `version: 1`** — they require `version: 2` applications.
7. **Always validate offline** with `hostlier validate --file .hostlier` before planning or deploying.
