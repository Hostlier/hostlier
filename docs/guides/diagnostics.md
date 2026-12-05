# Diagnostics: doctor, telemetry and hosts

Use these commands when something looks wrong or when you run more than one server. `hostlier doctor` checks that the runtime answers. `hostlier telemetry` reads the metrics and logs Hostlier collects from every K3s node. `hostlier hosts` and `hostlier-controller agent run` enroll extra servers (fleet hosts) that a master controller can drive with `--on HOST`.

## Before you start

- A K3s controller ([install](install.md)) and a saved login ([connect](connect.md)).
- Collector credential commands (`telemetry token`, `collectors`, `revoke`) run on the server against the local socket, as root.
- Enrolling hosts needs an owner or all-access login, and `hostlier-controller` installed on each host.

## Quick start

```sh
hostlier doctor
```

```json
{ "runtime": "k3s", "ready": true }
```

Read recent logs and metrics for one app:

```sh
hostlier telemetry logs --app api --limit 50
hostlier telemetry metrics --app api
```

## How it works

- **Doctor** asks K3s for `/readyz`. `ready` is true only when K3s answers `ok`. It does not probe your apps; use `hostlier status APP` and [logs](logs.md) for that.
- **Telemetry.** A standard install runs one shared OpenTelemetry collector (`hostlier-collector`) per K3s node as a DaemonSet. It sends runtime CPU, memory, network and filesystem metrics plus container stdout/stderr to the controller as OTLP HTTP JSON. Apps don't need a monitoring sidecar. The controller creates and rotates the collector credential itself and recreates a missing collector.
- **History** is kept for 30 days, capped at 100,000 records and 128 MiB. It can contain sensitive app log lines.
- **Fleet hosts.** Each host runs `hostlier-controller agent run`, pinned to the master's certificate fingerprint. The master enrolls the host by its own fingerprint. Requests made with `--on HOST` then travel over that pinned mTLS connection. Mutations on a host still need approval against the host's current identity.

## Properties

### `telemetry` query limits

| Flag | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `--limit` | integer | 100 | 1–200 | Records to return. |
| `--before` | cursor | none | value from a previous result | Page backwards. |
| `--app` / `--component` / `--revision` | string | none | | Filters. |

### Collector rendering

| Option | Default | Allowed values / limits |
| --- | --- | --- |
| `--runtime` | `k3s` | `k3s` only |
| `--url` (required) | none | HTTPS origin: no user info, query, fragment or path; no `$`, CR or LF |
| `--output` (required) | none | A new directory; it is created with `0700` and must not exist |

### Hosts

| Field | Allowed values / limits |
| --- | --- |
| `NAME` | 1–63 characters of `a-z`, `0-9`, `-`; not `identity`; unique |
| `--fingerprint` | 64 lowercase hex characters (SHA-256) |
| `--url` | HTTPS origin |

A controller can enroll at most 1000 hosts.

## Commands

### `hostlier doctor`

| Flag | Default | Description |
| --- | --- | --- |
| `--server` | current profile | Controller profile. |
| `--json` | false | JSON output. |

### `hostlier telemetry`

```sh
hostlier telemetry metrics|logs [--app APP] [--component NAME] [--revision ID] [--limit N] [--before ID] [--server PROFILE]
hostlier telemetry render [--runtime k3s] --url https://CONTROLLER --output NEW_DIRECTORY [--image IMAGE]
sudo hostlier telemetry token --name COLLECTOR --socket /run/hostlier/controller.sock
sudo hostlier telemetry collectors --socket /run/hostlier/controller.sock
sudo hostlier telemetry revoke ID --socket /run/hostlier/controller.sock
```

| Subcommand | Description |
| --- | --- |
| `metrics`, `logs` | Read stored history. |
| `render` | Write `collector.yaml` and `deployment.yaml` for a manually managed collector. Offline; installs nothing. |
| `token` | Create a collector credential. The secret prints once and expires after 30 days. |
| `collectors` | List collector credentials. |
| `revoke ID` | Revoke a collector credential. |

| Flag | Default | Description |
| --- | --- | --- |
| `--name` | none | Collector name (required by `token`). |
| `--socket` | none | Local controller socket. Required for credential commands. |
| `--image` | release default | Collector image for `render`. |

### `hostlier hosts`

| Command | Description |
| --- | --- |
| `hosts list` | List enrolled hosts. |
| `hosts identity` | Print this controller's fingerprint, to pin on hosts. |
| `hosts enroll NAME --fingerprint SHA256 [--url https://HOST:PORT]` | Enroll a host. |
| `hosts revoke NAME` | Revoke a host and its grants. |

### `hostlier-controller agent run`

Run on each host:

```sh
sudo hostlier-controller agent run --controller-fingerprint MASTER_SHA256 --host 0.0.0.0 --port 7464
```

| Flag | Default | Description |
| --- | --- | --- |
| `--controller-fingerprint` (required) | none | Master fingerprint from `hostlier hosts identity`. |
| `--host`, `--port` | none | Listen address for the master. |
| `--state-dir`, `--config` | controller defaults | As for `run`. |
| `--runtime` | `k3s` | Runtime. |

`hostlier agent run` on a machine with `hostlier-controller` installed runs the same command.

## Common pitfalls

**`ready: false` from doctor.** K3s isn't answering `/readyz`. Check `systemctl status k3s` on the server.

**Collector credential from your laptop.** `UNAUTHORIZED: Collector credentials require local server administration`. Run `telemetry token|collectors|revoke` on the server with `--socket`.

**Old `--runtime docker`.** `collector runtime must be k3s`. Omit `--runtime`.

**Render into an existing directory.** Fails because the directory exists. Pick a new path; this protects earlier credentials.

**Limit out of range.** `INVALID_REQUEST: Invalid telemetry query limit or cursor`. Use 1–200.

**No telemetry at all.** `TELEMETRY_UNAVAILABLE` means history storage isn't available on the controller. If the collector cannot reach the controller, check that the controller URL is reachable from the nodes and its certificate is trusted. With a private CA, configure containerd registry trust and the collector's `HOSTLIER_CA_FILE` separately.

**Ingestion throttled.** `RATE_LIMITED: Telemetry ingestion capacity exceeded`. Collectors retry; persistent errors mean too much log volume.

**Bad fingerprint or name.** `hosts enroll` fails with `ARGUMENTS` (usage) if `--fingerprint` isn't 64 lowercase hex, or `INVALID_HOST` for a bad name or non-HTTPS `--url`.

**Re-enrolling a rebuilt host.** `HOST_EXISTS: Revoke the old enrollment before replacing its identity`. Run `hosts revoke NAME` first, then enroll the new fingerprint.

**Host offline.** `HOST_UNAVAILABLE: Enrolled host unreachable; inspect its operations before retrying a mutation`. A mutation may have run; check `hostlier operation ID --on HOST` before retrying.

**Wrong agent mode.** `CONTROLLER_MODE` if you pass `--mode memory` or `--mode control-plane` to `agent run`.

## Advanced

- Live deployment observation in a browser: `hostlier ui [--server PROFILE] [--port N]` serves a dashboard on `127.0.0.1` only.
- Fleet host agents start a separate collector-only mTLS listener so host collectors report through the agent.

## Related

- [Logs](logs.md)
- [Scale and monitor](scale-and-monitor.md)
- [Swarms](swarms.md)
- [Server SSH](server-ssh.md)
