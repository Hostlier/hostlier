---
name: hostlier-backup
description: Configure approved Hostlier database, controller, and application volume backups, inspect recovery jobs, export or import encrypted snapshots, or recover onto a replacement VPS.
---

# Hostlier backups

Use `hostlier backup destinations` to inspect operator-configured S3 storage. Keys stay on the controller. All CLI-to-controller backup operations and chunked exports run over native gRPC.

## Database backups (including >64 MiB and swarm-isolated services)

Propose `backup policy NAME --resource DB --destination ID --every 24h --retain 7`; each run creates and purges a temporary restore-test database. Neo4j requires offline maintenance and detached dependencies. Independent hardware approval authorizes the precise destination, schedule and retention.

Snapshots stream via private `0600` spool files into chunk-authenticated AES-256-GCM local blobs (`HOSTLIER-BLOB-v2`) and S3 objects (`HOSTLIER-S3-v2`, using S3 multipart uploads above 16 MiB), lifting the legacy 64 MiB cap (older un-upgraded resource packages automatically fall back to legacy <=64 MiB inline transport). Exports require an approved single-use export session (`POST .../export-sessions`) and stream over chunked gRPC.

For services in a swarm that declare `dependencies.<key>.backup`, backups are strictly isolated to the owning application (`apps.backups` grant scoped to that exact app): use `backup list --app APP`, `backup app APP [--dependency KEY]`, `backup export BACKUP_ID --app APP --output FILE`, and `backup restore BACKUP_ID --app APP --target NEW_DB [--storage SIZE]`.

Run `backup run NAME --watch`, or inspect `backup job ID --watch`. A failed/uncertain job is not a verified recovery point. Inspect its retained phase before a separately approved `resource abort-upgrade ID` cleans up a failed verification target. Do not duplicate ambiguous work.

Discover portable database objects with `backup objects DESTINATION`. `backup import OBJECT_ID --destination ID` authenticates encrypted metadata before producing a local backup ID; use `resource restore ENGINE NEW_NAME --storage SIZE --backup ID` to restore and verify it. Controller credentials alone do not recover S3 data: the independent encryption key must be preserved.

## Automated offsite controller backups & replacement-VPS disaster recovery

Schedule live zero-downtime controller metadata backups (SQLite WAL + `VACUUM INTO`, staged `/etc/hostlier` and `/var/lib/caddy`) with `backup policy NAME --controller --destination ID --every 24h --retain 7`, and list them with `backup controller-objects DESTINATION`. For local online snapshots without stopping `hostlier.service`, run `hostlier-controller backup --output FILE [--sqlite-only]`.

To recover onto a replacement VPS, run `hostlier-controller recover --from-s3 latest --destination ID --data-config FILE --state-dir /var/lib/hostlier --dry-run` to preview, then re-run without `--dry-run` and with `--source-stopped` (and optionally `--install-config`) to restore controller state, reinstall staged config, and print the exact database/volume restore plan.

## Application volume backups and recovery

Declare `volumes.<name>.backup` for scheduled snapshots, or trigger manually with `backup volume APP VOLUME [--destination ID] [--stop] [--output FILE]`, inspect with `backup volumes --app APP`, export with `backup volume-export BACKUP_ID --app APP --output FILE`, and restore (after stopping the app) with `backup volume-restore BACKUP_ID --app APP --volume VOLUME`. Online volume snapshots are crash-consistent; pass `--stop` to briefly stop and restart the app for an application-quiesced cold snapshot. Restores use stage-and-swap so corrupt or interrupted archives never wipe existing data.

## Policy and engine constraints

Use `--on HOST` consistently to select an enrolled host. Its S3 credentials and recovery key remain on that host; the central controller authorizes each scheduled run and stops scheduling when the approving key is revoked. A disconnected central controller cannot dispatch new remote runs.

Policy names are immutable: disable an old policy and approve a new name when changing its scope. Scheduling is bounded to intervals of 1 hour–31 days, with 1–100 verified copies. PostgreSQL covers the managed database, Neo4j covers `neo4j` (not system users), and Redis verification covers databases 0–15 with string/list/set/sorted-set/hash values; streams and module types fail verification. Do not describe a native database backup as a whole-server or controller-state backup.
