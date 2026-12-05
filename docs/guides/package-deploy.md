# Controller package deploy hooks

A `project-deploy` hook runs a package on the **controller** as a reviewed step of an app's deployment, before the new workload rolls out. Use it when a deployment needs an external side effect tied to the exact release, such as registering the release with a service or issuing a credential. It follows the same plan → approve → apply → inspect protocol as other workflow steps.

## Before you start

- The package is installed on the target controller with `hostlier package install NAME` ([project package hooks](package-project.md#commands)). A local install has no effect here.
- Its v1 `describe` capability lists `"hooks":["project-deploy"]`.
- Familiarity with the [package workflow contract](../../packages/WORKFLOWS.md).

## Quick start

```yaml
workflow:
  steps:
    - id: release
      package: example
      hook: project-deploy
      phase: beforeDeploy
      secrets:
        runtimeToken: example-runtime-token
```

```sh
hostlier plan
hostlier deploy
```

The plan shows the package's summary lines; approving the deployment approves the step.

## How it works

| Action | When | Successful response |
| --- | --- | --- |
| `plan` | During plan review, before approval. Make no external changes. | `{"version":1,"prepared":{"summary":["Bind this release"],"payload":{"release":"…"}}}` |
| `apply` | After approval, before rollout. Receives the original `prepared` payload and pinned secret revisions. | `{"version":1,"result":{"state":{"receipt":"…"},"outputs":{"ready":"yes"}}}` |
| `inspect` | On an explicit recovery request after an uncertain `apply`. Observe; don't repeat. | `{"version":1,"inspection":{"status":"not_started"}}`, `uncertain`, or `completed` with the verified `result` |

- The controller runs `<package-executable> project-deploy` with one JSON request on stdin and reads one JSON response on stdout.
- Requests carry `version`, `action`, `key`, `step`, `host` and `project`. `project` is the controller-resolved spec, including the pinned image digest and canonical route; `apply` and `inspect` get the same reviewed project. `secrets` holds values for the step's declared aliases; `inputs` holds outputs of declared predecessors.
- The approved plan pins the executable digest. Replacing the executable invalidates the approval.
- Use `key` to track the external effect. Hostlier records success before continuing. If the result is uncertain, Hostlier blocks replay until an operator inspects and reconciles. A new deployment gets a new key.
- Go packages can serve the hook with `packagekit.Serve`; for typed packages, `Definition.Hooks` declares it and `Call.Request.Project` holds the spec.

## Properties

### `workflow.steps[]` with a hook

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `id` (required) | string | none | `^[a-z][a-z0-9-]{0,62}$`, unique | Step ID. |
| `package` (required) | string | none | controller-installed package | Executable to run. |
| `hook` | string | none | `project-deploy` only | Run the deploy hook instead of a provisioning step. |
| `phase` | string | none | must be `beforeDeploy` when `hook` is set | When the step runs. |
| `secrets` | map | none | alias → stored secret name (`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`) | Secrets passed to the hook. |
| `needs`, `inputs`, `config` | | | as in the workflow contract | Ordering, predecessor outputs, public config. |

A workflow has 1–32 steps and at most 128 bindings.

### Response limits

| Limit | Value |
| --- | --- |
| `prepared.summary` | 1–32 lines |
| `prepared.payload` | valid JSON |
| Output | 4 MiB |
| `plan` deadline | 10 minutes by default, at most 1 hour |
| `apply` deadline | 15 minutes |
| `inspect` deadline | 30 seconds |

## Commands

There are no hook-specific commands. Use `hostlier package install|describe NAME` on the controller, then `hostlier plan` and `hostlier deploy`. Recover an uncertain step through the operation's recovery flow ([app lifecycle](app-lifecycle.md)).

## Common pitfalls

**Hook not provided.** `WORKFLOW_CAPABILITY: Controller package NAME does not provide the project-deploy hook`. Install a version whose `describe` lists the hook on that controller.

**Wrong phase.** "invalid controller package hook". `hook: project-deploy` requires `phase: beforeDeploy`.

**Malformed plan.** "invalid package plan" when `summary` is empty or over 32 lines or `payload` isn't JSON. Any other plan failure shows only "package planning failed"; package diagnostics are hidden from reviews.

**Apply failed.** "package execution failed; reconcile before retry". Hostlier won't replay automatically. Make `inspect` able to report `not_started`, `uncertain` or `completed` from the `key`.

**Executable changed after review.** The pinned digest no longer matches and the approval is invalid. Plan and approve again.

**Secrets in output.** Never echo secret values in `summary`, payloads or outputs.

## Advanced

- Packages managing long-lived grants should look them up and reuse them by application and permission scope rather than creating one per deployment.
- Deployment-only scoped credentials keep their existing restrictions on provisioning workflows.

## Related

- [Project package hooks](package-project.md)
- [Local package init hooks](package-init.md)
- [Products and workflows](products-and-workflows.md)
- [Package workflow contract](../../packages/WORKFLOWS.md)
