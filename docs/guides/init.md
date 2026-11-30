# Initialize an app

`hostlier init` creates a starter `.hostlier` in the selected directory, including an empty project. Run `hostlier package add NAME` to fill in the installed package’s input definitions. It does not install a server or deploy. Server installation is `hostlier-controller init` on the target Ubuntu server; see [installation](install.md).

Use `hostlier init --package minion` to initialize a Minion in the current directory. Add `--dry-run` to preview the files. An explicit package selection runs that package’s local init hook. Hostlier reports when the package is missing or has no init hook. See the [local package init contract](package-init.md).

```sh
hostlier init
hostlier package add minion
# Fill in packages.minion in .hostlier, then review the workload.
hostlier plan
```

## Explicit workload scaffolds

Use `--kind service`, `--kind cron`, or `--kind memory` to create a new `.hostlier` directly from supplied settings. Use `--kind sidecar` to create a separate member file. Choose the directory with `--directory DIR` and preview with `--dry-run --json`. Scaffolding is local and refuses to overwrite existing files.

```sh
# Run each creation command in its own project directory.
hostlier init --kind service --name api --image registry.example.com/api:1 --port 8080
hostlier init --kind cron --name report --image registry.example.com/report:1 \
  --schedule '0 7 * * 1-5' --time-zone Europe/London --command '["/app/report"]'
hostlier init --kind memory --name library --export workspace \
  --path /srv/shared/projects --protocols webdav,s3 --read-only
hostlier init --kind sidecar --name cache --image redis:7.4 \
  --port 6379 --health-exec '["redis-cli","ping"]'
```

Services, standalone cron jobs, and sidecars require `--image IMAGE` or `--context DIR`. A service defaults to port 8080 and public exposure. `--route DOMAIN` is optional. Local contexts are relative to the selected project directory and default to `amd64`. Use `--architecture arm64` with `--context` when needed. Registry images use the target server's architecture.

Cron jobs require a schedule and an explicit command. The time zone defaults to `Etc/UTC`. `--command`, `--args`, and `--health-exec` take JSON arrays of literal strings, for example `--command '["/app/report"]' --args '["--format","csv"]'`. Init does not split shell commands or execute them. To use a shell deliberately, provide its argv explicitly.

Memory scaffolds use `version: 3`, `kind: memory` and one named export. `--path` is an absolute path on the **server**, so it need not exist on the laptop. The default protocol is `webdav`. Use `--protocols s3` for S3 or `--protocols webdav,s3` for both. Exports are writable unless `--read-only` is supplied. Add further exports in the generated YAML. See [memory exports](memory.md) for deployment and access.

The sidecar example writes `.hostlier.cache`. To attach it to a deployed app, run `hostlier sidecar attach APP --name cache --file .hostlier.cache`. The member file can sit beside the app's `.hostlier`.

## Add cron jobs and sidecars

Use `--add` to extend an existing `.hostlier` in the selected directory:

```sh
hostlier init --add cron --name daily-report --schedule '0 7 * * *' \
  --command '["/app/report"]' --args '["--format","csv"]'
hostlier init --add sidecar --name cache --image redis:7.4 \
  --port 6379 --health-exec '["redis-cli","ping"]'
hostlier init --add sidecar --name worker --context ./worker --workload worker \
  --command '["/app/worker"]' --health-exec '["test","-f","/tmp/ready"]'
```

An attached cron job inherits the service's image and inputs. It works with v1 or v2 application services. Sidecars require a v2 application and their own image or build context. Service sidecars use loopback exposure and require a distinct `--port`. Worker sidecars use `--workload worker` and have no port. Every sidecar requires a `--health-exec` readiness command appropriate to its image.

Additions preserve existing fields, package inputs, secret declarations, comments, and file permissions. YAML formatting may be normalized. Duplicate names, malformed manifests, incompatible workloads, and port conflicts fail without writing. The proposed manifest is validated before an atomic update, and concurrent edits are checked before replacement. `--dry-run --json` shows only the new declaration, keeping existing credentials out of the preview.

## Discover an existing app

To generate a deployment from existing files, run `hostlier init --detect`. Discovery recognizes authored Dockerfiles, common container build directories, Minion configs, npm apps with a production start script, plain static sites, Docker Compose, and npm/Yarn/pnpm workspace declarations. It uses an existing packaging contract first. For a conventional npm app or static site without one, it creates a starter Dockerfile and a `.dockerignore` if absent. It never executes app scripts during detection or replaces existing deployment files. Guided Minion setup can update its selected build settings in `minion.json`, preserving unrelated fields. Review the generated recipe before building.

Source and deployment flags also select discovery. For example:

```sh
hostlier init --directory apps/web --port 3000
hostlier init --context dist/example --name chat
hostlier init --image registry.example.com/api:1.0.0 --port 8080
hostlier init --route web.example.com --architecture arm64
```

The target defaults to `amd64`; it does not inherit the laptop's CPU architecture. Without a route, normal deployment domain selection remains available. Init reports uncertain ports and any remaining build steps. For Minion, init guides missing build settings and asks for a deployment hostname. It saves the selected target architecture for local image packaging. Minion chooses its pinned Node base image when building the app. Existing values remain unchanged unless explicitly overridden. Headless callers can provide `--route HOST`; safe build defaults need no flags.

`outdir` is optional. Minion automatically uses `build` beside `minion.json`, placing the packaged server, browser assets, Dockerfile and runtime dependencies under `build/artifact`. Set `outdir` only to choose another location. An existing build is preserved; choose another output directory for a later immutable build.

Run `hostlier deploy` in the Minion app directory after setup. Init saves the deployment settings; deploy installs the local framework if missing, builds from source and binds the app identity through Fused consent when required. Preview with `--dry-run` to see proposed public settings without saving them; cancellation also leaves the config unchanged.

## Monorepos

Workspace membership identifies candidates, not permission to deploy everything. Init asks which app to initialize when there is more than one. `--service` takes the discovered relative directory, such as `apps/web`. It follows local runtime dependencies, including through workspace libraries, and ignores `devDependencies` as deployment edges.

For generated npm workspace recipes, the context remains the workspace root, so root lockfiles and local packages are available. Each app gets its own recipe under `.hostlier-build/`. The root lockfile is required. Non-npm workspace packaging needs an authored Dockerfile. Existing Dockerfiles retain their declared contexts; select a different context explicitly when the authored build needs shared files.

## Dependency choices

For source workspaces, init asks about every detected runtime dependency:

- **Skip**: use an existing deployment or configure it later.
- **App**: create an independent `.hostlier` file with its own lifecycle. Dependencies start with private exposure and explicit consumer apps.
- **Sidecar**: put it inside the owning app's `.hostlier` file so it deploys and scales with that app.

Headless workspace callers must make these choices explicitly. Compose defaults to separate apps and needs placement flags only to request a sidecar or skip:

```sh
hostlier init --service apps/web --dependencies apps/api=app,apps/cache=sidecar
hostlier init --compose compose.yaml --service web --dependencies cache=sidecar
hostlier init --dependencies none
```

`apps` or `sidecars` applies one deliberate placement to the detected dependency graph. Per-dependency choices also accept `skip`. A shared dependency cannot be duplicated into two competing sidecar owners: choose a separate app instead. Private services and sidecars require a real executable readiness probe. Init validates the complete topology before saving any files.

Monorepo configs are saved beside their apps. Whole-project Compose conversion writes `.hostlier.SERVICE` for each service when there are multiple services, or `.hostlier` for a single service. An explicit `--service` writes `.hostlier` for the selected app and `.hostlier.SERVICE` for independent dependencies. Deploy each independent app with `hostlier deploy --file PATH`; initialization never deploys these files automatically.

## Docker Compose

Init detects `compose.yaml`, `compose.yml`, `docker-compose.yaml`, or `docker-compose.yml`. Multiple entry files require an explicit selection. Repeat `--compose FILE` to merge files in order; `--detect` includes one conventional override file. Init does not run `docker compose config` or read your shell environment or an automatic `.env`. Explicit `env_file` declarations are supported.

Convert the whole file with `hostlier init --compose compose.yaml`, or use `hostlier init --detect` to find a standard Compose entry file. Neither `--service` nor `--dependencies` is required: every active service becomes an independent app, including services outside a dependency chain. Shared dependencies are generated once. Each service retains its detected public/private exposure, and private consumers follow the declared dependency edges.

Use `--service NAME` only to restrict conversion to one service and its reachable dependencies. Those dependencies default to separate private apps. Optional `--dependencies cache=sidecar` or `cache=skip` overrides just that dependency; unspecified dependencies remain separate apps. With multiple services, `--name`, `--port`, `--route`, and dependency-placement overrides require `--service` to identify their target. `--architecture` applies to all local builds without a selector.

Compose conversion supports a defined subset, not every Compose feature. Supported services use explicit images or local build contexts, one TCP listener, string or argv commands, declared healthchecks, ordinary `depends_on` edges, local named volumes, server bind mounts, managed bridge networks and aliases, profiles, explicit environment files, and ordered override files. YAML anchors, aliases, merge keys, and `x-` extension metadata are supported. CPU/memory limits, replica counts, and whole-second shutdown grace periods are retained. Service and volume names are normalized to Hostlier names, with collisions rejected. See the [Compose conversion guide](compose.md) for the compatibility table and migration steps.

Environment variable names become stored `secret://` references rather than copying their values. Set those Hostlier secrets separately. Review the default named-volume capacity reported by init. Services using only `expose`, or ports bound to localhost or a specific interface, stay private. An explicit `--route DOMAIN` publishes the selected service. Private services and sidecars need an executable readiness probe.

Hostlier sidecars share localhost and must have distinct ports and matching network memberships. Compose service names and network aliases are retained within shared networks; K3s enforces its narrower DNS naming rules. Public Hostlier endpoints use HTTP routing, so host-port publication is not reproduced. Compose startup/shutdown ordering across separate apps is not reproduced; deploy dependencies first. Shared/external named volumes, external/custom networks, IPAM and other unimplemented settings still fail explicitly.

Use repeated `--profile NAME` (or `--profile '*'`) to include profiled services. Bind mounts point to existing server paths, with `--bind-root /srv/project` required for relative sources; no bind contents are uploaded. Environment-file destinations become stored secret references, and inline environment takes precedence. See the [Compose guide](compose.md) for examples and runtime limits.

For unsupported packaging, keep an explicit Dockerfile or provide an image and author the remaining settings in the generated deployment configuration. Existing deployment configurations, secret files, and build outputs remain untouched; only the selected Minion build settings are updated during guided setup.

## Docker and K3s servers

The generated `.hostlier` model works with fresh K3s servers and existing Docker deployments. Use the same init, validate, and deploy workflow from your laptop for either server.

Build container recipes into portable Linux images using Docker Buildx or standalone BuildKit locally. Hostlier imports the image into the server's runtime. Sidecars share the main app's network namespace on Docker and its pod on K3s. Independent apps keep private consumer declarations. Readiness commands, secret bindings, and named persistent mounts retain their deployment model. The default K3s local-path storage class records requested PVC size without enforcing a disk quota.
