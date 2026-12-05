# App lifecycle: start, stop, restart, roll back, delete

Once an app is deployed you can list it, check its status, stop and start it, restart it, roll back to an earlier revision and delete it. Each change is a controller operation that you approve, like a deployment. Use this guide for day-to-day control of running apps.

## Before you start

- A [connected laptop](connect.md) and at least one [deployed app](deploy.md).
- Your connection needs the matching permission if it's restricted (`apps.start`, `apps.stop`, `apps.restart`, `apps.rollback`, `apps.remove`, `apps.purge`). See [Approvals, devices and credentials](approvals-and-credentials.md#how-it-works).

## Quick start

```sh
hostlier list                    # your apps
hostlier status analytics        # one app's state
hostlier stop analytics          # stop it, keep everything
hostlier start analytics         # bring it back
hostlier restart analytics       # restart in place
hostlier rollback analytics      # go back one revision
hostlier delete analytics        # remove it, keep data
```

## How it works

### States

| Status | Meaning |
| --- | --- |
| `running` | Deployed and started (or restarted). |
| `stopped` | Capacity is stopped. Containers, images, data and the route reservation are kept. It stays stopped across server reboots. |
| `deleted` | Containers removed and unused images released. Data and the record are kept. Hidden from `hostlier list` unless you pass `--all`. |

Purging (`delete --purge`) removes the record entirely.

### Operations

Every lifecycle command creates an operation. The CLI waits for it and shows progress; Ctrl-C leaves it running, and `hostlier operation ID --watch` reattaches. Only one operation can run per app at a time.

### Revisions

Each successful deployment, rollback and scale is a revision. `hostlier status APP --json` shows the active `revision` and the `revisions` history, oldest first. Revisions pin the exact image digest and secret revisions, so rolling back restores exactly what ran.

### Roll back

`hostlier rollback APP` picks the revision immediately before the active one and pins its ID before you review the plan, even if the plan has to be renewed. A rollback creates a new revision, so a second plain rollback returns to where you started. Use `--revision ID` to choose any retained revision.

Rollback restores configuration and pinned secrets. It doesn't undo changes to databases or volumes.

### Stop, start and restart

- `stop` gracefully stops all running capacity. Data stays.
- `start` brings stopped capacity back.
- `restart` restarts the app. Data stays.

Stop, restart, rollback, manual scale or a new deployment pause any [autoscaling](autoscaling.md). Deploy again to resume it.

### Delete and purge

`delete` removes every container the app owns, including stopped older revisions, and releases image cache entries no other app or plan needs. Data, history and the record stay, and the app's scheduled backups are disabled. `delete --purge` asks for confirmation, then also removes owned data, the app's controller-owned secrets and its history. Purge can't be undone.

## Commands

| Command | Description |
| --- | --- |
| `hostlier list [--all] [--swarm NAME]` | List apps. `--all` includes deleted apps. |
| `hostlier status [APP]` | App status, or controller-wide status without `APP`. |
| `hostlier start APP` | Start a stopped app. |
| `hostlier stop APP` | Stop an app, keeping its data. |
| `hostlier restart APP` | Restart an app. |
| `hostlier rollback APP [--revision ID]` | Restore a previous revision. |
| `hostlier delete APP [--purge]` | Remove an app; `--purge` also removes its data. |
| `hostlier operation ID [--watch]` | Show or follow an operation. |

| Flag | Applies to | Default | Description |
| --- | --- | --- | --- |
| `--server NAME` | all | selected profile | Target controller. |
| `--json` | all | off | Machine-readable output. |
| `--all` | `list` | off | Include deleted apps. |
| `--swarm NAME` | `list` | all | Only apps in one swarm. |
| `--revision ID` | `rollback` | previous revision | Exact revision to restore. |
| `--detach` | `rollback` | off | Return once accepted. |
| `--purge` | `delete` | off | Permanently remove owned data. Prompts for confirmation. |
| `--watch` | `operation` | off | Follow progress. |

## Common pitfalls

**Nothing to roll back to.** `NOT_FOUND: No previous revision available; inspect application history with hostlier status APP --json or specify --revision`. A first deployment has no predecessor.

**Revision not found.** `NOT_FOUND: Revision not found`. Copy the ID from `hostlier status APP --json`.

**Rollback switches off sleep and autoscaling.** The restored revision runs with fixed capacity: `sleepAfter` and `autoscaling` are cleared. Deploy your config again to restore them.

**Rollback doesn't restore data.** Database and volume changes stay. Restore data from a [backup](backup-and-recovery.md) if you need to.

**App busy.** `APP_BUSY: Application has active operation`. Wait, or follow it with `hostlier operation ID --watch`.

**Private consumers still running.** Stopping or deleting an app that other apps use privately fails with `PRIVATE_IN_USE: Stop private consumers before stopping or deleting this application`. Stop or redeploy the consumers first.

**Cron jobs.** Lifecycle commands on a scheduled job fail with `INVALID_ACTION: Use hostlier cron for scheduled workload actions`. See [Scheduled jobs](cron.md).

**`--purge` without delete.** `ARGUMENTS: --purge requires delete`.

**Missing name.** `ARGUMENTS: Application name required`.

**Deleted apps disappear from `list`.** They still exist and still hold their data. Use `hostlier list --all`.

**Stopped isn't scaled to zero.** Both keep data and the route, but a stopped app needs `start`, while a scaled-to-zero app needs `hostlier scale APP --replicas 1`. See [Scale and monitor](scale-and-monitor.md).

## Related

- [Deploy and update](deploy.md)
- [Scale and monitor](scale-and-monitor.md)
- [Logs](logs.md)
- [Backup and recovery](backup-and-recovery.md)
- [Automatic cleanup](cleanup.md)
