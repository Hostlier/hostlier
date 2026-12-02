# Hostlier Cloud SDK for Go

Install the Go client from the Hostlier CLI into an existing Go module:

```sh
hostlier sdk install cloud-go --directory ./backend
```

The CLI copies the SDK source into `backend/hostliercloud` and adds the gRPC, protobuf and YAML requirements and checksums if needed. It does not use npm, fetch the SDK, or contact a controller. The project needs Go 1.24 or newer to build and may need normal Go module access to download these dependencies.

The installed package tree is split into focused subpackages so consumers only import what they use:

- `example.com/backend/hostliercloud` (`package cloudsdk`) — core `.hostlier` bundle provisioning, instance lifecycle, secrets, sidecar volume expansion, deploy-time/magic variables, local state locking, and durable provisioning jobs.
- `example.com/backend/hostliercloud/cron` (`package cron`) — scheduled cron job management (`Open`, `Status`, `History`, `Logs`, `Pause`, `Resume`, `RunNow`, `Delete`) and `CreateOptions.Extensions` target overrides (`WithWorkflow`, `WithWorkflows`, `WithHTTP`, `WithHTTPs`).
- `example.com/backend/hostliercloud/memory` (`package memory`) — memory export reading (`Open`), memory controller management (`OpenController`, `ReadProject`), and local memory controller startup (`StartController`).
- `example.com/backend/hostliercloud/internal/...` — private Ed25519 request signing, ConnectRPC/gRPC transport, protobuf schema (`internal/controlrpc`), and shared manifest validation.

Enroll a dedicated service device with `hostlier connect` using the product owner's account and grant it the required controller access. Export its signed credential once and provide the private file to the backend:

```sh
hostlier sdk credential export --server production --output /run/secrets/hostlier-sdk.json
```

The exported file has mode `0600` and contains the HTTPS controller URL, device token, and Ed25519 signing key. A one-time pairing token or legacy bearer profile cannot authorize SDK calls. The CLI is needed for enrollment, export, and credential rotation; the Go SDK calls the controller directly at runtime.

```go
import (
    "context"
    cloudsdk "example.com/backend/hostliercloud"
)

func provision() error {
    client, err := cloudsdk.Open(cloudsdk.Options{
        BundlePath: "./vendor/.hostlier",
        StateDirectory: "./state/hostlier-instances",
        CredentialFile: "/run/secrets/hostlier-sdk.json",
    })
    if err != nil { return err }

    _, err = client.Create(context.Background(), cloudsdk.CreateOptions{
        Name: "acme-app", Route: "acme.apps.example.com",
        Environment: map[string]string{"CUSTOMER_ID": "acme"},
        Secrets: map[string]string{"API_KEY": "secret://acme-api-key"},
        SidecarSecrets: map[string]map[string]string{"storage": {"ROOT_ACCESS_KEY_ID": "secret://acme-storage-access"}},
    })
    if err != nil { return err }
    _, err = client.SetCompute(context.Background(), "acme-app", cloudsdk.Compute{CPU: "0.5", Memory: "512Mi"})
    if err != nil { return err }
    _, err = client.SetEnvironment(context.Background(), "acme-app", map[string]string{"FEATURE_ENABLED": "true"})
    return err
}
```

Replace `example.com/backend` with the module path reported by the install command. The SDK uses the same signed requests, plans, retained approvals, and operations as the Hostlier CLI. Provisioning needs an owner-approved all-access grant for dynamic application names, secrets, and purge. The credential file and instance state directory must be private and durable.

The SDK uses native gRPC on the existing controller URL. It watches approvals, plans and operations on server streams and resumes interrupted observation without submitting the operation again. Upgrade the controller and its HTTP/2 proxy before reinstalling the SDK; there is no HTTP fallback.

The vendor's `.hostlier` provides the image and complete application configuration. New instances override only customer identity, route, optional environment, compute, and declared stored-secret bindings. `Secrets` and `SidecarSecrets` accept only `secret://NAME` references for keys already declared in the bundle. `SetSecret(ctx, name, value)` writes a controller-wide stored secret through the controller API. For a customer's private secret, use `SetInstanceSecret(ctx, appName, name, value)`: the controller records the owning application, rejects use by other apps, and removes the encrypted secret and upload receipt after a successful app purge. Values never enter arguments, project files, or SDK state. A successful operation saves the controller's resolved image digest and complete desired project. A later change checks for out-of-band edits and refuses to overwrite them.

If the same controller identity repeats an instance-secret registration with the same owner and value while its completed approval is still recent, the controller returns the completed receipt without creating another approval or secret revision. A different value or identity follows the normal approval flow.

`DeleteSecret(ctx, name)` remains available for explicit cleanup of controller-wide secrets. The controller refuses deletion while an active deployment, retained rollback revision, or operation still references the secret. Repeating the call is safe. Instance-owned secrets are removed by the controller with the app purge.

`StatusSnapshot(ctx, name)` returns typed controller status, public URL, and `Ready()` for a running deployment. Interrupted operations retain `pending.json`; `RecoverPending(ctx, name, expectedImageDigest)` can clear it only after the controller reports a ready application with the exact desired project and a separately reviewed image digest. It never resubmits a mutation. If the project differs or the digest cannot be verified, reconcile manually.

`Ensure(ctx, CreateOptions{...})` returns an `ApplicationStatus` and provides create-or-verify semantics for generation-1 retries. It deploys once, then requires the same create intent and unchanged controller specification on subsequent calls. `Create` also saves that intent. Desired-state changes invalidate it; older state without a create fingerprint cannot be adopted by `Ensure`. Pending operations must be recovered first with `RecoverPending`. Use `status.Ready()` to check the returned status.

### Deploy-time and magic variables

When a bundled `.hostlier` uses `${{ var.NAME }}` or built-in magic variables (`${{ hostlier.domain }}`, `${{ hostlier.server }}`, `${{ hostlier.host }}`, `${{ hostlier.swarm }}`, `${{ hostlier.architecture }}`, `${{ git.* }}`, `${{ time.* }}`, `${{ env.* }}`), pass values via `CreateOptions.Vars` (for `Create`, `Ensure`, `Upgrade`, `SubmitEnsure`, and `SubmitUpgrade`) or client-level defaults via `Options.Vars` (along with optional `Domain`, `Swarm`, `Architecture`, and `Host`). Values can be native Go strings, integers, floats, booleans, slices, or maps and work across all fields including non-strings (`port`, `replicas`, `proxy.stripPrefix`, `configs.*.mode`, `command`, `resources`). Precedence is `CreateOptions.Vars` > `Options.Vars` > `HOSTLIER_VAR_<NAME>` > `vars.<NAME>.default`.

For a bundle with a workflow step named `database`, package `postgres`, and `config.mode: new-database`, set `CreateOptions.DatabaseName` to the customer's database name. Names must match `[a-z][a-z0-9_]{0,47}`. This setting does not modify `dependencies.database`.

`Stop(ctx, name)` suspends an instance; `Start(ctx, name)` starts it again. `Delete(ctx, name)` performs **non-purge deletion**, retaining data, controller history, and local SDK state for a later start or purge. These methods use the normal approval and operation flow. An interrupted call leaves pending intent; use `ConfirmLifecycle(ctx, name, operationID)` with the exact successful new operation to reconcile it without replaying the action. Use the `hostliercloud/cron` subpackage for scheduled workloads.

To upgrade an image or bundle, open a client with the target bundle and the same state directory, then call `Upgrade(ctx, CreateOptions{...})`. Supply all customer settings to retain, including routes, environment, database name, compute, replicas, secret bindings, and extensions: omitted settings use the **target bundle defaults**. Upgrade verifies the current saved specification before applying the target project and records the new bundle identity only after success. Ordinary mutations still reject a changed bundle digest. Recover an interrupted upgrade using the target-bundle client and `RecoverPending` with the independently reviewed resolved image digest.

```go
next, err := cloudsdk.Open(cloudsdk.Options{
    BundlePath: "./vendor/v2/.hostlier",
    StateDirectory: "./state/hostlier-instances",
    CredentialFile: "/run/secrets/hostlier-sdk.json",
})
if err != nil { return err }
_, err = next.Upgrade(ctx, cloudsdk.CreateOptions{
    Name: "acme-app", Route: "acme.apps.example.com",
    Environment: map[string]string{"CUSTOMER_ID": "acme"},
    Secrets: map[string]string{"API_KEY": "secret://acme-api-key"},
})
```

`Inventory(ctx)` exposes typed controller applications and operation summaries from one `/v1/status` request. `GetBatch(ctx, []string{"acme-app", "other-app"})` filters that snapshot into a map keyed by name without polling each app. Missing and retained-deleted applications are omitted. Inventory contains persisted status, **not live runtime readiness probes**; use `StatusSnapshot` for readiness diagnostics or to inspect a retained-deleted application.

`Purge(ctx, name)` submits a permanent delete through the controller API. An enrolled service device with an owner-approved all-access grant can run scheduled expiry cleanup unattended. The SDK retires local state only after the controller reports success. If the result is interrupted, the pending intent blocks further changes; `ConfirmPurge(ctx, name, operationID)` requires the controller to report that exact application's `delete` operation succeeded with `purge: true`. A retired instance name cannot be reused in the same state store.

`RecoverPendingPurge(ctx, name)` supports automatic worker recovery: it compares the controller's operation inventory with IDs saved before the original request. It completes state retirement only for one new successful purge and an absent app. If no operation was accepted and the unchanged app still exists, it retries the purge through the controller API. Other ambiguous outcomes stay pending.

`ExpandSidecarVolume(ctx, name, "storage", "data", "10Gi")` submits a complete Hostlier update that increases one declared sidecar volume without changing the pinned bundle identity. It rejects equal sizes and shrinking. Hostlier runtime support for expansion varies by storage backend, and a declared volume size is not an enforced quota on Docker or local-path Kubernetes storage; the application needs a separate write limit to enforce a subscription cap.

Image-based v1 and v2 bundles with inline configuration are supported. Local build sources, file-backed managed configs, and project package hooks are excluded. The SDK preserves inline configs, health, sidecars, volumes, dependencies, workflow, and secret bindings. Hostlier's usual plan, approval, and scope rules still apply; the Go SDK does not grant automation authority.

## Durable provisioning jobs over gRPC

The controller can accept a provisioning job before planning, approval, or deployment completes. `SubmitEnsure`, `SubmitUpgrade`, `SubmitStart`, `SubmitStop`, `SubmitDelete`, and `SubmitPurge` return a durable `Job` receipt. They use the existing native gRPC `Command` RPC; `WatchJob` and `WaitJob` use the server-streaming `WatchJob` RPC. No HTTP fallback or client-side background executor is used. Upgrade the workload controller and reinstall `cloud-go` together before using these methods. Accepting the first job advances controller state to version 6, preventing older controllers from loading and discarding the job journal.

```go
job, err := client.SubmitEnsure(ctx, cloudsdk.CreateOptions{
    Name: "acme-app", Route: "acme.apps.example.com",
    Secrets: map[string]string{"API_KEY": "secret://acme-api-key"},
}, "deployment-acme-generation-1")
if err != nil { return err }
// Persist job.ID with the Registry deployment, then return to the HTTP caller.
// This can run later, including in a restarted Registry process:
completed, err := client.WaitJob(workerContext, job.ID)
if err != nil { return err }
_ = completed.Application
```

Use a stable request ID containing 1–100 letters, digits, underscores, dots, or hyphens, starting with a letter or digit. IDs are unique per controller actor across applications. Repeating a submission after a lost response returns the same job; changing the action, bundle, or desired input under that ID is rejected. Use a new ID for a new lifecycle intent. The SDK journals the original request privately before submission. An unresolved local intent blocks conflicting mutations, while the controller admits only one active provisioning job per application.

`GetJob(ctx, id)` reads a receipt. `WatchJob(ctx, id, callback)` observes changing receipts and reconnects after transport interruptions. Neither changes local instance state. `WaitJob(ctx, id)` waits for completion and finalizes the matching local pending record; call it again after restarting the process. Cancelling a context stops submission/observation, not already accepted controller work. If submission loses its response, repeat the same submission and request ID to discover its job ID. Existing blocking APIs remain available; durable jobs are an explicit opt-in.

Jobs expose `queued`, `pending`, `running`, `succeeded`, `failed`, or `needs_attention`, plus a phase, approval ID, and operation ID when available. A pending approval uses the normal owner ceremony; an owner-approved all-access service device can execute unattended. Restricted deployment/action grants do not gain access to this new orchestration surface. Jobs and watch streams remain actor-bound, and authority is rechecked before execution. Register instance secrets before submitting a job; submission does not generate or rotate application encryption keys.

Controller restarts resume queued work and unconsumed approvals when still valid. Accepted operations that never crossed the persisted running boundary can execute after restart. Completed operations reconcile without redeployment. Interrupted planning or started operations with uncertain effects report `needs_attention`; Hostlier does not replay them blindly. Inspect the retained approval, operation, and workflow recovery records. For a deployment whose exact reviewed result is confirmed ready, `RecoverPending` can reconcile the SDK journal using the independently reviewed image digest. Definitive pre-operation failures are cleared locally by `WaitJob`; uncertain or partially executed failures retain pending intent. Receipts are currently bounded to 1,000 retained jobs per controller and are not automatically evicted, so request identities remain stable.

Keep `StateDirectory` private, durable, and on a filesystem that supports local advisory locking. Instance locks on Linux/macOS are released when the SDK process exits; an older `.lock` marker still requires inspection rather than automatic removal. Do not run legacy SDK versions concurrently against the same state directory. Multiple Registry hosts need a single owner for each instance's SDK state; this is not a distributed filesystem lock service. Archive bundle versions needed to finalize older jobs. A job's `Application` is its saved completion snapshot; use `StatusSnapshot` for current runtime readiness.

## Cron jobs

Use `Create(ctx, CreateOptions{Name: "daily-report"})` with a standalone `kind: cron` bundle, or pass overrides from `example.com/backend/hostliercloud/cron` (`cron.WithWorkflow`, `cron.WithWorkflows`, `cron.WithHTTP`, `cron.WithHTTPs`) via `CreateOptions.Extensions`. A service bundle can include named jobs under `cron`. Import `example.com/backend/hostliercloud/cron` to manage a standalone schedule name or a `SERVICE/JOB` target with `Status`, `Pause`, `Resume`, `RunNow`, `History`, `Logs` and `Delete`:

```go
import (
    "context"
    "example.com/backend/hostliercloud/cron"
)

crons, err := cron.Open(cron.Options{CredentialFile: "/run/secrets/hostlier-sdk.json"})
if err != nil {
    return err
}
defer crons.Close()

run, err := crons.RunNow(ctx, "acme-app/daily-report")
if err != nil {
    return err
}
// Use run.RunID to look up the outcome in History and read it with Logs.
```

Run-now waits for the controller to accept the Job. History reports execution status. A nil log tail uses the controller default. Cron lifecycle calls use normal approvals and do not modify local `cloudsdk` instance records.

## Read memory exports

Issue an export grant with `hostlier memory grant library files --allow read --output grant.json --server storage`. Import `example.com/backend/hostliercloud/memory` to open the grant independently of the Cloud SDK management client.

```go
import (
    "context"
    "example.com/backend/hostliercloud/memory"
)

reader, err := memory.Open(memory.Options{GrantFile: "/run/secrets/grant.json"})
if err != nil {
    return err
}
data, err := reader.ReadFile(ctx, "reports/daily.json")
```

Use relative paths. Use `OpenFile` and close the returned stream when reading large files. Select `Protocol: "s3"` for an S3-only export. Supply the HTTPS `ControllerURL` if the grant file was created over the local controller socket.

## Set up and manage memory from the SDK

On the storage host, use `memory.StartController` with an installed `hostlier-controller` binary, an existing memory root, and a dedicated state directory. It creates the default config if absent and starts the memory service on loopback.

```go
import (
    "context"
    "example.com/backend/hostliercloud/memory"
)

process, err := memory.StartController(ctx, memory.StartOptions{
    MemoryRoot: "/srv/shared", StateDirectory: "/var/lib/hostlier-memory",
    Hostname: "storage.example.com",
})
if err != nil {
    return err
}
defer process.Stop()
storage, err := memory.OpenController(ctx, memory.ControllerOptions{
    SocketPath: process.SocketPath, ControllerURL: "https://storage.example.com",
})
if err != nil {
    return err
}
defer storage.Close()
project, err := memory.ReadProject("/etc/hostlier-memory/library.hostlier")
if err != nil {
    return err
}
if _, err := storage.Deploy(ctx, project); err != nil {
    return err
}
grant, err := storage.Grant(ctx, "library", "files", memory.GrantOptions{
    Output: "/run/secrets/library-grant.json",
})
```

Use `CredentialFile` instead of `SocketPath` for a remote signed owner device. Remote mutations follow retained approvals. For a separate review step, use `Plan` and `Apply`. The client also supports `List`, `Status`, `Operation`, `Start`, `Stop`, `Restart`, `Delete`, `Grants`, `Revoke` and native WebDAV `Mount`. Host data stays on disk after deleting a deployment. Grant files are created once with mode 0600, and mounting uses the local OS client and its credential handling.
