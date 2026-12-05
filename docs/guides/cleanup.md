# Automatic cleanup

The controller removes leftover upload files and unused cached images on its own, so disk use doesn't grow with every deployment. There is nothing to configure or run; this guide explains what is removed and when.

## Before you start

Nothing. Cleanup runs on every controller.

## Quick start

No commands. To see what cleanup did, read the controller log:

```sh
hostlier controller logs --tail 50
```

## How it works

- **Schedule.** Cleanup runs at startup and every minute.
- **Image uploads** idle for **one hour** are removed. Each new or replayed verified chunk renews the lease, so an interrupted upload can resume within that hour.
- **Package binary uploads** idle for **24 hours** are removed. Installed package executables are never touched.
- **Committed images** get a one-hour grace period. After that, their receipts, archive files and exact Hostlier image-cache entries (in K3s containerd) are removed once nothing references them: no app, retained revision, unexpired plan or unfinished operation. Sidecar images count. Deleted apps don't hold images.
- **Re-uploading** an image cancels its pending eviction.
- **Retries.** Failed evictions are retried until they succeed.

Cleanup never touches volumes, backups, unrelated images or containers, or unknown files. It is not a host-wide prune. If artifact metadata can't be read safely, no artifacts are deleted until it can.

## Common pitfalls

**Rollback targets keep their images.** Retained revisions protect their images, so disk isn't freed until you delete or purge the app.

**Paused uploads expire.** Resume an interrupted upload within an hour (24 hours for package binaries), or it starts over.

**Data isn't cleaned up.** Deleting an app keeps its data. Use `hostlier delete APP --purge` to remove it. See [App lifecycle](app-lifecycle.md).

## Related

- [App lifecycle](app-lifecycle.md)
- [Deploy local containers](container-deploy.md)
- [Diagnostics: doctor, telemetry, hosts](diagnostics.md)
