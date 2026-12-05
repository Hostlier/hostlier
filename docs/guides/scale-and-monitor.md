# Scale and monitor

Change how much CPU, memory and how many replicas an app gets, put idle HTTP apps to sleep, and watch what they use. This guide covers manual scaling and monitoring; for automatic replica scaling see [Autoscaling](autoscaling.md).

## Before you start

- A [connected laptop](connect.md) and a [deployed app](deploy.md).
- Multiple replicas need a stateless app (no `volumes`).

## Quick start

```sh
hostlier scale analytics --cpu 2 --memory 2Gi
hostlier scale analytics --replicas 3
hostlier usage analytics
hostlier ui
```

Each `scale` shows a plan and asks you to approve it.

## How it works

### Manual scaling

- `scale` changes only CPU, memory and replica count. Omitted flags keep their current values. Your local `.hostlier` isn't changed, so the next `deploy` applies the file's values again.
- CPU and memory are per replica. Scaling allocates existing server capacity; it doesn't resize the server or storage.
- Stateless apps start new ready capacity before traffic switches and the old capacity stops. Apps with volumes use a short stop/start window.
- `--replicas 0` withdraws traffic and stops capacity. The route stays reserved (requests get HTTP 503), data is kept, and it stays at zero across reboots until you scale up. There is no automatic wake.
- Manual scale turns off `sleepAfter` and [autoscaling](autoscaling.md). Deploy your config again to restore them.

### Sleep an idle HTTP service

Set `sleepAfter` and deploy:

```yaml
version: 1
name: analytics
image: nginx:1.28-alpine
port: 80
route: analytics.example.com
sleepAfter: 10m
```

- The timer runs from the last completed request. Open streams and WebSockets keep the app awake.
- The first request after sleep waits for readiness and is then forwarded once with its original method, path and body. Concurrent requests share the same wake-up.
- A cold start has a 90-second budget. If it fails, the waiting request gets HTTP 503 and a later request retries.
- Only public HTTP requests count as activity. Private traffic, background jobs and schedules don't.
- `hostlier status analytics --json` shows `runtimeStatus.idleSleeping`.

### Monitor

- `hostlier ui` opens a local dashboard. Each app has Overview, Metrics, Logs, Activity, Resources and Settings. Changes are shown as CLI commands to copy; they go through normal approval. The printed URL holds a local browser session; controller credentials stay in the CLI.
- `hostlier usage APP` shows observed consumption.
- Hostlier installs a minimal OpenTelemetry collector on each node automatically. See [Diagnostics](diagnostics.md).

## Properties

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `resources.cpu` | string | unlimited | `0.001`–`1024`, millicore steps | CPU limit per replica. |
| `resources.memory` | string | unlimited | Positive quantity, e.g. `512Mi` | Memory limit per replica. |
| `replicas` | integer | `1` | ≥ 0; max 1 with volumes | Desired replicas. |
| `sleepAfter` | duration | — | `1s`–`720h`; see pitfalls | Sleep after this long without requests. |

## Commands

| Command | Description |
| --- | --- |
| `hostlier scale APP [--replicas N] [--cpu CORES] [--memory SIZE]` | Change capacity. Supply at least one flag. |
| `hostlier usage APP` | Observed resource use. |
| `hostlier ui [--port PORT]` | Local dashboard. |
| `hostlier operation ID --watch` | Reattach to a scale operation. |

| Flag | Default | Description |
| --- | --- | --- |
| `--replicas N` | current | Nonnegative integer. |
| `--cpu CORES` | current | CPU per replica. |
| `--memory SIZE` | current | Memory per replica. |
| `--server NAME` | selected profile | Target controller. |
| `--port PORT` (`ui`) | automatic | Local dashboard port. |

## Common pitfalls

**No flags.** `ARGUMENTS: Usage: scale APP --cpu CORES --memory SIZE --replicas COUNT (supply at least one)`.

**Bad replica count.** `ARGUMENTS: Replicas must be a nonnegative integer`.

**Replicas with volumes.** `INVALID_CONFIG: Persistent volumes support only one replica`.

**CPU format.** `INVALID_CONFIG: CPU must be 0.001 to 1024 cores in increments of 0.001`.

**Deleted or unknown app.** `NOT_FOUND: Application not found`.

**Scale can't change anything else.** `INVALID_SCALE: Scale may change only CPU, memory, requests and replicas`. Use `deploy` for other changes.

**`sleepAfter` rejected.** `INVALID_CONFIG: sleepAfter requires a single stateless HTTP service with one replica and no CPU autoscaler`. The app must be a public HTTP service with one endpoint, one replica, no volumes, no sidecars, not a worker and no `autoscaling`. Path routes are allowed.

**`sleepAfter` out of range.** `INVALID_CONFIG: sleepAfter must be a duration between 1s and 720h`.

**Scale and rollback cancel sleep.** Manual scale and rollback clear `sleepAfter`. Deploy again to restore it.

## Advanced

- Automatic replica scaling with `autoscaling` and `requests`: [Autoscaling](autoscaling.md).
- Collector setup and metrics queries: [Diagnostics](diagnostics.md).

## Related

- [App lifecycle](app-lifecycle.md)
- [Autoscaling](autoscaling.md)
- [Logs](logs.md)
