# Go workflows and activities

Hostlier can run an installed Go workflow executable in a **private K3s pod**.
The complete workflow and its activities run in the same pod for each attempt.
The controller schedules work, commits checkpoints and history, and removes the
pod, scratch storage and transient image reference when that attempt ends.

Deployment and application workflows share `BuildWorkflow`, `BuildActivity`,
an encrypted execution journal, activity receipts, status and history export.
Deployment workflows keep Hostlier's existing plan, approval, apply and inspection
execution model. Application workflows use private pods and checkpoint recovery.
The execution driver determines recovery and resource ownership; completing a
deployment run never deletes its deployed resources.

## Author and install

Create a Go module declaring Go 1.24.0 or newer, then install the bundled SDK:

```sh
hostlier sdk install go --directory ./my-workflow
```

The command writes one public package at `my-workflow/hostlierworkflow`. Import
it as `workflowkit "YOUR_MODULE/hostlierworkflow"`. It adds the bundled Connect
and protobuf requirements and checksums to `go.mod`/`go.sum` without downloading
or running project code. A later Go build needs those dependencies available in
the module cache or through your configured Go proxy. Newer dependency versions
are preserved. Only an SDK directory bearing its ownership marker is replaced.
`workflow-go` remains an alias for the same installation.

Use `workflowkit.BuildActivity` to validate each activity, then
`workflowkit.BuildWorkflow` with a named, versioned `Definition`, a
deterministic `Run` function, and an activity registry. `main` calls
`program.Serve(context.Background(), os.Stdin, os.Stdout)`. Standard output is
reserved for the protocol. Activity failures are retained in protected history;
arbitrary standard-error logs are not retained by this implementation.

The runnable [batch example](../../examples/go-workflow/main.go) demonstrates
typed activity results, checkpoints and an optional first-attempt failure.
Inside this repository, build it for the controller's Linux architecture:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o ./batch-total ./examples/go-workflow
hostlier package install batch-total --file ./batch-total --server production
```

Use `GOARCH=arm64` for an ARM controller. In your own module, build your main
package instead of `./examples/go-workflow`. Installation uses Hostlier's existing
administrator-approved package upload. Starting a workflow verifies and pins the
installed digest; replacing the package later does not change an accepted run.
The controller constructs a scratch image from the static executable without a
Dockerfile, host build, registry push, or execution of user code on the host.

## Run, inspect and resume

Save an input file, for example:

```json
{"values":[10,20,30],"failOnce":true}
```

Then run:

```sh
hostlier workflow run batch-total --request-id batch-001 --file input.json --server production
hostlier workflow status RUN_ID --server production
hostlier workflow resume RUN_ID --server production
hostlier workflow history RUN_ID --output history.jsonl --server production
hostlier workflow replay --file history.jsonl
```

`run` returns a durable receipt immediately after acceptance. In this example,
wait for status `failed` before resuming. The first activity attempt checkpoints
the total `10` and fails; the replacement pod restores that progress and finishes
with `60`. `workflow runs` lists recent receipts, and `workflow cancel RUN_ID`
revokes an active attempt and schedules cleanup. Mutations use the existing human
approval mechanism; remote reads require the owning administrator identity.

A request ID is scoped to the caller. Repeating the same request returns the
existing run; changing its input, executable digest or resource limits is
rejected. Use a new request ID for new work.

## Reusable infrastructure operations

Go workflows can invoke built-in controller infrastructure operations directly
through `workflowkit` without holding controller credentials inside the pod.
Each call is authorized against the workflow run owner's exact Hostlier
permissions, recorded durably in the encrypted workflow journal, and replayed
deterministically on subsequent attempts without re-executing completed effects:

- `workflowkit.AppStatus(ctx, stepID, app)` / `workflowkit.ResourceStatus(ctx, stepID, resource)`
- `workflowkit.BackupDatabase(ctx, stepID, resource)` / `workflowkit.BackupAppDatabase(ctx, stepID, app, dep)`
- `workflowkit.BackupVolume(ctx, stepID, app, volume, destination)` / `workflowkit.RestoreVolume(ctx, stepID, app, volume, backupID)`
- `workflowkit.AppAction(ctx, stepID, app, "start"|"stop"|"restart")` / `workflowkit.ScaleApp(ctx, stepID, app, replicas)`

## Run an installed workflow from Go

Export an existing signed controller identity once:

```sh
hostlier sdk credential export --server production --output credential.json
```

The same SDK submits JSON-compatible typed inputs and accepts `context.Context`:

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
// Retain run.ID even if waiting times out; output is valid only when err == nil.
```

`client.RunWorkflow(ctx, name, input, options)` returns after acceptance without
waiting. Use `client.Wait(ctx, run.ID)` and `client.Result(ctx, run.ID, &output)`
to reconnect later. `RunOptions.Digest` optionally pins a known installed digest;
otherwise the SDK resolves it from the controller before requesting execution.
Keep the digest and request ID stable when retrying after a lost submission response.

The Go context controls submission, network requests and waiting. Context values,
Go pointers and cancellation are not serialized into workflow input. Once the
controller accepts work, a cancelled context does not cancel that durable run.
Use `client.Cancel(ctx, run.ID)` for explicit cancellation; `client.Resume` requests
a safe application retry. Activity code receives its own `ActivityContext`, which
embeds the execution's Go context and checkpoint APIs.

Mutations retain Hostlier's existing independent owner approval. A pending review
returns `*workflowkit.ApprovalRequired` with its ID before execution. After approval,
call `client.ExecuteApproval(ctx, approval.ID, &run)` to execute the retained exact
request, then wait for that run. The SDK never grants approval itself.
The [runnable SDK client](../../examples/go-workflow-client/main.go) shows this path:

```sh
go run ./examples/go-workflow-client -credential credential.json -request-id batch-001
# After the returned approval has been reviewed:
go run ./examples/go-workflow-client -credential credential.json -approval APPROVAL_ID
```

This client runs in your Go application with controller connectivity. It does not
add child-workflow calls or network access inside an isolated workflow pod.

## Deployment workflows through the same SDK

Build an inert deployment graph using the same builder:

```go
program, err := workflowkit.BuildWorkflow(workflowkit.Definition{
    Name: "analytics", Version: "v1",
    Deployment: &workflowkit.Deployment{
        Steps: []workflowkit.DeploymentStep{
            {ID: "database", Package: "my-database-provider",
             Config: map[string]any{"database": "analytics"}},
        },
        Bindings: map[string]string{"DATABASE_URL": "database.url"},
    },
})
if err != nil { return err }
graph, err := program.DeploymentSpec()
if err != nil { return err }
// Set graph as the workflow field in your ordinary Hostlier project.
```

Package names and configuration must match your installed provider contracts.
`Definition.Name` and `Version` become the product identity unless an explicit
`Deployment.Product` is supplied. Existing lifecycle phases, dependency ordering,
secret references and resource policies remain valid.

`client.PlanDeployment(ctx, requestID, project)` submits the project for durable
preparation. Poll `client.PlanningStatus(ctx, receipt.ID)` until it succeeds and
returns its plan; failed or interrupted preparation requires inspection of that
receipt. `client.ApplyDeployment(ctx, *receipt.Plan)` requests independent approval
of that exact plan and fingerprint. A pending approval can be resumed with
`ExecuteApproval(ctx, id, &deploymentExecution)`. Observe the operation with
`DeploymentStatus`; its `WorkflowRunID` works with the common status/history API
and CLI. Deployment recovery continues through `workflow inspect` and
`workflow reconcile`, because an uncertain infrastructure effect needs
independent evidence before it can be retried.

Author an installed deployment activity with
`BuildActivity(Activity{Deployment: &DeploymentActivity{Contract: ..., Plan: ...,
Apply: ..., Inspect: ...}})`. The callback signatures are:

```go
Plan(context.Context, workflowkit.DeploymentRequest) (workflowkit.DeploymentPrepared, error)
Apply(context.Context, workflowkit.DeploymentRequest) (workflowkit.DeploymentResult, error)
Inspect(context.Context, workflowkit.DeploymentRequest) (workflowkit.DeploymentInspection, error)
```

Its executable handles the existing `describe` command with `activity.Describe`
and `serve` with `activity.Serve(ctx, os.Stdin, os.Stdout)`. Planning produces inert
reviewable input; apply performs the reviewed effect; inspect observes completion,
absence or uncertainty. These activities use the established administrator-installed
package execution model. They do not gain application checkpoint retry authority.
Existing deployment packages remain compatible.

## Checkpoint and replay contract

- Call `workflowkit.Execute[Input, Output](ctx, "stable-step-id", "activity-name", input)`
  sequentially. IDs must be unique within a run, including iterations of loops.
- Put I/O, clocks, randomness and concurrency inside activities. Workflow
  orchestration must produce the same sequence of activity IDs, names and inputs
  on every replay. Go does not enforce this restriction automatically.
- `ActivityContext.Checkpoint(value)` returns success only after the controller
  commits the checkpoint and its history event atomically. Always handle errors.
- `ActivityContext.Restore(&value)` supplies the latest acknowledged checkpoint.
  On recovery the activity function starts again; it must use that state to skip
  completed work. Arbitrary Go stacks, goroutines and heap objects are not saved.
- `ResumeSafe: true` explicitly promises that effects after the last acknowledged
  checkpoint can safely repeat. Use the stable `ExecutionID` as an idempotency
  key where an external system supports one. A checkpoint cannot atomically
  commit an external side effect: a crash between the effect and checkpoint can
  repeat that effect.
- Completed activities return their recorded outputs on replay without invoking
  their implementation. Changed activity inputs or order block the run.
- A lost pod or controller restart automatically resumes only safe work. An
  interrupted activity without `ResumeSafe` is blocked, because its effect may
  already have occurred. Explicit `resume` cannot bypass this requirement.
  An activity returning an error records a failed run and requires manual resume.

`WorkDir` is temporary per activity attempt. It is removed on return, and the
pod's entire scratch volume is removed after interruption. Checkpoints must be
self-contained or refer to separately durable data; they cannot depend on files
in the old pod.

## Execution and storage

The first implementation supports Hostlier's verified single-local-node K3s
runtime. Docker and in-memory runtimes reject application workflow execution; existing deployment workflows and shared history remain available. Each attempt
uses one non-root Job with a read-only root filesystem, resource limits, a finite
deadline and a private scratch volume. It receives no host mounts, Kubernetes
credentials, Service or Ingress. The controller exchanges messages through
`kubectl attach`; the workflow opens no controller-facing listener.

Network policy denies all ingress and allows outbound DNS and public internet
egress (while blocking private/RFC1918, loopback and link-local metadata CIDRs),
so workflows can call external APIs safely. Durable in-workflow timers are
supported via `workflowkit.Sleep(ctx, "step-id", duration)` and
`workflowkit.SleepUntil(ctx, "step-id", at)`, which release the worker pod while
sleeping and resume durably at wake time. Durable external signals are supported
via `workflowkit.WaitForSignal[T](ctx, "step-id", "signal-name", timeout)`
(returning `workflowkit.ErrSignalTimeout` if the deadline elapses), releasing
the pod with status `waiting` until a signal arrives via `hostlier workflow signal RUN_ID SIGNAL_NAME`, `client.Signal`, or the workflow's exposed HTTP API. Scheduled workflows
are supported via `kind: workflow` (with optional `schedule:` and `api:`) as well as `kind: cron` (`source.workflow`) and service `cron:` entries
— see [Run scheduled jobs](cron.md#run-a-go-workflow-on-a-schedule).

## Declarative `kind: workflow` with schedule and exposed HTTP API

Deploy a consolidated durable workflow using `.hostlier` with `kind: workflow`
to combine an installed Go workflow binary, an optional cron schedule, durable
timers/signals, and an optional user-exposed HTTPS API:

```yaml
version: 2
kind: workflow
name: order-fulfillment
source:
  workflow:
    package: order-fulfillment
    timeoutSeconds: 3600
schedule: "0 * * * *"               # optional recurring cron trigger
timeZone: Europe/London             # optional (default Etc/UTC)
api:                                # optional user-exposed HTTPS API
  route: https://api.example.com/workflows/orders
  auth:
    mode: bearer                    # public | bearer | hmac | controller
    secret: secret://orders-token   # required for bearer or hmac
  syncWaitSeconds: 30               # optional bounded ?wait= cap (0..60)
  allowSignals: true                # enables POST /{runId}/signal/{name}
  allowCancel: false                # opt-in POST /{runId}/cancel
resources:
  cpu: "0.5"
  memory: 256Mi
```

When `api` is configured, Hostlier routes the HTTPS endpoint through Caddy/Nginx
to the controller's loopback workflow API gateway (`127.0.0.1:7466`), enforces
`api.auth` before touching durable workflow state, and isolates runs strictly to
their owning workflow deployment:

- `POST <route>` (or `POST <route>/runs`): starts a run using the JSON body as
  input and optional `Idempotency-Key` header. Returns `202 Accepted` with
  `{ runId, status, statusUrl }`, or blocks up to `?wait=<seconds>` (capped by
  `syncWaitSeconds`) and returns `200 OK` `{ runId, status, output }` if it
  finishes in time.
- `GET <route>/runs/{runId}` (or `GET <route>/{runId}`): returns status,
  `waitingSignal`/`wakeAt`, and `output` once succeeded.
- `POST <route>/runs/{runId}/signal/{name}` (when `allowSignals: true`):
  delivers a JSON signal payload to wake a waiting run.
- `POST <route>/runs/{runId}/cancel` (when `allowCancel: true`): cancels an
  active or waiting run.

The cluster
must enforce Kubernetes NetworkPolicy for the network isolation to take effect.

The scheduler uses separate bounded workers, outside the deployment execution
lock. Defaults are four simultaneous runs, at most 1,000 active queued runs,
0.5 CPU, 256 MiB memory and a one-hour attempt deadline. Override run limits with
`--cpu`, `--memory` and `--for`; the maximum deadline is 24 hours. Scratch is
limited to 256 MiB and ephemeral storage to 512 MiB. Automatic transport recovery
stops after three consecutive failed attempts; a manual resume resets that
budget. Each application run supports at most 1,000 activity positions, 10,000 history
transitions and approximately 64 MiB of author-supplied history data. Application
inputs, outputs and checkpoints must be smaller than 64 KiB of JSON.

Durable state lives in dedicated indexed tables in the existing `state.db`, using
Hostlier's existing encryption key. Each checkpoint updates one activity receipt
and appends one event in a transaction; it does not rewrite the controller's
aggregate state. History survives pod deletion and controller restart and is
included in the existing controller metadata backup. Keep the original key and
the private `workflow-programs` directory when recovering the controller.

Cleanup remains a durable state until namespace deletion and image-reference
release succeed. Restart retries unfinished cleanup before creating a replacement
pod. Successful and cancelled runs also release their pinned executable; failed
or blocked runs retain it for recovery. History is retained until an explicit
retention mechanism is added. Cancelling a failed run releases its recovery pin.

## Reusable infrastructure operations

Application workflows can invoke built-in controller-owned operations through `workflowkit.RunInfraOp` (and typed helpers `AppStatus`, `ResourceStatus`, `BackupDatabase`, `BackupAppDatabase`, `BackupVolume`, `RestoreVolume`, `AppAction`, and `ScaleApp`) without holding controller credentials inside the pod.

Infrastructure operations are **default-deny**: a run can execute an operation only when `Start.Infra` (`--infra-ops`, `--infra-apps`, `--infra-resources`) explicitly declares the exact operation and target, is reviewed and approved at `POST /v1/workflow-runs` (surfaced under `infraScope` in the human approval review), and remains permitted by the run owner's live controller grants. `app-action` and `scale-app` execute through the controller's audited `Operation` pipeline.

Completed infra-op receipts replay deterministically from the encrypted journal on pod restart. Read-only operations (`app-status`, `resource-status`) are automatically retry-safe; interrupted mutating operations transition the run to `blocked` until an operator inspects state and submits an approved reconciliation via `hostlier workflow reconcile-step RUN_ID STEP_ID --decision retry|complete [--file OUTPUT.json]`.

## History files

`workflow history` exports a contiguous snapshot through the receipt's current
revision, paging events without loading the whole history into memory. It creates
a new file with mode `0600` and will not overwrite an existing file. Both deployment and application histories use the same format. The JSONL
export is **plaintext** and can contain input, output, checkpoints and diagnostics;
treat it as private application data.

`workflow replay` checks version, run identity and sequence continuity, then
displays the recorded events offline. It does not execute the workflow or call
activities, and the export is not a signed or tamper-proof audit artifact. Actual
execution recovery uses the encrypted controller journal and pinned executable.

## Implementation boundaries

| Component | Responsibility |
| --- | --- |
| `pkg/workflowkit` | Shared builders, context-aware client and private execution protocols |
| `internal/workflowrun` | Shared commits and activity transitions; app scheduling and replay |
| `internal/controller/workflow_durability.go` | Deployment history committed atomically with resource ownership |
| `internal/store/workflows.go` | Encrypted journal, activity receipts and atomic commits |
| `internal/controller/workflow_runs.go` | Authorized management API and lifecycle integration |
| `internal/controller/workflow_pods.go` | Existing package snapshots and immutable code pins |
| `internal/runtime/workflow_k3s.go` | Private pod creation, attachment and cleanup |
| `internal/runtime/workflow_image.go` | Static executable to local scratch image |
| `internal/cli/workflow_runs.go` | Run management and portable history export/playback |
