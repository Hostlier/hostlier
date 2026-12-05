# Products and workflows

A product bundles an app with the resources it needs, such as a database and a cache, into one reviewed deployment. You describe the steps (installed packages), their inputs and secrets, and how their outputs become the app's environment variables. Hostlier plans everything together, asks for one approval, and records each step so it can be inspected and recovered. Use a product when an app should always be deployed with the same supporting resources and limits.

## Before you start

- Every package used by a step must already be installed on the server by an administrator. See [Controller package deploy hooks](package-deploy.md).
- A connected CLI. See [Connect your laptop](connect.md).
- Stored secrets for any package credentials: `hostlier secret set NAME`.

## Quick start

Save as `product.yaml`:

```yaml
version: 1
product:
  version: 1
  name: local-data-app
  revision: "1.0.0"
  policy:
    maxReplicas: 1
  inputs:
    storage:
      type: string
      required: true
      enum: [1Gi, 2Gi]
  steps:
    - id: database
      package: postgres
      config:
        mode: new-instance
      configInputs:
        storage: storage
    - id: cache
      package: redis
      config:
        mode: new-instance
        storage: 1Gi
  bindings:
    DATABASE_URL: database.url
    REDIS_URL: cache.url
inputs:
  storage: 1Gi
app:
  version: 1
  name: example
  image: example/app:latest
  port: 8080
  resources:
    cpu: "1"
    memory: 256Mi
  route: example.your-domain.com
```

```sh
hostlier product plan --file product.yaml
hostlier product deploy --file product.yaml
hostlier workflow list example
```

## How it works

- **Composition.** The CLI expands the product into an ordinary project with a `workflow` graph and shows the normal deployment plan. `product deploy` needs interactive approval of that exact plan before any package or the app changes.
- **Steps** run in dependency order (`needs`). Each step's outputs can feed later steps (`inputs`) or the app's environment (`bindings`, as `STEP.OUTPUT`).
- **Declarative only.** Product files cannot supply executable paths, scripts, new providers or plaintext secrets.
- **Resources outlive runs.** Deployment steps keep the plan, apply and inspect protocol. Resources they create stay after the deployment finishes and are retained on ordinary app deletion.
- **Policy is sticky.** `product.policy` is stored with the app. Later deployments, scaling and rollbacks are checked against it, even if a later request omits it. A new policy takes effect only through a reviewed deployment that satisfies both the old and new limits.
- **Hooks.** A step with `phase: beforeDeploy` runs before the app starts; `phase: afterSuccess` runs once after the app is ready and the route has switched. Hook keys are `STEP@PLAN_ID`.
- **Hooks run once per deployment.** Repeating a request for the same accepted operation does not rerun a hook's effects; each new approved deployment runs its hooks again. After-success hooks cannot feed startup steps or app bindings.
- **History.** Deployment runs and application workflow runs share one journal. Operation receipts include `workflowRunId`; `hostlier workflow runs`, `status` and `history` show both kinds.

## Properties

### Document

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` (required) | integer | — | `1` | |
| `product` (required) | object | — | | Product definition. |
| `inputs` | map | — | Keys declared in `product.inputs` | Values for public inputs. |
| `secretRefs` | map | — | Stored secret names | Maps declared product secrets to stored secrets. |
| `app` (required) | object | — | An ordinary `.hostlier` project | The application. |

### `product`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` (required) | integer | — | `1` | |
| `name` (required) | string | — | 1–63 chars | Product name. |
| `revision` (required) | string | — | 1–64 chars | Release identity. |
| `inputs.NAME.type` | string | — | `string`, `integer`, `boolean` | Input type. |
| `inputs.NAME.required` | boolean | `false` | | |
| `inputs.NAME.default`, `.enum` | | — | | Default and allowed values. |
| `secrets` | list | — | | Logical secret names, e.g. `[admin]`. |
| `steps` (required) | list | — | 1–32 steps | Package steps. |
| `bindings` | map | — | At most 128; `ENV: STEP.OUTPUT`; not from `afterSuccess` steps | App environment from outputs. |
| `policy` | object | — | See below | Scaling and resource ceilings. |

### `product.steps[]`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `id` (required) | string | — | Lowercase name, unique | Step ID. |
| `package` (required) | string | — | Installed package name | Package to run. |
| `config` | map | — | Package schema | Package configuration. |
| `configInputs` | map | — | | Config field → product input. |
| `secretInputs` | map | — | | Package secret alias → product secret. |
| `needs` | list | — | At most 32; startup steps cannot need `afterSuccess` steps | Dependencies. |
| `inputs` | map | — | At most 32 | Private outputs of earlier steps. |
| `phase` | string | — | `beforeDeploy`, `afterSuccess` | Lifecycle hook. |

### `product.policy`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `maxReplicas` (required) | integer | — | 1–100 | Highest replica count, including `autoscaling.maxReplicas`. |
| `allowZero` | boolean | `false` | | Allow 0 replicas or `sleepAfter`. |
| `maxCPU` | number | none | ≥ 0 cores | Requires an explicit CPU limit on the app. |
| `maxMemoryBytes` | integer | none | ≥ 0 bytes | Requires an explicit memory limit on the app. |

## Commands

| Command | Description |
| --- | --- |
| `hostlier product plan --file FILE` | Expand and preview. |
| `hostlier product deploy --file FILE` | Deploy after approval. |
| `hostlier workflow list APP` | List deployment steps and their state. |
| `hostlier workflow inspect APP STEP` | Check a step's real outcome without changing anything. |
| `hostlier workflow reconcile APP STEP` | Record a verified outcome after approval. |
| `hostlier workflow runs`, `status RUN_ID`, `history RUN_ID` | Shared run history. |

| Flag | Default | Description |
| --- | --- | --- |
| `--file FILE` | — | Product document. |
| `--decision retry` (reconcile) | — | Clear an uncertain lock after checking external resources yourself. |
| `--server NAME` | selected profile | Controller to use. |

## Common pitfalls

**Package not installed.** Planning fails. Ask an administrator to install it first.

**Policy without resource limits.** `PRODUCT_POLICY: Product policy requires explicit resource limits`. Set `resources.cpu` and `resources.memory` on the app when using `maxCPU` or `maxMemoryBytes`.

**Scaling past the policy.** `PRODUCT_POLICY: Replica count violates retained product policy` (also raised for 0 replicas or `sleepAfter` without `allowZero`), or `Autoscaling maximum violates retained product policy`.

**Dropping the policy.** Omitting `policy` later does not remove it. Deploy a new explicit policy instead.

**Hook dependency mistakes.** `startup step cannot depend on after-success hook` and `application cannot bind after-success hook outputs`.

**Too many steps.** `workflow requires 1–32 steps and at most 128 bindings`.

**Inputs.** `unknown product input`, `invalid or missing product input`, `missing product secret reference`.

**Step stuck as uncertain.** A lost response leaves the step blocked; it is never blindly replayed. Run `workflow inspect`, then `workflow reconcile` once inspection verifies the outcome.

**Failed after-success hook.** The operation fails but the healthy app revision stays. Inspect and reconcile the hook before deploying again.

**Resizing resources.** Changing storage in a product input does not resize an existing database. Use `hostlier resource scale`.

## Advanced

### Secrets for packages

Declare `product.secrets: [admin]`, map `secretInputs.connection: admin` on the step, and set `secretRefs.admin: stored-secret-name` at the top level. Only the name appears in the file.

### Authoring in code

- Go: build a `pkg/product.Definition` and call `product.Compose` to get a `workflow.Spec`.
- Go workflow SDK: `workflowkit.BuildWorkflow` with a `Deployment` section. See [Go workflows](go-workflows.md).
- Node hosting SDK: `exportHostlierProduct(template, options)` emits a JSON product document for `hostlier product plan|deploy --file`. It supports `kind: container` with a public URL policy, public env/input bindings, resource limits, one data volume, and PostgreSQL `provision`/`database` dependencies. It rejects private URL policies, other kinds, runtime options, storage-class overrides, custom database images or passwords, and secret values passed through `inputs` (use `secretRefs`).

### Package protocol

Packages implement `plan`, `apply` and optional read-only `inspect` over stdin/stdout JSON (`pkg/packagekit.Serve`). `inspect` returns `completed`, `not_started` or `uncertain`. See [Controller package deploy hooks](package-deploy.md).

## Related

- [Go workflows and activities](go-workflows.md)
- [Databases and bindings](databases.md)
- [Autoscaling](autoscaling.md)
- [Backup and recovery](backup-and-recovery.md)
