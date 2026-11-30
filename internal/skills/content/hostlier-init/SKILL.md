---
name: hostlier-init
description: Scaffold services, cron jobs and memory exports, safely add cron jobs or sidecars, run a package initializer, or discover an existing app.
---

# Initialize an app

Run `hostlier init` to create a starter `.hostlier`, then `hostlier package add NAME` to add the installed package’s inputs. Run `hostlier init --package NAME` for its initializer. Use `hostlier init --detect` to infer deployment settings and generate a container recipe from an existing app. It does not install a server, run package scripts, build an image, read `.env` credentials, connect to a controller, or deploy. Creation modes preserve existing deployment files; explicit `--add` merges only a new named declaration. For Minion, discovery guides missing build settings and atomically saves the selected fields in minion.json while preserving unrelated content. outdir is optional (defaults to build); do not require users to choose it. Pending Fused consent is a guided setup state: run hostlier deploy from the app directory; it installs, builds and provisions the app before deployment review. Preview with `hostlier init --dry-run --json`.

For explicit scaffolds, use `--kind service|cron|memory|sidecar`. Services, standalone cron jobs, and sidecars require `--image IMAGE` or `--context DIR`. Public service ports default to 8080. Cron requires `--schedule` and `--command`, with optional `--time-zone` (default `Etc/UTC`). Memory requires `--export NAME --path /absolute/server/path`. Protocols default to `webdav`, or select `--protocols webdav,s3`. Exports are writable unless `--read-only` is set. Memory uses version 3 and its source path is on the server. The sidecar scaffold writes `.hostlier.NAME` for `hostlier sidecar attach APP --name NAME --file .hostlier.NAME`. The other three scaffolds write `.hostlier`. Each refuses to replace an existing output file.

Extend an existing application with `--add cron|sidecar --name NAME`. Attached cron inherits the service image and inputs and supports v1 and v2 services. Sidecars require v2, their own `--image` or `--context`, and a real `--health-exec` probe. Service sidecars require a distinct `--port` and use loopback exposure; `--workload worker` has no port. Commands, args and probes use JSON argv arrays without shell splitting:

```sh
hostlier init --kind service --name api --image registry.example.com/api:1 --port 8080
hostlier init --add cron --name daily-report --schedule '0 7 * * *' --command '["/app/report"]'
hostlier init --add sidecar --name cache --image redis:7.4 --port 6379 --health-exec '["redis-cli","ping"]'
```

Use `--directory DIR` for the target and `--dry-run --json` to preview. Addition previews show only new declarations, not existing credentials. Existing fields, comments, secret sources and permissions survive atomic updates; duplicate names and invalid combined configs fail without writes. YAML indentation may be normalized. Standalone cron and memory cannot own sidecars or attached jobs. Local contexts default to amd64 and accept `--architecture`; registry images use the target server architecture. Keep explicit scaffold, discovery, and package modes separate.

Detection covers explicit Dockerfiles and standard build artifacts, Minion configs, conventional npm start apps, static sites, Docker Compose, and npm/Yarn/pnpm workspace declarations. Package-manager detection does not promise automatic recipes for every tool: unsupported packaging requires an authored Dockerfile. Select a monorepo app by its returned relative directory with `--service`, or choose `--directory` to inspect one app. Choose a Compose service by its service name. Multiple Compose entry files or overrides require an explicit reviewed `--compose FILE`; init never invents merge order.

For each detected runtime dependency, ask whether to skip it, initialize a separate app, or attach it as a sidecar. Never treat every workspace package, devDependency, or unrelated Compose service as a deployment. Libraries remain build dependencies. Noninteractive callers must choose explicitly, for example:

```sh
hostlier init --service web --dependencies cache=sidecar,database=app
hostlier init --directory apps/web --dependencies none --dry-run --json
```

`--dependencies none|apps|sidecars` applies one deliberate mode to the detected graph. A separate app receives its own config and lifecycle; a sidecar is embedded in its owning app's config. Shared dependencies cannot be duplicated into competing sidecar owners. Private apps and sidecars require real executable readiness checks. Port conflicts and unsupported Compose semantics fail before writes.

Hostlier sidecars share a network namespace: use distinct ports and review localhost addressing. Separate apps have their own Hostlier addresses. Compose service DNS, host-port publication, external networks, and arbitrary host mounts are not silently preserved. Environment names become stored secret references, not copied secret values; configure the named secrets separately. Review named-volume size and inter-service URLs before deployment.

Useful overrides: `--name NAME`, `--port PORT`, `--route DOMAIN`, `--architecture amd64|arm64`, `--context DIR`, or `--image IMAGE`. The default target is amd64, not the laptop architecture. Without a route, deployment retains the normal domain-selection workflow. Run `hostlier validate` against the resulting config, complete any reported build/setup steps, then use the ordinary reviewed `hostlier deploy` flow.

Server setup is a separate command: `hostlier-controller init --domain DOMAIN --dry-run`, followed by a reviewed installation on the intended supported Ubuntu host. The `hostlier` CLI contains no server installer.
