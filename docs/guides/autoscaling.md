# Autoscaling and idle sleep

Hostlier can change an app's capacity on its own in two ways. **Autoscaling** adds and removes replicas based on CPU use, using the Kubernetes Horizontal Pod Autoscaler. **Idle sleep** (`sleepAfter`) stops a single-replica web service when nobody uses it and starts it again on the next request. Use autoscaling for busy stateless services with changing load, and idle sleep for low-traffic services you want to cost nothing while idle.

For setting replicas, CPU and memory by hand, see [Scale and monitor](scale-and-monitor.md).

## Before you start

Autoscaling needs:

- A K3s controller with a healthy metrics-server that reports fresh node samples.
- A **version 1** project with explicit `requests` and `resources` (limits) for both CPU and memory, and no sidecars or volumes.
- A product policy captured for the app. Deploy it once as a product with `product.policy`. See [Products and workflows](products-and-workflows.md).

Idle sleep needs:

- A public HTTP service with one replica, no sidecars, no volumes, and no autoscaling.

## Quick start

### Autoscaling

```yaml
version: 1
name: api
image: ghcr.io/acme/api:1.4.0
port: 8080
route: api.example.com
replicas: 2
requests:
  cpu: "0.25"
  memory: 128Mi
resources:
  cpu: "1"
  memory: 512Mi
autoscaling:
  minReplicas: 2
  maxReplicas: 6
  cpuTargetPercent: 70
```

Use this as the `app` of a product whose `policy.maxReplicas` is at least 6, then:

```sh
hostlier product plan --file product.yaml
hostlier product deploy --file product.yaml
hostlier status api
```

The plan shows an `autoscalingDelegation` section with the policy, the capacity at `maxReplicas`, and the scaling rates. Later updates can use plain `hostlier deploy`; the captured policy still applies.

### Idle sleep

```yaml
version: 2
name: docs
source:
  image: ghcr.io/acme/docs:1.0
endpoint:
  exposure: public
  port: 8080
  route: docs.example.com
sleepAfter: 10m
```

```sh
hostlier deploy
```

After 10 minutes with no requests the service stops. The next request waits while it starts, then is answered.

## How it works

### Autoscaling

- **Kubernetes does the scaling.** Hostlier creates a HorizontalPodAutoscaler (`autoscaling/v2`) targeting average CPU use as a percentage of the CPU **request**. It adds at most 1 pod every 60 seconds and removes at most 1 pod every 300 seconds, after a 300-second scale-down stabilization window. These rates are fixed.
- **Activation.** The autoscaler is turned on only after the new revision is ready and traffic has switched to it.
- **Pausing.** Manual `scale`, `stop`, `restart`, `rollback` or a replacement deployment pauses the autoscaler before changing anything. A later deploy that includes `autoscaling` is the approval to resume.
- **Self-protection.** Hostlier pauses the autoscaler if the metrics API is unavailable for 5 minutes, if someone changes or removes the HPA outside Hostlier, or if the target deployment changes unexpectedly.
- **While Hostlier is down** the HPA keeps working on its own. Behavior with missing metrics then follows Kubernetes.
- **Approval activates it.** Editing the file or running `hostlier plan` does nothing; autoscaling starts only from an approved `deploy` or `product deploy`. An app you set to 0 replicas is never woken by the autoscaler.
- **Status.** `hostlier status APP` shows approved initial/manual replicas separately from live desired/ready counts, the HPA conditions, `lastScaleTime`, and the last 64 autoscaling lifecycle events.
- **Capacity review.** The plan reports the maximum capacity (`maxReplicas` × limits). During a replacement, the current app counts as `maxReplicas` for overlap estimates.

### Idle sleep

- Hostlier's idle gateway sits in front of the route. After `sleepAfter` with no requests it stops the service (0 replicas) and keeps the route.
- The first request after that starts one replica, waits for readiness and is forwarded once. If the wake does not finish within 90 seconds, the caller gets `503 Service could not wake`.
- Several sleeping services can share one hostname; requests go to the longest matching path.
- Functions (`kind: function`) always use idle sleep, set by `idleTimeout` (default 5m). See [Functions](functions.md).

## Properties

### `autoscaling`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `minReplicas` (required) | integer | — | 1 to `maxReplicas` | Fewest replicas. |
| `maxReplicas` (required) | integer | — | `minReplicas` to 100, and ≤ product `policy.maxReplicas` | Most replicas. |
| `cpuTargetPercent` (required) | integer | — | 1–100 | Target average CPU use, as a percent of `requests.cpu`. |

Related top-level fields:

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `replicas` | integer | `1` | Between `minReplicas` and `maxReplicas` | Starting count. |
| `requests.cpu`, `requests.memory` (required with autoscaling) | string | — | Version 1 only; not above the limits | Kubernetes requests. |
| `resources.cpu`, `resources.memory` (required with autoscaling) | string | — | | Limits per replica. |

### `sleepAfter`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `sleepAfter` | duration | off | `1s`–`720h` | Idle time before the service stops. |

## Commands

Autoscaling and idle sleep are set in the project file and applied with `hostlier deploy` (or `hostlier product deploy`). `hostlier status APP` shows the autoscaler's state.

| Command | Effect |
| --- | --- |
| `hostlier scale APP --replicas N` | Sets a fixed count. **Replaces** autoscaling and turns off `sleepAfter` for the deployed revision. |
| `hostlier stop`, `restart`, `rollback` | Pauses the autoscaler. Redeploy to resume. |

See [Scale and monitor](scale-and-monitor.md) for `scale` flags.

## Common pitfalls

**Version 2 project.** `INVALID_CONFIG: Autoscaling requires stateless version 1 with explicit requests and limits`. Autoscaling and `requests` currently work only in version 1 files (`Explicit resource requests currently require version 1`).

**Missing requests or limits.** `Requests require explicit CPU and memory requests and limits`, or `Requests must not exceed limits`.

**Bounds.** `Autoscaling requires 1 <= minReplicas <= maxReplicas <= 100 and CPU target 1 to 100`. Omitting a field counts as 0 and fails this check.

**Starting replicas outside the range.** `Initial replicas must be within autoscaling bounds`. With `minReplicas: 2`, set `replicas: 2` or more; the default is 1.

**Not K3s.** `AUTOSCALING_RUNTIME: Autoscaling requires k3s`.

**No product policy.** `PRODUCT_POLICY: Autoscaling requires an explicit retained product policy`. Deploy the app once through a product with `policy`. A `maxReplicas` above the policy gives `Autoscaling maximum violates retained product policy`.

**Metrics-server.** `AUTOSCALING_METRICS: Autoscaling requires a healthy metrics-server`, `Metrics-server has no current samples`, or `Metrics-server samples are stale` (older than 2 minutes). Fix metrics-server before deploying.

**Autoscaling stopped after a manual action.** Manual scale, stop, restart and rollback pause it on purpose. Deploy again to resume.

**Autoscaler paused by itself.** Check `hostlier status APP`. Reasons include metrics unavailable for 5 minutes, policy drift and external removal. Redeploy after fixing the cause.

**Autoscaling with sidecars or volumes.** Not supported. Volumes also limit an app to one replica (`REPLICAS: Persistent volumes support only one replica`).

**Idle sleep conditions.** `INVALID_CONFIG: sleepAfter requires a single stateless HTTP service with one replica and no CPU autoscaler`. It cannot be combined with `autoscaling`, replicas other than 1, sidecars, volumes, workers, more than one endpoint, or a non-`http` protocol.

**Idle sleep and product policy.** If the app has a product policy without `allowZero: true`, `sleepAfter` fails with `PRODUCT_POLICY: Replica count violates retained product policy`.

**Slow first request.** Wake time is the container start plus readiness. Keep images small, make health checks fast, or raise `sleepAfter`.

**Functions.** Functions reject `autoscaling` and replicas other than 1. They scale between 0 and 1 with `idleTimeout`.

**Cron and workflows.** `kind: cron` and `kind: workflow` reject `autoscaling` and `sleepAfter`.

**Multiple replicas on a non-K3s server.** `UNSUPPORTED_REPLICAS: Multiple application replicas require k3s`.

## Advanced

### Sizing the CPU target

The HPA compares use against `requests.cpu`, not the limit. With `requests.cpu: "0.25"` and `cpuTargetPercent: 70`, Kubernetes adds pods when average use passes about 0.175 cores per pod. Set requests near normal use and limits for bursts.

### Swarms

Autoscaling is configured per app. Swarm membership does not change how it works; the app's replicas run wherever its K3s controller places them. See [Swarms](swarms.md).

## Related

- [Scale and monitor](scale-and-monitor.md)
- [Functions](functions.md)
- [Products and workflows](products-and-workflows.md)
- [Swarms](swarms.md)
- [`.hostlier` schema reference](schema.md)
