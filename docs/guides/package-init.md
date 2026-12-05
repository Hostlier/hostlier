# Local package init hooks

A package `init` hook writes a new project for the user: `hostlier init --package NAME` runs the package's executable on your machine, and the package proposes a `.hostlier` and any starter files. Use it when you write a package (a framework, agent runtime or app template) that should scaffold projects. Users of existing packages such as `minion` or `harnest` only need the Quick start.

## Before you start

- The package is installed **locally** on the CLI machine: `hostlier package install NAME --file BINARY --local`, or the catalog install with `--local` ([project package hooks](package-project.md)).
- Local packages live in `/var/lib/hostlier/packages/NAME` (`%ProgramData%\Hostlier\packages\NAME` on Windows); `--state-dir DIR` searches only `DIR/packages/NAME`.
- The package's v1 `describe` capability lists `"hooks":["init"]`.

## Quick start

```sh
hostlier init --package harnest --dry-run   # preview
hostlier init --package harnest
```

Or start with a plain starter and enroll the package first:

```sh
hostlier init
hostlier package add harnest
hostlier init --package harnest
```

## How it works

1. Hostlier runs the package executable with the single argument `init`, in the project directory, and sends one JSON request on stdin.
2. The package may read existing project files, then returns one JSON document on stdout: a Hostlier v2 project with an explicit `source`, and optional extra files.
3. Hostlier validates the project, locks the directory and writes `.hostlier` and the files together, refusing to overwrite existing files.
4. The generated `.hostlier` enrolls the package under `packages.NAME`, exactly as `hostlier package add NAME` would. If a version 2 starter `.hostlier` already exists (only `version` and `packages`), Hostlier keeps its package entries and adds the workload.
5. If the package also has a `project-plan` hook and you didn't pass `--architecture`, the container architecture is dropped so the file stays portable.

Request (every field except `version` and `defaultName` is optional and present only when the matching flag is passed):

```json
{"version":1,"defaultName":"example","name":"hello","route":"hello.example.com","architecture":"arm64","port":8080,"ui":true}
```

Response:

```json
{"version":1,"project":{"version":2,"name":"hello","source":{"image":"hello:1.0.0"},"endpoint":{"exposure":"public","port":8080}},"files":{"hello.txt":"Hello\n"}}
```

In `secrets`, return stored secret names; Hostlier writes them as `secret://` references.

## Properties

### Init request

| Field | Type | Source | Limits |
| --- | --- | --- | --- |
| `version` | integer | always `1` | |
| `defaultName` | string | project directory name | |
| `name` | string | `--name` | |
| `route` | string | `--route` | |
| `architecture` | string | `--architecture` | `amd64` or `arm64` |
| `port` | integer | `--port` | 1–65535 |
| `ui` | boolean | `--ui` | |
| `config` | object | earlier public settings for this package | |

### Init response

| Field | Type | Required | Limits |
| --- | --- | --- | --- |
| `version` | integer | yes | `1` |
| `project` | object | yes, unless `error` | Hostlier v2 project with `source`; unknown fields rejected |
| `files` | map of path → content | no | Relative, clean paths inside the project; not `.` or `.hostlier` |
| `error` | string | no | Public message; return it with exit status 0 |

### Process limits

| Limit | Value |
| --- | --- |
| Deadline | 30 seconds |
| Output | 4 MiB |

## Commands

```sh
hostlier init --package NAME [--ui] [--directory DIR] [--name NAME] [--port PORT] [--route DOMAIN] [--architecture amd64|arm64] [--dry-run]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--package` | none | Package whose `init` hook to run. |
| `--ui` | false | Ask the package for a UI starter (Minion: React). |
| `--directory` | current directory | Project directory. |
| `--name`, `--port`, `--route`, `--architecture` | none | Passed to the hook. |
| `--state-dir` | `/var/lib/hostlier` | Local package installation root. |
| `--dry-run` | false | Print the proposed files without writing. |

## Common pitfalls

**Not installed locally.** `Package "NAME" is not installed locally; use hostlier package install`. Install it with `--local` (or `--state-dir`). A package installed on the controller doesn't count.

**No init hook.** `package "NAME" does not provide an init hook`. Packages with their own project planner can still be used: run `hostlier package add NAME` and `hostlier plan`.

**Unexpected project.** `Expected a Hostlier v2 project with a source from package "NAME"`. The response must be `version: 2`, include `source`, and use only known fields.

**Bad file path.** `Invalid scaffold path from package "NAME"`. Return relative, clean paths and never `.hostlier`.

**Starter has other keys.** `package init requires a version 2 starter .hostlier containing only version and packages`. Run `init --package` before adding a workload, or edit by hand.

**Invalid port.** `Invalid port` for anything outside 1–65535.

**Side effects in the hook.** The hook runs with your filesystem permissions, including during `--dry-run`. It must only propose changes and keep credentials out of its output.

## Advanced

- Go packages can implement `init` with `pkg/packagekit` (`packagekit.InitRequest`/`InitResponse`).
- A nonzero exit is reported as a hook failure; use `{"version":1,"error":"…"}` for a user-facing explanation.

## Related

- [Project package hooks](package-project.md)
- [Controller package deploy hooks](package-deploy.md)
- [Initialize an app](init.md)
- [Minion apps](minion.md)
