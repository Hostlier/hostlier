# Container security

The `security` block runs an app's container as a confined, non-root process: a fixed numeric user and group, a read-only root filesystem, no Linux capabilities, no privilege escalation, no swap, a process limit, and optional custom seccomp and AppArmor policy. Use it for workloads that run untrusted or third-party code, or whenever you want the container to be unable to change its own image or gain privileges. Apps without a `security` block keep the image's own user and defaults.

## Before you start

- The manifest must be `version: 2` ([Initialize an app](init.md)).
- The app needs an explicit `resources.memory` limit ([Scale and monitor](scale-and-monitor.md)).
- The image must run correctly as a non-root numeric user without writing to its own filesystem (see [Common pitfalls](#common-pitfalls)).
- The server needs a verified node security policy with swap disabled. Without it, every confined deploy fails with `UNSUPPORTED_SECURITY`. See [Node security policy](#node-security-policy).

## Quick start

```yaml
version: 2
name: worker
source:
  image: ghcr.io/acme/worker:2.1
resources:
  memory: 512Mi
security:
  runAsUser: 10001
  runAsGroup: 10001
  readOnlyRootFilesystem: true
  noNewPrivileges: true
  noSwap: true
  dropCapabilities: [ALL]
  pidsLimit: 256
  tmpfs:
    /tmp: {size: 64Mi}
```

```sh
hostlier deploy
```

The plan shows the `security` block for review before approval. If any required setting is missing, the deploy stops with `INVALID_CONFIG` before anything changes.

## How it works

`security` is a single fixed profile, not a set of independent switches. The hardening fields must all be set to their strict values; Hostlier rejects anything weaker rather than silently relaxing it. What you choose is:

- the numeric user and group,
- the process limit,
- up to four in-memory scratch directories (`tmpfs`),
- an optional custom seccomp profile, and
- an optional server-installed AppArmor profile.

Without `seccompConfig` the runtime's default seccomp profile applies. Without `appArmorProfile` the runtime's default AppArmor profile applies. Privileged mode, added capabilities and `unconfined` profiles are not available.

What each setting protects against:

| Setting | Protects against |
| --- | --- |
| `runAsUser` / `runAsGroup` (non-zero) | Code running as root inside the container, and root-owned file writes on mounted volumes |
| `readOnlyRootFilesystem` | Malware or a compromised process modifying binaries, libraries or config inside the image |
| `noNewPrivileges` | setuid/setgid binaries and file capabilities granting more privilege than the starting process |
| `dropCapabilities: [ALL]` | Use of kernel privileges such as raw sockets, `chown`, `mount` or binding ports below 1024 |
| `noSwap` | Sensitive memory being written to disk swap; also makes the memory limit a hard ceiling |
| `pidsLimit` | Fork bombs and runaway thread creation exhausting the host |
| `seccompConfig` | Calls to syscalls your app never needs (default-deny allowlist) |
| `appArmorProfile` | File and capability access outside a policy written by the server administrator |

The same `security` block is accepted on sidecars. Each component is checked on its own.

## Properties

### `security`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `runAsUser` (required) | integer | — | 1 to 4294967294 | Numeric user ID for the container process. `0` (root) is rejected. |
| `runAsGroup` (required) | integer | — | 1 to 4294967294 | Numeric primary group ID. `0` is rejected. |
| `readOnlyRootFilesystem` (required) | boolean | `false` | must be `true` | Mounts the image filesystem read-only. |
| `noNewPrivileges` (required) | boolean | `false` | must be `true` | Blocks privilege gain through setuid binaries and file capabilities. |
| `noSwap` (required) | boolean | `false` | must be `true` | Disables swap so the memory limit is the total limit. |
| `dropCapabilities` (required) | list of strings | — | exactly `[ALL]` | Drops every Linux capability. Partial lists are rejected. |
| `pidsLimit` (required) | integer | — | 16 to 4096 | Maximum processes and threads in the container. |
| `seccompConfig` | string | runtime default profile | name of a non-secret entry in `configs` | Custom seccomp profile. See below. |
| `appArmorProfile` | string | runtime default profile | must start with `hostlier-` and be a valid name | AppArmor profile already installed on the server. |
| `tmpfs` | map of path to mount | none | at most 4 entries | Writable in-memory scratch directories. |

### `security.tmpfs.<path>`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| key | path | — | absolute, normalized, not `/`, not under `/proc`, `/sys` or `/dev` | Where the scratch directory is mounted. |
| `size` (required) | size string | — | parseable size, at most `1Gi` | Maximum size. Counts against memory. |
| `mode` | integer (octal) | `0700` | permission bits only (`0` to `01777`) | Directory permissions. Owned by `runAsUser:runAsGroup`. |

Scratch mounts are in-memory and owned by `runAsUser:runAsGroup`. They must not overlap a volume, bind mount, managed config file or another tmpfs mount.

### Seccomp profile (`configs.<name>.content`)

`seccompConfig` names an entry in `configs`. That entry must have inline content, not `secret` or an unresolved `file`, so the policy is visible in the approval review. The content is checked as follows:

| Field | Rule |
| --- | --- |
| whole document | valid JSON, at most 65,536 bytes |
| `defaultAction` | must be `SCMP_ACT_ERRNO` (default deny) |
| `syscalls` | 1 to 1,024 rules |
| `syscalls[].action` | `SCMP_ACT_ALLOW` or `SCMP_ACT_ERRNO` |
| `syscalls[].names` | 1 to 512 literal syscall names, each at most 64 characters; no wildcards |

```yaml
configs:
  seccomp:
    mount: /etc/hostlier/seccomp.json
    content: |
      {"defaultAction": "SCMP_ACT_ERRNO",
       "syscalls": [{"names": ["read", "write", "exit_group", "futex", "..."], "action": "SCMP_ACT_ALLOW"}]}
security:
  seccompConfig: seccomp
  # ...the rest of the profile
```

## Common pitfalls

**Partial profile rejected.** Setting only some fields, for example `readOnlyRootFilesystem: true` alone, fails with `INVALID_CONFIG`: "security requires readOnlyRootFilesystem, noNewPrivileges, noSwap and dropCapabilities: [ALL]". All four must be set exactly. `dropCapabilities: [NET_RAW]` is also rejected.

**Root or missing user.** Omitting `runAsUser`/`runAsGroup`, setting either to `0`, or using a `version: 1` manifest fails with "security requires version 2 and nonroot numeric runAsUser/runAsGroup". User names such as `nobody` are not accepted; use the numeric ID.

**No memory limit.** "security requires an explicit resources.memory limit". Add `resources.memory`.

**`pidsLimit` out of range.** "security.pidsLimit must be between 16 and 4096". Runtimes such as the JVM, Node worker pools or Chromium start many threads; measure before choosing a small value. Hitting the limit shows up as `fork`/`pthread_create` failures ("Resource temporarily unavailable").

**App crashes writing to disk.** With a read-only root, anything that writes to `/tmp`, a cache directory, a PID file or its own install directory fails with "Read-only file system". Add a `tmpfs` entry for each scratch path (at most four), use a volume for data you keep, or point the app at a writable path with an environment variable (for example `TMPDIR`, `HOME`, `XDG_CACHE_HOME`).

**Image expects root or a named user.** Files baked into the image owned by root with mode `0600` cannot be read by your numeric user. Images that `chown` at startup, run `su`/`gosu`, or bind to port 80 or 443 fail because all capabilities are dropped and privilege escalation is blocked. Listen on a port above 1024 and fix file permissions in the image.

**Volume ownership.** Existing volume data written by another user may not be writable by `runAsUser`. Hostlier sets the Pod `fsGroup` to `runAsGroup` only when every component of the app has a `security` block with the same `runAsGroup`; otherwise no group ownership is applied.

**Custom AppArmor names.** "Use an installed hostlier- AppArmor profile; unconfined is unsupported". The profile must be loaded on the server by an administrator and named `hostlier-…`.

**Seccomp errors.** "security.seccompConfig must reference a prepared nonsecret managed config" means the name is missing from `configs` or points at a secret. "seccomp requires bounded JSON with defaultAction SCMP_ACT_ERRNO" means an allow-by-default or empty profile. An allowlist that misses a syscall your app needs makes that call fail with `EPERM` at runtime, not at deploy time. Test the profile locally first.

**`tmpfs` errors.** "At most four bounded tmpfs mounts are supported"; "tmpfs requires an absolute non-kernel path, read/write permission mode and size up to 1Gi"; "tmpfs overlaps a managed config"; "Bind mounts must not overlap tmpfs mounts".

**Kinds that reject `security`.** HTTP cron jobs, workflow cron jobs and durable workflows (`kind: workflow`) reject the block with `INVALID_CONFIG`. Container apps, functions and container cron jobs accept it.

**Server not prepared.** `UNSUPPORTED_SECURITY` "Kubernetes security requires a verified managed no-swap node…" means the node policy is missing or its PID ceiling is too high. `K3S_SECURITY` means the live kubelet or host differs from the policy. See below.

**Docker-style seccomp files.** Profiles using `archMap`, `includes` or `excludes` pass manifest validation but fail at deploy with `UNSUPPORTED_SECURITY`. Convert them to an explicit `architectures` list and plain syscall rules.

## Advanced

### Node security policy

A confined app deploys only when the node has a managed security policy. The controller reads `k3s-security.json` from its state directory (a regular file, not group- or world-readable; otherwise `K3S_SECURITY` "Unsafe Kubernetes node security policy"). The policy sets a node-wide Pod PID ceiling. Deploys fail with `UNSUPPORTED_SECURITY` when:

- no policy exists, or
- the node `podPidsLimit` is larger than any component's `pidsLimit`. Kubernetes enforces PIDs per Pod, so the shared ceiling must not widen any component's budget.

Before starting the workload the controller checks the live kubelet: the PID limit must match the policy, `failSwapOn` must be set, swap must be off on the host ("Disable host swap before starting no-swap workloads"), and there must be exactly one local node. Mismatches fail with `K3S_SECURITY`.

## Related

- [Named endpoints and managed files](endpoints.md) — `configs` entries used by `seccompConfig`
- [Scale and monitor](scale-and-monitor.md) — `resources.memory`
- [Browser and computer sidecars](sandbox-sidecars.md)
- [Functions](functions.md)
- [Server SSH](server-ssh.md)
