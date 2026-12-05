# Browser and computer sidecars

The `sandbox-browser` and `sandbox-computer` packages add a headless Chromium browser or a small Linux desktop beside your app as sidecars. Your app talks to them over loopback with a token; nothing is exposed publicly. Use them when an agent or service in your app needs to drive a browser (Playwright) or take screenshots and send mouse and keyboard actions to a desktop.

## Before you start

- Hostlier CLI and controller v0.1.5 or later. Older CLIs reject sidecar contributions.
- An existing version 2 app. See [Initialize an app](init.md).
- A K3s server with the managed node security policy described under [Advanced](#k3s-node-requirements).
- For the browser: a Playwright 1.65.x client in your app. Client and service must use the same Playwright major and minor version.

## Quick start

```sh
hostlier package available                       # note the catalog commit
hostlier package install sandbox-browser --version COMMIT
hostlier secret set browser-token                # 32–256 random URL-safe characters
hostlier package add sandbox-browser             # run in the app directory
```

Set the token secret in `.hostlier`:

```yaml
packages:
  sandbox-browser:
    tokenSecret: browser-token
```

```sh
hostlier plan
hostlier deploy
```

Your app now has `BROWSER_URL` and `BROWSER_TOKEN`:

```js
import { chromium } from 'playwright'; // 1.65.x
const endpoint = new URL('/playwright', process.env.BROWSER_URL);
endpoint.protocol = 'ws:';
const browser = await chromium.connect(endpoint.toString(), {
  headers: { Authorization: `Bearer ${process.env.BROWSER_TOKEN}` },
});
try {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await page.goto('https://example.com');
    console.log(await page.title());
  } finally { await context.close(); }
} finally { await browser.close(); }
```

## How it works

- **Package contribution.** Adding a package proposes a sidecar, an environment binding with its URL, and a token reference. It does not change your app's own build.
- **Images.** By default the packages use public GHCR images pinned by digest for Linux AMD64 and ARM64. The server picks its architecture. No registry login is needed. Updating the installed package updates the pinned image; moving a registry tag does not.
- **Browser.** `sandbox-browser` runs Chromium through Playwright 1.65.0. Connect with `chromium.connect` over WebSocket. It is the Playwright protocol, not CDP.
- **Computer.** `sandbox-computer` runs an Xvfb/Openbox desktop with a terminal and a visible Chromium window. Its HTTP API offers `GET /v1/info` (display size, actions, paths), `GET /v1/screenshot` (PNG) and `POST /v1/actions` (one mouse, keyboard or scroll action). It includes no model. All callers share one desktop.
- **Health.** Both expose authenticated `GET /health`. Each sidecar must be ready for the app to be ready.
- **Lifetime.** Sidecars start, stop, restart, scale and delete with the app. Profiles, downloads and desktop files are temporary: on K3s, scratch survives a container restart but is cleared when the pod is replaced.
- **Isolation.** Both bind to `127.0.0.1` inside the app's network namespace. They run as UID/GID 1000 with a read-only root, no capabilities, no privilege escalation, no swap and bounded scratch. Chromium's own sandbox stays on with a pinned seccomp profile. This is container isolation, not a VM: the app and its sidecars share loopback and outbound network, so treat them as one trust group.

## Properties

### `packages.sandbox-browser` and `packages.sandbox-computer`

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `tokenSecret` (required) | string | — | Existing secret; value 32–256 URL-safe characters | Shared token. |
| `name` | string | `browser` / `computer` | Sidecar name | Member name. |
| `port` | integer | `9222` / `9333` | Must not clash with other group ports | Loopback port. |
| `cpu` | string | `2` | | CPU limit. |
| `memory` | string | `2Gi` | | Memory limit. |
| `urlEnv` | string | `BROWSER_URL` / `COMPUTER_URL` | | Variable holding the URL in the parent. |
| `tokenEnv` | string | `BROWSER_TOKEN` / `COMPUTER_TOKEN` | | Variable holding the token in the parent. |
| `image` | string | official pinned image | Not with `archive` | Custom registry image. |
| `archive` | string | — | Project-relative image archive; not with `image` | Custom image archive. |

Each sidecar also gets a 512-process ceiling (shared by the whole pod on K3s) and 1 GiB of scratch space. These values come from the external package; see the package README for the authoritative list.

## Commands

| Command | Description |
| --- | --- |
| `hostlier package available` | Show the catalog and its commit. |
| `hostlier package install NAME --version COMMIT` | Install a package on the CLI machine. |
| `hostlier package add NAME` | Add the package to the current app. |
| `hostlier plan`, `hostlier deploy` | Review and deploy. |

| Flag | Default | Description |
| --- | --- | --- |
| `--version REF` (install) | catalog `HEAD` | Catalog commit. Pin the full commit. |
| `--server NAME` (deploy) | selected profile | Controller to deploy to. |

## Common pitfalls

**Using `--file` with packages.** `--file` selects an already prepared manifest and skips package composition. Run `hostlier plan` and `hostlier deploy` without it.

**Port conflicts.** `INVALID_CONFIG: Sidecar port conflicts with another group listener`. Change `port`.

**Playwright version mismatch.** Connections fail if your client is not 1.65.x.

**Using CDP.** The browser speaks the Playwright protocol. `connectOverCDP` does not work.

**Shared desktop.** Several agents using one `sandbox-computer` see and change the same screen. Deploy separate apps for independent desktops.

**Browser fails to start.** Hosts that block unprivileged user namespaces fail browser startup rather than turning off Chromium's sandbox.

**Node policy missing.** Without the node security policy, deployment fails live verification. A policy file alone is not enough; the kubelet settings must match.

**Too many sidecars.** `INVALID_CONFIG: At most 16 sidecars are supported`.

## Advanced

### Custom images

Set `image` or `archive`, not both. Custom images must include the matching Hostlier service and health probe.

### K3s node requirements

Hostlier uses native restartable sidecars (Kubernetes 1.29+ with `SidecarContainers`), exec startup and readiness probes, memory-backed scratch volumes and `Localhost` seccomp profiles. It does not create Kubernetes Services for sandbox ports.

The node needs a protected `k3s-security.json` in the controller state directory, a live kubelet pod PID limit no higher than 512, `failSwapOn=true`, no active swap and the standard `/var/lib/kubelet` root. The PID budget covers the app and all sidecars together. New installs can have an administrator provision the policy before initialization; existing nodes need maintenance to apply matching settings. See the package repository's sandbox README.

## Related

- [Project package hooks](package-project.md)
- [Container security](container-security.md)
- [Coding-agent skills](coding-agents.md)
