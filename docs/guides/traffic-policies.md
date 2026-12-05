# Traffic policies

A traffic policy turns a routed endpoint into an allowlist: only the gRPC methods or HTTP paths and verbs you list reach your app; everything else is denied at the edge. Use it to expose just the RPCs or routes a client needs, to give each route its own idle timeout, or to serve WebSockets, SSE and MCP-style Streamable HTTP with the right streaming behavior.

## Before you start

- A `version: 2` app with a `public` or `internal` endpoint ([Named endpoints](endpoints.md)).
- The Caddy edge for HTTP/3 and for WebSockets over HTTP/2 or HTTP/3 (Caddy 2.11.7 or newer). `nginx-existing` supports everything else, including HTTP/1 WebSockets.

## Quick start

gRPC:

```yaml
endpoint:
  exposure: public
  port: 50051
  route: https://grpc.example.com
  protocol: grpc
  grpc:
    services:
      engine.v1.EngineService:
        methods:
          Connect: {}
          SubscribeWebhooks:
            idleTimeoutSeconds: 3600
```

HTTP:

```yaml
endpoint:
  exposure: public
  port: 8080
  route: https://api.example.com
  http:
    routes:
      health: {path: /health, protocol: http, methods: [GET]}
      socket: {path: /ws, protocol: websocket, methods: [GET]}
      events: {path: /events, protocol: sse, methods: [GET]}
      mcp:    {path: /mcp, protocol: streamable-http, methods: [GET, POST, DELETE]}
```

```sh
hostlier deploy
```

Unlisted RPCs return gRPC `PERMISSION_DENIED` (status 7). Unlisted paths and disallowed methods return HTTP 403. The dashboard shows effective permissions and timeout inheritance on the deployment page.

## How it works

- **Exact matching.** Paths and gRPC service and method names are exact and case-sensitive. No wildcards, prefixes or method wildcards. A path appears in only one HTTP rule.
- **gRPC paths.** The edge preserves the full `/package.Service/Method` path. No proto upload or reflection is needed.
- **Scope.** Every policy path must lie inside the endpoint's route. The whole route stays reserved for this app, including denied paths; other apps cannot claim it, a parent or a child by choosing a different verb or protocol. Active and accepted pending deployments hold the same reservations.
- **Idle timeouts.** `idleTimeoutSeconds` is an upstream I/O budget, inherited method → service → endpoint → proxy default. It is not a request deadline or rate limit; WebSocket tunnels are not cut by a whole-call deadline.
- **Protocols.** `http` is ordinary request/response. `sse` and `streamable-http` flush responses incrementally; Streamable HTTP forwards content negotiation, protocol/session headers and bodies unchanged and the app owns session semantics. `websocket` allows upgrades. Ordinary HTTP, SSE and Streamable HTTP rules suppress WebSocket upgrades.
- **Client HTTP versions.** A rule's `httpVersions` restricts which client protocol may reach that path. An `h3` rule enables Caddy's QUIC (UDP) listener and rejects TCP requests to that resource.
- **Review.** Policies are part of the revision fingerprint, approval review and rollback. Changing them needs a new reviewed deployment. Endpoints without a policy keep forwarding everything.
- **Not authentication.** Policies don't replace app authentication, don't inspect JSON-RPC or protobuf payloads, and don't rate-limit. Combine with [Invite-only apps](invite-access.md) for identity; `OPTIONS` forwarding doesn't install CORS.

## Properties

An endpoint takes either `grpc` or `http`, not both.

### `grpc.services.<package.Service>`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| key | string | — | valid gRPC service name, ≤256 chars; 1–32 services per endpoint | Fully qualified service. |
| `methods` (required) | map | — | 1–64 per service; ≤256 per endpoint | Allowed methods, each `{}` or with a timeout. |
| `idleTimeoutSeconds` | integer | inherit | 0–86400 | Service idle budget. |
| `methods.<Method>.idleTimeoutSeconds` | integer | inherit | 0–86400 | Method idle budget. |

Requires `protocol: grpc` or `grpcs` on the endpoint.

### `http.routes.<name>`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `path` (required) | string | — | canonical absolute path inside the endpoint route; no query or fragment | Exact path. |
| `protocol` (required) | string | — | `http`, `websocket`, `sse`, `streamable-http` | Transport. |
| `methods` (required) | list | — | 1–8, no duplicates; see below | Allowed verbs. |
| `httpVersions` | list | any (WebSocket: `[h1]`) | `h1`, `h2`, `h3` | Client protocols admitted. |
| `idleTimeoutSeconds` | integer | inherit | 0–86400 | Idle budget. |

1–64 routes per endpoint. Requires an HTTP (non-gRPC) upstream.

| `protocol` | Allowed `methods` |
| --- | --- |
| `http` | `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `OPTIONS` |
| `websocket` | `GET` (h1), `CONNECT` (h2/h3) |
| `sse` | `GET`, `OPTIONS` |
| `streamable-http` | `GET`, `POST`, `DELETE`, `OPTIONS` |

## Common pitfalls

All config errors are `INVALID_CONFIG` at plan time.

**Health check denied.** On a primary endpoint, keep the health path in the HTTP allowlist or the deploy never becomes ready.

**Both `grpc` and `http`.** "Use either grpc or http policy on an endpoint".

**Wrong upstream.** "grpc policy requires native gRPC and 1..32 services"; "http policy requires an HTTP upstream and 1..64 routes".

**Wrong exposure.** "Traffic policies require a public or internal endpoint". `private` (service-to-service) and `loopback` endpoints can't have policies.

**Prefix stripping.** "Traffic policies cannot strip path prefixes". The app must receive the same path the policy checks.

**WebSocket methods don't match versions.** "WebSocket h1 requires GET; h2/h3 require CONNECT and explicit httpVersions". A mixed `[h1, h2, h3]` route needs `[GET, CONNECT]`. Only `:protocol=websocket` is admitted; generic CONNECT tunnels are denied.

**WebSocket on an h2c upstream.** "WebSocket policy requires an upgrade-enabled HTTP upstream". Also fails when the endpoint sets `websocket: false`.

**Streaming disabled.** "Streaming routes cannot disable endpoint streaming" for `sse`/`streamable-http` with `streaming: false`.

**Path errors.** "HTTP policy paths must be canonical absolute paths with bounded idle timeouts"; "Invalid, duplicate or out-of-scope HTTP policy route".

**Path conflicts.** A conflict names the existing app, endpoint, existing URL and requested URL. Pick another host or path; don't work around it with another protocol or verb. Within one app, a more specific endpoint can't intercept another endpoint's allowed path; validation names both endpoints. An unrestricted parent route is not restricted by a child's policy.

**Extended CONNECT on nginx or old Caddy.** H2/H3 WebSockets and `h3` rules are rejected on `nginx-existing` before deploy. On Caddy, `EDGE_WEBSOCKET_UNSUPPORTED` "WebSocket extended CONNECT requires Caddy 2.11.7 or newer", or "Caddy HTTP/2 extended CONNECT is disabled; set GODEBUG=http2xconnect=1 on caddy.service and restart Caddy". Managed installs include this setting; older ones must add it.

**HTTP/3 unreachable.** `h3` needs UDP 443 open in the server firewall. Older Caddy (2.6.2 was tested) failed QUIC reloads.

## Advanced

### WebSocket over HTTP/2 and HTTP/3

```yaml
http:
  routes:
    socket:
      path: /ws
      protocol: websocket
      methods: [GET, CONNECT]
      httpVersions: [h1, h2, h3]
```

Use `methods: [CONNECT]` with `httpVersions: [h2]` or `[h3]` for a single protocol. This uses RFC 8441 (H2) and RFC 9220 (H3). Caddy bridges the extended CONNECT stream to your app's normal HTTP/1 WebSocket server; the client keeps H2/H3. Ordinary GET can't enter CONNECT-only routes and extended CONNECT can't enter HTTP, SSE or Streamable HTTP rules. The controller checks the Caddy version and the live HTTP/2 SETTINGS before replacing a workload.

### Two gRPC services on one port

Route Bridge and SDK traffic separately to the same Engine port:

```yaml
endpoints:
  sdk-grpc:
    exposure: public
    port: 50051
    route: https://grpc.example.com
    protocol: grpc
    grpc:
      services:
        engine.v1.EngineService:
          methods: {Connect: {}, SubscribeWebhooks: {}}
  bridge-grpc:
    exposure: public
    port: 50051
    route: https://grpc.example.com/fused.bridge.v1.BridgeService
    protocol: grpc
    grpc:
      services:
        fused.bridge.v1.BridgeService:
          idleTimeoutSeconds: 3600
          methods: {Connect: {}}
```

Both clients use `grpc.example.com:443`; generated clients supply the full service/method path. The endpoint route is an ownership boundary, not a prefix to add to client methods.

## Related

- [Named endpoints and managed files](endpoints.md)
- [Domains and routes](domains.md)
- [Invite-only apps](invite-access.md)
- [Private domains](private-domains.md)
