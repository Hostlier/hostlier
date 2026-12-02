---
name: hostlier-function
description: Deploy, invoke, inspect and manage externally triggered scale-to-zero serverless functions.
---

# `hostlier function`

Use `kind: function` for fast, stateless, externally triggered HTTP functions backed by Hostlier's path-aware warm scale-to-zero gateway (`idleGateway`) on Docker or K3s.

## When to use `kind: function`

- **Use `kind: function`** for stateless HTTP endpoints, webhook receivers (Stripe/GitHub/Slack HMAC or Bearer auth), lightweight API handlers, and scheduled HTTP functions that scale to zero between bursts.
- **Use `kind: workflow`** (or `hostlier workflow`) when you need crash-resilient multi-step durable execution, long-lived timers (`SleepUntil`), or external signals (`WaitForSignal`).
- **Use an ordinary service** (`kind` omitted) for always-on servers, persistent volumes, sidecars, or multi-replica autoscaling.

## Scaffold a function manifest

```sh
# Zero-Dockerfile Go function (uses pkg/functionkit)
hostlier init --kind function --name resize-image --runtime go --entry ./cmd/resize \
  --route https://api.example.com/fn/resize --idle-timeout 5m \
  --auth-mode bearer --auth-secret secret://fn-resize-token

# Zero-Dockerfile TypeScript / Minion handler (Node 24)
hostlier init --kind function --name webhook-ingest --runtime minion --entry ./handler.ts \
  --route https://api.example.com/hooks/events \
  --auth-mode hmac --auth-secret secret://webhook-secret --auth-header X-Signature-256

# Standard container image with optional cron trigger
hostlier init --kind function --name digest-fn --image ghcr.io/example/digest:v1 \
  --route https://api.example.com/fn/digest --schedule "*/15 * * * *" --time-zone Etc/UTC
```

Preview without writing files using `--dry-run`.

## Deploy and manage functions

1. Store any referenced auth or runtime secret first:
   ```sh
   hostlier secret set fn-resize-token --stdin
   ```
2. Validate, preview, and deploy through Hostlier's normal plan and approval flow:
   ```sh
   hostlier validate
   hostlier plan
   hostlier deploy
   ```
3. Manage deployed functions:
   ```sh
   hostlier function list [--all] [--json]
   hostlier function status NAME [--json]
   hostlier function invoke NAME [--data '{"width":800}' | --file payload.json] [--method POST] [--path /sub]
   hostlier function logs NAME [--tail 100] [--follow]
   hostlier function delete NAME [--purge]
   ```

## Gateway auth and scale-to-zero behavior

- Multiple functions can share one hostname using distinct path prefixes (for example `api.example.com/fn/resize` and `api.example.com/fn/email`); `idleGateway` matches on exact segment boundaries longest-prefix-first.
- `auth.mode` supports `public`, `bearer`, and `hmac` (SHA-256 over the raw body; accepts `sha256=<hex>` or raw hex).
- Gateway authentication is verified **before** waking a sleeping container, so unauthorized requests receive `401 Unauthorized` without triggering a cold start.
- Plaintext auth secrets stay in encrypted controller storage and in-memory gateway state; they are never injected into container environment variables, pod Secrets, status output, or logs.

## Zero-Dockerfile Go runtime (`pkg/functionkit`)

```go
package main

import (
    "context"
    "log"
    "hostlier/pkg/functionkit"
)

type Input struct {
    Name string `json:"name"`
}

type Output struct {
    Message string `json:"message"`
}

func main() {
    handler := functionkit.JSON(func(_ context.Context, in Input) (Output, error) {
        return Output{Message: "hello " + in.Name}, nil
    })
    if err := functionkit.Serve(handler); err != nil {
        log.Fatal(err)
    }
}
```
