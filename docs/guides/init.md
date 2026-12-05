# Initialize an app

`hostlier init` writes a `.hostlier` file that describes your app: its image or build source, port, route and settings. It runs on your laptop, only creates files and never deploys. Use it once per app, then [deploy](deploy.md).

`hostlier init` is not server setup. To install a server, use `hostlier-controller init` (see [Install on your server](install.md)).

## Before you start

- The `hostlier` CLI on your laptop. You don't need a connection to initialize.
- An app to describe: a registry image, a directory with a `Dockerfile`, a Node app, a static site or a Compose file.

## Quick start

Let Hostlier inspect your project and write the config:

```sh
cd my-app
hostlier init --detect --dry-run   # preview
hostlier init --detect
hostlier validate
```

Or write a service config directly from an image:

```sh
hostlier init --kind service --name api --image ghcr.io/acme/api:1.0 --port 8080
```

This creates a version 2 `.hostlier` similar to:

```yaml
version: 2
name: api
source:
  image: ghcr.io/acme/api:1.0
endpoint:
  exposure: public
  port: 8080
```

Next, [deploy it](deploy.md). If the file has no route, `hostlier deploy` asks for one.

## How it works

- **Discovery (`--detect`).** Recognizes authored Dockerfiles, common build directories, Minion configs, npm apps with a production `start` script, plain static sites, Docker Compose files and npm/Yarn/pnpm workspaces. For a plain npm app or static site without a Dockerfile it generates one (and `.dockerignore` if missing). It never runs your scripts and never replaces existing deployment files.
- **Any source or deployment flag selects discovery.** `--directory`, `--context`, `--image`, `--port`, `--route`, `--name`, `--compose`, `--service` and similar flags all run the guided initializer.
- **Bare `hostlier init`** writes a minimal starter (`version: 2` and an empty `packages:` block) for a package to fill in with `hostlier package add NAME`. It isn't deployable until you add a source.
- **Scaffolds (`--kind`).** Create a new file directly from flags, with no discovery.
- **Additions (`--add`).** Add a cron job or sidecar to an existing `.hostlier`, keeping existing fields, comments and permissions. YAML formatting may be normalized.
- **Safety.** Init refuses to overwrite files. Every change is validated before an atomic write. `--dry-run` previews without writing; with `--add`, the preview shows only the new declaration so existing credentials stay out of it.
- **Architecture.** Local builds target `amd64` unless you pass `--architecture arm64`. They don't inherit your laptop's CPU. Registry images use the target server's architecture.

## Properties

The scaffold flags map to these `.hostlier` fields. See the [schema reference](schema.md) for everything else.

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` **(required)** | integer | — | `1` or `2` | Config format. Init writes `2`. |
| `name` **(required)** | string | — | `^[a-z][a-z0-9-]{0,62}$` | App name, unique on the server. |
| `source.image` | string | — | Up to 512 characters; no URL scheme | Registry image. |
| `source.container.context` | path | — | Relative to the project file | Local Docker build context. |
| `endpoint.exposure` | string | `public` (scaffold) | `public`, `internal`, `private`, `loopback`, `none` | Who can reach the app. |
| `endpoint.port` | integer | `8080` (scaffold) | 1–65535 | Port your app listens on. |
| `endpoint.route` | string | — | HTTPS hostname plus optional path | Public address. |

## Commands

```text
init [--detect | --package NAME [--ui]] [--directory DIR] [--service NAME] [--compose FILE ...] [--profile NAME ...] [--bind-root SERVER_PATH] [--dependencies none|apps|sidecars|NAME=MODE,...] [--name NAME] [--port PORT] [--route DOMAIN] [--architecture amd64|arm64] [--dry-run]
init --kind service|function|cron|memory|sidecar [--name NAME] [--directory DIR] [--dry-run]
init --add cron|sidecar --name NAME [--directory DIR] [--dry-run]
```

### Common flags

| Flag | Default | Description |
| --- | --- | --- |
| `--detect` | off | Discover the app from project files. |
| `--directory DIR` | current directory | Project directory. |
| `--name NAME` | derived | App name. |
| `--image IMAGE` | — | Registry image. |
| `--context DIR` | — | Local build context. |
| `--port PORT` | `8080` (scaffold) | Listening port. |
| `--route DOMAIN` | — | Public route. Optional. |
| `--architecture amd64\|arm64` | `amd64` | Target for local builds. Requires `--context` in scaffolds. |
| `--dry-run` | off | Preview only. Add `--json` for structured output. |

### Scaffold and addition flags

| Flag | Applies to | Description |
| --- | --- | --- |
| `--kind KIND` | new file | `service`, `function`, `cron`, `memory` or `sidecar`. |
| `--add cron\|sidecar` | existing file | Add to the existing `.hostlier`. |
| `--schedule EXPR` | cron | Cron schedule. Required. |
| `--time-zone ZONE` | cron | Defaults to `Etc/UTC`. |
| `--command JSON` / `--args JSON` | cron, sidecar | JSON argv arrays, for example `'["/app/report"]'`. Not split by a shell. |
| `--health-exec JSON` | sidecar | Readiness command. Required for sidecars. |
| `--workload worker` | sidecar | Worker sidecar with no port. |
| `--export NAME` / `--path /server/path` | memory | Export name and absolute server path. Required. |
| `--protocols webdav,s3` | memory | Defaults to `webdav`. |
| `--read-only` | memory | Make the export read-only. |

### Discovery and Compose flags

| Flag | Description |
| --- | --- |
| `--compose FILE` | Compose file. Repeat in merge order. |
| `--service NAME` | Convert one service (or one workspace app) and its dependencies. |
| `--dependencies ...` | `none`, `apps`, `sidecars`, or `NAME=app\|sidecar\|skip,...`. |
| `--profile NAME` | Activate Compose profiles. Repeat, or `'*'` for all. |
| `--bind-root SERVER_PATH` | Server directory for relative bind mounts. |
| `--package NAME` | Run that package's local init hook (for example `minion`). |

## Common pitfalls

**No source for a scaffold.** "Workload init requires --image IMAGE or --context DIR; use --detect for app discovery." Use exactly one: "Choose --image or --context".

**`--architecture` with an image.** "--architecture requires --context; registry images use the target server architecture."

**Image with a scheme.** "--image requires a registry image reference without a URL scheme." Write `ghcr.io/acme/api:1`, not `https://ghcr.io/...`.

**Bad app name.** Validation fails with `INVALID_CONFIG: Application name must be lowercase with letters, digits, and hyphens`. Names start with a letter and are at most 63 characters.

**Overwriting.** Init refuses to replace existing files, and `--add` fails with "Refusing to overwrite existing ... entry" for a duplicate name.

**`--add` needs a file.** "--add requires an existing .hostlier in the selected directory". Sidecars also need a version 2 app: "--add sidecar requires a version 2 application .hostlier".

**Sidecar ports.** Service sidecars need a port distinct from the app and other sidecars. Worker sidecars (`--workload worker`) take no port. The name `app` is reserved.

**Commands aren't shell strings.** `--command`, `--args` and `--health-exec` take JSON arrays of literal strings. For shell syntax, write the shell explicitly: `'["sh","-c","..."]'`.

**Server setup flags.** Passing server flags like `--domain` fails: "Unsupported project init option --domain; server setup is hostlier-controller init".

## Advanced

### Cron jobs, memory exports and sidecars

```sh
hostlier init --kind cron --name report --image registry.example.com/report:1 \
  --schedule '0 7 * * 1-5' --time-zone Europe/London --command '["/app/report"]'
hostlier init --kind memory --name library --export workspace \
  --path /srv/shared/projects --protocols webdav,s3 --read-only
hostlier init --kind sidecar --name cache --image redis:7.4 \
  --port 6379 --health-exec '["redis-cli","ping"]'
```

`--kind sidecar` writes `.hostlier.cache`. Attach it with `hostlier sidecar attach APP --name cache --file .hostlier.cache`.

Add to an existing app:

```sh
hostlier init --add cron --name daily-report --schedule '0 7 * * *' \
  --command '["/app/report"]' --args '["--format","csv"]'
hostlier init --add sidecar --name cache --image redis:7.4 \
  --port 6379 --health-exec '["redis-cli","ping"]'
```

An attached cron job inherits the service's image and inputs. See [Scheduled jobs](cron.md), [Memory controllers](memory.md) and [Functions](functions.md).

### Monorepos and dependencies

Workspace members are candidates, not a request to deploy everything. Init asks which app to set up; `--service apps/web` selects one. It follows local runtime dependencies (not `devDependencies`). For each dependency you choose:

- **skip**: configure it later or use an existing deployment.
- **app**: an independent `.hostlier.NAME` with private exposure and explicit consumers.
- **sidecar**: inside the owning app's file, deployed and scaled with it.

```sh
hostlier init --service apps/web --dependencies apps/api=app,apps/cache=sidecar
hostlier init --dependencies none
```

Headless runs must choose explicitly. A shared dependency can't be a sidecar of two apps. Generated npm workspace recipes go under `.hostlier-build/` and need the root lockfile. Deploy each file with `hostlier deploy --file PATH`.

### Docker Compose

`hostlier init --compose compose.yaml` converts every active service to its own app. See [Convert Docker Compose](compose.md).

### Minion apps

`hostlier init --package minion` sets up a Minion in the current directory and asks for any missing build settings and a hostname. Then run `hostlier deploy` in the app directory. See [Minion apps](minion.md) and [Local package init hooks](package-init.md).

## Related

- [Deploy and update](deploy.md)
- [Convert Docker Compose](compose.md)
- [Deploy local containers](container-deploy.md)
- [`.hostlier` schema reference](schema.md)
