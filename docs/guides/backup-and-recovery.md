# Backup and recovery

Hostlier keeps three kinds of data, and each is backed up separately: **controller metadata** (apps, secrets, grants, routes, edge certificates), **databases** your apps provision, and **app volumes**. Use this guide to schedule backups, copy them offsite to S3-compatible storage, restore a single database or volume, and rebuild a whole controller on a replacement server. It also covers updating the controller binary safely.

## Before you start

- A K3s controller ([install](install.md)). Volume backups are refused on other runtimes.
- Controller backup, restore and recover run **on the server** as root with the `hostlier-controller` executable.
- App, database and volume backups run from your laptop with your saved login ([connect](connect.md)). Owners and all-access logins can use them; others need an `apps.backups` grant for the exact app ([controller access](controller-access.md)).
- For offsite copies, an S3-compatible bucket and an operator-written destination file (see [Properties](#recovery-destinations-file)).

## Quick start

Back up controller metadata while it keeps running:

```sh
sudo hostlier-controller backup --output /secure/controller.tar
```

Add automatic database and volume backups to `.hostlier`:

```yaml
version: 2
name: invoicer
dependencies:
  db:
    type: postgres
    source: provision
    storage: 10Gi
    backup:
      every: 24h
      retain: 7
volumes:
  uploads:
    size: 5Gi
    mount: /data/uploads
    backup:
      every: 24h
      retain: 7
```

Deploy, then check:

```sh
hostlier deploy
hostlier backup list --app invoicer
hostlier backup volumes --app invoicer
```

## How it works

- **Controller metadata.** `hostlier-controller backup` writes one owner-only, checksummed archive: a consistent SQLite snapshot of `state.db`, the controller's `secret.key`, packages, installed `/etc/hostlier` settings and Caddy ACME state from `/var/lib/caddy`. It works online: with the controller running it asks it over the local socket for a `VACUUM INTO` snapshot. The archive does **not** contain database contents or app volumes. Treat it as a secret.
- **Database backups.** Provisioned databases owned by an app can be backed up on demand (`hostlier backup app`) or on a schedule (`dependencies.<name>.backup`). Without a `destination`, backups are encrypted and stored in the controller state directory, verified by reading them back, then pruned to `retain` copies.
- **Volume backups.** The same, per declared volume. Online snapshots are crash-consistent; pass `--stop` for a brief cold snapshot.
- **Isolation.** Database and volume backups belong to the owning app. Other apps, including apps in the same swarm, cannot list, export or restore them.
- **Offsite.** A destination is an S3-compatible bucket and prefix with its own 32-byte encryption key. Controller backups are stored as `<prefix>/controller/<id>.hcb`. Destinations live only in an operator file on the server; no API accepts storage credentials.
- **Transfers.** All backup exports and uploads between CLI and controller stream over the authenticated gRPC connection. Exports need an approved export session.
- **Restores create new things.** A database restore creates a new database (`--target`); it never overwrites the source. Controller restore and recover require an **absent** state directory.

## Properties

### `dependencies.<name>.backup` and `volumes.<name>.backup`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `every` (required) | duration | none | Go duration from `1h` to `744h` (31 days) | How often to back up. |
| `retain` (required) | integer | none | 1–100 | Copies to keep. Older copies are pruned after the new one verifies. |
| `destination` | string | local controller storage | Matches `^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`; must be a configured destination ID | Offsite destination. |

Database auto-backup is allowed only on `source: provision` dependencies, and not on `type: neo4j`.

### Recovery destinations file

Pass it to the controller with `--data-config FILE` or `HOSTLIER_DATA_CONFIG` (installed controllers conventionally use `/etc/hostlier/data.yaml`). Unknown keys are rejected. The file and every credential file must be owner-only (no group/other permissions), regular (no symlinks) and at most 64 KiB.

```yaml
destinations:
  - id: offsite
    endpoint: https://s3.eu-west-2.amazonaws.com
    region: eu-west-2
    bucket: my-hostlier-backups
    prefix: prod
    accessKeyFile: offsite.access
    secretKeyFile: offsite.secret
    encryptionKeyFile: offsite.key
```

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `id` (required) | string | none | `^[a-z][a-z0-9_-]{0,63}$`, unique | Name used by `--destination`. |
| `endpoint` (required) | string | none | `https://` origin only: no path, query, fragment or user info | S3 endpoint. |
| `region` (required) | string | none | non-empty | Bucket region. |
| `bucket` (required) | string | none | non-empty | Bucket name. |
| `prefix` (required) | string | none | non-empty after trimming `/` | Key prefix inside the bucket. |
| `accessKeyFile` (required) | path | none | single-line, owner-only file; relative to the config file | S3 access key. |
| `secretKeyFile` (required) | path | none | as above | S3 secret key. |
| `encryptionKeyFile` (required) | path | none | exactly 64 hex characters (32 bytes) | Backup encryption key. Store a copy away from the server. |

### Backup policies (`hostlier backup policy`)

| Field | Allowed values / limits |
| --- | --- |
| `NAME` | `^[a-z][a-z0-9_-]{0,63}$`. Immutable once created. |
| `--every` | 1 hour to 31 days |
| `--retain` | 1–100 |

## Commands

### On the server: `hostlier-controller`

```sh
hostlier-controller backup --output FILE [--state-dir DIR] [--config FILE] [--socket PATH] [--sqlite-only]
hostlier-controller restore (--input FILE | --from-s3 OBJECT_ID --data-config FILE --destination ID) --source-stopped --state-dir DIR
hostlier-controller recover (--input FILE | --from-s3 OBJECT_ID|latest --data-config FILE --destination ID) --state-dir DIR [--source-stopped] [--install-config] [--dry-run]
hostlier-controller update [--dry-run] [--yes] [--state-dir DIR] [--config FILE]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--output` | none (required for backup) | Archive path. Must not already exist. |
| `--sqlite-only` | false | Write only a live `0600` copy of `state.db`. |
| `--state-dir` | `/var/lib/hostlier` | Controller state directory. For restore/recover it must not exist. |
| `--socket` | `/run/hostlier/controller.sock` if present | Running controller's local socket, used for an online snapshot. |
| `--input` | none | Local controller archive. |
| `--from-s3` | none | Offsite object ID, or `latest` (recover only) for the newest authenticated controller backup. |
| `--data-config` | none | Destinations file. Required with `--from-s3`. |
| `--destination` | none | Destination ID. Required with `--from-s3`. |
| `--source-stopped` | false | Confirms the original controller is stopped. Required by restore, and by recover unless `--dry-run`. |
| `--install-config` | false | recover: reinstall staged `/etc/hostlier` and `/var/lib/caddy` files. Override targets with `--settings-root` and `--caddy-root`. |
| `--dry-run` | false | recover: verify the archive and print the plan without writing. update: verify and preview only. |
| `--yes` | false | update: approve the reviewed installation plan. |

`hostlier controller backup` and `hostlier controller restore` on the server run the same `hostlier-controller` commands.

### From your laptop: `hostlier backup`

All accept `--server NAME`.

| Command | Description |
| --- | --- |
| `backup destinations` | List configured offsite destinations. |
| `backup list --app APP` | List an app's database backups. |
| `backup app APP [--dependency KEY]` | Back up an app's provisioned database now. `--dependency` is required when the app owns several. |
| `backup export BACKUP_ID --app APP --output FILE` | Download a database backup. |
| `backup restore BACKUP_ID --app APP --target NEW_DB [--storage SIZE]` | Restore into a new database. |
| `backup volumes --app APP` | List an app's volume backups. |
| `backup volume APP VOLUME [--destination ID] [--stop] [--output FILE]` | Back up a volume now; optionally also download it. |
| `backup volume-export BACKUP_ID --app APP --output FILE` | Download a volume backup. |
| `backup volume-restore BACKUP_ID --app APP --volume VOLUME` | Restore a volume. The app must be stopped. |
| `backup policy NAME --resource DB --destination ID --every 24h --retain 7` | Schedule offsite backups of a database resource. |
| `backup policy NAME --controller --destination ID --every 24h --retain 7` | Schedule offsite controller backups. |
| `backup run NAME [--watch]` / `backup disable NAME` | Run a policy now / disable it. |
| `backup job ID [--watch]` | Show a recovery job. |
| `backup objects DEST` / `controller-objects DEST` / `volume-objects DEST` | List offsite objects. |
| `backup import OBJECT_ID --destination ID` | Import an offsite database backup. |

| Flag | Default | Description |
| --- | --- | --- |
| `--stop` | false | Stop the app for a cold volume snapshot, then start it again. Needs `apps.stop` and `apps.start`. |
| `--watch` | false | Follow the job until it finishes. |
| `--storage` | none | Optional storage size for the restored database. |

### Controller updates

```sh
hostlier controller update --dry-run
hostlier controller update [--detach]
hostlier controller update-status ID --watch
```

The preview downloads the latest stable release from the official `Hostlier/hostlier` GitHub repository, verifies its digests and stages it without restarting anything. Applying needs owner approval (`--yes` cannot skip it). A review expires after ten minutes. Active or interrupted operations and active recovery jobs block updates.

## Common pitfalls

**Output file already exists.** `INVALID_BACKUP: Controller backup output path must not already exist`. Choose a new path.

**Restore without stopping the source.** `restore requires --source-stopped after stopping the original controller`. Stop `hostlier.service` on the source first, and never run two controllers on the same data.

**State directory already exists.** recover fails with `replacement VPS recovery requires an absent state directory`. Move the old directory aside or pick a fresh server.

**Restored to a different path.** If `--state-dir` differs from the original, the restored controller will not activate its runtime until the state is at the original absolute path. Restore to the same path (usually `/var/lib/hostlier`).

**Credential files too open.** `recovery configuration requires owner-only regular files`. Run `chmod 600` on the destinations file and every key file, and avoid symlinks.

**Bad encryption key.** `recovery encryption key requires 64 hexadecimal characters`. Generate one with `openssl rand -hex 32`. Lose it and the offsite backups cannot be decrypted.

**Lost `secret.key`.** Encrypted credentials and workflow results cannot be recovered without it. The controller archive contains it, so keep the archive secret and safe.

**Controller archive isn't a full backup.** Restore prints that database contents and application volumes need separate backups. Set up `backup:` blocks or policies as well.

**Restoring a volume while the app runs.** `APP_BUSY: Stop the application before restoring its volume`. Run `hostlier stop APP` first.

**Auto-backup on the wrong dependency.** `source: existing` fails with "Auto-backup is only supported on provisioned service-owned databases"; `neo4j` fails with "Auto-backup is not supported for active Neo4j dependencies". Intervals outside 1h–744h and `retain` outside 1–100 also fail validation.

**Several databases on one app.** `backup app` fails with `INVALID_BACKUP: Specify dependency name when an application owns multiple databases`. Add `--dependency KEY`.

**Permission denied on backups.** `SCOPE_DENIED: Service backup access requires explicit permission for this application`. A swarm-wide `swarms.view` grant is not enough; grant `apps.backups` for that app.

**Renaming a policy.** `RECOVERY_POLICY: Policy names are immutable`. Disable the old policy and create a new name.

**Unknown destination.** `ARGUMENTS: Choose an operator-configured --destination; inspect backup destinations`, or `RECOVERY_DESTINATION`. Check `hostlier backup destinations` and the controller's `--data-config`.

**Backup already running.** `RESOURCE_BUSY: A controller backup job is already in progress`. Wait for it with `hostlier backup job ID --watch`.

**`hostlier controller recover` from the CLI.** Only `backup` and `restore` are forwarded to the controller executable. Run `sudo hostlier-controller recover` on the server.

## Advanced

### Rebuild a controller on a replacement server

1. On the new server, install the same Hostlier version, architecture, runtime and edge ([install](install.md)), but do not start the controller.
2. Put the destinations file and key files in place (if recovering from S3).
3. Preview:

   ```sh
   sudo hostlier-controller recover --from-s3 latest --data-config /etc/hostlier/data.yaml \
     --destination offsite --state-dir /var/lib/hostlier --dry-run
   ```

4. Make sure the old server is stopped, then run the same command with `--source-stopped --install-config` instead of `--dry-run`. Use `--input FILE` for a local archive.
5. The report lists staged config files, the database and volume inventory and next steps. Start `hostlier.service` and the edge, run the listed database and volume restore commands, then redeploy apps.

### Offsite controller backups on a schedule

```sh
hostlier backup policy ctrl-daily --controller --destination offsite --every 24h --retain 7
hostlier backup run ctrl-daily --watch
hostlier backup controller-objects offsite
```

## Related

- [Databases and bindings](databases.md)
- [Swarms](swarms.md)
- [Install on your server](install.md)
- [Diagnostics](diagnostics.md)
