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
| Document size limit | at most 1 MiB (both raw and after `vars` template expansion) |
| Map limits | 128 entries each for `env`, `secrets`, `volumes`, `dependencies`, `bindings` |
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

## 1. Application service or worker (`version: 2`, no `kind`)

Guides: [Deploy](deploy.md) · [Endpoints](endpoints.md) · [Container deploy](container-deploy.md)

### Top-level properties

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` (**required**) | int | — | `2` | Schema version. |
| `name` (**required**) | identifier | — | `^[a-z][a-z0-9-]{0,62}$` | App name, unique on the server. |
| `$schema` | string | — | ≤ 1024 chars | Editor/LLM JSON Schema URL; stripped before planning. |
| `vars` | map | — | ≤ 128 variables | Deploy-time template variables. See [Variables](#variables--templating-vars). |
| `swarm` | string | — | `^[a-z][a-z0-9-]{0,62}$` | Logical group. See [`swarm`](#swarm). |
| `workload` | string | `service` | `service`, `worker` | Workers need `endpoint.exposure: none`, no `port`, no `cron` and an explicit `health.exec`. |
| `source` (**required**\*) | object | — | exactly one of `image`, `container` | See [`source`](#source). \*May be supplied by a CLI `package` hook. |
| `endpoint` | Endpoint | `{exposure: none}` | see [Endpoints](#endpoint--endpointsname) | Single listener. |
| `endpoints` | map&lt;id, Endpoint&gt; | — | 1–16 (services only) | Named listeners. Secondary routed endpoints need an explicit `route`. |
| `primaryEndpoint` | identifier | `http`, `main`, `default`, else first key | key of `endpoints` | Must be `public` or `internal` if a sibling endpoint is routed. |
| `proxy.stripPrefix` | bool | `false` | — | Strips a non-root route prefix. Forbidden on `/` routes, native gRPC and endpoints with traffic policies. |
| `health` | object | HTTP GET `/` on the app port | see [`health`](#health) | Readiness probe. |
| `command` | string[] | image entrypoint | ≤ 128 items, ≤ 8192 bytes each | Literal argv; never shell-split. |
| `args` | string[] | image cmd | ≤ 128 items, ≤ 8192 bytes each | Literal argv. |
| `shutdown.graceSeconds` | int | `20` | 1–600 | Termination grace window. |
| `replicas` | int | `1` | ≥ 0; ≤ 1 with `volumes` or `binds` | Desired replicas. |
| `sleepAfter` | duration | — | 1s–720h | Idle scale-to-zero. See [`sleepAfter`](#sleepafter-scale-to-zero). |
| `resources` | `{cpu, memory}` | — | CPU quantity / size | Per-container limits. `memory` required with `security`. |
| `env` | map&lt;envName, string&gt; | — | ≤ 128 entries, ≤ 64 KiB each | Keys cannot collide with `secrets`, `bindings` or `workflow.bindings`. |
| `secrets` | map&lt;envName, string&gt; | — | ≤ 128 entries | See [`secrets`](#secrets). |
| `configs` | map&lt;id, ConfigFile&gt; | — | ≤ 32 per component, 64 KiB each, 256 KiB total | Read-only files. See [`configs`](#configsname). |
| `volumes` | map&lt;id, Volume&gt; | — | ≤ 128 | Persistent volumes (limits to 1 replica). |
| `binds` | map&lt;id, BindMount&gt; | — | ≤ 128 | Server-local host path mounts. |
| `networks` | map&lt;id, Network&gt; | — | ≤ 16 | Shared bridge networks (not on sidecars). |
| `security` | object | — | all-or-nothing | See [`security`](#security). |
| `dependencies` | map&lt;id, Dependency&gt; | — | ≤ 128 | Managed `postgres`, `redis`, `neo4j`. |
| `bindings` | map&lt;envName, string&gt; | — | ≤ 128 | Dependency outputs or service/sidecar URLs. |
| `access` | object | — | see [`access`](#access) | Invite-only gating at the edge. |
| `cron` | map&lt;name, CronEntry&gt; | — | services only | Attached scheduled jobs. See [Service-attached `cron`](#service-attached-cron). |
| `sidecars` | map&lt;id, Sidecar&gt; | — | ≤ 16; not `app`, `files`, `auth` | See [`sidecars`](#sidecarsname). |
| `fused` | object | — | see [`fused`](#fused) | Fused Engine app binding. |
| `workflow` | object | — | 1–32 steps | Controller package steps around rollout. See [`workflow`](#workflow-deployment-steps). |
| `package` / `packages` | string / map | — | — | Local CLI package hooks and settings; never sent to the controller. See [`packages`](#packages). |
| `image`, `port`, `route` | scalar | — | must agree with `source.image` / primary endpoint | Compatibility shorthands. |

`requests` and `autoscaling` are rejected on `version: 2` services ("Explicit resource requests currently require version 1").

### `health`

Guide: [Endpoints](endpoints.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `path` | string | `/` | absolute; no spaces, `\`, `?`, `#` | HTTP GET probe on the app port. |
| `exec` | string[] | — | argv | Command probe. **Required** for `private` services, workers, sidecars and primary protocols other than `http`. Not on version 1. |
| `timeoutSeconds` | int | — | 0–600 | Probe timeout. |

With no `health` block, Hostlier probes HTTP GET `/` on the app port.

### `sleepAfter` (scale to zero)

Guide: [Autoscaling and scale to zero](autoscaling.md)

`sleepAfter` (1s–720h) is accepted only when the app has exactly one public HTTP endpoint (protocol `http`), one replica, no volumes, no sidecars, is not a worker, and has no `autoscaling`. Root and path routes are both allowed. Otherwise: "sleepAfter requires a single stateless HTTP service with one replica and no CPU autoscaler".

---

## 2. Legacy service (`version: 1`, no `kind`)

Guide: [Autoscaling and scale to zero](autoscaling.md)

- **Required:** `version: 1`, `name`, `image`, `port` (1–65535).
- **Optional:** `$schema`, `vars`, `swarm`, `route`, `proxy`, `health` (`path`, `timeoutSeconds`), `replicas`, `sleepAfter`, `resources`, `requests`, `autoscaling`, `env`, `secrets`, `volumes`, `dependencies`, `bindings`, `access`, `workflow`, `fused`, `cron`.
- **Forbidden:** `source`, `workload`, `endpoint`, `endpoints`, `primaryEndpoint`, `configs`, `binds`, `networks`, `security`, `sidecars`, `command`, `args`, `shutdown`, `health.exec`.

### `requests` and `autoscaling`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `requests.cpu` | CPU quantity | — | ≤ `resources.cpu` | Scheduler request. Version 1 only; needs both `requests` and `resources` CPU and memory. |
| `requests.memory` | size | — | ≤ `resources.memory` | Scheduler request. |
| `autoscaling.minReplicas` | int | — | 1–100 | Lower bound. |
| `autoscaling.maxReplicas` | int | — | `minReplicas`–100 | Upper bound. |
| `autoscaling.cpuTargetPercent` | int | — | 1–100 | HPA CPU target. |

`autoscaling` requires version 1, explicit `requests` and `resources`, no volumes or sidecars, and `minReplicas ≤ replicas ≤ maxReplicas`. At deploy time the controller also requires a retained product policy (`workflow.productPolicy`); without one it fails with `PRODUCT_POLICY` "Autoscaling requires an explicit retained product policy".

```yaml
version: 1
name: api
image: ghcr.io/acme/api:1.0
port: 8080
replicas: 2
requests: { cpu: "0.25", memory: 256Mi }
resources: { cpu: "1", memory: 512Mi }
autoscaling: { minReplicas: 2, maxReplicas: 10, cpuTargetPercent: 70 }
workflow:
  productPolicy: { maxReplicas: 10 }
```

---

## 3. Serverless function (`version: 2`, `kind: function`)

Guide: [Functions](functions.md)

Stateless single-endpoint workload scaling 0..1.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `source` (**required**) | object | — | one of `function`, `image`, `container` | Code source. |
| `source.function.runtime` | string | — | `go`, `minion`, `container` | Build runtime. |
| `source.function.entry` | string | — | project-relative path | Go package dir or TS/JS file. |
| `source.function.architecture` | string | controller's | `amd64`, `arm64` | Target arch. |
| `endpoint` | Endpoint | `{exposure: public, port: 8080, protocol: http}` | must be `public` with protocol `http` | Otherwise "kind: function requires public exposure and http protocol". |
| `idleTimeout` | duration | `5m` | 1s–720h | Idle shutdown. `sleepAfter` is an alias and must match. |
| `timeoutSeconds` | int | `30` | 1–300 | Request timeout. |
| `schedule` / `timeZone` | string | — / `Etc/UTC` | cron / IANA | Optional schedule; `timeZone` needs `schedule`. |
| `health.path` | string | `/healthz` (under `FUNCTION_BASE_PATH`/`MINION_BASE_PATH` when set) | — | Probe path. |
| `auth.mode` | string | `public` | `public`, `bearer`, `hmac` | Gateway auth checked before wake. |
| `auth.secret` | string | — | secret name or `secret://NAME` | Required for `bearer`/`hmac`; forbidden for `public`. |
| `auth.header` | string | `X-Hostlier-Signature-256` | — | `hmac` only. |

Also accepted: `$schema`, `vars`, `swarm`, `port`, `route`, `proxy`, `access`, `command`, `args`, `shutdown`, `resources`, `requests`, `env`, `secrets`, `configs`, `security`, `dependencies`, `bindings`, `fused`, `package`, `packages`. Forbidden: `volumes`, `binds`, `networks`, `sidecars`, `endpoints`, `primaryEndpoint`, `autoscaling`, `cron`, `workflow`, `workload: worker`, `replicas` other than 1.

---

## 4. Durable workflow (`version: 2`, `kind: workflow`)

Guide: [Go workflows](go-workflows.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `source.workflow.package` (**required**) | identifier | — | lowercase, not ending in `-` | Installed workflow package. |
| `source.workflow.digest` | string | — | 64-char lowercase SHA-256 hex | Version pin. |
| `source.workflow.input` | JSON | — | < 64 KiB | Default input for scheduled runs. |
| `source.workflow.timeoutSeconds` | int | `3600` | 1–86400 | Run timeout. |
| `schedule` / `timeZone` | string | — / `Etc/UTC` | cron / IANA | Recurring runs. |
| `api.route` | route | — | HTTPS route | Enables the HTTPS API. |
| `api.auth.mode` | string | `controller` | `controller`, `public`, `bearer`, `hmac` | API authentication. |
| `api.auth.secret` | string | — | secret name | Required for `bearer`/`hmac`. |
| `api.auth.header` | string | — | — | `hmac` signature header. |
| `api.syncWaitSeconds` | int | `0` | 0–60 | Wait before returning HTTP 202. |
| `api.allowSignals` / `api.allowCancel` | bool | `false` | — | Expose signal / cancel endpoints. |

Also accepted: `$schema`, `vars`, `swarm`, `access` (needs `api.route`), `secrets`, `resources`, `requests`. Forbidden: container fields (`image`, `command`, `args`, `env`, `configs`, `security`, `shutdown`), endpoints, `volumes`, `sidecars`, `dependencies`, `bindings`, `cron`, `auth`, `idleTimeout`, `timeoutSeconds`.

---

## 5. Standalone cron (`version: 2`, `kind: cron`)

Guide: [Cron](cron.md)

Requires `name`, `schedule` (optional `timeZone`, `swarm`, `vars`, `$schema`) and exactly one target:

1. **Container cron:** `source.image` or `source.container`, plus optional `command`, `args`, `env`, `secrets`, `configs`, `security`, `shutdown`, `resources`, `requests`.
2. **HTTP cron:** `http`, plus optional `secrets`. No container source, `command`, `env`, `configs`, `resources`, `requests` or `security`.
3. **Workflow cron:** `source.workflow`, plus optional `resources`, `requests`. No `command`, `args`, `env`, `secrets`, `configs`, `security` or `shutdown`.

Cron never accepts routing, health, replicas, sidecars, volumes, dependencies, `workflow` or `exports`.

### `http` (cron target)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `url` (**required**) | string | — | `http://` or `https://`, no credentials | Target URL. |
| `method` | string | `GET` | `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD` | HTTP method. |
| `headers` | map | — | ≤ 32 | Request headers. |
| `body` | string | — | ≤ 64 KiB; not on `GET`/`HEAD` | Request body. |
| `timeoutSeconds` | int | `0` (= 30 s) | 0–300 | Request timeout; `0` uses 30 seconds. |

### Service-attached `cron`

Each `cron.<job>` (name must start with a letter and end with a letter or digit) needs `schedule` (optional `timeZone`) and exactly one of `command` (+ optional `args`; inherits the service image, env, secrets, configs, security and resources), `http`, or `workflow`. Not allowed on workers, functions, workflows or memory projects.

---

## 6. Memory export (`version: 3`, `kind: memory`)

Guide: [Memory](memory.md)

Memory projects accept **only** `version`, `kind`, `name`, `exports` and `swarm: default` (plus `$schema` and `vars`, which the CLI strips first). A named swarm fails with "Named swarms currently require a K3s application"; any other field fails with "Memory projects accept only version, kind, name, exports and swarm: default".

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `exports` (**required**) | map&lt;id, Export&gt; | — | 1–32 | Exported host directories. |
| `exports.<id>.path` | string | — | canonical absolute existing host path, not `/` | Directory to export. |
| `exports.<id>.protocols` | string[] | — | 1–2 unique: `webdav`, `s3` | Access protocols. |
| `exports.<id>.readOnly` | bool | `false` | — | Read-only export. |

---

## Shared blocks

### `swarm`

Guide: [Swarms](swarms.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `swarm` | string | `default` swarm | `^[a-z][a-z0-9-]{0,62}$` | Logical group for selection and listing. Sidecars cannot set it ("Sidecars inherit the application's swarm"). |

### `source`

Guide: [Container deploy](container-deploy.md) · [Build](build.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `source.image` | string | — | OCI reference, ≤ 512 chars | Registry image. |
| `source.container.context` | string | — | project-relative dir; not with `archive` | Docker build context. |
| `source.container.dockerfile` | string | `Dockerfile` | relative to `context` | Dockerfile path. |
| `source.container.archive` | string | — | `docker save` tar; not with `context` | Prebuilt image archive. |
| `source.container.architecture` | string | controller's | `amd64`, `arm64` | Target arch. |
| `source.function` | object | — | `kind: function` only | See [Functions](#3-serverless-function-version-2-kind-function). |
| `source.workflow` | object | — | `kind: cron` / `kind: workflow` only | See [Workflows](#4-durable-workflow-version-2-kind-workflow). |

### `endpoint` / `endpoints.<name>`

Guide: [Endpoints](endpoints.md) · [Private domains](private-domains.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `exposure` (**required**) | string | `none` (when `endpoint` omitted) | `public`, `internal`, `private`, `loopback`, `none` | `public` internet HTTPS; `internal` VPN/private-domain HTTPS; `private` cluster-internal (primary only); `loopback` `127.0.0.1` (sidecars); `none` no inbound port. |
| `port` | int | — | 1–65535 | Required for services; forbidden on workers. |
| `route` | route | app hostname | `public`/`internal` only | Required on secondary routed endpoints. |
| `protocol` | string | `http` | `http`, `https`, `h2c`, `grpc`, `grpcs` | Upstream protocol. Non-`http` primaries need `health.exec`. `nginx-existing` proxy mode rejects `h2c`. |
| `httpVersions` | string[] | — | unique `h1`, `h2`, `h3` | Client-to-edge versions (`nginx-existing` rejects `h3`). |
| `streaming` | bool | `false` | — | Unbuffered SSE / streamable HTTP. |
| `websocket` | bool | `false` | not on `grpc`/`grpcs` | WebSocket upgrades. |
| `idleTimeoutSeconds` | int | — | 1–86400 | Edge idle timeout. |
| `upstreamServerName` | string | — | hostname | TLS SNI for `https`/`grpcs` upstreams. |
| `consumers` | identifier[] | — | ≤ 64; `private` only; not self | Allowed caller apps. |
| `http` / `grpc` | object | — | one of them | Traffic policy. See below. |

### Traffic policies (`endpoint.http`, `endpoint.grpc`)

Guide: [Traffic policies](traffic-policies.md)

Policies need a routed endpoint: allowed on `public` and `internal`, rejected on `private`, `loopback` and `none` ("Traffic policies require a public or internal endpoint"). Not combinable with `proxy.stripPrefix`.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `http.routes` | map | — | 1–64 routes per endpoint | Default-deny HTTP allowlist; others get `403`. |
| `http.routes.<n>.path` (**required**) | string | — | exact canonical absolute path in route scope | Matched path. |
| `http.routes.<n>.protocol` (**required**) | string | — | `http`, `websocket`, `sse`, `streamable-http` | Transport. |
| `http.routes.<n>.methods` (**required**) | string[] | — | 1–8 unique uppercase; `http`: GET HEAD POST PUT PATCH DELETE OPTIONS; `websocket`: GET (h1) / CONNECT (h2/h3); `sse`: GET OPTIONS; `streamable-http`: GET POST DELETE OPTIONS | Allowed verbs. |
| `http.routes.<n>.httpVersions` | string[] | — | `h1`, `h2`, `h3` | Per-route versions. |
| `http.routes.<n>.idleTimeoutSeconds` | int | inherits | 0–86400 | Idle timeout. |
| `grpc.services` | map | — | 1–32 services | Default-deny RPC allowlist; others get `PERMISSION_DENIED`. |
| `grpc.services.<svc>.methods` | map | — | 1–64 per service, 256 per endpoint | Allowed methods. |
| `…idleTimeoutSeconds` | int | inherits method → service → endpoint | 0–86400 | Idle timeout. |

### `access`

Guide: [Invite access](invite-access.md)

Accepted on services and workers without `kind` (version 1 and 2), `kind: function` and `kind: workflow` (needs `api.route`). Rejected on `cron` and `memory` ("access is not supported on kind: …"). Needs a routed endpoint. Cannot be combined with `auth.mode: hmac` or `api.auth.mode: hmac`; with function `auth.mode: bearer`, an explicit `clients` must include `token`.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `mode` | string | — | `invite`, `public` | `public` forbids the other fields. |
| `invites` | string[] | — | ≤ 500 emails | Seed list; revocations persist across deploys. |
| `sessionTTL` | duration | `168h` | 5m–720h | Browser session lifetime. |
| `clients` | string[] | `[browser]` for plain HTTP; `[token]` for gRPC, traffic-policy endpoints, functions and workflow APIs | `browser`, `token` | gRPC endpoints require `token`. |

### `secrets`

Guide: [Approvals and credentials](approvals-and-credentials.md)

Values are strings of 1–65536 bytes; ≤ 128 entries.

| Syntax | Behavior |
| --- | --- |
| `secret://NAME` | Existing stored secret (`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`). Recommended. |
| `$LOCAL_ENV` | Reads a local env var and syncs it into an app-scoped secret. |
| `$$value` | Literal `$value`. |
| `literal` | Syncs the literal into an app-scoped secret (avoid committing). |

### `configs.<name>`

Guide: [Container security](container-security.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `mount` (**required**) | string | — | absolute; not `/`, `/proc`, `/sys`, `/dev`; no overlap with configs, volumes, binds, tmpfs | Container path. |
| `file` / `content` / `secret` | string | — | exactly one; `content` ≤ 64 KiB | File source. |
| `mode` | int | `0444` | read bits only (e.g. `0400`) | Permissions. |

### `volumes.<name>`, `binds.<name>`, `networks.<name>`

Guide: [Databases](databases.md) · [Backup and recovery](backup-and-recovery.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `volumes.<n>.mount` / `.size` | string | — | absolute path / size | Persistent volume. Limits app to 1 replica. |
| `volumes.<n>.backup` | Backup | — | see [backup](#backup) | Scheduled backups. |
| `binds.<n>.source` / `.mount` | string | — | existing server path / container path | Host bind mount (v2 only). |
| `binds.<n>.readOnly` | bool | `false` | — | Read-only bind. |
| `networks.<n>.internal` | bool | `false` | — | No external egress. |
| `networks.<n>.aliases` / `.peers` | list / map | — | every alias must map to this app in `peers` | Shared bridge network (v2 only). |

### `dependencies.<name>` and `bindings`

Guide: [Databases](databases.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `type` (**required**) | string | — | `postgres`, `redis`, `neo4j` | Engine. |
| `source` (**required**) | string | — | `provision`, `existing` | New or reused instance. |
| `storage` | size | — | `provision` only | Disk size. |
| `instance` | string | — | `existing` only | Existing instance name. |
| `backup` | Backup | — | `provision` and not `neo4j` | See [backup](#backup). |
| `bindings.<ENV>` | string | — | `<dep>.url` (postgres/redis); `<dep>.uri`/`.username`/`.password` (neo4j); `applications.<app>.url`; `sidecars.<name>.url` | Injected env values. |

### `backup`

Guide: [Backup and recovery](backup-and-recovery.md)

Used by `volumes.*.backup` and `dependencies.*.backup` (provisioned, non-neo4j dependencies only; existing dependencies reject it).

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `every` (**required**) | duration | — | 1h–744h | Interval. |
| `retain` (**required**) | int | — | 1–100 | Copies kept. |
| `destination` | string | — | `^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$` | Named backup destination. |

### `security`

Guide: [Container security](container-security.md)

All-or-nothing: when `security` is present, every hardening field must be set as shown and `resources.memory` is required. Accepted on version 2 services/workers, functions and container cron. Rejected on version 1, `kind: workflow`, HTTP cron, workflow cron and memory.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `runAsUser` (**required**) | int | — | 1–4294967294 | Nonroot UID. |
| `runAsGroup` (**required**) | int | — | 1–4294967294 | Nonroot GID. |
| `readOnlyRootFilesystem` (**required**) | bool | — | `true` | Read-only root. |
| `noNewPrivileges` (**required**) | bool | — | `true` | Blocks privilege escalation. |
| `noSwap` (**required**) | bool | — | `true` | Disables swap. |
| `dropCapabilities` (**required**) | string[] | — | `[ALL]` | Drops all capabilities. |
| `pidsLimit` (**required**) | int | — | 16–4096 | Process limit. |
| `seccompConfig` | string | runtime default | name of a nonsecret `configs` entry with default-deny JSON | Custom seccomp. |
| `appArmorProfile` | string | runtime default | installed profile starting `hostlier-` | Custom AppArmor. |
| `tmpfs.<path>.size` | size | — | ≤ 1Gi; ≤ 4 mounts | Writable scratch. |
| `tmpfs.<path>.mode` | int (octal) | `0700` | `0`–`01777` | Directory permissions. |

### `sidecars.<name>`

Guide: [Sandbox sidecars](sandbox-sidecars.md)

At most 16; names cannot be `app`, `files` or `auth`. Sidecars share `127.0.0.1`, need distinct ports, `exposure: loopback` or `none`, and `health.exec`. They inherit `swarm` and `dependencies` and cannot set `swarm`, `sidecars`, `replicas`, `dependencies`, `networks`, `cron`, `workflow` or `kind`.

### `fused`

Guide: [Fused](fused.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `grpcUrl` (**required**) | string | — | `https://` or `grpcs://`; `http://`/`grpc://` only for a literal loopback IP | Engine gRPC URL → `FUSED_ENGINE_GRPC_URL`. |
| `appId` (**required**) | UUID | — | — | Engine app → `FUSED_APP_ID`. |
| `tokenSecret` (**required**) | string | — | stored secret name | Execution token → secret `FUSED_APP_TOKEN`. |
| `engineUrl` | string | — | `https://`; `http://` only for a literal loopback IP | HTTP origin → `FUSED_ENGINE_URL`. |

Manually set env or secret keys that clash with the injected names are rejected. A hostname such as `localhost` does not count as loopback.

### `workflow` (deployment steps)

Guide: [Products and workflows](products-and-workflows.md)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `product.name` / `product.revision` | string | — | — | Release metadata. |
| `productPolicy.maxReplicas` / `allowZero` / `maxCPU` / `maxMemoryBytes` | int / bool | — | — | Retained capacity guardrails (needed by `autoscaling`). |
| `steps` | list | — | 1–32 | Controller package steps. |
| `steps[].id` (**required**) | identifier | — | unique | Step ID. |
| `steps[].package` (**required**) | identifier | — | installed package | Package to run. |
| `steps[].phase` | string | — | `beforeDeploy`, `afterSuccess` | When the step runs. |
| `steps[].hook` | string | — | `project-deploy` (requires `phase: beforeDeploy`) | Package entry point; the package must provide the hook (`WORKFLOW_CAPABILITY`). |
| `steps[].lifecycle` | string | — | `managed`; only without `phase` | Managed lifecycle step. |
| `steps[].needs` | string[] | — | step IDs | Predecessors. |
| `steps[].config` / `secrets` / `inputs` | map | — | inputs: `"<step>.<output>"` | Step parameters. |
| `bindings.<ENV>` | string | — | `"<step>.<output>"` | Inject step outputs as env. |

### `packages`

Guide: [Package project](package-project.md)

`packages.<NAME>` holds local authoring settings for a package, resolved by the CLI against the package contract and never sent to the controller. Controller packages accept `config` (map), `secrets` (map of env → secret name) and `bindings` (map of env → binding).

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
5. **Do not use `requests` or `autoscaling` on `version: 2` services** — HPA autoscaling requires `version: 1` and a retained `workflow.productPolicy`.
6. **Do not use `binds` or `networks` on `version: 1`** — they require `version: 2` applications.
7. **Always validate offline** with `hostlier validate --file .hostlier` before planning or deploying.
