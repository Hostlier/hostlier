# Memory controllers

A memory controller shares existing folders, files or drives from one machine over WebDAV and a small S3-compatible API. Agents and people get short-lived credentials that reach only the exports you choose. Use it to give coding agents or remote tools a shared workspace, or to mount a folder from your server or Mac as a network drive. It does not run apps.

## Before you start

- The `hostlier-controller` binary on the storage machine: Linux 5.8 or newer (it needs `openat2` and `statx(STATX_MNT_ID)`), or macOS on Apple Silicon (`hostlier-controller-darwin-arm64`) or Intel (`hostlier-controller-darwin-amd64`). No Docker, Kubernetes or VM is needed.
- A separate state directory, listener and socket. A memory controller cannot share state with a compute controller, and `hostlier-controller init` does not install memory mode.
- An HTTPS reverse proxy in front of the controller, and a domain for it.
- An owner connection to the memory controller. See [Controller access](controller-access.md).

## Quick start

On a Linux storage host, create `/etc/hostlier-memory/config.yaml`:

```yaml
version: 1
domains:
  - storage.example.com
```

Start the controller as an account that can read the data:

```sh
hostlier-controller run \
  --mode memory \
  --memory-root /srv/shared \
  --state-dir /var/lib/hostlier-memory \
  --config /etc/hostlier-memory/config.yaml \
  --hostname storage.example.com \
  --host 127.0.0.1 \
  --port 7465 \
  --socket /run/hostlier-memory/controller.sock
```

Put it behind HTTPS. A Caddy site:

```caddy
storage.example.com {
    reverse_proxy h2c://127.0.0.1:7465
}
```

On your laptop, write `.hostlier`:

```yaml
version: 3
kind: memory
name: library
exports:
  workspace:
    path: /srv/shared/projects
    protocols: [webdav, s3]
```

Deploy it and issue a credential:

```sh
hostlier memory validate --file .hostlier
hostlier memory plan --file .hostlier --server storage
hostlier memory deploy --file .hostlier --server storage
hostlier memory grant library workspace --allow write --for 24h --output workspace-grant.json --server storage
```

`workspace-grant.json` now holds a WebDAV username and password, S3 keys, endpoints and an expiry.

## How it works

- **Exports.** Each export is an existing file or directory on the controller host. Paths are read on the controller, not your laptop. The controller never creates or formats anything.
- **Root ceiling.** `--memory-root` is the outer limit. Every export must be at or under it and must not overlap controller state. A deployment cannot widen it. Use separate controllers for unrelated roots.
- **Pinned identity.** Planning records each source's device, inode and mount. Deploying checks them again. If the source is later moved, replaced or unmounted, the export becomes unavailable instead of serving whatever is now at that path.
- **Grants.** A grant works for one export, over its enabled protocols, until it expires or is revoked. It cannot call management APIs. Grant access is `read` or `write`, but a `readOnly` export is always read-only.
- **Confinement.** Every operation is resolved under the pinned source without following symlinks (even ones pointing back inside), magic links or nested mounts. Hard-linked files, devices, sockets and FIFOs are refused and hidden. On macOS, case and Unicode aliases and firmlinks cannot reach controller state.
- **Single-file exports** appear as a directory containing only that file. Clients can read and update it but cannot add, rename or delete files.
- **Live storage.** Requests are serialized. WebDAV locks are kept in memory and lost on restart or redeploy. Unlocked edits are last-writer-wins. There are no snapshots, branches, sync or quotas.
- **Mode limits.** A memory controller serves only storage, enrollment, approval and storage lifecycle APIs. It rejects app deployments, packages, resources, fleet, tunnels and workload recovery.

## Properties

### Project

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` (required) | integer | — | `3` | |
| `kind` (required) | string | — | `memory` | |
| `name` (required) | string | — | Lowercase name | Library name. |
| `exports` (required) | map | — | 1–32 entries | Shared paths. |

No other fields are allowed, including `access`, `cron` and `swarm` (other than the default swarm).

### `exports.NAME`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `path` (required) | string | — | Absolute, normalized, existing path other than `/`; max 4096 chars; no `~`, variables or symlinks | Source on the controller host. |
| `protocols` (required) | list | — | `webdav`, `s3` (one or both, no duplicates) | How clients connect. |
| `readOnly` | boolean | `false` | | Force read-only access for every grant. |

### Controller flags (`hostlier-controller run --mode memory`)

| Flag | Default | Description |
| --- | --- | --- |
| `--memory-root DIR` (required) | — | Existing directory that bounds all exports. |
| `--state-dir DIR` | macOS: `~/Library/Application Support/Hostlier/memory` | Private state. |
| `--config FILE` | `STATE_DIR/config.yaml` on macOS | Server configuration with `domains`. |
| `--socket PATH` | `STATE_DIR/controller.sock` on macOS | Local administrator socket. |
| `--hostname` | — | Public hostname. |
| `--host`, `--port` | — | Listener. Keep it on loopback. |

## Commands

| Command | Description |
| --- | --- |
| `hostlier memory validate` | Check `.hostlier` locally. |
| `hostlier memory plan` | Preview the deployment. |
| `hostlier memory deploy` | Deploy after approval. Invalidates earlier grants. |
| `hostlier memory list` | List libraries. |
| `hostlier memory status APP` | Show status. |
| `hostlier memory stop APP` | Stop serving. |
| `hostlier memory start APP` | Recheck sources and serve. |
| `hostlier memory restart APP` | Restart serving. |
| `hostlier memory delete APP` | Remove the deployment. Files stay on disk. |
| `hostlier memory grant APP EXPORT` | Issue a credential file. |
| `hostlier memory grants APP` | List grants. |
| `hostlier memory revoke APP GRANT_ID` | Revoke a grant. |
| `hostlier memory mount APP EXPORT` | Mount an export with the OS WebDAV client. |

| Flag | Default | Description |
| --- | --- | --- |
| `--file FILE` | `.hostlier` | Project file (validate, plan, deploy). |
| `--allow read\|write` (grant) | required | Access level. |
| `--for DURATION` (grant) | required | Lifetime, `1m` to `720h`. |
| `--output FILE` (grant) | required | New file, created with mode 0600. Never overwritten. |
| `--output DIR` (mount) | required | Existing empty mountpoint. |
| `--server NAME` | selected profile | Memory controller profile. |

## Common pitfalls

**Wrong project shape.** `INVALID_CONFIG: Memory projects require version: 3, kind: memory, a name and 1–32 exports`, or `Memory projects accept only version, kind, name, exports and swarm: default; workload fields are forbidden`. A named swarm fails with `Named swarms currently require a K3s application`.

**Relative or unclean paths.** `INVALID_CONFIG: Exports require a name and canonical absolute existing host path other than /`. Write real paths such as `/Users/alex/Documents/Projects`, not `~/Documents`. Avoid symlinked paths: use `/private/tmp`, not `/tmp`, on macOS.

**Bad protocols.** `Select webdav and/or s3 for each export` or `Export protocols must be unique: webdav, s3`.

**Deploying to a compute controller (or apps to a memory controller).** `CONTROLLER_MODE: Memory projects require a memory controller; memory controllers cannot deploy applications`.

**`--on` with memory commands.** `Connect directly to the memory controller`. Select the profile with `--server`.

**Credentials stop working after a deploy.** Redeploying a library invalidates its grants. Issue new ones. Ordinary restarts keep them.

**Editors that save by rename.** Single-file exports refuse new sibling files, so editors that write a temporary file and rename it fail. Export the directory instead.

**Drive unplugged or remounted.** The export goes unavailable. After a remount or reboot you may need to plan and deploy again.

**S3 client errors.** Only HeadBucket, GetBucketLocation, ListObjectsV2, GetObject/HeadObject (with ranges), PutObject and DeleteObject work. Multipart uploads, CopyObject, presigned URLs, metadata, ACLs, tagging, conditional writes, versioning and bucket admin are rejected. Uploads are limited to 1 GiB; listings over 10,000 entries return `503 SlowDown`. Turn off your SDK's multipart upload manager.

**Native mount fails on TLS.** The OS mount client must trust the server certificate. Hostlier does not install a private CA into Finder or davfs2.

**Lost file attributes.** WebDAV mounts do not keep modification times set by Finder or davfs2, and extended attributes or executable bits may not survive.

**Overlapping writable exports.** Each export has its own lock namespace, so locks in one do not protect the same file through the other.

**Backups.** Controller backups do not include export data. Back it up separately.

## Advanced

### Run on a Mac

```sh
hostlier-controller run \
  --mode memory \
  --memory-root "$HOME/Documents/Projects" \
  --hostname storage.example.com \
  --host 127.0.0.1 \
  --port 7465
```

Create `config.yaml` in `~/Library/Application Support/Hostlier/memory/` first. An attached drive works too: `--memory-root "/Volumes/My Drive"`. macOS must allow the process to access the folder. The command runs in the foreground; keep the Mac awake. For local admin commands pass `--socket "$HOME/Library/Application Support/Hostlier/memory/controller.sock"`.

### Reverse proxy requirements

Keep the original `Host`, `Authorization`, `Destination` and `If` headers, paths and query strings. Allow WebDAV methods. CLI management uses gRPC, so the upstream must speak h2c.

### Mount natively

```sh
mkdir -p "$HOME/Hostlier/library"
hostlier memory mount library workspace --output "$HOME/Hostlier/library" --server storage
```

Enter the grant's username and password when prompted. macOS uses `mount_webdav`; Linux uses `mount -t davfs` and needs davfs2. Disconnect with `umount`. In Finder, **Go → Connect to Server** accepts `https://storage.example.com/memory/webdav/library/workspace/`.

### Use from an S3 SDK

| Setting | Value |
| --- | --- |
| Endpoint | `https://storage.example.com/memory/s3/library` |
| Bucket | export name, e.g. `workspace` |
| Region | `us-east-1` |
| Addressing | Path style |
| Signing | AWS Signature Version 4 |
| Checksums | Only when required |

```go
storage := s3.New(s3.Options{
    BaseEndpoint: aws.String("https://storage.example.com/memory/s3/library"),
    Region: "us-east-1",
    UsePathStyle: true,
    Credentials: credentials.NewStaticCredentialsProvider(accessKey, secret, ""),
    RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
    ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
})
```

Keys are relative file paths; empty components, `.`, `..`, backslashes and directory-marker objects are not supported. ETags are SHA-256. WebDAV locks also block S3 writes to the locked file.

### SDKs

The [Node](../../packages/cloud-sdk/README.md) and [Go](../../packages/cloud-sdk-go/README.md) Cloud SDKs can start a memory controller, deploy projects, change lifecycle state, and issue or revoke grants.

### Trust boundary

Confinement protects against storage clients. The host administrator, kernel and local processes that can change the exported tree are trusted. Don't let untrusted local processes move export roots or create links while serving, and don't give agents shell access to the controller's OS account.

## Related

- [Controller access](controller-access.md)
- [Coding-agent skills](coding-agents.md)
- [Backup and recovery](backup-and-recovery.md)
