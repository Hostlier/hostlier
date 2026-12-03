---
name: hostlier-package
description: Discover, install or inspect optional Hostlier packages locally or on a connected server, including verified GitHub release downloads.
---

# Hostlier package

Discover packages from a Git repository:

```sh
hostlier package available --repository https://git.example.com/team/packages.git
hostlier package available --repository git@git.example.com:team/packages.git --server production
hostlier package install postgres --repository https://git.example.com/team/packages.git --version COMMIT_FROM_LIST --server production
```

The repository must contain a regular root `hostlier-packages.json` catalog with schema `version: 1` and `packages`, each containing `name` and `artifacts`. Every artifact specifies `os`, `arch`, `sha256`, and exactly one relative tracked-file `path` or HTTPS `url`. Supported OS/architecture pairs are Linux or Darwin on amd64 or arm64. The SHA-256 must be 64 lowercase hex characters. Package names and platform selections must be unique. The CLI verifies actual binary bytes and platform before transfer.

Git discovery and installation default to the official `Hostlier/hostlier-packages` Git catalog at HEAD. Discovery returns its resolved commit as `version`, and installation resolves HEAD (or any supplied `--version` tag, branch, or commit) to an immutable commit and binds approval to that commit and binary checksum. Pass `--version COMMIT_FROM_LIST` to pin a specific catalog revision. `package list --repository URL` is also supported. Git runs locally using configured credential helpers or SSH authentication; the server does not need Git. Discovery reads Git objects without checking out files, running scripts, building code or initializing submodules. A fetch may transfer tracked binary objects. Private artifacts can be stored in the Git repository; generic HTTPS downloads do not inherit Git credentials. The official GitHub source additionally supports scoped authentication for its own release asset API URLs.

The default source is the official Git catalog. Use `--github OWNER/REPO` explicitly to browse or install GitHub release assets:

```sh
hostlier package available
hostlier package available --github Hostlier/hostlier-packages --version v0.1.0
hostlier package available --server production
hostlier package available --github OWNER/REPO
# Equivalent repository-list form:
hostlier package list --github Hostlier/hostlier-packages
```

`available` defaults to the HEAD commit of the official Git catalog and returns that commit for installation. With `--github`, it lists release assets (latest published non-prerelease release when `--version` is omitted). `--server NAME` or `--socket PATH` filters the catalog to that controller's platform using a read-only query. Unqualified `package list` lists installed packages; supplying `--repository`, `--github`, or `--version` changes it to source discovery.

Discovery reads release metadata and, when needed, one small checksum manifest. It lists supported, uniquely named binary assets with usable integrity metadata; source archives and packages available only as source are omitted. It does not download or execute package binaries. Installation still verifies the actual bytes and native platform. Empty releases produce an empty package list; inaccessible repositories and missing releases produce errors.

Install, list, or describe packages on the connected default server profile (or select one explicitly with `--server`):

```sh
hostlier package install postgres
hostlier package install postgres --github Hostlier/hostlier-packages --version v0.1.0 --server production
hostlier package list --server production
hostlier package describe postgres --server production
```

With `--github`, omitting `--version` resolves the latest published non-prerelease release and binds approval to its resolved tag; pass `--version TAG` to pin a specific release. The CLI discovers the server OS and architecture, downloads the matching `hostlier-NAME-OS-ARCH` release asset, and verifies its SHA-256 and native executable header. The release must provide GitHub SHA-256 metadata or a `SHA256SUMS` asset. It does not build arbitrary GitHub source code.

Git catalogs use the local Git credential configuration. Private GitHub release API requests use `GH_TOKEN`, then `GITHUB_TOKEN`, then a saved `gh auth login` session on the CLI machine. Credentials stay on that machine. The server requires neither GitHub access nor Go or Git to receive the binary.

Remote installation asks the controller to download public GitHub catalogs and releases directly over HTTPS (`POST /v1/packages/pull`), verifying SHA-256 and target platform before staging inert bytes. For private packages, either supply a controller-stored token with `--auth-secret SECRET` so the controller pulls directly, or pass `--upload` (or let the CLI fall back automatically) to download on the CLI machine and upload verified chunks. Activation still requires the controller's normal exact hardware approval bound to package name, checksum, and pinned source coordinates. `--yes` cannot bypass approval. Connect directly to the destination using `--server`; `--on` routing is not supported for package installation.

For locally built binaries or explicit local filesystem administration:

```sh
hostlier package install postgres --file ./dist/hostlier-postgres-linux-arm64 --server production
sudo hostlier package install postgres --file /path/to/hostlier-postgres --local
sudo hostlier package list --local
```

For `install`, `list`, and `describe`, omitting `--server` and `--socket` defaults to the currently selected server profile when one is connected. Pass `--local` or `--state-dir DIR` to manage local filesystem storage instead (defaulting to `/var/lib/hostlier/packages`), or omit both when no server profile is selected. Local installation requires filesystem authority and does not contact a controller. `--socket PATH` uses the controller's protected local administrative socket instead.

`describe` runs an installed package to read its identity and schemas. Installation alone does not provision a database or cloud resource. Optional package availability is distinct from live provider verification; do not infer that every advertised provider operation has been verified in production.
