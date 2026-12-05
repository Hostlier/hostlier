# Private images

Deploy images from private registries such as GHCR or Docker Hub. By default you only need to be logged in on your laptop: if the server can't pull an image, the CLI pulls it with your credentials and uploads it. Optionally, log in on the server so it can pull directly.

## Before you start

- A [connected laptop](connect.md).
- Docker CLI on your laptop for `docker login` (no daemon needed).

## Quick start

```sh
docker login ghcr.io --username YOUR_GITHUB_USERNAME
```

```yaml
version: 2
name: prototype
source:
  image: ghcr.io/your-org/your-app:latest
endpoint:
  exposure: public
  port: 3000
  route: prototype.apps.example.com
```

```sh
hostlier deploy
```

Version 1 uses top-level `image: ghcr.io/your-org/your-app:latest` the same way.

## How it works

1. The controller tries to pull the image with its own login (or anonymously).
2. If that fails with a registry pull, resolution or credentials error, the CLI pulls the image using your local Docker config and uploads it. See [Deploy local containers](container-deploy.md).
3. The image is imported into K3s containerd as a verified artifact, so no Kubernetes pull secret is needed.

Credentials stay on the machine that uses them. Laptop credentials are never sent to the controller.

### Optional server login

So the server can pull directly, log in on the server **as the account you install Hostlier with**, then run (or rerun) the installer:

```sh
docker login ghcr.io --username YOUR_GITHUB_USERNAME
sudo ./hostlier-controller init --domain apps.example.com
```

Hostlier records the account that invoked `sudo` and uses its `~/.docker/config.json`. The installer plan shows the account and path. It never runs `docker login`, copies credentials or searches other users' homes. Logins are read on every lookup, so token rotation and logout apply without a restart.

## Properties

No `.hostlier` properties are specific to private images; use `image` or `source.image`.

| Setting | Where | Default | Description |
| --- | --- | --- | --- |
| `DOCKER_CONFIG` | laptop | `~/.docker` | Docker config used for local fallback. |
| `DOCKER_CONFIG` | server, during `init` | selected account's `~/.docker` | Preserve with `sudo env DOCKER_CONFIG=/srv/docker-config ./hostlier-controller init ...`. Use a persistent directory, not `/tmp`. |

## Commands

| Command | Description |
| --- | --- |
| `docker login REGISTRY` | Log in on the laptop (fallback) or server (direct pull). |
| `hostlier deploy` | Deploys with automatic fallback. |
| `sudo ./hostlier-controller init` | Record which server account's login to use. |

## Common pitfalls

**`sudo docker login` on the server.** That writes root's credentials. Use plain `docker login` as your normal account, then run `init` with `sudo` from that account.

**Existing installs don't see a new server login.** Rerun `init` from the current release as the account whose login you want. Restarting the service alone doesn't grant access to that home directory.

**Token-only logins for direct K3s pulls.** `REGISTRY_CREDENTIALS: k3s pulls need a username and password or access-token Docker login for this registry; token-only logins are not supported by Kubernetes`. They are never downgraded to anonymous pulls.

**Interactive credential helpers.** Helpers on the server run as the recorded user with a 10-second timeout and no terminal. Helpers that need a prompt or an unlocked desktop session fail with a credential error.

**Logout doesn't stop apps.** It affects future pulls only.

## Advanced

### Credential helpers

Hostlier reads Docker's `auths`, per-registry `credHelpers` and global `credsStore`. A per-registry helper wins over the global store and never falls back to stale inline credentials. Docker Hub aliases, username/password, access tokens and Docker device-login identity tokens work. Helpers receive only `get`, run as the recorded user with standard paths (`~/.local/bin`, `~/bin`, system bin directories), its runtime directory and D-Bus session address. The service mounts only that home, config directory and runtime directory read-only. Hostlier never calls `store` or `erase`.

### Direct API deployments on K3s

Controller API deployments that reference a remote image let Kubernetes pull it. On each approved deployment Hostlier writes a `kubernetes.io/dockerconfigjson` Secret named `hostlier-registry` in the app's namespace, holding only the registries the app and its sidecars use. Each deployment refreshes it; it's removed when the app stops using private images or is deleted. Public images get no Secret. The credential lives in the cluster datastore while the Secret exists.

## Related

- [Deploy local containers](container-deploy.md)
- [Deploy and update](deploy.md)
- [Install on your server](install.md)
