# Swarms

A swarm is a named group of applications on one controller. Use swarms to give a team or agent access to "everything in `billing`" without listing each app, and to share secrets across a group of services. A swarm is a logical label: it does not join controllers into a cluster, change network policy or rename namespaces, routes and volumes. App names stay unique per server.

## Before you start

- Your controller runs the K3s runtime ([install](install.md)). Named swarms are refused for anything else.
- You are signed in with all access or hold a `swarms.manage` grant ([controller access](controller-access.md)).
- Every app that existed before swarms belongs to the permanent `default` swarm.

## Quick start

```sh
hostlier swarm create billing
```

Select it in `.hostlier`:

```yaml
version: 2
name: invoicer
swarm: billing
```

Deploy and list the group:

```sh
hostlier deploy
hostlier app list --swarm billing
hostlier swarm members billing
```

## How it works

- Each swarm has a name and an immutable ID. Grants bind the ID, so deleting and recreating a name does not restore old grants.
- An app joins a swarm on its first deploy. After that, membership only changes through `hostlier swarm move`. Deploying with a different swarm is refused.
- Sidecars always inherit the app's swarm.
- Mutating commands (`create`, `move`, `delete`) show a terminal confirmation and use signed approval receipts. An all-access login or a matching action grant completes them without a browser.
- Moving an app invalidates its pending plans and approvals and removes the old group's access to its status, logs, plans, operations and approval receipts.
- Creating the first named swarm raises the controller state version to 3. Older controller binaries refuse that state, and deleting every swarm does not lower it again.

## Properties

### Top level of `.hostlier`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `swarm` | string | `default` | Matches `^[a-z][a-z0-9-]{0,62}$` (lowercase letter first, letters, digits, hyphens, at most 63 characters). The swarm must already exist. Not allowed on sidecars. Memory controllers (`kind: memory`) accept only `default`. | Group the app belongs to. |

A controller holds at most 1000 swarms.

## Commands

All swarm commands accept `--server PROFILE` and `--on HOST` (an enrolled host; `--on local` targets the master).

| Command | Description |
| --- | --- |
| `hostlier swarm list` | List swarms. |
| `hostlier swarm create NAME` | Create a swarm. |
| `hostlier swarm show NAME` | Show one swarm. |
| `hostlier swarm members NAME` | List member apps, including retained deleted apps. |
| `hostlier swarm move APP --from SOURCE --to DESTINATION` | Move an app between swarms. |
| `hostlier swarm delete NAME` | Delete an empty swarm. |

| Flag | Default | Description |
| --- | --- | --- |
| `--from` | none | Source swarm. Only valid with `swarm move`. Required there. |
| `--to` | none | Destination swarm. Only valid with `swarm move`. Required there. |
| `--server` | current profile | Controller profile. |
| `--on` | none | Enrolled host to run the command on. |

`--swarm NAME` also works on `deploy`, `update`, `plan`, `rollback`, `validate`, `sidecar`, `app list`, `access authorize`, `token`, `pairing code` and `secret set`/`import`/`list`.

### Permissions

Grant group access to an existing signed-in device:

```sh
# Read apps and logs in one group.
hostlier access authorize --device DEVICE_ID --on local \
  --scope actions --swarm billing --actions swarms.view --for 2h --max-uses 20

# Deploy, roll back and stop apps in one group.
hostlier access authorize --device DEVICE_ID --on local \
  --scope actions --swarm billing --actions apps.deploy,apps.rollback,apps.stop --for 2h

# Administer all groups, including create and move.
hostlier access authorize --device DEVICE_ID --on local \
  --scope actions --actions swarms.manage --for 2h
```

- `swarms.view` allows discovery and app reads, including logs, inside its scope.
- `swarms.manage` allows grouping changes. It gives no workload permissions and cannot issue grants.
- Creating swarms and moving apps need an unbound `swarms.manage` grant (no `--swarm`) or all access. A group-bound manager can delete its own empty group.
- With `--swarm`, `--app` is optional and narrows the grant to one app. Without `--swarm`, app action grants need exact app names and apply only in `default`.
- The `swarm-operator` token preset bundles typical swarm permissions (`hostlier token`).

### Swarm secrets

```sh
hostlier secret import .env.prod --swarm billing --dry-run   # preview names, never values
hostlier secret import .env.prod --swarm billing
hostlier secret list --swarm billing
hostlier secret set billing-extra-key --swarm billing --from-env EXTRA_KEY
```

Every workload in the swarm can reference swarm secrets; apps in other swarms cannot. With `--swarm`, imported names get the prefix `SWARM-` by default, so `DATABASE_URL` becomes `billing-database-url`. Override it with `--prefix CUSTOM-` or `--prefix ""`. Empty values are skipped and reported. Reference the printed bindings, for example `secret://billing-database-url`.

## Common pitfalls

**Swarm doesn't exist yet.** Deploying with `swarm: billing` before `hostlier swarm create billing` fails with `SWARM_NOT_FOUND`. Create it first.

**File and flag disagree.** `deploy --swarm research` with `swarm: billing` in `.hostlier` fails with `ARGUMENTS: --swarm conflicts with the project swarm`. Use one or make them match.

**Changing `swarm:` on an existing app.** Redeploying under a different swarm fails with `SWARM_MEMBERSHIP` ("use swarm move to change membership"). Run `hostlier swarm move`, then update `.hostlier`.

**Not on K3s.** Named swarms fail with `SWARM_RUNTIME`. Memory controllers fail validation with "Named swarms currently require a K3s application".

**Sidecar sets `swarm`.** Validation fails with "Sidecars inherit the application's swarm". Remove the property from the sidecar.

**Delete refused.** `SWARM_NOT_EMPTY` means apps (including retained deleted apps — see `app list --swarm NAME --all`) or swarm secrets remain. `SWARM_BUSY` means queued, running or interrupted operations remain. `SWARM_PERMANENT` means you tried to delete `default`.

**`--from`/`--to` on other subcommands.** Fails with `ARGUMENTS: --from and --to require swarm move`.

**Duplicate names.** `SWARM_EXISTS`. App names are also still unique across all swarms.

**Rolling back the controller binary.** After the first named swarm exists, older binaries refuse the state. Keep a pre-upgrade backup ([backup and recovery](backup-and-recovery.md)) and never edit the state version by hand.

## Advanced

- Remote controllers: `--on HOST` sends every swarm command over the enrolled host's outbound gRPC session ([diagnostics](diagnostics.md#hosts)).
- Database and volume backups of apps in named swarms are bound to the owning app. A `swarms.view` grant does not expose them; grant `apps.backups` for the exact app. See [backup and recovery](backup-and-recovery.md).
- Controller metadata exports keep swarms, membership and group-bound grants.

## Related

- [Controller access](controller-access.md)
- [Databases and bindings](databases.md)
- [Backup and recovery](backup-and-recovery.md)
- [Deploy and update](deploy.md)
