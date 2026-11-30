# Hostlier Cloud SDK

This package lets an application vendor use its bundled `.hostlier` as the template for customer installations. It calls the Hostlier controller API directly, using the same signed device requests, retained approvals, plans, and operations as the CLI.

The backend uses native gRPC on the existing controller URL. Approvals, planning and operations send updates on server streams; a dropped connection resumes observation of the same job. Upgrade the controller and its HTTP/2 proxy before reinstalling the SDK; there is no HTTP fallback.

Install the SDK from the Hostlier CLI into a Node project:

```sh
hostlier sdk install cloud --directory /path/to/your/backend
```

The CLI carries the SDK code and its YAML parser and gRPC client. Installation needs no npm, Go toolchain, registry, or controller connection. The backend needs Node.js 24 or newer, but does not need the CLI at runtime. Rerun the install command after changing Hostlier CLI versions; a package manager that recreates `node_modules` may also require rerunning it. The existing `hostlier sdk install --version ...` command remains the separate Go package-authoring SDK.

Enroll a dedicated service device through `hostlier connect` using the product author's owner account, grant it the required controller access, then export its credential once:

```sh
hostlier sdk credential export --server production --output /run/secrets/hostlier-sdk.json
```

Keep the exported file private (mode `0600`) and supply it to the backend as a secret. It contains the controller URL and a `device-v1` bearer token plus Ed25519 signing key. The SDK requires that signed credential; a bearer-only profile cannot authorize it. Remote controller URLs must use HTTPS. The CLI is needed only for enrollment, credential export, and future credential rotation.

```js
import { createHostlierCloud } from '@hostlier/cloud-sdk';

const hosting = await createHostlierCloud({
  bundlePath: new URL('./vendor/.hostlier', import.meta.url).pathname,
  stateDirectory: '/var/lib/my-backend/hostlier-instances',
  credentialFile: '/run/secrets/hostlier-sdk.json',
});

await hosting.create({
  name: 'acme-app',
  route: 'acme.apps.example.com',
  env: { CUSTOMER_ID: 'acme' },
  secrets: { API_KEY: 'secret://acme-api-key' },
  compute: { cpu: '1', memory: '1Gi' },
});
await hosting.setCompute('acme-app', { cpu: '0.5', memory: '512Mi' });
await hosting.setEnvironment('acme-app', { FEATURE_ENABLED: 'true' });
```

The SDK copies the complete template into its durable state directory after a successful create. It keeps image, health, security, inline managed configs, sidecars, volumes, dependencies, workflow and secret bindings in the generated project. `setCompute` submits a scaling plan; `setEnvironment` deploys the complete saved project with the changed environment. A new template digest cannot silently update an existing instance.

### Deploy-time and magic variables

If the bundled `.hostlier` uses `${{ var.NAME }}` or built-in magic variables (`${{ hostlier.domain }}`, `${{ hostlier.server }}`, `${{ hostlier.host }}`, `${{ hostlier.swarm }}`, `${{ hostlier.architecture }}`, `${{ git.* }}`, `${{ time.* }}`, `${{ env.* }}`), supply values in `create({ vars: { ... } })`, `ensure({ vars: { ... } })`, or client-level defaults in `createHostlierCloud({ vars: { ... }, domain, swarm, architecture })`. Values may be native strings, numbers, booleans, arrays, or objects and work on every field, including non-strings (`port`, `replicas`, `proxy.stripPrefix`, `configs.*.mode`, `command`, `resources`). Precedence is per-instance `vars` > client `vars` > `HOSTLIER_VAR_<NAME>` > `vars.<NAME>.default`. Routes resolved via `${{ ... }}` satisfy the public route requirement without repeating `route`.

For a template with a workflow step named `database`, package `postgres`, and `config.mode: new-database`, `create({ databaseName: 'workspace_acme' })` sets only that step's `config.database`. The name must match PostgreSQL's portable identifier rule: a lowercase letter followed by at most 47 lowercase letters, digits, or underscores. Supply a name derived from a stable customer ID when database identity must survive app or route changes. The resolved name is saved in the instance project and in any pending deployment intent, so later updates and recovery use the same database. The template still controls the package, mode, administrative connection reference, and all other workflow settings.

If `databaseName` is omitted, leave `config.database` out of the template to let the PostgreSQL package derive a distinct stable name from the retained workflow key. The step must be an ordinary retained step, without a per-deployment `phase`:

```yaml
workflow:
  steps:
    - id: database
      package: postgres
      config:
        mode: new-database
      secrets:
        connection: postgres-admin
  bindings:
    DATABASE_URL: database.url
```

A literal `config.database` in the template remains literal for every customer; use the override or omit that field for shared templates.

For repeated desired-state delivery, call `ensure()` with the same create input. It creates a missing instance once; for a saved instance it compares the full requested project (including route, environment, secret references, and database identity) with the retained create intent, then checks the saved project against the controller before returning a status with `ready`. A changed request is rejected instead of changing an existing instance. `create()` remains create-only. Later SDK updates invalidate this creation retry identity; use the explicit update methods for those changes. If a request left `pending.json`, `ensure()` refuses to retry it; inspect the controller and use `recoverPending(name, reviewedImageDigest)` for a confirmed deployment.

`create.secrets` can replace a binding declared in the bundle with a per-instance `secret://NAME` reference. Register the value with `setInstanceSecret(app, name, value)` before provisioning; the SDK never stores a plaintext value in its instance state.
`create.sidecarSecrets` does the same for a declared sidecar's secret bindings. `setSecret(name, value)` writes a controller-wide secret through the controller's secret API. `setInstanceSecret(app, name, value)` registers an instance-owned secret with the controller; other apps cannot use it, and a successful purge removes its encrypted revisions and upload receipt. Values never appear in arguments or SDK state.

If the same controller identity repeats an instance-secret registration with the same owner and value while its completed approval is still recent, the controller returns the completed receipt without creating another approval or secret revision. A different value or identity follows the normal approval flow.

`deleteSecret(name)` is available for explicit controller-wide secret cleanup. The controller refuses deletion while an active deployment, retained rollback revision, or operation still references the secret. Repeating deletion is safe. Instance-owned secrets are removed automatically with app purge.

After each completed operation, the SDK reads Hostlier's saved project, including its resolved image digest. Before another change it checks that project against the local snapshot, so an out-of-band deployment cannot be overwritten silently.

The bundle must use a container image (v1 `image` or v2 `source.image`) and inline configuration. Local build sources, file-backed managed configs, and project package hooks need a separate packaging step and are rejected. The controller can use installed server-side workflow packages referenced by the project.

Each mutation runs through the ordinary Hostlier retained approval flow. The service device needs an owner-approved all-access grant for dynamic application, secret, and purge operations. Accepted work continues if the backend exits. On restart, inspect the retained approval or operation and reconcile the SDK’s pending state before retrying.

The state directory must be private and durable. Keep it shared with the backend's instance identity mapping and backup process. On a failed or interrupted mutation, `pending.json` retains the proposed complete project and blocks another mutation until an operator reconciles Hostlier status with the saved state. The package does not infer that a disconnected operation failed or automatically submit it again.
`statusSnapshot(name)` returns the controller's status, route, and a `ready` boolean. `recoverPending(name, expectedImageDigest)` only clears a pending intent after a ready controller status matches the exact desired project and a separately reviewed image digest; it never resubmits work.

`purge(name)` submits a permanent delete action through the controller API; an enrolled service device with an owner-approved all-access grant can run scheduled expiry cleanup unattended. The SDK retires local state only after success. If the request is interrupted, `confirmPurge(name, operationId)` requires the controller's exact successful purge operation. Retired names cannot be reused in the same state store.

`recoverPendingPurge(name)` compares operations with IDs captured before the original request. It confirms one new successful purge with the app absent, or retries only when the controller accepted no new action and the unchanged app still exists. Ambiguous outcomes remain pending.

`expandSidecarVolume(name, "storage", "data", "10Gi")` submits a complete Hostlier update for a declared sidecar volume. It only accepts expansion and preserves the original bundle identity. Hostlier runtime support varies, and the declared size is not an enforced Docker or local-path Kubernetes storage quota.

## Cron jobs

Use `create({ name: 'daily-report' })` with a standalone `kind: cron` bundle, or include a `cron` map in a service bundle and create the service as usual. The controller reviews and deploys the complete project on K3s.

```js
const job = 'acme-app/daily-report';
await hosting.pauseCron(job);
const { runId } = await hosting.runCronNow(job);
const runs = await hosting.cronHistory(job);
if (runs.some(run => run.id === runId && ['succeeded', 'failed'].includes(run.status))) {
  const logs = await hosting.cronLogs(job, runId, { tail: 100 });
}
await hosting.resumeCron(job);
```

Use just the job name for a standalone schedule. `cronStatus` reads its configuration and pause state. `runCronNow` returns when Hostlier accepts the Job. Check history for its outcome. `deleteCron` deletes the schedule and its runs through the approval flow. If a deleted service job remains in the bundle, redeploying the service recreates it. Cron methods act on the controller and preserve the SDK's local instance records.

## Read memory exports

Issue an export grant with `hostlier memory grant library files --allow read --output grant.json --server storage`. The memory reader uses that grant and needs no Cloud SDK device credential or bundle.

```js
import { openHostlierMemory } from '@hostlier/cloud-sdk';

const memory = await openHostlierMemory({ grantFile: '/run/secrets/grant.json' });
const bytes = await memory.readFile('reports/daily.json');
const stream = await memory.openFile('reports/archive.zip');
```

Supply paths relative to the export. `readFile` returns a Buffer and `openFile` streams the response. Use `protocol: 's3'` for an S3-only export. For a grant issued over a local controller socket, supply its HTTPS `controllerUrl`. The memory controller enforces the grant's expiry, revocation, and export boundary.

## Set up and manage memory from the SDK

Start the installed `hostlier-controller` binary on the storage host under the account that can access the existing files. The SDK creates the default server config if absent, binds the controller to loopback, and waits for startup. Use a separate state directory from compute deployments.

```js
import { startHostlierMemory, openHostlierMemoryController } from '@hostlier/cloud-sdk';

const process = await startHostlierMemory({
  memoryRoot: '/srv/shared',
  stateDirectory: '/var/lib/hostlier-memory',
  hostname: 'storage.example.com',
});
const storage = await openHostlierMemoryController({
  socketPath: process.socketPath,
  controllerUrl: 'https://storage.example.com',
});
const plan = await storage.plan('/etc/hostlier-memory/library.hostlier');
await storage.apply(plan);
const grant = await storage.grant('library', 'files', {
  output: '/run/secrets/library-grant.json',
  durationSeconds: 3600,
});
```

The local socket runs with local administrator authority. For remote automation, open the client with `credentialFile` from an enrolled owner device. Remote changes use retained approvals. Place the loopback listener behind an HTTPS reverse proxy before using it remotely.

Use `readMemoryProject` or `validateMemoryProject` for offline validation, `deploy` to plan and apply, `list` and `status` to inspect deployments, and `start`, `stop`, `restart` and `delete` to manage them. Deletion retains the host files. `grant` writes credentials to a new mode-0600 file and returns its ID, expiry and filename. Use `grants` and `revoke` to manage access. `mount` invokes the local OS WebDAV client, which uses the OS credential setup or prompts as needed. Direct SDK file reads work headlessly.

Use `storage.close()` to release SDK connections and `process.stop()` to shut down the process started by the SDK. The SDK starts a foreground service process suitable for supervision by the caller.

For maintainers, run `node scripts/build-cloud-sdk.mjs` after changing either Cloud SDK. It refreshes the assets embedded in the Hostlier CLI.
