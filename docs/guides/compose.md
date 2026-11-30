# Convert Docker Compose to Hostlier

`hostlier init` converts supported Compose declarations into `.hostlier` configuration files. It does not run Docker Compose on the server or implement the entire Compose specification. Unsupported fields stop conversion before files are written. Review the migration notes in the preview: networking, secrets, storage allocation and lifecycle need deliberate Hostlier choices.

## Convert and review

```sh
hostlier init --compose compose.yaml --dry-run --json
hostlier init --compose compose.yaml
hostlier validate --file .hostlier.web-api
```

No service or dependency flags are needed. Every active service becomes a separate app, including services outside a dependency chain; shared dependencies are converted once. Multi-service files produce `.hostlier.SERVICE` for each service. A single-service file produces `.hostlier`. Use `--file PATH` to validate or deploy each generated app. `hostlier init --detect` uses the same defaults when it discovers a standard Compose entry file.

Generated application and volume names use Hostlier's lowercase, hyphenated naming rules; conflicting normalized names are rejected. For example, `web_api` becomes `web-api` in `.hostlier.web-api`, and `database_service` becomes `database-service` in `.hostlier.database-service`. Each service retains its detected public/private exposure. Private consumer declarations retain the dependency edges using the generated application names.

To convert only one service and its reachable dependencies, pass `--service` with its original Compose name. This writes the selected service to `.hostlier`; its dependencies default to separate private apps in `.hostlier.SERVICE`. Sidecars are always opt-in. For example, attach Redis while leaving the other dependencies independent:

```sh
hostlier init --compose compose.yaml --service web_api --dependencies cache=sidecar --dry-run --json
hostlier init --compose compose.yaml --service web_api --dependencies cache=sidecar
```

With a selected service, use `--dependencies none` to omit dependencies, `NAME=skip` to omit one, or `--dependencies sidecars` to attach all reachable dependencies. Unspecified dependencies remain separate apps. With multiple services, dependency-placement flags and per-app `--name`, `--port`, or `--route` overrides need `--service` to identify their target. `--architecture` can apply to the whole file.

Each sidecar needs a distinct port and a real executable readiness probe. Independent apps also require executable probes when private. Recognized official Redis and PostgreSQL images receive their bundled readiness commands when no healthcheck is declared.

Conversion preserves the source Compose file and refuses to replace existing output files. It reads only explicitly declared `env_file` inputs, never an automatic `.env` or your shell environment. It does not run commands, build images, query a registry or deploy. Add cron jobs or sidecars to an existing Hostlier file with the separate `hostlier init --add` workflow described in [Initialize an app](init.md).

## Overrides, profiles and server paths

```sh
hostlier init --compose compose.yaml --compose compose.production.yaml \
  --profile production --bind-root /srv/my-project --dry-run --json
```

Repeat `--compose FILE` in merge order; later files override earlier files using Compose's merge and resource-uniqueness rules. Commands replace, environment entries merge by name, and volume mounts merge by container target. Mapping-field `!reset` and `!override` tags are supported; tags on sequence items are rejected. All relative build and environment-file paths resolve beside the first Compose file. Explicit files are confined to the selected project directory. `--detect` includes one conventional `compose.override.yaml`/`.yml` or `docker-compose.override.yaml`/`.yml`; ambiguous entry files or overrides require explicit ordered flags. An explicit `--compose` list does not acquire automatic overrides.

Services without profiles are active by default. Repeat `--profile NAME`, use comma-separated names, or quote `--profile '*'` to include all profiles. `--service NAME` activates that service's profiles, then converts its reachable dependency graph. A dependency disabled by another profile produces an error. Inactive services do not read environment files or contribute network peers. Hostlier does not consult `COMPOSE_PROFILES`.

Bind mounts use **existing paths on the server**. Absolute sources remain absolute server paths. Relative sources require `--bind-root /absolute/server/project`: `./data:/data:ro` becomes a read-only mount from `/absolute/server/project/data` to `/data`. The initializer neither reads nor uploads bind contents. Paths must be canonical Linux paths; relative paths cannot escape the selected root. Missing sources fail deployment instead of creating directories. K3s requires the same existing path and file/directory type on the scheduled node. Bind-mounted groups use Hostlier's single-replica storage constraints. Host paths and shared networks are shown in the deployment plan and require owner approval; stateless deployment grants cannot authorize them.

Explicit `env_file` paths support scalar/list syntax, `required: false`, and `format: raw`. Later files override earlier files, then inline `environment` wins. Files must remain within the project, including symlink resolution. Private values become named Hostlier secret references, so populate those secrets before deployment. Conversion does not evaluate ambient interpolation; unresolved environment values remain secret setup work. Safe, explicit `PORT` and `NODE_ENV` literals retain their existing conversion behavior.

## Compatibility table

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
| Networks | Implicit default and declared managed bridge networks, `internal`, service membership and aliases. Docker creates owned shared bridges; K3s uses peer DNS Services and namespace NetworkPolicies. External networks, explicit engine names, IPAM, custom drivers and attachment addressing options remain unsupported. |
| `profiles` | Default, repeated/comma-separated profile selection, wildcard and explicit service activation. |
| `env_file` | Ordered files, optional files and raw format. Destinations become secret references; private values are never copied into generated files. |
| Multiple files | Ordered repeated `--compose`; Compose merge/uniqueness rules and mapping-field reset/replacement tags. |
| `cpus`, `mem_limit` | Positive decimal CPU cores and exact binary-byte memory quantities. CPU precision is limited to millicores; memory must be an exact multiple of 1024 bytes within Hostlier's range. Zero/unlimited limits are unsupported. |
| `deploy.resources.limits` | `cpus` and `memory` map to Hostlier limits. Repeated service/deploy values must agree. Reservations, devices and other scheduler policies are unsupported. |
| `scale`, `deploy.replicas` | Nonnegative integer counts; duplicate declarations must agree. Hostlier validates the resulting topology, including restrictions on persistent storage and independently scaled sidecars. |
| `stop_grace_period` | Whole seconds from `1s` to `10m`; omission retains Compose's ten-second default. Docker uses per-container timeouts; K3s combines member budgets into the pod termination grace period. |
| Other Compose fields | Explicit errors. This includes configs/secrets, restart policies, container security/user options, platform overrides, `extends`, `include`, and unrecognized merge tags. |

Compose interpolation is not evaluated. In process arguments and health scripts, use Compose's `$$` escape for a literal runtime dollar sign. Environment values are replaced with secret references regardless of whether they contain interpolation.

## Review the runtime differences

Hostlier runs persistent applications with its own restart, readiness, rollout and routing behavior. Successful conversion means the supported fields have a Hostlier representation; it does not guarantee identical Compose lifecycle behavior. Separate dependencies should be deployed before their consumers. Sidecars share the main application's network namespace and lifecycle.

Compose service names and declared aliases remain resolvable within their shared networks. An explicitly selected sidecar must have the same memberships and policies as its parent; their aliases then resolve to the shared group. Different networks retain isolation, and internal-only memberships block Internet egress. Network membership permits all peer ports independently of Hostlier's narrower private endpoint grants.

K3s aliases must be lowercase Service DNS labels starting with a letter, with at most 63 characters; `hostlier-endpoint` and `hostlier-peer` are reserved runtime names. Unrepresentable names fail K3s planning explicitly instead of being renamed silently. Docker retains literal Compose DNS names. Conflicting aliases that identify different services are rejected. Changing Docker network isolation requires a fresh network identity; shared bridges are retained when one app is removed to avoid disrupting other members. Choose a unique Compose project `name` for independent stacks on the same server.

Server binds and shared networks currently apply to version 2 application groups. Standalone cron/memory workloads do not accept them. Adding an attached cron keeps the application configuration intact; jobs retain their existing separate-workload contract and inherit image, environment, managed configs and resource/security settings, not application volumes, server binds or shared networks. DNS switches after candidate readiness; cross-service startup orchestration remains Hostlier's deployment responsibility.

Review the `10Gi` named-volume default and plan data migration separately. The K3s local-path provisioner records requested capacity without enforcing a disk quota. Secrets must be configured using the generated reference names, and an existing Compose project name does not isolate Hostlier application names on the server.

## Verification

Regression coverage exercises conversion, collision/error handling, bounded YAML expansion, private-value omission, source preservation, and generated Docker requests/K3s manifests. An optional conformance test compares commands, health scripts, CPU/memory limits, scaling and shutdown durations plus overrides, profiles, environment destinations, bind resolution and network policies against a real `docker compose config` result without starting containers:

```sh
HOSTLIER_COMPOSE_CONFORMANCE=1 go test ./internal/cli -run '^TestCompose(Extended)?ParserParity$' -count=1
go test ./internal/cli ./internal/config ./internal/runtime ./internal/skills
```

The conformance fixture has been checked locally with Docker Compose v2.37.1. CLI CI also runs it with the Ubuntu runner's installed Compose version and logs that version. This is field-level conversion coverage, not certification against all Compose versions or a live deployment test. Reference behavior follows the [Compose services specification](https://docs.docker.com/reference/compose-file/services/), [YAML fragments](https://docs.docker.com/reference/compose-file/fragments/), [merge rules](https://docs.docker.com/reference/compose-file/merge/), [profiles](https://docs.docker.com/compose/how-tos/profiles/), and [`docker compose config`](https://docs.docker.com/reference/cli/docker/compose/config/).
