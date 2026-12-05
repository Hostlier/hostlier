# Go workflows and activities

A Go workflow is a durable program you write in Go and install on your server. Hostlier runs it in a private K3s pod, saves each step's result and checkpoints, and resumes from the last saved point after a crash or restart. Workflows can sleep for days, wait for external signals, run on a schedule, and be started through their own HTTPS API. Use them for multi-step jobs that must not lose progress or repeat completed work.

## Before you start

- A K3s controller. Other runtimes reject application workflow runs.
- Go 1.24.0 or newer on your machine.
- Package install permission on the controller (administrator-approved upload). See [Controller package deploy hooks](package-deploy.md).
- For network isolation to apply, the cluster must enforce Kubernetes NetworkPolicy.

## Quick start

Install the SDK into your module:

```sh
hostlier sdk install go --directory ./my-workflow
```

It adds the package `my-workflow/hostlierworkflow`; import it as `workflowkit "YOUR_MODULE/hostlierworkflow"`. Define activities with `workflowkit.BuildActivity`, the workflow with `workflowkit.BuildWorkflow`, and serve it from `main` with `program.Serve(context.Background(), os.Stdin, os.Stdout)`. See the runnable [batch example](../../examples/go-workflow/main.go).

Build a static Linux binary and install it:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o ./batch-total ./examples/go-workflow
hostlier package install batch-total --file ./batch-total --server production
```

Run it with an input file containing `{"values":[10,20,30],"failOnce":true}`:

```sh
hostlier workflow run batch-total --request-id batch-001 --file input.json --server production
hostlier workflow status RUN_ID --server production     # wait for "failed"
hostlier workflow resume RUN_ID --server production     # finishes with 60
hostlier workflow history RUN_ID --output history.jsonl --server production
hostlier workflow replay --file history.jsonl
```

The first attempt checkpoints the total `10` and fails on purpose. The resumed pod restores that checkpoint and finishes.

## How it works

- **One pod per attempt.** The whole workflow and its activities run in one non-root Job with a read-only root, resource limits, a deadline and private scratch. It gets no host mounts, Kubernetes credentials, Service or Ingress. The controller talks to it over `kubectl attach`; the pod opens no listener.
- **Network.** Inbound traffic is denied. Outbound DNS and public internet are allowed; private, loopback and link-local metadata ranges are blocked.
- **Pinned code.** Starting a run pins the installed binary's digest. Replacing the package later does not affect accepted runs. Hostlier builds a scratch image from the binary itself; no Dockerfile, registry or host build is involved.
- **Request IDs.** A request ID is scoped to the caller. Repeating the same request returns the existing run. Changing its input, digest or limits under the same ID is rejected.
- **Durable steps.** `workflowkit.Execute[In, Out](ctx, "step-id", "activity", input)` runs an activity once. On replay, completed activities return their recorded output without running again.
- **Checkpoints.** Inside an activity, `ActivityContext.Checkpoint(value)` returns only after the controller has saved it. On recovery the activity starts again and `Restore(&value)` gives the last saved value.
- **Timers and signals.** `workflowkit.Sleep` and `SleepUntil` release the pod and resume later. `workflowkit.WaitForSignal[T](ctx, "step-id", "name", timeout)` releases the pod with status `waiting` until a signal arrives, or returns `ErrSignalTimeout`.
- **Recovery.** A lost pod or controller restart resumes automatically only if the interrupted activity is marked `ResumeSafe: true`. Otherwise the run is blocked, because the effect may already have happened. An activity that returns an error fails the run; resume it manually. Automatic transport recovery stops after three consecutive failed attempts; a manual resume resets that count.
- **Storage.** The journal is encrypted in the controller's `state.db` and included in controller backups. Keep the encryption key and the private `workflow-programs` directory when recovering.
- **Cleanup.** After each attempt the pod, scratch and image reference are removed. Successful and cancelled runs release their pinned binary; failed or blocked runs keep it for recovery. History is kept until removed by a future retention feature.

## Properties

### `kind: workflow`

Deploys a workflow with an optional schedule and HTTPS API.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` (required) | integer | — | `2` | |
| `kind` (required) | string | — | `workflow` | |
| `source.workflow` (required) | object | — | See [cron workflow properties](cron.md#properties) | `package`, `input`, `timeoutSeconds` (0–86400), `digest`. |
| `schedule` | string | — | Standard cron or descriptor | Optional recurring start. |
| `timeZone` | string | `Etc/UTC` | Named IANA zone | |
| `api` | object | — | See below | Optional HTTPS API. |
| `resources`, `requests` | object | `0.5` CPU, `256Mi` | | Pod limits. |
| `secrets` | map | — | | Secrets for the run. |
| `access` | object | — | Requires `api.route`; not with `api.auth.mode: hmac` | Invite-only API. See [Invite-only apps](invite-access.md). |

`kind: workflow` does not accept images, commands, `env`, `configs`, `security`, endpoints, ports, sidecars, volumes, replicas, autoscaling or `sleepAfter`.

### `api`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `route` (required) | string | — | HTTPS hostname or hostname with path | Public address. |
| `auth.mode` | string | `controller` | `controller`, `public`, `bearer`, `hmac` | `controller` requires a Hostlier credential with admin or `workflows.run` scope. |
| `auth.secret` | string | — | Secret name; required for `bearer`/`hmac`, not allowed otherwise | Token or signing key. Also exposed to the run as `WORKFLOW_API_SECRET`. |
| `auth.header` | string | `X-Hostlier-Signature-256` | `hmac` only | Signature header. |
| `syncWaitSeconds` | integer | `0` | 0–60 | Longest `?wait=` a caller may request. |
| `allowSignals` | boolean | `false` | | Enable the signal endpoint. |
| `allowCancel` | boolean | `false` | | Enable the cancel endpoint. |

API endpoints:

- `POST ROUTE` or `ROUTE/runs` starts a run with the JSON body as input. An optional `Idempotency-Key` header de-duplicates; reusing it with different input returns `409`. Returns `202 {runId, status, statusUrl}`, or `200 {runId, status, output}` if it finishes within `?wait=SECONDS`.
- `GET ROUTE/runs/RUN_ID` (or `ROUTE/RUN_ID`) returns status, `waitingSignal`/`wakeAt` and, on success, `output`.
- `POST ROUTE/runs/RUN_ID/signal/NAME` delivers a JSON signal (needs `allowSignals`).
- `POST ROUTE/runs/RUN_ID/cancel` cancels (needs `allowCancel`).

### Run limits

| Limit | Value |
| --- | --- |
| Default CPU / memory | `0.5` / `256Mi` |
| Default / maximum attempt deadline | 1 hour / 24 hours |
| Simultaneous runs | 4 |
| Queued active runs | 1,000 |
| Activity positions per run | 1,000 |
| History transitions per run | 10,000 (about 64 MiB of data) |
| Input, output, checkpoint size | under 64 KiB JSON |
| Scratch / ephemeral storage | 256 MiB / 512 MiB |

## Commands

| Command | Description |
| --- | --- |
| `hostlier sdk install go [--directory DIR]` | Install the Go SDK. `workflow-go` is an alias. |
| `hostlier package install NAME --file BINARY` | Install a workflow binary. |
| `hostlier workflow run PACKAGE --request-id ID` | Start a run. |
| `hostlier workflow runs` | List recent runs. |
| `hostlier workflow status\|resume\|cancel RUN_ID` | Inspect or change a run. |
| `hostlier workflow signal RUN_ID NAME [--file PAYLOAD.json]` | Deliver a signal. |
| `hostlier workflow history RUN_ID --output FILE` | Export history to a new private file. |
| `hostlier workflow replay --file FILE` | Show an exported history offline. |
| `hostlier workflow reconcile-step RUN_ID STEP_ID --decision retry\|complete [--file OUTPUT.json]` | Resolve an interrupted infrastructure step. |
| `hostlier sdk credential export --output FILE` | Export a credential for the Go client. |

`workflow run` flags:

| Flag | Default | Description |
| --- | --- | --- |
| `--request-id ID` (required) | — | Idempotency key. |
| `--file INPUT.json` | `{}` | Input. |
| `--cpu CORES` | `0.5` | CPU limit. |
| `--memory SIZE` | `256Mi` | Memory limit. |
| `--for DURATION` | `1h` | Attempt deadline, up to 24h. |
| `--infra-ops OPS` | none | Allowed infrastructure operations. |
| `--infra-apps APPS` / `--infra-resources RES` | none | Allowed targets. |
| `--server NAME` | selected profile | Controller. |

## Common pitfalls

**Non-deterministic workflow code.** Put I/O, clocks, randomness and goroutines inside activities. If the workflow produces different step IDs, names or inputs on replay, the run is blocked. Go does not check this for you.

**Reused step IDs.** IDs must be unique within a run, including loop iterations (for example `charge-3`).

**Side effects repeating.** A crash between an external effect and its checkpoint can repeat the effect. Use the stable `ExecutionID` as an idempotency key with external systems.

**Run blocked after restart.** Activities without `ResumeSafe: true` block instead of retrying. `workflow resume` cannot bypass this; inspect the external system first.

**Files lost between attempts.** `WorkDir` is removed after each activity attempt. Checkpoints must be self-contained.

**Wrong architecture.** Build with `GOARCH` matching the server (`amd64` or `arm64`).

**Runtime not K3s.** `CONTROLLER_MODE: Workflow cron jobs require the K3s workflow runtime`.

**`kind: workflow` field errors.** `kind: workflow requires source.workflow`; `Workflow deployments do not accept container images, commands, endpoints, sidecars, volumes, or service autoscaling`; `Workflow api.syncWaitSeconds must be between 0 and 60`; `Workflow api.auth.mode must be public, bearer, hmac, or controller`; `secrets.WORKFLOW_API_SECRET conflicts with api.auth.secret`.

**Access on a workflow.** `access on kind: workflow requires api.route`; `access cannot be combined with api.auth.mode: hmac; webhook senders cannot sign in`.

**API secret unavailable.** If the pinned secret cannot be decrypted, the API returns `503 AUTH_UNAVAILABLE`.

**History files are plaintext.** `workflow history` writes inputs, outputs and checkpoints in clear text (mode 0600, never overwriting). `replay` only displays; it is not a tamper-proof audit record.

**Cancelling the Go context.** After the controller accepts a run, cancelling your context does not cancel the run. Call `client.Cancel`.

## Advanced

### Infrastructure operations

Workflows can call controller operations without holding credentials: `AppStatus`, `ResourceStatus`, `BackupDatabase`, `BackupAppDatabase`, `BackupVolume`, `RestoreVolume`, `AppAction` (`start`/`stop`/`restart`) and `ScaleApp`, or the generic `RunInfraOp`. They are denied by default. A run may call one only if `--infra-ops` and `--infra-apps`/`--infra-resources` name it, the approval review (`infraScope`) accepts it, and the run owner still has the permission. Read-only operations retry safely; an interrupted mutating operation blocks the run until `workflow reconcile-step`.

### Start runs from Go

```go
client, err := workflowkit.OpenClient("credential.json")
if err != nil { return err }
ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
defer cancel()

type Input struct { Values []int64 `json:"values"` }
type Output struct { Total int64 `json:"total"` }

output, run, err := workflowkit.RunAndWait[Input, Output](
    ctx, client, "batch-total", Input{Values: []int64{10, 20, 30}},
    workflowkit.RunOptions{RequestID: "batch-001"},
)
// Keep run.ID even if waiting times out.
```

`client.RunWorkflow` returns after acceptance; `client.Wait` and `client.Result` reconnect later. `RunOptions.Digest` pins a known digest. A pending approval returns `*workflowkit.ApprovalRequired`; after approval, call `client.ExecuteApproval(ctx, id, &run)`. See the [SDK client example](../../examples/go-workflow-client/main.go).

### Deployment workflows

The same builder can describe a deployment graph (`Definition.Deployment` with `Steps` and `Bindings`); `program.DeploymentSpec()` returns the project's `workflow` field. `client.PlanDeployment`, `PlanningStatus`, `ApplyDeployment` and `DeploymentStatus` drive it with the usual approval. Deployment activities use `BuildActivity(Activity{Deployment: &DeploymentActivity{Contract, Plan, Apply, Inspect}})`. See [Products and workflows](products-and-workflows.md).

## Related

- [Scheduled jobs (cron)](cron.md)
- [Products and workflows](products-and-workflows.md)
- [Invite-only apps](invite-access.md)
- [Backup and recovery](backup-and-recovery.md)
