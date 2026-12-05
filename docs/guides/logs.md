# Logs

`hostlier logs` shows recent output from your app's containers and can follow new lines as they arrive. Use it to check a deployment or debug a failing app. Controller events have their own `hostlier controller logs` command.

## Before you start

- A [connected laptop](connect.md) and a [deployed app](deploy.md).

## Quick start

```sh
hostlier logs my-app                      # last 200 lines
hostlier logs my-app --tail 50 --follow   # last 50, then follow
```

Press Ctrl-C to stop following. The app keeps running.

## How it works

- **Snapshots.** Each request returns the latest lines, capped at 64 KiB after secret redaction. Very long lines can mean fewer lines than requested.
- **Following** polls about once a second and prints only new lines. Overlapping lines between snapshots are suppressed. It isn't a durable stream: very fast output can scroll past between polls.
- **`--tail 0 --follow`** skips existing output and prints only new lines.
- **Redaction.** Known secret values are removed from the output.
- **Sidecars.** `--component NAME` selects a sidecar instead of the main container.

## Commands

### `hostlier logs`

```text
logs APP [--component NAME] [--tail N] [--follow] [--server NAME]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--tail N` | `200` | Number of recent lines, `0`–`10000`. |
| `--follow` | off | Keep printing new output until Ctrl-C. |
| `--component NAME` | main app | Show a sidecar's logs. |
| `--server NAME` | selected profile | Target controller. |
| `--json` | off | JSON output. |

### `hostlier controller logs`

```text
controller logs [--operation ID] [--tail N] [--follow]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--operation ID` | all | Only events for one operation. |
| `--tail N` | server default | Latest N matching events, `0`–`10000`. |
| `--follow` | off | Keep printing new events. |

### Other logs

| Command | Description |
| --- | --- |
| `hostlier resource logs NAME [--follow] [--tail N]` | Database resource logs. See [Databases](databases.md). |
| `hostlier telemetry logs --app APP` | Logs collected by the telemetry collector. See [Diagnostics](diagnostics.md). |
| `hostlier ui` | Logs tab in the local dashboard. See [Scale and monitor](scale-and-monitor.md). |

## Common pitfalls

**Tail out of range.** `ARGUMENTS: --tail must be an integer between 0 and 10000`.

**`--toon` with `--follow`.** `ARGUMENTS: --toon cannot be combined with --follow; use --json`.

**Logs unavailable.** `RUNTIME_FAILED: Application logs unavailable` usually means no container is running (stopped, scaled to zero, sleeping or crashing). Check `hostlier status APP`.

**Missing early lines.** Follow mode polls bounded snapshots. For high-volume apps, use [telemetry](diagnostics.md) instead.

**Older controllers.** An older controller may ignore `--tail` and return its default history; the CLI still trims to your requested count.

## Related

- [App lifecycle](app-lifecycle.md)
- [Scale and monitor](scale-and-monitor.md)
- [Diagnostics: doctor, telemetry, hosts](diagnostics.md)
