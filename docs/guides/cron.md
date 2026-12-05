# Scheduled jobs (cron)

Cron jobs run work on a schedule. A job can call an HTTP endpoint, run a command in a container, or start a Go workflow. You can declare a job on its own (`kind: cron`) or attach jobs to an existing service with a `cron:` map so they reuse the service's image and settings. Use cron for reports, syncs, cleanups and other periodic tasks.

## Before you start

- A connected CLI with all-access permissions. Cron changes follow the controller's approval policy. See [Connect your laptop](connect.md).
- What each target needs:

| Target | Needs |
| --- | --- |
| `http:` | Any compute controller (not a memory controller). |
| Container command | A K3s controller or an enrolled K3s worker (`--on HOST`). |
| `workflow:` | A K3s controller with the workflow runtime and an installed workflow package. See [Go workflows](go-workflows.md). |

## Quick start

Call an API every hour. Save as `sync.hostlier`:

```yaml
version: 2
kind: cron
name: sync-api
schedule: "0 * * * *"
timeZone: Europe/London
http:
  method: POST
  url: https://api.example.com/webhooks/sync
  headers:
    Content-Type: application/json
    Authorization: "Bearer ${API_TOKEN}"
  body: '{"mode":"incremental"}'
secrets:
  API_TOKEN: secret://billing-api-token
```

```sh
hostlier secret set billing-api-token
hostlier plan --file sync.hostlier
hostlier deploy --file sync.hostlier
hostlier cron status sync-api
hostlier cron run-now sync-api
hostlier cron history sync-api
```

Run a container command at 07:00 London time on weekdays:

```yaml
version: 2
kind: cron
name: report
schedule: "0 7 * * 1-5"
timeZone: Europe/London
source:
  image: docker.io/library/busybox:1.37
command: [sh, -c]
args: ["echo report completed"]
resources:
  cpu: "0.25"
  memory: 64Mi
```

## How it works

- **Schedules.** Use a five-field cron expression or a descriptor such as `@daily` or `@weekly`. The time zone is separate (`timeZone`), and defaults to `Etc/UTC`.
- **Deploying.** `plan` previews the schedule and pinned image or workflow digest. `deploy` enables the schedule. Deploying again updates the job and keeps its paused state and history.
- **No overlap.** A scheduled run is skipped while the previous one is still running. A missed start is run late only if it is less than 5 minutes overdue. `run-now` starts a run even while paused, and manual runs can overlap.
- **Container jobs** run as Kubernetes Jobs with no retries. Each runs to completion with no route, volume or always-on process. K3s keeps 3 successful and 3 failed runs and removes finished runs after 24 hours; logs are available while the run's pod exists.
- **HTTP jobs** run inside the controller as one-step durable workflows. Header values can use `${NAME}` placeholders that are filled from the job's `secrets`. Any 2xx response is success. The request follows up to 5 redirects, never downgrades from HTTPS to HTTP, and drops custom headers when redirected to another host. Targets that resolve to private, loopback, link-local, CGNAT or other non-public addresses are refused.
- **Workflow jobs** start a run of an installed Go workflow on each tick. The package digest is pinned at plan time. Inspect runs with `hostlier workflow status RUN_ID`.
- **History.** Every run, whatever the target, is recorded in the controller's durable workflow journal, so `cron history` works for all three.
- **Service jobs** (`cron:` map) reuse the service revision's image, `env`, `secrets`, managed files, resources and security settings, but run in their own pods without volumes, sidecars or a listener. They share the service's swarm. Stopping the service leaves its jobs scheduled; deleting the service deletes them.

## Properties

### Standalone `kind: cron`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` (required) | integer | — | `2` | |
| `kind` (required) | string | — | `cron` | |
| `schedule` (required) | string | — | Standard cron or descriptor, max 128 chars; no `TZ=`, no `@every` | When to run. |
| `timeZone` | string | `Etc/UTC` | Named IANA zone, not `Local`, max 128 chars | Schedule time zone. |
| `http` | object | — | See below | HTTP target. |
| `source.image` / `source.container` | | — | | Container target image. |
| `source.workflow` | object | — | See below | Workflow target. |
| `command`, `args` | list | — | | Container command (container target only). |
| `env`, `configs`, `security`, `shutdown` | | — | | Container target only. |
| `resources`, `requests` | object | — | | Container and workflow targets. |
| `secrets` | map | — | | Container and HTTP targets. |
| `swarm` | string | default swarm | Existing swarm | Swarm to register in. |

Choose one target. Standalone cron does not accept `port`, `route`, `endpoint(s)`, `proxy`, `health`, `replicas`, `autoscaling`, `sleepAfter`, `sidecars`, `volumes`, `dependencies`, `bindings`, `workflow`, `fused`, `exports`, `auth`, `idleTimeout`, `timeoutSeconds`, `api` or `access`.

### `http`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `url` (required) | string | — | `http://` or `https://`, no user info, max 2048 chars | Target URL. |
| `method` | string | `GET` | `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD` | HTTP method. |
| `headers` | map | — | At most 32; names letters/digits/`-` up to 128 chars; values up to 4096 chars, no newlines | Request headers. `${NAME}` is replaced from `secrets`. |
| `body` | string | — | At most 64 KiB; not with `GET` or `HEAD` | Request body. |
| `timeoutSeconds` | integer | `30` | 0–300 (0 means 30) | Request timeout. |

### `workflow` (`source.workflow` or a service job's `workflow`)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `package` (required) | string | — | Lowercase letters, digits, hyphens; not ending in `-` | Installed workflow package. |
| `input` | any JSON | `{}` | Under 64 KiB as JSON | Input for each run. |
| `timeoutSeconds` | integer | runtime default (1 hour) | 0–86400 | Attempt deadline. |
| `digest` | string | set at plan time | 64 lowercase hex characters | Pinned package digest. |

### Service `cron.NAME`

`NAME` starts with a lowercase letter and ends with a letter or digit.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `schedule` (required) | string | — | As above | When to run. |
| `timeZone` | string | `Etc/UTC` | As above | |
| `command` | list | — | First element nonempty | Command to run in the service image. |
| `args` | list | — | | Arguments. |
| `http` | object | — | As above | HTTP target. |
| `workflow` | object | — | As above | Workflow target. |

Each job declares exactly one of `command`, `http` or `workflow`. Version 1 and version 2 services both support `cron:`.

## Commands

| Command | Description |
| --- | --- |
| `hostlier cron status NAME` | Show the schedule, revision and pause state. |
| `hostlier cron pause NAME` | Stop automatic runs. Running jobs continue. |
| `hostlier cron resume NAME` | Resume automatic runs. |
| `hostlier cron run-now NAME` (or `run`) | Start a run now and print its run ID. |
| `hostlier cron history NAME` | List recent runs. |
| `hostlier cron logs NAME RUN_ID` | Show a container run's logs. |
| `hostlier cron delete NAME` | Remove the schedule, active runs and history. |

Use `SERVICE/JOB` as `NAME` for a job declared in a service file.

| Flag | Default | Description |
| --- | --- | --- |
| `--tail N` (logs) | all | Number of log lines. |
| `--server PROFILE` | selected profile | Controller to use. |
| `--on HOST` | controller | Enrolled K3s worker. |

`init` flags for cron (`hostlier init --kind cron` or `hostlier init --add cron --name NAME`):

| Flag | Default | Description |
| --- | --- | --- |
| `--schedule EXPR` | — | Schedule. |
| `--time-zone ZONE` | `Etc/UTC` | Time zone. |
| `--command JSON`, `--args JSON` | — | Container command as a JSON array. |
| `--image`, `--context`, `--architecture` | — | Container source (standalone only; attached jobs inherit the service image). |
| `--http-url`, `--http-method`, `--http-body`, `--timeout` | — | HTTP target. |
| `--workflow PACKAGE`, `--workflow-input JSON` | — | Workflow target. |

## Common pitfalls

**Wrong version.** `INVALID_CONFIG: kind: cron requires version 2`.

**Service fields on a cron job.** `Cron jobs do not accept service, routing, health or replica settings` and `Standalone cron jobs do not accept sidecars, persistent volumes, dependencies, workflows or exports`.

**`TZ=` or `@every` in the schedule.** `INVALID_CONFIG: Specify a Kubernetes cron schedule and a separate timeZone`. Put the zone in `timeZone`. An unparseable expression gives `Invalid cron schedule`; a bad zone gives `Use a named time zone such as Etc/UTC or Europe/London`.

**Container settings on an HTTP job.** `HTTP cron jobs do not accept container source, command, env, configs, resources or security settings`.

**Body on GET.** `GET and HEAD HTTP cron requests cannot include a body`. Set `method: POST`.

**Missing secret for a header.** The run fails with `missing secret NAME for HTTP cron header`. Add `NAME` to `secrets`.

**Calling an internal service.** HTTP jobs refuse private and loopback targets (`HTTP cron target resolved to a non-public IP address`). Call a public route instead.

**Env or secrets on a workflow job.** `Workflow cron jobs do not accept container commands, env, secrets, configs or security settings`. Pass values through `input`.

**More than one target in a service job.** `Each service cron job must declare only one of command, http or workflow`. A job with none fails with `Each service cron job requires an explicit command, http or workflow`.

**Cron on a worker.** `INVALID_CONFIG: cron requires an application service`.

**Wrong controller.** `CONTROLLER_MODE: Standalone cron jobs require K3s`, `Service cron jobs require K3s`, `Workflow cron jobs require the K3s workflow runtime`, or `HTTP cron jobs cannot run on a memory controller`. Deploy container jobs to a K3s host with `--on HOST`, or use an HTTP target.

**Logs for HTTP or workflow runs.** `cron logs` returns `WORKFLOW_LOGS`. Use `hostlier workflow status RUN_ID` or `hostlier workflow history RUN_ID`.

**Access block.** `INVALID_CONFIG: access is not supported on kind: cron`.

**Jobs fail after a healthy deploy.** If a service becomes healthy but its jobs cannot be reconciled, the operation reports a failure and keeps the healthy revision. Deploy again to reconcile the jobs.

**Removing a job.** Remove it from the file and deploy. `hostlier cron delete SERVICE/JOB` removes it immediately, but the next deploy recreates it if it is still declared.

**Controller state upgrade.** The first cron deployment upgrades controller state (to version 4 for standalone jobs, version 5 for service jobs). Older controllers cannot read it afterwards.

## Advanced

### Jobs attached to a service

```yaml
version: 1
name: analytics
image: ghcr.io/acme/analytics:1.0
port: 3000
route: analytics.apps.example.com
cron:
  daily-report:
    schedule: "0 7 * * 1-5"
    timeZone: Europe/London
    command: ["/app/analytics", "report"]
    args: ["--daily"]
  sync-billing:
    schedule: "0 * * * *"
    workflow:
      package: billing-sync
      input:
        mode: incremental
```

Plan and deploy the service as usual; the plan includes job changes and removals. Manage jobs with `hostlier cron status analytics/daily-report`.

### Workflow job

```yaml
version: 2
kind: cron
name: sync-billing
schedule: "0 * * * *"
source:
  workflow:
    package: billing-sync
    input:
      mode: incremental
    timeoutSeconds: 900
resources:
  cpu: "0.5"
  memory: 256Mi
```

Workflow pods can reach public internet and DNS but not private or cluster networks. For a workflow that also needs an HTTP API, use [`kind: workflow`](go-workflows.md) with `schedule:`.

## Related

- [Functions](functions.md) — a function's `schedule:` uses an HTTP cron job.
- [Go workflows and activities](go-workflows.md)
- [Logs](logs.md)
- [Swarms](swarms.md)
- [`.hostlier` schema reference](schema.md)
