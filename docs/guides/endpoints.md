# Named endpoints and managed files

Named endpoints let one application expose several listeners, each with its own route, port and upstream protocol: for example an HTTP API and a native gRPC port in the same container. Managed files let you mount configuration files or secrets into the container as read-only files, without baking them into the image. Use them for servers such as Fused Engine that need more than one port and a configuration file.

## Before you start

- A version 2 `.hostlier` file. See [Initialize an app](init.md).
- Routes under domains authorized on your controller. See [Domains and routes](domains.md).
- For `exposure: internal`, a [private domain](private-domains.md).
- For `httpVersions: [h3]` or `protocol: h2c`, a controller installed with the Caddy proxy (`--proxy caddy`). The `nginx-existing` proxy rejects them. See [Install on your server](install.md).

## Quick start

```yaml
version: 2
name: engine
source:
  image: ghcr.io/usefused/engine:latest
primaryEndpoint: http
endpoints:
  http:
    exposure: public
    port: 8081
    route: https://engine.apps.example.com
  grpc:
    exposure: public
    port: 50051
    route: https://grpc.apps.example.com
    protocol: grpc
    idleTimeoutSeconds: 600
configs:
  engine:
    file: engine.yaml
    mount: /app/engine.yaml
health:
  path: /health
```

```sh
hostlier validate
hostlier plan
hostlier deploy
hostlier status engine
```

The plan lists both routes and the mounted file. After approval, `https://engine.apps.example.com` reaches port 8081 and `https://grpc.apps.example.com` reaches the gRPC server on port 50051.

## How it works

- **Primary endpoint.** One endpoint is the primary. It supplies the app's deployment URL, the route that `--route` changes, and the listener used for readiness. If you omit `primaryEndpoint`, Hostlier picks `http`, then `main`, then `default`, then the first name in sorted order.
- **Routes.** Every public or internal endpoint publishes its own route through the HTTPS edge. Each route takes part in the same domain checks and conflict detection as a normal app route. Endpoints in the same app can share a hostname with different path prefixes; the more specific path wins.
- **Paths.** An endpoint with an explicit `protocol` (Hostlier sets `http` for every named endpoint) proxies the exact configured path and everything under it, with no trailing-slash redirect. This keeps MCP addresses and RPC method paths intact.
- **One unit.** All endpoints belong to one deployment. They are planned, approved, rolled back and stopped together.
- **Sidecars.** Sidecars share the app's network namespace and may use loopback listeners. All listener ports in the group are checked for collisions.
- **Transport.** `protocol` describes the connection from the edge to your container. `httpVersions` describes what clients must be able to use when connecting to the edge. Neither changes the server inside your container.

| `protocol` | Caddy | nginx-existing |
| --- | --- | --- |
| `http` (default) | HTTP proxy | HTTP/1.1 proxy |
| `https` | Verified TLS proxy | Verified TLS proxy |
| `h2c` | Cleartext HTTP/2 | Rejected (`EDGE_PROTOCOL_UNSUPPORTED`) |
| `grpc` | HTTP/2 to a cleartext backend | `grpc_pass` |
| `grpcs` | HTTP/2 to a verified TLS backend | `grpc_pass grpcs://` |
| Client HTTP/3 (`httpVersions: [h3]`) | QUIC on UDP 443 | Rejected (`EDGE_HTTP3_UNSUPPORTED`) |

HTTP endpoints forward WebSocket upgrades, server-sent events, streaming bodies and Streamable HTTP session headers. Streaming and WebSockets are on by default.

**Managed files.** For a `file` source, the CLI reads the file's exact bytes while planning and sends the contents, not the path, for approval. Editing the local file afterwards does not change the approved revision. Files are mounted read-only. Secret-backed files keep their pinned secret revision, including through rollback, and never become environment variables. Managed files are included in controller state and recovery backups.

## Properties

### `endpoints.NAME`

Up to 16 endpoints per app. `NAME` is a lowercase name.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `exposure` (required) | string | — | `public`, `internal`, `private`, `loopback`, `none` | Who can reach the listener. `public` and `internal` are routed through the edge. `private` is allowed only on the primary endpoint. |
| `port` | integer | — | 1–65535 | Container port. Two endpoints may share a port only if they use the same scheme. |
| `route` | string | — | HTTPS hostname or hostname with path | Required on every public or internal endpoint except the primary. Must be unique within the app. |
| `protocol` | string | `http` | `http`, `https`, `h2c`, `grpc`, `grpcs` | Upstream protocol. |
| `httpVersions` | list | — | unique values of `h1`, `h2`, `h3` | Client-to-edge versions to require. `h3` opens UDP 443. |
| `streaming` | boolean | `true` | | Set `false` to let the proxy buffer as usual. |
| `websocket` | boolean | `true` | Must not be `true` with `grpc`/`grpcs` | Set `false` to stop forwarding HTTP upgrades. |
| `idleTimeoutSeconds` | integer | proxy default | 0–86400 | Upstream read/write idle timeout. Not a total request limit. |
| `upstreamServerName` | string | — | valid hostname | TLS name to verify for `https`/`grpcs` backends. Uses the edge host's trust store. |
| `grpc`, `http` | object | — | | Traffic admission rules. See [Traffic policies](traffic-policies.md). |
| `consumers` | list | — | | Apps allowed to use a private primary endpoint. |

### Top level

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `primaryEndpoint` | string | `http`, `main`, `default`, then first sorted name | Must name an entry in `endpoints` | The primary listener. Requires `endpoints`. |

### `configs.NAME`

Up to 32 files per component.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `mount` (required) | string | — | Absolute, normalized path; not `/`, `/proc`, `/sys` or `/dev`; must not overlap another file or a volume | Where the file appears in the container. |
| `file` | string | — | Regular UTF-8 file inside the project directory | Local file to snapshot at plan time. |
| `content` | string | — | UTF-8, at most 64 KiB | Inline file content. |
| `secret` | string | — | Existing Hostlier secret name; not with `content` | Secret to mount as a file. |
| `mode` | integer | `0444` | Read bits only (`0444`, `0440`, `0400`, …) | File permissions. |

Use exactly one of `file`, `content` or `secret`. All managed files in the app, including sidecars, may total at most 256 KiB.

## Commands

Named endpoints and managed files use the normal deployment commands: `hostlier validate`, `hostlier plan`, `hostlier deploy` and `hostlier status`. See [Deploy and update](deploy.md). `hostlier deploy --route ADDRESS` changes only the primary endpoint's route.

## Common pitfalls

**Secondary endpoint without a route.** `INVALID_CONFIG: Secondary public or internal endpoints require a route`. Give every routed endpoint other than the primary its own `route`.

**Duplicate routes or mismatched shared ports.** `INVALID_CONFIG: Duplicate endpoint route or incompatible port alias`. Each route must be unique, and two endpoints can share a port only if both use the same scheme (for example two `http` endpoints).

**Private secondary endpoint.** `INVALID_CONFIG: Private endpoint bindings require the primaryEndpoint; secondary endpoints support public, internal or loopback exposure`. Only the primary can be `private`.

**Private primary with routed secondaries.** `INVALID_CONFIG: Select a public or internal primaryEndpoint for an edge-routed workload`. If any endpoint is routed, the primary must be routed too.

**gRPC with `proxy.stripPrefix`.** `INVALID_CONFIG: gRPC endpoints cannot strip method path prefixes`. gRPC method paths must reach the server unchanged.

**WebSocket on gRPC.** `INVALID_CONFIG: WebSocket upgrade applies to HTTP endpoints`. Remove `websocket: true` from `grpc`/`grpcs` endpoints.

**Non-HTTP primary without an exec probe.** `INVALID_CONFIG: Private services, workers and primary protocols other than http require health.exec`. A primary using `grpc`, `grpcs`, `h2c` or `https` needs `health.exec`, for example a probe binary shipped in the image.

**HTTP/3 or h2c on nginx-existing.** The deployment is rejected before anything changes (`EDGE_HTTP3_UNSUPPORTED`, `EDGE_PROTOCOL_UNSUPPORTED`). WebSockets that require HTTP/2 or HTTP/3 are also rejected (`EDGE_WEBSOCKET_UNSUPPORTED`). Use the Caddy proxy.

**HTTP/3 does not connect.** Open UDP 443 in the server firewall. HTTP/3 was verified with Caddy 2.11.7; older Caddy versions such as 2.6.2 failed certificate selection after a reload.

**Conflicting singular and named endpoints.** `INVALID_CONFIG: Conflicting primary endpoint port`, `Conflicting primary endpoint route` or `Conflicting singular and named endpoints`. If you keep a top-level `port`, `route` or `endpoint`, it must match the primary named endpoint exactly. Simplest fix: remove the top-level fields.

**Too many endpoints, or endpoints on a worker.** `INVALID_CONFIG: Named endpoints require a service and at most 16 listeners`.

**Managed file errors.** `Managed configs require version 2 and at most 32 files`; `Invalid managed config mount or content` (bad mount path or content over 64 KiB); `Managed configs exceed 256 KiB`; `Managed config mounts overlap`; `Managed config overlaps a persistent volume`; `Managed configs require read-only file modes`.

**Editing a config file after planning.** The approved revision keeps the bytes read at plan time. Run `hostlier plan` and `hostlier deploy` again to ship a change.

## Advanced

### Deploy Fused Engine

The [Fused Engine example](../../examples/fused-engine/.hostlier) uses an HTTP endpoint, a native gRPC endpoint, a managed configuration file, a PostgreSQL sidecar and a persistent volume. Replace both public addresses, then set these secrets with a hidden prompt, `--stdin` or `--from-env`:

- `fused-engine-license`: a valid Fused license for the configured Registry.
- `fused-engine-encryption`: a fresh base64-encoded 32-byte key. Keep it across redeployments.
- `fused-engine-postgres`: a fresh database password.
- `fused-engine-database`: `postgres://fused:PASSWORD@127.0.0.1:5432/fused?sslmode=disable`, with the same password, URL-encoded where needed.

```sh
hostlier validate --file examples/fused-engine/.hostlier
hostlier plan --file examples/fused-engine/.hostlier
hostlier deploy --file examples/fused-engine/.hostlier
hostlier status fused-engine
```

Unified App subprocess workers also need Engine's seccomp profile and host namespace support. Check `unified_app_worker_ready` in Engine's `/health` response before relying on Unified Apps. See [Container security](container-security.md).

### Runtime detail

On K3s, endpoints become named ClusterIP service ports. Managed files become immutable ConfigMaps or Secrets mounted with exact read-only `subPath` mounts. Runtime copies of managed files are not garbage-collected automatically.

## Related

- [Traffic policies](traffic-policies.md)
- [Private domains](private-domains.md)
- [Invite-only apps](invite-access.md)
- [Domains and routes](domains.md)
- [`.hostlier` schema reference](schema.md)
