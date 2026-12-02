# Go resource controller API

`controller.Options.ResourceManager` implements `model.ResourceManager` from `internal/model/resources.go`. Its `Name()` must match the selected runtime. Dependency planning also requires the runtime's optional `SupportsDependencies() bool` capability.

- POST `/v1/resource-plans` `{spec:{name,type,storage,image?},restoreBackupId?}` returns `{id,fingerprint,expiresAt,generation,spec,changes}`. Planning is read-only. The shared POST `/v1/plans/:id/apply` requires `{approved:true,fingerprint,requestId}` and returns `{operationId}`. CLI review is mandatory.
- GET `/v1/resources` returns `{resources}`; GET `/v1/resources/:name` returns metadata and dependents. Connection credentials are never returned.
- POST `/v1/resources/:name/action` `{action:'start'|'stop'|'restart'|'delete',purge?:boolean}` returns `{operationId}`. Stop/delete are blocked while active applications depend on the resource. Offline Neo4j backup is also blocked while active dependents exist. Ordinary deletion retains credentials and data. Successful explicit purge releases credentials and the resource record.
- GET `/v1/resources/:name/logs` returns bounded `{text}` with uploaded secrets and resource passwords redacted.
- POST `/v1/resources/:name/backups` `{}` takes a logical backup and returns `{backupId,name,type,createdAt,size}`. Resource managers implement `model.StreamingBackupManager` (`BackupTo` / `RestoreFrom`) for unbounded streaming snapshots via private `0600` spool files, with automatic legacy fallback to `Backup` / `Restore` (<= 64 MiB) for older installed resource packages.
- POST `/v1/backups/:id/export-sessions` (and app-scoped `/v1/apps/:app/backups/:id/export-sessions` and `/v1/apps/:app/volumes/backups/:id/export-sessions`) requires independent human approval (or an exact-app `apps.backups` grant) and returns a single-actor, one-hour export session token. GET `.../chunks?session=SESSION&offset=N&limit=M` streams verified 2 MiB chunks over native gRPC `Controller.Command`. Server backup files are chunk-authenticated AES-256-GCM (`HOSTLIER-BLOB-v2`), durable, and mode 0600.
- Restoration is part of a resource plan using `restoreBackupId`. It requires a fresh target name distinct from the source, of the same engine type. The approved operation provisions the target and invokes restore. There is no direct overwrite/restore endpoint.

Credentials `{username,password,database}` are generated only during approved execution, encrypted, and durably committed before provisioning. Passwords have 256 bits of entropy. General records retain specs/status and reference names only. Connection outputs are transient runtime secret bindings.

Application dependency schema follows `internal/model` and configuration validation. Provisioned identity is `<application>-<dependency>`; existing dependencies use `instance`. Changes to a retained resource's type/storage/image fail before mutation. The resource manager must establish authenticated protocol readiness before returning from provisioning. Its returned `Resource.Network` is passed to the runtime only for explicitly declared dependencies.

Interrupted approved jobs are marked `RECOVERY_REQUIRED`; automatic replay is deliberately conservative. A new plan/review is required to retry, and retained encrypted credentials are reused.
