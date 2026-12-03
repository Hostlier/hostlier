# Packages from a Git repository

Package catalogs can live in any Git repository reachable over HTTPS or SSH, including a self-hosted server. The CLI defaults to the official `Hostlier/hostlier-packages` Git catalog. Use `--repository` to select another catalog:

```sh
hostlier package available --repository https://git.example.com/team/packages.git
hostlier package available --repository git@git.example.com:team/packages.git --version v1
hostlier package available --repository https://git.example.com/team/packages.git --server production
hostlier package install postgres --repository https://git.example.com/team/packages.git --version COMMIT_FROM_LIST --server production
```

`package list --repository URL` is an alias for discovery. Discovery and installation default to the repository's HEAD, and discovery's `version` output is the resolved commit. Installation resolves HEAD (or any explicit `--version` tag, branch, or commit) once and binds approval to the resolved commit and binary checksum. Pass `--version` with the commit printed by discovery to pin a specific catalog revision even if a branch or tag moves later. `file:///absolute/path/repository` also supports local/offline mirrors.

Git must be installed on the CLI machine. Normal Git credential helpers, SSH configuration, and SSH agents provide repository access. HTTPS URLs cannot contain credentials; SSH URLs may contain a public username. GitHub Git URLs also use Git’s configured credentials. Other Git hosts require no GitHub account, API, or release service.

The controller receives verified binary bytes and public provenance. It does not fetch Git sources or require Git on the server. Installation uses the existing exact approval flow. Browsing never runs repository scripts, invokes builds, checks out files, or initializes submodules. A shallow Git fetch may transfer tracked binary objects; HTTPS artifact downloads occur only during installation.

## Catalog format

Place a regular `hostlier-packages.json` file at the repository root:

```json
{
  "version": 1,
  "packages": [
    {
      "name": "postgres",
      "artifacts": [
        {
          "os": "linux",
          "arch": "arm64",
          "path": "binaries/hostlier-postgres-linux-arm64",
          "sha256": "REPLACE_WITH_64_LOWERCASE_HEX_CHARACTERS"
        },
        {
          "os": "linux",
          "arch": "amd64",
          "url": "https://downloads.example.com/v1/hostlier-postgres-linux-amd64",
          "sha256": "REPLACE_WITH_64_LOWERCASE_HEX_CHARACTERS"
        }
      ]
    }
  ]
}
```

Each artifact uses exactly one `path` or `url`. Paths refer to ordinary files in the same Git commit as the catalog; symlinks, submodules, traversal, and Git LFS pointer files are not executable artifacts. URLs must use HTTPS. Both forms require the exact binary's SHA-256. Supported targets are Linux and macOS (`darwin`), on `amd64` and `arm64`. Package names and platform entries must be unique. A package with no artifacts is omitted from the available list.

Binaries are limited to 128 MiB. Catalog files are limited to 1 MiB. These limits apply to reads and installation; the Git fetch itself can transfer additional repository objects. The CLI independently checks the actual executable format and platform before upload, and the controller checks them again before activation.

Git credentials are not forwarded to arbitrary artifact URLs. Generic HTTPS artifacts must be accessible without repository credentials; store private artifacts as tracked Git blobs when needed. For GitHub-backed catalogs only, exact `api.github.com/repos/OWNER/REPO/releases/assets/ID` URLs for that same repository can reuse the local GitHub token. Other repositories and artifact hosts do not receive it, including after redirects. The catalog format itself is independent of the artifact hosting provider.

Use `hostlier package available` to discover the official catalog and `hostlier package install NAME` (or `--version COMMIT_FROM_LIST` to pin a specific commit) to install its artifact. When a server profile is connected, `package install`, `list`, and `describe` default to that server; pass `--local` or `--state-dir DIR` for local administration. To explicitly select GitHub release assets instead, use `--github OWNER/REPO` (defaulting to the latest published release, or pass `--version TAG`). Failure of the selected source is an error.
