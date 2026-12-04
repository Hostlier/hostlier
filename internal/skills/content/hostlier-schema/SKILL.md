---
name: hostlier-schema
description: Complete offline schema reference for .hostlier, hostlier.toml, and hostlier.json manifests across all workload kinds (service, worker, function, workflow, cron, memory).
---

# `.hostlier` Schema Reference

Complete schema for Hostlier project manifests (`.hostlier` YAML, `hostlier.toml`, or `hostlier.json`). Works offline without access to the Hostlier source code.

- Machine-readable JSON Schema (Draft 2020-12):
  `https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json`
  Offline CLI command: `hostlier schema` (or `hostlier schema --output hostlier.schema.json [--force]`)
- YAML editor/LLM header:
  `# yaml-language-server: $schema=https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json`
  (Top-level `$schema: "..."` is also accepted and stripped locally before planning.)
- Offline validation: `hostlier validate --file .hostlier`
- Document limits: <= 1 MiB (raw and expanded), single document, no YAML anchors/aliases, max depth 32, unknown fields rejected.

## Manifest shapes (`version` + `kind`)

| Shape | `version` | `kind` | Required fields |
| --- | --- | --- | --- |
| **Service / Worker (v2)** | `2` | *(omit)* | `version`, `name`, `source` (unless CLI `package` supplies it) |
| **Legacy Service (v1)** | `1` | *(omit)* | `version`, `name`, `image`, `port` (supports `requests` + HPA `autoscaling`) |
| **Serverless Function** | `2` | `function` | `version`, `kind`, `name`, `source` (`function`, `image`, or `container`) |
| **Durable Workflow** | `2` | `workflow` | `version`, `kind`, `name`, `source.workflow` |
| **Standalone Cron** | `2` | `cron` | `version`, `kind`, `name`, `schedule`, plus one of `source` (container), `http`, or `source.workflow` |
| **Memory Export** | `3` | `memory` | `version`, `kind`, `name`, `exports` (no other workload fields allowed) |

Never set `kind: service` — services and workers omit `kind`.

## Scalar rules

- **Identifiers** (`name`, `swarm`, map keys): `^[a-z][a-z0-9-]{0,62}$` (cron keys & workflow packages cannot end with `-`).
- **Env names** (`env`, `secrets`, `bindings` keys): `^[A-Za-z_][A-Za-z0-9_]*$`.
- **Secret names**: `^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`.
- **CPU**: decimal string `"0.001"`–`"1024"` in `0.001` steps (e.g. `"0.5"`, `"1"`).
- **Memory / Storage**: `^[1-9][0-9]*(Ki|Mi|Gi|Ti)$` (e.g. `128Mi`, `2Gi`).
- **Routes**: canonical HTTPS hostname or `hostname/path` (optional `https://`, no query/fragment/`..`/`//`).
- **Cron `schedule`**: 5-field cron or `@hourly`/`@daily`/etc. (no `TZ=` prefix, no `@every`). `timeZone` defaults to `Etc/UTC` (`Local` is forbidden).

## Service / Worker (`version: 2`, no `kind`)

Top-level fields:
- `vars`, `$schema`, `version: 2`, `name`, `swarm`
- `workload`: `service` (default) | `worker` (workers must use `endpoint.exposure: none`, no `port`, no `cron`, and `health.exec`)
- `source`: `{ image: "ref" }` OR `{ container: { context: ".", dockerfile?: "Dockerfile", architecture?: "amd64|arm64" } }` OR `{ container: { archive: "app.tar", architecture?: "amd64|arm64" } }`
- `endpoint`: `{ exposure: "public|internal|private|loopback|none", port?: 1..65535, route?: "https://...", protocol?: "http|https|h2c|grpc|grpcs", httpVersions?: ["h1","h2","h3"], streaming?: bool, websocket?: bool, idleTimeoutSeconds?: 1..86400, upstreamServerName?: "host", consumers?: [app], http?: HTTPPolicy, grpc?: GRPCPolicy }`
- `endpoints`: map of 1–16 named `endpoint` objects; `primaryEndpoint` selects primary (defaults to `http`, `main`, `default`, or first lexical key; must be `public`/`internal` if any sibling is routed; secondary routed endpoints require explicit `route`; `exposure: private` only on primary).
- `proxy`: `{ stripPrefix: bool }` (forbidden on `/`, native gRPC, and endpoints with `http`/`grpc` traffic policies)
- `health`: `{ path: "/health", timeoutSeconds?: 1..600 }` OR `{ exec: ["cmd", "arg"], timeoutSeconds?: 1..600 }`. Private services, workers, sidecars, and primary protocols other than `http` **require `health.exec`**.
- `command`: `string[]` (OCI entrypoint, no shell), `args`: `string[]`, `shutdown`: `{ graceSeconds: 1..600 }` (default 20)
- `replicas`: `int >= 0` (default 1; max 1 when `volumes` or `binds` exist)
- `sleepAfter`: Go duration `1s`–`720h` (single-replica, stateless, public HTTP/1 service without sidecars or autoscaling)
- `resources`: `{ cpu?: "0.5", memory?: "256Mi" }` (note: `requests` and `autoscaling` are only supported on `version: 1` services)
- `env`: `map<ENV, string>` (max 128, 64 KiB each; no collisions with `secrets`, `bindings`, or `workflow.bindings`)
- `secrets`: `map<ENV, string>` — values are `secret://NAME` (stored secret), `$LOCAL_ENV` (synced from CLI env), `$$...` (escaped `$`), or literal string
- `configs`: `map<id, { mount: "/abs/path", file?: "rel/path", content?: "text", secret?: "secret-name", mode?: 0444 }>` (max 32, 64 KiB each, 256 KiB plaintext per group, read-only modes only)
- `volumes`: `map<id, { mount: "/abs/path", size: "2Gi", backup?: { every: "1h..744h", retain: 1..100, destination?: "id" } }>`
- `binds`: `map<id, { source: "/srv/path", mount: "/container/path", readOnly?: bool }>` (v2 apps only; server-local paths)
- `networks`: `map<id, { internal?: bool, aliases: [dns], peers: { alias: appName } }>` (v2 apps only; every alias must map to this app's `name` in `peers`)
- `dependencies`: `map<id, { type: "postgres|redis|neo4j", source: "provision", storage: "2Gi", backup?: ... } | { type: ..., source: "existing", instance: "name" }>` (`backup` forbidden on `neo4j` and `existing`)
- `bindings`: `map<ENV, "<dep>.url | <dep>.uri | <dep>.username | <dep>.password | applications.<app>.url | sidecars.<name>.url">`
- `access`: `{ mode: "invite|public", invites?: [email] (max 500), sessionTTL?: "5m..720h" (default 168h), clients?: ["browser","token"] }` (requires routed endpoint; gRPC requires `token`; when `mode: public`, omit other fields)
- `security`: `{ runAsUser: 1..4294967294, runAsGroup: 1..4294967294, readOnlyRootFilesystem: true, noNewPrivileges: true, noSwap: true, dropCapabilities: ["ALL"], pidsLimit: 16..4096, seccompConfig?: "config-key", appArmorProfile?: "hostlier-*", tmpfs?: { "/tmp": { size: "<=1Gi", mode?: 01777 } } }` (requires `resources.memory`)
- `sidecars`: `map<id, Sidecar>` (max 16; names cannot be `app`, `files`, `auth`; `exposure: loopback|none` only; requires `health.exec`; distinct ports; no nested `sidecars`/`replicas`/`dependencies`/`networks`/`cron`/`workflow`/`swarm`)
- `cron`: `map<strictId, { schedule, timeZone?, command (+ args?) | http | workflow }>` (services only)
- `fused`: `{ grpcUrl: "https://...", engineUrl?: "https://...", appId: "uuid", tokenSecret: "secret-name" }`
- `workflow`: `{ product?: { name, revision }, productPolicy?: { maxReplicas, allowZero?, maxCPU?, maxMemoryBytes? }, steps: [{ id, package, phase?: "beforeDeploy|afterSuccess", hook?: "project-deploy", lifecycle?: "managed", needs?: [id], config: {}, secrets?: {}, inputs?: {} }], bindings?: { ENV: "step.output" } }`
- `package` / `packages`: local CLI package hooks and authoring settings

### Traffic policies (`endpoint.http` and `endpoint.grpc`)

- `http.routes.<id>`: `{ path: "/exact", protocol: "http|websocket|sse|streamable-http", methods: [...], httpVersions?: ["h1","h2","h3"], idleTimeoutSeconds?: 0..86400 }`. Allowed verbs: `http` (`GET,HEAD,POST,PUT,PATCH,DELETE,OPTIONS`), `websocket` (`GET` for `h1`, `CONNECT` for `h2`/`h3`), `sse` (`GET,OPTIONS`), `streamable-http` (`GET,POST,DELETE,OPTIONS`). Unlisted paths/methods return 403.
- `grpc.services.<pkg.Service>`: `{ idleTimeoutSeconds?, methods: { <Method>: { idleTimeoutSeconds? } } }` (1–32 services, 1–64 methods/service, 256 total). Unlisted RPCs return `PERMISSION_DENIED`.

## Serverless Function (`version: 2`, `kind: function`)

- Required: `version: 2`, `kind: function`, `name`, `source` (`source.function: { runtime: "go|minion|container", entry: "...", architecture? }`, `source.image`, or `source.container`).
- Defaults: `endpoint.exposure: public`, `endpoint.port: 8080`, `endpoint.protocol: http`, `idleTimeout: 5m` (`1s`–`720h`; `sleepAfter` is an alias), `timeoutSeconds: 30` (`1`–`300`), `health.path: /healthz` (or `<FUNCTION_BASE_PATH>/healthz`).
- Optional: `swarm`, `endpoint` (public HTTP only), `port`, `route`, `proxy`, `auth: { mode: "public|bearer|hmac", secret?, header? }` (default HMAC header `X-Hostlier-Signature-256`), `access` (incompatible with `auth.mode: hmac`), `schedule` + `timeZone`, `health`, `command`, `args`, `shutdown`, `resources`, `requests`, `env`, `secrets`, `configs`, `security`, `dependencies`, `bindings`, `fused`.
- Forbidden: `volumes`, `binds`, `networks`, `sidecars`, `endpoints`, `autoscaling`, `cron`, `workflow`, `replicas != 1`.

## Durable Workflow (`version: 2`, `kind: workflow`)

- Required: `version: 2`, `kind: workflow`, `name`, `source: { workflow: { package, digest?, input?, timeoutSeconds?: 1..86400 } }`.
- Optional: `swarm`, `schedule` + `timeZone`, `api: { route, auth?: { mode: "controller|public|bearer|hmac", secret?, header? }, syncWaitSeconds?: 0..60, allowSignals?: bool, allowCancel?: bool }`, `access` (requires `api.route`; incompatible with `api.auth.mode: hmac`), `secrets`, `resources`, `requests`.
- Forbidden: `image`, `command`, `args`, `env`, `configs`, `security`, `shutdown`, `endpoint`/`endpoints`, `volumes`, `sidecars`, `dependencies`, `bindings`, `cron`, `auth`, `idleTimeout`, `timeoutSeconds`.

## Standalone Cron (`version: 2`, `kind: cron`)

Required: `version: 2`, `kind: cron`, `name`, `schedule` (optional `timeZone`, `swarm`), plus exactly one target:
- Container: `source` (`image` or `container`) + optional `command`, `args`, `env`, `secrets`, `configs`, `security`, `shutdown`, `resources`, `requests`.
- HTTP: `http: { url, method?: "GET|POST|PUT|PATCH|DELETE|HEAD", headers?, body? (no body on GET/HEAD), timeoutSeconds?: 1..300 }` + optional `secrets`.
- Workflow: `source: { workflow: { package, digest?, input?, timeoutSeconds? } }` + optional `resources`, `requests`.

## Memory Export (`version: 3`, `kind: memory`)

Accepts only `version: 3`, `kind: memory`, `name`, `exports: { <id>: { path: "/abs/host/path", protocols: ["webdav","s3"], readOnly?: bool } }` (plus optional `vars`, `$schema`).

## Variables & templating (`vars`)

Declare top-level `vars` (shorthand scalar default or `{ description?, type?: "string|int|float|bool|list|map|any|yaml", required?: bool, secret?: bool, default?: any }`; cannot set both `required: true` and `default`). Interpolate with `${{ ... }}` (escape literal `${{` as `$${{`):
- `${{ var.NAME }}` (precedence: `--var` > `--var-file` > `HOSTLIER_VAR_*` > `default` > prompt)
- `${{ env.NAME }}`
- `${{ hostlier.server | host | domain | swarm | architecture }}`
- `${{ git.sha | short_sha | branch | tag }}`
- `${{ time.utc | date | unix }}`

## Common pitfalls

1. `endpoint.websocket` is all lowercase (not `webSocket`).
2. `endpoint.protocol` accepts `http`, `https`, `h2c`, `grpc`, `grpcs` (never `tcp`).
3. Private services, workers, sidecars, and non-`http` primary endpoints require `health.exec`.
4. `requests` and `autoscaling` on services require `version: 1`; `binds` and `networks` require `version: 2`.
5. Run `hostlier validate --file .hostlier` before `hostlier plan` or `hostlier deploy`.
