# Externally Triggered Functions (`kind: function`)

Hostlier `kind: function` provides fast, stateless, externally triggered FaaS workloads backed by a **path-aware warm scale-to-zero HTTP gateway** (`idleGateway`) on both **Docker** and **K3s**.

## Why `kind: function`?

- **Warm scale-to-zero on shared hostnames:** Mount multiple functions under one domain (for example `https://api.example.com/fn/resize` and `https://api.example.com/fn/email`) alongside a root service (`https://api.example.com/`). `idleGateway` routes by `(hostname, longest matching segment prefix)`, wakes sleeping containers on the first authorized request, reuses warm instances across bursts, and scales back to `0` after `idleTimeout`.
- **Auth before wake:** Gateway-level `bearer` and `hmac` (SHA-256) verification runs inside `idleGateway` **before** waking a sleeping container. Unauthorized or forged webhook requests receive `401 Unauthorized` without consuming compute or waking the function.
- **Zero-Dockerfile runtimes:** Deploy Go handlers (`pkg/functionkit`, compiled statically into `FROM scratch`), TypeScript / JavaScript handlers (`runtime: minion` on Node 24), or any standard container image (`source.image` / `source.container`).
- **Unified triggers:** Trigger functions via external HTTPS requests, signed webhooks, built-in cron schedules (`schedule:` + `timeZone:`), or authenticated CLI/API invocation (`hostlier function invoke` / `POST /v1/functions/{name}/invoke`).

---

## Manifest Contract (`.hostlier`)

```yaml
version: 2
kind: function
name: resize-image
source:
  function:
    runtime: go                       # go | minion | container (or use source.image / source.container)
    entry: ./cmd/resize               # Go package path or ./handler.ts for minion
endpoint:
  exposure: public
  route: https://api.example.com/fn/resize
auth:
  mode: bearer                        # public | bearer | hmac
  secret: secret://fn-resize-token    # required for bearer and hmac
  # header: X-Signature-256           # optional for hmac (default X-Hostlier-Signature-256)
idleTimeout: 5m                       # defaults to 5m; scales 0..1 via idleGateway
schedule: "*/15 * * * *"              # optional built-in cron trigger
timeZone: Etc/UTC                     # optional (default Etc/UTC when schedule is set)
timeoutSeconds: 30                    # default 30, max 300
resources:
  cpu: "0.5"
  memory: 128Mi
env:
  MAX_WIDTH: "1920"
secrets:
  S3_KEY: secret://assets-s3-key
```

### Defaults & Normalization

When `kind: function` is validated, Hostlier normalizes it onto a stateless single-replica HTTP service:

- `endpoint.exposure`: defaults to `public` (`protocol: http` so exact paths like `POST /fn/resize` are proxied directly without `308` trailing-slash redirects).
- `endpoint.port`: defaults to `8080`.
- `idleTimeout`: defaults to `5m` (bounded to `1s..720h`) and lowers into `sleepAfter`.
- `timeoutSeconds`: defaults to `30` (bounded to `1..300`).
- `health.path`: defaults to `/healthz`, or `<FUNCTION_BASE_PATH>/healthz` (falling back to `<MINION_BASE_PATH>/healthz`) if configured in `env`.
- Persistent volumes, sidecars, autoscalers, and multi-endpoint maps are disallowed on `kind: function`; use an ordinary service for stateful or multi-replica workloads.

---

## Gateway Authentication (`auth`)

| Mode | Header Checked | Behavior |
| --- | --- | --- |
| `public` (default) | None | Admits unauthenticated HTTP requests directly. |
| `bearer` | `Authorization: Bearer <token>` | Constant-time comparison against the pinned `auth.secret`. Rejects mismatches with `401` before waking. |
| `hmac` | `auth.header` (default `X-Hostlier-Signature-256`) | Verifies HMAC-SHA256 of the raw request body (accepts `sha256=<hex>` or raw hex, up to 10 MiB) in constant time and restores `req.Body` before proxying. Rejects invalid signatures with `401` before waking. |

Gateway auth secrets are pinned through Hostlier's normal secret revision approval flow (`auth/function`), cached only in controller memory, and never written to `state.json`, container environment variables, Kubernetes pod `Secret` objects, status responses, or logs.

---

## Zero-Dockerfile Runtimes

### 1. Go (`pkg/functionkit`)

`pkg/functionkit` is a zero-dependency Go helper that provides:

- Automatic `GET`/`HEAD` `/healthz` (and `<FUNCTION_BASE_PATH>/healthz` / `<MINION_BASE_PATH>/healthz`)
- Bounded request bodies (default `1 MiB`, customizable via `functionkit.WithMaxBodyBytes`)
- Graceful `SIGTERM` / `SIGINT` draining
- Listening on `PORT` (default `8080`)
- Typed JSON helper `functionkit.JSON[In, Out]` with explicit `functionkit.Errorf(status, ...)` client errors and safe `500` redaction for unexpected errors

```go
package main

import (
	"context"
	"log"
	"net/http"

	"hostlier/pkg/functionkit"
)

type ResizeInput struct {
	URL   string `json:"url"`
	Width int    `json:"width"`
}

type ResizeOutput struct {
	Status string `json:"status"`
	Width  int    `json:"width"`
}

func main() {
	handler := functionkit.JSON(func(_ context.Context, in ResizeInput) (ResizeOutput, error) {
		if in.Width <= 0 {
			return ResizeOutput{}, functionkit.Errorf(http.StatusBadRequest, "width must be positive")
		}
		return ResizeOutput{Status: "resized", Width: in.Width}, nil
	})
	if err := functionkit.Serve(handler); err != nil {
		log.Fatal(err)
	}
}
```

When you run `hostlier deploy`, the CLI cross-compiles `source.function.entry` with `CGO_ENABLED=0 GOOS=linux GOARCH=<target>` and packages it into a minimal `FROM scratch` container image automatically.

### 2. TypeScript / Minion (`runtime: minion`)

Write a single `handler.ts` (or `.js` / `.mjs`) exporting a default Web Fetch `Request -> Response` (or JSON object) handler:

```ts
export default async function handler(req: Request): Promise<Response> {
  const payload = await req.json().catch(() => ({}));
  return Response.json({ received: payload });
}
```

When you run `hostlier deploy`, the CLI generates a minimal Node 24 HTTP server wrapper with `/healthz`, bounded 1 MiB bodies, and graceful `SIGTERM` handling — no `Dockerfile` required.

### 3. Container Image (`source.image` / `source.container`)

Any standard HTTP container listening on port `8080` (or `endpoint.port`) with `/healthz` works directly with `kind: function`.

---

## CLI & Controller API

### Scaffold a new function

```sh
hostlier init --kind function --name resize-image --runtime go --entry ./cmd/resize \
  --route https://api.example.com/fn/resize --auth-mode bearer --auth-secret secret://fn-resize-token
```

### Deploy & Operate

```sh
hostlier plan
hostlier deploy

hostlier function list [--all] [--json]
hostlier function status resize-image [--json]
hostlier function invoke resize-image --data '{"url":"https://example.com/a.jpg","width":800}'
hostlier function invoke resize-image --file payload.json --path /thumb
hostlier function logs resize-image --follow
hostlier function delete resize-image
```

### Controller HTTP Endpoints

- `GET /v1/functions` — lists deployed `kind: function` workloads visible to the caller (pass `?includeDeleted=true` to include retained deleted records).
- `POST /v1/functions/{name}/invoke` — invokes a deployed function directly over its private runtime upstream (waking it through `idleGateway` if asleep) and returns `{ "status", "headers", "body", "durationMs" }`.
