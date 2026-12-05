# Functions

A function (`kind: function`) is a small, stateless HTTP handler that sleeps when idle and wakes on the first request. Hostlier builds Go and TypeScript handlers for you without a Dockerfile, checks bearer tokens or webhook signatures before waking the container, and can also call the function on a schedule. Use a function for webhooks, small APIs and glue code that is idle most of the time.

## Before you start

- A connected CLI and controller. See [Connect your laptop](connect.md).
- A route under a domain authorized on your controller. See [Domains and routes](domains.md).
- For `runtime: go`, a Go toolchain on the CLI machine. For `runtime: minion`, Node.js 24 or newer. For `runtime: container`, an image or a directory containing a `Dockerfile`.
- For `auth.mode: bearer` or `hmac`, a stored secret: `hostlier secret set NAME`.

## Quick start

Scaffold a function:

```sh
hostlier init --kind function --name resize-image --runtime go --entry ./cmd/resize \
  --route https://api.example.com/fn/resize --auth-mode bearer --auth-secret fn-resize-token
hostlier secret set fn-resize-token
```

This writes a `.hostlier` similar to:

```yaml
version: 2
kind: function
name: resize-image
source:
  function:
    runtime: go
    entry: ./cmd/resize
endpoint:
  route: https://api.example.com/fn/resize
auth:
  mode: bearer
  secret: secret://fn-resize-token
```

Write the handler with `hostlier/pkg/functionkit`:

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

Deploy and call it:

```sh
hostlier plan
hostlier deploy
hostlier function invoke resize-image --data '{"url":"https://example.com/a.jpg","width":800}'
curl -H "Authorization: Bearer $TOKEN" --json '{"width":800}' https://api.example.com/fn/resize
```

## How it works

- **Sleep and wake.** A function runs at most one container. After `idleTimeout` with no requests (default 5 minutes), Hostlier stops it. The next request waits while the container starts and becomes ready, then is forwarded. A wake that does not finish within 90 seconds returns `503 Service could not wake`.
- **Shared hostnames.** Several functions and an ordinary service can share one hostname. Requests go to the route with the longest matching path prefix, for example `/fn/resize` and `/fn/email` beside a root service at `/`.
- **Auth before wake.** With `bearer` or `hmac`, Hostlier checks the request before waking the container. Bad requests get `401` and use no compute. The secret stays in controller memory; it is not put into the container environment, state file, status output or logs.
- **Building.** On `hostlier deploy`, the CLI builds the source:
  - `go`: cross-compiles `entry` with `CGO_ENABLED=0` for the server's architecture into a `FROM scratch` image.
  - `minion`: wraps a `handler.ts`, `.js` or `.mjs` file that default-exports a Fetch `Request -> Response` (or JSON) handler in a Node 24 server with `/healthz`, a 1 MiB body limit and graceful shutdown.
  - `container`: uses `entry` as a local build directory (it must contain a `Dockerfile`) or an image reference.
- **functionkit.** `functionkit.Serve` listens on `PORT` (default 8080), answers `GET`/`HEAD` on `/healthz` (and `FUNCTION_BASE_PATH/healthz` or `MINION_BASE_PATH/healthz`), limits bodies to 1 MiB (change with `functionkit.WithMaxBodyBytes`), drains on `SIGTERM`/`SIGINT`, and hides unexpected errors behind `500`.
- **Schedules.** If you set `schedule`, Hostlier adds an HTTP cron job that sends `POST` to the function's route on that schedule. For `bearer` functions it adds the `Authorization` header for you. See [Scheduled jobs](cron.md).
- **Invoking from the CLI.** `hostlier function invoke` (and `POST /v1/functions/NAME/invoke`) goes straight to the function's private upstream, waking it if needed, and returns `{status, headers, body, durationMs}`. It needs the `apps.deploy` or `apps.start` permission for that app.

## Properties

A function is a version 2 project with `kind: function`. It also accepts `env`, `secrets`, `configs`, `resources`, `requests`, `security`, `health`, `swarm` and `access`.

### Top level

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` (required) | integer | — | `2` | |
| `kind` (required) | string | — | `function` | |
| `idleTimeout` | duration | `5m` | `1s`–`720h` | Idle time before the container stops. `sleepAfter` is accepted as an alias if it has the same value. |
| `timeoutSeconds` | integer | `30` | 1–300 | Request timeout, also used for scheduled calls. |
| `schedule` | string | — | Five-field cron or descriptor such as `@daily`; not `@every`; max 128 chars | Calls the function on a schedule. |
| `timeZone` | string | `Etc/UTC` | Named IANA zone, not `Local` | Requires `schedule`. |
| `replicas` | integer | `1` | only `1` | Functions scale between 0 and 1 on their own. |
| `access` | object | — | See [Invite-only apps](invite-access.md) | Require invited users or access tokens. Not allowed with `auth.mode: hmac`. |

### `source.function`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `runtime` (required) | string | — | `go`, `minion`, `container` | How the CLI builds the function. |
| `entry` (required) | string | — | `go`/`minion`: relative path inside the project, max 512 chars, not starting with `-`. `container`: build directory or image | Package, handler file or container source. |
| `architecture` | string | server's | `amd64`, `arm64` | Target CPU architecture. |

You can use `source.image` or `source.container` instead of `source.function`; the container must serve HTTP on the endpoint port with a health path.

### `endpoint`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `route` | string | — | HTTPS hostname or hostname with path | Public address. |
| `port` | integer | `8080` | 1–65535 | Container port. |
| `exposure` | string | `public` | only `public` | |
| `protocol` | string | `http` | only `http` | Exact paths such as `POST /fn/resize` are proxied without a trailing-slash redirect. |

### `auth`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `mode` | string | `public` | `public`, `bearer`, `hmac` | Check applied before waking. |
| `secret` | string | — | Hostlier secret name, with or without `secret://`. Required for `bearer` and `hmac`; not allowed for `public` | Token or signing key. |
| `header` | string | `X-Hostlier-Signature-256` | `hmac` only; letters, digits and `-`, max 128 chars | Signature header. |

`bearer` compares `Authorization: Bearer TOKEN` in constant time. `hmac` checks an HMAC-SHA256 of the raw body, given as `sha256=HEX` or plain hex, for bodies up to 10 MiB.

### `health`

Defaults to `path: /healthz`, or `FUNCTION_BASE_PATH/healthz` (falling back to `MINION_BASE_PATH/healthz`) when that variable is set in `env`.

## Commands

| Command | Description |
| --- | --- |
| `hostlier init --kind function` | Scaffold a function. |
| `hostlier function list` | List functions. |
| `hostlier function status NAME` | Show state, route, idle timeout and schedule. |
| `hostlier function invoke NAME` | Call the function through the controller. |
| `hostlier function logs NAME` | Show logs. |
| `hostlier function delete NAME` | Delete the function. |

`init --kind function` flags:

| Flag | Default | Description |
| --- | --- | --- |
| `--name` | — | Function name. |
| `--runtime` | — | `go`, `minion` or `container`. |
| `--entry` | — | Source path or image. |
| `--image`, `--context` | — | Use an image or build context instead of `--runtime`. |
| `--architecture` | — | `amd64` or `arm64`. |
| `--port` | `8080` | Container port. |
| `--route` | — | Public address. |
| `--idle-timeout` | `5m` | Idle time before sleep. |
| `--timeout` | `30` | Request timeout in seconds. |
| `--schedule`, `--time-zone` | — | Optional schedule. |
| `--auth-mode`, `--auth-secret`, `--auth-header` | — | Gateway auth. |
| `--directory`, `--dry-run` | — | Output directory; preview only. |

`function` subcommand flags:

| Flag | Default | Description |
| --- | --- | --- |
| `--all` (list) | off | Include deleted functions. |
| `--data JSON` (invoke) | — | Request body. |
| `--file FILE` (invoke) | — | Read the request body from a file. |
| `--method` (invoke) | `POST` | HTTP method. |
| `--path` (invoke) | — | Sub-path under the route, such as `/thumb`. |
| `--tail N` (logs) | — | Number of lines. |
| `--follow` (logs) | off | Keep streaming. |
| `--purge` (delete) | off | Also remove retained data. |
| `--server NAME` | selected profile | Controller to use. |
| `--json` | off | JSON output. |

## Common pitfalls

**Volumes, sidecars, autoscaling or cron maps.** `INVALID_CONFIG: kind: function requires a stateless HTTP workload without volumes, sidecars, autoscaling or cron maps`. Use an ordinary service for those.

**More than one endpoint.** `INVALID_CONFIG: kind: function supports a single public HTTP endpoint`. Functions cannot use `endpoints`, `primaryEndpoint` or `workload: worker`.

**Internal or gRPC endpoint.** `INVALID_CONFIG: kind: function requires public exposure and http protocol`.

**Setting replicas.** `INVALID_CONFIG: kind: function scales between 0 and 1 via idleTimeout`.

**Different `idleTimeout` and `sleepAfter`.** `INVALID_CONFIG: Specify idleTimeout or matching sleepAfter, not conflicting values`. Use only `idleTimeout`.

**Out-of-range values.** `idleTimeout must be a duration between 1s and 720h`; `timeoutSeconds must be between 1 and 300`.

**Auth secret mistakes.** `auth.mode bearer requires a valid secret reference` (also for `hmac`); `auth.mode public does not accept secret or header`; `auth.mode bearer does not accept a custom header`; `auth.mode must be public, bearer or hmac`.

**`timeZone` without `schedule`.** `INVALID_CONFIG: timeZone requires schedule`.

**Access with HMAC.** `INVALID_CONFIG: access cannot be combined with auth.mode: hmac; webhook senders cannot sign in`. With `bearer`, if you set `access.clients`, include `token` (`access with auth.mode: bearer requires access.clients to include token`).

**Scheduled function always fails.** The schedule sends a `POST` without a body. It adds credentials only for `bearer`; an `hmac` function rejects it with `401`, and an invite-only function rejects it because the scheduler cannot sign in. The scheduler also refuses routes that resolve to private, loopback or other non-public addresses.

**Wrong source for `source.function`.** `source.function requires kind: function`, `Select only one workload source`, `source.function.entry must be a project-relative path`, `source.function.runtime must be go, minion or container`. A container build directory without a `Dockerfile` fails with `FUNCTION_SOURCE: Container function build context requires a Dockerfile`.

**Cold starts.** The first request after a sleep waits for the container to start. Keep images small (the Go runtime builds a `FROM scratch` image) or raise `idleTimeout`. A wake that fails or a route that changed during wake returns `503`; `function invoke` reports `FUNCTION_UNAVAILABLE`.

**Body larger than 1 MiB.** Handlers built by Hostlier reject larger bodies. In Go, use `functionkit.WithMaxBodyBytes`.

## Advanced

### Path-based functions on one hostname

```yaml
endpoint:
  route: https://api.example.com/fn/email
env:
  FUNCTION_BASE_PATH: /fn/email
```

Set `FUNCTION_BASE_PATH` when the handler should see its prefix, so the health check moves to `/fn/email/healthz`.

### Controller API

- `GET /v1/functions` lists functions visible to the caller. Add `?includeDeleted=true` for deleted records. Requires `apps.read`.
- `POST /v1/functions/NAME/invoke` with `{method, path, headers, body}` invokes the function. Requires `apps.deploy` or `apps.start`.

## Related

- [Autoscaling and idle sleep](autoscaling.md)
- [Scheduled jobs (cron)](cron.md)
- [Invite-only apps](invite-access.md)
- [Minion apps](minion.md)
- [`.hostlier` schema reference](schema.md)
