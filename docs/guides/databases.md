# Databases and bindings

Hostlier can run PostgreSQL, Redis and Neo4j for you as private database resources, and pass their connection details to your apps as environment variables. You can create a database on its own or have your app's deployment create one.

## Before you start

- A [connected laptop](connect.md).
- An app to connect, described in `.hostlier`.

## Quick start

Let the deployment create a PostgreSQL database for the app:

```yaml
version: 1
name: reports
image: ghcr.io/acme/reports:1.0
port: 3000
dependencies:
  database:
    type: postgres
    source: provision
    storage: 10Gi
bindings:
  DATABASE_URL: database.url
```

```sh
hostlier deploy
```

The plan shows the engine, pinned image, private network, storage and retention. After approval your app gets `DATABASE_URL`. The resource is named `reports-database` (`<app>-<dependency>`).

Or create a database first and attach it:

```sh
hostlier resource create postgres reporting --storage 10Gi
```

```yaml
dependencies:
  database:
    type: postgres
    source: existing
    instance: reporting
bindings:
  DATABASE_URL: database.url
```

## How it works

- **Private.** Database ports are never public. Only apps that bind them can connect.
- **Credentials** are encrypted before provisioning and passed to apps when they start.
- **Bindings** map an environment variable to an output: PostgreSQL and Redis expose `url`; Neo4j exposes `uri`, `username` and `password`. `database.url` and `dependencies.database.url` are equivalent.
- **Protection.** A resource that active apps depend on can't be stopped or deleted.
- **Deletion keeps data.** `resource delete` retains data and credentials; `--purge` removes them after confirmation.
- **Durability.** Redis uses AOF with `appendfsync everysec`, so a sudden host failure can lose about one second of writes.

## Properties

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `dependencies.KEY` | map | — | Up to 128; `KEY` matches `^[a-z][a-z0-9-]{0,62}$` | A database dependency. |
| `dependencies.KEY.type` **(required)** | string | — | `postgres`, `redis`, `neo4j` | Engine. |
| `dependencies.KEY.source` **(required)** | string | — | `provision`, `existing` | Create with the app, or use an existing resource. |
| `dependencies.KEY.storage` | string | — | Required for `provision`, not allowed for `existing`; e.g. `10Gi` | Storage size. |
| `dependencies.KEY.instance` | string | — | Required for `existing`, not allowed for `provision`; a resource name | Existing resource. |
| `dependencies.KEY.backup.every` | duration | — | `1h`–`744h`; `provision` only; not Neo4j | Automatic backup interval. |
| `dependencies.KEY.backup.retain` | integer | — | 1–100 | Backups to keep. |
| `dependencies.KEY.backup.destination` | string | — | Configured destination ID | Where backups go. |
| `bindings.ENV` | string | — | Up to 128; `KEY.OUTPUT`; `ENV` not also in `env` or `secrets` | Environment variable to fill. |

## Commands

| Command | Description |
| --- | --- |
| `hostlier resource list` | List resources. |
| `hostlier resource status NAME` | Resource status. |
| `hostlier resource logs NAME [--follow]` | Resource logs. |
| `hostlier resource create TYPE NAME --storage SIZE` | Create `postgres`, `redis` or `neo4j`. |
| `hostlier resource scale NAME --cpu CORES --memory SIZE` | Change allocation. |
| `hostlier resource start\|stop\|restart NAME` | Lifecycle. |
| `hostlier resource delete NAME [--purge]` | Delete; `--purge` removes data. |
| `hostlier resource backup NAME [--output FILE]` | Take a backup, optionally download it. |
| `hostlier resource export BACKUP_ID --output FILE` | Download an existing backup. |
| `hostlier resource restore TYPE NAME --storage SIZE --backup ID` | Restore into a new resource. |

All accept `--server NAME`.

## Common pitfalls

**Wrong engine or key.** `INVALID_CONFIG: Unsupported dependency engine or name`.

**Storage and instance mixed up.** `INVALID_CONFIG: Provisioned dependency requires storage` or `Existing dependency requires an instance reference`.

**Unknown output.** `INVALID_CONFIG: Unknown dependency output` (use `url`) or `Unknown Neo4j output` (use `uri`, `username`, `password`).

**Binding collides with env or secrets.** `INVALID_CONFIG: Binding must reference a declared dependency and a distinct environment name`.

**Existing resource missing.** `RESOURCE_NOT_FOUND: Existing dependency unavailable`. Create it first or check the name.

**Stopping a resource in use.** `RESOURCE_IN_USE: Active applications depend on resource`. Stop or redeploy the apps first.

**Restore needs a new name.** Restore always creates a fresh resource of the same engine, with its own approved plan.

**Neo4j backups are offline.** Neo4j Community backups need the resource free of active apps (`RESOURCE_IN_USE`), and automatic backups aren't supported for Neo4j.

**Exported files are sensitive.** They contain your data in clear form, are written with mode `0600` and need an approved export session.

## Advanced

- **Backups and upgrades.** Scheduled encrypted S3 backups, retention, import on a replacement controller and major-version upgrades (each verified on a separate target with a separate cutover approval) are in [Backup and recovery](backup-and-recovery.md). `hostlier skills show resource` has the full command reference.
- **Server backup files** are chunk-authenticated AES-256-GCM (`HOSTLIER-BLOB-v2`) and stream over gRPC.
- **Package workflows.** Provider packages can provision resources in ordered steps (`workflow.steps`, `needs`, output bindings) before app deployment, under the same approval. See [Products and workflows](products-and-workflows.md) and [Controller package deploy hooks](package-deploy.md).

## Related

- [Deploy and update](deploy.md)
- [Backup and recovery](backup-and-recovery.md)
- [App lifecycle](app-lifecycle.md)
