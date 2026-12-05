# Deploy local containers

Deploy an image you build on your laptop, a `docker save` archive, or a registry image, without pushing to a registry or building on the server. The CLI builds or downloads the image, verifies it, uploads it in resumable chunks over your HTTPS connection, and deploys it through the normal plan and approval.

## Before you start

- A [connected laptop](connect.md).
- For local builds: Docker with Buildx, or standalone BuildKit with `buildctl`. On Windows, see [Do I need Docker?](windows.md#do-i-need-docker).
- A version 2 `.hostlier` for `source.container`. Registry images also work in version 1 with top-level `image`.

## Quick start

Build from a local context:

```yaml
version: 2
name: my-app
source:
  container:
    context: ./dist/my-build
endpoint:
  exposure: public
  port: 8080
  route: https://my-app.example.com
health:
  path: /healthz
```

```sh
hostlier validate
hostlier deploy
hostlier logs my-app --tail 30
```

The context needs a `Dockerfile`. `deploy`, `plan` and `update` build it for the controller's Linux architecture.

## How it works

**Three sources.**

| Source | Field | What the CLI does |
| --- | --- | --- |
| Local build | `source.container.context` (+ optional `dockerfile`) | Builds locally, then uploads. |
| Image archive | `source.container.archive` | Verifies a `docker save` archive, then uploads. Runs no app code. |
| Registry image | `source.image` (v2) or `image` (v1) | Asks the controller to download it; falls back to downloading locally and uploading. |

**Architecture.** The CLI asks the selected controller (including with `--on HOST`) for its Linux architecture and builds or selects that platform. Multi-platform images pick the matching one; single-platform images must match.

**Registry fallback.** The controller downloads first, using its own registry login or anonymous access. If it can't reach or authenticate to the registry, the CLI downloads using your local Docker config (`DOCKER_CONFIG` or `~/.docker/config.json`, including credential helpers) and uploads. No Docker daemon is needed for downloads. Credentials never leave the machine that uses them. See [Private images](private-images.md).

**Uploads** use 1 MiB chunks, resume after interruption by verifying what was already sent, and reuse identical content. There is no fixed size cap, but the controller needs free disk space. The controller only ever receives the verified image, not your paths or Dockerfile.

**Validation.** `hostlier validate` checks local inputs and references without building, uploading or contacting a registry.

## Properties

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `source.image` | string | — | Valid registry reference, no scheme | Registry image. Can't combine with `source.container` or top-level `image`. |
| `source.container.context` | path | — | Existing directory, relative to the project file | Build context. One of `context` or `archive` is required. |
| `source.container.dockerfile` | path | `Dockerfile` | Relative, inside the context; only with `context` | Recipe inside the context, e.g. `.hostlier-build/web.Dockerfile`. |
| `source.container.archive` | path | — | One Linux image, `amd64` or `arm64` | Prebuilt `docker save` archive. |
| `source.container.architecture` | string | discovered | `amd64`, `arm64` | Explicit constraint; a mismatch stops preparation. |

Environment variables:

| Variable | Default | Description |
| --- | --- | --- |
| `HOSTLIER_CONTAINER_BUILDER` | `docker` | `docker` (Buildx) or `buildkit`. |
| `BUILDKIT_HOST` | BuildKit default | BuildKit endpoint when using `buildkit`. |

## Commands

Use the normal deployment commands: `hostlier validate`, `hostlier plan`, `hostlier deploy`, `hostlier update`. See [Deploy and update](deploy.md) for flags. `--server NAME` overrides the selected profile.

## Common pitfalls

**Both or neither of context and archive.** `INVALID_CONFIG: Container requires exactly one of context or archive`.

**Image and container together.** `INVALID_CONFIG: Select only one workload source`, or `Conflicting image and source` when v1 `image` is combined with `source`.

**No Dockerfile.** `CONTAINER_CONTEXT: Container context requires a Dockerfile`. A context that isn't a directory fails with `Container context must be an existing directory`.

**Dockerfile outside the context.** `CONTAINER_CONTEXT: Dockerfile must stay inside its container context`. Absolute paths, `..` and escaping symlinks are rejected.

**Builder not running.** `CONTAINER_BUILD: Local container build failed; verify the selected builder is running and inspect the build output`.

**Wrong builder name.** `CONTAINER_BUILD: HOSTLIER_CONTAINER_BUILDER must be docker or buildkit`.

**Architecture mismatch.** `ARTIFACT_PLATFORM: Container architecture does not match controller linux/ARCH`.

**Secrets in the build.** Keep them out with `.dockerignore`. Runtime secrets belong in `secrets`, not the image.

**Errors that don't fall back.** Only registry download and authentication failures trigger the local fallback. Controller authentication, platform, disk-space and connection errors stop the command.

## Advanced

- **Monorepos.** Point several apps at one shared context with a different `dockerfile` each. `hostlier init` generates these under `.hostlier-build/`.
- **Sidecars** accept the same container sources and keep their own entrypoint.
- **Prepared references** (`hostlier.local/artifacts@sha256:...`) are reused without another download, including in version 1.
- The controller runs at most two registry downloads at once, keeps its filesystem reserve, and removes abandoned downloads after the [cleanup](cleanup.md) grace period.

## Related

- [Private images](private-images.md)
- [Deploy and update](deploy.md)
- [Initialize an app](init.md)
- [Automatic cleanup](cleanup.md)
