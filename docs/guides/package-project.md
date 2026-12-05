# Project package hooks

Packages extend how Hostlier plans and builds an app. A package installed on your machine can **plan** a project from source (`project-plan`), **build** its container context (`project-package`) and **contribute** extra infrastructure such as databases, workflow steps or sidecars (`project-contribute`). Controller-installed packages can provision resources as workflow steps or run a [deploy hook](package-deploy.md). Users enroll packages in `.hostlier` with `hostlier package add`; package authors implement the hooks described below.

## Before you start

- A version 2 `.hostlier` ([initialize an app](init.md)).
- Packages that run locally are installed on the CLI machine (`--local`); packages that provision resources are installed on the controller. Some, such as `postgres`, need both.
- For scaffolding new projects, see [local package init hooks](package-init.md).

## Quick start

```sh
hostlier package install postgres --local
hostlier package install postgres
hostlier package add postgres
```

Edit the generated entry:

```yaml
packages:
  postgres:
    config:
      mode: new-instance
    bindings:
      DATABASE_URL: url
```

```sh
hostlier plan      # shows a workflow step "postgres" and DATABASE_URL: postgres.url
hostlier deploy
```

## How it works

- **Enrollment.** `package add NAME` reads the locally installed package's `describe` contract and writes its fields under `packages.NAME`. It works offline and plans, builds and provisions nothing. Repeated adds keep existing values. Non-enrolled installed packages stay idle.
- **Settings.** Put public values in `config` (or, for local planners/packagers/contributors, directly under `packages.NAME`). Map secret aliases to **stored secret names** in `secrets`. `bindings` maps app environment variables to declared outputs. All enrolled packages are validated before any hook runs.
- **Composition.** A project has at most one primary workload planner/packager and any number of contributors. Contributors run in package-name order; identical declarations are merged and conflicting ones fail planning. An enrolled controller package contributes a workflow step from its config, secrets and bindings. Use explicit `workflow.steps` for several instances of one package, private upstream inputs or custom ordering.
- **Two plans.** Local planning proposes the spec. Deploy plans again from current source, packages it with the same executable snapshot, and goes through the controller's normal review. Approval covers the resolved image and workflow.
- **Architecture.** Server-targeted plans ask the controller for its Linux architecture. Offline previews use `hostlier plan --architecture amd64|arm64`. K3s verifies registry image platforms before approving.

### Supplied packages

- **minion**: `hostlier package add minion`, set `packages.minion.name` and `entry` (for example `src/service.ts`); optional `baseImage`. Hostlier derives the container source and HTTP endpoint. See [Minion apps](minion.md).
- **harnest**: `hostlier package add harnest`, set `packages.harnest.name`, then `hostlier init --package harnest`. Set `baseImage` to a digest-pinned Linux image or multi-platform index. Off a matching Linux host, set `artifact` to a project-relative executable built for the target. `requiredBindings` lists names the deployment must supply.

## Properties

### `packages.NAME`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `config` | object | package defaults | validated against the package `configSchema` | Public settings for controller packages. |
| `secrets` | map | none | keys must be declared `secretAliases`; values are stored secret names | Credentials the package step receives. |
| `bindings` | map | none | values must name a declared output | App env var → package output. |
| other keys | any | schema defaults | top-level `configSchema.properties` | Public settings for local planners, packagers and contributors. |

For controller packages, only `config`, `secrets` and `bindings` are accepted. A generated `.hostlier` may not exceed 1 MiB.

### Hook limits

| Hook | Deadline | Output |
| --- | --- | --- |
| `describe` | 30 seconds | 4 MiB |
| `project-plan` | 1 minute | 4 MiB |
| `project-contribute` | 1 minute | 4 MiB |
| `project-package` | 15 minutes | 4 MiB |

## Commands

```sh
hostlier package add NAME [--state-dir DIR]
hostlier package available [--repository GIT_URL | --github OWNER/REPO] [--version REF] [--server NAME]
hostlier package list [--server NAME | --local | --state-dir DIR]
hostlier package describe NAME [--server NAME | --local | --state-dir DIR]
hostlier package install NAME [--version REF] [--repository GIT_URL | --github OWNER/REPO] [--auth-secret SECRET | --upload] [--server NAME | --local | --state-dir DIR]
hostlier package install NAME --file BINARY [--server NAME | --local | --state-dir DIR]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--repository`, `--github` | official `Hostlier/hostlier-packages` catalog | Package source. |
| `--version` | `HEAD` | Git ref. |
| `--file` | none | Install a local binary (at most 128 MiB). |
| `--auth-secret` | none | Controller secret for pulling a private repository. Remote only. |
| `--upload` | false | Download on the CLI and upload to the controller. Remote only. |
| `--local` | false | Install or read on this machine. |
| `--state-dir` | `/var/lib/hostlier` | Local installation root. |
| `--server` | current profile | Controller to install on. |

Installing on a connected controller asks it to download directly and needs approval; `--yes` is not accepted.

## Executable contract

The package advertises hooks in its v1 `describe` output, for example `"hooks":["project-plan","project-package"]`. Each hook runs in its own process with the hook name as the only argument, the project root as working directory, one JSON request on stdin and one JSON response on stdout.

**`describe` metadata.** `configSchema` (a self-contained JSON Schema object; external references are not loaded; use `additionalProperties: false` to catch typos), `secretAliases`, `outputSchema`, optional `outputs`, `projectOriginEnv` and `projectPackageEnv`. Go packages built with `packagekit.Define` publish these through `Capability()`.

**`project-plan`.** Read the project without running app code, building or provisioning. Request: `{"version":1,"projectDir":"/work/example","architecture":"arm64"}`. Return `{"version":1,"project":{…v2 project…},"declarations":{…}}`. Use `source.container.context: "."` for the context you will produce.

**`project-package`.** The request adds `project`, `declarations` and an empty absolute `outputDir`. Write the Docker context there and return `{"version":1,"artifact":{"kind":"container-context","path":"."}}`. Paths may not escape the output directory.

**`project-contribute`.** Receives the planning request; returns any of `dependencies`, `bindings`, `steps`, `workflowBindings`, `sidecars` and `secrets` (parent env name → stored secret name):

```json
{"version":1,"dependencies":{"cache":{"type":"redis","source":"provision","storage":"1Gi"}},"bindings":{"CACHE_URL":"cache.url"}}
```

The builder sees contributed names in `providedBindings`. Contributed sidecars follow the normal sidecar rules ([sandbox sidecars](sandbox-sidecars.md)).

**Environment.** Hooks get `LANG=C`, a temporary `HOME` and a search path. Packaging also gets `HOSTLIER_CLI`. A `projectOriginEnv` variable is set to the selected public origin. Names in `projectPackageEnv` are passed only if the operator also lists them in `HOSTLIER_PACKAGE_ENV` (comma separated); `HOME`, `LANG`, `PATH` and `HOSTLIER_CLI` cannot be overridden.

**Errors.** Return `{"version":1,"error":"Public message"}` with exit 0 for a user-facing problem; a nonzero exit is a hook failure. Keep secrets out of all output.

## Common pitfalls

**Package not installed locally.** `package add` fails without changing `.hostlier`. Install with `--local`.

**Not a v2 project.** `package add requires a version 2 .hostlier`.

**Two builders.** `packages "A" and "B" both claim the primary workload; enroll one builder`.

**Controller-only package enrolled for local hooks.** `enrolled package "NAME" has no local deployment hook; declare controller resource packages in workflow.steps`.

**Unknown keys on a controller package.** `packages.NAME accepts config, secrets and bindings`.

**Undeclared alias or output.** `undeclared secret alias in packages.NAME.secrets: X`, or `packages.NAME.bindings.ENV must name a declared output (…)`.

**Schema failure.** `packages.NAME… fails package config schema (…)`, or `packages.NAME.FIELD is required`.

**No planner.** `Package "NAME" does not provide a project-plan hook; supply an existing .hostlier project`.

**Source changed during deploy.** `Package project or declarations changed during packaging; review a new plan` (or `contributions changed`). Run `hostlier plan` again.

**Conflicting contributions.** `conflicting KEY from A and B`. Rename or remove one.

**Wrong package host.** With an enrolled host selected: `connect directly to the package host with --server NAME, or pass --local`. Mixing targets: `Select either --server/--socket or --local/--state-dir`.

**`--yes` on deploy.** `APPROVAL_REQUIRED: --yes does not authorize a package deployment`.

## Advanced

- Keep the legacy `package: NAME` top-level selector only for old projects; `packages.NAME` replaces it.
- Several instances of the same controller package need explicit `workflow.steps` ([products and workflows](products-and-workflows.md)).

## Related

- [Local package init hooks](package-init.md)
- [Controller package deploy hooks](package-deploy.md)
- [Databases and bindings](databases.md)
- [Package workflow contract](../../packages/WORKFLOWS.md)
