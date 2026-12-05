# Convert Docker Compose

`hostlier init --compose` turns a Docker Compose file into Hostlier configs, one app per service. It converts a defined subset of Compose and stops with an explicit error on anything it can't represent, before writing files. Use it to move an existing Compose project onto Hostlier.

## Before you start

- The `hostlier` CLI. Conversion is offline; you don't need a connection until you deploy.
- A Compose file whose services use an `image` or a local `build` context.
- For bind mounts: the paths must already exist on the server.

## Quick start

```sh
hostlier init --compose compose.yaml --dry-run --json   # review
hostlier init --compose compose.yaml
hostlier validate --file .hostlier.web-api
```

Each service becomes `.hostlier.SERVICE` (or `.hostlier` for a single-service file). Set the secrets the preview lists, then deploy dependencies first:

```sh
hostlier secret set SECRET_NAME   # use each name listed in the preview
hostlier deploy --file .hostlier.database
hostlier deploy --file .hostlier.web-api
```

## How it works

- **One app per service.** Every active service becomes its own app, including services outside a dependency chain. Shared dependencies are converted once. No `--service` or `--dependencies` is needed.
- **Names** are normalized to Hostlier rules: `web_api` becomes `web-api`. Collisions are rejected.
- **Exposure.** Wildcard host-port publication becomes a public HTTP endpoint. `expose` alone and ports bound to localhost or a specific interface stay private. `--route DOMAIN` publishes the selected service.
- **Environment.** Variable names become stored `secret://` references; values are not copied. Only safe `PORT` and recognized `NODE_ENV` literals are kept. Set the secrets separately.
- **Volumes.** Each local named volume becomes a Hostlier volume with a `10Gi` starting size for review. Existing Compose data isn't migrated.
- **Dependencies.** `depends_on` edges become private consumer grants. Startup order between separate apps isn't reproduced; deploy dependencies first.
- **Read-only.** Conversion reads only the files you name and explicit `env_file` entries. It never reads `.env` automatically, your shell environment or `COMPOSE_PROFILES`, and never runs Docker, builds images or contacts a registry. It refuses to replace existing output files.
- **Interpolation** is not evaluated. Use `$$` for a literal `$` in commands and health scripts.

## Properties

Conversion is controlled by flags, not `.hostlier` properties. The generated files use the normal [schema](schema.md). Compose feature support:

| Compose feature | Conversion behavior |
| --- | --- |
| Single YAML document | Supported, with bounded size, depth and alias expansion. Duplicate keys and recursive aliases fail. |
| Anchors, aliases and `<<` merges | Supported. Explicit values override fragments; earlier merge-sequence entries take precedence. |
| `x-` extensions, `version`, `name` | Schema extensions are ignored; user-owned names beginning with `x-` remain real names. Project names scope shared network identities, but do not create a Hostlier application namespace. Review generated names for server-wide uniqueness. |
| `image` | Literal valid registry references. No interpolation or registry access during conversion. |
| `build` | Local relative context and Dockerfile, confined to the project. Choose either `image` or `build`. Build arguments, targets, secrets, remote contexts and other build options are unsupported. |
| `command`, `entrypoint` | Nonempty string or argv list. Strings use Compose-compatible quote splitting without invoking a shell. Null/omitted values retain image defaults. Empty resets and shell operator syntax that would be truncated are rejected. Use an explicit shell with an argv list for scripts. |
| `healthcheck.test` | `CMD`, single-script `CMD-SHELL`, or a scalar shell script. Timing fields, disabled checks and `NONE` are unsupported. Hostlier manages probe cadence and readiness policy. |
| `ports`, `expose` | One distinct TCP target, in supported short or long syntax. UDP, port ranges and multiple targets are unsupported. No-port services require a recognized database image; other workers/jobs need manual workload authoring. |
| Port exposure | `expose` alone and localhost/specific-interface bindings stay private. Wildcard host publication selects a public endpoint. Host ports and raw TCP publication are not reproduced: public endpoints use HTTP routes. `--route DOMAIN` explicitly publishes the selected service. |
| `environment` | Map/list destination names become stored secret references. Only the selected `PORT` and recognized `NODE_ENV` values are retained as public literals. Other values are not copied or resolved. Configure Hostlier secrets separately. |
| `depends_on` | Short service-name lists and ordinary long-form `service_started` edges retain private consumer relationships. Dependencies become separate apps by default; `--service` restricts conversion to its reachable graph and sidecars require an explicit override. Cross-application startup/shutdown ordering, conditions, restart propagation and optional dependencies are unsupported. |
| Named volumes | Declared, local, writable volumes, each mounted once by one service. Capacity starts at `10Gi` for review. Existing Compose data is not migrated. Anonymous, shared, read-only, external and driver-specific named volumes are unsupported. |
| Bind mounts | Short or long syntax; existing absolute server paths or relative paths under `--bind-root`; `ro`/`read_only` retained. Private propagation only; no host-path creation, SELinux relabeling or Windows paths. |
| Networks | Implicit default and declared managed bridge networks, `internal`, service membership and aliases. K3s uses peer DNS Services and namespace NetworkPolicies. External networks, explicit engine names, IPAM, custom drivers and attachment addressing options remain unsupported. |
| `profiles` | Default, repeated/comma-separated profile selection, wildcard and explicit service activation. |
| `env_file` | Ordered files, optional files and raw format. Destinations become secret references; private values are never copied into generated files. |
| Multiple files | Ordered repeated `--compose`; Compose merge/uniqueness rules and mapping-field reset/replacement tags. |
| `cpus`, `mem_limit` | Positive decimal CPU cores and exact binary-byte memory quantities. CPU precision is limited to millicores; memory must be an exact multiple of 1024 bytes within Hostlier's range. Zero/unlimited limits are unsupported. |
| `deploy.resources.limits` | `cpus` and `memory` map to Hostlier limits. Repeated service/deploy values must agree. Reservations, devices and other scheduler policies are unsupported. |
| `scale`, `deploy.replicas` | Nonnegative integer counts; duplicate declarations must agree. Hostlier validates the resulting topology, including restrictions on persistent storage and independently scaled sidecars. |
| `stop_grace_period` | Whole seconds from `1s` to `10m`; omission retains Compose's ten-second default. K3s combines member budgets into the pod termination grace period. |
| Other Compose fields | Explicit errors. This includes configs/secrets, restart policies, container security/user options, platform overrides, `extends`, `include`, and unrecognized merge tags. |

## Commands

```text
init --compose FILE [--compose FILE ...] [--profile NAME ...] [--bind-root SERVER_PATH] [--service NAME] [--dependencies none|apps|sidecars|NAME=MODE,...] [--name NAME] [--port PORT] [--route DOMAIN] [--architecture amd64|arm64] [--dry-run] [--json]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--compose FILE` | detected with `--detect` | Compose file. Repeat in merge order. |
| `--detect` | off | Find `compose.yaml`, `compose.yml`, `docker-compose.yaml` or `docker-compose.yml`, plus one conventional override file. |
| `--profile NAME` | none | Activate profiles. Repeat, comma-separate, or `'*'` for all. |
| `--bind-root SERVER_PATH` | — | Absolute server directory for relative bind sources. |
| `--service NAME` | all services | Convert one service (original Compose name) and its reachable dependencies; writes it to `.hostlier`. |
| `--dependencies MODE` | separate apps | With `--service`: `none`, `apps`, `sidecars`, or `NAME=app\|sidecar\|skip,...`. |
| `--name`, `--port`, `--route` | from Compose | Overrides. Need `--service` when there are several services. |
| `--architecture amd64\|arm64` | `amd64` | Target for all local builds. |
| `--dry-run` | off | Preview with migration notes. |

## Common pitfalls

**Unsupported fields stop conversion.** Configs/secrets, restart policies, security/user options, platform overrides, `extends`, `include`, build args and targets, UDP, port ranges and multiple ports all fail explicitly. Rework them by hand.

**Services without ports.** Need a recognized database image (Redis, PostgreSQL); other workers need manual authoring.

**Private apps need a probe.** Private services and sidecars need an executable readiness command. Official Redis and PostgreSQL images get one automatically if no `healthcheck` is declared.

**Relative binds without a root.** Relative bind sources require `--bind-root`. Missing server paths fail at deployment; nothing is created or uploaded. On K3s the same path and type must exist on the scheduled node.

**Host paths and shared networks need owner approval.** Stateless deployment grants can't authorize them.

**Overrides aren't automatic with explicit files.** An explicit `--compose` list doesn't pick up `compose.override.yaml`; add it yourself. Ambiguous entry or override files need explicit flags.

**Profile-disabled dependency.** A dependency disabled by profile selection is an error.

**Volume size isn't enforced.** K3s local-path storage records the `10Gi` request without a quota.

**Overrides with several services.** `--name`, `--port`, `--route` and dependency placement need `--service` to name their target.

**K3s DNS names.** Aliases must be lowercase DNS labels starting with a letter, at most 63 characters. `hostlier-endpoint` and `hostlier-peer` are reserved. Unrepresentable names fail planning instead of being renamed.

## Advanced

### Overrides, profiles and server paths

```sh
hostlier init --compose compose.yaml --compose compose.production.yaml \
  --profile production --bind-root /srv/my-project --dry-run --json
```

Later files override earlier ones using Compose merge rules: commands replace, environment merges by name, volume mounts merge by target. Mapping-field `!reset` and `!override` are supported; tags on sequence items aren't. Relative build and env-file paths resolve beside the first Compose file and must stay inside the project. `./data:/data:ro` with `--bind-root /srv/my-project` becomes a read-only mount of `/srv/my-project/data`.

### Sidecars

With `--service`, attach a dependency as a sidecar instead of a separate app:

```sh
hostlier init --compose compose.yaml --service web_api --dependencies cache=sidecar
```

Sidecars share the app's network namespace and lifecycle, need distinct ports, and must have the same network memberships as the parent.

### Networks

Service names and aliases resolve within shared networks; K3s uses peer DNS Services and namespace NetworkPolicies. Internal-only networks block Internet egress. Network membership allows all peer ports, independently of Hostlier's narrower private endpoint grants. Server binds and shared networks apply to version 2 app groups only, not standalone cron or memory workloads. Choose a unique Compose project `name` for independent stacks on one server; it doesn't namespace Hostlier app names.

### Verifying conversion

An optional test compares conversion with real `docker compose config` output:

```sh
HOSTLIER_COMPOSE_CONFORMANCE=1 go test ./internal/cli -run '^TestCompose(Extended)?ParserParity$' -count=1
```

## Related

- [Initialize an app](init.md)
- [Deploy and update](deploy.md)
- [Databases and bindings](databases.md)
- [Named endpoints and managed files](endpoints.md)
